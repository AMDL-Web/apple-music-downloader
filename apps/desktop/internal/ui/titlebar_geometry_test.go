//go:build !js

package ui

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// Feed the same mounted view changing reservations, including a return from
// a tall bar to no decorations. These are geometry inputs. SetTitleBar
// neither switches GOOS nor intercepts clicks where native controls would.
func exerciseTitleBars(t *testing.T, tt *ui.Tester, width, restY float32, check func(*testing.T, ui.TitleBar, float32)) {
	t.Helper()
	for _, tc := range []struct {
		name string
		bar  ui.TitleBar
	}{
		{"trailing-138", ui.TitleBar{Right: 138, Height: 32, Bottom: 32}},
		{"traffic-lights", ui.TitleBar{Left: 78, ControlsLeft: 14, Height: 52, Bottom: 33}},
		{"gtk-right", ui.TitleBar{Right: 112, ControlsRight: 8, Height: 46, Bottom: 46}},
		{"gtk-left", ui.TitleBar{Left: 112, ControlsLeft: 8, Height: 46, Bottom: 46}},
		{"split", ui.TitleBar{Left: 48, Right: 96, Height: 52, Bottom: 52}},
		{"tall", ui.TitleBar{Right: 112, Height: 68, Bottom: 68}},
		{"undecorated", ui.TitleBar{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tt.SetTitleBar(tc.bar)
			axis := max(restY, tc.bar.Height/2)
			defer titleBarFailureStrip(t, tt, width, tc.bar, axis)
			check(t, tc.bar, axis)
		})
	}
}

// Use only for controls that must stay between the window buttons.
// Check the minimum independently of uikit.TitleBarInset and CaptionGap.
// SetTitleBar changes occupied space, but the host still owns hover policy.
func assertCaptionClearance(t *testing.T, name string, r ui.Rect, width float32, bar ui.TitleBar) {
	t.Helper()
	if r.Empty() {
		t.Fatalf("%s: cannot measure caption clearance of empty bounds %v", name, r)
	}
	minGap := float32(8)
	if runtime.GOOS == "windows" {
		minGap = 16 // The entire native caption button is a hover target.
	}
	if bar.Left > 0 {
		assertMinGap(t, name+" left", r.X-bar.Left, minGap)
	}
	if bar.Right > 0 {
		assertMinGap(t, name+" right", width-bar.Right-r.X-r.W, minGap)
	}
}

func assertToolbarDrag(t *testing.T, tt *ui.Tester, blank ui.Point, controls map[string]ui.Rect) {
	t.Helper()
	if !tt.DragRegionAt(blank) {
		t.Errorf("empty toolbar at %v should drag the window", blank)
	}
	for name, r := range controls {
		if tt.DragRegionAt(r.Center()) {
			t.Errorf("%s at %v unexpectedly drags the window", name, r.Center())
		}
	}
}

func TestAlbumTitleBarClearance(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const width = 1280
	a, albums := searchApp(t)
	a.Settings.HideSidebar = true
	tt := stillTester(a.View, width, 800)
	defer tt.Close()
	tt.SetScale(1)
	a.OpenAlbum(albums[0])
	tt.Frame()
	clipboard := a.Act.(*fakeActions)
	button := func(t *testing.T, label string) ui.Rect {
		t.Helper()
		return visibleTarget(t, tt, ui.RoleButton, label)
	}
	again := locales.AlbumDownloadAgainLabel(albums[0].Name)
	start := button(t, again)
	exerciseTitleBars(t, tt, width, start.Center().Y, func(t *testing.T, bar ui.TitleBar, axis float32) {
		toggle := button(t, locales.SidebarShow())
		back := button(t, locales.NavResults())
		copyLink := button(t, locales.ActionCopyLink())
		download := button(t, again)
		// The sidebar toggle has its own smaller inset beside traffic lights.
		assertMinGap(t, "sidebar left", toggle.X-bar.Left, 0)
		assertCaptionClearance(t, "Download", download, width, bar)
		assertNoHorizontalOverlap(t, toggle, back, "sidebar", "Back")
		assertNoHorizontalOverlap(t, back, copyLink, "Back", "Copy")
		assertNoHorizontalOverlap(t, copyLink, download, "Copy", "Download")
		assertCenterY(t, "Back", back, axis)
		assertCenterY(t, "Copy", copyLink, axis)
		assertCenterY(t, "Download", download, axis)
		assertToolbarDrag(t, tt, ui.Point{X: width / 2, Y: axis}, map[string]ui.Rect{
			"sidebar": toggle, "Back": back, "Copy": copyLink, "Download": download,
		})
		// The sidebar toggle follows the native band even when the
		// app's toolbar is taller.
		if bar.Height > 0 {
			assertCenterY(t, "sidebar", toggle, bar.Height/2)
		} else {
			assertCenterY(t, "sidebar", toggle, axis)
			assertStableBounds(t, "Download after removing decorations", start, download)
		}
		if t.Failed() {
			return
		}
		clipboard.copied = ""
		tt.ClickAt(copyLink.Center())
		// Leave the shared view ready for the next reservation even on failure.
		t.Cleanup(func() {
			if t.Failed() {
				tt.Advance(2 * time.Second)
			}
		})
		if clipboard.copied != albums[0].URL {
			t.Fatalf("click at %v copied %q, want %q", copyLink.Center(), clipboard.copied, albums[0].URL)
		}
		assertStableBounds(t, "Copy on confirmation", copyLink, button(t, locales.ActionCopied()))
		assertStableBounds(t, "Download beside Copied", download, button(t, again))
		if t.Failed() {
			return
		}
		tt.Advance(2 * time.Second)
		assertStableBounds(t, "Copy after expiry", copyLink, button(t, locales.ActionCopyLink()))
	})
}

