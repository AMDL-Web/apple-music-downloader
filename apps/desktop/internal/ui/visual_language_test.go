package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

// Check the face, not a focus ring or the radius requested before painting.
// Accessible frames can have fractional edges even at integer device scales.
func checkActionCapsule(t *testing.T, tt *ui.Tester, role ui.AccessRole, label string) ui.Rect {
	t.Helper()
	r := visibleTarget(t, tt, role, label)
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Color.A == 0 || op.Radii[0] == 0 {
			continue
		}
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		if abs32(b.X-r.X*scene.Scale) <= .5 && abs32(b.Y-r.Y*scene.Scale) <= .5 &&
			abs32(b.X+b.W-(r.X+r.W)*scene.Scale) <= .5 && abs32(b.Y+b.H-(r.Y+r.H)*scene.Scale) <= .5 {
			assertCapsuleCorners(t, label, b, op.Radii)
			return r
		}
	}
	t.Errorf("%q: no painted face matching %v DIP", label, r)
	return r
}

func TestDesktopNavigationContours(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	home := checkActionCapsule(t, tt, ui.RoleButton, locales.NavHome())
	settings := visibleTarget(t, tt, ui.RoleButton, locales.NavSettings())
	tt.ClickAt(settings.Center())
	tt.Advance(time.Second)
	if a.Screen != ScreenSettings {
		t.Fatal("open settings from the sidebar")
	}
	if selected := checkActionCapsule(t, tt, ui.RoleButton, locales.NavSettings()); selected != settings {
		t.Errorf("selecting Settings moved it from %v to %v", settings, selected)
	}
	if idle := visibleTarget(t, tt, ui.RoleButton, locales.NavHome()); home != idle {
		t.Errorf("Home moved on deselection from %v to %v", home, idle)
	}
	checkActionCapsule(t, tt, ui.RoleButton, locales.SettingsNavStatus())
}

func TestDesktopQueueActionContours(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded && a.Store.QueueCount(store.TabDone) > 0 })
	a.Go(ScreenQueue)
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	clear := checkActionCapsule(t, tt, ui.RoleMenuButton, locales.ActionClear())
	done := a.Store.QueueCount(store.TabDone)
	tt.ClickAt(clear.Center())
	tt.Frame()
	if err := tt.Click(locales.QueueClearCompletedItem(done)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	cancel := checkActionCapsule(t, tt, ui.RoleButton, locales.ActionCancel())
	confirm := checkActionCapsule(t, tt, ui.RoleButton, locales.QueueClearConfirmCount(done))
	assertCenterY(t, "cancel and clear", cancel, confirm.Center().Y)
	tt.ClickAt(cancel.Center())
	tt.Frame()
	if a.clearOpen || a.Store.QueueCount(store.TabDone) != done {
		t.Fatal("cancelling the dialog should preserve the queue")
	}
}

func TestRecognitionHistoryOpaqueOverWallpaper(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenRecognize
	a.Store.Conn.Phase = client.Live
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	const title = "Previous song"
	a.Store.Recognize.History = []store.RecognizeHistoryEntry{{Source: "mic", Result: client.RecognizeResult{
		Matched: true, Match: client.RecognizeMatch{Matched: true, Title: title},
	}}}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	if err := tt.Click(locales.RecognizeHistory()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	// The surface spans both the heading action and the history row. A
	// transparent card here allows sharp text from the page to show through.
	header := visibleTarget(t, tt, ui.RoleButton, locales.RecognizeClearHistory())
	row := visibleTarget(t, tt, ui.RoleButton, title)
	scene := tt.Scene()
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Radii[0] > 0 && op.Color.A > 0 && b.W < float32(scene.Width)/2 &&
			b.Contains(header.Center().X*scene.Scale, header.Center().Y*scene.Scale) &&
			b.Contains(row.Center().X*scene.Scale, row.Center().Y*scene.Scale) {
			if op.Color.A != 255 {
				t.Errorf("history panel alpha %d, want fully opaque", op.Color.A)
			}
			return
		}
	}
	t.Fatal("missing panel around the history row and its header")
}

// The trailing button must follow the same arc and inset as the field, even
// with a count between the input and the button.
func TestLibraryFilterClearInsets(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := bulkApp(t, 12, 1280)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	input := visibleTarget(t, tt, ui.RoleTextField, locales.LibraryFilterAlbums())
	tt.ClickAt(input.Center())
	tt.Type("0003")
	tt.Frame()
	if a.lib.filter != "0003" || tt.HasText("Album 0000") || !tt.HasText("Album 0003") {
		t.Fatalf("library filter did not narrow the albums: %q", tt.Texts())
	}
	clear := visibleTarget(t, tt, ui.RoleButton, locales.LibraryClearFilter())
	scene := tt.Scene()
	var field ui.Rect
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Radii[0] == 0 || op.Color.A == 0 || !b.Contains(clear.Center().X*scene.Scale, clear.Center().Y*scene.Scale) ||
			!b.Contains(input.Center().X*scene.Scale, input.Center().Y*scene.Scale) || b.W > float32(scene.Width)/2 {
			continue
		}
		assertCapsuleCorners(t, "library filter", ui.Rect(b), op.Radii)
		field = ui.Rect{X: b.X / scene.Scale, Y: b.Y / scene.Scale, W: b.W / scene.Scale, H: b.H / scene.Scale}
	}
	assertConcentricTrailingInset(t, "library filter", field, clear)
	tt.ClickAt(clear.Center())
	tt.Frame()
	if a.lib.filter != "" || !tt.HasText("Album 0000") {
		t.Fatal("clearing the filter should restore the first album")
	}
}
