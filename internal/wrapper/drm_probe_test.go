package wrapper

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
)

func TestProbeAccountHonorsSelectorAndHealth(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	c := &Client{
		nowFn: func() time.Time { return now },
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Ready: true},
				{ID: "acct-cn-default", Name: "cn@example.com", Region: "cn", Ready: true, Default: true},
				{ID: "acct-cn-alt", Name: "cn-alt@example.com", Region: "CN", Ready: true},
				{ID: "acct-excluded", Name: "off@example.com", Region: "gb", Ready: true},
				{ID: "acct-not-ready", Name: "nr@example.com", Region: "us", Ready: false},
				{ID: "acct-no-region", Name: "nr2@example.com", Ready: true},
			}
		},
	}
	c.SetSchedulingExcluded([]string{"acct-excluded"})

	check := func(ctx context.Context, id, sf string) {
		t.Helper()
		got, region := c.ProbeAccount(ctx)
		if region != sf || sf != "" && amcore.AccountFromContext(got) != id {
			t.Fatalf("probe account %q/%q, want %q/%q", amcore.AccountFromContext(got), region, id, sf)
		}
	}
	check(t.Context(), "acct-cn-default", "cn")
	check(amcore.WithRegion(t.Context(), "jp"), "acct-jp", "jp")
	check(amcore.WithAccount(t.Context(), "acct-cn-alt"), "acct-cn-alt", "cn")
	check(amcore.WithRegion(t.Context(), "gb"), "", "")
	check(amcore.WithRegion(t.Context(), "us"), "", "")
	check(amcore.WithRegion(t.Context(), "de"), "", "")

	c.observeError(t.Context(), "acct-cn-default", amcore.ErrDeviceLimitReached)
	check(t.Context(), "", "")
	check(amcore.WithRegion(t.Context(), "cn"), "acct-cn-alt", "cn")
}

func TestDRMSessionExpiredMapsObservesAndFailsOver(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		err  error
	}{
		{name: "amcore_sentinel", err: amcore.ErrSessionExpired},
		{name: "ampapi_401", err: ampapi.RequestError{StatusCode: http.StatusUnauthorized, Body: "expired"}},
		{name: "sdk_text", err: errors.New("amcore: store session expired while renewing token")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
			var mu sync.Mutex
			var expired []string
			var seen []string

			c := &Client{
				nowFn: func() time.Time { return now },
				localAccountsFn: func() []amcore.AccountInfo {
					return []amcore.AccountInfo{
						{ID: "acct-jp-1", Name: "jp1@example.com", Region: "jp", Ready: true, Default: true},
						{ID: "acct-jp-2", Name: "jp2@example.com", Region: "jp", Ready: true},
					}
				},
			}
			c.SetSessionExpiredHandler(func(id string) {
				mu.Lock()
				expired = append(expired, id)
				mu.Unlock()
			})
			c.nativeWebPlaybackMVFn = func(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
				id := amcore.AccountFromContext(ctx)
				mu.Lock()
				seen = append(seen, id)
				mu.Unlock()
				if id == "acct-jp-1" {
					return ampapi.WebPlaybackVideo{}, tc.err
				}
				return ampapi.WebPlaybackVideo{HLSPlaylistURL: "https://cdn.example/" + adamID + ".m3u8"}, nil
			}

			vid, err := c.WebPlaybackMusicVideo(amcore.WithRegion(t.Context(), "jp"), "12345")
			if err != nil {
				t.Fatalf("WebPlaybackMusicVideo failover err = %v", err)
			}
			if vid.HLSPlaylistURL != "https://cdn.example/12345.m3u8" {
				t.Fatalf("unexpected playlist URL %q", vid.HLSPlaylistURL)
			}
			if !slices.Equal(seen, []string{"acct-jp-1", "acct-jp-2"}) {
				t.Fatalf("seen accounts = %v, want [acct-jp-1 acct-jp-2]", seen)
			}
			if !slices.Equal(expired, []string{"acct-jp-1"}) {
				t.Fatalf("expired callbacks = %v, want [acct-jp-1]", expired)
			}
			if !c.health.State("acct-jp-1").SessionExpired {
				t.Fatal("acct-jp-1 should be marked SessionExpired in health state")
			}

			// When the remaining sibling also fails with session expiry, the returned
			// error must map to ErrSessionExpired and mark acct-jp-2 expired too.
			c.nativeAcquireDRMLicenseFn = func(ctx context.Context, _, _, _ string, _ []byte) ([]byte, error) {
				return nil, tc.err
			}
			_, err = c.AcquireDRMLicense(amcore.WithRegion(t.Context(), "jp"), "12345", ampapi.KeySystemWidevine, "skd://k", []byte("ch"))
			if !errors.Is(err, ErrSessionExpired) {
				t.Fatalf("AcquireDRMLicense err = %v, want ErrSessionExpired", err)
			}
			if !c.health.State("acct-jp-2").SessionExpired {
				t.Fatal("acct-jp-2 should be marked SessionExpired after license failure")
			}
		})
	}
}

