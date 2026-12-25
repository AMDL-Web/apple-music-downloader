package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"amdl/internal/domain"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// ErrOversizedCover is returned when an embedded cover exceeds FLAC's 16 MiB
// METADATA_BLOCK_PICTURE limit and CoverMode is FLACCoverModeNone (or JPEG
// replacement cannot fit under the limit).
var ErrOversizedCover = errors.New("embedded cover exceeds FLAC 16 MiB picture block limit")

// FLACCoverMode controls how MigrateALACToFLAC handles embedded artwork during
// ALAC-to-FLAC conversion.
type FLACCoverMode string

const (
	// FLACCoverModeAllJPEG converts or re-fetches all non-JPEG (and oversized)
	// embedded covers as JPEG (default).
	FLACCoverModeAllJPEG FLACCoverMode = "all_jpeg"
	// FLACCoverModeOversized replaces only embedded covers exceeding FLAC's
	// 16 MiB picture block limit with JPEG.
	FLACCoverModeOversized FLACCoverMode = "oversized"
	// FLACCoverModeNone never replaces embedded covers; encountering a cover
	// exceeding FLAC's 16 MiB limit returns ErrOversizedCover so the track is
	// skipped with an explicit error and its source .m4a stays untouched.
	FLACCoverModeNone FLACCoverMode = "none"
)

// ALACToFLACProbeStatus classifies a local audio file for lossless ALAC-to-FLAC
// library migration.
type ALACToFLACProbeStatus string

const (
	// ALACToFLACCompliant means the file is already a valid FLAC stream.
	ALACToFLACCompliant ALACToFLACProbeStatus = "compliant"
	// ALACToFLACNeedsMigration means the file is an unencrypted progressive M4A
	// carrying an ALAC audio track that can be losslessly transcoded to FLAC.
	ALACToFLACNeedsMigration ALACToFLACProbeStatus = "needs_migration"
	// ALACToFLACUnsupported means the file is left untouched (symlink, lossy
	// AAC/Dolby Atmos/AC-3 track, fragmented moof, encrypted, or malformed).
	ALACToFLACUnsupported ALACToFLACProbeStatus = "unsupported"
)

// ALACToFLACProbeResult describes one file's ALAC-to-FLAC migration eligibility.
type ALACToFLACProbeResult struct {
	Status         ALACToFLACProbeStatus
	Reason         string
	FileSize       int64
	BitDepth       int
	SampleRate     int
	OversizedCover bool
	ALACDamage     *domain.ALACDamage
}

// FLACDestinationPath returns the sibling .flac output path for a source audio
// file path.
func FLACDestinationPath(path string) string {
	return stripAudioExt(path) + ".flac"
}

// ALACToFLACMigrateOptions configures MigrateALACToFLAC.
type ALACToFLACMigrateOptions struct {
	// CompressionLevel selects FLAC encoder effort (0..8). Negative values
	// default to 5.
	CompressionLevel int
	// PreserveModTime restores the source file's modification time on the
	// resulting .flac file so media libraries keep "Recently Added" order.
	PreserveModTime bool
	// MinFreeSpaceBuffer is the extra free-space safety margin added on top of
	// the source file size when FreeSpaceFn is set. Zero defaults to 64 MiB.
	MinFreeSpaceBuffer int64
	// FreeSpaceFn optionally returns available free bytes on the target volume
	// before staging conversion.
	FreeSpaceFn func(dir string) (uint64, error)
	// CoverMode controls embedded cover handling: FLACCoverModeAllJPEG
	// (default), FLACCoverModeOversized, or FLACCoverModeNone.
	CoverMode FLACCoverMode
	// RefetchCoverJPEG is optionally invoked when replacing an embedded cover
	// with JPEG (oversized covers in FLACCoverModeOversized, or any non-JPEG /
	// oversized cover in FLACCoverModeAllJPEG). It receives the catalog song ID
	// (from DB or MP4 cnID atom) and returns JPEG bytes; when nil or on error,
	// local PNG-to-JPEG transcoding is attempted when possible.
	RefetchCoverJPEG func(ctx context.Context, songID string) ([]byte, error)
	// SongID optionally supplies the Apple Music catalog track ID for
	// RefetchCoverJPEG when known from amdl.db.
	SongID string
	// OnCommitted is called after the .flac file is atomically renamed into
	// place and before the original .m4a file is removed. Returning an error
	// keeps the original .m4a intact.
	OnCommitted func(newPath string, newSize int64) error
}

