package ui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/locales"
	"amdl/internal/fontpack"
)

func TestUIFontFamilyLocaleSelection(t *testing.T) {
	t.Parallel()
	cases := []struct {
		pref, locale string
		ready        bool
		want         string
	}{
		{"", "zh-Hans", true, ""},
		{"system", "zh-Hans", true, ""},
		{"plex", "zh-Hans", false, ""},
		{"plex", "en", true, "IBM Plex Sans, IBM Plex Sans SC, IBM Plex Sans JP, system-ui"},
		{"plex", "zh-Hans", true, "IBM Plex Sans, IBM Plex Sans SC, IBM Plex Sans JP, system-ui"},
		{"plex", "zh-Hant", true, "IBM Plex Sans, IBM Plex Sans SC, IBM Plex Sans JP, system-ui"},
		{"plex", "ja", true, "IBM Plex Sans, IBM Plex Sans JP, IBM Plex Sans SC, system-ui"},
	}
	for _, tc := range cases {
		if got := uiFontFamily(tc.pref, tc.locale, tc.ready); got != tc.want {
			t.Errorf("uiFontFamily(%q, %q, %v) = %q, want %q", tc.pref, tc.locale, tc.ready, got, tc.want)
		}
	}
}

func TestFontSettingRowStatesAndZeroJitter(t *testing.T) {
	ui.TakeTurn(t)

	app, act := newTestApp(mode.DefaultSettings())
	app.ensureSignals()
	act.fontPackStatus = fontpack.Status{
		State:      fontpack.StateNotInstalled,
		PackID:     fontpack.PackID,
		Version:    fontpack.PackVersion,
		Format:     fontpack.FormatOTF,
		CanInstall: true,
		TotalBytes: fontpack.TotalSize(fontpack.FormatOTF),
	}

	var measuredH float32
	tt := stillTester(func() {
		wrap := ui.Column().Style(style.Width(680)).Children(func() {
			app.fontSettingRow()
		})
		ui.Effect(func() {
			if sz := wrap.Size().Get(); sz.Height > 0 {
				measuredH = sz.Height
			}
		})
	}, 720, 220)
	defer tt.Close()

	measureRow := func() float32 {
		tt.Frame()
		if _, ok := tt.Find(locales.SettingsFontLabel()); !ok {
			t.Fatal("font setting title not found")
		}
		if measuredH <= 0 {
			t.Fatal("font row height not measured")
		}
		return measuredH
	}

	// 1. Not installed -> Download button visible and triggers InstallFontPack.
	hNotInstalled := measureRow()
	if _, ok := tt.Find(locales.ActionDownload()); !ok {
		t.Fatal("expected Download button when font pack is not installed")
	}
	tt.Click(locales.ActionDownload())
	tt.Frame()
	if act.installFontCalls != 1 {
		t.Fatalf("installFontCalls = %d, want 1", act.installFontCalls)
	}

	// 2. Downloading state -> progress copy visible and row height unchanged.
	act.fontPackStatus.State = fontpack.StateDownloading
	act.fontPackStatus.DownloadedBytes = 12 << 20
	app.Sync()
	hDownloading := measureRow()
	if math.Abs(float64(hDownloading-hNotInstalled)) > 0.5 {
		t.Errorf("outer row height shifted from %v to %v while downloading", hNotInstalled, hDownloading)
	}

	// 3. Ready state (managed) -> segmented System / IBM Plex + Remove button, 0px height shift.
	act.fontPackStatus.State = fontpack.StateReady
	act.fontPackStatus.InstalledBytes = act.fontPackStatus.TotalBytes
	act.plexReady = true
	app.Sync()
	hReady := measureRow()
	if math.Abs(float64(hReady-hNotInstalled)) > 0.5 {
		t.Errorf("outer row height shifted from %v to %v when ready", hNotInstalled, hReady)
	}
	if _, ok := tt.Find(locales.SettingsFontPlex()); !ok {
		t.Fatal("expected IBM Plex segment when ready")
	}
	if _, ok := tt.Find(locales.ActionRemove()); !ok {
		t.Fatal("expected Remove button for managed font pack")
	}

	// Switching to IBM Plex persists Settings.Font = "plex".
	tt.Click(locales.SettingsFontPlex())
	tt.Frame()
	if act.applied == nil || act.applied.Font != "plex" {
		t.Fatalf("applied settings = %+v, want Font=plex", act.applied)
	}

	// System-installed fonts omit Remove button.
	act.fontPackStatus.SystemInstalled = true
	app.Sync()
	tt.Frame()
	if _, ok := tt.Find(locales.ActionRemove()); ok {
		t.Fatal("Remove button should be hidden when system fonts are detected")
	}
}

func TestFontHelpCopySingleLineAcrossLocales(t *testing.T) {
	ui.TakeTurn(t)

	for _, loc := range locales.Supported {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			syncTT := stillTester(func() {}, 10, 10)
			syncTT.SetLocale(loc)
			syncTT.Close()
			t.Cleanup(func() {
				rst := stillTester(func() {}, 10, 10)
				rst.SetLocale("")
				rst.Close()
			})

			samples := []string{
				locales.SettingsFontDownloadHelp("43 MB"),
				locales.SettingsFontDownloadingHelp("18 MB", "43 MB"),
				locales.SettingsFontLoadingHelp(),
				locales.SettingsFontInstalledHelp("43 MB"),
				locales.SettingsFontSystemDetectedHelp(),
				locales.AboutPlexFontLicense(),
			}
			for _, text := range samples {
				// Standard Appearance settings column leaves >520 DIP for left text column.
				w := ui.ShapeText(text, style.FontSize(11.5), 0).Width
				if w <= 0 || w > 520 {
					t.Errorf("[%s] expected non-empty font help within 520 DIP, got %.1f for %q", loc, w, text)
				}
			}
		})
	}
}
