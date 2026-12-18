package webplayer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

func TestResolveRequiresOnlinePlaybackAccount(t *testing.T) {
	t.Parallel()
	svc := New(Config{})
	defer svc.Close()

	if _, err := svc.Resolve(t.Context(), ResolveRequest{SongID: "invalid/id"}); !errors.Is(err, ErrInvalidSongID) {
		t.Fatalf("invalid song id err = %v, want ErrInvalidSongID", err)
	}
	_, err := svc.Resolve(t.Context(), ResolveRequest{SongID: "123456"})
	var re *ResolveError
	if !errors.As(err, &re) || re.Category != "account" || re.Status != http.StatusForbidden {
		t.Fatalf("no-account Resolve err = %v, want 403 account ResolveError", err)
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

func TestInventoryPlayableVariantsExcludesEC3AC3AndPicksHighestPerSlot(t *testing.T) {
	t.Parallel()
	variants := []hls.AudioVariant{
		{URI: "https://cdn/ec3.m3u8", Audio: "audio-atmos-2768", Codecs: "ec-3", Bandwidth: 768000},
		{URI: "https://cdn/ac3.m3u8", Audio: "audio-ac3-384", Codecs: "ac-3", Bandwidth: 384000},
		{URI: "https://cdn/xhe.m3u8", Audio: "audio-xhe-stereo-128", Codecs: "mp4a.40.42", Bandwidth: 128000},
		{URI: "https://cdn/alac192.m3u8", Audio: "audio-alac-stereo-192000-24", Codecs: "alac", Bandwidth: 4800000, SampleRate: 192000, BitDepth: 24},
		{URI: "https://cdn/alac96.m3u8", Audio: "audio-alac-stereo-96000-24", Codecs: "alac", Bandwidth: 2800000, SampleRate: 96000, BitDepth: 24},
		{URI: "https://cdn/alac48.m3u8", Audio: "audio-alac-stereo-48000-24", Codecs: "alac", Bandwidth: 1600000, SampleRate: 48000, BitDepth: 24},
		{URI: "https://cdn/alac44.m3u8", Audio: "audio-alac-stereo-44100-16", Codecs: "alac", Bandwidth: 900000, SampleRate: 44100, BitDepth: 16},
		{URI: "https://cdn/bin.m3u8", Audio: "audio-stereo-256-binaural", Codecs: "mp4a.40.2", Bandwidth: 270000},
		{URI: "https://cdn/dm.m3u8", Audio: "audio-stereo-256-downmix", Codecs: "mp4a.40.2", Bandwidth: 270000},
		{URI: "https://cdn/aac.m3u8", Audio: "audio-stereo-256", Codecs: "mp4a.40.2", Bandwidth: 270000},
		{URI: "https://cdn/he.m3u8", Audio: "audio-HE-stereo-64", Codecs: "mp4a.40.5", Bandwidth: 70000},
	}
	got := InventoryPlayableVariants(variants)
	wantSlots := []string{"hires", "lossless", "atmos-binaural", "atmos-downmix", "high", "efficient"}
	if len(got) != len(wantSlots) {
		t.Fatalf("got %d streams %+v, want %v", len(got), got, wantSlots)
	}
	for i, w := range wantSlots {
		if got[i].Slot != w {
			t.Fatalf("slot[%d] = %q, want %q (%+v)", i, got[i].Slot, w, got[i])
		}
	}
	if got[0].SampleRate != 192000 || got[0].BitDepth != 24 {
		t.Fatalf("hires = %+v, want 24/192", got[0])
	}
	if got[1].SampleRate != 48000 || got[1].BitDepth != 24 {
		t.Fatalf("lossless = %+v, want 24/48", got[1])
	}
	if got[2].BitRate != 256000 || got[5].BitRate != 64000 {
		t.Fatalf("bitrates = binaural:%d efficient:%d", got[2].BitRate, got[5].BitRate)
	}

	// Track with only 16/44.1 ALAC + AAC must NOT advertise hires or Atmos.
	stdOnly := InventoryPlayableVariants([]hls.AudioVariant{
		{URI: "https://cdn/alac44.m3u8", Audio: "audio-alac-stereo-44100-16", Codecs: "alac", Bandwidth: 900000, SampleRate: 44100, BitDepth: 16},
		{URI: "https://cdn/aac.m3u8", Audio: "audio-stereo-256", Codecs: "mp4a.40.2", Bandwidth: 270000},
	})
	if len(stdOnly) != 2 || stdOnly[0].Slot != "lossless" || stdOnly[0].SampleRate != 44100 || stdOnly[1].Slot != "high" {
		t.Fatalf("stdOnly = %+v, want [lossless 16/44.1, high]", stdOnly)
	}
}

func TestExactSlotCandidateRejectsUnsupportedCodecs(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "ec3", "ac3", "atmos", "xhe", "local"} {
		if _, ok := exactSlotCandidate(bad); ok {
			t.Fatalf("exactSlotCandidate(%q) unexpectedly accepted", bad)
		}
	}
	for _, good := range []string{"hires", "lossless", "atmos-binaural", "atmos-downmix", "high", "efficient"} {
		if _, ok := exactSlotCandidate(good); !ok {
			t.Fatalf("exactSlotCandidate(%q) rejected", good)
		}
	}
}
