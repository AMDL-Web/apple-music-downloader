package webplayer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"

	"amdl/internal/config"
	"amdl/internal/mvstream"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func TestHLSDoesNotProbeClassicForGapsOrDowngrades(t *testing.T) {
	t.Parallel()
	for _, tiers := range [][]string{{"2160p", "480p"}, {"480p"}, {"1080p", "720p", "480p"}} {
		svc := New(Config{
			EnhancedVideo: func(context.Context, VideoResolveRequest) (VideoResolveResult, error) {
				return VideoResolveResult{Protocol: "hls", Quality: "480p", Available: tiers}, nil
			},
			ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
				t.Error("unnecessary Classic dispatch")
				return nil, amcore.ErrNoClassicAssets
			},
		})
		defer svc.Close()
		for _, q := range []string{"best", "480p"} {
			got, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "1468538206", Quality: q, Enhanced: true})
			if err != nil || got.Protocol != "hls" || got.Quality != "480p" || !slices.Equal(got.Available, tiers) {
				t.Fatalf("selection %s: %s %s %v %v", q, got.Protocol, got.Quality, got.Available, err)
			}
		}
	}
}

func TestClassicExplicitTierNeverUsesNeighbor(t *testing.T) {
	t.Parallel()
	svc := New(Config{ClassicDispatch: func(context.Context, string) (*amcore.ClassicDispatch, error) {
		return amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
			Assets: []amclassic.ClassicAsset{{Flavor: "sdmv", Kind: "music-video", FileExtension: "m4v", URL: "https://example.org/sd.m4v", Sinfs: []amclassic.SinfEntry{{ID: 1}}}},
			DeriveKeys: func(amclassic.ClassicAsset, bool) (map[string]amclassic.TrackKey, error) {
				t.Error("prepared an unrequested asset")
				return nil, errors.New("unexpected prepare")
			},
		}), nil
	}})
	defer svc.Close()
	menu, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "1468538206", DiscoverOnly: true})
	if err != nil || !slices.Equal(menu.Available, []string{"480p"}) || len(menu.Keys) > 0 || menu.MediaURL != "" {
		t.Fatalf("bad menu %v %v", menu.Available, err)
	}
	_, err = svc.ResolveVideo(t.Context(), VideoResolveRequest{VideoID: "1468538206", Quality: "1080p"})
	if Category(err) != "quality" {
		t.Fatalf("missing tier: %v", err)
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
	if res.Protocol != "preview" || res.Quality != "preview" || res.FallbackReason != "unavailable" {
		t.Fatalf("fallback res = %+v, want preview/unavailable", res)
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

func TestVideoCatalogScope(t *testing.T) {
	t.Parallel()
	var c videoCatalog
	now := time.Now()
	one, keysOne := c.get("1", "jp", "A", now, false)
	got, gotKeys := c.get("1", "jp", "A", now.Add(time.Second), false)
	if got != one || gotKeys != keysOne {
		t.Fatal("warm title or key cache lost")
	}
	refreshed, refreshedKeys := c.get("1", "jp", "A", now.Add(2*time.Second), true)
	if refreshed == one || refreshedKeys == keysOne {
		t.Fatal("refresh=true must invalidate warm catalog and key cache")
	}
	one, keysOne = refreshed, refreshedKeys
	for _, change := range []struct {
		id, sf, account string
		when            time.Time
	}{
		{"2", "jp", "A", now}, {"2", "us", "A", now}, {"2", "us", "B", now}, {"2", "us", "B", now.Add(3 * time.Minute)},
	} {
		next, nextKeys := c.get(change.id, change.sf, change.account, change.when, false)
		if next == one || nextKeys == keysOne {
			t.Fatalf("reused after %+v", change)
		}
		one, keysOne = next, nextKeys
	}
}

func TestResolveVideoForegroundPlaybackBindingRefreshAndTelemetry(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	wrappertest.SeedAccount(t, stateDir, "acct-jp", "jp@example.com", "143462-1,31", "20001", "MUT_JP")
	pool, err := wrapper.Open(stateDir, wrapper.OpenOptions{KeyCacheDir: t.TempDir()})
	if err != nil {
		t.Fatalf("wrapper.Open: %v", err)
	}
	defer pool.Close()

	var (
		logBuf          bytes.Buffer
		edgeCalls       int
		seenCatalogs    []*mvstream.Catalog
		seenKeyCaches   []*mvstream.KeyCache
		seenHTTPClients []*http.Client
		seenProviders   []mvstream.LiveProvider
		seenAccounts    []string
	)
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	svc := New(Config{
		Pool:   pool,
		Logger: logger,
		NewPlaybackTransport: func() *cdnhttp.EdgeTransport {
			edgeCalls++
			return cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{})
		},
		EnhancedVideo: func(ctx context.Context, req VideoResolveRequest) (VideoResolveResult, error) {
			seenCatalogs = append(seenCatalogs, mvstream.CatalogFromContext(ctx))
			seenKeyCaches = append(seenKeyCaches, mvstream.KeyCacheFromContext(ctx))
			seenHTTPClients = append(seenHTTPClients, mvstream.HTTPClientFromContext(ctx))
			seenProviders = append(seenProviders, mvstream.LiveProviderFromContext(ctx))
			seenAccounts = append(seenAccounts, amcore.AccountFromContext(ctx))
			if req.Quality == "480p" {
				return VideoResolveResult{}, errors.New("network failure https://cdn.example/secret?accessKey=secret123")
			}
			return VideoResolveResult{
				Protocol: "hls",
				Quality:  "1080p",
				StreamID: "hls:https://cdn.example/1080.m3u8",
				Codec:    "hevc",
			}, nil
		},
	})
	defer svc.Close()

	// First resolve binds foreground PlaybackBinding and dedicated playback transport.
	res, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1802871614",
		Storefront: "jp",
		Quality:    "1080p",
		Enhanced:   true,
	})
	if err != nil || res.Protocol != "hls" || res.Quality != "1080p" {
		t.Fatalf("first ResolveVideo = (%+v, %v)", res, err)
	}
	if edgeCalls != 1 {
		t.Fatalf("NewPlaybackTransport calls = %d, want 1", edgeCalls)
	}
	if _, ok := seenProviders[0].(*wrapper.PlaybackBinding); !ok {
		t.Fatalf("foreground LiveProvider = %T, want *wrapper.PlaybackBinding", seenProviders[0])
	}
	if seenHTTPClients[0] == nil || seenHTTPClients[0] == http.DefaultClient {
		t.Fatalf("expected dedicated foreground HTTPClient, got %v", seenHTTPClients[0])
	}
	if seenAccounts[0] != "acct-jp" {
		t.Fatalf("bound account = %q, want acct-jp", seenAccounts[0])
	}

	// Second resolve without Refresh reuses warm Catalog, KeyCache, and owner HTTP client.
	if _, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1802871614",
		Storefront: "jp",
		Quality:    "1080p",
		Enhanced:   true,
	}); err != nil {
		t.Fatalf("second ResolveVideo: %v", err)
	}
	if seenCatalogs[1] != seenCatalogs[0] || seenKeyCaches[1] != seenKeyCaches[0] {
		t.Fatal("expected warm Catalog and KeyCache reuse when Refresh=false")
	}
	if seenHTTPClients[1] != seenHTTPClients[0] {
		t.Fatal("expected foreground owner HTTPClient reuse across requests")
	}

	// Third resolve with Refresh=true invalidates both Catalog and KeyCache.
	if _, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1802871614",
		Storefront: "jp",
		Quality:    "1080p",
		Enhanced:   true,
		Refresh:    true,
	}); err != nil {
		t.Fatalf("refresh ResolveVideo: %v", err)
	}
	if seenCatalogs[2] == seenCatalogs[0] || seenKeyCaches[2] == seenKeyCaches[0] {
		t.Fatal("Refresh=true did not replace Catalog and KeyCache")
	}

	// Verify structured telemetry logs were emitted and redact query secrets.
	_, _ = svc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1802871614",
		Storefront: "jp",
		StreamID:   "hls:https://cdn.example/480.m3u8",
		Quality:    "480p",
		Enhanced:   true,
	})
	logs := logBuf.String()
	if !strings.Contains(logs, "player video resolve") || !strings.Contains(logs, "refresh=true") {
		t.Fatalf("missing structured resolve telemetry in logs:\n%s", logs)
	}
	if !strings.Contains(logs, "player video resolve failed") {
		t.Fatalf("missing structured failure telemetry in logs:\n%s", logs)
	}
	if strings.Contains(logs, "secret123") {
		t.Fatalf("resolve failure telemetry leaked URL query secret:\n%s", logs)
	}
}

