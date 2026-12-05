package app

import (
	"context"
	"math"
	"os"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/transfer"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/player"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
)

func updaterPrefs(s mode.Settings) updater.Preferences {
	return updater.Preferences{
		AutoCheck:      s.AutoCheckUpdates,
		AutoDownload:   s.AutoDownloadUpdates,
		Prereleases:    s.IncludePrereleases,
		SkippedVersion: s.SkippedVersion,
	}
}

func playerSettings(s mode.Settings) player.Settings {
	vol := s.PlaybackVolume
	if vol <= 0 || vol > 1 {
		vol = 0.8
	}
	return player.Settings{
		Enabled:         s.Playback && player.Supported(),
		Online:          s.PlaybackOnline,
		Quality:         s.PlaybackQuality,
		Atmos:           s.PlaybackAtmos,
		SoundCheck:      s.PlaybackSoundCheck,
		MatchSampleRate: s.PlaybackMatchRate,
		Volume:          vol,
		CacheMB:         s.PlaybackCacheMB,
		LyricsLanguage:  locales.Current(),
	}
}

// The methods below implement ui.Actions.

// ApplySettings saves the settings and connects again when where downloads
// run changed. The demo keeps them in memory.
func (a *App) ApplySettings(s mode.Settings) {
	prev := a.settings
	a.settings = s
	a.view.Settings = s
	if a.demo == nil {
		if err := mode.SaveSettings(a.dirs.Data, s); err != nil {
			a.log.Error("settings not saved", "error", err)
		}
	}
	if a.updater != nil && (s.AutoCheckUpdates != prev.AutoCheckUpdates ||
		s.AutoDownloadUpdates != prev.AutoDownloadUpdates ||
		s.IncludePrereleases != prev.IncludePrereleases ||
		s.SkippedVersion != prev.SkippedVersion) {
		a.updater.ApplyPreferences(updaterPrefs(s))
	}
	if a.player != nil {
		a.player.ApplySettings(playerSettings(s))
	}
	if s.WrapperAddress != prev.WrapperAddress || s.WrapperElsewhere != prev.WrapperElsewhere {
		a.wrapperApplied = true
	}
	if s.Mode != prev.Mode || s.RemoteURL != prev.RemoteURL || s.WrapperAddress != prev.WrapperAddress ||
		s.WrapperElsewhere != prev.WrapperElsewhere ||
		(s.Mode == mode.Standalone && s.FFmpeg != prev.FFmpeg) {
		a.connect()
	}
	if a.shell != nil {
		a.shell.Sync(a.store.Summary())
	}
}

// TestServer tests a remote backend's address off the UI thread.
func (a *App) TestServer(address string, done func([]mode.Check)) {
	go func() {
		var checks []mode.Check
		if c, err := a.newClient(address); err != nil {
			checks = []mode.Check{{Text: err.Error()}}
		} else {
			checks = mode.TestServer(context.Background(), c)
		}
		a.post(func() { done(checks) })
	}()
}

// TestWrapper tests a wrapper address off the UI thread.
func (a *App) TestWrapper(address string, done func([]mode.Check)) {
	go func() {
		checks := mode.TestWrapper(context.Background(), address)
		a.post(func() { done(checks) })
	}()
}

// Reveal shows a path of this computer in the file manager.
func (a *App) Reveal(path string) { mygo.Shell.ShowItemInFolder(path) }

// CopyText puts text on the clipboard.
func (a *App) CopyText(s string) { mygo.Clipboard.WriteText(s) }

// ClipboardText returns the plain text or URLs currently on the clipboard.
func (a *App) ClipboardText() string {
	if a.headless != nil {
		return ""
	}
	if d, err := mygo.Clipboard.Read(transfer.URIList, transfer.Text); err == nil {
		if text := clipboardDataText(d); text != "" {
			return text
		}
	}
	return mygo.Clipboard.ReadText()
}

// clipboardDataText combines URLs and plain text from a clipboard read without
// duplicating an identical single-line URL advertised in both representations.
func clipboardDataText(d transfer.Data) string {
	var parts []string
	seen := map[string]bool{}
	add := func(s string) {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" || seen[trimmed] {
			return
		}
		seen[trimmed] = true
		parts = append(parts, s)
	}
	if urls, err := d.URLs(); err == nil {
		for _, u := range urls {
			add(u)
		}
	}
	if b, err := d.Read(transfer.Text); err == nil {
		add(string(b))
	}
	return strings.Join(parts, "\n")
}

// Starting reports an embedded backend that is starting.
func (a *App) Starting() bool { return a.starting }

// StartErr is why the backend could not be reached or started.
func (a *App) StartErr() string { return a.startErr }

// Reconnect connects again, restarting the backend standalone mode runs.
func (a *App) Reconnect() { a.connect() }

// OpenURL opens url in the browser.
func (a *App) OpenURL(url string) {
	if err := mygo.Shell.OpenExternal(url); err != nil {
		a.log.Warn("open url", "url", url, "error", err)
	}
}

// ChooseFile shows the system's file chooser off the UI thread.
func (a *App) ChooseFile(title string, done func(string)) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: title})
		if err != nil {
			a.log.Warn("file chooser", "error", err)
			return
		}
		if len(paths) > 0 {
			a.post(func() { done(paths[0]) })
		}
	}()
}

// ChooseFolder shows the system's folder chooser off the UI thread.
func (a *App) ChooseFolder(start string, done func(string)) {
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win, Title: locales.DialogDownloadFolder(), DefaultPath: start, Directory: true, CreateDirectories: true,
		})
		if err != nil {
			a.log.Warn("folder chooser", "error", err)
			return
		}
		if len(paths) > 0 {
			a.post(func() { done(paths[0]) })
		}
	}()
}

// ShowWindow brings the main window forward and closes the tray panel.
func (a *App) ShowWindow() {
	if a.panel != nil {
		a.panel.Close()
	}
	a.showWindow()
}

// FitPanel sizes the tray panel to the height its content laid out.
func (a *App) FitPanel(height float32) {
	a.panelH = int(math.Ceil(float64(height)))
	if a.panel != nil {
		a.panel.SetContentSize(appui.PanelWidth, a.panelH)
	}
}

// ChosenLocale returns the language explicitly chosen by the user, or "" while
// following the system language.
func (a *App) ChosenLocale() string {
	if a.headless != nil {
		return i18n.Normalize(os.Getenv("MYGO_LOCALE"))
	}
	return mygo.App.ChosenLocale()
}

// SetLocale switches the app's UI language at once ("" follows the system).
func (a *App) SetLocale(tag string) {
	if a.headless != nil {
		return
	}
	mygo.App.SetLocale(tag)
}
