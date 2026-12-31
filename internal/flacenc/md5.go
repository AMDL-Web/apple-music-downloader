package flacenc

import (
	"crypto/md5"
	"hash"
)

// planarMD5BufBytes is a multiple of 64 (MD5 block size) and divisible by
// 2, 3, 4, 6, 8, 12, 16, 24, and 48 so 16-bit and 24-bit mono/stereo/surround
// frames fill the L1-resident staging buffer cleanly with minimal hash.Write calls.
const planarMD5BufBytes = 3072

// PlanarMD5 computes the RFC 9639 STREAMINFO MD5 checksum directly from planar
// int32 PCM channel slices without allocating full-wave interleaved PCM buffers.
type PlanarMD5 struct {
	h   hash.Hash
	buf [planarMD5BufBytes]byte
}

// Reset initializes or resets the running MD5 state.
func (m *PlanarMD5) Reset() {
	if m.h == nil {
		m.h = md5.New()
	} else {
		m.h.Reset()
	}
}

// WriteInterleaved feeds already-packed interleaved little-endian PCM bytes.
func (m *PlanarMD5) WriteInterleaved(p []byte) {
	if len(p) == 0 {
		return
	}
	if m.h == nil {
		m.h = md5.New()
	}
	_, _ = m.h.Write(p)
}

// WritePlanar packs n samples from planar channels (already in FLAC channel
// order) at bytesPerSample (1..3) into an L1-resident staging buffer and feeds
// them directly into the running MD5 digest. The output is 100% byte-identical
// to hashing the equivalent interleaved little-endian PCM byte stream.
func (m *PlanarMD5) WritePlanar(chans [][]int32, n, bytesPerSample int) {
	if n <= 0 || len(chans) == 0 || bytesPerSample <= 0 {
		return
	}
	if m.h == nil {
		m.h = md5.New()
	}
	chCount := len(chans)
	frameBytes := chCount * bytesPerSample
	chunkSamples := planarMD5BufBytes / frameBytes
	if chunkSamples < 1 {
		chunkSamples = 1
	}

	// Fast paths for stereo & mono without re-slicing the outer slice.
	if chCount == 2 && bytesPerSample == 3 {
		l, r := chans[0], chans[1]
		for off := 0; off < n; off += chunkSamples {
			cnt := min(chunkSamples, n-off)
			packStereo24LE(m.buf[:cnt*6], l[off:off+cnt], r[off:off+cnt])
			_, _ = m.h.Write(m.buf[:cnt*6])
		}
		return
	}
	if chCount == 2 && bytesPerSample == 2 {
		l, r := chans[0], chans[1]
		for off := 0; off < n; off += chunkSamples {
			cnt := min(chunkSamples, n-off)
			packStereo16LE(m.buf[:cnt*4], l[off:off+cnt], r[off:off+cnt])
			_, _ = m.h.Write(m.buf[:cnt*4])
		}
		return
	}

	var sub [MaxChannels][]int32
	for off := 0; off < n; off += chunkSamples {
		cnt := min(chunkSamples, n-off)
		for ch := range chCount {
			sub[ch] = chans[ch][off : off+cnt]
		}
		PackInterleavedLE(m.buf[:cnt*frameBytes], sub[:chCount], cnt, bytesPerSample)
		_, _ = m.h.Write(m.buf[:cnt*frameBytes])
	}
}

// Sum returns the 16-byte MD5 digest.
func (m *PlanarMD5) Sum(dst []byte) []byte {
	if m.h == nil {
		m.h = md5.New()
	}
	return m.h.Sum(dst)
}

// PackInterleavedLE packs planar int32 channel slices (already in target
// channel order) into little-endian interleaved PCM bytes.
// dst must have length >= n * len(chans) * bytesPerSample.
func PackInterleavedLE(dst []byte, chans [][]int32, n, bytesPerSample int) {
	if n <= 0 || len(chans) == 0 {
		return
	}
	chCount := len(chans)
	switch {
	case chCount == 2 && bytesPerSample == 3:
		packStereo24LE(dst[:n*6], chans[0][:n], chans[1][:n])
	case chCount == 2 && bytesPerSample == 2:
		packStereo16LE(dst[:n*4], chans[0][:n], chans[1][:n])
	case chCount == 1 && bytesPerSample == 3:
		l := chans[0][:n]
		_ = dst[n*3-1]
		off := 0
		for i := range n {
			lv := l[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			dst[off+2] = byte(lv >> 16)
			off += 3
		}
	case chCount == 1 && bytesPerSample == 2:
		l := chans[0][:n]
		_ = dst[n*2-1]
		off := 0
		for i := range n {
			lv := l[i]
			dst[off] = byte(lv)
			dst[off+1] = byte(lv >> 8)
			off += 2
		}
	default:
		_ = dst[n*chCount*bytesPerSample-1]
		off := 0
		for i := range n {
			for ch := range chCount {
				v := chans[ch][i]
				for b := range bytesPerSample {
					dst[off] = byte(v >> uint(b*8))
					off++
				}
			}
		}
	}
}
