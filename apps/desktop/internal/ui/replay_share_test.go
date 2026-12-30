package ui

import (
	"math"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestReplayShareModalDismissalUnlocksReel(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavRichFixture(t, nil)
	a.openReplayHighlights("year-2026", false)
	until(func() bool { return a.Store.Replay.Abridged[2026].Loaded })
	tt.Advance(time.Second)
	for _, via := range []string{"Escape", "backdrop", "close"} {
		a.openReplayShare("year-2026", "year")
		until(func() bool { return a.replay.shareURL != "" })
		tt.Advance(time.Second)
		at := a.replay.highlightsSlide
		tt.Key(0, ui.KeyDown)
		if a.replay.highlightsSlide != at {
			t.Fatalf("%s: modal leaked input", via)
		}
		switch via {
		case "Escape":
			tt.Key(0, ui.KeyEscape)
		case "backdrop":
			tt.ClickAt(ui.Point{X: 45, Y: 120})
		default:
			b, ok := tt.AccessByRole(ui.RoleButton, locales.ActionClose())
			if !ok {
				t.Fatal("no close control")
			}
			tt.ClickAt(b.Bounds.Center())
		}
		a.bumpReplayUI()
		tt.Advance(time.Second)
		if a.replay.shareOpen || a.sig.replayShareOpen.Peek() || !a.replay.highlightsOpen || a.replay.highlightsSlide != at {
			t.Fatalf("%s left a hidden modal or closed the underlying chapter", via)
		}
		tt.Key(0, ui.KeyDown)
		tt.Advance(time.Second)
		if a.replay.highlightsSlide == at {
			t.Fatalf("%s kept chapter navigation locked", via)
		}
	}
}

func TestReplayShareRetryKeepsTheRequestedCard(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var tries atomic.Int32
	var requested atomic.Value
	a, tt, until := replayNavRichFixture(t, map[string]http.HandlerFunc{
		"GET /api/v1/replay/periods/year-2026/share-asset": func(w http.ResponseWriter, r *http.Request) {
			requested.Store(r.URL.Query().Get("asset_kind"))
			if tries.Add(1) == 1 {
				http.Error(w, "try again", http.StatusBadRequest)
				return
			}
			testkit.Reply(w, http.StatusOK, client.ReplayShareAsset{PeriodID: "year-2026", URL: "https://example.invalid/second.png"})
		},
	})
	a.requestReplayShare("year-2026", "milestone")
	until(func() bool { return a.replay.shareErr != "" })
	tt.Advance(time.Second)
	before, ok := tt.AccessByRole(ui.RoleDialog, locales.ReplayExportCard())
	retry, present := tt.AccessByRole(ui.RoleButton, locales.ActionRetry())
	if !ok || !present {
		t.Fatal("missing dialog or retry control")
	}
	tt.ClickAt(retry.Bounds.Center())
	until(func() bool { return a.replay.shareURL != "" })
	tt.Advance(time.Second)
	after, ok := tt.AccessByRole(ui.RoleDialog, locales.ReplayExportCard())
	if requested.Load() != "milestone" || !ok || before.Bounds != after.Bounds {
		t.Fatalf("retry changed card to %q, modal %v -> %v", requested.Load(), before.Bounds, after.Bounds)
	}
}

func TestReplaySharePosterAndActionsStayAligned(t *testing.T) {
	// Locales change process-wide text and font selection.
	ui.TakeTurn(t)
	for _, lang := range []string{"zh-Hans", "zh-Hant", "en", "ja"} {
		t.Run(lang, func(t *testing.T) {
			setTestLocale(t, lang)
			a, tt, until := replayNavRichFixture(t, nil)
			tt.SetLocale(lang)
			tt.SetScale(2)
			tt.SetReduceMotion(true)
			var poster, bar ui.Element
			replayLayoutProbes.Store(a, func(key string, el ui.Element) {
				switch key {
				case "replay-share-poster":
					poster = el
				case "replay-share-actions":
					bar = el
				}
			})
			defer replayLayoutProbes.Delete(a)
			a.openReplayShare("year-2026", "year")
			tt.Frame()
			if a.replayShareBlur() == 0 {
				t.Fatal("reduced motion should settle the backdrop immediately")
			}
			if !poster.Valid() || !bar.Valid() {
				t.Fatal("the loading state must already reserve both surfaces")
			}
			initial, buttons := poster.Bounds(), bar.Bounds()
			until(func() bool { return a.replay.shareURL != "" })
			tt.Advance(time.Second)
			if poster.Bounds() != initial || bar.Bounds() != buttons {
				t.Fatal("link readiness moved the poster or controls")
			}
			for _, size := range []ui.Size{{Width: 1280, Height: 800}, {Width: 816, Height: 620}, {Width: 816, Height: 520}, {Width: 1920, Height: 1080}} {
				tt.Resize(size.Width, size.Height)
				tt.Advance(time.Second)
				p, b := poster.Bounds(), bar.Bounds()
				if p.W*16 != p.H*9 || p.X != b.X || p.W != b.W || b.Y <= p.Y+p.H || p.Y < 0 || b.Y+b.H > size.Height {
					t.Fatalf("misaligned or cropped at %v: poster %v, bar %v", size, p, b)
				}
				var first, last ui.Rect
				var end float32
				for _, name := range []string{locales.ReplayShare(), locales.ActionCopyLink(), locales.ActionClose()} {
					v, ok := tt.AccessByRole(ui.RoleButton, name)
					box := v.Bounds
					if !ok || box.Empty() || v.UnclippedBounds != box || box.X < max(b.X, end) || box.X+box.W > b.X+b.W || box.Center().Y != b.Center().Y {
						t.Fatalf("clipped or overlapping %q at %v: %v, bar %v", name, size, box, b)
					}
					if end == 0 {
						first = box
					}
					last, end = box, box.X+box.W
				}
				assertConcentricCapsuleInsets(t, "share actions", b, first, last)
				if first.X-b.X != 8 || last.W != last.H {
					t.Fatalf("incorrect inset or non-circular close at %v: %v %v %v", size, b, first, last)
				}
				// Inspect the painted contours, as for the home search field.
				// A fixed card radius can pass every layout check above.
				scene := tt.Scene()
				// MyGo snaps each painted edge to a device pixel. Text shaping
				// can leave the accessible button width fractional.
				px := func(dip float32) float32 { return float32(math.Round(float64(dip * scene.Scale))) }
				for name, box := range map[string]ui.Rect{"actions": b, "share": first, "close": last} {
					x, y := px(box.X), px(box.Y)
					pixels := ui.Rect{X: x, Y: y, W: px(box.X+box.W) - x, H: px(box.Y+box.H) - y}
					found := false
					for _, op := range scene.Ops {
						if op.Radii[0] == 0 || ui.Rect(op.Rect) != pixels {
							continue
						}
						assertCapsuleCorners(t, name, pixels, op.Radii)
						found = true
						break
					}
					if !found {
						t.Errorf("no rounded fill for %s at %v", name, box)
					}
				}
			}
			share, _ := tt.AccessByRole(ui.RoleButton, locales.ReplayShare())
			tt.ClickAt(share.Bounds.Center())
			if a.Act.(*fakeActions).openedURL != a.replay.shareURL || !a.replay.shareOpen {
				t.Fatal("share should open the original image and leave the preview available")
			}
			if err := tt.Focus(locales.ActionCopyLink()); err != nil {
				t.Fatal(err)
			}
			copyButton, _ := tt.AccessByRole(ui.RoleButton, locales.ActionCopyLink())
			tt.Key(0, ui.KeyEnter)
			tt.Advance(350 * time.Millisecond)
			copied, ok := tt.AccessByRole(ui.RoleButton, locales.ActionCopied())
			if !ok || !copied.Focused || copied.Bounds != copyButton.Bounds || a.Act.(*fakeActions).copied != a.replay.shareURL {
				t.Fatalf("copy lost its link, position or focus: %v -> %v, focused %v", copyButton.Bounds, copied.Bounds, copied.Focused)
			}
			tt.Advance(3 * time.Second)
			reset, ok := tt.AccessByRole(ui.RoleButton, locales.ActionCopyLink())
			if !ok || !reset.Focused || reset.Bounds != copyButton.Bounds {
				t.Fatal("copy feedback did not reset in place")
			}
		})
	}
}
