package flacenc

const flacFrameSyncCode = 0x3FFE

const (
	chAssignIndep2    = 1  // independent stereo
	chAssignLeftSide  = 8  // left (bps), side = L-R (bps+1)
	chAssignRightSide = 9  // side = L-R (bps+1), right (bps)
	chAssignMidSide   = 10 // mid = (L+R)>>1 (bps), side = L-R (bps+1)
)

func blockSizeCode(bs int) (code, extN, extV int) {
	switch bs {
	case 192:
		return 1, 0, 0
	case 576:
		return 2, 0, 0
	case 1152:
		return 3, 0, 0
	case 2304:
		return 4, 0, 0
	case 4608:
		return 5, 0, 0
	case 256:
		return 8, 0, 0
	case 512:
		return 9, 0, 0
	case 1024:
		return 10, 0, 0
	case 2048:
		return 11, 0, 0
	case 4096:
		return 12, 0, 0
	case 8192:
		return 13, 0, 0
	case 16384:
		return 14, 0, 0
	case 32768:
		return 15, 0, 0
	}
	if bs-1 <= 0xFF {
		return 6, 8, bs - 1
	}
	return 7, 16, bs - 1
}

func sampleRateCode(sr int) (code, extN, extV int) {
	switch sr {
	case 88200:
		return 1, 0, 0
	case 176400:
		return 2, 0, 0
	case 192000:
		return 3, 0, 0
	case 8000:
		return 4, 0, 0
	case 16000:
		return 5, 0, 0
	case 22050:
		return 6, 0, 0
	case 24000:
		return 7, 0, 0
	case 32000:
		return 8, 0, 0
	case 44100:
		return 9, 0, 0
	case 48000:
		return 10, 0, 0
	case 96000:
		return 11, 0, 0
	}
	switch {
	case sr%1000 == 0 && sr/1000 <= 0xFF:
		return 12, 8, sr / 1000
	case sr <= 0xFFFF:
		return 13, 16, sr
	case sr%10 == 0 && sr/10 <= 0xFFFF:
		return 14, 16, sr / 10
	}
	return 0, 0, 0
}

func bitDepthCode(bps int) int {
	switch bps {
	case 8:
		return 1
	case 12:
		return 2
	case 16:
		return 4
	case 20:
		return 5
	case 24:
		return 6
	case 32:
		return 7
	}
	return 0
}

func appendFLACUTF8(dst []byte, v uint64) []byte {
	if v < 0x80 {
		return append(dst, byte(v))
	}
	var n int
	switch {
	case v < 0x800:
		n = 2
	case v < 0x10000:
		n = 3
	case v < 0x200000:
		n = 4
	case v < 0x4000000:
		n = 5
	case v < 0x80000000:
		n = 6
	default:
		n = 7
	}
	lead := byte(0xFF << uint(8-n))
	hi := byte(v >> uint(6*(n-1)))
	dst = append(dst, lead|(hi&^lead))
	for i := n - 2; i >= 0; i-- {
		dst = append(dst, byte(0x80|((v>>uint(6*i))&0x3F)))
	}
	return dst
}

// writeFrameHeader appends a fixed-blocksize RFC 9639 §9.1 frame header (sync ..
// CRC-8) directly to bw.buf. bw must be byte-aligned (nbit == 0) at entry.
func writeFrameHeader(bw *bitWriter, blockSize, chAssign, sampleRate, bitDepth int, frameNum uint64) {
	start := len(bw.buf)
	bsCode, bsExtN, bsExtV := blockSizeCode(blockSize)
	srCode, srExtN, srExtV := sampleRateCode(sampleRate)

	bw.buf = append(bw.buf,
		byte(flacFrameSyncCode>>6),
		byte(((flacFrameSyncCode&0x3F)<<2)|0), // reserved=0, blocking=0 (fixed)
		byte((bsCode<<4)|srCode),
		byte((chAssign<<4)|(bitDepthCode(bitDepth)<<1)),
	)
	bw.buf = appendFLACUTF8(bw.buf, frameNum)
	switch bsExtN {
	case 8:
		bw.buf = append(bw.buf, byte(bsExtV))
	case 16:
		bw.buf = append(bw.buf, byte(bsExtV>>8), byte(bsExtV))
	}
	switch srExtN {
	case 8:
		bw.buf = append(bw.buf, byte(srExtV))
	case 16:
		bw.buf = append(bw.buf, byte(srExtV>>8), byte(srExtV))
	}
	bw.buf = append(bw.buf, Checksum8(bw.buf[start:]))
}
