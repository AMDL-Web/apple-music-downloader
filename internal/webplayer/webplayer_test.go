package webplayer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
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

	svc := New(Config{Store: store})
	defer svc.Close()

	res, err := svc.Resolve(ctx, ResolveRequest{SongID: "123456"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if res.Mode != "local" || !res.Local || res.Codec != "flac" || res.ContentType != "audio/flac" {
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

func TestServeProxyEnforcesTokenAllowlist(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") == "bytes=0-3" {
			w.Header().Set("Content-Range", "bytes 0-3/8")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("ftyp"))
			return
		}
		_, _ = w.Write([]byte("ftypmoov"))
	}))
	defer upstream.Close()

	svc := New(Config{})
	defer svc.Close()

	mediaURL := upstream.URL + "/track.m4a"
	tok := svc.issueToken(&tokenEntry{
		owner:       &playbackOwner{ctx: t.Context(), httpClient: upstream.Client()},
		ownerCtx:    t.Context(),
		mediaURL:    mediaURL,
		allowedURLs: []string{mediaURL},
	})

	// Allowed URL with Range succeeds with 206.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/player/proxy/"+tok, nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	svc.ServeProxy(rec, req, tok)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "ftyp" {
		t.Fatalf("allowed proxy = %d %q, want 206 ftyp", rec.Code, rec.Body.String())
	}

	// Unlisted URL is strictly rejected (SSRF protection).
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/player/proxy/"+tok+"?url=http://169.254.169.254/latest", nil)
	badRec := httptest.NewRecorder()
	svc.ServeProxy(badRec, badReq, tok)
	if badRec.Code != http.StatusForbidden {
		t.Fatalf("disallowed proxy status = %d, want 403", badRec.Code)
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

func TestWebplayerHistoryForwardsContainer(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		events []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode activity body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		events = append(events, body.Data...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tok := func(context.Context) (string, error) { return "test", nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := historyReporter(ctx, activity.Config{
		Endpoint:       srv.URL,
		MediaUserToken: tok,
		DeveloperToken: tok,
		Storefront:     func(context.Context) (string, error) { return "jp", nil },
	})
	ch := make(chan ActivityEvent, 4)
	ch <- ActivityEvent{
		Kind: "start", SongID: "1858184301", DurationMS: 200000,
		Container: &ActivityContainer{Kind: "album", ID: "1858184006"},
	}
	ch <- ActivityEvent{Kind: "end", SongID: "1858184301", PositionMS: 60000, DurationMS: 200000, Reason: activity.EndNaturalEnd}
	ch <- ActivityEvent{
		Kind: "start", SongID: "1878677327", DurationMS: 180000,
		Container: &ActivityContainer{Kind: "playlist", ID: "p.2", CatalogID: "pl.3", Version: "v1"},
	}
	close(ch)
	runHistory(ctx, ch, r)

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 3 {
		t.Fatalf("posted %d events, want 3", len(events))
	}
	if int(events[0]["container-type"].(float64)) != activity.ContainerAlbum ||
		!reflect.DeepEqual(events[0]["container-ids"], map[string]any{"album-adam-id": "1858184006"}) ||
		events[0]["feature-name"] != activity.AlbumFeature {
		t.Fatalf("album start payload = %+v", events[0])
	}
	if int(events[1]["container-type"].(float64)) != activity.ContainerAlbum ||
		!reflect.DeepEqual(events[1]["container-ids"], map[string]any{"album-adam-id": "1858184006"}) {
		t.Fatalf("album end payload = %+v", events[1])
	}
	wantPL := map[string]any{"global-playlist-id": "pl.3", "universal-library-id": "p.2", "playlist-version-hash": "v1"}
	if int(events[2]["container-type"].(float64)) != activity.ContainerPlaylist ||
		!reflect.DeepEqual(events[2]["container-ids"], wantPL) ||
		events[2]["feature-name"] != activity.DefaultFeature {
		t.Fatalf("library playlist payload = %+v", events[2])
	}
}
