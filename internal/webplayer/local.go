package webplayer

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type localTrackProbe struct {
	path        string
	modTime     time.Time
	size        int64
	codec       string // "flac", "alac", "aac"
	bitDepth    int
	sampleRate  int
	bitrate     int
	duration    time.Duration
	gainDB      float64
	peak        float64
	hasLoudness bool
}

func probeLocalTrack(path string, dbBitrate int) (localTrackProbe, bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() < 16 {
		return localTrackProbe{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return localTrackProbe{}, false
	}
	defer f.Close()

	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return localTrackProbe{}, false
	}
	if string(magic[:]) == "fLaC" {
		p, ok := probeLocalFLAC(f, fi.Size())
		if !ok {
			return localTrackProbe{}, false
		}
		p.path, p.modTime, p.size = path, fi.ModTime(), fi.Size()
		return p, true
	}
	if strings.EqualFold(filepath.Ext(path), ".flac") {
		return localTrackProbe{}, false
	}
	header, err := ammp4.ProbePlaybackHeader(f, fi.Size())
	if err != nil {
		return localTrackProbe{}, false
	}
	var codec string
	switch header.Codec {
	case "alac":
		codec = "alac"
	case "mp4a":
		codec = "aac"
	default:
		return localTrackProbe{}, false
	}
	p := localTrackProbe{
		path:       path,
		modTime:    fi.ModTime(),
		size:       fi.Size(),
		codec:      codec,
		bitDepth:   header.BitDepth,
		sampleRate: header.SampleRate,
		bitrate:    dbBitrate,
		duration:   probeMP4Duration(f, fi.Size()),
	}
	if loudness, ok := ammp4.ReadLoudnessAt(f, fi.Size()); ok && loudness.LKFS != 0 {
		p.gainDB = loudness.SoundCheckGain()
		p.peak = loudness.Peak
		p.hasLoudness = true
	}
	return p, true
}

func probeLocalFLAC(f *os.File, fileSize int64) (localTrackProbe, bool) {
	var out localTrackProbe
	out.codec = "flac"
	off := int64(4)
	sawStreamInfo := false
	for off+4 <= fileSize {
		var hdr [4]byte
		if _, err := f.ReadAt(hdr[:], off); err != nil {
			return localTrackProbe{}, false
		}
		isLast := (hdr[0] & 0x80) != 0
		blockType := hdr[0] & 0x7F
		length := int64(hdr[1])<<16 | int64(hdr[2])<<8 | int64(hdr[3])
		payloadOff := off + 4
		if payloadOff+length > fileSize {
			return localTrackProbe{}, false
		}
		switch blockType {
		case 0: // STREAMINFO
			if length != 34 {
				return localTrackProbe{}, false
			}
			var body [34]byte
			if _, err := f.ReadAt(body[:], payloadOff); err != nil {
				return localTrackProbe{}, false
			}
			packed := binary.BigEndian.Uint64(body[10:18])
			sampleRate := int((packed >> 44) & 0xFFFFF)
			channels := int((packed>>41)&0x7) + 1
			bps := int((packed>>36)&0x1F) + 1
			totalSamples := packed & 0xFFFFFFFFF
			if sampleRate <= 0 || channels < 1 || channels > 8 || bps < 4 || bps > 32 {
				return localTrackProbe{}, false
			}
			out.sampleRate = sampleRate
			out.bitDepth = bps
			if totalSamples > 0 {
				out.duration = time.Duration(float64(totalSamples) / float64(sampleRate) * float64(time.Second))
			}
			sawStreamInfo = true
		case 4: // VORBIS_COMMENT
			if length > 0 && length <= 256<<10 {
				raw := make([]byte, length)
				if _, err := f.ReadAt(raw, payloadOff); err == nil {
					if gain, peak, ok := parseFLACReplayGain(raw); ok {
						out.gainDB = gain
						out.peak = peak
						out.hasLoudness = true
					}
				}
			}
		}
		off = payloadOff + length
		if isLast {
			break
		}
	}
	if !sawStreamInfo || off+2 > fileSize {
		return localTrackProbe{}, false
	}
	var syncHdr [2]byte
	if _, err := f.ReadAt(syncHdr[:], off); err != nil {
		return localTrackProbe{}, false
	}
	if syncHdr[0] != 0xFF || (syncHdr[1]&0xFE) != 0xF8 {
		return localTrackProbe{}, false
	}
	return out, true
}

