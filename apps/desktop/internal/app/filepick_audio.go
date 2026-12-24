package app

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/cloudprobe"
	"amdl/internal/domain"
)

const maxFolderCoverBytes int64 = 32 << 20

func isSupportedAudioExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".m4a", ".mp3", ".flac":
		return true
	default:
		return false
	}
}

func validateAudioFile(name string, size int64) string {
	if isSupportedAudioExt(name) && size > 0 && size <= domain.MaxCloudUploadFileBytes {
		return ""
	}
	return locales.CloudInvalidFile()
}

func shouldSkipEntry(name string) bool {
	return name == "" || strings.HasPrefix(name, ".") || name == "__MACOSX"
}

func isFolderCoverName(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".jpg" && ext != ".jpeg" && ext != ".png" {
		return false
	}
	stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	switch stem {
	case "cover", "folder", "front", "artwork":
		return true
	default:
		return false
	}
}

func probePickedAudioBytes(name, path string, raw []byte, keepBytes, captureArt bool) (appui.PickedAudioFile, bool) {
	if int64(len(raw)) == 0 || int64(len(raw)) > domain.MaxCloudUploadFileBytes {
		return appui.PickedAudioFile{}, false
	}
	req, err := cloudprobe.Audio(name, raw, nil)
	if err != nil {
		return appui.PickedAudioFile{}, false
	}
	sum := sha256.Sum256(raw)
	item := appui.PickedAudioFile{
		Name:       name,
		Path:       path,
		Size:       int64(len(raw)),
		SHA256Hex:  hex.EncodeToString(sum[:]),
		Probed:     req.Metadata,
		HasArtwork: len(req.Artwork) > 0,
	}
	if keepBytes {
		item.Data = raw
	}
	if captureArt && len(req.Artwork) > 0 {
		item.Artwork = req.Artwork
	}
	return item, true
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > limit {
		return nil, os.ErrInvalid
	}
	buf := make([]byte, info.Size()+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	if int64(n) != info.Size() {
		return nil, io.ErrUnexpectedEOF
	}
	return buf[:n], nil
}

// scanAudioPathsFS walks dropped or selected files and folders, probing audio
// tags and SHA-256 digests off the UI thread. When keepBytes is false (native
// desktop), raw audio bytes are discarded immediately after probing so large
// lossless albums stream lazily from Path with flat RAM usage.
func scanAudioPathsFS(paths []string, keepBytes bool) appui.AudioSelection {
	var sel appui.AudioSelection
	seen := make(map[string]bool)
	capturedArt := false

	addFile := func(fullPath string, size int64) {
		clean := filepath.Clean(fullPath)
		if seen[clean] {
			return
		}
		seen[clean] = true
		base := filepath.Base(clean)
		if shouldSkipEntry(base) {
			return
		}
		if !isSupportedAudioExt(base) {
			if sel.FolderCover == nil && isFolderCoverName(base) && size > 0 && size <= maxFolderCoverBytes {
				if raw, err := readBoundedFile(clean, maxFolderCoverBytes); err == nil {
					if norm, err := cloudprobe.NormalizeArtwork(raw); err == nil {
						sel.FolderCover = norm
					}
				}
			}
			return
		}
		if size <= 0 || size > domain.MaxCloudUploadFileBytes {
			sel.Skipped++
			return
		}
		if len(sel.Files) >= domain.MaxCloudUploadBatchFiles {
			sel.Truncated = true
			return
		}
		raw, err := readBoundedFile(clean, domain.MaxCloudUploadFileBytes)
		if err != nil {
			sel.Skipped++
			return
		}
		itemPath := clean
		if keepBytes {
			itemPath = ""
		}
		picked, ok := probePickedAudioBytes(base, itemPath, raw, keepBytes, !capturedArt)
		if !ok {
			sel.Skipped++
			return
		}
		if len(picked.Artwork) > 0 {
			capturedArt = true
		}
		sel.Files = append(sel.Files, picked)
	}

	dirCount := 0
	var singleDirName string
	for _, rawPath := range paths {
		p := strings.TrimSpace(rawPath)
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			sel.Skipped++
			continue
		}
		if !info.IsDir() {
			addFile(p, info.Size())
			continue
		}
		dirCount++
		singleDirName = filepath.Base(filepath.Clean(p))
		_ = filepath.WalkDir(p, func(entryPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			name := d.Name()
			if entryPath != p && shouldSkipEntry(name) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			fi, err := d.Info()
			if err != nil || !fi.Mode().IsRegular() {
				return nil
			}
			addFile(entryPath, fi.Size())
			return nil
		})
	}
	if dirCount == 1 && len(paths) == 1 && singleDirName != "" && singleDirName != "." && singleDirName != string(filepath.Separator) {
		sel.FolderName = singleDirName
	}
	if len(sel.Files) == 0 {
		sel.Err = locales.CloudNoAudioFound()
	}
	return sel
}
