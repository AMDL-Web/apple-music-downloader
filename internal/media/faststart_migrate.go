package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// FaststartProbeStatus classifies a local M4A/MP4 file for faststart migration.
type FaststartProbeStatus string

const (
	// FaststartCompliant means moov already precedes all mdat boxes.
	FaststartCompliant FaststartProbeStatus = "compliant"
	// FaststartNeedsMigration means the file is a valid progressive MP4 with
	// tail-placed moov (mdat precedes moov) that can be losslessly rewritten to
	// ftyp -> moov -> free (16 KiB) -> mdat.
	FaststartNeedsMigration FaststartProbeStatus = "needs_migration"
	// FaststartUnsupported means the file should not be rewritten (symlink,
	// fragmented moof, encrypted sample entries, malformed boxes, or non-MP4).
	FaststartUnsupported FaststartProbeStatus = "unsupported"
)

// FaststartProbeResult describes one file's container layout without reading
// media payload bytes.
type FaststartProbeResult struct {
	Status   FaststartProbeStatus
	Reason   string
	FileSize int64
	MdatSize int64
}

// FaststartMigrateOptions configures MigrateFileToFaststart.
type FaststartMigrateOptions struct {
	// PreserveModTime restores the source file's modification time after
	// atomic replacement so media libraries do not reorder "Recently Added".
	PreserveModTime bool
	// MinFreeSpaceBuffer is the safety margin added on top of the source file
	// size when FreeSpaceFn is set. Zero defaults to 64 MiB.
	MinFreeSpaceBuffer int64
	// FreeSpaceFn optionally returns available free bytes on the volume
	// containing dir before staging a rewrite.
	FreeSpaceFn func(dir string) (uint64, error)
}

// FaststartMigrateResult summarizes the outcome of MigrateFileToFaststart.
type FaststartMigrateResult struct {
	Migrated bool
	Status   FaststartProbeStatus
	Reason   string
	OldSize  int64
	NewSize  int64
}

// ErrInsufficientDiskSpace is returned when the target volume does not have
// enough free space to safely stage a faststart rewrite beside the source file.
var ErrInsufficientDiskSpace = errors.New("insufficient disk space for faststart migration")

const defaultFaststartFreeSpaceBuffer int64 = 64 << 20 // 64 MiB

// ProbeFaststart inspects path's top-level MP4 boxes without reading mdat
// payload bytes and reports whether it needs faststart migration.
func ProbeFaststart(path string) (FaststartProbeResult, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return FaststartProbeResult{}, err
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return FaststartProbeResult{
			Status:   FaststartUnsupported,
			Reason:   "symlink",
			FileSize: lstat.Size(),
		}, nil
	}
	if !lstat.Mode().IsRegular() {
		return FaststartProbeResult{
			Status:   FaststartUnsupported,
			Reason:   "not_regular_file",
			FileSize: lstat.Size(),
		}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return FaststartProbeResult{}, err
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return FaststartProbeResult{}, err
	}
	res, _, _, err := probeFaststartFile(f, stat.Size())
	return res, err
}

func probeFaststartFile(f *os.File, fileSize int64) (FaststartProbeResult, []topLevelMP4Box, progressiveMP4Layout, error) {
	boxes, err := readTopLevelMP4Boxes(f, fileSize)
	if err != nil {
		if errors.Is(err, errInvalidTopLevelMP4) {
			return FaststartProbeResult{
				Status:   FaststartUnsupported,
				Reason:   "not_mp4",
				FileSize: fileSize,
			}, nil, progressiveMP4Layout{}, nil
		}
		return FaststartProbeResult{}, nil, progressiveMP4Layout{}, err
	}

	var mdatPayload int64
	var hasMoof bool
	for _, b := range boxes {
		switch b.typ {
		case "mdat":
			mdatPayload += b.size - b.headerSize
		case "moof":
			hasMoof = true
		}
	}
	if hasMoof {
		return FaststartProbeResult{
			Status:   FaststartUnsupported,
			Reason:   "fragmented",
			FileSize: fileSize,
			MdatSize: mdatPayload,
		}, boxes, progressiveMP4Layout{}, nil
	}

	layout, err := analyzeProgressiveMP4Layout(boxes)
	if err != nil {
		if errors.Is(err, errUnsupportedMP4TagLayout) {
			return FaststartProbeResult{
				Status:   FaststartUnsupported,
				Reason:   "unsupported_header",
				FileSize: fileSize,
				MdatSize: mdatPayload,
			}, boxes, progressiveMP4Layout{}, nil
		}
		return FaststartProbeResult{}, nil, progressiveMP4Layout{}, err
	}
	if !layout.eligible {
		return FaststartProbeResult{
			Status:   FaststartUnsupported,
			Reason:   "invalid_layout",
			FileSize: fileSize,
			MdatSize: mdatPayload,
		}, boxes, progressiveMP4Layout{}, nil
	}

	if allMdatAfterMoov(boxes, layout.moov) {
		return FaststartProbeResult{
			Status:   FaststartCompliant,
			FileSize: fileSize,
			MdatSize: mdatPayload,
		}, boxes, layout, nil
	}

	// Guard against rewriting encrypted MP4 containers by inspecting only the
	// moov box (small metadata tree, never mdat).
	if layout.moov.size > 0 && layout.moov.size <= 64<<20 {
		moovBytes := make([]byte, layout.moov.size)
		if _, err := io.ReadFull(io.NewSectionReader(f, layout.moov.start, layout.moov.size), moovBytes); err != nil {
			return FaststartProbeResult{}, nil, progressiveMP4Layout{}, err
		}
		if moovHasEncryptedMarker(moovBytes) {
			return FaststartProbeResult{
				Status:   FaststartUnsupported,
				Reason:   "encrypted",
				FileSize: fileSize,
				MdatSize: mdatPayload,
			}, boxes, layout, nil
		}
	}

	return FaststartProbeResult{
		Status:   FaststartNeedsMigration,
		FileSize: fileSize,
		MdatSize: mdatPayload,
	}, boxes, layout, nil
}