func TestDRMFairPlayKeyAndExplicitAccountNoFailover(t *testing.T) {
	t.Parallel()
	var seen []string
	var expired []string

	c := &Client{
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-jp-1", Name: "jp1@example.com", Region: "jp", Ready: true, Default: true},
				{ID: "acct-jp-2", Name: "jp2@example.com", Region: "jp", Ready: true},
			}
		},
		nativeAcquireFairPlayMVKeyFn: func(ctx context.Context, _, keyURI string, _ amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
			id := amcore.AccountFromContext(ctx)
			seen = append(seen, id)
			if id == "acct-jp-1" {
				return nil, errors.New("amcore: media-user-token rejected")
			}
			k, _ := fairplay.NewKey(make([]byte, 16), make([]byte, 16))
			return &amcore.KeyMaterial{Key: k, KeyURI: keyURI}, nil
		},
	}
	c.SetSessionExpiredHandler(func(id string) { expired = append(expired, id) })

	// Explicit account selector must NOT fail over to sibling.
	_, err := c.AcquireFairPlayMusicVideoKey(amcore.WithAccount(t.Context(), "acct-jp-1"), "123", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{})
	if !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("explicit AcquireFairPlayMusicVideoKey err = %v, want ErrSessionExpired", err)
	}
	if !slices.Equal(seen, []string{"acct-jp-1"}) {
		t.Fatalf("explicit selector tried %v, want only [acct-jp-1]", seen)
	}
	if !slices.Equal(expired, []string{"acct-jp-1"}) {
		t.Fatalf("expired = %v, want [acct-jp-1]", expired)
	}

	// Subsequent region call routes directly to healthy sibling acct-jp-2.
	km, err := c.AcquireFairPlayMusicVideoKey(amcore.WithRegion(t.Context(), "jp"), "123", "skd://mv", amcore.FairPlayMusicVideoKeyOptions{})
	if err != nil || km == nil || km.KeyURI != "skd://mv" {
		t.Fatalf("region AcquireFairPlayMusicVideoKey = (%+v, %v)", km, err)
	}
	if !slices.Equal(seen, []string{"acct-jp-1", "acct-jp-2"}) {
		t.Fatalf("seen = %v, want [acct-jp-1 acct-jp-2]", seen)
	}
}

func TestDRMHTTPClientUsesConfiguredOrBoundedDefault(t *testing.T) {
	t.Parallel()
	var nilClient *Client
	hc := nilClient.HTTPClient()
	if hc == nil || hc == http.DefaultClient || hc.Timeout <= 0 {
		t.Fatalf("default HTTPClient = %+v, want bounded non-DefaultClient", hc)
	}

	custom := &http.Client{Timeout: 12 * time.Second}
	c := &Client{httpClient: custom}
	if got := c.HTTPClient(); got != custom {
		t.Fatalf("configured HTTPClient = %p, want %p", got, custom)
	}
}
