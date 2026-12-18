package webplayer

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
)

func TestVideoBestChecksClassicAfterEnhancedDowngrade(t *testing.T) {
	t.Parallel()
	svc := New(Config{
		EnhancedVideo: func(context.Context, VideoResolveRequest) (VideoResolveResult, error) {
			return VideoResolveResult{Protocol: "hls", Quality: "480p", Available: []string{"1080p", "720p", "480p"}}, nil
		},
		ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
			return amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
				Assets: []amclassic.ClassicAsset{{Flavor: "1080p", Kind: "music-video", FileExtension: "m4v", URL: "https://example.org/hd.m4v", Sinfs: []amclassic.SinfEntry{{ID: 1}}}},
				DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
					return map[string]amclassic.TrackKey{"video": {Key: make([]byte, 16), IV: make([]byte, 16)}}, nil
				},
			}), nil
		},
	})
	defer svc.Close()
	got, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "1468538206", Quality: "best", Enhanced: true})
	if err != nil || got.Protocol != "classic" || got.Quality != "1080p" {
		t.Fatalf("best = %s %s, %v", got.Protocol, got.Quality, err)
	}
}

func TestVideoTierGapsAndAVCOnlyBest(t *testing.T) {
	t.Parallel()
	// Some Apple masters have UHD HEVC and SD AVC with nothing between.
	classic := VideoResolveResult{Protocol: "classic", Quality: "1080p", Available: []string{"1080p", "720p", "480p"}}
	enhanced := VideoResolveResult{Protocol: "hls", Quality: "2160p", Available: []string{"2160p", "480p"}}
	got := combineVideoTiers(enhanced, classic, "best")
	if got.Protocol != "hls" || !slices.Equal(got.Available, []string{"2160p", "1080p", "720p", "480p"}) {
		t.Fatalf("UHD switcher lost Classic tiers: %s %v", got.Protocol, got.Available)
	}
	enhanced.Quality, enhanced.Available = "480p", []string{"480p"}
	if got := combineVideoTiers(enhanced, classic, "best"); got.Quality != "1080p" {
		t.Fatalf("AVC-only auto downgraded to %s", got.Quality)
	}
	if got := combineVideoTiers(enhanced, classic, "480p"); got.Protocol != "hls" {
		t.Fatalf("explicit enhanced tier replaced with %s", got.Protocol)
	}
}

func TestEnhancedVideoNegotiation(t *testing.T) {
	t.Parallel()
	var enhanced, classic int
	svc := New(Config{
		EnhancedVideo: func(ctx context.Context, req VideoResolveRequest) (VideoResolveResult, error) {
			enhanced++
			if amcore.RegionFromContext(ctx) != "jp" {
				t.Fatal("storefront lost")
			}
			if req.Quality == "2160p" && !req.AVCOnly {
				return VideoResolveResult{Protocol: "hls", Quality: req.Quality}, nil
			}
			return VideoResolveResult{}, errors.New("no compatible rendition")
		},
		ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
			classic++
			return nil, amcore.ErrNoClassicAssets
		},
		MusicVideoPreview: func(context.Context, string, string) (string, error) {
			return "https://example.org/preview", nil
		},
	})
	defer svc.Close()
	req := VideoResolveRequest{VideoID: "1677888865", Storefront: " JP ", Quality: "4K", Enhanced: true}
	res, err := svc.ResolveVideo(t.Context(), req)
	if err != nil || res.Protocol != "hls" || res.Quality != "2160p" || classic != 0 {
		t.Fatalf("enhanced resolution: %s %s, classic=%d err=%v", res.Protocol, res.Quality, classic, err)
	}
	req.AVCOnly = true
	if _, err = svc.ResolveVideo(t.Context(), req); StatusCode(err) != http.StatusNotAcceptable || classic != 0 {
		t.Fatalf("explicit 4K downgraded: %v, classic=%d", err, classic)
	}
	req.Quality = ""
	res, err = svc.ResolveVideo(t.Context(), req)
	if err != nil || res.Protocol != "preview" || classic != 1 {
		t.Fatalf("automatic fallback: %s classic=%d err=%v", res.Protocol, classic, err)
	}
	req.Preview = true
	_, _ = svc.ResolveVideo(t.Context(), req)
	req.Preview, req.Enhanced = false, false
	_, _ = svc.ResolveVideo(t.Context(), req)
	if enhanced != 3 || classic != 2 {
		t.Fatalf("unexpected dispatches: enhanced=%d classic=%d", enhanced, classic)
	}
}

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
