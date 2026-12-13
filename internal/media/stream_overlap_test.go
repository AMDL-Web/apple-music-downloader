package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
)

// aesCBCSampleDecrypter is a hardware-accelerated (AES-NI/ARMv8) FairPlay-like
// CBCS full-sample AES-128-CBC decrypter used to exercise the real Enhanced HLS
// decrypt + progressive mux + inline ALAC verification path in tests and benchmarks.
type aesCBCSampleDecrypter struct {
	block cipher.Block
	iv    [aes.BlockSize]byte
}

func newAESCBCSampleDecrypter(key, iv []byte) *aesCBCSampleDecrypter {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	d := &aesCBCSampleDecrypter{block: block}
	copy(d.iv[:], iv)
	return d
}

func (d *aesCBCSampleDecrypter) FastPath() bool { return true }

func (d *aesCBCSampleDecrypter) DecryptSample(sample []byte) {
	n := (len(sample) / aes.BlockSize) * aes.BlockSize
	if n == 0 {
		return
	}
	cipher.NewCBCDecrypter(d.block, d.iv[:]).CryptBlocks(sample[:n], sample[:n])
}

func encryptCBCSALAC(t testing.TB, plain []byte, key, iv []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	file, err := mp4ff.DecodeFile(bytes.NewReader(plain))
	if err != nil {
		t.Fatalf("decode plain ALAC: %v", err)
	}
	if file.Init == nil || file.Init.Moov == nil || len(file.Init.Moov.Traks) != 1 {
		t.Fatalf("unexpected plain ALAC init")
	}
	stsd := file.Init.Moov.Traks[0].Mdia.Minf.Stbl.Stsd
	if stsd == nil || len(stsd.Children) == 0 {
		t.Fatalf("missing stsd entry")
	}
	origEntry, ok := stsd.Children[0].(*mp4ff.AudioSampleEntryBox)
	if !ok {
		t.Fatalf("unexpected stsd entry type %T", stsd.Children[0])
	}
	encEntry := mp4ff.NewAudioSampleEntryBox("enca")
	encEntry.DataReferenceIndex = origEntry.DataReferenceIndex
	encEntry.ChannelCount = origEntry.ChannelCount
	encEntry.SampleSize = origEntry.SampleSize
	encEntry.SampleRate = origEntry.SampleRate
	for _, ch := range origEntry.Children {
		encEntry.AddChild(ch)
	}
	sinf := &mp4ff.SinfBox{}
	sinf.AddChild(&mp4ff.FrmaBox{DataFormat: origEntry.Type()})
	sinf.AddChild(&mp4ff.SchmBox{SchemeType: "cbcs", SchemeVersion: 0x00010000})
	tenc := &mp4ff.TencBox{
		Version:                1,
		DefaultCryptByteBlock:  1,
		DefaultSkipByteBlock:   0,
		DefaultIsProtected:     1,
		DefaultPerSampleIVSize: 0,
		DefaultKID:             mp4ff.UUID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		DefaultConstantIV:      bytes.Clone(iv),
	}
	schi := &mp4ff.SchiBox{}
	schi.AddChild(tenc)
	sinf.AddChild(schi)
	encEntry.AddChild(sinf)
	stsd.Children[0] = encEntry

	var ivBuf [aes.BlockSize]byte
	copy(ivBuf[:], iv)

	trex := file.Init.Moov.Mvex.Trex
	for _, seg := range file.Segments {
		for _, frag := range seg.Fragments {
			samples, err := frag.GetFullSamples(trex)
			if err != nil {
				t.Fatalf("GetFullSamples: %v", err)
			}
			var mdatBuf bytes.Buffer
			for i := range samples {
				data := bytes.Clone(samples[i].Data)
				n := (len(data) / aes.BlockSize) * aes.BlockSize
				if n > 0 {
					cipher.NewCBCEncrypter(block, ivBuf[:]).CryptBlocks(data[:n], data[:n])
				}
				mdatBuf.Write(data)
			}
			frag.Mdat.Data = mdatBuf.Bytes()
		}
	}

	var out bytes.Buffer
	if err := file.Encode(&out); err != nil {
		t.Fatalf("encode CBCS ALAC: %v", err)
	}
	return out.Bytes()
}

func testCBCSALACFixture(t testing.TB, durationSecs int, sampleRate int) ([]byte, *aesCBCSampleDecrypter) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	plain := generateFragmentedALAC(t, strconv.Itoa(durationSecs), sampleRate, "s32p", "1000000")
	key := []byte("0123456789abcdef")
	iv := []byte("fedcba9876543210")
	return encryptCBCSALAC(t, plain, key, iv), newAESCBCSampleDecrypter(key, iv)
}

func overlapPCMSHA256(t testing.TB, path string) string {
	t.Helper()
	cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-f", "s32le", "pipe:1")
	pcm, err := cmd.Output()
	if err != nil {
		t.Fatalf("ffmpeg decode %s: %v", path, err)
	}
	sum := sha256.Sum256(pcm)
	return hex.EncodeToString(sum[:])
}

