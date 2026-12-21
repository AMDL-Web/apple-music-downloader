package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// pastedLinks are three of the demo's albums, one to a line.
var pastedLinks = strings.Join([]string{
	"https://music.apple.com/us/album/glass-weather/920001",
	"https://music.apple.com/us/album/low-tide-signals/920003?i=92000302",
	"https://music.apple.com/us/album/orchard-lights/920005",
}, "\n")

// fieldApp is home with the demo's links pasted into its field, settled.
func fieldApp(t *testing.T, text string) (*App, *ui.Tester) {
	t.Helper()
	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.Go(ScreenHome)
	tt := stillTester(a.View, 1280, 800)
	a.Store.SetOmniText(text)
	run(func() bool {
		for _, l := range a.Store.Omni.Links {
			if l.Lookup.Title == "" {
				return false
			}
		}
		return len(a.Store.Omni.Links) > 0
	})
	tt.Frame()
	return a, tt
}

// A link's remove button, clicked while its rows build, takes that link out
// and leaves each other row once, in its place.
func TestRemovingALinkLeavesTheOthersOnce(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := fieldApp(t, pastedLinks)
	defer tt.Close()
	if n := len(a.Store.Omni.Links); n != 3 {
		t.Fatalf("pasted %d links, want 3", n)
	}
	first, rest := title(a.Store.Omni.Links[0]), []string{title(a.Store.Omni.Links[1]), title(a.Store.Omni.Links[2])}
	func() {
		// A row built twice has one key twice, on which a Tester panics.
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("removing the first link built a row twice: %v", r)
			}
		}()
		if err := tt.Click("Remove " + first); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}()
	if _, ok := tt.Find("Remove " + first); ok {
		t.Errorf("the removed link's row still shows")
	}
	counts := make(map[string]int)
	for _, text := range tt.Texts() {
		counts[text]++
	}
	var last ui.Rect
	for i, name := range rest {
		if got := counts["Remove "+name]; got != 1 {
			t.Errorf("%s has %d remove buttons, want one", name, got)
		}
		r, ok := tt.Find("Remove " + name)
		if !ok {
			t.Fatalf("no row for %s in %q", name, tt.Texts())
		}
		if i > 0 && r.Y <= last.Y {
			t.Errorf("row %s at %v, not under the one before at %v", name, r, last)
		}
		last = r
	}
}
