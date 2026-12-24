package app

import (
	"net/url"
	"os"
	"runtime"
	"strings"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shell"
)

// loadBrowserRemote configures an in-memory remote session for a js/wasm
// build pointed at a real backend via ?remote= or /wasm/, skipping local
// filesystem paths and desktop upgrade wizards while restoring the browser's
// saved theme and notification preferences from localStorage.
func (a *App) loadBrowserRemote() {
	a.settings = mode.DefaultSettings()
	if savedTheme := loadBrowserTheme(); savedTheme != "" {
		a.settings.Theme = savedTheme
	}
	if savedFont := loadBrowserFont(); savedFont != "" {
		a.settings.Font = savedFont
	}
	savedNotify, hasSavedNotify := loadBrowserNotify()
	a.settings.Notify = resolveBrowserNotify(shell.BrowserNotificationPermission(), savedNotify, hasSavedNotify)
	if prefs, lyricDetail, lyricSize, subOffsetMS, qualityMenu, vol, ok := decodeBrowserPlayerPrefs(loadBrowserPlayerPrefs()); ok {
		a.settings.AudioPreferences = prefs
		a.settings.LyricDetail = lyricDetail
		a.settings.LyricSize = lyricSize
		a.settings.SubtitleOffsetMS = subOffsetMS
		a.settings.QualityMenu = qualityMenu
		a.setPlayerVolume(vol)
	} else if atmos := defaultBrowserAtmos(os.Getenv("BROWSER_DEFAULT_ATMOS")); atmos != "" {
		a.settings.AudioPreferences.Stream.Atmos = atmos
	}
	a.settings.ReleaseDateFull = loadBrowserReleaseDateFull()
	a.settings.RecognizeAutoPlay = loadBrowserRecognizeAutoPlay()
	if a.opts.BrowserStandalone {
		a.dirs = mode.Dirs{
			Data:  "/amdl/data",
			Cache: "/amdl/cache",
			Music: "/amdl/music",
			Logs:  "/amdl/logs",
		}
		a.settings.Mode, a.settings.RemoteURL = mode.Standalone, ""
	} else {
		a.settings.Mode, a.settings.RemoteURL = mode.Remote, a.opts.Remote
	}
	a.settings.V24UpgradeDismissed = true
	a.settings.MarkReleaseWelcomeSeen(a.currentReleaseVersion())
}

// defaultBrowserAtmos validates the optional initial Dolby Atmos playback mode
// injected by a browser host (such as demo.amdl.dev) before the user saves any
// playback preferences in localStorage.
func defaultBrowserAtmos(raw string) string {
	switch v := strings.ToLower(strings.TrimSpace(raw)); v {
	case "ec3", "headphones", "speakers":
		return v
	default:
		return ""
	}
}

// resolveBrowserNotify reconciles the browser's HTML5 Notification permission
// with any user preference persisted in localStorage. Notifications remain off
// until permission is granted; once granted, notifications default on unless
// the user explicitly disabled them in Settings.
func resolveBrowserNotify(perm shell.NotifyPermission, saved bool, hasSaved bool) bool {
	if perm != shell.NotifyPermGranted {
		return false
	}
	if hasSaved {
		return saved
	}
	return true
}

// shouldPersistBrowserNotify reports whether a settings save represents an
// explicit user toggle of browser notifications while permission is granted.
// Saving unrelated settings (such as Theme) while browser permission is
// revoked or denied must not turn temporary permission loss into an explicit
// opt-out in localStorage.
func shouldPersistBrowserNotify(prevNotify, nextNotify bool, perm shell.NotifyPermission) bool {
	return nextNotify != prevNotify && perm == shell.NotifyPermGranted
}

func (a *App) handleBrowserNotificationPermissionChange(perm shell.NotifyPermission) {
	if a.demo != nil {
		return
	}
	a.post(func() {
		saved, hasSaved := loadBrowserNotify()
		want := resolveBrowserNotify(perm, saved, hasSaved)
		if want != a.settings.Notify {
			a.settings.Notify = want
			if a.view != nil {
				a.view.Settings = a.settings
			}
		}
		if a.view != nil {
			a.view.Sync()
		}
	})
}

// isWASMWelcomeSeen mirrors apps/console's version-locked banner dismissal:
// localStorage binds to the current browser, and matching the exact version
// string ensures upgrading AMDL shows the welcome screen again.
func isWASMWelcomeSeen(seenVersion, currentVersion string) bool {
	seen := strings.TrimSpace(seenVersion)
	current := strings.TrimSpace(currentVersion)
	return seen != "" && current != "" && seen == current
}