func newOverlapTestDownloader(t *testing.T, client *http.Client, w Wrapper, disableOverlap bool) (*Downloader, config.Config) {
	t.Helper()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false
	cfg.Download.EmbedLyrics = false
	cfg.Download.LyricsFiles = nil
	cfg.Download.SaveAlbumCover = false
	cfg.Download.SaveArtistCover = false
	cfg.Download.SavePlaylistCover = false
	cfg.Download.CheckIntegrity = true
	cfg.Download.MaxAttempts = 2
	d := newTestDownloader(&Downloader{cfg: cfg, wrapper: w, http: client})
	d.disableStreamOverlap = disableOverlap
	return d, cfg
}

func TestStreamOverlapDecryptsWhileDownloading(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)

	// Gate the HTTP response halfway through the track to prove decryption
	// actually begins and runs while the second half is still in flight.
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}
	releaseSecondHalf := make(chan struct{})
	firstHalfSent := make(chan struct{})
	var serverOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"overlap-barrier-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		serverOnce.Do(func() { close(firstHalfSent) })
		select {
		case <-releaseSecondHalf:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(encrypted[split:])
	}))
	defer server.Close()

	decryptEntered := make(chan struct{}, 1)
	var decryptCalls atomic.Int32
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			decryptCalls.Add(1)
			select {
			case decryptEntered <- struct{}{}:
			default:
			}
			return dec, nil
		},
	}

	// Run overlapped pipeline.
	dOverlap, cfgOverlap := newOverlapTestDownloader(t, server.Client(), w, false)
	outOverlap := filepath.Join(cfgOverlap.Download.DownloadsDir, "overlap.m4a")
	selected := selectedDownloadMedia{
		info:   selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"},
		songID: "song-overlap",
	}
	keys := &keyPrefetch{}
	defer keys.end()

	dlDone := make(chan struct {
		sel selectedDownloadMedia
		err error
	}, 1)
	go func() {
		sel, err := dOverlap.downloadSelectedEnhancedMedia(context.Background(), selected, "alac", "job-1", outOverlap, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {})
		dlDone <- struct {
			sel selectedDownloadMedia
			err error
		}{sel, err}
	}()

	select {
	case <-firstHalfSent:
	case <-time.After(5 * time.Second):
		t.Fatal("first half of HTTP body was never sent")
	}

	// Decryption MUST start before the second half is released!
	select {
	case <-decryptEntered:
	case <-time.After(5 * time.Second):
		close(releaseSecondHalf)
		t.Fatal("live decrypt did not start while download was still paused at midpoint")
	}

	close(releaseSecondHalf)
	dlRes := <-dlDone
	if dlRes.err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia: %v", dlRes.err)
	}
	defer dlRes.sel.release()
	defer cleanupResumableDownload(dlRes.sel.rawPath)

	var timings trackTimings
	err := dOverlap.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-1"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-overlap", Name: "Overlap", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outOverlap, dlRes.sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, &timings,
	)
	if err != nil {
		t.Fatalf("downloadEnhancedCodec(overlap): %v", err)
	}
	if decryptCalls.Load() != 1 {
		t.Fatalf("wrapper.Key called %d times, want 1 (overlapped, not re-decrypted)", decryptCalls.Load())
	}

	// Compare bit-exact PCM SHA-256 against serial baseline.
	serverBase := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"overlap-barrier-v1"`)
		_, _ = w.Write(encrypted)
	}))
	defer serverBase.Close()
	dBase, cfgBase := newOverlapTestDownloader(t, serverBase.Client(), w, true)
	outBase := filepath.Join(cfgBase.Download.DownloadsDir, "base.m4a")
	keysBase := &keyPrefetch{}
	defer keysBase.end()
	selBase, err := dBase.downloadSelectedEnhancedMedia(
		context.Background(),
		selectedDownloadMedia{info: selectedMediaInfo{MediaURI: serverBase.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-overlap"},
		"alac", "job-base", outBase, keysBase, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
	)
	if err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia(base): %v", err)
	}
	defer selBase.release()
	defer cleanupResumableDownload(selBase.rawPath)
	if err := dBase.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-base"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-overlap", Name: "Overlap", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outBase, selBase, keysBase, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(base): %v", err)
	}

	gotHash := overlapPCMSHA256(t, outOverlap)
	wantHash := overlapPCMSHA256(t, outBase)
	if gotHash != wantHash {
		t.Fatalf("PCM SHA-256 mismatch: overlap=%s want=%s", gotHash, wantHash)
	}
}

func TestStreamOverlapSegmentedOutOfOrderParity(t *testing.T) {
	t.Parallel()
	// Use a 6-second ALAC fixture and force segmentation with small chunkBytes
	// so 4 concurrent Range workers fetch chunks out of order while live decrypt
	// consumes sequential chunks as Phase 2 drains them.
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)

	var rangeReqs atomic.Int32
	rangeStarted := make(chan struct{})
	var rangeOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"seg-overlap-v1"`)
		if rng := r.Header.Get("Range"); rng != "" {
			rangeReqs.Add(1)
			rangeOnce.Do(func() { close(rangeStarted) })
			var start, end int64
			if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err == nil {
				// Deliberately delay chunk 1 slightly so chunks 2 & 3 finish first (out of order).
				if start > 0 && start < int64(len(encrypted))/2 {
					time.Sleep(25 * time.Millisecond)
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(encrypted)))
				w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(encrypted[start : end+1])
				return
			}
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.WriteHeader(http.StatusOK)
		chunk0 := min(len(encrypted)/5+1, len(encrypted))
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:chunk0])
		if flusher != nil {
			flusher.Flush()
		}
		// Give extra Range workers a deterministic chance to claim trailing chunks
		// before the primary stream drains the whole loopback buffer.
		if r.URL.Query().Get("wait_range") == "1" {
			select {
			case <-rangeStarted:
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		_, _ = w.Write(encrypted[chunk0:])
	}))
	defer server.Close()

	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key:  func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
	}
	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outOverlap := filepath.Join(cfg.Download.DownloadsDir, "seg-overlap.m4a")

	keys := &keyPrefetch{}
	defer keys.end()
	keys.start(context.Background(), d, "song-seg", []string{"skd://k1"})
	<-keys.done

	segCfg := &segmentConfig{
		perTrack:   4,
		minBytes:   64 << 10,
		chunkBytes: int64(len(encrypted)/5) + 1,
		pool:       d.segmentPool,
		hedge:      hedgePolicy{Disabled: true},
	}
	keysDone, keysReady := keys.snapshot([]string{"skd://k1"})
	rawPath, live, err := downloadToCheckpointWithOverlap(
		context.Background(), d.http, server.URL+"?wait_range=1", cfg.Download.TempDir, "job-seg", outOverlap, mediaStallTimeout, segCfg, nil,
		func(stream *checkpointStream) *liveDecryptSession {
			return startLiveDecrypt(context.Background(), d, d.backend(), "alac", "song-seg", []string{"skd://k1"}, headReserveSpec{}, keysDone, keysReady, stream)
		},
	)
	if err != nil {
		t.Fatalf("downloadToCheckpointWithOverlap: %v", err)
	}
	defer cleanupResumableDownload(rawPath)
	if rangeReqs.Load() == 0 {
		t.Fatal("expected concurrent Range requests during segmented download")
	}

	sel := selectedDownloadMedia{
		info:           selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"},
		songID:         "song-seg",
		encryptedMedia: encryptedMedia{rawPath: rawPath, live: live},
	}
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-seg"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-seg", Name: "Seg", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outOverlap, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(seg): %v", err)
	}

	// Compare against baseline without overlap.
	dBase, cfgBase := newOverlapTestDownloader(t, server.Client(), w, true)
	outBase := filepath.Join(cfgBase.Download.DownloadsDir, "seg-base.m4a")
	selBase, err := dBase.downloadSelectedEnhancedMedia(
		context.Background(),
		selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-seg"},
		"alac", "job-seg-base", outBase, &keyPrefetch{}, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
	)
	if err != nil {
		t.Fatalf("baseline download: %v", err)
	}
	defer selBase.release()
	defer cleanupResumableDownload(selBase.rawPath)
	if err := dBase.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-seg-base"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-seg", Name: "Seg", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outBase, selBase, nil, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("baseline decrypt: %v", err)
	}

	if got, want := overlapPCMSHA256(t, outOverlap), overlapPCMSHA256(t, outBase); got != want {
		t.Fatalf("segmented overlap PCM SHA-256 = %s, want %s", got, want)
	}
}

