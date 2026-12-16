package ui

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
)

func TestSettingsCLIInstallRowInteractions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	s.Mode = mode.Standalone
	a, act := newTestApp(s)
	a.ensureSignals()
	act.cliStatus = cliinstall.Status{
		State:      cliinstall.StateNotInstalled,
		TargetPath: "/usr/local/bin/amdl",
	}

	var installForced []bool
	var uninstallCalls int
	act.installCLIFn = func(force bool, done func(cliinstall.Status, string)) {
		installForced = append(installForced, force)
		act.cliStatus.State = cliinstall.StateInstalled
		act.cliStatus.ActivePath = act.cliStatus.TargetPath
		done(act.cliStatus, "")
	}
	act.uninstCLIFn = func(done func(cliinstall.Status, string)) {
		uninstallCalls++
		act.cliStatus.State = cliinstall.StateNotInstalled
		act.cliStatus.ActivePath = ""
		done(act.cliStatus, "")
	}

	tt := stillTester(func() {
		ui.Column().Style(style.Width(640)).Children(func() {
			a.cliSettingRow()
		})
	}, 680, 220)
	defer tt.Close()

	tt.Frame()
	if _, ok := tt.Find(locales.SettingsCLITitle()); !ok {
		t.Fatal("missing CLI row title")
	}
	if err := tt.Click(locales.SettingsCLIInstall()); err != nil {
		t.Fatalf("click Install: %v", err)
	}
	tt.Frame()
	if len(installForced) != 1 || installForced[0] {
		t.Fatalf("expected one non-force install call, got %v", installForced)
	}
	if _, ok := tt.Find(locales.SettingsCLIInstalled("/usr/local/bin/amdl")); !ok {
		t.Fatal("expected installed status copy after install")
	}

	// Uninstall transitions back cleanly.
	if err := tt.Click(locales.SettingsCLIUninstall()); err != nil {
		t.Fatalf("click Uninstall: %v", err)
	}
	tt.Frame()
	if uninstallCalls != 1 {
		t.Fatalf("uninstallCalls=%d, want 1", uninstallCalls)
	}

	// Conflict state shows Replace and passes force=true.
	act.cliStatus = cliinstall.Status{
		State:      cliinstall.StateConflict,
		TargetPath: "/usr/local/bin/amdl",
		ActivePath: "/usr/local/bin/amdl",
	}
	a.Sync()
	tt.Frame()
	if err := tt.Click(locales.SettingsCLIReplace()); err != nil {
		t.Fatalf("click Replace: %v", err)
	}
	tt.Frame()
	if len(installForced) != 2 || !installForced[1] {
		t.Fatalf("expected second install call with force=true, got %v", installForced)
	}

	// NeedsPath offers Copy PATH action.
	act.cliStatus = cliinstall.Status{
		State:      cliinstall.StateNeedsPath,
		TargetPath: "/home/lyjw/.local/bin/amdl",
		PathDir:    "/home/lyjw/.local/bin",
	}
	a.Sync()
	tt.Frame()
	if err := tt.Click(locales.SettingsCLICopyPath()); err != nil {
		t.Fatalf("click Copy PATH: %v", err)
	}
	tt.Frame()
	if act.copied != `export PATH="/home/lyjw/.local/bin:$PATH"` {
		t.Fatalf("copied=%q, want export PATH snippet", act.copied)
	}
}

func TestSettingsCLIHiddenInBrowserConsole(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	s := mode.DefaultSettings()
	s.Mode = mode.Remote
	a, _ := newTestApp(s)
	a.ensureSignals()
	a.BrowserConsole = true

	tt := stillTester(func() {
		ui.Column().Style(style.Width(640)).Children(func() {
			a.appearanceSettings()
		})
	}, 680, 420)
	defer tt.Close()

	tt.Frame()
	if _, ok := tt.Find(locales.SettingsCLITitle()); ok {
		t.Fatal("CLI setting row must be hidden in BrowserConsole mode")
	}
}
