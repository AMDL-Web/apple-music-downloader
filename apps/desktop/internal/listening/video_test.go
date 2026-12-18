//go:build !js

package listening

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/client"
)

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

	rv, err := lib.ResolveVideo(context.Background(), "jp", "1800447875", "1080p", false)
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

func TestLocalVideoTierNormalizationAndErrorClassification(t *testing.T) {
	t.Parallel()

	if got := classicVideoQualityTier("sdmv"); got != "480p" {
		t.Fatalf("classicVideoQualityTier(sdmv) = %q, want 480p", got)
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{amcore.ErrNoAccount, "account"},
		{amcore.ErrSubscriptionInactive, "account"},
		{amcore.ErrNoClassicAssets, "quality"},
		{amcore.ErrRegionalUnavailable, "quality"},
	} {
		var ve *VideoError
		if err := classifyVideoResolveError(tc.err); !errors.As(err, &ve) || ve.Category != tc.want {
			t.Errorf("classifyVideoResolveError(%v) = %v, want category %q", tc.err, err, tc.want)
		}
	}
}