func TestStreamOverlapResumeAndRestartOn200OK(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 4, 48000)

	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key:  func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
	}

	t.Run("resume_206_partial_checkpoint", func(t *testing.T) {
		t.Parallel()
		const etag = `"resume-206-v1"`
		prefixLen := len(encrypted) * 2 / 5
		var sawRange atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", etag)
			if rng := r.Header.Get("Range"); rng == fmt.Sprintf("bytes=%d-", prefixLen) {
				sawRange.Store(true)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", prefixLen, len(encrypted)-1, len(encrypted)))
				w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)-prefixLen))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(encrypted[prefixLen:])
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
			_, _ = w.Write(encrypted)
		}))
		defer server.Close()

		d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
		outPath := filepath.Join(cfg.Download.DownloadsDir, "resumed.m4a")
		cpPath, metaPath := resumableDownloadPaths(cfg.Download.TempDir, "job-resume", outPath)
		if err := os.MkdirAll(filepath.Dir(cpPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cpPath, encrypted[:prefixLen], 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeResumeMetadata(metaPath, resumeMetadata{
			Version:    resumeMetadataVersion,
			SourceHash: sourceFingerprint(server.URL),
			ETag:       etag,
			Total:      int64(len(encrypted)),
			Synced:     int64(prefixLen),
		}); err != nil {
			t.Fatal(err)
		}

		keys := &keyPrefetch{}
		defer keys.end()
		sel, err := d.downloadSelectedEnhancedMedia(
			context.Background(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-res"},
			"alac", "job-resume", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		if err != nil {
			t.Fatalf("downloadSelectedEnhancedMedia: %v", err)
		}
		defer sel.release()
		defer cleanupResumableDownload(sel.rawPath)
		if !sawRange.Load() {
			t.Fatal("expected HTTP 206 resume request")
		}
		if err := d.downloadEnhancedCodec(
			context.Background(), domain.Job{ID: "job-resume"}, &domain.JobItem{ID: "item-1"},
			applemusic.Song{ID: "song-res", Name: "Resumed", ArtistName: "Artist", AlbumName: "Album"},
			"alac", nil, outPath, sel, keys, &recordingReporter{},
			func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		); err != nil {
			t.Fatalf("downloadEnhancedCodec(resumed): %v", err)
		}
		_ = overlapPCMSHA256(t, outPath)
	})

	t.Run("restart_on_200_ok_ignores_range", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"new-etag-v2"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encrypted)
		}))
		defer server.Close()

		d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
		outPath := filepath.Join(cfg.Download.DownloadsDir, "restarted.m4a")
		cpPath, metaPath := resumableDownloadPaths(cfg.Download.TempDir, "job-restart", outPath)
		if err := os.MkdirAll(filepath.Dir(cpPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cpPath, bytes.Repeat([]byte{0xAB}, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeResumeMetadata(metaPath, resumeMetadata{
			Version:    resumeMetadataVersion,
			SourceHash: sourceFingerprint(server.URL),
			ETag:       `"old-etag-v1"`,
			Total:      int64(len(encrypted)),
			Synced:     4096,
		}); err != nil {
			t.Fatal(err)
		}

		keys := &keyPrefetch{}
		defer keys.end()
		sel, err := d.downloadSelectedEnhancedMedia(
			context.Background(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-rst"},
			"alac", "job-restart", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		if err != nil {
			t.Fatalf("downloadSelectedEnhancedMedia: %v", err)
		}
		defer sel.release()
		defer cleanupResumableDownload(sel.rawPath)
		if err := d.downloadEnhancedCodec(
			context.Background(), domain.Job{ID: "job-restart"}, &domain.JobItem{ID: "item-1"},
			applemusic.Song{ID: "song-rst", Name: "Restarted", ArtistName: "Artist", AlbumName: "Album"},
			"alac", nil, outPath, sel, keys, &recordingReporter{},
			func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
		); err != nil {
			t.Fatalf("downloadEnhancedCodec(restarted): %v", err)
		}
		_ = overlapPCMSHA256(t, outPath)
	})
}

func TestStreamOverlapPlausibilityRefreshKey(t *testing.T) {
	t.Parallel()
	encrypted, goodDec := testCBCSALACFixture(t, 4, 48000)
	badDec := newAESCBCSampleDecrypter([]byte("wrongkeywrongkey"), []byte("fedcba9876543210"))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"refresh-key-v1"`)
		_, _ = w.Write(encrypted)
	}))
	defer server.Close()

	var invalidated atomic.Bool
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		invalidateKey: func(string) {
			invalidated.Store(true)
		},
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			if !invalidated.Load() {
				return badDec, nil
			}
			return goodDec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outPath := filepath.Join(cfg.Download.DownloadsDir, "refreshed.m4a")
	keys := &keyPrefetch{}
	defer keys.end()
	sel, err := d.downloadSelectedEnhancedMedia(
		context.Background(),
		selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://stale"}, CodecID: "alac"}, songID: "song-ref"},
		"alac", "job-ref", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
	)
	if err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia: %v", err)
	}
	defer sel.release()
	defer cleanupResumableDownload(sel.rawPath)
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-ref"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-ref", Name: "Refreshed", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(refresh): %v", err)
	}
	if !invalidated.Load() {
		t.Fatal("expected stale key invalidation and refresh during live overlap")
	}
	_ = overlapPCMSHA256(t, outPath)
}

func TestStreamOverlapDecryptRetryReusesCheckpointWithoutRedownload(t *testing.T) {
	t.Parallel()
	encrypted, goodDec := testCBCSALACFixture(t, 4, 48000)

	var httpHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpHits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"retry-v1"`)
		_, _ = w.Write(encrypted)
	}))
	defer server.Close()

	var keyAttempts atomic.Int32
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			if keyAttempts.Add(1) == 1 {
				return nil, errors.New("transient wrapper key error")
			}
			return goodDec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outPath := filepath.Join(cfg.Download.DownloadsDir, "retried.m4a")
	keys := &keyPrefetch{}
	defer keys.end()
	sel, err := d.downloadSelectedEnhancedMedia(
		context.Background(),
		selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-retry"},
		"alac", "job-retry", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
	)
	if err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia: %v", err)
	}
	defer sel.release()
	defer cleanupResumableDownload(sel.rawPath)

	// Attempt 1 fails (live decrypt hit transient key error).
	err = d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-retry"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-retry", Name: "Retry", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	)
	if err == nil || !strings.Contains(err.Error(), "transient wrapper key error") {
		t.Fatalf("attempt 1 err = %v, want transient wrapper key error", err)
	}

	// Attempt 2 falls back to disk checkpoint (sel.rawPath) without re-downloading.
	err = d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-retry"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-retry", Name: "Retry", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	)
	if err != nil {
		t.Fatalf("attempt 2 err = %v, want nil", err)
	}
	if httpHits.Load() != 1 {
		t.Fatalf("HTTP hits = %d, want 1 (no re-download on decrypt retry)", httpHits.Load())
	}
	_ = overlapPCMSHA256(t, outPath)
}

