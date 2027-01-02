package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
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
	checkPaintedCapsule(t, tt, label, r)
	return r
}

type controlFace struct {
	rect          ui.Rect
	radii, border [4]float32
	color         style.Color
}

func findControlFace(tt *ui.Tester, r ui.Rect) (controlFace, bool) {
	// Translated scroll layers can snap their origin separately from
	// the child. Allow one physical pixel to identify the matching face.
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Blur > 0 || op.Color.A == 0 || op.Radii[0] == 0 {
			continue
		}
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		if abs32(b.X-r.X*scene.Scale) <= 1 && abs32(b.Y-r.Y*scene.Scale) <= 1 &&
			abs32(b.X+b.W-(r.X+r.W)*scene.Scale) <= 1 && abs32(b.Y+b.H-(r.Y+r.H)*scene.Scale) <= 1 {
			return controlFace{b, op.Radii, op.Border, style.Color{R: op.Color.R, G: op.Color.G, B: op.Color.B, A: op.Color.A}}, true
		}
	}
	return controlFace{}, false
}

func checkPaintedCapsule(t *testing.T, tt *ui.Tester, label string, r ui.Rect) controlFace {
	t.Helper()
	face, ok := findControlFace(tt, r)
	if !ok {
		t.Fatalf("%q: no painted face matching %v DIP", label, r)
	}
	assertCapsuleCorners(t, label, face.rect, face.radii)
	return face
}

// Both navigation levels use the same corner radius even though their rows
// have different heights. Check the painted edge at the current display scale.
func checkNavFace(t *testing.T, tt *ui.Tester, label string, r ui.Rect) controlFace {
	t.Helper()
	face, ok := findControlFace(tt, r)
	if !ok {
		t.Fatalf("%q: no painted navigation row matching %v DIP", label, r)
	}
	for _, radius := range face.radii {
		if abs32(radius-radiusControl*tt.Scene().Scale) > .5 || radius >= face.rect.H/2 {
			t.Errorf("%q: navigation corners %v on %v, want %d DIP rounded rectangle", label, face.radii, face.rect, radiusControl)
			break
		}
	}
	return face
}

func TestDesktopNavigationContours(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Store.Server.Read = time.Now()
	a.Store.Config.Values = map[string]any{}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	selectedRow := func(label string) ui.Rect {
		t.Helper()
		r := visibleTarget(t, tt, ui.RoleButton, label)
		checkNavFace(t, tt, label, r)
		return r
	}
	home := selectedRow(locales.NavHome())
	settings := visibleTarget(t, tt, ui.RoleButton, locales.NavSettings())
	tt.ClickAt(settings.Center())
	tt.Advance(time.Second)
	if a.Screen != ScreenSettings {
		t.Fatal("open settings from the sidebar")
	}
	if selected := selectedRow(locales.NavSettings()); selected != settings {
		t.Errorf("selecting Settings moved it from %v to %v", settings, selected)
	}
	if idle := visibleTarget(t, tt, ui.RoleButton, locales.NavHome()); home != idle {
		t.Errorf("Home moved on deselection from %v to %v", home, idle)
	}
	selectedRow(locales.SettingsNavStatus())
	quality := visibleTarget(t, tt, ui.RoleButton, locales.SettingsNavQuality())
	tt.MoveTo(quality.Center())
	tt.Advance(time.Second)
	checkNavFace(t, tt, "hovered Quality", quality)
	tt.ClickAt(quality.Center())
	tt.Advance(time.Second)
	selectedRow(locales.SettingsNavQuality())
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
	assertOpaquePopover(t, tt, "history", header, row)
	tt.ClickAt(row.Center())
	tt.Advance(time.Second)
	if a.Store.Recognize.Result == nil || a.Store.Recognize.Result.Match.Title != title {
		t.Fatal("selecting a history row did not restore the match")
	}
	assertNoTesterDiagnostics(t, tt)
}