// ALACToFLACMigrateResult summarizes one MigrateALACToFLAC invocation.
type ALACToFLACMigrateResult struct {
	Migrated              bool
	Status                ALACToFLACProbeStatus
	Reason                string
	NewPath               string
	OldSize               int64
	NewSize               int64
	CoverRefetchedJPEG    bool
	CoverSkippedOversized bool
}

// ProbeALACToFLAC inspects path using headers only (never reading mdat payload
// bytes) and reports whether it is an unencrypted ALAC .m4a eligible for
// lossless FLAC conversion.
func ProbeALACToFLAC(path string) (ALACToFLACProbeResult, error) {
	res, _, err := probeALACToFLACWithLayout(path)
	return res, err
}

func probeALACToFLACWithLayout(path string) (ALACToFLACProbeResult, *ammp4.MP4Layout, error) {
	lstat, err := os.Lstat(path)
	if err != nil {
		return ALACToFLACProbeResult{}, nil, err
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "symlink", FileSize: lstat.Size()}, nil, nil
	}
	if !lstat.Mode().IsRegular() {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "not_regular_file", FileSize: lstat.Size()}, nil, nil
	}
	if isFLACFilePath(path) || isFLACMagic(path) {
		if si, err := readFLACStreamInfo(path); err == nil {
			return ALACToFLACProbeResult{
				Status:     ALACToFLACCompliant,
				FileSize:   lstat.Size(),
				BitDepth:   si.BitsPerSample,
				SampleRate: si.SampleRate,
			}, nil, nil
		}
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "invalid_flac", FileSize: lstat.Size()}, nil, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return ALACToFLACProbeResult{}, nil, err
	}
	defer func() { _ = f.Close() }()
	stat, err := f.Stat()
	if err != nil {
		return ALACToFLACProbeResult{}, nil, err
	}

	boxes, err := readTopLevelMP4Boxes(f, stat.Size())
	if err != nil {
		if errors.Is(err, errInvalidTopLevelMP4) {
			return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "not_mp4", FileSize: stat.Size()}, nil, nil
		}
		return ALACToFLACProbeResult{}, nil, err
	}
	var moov topLevelMP4Box
	hasMoov := false
	for _, b := range boxes {
		switch b.typ {
		case "moof":
			return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "fragmented", FileSize: stat.Size()}, nil, nil
		case "moov":
			moov, hasMoov = b, true
		}
	}
	if !hasMoov {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "invalid_layout", FileSize: stat.Size()}, nil, nil
	}
	if traks, err := countMP4TracksAt(f, moov); err != nil {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "invalid_layout", FileSize: stat.Size()}, nil, nil
	} else if traks != 1 {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "multi_track", FileSize: stat.Size()}, nil, nil
	}

	audioInfo, err := ammp4.ProbeAudioInfo(f, stat.Size())
	if err != nil {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "invalid_layout", FileSize: stat.Size()}, nil, nil
	}
	if audioInfo.Codec == "enca" || audioInfo.Codec == "encv" {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "encrypted", FileSize: stat.Size()}, nil, nil
	}
	if audioInfo.Codec != "alac" {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "not_alac", FileSize: stat.Size()}, nil, nil
	}
	layout, err := ammp4.InspectMP4Layout(f, stat.Size())
	if err != nil || len(layout.Tracks) != 1 || layout.Tracks[0].ALAC == nil {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "invalid_layout", FileSize: stat.Size()}, nil, nil
	}
	if _, ok := alacToFLACChannelOrder(int(layout.Tracks[0].ALAC.Channels)); !ok {
		return ALACToFLACProbeResult{Status: ALACToFLACUnsupported, Reason: "unsupported_channel_layout", FileSize: stat.Size()}, nil, nil
	}

	// Only check whether an embedded cover exceeds 16 MiB when moov itself is
	// larger than 16 MiB; for the vast majority of tracks moov is a few MiB and
	// this adds zero I/O overhead.
	oversizedCover := false
	if moov.size > flacMaxMetadataBlockBytes {
		oversizedCover = mp4HasOversizedCover(f, moov)
	}
	alacDamage := inspectALACUntouchedDamage(f, stat.Size(), *layout.Tracks[0].ALAC, layout.Tracks[0].Samples)
	return ALACToFLACProbeResult{
		Status:         ALACToFLACNeedsMigration,
		FileSize:       stat.Size(),
		BitDepth:       audioInfo.BitDepth,
		SampleRate:     audioInfo.SampleRate,
		OversizedCover: oversizedCover,
		ALACDamage:     alacDamage,
	}, &layout, nil
}