func TestStreamOverlapYieldsDecryptLimitWhileWaitingForNetwork(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}

	releaseA := make(chan struct{})
	firstHalfSent := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"yield-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		once.Do(func() { close(firstHalfSent) })
		select {
		case <-releaseA:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(encrypted[split:])
	}))
	defer server.Close()

	decryptEntered := make(chan struct{}, 1)
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			select {
			case decryptEntered <- struct{}{}:
			default:
			}
			return dec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	withDecryptLimit(d, 1) // single decrypt slot (simulating 1-core weak CPU)

	outA := filepath.Join(cfg.Download.DownloadsDir, "track-a.m4a")
	keys := &keyPrefetch{}
	defer keys.end()
	dlDone := make(chan selectedDownloadMedia, 1)
	go func() {
		sel, err := d.downloadSelectedEnhancedMedia(
			context.Background(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-a"},
			"alac", "job-yield", outA, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		if err != nil {
			t.Errorf("download A: %v", err)
		}
		dlDone <- sel
	}()

	<-firstHalfSent
	select {
	case <-decryptEntered:
	case <-time.After(5 * time.Second):
		close(releaseA)
		t.Fatal("track A did not start live decrypt")
	}

	// Track A processed its first half and is now waiting for the rest of the
	// network body. It MUST yield decryptLimit so another track can run!
	acqCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rel, err := d.decryptLimit.Acquire(acqCtx)
	if err != nil {
		close(releaseA)
		t.Fatalf("track A hoarded decryptLimit while stalled on network: %v", err)
	}
	rel()

	close(releaseA)
	sel := <-dlDone
	defer sel.release()
	defer cleanupResumableDownload(sel.rawPath)
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-yield"}, &domain.JobItem{ID: "item-a"},
		applemusic.Song{ID: "song-a", Name: "Track A", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outA, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(A): %v", err)
	}
}

func TestStreamOverlapCancelMidDownloadCleansUpTempAndPermits(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}

	firstHalfSent := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"cancel-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		once.Do(func() { close(firstHalfSent) })
		<-r.Context().Done()
	}))
	defer server.Close()

	decryptEntered := make(chan struct{}, 1)
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			select {
			case decryptEntered <- struct{}{}:
			default:
			}
			return dec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	withDecryptLimit(d, 1)

	ctx, cancel := context.WithCancel(context.Background())
	outPath := filepath.Join(cfg.Download.DownloadsDir, "cancel.m4a")
	keys := &keyPrefetch{}
	defer keys.end()

	errCh := make(chan error, 1)
	go func() {
		_, err := d.downloadSelectedEnhancedMedia(
			ctx,
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-cancel"},
			"alac", "job-cancel", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		errCh <- err
	}()

	<-firstHalfSent
	select {
	case <-decryptEntered:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("live decrypt never entered")
	}

	cancel()
	if err := <-errCh; err == nil {
		t.Fatal("expected cancellation error")
	}

	// Verify zero leftover flat-*.m4a temp files and permits returned.
	matches, _ := filepath.Glob(filepath.Join(cfg.Download.TempDir, "flat-*.m4a"))
	if len(matches) != 0 {
		t.Fatalf("leaked flat temp files after cancel: %v", matches)
	}
	if rel, ok := d.decryptLimit.TryAcquire(); !ok {
		t.Fatal("decryptLimit leaked after cancel")
	} else {
		rel()
	}
	if rel, ok := d.liveDecryptLimit.TryAcquire(); !ok {
		t.Fatal("liveDecryptLimit leaked after cancel")
	} else {
		rel()
	}
}

