package ui

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/hooks"
)

type commandActions struct {
	*fakeActions
	entry hooks.Entry
}

func (f *commandActions) CanEditLocalExecHooks() bool                    { return true }
func (f *commandActions) LocalExecHook(name string) (hooks.Entry, error) { return f.entry, nil }
func (f *commandActions) EditLocalExecHook(name string, e *hooks.Entry, done func(error)) {
	if e == nil {
		f.entry = hooks.Entry{}
	} else {
		f.entry = *e
	}
	done(nil)
}

func TestCommandSheetLocalOnly(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	f := &commandActions{fakeActions: &fakeActions{}}
	a.Act = f
	a.Settings.Mode = mode.Standalone
	a.GoSettings("hooks")
	tt := stillTester(a.View, 1280, 900)
	run(func() bool { return a.Store.Server.Hooks != nil && a.Store.Server.HookPresets != nil })
	for range 4 {
		tt.Frame()
	}
	if _, ok := tt.Find("More actions for tag-and-move"); !ok {
		t.Fatalf("command row missing local edit controls in standalone mode: %q", tt.Texts())
	}
	a.OpenHookSheet("")
	tt.Frame()
	if err := tt.Click(locales.HookCommand()); err != nil {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	d := a.hookAsk
	if d.fieldSigs["command"] == nil {
		t.Fatal("command field unavailable")
	}
	d.fieldSigs["command"].Set("repair")
	d.fieldSigs["workdir"].Set("/music")
	d.fieldSigs["timeout"].Set("3601")
	d.choiceSigs["protocol"].Set(1)
	a.saveHook(d)
	if d.err == "" || f.entry.Command != "" {
		t.Fatal("invalid timeout saved")
	}
	d.fieldSigs["timeout"].Set("3600")
	a.saveHook(d)
	if f.entry.Command != "repair" || f.entry.TimeoutSeconds != 3600 || f.entry.Workdir != "/music" || f.entry.Protocol != "jsonl_v1" {
		t.Fatal(f.entry, d.err)
	}
	a.CloseHookSheet()
	tt.Frame()
	a.toggleCommand(f.entry.Name, false)
	a.openHookSheet(&client.HookEntry{Name: f.entry.Name, Type: "exec", Events: f.entry.Events}, "")
	tt.Frame()
	edit := a.hookAsk
	edit.nameSig.Set("retag")
	edit.fieldSigs["command"].Set("retag --all")
	a.saveHook(edit)
	if f.entry.Name != "retag" || f.entry.IsEnabled() || f.entry.Command != "retag --all" || f.entry.Protocol != "jsonl_v1" {
		t.Fatal(f.entry, edit.err)
	}
	a.Settings.Mode = mode.Remote
	a.Sync()
	tt.Frame()
	if a.localCommands() != nil {
		t.Fatal("native actions remained available after switching to remote mode")
	}
	if _, ok := tt.Find(locales.HookEditedInYAML()); !ok {
		t.Fatalf("command row did not reactively fall back to read-only lock in remote mode: %q", tt.Texts())
	}
}

func TestSidebarMergesHookRuns(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _ := hooksApp(t)
	runs := []domain.ActiveRun{{Hook: "encoder", Current: 2, Total: 7, Message: "scan"}, {Hook: "secondary-run"}}
	for _, n := range []int{0, 1, 2, 0} {
		a.Store.Server.Hooks.ActiveRuns = runs[:n]
		a.Sync()
		tt.Frame()
		text := strings.Join(tt.Texts(), " ")
		if (n > 0) != strings.Contains(text, "2/7") || strings.Contains(text, "secondary-run") || n == 2 && !strings.Contains(text, locales.HookRunCount(2)) {
			t.Fatalf("runs=%d: %s", n, text)
		}
	}
}
