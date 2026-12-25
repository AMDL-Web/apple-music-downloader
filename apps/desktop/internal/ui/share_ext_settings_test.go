package ui

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/locales"
)

func TestShareExtensionSettingRowToggleAndSystemSettings(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, act := newTestApp(mode.DefaultSettings())
	act.shareExtStatus = shareext.Status{
		State:       shareext.StateDisabled,
		ExtensionID: shareext.ExtensionID,
	}
	var toggled []bool
	act.setShareExtFn = func(enabled bool, done func(shareext.Status, string)) {
		toggled = append(toggled, enabled)
		if enabled {
			act.shareExtStatus.State = shareext.StateEnabled
		} else {
			act.shareExtStatus.State = shareext.StateDisabled
		}
		done(act.shareExtStatus, "")
	}

	tt := stillTester(func() {
		ui.Column().Style(style.Width(640)).Children(func() {
			a.shareExtensionSettingRow()
		})
	}, 680, 220)
	defer tt.Close()

	tt.Frame()
	if !tt.HasText(locales.SettingsShareExtTitle()) {
		t.Fatal("missing Share Extension row title")
	}
	if !tt.HasText(locales.SettingsShareExtDisabled()) {
		t.Fatal("expected disabled help copy")
	}
	if err := tt.Click(locales.SettingsShareExtSystemSettings()); err != nil {
		t.Fatalf("click System Settings: %v", err)
	}
	if act.openShareExtSettingsN != 1 {
		t.Fatalf("openShareExtSettingsN = %d, want 1", act.openShareExtSettingsN)
	}

	enableRect, ok := tt.Find(locales.SettingsShareExtEnable())
	if !ok {
		t.Fatal("missing Enable button")
	}

	if err := tt.Click(locales.SettingsShareExtEnable()); err != nil {
		t.Fatalf("click Enable: %v", err)
	}
	tt.Frame()
	if len(toggled) != 1 || !toggled[0] {
		t.Fatalf("toggled = %v, want [true]", toggled)
	}
	if !tt.HasText(locales.SettingsShareExtEnabled()) || !tt.HasText(locales.SettingsShareExtDisable()) {
		t.Fatal("row did not switch to enabled state")
	}
	disableRect, ok := tt.Find(locales.SettingsShareExtDisable())
	if !ok {
		t.Fatal("missing Disable button")
	}
	if got := disableRect.W; got != enableRect.W {
		t.Fatalf("toggle button width drifted from %.1f to %.1f (expected zero-jitter buttonRooms)", enableRect.W, got)
	}

	if err := tt.Click(locales.SettingsShareExtDisable()); err != nil {
		t.Fatalf("click Disable: %v", err)
	}
	tt.Frame()
	if len(toggled) != 2 || toggled[1] {
		t.Fatalf("toggled = %v, want [true false]", toggled)
	}
	if !tt.HasText(locales.SettingsShareExtDisabled()) || !tt.HasText(locales.SettingsShareExtEnable()) {
		t.Fatal("row did not switch back to disabled state")
	}
}

func TestShareExtensionSettingRowSingleLineAllLocales(t *testing.T) {
	// Serial: SetLocale overrides process-wide catalog state.
	ui.TakeTurn(t)

	for _, tag := range locales.Supported {
		for _, state := range []shareext.State{shareext.StateDisabled, shareext.StateEnabled} {
			a, act := newTestApp(mode.DefaultSettings())
			act.shareExtStatus = shareext.Status{State: state, ExtensionID: shareext.ExtensionID}
			tt := stillTester(func() {
				ui.Column().Style(style.Width(640)).Children(func() {
					a.shareExtensionSettingRow()
				})
			}, 680, 160)
			tt.SetLocale(tag)
			tt.Frame()

			wantHelp := locales.SettingsShareExtDisabled()
			if state == shareext.StateEnabled {
				wantHelp = locales.SettingsShareExtEnabled()
			}
			rect, ok := tt.Find(wantHelp)
			if !ok {
				tt.SetLocale("")
				tt.Close()
				t.Fatalf("locale=%s state=%v: missing help text %q", tag, state, wantHelp)
			}
			if h := rect.H; h > 24 {
				tt.SetLocale("")
				tt.Close()
				t.Fatalf("locale=%s state=%v: help text wrapped (height=%.1f > 24): %q", tag, state, h, wantHelp)
			}
			tt.SetLocale("")
			tt.Close()
		}
	}
}

func TestShareExtensionSettingRowHiddenWhenUnavailable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(mode.DefaultSettings())
	tt := stillTester(func() {
		ui.Column().Style(style.Width(640)).Children(func() {
			a.shareExtensionSettingRow()
		})
	}, 680, 220)
	defer tt.Close()

	tt.Frame()
	if tt.HasText(locales.SettingsShareExtTitle()) {
		t.Fatal("Share Extension row should stay hidden when StateUnavailable")
	}
}
