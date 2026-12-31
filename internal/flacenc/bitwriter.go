package flacenc

import "encoding/binary"

// bitWriter packs bits MSB-first into a caller-supplied byte slice starting at
// len(dst). Pending bits live left-aligned in acc (top nbit bits valid, lower
// 64-nbit bits always zero).
type bitWriter struct {
	buf  []byte
	acc  uint64
	nbit uint
}

func (w *bitWriter) init(dst []byte, extraCap int) {
	if cap(dst)-len(dst) < extraCap {
		grown := make([]byte, len(dst), len(dst)+extraCap)
		copy(grown, dst)
		dst = grown
	}
	w.buf = dst
	w.acc = 0
	w.nbit = 0
}

func (w *bitWriter) ensureExtra(n int) {
	if cap(w.buf)-len(w.buf) < n {
		newCap := max(cap(w.buf)*2, len(w.buf)+n)
		grown := make([]byte, len(w.buf), newCap)
		copy(grown, w.buf)
		w.buf = grown
	}
}

// writeBits writes the low n bits of v (0 <= n <= 57) MSB-first.
func (w *bitWriter) writeBits(v uint64, n uint) {
	if n == 0 {
		return
	}
	v &= (uint64(1) << n) - 1
	free := 64 - w.nbit
	if n < free {
		w.acc |= v << (free - n)
		w.nbit += n
		return
	}
	if n == free {
		w.acc |= v
		w.buf = binary.BigEndian.AppendUint64(w.buf, w.acc)
		w.acc = 0
		w.nbit = 0
		return
	}
	rem := n - free
	w.acc |= v >> rem
	w.buf = binary.BigEndian.AppendUint64(w.buf, w.acc)
	w.nbit = rem
	w.acc = v << (64 - rem)
}

func (w *bitWriter) writeSignedBits(v int64, n uint) {
	w.writeBits(uint64(v)&((uint64(1)<<n)-1), n)
}

func (w *bitWriter) writeUnary(q uint64) {
	for q >= 32 {
		w.writeBits(0, 32)
		q -= 32
	}
	w.writeBits(1, uint(q)+1)
}

func (w *bitWriter) flushFullBytes() {
	for w.nbit >= 8 {
		w.buf = append(w.buf, byte(w.acc>>56))
		w.acc <<= 8
		w.nbit -= 8
	}
}

func (w *bitWriter) alignByte() {
	w.flushFullBytes()
	if w.nbit > 0 {
		w.buf = append(w.buf, byte(w.acc>>56))
		w.acc = 0
		w.nbit = 0
	}
}

func (w *bitWriter) bytes() []byte {
	w.flushFullBytes()
	return w.buf
}
