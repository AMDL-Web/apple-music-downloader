package ui

import (
	"net/http"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func findPaintedRectOp(tt *ui.Tester, target ui.Rect) (ui.Rect, [4]float32, [4]float32, bool) {
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Color.A == 0 || op.Radii[0] == 0 {
			continue
		}
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		if abs32(b.X-target.X*scene.Scale) <= .5 && abs32(b.Y-target.Y*scene.Scale) <= .5 &&
			abs32(b.X+b.W-(target.X+target.W)*scene.Scale) <= .5 && abs32(b.Y+b.H-(target.Y+target.H)*scene.Scale) <= .5 {
			return b, op.Radii, op.Border, true
		}
	}
	return ui.Rect{}, [4]float32{}, [4]float32{}, false
}

func TestLibraryFilterCapsuleFocusRingAndZeroJitter(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _ := bulkApp(t, 12, 1280)
	defer tt.Close()
	tt.SetScale(2)

	for _, tc := range []struct {
		name string
		dark bool
	}{
		{name: "dark", dark: true},
		{name: "light", dark: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt.SetDark(tc.dark)
			a.Store.SetActiveTheme(themes.Selection{})
			a.SyncStore()
			tt.Frame()

			input := visibleTarget(t, tt, ui.RoleTextField, locales.LibraryFilterAlbums())
			findField := func() ui.Rect {
				t.Helper()
				scene := tt.Scene()
				var field ui.Rect
				for _, op := range scene.Ops {
					b := op.Transform.Bounds(op.Rect)
					if op.Radii[0] == 0 || op.Color.A == 0 || b.W > float32(scene.Width)/2 {
						continue
					}
					if !b.Contains(input.Center().X*scene.Scale, input.Center().Y*scene.Scale) {
						continue
					}
					assertCapsuleCorners(t, tc.name+" filter face", ui.Rect(b), op.Radii)
					field = ui.Rect{X: b.X / scene.Scale, Y: b.Y / scene.Scale, W: b.W / scene.Scale, H: b.H / scene.Scale}
				}
				if field.Empty() {
					t.Fatalf("%s: missing painted filter capsule around %v", tc.name, input)
				}
				return field
			}

			idleField := findField()
			if abs32(idleField.H-30) > .5 {
				t.Fatalf("%s: idle filter height = %.2f, want 30", tc.name, idleField.H)
			}
			if !tt.HasText("12") {
				t.Fatalf("%s: missing idle count badge in %q", tc.name, tt.Texts())
			}

			// Click leading search icon zone to focus input and type a narrowing query.
			tt.ClickAt(ui.Point{X: idleField.X + 10, Y: idleField.Center().Y})
			tt.Type("0003")
			tt.Frame()
			if a.lib.filter != "0003" || !tt.HasText("1/12") {
				t.Fatalf("%s: filter=%q texts=%q", tc.name, a.lib.filter, tt.Texts())
			}

			activeField := findField()
			assertStableBounds(t, tc.name+" filter idle vs active", idleField, activeField)

			// Focus ring around the focused filter box must also follow the capsule contour.
			scene := tt.Scene()
			foundRing := false
			for _, op := range scene.Ops {
				if op.Color.A != 0 || op.Border[0] <= 0 || op.Radii[0] == 0 {
					continue
				}
				b := ui.Rect(op.Transform.Bounds(op.Rect))
				if b.W <= activeField.W*scene.Scale || b.H <= activeField.H*scene.Scale || b.W > float32(scene.Width)/2 {
					continue
				}
				if b.Contains(ui.Point{X: activeField.X * scene.Scale, Y: activeField.Y * scene.Scale}) &&
					b.Contains(ui.Point{X: (activeField.X+activeField.W)*scene.Scale - 1, Y: (activeField.Y+activeField.H)*scene.Scale - 1}) {
					assertCapsuleCorners(t, tc.name+" filter focus ring", b, op.Radii)
					foundRing = true
				}
			}
			if !foundRing {
				t.Errorf("%s: missing capsule focus ring around %v", tc.name, activeField)
			}

			clear := visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
			if abs32(clear.W-clear.H) > .5 {
				t.Errorf("%s: clear button not circular: %v", tc.name, clear)
			}
			if b, radii, _, ok := findPaintedRectOp(tt, clear); !ok {
				t.Errorf("%s: missing painted circular face for clear button %v", tc.name, clear)
			} else {
				assertCapsuleCorners(t, tc.name+" clear button", b, radii)
			}
			assertConcentricTrailingInset(t, tc.name+" clear inset", activeField, clear)

			tt.ClickAt(clear.Center())
			tt.Frame()
			if a.lib.filter != "" || !tt.HasText("12") {
				t.Fatalf("%s: clearing filter failed: filter=%q", tc.name, a.lib.filter)
			}
			clearedField := findField()
			assertStableBounds(t, tc.name+" filter active vs cleared", activeField, clearedField)
		})
	}

	// Wallpaper glass theme keeps the capsule focus ring, filter narrowing, and circular clear button working.
	t.Run("wallpaper-glass", func(t *testing.T) {
		tt.SetDark(true)
		a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
		a.SyncStore()
		tt.Frame()
		input := visibleTarget(t, tt, ui.RoleTextField, locales.LibraryFilterAlbums())
		tt.ClickAt(input.Center())
		tt.Type("0003")
		tt.Frame()
		if a.lib.filter != "0003" || !tt.HasText("1/12") {
			t.Fatalf("wallpaper-glass filter=%q texts=%q", a.lib.filter, tt.Texts())
		}
		clear := visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
		if abs32(clear.W-clear.H) > .5 {
			t.Errorf("wallpaper-glass clear button not circular: %v", clear)
		}
		scene := tt.Scene()
		foundRing := false
		for _, op := range scene.Ops {
			if op.Color.A != 0 || op.Border[0] <= 0 || op.Radii[0] == 0 {
				continue
			}
			b := ui.Rect(op.Transform.Bounds(op.Rect))
			if b.W <= float32(scene.Width)/2 &&
				b.Contains(ui.Point{X: input.Center().X * scene.Scale, Y: input.Center().Y * scene.Scale}) &&
				b.Contains(ui.Point{X: clear.Center().X * scene.Scale, Y: clear.Center().Y * scene.Scale}) {
				assertCapsuleCorners(t, "wallpaper-glass filter focus ring", b, op.Radii)
				foundRing = true
			}
		}
		if !foundRing {
			t.Error("wallpaper-glass: missing capsule focus ring around filter")
		}
		tt.ClickAt(clear.Center())
		tt.Frame()
		if a.lib.filter != "" || !tt.HasText("12") {
			t.Fatalf("wallpaper-glass clear failed: filter=%q", a.lib.filter)
		}
	})

	// Narrow phone layout preserves 30 DIP capsule height and concentric clear insets.
	a.Store.SetActiveTheme(themes.Selection{})
	a.SyncStore()
	tt.Resize(390, 844)
	tt.Frame()
	input := visibleTarget(t, tt, ui.RoleTextField, locales.LibraryFilterAlbums())
	tt.ClickAt(input.Center())
	tt.Type("0003")
	tt.Frame()
	clear := visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
	scene := tt.Scene()
	var phoneField ui.Rect
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Radii[0] == 0 || op.Color.A == 0 || !b.Contains(clear.Center().X*scene.Scale, clear.Center().Y*scene.Scale) ||
			!b.Contains(input.Center().X*scene.Scale, input.Center().Y*scene.Scale) {
			continue
		}
		assertCapsuleCorners(t, "phone library filter", ui.Rect(b), op.Radii)
		phoneField = ui.Rect{X: b.X / scene.Scale, Y: b.Y / scene.Scale, W: b.W / scene.Scale, H: b.H / scene.Scale}
	}
	if abs32(phoneField.H-30) > .5 {
		t.Fatalf("phone filter height = %.2f, want 30", phoneField.H)
	}
	assertConcentricTrailingInset(t, "phone library filter clear", phoneField, clear)
}

