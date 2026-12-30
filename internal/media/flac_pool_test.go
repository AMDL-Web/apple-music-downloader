package media

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

// Exercise the checkout/return operations directly. sync.Pool can discard
// any Put (including under -race), so a test cannot depend on its hit rate.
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
	pcm := make([]byte, 4096*4)
	write := func(number byte) {
		t.Helper()
		if err := r.writeBlock(pcm, func(frame []byte, blockSize int) error {
			if frame[4] != number || blockSize != 4096 || r.encFrameNum != uint64(number) {
				return fmt.Errorf("got encoded number %d, tracked %d, block %d, want number %d", frame[4], r.encFrameNum, blockSize, number)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	write(0)
	r.recycle()
	prepare()
	if r.dec != dec || r.enc != enc {
		t.Fatal("same format discarded reusable codecs")
	}
	write(1)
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
	write(0)
	enc = r.enc
	r.encFrameNum = maxFLACEncoderFrames
	write(0)
	if r.enc == enc {
		t.Fatal("exhausted encoder not replaced")
	}
	fail := errors.New("output failed")
	if err := r.writeBlock(pcm, func([]byte, int) error { return fail }); !errors.Is(err, fail) {
		t.Fatalf("emit error = %v", err)
	}
	if r.enc != nil {
		t.Fatal("failed encoder retained")
	}
	write(0)
	r.pcmBuf = make([]byte, maxFLACWorkerBuffer+1)
	r.tailPCM = r.pcmBuf[len(r.pcmBuf)-1:]
	r.frameBuf = make([]byte, maxFLACWorkerBuffer+1)
	r.planar[0] = make([]int32, maxFLACWorkerBuffer/8+1)
	r.err = fail
	r.recycle()
	if r.enc != nil || r.dec != nil || r.pcmBuf != nil || r.tailPCM != nil || r.frameBuf != nil || r.planar[0] != nil {
		t.Fatal("failed worker retained codecs, oversized storage or a tail alias")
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
			for _, workers := range []int{1, 4, 4} {
				w, err := newFLACStreamWriter(cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer w.Abort()
				start := 0
				for _, end := range []int{16, 24, 42} {
					if err := w.WriteALACPackets(t.Context(), packets[start:end], start, workers); err != nil {
						t.Fatal(err)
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
				if !ok || !reflect.DeepEqual(res.Loudness, &want) {
					t.Fatalf("ordered planar result %+v, want decoded PCM result %+v", res.Loudness, want)
				}
			}
		})
	}
}
