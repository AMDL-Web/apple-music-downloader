package app

import (
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/internal/updater"
)

const startupConnGrace = time.Second

func (a *App) canPersistShell() bool {
	return a.demo == nil && a.opts.Shots == "" && a.opts.Preview == ""
}

func (a *App) isTemporaryRemoteOverride() bool {
	if strings.TrimSpace(a.opts.Remote) == "" {
		return false
	}
	if runtime.GOOS == "js" {
		return !a.opts.BrowserConsole && !a.opts.BrowserStandalone
	}
	return true
}

func (a *App) currentShellScope() string {
	m := a.settings.Mode
	// Fresh native desktop installs default into Standalone inside
	// applyInitialScreen() right after initView(); resolve that effective
	// target early so shellcache and player persistence never write with an
	// empty scope while preserving Mode == "" for first-run OpenSetup("").
	if m == "" && !a.opts.BrowserConsole && a.canPersistShell() {
		m = mode.Standalone
	}
	return shellcache.ScopeKey(m, a.settings.RemoteURL, a.opts.BrowserConsole)
}

func (a *App) initShellCache() {
	if !a.canPersistShell() {
		return
	}
	a.shellCache = shellcache.Load(a.dirs.Data)
	if raw, err := shellcache.Marshal(a.shellCache, 0); err == nil {
		a.shellCacheSaved = string(raw)
	}
	a.shellScope = a.currentShellScope()
	if snap, ok := a.shellCache.GetScope(a.shellScope); ok && a.store != nil {
		a.store.HydrateShell(snap)
	}
	if a.store != nil {
		a.store.SetShellSnapshotSink(a.onShellSnapshotConfirmed)
	}
}

func (a *App) hydrateInitialUpdaterHint() {
	if !a.canPersistShell() || a.view == nil || a.opts.BrowserConsole || runtime.GOOS == "js" {
		return
	}
	if a.shellCache.Updater.ValidFor(a.view.AppVersion, a.settings.UpdateChannel, a.settings.SkippedVersion) {
		a.view.UpdaterHint = a.shellCache.Updater.Clone()
		return
	}
	// Drop stale hints from previous app versions, channels, or skipped releases.
	if a.shellCache.Updater != nil {
		a.shellCache.Updater = nil
		a.saveShellCache()
	}
}

func (a *App) onShellSnapshotConfirmed(snap shellcache.ScopeSnapshot) {
	if !a.canPersistShell() {
		return
	}
	scope := a.currentShellScope()
	if scope == "" {
		return
	}
	a.shellScope = scope
	a.shellCache.SetScope(scope, snap)
	a.saveShellCache()
}

func (a *App) syncUpdaterHint() {
	if !a.canPersistShell() || a.view == nil || a.updater == nil || a.opts.BrowserConsole || runtime.GOOS == "js" {
		return
	}
	u := a.updater
	curVer := strings.TrimSpace(u.Current)
	if curVer == "" {
		curVer = strings.TrimSpace(a.view.AppVersion)
	}
	channel := strings.TrimSpace(string(u.Prefs.Channel))
	if channel == "" {
		channel = strings.TrimSpace(a.settings.UpdateChannel)
	}
	skipped := strings.TrimSpace(u.Prefs.SkippedVersion)

	var next *shellcache.UpdaterHint
	keepExisting := false
	switch u.State {
	case updater.PhaseAvailable:
		if u.Available != nil && strings.TrimSpace(u.Available.Version) != "" &&
			(skipped == "" || !sameUpdateVersion(u.Available.Version, skipped)) {
			next = &shellcache.UpdaterHint{
				AppVersion: curVer,
				Channel:    channel,
				Version:    u.Available.Version,
				Level:      string(u.Available.EffectiveLevel()),
				Breaking:   u.IsBreakingUpdate(),
			}
		}
	case updater.PhaseUpToDate, updater.PhaseReadyToRestart:
		// Clear the cached hint once up-to-date or staged for restart.
		next = nil
	case updater.PhaseFailed, updater.PhaseIdle, updater.PhaseChecking, updater.PhaseDownloading:
		// Transient failures and in-flight checks keep the last valid hint,
		// while channel/skip/version changes still invalidate it.
		if a.shellCache.Updater.ValidFor(curVer, channel, skipped) {
			keepExisting = true
			next = a.shellCache.Updater.Clone()
		}
	}

	if sameUpdaterHint(a.shellCache.Updater, next) && sameUpdaterHint(a.view.UpdaterHint, next) {
		return
	}
	a.view.UpdaterHint = next.Clone()
	if !keepExisting || !sameUpdaterHint(a.shellCache.Updater, next) {
		a.shellCache.Updater = next.Clone()
		a.saveShellCache()
	}
}

func sameUpdaterHint(a, b *shellcache.UpdaterHint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameUpdateVersion(a, b string) bool {
	na := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a)), "v")
	nb := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(b)), "v")
	return na != "" && na == nb
}

func (a *App) saveShellCache() {
	if !a.canPersistShell() {
		return
	}
	raw, err := shellcache.Marshal(a.shellCache, 0)
	if err == nil && string(raw) == a.shellCacheSaved {
		return
	}
	if err := shellcache.Save(a.dirs.Data, a.shellCache); err != nil {
		if a.log != nil {
			a.log.Warn("shell state not saved", "error", err)
		}
		return
	}
	if err == nil {
		a.shellCacheSaved = string(raw)
	}
}

func (a *App) prewarmActiveWallpaper() {
	if a.view == nil || !a.canPersistShell() || runtime.GOOS == "js" {
		return
	}
	dark := mygo.Theme.IsDark()
	switch a.settings.Theme {
	case "dark":
		dark = true
	case "light":
		dark = false
	}
	if a.opts.Theme == "dark" {
		dark = true
	} else if a.opts.Theme == "light" {
		dark = false
	}
	a.view.PrewarmActiveWallpaper(dark)
}
