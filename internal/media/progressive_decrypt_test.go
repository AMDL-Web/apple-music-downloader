package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"amdl/internal/config"
	ammp4 "github.com/AMDL-Web/amcore-go/mp4"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

func TestDecryptToFlatAudioFileParallelALACDeterminismAndRepair(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}

	// Build a multi-second ALAC fixture with enough samples per fragment to fan
	// out across multiple workers (6s at 96kHz ≈ 140 packets in one fragment).
	plain := generateFragmentedALAC(t, "6", 96000, "s32p", "")
	f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatal(err)
	}
	entry := f.Init.Moov.Traks[0].Mdia.Minf.Stbl.Stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	params, _, err := extractALACParamsFromAudioEntry(entry)
	if err != nil {
		t.Fatal(err)
	}

	// Subtest 1: break multiple ALAC terminators spread across the fragment so
	// different worker shards each patch packets in place.
	t.Run("parallel-in-place-repair-parity", func(t *testing.T) {
		t.Parallel()
		fCopy, err := mp4ff.DecodeFile(bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		frag := fCopy.Segments[0].Fragments[0]
		samples := frag.Moof.Traf.Trun.GetSamples()
		var off uint64
		brokenCount := 0
		for i, s := range samples {
			end := off + uint64(s.Size)
			if i%7 == 2 {
				pkt := frag.Mdat.Data[off:end]
				if bodyEnd := ammp4.FindALACBodyEndBit(pkt, params); bodyEnd >= 0 && ammp4.HasALACEndTag(pkt, bodyEnd) {
					for b := range 3 {
						bitPos := bodyEnd + b
						pkt[bitPos/8] &^= 1 << uint(7-(bitPos&7))
					}
					brokenCount++
				}
			}
			off = end
		}
		if brokenCount < 5 {
			t.Fatalf("expected >=5 broken terminators, got %d", brokenCount)
		}
		var brokenBuf bytes.Buffer
		if err := fCopy.Encode(&brokenBuf); err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		cfg := config.Default()
		cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
		proc := newMP4Processor(cfg)

		var wantBytes []byte
		var wantRes progressiveMuxResult
		for _, workers := range []int{1, 2, 4, 8} {
			outPath := filepath.Join(tmp, fmt.Sprintf("repaired-w%d.m4a", workers))
			res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(brokenBuf.Bytes()), outPath, identityKeySource, decryptToFlatOptions{
				verifyInline: true,
				workers:      workers,
			})
			if err != nil {
				t.Fatalf("workers=%d: %v", workers, err)
			}
			if !res.usedPureGo || !res.check.verified || res.check.err != nil || res.check.repairedPackets != brokenCount {
				t.Fatalf("workers=%d: res=%+v want repaired=%d", workers, res, brokenCount)
			}
			if err := ammp4.VerifyMP4FileLayout(context.Background(), outPath); err != nil {
				t.Fatalf("workers=%d: VerifyMP4FileLayout: %v", workers, err)
			}
			gotBytes, err := os.ReadFile(outPath)
			if err != nil {
				t.Fatal(err)
			}
			if wantBytes == nil {
				wantBytes = gotBytes
				wantRes = res
			} else {
				if res != wantRes {
					t.Fatalf("workers=%d: res=%+v want %+v", workers, res, wantRes)
				}
				if !bytes.Equal(gotBytes, wantBytes) {
					t.Fatalf("workers=%d: output M4A differs from workers=1", workers)
				}
			}
		}
	})

	// Subtest 2: corrupt multiple packets across different shards and confirm
	// parallel merge always reports the lowest-numbered corrupt packet.
	t.Run("parallel-parse-error-determinism", func(t *testing.T) {
		t.Parallel()
		fCopy, err := mp4ff.DecodeFile(bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		frag := fCopy.Segments[0].Fragments[0]
		samples := frag.Moof.Traf.Trun.GetSamples()
		if len(samples) < 80 {
			t.Fatalf("need >=80 samples, got %d", len(samples))
		}
		corruptIndices := map[int]bool{19: true, 47: true, 73: true}
		var off uint64
		for i, s := range samples {
			end := off + uint64(s.Size)
			if corruptIndices[i] {
				for j := off; j < end; j++ {
					frag.Mdat.Data[j] = 0x40
				}
			}
			off = end
		}
		var corruptBuf bytes.Buffer
		if err := fCopy.Encode(&corruptBuf); err != nil {
			t.Fatal(err)
		}

		tmp := t.TempDir()
		cfg := config.Default()
		cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
		proc := newMP4Processor(cfg)

		wantErrSubstr := fmt.Sprintf("ALAC packet 20 of %d does not parse", len(samples))
		for _, workers := range []int{1, 2, 4, 8} {
			outPath := filepath.Join(tmp, fmt.Sprintf("corrupt-w%d.m4a", workers))
			res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(corruptBuf.Bytes()), outPath, identityKeySource, decryptToFlatOptions{
				verifyInline: true,
				workers:      workers,
			})
			if err != nil {
				t.Fatalf("workers=%d: %v", workers, err)
			}
			if !res.check.verified || res.check.err == nil || !strings.Contains(res.check.err.Error(), wantErrSubstr) {
				t.Fatalf("workers=%d: check.err=%v want substring %q", workers, res.check.err, wantErrSubstr)
			}
		}
	})
}

