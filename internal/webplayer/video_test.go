package webplayer

import (
	"context"
	"errors"
	"net/http"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func TestResolveVideoValidationAndPreviewFallback(t *testing.T) {
	t.Parallel()

	svc := New(Config{
		ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
			return nil, amcore.ErrNoClassicAssets
		},
		MusicVideoPreview: func(_ context.Context, storefront, id string) (string, error) {
			if id == "1800447875" {
				return "https://video-ssl.itunes.apple.com/preview.m4v", nil
			}
			return "", nil
		},
	})
	defer svc.Close()

	if _, err := svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: ""}); !errors.Is(err, ErrInvalidSongID) {
		t.Fatalf("empty video_id err = %v, want ErrInvalidSongID", err)
	}

	// Explicit preview request resolves directly to preview.
	res, err := svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: "1800447875", Storefront: "jp", Preview: true})
	if err != nil {
		t.Fatalf("ResolveVideo preview: %v", err)
	}
	if res.Protocol != "preview" || res.MediaURL != "https://video-ssl.itunes.apple.com/preview.m4v" {
		t.Fatalf("preview res = %+v", res)
	}

	// Default quality ("best") falls back to preview when Classic is unavailable.
	res, err = svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: "1800447875", Storefront: "jp"})
	if err != nil {
		t.Fatalf("ResolveVideo fallback: %v", err)
	}
	if res.Protocol != "preview" || res.Quality != "preview" {
		t.Fatalf("fallback res = %+v", res)
	}

	// Explicit Classic quality does not silently downgrade to preview.
	_, err = svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: "1800447875", Quality: "1080p"})
	if err == nil || StatusCode(err) != http.StatusNotAcceptable {
		t.Fatalf("explicit 1080p missing classic err = %v (status=%d), want 406", err, StatusCode(err))
	}
}

func TestClassicVideoQualityTierDeduplicatesSDTo480p(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		flavor string
		want   string
	}{
		{"1080p", "1080p"},
		{"hdmv", "720p"},
		{"720p", "720p"},
		{"480p", "480p"},
		{"sdmv", "480p"},
		{"sd", "480p"},
	} {
		if got := classicVideoQualityTier(tc.flavor); got != tc.want {
			t.Errorf("classicVideoQualityTier(%q) = %q, want %q", tc.flavor, got, tc.want)
		}
	}
	if got := normalizeVideoQuality("sd"); got != "480p" {
		t.Errorf("normalizeVideoQuality(sd) = %q, want 480p", got)
	}
}

func TestResolveVideoRejectsNonCatalogIDAndClassifiesAmcoreAccountErrors(t *testing.T) {
	t.Parallel()

	svc := New(Config{
		ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
			return nil, amcore.ErrNoAccount
		},
	})
	defer svc.Close()

	if _, err := svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: "not-numeric"}); !errors.Is(err, ErrInvalidSongID) {
		t.Fatalf("non-numeric video_id err = %v, want ErrInvalidSongID", err)
	}
	_, err := svc.ResolveVideo(context.Background(), VideoResolveRequest{VideoID: "1800448689", Quality: "1080p"})
	if err == nil || StatusCode(err) != http.StatusForbidden || Category(err) != "account" {
		t.Fatalf("ErrNoAccount classified as err=%v status=%d cat=%q, want 403/account", err, StatusCode(err), Category(err))
	}
}