func TestStreamOverlapKeyArrivesMidDownload(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}

	firstHalfSent := make(chan struct{})
	releaseSecondHalf := make(chan struct{})
	releaseKey := make(chan struct{})
	var serverOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"mid-key-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		serverOnce.Do(func() { close(firstHalfSent) })
		select {
		case <-releaseSecondHalf:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(encrypted[split:])
	}))
	defer server.Close()

	decryptEntered := make(chan struct{}, 1)
	w := fakeDownloaderWrapper{
		keys: func(ctx context.Context, _ string, _ []string, needed bool) error {
			if needed {
				return nil
			}
			select {
			case <-releaseKey:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			select {
			case decryptEntered <- struct{}{}:
			default:
			}
			return dec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outPath := filepath.Join(cfg.Download.DownloadsDir, "mid-key.m4a")
	keys := &keyPrefetch{}
	defer keys.end()

	dlDone := make(chan struct {
		sel selectedDownloadMedia
		err error
	}, 1)
	go func() {
		sel, err := d.downloadSelectedEnhancedMedia(
			context.Background(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://delayed"}, CodecID: "alac"}, songID: "song-mid"},
			"alac", "job-mid", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		dlDone <- struct {
			sel selectedDownloadMedia
			err error
		}{sel, err}
	}()

	<-firstHalfSent
	// Decrypt must NOT have entered before key prefetch completes.
	select {
	case <-decryptEntered:
		close(releaseKey)
		close(releaseSecondHalf)
		t.Fatal("live decrypt entered before key prefetch became ready")
	case <-time.After(30 * time.Millisecond):
	}

	// Unblock key prefetch while download is still paused at 50%.
	close(releaseKey)
	select {
	case <-decryptEntered:
	case <-time.After(5 * time.Second):
		close(releaseSecondHalf)
		t.Fatal("live decrypt did not wake up after key arrived mid-download")
	}

	close(releaseSecondHalf)
	res := <-dlDone
	if res.err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia: %v", res.err)
	}
	defer res.sel.release()
	defer cleanupResumableDownload(res.sel.rawPath)
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-mid"}, &domain.JobItem{ID: "item-mid"},
		applemusic.Song{ID: "song-mid", Name: "MidKey", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, res.sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(mid-key): %v", err)
	}
	_ = overlapPCMSHA256(t, outPath)
}

func TestStreamOverlapSegmentRejectedRestartsCleanly(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 6, 48000)

	var rangeRejected atomic.Bool
	var primaryCount atomic.Int32
	rangeHit := make(chan struct{})
	var rangeHitOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("ETag", `"seg-reject-v1"`)
		if r.Header.Get("Range") != "" {
			// Reject Range with 200 OK to trigger segmentRejectedError + sink.discard() restart.
			rangeRejected.Store(true)
			rangeHitOnce.Do(func() { close(rangeHit) })
			w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encrypted[:min(4096, len(encrypted))])
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.WriteHeader(http.StatusOK)
		if primaryCount.Add(1) == 1 {
			chunk0 := min(len(encrypted)/5+1, len(encrypted))
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write(encrypted[:chunk0])
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-rangeHit:
			case <-r.Context().Done():
				return
			case <-time.After(2 * time.Second):
			}
			_, _ = w.Write(encrypted[chunk0:])
			return
		}
		_, _ = w.Write(encrypted)
	}))
	defer server.Close()

	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key:  func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
	}
	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outPath := filepath.Join(cfg.Download.DownloadsDir, "seg-restart.m4a")

	keys := &keyPrefetch{}
	defer keys.end()
	keys.start(context.Background(), d, "song-seg-reject", []string{"skd://k1"})
	<-keys.done

	segCfg := &segmentConfig{
		perTrack:   4,
		minBytes:   64 << 10,
		chunkBytes: int64(len(encrypted)/5) + 1,
		pool:       d.segmentPool,
		hedge:      hedgePolicy{Disabled: true},
	}
	keysDone, keysReady := keys.snapshot([]string{"skd://k1"})
	rawPath, live, err := downloadToCheckpointWithOverlap(
		context.Background(), d.http, server.URL, cfg.Download.TempDir, "job-seg-reject", outPath, mediaStallTimeout, segCfg, nil,
		func(stream *checkpointStream) *liveDecryptSession {
			return startLiveDecrypt(context.Background(), d, d.backend(), "alac", "song-seg-reject", []string{"skd://k1"}, headReserveSpec{}, keysDone, keysReady, stream)
		},
	)
	if err != nil {
		t.Fatalf("downloadToCheckpointWithOverlap: %v", err)
	}
	defer cleanupResumableDownload(rawPath)
	if !rangeRejected.Load() {
		t.Fatal("expected segmented Range worker to hit 200 OK rejection")
	}

	sel := selectedDownloadMedia{
		info:           selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"},
		songID:         "song-seg-reject",
		encryptedMedia: encryptedMedia{rawPath: rawPath, live: live},
	}
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-seg-reject"}, &domain.JobItem{ID: "item-1"},
		applemusic.Song{ID: "song-seg-reject", Name: "Restart", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec(seg-reject): %v", err)
	}
	_ = overlapPCMSHA256(t, outPath)

	matches, _ := filepath.Glob(filepath.Join(cfg.Download.TempDir, "flat-*.m4a"))
	if len(matches) != 0 {
		t.Fatalf("leaked flat temp files after segment rejection restart: %v", matches)
	}
}