func allMdatAfterMoov(boxes []topLevelMP4Box, moov topLevelMP4Box) bool {
	moovEnd := moov.start + moov.size
	for _, b := range boxes {
		if b.typ == "mdat" && b.start < moovEnd {
			return false
		}
	}
	return true
}

// moovHasEncryptedMarker checks whether moov contains standard ISO BMFF
// protection boxes (sinf, enca, encv) inside track sample tables.
func moovHasEncryptedMarker(moov []byte) bool {
	return containerHasAnyBox(moov, 8, "trak", "mdia", "minf", "stbl", "stsd")
}

func containerHasAnyBox(box []byte, start int, path ...string) bool {
	if len(path) == 0 || start < 0 || start >= len(box) {
		return false
	}
	cur := start
	for cur+8 <= len(box) {
		size32 := binary.BigEndian.Uint32(box[cur : cur+4])
		typ := string(box[cur+4 : cur+8])
		header := 8
		var size int
		switch size32 {
		case 0:
			size = len(box) - cur
		case 1:
			if cur+16 > len(box) {
				return false
			}
			s64 := binary.BigEndian.Uint64(box[cur+8 : cur+16])
			if s64 < 16 || s64 > uint64(len(box)-cur) {
				return false
			}
			header = 16
			size = int(s64)
		default:
			if int(size32) < 8 || int(size32) > len(box)-cur {
				return false
			}
			size = int(size32)
		}
		child := box[cur : cur+size]
		if typ == path[0] {
			if len(path) == 1 {
				// stsd is a FullBox: 4-byte version/flags + 4-byte entry_count.
				if typ == "stsd" {
					if stsdHasEncryptedEntry(child, header) {
						return true
					}
				}
			} else if containerHasAnyBox(child, header, path[1:]...) {
				return true
			}
		}
		cur += size
	}
	return false
}

func stsdHasEncryptedEntry(stsd []byte, header int) bool {
	cur := header + 8 // skip version/flags(4) + entry_count(4)
	for cur+8 <= len(stsd) {
		size32 := binary.BigEndian.Uint32(stsd[cur : cur+4])
		typ := string(stsd[cur+4 : cur+8])
		if size32 < 8 || int(size32) > len(stsd)-cur {
			return false
		}
		if typ == "enca" || typ == "encv" {
			return true
		}
		// Check nested sinf inside the sample entry payload.
		entry := stsd[cur : cur+int(size32)]
		if bytes.Contains(entry, []byte("sinf")) {
			return true
		}
		cur += int(size32)
	}
	return false
}

