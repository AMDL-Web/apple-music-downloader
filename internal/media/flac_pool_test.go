package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"testing/synctest"
	"time"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

func TestResolveFLACWorkerCount(t *testing.T) {
	t.Parallel()
	const minPair = 2 * flacMinPacketsPerWorker
	for _, tc := range []struct {
		name                  string
		active, maxW, packets int
		constrained           bool
		want                  int
	}{
		{"two CPUs at threshold", 1, 2, minPair, false, 2},
		{"packet bound", 1, 8, 4*flacMinPacketsPerWorker - 1, false, 3},
		{"CPU bound", 1, 4, flacBatchChunkPackets, false, 4},
		{"another track", 2, 16, flacBatchChunkPackets, false, 1},
		{"busy batch", 6, 32, flacBatchChunkPackets, false, 1},
		{"memory limit", 1, 8, flacBatchChunkPackets, true, 1},
		{"one CPU", 1, 1, flacBatchChunkPackets, false, 1},
		{"short wave", 1, 8, minPair - 1, false, 1},
		{"empty wave", 1, 8, 0, false, 1},
	} {
		if got := resolveFLACWorkerCount(tc.active, tc.maxW, tc.packets, tc.constrained); got != tc.want {
			t.Errorf("%s: got %d workers, want %d", tc.name, got, tc.want)
		}
	}
}

func TestResolveFLACMaxWorkers(t *testing.T) {
	t.Parallel()
	procs := runtime.GOMAXPROCS(0)
	for _, tc := range []struct{ requested, want int }{
		{-1, min(procs, 8)}, {0, min(procs, 8)}, {1, 1}, {12, min(procs, 12)}, {procs + 1, procs},
	} {
		if got := resolveFLACMaxWorkers(tc.requested); got != tc.want {
			t.Errorf("requested %d on %d CPUs: got %d workers, want %d", tc.requested, procs, got, tc.want)
		}
	}
}

