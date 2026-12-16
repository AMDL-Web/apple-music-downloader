package webplayer

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	flacpcm "github.com/tphakala/go-flac/pcm"

	"amdl/internal/db"
	"amdl/internal/domain"
)

func writeTestFLAC(t *testing.T, path string, sampleRate, bitDepth, numSamples int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc, err := flacpcm.NewEncoder(f, flacpcm.Config{
		SampleRate:       sampleRate,
		Channels:         2,
		BitDepth:         bitDepth,
		CompressionLevel: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	bps := (bitDepth + 7) / 8
	pcm := make([]byte, numSamples*2*bps)
	for i := range numSamples {
		v := int16((i * 131) & 0x3FFF)
		off := i * 2 * bps
		if bps == 2 {
			binary.LittleEndian.PutUint16(pcm[off:off+2], uint16(v))
			binary.LittleEndian.PutUint16(pcm[off+2:off+4], uint16(-v))
		} else if bps == 3 {
			pcm[off], pcm[off+1], pcm[off+2] = byte(v), byte(v>>8), 0
			pcm[off+3], pcm[off+4], pcm[off+5] = byte(-v), byte((-v)>>8), 0
		}
	}
	if _, err := enc.Write(pcm); err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProbeLocalFLACAndResolve(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	downloads := filepath.Join(dir, "downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	flacPath := filepath.Join(downloads, "01. Test.flac")
	writeTestFLAC(t, flacPath, 96000, 24, 96000)

	store, err := db.Open(filepath.Join(dir, "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	store.SetDownloadsDir(downloads)

	ctx, now := t.Context(), time.Now()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID: "100", SongIDs: []string{"123456"}, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "123456", Slot: domain.SlotMain,
	}, db.FileOutcome{
		Path: flacPath, Codec: "flac", BitDepth: 24, SampleRate: 96000, RunID: "r", Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{Store: store, CacheDir: filepath.Join(dir, "player-cache")})
	defer svc.Close()

	res, err := svc.Resolve(ctx, ResolveRequest{SongID: "123456"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !res.Local || !res.Complete || res.Codec != "flac" || res.ContentType != "audio/flac" {
		t.Fatalf("unexpected resolve result: %+v", res)
	}
	if res.BitDepth != 24 || res.SampleRate != 96000 || res.DurationMS < 900 || res.DurationMS > 1100 {
		t.Fatalf("unexpected format/duration: %+v", res)
	}

	// Verify HTTP 206 Range serving on the issued token.
	req := httptest.NewRequest(http.MethodGet, res.StreamURL, nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	svc.ServeAudio(rec, req, res.Token)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("Range GET status = %d, want 206", rec.Code)
	}
	if rec.Body.String() != "fLaC" {
		t.Fatalf("Range GET body = %q, want fLaC", rec.Body.String())
	}
}

func TestProgressiveStreamAndRangeComplete(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cache := newStreamCache(filepath.Join(dir, "cache"), 10<<20)
	defer cache.Close()

	release := make(chan struct{})
	chunk1 := bytes.Repeat([]byte("A"), 4096)
	chunk2 := bytes.Repeat([]byte("B"), 4096)

	entry, err := cache.getOrStart("track1", ".m4a", "audio/mp4", func(ctx context.Context, pw *progressiveWriter) error {
		if _, err := pw.Write(chunk1); err != nil {
			return err
		}
		<-release
		if _, err := pw.Write(chunk2); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start a streaming GET while the producer is still writing.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entry.serveHTTP(w, r)
	}))
	defer ts.Close()

	streamDone := make(chan []byte, 1)
	go func() {
		resp, err := http.Get(ts.URL)
		if err != nil {
			streamDone <- nil
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		streamDone <- b
	}()

	// Wait briefly so the streaming reader receives chunk1, then release chunk2.
	time.Sleep(30 * time.Millisecond)
	close(release)

	got := <-streamDone
	want := append(append([]byte(nil), chunk1...), chunk2...)
	if !bytes.Equal(got, want) {
		t.Fatalf("streamed %d bytes, want %d", len(got), len(want))
	}

	// Once finalized, Range requests return exact 206 Partial Content.
	req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
	req.Header.Set("Range", "bytes=4096-4103")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range status = %d, want 206", resp.StatusCode)
	}
	part, _ := io.ReadAll(resp.Body)
	if string(part) != "BBBBBBBB" {
		t.Fatalf("Range body = %q, want BBBBBBBB", string(part))
	}

	// Verify cache stats and clear.
	st, err := cache.stats()
	if err != nil || st.Bytes != int64(len(want)) {
		t.Fatalf("cache stats = %+v, err=%v", st, err)
	}
	st, err = cache.clear()
	if err != nil || st.Bytes != 0 {
		t.Fatalf("after clear stats = %+v, err=%v", st, err)
	}
}

func TestParseFLACReplayGain(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	vendor := "amdl"
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(vendor)))
	buf.WriteString(vendor)
	entries := []string{"REPLAYGAIN_TRACK_GAIN=-7.50 dB", "REPLAYGAIN_TRACK_PEAK=0.985"}
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(entries)))
	for _, e := range entries {
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e)))
		buf.WriteString(e)
	}
	gain, peak, ok := parseFLACReplayGain(buf.Bytes())
	if !ok {
		t.Fatal("expected ReplayGain to be parsed")
	}
	if gain != -5.5 || peak != 0.985 {
		t.Fatalf("got gain=%v peak=%v, want -5.5 and 0.985", gain, peak)
	}
}

func TestLyricsSidecarAndFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "01. Song.m4a")
	lrcPath := filepath.Join(dir, "01. Song.lrc")
	if err := os.WriteFile(lrcPath, []byte("[00:01.00]<00:01.00>Hello <00:01.50>world<00:02.00>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lines := readLyrics(t.Context(), "123", []string{audioPath}, "en", nil)
	if len(lines) != 1 || lines[0].Text != "Hello world" || !lines[0].Sung || len(lines[0].Words) != 2 {
		t.Fatalf("unexpected sidecar lyrics: %+v", lines)
	}
}

func TestStreamingFLACHeaderLegalBeforeClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "stream.flac")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	enc, err := flacpcm.NewEncoder(writeOnly{f}, flacpcm.Config{
		SampleRate:       48000,
		Channels:         2,
		BitDepth:         24,
		CompressionLevel: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	pcm := make([]byte, 4096*2*3)
	if _, err := enc.Write(pcm); err != nil {
		t.Fatal(err)
	}
	// Before enc.Close(), the header must already advertise legal non-zero block sizes
	// so browser FFmpegDemuxer can decode progressively.
	var hdr [14]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		t.Fatal(err)
	}
	minBlk := binary.BigEndian.Uint16(hdr[8:10])
	maxBlk := binary.BigEndian.Uint16(hdr[10:12])
	if minBlk < 16 || maxBlk < 16 {
		t.Fatalf("illegal streaming STREAMINFO block sizes before Close: min=%d max=%d", minBlk, maxBlk)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	patchFLACTotalSamples(f, 48000, 2, 24, 4096)
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	probe, ok := probeLocalFLAC(f, st.Size())
	if !ok || probe.sampleRate != 48000 || probe.bitDepth != 24 || probe.duration == 0 {
		t.Fatalf("patched FLAC probe failed: ok=%v probe=%+v", ok, probe)
	}
}
