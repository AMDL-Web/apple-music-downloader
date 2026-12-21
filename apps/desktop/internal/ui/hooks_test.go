package ui

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
)

// hooksApp is Settings at Hooks over the demo backend, which starts with a
// command hook and a Jellyfin webhook.
func hooksApp(t *testing.T) (*App, *ui.Tester, func(until func() bool)) {
	t.Helper()
	a, run := demoApp(t)
	a.GoSettings("hooks")
	tt := stillTester(a.View, 1280, 900)
	run(func() bool { return a.Store.Server.Hooks != nil && a.Store.Server.HookPresets != nil })
	// The pin brings Hooks to the top over a few frames.
	for range 4 {
		tt.Frame()
	}
	return a, tt, run
}

func hookNamed(a *App, name string) (client.HookEntry, bool) {
	h := a.Store.Server.Hooks
	if h == nil {
		return client.HookEntry{}, false
	}
	i := slices.IndexFunc(h.Entries, func(e client.HookEntry) bool { return e.Name == name })
	if i < 0 {
		return client.HookEntry{}, false
	}
	return h.Entries[i], true
}

func TestACommandHookIsOnlyShown(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt, _ := hooksApp(t)
	if !tt.HasText("tag-and-move") {
		t.Fatalf("no command hook in %q", tt.Texts())
	}
	if _, ok := tt.Find("Edited in hooks.yaml"); !ok {
		t.Errorf("the command hook does not say where it is edited")
	}
	for _, control := range []string{"More actions for tag-and-move", "Send a test of tag-and-move", "tag-and-move on"} {
		if _, ok := tt.Find(control); ok {
			t.Errorf("the command hook has %q", control)
		}
	}
	if _, ok := tt.Find("More actions for jellyfin"); !ok {
		t.Errorf("the webhook has no menu")
	}
}

func TestAPresetAddsAWebhook(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := hooksApp(t)
	for _, step := range []string{"Add hook", "ntfy"} {
		if err := tt.Click(step); err != nil {
			t.Fatalf("%s: %v in %q", step, err, tt.Texts())
		}
	}
	// A required field left empty is the backend's to say, beside the
	// buttons.
	if err := tt.Click("Add"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { return a.hookAsk.err != "" })
	tt.Frame()
	if !tt.HasText("Topic is needed") {
		t.Fatalf("an empty topic was sent: %q", tt.Texts())
	}
	if err := tt.Click("amdl-downloads"); err != nil {
		t.Fatal(err)
	}
	tt.Type("my-amdl")
	if err := tt.Click("Add"); err != nil {
		t.Fatal(err)
	}
	run(func() bool { _, ok := hookNamed(a, "ntfy"); return ok })
	tt.Frame()
	e, _ := hookNamed(a, "ntfy")
	if e.Origin != "https://ntfy.sh" || e.Preset != "ntfy" || !slices.Equal(e.Events, []string{"job_finished", "job_failed"}) || a.hookAsk != nil {
		t.Errorf("added %+v, sheet %v", e, a.hookAsk)
	}
	if !tt.HasText("ntfy.sh") {
		t.Errorf("the new hook's row does not show its host: %q", tt.Texts())
	}
}

func TestEditingAHookSendsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := hooksApp(t)
	want, ok := hookNamed(a, "jellyfin")
	if !ok || !slices.Equal(want.Events, []string{"job_finished"}) || !slices.Equal(want.JobTypes, []string{"album"}) {
		t.Fatalf("unexpected hook before editing: %+v", want)
	}
	want.Events = []string{"job_finished", "job_failed"}
	want.JobTypes = slices.Clone(want.JobTypes)
	want.HeaderNames = slices.Clone(want.HeaderNames)
	for _, step := range []string{"More actions for jellyfin", "Edit…", "Failed"} {
		if err := tt.Click(step); err != nil {
			t.Fatalf("%s: %v in %q", step, err, tt.Texts())
		}
	}
	noFlash(t, tt, "Save", func() { run(func() bool { return !a.hookAsk.open }) })
	got, ok := hookNamed(a, "jellyfin")
	if !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("edited jellyfin hook = %+v, want %+v", got, want)
	}
}

func TestHooksSwitchAndDeleteReachTheBackend(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, run := hooksApp(t)
	before := a.Store.Server.Hooks
	if err := tt.Click("Run hooks"); err != nil {
		t.Fatal(err)
	}
	if a.Store.Server.Hooks.Enabled {
		t.Errorf("the switch did not turn off at once")
	}
	// Wait for the async PUT /api/v1/hooks to commit before deleting so the
	// two independent requests cannot complete out of order on the backend.
	run(func() bool { return a.Store.Server.Hooks != before })
	for _, step := range []string{"More actions for jellyfin", "Delete…", "Delete"} {
		if err := tt.Click(step); err != nil {
			t.Fatalf("%s: %v in %q", step, err, tt.Texts())
		}
	}
	run(func() bool { _, ok := hookNamed(a, "jellyfin"); return !ok })
	h, err := a.Store.Client().Hooks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if h.Enabled || len(h.Entries) != 1 || h.Entries[0].Name != "tag-and-move" {
		t.Errorf("the backend has %+v", h)
	}
}

func TestHookFieldFocusRingSurvivesScrollClip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt, _ := hooksApp(t)
	defer tt.Close()
	for _, label := range []string{"Add hook", "ntfy"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	const field = "amdl-downloads"
	r, ok := tt.Find(field)
	if !ok {
		t.Fatal("hook topic missing")
	}
	left, right := int(r.X)-fieldPadX-1, int(r.X+r.W)+fieldPadX+1
	if left != 400+padCard+5 || right != 880-padCard-5 {
		t.Errorf("topic shifted in 480 DIP sheet: %v", r)
	}
	if err := tt.Focus(field); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, x := range []int{left - 2, right + 1} {
		px := testPixel(t, tt, x, int(r.Center().Y))
		if int(px.B)-int(px.R) < 40 {
			t.Errorf("no blue focus ring at x=%d outside %v: %v", x, r, px)
		}
	}
}
