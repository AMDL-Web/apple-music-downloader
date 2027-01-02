package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/themes"
)

func TestLibraryFilterCapsuleFocusRingAndZeroJitter(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _ := bulkApp(t, 12, 1280)
	defer tt.Close()
	tt.SetScale(2)

	for _, tc := range []struct {
		name  string
		dark  bool
		theme string
		width float32
	}{
		{"dark", true, "", 1280},
		{"light", false, "", 1280},
		{"wallpaper", true, "album-glass", 1280},
		{"narrow", true, "", 390},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt.Resize(tc.width, 800)
			tt.SetDark(tc.dark)
			a.Store.SetActiveTheme(themes.Selection{ThemeID: tc.theme})
			a.SyncStore()
			tt.Frame()

			input := visibleTarget(t, tt, ui.RoleTextField, locales.LibraryFilterAlbums())
			findField := func() ui.Rect {
				t.Helper()
				scene := tt.Scene()
				ops := scene.Ops
				origin := ui.Point{}
				// WallpaperGlass composites the whole field. Both its fill and
				// its trailing action are in the effect's source scene.
				if tc.theme != "" {
					for _, op := range scene.Ops {
						b := op.Transform.Bounds(op.Rect)
						if !b.Contains(input.Center().X*scene.Scale, input.Center().Y*scene.Scale) ||
							b.H > input.H*scene.Scale*2 || op.Start < 0 || int(op.Start) >= len(scene.Effects) {
							continue
						}
						for _, img := range scene.Effects[op.Start].Images {
							if img != nil && img.Scene != nil {
								ops = img.Scene.Ops
								origin = ui.Point{X: b.X, Y: b.Y}
							}
						}
					}
				}
				var field ui.Rect
				clearPainted := false
				var action ui.Rect
				if a.lib.filter != "" {
					action = visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
				}
				for _, op := range ops {
					if op.Blur > 0 || op.Radii[0] == 0 || op.Color.A == 0 {
						continue
					}
					b := ui.Rect(op.Transform.Bounds(op.Rect))
					b.X += origin.X
					b.Y += origin.Y
					r := ui.Rect{X: b.X / scene.Scale, Y: b.Y / scene.Scale, W: b.W / scene.Scale, H: b.H / scene.Scale}
					if r.Contains(input.Center()) && r.H < input.H*2 {
						assertCapsuleCorners(t, "filter", b, op.Radii)
						field = r
					} else if !action.Empty() && r.Contains(action.Center()) && abs32(r.W-action.W) < 0.5 && abs32(r.H-action.H) < 0.5 {
						assertCapsuleCorners(t, "filter clear", b, op.Radii)
						clearPainted = true
					}
				}
				if field.Empty() || a.lib.filter != "" && !clearPainted {
					t.Fatalf("filter field=%v, clear action painted=%v, query=%q", field, clearPainted, a.lib.filter)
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
				if b.W <= activeField.W*scene.Scale || b.H <= activeField.H*scene.Scale || b.W >= float32(scene.Width) {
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
}

func TestLibraryFilterReservesCountWidth(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 12, 1280)
	defer tt.Close()
	defer tt.SetLocale("")
	tt.SetLocale("ja")
	a.Store.Library.Apple.Total = 12345
	bumpSignal(a.sig.revLibrary)
	tt.Frame()
	field := locales.LibraryFilterAlbums()
	idle := visibleTarget(t, tt, ui.RoleTextField, field)
	tt.ClickAt(idle.Center())
	tt.Type("Album")
	tt.Frame()
	active := visibleTarget(t, tt, ui.RoleTextField, field)
	if !tt.HasText("12/12345") {
		t.Fatal("missing filtered count")
	}
	if abs32(idle.X-active.X) > .5 {
		t.Fatalf("filter moved as its count changed: %v to %v", idle, active)
	}
	a.Store.Library.AppleLoadingMore = true
	bumpSignal(a.sig.revLibrary)
	tt.Frame()
	loading := visibleTarget(t, tt, ui.RoleTextField, field)
	if !tt.HasText("12/12345…") || abs32(idle.X-loading.X) > .5 {
		t.Fatalf("filter with loading count: %v to %v", idle, loading)
	}
}

func TestLibraryFilterFollowsCollectionNotMatchingCount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 2, 1280)
	defer tt.Close()
	field := locales.LibraryFilterAlbums()
	tt.ClickAt(visibleTarget(t, tt, ui.RoleTextField, field).Center())
	tt.Type("unmatched")
	tt.Frame()
	visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
	// Keep the escape route even if the library empties during filtering.
	list := &a.Store.Library.Apple
	saved := *list
	list.Items, list.Total = nil, 0
	bumpSignal(a.sig.revLibrary)
	tt.Frame()
	clear := visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
	tt.ClickAt(clear.Center())
	tt.Frame()
	if n, ok := tt.AccessByRole(ui.RoleTextField, field); ok && !n.Offscreen {
		t.Error("empty library with no query should not offer filtering")
	}
	*list = saved
	bumpSignal(a.sig.revLibrary)
	tt.Frame()
	visibleTarget(t, tt, ui.RoleTextField, field)
}

func TestReplayPeriodSelectCapsule(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavigationFixture(t)
	tt.SetScale(2)
	tt.Frame()
	period := func() ui.Rect {
		return checkActionCapsule(t, tt, ui.RolePopUpButton, locales.ReplaySectionYearInReview())
	}
	before := period()
	selectReplayPeriodDropdown(t, tt, "2025")
	until(func() bool { return a.activeReplayPeriodID() == "year-2025" && tt.HasText("12,345") })
	tt.Advance(time.Second)
	after := period()
	if before.Y != after.Y || before.H != after.H {
		t.Errorf("changing period moved the dropdown: %v -> %v", before, after)
	}
	tt.Resize(390, 844)
	tt.Advance(time.Second)
	if phone := period(); phone.H < 40 {
		t.Errorf("narrow Replay period target too short: %v", phone)
	}
}