// The glass extends past the hit target. Measure the enclosing painted border
// in window DIPs so padding changes cannot hide a collision with native buttons.
func playerToolbarCapsule(t *testing.T, tt *ui.Tester, width float32, name string, target ui.Rect) ui.Rect {
	t.Helper()
	scene := tt.Scene()
	scale := float32(scene.Width) / width
	var capsule ui.Rect
	for _, op := range scene.Ops {
		if op.Border[0] == 0 {
			continue
		}
		r := op.Transform.Bounds(op.Rect)
		box := ui.Rect{X: r.X / scale, Y: r.Y / scale, W: r.W / scale, H: r.H / scale}
		if !box.Contains(target.Center()) || box.H <= target.H {
			continue
		}
		if !capsule.Empty() {
			t.Fatalf("%s: ambiguous borders %v and %v around %v DIP", name, capsule, box, target)
		}
		capsule = box
	}
	if capsule.Empty() {
		t.Fatalf("%s: missing glass border around %v DIP", name, target)
	}
	return capsule
}

func TestPlayerTitleBarClearance(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const width = 820
	a, tt := expandedPlayerTester(t, width, 560)
	tt.SetScale(2)
	a.Player.TogglePortraitPane(closedPane)
	tt.Frame()
	start := visibleTarget(t, tt, ui.RoleButton, locales.PlayerCollapse())
	// The player's resting header is 60 DIP tall. An axis sampled from its own
	// buttons would follow a displaced row and miss a broken height response.
	exerciseTitleBars(t, tt, width, 30, func(t *testing.T, bar ui.TitleBar, axis float32) {
		collapse := visibleTarget(t, tt, ui.RoleButton, locales.PlayerCollapse())
		mute := visibleTarget(t, tt, ui.RoleButton, locales.PlayerUnmute())
		volume := visibleTarget(t, tt, ui.RoleSlider, locales.PlayerVolume())
		left := playerToolbarCapsule(t, tt, width, "Collapse", collapse)
		right := playerToolbarCapsule(t, tt, width, "Volume", volume)
		assertCaptionClearance(t, "Collapse capsule", left, width, bar)
		assertCaptionClearance(t, "Volume capsule", right, width, bar)
		assertCaptionClearance(t, "Collapse target", collapse, width, bar)
		assertCaptionClearance(t, "Volume target", volume, width, bar)
		assertNoHorizontalOverlap(t, left, right, "Collapse capsule", "Volume capsule")
		assertNoHorizontalOverlap(t, collapse, mute, "Collapse", "Mute")
		assertNoHorizontalOverlap(t, mute, volume, "Mute", "Volume")
		assertCenterY(t, "Collapse capsule", left, axis)
		assertCenterY(t, "Volume capsule", right, axis)
		assertCenterY(t, "Collapse", collapse, axis)
		assertCenterY(t, "Mute", mute, axis)
		assertCenterY(t, "Volume", volume, axis)
		if bar.Height == 0 {
			assertStableBounds(t, "Collapse after removing decorations", start, collapse)
		}
		assertToolbarDrag(t, tt, ui.Point{X: width / 2, Y: axis}, map[string]ui.Rect{
			"Collapse": collapse, "Mute": mute, "Volume": volume,
		})
		if t.Failed() {
			return
		}
		// A slider emits a change only when its value changes. Start in
		// the middle, then check a hit near the reserved edge.
		var command string
		var level float64
		a.Player.Send = func(cmd string, v float64) { command, level = cmd, v }
		tt.ClickAt(volume.Center())
		command, level = "", 0
		at := ui.Point{X: volume.X + volume.W - 8, Y: volume.Center().Y}
		tt.ClickAt(at)
		if command != "volume" || level < .9 || level > 1 {
			t.Errorf("click at %v sent %q %.2f, want volume near maximum", at, command, level)
		}
	})
}

// Opt in to a local hardware-rendered strip only on a failed case. The
// tester doesn't paint the system buttons, so mark their inner edges in
// red and the expected application row center in cyan.
func titleBarFailureStrip(t *testing.T, tt *ui.Tester, width float32, bar ui.TitleBar, axis float32) {
	t.Helper()
	dir := os.Getenv("AMDL_VISUAL_PROOF_DIR")
	if !t.Failed() || dir == "" {
		return
	}
	scene := tt.Scene()
	px := func(dip float32) int { return int(dip*float32(scene.Width)/width + .5) }
	img := captureForPixelCheck(t, tt, image.Rect(0, 0, scene.Width, min(scene.Height, px(2*axis+8))))
	if img == nil {
		return
	}
	for x := 0; x < scene.Width; x += 4 {
		img.SetRGBA(x, px(axis), color.RGBA{G: 230, B: 255, A: 255})
	}
	bottom := bar.Bottom
	if bottom == 0 {
		bottom = bar.Height
	}
	for y := 0; y < px(bottom); y++ {
		if bar.Left > 0 {
			img.SetRGBA(px(bar.Left)-1, y, color.RGBA{R: 255, A: 255})
		}
		if bar.Right > 0 {
			img.SetRGBA(px(width-bar.Right), y, color.RGBA{R: 255, A: 255})
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "-")+".png")
	writeGPUDiffPNG(t, path, img)
	t.Logf("title bar strip: %s", path)
}
