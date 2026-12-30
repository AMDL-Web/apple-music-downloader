package media

import (
	"fmt"
	"sync"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

const (
	// Enough for 64 full 24-bit stereo blocks plus frame headers. Discard
	// unusual multichannel/large batches instead of pinning them across tracks.
	maxFLACWorkerBuffer  = 2 << 20
	maxFLACEncoderFrames = 1 << 30
)

type flacEncoderKey struct {
	sampleRate, bitDepth, channels, compressionLevel int
}

func (k flacEncoderKey) newEncoder() (*flacpcm.FrameEncoder, error) {
	return flacpcm.NewFrameEncoder(flacpcm.Config{
		SampleRate: k.sampleRate, BitDepth: k.bitDepth, Channels: k.channels,
		CompressionLevel: k.compressionLevel, SkipMD5: true,
	})
}

// Pool complete workers so the codec keys travel with their scratch space.
// Check keys on checkout instead of keeping an unbounded map of pools indexed
// by arbitrary sample rates and decoder cookies.
var flacWorkerPool = sync.Pool{New: func() any { return new(flacWorkerResult) }}

func acquireFLACWorker(params ammp4.ALACParams, key flacEncoderKey) (*flacWorkerResult, error) {
	r := flacWorkerPool.Get().(*flacWorkerResult)
	if err := r.prepare(params, key); err != nil {
		releaseFLACWorker(r)
		return nil, err
	}
	return r, nil
}

func (r *flacWorkerResult) prepare(params ammp4.ALACParams, key flacEncoderKey) error {
	if r.dec == nil || r.dec.Params() != params {
		dec, err := ammp4.NewALACDecoder(params)
		if err != nil {
			return fmt.Errorf("init ALAC decoder: %w", err)
		}
		r.dec = dec
	}
	if r.enc == nil || r.key != key || r.encFrameNum >= maxFLACEncoderFrames {
		return r.resetEncoder(key)
	}
	return nil
}

func (r *flacWorkerResult) resetEncoder(key flacEncoderKey) error {
	enc, err := key.newEncoder()
	if err != nil {
		return fmt.Errorf("init FLAC frame encoder: %w", err)
	}
	r.enc, r.key, r.encFrameNum = enc, key, 0
	return nil
}

// Each pooled encoder sees one continuous sequence of complete blocks. No
// partial input, declared total, MD5, or Finalize state crosses track boundaries.
// go-flac advances its number only after emit succeeds. Discard the encoder
// on a failed write (including callback errors) or a panic.
func (r *flacWorkerResult) writeBlock(pcm []byte, emit func([]byte, int) error) error {
	if len(pcm) != flacEncoderBlockSize*r.key.channels*((r.key.bitDepth+7)/8) {
		return fmt.Errorf("flac: incomplete PCM block of %d bytes", len(pcm))
	}
	if r.enc == nil || r.encFrameNum >= maxFLACEncoderFrames {
		if err := r.resetEncoder(r.key); err != nil {
			return err
		}
	}
	enc := r.enc
	r.enc = nil
	count, err := enc.Write(pcm, emit)
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("flac: encoder emitted %d frames for one block", count)
	}
	r.encFrameNum++
	r.enc = enc
	return nil
}

func (r *flacWorkerResult) resetWave() {
	for ch := range r.planar {
		r.planar[ch] = r.planar[ch][:0]
	}
	r.pcmBuf = r.pcmBuf[:0]
	r.frameBuf = r.frameBuf[:0]
	r.frames = r.frames[:0]
	r.tailPCM = nil
	r.encodedLen = 0
	r.irregular = false
	r.err = nil
	r.failedIndex = 0
}

func (r *flacWorkerResult) recycle() {
	if r.err != nil || r.encFrameNum >= maxFLACEncoderFrames {
		r.enc = nil
	}
	if r.err != nil || (r.dec != nil && r.dec.Params().MaxSamplesPerFrame > flacEncoderBlockSize) {
		r.dec = nil
	}
	r.resetWave()
	for ch := range r.planar {
		if cap(r.planar[ch]) > maxFLACWorkerBuffer/8 {
			r.planar[ch] = nil
		}
	}
	if cap(r.pcmBuf) > maxFLACWorkerBuffer {
		r.pcmBuf = nil
	}
	if cap(r.frameBuf) > maxFLACWorkerBuffer {
		r.frameBuf = nil
	}
	if cap(r.frames) > flacBatchChunkPackets {
		r.frames = nil
	}
}

func releaseFLACWorker(r *flacWorkerResult) {
	r.recycle()
	flacWorkerPool.Put(r)
}
