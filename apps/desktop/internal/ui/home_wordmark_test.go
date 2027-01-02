package ui

import (
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/brand"
	"amdl/apps/desktop/locales"
)

func TestHomeWordmarkDesktopProportions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Screen, a.FlatBackdrop = ScreenHome, true
	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	const scale = 2
	tt.SetScale(scale)
	for _, tc := range []struct{ width, inkWidth float32 }{
		{1280, 338}, // Wide field, unchanged artwork.
		{680, 301},  // Compact field, 47% of 640 DIP.
	} {
		tt.Resize(tc.width, 800)
		tt.Frame()
		field := visibleTarget(t, tt, ui.RoleTextField, locales.HomePlaceholder())
		pill := enclosingGlassBorder(t, tt, tc.width, "search field", field)
		mark := visibleTarget(t, tt, ui.RoleButton, locales.HomeLogoSwitch())

		// Compare with the flat background at the transparent corner. Include
		// both white strokes and colored shadows, but not the canvas padding.
		area := image.Rect(int(mark.X*scale), int(mark.Y*scale), int((mark.X+mark.W)*scale), int((mark.Y+mark.H)*scale))
		img := testRegion(t, tt, area)
		bg := img.RGBAAt(area.Min.X, area.Min.Y)
		var ink image.Rectangle
		for y := area.Min.Y; y < area.Max.Y; y++ {
			for x := area.Min.X; x < area.Max.X; x++ {
				if colorDeltaMax(img.RGBAAt(x, y), bg) > 20 {
					ink = ink.Union(image.Rect(x, y, x+1, y+1))
				}
			}
		}
		if w := float32(ink.Dx()) / scale; abs32(w-tc.inkWidth) > 1 {
			t.Errorf("visible wordmark width %.1f DIP for %.1f DIP field, want %.1f", w, pill.W, tc.inkWidth)
		}
		if gap := pill.Y - float32(ink.Max.Y)/scale; abs32(gap-32) > 1 {
			t.Errorf("visible wordmark gap %.1f DIP, want 32", gap)
		}
	}
}

func TestHomeWordmarkDefaultClickHoverCloseAndSettings(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, act := newTestApp(remoteSettings())
	a.Act = applyingActions{fakeActions: act, app: a}
	a.Screen = ScreenHome
	a.PageMotion = true
	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.SetScale(2)
	tt.Frame()

	// The idle field stays anchored whether or not the wordmark is visible.
	if got := a.homeLogoStyle(); got != brand.DefaultWordmark {
		t.Fatalf("default homeLogoStyle = %d, want %d", got, brand.DefaultWordmark)
	}
	markRect := visibleTarget(t, tt, ui.RoleButton, locales.HomeLogoSwitch())
	fieldRect := visibleTarget(t, tt, ui.RoleTextField, locales.HomePlaceholder())
	pillRect := enclosingGlassBorder(t, tt, 1280, "search field", fieldRect)
	if pillRect.W != 768 || pillRect.H != 64 {
		t.Errorf("desktop search field %.1f×%.1f DIP, want 768×64", pillRect.W, pillRect.H)
	}
	assertCenterY(t, "idle search field", pillRect, 800*0.46)
	if markRect.Y+markRect.H > pillRect.Y {
		t.Fatalf("wordmark bottom %.1f overlaps search pill top %.1f", markRect.Y+markRect.H, pillRect.Y)
	}
	if abs32(markRect.Center().X-pillRect.Center().X) > 1.5 {
		t.Fatalf("wordmark center X %.1f not aligned with search pill center X %.1f", markRect.Center().X, pillRect.Center().X)
	}

	// Clicking the wordmark cycles 6 -> 1 -> 2, persists HomeLogoStyle, and
	// runs a subtle scale pulse.
	tt.ClickAt(markRect.Center())
	tt.Frame()
	if a.Settings.HomeLogoStyle != 1 || act.applied == nil || act.applied.HomeLogoStyle != 1 {
		t.Fatalf("after 1st click: settings=%d applied=%+v, want 1", a.Settings.HomeLogoStyle, act.applied)
	}
	// Advance halfway through the scale pulse and verify completion settles cleanly.
	tt.Advance(60 * time.Millisecond)
	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()

	tt.ClickAt(markRect.Center())
	tt.Frame()
	if a.Settings.HomeLogoStyle != 2 || act.applied.HomeLogoStyle != 2 {
		t.Fatalf("after 2nd click: settings=%d applied=%+v, want 2", a.Settings.HomeLogoStyle, act.applied)
	}

	// Hovering reveals the top-right × close button; clicking × hides the
	// wordmark without cycling HomeLogoStyle and keeps the search field at 0px shift.
	if err := tt.Hover(locales.HomeLogoSwitch()); err != nil {
		t.Fatalf("hover wordmark: %v", err)
	}
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	closeRect := visibleTarget(t, tt, ui.RoleButton, locales.HomeLogoHide())
	if closeRect.X < markRect.X+markRect.W*0.75 || closeRect.Y > markRect.Y+markRect.H*0.35 {
		t.Fatalf("close button %v not anchored at top-right of wordmark %v", closeRect, markRect)
	}

	tt.ClickAt(closeRect.Center())
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if !a.Settings.HideHomeLogo || !act.applied.HideHomeLogo {
		t.Fatalf("after × click: HideHomeLogo=%v applied=%+v, want true", a.Settings.HideHomeLogo, act.applied)
	}
	if a.Settings.HomeLogoStyle != 2 {
		t.Fatalf("clicking × unexpectedly changed HomeLogoStyle to %d", a.Settings.HomeLogoStyle)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, locales.HomeLogoSwitch()); ok {
		t.Fatal("wordmark still present after dismiss animation finished")
	}
	fieldAfterHide := visibleTarget(t, tt, ui.RoleTextField, locales.HomePlaceholder())
	if abs32(fieldAfterHide.Y-fieldRect.Y) > 0.5 {
		t.Fatalf("search field shifted vertically on hide: before=%.1f after=%.1f", fieldRect.Y, fieldAfterHide.Y)
	}

	// Re-enabling via Settings -> Appearance switch persists HideHomeLogo=false
	// and brings the wordmark back on Home.
	a.Screen = ScreenSettings
	a.Sync()
	tt.Resize(1280, 1400)
	tt.Frame()
	sw, ok := tt.AccessByRole(ui.RoleSwitch, locales.SettingsHomeLogoTitle())
	if !ok {
		t.Fatalf("missing Settings switch %q", locales.SettingsHomeLogoTitle())
	}
	if sw.Checked {
		t.Fatal("Settings switch should be OFF after dismissing on Home")
	}
	tt.ClickAt(sw.Bounds.Center())
	tt.Frame()
	if a.Settings.HideHomeLogo || act.applied.HideHomeLogo {
		t.Fatalf("toggling Settings switch ON failed: HideHomeLogo=%v applied=%+v", a.Settings.HideHomeLogo, act.applied)
	}

	tt.Resize(1280, 800)
	a.Screen = ScreenHome
	a.Sync()
	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, locales.HomeLogoSwitch()); !ok {
		t.Fatal("wordmark did not reappear on Home after enabling in Settings")
	}

	// Docking Home search hides the wordmark cleanly; clearing restores it.
	a.Store.SetOmniText("mygo")
	a.Sync()
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, locales.HomeLogoSwitch()); ok {
		t.Fatal("wordmark should unmount while Home search is docked")
	}

	a.Store.SetOmniText("")
	a.Sync()
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, locales.HomeLogoSwitch()); !ok {
		t.Fatal("wordmark did not return after clearing Home search")
	}
}