// inspectALACUntouchedDamage checks candidate uncompressed ALAC escape frames
// (plus the final partial packet) via ReadAt + ammp4.InspectALACPacket without
// scanning compressed mdat packets. It detects upstream Apple Music escape-frame
// damage on files that were kept untouched (alac_escape_repair=none) or scanned
// from disk without an amdl.db record.
func inspectALACUntouchedDamage(r io.ReaderAt, fileSize int64, params ammp4.ALACParams, samples []ammp4.SampleLocation) *domain.ALACDamage {
	if len(samples) == 0 || params.MaxSamplesPerFrame == 0 || params.Channels == 0 || params.SampleSize == 0 {
		return nil
	}
	// An uncompressed full-length ALAC escape frame carries at least
	// MaxSamplesPerFrame * Channels * SampleSize bits of raw PCM plus a 20-bit
	// header and 3-bit TYPE_END terminator. Compressed frames are smaller.
	rawPCMBytes := int(uint64(params.MaxSamplesPerFrame)*uint64(params.Channels)*uint64(params.SampleSize)/8) + 3
	if rawPCMBytes <= 3 {
		return nil
	}
	lastIdx := len(samples) - 1
	var (
		buf                    []byte
		escapeFrames           int
		damagedEscapeFrames    int
		invisibleDamagedFrames int
		frameIndices           []int
		damagedFrames          []domain.ALACDamagedFrame
	)
	for i, loc := range samples {
		if loc.Size <= 0 || loc.Offset < 0 || loc.Offset+int64(loc.Size) > fileSize {
			continue
		}
		if loc.Size < rawPCMBytes && i != lastIdx {
			continue
		}
		if cap(buf) < loc.Size {
			buf = make([]byte, loc.Size)
		}
		pkt := buf[:loc.Size]
		if _, err := r.ReadAt(pkt, loc.Offset); err != nil {
			continue
		}
		st := ammp4.InspectALACPacket(pkt, params)
		if !st.Valid() {
			continue
		}
		if st.IsEscape {
			escapeFrames++
		}
		if !st.DamagedEscape() {
			continue
		}
		damagedEscapeFrames++
		verdict := string(ammp4.ALACVerdictNoEnd)
		if st.InvisibleDamagedEscape() {
			invisibleDamagedFrames++
			verdict = string(ammp4.ALACVerdictHidden)
		}
		if len(frameIndices) < domain.MaxALACDamageFrameIndices {
			frameIndices = append(frameIndices, i+1)
			damagedFrames = append(damagedFrames, domain.ALACDamagedFrame{Index: i + 1, Verdict: verdict})
		}
	}
	if damagedEscapeFrames == 0 {
		return nil
	}
	var packagedAt, packager string
	if pkg, err := ammp4.ReadPackageInfo(r, fileSize); err == nil {
		if !pkg.PackagedAt.IsZero() {
			packagedAt = pkg.PackagedAt.UTC().Format("2006-01-02T15:04:05Z")
		}
		packager = pkg.Packager
	}
	return &domain.ALACDamage{
		DamagedEscapeFrames:    damagedEscapeFrames,
		InvisibleDamagedFrames: invisibleDamagedFrames,
		FrameIndices:           frameIndices,
		DamagedFrames:          damagedFrames,
		TotalFrames:            len(samples),
		EscapeFrames:           escapeFrames,
		SamplesPerFrame:        params.MaxSamplesPerFrame,
		PackagedAt:             packagedAt,
		Packager:               packager,
	}
}

const defaultFaststartFreeSpaceBuffer int64 = 64 << 20

type topLevelMP4Box struct {
	typ        string
	start      int64
	size       int64
	headerSize int64
}

var errInvalidTopLevelMP4 = errors.New("invalid top-level MP4 box layout")