// MigrateFileToFaststart losslessly rewrites a tail-moov M4A/MP4 file into
// Apple/ecosystem faststart layout (ftyp -> moov -> free(16 KiB) -> mdat)
// while preserving mdat bytes verbatim and every existing metadata/track atom.
//
// Files already in faststart layout or classified unsupported are left untouched.
// Concurrent writes to the same canonical path are serialized through
// processOutputLocks.
func MigrateFileToFaststart(ctx context.Context, path string, opts FaststartMigrateOptions) (FaststartMigrateResult, error) {
	if err := ctx.Err(); err != nil {
		return FaststartMigrateResult{}, err
	}
	releaseLock, err := processOutputLocks.acquireContext(ctx, path)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	defer releaseLock()

	lstat, err := os.Lstat(path)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return FaststartMigrateResult{
			Status:  FaststartUnsupported,
			Reason:  "symlink",
			OldSize: lstat.Size(),
			NewSize: lstat.Size(),
		}, nil
	}
	if !lstat.Mode().IsRegular() {
		return FaststartMigrateResult{
			Status:  FaststartUnsupported,
			Reason:  "not_regular_file",
			OldSize: lstat.Size(),
			NewSize: lstat.Size(),
		}, nil
	}

	source, err := os.Open(path)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	sourceClosed := false
	defer func() {
		if !sourceClosed {
			_ = source.Close()
		}
	}()

	stat, err := source.Stat()
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	oldSize := stat.Size()
	oldMode := stat.Mode().Perm()
	oldModTime := stat.ModTime()

	probe, boxes, layout, err := probeFaststartFile(source, oldSize)
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	if probe.Status != FaststartNeedsMigration {
		return FaststartMigrateResult{
			Migrated: false,
			Status:   probe.Status,
			Reason:   probe.Reason,
			OldSize:  oldSize,
			NewSize:  oldSize,
		}, nil
	}

	if opts.FreeSpaceFn != nil {
		buf := opts.MinFreeSpaceBuffer
		if buf <= 0 {
			buf = defaultFaststartFreeSpaceBuffer
		}
		freeBytes, ferr := opts.FreeSpaceFn(filepath.Dir(path))
		if ferr == nil {
			needed := uint64(oldSize) + uint64(buf)
			if freeBytes < needed {
				return FaststartMigrateResult{}, fmt.Errorf("%w: need %d bytes, available %d bytes", ErrInsufficientDiskSpace, needed, freeBytes)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return FaststartMigrateResult{}, err
	}

	ftypBytes := make([]byte, layout.ftyp.size)
	if _, err := io.ReadFull(io.NewSectionReader(source, layout.ftyp.start, layout.ftyp.size), ftypBytes); err != nil {
		return FaststartMigrateResult{}, err
	}
	origMoovBytes := make([]byte, layout.moov.size)
	if _, err := io.ReadFull(io.NewSectionReader(source, layout.moov.start, layout.moov.size), origMoovBytes); err != nil {
		return FaststartMigrateResult{}, err
	}

	keptBoxes := keptBoxesForFaststart(boxes)
	patchedMoov, err := remapMoovChunkOffsetsForFaststart(origMoovBytes, layout.ftyp.size, faststartFreePaddingBytes, keptBoxes)
	if err != nil {
		return FaststartMigrateResult{}, fmt.Errorf("remap chunk offsets: %w", err)
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), stagingPattern(path))
	if err != nil {
		return FaststartMigrateResult{}, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmp, progressiveMuxWriteBufSize)
	if _, err := bw.Write(ftypBytes); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	if _, err := bw.Write(patchedMoov); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	var freeHdr [8]byte
	binary.BigEndian.PutUint32(freeHdr[0:4], faststartFreePaddingBytes)
	copy(freeHdr[4:8], "free")
	if _, err := bw.Write(freeHdr[:]); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	if err := writeZeroBytes(bw, faststartFreePaddingBytes-minMP4FreeBoxBytes); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	copyBuf := make([]byte, progressiveMuxWriteBufSize)
	for _, b := range keptBoxes {
		if _, err := copyWithContext(ctx, bw, io.NewSectionReader(source, b.start, b.size), copyBuf); err != nil {
			_ = tmp.Close()
			return FaststartMigrateResult{}, err
		}
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	if err := tmp.Chmod(oldMode); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	tmpStat, err := tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return FaststartMigrateResult{}, err
	}
	newSize := tmpStat.Size()
	if err := tmp.Close(); err != nil {
		return FaststartMigrateResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return FaststartMigrateResult{}, err
	}

	// Pre-rename structural verification: confirm moov precedes mdat and total
	// mdat payload bytes match the source file byte-for-byte.
	verifyProbe, err := ProbeFaststart(tmpPath)
	if err != nil {
		return FaststartMigrateResult{}, fmt.Errorf("verify staged faststart file: %w", err)
	}
	if verifyProbe.Status != FaststartCompliant || verifyProbe.MdatSize != probe.MdatSize {
		return FaststartMigrateResult{}, fmt.Errorf("staged faststart verification failed: status=%s mdat=%d want=%d",
			verifyProbe.Status, verifyProbe.MdatSize, probe.MdatSize)
	}

	if opts.PreserveModTime {
		_ = os.Chtimes(tmpPath, oldModTime, oldModTime)
	}

	// Close source before rename so Windows can replace path atomically.
	sourceClosed = true
	if err := source.Close(); err != nil {
		return FaststartMigrateResult{}, err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return FaststartMigrateResult{}, err
	}
	cleanupTmp = false
	if opts.PreserveModTime {
		_ = os.Chtimes(path, oldModTime, oldModTime)
	}
	return FaststartMigrateResult{
		Migrated: true,
		Status:   FaststartCompliant,
		OldSize:  oldSize,
		NewSize:  newSize,
	}, nil
}
