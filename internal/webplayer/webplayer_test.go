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
