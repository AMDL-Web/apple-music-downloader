package media

import (
	"fmt"
	"runtime"
	"sync"

	"amdl/internal/flacenc"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

const (
	// Enough for 64 full 24-bit stereo blocks plus frame headers. Discard
	// unusual multichannel/large batches instead of pinning them across tracks.
	maxFLACWorkerBuffer = 2 << 20
	maxIdleFLACWorkers  = 8
)

type flacEncoderKey struct {
	sampleRate, bitDepth, channels, compressionLevel int
}

func (k flacEncoderKey) newEncoder() (*flacenc.FrameEncoder, error) {
	return flacenc.NewFrameEncoder(flacenc.Config{
		SampleRate:       k.sampleRate,
		BitDepth:         k.bitDepth,
		Channels:         k.channels,
		CompressionLevel: k.compressionLevel,
	})
}

// Keep a single bounded stack across formats and CPUs. Codec keys travel with
// the scratch buffers and are checked on checkout.
var flacWorkerPool flacWorkerCache

type flacWorkerCache struct {
	mu   sync.Mutex
	idle [maxIdleFLACWorkers]*flacWorkerResult
	n    int

	canaries sync.Pool
	live     int
}

func (p *flacWorkerCache) get() *flacWorkerResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n == 0 {
		return nil
	}
	p.n--
	r := p.idle[p.n]
	p.idle[p.n] = nil
	return r
}

func (p *flacWorkerCache) put(r *flacWorkerResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.n < len(p.idle) {
		p.idle[p.n] = r
		p.n++
	}
	// The last closing stream always returns at least its primary worker.
	// Refresh expiry even when that worker doesn't fit in the cache.
	if activeFLACStreams.Load() != 0 {
		return
	}
	token := p.canaries.Get()
	if token == nil {
		// Avoid tiny allocations, which may share another object's lifetime.
		marker := new([32]byte)
		p.live++
		runtime.AddCleanup(marker, (*flacWorkerCache).expire, p)
		token = marker
	}
	p.canaries.Put(token)
}

func (p *flacWorkerCache) expire() {
	p.mu.Lock()
	defer p.mu.Unlock()
	// sync.Pool can keep a separate token per P. A delayed cleanup from a
	// previous idle period must not evict a newer batch's hot encoders.
	p.live--
	if p.live == 0 && activeFLACStreams.Load() == 0 {
		clear(p.idle[:])
		p.n = 0
	}
}

func acquireFLACWorker(params ammp4.ALACParams, key flacEncoderKey) (*flacWorkerResult, error) {
	r := flacWorkerPool.get()
	if r == nil {
		r = new(flacWorkerResult)
	}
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
	if r.enc == nil || r.key != key {
		enc, err := key.newEncoder()
		if err != nil {
			return fmt.Errorf("init FLAC frame encoder: %w", err)
		}
		r.enc, r.key = enc, key
	}
	return nil
}

func (r *flacWorkerResult) resetWave(slot int) {
	for ch := range r.planar {
		r.planar[ch] = r.planar[ch][:0]
	}
	r.md5Bufs[slot] = r.md5Bufs[slot][:0]
	r.frameBuf = r.frameBuf[:0]
	r.frames = r.frames[:0]
	r.tailLen = 0
	r.encodedLen = 0
	r.irregular = false
	r.err = nil
	r.failedIndex = 0
}

func (r *flacWorkerResult) recycle() {
	if r.err != nil {
		r.enc = nil
	}
	if r.err != nil || (r.dec != nil && r.dec.Params().MaxSamplesPerFrame > flacEncoderBlockSize) {
		r.dec = nil
	}
	for ch := range r.planar {
		r.planar[ch] = r.planar[ch][:0]
		if cap(r.planar[ch]) > maxFLACWorkerBuffer/8 {
			r.planar[ch] = nil
		}
	}
	for s := range r.md5Bufs {
		r.md5Bufs[s] = r.md5Bufs[s][:0]
		if cap(r.md5Bufs[s]) > maxFLACWorkerBuffer {
			r.md5Bufs[s] = nil
		}
	}
	r.frameBuf = r.frameBuf[:0]
	if cap(r.frameBuf) > maxFLACWorkerBuffer {
		r.frameBuf = nil
	}
	r.frames = r.frames[:0]
	if cap(r.frames) > flacBatchChunkPackets {
		r.frames = nil
	}
	r.tailLen = 0
	if cap(r.tailPlanar) > flacenc.MaxChannels {
		r.tailPlanar = nil
	} else {
		for ch := range r.tailPlanar {
			if cap(r.tailPlanar[ch]) > flacEncoderBlockSize {
				r.tailPlanar[ch] = nil
			}
		}
	}
	r.encodedLen = 0
	r.irregular = false
	r.err = nil
	r.failedIndex = 0
}

func releaseFLACWorker(r *flacWorkerResult) {
	r.recycle()
	flacWorkerPool.put(r)
}
