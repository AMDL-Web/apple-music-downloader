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
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/nodes"
)

func updaterPrefs(s mode.Settings) updater.Preferences {
	return updater.Preferences{
		AutoCheck:      s.AutoCheckUpdates,
		AutoDownload:   s.AutoDownloadUpdates,
		Prereleases:    s.IncludePrereleases,
		SkippedVersion: s.SkippedVersion,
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
	if s.WrapperAddress != prev.WrapperAddress || s.WrapperElsewhere != prev.WrapperElsewhere {
		a.wrapperApplied = true
	}
	if s.Mode != prev.Mode || s.RemoteURL != prev.RemoteURL || s.WrapperAddress != prev.WrapperAddress ||
		s.WrapperElsewhere != prev.WrapperElsewhere || s.KeepLocalRunning != prev.KeepLocalRunning ||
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

// ProbeNode probes address for AMDL (/api/v1/health) and root wrapper (/status)
// capabilities off the UI thread.
func (a *App) ProbeNode(address string, done func(nodes.Status)) {
	go func() {
		norm, err := nodes.NormalizeURL(address)
		var st nodes.Status
		if err != nil {
			st = nodes.Status{Node: nodes.Node{URL: address}, Capabilities: []string{}, Error: err.Error()}
		} else {
			st = nodes.Probe(context.Background(), nil, nodes.Node{Name: norm, URL: norm})
		}
		a.post(func() { done(st) })
	}()
}

// PlayTracks enriches tracks with the active node's root / wrapper base URL
// (and local/fallback audio sources when available) and starts playback.
func (a *App) PlayTracks(tracks []player.Track, index int) {
	if a.player == nil || len(tracks) == 0 {
		return
	}
	var base string
	if c := a.store.Client(); c != nil {
		base = c.Base()
	}
	label := locales.SidebarThisComputer()
	if a.settings.Mode == mode.Remote && a.settings.RemoteURL != "" {
		label = a.settings.RemoteURL
	}
	for i := range tracks {
		if tracks[i].WrapperBase == "" {
			tracks[i].WrapperBase = base
		}
		if tracks[i].NodeLabel == "" {
			tracks[i].NodeLabel = label
		}
	}
	a.player.PlayQueue(tracks, index)
}

// SubmitToTarget dispatches urls to a target node ("local" for this computer's
// backend, or a remote node URL) without switching the UI's active view.
func (a *App) SubmitToTarget(target string, urls []string, overrides *config.DownloadOverrides, include string, done func(string, bool)) {
	go func() {
		var targetURL string
		var targetName string
		if target == "local" {
			targetName = locales.SidebarThisComputer()
			u, err := a.resolveLocalTargetURL()
			if err != nil {
				a.post(func() { done(err.Error(), true) })
				return
			}
			targetURL = u
		} else {
			targetURL = target
			targetName = target
		}
		c, err := a.newClient(targetURL)
		if err != nil {
			a.post(func() { done(err.Error(), true) })
			return
		}
		res, err := c.SubmitWith(context.Background(), urls, overrides, client.SubmitOptions{Include: include})
		if err != nil && res.Accepted == 0 {
			a.post(func() { done(err.Error(), true) })
			return
		}
		a.post(func() { done(locales.PlayerDispatchedTo(targetName), false) })
	}()
}
