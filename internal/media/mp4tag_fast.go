package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sync"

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

// writeMP4MetadataWithCatalogID is writeMP4TagsWithCatalogID for a full
// metadata write: it replaces any pre-existing ARTISTS/ALBUMARTISTS freeform
// atoms while preserving unrelated custom atoms and any existing cnID atom.
func writeMP4MetadataWithCatalogID(path string, tags *mp4tag.MP4Tags, catalogID int32) error {
	return writeMP4TagsWithOptions(path, tags, catalogID, multiValueArtistCustomKeys)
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
	var cnIDAtom []byte
	if catalogID > 0 {
		cnIDAtom = encodeCatalogIDAtom(catalogID)
	} else {
		cnIDAtom = readMP4CatalogIDAtom(path)
	}
	usedFastPath, err := writeMP4TagsFastWithOptions(path, tags, cnIDAtom, replaceCustomKeys)
	if err != nil {
		return err
	}
	if usedFastPath {
		return nil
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

// writeMP4TagsFast rewrites only the final moov box when every media-data box
// precedes it. It returns used=false without touching path when the layout (or
// the metadata shell) is structurally unsuitable, allowing writeMP4Tags to use
// the exact legacy fallback. Actual filesystem I/O failures are returned: a
// full or unhealthy temp volume must not trigger an even larger legacy copy.
//
// go-mp4tag's output is deliberately not reimplemented here. Instead, a small
// metadata shell containing the original ftyp and moov plus an empty mdat is
// passed through go-mp4tag. Because the shell's mdat precedes its ilst, the
// library leaves all stco values unchanged. The resulting moov is therefore
// byte-for-byte the same metadata rewrite the library would have produced for
// the real mdat-before-moov file (apart from irrelevant map iteration order),
// while the potentially multi-gigabyte mdat is never read or copied.
func writeMP4TagsFast(path string, tags *mp4tag.MP4Tags) (used bool, err error) {
	return writeMP4TagsFastWithOptions(path, tags, nil, nil)
}

func writeMP4TagsFastWithCatalogIDAtom(path string, tags *mp4tag.MP4Tags, cnIDAtom []byte) (used bool, err error) {
	return writeMP4TagsFastWithOptions(path, tags, cnIDAtom, nil)
}

func writeMP4TagsFastWithOptions(path string, tags *mp4tag.MP4Tags, cnIDAtom []byte, replaceCustomKeys []string) (used bool, err error) {
	source, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return false, err
	}
	defer func() {
		// Some filesystems report delayed writeback failures only when the file
		// is closed. Do not let a successfully copied/truncated moov proceed to
		// finalization when Close says the staging file was not committed.
		if closeErr := source.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()

	stat, err := source.Stat()
	if err != nil {
		return false, err
	}
	boxes, err := readTopLevelMP4Boxes(source, stat.Size())
	if err != nil {
		if errors.Is(err, errInvalidTopLevelMP4) {
			return false, nil
		}
		return false, err
	}
	ftyp, moov, ok := metadataTailLayout(boxes, stat.Size())
	if !ok {
		// go-mp4tag only understands regular 32-bit box headers. Its recursive
		// parser does not advance for a raw size of zero, and interprets the
		// extended-size marker (one) as the complete box size. A normal layout
		// can still use the compatible legacy rewrite, but never pass these
		// encodings to it. Eligible tail-moov layouts may contain an extended
		// mdat because the metadata shell deliberately replaces that box.
		for _, box := range boxes {
			if box.extendsToEOF || box.headerSize != 8 {
				return false, fmt.Errorf("%w: top-level %s uses a non-32-bit size", errUnsupportedMP4TagLayout, box.typ)
			}
		}
		return false, nil
	}

	shell, err := os.CreateTemp(filepath.Dir(path), ".mp4tag-shell-*")
	if err != nil {
		return false, err
	}
	shellPath := shell.Name()
	defer os.Remove(shellPath)

	if _, err = io.CopyN(shell, io.NewSectionReader(source, ftyp.start, ftyp.size), ftyp.size); err != nil {
		shell.Close()
		return false, err
	}
	// A real top-level mdat is required by go-mp4tag's parser. Its contents and
	// size are immaterial for a tail-moov rewrite, so an empty box is enough.
	if _, err = shell.Write([]byte{0, 0, 0, 8, 'm', 'd', 'a', 't'}); err != nil {
		shell.Close()
		return false, err
	}
	if _, err = io.CopyN(shell, io.NewSectionReader(source, moov.start, moov.size), moov.size); err != nil {
		shell.Close()
		return false, err
	}
	if err = shell.Close(); err != nil {
		return false, err
	}

	// All potentially fallible tag parsing/serialization happens against the
	// disposable shell. The real staging file remains untouched until a complete
	// replacement moov has been produced and validated below.
	if err = writeMP4TagsLegacyWithOptions(shellPath, tags, nil, replaceCustomKeys); err != nil {
		if isMP4TagFormatError(err) {
			return false, nil
		}
		return false, err
	}

	taggedShell, err := os.Open(shellPath)
	if err != nil {
		return false, err
	}
	defer taggedShell.Close()
	taggedStat, err := taggedShell.Stat()
	if err != nil {
		return false, err
	}
	taggedBoxes, err := readTopLevelMP4Boxes(taggedShell, taggedStat.Size())
	if err != nil {
		return false, fmt.Errorf("parse tagged metadata shell: %w", err)
	}
	_, taggedMoov, ok := metadataTailLayout(taggedBoxes, taggedStat.Size())
	if !ok {
		return false, errors.New("go-mp4tag produced an invalid metadata shell layout")
	}

	var moovBytes []byte
	taggedSize := taggedMoov.size
	if len(cnIDAtom) > 0 {
		moovBytes = make([]byte, taggedMoov.size)
		if _, err = io.ReadFull(io.NewSectionReader(taggedShell, taggedMoov.start, taggedMoov.size), moovBytes); err != nil {
			return false, err
		}
		moovBytes, _, err = injectMP4CatalogIDAtom(moovBytes, cnIDAtom)
		if err != nil {
			return false, err
		}
		taggedSize = int64(len(moovBytes))
	}

	// From this point the source may be partially changed if the filesystem
	// reports an error, so signal used=true and never retry through the legacy
	// whole-file writer on top of a possibly incomplete moov.
	if _, err = source.Seek(moov.start, io.SeekStart); err != nil {
		return true, err
	}
	if len(cnIDAtom) > 0 {
		if _, err = source.Write(moovBytes); err != nil {
			return true, err
		}
	} else if _, err = io.CopyN(source, io.NewSectionReader(taggedShell, taggedMoov.start, taggedMoov.size), taggedMoov.size); err != nil {
		return true, err
	}
	if err = source.Truncate(moov.start + taggedSize); err != nil {
		return true, err
	}
	return true, nil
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