// shouldShowWASMWelcome reports whether a BrowserConsole session should open
// on the one-time WebAssembly console welcome screen for this browser and
// AMDL version.
func shouldShowWASMWelcome(browserConsole, demo bool, shots, seenVersion, currentVersion string) bool {
	if !browserConsole || demo || shots != "" {
		return false
	}
	return !isWASMWelcomeSeen(seenVersion, currentVersion)
}

// shouldShowBrowserFirstSetup reports whether a standalone browser session
// (either self-hosted or hosted demo.amdl.dev) should open on the first-run
// setup flow. Instances with a pre-filled wrapperUrl resolve straight to the
// ready summary card ("Open AMDL" + downloads folder), while instances without
// one land on Apple ID sign-in + downloads folder.
func shouldShowBrowserFirstSetup(browserStandalone, hasBrowserHost, demo bool, shots string, setupDone bool) bool {
	return browserStandalone && hasBrowserHost && !demo && shots == "" && !setupDone
}

// ResolveBrowserOptions applies browser-specific defaults to opts. In a
// js/wasm build:
//   - ?remote= in window.location.search points the app at a real backend
//     (with ?remote=/ or ?remote=same-origin resolving to the page's origin);
//   - AMDL_WASM_CONSOLE=1 (set by the /wasm/ host page) defaults to the
//     parent server root above /wasm/ (preserving reverse-proxy path prefixes)
//     and enables BrowserConsole mode;
//   - otherwise the browser build falls back to the in-memory demo.
func ResolveBrowserOptions(opts Options) Options {
	opts = resolveBrowserOptionsWithStandalone(opts, runtime.GOOS, browserRemoteURL, browserStandaloneBuilt, browserDemoRequested)
	if runtime.GOOS == "js" && !opts.Demo && !opts.BrowserStandalone && os.Getenv("AMDL_WASM_CONSOLE") == "1" {
		opts.BrowserConsole = true
	}
	return opts
}

func resolveBrowserOptions(opts Options, goos string, readRemote func() string) Options {
	return resolveBrowserOptionsWithStandalone(opts, goos, readRemote, false, nil)
}

func resolveBrowserOptionsWithStandalone(opts Options, goos string, readRemote func() string, standaloneBuilt bool, demoRequested func() bool) Options {
	if goos != "js" || opts.Demo || opts.Remote != "" {
		return opts
	}
	if readRemote != nil {
		if remote := strings.TrimSpace(readRemote()); remote != "" {
			opts.Remote = remote
			return opts
		}
	}
	if standaloneBuilt && (demoRequested == nil || !demoRequested()) {
		opts.BrowserStandalone = true
		return opts
	}
	opts.Demo = true
	return opts
}

// resolveBrowserTarget computes the backend base URL for a js/wasm page.
// When isConsole is true (hosted under /wasm/ with AMDL_WASM_CONSOLE=1), it
// locks strictly to the same-origin parent above /wasm/ and ignores any
// ?remote= query parameter so crafted links cannot divert credentials to a
// third-party host.
func resolveBrowserTarget(pageHref, rawQuery, pageOrigin string, isConsole bool) string {
	if isConsole {
		if base := resolveBrowserConsoleBase(pageHref); base != "" {
			return base
		}
		return strings.TrimRight(strings.TrimSpace(pageOrigin), "/")
	}
	return resolveBrowserRemote(rawQuery, pageOrigin)
}

// resolveBrowserConsoleBase derives the backend API root from a /wasm/ page
// URL (resolving "../" so reverse-proxy subpaths like https://host/amdl/wasm/
// map cleanly to https://host/amdl).
func resolveBrowserConsoleBase(pageHref string) string {
	u, err := url.Parse(strings.TrimSpace(pageHref))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	parent, err := u.Parse("../")
	if err != nil {
		return ""
	}
	p := strings.TrimRight(parent.EscapedPath(), "/")
	return parent.Scheme + "://" + parent.Host + p
}

// resolveBrowserRemote parses ?remote=<target> from a browser query string.
// "/", "same-origin", "origin", or any root-relative path resolves against
// pageOrigin so a local preview shell can reverse-proxy /api/v1 on the same
// origin without CORS.
func resolveBrowserRemote(rawQuery, pageOrigin string) string {
	rawQuery = strings.TrimPrefix(strings.TrimSpace(rawQuery), "?")
	if rawQuery == "" {
		return ""
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	remote := strings.TrimSpace(q.Get("remote"))
	if remote == "" {
		return ""
	}
	origin := strings.TrimRight(strings.TrimSpace(pageOrigin), "/")
	if remote == "/" || strings.EqualFold(remote, "same-origin") || strings.EqualFold(remote, "origin") {
		return origin
	}
	if strings.HasPrefix(remote, "/") {
		if origin == "" {
			return ""
		}
		return origin
	}
	return remote
}
