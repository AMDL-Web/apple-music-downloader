//go:build !js

package listening

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/client"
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