func readTopLevelMP4Boxes(r io.ReaderAt, fileSize int64) ([]topLevelMP4Box, error) {
	if fileSize < 0 {
		return nil, errInvalidTopLevelMP4
	}
	var boxes []topLevelMP4Box
	for offset := int64(0); offset < fileSize; {
		if fileSize-offset < 8 {
			return nil, errInvalidTopLevelMP4
		}
		var header [16]byte
		if _, err := r.ReadAt(header[:8], offset); err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint32(header[:4]))
		headerSize := int64(8)
		switch size {
		case 0:
			size = fileSize - offset
		case 1:
			if fileSize-offset < 16 {
				return nil, errInvalidTopLevelMP4
			}
			if _, err := r.ReadAt(header[8:16], offset+8); err != nil {
				return nil, err
			}
			ext := binary.BigEndian.Uint64(header[8:16])
			if ext > uint64(^uint64(0)>>1) {
				return nil, errInvalidTopLevelMP4
			}
			size = int64(ext)
			headerSize = 16
		}
		if size < headerSize || size > fileSize-offset {
			return nil, errInvalidTopLevelMP4
		}
		boxes = append(boxes, topLevelMP4Box{
			typ:        string(header[4:8]),
			start:      offset,
			size:       size,
			headerSize: headerSize,
		})
		offset += size
	}
	return boxes, nil
}

func findMP4ChildBoxAt(r io.ReaderAt, start, end int64, target string) (boxStart, boxEnd, headerSize int64, ok bool, err error) {
	for off := start; off < end; {
		if end-off < 8 {
			return 0, 0, 0, false, errInvalidTopLevelMP4
		}
		var hdr [16]byte
		if _, err := r.ReadAt(hdr[:8], off); err != nil {
			return 0, 0, 0, false, err
		}
		rawSize := binary.BigEndian.Uint32(hdr[:4])
		typ := string(hdr[4:8])
		switch rawSize {
		case 0:
			boxEnd = end
			headerSize = 8
		case 1:
			if end-off < 16 {
				return 0, 0, 0, false, errInvalidTopLevelMP4
			}
			if _, err := r.ReadAt(hdr[8:16], off+8); err != nil {
				return 0, 0, 0, false, err
			}
			ext := binary.BigEndian.Uint64(hdr[8:16])
			if ext < 16 || ext > uint64(end-off) {
				return 0, 0, 0, false, errInvalidTopLevelMP4
			}
			boxEnd = off + int64(ext)
			headerSize = 16
		default:
			if rawSize < 8 || int64(rawSize) > end-off {
				return 0, 0, 0, false, errInvalidTopLevelMP4
			}
			boxEnd = off + int64(rawSize)
			headerSize = 8
		}
		if typ == target {
			return off, boxEnd, headerSize, true, nil
		}
		off = boxEnd
	}
	return 0, 0, 0, false, nil
}

