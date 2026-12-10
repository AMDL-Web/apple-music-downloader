package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

type mp4AudioEntry struct {
	codec      string
	bitDepth   int
	sampleRate int
}

// adoptedAudioInfo carries the container-level codec and quality metadata read
// from an existing output file (or simulated commit) via header-only ReadAt,
// allowing early skip-existing adoption without fetching catalog/manifest metadata.
type adoptedAudioInfo struct {
	entry      string
	codec      string
	quality    string
	bitDepth   int
	sampleRate int
	bitrate    int
}

// readMP4AudioEntries walks only MP4 box headers (moov → trak → mdia →
// hdlr/minf → stbl → stsd) via ReadAt so large trailing udta/covr artwork
// atoms inside moov are never read into memory.
func readMP4AudioEntries(path string) ([]mp4AudioEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	boxes, err := readTopLevelMP4Boxes(f, stat.Size())
	if err != nil {
		return nil, fmt.Errorf("read MP4 boxes: %w", err)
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
		return nil, errors.New("no moov box")
	}

	var entries []mp4AudioEntry
	moovStart := moov.start + moov.headerSize
	moovEnd := moov.start + moov.size
	for off := moovStart; off < moovEnd; {
		trakStart, trakEnd, trakHdr, ok, err := nextMP4BoxAt(f, off, moovEnd)
		if err != nil {
			return nil, fmt.Errorf("read MP4 boxes: %w", err)
		}
		if !ok {
			break
		}
		off = trakEnd
		var typ [4]byte
		if _, err := f.ReadAt(typ[:], trakStart+4); err != nil {
			return nil, fmt.Errorf("read MP4 boxes: %w", err)
		}
		if string(typ[:]) != "trak" {
			continue
		}
		trakEntries, err := readTrakAudioEntries(f, trakStart+trakHdr, trakEnd)
		if err != nil {
			return nil, fmt.Errorf("read MP4 boxes: %w", err)
		}
		entries = append(entries, trakEntries...)
	}
	return entries, nil
}

func nextMP4BoxAt(r io.ReaderAt, off, end int64) (boxStart, boxEnd, headerSize int64, ok bool, err error) {
	if off >= end {
		return 0, 0, 0, false, nil
	}
	if end-off < 8 {
		return 0, 0, 0, false, errInvalidTopLevelMP4
	}
	var hdr [16]byte
	if _, err := r.ReadAt(hdr[:8], off); err != nil {
		return 0, 0, 0, false, err
	}
	rawSize := binary.BigEndian.Uint32(hdr[:4])
	switch rawSize {
	case 0:
		return off, end, 8, true, nil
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
		return off, off + int64(ext), 16, true, nil
	default:
		if rawSize < 8 || int64(rawSize) > end-off {
			return 0, 0, 0, false, errInvalidTopLevelMP4
		}
		return off, off + int64(rawSize), 8, true, nil
	}
}

