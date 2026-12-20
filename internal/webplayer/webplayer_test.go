package webplayer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"

	"amdl/internal/playerrpc"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func TestResolveRequiresOnlinePlaybackAccount(t *testing.T) {
	t.Parallel()
	svc := New(Config{})
	defer svc.Close()

	if _, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "invalid/id"}); !errors.Is(err, ErrInvalidSongID) {
		t.Fatalf("invalid song id err = %v, want ErrInvalidSongID", err)
	}
	_, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456"})
	var re *ResolveError
	if !errors.As(err, &re) || re.Category != "account" || re.Status != http.StatusForbidden {
		t.Fatalf("no-account Resolve err = %v, want 403 account ResolveError", err)
	}
}

func TestOnlineQualityErrorMapping(t *testing.T) {
	t.Parallel()
	err := classifyOnlineError(hls.CodecNotFoundError{Codec: hls.CodecALAC})
	if Category(err) != "quality" || StatusCode(err) != http.StatusNotAcceptable || !errors.Is(err, hls.ErrCodecNotFound) {
		t.Fatalf("missing rendition = %v, want 406 quality with original cause", err)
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
	r := activity.NewWithContext(ctx, activity.Config{
		Endpoint:       srv.URL,
		MediaUserToken: tok,
		DeveloperToken: tok,
		Storefront:     func(context.Context) (string, error) { return "jp", nil },
	})
	ch := make(chan playerrpc.ActivityEvent, 4)
	ch <- playerrpc.ActivityEvent{
		Kind: "start", SongID: "1858184301", DurationMS: 200000,
		Container: &playerrpc.ActivityContainer{Kind: "album", ID: "1858184006"},
	}
	ch <- playerrpc.ActivityEvent{Kind: "end", SongID: "1858184301", PositionMS: 60000, DurationMS: 200000, Reason: activity.EndNaturalEnd}
	ch <- playerrpc.ActivityEvent{
		Kind: "start", SongID: "1878677327", DurationMS: 180000,
		Container: &playerrpc.ActivityContainer{Kind: "playlist", ID: "p.2", CatalogID: "pl.3", Version: "v1"},
	}
	close(ch)
	activity.Forward(r, ch, historyEvent)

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

func TestStreamRequestForwardsAtmosEC3(t *testing.T) {
	t.Parallel()
	req := streamRequest(playerrpc.ResolveRequest{
		Level: "high", Atmos: "ec3", Policy: "strict", Slot: stereo.AtmosEC3,
	})
	if req.Atmos != playback.AtmosEC3 || req.Slot != stereo.AtmosEC3 || req.Mode != playback.Strict || req.Level != "high" {
		t.Fatalf("streamRequest = %+v", req)
	}
	if def := streamRequest(playerrpc.ResolveRequest{}); def.Mode != playback.PreferQuality {
		t.Fatalf("default policy = %q, want %q", def.Mode, playback.PreferQuality)
	}
}

func TestSelectAccountMatchesStorefrontAndAccount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "cn-main", "cn@example.test", "143465-1,31", "10001", "")
	wrappertest.SeedAccount(t, dir, "jp-main", "jp@example.test", "143462-1,31", "10002", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetAccountOrder([]string{"cn-main", "jp-main"})

	svc := New(Config{Pool: pool})
	defer svc.Close()

	def, err := svc.selectAccount("", "")
	if err != nil || def == nil || def.scope.AccountID != "cn-main" || def.scope.Storefront != "cn" {
		t.Fatalf("default owner = %+v, err=%v", def, err)
	}
	jp, err := svc.selectAccount("", "jp")
	if err != nil || jp == nil || jp.scope.AccountID != "jp-main" || jp.scope.Storefront != "jp" {
		t.Fatalf("jp storefront owner = %+v, err=%v", jp, err)
	}
	if def.ctx.Err() != nil {
		t.Fatal("selecting jp owner should not revoke an already-bound cn owner")
	}
	if again, err := svc.selectAccount("jp-main", "jp"); err != nil || again != jp {
		t.Fatalf("reusing jp owner = %+v, err=%v", again, err)
	}
	// Disabling JP revokes only the JP owner; CN stays valid.
	pool.SetSchedulingExcluded([]string{"jp-main"})
	if jp.ctx.Err() == nil {
		t.Fatal("disabled jp owner remained active")
	}
	if def.ctx.Err() != nil {
		t.Fatal("disabling jp revoked unrelated cn owner")
	}
	// With JP disabled, a JP request falls back to CN rather than returning the disabled JP account.
	fallback, err := svc.selectAccount("", "jp")
	if err != nil || fallback != def {
		t.Fatalf("disabled jp fallback = %+v, err=%v", fallback, err)
	}
}