// countMP4TracksAt counts direct "trak" children of moov using box headers only.
func countMP4TracksAt(r io.ReaderAt, moov topLevelMP4Box) (int, error) {
	pos := moov.start + moov.headerSize
	end := moov.start + moov.size
	count := 0
	var hdr [16]byte
	for pos+8 <= end {
		n, err := r.ReadAt(hdr[:8], pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if n < 8 {
			return 0, errInvalidTopLevelMP4
		}
		size32 := binary.BigEndian.Uint32(hdr[0:4])
		typ := string(hdr[4:8])
		var boxSize int64
		switch size32 {
		case 0:
			boxSize = end - pos
		case 1:
			if end-pos < 16 {
				return 0, errInvalidTopLevelMP4
			}
			if _, err := r.ReadAt(hdr[8:16], pos+8); err != nil {
				return 0, err
			}
			ext := binary.BigEndian.Uint64(hdr[8:16])
			if ext < 16 || ext > uint64(end-pos) {
				return 0, errInvalidTopLevelMP4
			}
			boxSize = int64(ext)
		default:
			if size32 < 8 || uint64(size32) > uint64(end-pos) {
				return 0, errInvalidTopLevelMP4
			}
			boxSize = int64(size32)
		}
		if typ == "trak" {
			count++
		}
		pos += boxSize
	}
	return count, nil
}

// mp4HasOversizedCover walks moov -> udta -> meta -> ilst -> covr -> data using
// ReadAt headers only and reports whether any embedded artwork data payload
// exceeds FLAC's 16 MiB picture block limit.
func mp4HasOversizedCover(r io.ReaderAt, moov topLevelMP4Box) bool {
	udtaS, udtaE, udtaH, ok, err := findMP4ChildBoxAt(r, moov.start+moov.headerSize, moov.start+moov.size, "udta")
	if err != nil || !ok {
		return false
	}
	metaS, metaE, metaH, ok, err := findMP4ChildBoxAt(r, udtaS+udtaH, udtaE, "meta")
	if err != nil || !ok || metaS+metaH+4 > metaE {
		return false
	}
	ilstS, ilstE, ilstH, ok, err := findMP4ChildBoxAt(r, metaS+metaH+4, metaE, "ilst")
	if err != nil || !ok {
		return false
	}
	covrS, covrE, covrH, ok, err := findMP4ChildBoxAt(r, ilstS+ilstH, ilstE, "covr")
	if err != nil || !ok {
		return false
	}
	dataS, dataE, dataH, ok, err := findMP4ChildBoxAt(r, covrS+covrH, covrE, "data")
	if err != nil || !ok {
		return false
	}
	// data box body starts with 8 bytes (type + locale), followed by raw image bytes.
	imgLen := (dataE - (dataS + dataH)) - 8
	// Account for FLAC METADATA_BLOCK_PICTURE header (32 + len("image/png")).
	return imgLen+42 > flacMaxMetadataBlockBytes
}

// MigrateALACToFLAC losslessly converts an existing ALAC .m4a file at path into
// a tagged, MD5-verified .flac file next to it, updates DB via opts.OnCommitted,
// and removes the superseded .m4a only after commit succeeds.
func MigrateALACToFLAC(ctx context.Context, path string, opts ALACToFLACMigrateOptions) (ALACToFLACMigrateResult, error) {
	if err := ctx.Err(); err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	dstPath := stripAudioExt(path) + ".flac"
	if filepath.Clean(dstPath) == filepath.Clean(path) {
		probe, err := ProbeALACToFLAC(path)
		if err != nil {
			return ALACToFLACMigrateResult{}, err
		}
		return ALACToFLACMigrateResult{Status: probe.Status, Reason: probe.Reason, NewPath: path, OldSize: probe.FileSize, NewSize: probe.FileSize}, nil
	}

	// Acquire output locks in canonical lexicographic order to avoid deadlock.
	firstLock, secondLock := path, dstPath
	if secondLock < firstLock {
		firstLock, secondLock = secondLock, firstLock
	}
	releaseFirst, err := processOutputLocks.acquireContext(ctx, firstLock)
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	defer releaseFirst()
	releaseSecond, err := processOutputLocks.acquireContext(ctx, secondLock)
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	defer releaseSecond()

	probe, layout, err := probeALACToFLACWithLayout(path)
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	if probe.Status != ALACToFLACNeedsMigration {
		return ALACToFLACMigrateResult{
			Migrated: false,
			Status:   probe.Status,
			Reason:   probe.Reason,
			NewPath:  path,
			OldSize:  probe.FileSize,
			NewSize:  probe.FileSize,
		}, nil
	}
	// Refuse to clobber an unrelated pre-existing .flac file at dstPath.
	if _, statErr := os.Lstat(dstPath); statErr == nil {
		return ALACToFLACMigrateResult{
			Migrated: false,
			Status:   ALACToFLACUnsupported,
			Reason:   "destination_exists",
			NewPath:  dstPath,
			OldSize:  probe.FileSize,
			NewSize:  probe.FileSize,
		}, nil
	}

	srcStat, err := os.Stat(path)
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	oldSize := srcStat.Size()
	oldMode := srcStat.Mode().Perm()
	oldModTime := srcStat.ModTime()

	if opts.FreeSpaceFn != nil {
		buf := opts.MinFreeSpaceBuffer
		if buf <= 0 {
			buf = defaultFaststartFreeSpaceBuffer
		}
		freeBytes, ferr := opts.FreeSpaceFn(filepath.Dir(dstPath))
		if ferr == nil {
			needed := uint64(oldSize) + uint64(buf)
			if freeBytes < needed {
				return ALACToFLACMigrateResult{}, fmt.Errorf("%w: need %d bytes, available %d bytes", ErrInsufficientDiskSpace, needed, freeBytes)
			}
		}
	}

	tags, cover, catalogSongID, err := readMP4MetadataAsFLAC(path)
	if err != nil {
		return ALACToFLACMigrateResult{}, fmt.Errorf("read source MP4 tags: %w", err)
	}
	songID := firstNonEmpty(opts.SongID, catalogSongID)

	coverMode := opts.CoverMode
	if coverMode == "" {
		coverMode = FLACCoverModeAllJPEG
	}
	coverRefetched := false
	if len(cover) > 0 {
		payload, oversized, _ := encodeFLACPicturePayload(cover)
		unencodable := len(payload) == 0 && !oversized
		switch coverMode {
		case FLACCoverModeNone:
			if oversized {
				return ALACToFLACMigrateResult{}, fmt.Errorf("%w (%d bytes)", ErrOversizedCover, len(cover))
			}
			if unencodable {
				return ALACToFLACMigrateResult{}, fmt.Errorf("unsupported embedded cover format (%d bytes)", len(cover))
			}
		case FLACCoverModeOversized:
			if oversized {
				if fresh, ok := replaceCoverAsJPEG(ctx, cover, songID, opts.RefetchCoverJPEG); ok {
					cover = fresh
					coverRefetched = true
				} else {
					return ALACToFLACMigrateResult{}, fmt.Errorf("%w (%d bytes)", ErrOversizedCover, len(cover))
				}
			} else if unencodable {
				return ALACToFLACMigrateResult{}, fmt.Errorf("unsupported embedded cover format (%d bytes)", len(cover))
			}
		default: // FLACCoverModeAllJPEG
			if !isJPEGBytes(cover) || oversized || unencodable {
				if fresh, ok := replaceCoverAsJPEG(ctx, cover, songID, opts.RefetchCoverJPEG); ok {
					cover = fresh
					coverRefetched = true
				} else if oversized {
					return ALACToFLACMigrateResult{}, fmt.Errorf("%w (%d bytes)", ErrOversizedCover, len(cover))
				} else if unencodable {
					return ALACToFLACMigrateResult{}, fmt.Errorf("unsupported embedded cover format (%d bytes)", len(cover))
				}
			}
		}
	}

	level := opts.CompressionLevel
	if level < 0 {
		level = 5
	}

	tmp, err := os.CreateTemp(filepath.Dir(dstPath), stagingPattern(dstPath))
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	transRes, err := transcodeALACToFLACWithLayout(ctx, path, layout, tmpPath, level, tags, cover)
	if err != nil {
		return ALACToFLACMigrateResult{}, fmt.Errorf("transcode ALAC to FLAC: %w", err)
	}

	// Pre-rename structural verification on staged FLAC.
	si, err := readFLACStreamInfo(tmpPath)
	if err != nil {
		return ALACToFLACMigrateResult{}, fmt.Errorf("verify staged FLAC header: %w", err)
	}
	if si.SampleRate != transRes.SampleRate || si.BitsPerSample != transRes.BitDepth || si.Channels != transRes.Channels || si.TotalSamples != transRes.TotalSamples {
		return ALACToFLACMigrateResult{}, fmt.Errorf("staged FLAC header mismatch: got %+v", si)
	}

	if err := os.Chmod(tmpPath, oldMode); err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	if opts.PreserveModTime {
		_ = os.Chtimes(tmpPath, oldModTime, oldModTime)
	}
	tmpStat, err := os.Stat(tmpPath)
	if err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	newSize := tmpStat.Size()

	if err := ctx.Err(); err != nil {
		return ALACToFLACMigrateResult{}, err
	}
	if err := installFileNoOverwrite(tmpPath, dstPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ALACToFLACMigrateResult{
				Migrated: false,
				Status:   ALACToFLACUnsupported,
				Reason:   "destination_exists",
				NewPath:  dstPath,
				OldSize:  oldSize,
				NewSize:  oldSize,
			}, nil
		}
		return ALACToFLACMigrateResult{}, err
	}
	cleanupTmp = false
	if opts.PreserveModTime {
		_ = os.Chtimes(dstPath, oldModTime, oldModTime)
	}

	if opts.OnCommitted != nil {
		if err := opts.OnCommitted(dstPath, newSize); err != nil {
			// Roll back the new .flac file if DB update failed so the original
			// .m4a and DB stay completely consistent.
			_ = os.Remove(dstPath)
			return ALACToFLACMigrateResult{}, err
		}
	}

	// Source .m4a is removed only after .flac is committed and DB updated.
	_ = os.Remove(path)
	removeStagedFileParts(path)

	return ALACToFLACMigrateResult{
		Migrated:              true,
		Status:                ALACToFLACCompliant,
		NewPath:               dstPath,
		OldSize:               oldSize,
		NewSize:               newSize,
		CoverRefetchedJPEG:    coverRefetched,
		CoverSkippedOversized: transRes.CoverSkippedSize > 0,
	}, nil
}

