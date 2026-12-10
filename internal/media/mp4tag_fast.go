package media

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"

	"amdl/internal/limits"
	"github.com/zhaarey/go-mp4tag"
)

// topLevelMP4Box is the small amount of ISO BMFF structure needed to decide
// whether metadata can be rewritten without copying the media payload.
type topLevelMP4Box struct {
	typ        string
	start      int64
	size       int64
	headerSize int64
	// extendsToEOF records the ISO BMFF size==0 encoding. The resolved size
	// above is still useful for structural checks, but go-mp4tag treats the raw
	// zero as a zero-byte box and recursively seeks back to the same offset.
	// Keep the original encoding so we can fail closed instead of invoking that
	// parser on an unsafe source layout.
	extendsToEOF bool
}

var errInvalidTopLevelMP4 = errors.New("invalid top-level MP4 box layout")

var errUnsupportedMP4TagLayout = errors.New("MP4 box layout is unsupported by metadata writer")

// writeMP4Tags keeps go-mp4tag as the single implementation of the iTunes tag
// format, but avoids its whole-file temporary copy for the layout emitted by
// our ffmpeg flatten step. Unusual MP4 layouts retain the library's original,
// fully compatible rewrite path. Any existing cnID atom on path is preserved.
func writeMP4Tags(path string, tags *mp4tag.MP4Tags) error {
	return writeMP4TagsWithCatalogID(path, tags, 0)
}

// multiValueArtistCustomKeys are replaced (rather than appended to) during a
// full writeMetadata pass so re-tagging a file that already holds ARTISTS or
// ALBUMARTISTS never duplicates tail values or leaves stale entries behind.
var multiValueArtistCustomKeys = []string{"ARTISTS", "ALBUMARTISTS"}

// writeMP4MetadataWithCatalogIDContext is writeMP4TagsWithCatalogID for a full
// metadata write: it replaces any pre-existing ARTISTS/ALBUMARTISTS freeform
// atoms while preserving unrelated custom atoms and any existing cnID atom.
func writeMP4MetadataWithCatalogIDContext(ctx context.Context, path string, tags *mp4tag.MP4Tags, catalogID int32) error {
	return writeMP4TagsWithOptionsContext(ctx, path, tags, catalogID, multiValueArtistCustomKeys)
}

// writeMP4TagsWithCatalogID writes tags and, when catalogID > 0 (or an existing
// cnID atom is already on path when catalogID <= 0), writes or preserves the
// iTunes cnID catalog track ID atom inside moov.udta.meta.ilst. go-mp4tag
// rebuilds ilst from its known struct fields and drops unknown atoms such as
// cnID, so preserving the raw cnID atom here keeps both 32-bit and 64-bit IDs
// across initial tagging and lyrics rewrites without loading large moov boxes.
func writeMP4TagsWithCatalogID(path string, tags *mp4tag.MP4Tags, catalogID int32) error {
	return writeMP4TagsWithOptions(path, tags, catalogID, nil)
}

func writeMP4TagsWithOptions(path string, tags *mp4tag.MP4Tags, catalogID int32, replaceCustomKeys []string) error {
	return writeMP4TagsWithOptionsContext(context.Background(), path, tags, catalogID, replaceCustomKeys)
}

