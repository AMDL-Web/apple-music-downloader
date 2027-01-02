package ui

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	wallpaperui "amdl/apps/desktop/internal/ui/wallpaper"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func paintedFaceFor(t *testing.T, tt *ui.Tester, r ui.Rect) (ui.Rect, [4]float32, style.Color, bool) {
	t.Helper()
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Color.A == 0 || op.Radii[0] == 0 {
			continue
		}
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		if abs32(b.X-r.X*scene.Scale) <= .5 && abs32(b.Y-r.Y*scene.Scale) <= .5 &&
			abs32(b.X+b.W-(r.X+r.W)*scene.Scale) <= .5 && abs32(b.Y+b.H-(r.Y+r.H)*scene.Scale) <= .5 {
			return b, op.Radii, style.Color{R: op.Color.R, G: op.Color.G, B: op.Color.B, A: op.Color.A}, true
		}
	}
	return ui.Rect{}, [4]float32{}, style.Color{}, false
}

func TestSidebarAndSettingsNavShareUnifiedCapsuleSemantics(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, tc := range []struct {
		name  string
		theme string
		dark  bool
	}{
		{name: "dark", theme: "dark", dark: true},
		{name: "light", theme: "light", dark: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Theme = tc.theme
			a.Store.Server.Read = time.Now()
			a.Store.Config.Values = map[string]any{}
			a.GoSettings("")

			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			tt.SetDark(tc.dark)
			tt.SetScale(2)
			tt.Frame()

			pri := visibleTarget(t, tt, ui.RoleButton, locales.NavSettings())
			sub := visibleTarget(t, tt, ui.RoleButton, locales.SettingsNavStatus())

			priB, priRadii, priCol, ok := paintedFaceFor(t, tt, pri)
			if !ok {
				t.Fatalf("primary Settings nav missing painted face for %v", pri)
			}
			assertCapsuleCorners(t, "primary Settings", priB, priRadii)

			subB, subRadii, subCol, ok := paintedFaceFor(t, tt, sub)
			if !ok {
				t.Fatalf("secondary Status nav missing painted face for %v", sub)
			}
			assertCapsuleCorners(t, "secondary Status", subB, subRadii)

			if priCol != subCol {
				t.Errorf("selected capsule fill mismatch: primary=%v secondary=%v", priCol, subCol)
			}
			if priCol.A == 255 {
				t.Errorf("selected capsule fill %v should be a light translucent neutral wash, not opaque", priCol)
			}

			// Hovering sidebar-toggle paints a circular face.
			toggle := visibleTarget(t, tt, ui.RoleButton, locales.SidebarHide())
			tt.MoveTo(toggle.Center())
			tt.Frame()
			togB, togRadii, _, ok := paintedFaceFor(t, tt, toggle)
			if !ok {
				t.Fatalf("hovered sidebar-toggle missing painted face for %v", toggle)
			}
			if abs32(togB.W-togB.H) > 1 || min(togRadii[0], togRadii[1], togRadii[2], togRadii[3]) < togB.H/2 {
				t.Errorf("sidebar-toggle not circular: bounds=%v radii=%v", togB, togRadii)
			}
		})
	}
}