// installFileNoOverwrite atomically installs tmpPath at dstPath without
// clobbering a concurrent file created at dstPath. Uses os.Link + os.Remove on
// POSIX filesystems; falls back to Lstat+Rename only when the underlying volume
// does not support hardlinks (such as FAT/exFAT/SMB).
func installFileNoOverwrite(tmpPath, dstPath string) error {
	if err := os.Link(tmpPath, dstPath); err == nil {
		_ = os.Remove(tmpPath)
		return nil
	} else if errors.Is(err, os.ErrExist) {
		return os.ErrExist
	} else if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.EXDEV) && !errors.Is(err, syscall.EACCES) {
		return err
	}
	if _, statErr := os.Lstat(dstPath); statErr == nil {
		return os.ErrExist
	}
	return os.Rename(tmpPath, dstPath)
}

// readMP4MetadataAsFLAC reads iTunes/freeform tags, cnID, lyrics, and cover
// artwork from an existing .m4a file and maps them into Vorbis Comment tags.
// Returns an error instead of silently stripping metadata when the container
// cannot be parsed.
func readMP4MetadataAsFLAC(path string) (tags []flacTag, cover []byte, catalogSongID string, err error) {
	f, openErr := os.Open(path)
	if openErr != nil {
		return nil, nil, "", openErr
	}
	defer f.Close()
	stat, statErr := f.Stat()
	if statErr != nil {
		return nil, nil, "", statErr
	}
	mp4Tags, readErr := ammp4.ReadTags(f, stat.Size())
	if readErr != nil {
		return nil, nil, "", readErr
	}
	if mp4Tags.CatalogID > 0 {
		catalogSongID = strconv.FormatInt(mp4Tags.CatalogID, 10)
	}

	add := func(k, v string) {
		if v != "" {
			tags = append(tags, flacTag{Key: k, Value: v})
		}
	}
	addInt := func(k string, n int) {
		if n > 0 {
			tags = append(tags, flacTag{Key: k, Value: strconv.Itoa(n)})
		}
	}

	add("TITLE", mp4Tags.Title)
	add("ARTIST", mp4Tags.Artist)
	add("ALBUM", mp4Tags.Album)
	add("ALBUMARTIST", mp4Tags.AlbumArtist)
	add("COMPOSER", mp4Tags.Composer)
	add("GENRE", mp4Tags.Genre)
	addInt("TRACKNUMBER", mp4Tags.TrackNumber)
	addInt("TRACKTOTAL", mp4Tags.TrackTotal)
	addInt("DISCNUMBER", mp4Tags.DiscNumber)
	addInt("DISCTOTAL", mp4Tags.DiscTotal)
	add("DATE", mp4Tags.Date)
	add("COPYRIGHT", mp4Tags.Copyright)
	add("PUBLISHER", mp4Tags.Publisher)
	add("TITLESORT", mp4Tags.TitleSort)
	add("ARTISTSORT", mp4Tags.ArtistSort)
	add("ALBUMSORT", mp4Tags.AlbumSort)
	add("ALBUMARTISTSORT", mp4Tags.AlbumArtistSort)
	add("COMPOSERSORT", mp4Tags.ComposerSort)

	switch mp4Tags.Advisory {
	case ammp4.AdvisoryExplicit:
		add("ITUNESADVISORY", "1")
	case ammp4.AdvisoryClean:
		add("ITUNESADVISORY", "2")
	}
	if mp4Tags.AlbumID > 0 {
		add("ITUNESALBUMID", strconv.FormatInt(mp4Tags.AlbumID, 10))
	}
	if mp4Tags.ArtistID > 0 {
		add("ITUNESARTISTID", strconv.FormatInt(mp4Tags.ArtistID, 10))
	}
	add("ITUNESCATALOGID", catalogSongID)
	if mp4Tags.Compilation {
		add("COMPILATION", "1")
	}

	// Deterministic order for custom freeform atoms (PERFORMER, ISRC, LABEL,
	// UPC, RELEASETIME, multi-value ARTISTS / ALBUMARTISTS, etc.).
	customKeySet := make(map[string]struct{}, len(mp4Tags.Custom)+len(mp4Tags.MultiCustom))
	for k := range mp4Tags.Custom {
		customKeySet[k] = struct{}{}
	}
	for k := range mp4Tags.MultiCustom {
		customKeySet[k] = struct{}{}
	}
	customKeys := make([]string, 0, len(customKeySet))
	for k := range customKeySet {
		customKeys = append(customKeys, k)
	}
	sort.Strings(customKeys)
	for _, k := range customKeys {
		vorbisKey, ok := mapMP4CustomKeyToVorbis(k)
		if !ok {
			continue
		}
		if (vorbisKey == "PUBLISHER" && mp4Tags.Publisher != "") ||
			(vorbisKey == "LYRICS" && mp4Tags.Lyrics != "") ||
			(vorbisKey == "COMPILATION" && mp4Tags.Compilation) {
			continue
		}
		if multi := mp4Tags.MultiCustom[k]; len(multi) > 0 {
			var seen map[string]struct{}
			if vorbisKey == flacALACBrokenKey {
				seen = make(map[string]struct{}, len(multi))
			}
			for _, v := range multi {
				if seen != nil {
					if _, dup := seen[v]; dup {
						continue
					}
					seen[v] = struct{}{}
				}
				add(vorbisKey, v)
			}
		} else if v := mp4Tags.Custom[k]; v != "" {
			add(vorbisKey, v)
		}
	}
	add("LYRICS", mp4Tags.Lyrics)

	if len(mp4Tags.Pictures) > 0 && len(mp4Tags.Pictures[0].Data) > 0 {
		cover = mp4Tags.Pictures[0].Data
	}
	return tags, cover, catalogSongID, nil
}