func TestDecryptToFlatAudioFileEdgeCasesAndGuards(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	cfg := config.Default()
	cfg.Tools.FFmpeg = "ffmpeg"
	proc := newMP4Processor(cfg)

	t.Run("ffmpeg-fallback-multi-entry-edts", func(t *testing.T) {
		t.Parallel()
		alacRaw := generateFragmentedALAC(t, "1", 44100, "s16p", "")
		f, err := mp4ff.DecodeFile(bytes.NewReader(alacRaw))
		if err != nil {
			t.Fatal(err)
		}
		edts := &mp4ff.EdtsBox{}
		edts.AddChild(&mp4ff.ElstBox{Entries: []mp4ff.ElstEntry{
			{SegmentDuration: 1000, MediaTime: -1, MediaRateInteger: 1},
			{SegmentDuration: 44100, MediaTime: 0, MediaRateInteger: 1},
		}})
		f.Init.Moov.Traks[0].AddChild(edts)
		var withEdts bytes.Buffer
		if err := f.Encode(&withEdts); err != nil {
			t.Fatal(err)
		}
		outPath := filepath.Join(t.TempDir(), "direct-fallback.m4a")
		afterInputCalled := false
		res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(withEdts.Bytes()), outPath, identityKeySource, decryptToFlatOptions{
			verifyInline: true,
			afterInput:   func() { afterInputCalled = true },
		})
		if err != nil {
			t.Fatalf("decryptToFlatAudioFile fallback: %v", err)
		}
		if res.usedPureGo {
			t.Fatal("expected ffmpeg fallback")
		}
		if !afterInputCalled {
			t.Fatal("afterInput was not called on fallback path")
		}
		if err := proc.checkIntegrityFile(context.Background(), outPath); err != nil {
			t.Fatalf("fallback output invalid: %v", err)
		}
	})

	t.Run("plausibility-failure-returns-sentinel", func(t *testing.T) {
		t.Parallel()
		plain := generateFragmentedALAC(t, "2", 44100, "s16p", "500000")
		f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		for _, seg := range f.Segments {
			for _, frag := range seg.Fragments {
				for i := range frag.Mdat.Data {
					frag.Mdat.Data[i] ^= 0x5a
				}
			}
		}
		var enc bytes.Buffer
		if err := f.Encode(&enc); err != nil {
			t.Fatal(err)
		}
		badKey := func(_ int, _ bool) (ammp4.SampleDecrypter, error) {
			return ammp4.NewFairPlayDecrypter(xorSampleDecrypter{mask: 0x11})
		}
		outPath := filepath.Join(t.TempDir(), "bad-key.m4a")
		_, err = proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(enc.Bytes()), outPath, badKey, decryptToFlatOptions{
			verifyInline: true,
		})
		if !errors.Is(err, ammp4.ErrPlausibilityFailed) {
			t.Fatalf("err = %v, want ErrPlausibilityFailed", err)
		}
	})

	t.Run("oversized-moof-rejected", func(t *testing.T) {
		t.Parallel()
		plain := generateFragmentedALAC(t, "1", 44100, "s16p", "")
		f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
		if err != nil {
			t.Fatal(err)
		}
		var bad bytes.Buffer
		if err := f.Init.Encode(&bad); err != nil {
			t.Fatal(err)
		}
		var hdr [8]byte
		binary.BigEndian.PutUint32(hdr[0:4], ammp4.MaxMetaBoxBytes+1)
		copy(hdr[4:8], "moof")
		bad.Write(hdr[:])

		outPath := filepath.Join(t.TempDir(), "oversized-moof.m4a")
		_, err = proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(bad.Bytes()), outPath, identityKeySource, decryptToFlatOptions{
			verifyInline: true,
		})
		if err == nil || !strings.Contains(err.Error(), "exceeds limit") {
			t.Fatalf("err = %v, want exceeds limit", err)
		}
	})

	t.Run("canceled-context-stops-promptly", func(t *testing.T) {
		t.Parallel()
		plain := generateFragmentedALAC(t, "3", 48000, "s32p", "1000000")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		outPath := filepath.Join(t.TempDir(), "canceled.m4a")
		_, err := proc.decryptToFlatAudioFile(ctx, bytes.NewReader(plain), outPath, identityKeySource, decryptToFlatOptions{
			verifyInline: true,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestDecryptToFlatAudioFileConcurrentStreamsBitExact(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	key := make([]byte, 16)
	iv := make([]byte, 8)
	kid := mp4ff.UUID(make([]byte, 16))
	for _, b := range [][]byte{key, iv, kid} {
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
	}
	plain := generateFragmentedALAC(t, "4", 96000, "s32p", "1000000")
	fixture := buildEncryptedFixture(t, plain, key, iv, kid)
	keyOf := cencKeySourceForFixture(t, key)

	tmp := t.TempDir()
	plainPath := filepath.Join(tmp, "ref.m4a")
	if err := os.WriteFile(plainPath, plain, 0o644); err != nil {
		t.Fatal(err)
	}
	wantPCM := decodePCMSHA256(t, plainPath)

	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	proc := newMP4Processor(cfg)

	const streams = 8
	var wg sync.WaitGroup
	hashes := make([][32]byte, streams)
	errs := make([]error, streams)
	for i := range streams {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			outPath := filepath.Join(tmp, fmt.Sprintf("stream-%d.m4a", idx))
			res, err := proc.decryptToFlatAudioFile(context.Background(), bytes.NewReader(fixture.raw), outPath, keyOf, decryptToFlatOptions{
				verifyInline: true,
			})
			if err != nil {
				errs[idx] = err
				return
			}
			if !res.usedPureGo || !res.check.verified || res.check.err != nil {
				errs[idx] = fmt.Errorf("unexpected res: %+v", res)
				return
			}
			raw, err := os.ReadFile(outPath)
			if err != nil {
				errs[idx] = err
				return
			}
			hashes[idx] = sha256.Sum256(raw)
		}(i)
	}
	wg.Wait()
	for i := range streams {
		if errs[i] != nil {
			t.Fatalf("stream %d failed: %v", i, errs[i])
		}
		if hashes[i] != hashes[0] {
			t.Fatalf("stream %d output hash %x != stream 0 hash %x", i, hashes[i], hashes[0])
		}
	}
	if gotPCM := decodePCMSHA256(t, filepath.Join(tmp, "stream-0.m4a")); gotPCM != wantPCM {
		t.Fatalf("PCM SHA-256 mismatch: got %x, want %x", gotPCM, wantPCM)
	}
	if got := activeDirectCompute.Load(); got != 0 {
		t.Fatalf("activeDirectCompute leaked: %d", got)
	}
}

type benchCBCSDecrypter struct {
	block cipher.Block
	iv    [aes.BlockSize]byte
	pool  sync.Pool
}

type ivSetter interface {
	SetIV(iv []byte)
}

func newBenchCBCSDecrypter(tb testing.TB, key, iv []byte) *benchCBCSDecrypter {
	tb.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		tb.Fatal(err)
	}
	d := &benchCBCSDecrypter{block: block}
	copy(d.iv[:], iv)
	d.pool = sync.Pool{
		New: func() any {
			var ivCopy [aes.BlockSize]byte
			copy(ivCopy[:], d.iv[:])
			return cipher.NewCBCDecrypter(block, ivCopy[:])
		},
	}
	return d
}

func (d *benchCBCSDecrypter) FastPath() bool { return true }

func (d *benchCBCSDecrypter) DecryptSample(sample []byte) {
	n := len(sample) &^ (aes.BlockSize - 1)
	if n == 0 {
		return
	}
	mode := d.pool.Get().(cipher.BlockMode)
	mode.(ivSetter).SetIV(d.iv[:])
	mode.CryptBlocks(sample[:n], sample[:n])
	d.pool.Put(mode)
}

func encryptPlainMP4WithBenchCBCS(tb testing.TB, plain, key, iv []byte) []byte {
	tb.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		tb.Fatal(err)
	}
	f, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		tb.Fatal(err)
	}
	var trex *mp4ff.TrexBox
	if f.Init != nil && f.Init.Moov != nil && f.Init.Moov.Mvex != nil && len(f.Init.Moov.Mvex.Trexs) > 0 {
		trex = f.Init.Moov.Mvex.Trexs[0]
	}
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			if frag.Moof == nil || frag.Mdat == nil || len(frag.Moof.Trafs) != 1 {
				continue
			}
			traf := frag.Moof.Trafs[0]
			var off uint64
			for _, trun := range traf.Truns {
				trun.AddSampleDefaultValues(traf.Tfhd, trex)
				for _, smp := range trun.GetSamples() {
					end := off + uint64(smp.Size)
					pkt := frag.Mdat.Data[off:end]
					n := len(pkt) &^ (aes.BlockSize - 1)
					if n > 0 {
						cipher.NewCBCEncrypter(block, iv).CryptBlocks(pkt[:n], pkt[:n])
					}
					off = end
				}
			}
		}
	}
	var out bytes.Buffer
	if err := f.Encode(&out); err != nil {
		tb.Fatal(err)
	}
	return out.Bytes()
}

