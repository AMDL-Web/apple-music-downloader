//go:build !js

package ui

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func findMainTitle(t *testing.T, tt *ui.Tester, text string) ui.Rect {
	t.Helper()
	for _, n := range tt.AccessAll() {
		if !n.Offscreen && n.Name == text && n.Bounds.X >= sidebarWidth && n.Bounds.W > 0 && n.Bounds.H > 0 {
			return n.Bounds
		}
	}
	t.Fatalf("missing main-canvas title %q (sidebarWidth=%d): %v", text, sidebarWidth, tt.Texts())
	return ui.Rect{}
}

func TestRecognizeHeaderMatchesLibraryDesktopAlignment(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Store.Conn.Phase = client.Live
	a.Store.Server.Accounts = []client.Account{{ID: "acc-1", Enabled: true, AppleLibrary: true}}
	a.Screen = ScreenLibrary

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()

	libTitle := findMainTitle(t, tt, locales.NavLibrary())

	a.Go(ScreenRecognize)
	tt.Frame()
	tt.Advance(time.Second)

	recTitle := findMainTitle(t, tt, locales.NavRecognize())
	if abs32(recTitle.X-libTitle.X) > 0.5 {
		t.Errorf("Recognize title X=%.1f, want Library title X=%.1f", recTitle.X, libTitle.X)
	}
	if abs32(recTitle.Y-libTitle.Y) > 0.5 || abs32(recTitle.H-libTitle.H) > 0.5 {
		t.Errorf("Recognize title vertical bounds (Y=%.1f, H=%.1f), want Library (Y=%.1f, H=%.1f)",
			recTitle.Y, recTitle.H, libTitle.Y, libTitle.H)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeHistoryPopoverPanelFrameOverWallpaper(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenRecognize
	a.Store.Conn.Phase = client.Live
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	const title = "Previous song"
	a.Store.Recognize.History = []store.RecognizeHistoryEntry{{
		Source: "mic",
		Result: client.RecognizeResult{
			Matched: true,
			Match:   client.RecognizeMatch{Matched: true, Title: title, Artist: "Artist"},
		},
	}}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()

	if err := tt.Click(locales.RecognizeHistory()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)

	header := visibleTarget(t, tt, ui.RoleButton, locales.RecognizeClearHistory())
	row := visibleTarget(t, tt, ui.RoleButton, title)
	scene := tt.Scene()
	var sawFill, sawShadow bool
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Radii[0] == 0 || op.Color.A == 0 || b.W >= float32(scene.Width)/2 ||
			!b.Contains(header.Center().X*scene.Scale, header.Center().Y*scene.Scale) ||
			!b.Contains(row.Center().X*scene.Scale, row.Center().Y*scene.Scale) {
			continue
		}
		if op.Blur > 0 {
			sawShadow = true
			continue
		}
		sawFill = true
		if op.Color.A != 255 {
			t.Errorf("history panel fill alpha %d, want 255 (opaque over wallpaper)", op.Color.A)
		}
		if op.Border[0] <= 0 || op.BorderColor.A == 0 {
			t.Errorf("history panel missing PopoverPanelFrame hairline border: border=%v color=%+v", op.Border, op.BorderColor)
		}
		break
	}
	if !sawFill {
		t.Fatal("missing opaque fill op around recognize history header and row")
	}
	if !sawShadow {
		t.Fatal("missing PopoverPanelFrame elevation shadow around recognize history panel")
	}

	tt.ClickAt(row.Center())
	tt.Advance(time.Second)
	if a.Store.Recognize.Result == nil || a.Store.Recognize.Result.Match.Title != title {
		t.Fatalf("clicking history row did not restore match: %+v", a.Store.Recognize.Result)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestMiniPlayerSideRightPopoverOpaqueAndEmbeddedUnframed(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Store.Conn.Phase = client.Live
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	p := NewPlayback()
	p.Available.Set(true)
	a.Player = p

	tracks := make([]listening.Track, 8)
	for i := range tracks {
		tracks[i] = listening.Track{
			ID:       fmt.Sprintf("mp-%d", i+1),
			Title:    fmt.Sprintf("Mini Track %d", i+1),
			Artist:   "Artist",
			Duration: 180 * time.Second,
		}
	}
	p.Begin(tracks, listening.Start{Index: 0, Volume: 0.6})
	p.SetState(listening.Status{ID: "mp-1", Index: 0, Playing: true, Volume: 0.6, Duration: 180 * time.Second})

	// 1. Tall desktop: queue popover embeds inside the sidebar above the player card,
	// without adding a PopoverPanelFrame border to the card or embedded queue.
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()

	seek := visibleTarget(t, tt, ui.RoleSlider, locales.PlayerSeek())
	expand := visibleTarget(t, tt, ui.RoleButton, locales.PlayerNow())
	qBtn := visibleTarget(t, tt, ui.RoleButton, locales.PlayerQueue())
	tt.ClickAt(qBtn.Center())
	tt.Advance(time.Second)

	row1 := visibleTarget(t, tt, ui.RoleButton, "Mini Track 1")
	row2 := visibleTarget(t, tt, ui.RoleButton, "Mini Track 2")
	if row1.X+row1.W > sidebarWidth {
		t.Fatalf("embedded mini queue escaped sidebar: %v (sidebarWidth=%d)", row1, sidebarWidth)
	}
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Blur > 0 || op.Border[0] == 0 {
			continue
		}
		b := op.Transform.Bounds(op.Rect)
		if b.W < float32(scene.Width)/2 &&
			b.Contains(seek.Center().X*scene.Scale, seek.Center().Y*scene.Scale) &&
			b.Contains(expand.Center().X*scene.Scale, expand.Center().Y*scene.Scale) {
			t.Errorf("mini player card should not gain a border: border=%v color=%+v rect=%v", op.Border, op.BorderColor, b)
		}
		if b.W < float32(scene.Width)/2 &&
			b.Contains(row1.Center().X*scene.Scale, row1.Center().Y*scene.Scale) &&
			b.Contains(row2.Center().X*scene.Scale, row2.Center().Y*scene.Scale) {
			t.Errorf("in-sidebar embedded mini queue should stay borderless: border=%v rect=%v", op.Border, b)
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(time.Second)

	// 2. Short desktop window where sidebar elastic gap cannot fit the popovers
	// above the mini player card: both queue and volume pop to the right over
	// the main canvas using opaque PopoverPanelFrame.
	tt.Resize(1280, 340)
	tt.Advance(time.Second)

	checkRightPopover := func(name string, triggerLabel string, probeA, probeB ui.Rect) {
		t.Helper()
		if probeA.X < sidebarWidth {
			t.Fatalf("%s did not pop right of sidebar: %v (sidebarWidth=%d)", name, probeA, sidebarWidth)
		}
		sc := tt.Scene()
		var sawFill, sawShadow bool
		for _, op := range sc.Ops {
			b := op.Transform.Bounds(op.Rect)
			if op.Radii[0] == 0 || op.Color.A == 0 || b.W >= float32(sc.Width)/2 ||
				!b.Contains(probeA.Center().X*sc.Scale, probeA.Center().Y*sc.Scale) ||
				!b.Contains(probeB.Center().X*sc.Scale, probeB.Center().Y*sc.Scale) {
				continue
			}
			if op.Blur > 0 {
				sawShadow = true
				continue
			}
			if !sawFill {
				sawFill = true
				if op.Color.A != 255 {
					t.Errorf("%s right-popover fill alpha %d, want 255 (opaque over wallpaper)", name, op.Color.A)
				}
				if op.Border[0] <= 0 || op.BorderColor.A == 0 {
					t.Errorf("%s right-popover missing PopoverPanelFrame hairline border: border=%v color=%+v", name, op.Border, op.BorderColor)
				}
			}
		}
		if !sawFill {
			t.Fatalf("%s right-popover missing opaque fill op", name)
		}
		if !sawShadow {
			t.Fatalf("%s right-popover missing PopoverPanelFrame elevation shadow", name)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
		trig, ok := tt.AccessByRole(ui.RoleButton, triggerLabel)
		if !ok || trig.Expanded {
			t.Fatalf("%s did not close on Escape: ok=%v expanded=%v", name, ok, trig.Expanded)
		}
	}

	qBtn = visibleTarget(t, tt, ui.RoleButton, locales.PlayerQueue())
	tt.ClickAt(qBtn.Center())
	tt.Advance(time.Second)
	checkRightPopover("mini-queue", locales.PlayerQueue(),
		visibleTarget(t, tt, ui.RoleButton, "Mini Track 1"),
		visibleTarget(t, tt, ui.RoleButton, "Mini Track 2"),
	)

	spkBtn := visibleTarget(t, tt, ui.RoleButton, locales.PlayerVolume())
	tt.ClickAt(spkBtn.Center())
	tt.Advance(time.Second)
	checkRightPopover("mini-volume", locales.PlayerVolume(),
		visibleTarget(t, tt, ui.RoleButton, locales.PlayerMute()),
		visibleTarget(t, tt, ui.RoleSlider, locales.PlayerVolume()),
	)

	assertNoTesterDiagnostics(t, tt)
}