func TestStreamOverlapLiveDecryptSlotsCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		decryptSlots int
		want         int
	}{
		{0, 1},
		{1, 1},
		{2, 2},
		{4, 2},
		{16, 2},
		{24, 2},
	}
	for _, tc := range cases {
		if got := liveDecryptSlots(tc.decryptSlots); got != tc.want {
			t.Fatalf("liveDecryptSlots(%d) = %d, want %d", tc.decryptSlots, got, tc.want)
		}
	}

	// Verify that with 4 concurrent downloads on a host with 8 decrypt slots,
	// at most maxLiveDecryptSessions (2) enter live decrypt simultaneously while
	// all 4 tracks still finish with valid output.
	encrypted, dec := testCBCSALACFixture(t, 4, 48000)
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}

	var firstHalves atomic.Int32
	allFirstHalf := make(chan struct{})
	releaseSecondHalf := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"cap-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		if firstHalves.Add(1) == 4 {
			close(allFirstHalf)
		}
		select {
		case <-releaseSecondHalf:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(encrypted[split:])
	}))
	defer server.Close()

	var liveKeyCalls atomic.Int32
	atCap := make(chan struct{})
	var released atomic.Bool
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			if !released.Load() && liveKeyCalls.Add(1) == maxLiveDecryptSessions {
				close(atCap)
			}
			return dec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	withDecryptLimit(d, 8)

	var wg sync.WaitGroup
	errs := make([]error, 4)
	outs := make([]string, 4)
	for i := range 4 {
		outs[i] = filepath.Join(cfg.Download.DownloadsDir, fmt.Sprintf("cap-%d.m4a", i))
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			keys := &keyPrefetch{}
			defer keys.end()
			sel, err := d.downloadSelectedEnhancedMedia(
				context.Background(),
				selectedDownloadMedia{
					info:   selectedMediaInfo{MediaURI: server.URL, Keys: []string{fmt.Sprintf("skd://cap-%d", idx)}, CodecID: "alac"},
					songID: fmt.Sprintf("song-cap-%d", idx),
				},
				"alac", fmt.Sprintf("job-cap-%d", idx), outs[idx], keys,
				func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
			)
			if err != nil {
				errs[idx] = err
				return
			}
			defer sel.release()
			defer cleanupResumableDownload(sel.rawPath)
			errs[idx] = d.downloadEnhancedCodec(
				context.Background(), domain.Job{ID: "job-cap"}, &domain.JobItem{ID: fmt.Sprintf("item-%d", idx)},
				applemusic.Song{ID: fmt.Sprintf("song-cap-%d", idx), Name: "Cap", ArtistName: "Artist", AlbumName: "Album"},
				"alac", nil, outs[idx], sel, keys, &recordingReporter{},
				func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
			)
		}(i)
	}

	select {
	case <-allFirstHalf:
	case <-time.After(5 * time.Second):
		close(releaseSecondHalf)
		t.Fatal("timed out waiting for all 4 tracks to send first half")
	}
	// Both live sessions must still hold their permits while the network is stalled.
	select {
	case <-atCap:
	case <-time.After(5 * time.Second):
		close(releaseSecondHalf)
		wg.Wait()
		t.Fatal("live decrypt never reached the session cap")
	}
	if release, ok := d.liveDecryptLimit.TryAcquire(); ok {
		release()
		close(releaseSecondHalf)
		wg.Wait()
		t.Fatal("live decrypt admitted an extra session at saturation")
	}
	if got := liveKeyCalls.Load(); got != maxLiveDecryptSessions {
		close(releaseSecondHalf)
		wg.Wait()
		t.Fatalf("concurrent live decrypt sessions = %d, want %d", got, maxLiveDecryptSessions)
	}

	released.Store(true)
	close(releaseSecondHalf)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("track %d failed: %v", i, err)
		}
	}
	wantHash := overlapPCMSHA256(t, outs[0])
	for i := 1; i < 4; i++ {
		if got := overlapPCMSHA256(t, outs[i]); got != wantHash {
			t.Fatalf("track %d PCM hash mismatch: %s != %s", i, got, wantHash)
		}
	}
}

