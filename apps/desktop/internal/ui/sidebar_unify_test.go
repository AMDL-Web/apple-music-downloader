package ui

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	wallpaperui "amdl/apps/desktop/internal/ui/wallpaper"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func TestSidebarAndSettingsNavShareRoundedSelection(t *testing.T) {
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

			priCol := checkNavFace(t, tt, "primary Settings", pri).color
			subCol := checkNavFace(t, tt, "secondary Status", sub).color
			if priCol != subCol {
				t.Errorf("selected row fill mismatch: primary=%v secondary=%v", priCol, subCol)
			}
			if priCol.A == 255 {
				t.Errorf("selected row fill %v should be translucent", priCol)
			}

			// Hovering sidebar-toggle paints a circular face.
			toggle := visibleTarget(t, tt, ui.RoleButton, locales.SidebarHide())
			tt.MoveTo(toggle.Center())
			tt.Frame()
			checkPaintedCapsule(t, tt, "sidebar toggle", toggle)
			if abs32(toggle.W-toggle.H) > .5 {
				t.Errorf("sidebar toggle is not square: %v", toggle)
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
	// Check both sides of the curved edge over the wallpaper. At 1x, the
	// point (3,3) is inside an 8 DIP corner but outside a full capsule.
	rowPx := img.RGBAAt(int(sub.X+sub.W-20), int(sub.Y+sub.H/2))
	if int(wallPx.R)-int(rowPx.R) < 12 {
		t.Errorf("active settings row barely contrasts with wallpaper: row=%v wall=%v", rowPx, wallPx)
	}
	cornerPx := img.RGBAAt(int(sub.X+1), int(sub.Y+1))
	if absInt(int(cornerPx.R)-int(wallPx.R)) > 4 {
		t.Errorf("active settings nav corner painted %v instead of bare wallpaper %v", cornerPx, wallPx)
	}
	insidePx := img.RGBAAt(int(sub.X+3), int(sub.Y+3))
	if absInt(int(insidePx.R)-int(rowPx.R)) > 4 {
		t.Errorf("active settings nav inset painted %v instead of row fill %v", insidePx, rowPx)
	}
}

func TestSidebarFooterHoverWithMiniPlayer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.BrowserConsole = true
	switched := false
	a.SwitchToClassicConsole = func() { switched = true }
	a.Player = NewPlayback()
	a.Store.Conn.Phase = client.Live
	a.Store.Server.Read = time.Now()
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	console, connection := locales.SidebarClassicConsole(), locales.SidebarConnectionSettings()
	row := func(label string) ui.Rect { return visibleTarget(t, tt, ui.RoleButton, label) }
	upper, lower := row(console), row(connection)
	if upper.X != lower.X || upper.W != lower.W || upper.H != lower.H || upper.Y+upper.H >= lower.Y {
		t.Fatalf("footer targets must be equal, aligned and separated: %v, %v", upper, lower)
	}
	for _, r := range []ui.Rect{upper, lower} {
		if _, ok := findControlFace(tt, r); ok {
			t.Errorf("unexpected resting surface at %v", r)
		}
	}
	a.Player.Begin([]listening.Track{{ID: "1", Title: "Song"}}, listening.Start{})
	tt.Advance(time.Second)
	visibleTarget(t, tt, ui.RoleButton, locales.PlayerNow())
	hover := func(label string, target, other ui.Rect) controlFace {
		t.Helper()
		tt.MoveTo(target.Center())
		tt.Frame()
		if row(console) != upper || row(connection) != lower {
			t.Fatalf("player or hover shifted the footer: %v, %v", row(console), row(connection))
		}
		if _, ok := findControlFace(tt, other); ok {
			t.Errorf("hovering %q also highlighted the neighboring row", label)
		}
		return checkNavFace(t, tt, label, target)
	}
	first := hover(console, upper, lower)
	second := hover(connection, lower, upper)
	if first.color != second.color {
		t.Errorf("footer hover fills differ: %v and %v", first.color, second.color)
	}
	// A line on the upper edge of a hover fill makes it look clipped.
	scene := tt.Scene()
	for _, op := range scene.Ops {
		b := ui.Rect(op.Transform.Bounds(op.Rect))
		if op.Color.A > 0 && b.X >= second.rect.X && b.X+b.W <= second.rect.X+second.rect.W && b.W > second.rect.W/2 &&
			b.H <= scene.Scale && abs32(b.Y-second.rect.Y) <= 1 {
			t.Errorf("divider %v touches the connection hover surface %v", b, second.rect)
		}
	}
	tt.ClickAt(upper.Center())
	tt.Frame()
	if !switched {
		t.Error("console row did not switch back to the classic console")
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
	if _, hasRestFace := findControlFace(tt, r); hasRestFace {
		t.Errorf("footer status entry painted a resting outer box for %v", r)
	}
	checkStatus := func() {
		t.Helper()
		state := a.serverState()
		host, hasHost := tt.Find(state.Host)
		word, hasWord := tt.Find(state.Word)
		if !hasHost || !hasWord || abs32(host.Center().Y-r.Center().Y) > .5 || abs32(word.Center().Y-r.Center().Y) > .5 ||
			host.W <= 0 || host.X+host.W >= word.X || word.W <= 0 || word.X+word.W > r.X+r.W {
			t.Errorf("long host %v and status %v must share one row inside %v", host, word, r)
		}
	}
	checkStatus()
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
	if _, hasHoverFace := findControlFace(tt, r); !hasHoverFace {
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
	checkStatus()
	tt.ClickAt(r.Center())
	tt.Frame()
	if a.Screen != ScreenSettings || a.set.Page != "account" {
		t.Fatalf("alert footer click routed to screen=%v page=%q", a.Screen, a.set.Page)
	}
}