// Runs alone so another test cannot influence the process-wide stream count.
func TestFLACStreamsWithStaggeredPackets(t *testing.T) {
	cfg := flacStreamConfig{sampleRate: 48000, alacParams: ammp4.ALACParams{
		MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 16,
	}}
	checkActive := func(want int32) {
		t.Helper()
		if got := activeFLACStreams.Load(); got != want {
			t.Fatalf("active streams = %d, want %d", got, want)
		}
	}
	if w, err := newFLACStreamWriter(cfg); err == nil {
		w.Abort()
		t.Fatal("opened an empty output path")
	}
	checkActive(0)
	open := func() *flacStreamWriter {
		t.Helper()
		cfg.dstPath = filepath.Join(t.TempDir(), "track.flac")
		w, err := newFLACStreamWriter(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(w.Abort)
		w.constrained = false
		return w
	}
	packets := make([][]byte, 48)
	pkt := buildTestALACEscapePacket(flacEncoderBlockSize, 16, 10, false)
	for i := range packets {
		packets[i] = pkt
	}
	write := func(w *flacStreamWriter, want int) {
		t.Helper()
		if err := w.WriteALACPackets(t.Context(), packets, int(w.frameNum), 0); err != nil {
			t.Fatal(err)
		}
		if got := len(w.workers); got != want {
			t.Fatalf("workers = %d, want %d", got, want)
		}
	}
	first := open()
	// Make the first scheduling decision race deterministically with a
	// second stream opening, before any parallel buffers are allocated.
	var last *flacStreamWriter
	streamCount := func() int32 {
		n := activeFLACStreams.Load()
		if last == nil {
			last = open()
		}
		return n
	}
	if err := first.writeWave(t.Context(), packets, 0, streamCount, 8); err != nil {
		t.Fatal(err)
	}
	if len(first.workers) != 1 {
		t.Fatal("kept expanding after a second stream opened")
	}
	checkActive(2)
	for range 2 {
		write(first, 1)
		write(last, 1)
		checkActive(2)
	}
	if _, err := first.Finalize(); err != nil {
		t.Fatal(err)
	}
	first.Abort()
	if _, err := first.Finalize(); err == nil {
		t.Fatal("finalized twice")
	}
	checkActive(1)
	limit := min(runtime.GOMAXPROCS(0), 8)
	write(last, limit)
	// The progressive path receives the host-wide decryption budget.
	handler := progressiveFLACSampleHandler{writer: last, opts: decryptToFlatOptions{workers: 24}}
	if err := handler.OnSamples(t.Context(), packets, int(last.frameNum)); err != nil {
		t.Fatal(err)
	}
	if got := len(last.workers); got != limit {
		t.Fatalf("progressive workers = %d, want %d", got, limit)
	}
	last.Abort()
	last.Abort()
	checkActive(0)
	empty := open()
	if _, err := empty.Finalize(); err == nil {
		t.Fatal("finalized empty stream")
	}
	empty.Abort()
	checkActive(0)
}

// Run alone to exercise the global cache through actual stream lifetimes.
// Runtime cleanups execute outside synctest, so observe them after the bubble.
func TestFLACWorkerCacheBoundAndIdleCleanup(t *testing.T) {
	pool := &flacWorkerPool
	idle := func() int {
		pool.mu.Lock()
		defer pool.mu.Unlock()
		return pool.n
	}
	synctest.Test(t, func(t *testing.T) {
		cfg := flacStreamConfig{sampleRate: 48000, alacParams: ammp4.ALACParams{
			MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 16,
		}}
		// Drain any previous idle workers, then return more than the cap
		// while one stream is still waiting for its next fragment.
		var writers [maxIdleFLACWorkers + 2]*flacStreamWriter
		for i := range writers {
			cfg.dstPath = filepath.Join(t.TempDir(), "track.flac")
			w, err := newFLACStreamWriter(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(w.Abort)
			writers[i] = w
		}
		want := writers[maxIdleFLACWorkers-1].workers[0]
		for _, w := range writers[:len(writers)-1] {
			w.Abort()
		}
		runtime.GC()
		runtime.GC()
		if got := idle(); got != 8 {
			t.Fatalf("retained %d idle workers with one active stream, want 8", got)
		}
		if got := pool.get(); got != want {
			t.Fatal("did not reuse most recently cached worker")
		}
		releaseFLACWorker(want)
		writers[len(writers)-1].Abort()
	})
	runtime.GC()
	runtime.GC()
	// GC queues cleanups asynchronously. Give the runtime a chance to run
	// them without causing any further collections.
	deadline := time.Now().Add(5 * time.Second)
	for idle() != 0 && time.Now().Before(deadline) {
		runtime.Gosched()
	}
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if pool.n != 0 || pool.idle != [maxIdleFLACWorkers]*flacWorkerResult{} {
		t.Fatalf("cache retained workers after idle GC: %d idle, %d canaries", pool.n, pool.live)
	}
}

// Exercise the checkout/return operations directly, independent of cache hits.
func TestFLACWorkerReuseAndRetirement(t *testing.T) {
	t.Parallel()
	params := ammp4.ALACParams{MaxSamplesPerFrame: 4096, Channels: 2, SampleSize: 16, SampleRate: 44100}
	key := flacEncoderKey{44100, 16, 2, 5}
	var r flacWorkerResult
	prepare := func() {
		t.Helper()
		if err := r.prepare(params, key); err != nil {
			t.Fatal(err)
		}
	}
	prepare()
	dec, enc := r.dec, r.enc
	chans := [][]int32{make([]int32, 4096), make([]int32, 4096)}
	checkEncode := func(number uint64, wantByte byte) {
		t.Helper()
		frame, err := r.enc.EncodePlanar(chans, 4096, number, nil)
		if err != nil {
			t.Fatal(err)
		}
		if frame[4] != wantByte {
			t.Fatalf("encoded frame number lead byte = %#x, want %#x (frameNum=%d)", frame[4], wantByte, number)
		}
	}
	checkEncode(0, 0)
	checkEncode(127, 127)
	checkEncode(128, 0xC2) // 2-byte UTF-8 lead byte for 128
	r.recycle()
	prepare()
	if r.dec != dec || r.enc != enc {
		t.Fatal("same format discarded reusable codecs")
	}
	checkEncode(1, 1)
	params.RiceLimit = 14
	prepare()
	if r.dec == dec || r.dec.Params() != params || r.enc != enc {
		t.Fatal("changed ALAC cookie did not replace just the decoder")
	}
	key.compressionLevel = 0
	prepare()
	if r.enc == enc {
		t.Fatal("compression change retained previous encoder")
	}
	r.md5Bufs[0] = make([]byte, maxFLACWorkerBuffer+1)
	r.md5Bufs[1] = make([]byte, maxFLACWorkerBuffer+1)
	r.frameBuf = make([]byte, maxFLACWorkerBuffer+1)
	r.rgSlice.fullSubEnergies = make([]float64, flacBatchChunkPackets*2+1)
	r.err = errors.New("output failed")
	r.recycle()
	if r.enc != nil || r.dec != nil || r.md5Bufs[0] != nil || r.md5Bufs[1] != nil || r.frameBuf != nil || r.rgSlice.fullSubEnergies != nil {
		t.Fatal("failed worker retained codecs or oversized storage")
	}
}

func TestFLACWriterReleasesWorkersOnFailureAndAbort(t *testing.T) {
	t.Parallel()
	cfg := flacStreamConfig{dstPath: filepath.Join(t.TempDir(), "track.flac"), sampleRate: 48000,
		alacParams: ammp4.ALACParams{MaxSamplesPerFrame: 4096, Channels: 2, SampleSize: 16}}
	pkt := buildTestALACEscapePacket(4096, 16, 10, false)
	packets := make([][]byte, 16)
	for i := range packets {
		packets[i] = pkt
	}
	for _, mode := range []string{"empty", "decode", "abort", "success"} {
		w, err := newFLACStreamWriter(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(w.Abort)
		switch mode {
		case "empty":
			if _, err := w.Finalize(); err == nil {
				t.Fatal("empty track succeeded")
			}
		case "decode":
			bad := append([][]byte(nil), packets...)
			bad[len(bad)-1] = []byte{1}
			if err := w.WriteALACPackets(t.Context(), bad, 0, 4); err == nil {
				t.Fatal("bad packet succeeded")
			}
			w.Abort()
		default:
			if err := w.WriteALACPackets(t.Context(), packets, 0, 4); err != nil {
				t.Fatal(err)
			}
			if mode == "abort" {
				w.Abort()
			} else if _, err := w.Finalize(); err != nil {
				t.Fatal(err)
			}
		}
		if !w.closed || w.workers != nil || w.bw != nil || w.dstFile != nil {
			t.Fatalf("%s: retained stream resources", mode)
		}
		w.Abort()
		if err := w.WriteALACPackets(t.Context(), packets, 0, 1); err == nil {
			t.Fatalf("%s: write after close", mode)
		}
		if _, err := w.Finalize(); err == nil {
			t.Fatalf("%s: double finalize", mode)
		}
	}
}

func TestFLACWorkerWavesPreserveReplayGain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		depth, rate, level int
		irregular          bool
	}{{16, 44100, 0, false}, {24, 96000, 5, true}, {24, 48000, 5, false}, {16, 44100, 8, true}} {
		t.Run(fmt.Sprintf("%d-%d-L%d", tc.depth, tc.rate, tc.level), func(t *testing.T) {
			t.Parallel()
			cfg := flacStreamConfig{dstPath: filepath.Join(t.TempDir(), "stream.flac"), sampleRate: tc.rate, compressionLevel: tc.level, measureReplayGain: true,
				alacParams: ammp4.ALACParams{MaxSamplesPerFrame: 4096, Channels: 2, SampleSize: uint8(tc.depth), SampleRate: uint32(tc.rate)}}
			packets := make([][]byte, 42)
			for i := range packets {
				n := flacEncoderBlockSize
				if tc.irregular && i == 36 {
					n = 2099
				}
				if i == len(packets)-1 {
					n = 975
				}
				packets[i] = buildTestALACEscapePacket(n, tc.depth, i*123, false)
			}
			// Grow, shrink and grow the active worker set, then finish with
			// an irregular or short packet in the last wave.
			var reference []byte
			for _, run := range []struct {
				workers int
				compete bool
			}{{1, false}, {4, false}, {4, true}} {
				w, err := newFLACStreamWriter(cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer w.Abort()
				first := w.workers[0]
				dec, enc := first.dec, first.enc
				// Force a sibling track to arrive and leave between waves,
				// independent of concurrent tests and host limits.
				if run.compete {
					w.constrained = false
				}
				start := 0
				for wave, end := range []int{16, 24, 42} {
					if run.compete {
						active := [...]int32{1, 2, 1}[wave]
						err = w.writeWave(t.Context(), packets[start:end], start, func() int32 { return active }, run.workers)
					} else {
						err = w.WriteALACPackets(t.Context(), packets[start:end], start, run.workers)
					}
					if err != nil {
						t.Fatal(err)
					}
					if want := [...]int{4, 1, 4}[wave]; run.compete && len(w.workers) != want {
						t.Fatalf("wave %d: retained %d workers, want %d", wave, len(w.workers), want)
					}
					if w.workers[0] != first || first.dec != dec || first.enc != enc {
						t.Fatalf("wave %d rebuilt the sequential codecs", wave)
					}
					start = end
				}
				res, err := w.Finalize()
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(cfg.dstPath)
				if err != nil {
					t.Fatal(err)
				}
				if reference == nil {
					reference = data
				} else if !bytes.Equal(reference, data) {
					t.Fatal("stream changed across tracks or worker counts")
				}
				pcm, _, err := flacpcm.DecodeInterleaved(bytes.NewReader(data))
				if err != nil {
					t.Fatalf("decode/MD5 mismatch: %v", err)
				}
				m, err := newLoudnessMeter(tc.rate, 2, tc.depth)
				if err != nil {
					t.Fatal(err)
				}
				m.WriteInterleavedLE(pcm)
				want, ok := m.Result()
				if !ok || res.Loudness == nil {
					t.Fatalf("missing loudness result: got=%v wantOK=%v", res.Loudness, ok)
				}
				assertTrackLoudnessClose(t, fmt.Sprintf("workers=%d compete=%v", run.workers, run.compete), *res.Loudness, want, 1e-6)
			}
		})
	}
}

func TestFLACStreamParallelCancelRetryPreservesMD5AndBatchClear(t *testing.T) {
	t.Parallel()

	// 1. Verify alacBatchScratch.reset clears pkts across full capacity, not just len,
	// without reading from the pooled scratch after returning it to sync.Pool.
	s := acquireALACBatchScratch()
	big := make([]byte, maxPooledALACBatchBytes+1)
	s.data = big
	s.pkts = [][]byte{big[:10], big[10:20], big[20:30]}
	s.pkts = s.pkts[:1] // simulate short final batch after larger batch
	s.reset()
	backing := s.pkts[:cap(s.pkts)]
	for i, p := range backing {
		if p != nil {
			t.Fatalf("alacBatchScratch.reset retained pkts[%d] beyond len", i)
		}
	}
	if s.data != nil {
		t.Fatalf("alacBatchScratch.reset retained oversized data buffer (cap=%d)", cap(s.data))
	}
	releaseALACBatchScratch(s)

	// 2. Verify a cancelled parallel wave does not advance md5Slot onto an in-flight MD5 buffer.
	packets := make([][]byte, 16)
	for i := range packets {
		packets[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 24, i*flacEncoderBlockSize, false)
	}
	cfg := flacStreamConfig{
		dstPath:          filepath.Join(t.TempDir(), "retry.flac"),
		alacParams:       ammp4.ALACParams{MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 24, SampleRate: 48000},
		sampleRate:       48000,
		compressionLevel: 5,
	}
	w, err := newFLACStreamWriter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Abort()

	if err := w.writeWave(t.Context(), packets, 0, func() int32 { return 1 }, 4); err != nil {
		t.Fatalf("wave 1: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := w.writeWave(canceledCtx, packets, len(packets), func() int32 { return 1 }, 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wave 2 err = %v, want context.Canceled", err)
	}
	if err := w.writeWave(t.Context(), packets, len(packets), func() int32 { return 1 }, 4); err != nil {
		t.Fatalf("retried wave 2: %v", err)
	}
	if _, err := w.Finalize(); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	raw, err := os.ReadFile(cfg.dstPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := flacpcm.DecodeInterleaved(bytes.NewReader(raw)); err != nil {
		t.Fatalf("FLAC MD5/decode verification failed after cancel+retry: %v", err)
	}
}