func mapMP4CustomKeyToVorbis(key string) (string, bool) {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return "", false
	}
	// Drop Apple-MP4-only container/internal freeform atoms that have no
	// meaning in FLAC Vorbis Comments.
	switch upper {
	case "ITUNSMPB", "ITUNNORM", "ITUNMOVI", "ITUNEXTC", "ITUNPGAP":
		return "", false
	case "MUSICBRAINZ TRACK ID":
		return "MUSICBRAINZ_TRACKID", true
	case "MUSICBRAINZ ALBUM ID":
		return "MUSICBRAINZ_ALBUMID", true
	case "MUSICBRAINZ ARTIST ID":
		return "MUSICBRAINZ_ARTISTID", true
	case "MUSICBRAINZ ALBUM ARTIST ID":
		return "MUSICBRAINZ_ALBUMARTISTID", true
	case "MUSICBRAINZ RELEASE GROUP ID":
		return "MUSICBRAINZ_RELEASEGROUPID", true
	case "MUSICBRAINZ RELEASE TRACK ID":
		return "MUSICBRAINZ_RELEASETRACKID", true
	}
	if !isValidVorbisCommentFieldName(upper) {
		return "", false
	}
	return upper, true
}

func isJPEGBytes(data []byte) bool {
	return len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF
}