func TestSettingsNavPreservesWallpaperContrastProtection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Store.Server.Read = time.Now()
	a.Store.Config.Values = map[string]any{}
	a.wallpapers = wallpaperui.NewCache()
	whitePNG := encodeSolidPNG(t, color.RGBA{255, 255, 255, 255})
	const whiteURL = "https://example.invalid/nav-white-wallpaper.png"
	if _, err := a.wallpapers.PutBytes(whiteURL, whitePNG); err != nil {
		t.Fatal(err)
	}
	blur0 := float32(0)
	dim15 := float32(0.15)
	card78 := float32(0.78)
	th := BuiltinThemeByID("default").Clone()
	th.ID = "nav-white-wallpaper-test"
	th.DarkBackground = &themes.Background{
		Mode: "image", ImageURL: whiteURL, Blur: &blur0, Dim: &dim15, CardOpacity: &card78,
	}
	a.Store.SaveCustomTheme(th, true, nil)
	a.GoSettings("")
	a.SyncStore()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()
	tt.Advance(60 * time.Millisecond)

	bp := a.wallpaperBackdropPalette(a.uiCtx())
	if !bp.Inverted {
		t.Fatal("expected inverted wallpaper backdrop palette on white low-dim dark wallpaper")
	}
	effCanvas, _, ok := a.wallpaperEffectiveCanvasColor(&th, true, style.Color{})
	if !ok {
		t.Fatal("missing effective canvas color")
	}
	if ratio := Contrast(bp.Fg, effCanvas); ratio < 4.5 {
		t.Errorf("inverted settings nav text contrast = %.2f < 4.5", ratio)
	}
	if ratio := Contrast(bp.Accent, effCanvas); ratio < 4.5 {
		t.Errorf("inverted settings nav accent contrast = %.2f < 4.5", ratio)
	}

	sub := visibleTarget(t, tt, ui.RoleButton, locales.SettingsNavStatus())
	tt.SetScale(1)
	tt.Frame()
	img := testImage(t, tt)
	// Bare sub-nav canvas stays bright (no opaque slab).
	wallPx := img.RGBAAt(int(sidebarWidth+settingsNavWidth-14), int(sub.Y+sub.H+20))
	if wallPx.R < 180 {
		t.Fatalf("expected bright bare settings sub-nav over white wallpaper, got %v", wallPx)
	}
	// Active capsule interior paints the inverted dark-neutral wash.
	pillPx := img.RGBAAt(int(sub.X+sub.W-20), int(sub.Y+sub.H/2))
	if int(wallPx.R)-int(pillPx.R) < 12 {
		t.Errorf("active settings nav capsule barely contrasts with wallpaper: pill=%v wall=%v", pillPx, wallPx)
	}
	// Top-left corner (2, 2) inside the bounding box stays bare wallpaper, confirming
	// full-capsule curvature rather than a square or tight 8px corner.
	cornerPx := img.RGBAAt(int(sub.X+2), int(sub.Y+2))
	if absInt(int(cornerPx.R)-int(wallPx.R)) > 4 {
		t.Errorf("active settings nav corner (2,2) painted %v instead of bare wallpaper %v", cornerPx, wallPx)
	}
}

func TestSidebarFooterStatusEntryLightweightAndAccessible(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Remote
	prefs.RemoteURL = "https://very-long-remote-music-server-hostname.example.invalid:18570"
	a, _ := newTestApp(prefs)
	a.Store.Conn.Phase = client.Live
	a.Store.Server.Read = time.Now()
	a.Store.Server.Health = &client.Health{Status: "ok"}
	a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: true}
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "user@test", Region: "jp", Enabled: true, State: client.AccountActive}}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()

	node, ok := tt.AccessByRole(ui.RoleButton, locales.SidebarConnectionSettings())
	if !ok || node.Offscreen {
		t.Fatalf("sidebar footer status entry missing/offscreen: %+v", node)
	}
	r := node.Bounds
	if r.W < 180 || r.H < 32 || r.X+r.W > sidebarWidth {
		t.Fatalf("unexpected footer status bounds %v inside sidebarWidth=%d", r, sidebarWidth)
	}
	if _, _, _, hasRestFace := paintedFaceFor(t, tt, r); hasRestFace {
		t.Errorf("footer status entry painted a resting outer box for %v", r)
	}
	// No inner 30x30 square badge inside the footer status entry.
	scene := tt.Scene()
	for _, op := range scene.Ops {
		if op.Color.A == 0 {
			continue
		}
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		wDip, hDip := b.W/scene.Scale, b.H/scene.Scale
		cx, cy := (b.X+b.W/2)/scene.Scale, (b.Y+b.H/2)/scene.Scale
		if cx >= r.X && cx <= r.X+r.W && cy >= r.Y && cy <= r.Y+r.H && wDip >= 24 && wDip <= 36 && hDip >= 24 && hDip <= 36 {
			t.Errorf("unexpected nested square badge (%gx%g DIP) inside footer status entry %v", wDip, hDip, r)
		}
	}

	// Hover reveals a subtle interactive surface without shifting bounds.
	tt.MoveTo(r.Center())
	tt.Frame()
	if _, _, _, hasHoverFace := paintedFaceFor(t, tt, r); !hasHoverFace {
		t.Errorf("hovered footer status entry missing hover surface for %v", r)
	}
	after, ok := tt.AccessByRole(ui.RoleButton, locales.SidebarConnectionSettings())
	if !ok || after.Bounds != r {
		t.Errorf("hover shifted footer status entry: %v -> %v", r, after.Bounds)
	}

	// Clicking routes to Settings -> connection (and to account on warning).
	tt.ClickAt(r.Center())
	tt.Frame()
	if a.Screen != ScreenSettings || a.set.Page != "connection" {
		t.Fatalf("live footer click routed to screen=%v page=%q", a.Screen, a.set.Page)
	}
	a.Go(ScreenHome)
	a.Store.Server.Wrapper.LoggedIn = false
	a.Store.Server.Accounts = nil
	a.Sync()
	tt.Frame()
	tt.ClickAt(r.Center())
	tt.Frame()
	if a.Screen != ScreenSettings || a.set.Page != "account" {
		t.Fatalf("alert footer click routed to screen=%v page=%q", a.Screen, a.set.Page)
	}
}
