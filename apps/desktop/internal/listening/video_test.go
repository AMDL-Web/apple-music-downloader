//go:build !js

package listening

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/client"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/mvstream"
	"amdl/internal/server"
	"amdl/internal/webplayer"
)

func TestRemoteVideoRetriesClassicOnLegacyBackend(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			VideoID string `json:"video_id"`
			Quality string `json:"quality"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "invalid_request", "message": err.Error()}})
			return
		}
		if req.VideoID != "1800447875" || req.Quality != "720p" {
			t.Errorf("legacy request changed: %+v", req)
		}
		_, _ = w.Write([]byte(`{"protocol":"classic","quality":"720p"}`))
	}))
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	req := client.PlayerVideoResolveRequest{VideoID: "1800447875", Quality: "720p", Enhanced: true, AVCOnly: true, AACOnly: true}
	res, err := c.ResolvePlayerVideo(t.Context(), req)
	if err != nil || res.Protocol != "classic" {
		t.Fatalf("legacy negotiation: %s %v", res.Protocol, err)
	}
	req.Quality = "2160p"
	if _, err := c.ResolvePlayerVideo(t.Context(), req); err == nil {
		t.Fatal("legacy backend cannot satisfy explicit UHD")
	}
}

func TestVideoChoicesRefreshDownloadedSource(t *testing.T) {
	t.Parallel()
	ctx, dir := t.Context(), t.TempDir()
	st, err := db.OpenWith(filepath.Join(dir, "test.db"), db.Options{DownloadsDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lib := &Library{b: &binding{ctx: ctx}}
	lib.b.Store = st
	lib.b.ResolveVideo = func(_ context.Context, req mvstream.Request) (mvstream.Result, error) {
		if !req.DiscoverOnly {
			t.Fatal("menu requested full playback")
		}
		return mvstream.Result{Protocol: "hls", Quality: "2160p", Available: []string{"2160p", "1080p", "720p"}}, nil
	}
	track := Track{ID: "42", Storefront: "jp", IsVideo: true}
	current := ResolvedVideo{Protocol: "classic", Available: []string{"720p"}}
	check := func(want ...string) {
		t.Helper()
		got, err := lib.VideoChoices(ctx, track, current)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("choices %v (%v), want %v", got, err, want)
		}
	}
	check("720p")
	now := time.Now()
	if _, err := st.AddMusicVideo(ctx, db.MusicVideoAdd{ID: track.ID, Source: domain.SourceManual, Storefront: "jp", Now: now}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.m4v")
	if err := os.WriteFile(path, []byte("movie"), 0600); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceMusicVideo, OwnerID: track.ID, SongID: track.ID, Slot: domain.SlotMain}
	if err := st.MarkFileDone(ctx, key, db.FileOutcome{Path: path, Now: now, FileSize: 5}); err != nil {
		t.Fatal(err)
	}
	check("local", "720p")
	if rv, err := lib.ResolveVideo(ctx, mvstream.Request{Storefront: "jp", VideoID: track.ID, Quality: "local"}); err != nil || rv.LocalPath != path {
		t.Fatalf("download path %q, error %v", rv.LocalPath, err)
	}
	localChoices, err := lib.VideoChoices(ctx, track, ResolvedVideo{Protocol: "local", Quality: "local", Available: []string{"local"}})
	if err != nil || !slices.Equal(localChoices, []string{"local", "2160p", "1080p", "720p"}) {
		t.Fatalf("local->online choices %v (%v), want [local 2160p 1080p 720p]", localChoices, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("720p")
}

func TestExplicitLocalVideoDoesNotFallThroughToStreaming(t *testing.T) {
	t.Parallel()
	lib := &Library{b: &binding{ctx: t.Context()}}
	_, err := lib.ResolveVideo(t.Context(), mvstream.Request{Storefront: "jp", VideoID: "42", Quality: "local"})
	var ve *VideoError
	if !errors.As(err, &ve) || ve.Category != "quality" {
		t.Fatalf("missing download should not try an online account: %v", err)
	}
}

func TestResolveVideoRemotePreviewAndClassicMapping(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/player/video/resolve" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"protocol":"classic",
			"flavor":"1080p",
			"quality":"1080p",
			"codec":"h264",
			"duration_ms":198464,
			"media_url":"https://mvod.itunes.apple.com/test.m4v",
			"file_size":135145237,
			"keys":[
				{"track":"video","key":"ERERERERERERERERERERER==","iv":"IiIiIiIiIiIiIiIiIiIiIg=="},
				{"track":"audio","key":"MzMzMzMzMzMzMzMzMzMzMw==","iv":"RERERERERERERERERERERA=="}
			],
			"available":["1080p","720p"]
		}`))
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	lib := &Library{}
	detach := lib.AttachRemote(c)
	defer detach()

	rv, err := lib.ResolveVideo(context.Background(), client.PlayerVideoResolveRequest{Storefront: "jp", VideoID: "1800447875", Quality: "1080p", Enhanced: true})
	if err != nil {
		t.Fatalf("ResolveVideo remote: %v", err)
	}
	if rv.Protocol != "classic" || rv.Quality != "1080p" || rv.FileSize != 135145237 || len(rv.Keys) != 2 {
		t.Fatalf("unexpected resolved video: %+v", rv)
	}
	if len(rv.Keys["video"].Key) != 16 || len(rv.Keys["audio"].Key) != 16 {
		t.Fatalf("expected 16-byte decoded Classic keys, got video=%d audio=%d", len(rv.Keys["video"].Key), len(rv.Keys["audio"].Key))
	}
	if len(rv.Available) != 2 || rv.Available[0] != "1080p" {
		t.Fatalf("unexpected available tiers: %v", rv.Available)
	}
}

