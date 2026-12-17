//go:build !js

package listening

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playeripc"
)

func TestListeningHistoryConsentAndAccountLifetime(t *testing.T) {
	t.Parallel()
	l, b, _, opened := offlineLibrary(t)
	owner, err := b.selectAccount(Start{})
	if err != nil || owner == nil {
		t.Fatalf("choose account: %v", err)
	}
	start := playeripc.Activity{Kind: "start", ID: "123"}
	seek := playeripc.Activity{Kind: "seek", ID: "123"}
	l.record(b, owner, start)
	if l.history != nil {
		t.Fatal("history enabled by default")
	}
	l.SetListeningHistory(true)
	l.record(b, owner, seek)
	if l.history.owner != nil {
		t.Fatal("seek opened a session for a song started before opt-in")
	}

	// Hold one event in a blocked sender. The second must drop the
	// interrupted sequence, leaving the status pipe free.
	ctx, cancel := context.WithCancel(owner.ctx)
	defer cancel()
	h := &playHistory{owner: owner, cancel: cancel, events: make(chan playeripc.Activity, 1), done: make(chan struct{})}
	l.history = h
	l.record(b, owner, start)
	l.record(b, owner, seek)
	if len(h.events) != 1 || ctx.Err() == nil || l.history.owner != nil {
		t.Fatal("back pressure blocked playback or retained an incomplete play")
	}
	b.online.close()
	l.record(b, owner, start)
	if l.history.owner != nil || opened.Load() != 0 {
		t.Fatal("revoked account accepted a new play")
	}
}

func TestHistoryOptOutRevokesPendingReport(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	blocked, release := make(chan struct{}), make(chan struct{})
	reporter := historyReporter(ctx, activity.Config{
		Endpoint: srv.URL, MediaUserToken: offlineProvider,
		DeveloperToken: func(context.Context) (string, error) { close(blocked); <-release; return "offline", nil },
	})
	l := Library{history: &playHistory{cancel: cancel}}
	reporter.Start(activity.Song{ID: "123", Duration: time.Minute}, 0, false)
	select {
	case <-blocked:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("report was not queued")
	}
	l.SetListeningHistory(false)
	l.SetListeningHistory(true)
	close(release)
	reporter.Flush(3 * time.Second)
	if posts.Load() != 0 {
		t.Fatal("old event was sent after opt-out and re-enabling")
	}
}

func offlineProvider(context.Context) (string, error) { return "test", nil }

// Use the SDK with a loopback destination. Only check the integration,
// including the last stop from the player at EOF, not the wire format.
func TestHistoryExitDrainsAfterPlayerClose(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &binding{}
	owner := &playbackOwner{ctx: t.Context()}
	r := historyReporter(ctx, activity.Config{Endpoint: srv.URL, MediaUserToken: offlineProvider, DeveloperToken: offlineProvider})
	h := &playHistory{owner: owner, cancel: cancel, events: make(chan playeripc.Activity, 3), done: make(chan struct{})}
	l := Library{b: b, history: h}
	go func() { defer close(h.done); runHistory(ctx, h.events, r) }()
	l.record(b, owner, playeripc.Activity{Kind: "start", ID: "123", Duration: time.Minute})
	l.record(b, owner, playeripc.Activity{Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second})
	playerDone := make(chan struct{})
	go func() {
		defer close(playerDone)
		l.record(b, owner, playeripc.Activity{Kind: "end", ID: "123", Position: 10 * time.Second, Reason: activity.EndExited})
	}()
	l.FinishHistory(t.Context(), playerDone)
	if posts.Load() != 4 || ctx.Err() == nil {
		t.Fatalf("expected start, both ends of the seek, then stop before closing, got %d posts", posts.Load())
	}
}

func TestHistoryContainersMatchRingo(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		origin      Origin
		wantType    int
		wantIDs     map[string]any
		wantFeature string
	}{
		{"catalog album", Origin{Kind: OriginAlbum, ID: "1538265733"}, activity.ContainerAlbum, map[string]any{"album-adam-id": "1538265733"}, activity.AlbumFeature},
		{"library album", Origin{Kind: OriginAlbum, ID: "l.AbCd"}, activity.ContainerAlbum, map[string]any{"cloud-album-id": "l.AbCd"}, activity.DefaultFeature},
		{"catalog playlist", Origin{Kind: OriginPlaylist, ID: "pl.1", Version: "v"}, activity.ContainerPlaylist, map[string]any{"global-playlist-id": "pl.1", "playlist-version-hash": "v"}, activity.PlaylistFeature},
		{"library playlist paired", Origin{Kind: OriginPlaylist, ID: "p.2", CatalogID: "pl.3", Version: "v2"}, activity.ContainerPlaylist, map[string]any{"global-playlist-id": "pl.3", "universal-library-id": "p.2", "playlist-version-hash": "v2"}, activity.DefaultFeature},
		{"library playlist own", Origin{Kind: OriginPlaylist, ID: "p.2"}, activity.ContainerPlaylist, map[string]any{"universal-library-id": "p.2"}, activity.DefaultFeature},
		{"station", Origin{Kind: OriginStation, ID: "ra.1234"}, activity.ContainerRadio, map[string]any{"station-id": "ra.1234"}, activity.DefaultFeature},
		{"personal station", Origin{Kind: OriginStation, ID: "st.99"}, activity.ContainerRadio, map[string]any{"station-id": "st.99", "station-personalized-id": 99}, activity.DefaultFeature},
		{"artist", Origin{Kind: OriginArtist, ID: "12"}, activity.ContainerArtist, nil, ""},
		{"empty album id", Origin{Kind: OriginAlbum}, activity.ContainerNone, nil, ""},
		{"none", Origin{}, activity.ContainerNone, nil, ""},
	}
	for _, tc := range cases {
		c := activityContainer(tc.origin)
		if c.Type != tc.wantType || !reflect.DeepEqual(c.IDs, tc.wantIDs) || c.Feature != tc.wantFeature {
			t.Errorf("%s: got %+v, want type=%d ids=%v feature=%q", tc.name, c, tc.wantType, tc.wantIDs, tc.wantFeature)
		}
	}

	// End-to-end forwarding through runHistory into activity.Reporter.
	var (
		mu     sync.Mutex
		posted []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		posted = append(posted, body.Data...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := historyReporter(ctx, activity.Config{
		Endpoint: srv.URL, MediaUserToken: offlineProvider, DeveloperToken: offlineProvider,
		Storefront: func(context.Context) (string, error) { return "cn", nil },
	})
	events := make(chan playeripc.Activity, 2)
	events <- playeripc.Activity{
		Kind: "start", ID: "1858184301", Duration: time.Minute,
		Origin: Origin{Kind: OriginAlbum, ID: "1858184006"},
	}
	events <- playeripc.Activity{Kind: "end", ID: "1858184301", Position: 30 * time.Second, Duration: time.Minute, Reason: activity.EndNaturalEnd}
	close(events)
	runHistory(ctx, events, r)

	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 2 {
		t.Fatalf("posted %d events, want 2", len(posted))
	}
	for i, ev := range posted {
		if int(ev["container-type"].(float64)) != activity.ContainerAlbum ||
			!reflect.DeepEqual(ev["container-ids"], map[string]any{"album-adam-id": "1858184006"}) ||
			ev["feature-name"] != activity.AlbumFeature {
			t.Fatalf("event %d payload = %+v", i, ev)
		}
	}
	if int(posted[0]["event-reason-hint-type"].(float64)) != activity.HintContainerChanged {
		t.Fatalf("start hint = %v, want HintContainerChanged", posted[0]["event-reason-hint-type"])
	}
}
