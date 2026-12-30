package ui

import (
	"net/http"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func pinNames(a *App) []string {
	var names []string
	for _, p := range a.pinned() {
		names = append(names, p.Name)
	}
	return names
}

// pinRowsShown are the sidebar's rows from top to bottom.
func pinRowsShown(tt *ui.Tester, names ...string) []string {
	y := map[string]float32{}
	for _, n := range tt.AccessAll() {
		if slices.Contains(names, n.Name) && n.Bounds.X < sidebarWidth && n.Bounds.H > 0 {
			y[n.Name] = n.Bounds.Y
		}
	}
	var out []string
	for n := range y {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b string) int { return int(y[a] - y[b]) })
	return out
}

func pinRowAt(t *testing.T, tt *ui.Tester, name string) ui.Rect {
	t.Helper()
	for _, n := range tt.AccessAll() {
		if n.Name == name && n.Role == ui.RoleButton && n.Bounds.X < sidebarWidth {
			return n.Bounds
		}
	}
	t.Fatalf("no sidebar row %q in %q", name, tt.Texts())
	return ui.Rect{}
}

// pinHeadShown tells the sidebar's heading from the Library's tab.
func pinHeadShown(tt *ui.Tester) bool {
	for _, n := range tt.AccessAll() {
		if n.Name == locales.SidebarPlaylists() && n.Role == ui.RoleButton && n.Bounds.X < sidebarWidth {
			return true
		}
	}
	return false
}

func mid(r ui.Rect) ui.Point { return ui.Point{X: r.X + 60, Y: r.Y + r.H/2} }

func pinnedApp(names ...string) (*App, *fakeActions) {
	s := remoteSettings()
	var pins []mode.PinnedPlaylist
	for _, n := range names {
		pins = append(pins, mode.PinnedPlaylist{Account: "a1", ID: "p." + n, Name: n})
	}
	s.PinnedPlaylists = mode.EncodePins(pins)
	a, act := newTestApp(s)
	a.Store.Server.Accounts = []client.Account{{ID: "a1", Region: "us", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive}}
	return a, act
}

func TestPinFromTheCoverOpensAndUnpinsInTheSidebar(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/apple-library/playlists": func(w http.ResponseWriter, _ *http.Request) {
			testkit.Reply(w, http.StatusOK, client.AppleLibraryPage{Kind: "playlists", Total: 2, Items: []domain.AppleLibraryItem{
				{Kind: "playlists", ID: "p.1", Name: "Morning"}, {Kind: "playlists", ID: "p.2", Name: "Evening"},
			}})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenLibrary)
	a.AppleKind("playlists")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool { return s.Library.AppleStatus == store.SearchReady && s.Library.Apple.Kind == "playlists" })
	tt.Frame()
	if pinHeadShown(tt) {
		t.Fatal("the group shows with nothing pinned")
	}
	cover, ok := tt.AccessByRole(ui.RoleButton, "Evening")
	if !ok {
		t.Fatalf("no cover in %q", tt.Texts())
	}
	b := cover.Bounds
	tt.MoveTo(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
	tt.Frame()
	tt.ClickAt(ui.Point{X: b.X + b.W - 8 - tileControlSize/2, Y: b.Y + 8 + tileControlSize/2})
	tt.Frame()
	if got := pinNames(a); !slices.Equal(got, []string{"Evening"}) {
		t.Fatalf("pinned %q after a click in the cover's top-right corner", got)
	}

	tt.ClickAt(mid(pinRowAt(t, tt, "Evening")))
	tt.Frame()
	if a.Screen != ScreenAlbum || s.Search.Album.From.Playlist != "p.2" || a.openPinKey() == "" {
		t.Fatalf("screen %v, page %+v: the row did not open its playlist", a.Screen, s.Search.Album.From)
	}

	r := pinRowAt(t, tt, "Evening")
	tt.MoveTo(mid(r))
	tt.Frame()
	if err := tt.Click(locales.PlaylistUnpin()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(a.pinned()) != 0 || pinHeadShown(tt) {
		t.Fatalf("still pinned: %q", pinNames(a))
	}
}

func TestDraggingAPinReordersAndSaves(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, act := pinnedApp("One", "Two", "Three")
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	from, to := mid(pinRowAt(t, tt, "One")), mid(pinRowAt(t, tt, "Three"))
	tt.Drag(from, ui.Point{X: to.X, Y: to.Y + 2})
	tt.Frame()
	want := []string{"Two", "Three", "One"}
	if got := pinNames(a); !slices.Equal(got, want) {
		t.Fatalf("order %q, want %q", got, want)
	}
	if got := pinRowsShown(tt, want...); !slices.Equal(got, want) {
		t.Fatalf("rows show %q, want %q", got, want)
	}
	if act.applied == nil || act.applied.PinnedPlaylists != a.Settings.PinnedPlaylists {
		t.Fatal("the order was not saved")
	}
	if a.Screen == ScreenAlbum {
		t.Fatal("a drag opened the playlist")
	}
}

func TestReorderingKeepsPinsOfAnAccountThatIsOff(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := pinnedApp("One", "Two")
	hidden := mode.PinnedPlaylist{Account: "gone", ID: "p.x", Name: "Hidden"}
	pins := a.pinned()
	a.Settings.PinnedPlaylists = mode.EncodePins([]mode.PinnedPlaylist{pins[0], hidden, pins[1]})
	a.ensureSignals()
	a.orderPins([]string{pins[1].Key(), pins[0].Key()})
	if got, want := pinNames(a), []string{"Two", "Hidden", "One"}; !slices.Equal(got, want) {
		t.Fatalf("order %q, want %q", got, want)
	}
}

// A long list scrolls instead of pushing the footer out of a short window.
func TestManyPinsLeaveTheSidebarFooterInPlace(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var names []string
	for i := range 30 {
		names = append(names, "Playlist "+string(rune('A'+i)))
	}
	a, _ := pinnedApp(names...)
	tt := stillTester(a.View, 1280, 560)
	defer tt.Close()
	tt.Frame()
	server, ok := tt.Find(locales.SidebarConnectionSettings())
	if !ok || server.Y+server.H > 560.5 {
		t.Fatalf("server card %+v (found %v) is past the window", server, ok)
	}
	nav, _ := tt.AccessByRole(ui.RoleButton, locales.NavSettings())
	if nav.Bounds.H < 27.5 {
		t.Fatalf("the sections shrank to %.1f", nav.Bounds.H)
	}
	if err := tt.Click(locales.SidebarPlaylists()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.Settings.PinsCollapsed || len(pinRowsShown(tt, names...)) != 0 {
		t.Fatal("the group did not fold")
	}
}