func readTrakAudioEntries(r io.ReaderAt, start, end int64) ([]mp4AudioEntry, error) {
	mdiaStart, mdiaEnd, mdiaHdr, ok, err := findMP4ChildBoxAt(r, start, end, "mdia")
	if err != nil || !ok {
		return nil, err
	}
	// If hdlr is present and names a non-sound track (e.g. video/text), skip it.
	if hdlrStart, hdlrEnd, hdlrHdr, hasHdlr, err := findMP4ChildBoxAt(r, mdiaStart+mdiaHdr, mdiaEnd, "hdlr"); err != nil {
		return nil, err
	} else if hasHdlr && hdlrStart+hdlrHdr+12 <= hdlrEnd {
		var h [4]byte
		if _, err := r.ReadAt(h[:], hdlrStart+hdlrHdr+8); err != nil {
			return nil, err
		}
		if string(h[:]) != "soun" {
			return nil, nil
		}
	}
	minfStart, minfEnd, minfHdr, ok, err := findMP4ChildBoxAt(r, mdiaStart+mdiaHdr, mdiaEnd, "minf")
	if err != nil || !ok {
		return nil, err
	}
	stblStart, stblEnd, stblHdr, ok, err := findMP4ChildBoxAt(r, minfStart+minfHdr, minfEnd, "stbl")
	if err != nil || !ok {
		return nil, err
	}
	stsdStart, stsdEnd, stsdHdr, ok, err := findMP4ChildBoxAt(r, stblStart+stblHdr, stblEnd, "stsd")
	if err != nil || !ok {
		return nil, err
	}
	// FullBox header: 4 bytes version/flags + 4 bytes entry_count.
	body := stsdStart + stsdHdr
	if body+8 > stsdEnd {
		return nil, errInvalidTopLevelMP4
	}
	var countBuf [4]byte
	if _, err := r.ReadAt(countBuf[:], body+4); err != nil {
		return nil, err
	}
	count := binary.BigEndian.Uint32(countBuf[:])
	var out []mp4AudioEntry
	off := body + 8
	for i := uint32(0); i < count && off < stsdEnd; i++ {
		eStart, eEnd, eHdr, ok, err := nextMP4BoxAt(r, off, stsdEnd)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		off = eEnd
		var typ [4]byte
		if _, err := r.ReadAt(typ[:], eStart+4); err != nil {
			return nil, err
		}
		entry := mp4AudioEntry{codec: string(typ[:])}
		// AudioSampleEntry places the 16.16 fixed-point sample rate 24 bytes
		// after the box header (8-byte SampleEntry + 16-byte AudioSampleEntry).
		if eStart+eHdr+28 <= eEnd {
			var rateBuf [4]byte
			if _, err := r.ReadAt(rateBuf[:], eStart+eHdr+24); err != nil {
				return nil, err
			}
			entry.sampleRate = int(binary.BigEndian.Uint16(rateBuf[:2]))
		}
		// ALAC stores its exact bit depth and 32-bit sample rate (needed for
		// 88.2/96/192 kHz where the 16-bit AudioSampleEntry field overflows)
		// inside the 36-byte child "alac" magic cookie box.
		if entry.codec == "alac" && eStart+eHdr+28 < eEnd {
			if bitDepth, rate, ok := readALACCookie(r, eStart+eHdr+28, eEnd); ok {
				entry.bitDepth = bitDepth
				entry.sampleRate = rate
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func readALACCookie(r io.ReaderAt, start, end int64) (bitDepth, sampleRate int, ok bool) {
	for _, base := range []int64{start, start + 16} {
		if base >= end {
			continue
		}
		cStart, cEnd, cHdr, found, err := findMP4ChildBoxAt(r, base, end, "alac")
		if err != nil || !found {
			continue
		}
		// FullBox (4 bytes version/flags) + 24-byte ALACSpecificConfig:
		// bitDepth at payload+9, sampleRate (uint32) at payload+24..28.
		payload := cStart + cHdr
		if payload+28 > cEnd {
			continue
		}
		var cfg [28]byte
		if _, err := r.ReadAt(cfg[:], payload); err != nil {
			continue
		}
		bd := int(cfg[9])
		sr := int(binary.BigEndian.Uint32(cfg[24:28]))
		if bd > 0 && sr > 0 {
			return bd, sr, true
		}
	}
	return 0, 0, false
}

// readSampleRate is the sample rate in Hz that the audio sample entry of the
// MP4 at path declares. It reads box headers only, never the audio data or
// embedded artwork, so it costs microseconds next to the decode check. The
// entry's rate field is 16 bits wide, which holds every rate a lossy stream
// has but not 96 kHz; ALAC takes its rate from the manifest instead.
func readSampleRate(path string) (int, error) {
	entries, err := readMP4AudioEntries(path)
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		switch entry.codec {
		case "mp4a", "ec-3", "ac-3":
			if entry.sampleRate > 0 {
				return entry.sampleRate, nil
			}
		}
	}
	return 0, errors.New("no audio sample entry with a sample rate")
}

// readSampleEntry is the type of the audio sample entry of the MP4 at path
// ("alac", "mp4a", "ec-3" or "ac-3"), reading box headers only, as
// readSampleRate does.
func readSampleEntry(path string) (string, error) {
	info := readAdoptedAudioInfo(path)
	if info.entry == "" {
		return "", errors.New("no audio sample entry")
	}
	return info.entry, nil
}

// readAdoptedAudioInfo reads the container codec and (for ALAC/FLAC) exact bit
// depth / sample rate from path using headers only.
func readAdoptedAudioInfo(path string) adoptedAudioInfo {
	if isFLACFilePath(path) || isFLACMagic(path) {
		if si, err := readFLACStreamInfo(path); err == nil {
			info := adoptedAudioInfo{
				entry:      "flac",
				codec:      "flac",
				bitDepth:   si.BitsPerSample,
				sampleRate: si.SampleRate,
			}
			if si.BitsPerSample > 0 && si.SampleRate > 0 {
				info.quality = fmt.Sprintf("%d-bit/%d kHz", si.BitsPerSample, si.SampleRate/1000)
			}
			return info
		}
		return adoptedAudioInfo{}
	}
	entries, err := readMP4AudioEntries(path)
	if err != nil {
		return adoptedAudioInfo{}
	}
	for _, entry := range entries {
		switch entry.codec {
		case "alac":
			info := adoptedAudioInfo{entry: "alac", codec: "alac", bitDepth: entry.bitDepth, sampleRate: entry.sampleRate}
			if entry.bitDepth > 0 && entry.sampleRate > 0 {
				info.quality = fmt.Sprintf("%d-bit/%d kHz", entry.bitDepth, entry.sampleRate/1000)
			}
			return info
		case "ec-3":
			return adoptedAudioInfo{entry: "ec-3", codec: "ec3", sampleRate: entry.sampleRate}
		case "ac-3":
			return adoptedAudioInfo{entry: "ac-3", codec: "ac3", sampleRate: entry.sampleRate}
		case "mp4a":
			return adoptedAudioInfo{entry: "mp4a", sampleRate: entry.sampleRate}
		}
	}
	return adoptedAudioInfo{}
}