// The shadow can cover both probes too. Inspect the opaque surface and
// the blurred layer separately, independent of their order in the scene.
func assertOpaquePopover(t *testing.T, tt *ui.Tester, name string, a, b ui.Rect) {
	t.Helper()
	scene := tt.Scene()
	var fill, shadow bool
	for _, op := range scene.Ops {
		r := op.Transform.Bounds(op.Rect)
		if op.Radii[0] == 0 || op.Color.A == 0 || r.W >= float32(scene.Width)/2 ||
			!r.Contains(a.Center().X*scene.Scale, a.Center().Y*scene.Scale) ||
			!r.Contains(b.Center().X*scene.Scale, b.Center().Y*scene.Scale) {
			continue
		}
		if op.Blur > 0 {
			shadow = true
			continue
		}
		if fill {
			continue
		}
		fill = true
		if op.Color.A != 255 {
			t.Errorf("%s panel alpha %d, want fully opaque", name, op.Color.A)
		}
		if op.Border[0] <= 0 || op.BorderColor.A == 0 {
			t.Errorf("%s is missing the popover outline", name)
		}
	}
	if !fill || !shadow {
		t.Errorf("%s popover: painted surface %v, shadow %v", name, fill, shadow)
	}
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

// Short numbers share a column whether or not the field has a localized
// suffix. The input's start is the inside edge of its frame.
func TestSettingsControlColumns(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Store.Server.Read = time.Now()
	a.Store.Config.Values = map[string]any{}
	a.GoSettings("jobs")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	defer tt.SetLocale("")
	tt.SetScale(2)
	for _, lang := range []string{"zh-Hans", "zh-Hant", "ja", "en"} {
		tt.SetLocale(lang)
		a.GoSettings("jobs")
		for range 6 {
			tt.Frame()
		}
		anchor := visibleTarget(t, tt, ui.RoleTextField, locales.FieldMaxJobsLabel())
		for _, label := range []string{locales.FieldRadioDuration(), locales.FieldMaxParallelDownloadsLabel(), locales.FieldGiveUpRunsLabel()} {
			r := visibleTarget(t, tt, ui.RoleTextField, label)
			if abs32(r.X-anchor.X) > .5 {
				t.Errorf("%s %s starts at %.1f, job column starts at %.1f", lang, label, r.X, anchor.X)
			}
		}
		a.GoSettings("quality")
		for range 6 {
			tt.Frame()
		}
		first, ok := tt.Find(locales.FieldQualityPriorityLabel())
		next, ok2 := tt.Find(locales.FieldGroupLossless())
		if !ok || !ok2 || abs32(first.X-next.X) > .5 {
			t.Errorf("%s: codec heading %v and lossless heading %v don't share a leading edge", lang, first, next)
		}
	}
}

func TestCodecGroupFrame(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt, _ := qualityApp(t)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	sw := visibleTarget(t, tt, ui.RoleSwitch, locales.FieldCodecAltLabel())
	label, ok := tt.Find(locales.FieldOptALAC())
	if !ok {
		t.Fatal("missing enabled codec")
	}
	scene := tt.Scene()
	// Inspect the two painted contours around the first enabled codec.
	var card, row ui.Rect
	var outer, inner float32
	for _, op := range scene.Ops {
		b := op.Transform.Bounds(op.Rect)
		if op.Blur != 0 || op.Color.A == 0 || op.Radii[0] == 0 ||
			!b.Contains(label.Center().X*scene.Scale, label.Center().Y*scene.Scale) {
			continue
		}
		if b.H > 3*label.H*scene.Scale {
			card, outer = ui.Rect(b), op.Radii[0]
		} else {
			row, inner = ui.Rect(b), op.Radii[0]
		}
	}
	if row.W == 0 || card.W <= row.W || outer <= inner {
		t.Fatalf("missing nested codec row: card=%v r=%v row=%v r=%v", card, outer, row, inner)
	}
	if abs32((sw.X+sw.W)*scene.Scale-card.X-card.W) > .5 {
		t.Errorf("fallback switch ends at %.1f, card at %.1f px", (sw.X+sw.W)*scene.Scale, card.X+card.W)
	}
	left, top, right := row.X-card.X, row.Y-card.Y, card.X+card.W-row.X-row.W
	if left != top || left != right || left != outer-inner {
		t.Errorf("first codec insets left/top/right %.1f/%.1f/%.1f px, want %.1f for concentric corners", left, top, right, outer-inner)
	}
}

func TestSettingsOffSwitchContrast(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	skipHeadlessPixelProbe(t)
	a, _ := newTestApp(remoteSettings())
	a.Store.Server.Read = time.Now()
	a.Store.Config.Values = map[string]any{"download": map[string]any{"overwrite_existing": false}}
	a.GoSettings("files")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	for _, theme := range []string{"light", "dark"} {
		a.Theme = theme
		a.Sync()
		tt.SetDark(theme == "dark")
		for range 5 {
			tt.Frame()
		}
		if a.uiCtx().Theme().Dark != (theme == "dark") {
			t.Fatalf("failed to apply %s theme", theme)
		}
		sw := visibleTarget(t, tt, ui.RoleSwitch, locales.FieldOverwriteLabel())
		img := testImage(t, tt)
		y := int(sw.Center().Y)
		thumb := colorAt(img, int(sw.X+10), y)
		rail := colorAt(img, int(sw.X+sw.W-9), y)
		surface := colorAt(img, int(sw.X+sw.W+6), y)
		if min(wcagContrast(rail, surface), wcagContrast(rail, thumb)) < 3 {
			t.Errorf("%s: off rail contrast against card %.2f, thumb %.2f", theme, wcagContrast(rail, surface), wcagContrast(rail, thumb))
		}
	}
}
