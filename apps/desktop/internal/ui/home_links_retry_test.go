package ui

import (
	"encoding/json"
	"math"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestFailedLinkCardPillCopyAndInlineRetry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("distinguishes catalog_not_found from transient failure and matches touch targets", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.Screen = ScreenHome
		a.Store.Omni.Text = "links"
		a.Store.Omni.Links = []*store.Link{
			{
				URL:     "https://music.apple.com/us/album/missing/404",
				State:   store.LinkFailed,
				Err:     "read Apple Music catalog: Apple Music has no album 404 (404)",
				ErrCode: "catalog_not_found",
			},
			{
				URL:     "https://music.apple.com/us/album/timeout/504",
				State:   store.LinkFailed,
				Err:     "the Apple Music catalog did not answer within 15s",
				ErrCode: "upstream_timeout",
			},
		}

		tt := ui.NewTester(a.View, 1280, 800)
		defer tt.Close()
		tt.Frame()

		if !tt.HasText(locales.LinkNotFound()) {
			t.Errorf("catalog_not_found card missing %q pill: %q", locales.LinkNotFound(), tt.Texts())
		}
		if !tt.HasText(locales.LinkLookupFailed()) {
			t.Errorf("upstream_timeout card missing %q pill: %q", locales.LinkLookupFailed(), tt.Texts())
		}
		retryRect, ok := tt.Find(locales.ActionRetry())
		if !ok {
			t.Fatalf("failed link card missing %q button: %q", locales.ActionRetry(), tt.Texts())
		}
		if math.Abs(float64(retryRect.W-28)) > 0.5 || math.Abs(float64(retryRect.H-28)) > 0.5 {
			t.Errorf("desktop retry button size = %.1fx%.1f, want 28x28", retryRect.W, retryRect.H)
		}

		// Verify phone touch target matches remove button (40x40 DIP).
		phoneTT := ui.NewTester(a.View, 390, 844)
		defer phoneTT.Close()
		phoneTT.Frame()
		phoneRetry, ok := phoneTT.Find(locales.ActionRetry())
		if !ok {
			t.Fatalf("phone failed link card missing %q button", locales.ActionRetry())
		}
		if math.Abs(float64(phoneRetry.W-40)) > 0.5 || math.Abs(float64(phoneRetry.H-40)) > 0.5 {
			t.Errorf("phone retry button size = %.1fx%.1f, want 40x40", phoneRetry.W, phoneRetry.H)
		}
	})

	t.Run("clicking Retry transitions card to Looking up and resolves when backend recovers", func(t *testing.T) {
		const url = "https://music.apple.com/us/album/recover/987654"
		var calls atomic.Int32
		gate := make(chan struct{})
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup" {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					w.WriteHeader(http.StatusGatewayTimeout)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{
							"code":    "upstream_timeout",
							"message": "the Apple Music catalog did not answer within 15s",
						},
					})
					return
				}
				<-gate
				_ = json.NewEncoder(w).Encode(client.Lookup{
					Type:       "album",
					ID:         "987654",
					Title:      "Recovered Album",
					ArtistName: "Example Artist",
					TrackCount: 12,
					Storefront: "us",
				})
				return
			}
			http.NotFound(w, r)
		})

		a, settle := threadApp(t, remoteSettings(), testkit.Serve(t, h), nil)
		a.Screen = ScreenHome

		a.Store.SetOmniText(url)
		settle(func() bool {
			return len(a.Store.Omni.Links) == 1 && a.Store.Omni.Links[0].State == store.LinkFailed
		})
		a.Sync()

		tt := ui.NewTester(a.View, 1280, 800)
		defer tt.Close()
		tt.Frame()

		if !tt.HasText(locales.LinkLookupFailed()) {
			t.Fatalf("failed card did not show %q: %q", locales.LinkLookupFailed(), tt.Texts())
		}
		if err := tt.Click(locales.ActionRetry()); err != nil {
			t.Fatalf("click Retry: %v", err)
		}
		tt.Frame()

		if a.Store.Omni.Links[0].State != store.LinkPending {
			t.Fatalf("after clicking Retry: state = %v, want LinkPending", a.Store.Omni.Links[0].State)
		}
		if !tt.HasText(locales.LinkLookingUp()) {
			t.Errorf("after clicking Retry: card did not show %q: %q", locales.LinkLookingUp(), tt.Texts())
		}

		close(gate)
		settle(func() bool {
			return len(a.Store.Omni.Links) == 1 && a.Store.Omni.Links[0].State == store.LinkReady
		})
		a.Sync()
		tt.Frame()

		if !tt.HasText("Recovered Album") || !tt.HasText(locales.LinkReady()) {
			t.Errorf("after recovery: card did not resolve to Ready: %q", tt.Texts())
		}
		if _, ok := tt.Find(locales.ActionRetry()); ok {
			t.Errorf("resolved card still renders Retry button")
		}
	})
}