func BenchmarkDecryptToFlatAudioFile(b *testing.B) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		b.Skip("ffmpeg not available")
	}
	key := bytes.Repeat([]byte{0x42}, 16)
	iv16 := bytes.Repeat([]byte{0x24}, 16)
	fpDec, err := ammp4.NewFairPlayDecrypter(newBenchCBCSDecrypter(b, key, iv16))
	if err != nil {
		b.Fatal(err)
	}
	cbcsKeyOf := func(int, bool) (ammp4.SampleDecrypter, error) { return fpDec, nil }

	tmp := b.TempDir()
	cfg := config.Default()
	cfg.Tools.FFmpeg = filepath.Join(tmp, "no-such-ffmpeg")
	proc := newMP4Processor(cfg)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		sr   int
		fmt  string
	}{
		{"ALAC_44k16b_60s", 44100, "s16p"},
		{"ALAC_96k24b_60s", 96000, "s32p"},
		{"ALAC_192k24b_60s", 192000, "s32p"},
	} {
		raw := encryptPlainMP4WithBenchCBCS(b, generateFragmentedALAC(b, "60", tc.sr, tc.fmt, "4000000"), key, iv16)
		for _, w := range []int{1, 0} {
			label := "parallel"
			if w == 1 {
				label = "1w"
			}
			b.Run(tc.name+"/"+label, func(b *testing.B) {
				outPath := filepath.Join(tmp, tc.name+"-"+label+".m4a")
				b.SetBytes(int64(len(raw)))
				b.ReportAllocs()
				for b.Loop() {
					res, err := proc.decryptToFlatAudioFile(ctx, bytes.NewReader(raw), outPath, cbcsKeyOf, decryptToFlatOptions{
						verifyInline: true,
						workers:      w,
					})
					if err != nil || !res.usedPureGo || !res.check.verified || res.check.err != nil {
						b.Fatalf("decryptToFlatAudioFile: res=%+v err=%v", res, err)
					}
				}
			})
		}
	}
}