func TestNativeVideoResumeRequiresSameBindingAccountAndPolicy(t *testing.T) {
	t.Parallel()
	policy := 0
	var lib Library
	detach := lib.Attach(server.LocalLibrary{
		CaptureVideoPolicy: func() func() bool {
			atOpen := policy
			return func() bool { return policy == atOpen }
		},
		ResolveVideo: func(context.Context, mvstream.Request) (mvstream.Result, error) {
			return mvstream.Result{Protocol: "hls", Quality: "480p"}, nil
		},
	})
	open := func() func() bool {
		v, err := lib.ResolveVideo(t.Context(), mvstream.Request{VideoID: "42", Quality: "480p"})
		if err != nil || v.CanResume == nil || !v.CanResume() {
			t.Fatalf("new stream not resumable: %v", err)
		}
		return v.CanResume
	}
	valid := open()
	policy++
	if valid() {
		t.Fatal("reused after a policy change")
	}
	valid = open()
	lib.b.recheck()
	if valid() {
		t.Fatal("reused after an account change")
	}
	valid = open()
	detach()
	if valid() {
		t.Fatal("reused after backend shutdown")
	}
}

func TestLocalVideoResolutionUsesSharedControlPlane(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		want string
	}{
		{amcore.ErrNoAccount, "account"},
		{amcore.ErrSubscriptionInactive, "account"},
		{amcore.ErrNoClassicAssets, "quality"},
		{amcore.ErrRegionalUnavailable, "quality"},
	} {
		svc := webplayer.New(webplayer.Config{
			ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
				return nil, tc.err
			},
		})
		lib := &Library{}
		detach := lib.Attach(server.LocalLibrary{ResolveVideo: svc.ResolveVideo})
		_, err := lib.ResolveVideo(t.Context(), client.PlayerVideoResolveRequest{Storefront: "jp", VideoID: "1800447875", Quality: "1080p", Enhanced: true})
		detach()
		svc.Close()
		var ve *VideoError
		if !errors.As(err, &ve) || ve.Category != tc.want {
			t.Errorf("resolve %v: %v, want %s", tc.err, err, tc.want)
		}
	}
}