// parseFLACReplayGain extracts ReplayGain track gain/peak from a Vorbis
// Comment payload and shifts the -18 LUFS ReplayGain reference by +2 dB to
// align with Apple Music's -16 LKFS Sound Check target.
func parseFLACReplayGain(raw []byte) (gainDB, peak float64, ok bool) {
	if len(raw) < 8 {
		return 0, 0, false
	}
	vendorLen := int(binary.LittleEndian.Uint32(raw[0:4]))
	pos := 4 + vendorLen
	if vendorLen < 0 || pos+4 > len(raw) {
		return 0, 0, false
	}
	count := int(binary.LittleEndian.Uint32(raw[pos : pos+4]))
	pos += 4
	var hasGain bool
	for range count {
		if pos+4 > len(raw) {
			break
		}
		n := int(binary.LittleEndian.Uint32(raw[pos : pos+4]))
		pos += 4
		if n < 0 || pos+n > len(raw) {
			break
		}
		entry := string(raw[pos : pos+n])
		pos += n
		k, v, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(k)) {
		case "REPLAYGAIN_TRACK_GAIN":
			s := strings.TrimSpace(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(v)), "db"))
			if g, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(g) && !math.IsInf(g, 0) {
				// ReplayGain 2.0 targets -18 LUFS; Sound Check targets -16 LKFS.
				gainDB = g + 2.0
				hasGain = true
			}
		case "REPLAYGAIN_TRACK_PEAK":
			if p, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && p > 0 && !math.IsNaN(p) && !math.IsInf(p, 0) {
				peak = p
			}
		}
	}
	return gainDB, peak, hasGain
}

// probeMP4Duration reads moov/mvhd duration via ReadAt without loading mdat.
func probeMP4Duration(r io.ReaderAt, fileSize int64) time.Duration {
	moovStart, moovEnd, moovHdr, ok := findBoxAt(r, 0, fileSize, "moov")
	if !ok {
		return 0
	}
	mvhdStart, mvhdEnd, mvhdHdr, ok := findBoxAt(r, moovStart+moovHdr, moovEnd, "mvhd")
	if !ok {
		return 0
	}
	bodyOff := mvhdStart + mvhdHdr
	bodyLen := mvhdEnd - bodyOff
	if bodyLen < 20 {
		return 0
	}
	var head [32]byte
	n := min(bodyLen, int64(len(head)))
	if _, err := r.ReadAt(head[:n], bodyOff); err != nil {
		return 0
	}
	switch head[0] {
	case 0:
		if n < 20 {
			return 0
		}
		ts := binary.BigEndian.Uint32(head[12:16])
		dur := binary.BigEndian.Uint32(head[16:20])
		if ts == 0 || dur == 0 {
			return 0
		}
		return time.Duration(float64(dur) / float64(ts) * float64(time.Second))
	case 1:
		if n < 32 {
			return 0
		}
		ts := binary.BigEndian.Uint32(head[20:24])
		dur := binary.BigEndian.Uint64(head[24:32])
		if ts == 0 || dur == 0 {
			return 0
		}
		return time.Duration(float64(dur) / float64(ts) * float64(time.Second))
	default:
		return 0
	}
}

func findBoxAt(r io.ReaderAt, start, end int64, target string) (boxStart, boxEnd, hdrLen int64, ok bool) {
	for off := start; off+8 <= end; {
		var hdr [16]byte
		n := min(int64(16), end-off)
		if _, err := r.ReadAt(hdr[:n], off); err != nil && !errors.Is(err, io.EOF) {
			return 0, 0, 0, false
		}
		sz := int64(binary.BigEndian.Uint32(hdr[0:4]))
		hl := int64(8)
		if sz == 1 {
			if n < 16 {
				return 0, 0, 0, false
			}
			sz = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hl = 16
		} else if sz == 0 {
			sz = end - off
		}
		if sz < hl || off+sz > end {
			return 0, 0, 0, false
		}
		if string(hdr[4:8]) == target {
			return off, off + sz, hl, true
		}
		off += sz
	}
	return 0, 0, 0, false
}