func writeMP4TagsWithOptionsContext(ctx context.Context, path string, tags *mp4tag.MP4Tags, catalogID int32, replaceCustomKeys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var cnIDAtom []byte
	if catalogID > 0 {
		cnIDAtom = encodeCatalogIDAtom(catalogID)
	} else {
		cnIDAtom = readMP4CatalogIDAtom(path)
	}
	mode, err := writeMP4TagsFastMode(ctx, path, tags, cnIDAtom, replaceCustomKeys, nil, "")
	if err != nil {
		return err
	}
	if mode != mp4TagModeUnsupported {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return writeMP4TagsLegacyWithOptions(path, tags, cnIDAtom, replaceCustomKeys)
}

func writeMP4TagsLegacy(path string, tags *mp4tag.MP4Tags) error {
	return writeMP4TagsLegacyWithOptions(path, tags, nil, nil)
}

// mp4tagBaseLocks serializes go-mp4tag writes that share the same basename:
// upstream go-mp4tag stages its temporary file in os.TempDir() as
// "<basename>_tmp_<unix_ms>", so concurrent writes to different directories
// with identical filenames (for example "01. Intro.m4a") collide within the
// same millisecond.
var mp4tagBaseLocks struct {
	mu      sync.Mutex
	entries map[string]*outputLockEntry
}

func lockMP4TagBasename(path string) func() {
	key := filepath.Base(path)
	mp4tagBaseLocks.mu.Lock()
	if mp4tagBaseLocks.entries == nil {
		mp4tagBaseLocks.entries = make(map[string]*outputLockEntry)
	}
	entry := mp4tagBaseLocks.entries[key]
	if entry == nil {
		entry = &outputLockEntry{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		mp4tagBaseLocks.entries[key] = entry
	}
	entry.refs++
	mp4tagBaseLocks.mu.Unlock()

	<-entry.token
	return func() {
		entry.token <- struct{}{}
		mp4tagBaseLocks.mu.Lock()
		entry.refs--
		if entry.refs == 0 && mp4tagBaseLocks.entries[key] == entry {
			delete(mp4tagBaseLocks.entries, key)
		}
		mp4tagBaseLocks.mu.Unlock()
	}
}

func writeMP4TagsLegacyWithOptions(path string, tags *mp4tag.MP4Tags, cnIDAtom []byte, replaceCustomKeys []string) error {
	unlock := lockMP4TagBasename(path)
	defer unlock()
	track, err := mp4tag.Open(path)
	if err != nil {
		return err
	}
	writeTags := tags
	var delStrings []string
	if len(replaceCustomKeys) > 0 {
		existing, readErr := track.Read()
		if readErr == nil && existing != nil && hasAnyCustomKey(existing, replaceCustomKeys) {
			cloned := *tags
			cloned.Custom = make(map[string]string, len(existing.Custom)+len(tags.Custom))
			for k, v := range existing.Custom {
				cloned.Custom[k] = v
			}
			cloned.OtherCustom = make(map[string][]string, len(existing.OtherCustom)+len(tags.OtherCustom))
			for k, v := range existing.OtherCustom {
				cloned.OtherCustom[k] = append([]string(nil), v...)
			}
			for _, key := range replaceCustomKeys {
				delete(cloned.Custom, key)
				delete(cloned.OtherCustom, key)
			}
			for k, v := range tags.Custom {
				if v != "" {
					cloned.Custom[k] = v
				}
			}
			for k, v := range tags.OtherCustom {
				if len(v) > 0 {
					cloned.OtherCustom[k] = append([]string(nil), v...)
				}
			}
			writeTags = &cloned
			delStrings = []string{"allcustom", "allothercustom"}
		}
	}
	writeErr := track.Write(writeTags, delStrings)
	closeErr := track.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if len(cnIDAtom) == 0 {
		return nil
	}
	return injectMP4CatalogIDAtomFile(path, cnIDAtom)
}

func hasAnyCustomKey(tags *mp4tag.MP4Tags, keys []string) bool {
	for _, key := range keys {
		if _, ok := tags.Custom[key]; ok {
			return true
		}
		if _, ok := tags.OtherCustom[key]; ok {
			return true
		}
	}
	return false
}

type mp4TagWriteMode int

const (
	mp4TagModeUnsupported mp4TagWriteMode = iota
	mp4TagModeInPlaceHead
	mp4TagModeStreamFaststart
)

var zeroPadBuf [32 << 10]byte

func writeZeroBytes(w io.Writer, n int64) error {
	for n > 0 {
		step := min(n, int64(len(zeroPadBuf)))
		if _, err := w.Write(zeroPadBuf[:step]); err != nil {
			return err
		}
		n -= step
	}
	return nil
}

// writeMP4TagsFast rewrites MP4 metadata to produce Apple/ecosystem faststart
// layout (ftyp → moov → free → mdat):
//
//   - In-place zero-copy head fast path: when the target is not a symlink,
//     already has ftyp → moov → [free...] → mdat, and the newly tagged moov
//     fits inside oldMoov + adjacentFree with either 0 or >= 8 bytes remaining,
//     the leading [moov][free] header (and zero padding up to 4 MiB) is written
//     in a single WriteAt call with best-effort rollback on write failure; mdat
//     is never read or copied and stco/co64 offsets stay untouched.
//   - Pure-Go single-pass streaming faststart fallback: when the head slot
//     overflows, leaves an illegal 1-7 byte gap, the target is a symlink, or
//     the input is tail-moov (including > 4 GiB extended mdat and co64), it
//     streams ftyp → moov(patched stco/co64) → free(16 KiB) → mdat atomically
//     in one pass into a stagingPattern temp file without touching go-mp4tag's
//     legacy /tmp whole-file writer.
//
// go-mp4tag's iTunes tag serialization is reused via a tiny disposable metadata
// shell (ftyp + 8-byte empty mdat + moov). Because the shell's mdat precedes
// ilst, go-mp4tag never modifies stco.
func writeMP4TagsFastWithCatalogIDAtom(path string, tags *mp4tag.MP4Tags, cnIDAtom []byte) (used bool, err error) {
	mode, err := writeMP4TagsFastMode(context.Background(), path, tags, cnIDAtom, nil, nil, "")
	return mode != mp4TagModeUnsupported, err
}

const maxSingleWriteHeadSlotBytes = 4 << 20

func writeMP4TagsFastMode(ctx context.Context, path string, tags *mp4tag.MP4Tags, cnIDAtom []byte, replaceCustomKeys []string, streamLimit *limits.Semaphore, tempDir string) (mode mp4TagWriteMode, err error) {
	if err := ctx.Err(); err != nil {
		return mp4TagModeUnsupported, err
	}
	// Never overwrite through a file-level symlink: outputLockTable keys on
	// the directory entry (not the symlink target), so symlink paths must take
	// the atomic streaming rename path that replaces the directory entry.
	lstat, lstatErr := os.Lstat(path)
	if lstatErr != nil {
		return mp4TagModeUnsupported, lstatErr
	}
	isSymlink := lstat.Mode()&os.ModeSymlink != 0

	openFlags := os.O_RDWR
	if isSymlink {
		openFlags = os.O_RDONLY
	}
	source, err := os.OpenFile(path, openFlags, 0)
	if err != nil {
		return mp4TagModeUnsupported, err
	}
	sourceClosed := false
	defer func() {
		if sourceClosed {
			return
		}
		// Some filesystems report delayed writeback failures only when the file
		// is closed. Do not let a successfully written moov proceed when Close
		// says the file was not committed.
		if closeErr := source.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()

	stat, err := source.Stat()
	if err != nil {
		return mp4TagModeUnsupported, err
	}
	boxes, err := readTopLevelMP4Boxes(source, stat.Size())
	if err != nil {
		if errors.Is(err, errInvalidTopLevelMP4) {
			return mp4TagModeUnsupported, nil
		}
		return mp4TagModeUnsupported, err
	}

	layout, err := analyzeProgressiveMP4Layout(boxes)
	if err != nil {
		return mp4TagModeUnsupported, err
	}
	if !layout.eligible {
		if err := rejectUnsafeLegacyTopLevelBoxes(boxes); err != nil {
			return mp4TagModeUnsupported, err
		}
		return mp4TagModeUnsupported, nil
	}

	ftypBytes := make([]byte, layout.ftyp.size)
	if _, err = io.ReadFull(io.NewSectionReader(source, layout.ftyp.start, layout.ftyp.size), ftypBytes); err != nil {
		return mp4TagModeUnsupported, err
	}
	origMoovBytes := make([]byte, layout.moov.size)
	if _, err = io.ReadFull(io.NewSectionReader(source, layout.moov.start, layout.moov.size), origMoovBytes); err != nil {
		return mp4TagModeUnsupported, err
	}

	shellDir := tempDir
	if shellDir == "" {
		shellDir = filepath.Dir(path)
	}
	newMoovBytes, formatErr, err := tagMoovViaShell(shellDir, ftypBytes, origMoovBytes, tags, cnIDAtom, replaceCustomKeys)
	if err != nil {
		return mp4TagModeUnsupported, err
	}
	if formatErr {
		if err := rejectUnsafeLegacyTopLevelBoxes(boxes); err != nil {
			return mp4TagModeUnsupported, err
		}
		return mp4TagModeUnsupported, nil
	}
	if err = ctx.Err(); err != nil {
		return mp4TagModeUnsupported, err
	}

	// Fast path 1: head-moov with adjacent free padding where newMoov fits
	// with 0 or >= 8 bytes left (and target is not a symlink). Zero mdat reads,
	// zero mdat copies, unchanged stco/co64.
	if !isSymlink && layout.isHeadSlot {
		slotSize := layout.headSlotEnd - layout.moov.start
		rem := slotSize - int64(len(newMoovBytes))
		if rem == 0 || (rem >= minMP4FreeBoxBytes && rem <= math.MaxUint32) {
			if err = writeHeadSlotInPlace(source, layout, boxes, origMoovBytes, newMoovBytes, rem); err != nil {
				return mp4TagModeInPlaceHead, err
			}
			sourceClosed = true
			if err = source.Close(); err != nil {
				return mp4TagModeInPlaceHead, err
			}
			return mp4TagModeInPlaceHead, nil
		}
	}

	// Fast path 2: pure-Go single-pass streaming faststart remux
	// (ftyp → moov(patched stco/co64) → free(16 KiB) → kept boxes).
	if streamLimit != nil {
		release, acqErr := streamLimit.Acquire(ctx)
		if acqErr != nil {
			return mp4TagModeUnsupported, acqErr
		}
		defer release()
	}
	if err = ctx.Err(); err != nil {
		return mp4TagModeUnsupported, err
	}
	keptBoxes := keptBoxesForFaststart(boxes)
	patchedMoov, err := remapMoovChunkOffsetsForFaststart(newMoovBytes, layout.ftyp.size, faststartFreePaddingBytes, keptBoxes)
	if err != nil {
		return mp4TagModeUnsupported, err
	}

	// Stage beside path using AMDL's standard "<name>.<digits>.part" pattern so
	// both CleanupStaleTemp (when path is TempDir/flat-*.m4a) and
	// removeStagedParts/removeStagedFileParts (when path is in the music
	// library) sweep any crash-leftover partial file automatically.
	tmp, err := os.CreateTemp(filepath.Dir(path), stagingPattern(path))
	if err != nil {
		return mp4TagModeUnsupported, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	bw := bufio.NewWriterSize(tmp, progressiveMuxWriteBufSize)
	if _, err = bw.Write(ftypBytes); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	if _, err = bw.Write(patchedMoov); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	var freeHdr [8]byte
	binary.BigEndian.PutUint32(freeHdr[0:4], faststartFreePaddingBytes)
	copy(freeHdr[4:8], "free")
	if _, err = bw.Write(freeHdr[:]); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	if err = writeZeroBytes(bw, faststartFreePaddingBytes-minMP4FreeBoxBytes); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	copyBuf := make([]byte, progressiveMuxWriteBufSize)
	for _, b := range keptBoxes {
		if _, err = copyWithContext(ctx, bw, io.NewSectionReader(source, b.start, b.size), copyBuf); err != nil {
			_ = tmp.Close()
			return mp4TagModeUnsupported, err
		}
	}
	if err = bw.Flush(); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	if err = tmp.Chmod(stat.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return mp4TagModeUnsupported, err
	}
	if err = tmp.Close(); err != nil {
		return mp4TagModeUnsupported, err
	}
	if err = ctx.Err(); err != nil {
		return mp4TagModeUnsupported, err
	}

	// Close source before rename so Windows can replace path atomically.
	sourceClosed = true
	if err = source.Close(); err != nil {
		return mp4TagModeUnsupported, err
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return mp4TagModeUnsupported, err
	}
	cleanupTmp = false
	return mp4TagModeStreamFaststart, nil
}

// rejectUnsafeLegacyTopLevelBoxes blocks fallback to go-mp4tag's legacy parser
// whenever any top-level box uses size==0 (extendsToEOF, which triggers an
// infinite readBoxes stack overflow in go-mp4tag) or size==1 (64-bit extended
// header, which go-mp4tag misparses as a 1-byte box).
func rejectUnsafeLegacyTopLevelBoxes(boxes []topLevelMP4Box) error {
	for _, box := range boxes {
		if box.extendsToEOF || box.headerSize != 8 {
			return fmt.Errorf("%w: top-level %s uses a non-32-bit size", errUnsupportedMP4TagLayout, box.typ)
		}
	}
	return nil
}

func encodeTopLevelBoxHeader(b topLevelMP4Box) []byte {
	if b.headerSize == 16 {
		var hdr [16]byte
		binary.BigEndian.PutUint32(hdr[0:4], 1)
		copy(hdr[4:8], b.typ)
		binary.BigEndian.PutUint64(hdr[8:16], uint64(b.size))
		return hdr[:]
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(b.size))
	copy(hdr[4:8], b.typ)
	return hdr[:]
}

// writeHeadSlotInPlace overwrites [moov][free...] at layout.moov.start in one
// contiguous WriteAt (including trailing zeros up to maxSingleWriteHeadSlotBytes)
// so newMoov and the new free header never land across separate syscalls. If
// the write fails, it performs a best-effort rollback of origMoovBytes and the
// original adjacent free box headers so a transient I/O error leaves the top-
// level box structure intact.
func writeHeadSlotInPlace(source *os.File, layout progressiveMP4Layout, boxes []topLevelMP4Box, origMoovBytes, newMoovBytes []byte, rem int64) error {
	slotSize := layout.headSlotEnd - layout.moov.start
	rollback := func() {
		_, _ = source.WriteAt(origMoovBytes, layout.moov.start)
		for i := layout.moovIdx + 1; i < len(boxes); i++ {
			b := boxes[i]
			if b.start >= layout.headSlotEnd {
				break
			}
			_, _ = source.WriteAt(encodeTopLevelBoxHeader(b), b.start)
		}
	}

	if rem == 0 {
		if _, err := source.WriteAt(newMoovBytes, layout.moov.start); err != nil {
			rollback()
			return err
		}
		return nil
	}

	if slotSize <= maxSingleWriteHeadSlotBytes {
		slotBuf := make([]byte, slotSize)
		copy(slotBuf, newMoovBytes)
		freeOff := len(newMoovBytes)
		binary.BigEndian.PutUint32(slotBuf[freeOff:freeOff+4], uint32(rem))
		copy(slotBuf[freeOff+4:freeOff+8], "free")
		if _, err := source.WriteAt(slotBuf, layout.moov.start); err != nil {
			rollback()
			return err
		}
		return nil
	}

	headBuf := make([]byte, len(newMoovBytes)+minMP4FreeBoxBytes)
	copy(headBuf, newMoovBytes)
	binary.BigEndian.PutUint32(headBuf[len(newMoovBytes):len(newMoovBytes)+4], uint32(rem))
	copy(headBuf[len(newMoovBytes)+4:len(newMoovBytes)+8], "free")
	if _, err := source.WriteAt(headBuf, layout.moov.start); err != nil {
		rollback()
		return err
	}
	zeroOff := layout.moov.start + int64(len(headBuf))
	if _, err := source.Seek(zeroOff, io.SeekStart); err != nil {
		return err
	}
	return writeZeroBytes(source, rem-minMP4FreeBoxBytes)
}

func copyWithContext(ctx context.Context, dst io.Writer, src io.Reader, buf []byte) (int64, error) {
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		nr, rerr := src.Read(buf)
		if nr > 0 {
			if err := ctx.Err(); err != nil {
				return written, err
			}
			nw, werr := dst.Write(buf[:nr])
			if nw > 0 {
				written += int64(nw)
			}
			if werr != nil {
				return written, werr
			}
			if nr != nw {
				return written, io.ErrShortWrite
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return written, nil
			}
			return written, rerr
		}
	}
}

type progressiveMP4Layout struct {
	eligible    bool
	ftyp        topLevelMP4Box
	moov        topLevelMP4Box
	moovIdx     int
	isHeadSlot  bool
	headSlotEnd int64
}

func analyzeProgressiveMP4Layout(boxes []topLevelMP4Box) (progressiveMP4Layout, error) {
	var (
		ftyp      topLevelMP4Box
		moov      topLevelMP4Box
		ftypCount int
		moovCount int
		moovIdx   int
		mdatCount int
		moofCount int
	)
	for i, box := range boxes {
		switch box.typ {
		case "ftyp":
			ftyp, ftypCount = box, ftypCount+1
		case "moov":
			moov, moovCount, moovIdx = box, moovCount+1, i
		case "mdat":
			mdatCount++
		case "moof":
			moofCount++
		}
	}
	if moofCount > 0 || ftypCount != 1 || moovCount != 1 || mdatCount == 0 || ftyp.start != 0 {
		return progressiveMP4Layout{}, nil
	}
	// ftyp and moov must have standard 32-bit headers for go-mp4tag and fast
	// header patching. mdat may use a 64-bit extended header (> 4 GiB) or
	// extendsToEOF.
	if ftyp.extendsToEOF || ftyp.headerSize != 8 {
		return progressiveMP4Layout{}, fmt.Errorf("%w: top-level ftyp uses a non-32-bit size", errUnsupportedMP4TagLayout)
	}
	if moov.extendsToEOF || moov.headerSize != 8 {
		return progressiveMP4Layout{}, fmt.Errorf("%w: top-level moov uses a non-32-bit size", errUnsupportedMP4TagLayout)
	}
	out := progressiveMP4Layout{
		eligible: true,
		ftyp:     ftyp,
		moov:     moov,
		moovIdx:  moovIdx,
	}
	if moovIdx == 1 {
		allMdatAfter := true
		for _, box := range boxes {
			if box.typ == "mdat" && box.start < moov.start+moov.size {
				allMdatAfter = false
				break
			}
		}
		if allMdatAfter {
			out.isHeadSlot = true
			end := moov.start + moov.size
			for i := moovIdx + 1; i < len(boxes); i++ {
				b := boxes[i]
				if (b.typ == "free" || b.typ == "skip") && !b.extendsToEOF {
					end = b.start + b.size
					continue
				}
				break
			}
			out.headSlotEnd = end
		}
	}
	return out, nil
}

// keptBoxesForFaststart returns the non-ftyp, non-moov top-level boxes in their
// original relative order, stripping leading free/skip padding before the first
// mdat (such as an overflowed head reservation or pre-mdat 8-byte placeholder).
func keptBoxesForFaststart(boxes []topLevelMP4Box) []topLevelMP4Box {
	firstMdat := -1
	for i, b := range boxes {
		if b.typ == "mdat" {
			firstMdat = i
			break
		}
	}
	kept := make([]topLevelMP4Box, 0, len(boxes))
	for i, b := range boxes {
		if b.typ == "ftyp" || b.typ == "moov" {
			continue
		}
		if (b.typ == "free" || b.typ == "skip") && (firstMdat < 0 || i < firstMdat) {
			continue
		}
		kept = append(kept, b)
	}
	return kept
}

// tagMoovViaShell runs go-mp4tag against a minimal disposable shell file
// (ftyp + empty 8-byte mdat + moov) and returns the newly tagged moov bytes
// with cnIDAtom injected. When origMoov uses co64 instead of stco (which
// go-mp4tag's checkBoxes rejects), a synthetic dummy stco track is used inside
// the shell and the resulting udta box is spliced back into origMoov so co64
// and all track tables remain untouched.
func tagMoovViaShell(dir string, ftypBytes, origMoovBytes []byte, tags *mp4tag.MP4Tags, cnIDAtom []byte, replaceCustomKeys []string) (taggedMoov []byte, formatErr bool, err error) {
	useDummyTrack := !moovHas32BitSTCO(origMoovBytes)
	shellMoov := origMoovBytes
	if useDummyTrack {
		shellMoov, err = buildDummySTCOShellMoov(origMoovBytes)
		if err != nil {
			return nil, false, err
		}
	}

	shell, err := os.CreateTemp(dir, ".mp4tag-shell-*")
	if err != nil {
		return nil, false, err
	}
	shellPath := shell.Name()
	defer os.Remove(shellPath)

	if _, err = shell.Write(ftypBytes); err != nil {
		_ = shell.Close()
		return nil, false, err
	}
	// Placing an empty 8-byte mdat before moov keeps mdat.StartOffset <
	// ilstStartOffset inside go-mp4tag, so it never rewrites stco.
	if _, err = shell.Write([]byte{0, 0, 0, 8, 'm', 'd', 'a', 't'}); err != nil {
		_ = shell.Close()
		return nil, false, err
	}
	if _, err = shell.Write(shellMoov); err != nil {
		_ = shell.Close()
		return nil, false, err
	}
	if err = shell.Close(); err != nil {
		return nil, false, err
	}

	if err = writeMP4TagsLegacyWithOptions(shellPath, tags, nil, replaceCustomKeys); err != nil {
		if isMP4TagFormatError(err) {
			return nil, true, nil
		}
		return nil, false, err
	}

	taggedShell, err := os.Open(shellPath)
	if err != nil {
		return nil, false, err
	}
	defer taggedShell.Close()
	taggedStat, err := taggedShell.Stat()
	if err != nil {
		return nil, false, err
	}
	taggedBoxes, err := readTopLevelMP4Boxes(taggedShell, taggedStat.Size())
	if err != nil {
		return nil, false, fmt.Errorf("parse tagged metadata shell: %w", err)
	}
	_, shellMoovBox, ok := metadataTailLayout(taggedBoxes, taggedStat.Size())
	if !ok {
		return nil, false, errors.New("go-mp4tag produced an invalid metadata shell layout")
	}
	shellMoovBytes := make([]byte, shellMoovBox.size)
	if _, err = io.ReadFull(io.NewSectionReader(taggedShell, shellMoovBox.start, shellMoovBox.size), shellMoovBytes); err != nil {
		return nil, false, err
	}

	outMoov := shellMoovBytes
	if useDummyTrack {
		udtaStart, udtaEnd, _, found, findErr := findMP4ChildBox(shellMoovBytes, 8, len(shellMoovBytes), "udta")
		if findErr != nil || !found {
			return nil, false, errors.New("go-mp4tag shell moov missing udta")
		}
		outMoov, err = replaceMoovUdtaBox(origMoovBytes, shellMoovBytes[udtaStart:udtaEnd])
		if err != nil {
			return nil, false, err
		}
	}

	if len(cnIDAtom) > 0 {
		outMoov, _, err = injectMP4CatalogIDAtom(outMoov, cnIDAtom)
		if err != nil {
			return nil, false, err
		}
	}
	return outMoov, false, nil
}

func moovHas32BitSTCO(moov []byte) bool {
	if len(moov) < 8 {
		return false
	}
	for off := 8; off < len(moov); {
		typ, trakEnd, trakHdr, err := nextMP4Box(moov, off, len(moov))
		if err != nil {
			return false
		}
		if typ == "trak" {
			mdiaS, mdiaE, mdiaH, ok, err := findMP4ChildBox(moov, off+trakHdr, trakEnd, "mdia")
			if err == nil && ok {
				minfS, minfE, minfH, ok, err := findMP4ChildBox(moov, mdiaS+mdiaH, mdiaE, "minf")
				if err == nil && ok {
					stblS, stblE, stblH, ok, err := findMP4ChildBox(moov, minfS+minfH, minfE, "stbl")
					if err == nil && ok {
						_, _, _, hasSTCO, err := findMP4ChildBox(moov, stblS+stblH, stblE, "stco")
						if err == nil && hasSTCO {
							return true
						}
					}
				}
			}
		}
		off = trakEnd
	}
	return false
}

func makeRawMP4Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func buildDummySTCOShellMoov(origMoov []byte) ([]byte, error) {
	udtaStart, udtaEnd, _, found, err := findMP4ChildBox(origMoov, 8, len(origMoov), "udta")
	if err != nil {
		return nil, err
	}
	var udtaBytes []byte
	if found {
		udtaBytes = origMoov[udtaStart:udtaEnd]
	} else {
		var buf bytes.Buffer
		if err := newMetadataUdtaBox().Encode(&buf); err != nil {
			return nil, err
		}
		udtaBytes = buf.Bytes()
	}
	// Minimal stco (0 entries) inside trak/mdia/minf/stbl so go-mp4tag's
	// checkBoxes passes when the real moov uses co64.
	stco := makeRawMP4Box("stco", make([]byte, 8))
	stbl := makeRawMP4Box("stbl", stco)
	minf := makeRawMP4Box("minf", stbl)
	mdia := makeRawMP4Box("mdia", minf)
	trak := makeRawMP4Box("trak", mdia)
	payload := make([]byte, 0, len(trak)+len(udtaBytes))
	payload = append(payload, trak...)
	payload = append(payload, udtaBytes...)
	return makeRawMP4Box("moov", payload), nil
}

func replaceMoovUdtaBox(origMoov, newUdta []byte) ([]byte, error) {
	if len(origMoov) < 8 {
		return nil, errInvalidTopLevelMP4
	}
	udtaStart, udtaEnd, _, found, err := findMP4ChildBox(origMoov, 8, len(origMoov), "udta")
	if err != nil {
		return nil, err
	}
	var out []byte
	if found {
		out = make([]byte, 0, len(origMoov)-(udtaEnd-udtaStart)+len(newUdta))
		out = append(out, origMoov[:udtaStart]...)
		out = append(out, newUdta...)
		out = append(out, origMoov[udtaEnd:]...)
	} else {
		out = make([]byte, 0, len(origMoov)+len(newUdta))
		out = append(out, origMoov...)
		out = append(out, newUdta...)
	}
	if len(out) > math.MaxUint32 {
		return nil, fmt.Errorf("mp4 moov size overflow after udta splice")
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

type boxOffsetSpan struct {
	oldStart int64
	oldEnd   int64
	newStart int64
}

// remapMoovChunkOffsetsForFaststart shifts every track's stco/co64 chunk
// offsets from the source file's box positions to their new positions in
// [ftyp][moov][free(freePadding)][keptBoxes...]. It automatically upgrades
// stco → co64 when any offset crosses 0xFFFFFFFF and downgrades co64 → stco
// when all offsets fit in 32 bits, iterating to a fixed point when box sizes
// change.
func remapMoovChunkOffsetsForFaststart(origMoov []byte, ftypSize, freePadding int64, keptBoxes []topLevelMP4Box) ([]byte, error) {
	assumedMoovLen := int64(len(origMoov))
	maxIters := max(8, countChunkOffsetTables(origMoov)+4)
	for iter := 0; iter < maxIters; iter++ {
		spans := make([]boxOffsetSpan, len(keptBoxes))
		cursor := ftypSize + assumedMoovLen + freePadding
		for i, b := range keptBoxes {
			spans[i] = boxOffsetSpan{
				oldStart: b.start,
				oldEnd:   b.start + b.size,
				newStart: cursor,
			}
			cursor += b.size
		}
		rebuilt, err := rebuildMoovWithRemappedOffsets(origMoov, spans)
		if err != nil {
			return nil, err
		}
		if int64(len(rebuilt)) == assumedMoovLen {
			return rebuilt, nil
		}
		assumedMoovLen = int64(len(rebuilt))
	}
	return nil, errors.New("mp4: chunk offset table failed to converge during faststart remux")
}

func countChunkOffsetTables(box []byte) int {
	if len(box) < 8 {
		return 0
	}
	count := 0
	var walk func(buf []byte, start, end int)
	walk = func(buf []byte, start, end int) {
		for off := start; off < end; {
			typ, childEnd, hdr, err := nextMP4Box(buf, off, end)
			if err != nil {
				return
			}
			switch typ {
			case "stco", "co64":
				count++
			case "trak", "mdia", "minf", "stbl":
				walk(buf, off+hdr, childEnd)
			}
			off = childEnd
		}
	}
	walk(box, 8, len(box))
	return count
}

func mapChunkOffset(oldOff uint64, spans []boxOffsetSpan) (uint64, error) {
	if oldOff > math.MaxInt64 {
		return 0, fmt.Errorf("mp4: chunk offset %d overflows int64", oldOff)
	}
	off := int64(oldOff)
	for _, sp := range spans {
		if off >= sp.oldStart && off < sp.oldEnd {
			mapped := sp.newStart + (off - sp.oldStart)
			if mapped < 0 {
				return 0, fmt.Errorf("mp4: remapped chunk offset %d underflow", mapped)
			}
			return uint64(mapped), nil
		}
	}
	// Fallback for empty-mdat boundary offsets pointing exactly to box end.
	for _, sp := range spans {
		if off == sp.oldEnd {
			mapped := sp.newStart + (off - sp.oldStart)
			if mapped >= 0 {
				return uint64(mapped), nil
			}
		}
	}
	return 0, fmt.Errorf("mp4: chunk offset %d lies outside kept boxes", oldOff)
}

func rebuildMoovWithRemappedOffsets(moov []byte, spans []boxOffsetSpan) ([]byte, error) {
	if len(moov) < 8 {
		return nil, errInvalidTopLevelMP4
	}
	out := make([]byte, 8, len(moov))
	copy(out[4:8], "moov")
	for off := 8; off < len(moov); {
		typ, childEnd, hdr, err := nextMP4Box(moov, off, len(moov))
		if err != nil {
			return nil, err
		}
		if typ == "trak" {
			if hdr != 8 {
				return nil, fmt.Errorf("%w: non-32-bit trak box", errUnsupportedMP4TagLayout)
			}
			rebuiltTrak, err := rebuildContainerWithRemappedChild(moov[off:childEnd], "mdia", func(mdia []byte) ([]byte, error) {
				return rebuildContainerWithRemappedChild(mdia, "minf", func(minf []byte) ([]byte, error) {
					return rebuildContainerWithRemappedChild(minf, "stbl", func(stbl []byte) ([]byte, error) {
						return rebuildStblChunkOffsets(stbl, spans)
					})
				})
			})
			if err != nil {
				return nil, err
			}
			out = append(out, rebuiltTrak...)
		} else {
			out = append(out, moov[off:childEnd]...)
		}
		off = childEnd
	}
	if len(out) > math.MaxUint32 {
		return nil, fmt.Errorf("mp4: moov exceeds 4 GiB after offset remap")
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

func rebuildContainerWithRemappedChild(box []byte, targetType string, transform func([]byte) ([]byte, error)) ([]byte, error) {
	if len(box) < 8 {
		return nil, errInvalidTopLevelMP4
	}
	out := make([]byte, 8, len(box))
	copy(out[4:8], box[4:8])
	for off := 8; off < len(box); {
		typ, childEnd, hdr, err := nextMP4Box(box, off, len(box))
		if err != nil {
			return nil, err
		}
		if typ == targetType {
			if hdr != 8 {
				return nil, fmt.Errorf("%w: non-32-bit %s box", errUnsupportedMP4TagLayout, targetType)
			}
			transformed, err := transform(box[off:childEnd])
			if err != nil {
				return nil, err
			}
			out = append(out, transformed...)
		} else {
			out = append(out, box[off:childEnd]...)
		}
		off = childEnd
	}
	if len(out) > math.MaxUint32 {
		return nil, fmt.Errorf("mp4: %s exceeds 4 GiB after offset remap", string(box[4:8]))
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

func rebuildStblChunkOffsets(stbl []byte, spans []boxOffsetSpan) ([]byte, error) {
	if len(stbl) < 8 {
		return nil, errInvalidTopLevelMP4
	}
	out := make([]byte, 8, len(stbl))
	copy(out[4:8], "stbl")
	for off := 8; off < len(stbl); {
		typ, childEnd, hdr, err := nextMP4Box(stbl, off, len(stbl))
		if err != nil {
			return nil, err
		}
		if typ == "stco" || typ == "co64" {
			if hdr != 8 || off+16 > childEnd {
				return nil, errInvalidTopLevelMP4
			}
			count := binary.BigEndian.Uint32(stbl[off+12 : off+16])
			entryWidth := int64(4)
			if typ == "co64" {
				entryWidth = 8
			}
			if int64(off)+16+int64(count)*entryWidth > int64(childEnd) {
				return nil, errInvalidTopLevelMP4
			}
			mapped := make([]uint64, count)
			var maxOff uint64
			for i := uint32(0); i < count; i++ {
				pos := off + 16 + int(i)*int(entryWidth)
				var oldOff uint64
				if typ == "stco" {
					oldOff = uint64(binary.BigEndian.Uint32(stbl[pos : pos+4]))
				} else {
					oldOff = binary.BigEndian.Uint64(stbl[pos : pos+8])
				}
				newOff, err := mapChunkOffset(oldOff, spans)
				if err != nil {
					return nil, err
				}
				mapped[i] = newOff
				if newOff > maxOff {
					maxOff = newOff
				}
			}
			if maxOff > math.MaxUint32 {
				boxSize := int64(16) + int64(count)*8
				if boxSize > math.MaxUint32 {
					return nil, fmt.Errorf("mp4: co64 box exceeds 4 GiB")
				}
				co64 := make([]byte, boxSize)
				binary.BigEndian.PutUint32(co64[0:4], uint32(boxSize))
				copy(co64[4:8], "co64")
				copy(co64[8:12], stbl[off+8:off+12]) // preserve version/flags
				binary.BigEndian.PutUint32(co64[12:16], count)
				for i, v := range mapped {
					binary.BigEndian.PutUint64(co64[16+i*8:24+i*8], v)
				}
				out = append(out, co64...)
			} else {
				boxSize := int64(16) + int64(count)*4
				if boxSize > math.MaxUint32 {
					return nil, fmt.Errorf("mp4: stco box exceeds 4 GiB")
				}
				stco := make([]byte, boxSize)
				binary.BigEndian.PutUint32(stco[0:4], uint32(boxSize))
				copy(stco[4:8], "stco")
				copy(stco[8:12], stbl[off+8:off+12]) // preserve version/flags
				binary.BigEndian.PutUint32(stco[12:16], count)
				for i, v := range mapped {
					binary.BigEndian.PutUint32(stco[16+i*4:20+i*4], uint32(v))
				}
				out = append(out, stco...)
			}
		} else {
			out = append(out, stbl[off:childEnd]...)
		}
		off = childEnd
	}
	if len(out) > math.MaxUint32 {
		return nil, fmt.Errorf("mp4: stbl exceeds 4 GiB after offset remap")
	}
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	return out, nil
}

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
		rawSize := binary.BigEndian.Uint32(header[:4])
		size := int64(rawSize)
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
			extended := binary.BigEndian.Uint64(header[8:16])
			if extended > uint64(^uint64(0)>>1) {
				return nil, errInvalidTopLevelMP4
			}
			size = int64(extended)
			headerSize = 16
		}
		if size < headerSize || size > fileSize-offset {
			return nil, errInvalidTopLevelMP4
		}
		boxes = append(boxes, topLevelMP4Box{
			typ:          string(header[4:8]),
			start:        offset,
			size:         size,
			headerSize:   headerSize,
			extendsToEOF: rawSize == 0,
		})
		offset += size
	}
	return boxes, nil
}

func isMP4TagFormatError(err error) bool {
	var (
		missing     *mp4tag.ErrBoxNotPresent
		unsupported *mp4tag.ErrUnsupportedFtyp
		stco        *mp4tag.ErrInvalidStcoSize
		magic       *mp4tag.ErrInvalidMagic
	)
	return errors.As(err, &missing) || errors.As(err, &unsupported) || errors.As(err, &stco) || errors.As(err, &magic) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func metadataTailLayout(boxes []topLevelMP4Box, fileSize int64) (ftyp, moov topLevelMP4Box, ok bool) {
	var (
		ftypCount int
		moovCount int
		mdatCount int
	)
	for _, box := range boxes {
		switch box.typ {
		case "ftyp":
			ftyp, ftypCount = box, ftypCount+1
		case "moov":
			moov, moovCount = box, moovCount+1
		case "mdat":
			mdatCount++
		}
	}
	// go-mp4tag only understands regular 32-bit ftyp/moov headers. The source
	// may use an extended mdat header; the shell intentionally normalizes that.
	if ftypCount != 1 || moovCount != 1 || mdatCount == 0 || ftyp.start != 0 || ftyp.headerSize != 8 || ftyp.extendsToEOF || moov.headerSize != 8 || moov.extendsToEOF || moov.start+moov.size != fileSize {
		return topLevelMP4Box{}, topLevelMP4Box{}, false
	}
	for _, box := range boxes {
		if box.typ == "mdat" && box.start > moov.start {
			return topLevelMP4Box{}, topLevelMP4Box{}, false
		}
	}
	return ftyp, moov, true
}

const maxCatalogIDAtomBytes = 64

// encodeCatalogIDAtom encodes the 28-byte iTunes cnID (catalog track ID) atom
// using the same 32-bit big-endian integer data format as go-mp4tag's atID.
func encodeCatalogIDAtom(catalogID int32) []byte {
	var atom [28]byte
	binary.BigEndian.PutUint32(atom[0:4], 28)
	copy(atom[4:8], "cnID")
	binary.BigEndian.PutUint32(atom[8:12], 20)
	copy(atom[12:16], "data")
	binary.BigEndian.PutUint32(atom[16:20], 0x15)
	// bytes 20..24 are the 4-byte locale (all zeros).
	binary.BigEndian.PutUint32(atom[24:28], uint32(catalogID))
	return atom[:]
}

func readMP4CatalogID(path string) int32 {
	return decodeCatalogIDFromAtom(readMP4CatalogIDAtom(path))
}

func readMP4CatalogIDAtom(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil
	}
	return readMP4CatalogIDAtomFromReader(f, stat.Size())
}

// readMP4CatalogIDAtomFromReader walks moov.udta.meta.ilst.cnID using box
// headers alone, avoiding loading embedded covers or sample tables into memory.
func readMP4CatalogIDAtomFromReader(r io.ReaderAt, fileSize int64) []byte {
	boxes, err := readTopLevelMP4Boxes(r, fileSize)
	if err != nil {
		return nil
	}
	for _, box := range boxes {
		if box.typ != "moov" {
			continue
		}
		moovStart := box.start + box.headerSize
		moovEnd := box.start + box.size
		udtaStart, udtaEnd, udtaHdr, ok, err := findMP4ChildBoxAt(r, moovStart, moovEnd, "udta")
		if err != nil || !ok {
			return nil
		}
		metaStart, metaEnd, metaHdr, ok, err := findMP4ChildBoxAt(r, udtaStart+udtaHdr, udtaEnd, "meta")
		if err != nil || !ok || metaStart+metaHdr+4 > metaEnd {
			return nil
		}
		ilstStart, ilstEnd, ilstHdr, ok, err := findMP4ChildBoxAt(r, metaStart+metaHdr+4, metaEnd, "ilst")
		if err != nil || !ok {
			return nil
		}
		cnStart, cnEnd, _, ok, err := findMP4ChildBoxAt(r, ilstStart+ilstHdr, ilstEnd, "cnID")
		if err != nil || !ok {
			return nil
		}
		cnSize := cnEnd - cnStart
		if cnSize < 8 || cnSize > maxCatalogIDAtomBytes {
			return nil
		}
		atom := make([]byte, cnSize)
		if _, err := io.ReadFull(io.NewSectionReader(r, cnStart, cnSize), atom); err != nil {
			return nil
		}
		return atom
	}
	return nil
}

const maxReadableLyricsAtomBytes = 4 << 20

// readMP4Lyrics reads the embedded iTunes lyrics atom (moov.udta.meta.ilst.©lyr)
// directly via ReadAt without loading the full moov box or embedded artwork.
// ok is true when the file's MP4 box structure was read cleanly (returning ""
// when no ©lyr atom is present); ok is false on unreadable/non-standard layouts.
func readMP4Lyrics(path string) (lyrics string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return "", false
	}
	boxes, err := readTopLevelMP4Boxes(f, stat.Size())
	if err != nil {
		return "", false
	}
	var (
		moov    topLevelMP4Box
		hasMoov bool
	)
	for _, box := range boxes {
		if box.typ == "moov" {
			moov, hasMoov = box, true
			break
		}
	}
	if !hasMoov {
		return "", false
	}
	udtaStart, udtaEnd, udtaHdr, found, err := findMP4ChildBoxAt(f, moov.start+moov.headerSize, moov.start+moov.size, "udta")
	if err != nil {
		return "", false
	}
	if !found {
		return "", true
	}
	metaStart, metaEnd, metaHdr, found, err := findMP4ChildBoxAt(f, udtaStart+udtaHdr, udtaEnd, "meta")
	if err != nil {
		return "", false
	}
	if !found {
		return "", true
	}
	if metaStart+metaHdr+4 > metaEnd {
		return "", false
	}
	ilstStart, ilstEnd, ilstHdr, found, err := findMP4ChildBoxAt(f, metaStart+metaHdr+4, metaEnd, "ilst")
	if err != nil {
		return "", false
	}
	if !found {
		return "", true
	}
	// iTunes lyrics atom type is ISO-8859-1 "©lyr" (0xA9, 'l', 'y', 'r').
	lyrStart, lyrEnd, lyrHdr, found, err := findMP4ChildBoxAt(f, ilstStart+ilstHdr, ilstEnd, "\xa9lyr")
	if err != nil {
		return "", false
	}
	if !found {
		return "", true
	}
	dataStart, dataEnd, dataHdr, found, err := findMP4ChildBoxAt(f, lyrStart+lyrHdr, lyrEnd, "data")
	if err != nil || !found {
		return "", false
	}
	payloadStart := dataStart + dataHdr + 8
	if payloadStart > dataEnd || dataEnd-payloadStart > maxReadableLyricsAtomBytes {
		return "", false
	}
	var typeBuf [4]byte
	if _, err := f.ReadAt(typeBuf[:], dataStart+dataHdr); err != nil {
		return "", false
	}
	// Type 1 is UTF-8 text; let non-UTF-8 encodings fall through to go-mp4tag.
	if binary.BigEndian.Uint32(typeBuf[:]) != 1 {
		return "", false
	}
	buf := make([]byte, dataEnd-payloadStart)
	if _, err := io.ReadFull(io.NewSectionReader(f, payloadStart, int64(len(buf))), buf); err != nil {
		return "", false
	}
	return string(buf), true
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

func decodeCatalogIDFromAtom(atom []byte) int32 {
	if len(atom) < 8 {
		return 0
	}
	dataStart, dataEnd, dataHdr, ok, err := findMP4ChildBox(atom, 8, len(atom), "data")
	if err != nil || !ok || dataStart+dataHdr+8 > dataEnd {
		return 0
	}
	payload := atom[dataStart+dataHdr+8 : dataEnd]
	switch len(payload) {
	case 4:
		v := int32(binary.BigEndian.Uint32(payload))
		if v > 0 {
			return v
		}
	case 8:
		v := int64(binary.BigEndian.Uint64(payload))
		if v > 0 && v <= math.MaxInt32 {
			return int32(v)
		}
	}
	return 0
}

func injectMP4CatalogIDAtomFile(path string, atom []byte) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	stat, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	boxes, err := readTopLevelMP4Boxes(f, stat.Size())
	if err != nil {
		f.Close()
		return err
	}
	var (
		moov      topLevelMP4Box
		moovCount int
	)
	for _, box := range boxes {
		if box.typ == "moov" {
			moov, moovCount = box, moovCount+1
		}
	}
	if moovCount != 1 || moov.headerSize != 8 || moov.extendsToEOF {
		f.Close()
		return fmt.Errorf("%w: cannot inject cnID into moov layout", errUnsupportedMP4TagLayout)
	}
	moovBytes := make([]byte, moov.size)
	if _, err = io.ReadFull(io.NewSectionReader(f, moov.start, moov.size), moovBytes); err != nil {
		f.Close()
		return err
	}
	updatedMoov, delta, err := injectMP4CatalogIDAtom(moovBytes, atom)
	if err != nil {
		f.Close()
		return err
	}
	if delta != 0 {
		if err = shiftMoovChunkOffsetsAfter(updatedMoov, uint64(moov.start+moov.size), delta); err != nil {
			f.Close()
			return err
		}
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), ".mp4tag-cnid-*")
	if err != nil {
		f.Close()
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmpPath)
		}
	}()

	if _, err = io.CopyN(tmp, io.NewSectionReader(f, 0, moov.start), moov.start); err != nil {
		tmp.Close()
		f.Close()
		return err
	}
	if _, err = tmp.Write(updatedMoov); err != nil {
		tmp.Close()
		f.Close()
		return err
	}
	tailStart := moov.start + moov.size
	tailLen := stat.Size() - tailStart
	if tailLen > 0 {
		if _, err = io.CopyN(tmp, io.NewSectionReader(f, tailStart, tailLen), tailLen); err != nil {
			tmp.Close()
			f.Close()
			return err
		}
	}
	if err = tmp.Chmod(stat.Mode().Perm()); err != nil {
		tmp.Close()
		f.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		f.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func injectMP4CatalogIDAtom(moov []byte, atom []byte) ([]byte, int64, error) {
	if len(atom) == 0 {
		return moov, 0, nil
	}
	udtaStart, udtaEnd, udtaHdr, ok, err := findMP4ChildBox(moov, 8, len(moov), "udta")
	if err != nil {
		return nil, 0, err
	}
	if !ok || udtaHdr != 8 {
		return nil, 0, fmt.Errorf("%w: missing 32-bit udta box", errUnsupportedMP4TagLayout)
	}
	metaStart, metaEnd, metaHdr, ok, err := findMP4ChildBox(moov, udtaStart+8, udtaEnd, "meta")
	if err != nil {
		return nil, 0, err
	}
	if !ok || metaHdr != 8 || metaStart+12 > metaEnd {
		return nil, 0, fmt.Errorf("%w: missing 32-bit meta box", errUnsupportedMP4TagLayout)
	}
	ilstStart, ilstEnd, ilstHdr, ok, err := findMP4ChildBox(moov, metaStart+12, metaEnd, "ilst")
	if err != nil {
		return nil, 0, err
	}
	if !ok || ilstHdr != 8 {
		return nil, 0, fmt.Errorf("%w: missing 32-bit ilst box", errUnsupportedMP4TagLayout)
	}

	type span struct{ start, end int }
	var existing []span
	for off := ilstStart + 8; off < ilstEnd; {
		typ, boxEnd, _, err := nextMP4Box(moov, off, ilstEnd)
		if err != nil {
			return nil, 0, err
		}
		if typ == "cnID" {
			existing = append(existing, span{start: off, end: boxEnd})
		}
		off = boxEnd
	}

	var updated []byte
	switch len(existing) {
	case 0:
		updated = make([]byte, 0, len(moov)+len(atom))
		updated = append(updated, moov[:ilstEnd]...)
		updated = append(updated, atom...)
		updated = append(updated, moov[ilstEnd:]...)
	case 1:
		s := existing[0]
		updated = make([]byte, 0, len(moov)-(s.end-s.start)+len(atom))
		updated = append(updated, moov[:s.start]...)
		updated = append(updated, atom...)
		updated = append(updated, moov[s.end:]...)
	default:
		// Strip duplicate cnID boxes and append one canonical atom at the end of ilst.
		updated = make([]byte, 0, len(moov)+len(atom))
		cursor := 0
		for _, s := range existing {
			updated = append(updated, moov[cursor:s.start]...)
			cursor = s.end
		}
		updated = append(updated, moov[cursor:ilstEnd]...)
		updated = append(updated, atom...)
		updated = append(updated, moov[ilstEnd:]...)
	}

	delta := int64(len(updated)) - int64(len(moov))
	if delta != 0 {
		for _, pos := range []int{0, udtaStart, metaStart, ilstStart} {
			cur := int64(binary.BigEndian.Uint32(updated[pos : pos+4]))
			next := cur + delta
			if next < 8 || next > math.MaxUint32 {
				return nil, 0, fmt.Errorf("mp4 box size overflow after cnID injection")
			}
			binary.BigEndian.PutUint32(updated[pos:pos+4], uint32(next))
		}
	}
	return updated, delta, nil
}

func findMP4ChildBox(buf []byte, start, end int, target string) (boxStart, boxEnd, headerSize int, ok bool, err error) {
	for off := start; off < end; {
		typ, childEnd, hdr, err := nextMP4Box(buf, off, end)
		if err != nil {
			return 0, 0, 0, false, err
		}
		if typ == target {
			return off, childEnd, hdr, true, nil
		}
		off = childEnd
	}
	return 0, 0, 0, false, nil
}

func nextMP4Box(buf []byte, off, end int) (typ string, boxEnd, headerSize int, err error) {
	if off+8 > end {
		return "", 0, 0, errInvalidTopLevelMP4
	}
	rawSize := binary.BigEndian.Uint32(buf[off : off+4])
	typ = string(buf[off+4 : off+8])
	switch rawSize {
	case 0:
		return typ, end, 8, nil
	case 1:
		if off+16 > end {
			return "", 0, 0, errInvalidTopLevelMP4
		}
		ext := binary.BigEndian.Uint64(buf[off+8 : off+16])
		if ext < 16 || ext > uint64(end-off) {
			return "", 0, 0, errInvalidTopLevelMP4
		}
		return typ, off + int(ext), 16, nil
	default:
		if rawSize < 8 || int(rawSize) > end-off {
			return "", 0, 0, errInvalidTopLevelMP4
		}
		return typ, off + int(rawSize), 8, nil
	}
}

func shiftMoovChunkOffsetsAfter(moov []byte, moovEnd uint64, delta int64) error {
	for off := 8; off < len(moov); {
		typ, trakEnd, trakHdr, err := nextMP4Box(moov, off, len(moov))
		if err != nil {
			return err
		}
		if typ == "trak" {
			mdiaStart, mdiaEnd, mdiaHdr, ok, err := findMP4ChildBox(moov, off+trakHdr, trakEnd, "mdia")
			if err != nil {
				return err
			}
			if ok {
				minfStart, minfEnd, minfHdr, ok, err := findMP4ChildBox(moov, mdiaStart+mdiaHdr, mdiaEnd, "minf")
				if err != nil {
					return err
				}
				if ok {
					stblStart, stblEnd, stblHdr, ok, err := findMP4ChildBox(moov, minfStart+minfHdr, minfEnd, "stbl")
					if err != nil {
						return err
					}
					if ok {
						if err := shiftStblOffsetsAfter(moov, stblStart+stblHdr, stblEnd, moovEnd, delta); err != nil {
							return err
						}
					}
				}
			}
		}
		off = trakEnd
	}
	return nil
}

func shiftStblOffsetsAfter(moov []byte, start, end int, moovEnd uint64, delta int64) error {
	for off := start; off < end; {
		typ, boxEnd, hdr, err := nextMP4Box(moov, off, end)
		if err != nil {
			return err
		}
		switch typ {
		case "stco":
			if hdr != 8 || off+16 > boxEnd {
				return errInvalidTopLevelMP4
			}
			count := binary.BigEndian.Uint32(moov[off+12 : off+16])
			if int64(off)+16+int64(count)*4 > int64(boxEnd) {
				return errInvalidTopLevelMP4
			}
			for i := uint32(0); i < count; i++ {
				entryOff := off + 16 + int(i)*4
				cur := uint64(binary.BigEndian.Uint32(moov[entryOff : entryOff+4]))
				if cur < moovEnd {
					continue
				}
				next := int64(cur) + delta
				if next < 0 || next > math.MaxUint32 {
					return fmt.Errorf("stco offset overflow after cnID injection")
				}
				binary.BigEndian.PutUint32(moov[entryOff:entryOff+4], uint32(next))
			}
		case "co64":
			if hdr != 8 || off+16 > boxEnd {
				return errInvalidTopLevelMP4
			}
			count := binary.BigEndian.Uint32(moov[off+12 : off+16])
			if int64(off)+16+int64(count)*8 > int64(boxEnd) {
				return errInvalidTopLevelMP4
			}
			for i := uint32(0); i < count; i++ {
				entryOff := off + 16 + int(i)*8
				cur := binary.BigEndian.Uint64(moov[entryOff : entryOff+8])
				if cur < moovEnd {
					continue
				}
				var next uint64
				if delta >= 0 {
					if cur > math.MaxUint64-uint64(delta) {
						return fmt.Errorf("co64 offset overflow after cnID injection")
					}
					next = cur + uint64(delta)
				} else {
					sub := uint64(-delta)
					if cur < sub {
						return fmt.Errorf("co64 offset underflow after cnID injection")
					}
					next = cur - sub
				}
				binary.BigEndian.PutUint64(moov[entryOff:entryOff+8], next)
			}
		}
		off = boxEnd
	}
	return nil
}