func TestReplayPeriodSelectCapsuleAndSkeletonContinuity(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	indexGate := make(chan struct{})
	var closeIndex sync.Once
	releaseIndex := func() { closeIndex.Do(func() { close(indexGate) }) }
	t.Cleanup(releaseIndex)

	index := client.ReplayIndex{
		AccountID: "a", DefaultPeriodID: "year-2026", HasAllTime: true,
		FirstYear: 2025, LatestYear: 2026, Years: []int{2026, 2025},
	}
	period2026 := client.ReplayPeriod{
		AccountID: "a", ID: "year-2026", Period: "year", Year: 2026,
		ListenTimeInMinutes: 10093, UniqueSongCount: 120,
	}
	period2025 := client.ReplayPeriod{
		AccountID: "a", ID: "year-2025", Period: "year", Year: 2025,
		ListenTimeInMinutes: 12345, UniqueSongCount: 80,
	}
	allTime := client.ReplayPeriod{
		AccountID: "a", ID: "all-time", Period: "all-time",
		ListenTimeInMinutes: 98765, UniqueSongCount: 500,
	}

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/replay/index": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-indexGate:
			case <-r.Context().Done():
				return
			}
			testkit.Reply(w, http.StatusOK, index)
		},
		"GET /api/v1/replay/periods/year-2026": func(w http.ResponseWriter, _ *http.Request) { testkit.Reply(w, http.StatusOK, period2026) },
		"GET /api/v1/replay/periods/year-2025": func(w http.ResponseWriter, _ *http.Request) { testkit.Reply(w, http.StatusOK, period2025) },
		"GET /api/v1/replay/periods/all-time":  func(w http.ResponseWriter, _ *http.Request) { testkit.Reply(w, http.StatusOK, allTime) },
		"GET /api/v1/replay/years/2026/months": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ReplayMonthIndex{AccountID: "a", Year: 2026})
		},
		"GET /api/v1/replay/years/2025/months": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ReplayMonthIndex{AccountID: "a", Year: 2025})
		},
	})

	var mu sync.Mutex
	els := map[string]ui.Element{}
	replayLayoutProbes.Store(a, func(key string, el ui.Element) {
		mu.Lock()
		els[key] = el
		mu.Unlock()
	})
	t.Cleanup(func() { replayLayoutProbes.Delete(a) })
	elBounds := func(key string) (ui.Rect, bool) {
		mu.Lock()
		el, ok := els[key]
		mu.Unlock()
		if !ok || !el.Valid() {
			return ui.Rect{}, false
		}
		return el.LayoutBounds(), true
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	until := func(cond func() bool) {
		t.Helper()
		run(func() bool { tt.Frame(); return cond() })
	}

	until(func() bool { return a.Store.ReplayAvailable() })
	a.openReplayScreen()
	until(func() bool {
		_, ok := elBounds("replay-period-seg-skeleton")
		return ok
	})
	tt.Frame()

	skelRect, ok := elBounds("replay-period-seg-skeleton")
	if !ok || abs32(skelRect.H-30) > .5 {
		t.Fatalf("replay-period-seg-skeleton bounds = %+v ok=%v, want H=30", skelRect, ok)
	}
	if b, radii, _, ok := findPaintedRectOp(tt, skelRect); !ok {
		t.Fatalf("missing painted face for replay-period-seg-skeleton %v", skelRect)
	} else {
		assertCapsuleCorners(t, "replay period skeleton", b, radii)
	}

	releaseIndex()
	until(func() bool {
		_, ok := elBounds("replay-period-select")
		return ok && tt.HasText("10,093")
	})
	tt.Frame()

	for _, dark := range []bool{true, false} {
		tt.SetDark(dark)
		tt.Frame()
		trigger := visibleTarget(t, tt, ui.RolePopUpButton, locales.ReplaySectionYearInReview())
		if abs32(trigger.H-30) > .5 || abs32(trigger.Y-skelRect.Y) > 1 {
			t.Fatalf("dark=%v replay-period-select rect=%v, want H=30 Y=%.2f", dark, trigger, skelRect.Y)
		}
		b, radii, border, ok := findPaintedRectOp(tt, trigger)
		if !ok {
			t.Fatalf("dark=%v missing painted face for replay-period-select %v", dark, trigger)
		}
		assertCapsuleCorners(t, "replay-period-select", b, radii)
		if border[0] != 0 || border[1] != 0 || border[2] != 0 || border[3] != 0 {
			t.Errorf("dark=%v replay-period-select border=%v, want borderless neutral capsule", dark, border)
		}
	}

	// Selecting All Time works through the opaque popover with stable height/Y.
	triggerBefore := visibleTarget(t, tt, ui.RolePopUpButton, locales.ReplaySectionYearInReview())
	tt.ClickAt(triggerBefore.Center())
	tt.Frame()
	optAllTime, ok := tt.Find(locales.ReplayAllTime())
	if !ok {
		t.Fatalf("missing %q option in open replay period popup: %q", locales.ReplayAllTime(), tt.Texts())
	}
	scene := tt.Scene()
	foundOpaquePopup := false
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Radii[0] > 0 && op.Color.A == 255 && b.W < float32(scene.Width)/2 &&
			b.Contains(optAllTime.Center().X*scene.Scale, optAllTime.Center().Y*scene.Scale) {
			foundOpaquePopup = true
			break
		}
	}
	if !foundOpaquePopup {
		t.Error("replay-period-select popup missing opaque PopoverPanelFrame surface")
	}
	tt.ClickAt(optAllTime.Center())
	until(func() bool { return a.activeReplayPeriodID() == "all-time" && tt.HasText("98,765") })
	tt.Frame()
	triggerAfter := visibleTarget(t, tt, ui.RolePopUpButton, locales.ReplaySectionYearInReview())
	if abs32(triggerAfter.H-30) > .5 || abs32(triggerAfter.Y-triggerBefore.Y) > .5 {
		t.Errorf("replay-period-select shifted vertically after selection: %v -> %v", triggerBefore, triggerAfter)
	}

	// Phone layout keeps 40 DIP capsule height.
	tt.Resize(390, 844)
	tt.Frame()
	phoneTrigger := visibleTarget(t, tt, ui.RolePopUpButton, locales.ReplaySectionYearInReview())
	if abs32(phoneTrigger.H-40) > .5 {
		t.Fatalf("phone replay-period-select height = %.2f, want 40", phoneTrigger.H)
	}
	if b, radii, border, ok := findPaintedRectOp(tt, phoneTrigger); !ok {
		t.Fatalf("phone missing painted face for replay-period-select %v", phoneTrigger)
	} else {
		assertCapsuleCorners(t, "phone replay-period-select", b, radii)
		if border[0] != 0 {
			t.Errorf("phone replay-period-select border=%v, want borderless neutral capsule", border)
		}
	}
}