func TestStreamOverlapDecryptWorkExcludesNetworkWait(t *testing.T) {
	// Not t.Parallel(): asserts wall-clock decryptWork < stallDur, which is
	// sensitive to multi-second runnable-queue preemption when dozens of
	// -race/ffmpeg tests contend for 2 CI vCPUs.
	encrypted, dec := testCBCSALACFixture(t, 4, 48000)
	split := len(encrypted) / 2
	if split < transferBufferBytes+4096 {
		split = transferBufferBytes + 4096
	}
	const stallDur = 750 * time.Millisecond

	firstHalfSent := make(chan struct{})
	releaseSecondHalf := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(encrypted)))
		w.Header().Set("ETag", `"work-dur-v1"`)
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write(encrypted[:split])
		if flusher != nil {
			flusher.Flush()
		}
		once.Do(func() { close(firstHalfSent) })
		select {
		case <-releaseSecondHalf:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(encrypted[split:])
	}))
	defer server.Close()

	decryptEntered := make(chan struct{}, 1)
	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key: func(context.Context, string, string) (wrapper.SampleDecrypter, error) {
			select {
			case decryptEntered <- struct{}{}:
			default:
			}
			return dec, nil
		},
	}

	d, cfg := newOverlapTestDownloader(t, server.Client(), w, false)
	outPath := filepath.Join(cfg.Download.DownloadsDir, "work-dur.m4a")
	keys := &keyPrefetch{}
	defer keys.end()

	dlDone := make(chan struct {
		sel selectedDownloadMedia
		err error
	}, 1)
	go func() {
		sel, err := d.downloadSelectedEnhancedMedia(
			context.Background(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: server.URL, Keys: []string{"skd://k1"}, CodecID: "alac"}, songID: "song-work"},
			"alac", "job-work", outPath, keys, func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		)
		dlDone <- struct {
			sel selectedDownloadMedia
			err error
		}{sel, err}
	}()

	<-firstHalfSent
	select {
	case <-decryptEntered:
	case <-time.After(5 * time.Second):
		close(releaseSecondHalf)
		t.Fatal("live decrypt never entered")
	}
	// Hold the network stalled for stallDur while live decrypt sleeps in cond.Wait.
	time.Sleep(stallDur)
	close(releaseSecondHalf)

	dlRes := <-dlDone
	if dlRes.err != nil {
		t.Fatalf("downloadSelectedEnhancedMedia: %v", dlRes.err)
	}
	defer dlRes.sel.release()
	defer cleanupResumableDownload(dlRes.sel.rawPath)

	live := dlRes.sel.live
	var timings trackTimings
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-work"}, &domain.JobItem{ID: "item-work"},
		applemusic.Song{ID: "song-work", Name: "WorkDur", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, dlRes.sel, keys, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, &timings,
	); err != nil {
		t.Fatalf("downloadEnhancedCodec: %v", err)
	}
	var waitDur time.Duration
	if live != nil {
		live.mu.Lock()
		waitDur = live.waitDuration
		live.mu.Unlock()
	}
	if waitDur < stallDur/2 {
		t.Fatalf("live waitDuration = %v, want >= %v (reader did not observe network stall)", waitDur, stallDur/2)
	}
	if timings.decryptWork <= 0 {
		t.Fatalf("timings.decryptWork = %v, want > 0 (wait=%v)", timings.decryptWork, waitDur)
	}
	if timings.decryptWork >= stallDur {
		t.Fatalf("timings.decryptWork = %v included the %v network wait (wait=%v)", timings.decryptWork, stallDur, waitDur)
	}
}