// flattenImageOpaque composites images with transparency onto an opaque white
// background so JPEG encoding does not turn transparent regions black.
func flattenImageOpaque(img image.Image) image.Image {
	if o, ok := img.(interface{ Opaque() bool }); ok && o.Opaque() {
		return img
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	return dst
}

// replaceCoverAsJPEG obtains a compact, decodable JPEG replacement for an
// embedded cover: first preferring Apple Music's native JPEG via refetchFn when
// songID is known, and falling back to local Go image transcoding (e.g. PNG -> JPEG q92).
func replaceCoverAsJPEG(ctx context.Context, src []byte, songID string, refetchFn func(ctx context.Context, songID string) ([]byte, error)) ([]byte, bool) {
	if refetchFn != nil && songID != "" {
		if freshJPEG, err := refetchFn(ctx, songID); err == nil && isJPEGBytes(freshJPEG) {
			if _, decErr := jpeg.DecodeConfig(bytes.NewReader(freshJPEG)); decErr == nil {
				if payload, stillOversized, encErr := encodeFLACPicturePayload(freshJPEG); encErr == nil && !stillOversized && len(payload) > 0 {
					return freshJPEG, true
				}
			}
		}
	}
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, false
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, flattenImageOpaque(img), &jpeg.Options{Quality: 92}); err != nil {
		return nil, false
	}
	out := buf.Bytes()
	if len(out) == 0 {
		return nil, false
	}
	if payload, stillOversized, encErr := encodeFLACPicturePayload(out); encErr != nil || stillOversized || len(payload) == 0 {
		return nil, false
	}
	return out, true
}