func TestResolveVideoPreviewFallbackReasonWithoutLocalAccount(t *testing.T) {
	t.Parallel()

	// 1. Remote-only wrapper (no local built-in account) degrades MV playback
	// to preview with FallbackReason="account".
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"ready":   true,
					"regions": []string{"jp"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer remoteSrv.Close()

	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper: config.WrapperConfig{
			Enabled: true,
			Address: remoteSrv.URL,
		},
	})
	if err != nil {
		t.Fatalf("wrapper.Open: %v", err)
	}
	defer pool.Close()

	svc := New(Config{
		Pool: pool,
		EnhancedVideo: func(ctx context.Context, _ VideoResolveRequest) (VideoResolveResult, error) {
			if live := mvstream.LiveProviderFromContext(ctx); live != nil {
				if _, err := live.WebPlaybackMusicVideo(ctx, "1800447875"); err != nil {
					return VideoResolveResult{}, err
				}
			}
			return VideoResolveResult{}, wrapper.ErrUnavailable
		},
		MusicVideoPreview: func(_ context.Context, _, _ string) (string, error) {
			return "https://video-ssl.itunes.apple.com/preview.m4v", nil
		},
	})
	defer svc.Close()

	res, err := svc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1800447875",
		Storefront: "jp",
		Enhanced:   true,
	})
	if err != nil {
		t.Fatalf("remote-only ResolveVideo: %v", err)
	}
	if res.Protocol != "preview" || res.Quality != "preview" || res.FallbackReason != "account" {
		t.Fatalf("remote-only fallback = %+v, want preview with fallback_reason=account", res)
	}

	// 2. Signed-out pool (no local account, no remote wrapper) also reports account.
	emptyPool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{KeyCacheDir: t.TempDir()})
	if err != nil {
		t.Fatalf("wrapper.Open empty: %v", err)
	}
	defer emptyPool.Close()

	emptySvc := New(Config{
		Pool: emptyPool,
		MusicVideoPreview: func(_ context.Context, _, _ string) (string, error) {
			return "https://video-ssl.itunes.apple.com/preview.m4v", nil
		},
	})
	defer emptySvc.Close()

	res, err = emptySvc.ResolveVideo(t.Context(), VideoResolveRequest{
		VideoID:    "1800447875",
		Storefront: "jp",
	})
	if err != nil {
		t.Fatalf("signed-out ResolveVideo: %v", err)
	}
	if res.Protocol != "preview" || res.Quality != "preview" || res.FallbackReason != "account" {
		t.Fatalf("signed-out fallback = %+v, want preview with fallback_reason=account", res)
	}
}
