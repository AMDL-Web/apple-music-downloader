package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/brand"
	"amdl/apps/desktop/locales"
)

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

	// Default style is 6 (Kinetic Pop) and rendered at Google equal-height
	// geometry directly above the search pill without overlapping it.
	if got := a.homeLogoStyle(); got != brand.DefaultWordmark {
		t.Fatalf("default homeLogoStyle = %d, want %d", got, brand.DefaultWordmark)
	}
	markRect := visibleTarget(t, tt, ui.RoleButton, locales.HomeLogoSwitch())
	fieldRect := visibleTarget(t, tt, ui.RoleTextField, locales.HomePlaceholder())
	if abs32(markRect.W-homeLogoBaseW) > 1 || abs32(markRect.H-homeLogoBaseH) > 1 {
		t.Fatalf("wordmark rect = %.1fx%.1f, want %.1fx%.1f", markRect.W, markRect.H, homeLogoBaseW, homeLogoBaseH)
	}
	pillRect := enclosingGlassBorder(t, tt, 1280, "search field", fieldRect)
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