func TestStreamOverlapShortReadFallback(t *testing.T) {
	t.Parallel()
	encrypted, dec := testCBCSALACFixture(t, 4, 48000)

	w := fakeDownloaderWrapper{
		keys: func(context.Context, string, []string, bool) error { return nil },
		key:  func(context.Context, string, string) (wrapper.SampleDecrypter, error) { return dec, nil },
	}
	d, cfg := newOverlapTestDownloader(t, http.DefaultClient, w, false)

	// Write complete encrypted media to rawPath, then attach a completed live
	// session that failed with errCheckpointReadShort to verify transparent
	// fallback to a fresh disk decrypt without re-downloading.
	rawPath := filepath.Join(cfg.Download.TempDir, "short-read.bin")
	if err := os.WriteFile(rawPath, encrypted, 0o600); err != nil {
		t.Fatal(err)
	}
	liveCtx, liveCancel := context.WithCancel(context.Background())
	defer liveCancel()
	live := &liveDecryptSession{
		ctx:        liveCtx,
		cancel:     liveCancel,
		dlDoneCh:   make(chan struct{}),
		startedCh:  make(chan struct{}),
		done:       make(chan struct{}),
		progressCh: make(chan struct{}, 1),
		err:        fmt.Errorf("decrypt and flatten media: %w", errCheckpointReadShort),
	}
	live.started.Store(true)
	close(live.startedCh)
	close(live.done)

	outPath := filepath.Join(cfg.Download.DownloadsDir, "fallback.m4a")
	sel := selectedDownloadMedia{
		info:           selectedMediaInfo{Keys: []string{"skd://k1"}, CodecID: "alac"},
		songID:         "song-short",
		encryptedMedia: encryptedMedia{rawPath: rawPath, live: live},
	}
	if err := d.downloadEnhancedCodec(
		context.Background(), domain.Job{ID: "job-short"}, &domain.JobItem{ID: "item-short"},
		applemusic.Song{ID: "song-short", Name: "ShortRead", ArtistName: "Artist", AlbumName: "Album"},
		"alac", nil, outPath, sel, nil, &recordingReporter{},
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}, nil,
	); err != nil {
		t.Fatalf("expected transparent disk fallback on errCheckpointReadShort, got: %v", err)
	}
	_ = overlapPCMSHA256(t, outPath)
}
