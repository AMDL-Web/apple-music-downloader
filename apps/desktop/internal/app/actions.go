package app

import (
	"context"
	"errors"
	"math"
	"os"
	"runtime"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/wrapper"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/transfer"

	"amdl/apps/desktop/internal/cliinstall"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shareext"
	"amdl/apps/desktop/internal/shell"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
)

func updaterPrefs(s mode.Settings) updater.Preferences {
	return updater.Preferences{
		AutoCheck:      s.AutoCheckUpdates,
		AutoDownload:   s.AutoDownloadUpdates,
		Channel:        updater.Channel(s.UpdateChannel),
		SkippedVersion: s.SkippedVersion,
	}
}

// The methods below implement ui.Actions.

// ApplySettings saves the settings and connects again when where downloads
// run changed. The demo keeps them in memory.
func (a *App) ApplySettings(s mode.Settings) {
	prev := a.settings
	s.UpdateChannel = mode.NormalizeUpdateChannelForTarget(s.UpdateChannel, runtime.GOOS, runtime.GOARCH)
	if a.updater != nil && s.UpdateChannel != prev.UpdateChannel && !a.updater.AcceptsChannel(updater.Channel(s.UpdateChannel)) {
		s.UpdateChannel = prev.UpdateChannel
	}
	if prev.Mode == "" && s.Mode != "" && s.LastSeenVersion == "" {
		s.MarkReleaseWelcomeSeen(a.currentReleaseVersion())
	}
	if a.demo == nil && a.dirs.Data != "" {
		if err := mode.SaveSettings(a.dirs.Data, s); err != nil {
			a.log.Error("settings not saved", "error", err)
			if s.UpdateChannel != prev.UpdateChannel && a.updater != nil {
				a.updater.ChannelError = locales.UpdatesChannelSaveFailed()
				return
			}
		}
	} else if a.demo == nil && runtime.GOOS == "js" {
		if s.Theme != prev.Theme {
			saveBrowserTheme(s.Theme)
		}
		if a.notch != nil && (s.NotchPlayer != prev.NotchPlayer || s.NotchActivity != prev.NotchActivity || s.NotchVirtual != prev.NotchVirtual) {
			a.notch.applySettings(s)
		}
		if s.Font != prev.Font {
			saveBrowserFont(s.Font)
		}
		if shouldPersistBrowserNotify(prev.Notify, s.Notify, shell.BrowserNotificationPermission()) {
			saveBrowserNotify(s.Notify)
		}
		if s.ReleaseDateFull != prev.ReleaseDateFull {
			saveBrowserReleaseDateFull(s.ReleaseDateFull)
		}
		if s.RecognizeAutoPlay != prev.RecognizeAutoPlay {
			saveBrowserRecognizeAutoPlay(s.RecognizeAutoPlay)
		}
		if s.HideHomeLogo != prev.HideHomeLogo {
			saveBrowserHideHomeLogo(s.HideHomeLogo)
		}
		if s.HomeLogoStyle != prev.HomeLogoStyle {
			saveBrowserHomeLogoStyle(s.HomeLogoStyle)
		}
	}
	a.settings = s
	a.view.Settings = s
	// Browser standalone also has a data directory, but restores player
	// preferences from the same browser storage as remote mode.
	if s.AudioPreferences != prev.AudioPreferences || s.LyricDetail != prev.LyricDetail || s.LyricSize != prev.LyricSize || s.SubtitleOffsetMS != prev.SubtitleOffsetMS || s.QualityMenu != prev.QualityMenu {
		a.persistPlayerPrefs()
	}
	if a.updater != nil && (s.AutoCheckUpdates != prev.AutoCheckUpdates ||
		s.AutoDownloadUpdates != prev.AutoDownloadUpdates ||
		s.UpdateChannel != prev.UpdateChannel ||
		s.SkippedVersion != prev.SkippedVersion) {
		a.updater.ApplyPreferences(updaterPrefs(s))
		a.syncUpdaterHint()
		if a.view != nil {
			a.view.SyncUpdater()
		}
	}
	if a.notch != nil && (s.NotchPlayer != prev.NotchPlayer || s.NotchActivity != prev.NotchActivity || s.NotchVirtual != prev.NotchVirtual) {
		a.notch.applySettings(s)
	}
	if s.Font != prev.Font {
		a.onFontSettingChanged(s.Font)
	}
	if s.Mode != prev.Mode || s.RemoteURL != prev.RemoteURL {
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

// Reveal shows a path of this computer in the file manager.
func (a *App) Reveal(path string) { mygo.Shell.ShowItemInFolder(path) }

// CopyText puts text on the clipboard.
func (a *App) CopyText(s string) { mygo.Clipboard.WriteText(s) }

// ClipboardText returns the plain text or URLs currently on the clipboard.
func (a *App) ClipboardText() string {
	if a.headless != nil || a.preview != nil {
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
func (a *App) Reconnect() {
	a.connect()
	if a.view != nil {
		a.view.Sync()
	}
}

// OpenURL opens url in the browser.
func (a *App) OpenURL(url string) {
	if err := mygo.Shell.OpenExternal(url); err != nil {
		a.log.Warn("open url", "url", url, "error", err)
	}
}

// RedeemWrapperTicket exchanges a one-time connect ticket at
// POST <server>/connect/redeem off the UI thread after user confirmation.
func (a *App) RedeemWrapperTicket(server, ticket string, done func(appui.WrapperRedeemResult)) {
	go func() {
		res, err := wrapper.RedeemConnectTicketWithOptions(context.Background(), server, ticket, wrapper.ConnectRedeemOptions{
			UserAgent: buildinfo.WrapperUserAgent(),
		})
		tier := strings.TrimSpace(res.Tier)
		var serverMaxRPS float64
		if res.Limits != nil {
			if tier == "" {
				tier = strings.TrimSpace(res.Limits.Tier)
			}
			serverMaxRPS = res.Limits.MaxRequestsPerSecond
		}
		out := appui.WrapperRedeemResult{
			Address:      res.Address,
			Token:        res.Token,
			Name:         res.Name,
			Tier:         tier,
			ServerMaxRPS: serverMaxRPS,
		}
		if err != nil {
			var re *wrapper.ReplyError
			if errors.As(err, &re) {
				out.HTTPStatus = re.HTTPStatus
				if strings.TrimSpace(re.Msg) != "" {
					out.Err = re.Msg
				} else {
					out.Err = err.Error()
				}
			} else {
				out.Err = err.Error()
			}
		}
		a.post(func() {
			if done != nil {
				done(out)
			}
		})
	}()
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
	if a.headless != nil || a.preview != nil {
		return i18n.Normalize(os.Getenv("MYGO_LOCALE"))
	}
	return mygo.App.ChosenLocale()
}

// SetLocale switches the app's UI language at once ("" follows the system).
func (a *App) SetLocale(tag string) {
	if a.headless != nil || a.preview != nil {
		return
	}
	mygo.App.SetLocale(tag)
}

// ClearLegacyWrapper removes pre-2.4 local wrapper leftovers off the UI thread,
// persists V24UpgradeDismissed, starts the clean embedded backend, and notifies
// done on the UI thread.
func (a *App) ClearLegacyWrapper(done func(err string)) {
	if a.demo != nil {
		// In interactive demo / WASM mode, clearing the simulated legacy wrapper
		// completes Stage 1 so the unified pipeline glides into Stage 2.
		a.post(func() {
			if done != nil {
				done("")
			}
		})
		return
	}
	go func() {
		err := a.clearLegacyWrapper(context.Background())
		a.post(func() {
			if err != nil {
				a.log.Error("legacy wrapper cleanup failed", "error", err)
				if done != nil {
					done(err.Error())
				}
				return
			}
			a.pendingUpgrade = false
			a.settings.V24UpgradeDismissed = true
			if a.view != nil {
				a.view.Settings = a.settings
			}
			if a.demo == nil && a.dirs.Data != "" {
				if saveErr := mode.SaveSettings(a.dirs.Data, a.settings); saveErr != nil {
					a.log.Error("settings not saved", "error", saveErr)
				}
			}
			a.connect()
			if a.demo == nil && a.opts.Shots == "" {
				a.preloadUpgradeTools()
			}
			if done != nil {
				done("")
			}
		})
	}()
}

// SkipLegacyWrapper dismisses the one-time v2.4 upgrade guide without clearing
// existing wrapper files and starts the backend as currently configured.
func (a *App) SkipLegacyWrapper() {
	a.pendingUpgrade = false
	a.settings.V24UpgradeDismissed = true
	if a.view != nil {
		a.view.Settings = a.settings
	}
	if a.demo == nil {
		if a.dirs.Data != "" {
			if err := mode.SaveSettings(a.dirs.Data, a.settings); err != nil {
				a.log.Error("settings not saved", "error", err)
			}
		}
		a.connect()
		if a.opts.Shots == "" {
			a.preloadUpgradeTools()
		}
	}
}

// CLIStatus returns the cached status of the desktop-bundled `amdl` CLI.
func (a *App) CLIStatus() cliinstall.Status {
	return a.cliStatus
}

// InstallCLI installs the desktop-bundled `amdl` CLI into PATH off the UI
// thread and invokes done on the UI thread with the refreshed status and any
// user-visible error message.
func (a *App) InstallCLI(force bool, done func(cliinstall.Status, string)) {
	if a.cliBusy || a.opts.BrowserConsole || a.demo != nil || runtime.GOOS == "js" {
		if done != nil {
			done(a.cliStatus, "")
		}
		return
	}
	a.cliBusy = true
	a.syncMenu()
	go func() {
		st, err := cliinstall.Install(force)
		errMsg := ""
		if err != nil && !errors.Is(err, cliinstall.ErrCanceled) {
			errMsg = err.Error()
		}
		a.post(func() {
			a.cliBusy = false
			a.cliStatus = st
			a.syncMenu()
			if done != nil {
				done(st, errMsg)
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}

// UninstallCLI removes the desktop-installed `amdl` CLI off the UI thread and
// invokes done on the UI thread with the refreshed status and any error.
func (a *App) UninstallCLI(done func(cliinstall.Status, string)) {
	if a.cliBusy || a.opts.BrowserConsole || a.demo != nil || runtime.GOOS == "js" {
		if done != nil {
			done(a.cliStatus, "")
		}
		return
	}
	a.cliBusy = true
	a.syncMenu()
	go func() {
		st, err := cliinstall.Uninstall()
		errMsg := ""
		if err != nil && !errors.Is(err, cliinstall.ErrCanceled) {
			errMsg = err.Error()
		}
		a.post(func() {
			a.cliBusy = false
			a.cliStatus = st
			a.syncMenu()
			if done != nil {
				done(st, errMsg)
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}

// ShareExtensionStatus returns the cached macOS Share Extension status.
func (a *App) ShareExtensionStatus() shareext.Status {
	return a.shareExtStatus
}

// SetShareExtensionEnabled enables or disables AMDL's bundled macOS Share
// Extension off the UI thread and invokes done on the UI thread with the
// refreshed status and any error message.
func (a *App) SetShareExtensionEnabled(enabled bool, done func(shareext.Status, string)) {
	if a.shareExtBusy || a.opts.BrowserConsole || a.demo != nil || runtime.GOOS != "darwin" {
		if done != nil {
			done(a.shareExtStatus, "")
		}
		return
	}
	a.shareExtBusy = true
	go func() {
		var (
			st  shareext.Status
			err error
		)
		if enabled {
			st, err = shareext.Enable()
		} else {
			st, err = shareext.Disable()
		}
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		a.post(func() {
			a.shareExtBusy = false
			a.shareExtStatus = st
			if err == nil && !a.settings.ShareExtensionInitialized {
				a.settings.ShareExtensionInitialized = true
				if a.view != nil {
					a.view.Settings = a.settings
				}
				if a.demo == nil && a.dirs.Data != "" {
					if saveErr := mode.SaveSettings(a.dirs.Data, a.settings); saveErr != nil {
						a.log.Warn("settings not saved after share extension toggle", "error", saveErr)
					}
				}
			}
			if done != nil {
				done(st, errMsg)
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}

// OpenShareExtensionSettings opens macOS System Settings directly on the
// Sharing extensions list.
func (a *App) OpenShareExtensionSettings() {
	if runtime.GOOS != "darwin" {
		return
	}
	if err := mygo.Shell.OpenExternal(shareext.SystemSettingsURL); err != nil {
		a.log.Warn("open share extension settings", "error", err)
	}
}

func shareExtInitAction(initialized bool, st shareext.Status) (shouldEnable, shouldMarkInit bool) {
	if !st.Available() || initialized {
		return false, false
	}
	switch st.State {
	case shareext.StateUndecided:
		return true, true
	case shareext.StateEnabled, shareext.StateDisabled:
		// Respect the user's pre-existing election in System Settings.
		return false, true
	default:
		return false, false
	}
}

// initShareExtension probes the bundled macOS Share Extension off the UI thread
// on startup and, on first launch when PlugInKit has no explicit user election
// yet, enables it once so AMDL appears in Share menus immediately without ever
// overriding a later manual disable.
func (a *App) initShareExtension() {
	if runtime.GOOS != "darwin" || a.opts.BrowserConsole || a.demo != nil || a.opts.Shots != "" || a.opts.Preview != "" || a.opts.DataDir != "" {
		return
	}
	initialized := a.settings.ShareExtensionInitialized
	go func() {
		st := shareext.Check()
		if !st.Available() {
			return
		}
		shouldEnable, markInit := shareExtInitAction(initialized, st)
		if shouldEnable {
			next, err := shareext.Enable()
			if err != nil {
				a.log.Warn("auto-enable macOS Share Extension failed", "error", err)
				markInit = false
			} else {
				st = next
			}
		}
		a.post(func() {
			a.shareExtStatus = st
			if markInit && !a.settings.ShareExtensionInitialized {
				a.settings.ShareExtensionInitialized = true
				if a.view != nil {
					a.view.Settings = a.settings
				}
				if a.demo == nil && a.dirs.Data != "" {
					if saveErr := mode.SaveSettings(a.dirs.Data, a.settings); saveErr != nil {
						a.log.Warn("settings not saved after share extension init", "error", saveErr)
					}
				}
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}

// refreshShareExtensionStatus re-checks PlugInKit off the UI thread when the
// app returns to the foreground so changes made in System Settings reflect
// immediately without a manual refresh button.
func (a *App) refreshShareExtensionStatus() {
	if runtime.GOOS != "darwin" || a.shareExtBusy || !a.shareExtStatus.Available() {
		return
	}
	go func() {
		st := shareext.Check()
		a.post(func() {
			if a.shareExtBusy || st == a.shareExtStatus {
				return
			}
			a.shareExtStatus = st
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}
