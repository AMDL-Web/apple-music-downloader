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
				var field ui.Rect
				for _, op := range scene.Ops {
					b := op.Transform.Bounds(op.Rect)
					if b.W >= float32(scene.Width) || b.H > 2*(input.H+2)*scene.Scale ||
						!b.Contains(input.Center().X*scene.Scale, input.Center().Y*scene.Scale) {
						continue
					}
					if tc.theme != "" {
						// The glass effect composites the entire field as one layer.
						// Its children carry the rounded shape, the layer only its bounds.
						if b.H != (input.H+2)*scene.Scale {
							continue
						}
					} else {
						if op.Radii[0] == 0 || op.Color.A == 0 {
							continue
						}
						assertCapsuleCorners(t, tc.name+" filter face", ui.Rect(b), op.Radii)
					}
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
			checkPaintedCapsule(t, tt, "filter clear", clear)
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
