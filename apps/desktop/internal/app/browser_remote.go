package app

import (
	"context"
	"errors"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/shell"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
)

const (
	// browserThemeKey is shared with the classic Web Console (/console/) so
	// switching between /console/ and /wasm/ preserves the chosen theme.
	browserThemeKey       = "amdl.theme"
	legacyWasmThemeKey    = "amdl:wasm:theme"
	legacyConsoleThemeKey = "amdl.console.theme"
)

var (
	// Keep precedence identical to apps/console/static/js/lib/prefs.js so both
	// consoles resolve legacy keys to the exact same theme on first read.
	browserThemeReadKeys = []string{
		browserThemeKey,
		legacyConsoleThemeKey,
		legacyWasmThemeKey,
	}
	errBrowserOffline = errors.New("browser offline")
)

func normalizeBrowserTheme(raw string) string {
	switch v := strings.TrimSpace(raw); v {
	case "system", "light", "dark":
		return v
	default:
		return ""
	}
}

func resolveBrowserTheme(getItem func(key string) (string, bool)) string {
	return resolveAndMigrateBrowserTheme(getItem, nil, nil)
}

// resolveAndMigrateBrowserTheme reads the unified browser theme key with
// deterministic legacy fallback, eagerly writing back to amdl.theme and
// removing retired legacy keys when a legacy key supplies the initial value.
func resolveAndMigrateBrowserTheme(
	getItem func(key string) (string, bool),
	setItem func(key, value string),
	removeItem func(key string),
) string {
	if getItem == nil {
		return ""
	}
	for i, k := range browserThemeReadKeys {
		if v, ok := getItem(k); ok {
			if norm := normalizeBrowserTheme(v); norm != "" {
				if i > 0 {
					persistBrowserTheme(norm, setItem, removeItem)
				}
				return norm
			}
		}
	}
	return ""
}

func persistBrowserTheme(theme string, setItem func(key, value string), removeItem func(key string)) {
	norm := normalizeBrowserTheme(theme)
	if norm != "" {
		if setItem != nil {
			setItem(browserThemeKey, norm)
		}
	} else if removeItem != nil {
		removeItem(browserThemeKey)
	}
	if removeItem != nil {
		removeItem(legacyWasmThemeKey)
		removeItem(legacyConsoleThemeKey)
	}
}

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
	a.settings.HideHomeLogo = loadBrowserHideHomeLogo()
	a.settings.HomeLogoStyle = loadBrowserHomeLogoStyle()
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
	a.watchBrowserConnectivity()
}

type browserProbeKind int

const (
	browserProbeNone browserProbeKind = iota
	browserProbeDown
	browserProbeUp
)

type browserProbeAction struct {
	kind        browserProbeKind
	client      *client.Client
	connGen     uint64
	dbEpoch     uint64
	seq         uint64
	connChanged time.Time
	lastLive    time.Time
	failSig     string
}

// browserConnState tracks UI-thread browser connectivity state, probe fencing,
// failure deduplication, and short-disconnect detection across ticks.
type browserConnState struct {
	observed          bool
	prevPhase         client.Phase
	lastConnChanged   time.Time
	lastConnGen       uint64
	lastDBEpoch       uint64
	probeSeq          uint64
	lastProbedFailSig string
}

var browserQueueTabs = []store.Tab{store.TabAll, store.TabDone, store.TabFailed}

// browserFailureFingerprint summarizes currently failed browser views along
// with their request timestamps/targets so healthy-SSE down-probes run once per
// distinct failure rather than repeating every poll interval.
func browserFailureFingerprint(s *store.Store) string {
	if s == nil {
		return ""
	}
	var b strings.Builder
	if s.Library.Open() && (s.Library.AppleStatus == store.SearchFailed || s.Library.AppleErr != "") {
		b.WriteString("lib|")
		b.WriteString(s.Library.AppleAccount)
		b.WriteByte('|')
		b.WriteString(s.Library.AppleKind)
		b.WriteByte('|')
		b.WriteString(s.Library.AppleErr)
		b.WriteByte('|')
		b.WriteString(strconv.FormatInt(s.Library.AppleReadSince.UnixNano(), 10))
		b.WriteByte(';')
	}
	if s.Search.Term != "" && s.Search.Status == store.SearchFailed {
		b.WriteString("search|")
		b.WriteString(s.Search.Region)
		b.WriteByte('|')
		b.WriteString(s.Search.Term)
		b.WriteByte('|')
		b.WriteString(s.Search.Err)
		b.WriteByte('|')
		b.WriteString(strconv.FormatInt(s.Search.Sent.UnixNano(), 10))
		b.WriteByte(';')
	}
	if s.Search.Artist.ID != "" && s.Search.Artist.Status == store.SearchFailed {
		b.WriteString("artist|")
		b.WriteString(s.Search.Artist.ID)
		b.WriteByte('|')
		b.WriteString(s.Search.Artist.Storefront)
		b.WriteByte('|')
		b.WriteString(s.Search.Artist.Include)
		b.WriteByte('|')
		b.WriteString(s.Search.Artist.Err)
		b.WriteByte(';')
	}
	if s.Search.Album.ID != "" && s.Search.Album.Status == store.SearchFailed {
		b.WriteString("album|")
		b.WriteString(s.Search.Album.ID)
		b.WriteByte('|')
		b.WriteString(s.Search.Album.Storefront)
		b.WriteByte('|')
		b.WriteString(s.Search.Album.Err)
		b.WriteByte(';')
	}
	for _, t := range browserQueueTabs {
		if tl := s.Queue.List(t); tl != nil && (tl.Status == store.SearchFailed || tl.Err != "") {
			b.WriteString("queue|")
			b.WriteString(strconv.Itoa(int(t)))
			b.WriteByte('|')
			b.WriteString(tl.Err)
			b.WriteByte(';')
		}
	}
	return b.String()
}

func hasFailedBrowserView(s *store.Store) bool {
	return browserFailureFingerprint(s) != ""
}

func retryFailedBrowserViews(s *store.Store) {
	if s == nil || s.Client() == nil {
		return
	}
	if s.Library.Open() && (s.Library.AppleStatus == store.SearchFailed || s.Library.AppleErr != "") {
		s.RetryAppleLibrary()
	}
	if s.Search.Term != "" && s.Search.Status == store.SearchFailed {
		s.RetrySearch()
	}
	if s.Search.Artist.ID != "" && s.Search.Artist.Status == store.SearchFailed {
		s.RetryArtist()
	}
	if s.Search.Album.ID != "" && s.Search.Album.Status == store.SearchFailed {
		s.RetryAlbum()
	}
	for _, t := range browserQueueTabs {
		if tl := s.Queue.List(t); tl != nil && (tl.Status == store.SearchFailed || tl.Err != "") {
			s.RetryQueue(t)
		}
	}
}

func executeBrowserOnlineProbe(ctx context.Context, c *client.Client) (*client.DownloadList, error) {
	if c == nil {
		return nil, errors.New("nil client")
	}
	if _, err := c.Health(ctx); err != nil {
		return nil, err
	}
	list, err := c.Downloads(ctx, client.ListQuery{Limit: client.SnapshotLimit})
	if err != nil {
		return nil, err
	}
	return &list, nil
}

// applyBrowserOffline maps browser offline signals to Store.Conn only in Remote
// mode; BrowserStandalone runs an in-process backend and must never be forced
// into a permanent Offline state by navigator.onLine.
func (a *App) applyBrowserOffline(st *browserConnState) {
	if a.demo != nil || a.store == nil || a.quitting || a.settings.Mode != mode.Remote {
		return
	}
	if st != nil {
		st.probeSeq++
		st.lastProbedFailSig = ""
	}
	if a.store.Conn.Phase != client.Offline {
		now := time.Now()
		a.store.Conn = client.ConnState{Phase: client.Offline, Err: errBrowserOffline}
		a.store.ConnChanged = now
		a.store.MarkDirty(store.DirtyConn)
	}
	if st != nil {
		st.observed = true
		st.prevPhase = a.store.Conn.Phase
		st.lastConnChanged = a.store.ConnChanged
		st.lastConnGen = a.store.ConnGen()
		st.lastDBEpoch = a.store.DBEpoch()
	}
}

// beginBrowserOnlineRecovery starts a non-destructive same-backend recovery
// probe so Search/Library/Queue state and active playback are preserved. Only
// an uninitialized Remote session with no client falls back to connect().
func (a *App) beginBrowserOnlineRecovery(st *browserConnState) browserProbeAction {
	if a.demo != nil || a.store == nil || a.quitting {
		return browserProbeAction{}
	}
	if a.settings.Mode != mode.Remote {
		retryFailedBrowserViews(a.store)
		return browserProbeAction{}
	}
	c := a.store.Client()
	if c == nil {
		a.connect()
		return browserProbeAction{}
	}
	var seq uint64
	if st != nil {
		st.probeSeq++
		st.lastProbedFailSig = ""
		seq = st.probeSeq
	}
	if a.store.Conn.Phase == client.Offline {
		now := time.Now()
		a.store.Conn = client.ConnState{Phase: client.Connecting}
		a.store.ConnChanged = now
		a.store.MarkDirty(store.DirtyConn)
	}
	if st != nil {
		st.observed = true
		st.prevPhase = a.store.Conn.Phase
		st.lastConnChanged = a.store.ConnChanged
		st.lastConnGen = a.store.ConnGen()
		st.lastDBEpoch = a.store.DBEpoch()
	}
	return browserProbeAction{
		kind:        browserProbeUp,
		client:      c,
		connGen:     a.store.ConnGen(),
		dbEpoch:     a.store.DBEpoch(),
		seq:         seq,
		connChanged: a.store.ConnChanged,
		lastLive:    a.store.LastLive,
	}
}

// finishBrowserOnlineRecovery commits a same-backend recovery result only if
// the client instance, connection generation, database epoch, probe sequence,
// and online state still match.
func (a *App) finishBrowserOnlineRecovery(
	st *browserConnState,
	act browserProbeAction,
	navOffline bool,
	list *client.DownloadList,
	err error,
) bool {
	if a.demo != nil || a.store == nil || a.quitting || a.settings.Mode != mode.Remote {
		return false
	}
	if act.client == nil || a.store.Client() != act.client || a.store.ConnGen() != act.connGen || a.store.DBEpoch() != act.dbEpoch {
		return false
	}
	if st != nil && act.seq != st.probeSeq {
		return false
	}
	if navOffline {
		a.applyBrowserOffline(st)
		return false
	}
	if err != nil || list == nil {
		if a.store.Conn.Phase != client.Live {
			now := time.Now()
			a.store.Conn = client.ConnState{Phase: client.Offline, Err: errBrowserOffline}
			a.store.ConnChanged = now
			a.store.MarkDirty(store.DirtyConn)
			if st != nil {
				st.observed = true
				st.prevPhase = client.Offline
				st.lastConnChanged = now
				st.lastConnGen = act.connGen
				st.lastDBEpoch = act.dbEpoch
			}
		}
		return false
	}
	a.store.ApplyRecoverySnapshot(*list)
	a.store.RecoverOnline()
	if st != nil {
		st.probeSeq++
		st.observed = true
		st.prevPhase = client.Live
		st.lastConnChanged = a.store.ConnChanged
		st.lastConnGen = act.connGen
		st.lastDBEpoch = a.store.DBEpoch()
		st.lastProbedFailSig = ""
	}
	retryFailedBrowserViews(a.store)
	a.store.RefreshAccounts()
	a.store.WatchAccounts()
	if a.store.Config.Values != nil || a.store.Config.Err != "" {
		a.store.WatchConfig()
	}
	return true
}

// finishBrowserDownProbe commits a live-view failure health check after fencing
// client identity, connection generation, database epoch, probe sequence, and
// ConnChanged / LastLive so a slow timeout cannot overwrite a newer SSE Live
// recovery or database reset.
func (a *App) finishBrowserDownProbe(
	st *browserConnState,
	act browserProbeAction,
	navOffline bool,
	err error,
) bool {
	if a.demo != nil || a.store == nil || a.quitting || a.settings.Mode != mode.Remote {
		return false
	}
	if act.client == nil || a.store.Client() != act.client || a.store.ConnGen() != act.connGen || a.store.DBEpoch() != act.dbEpoch {
		return false
	}
	if st != nil && act.seq != st.probeSeq {
		return false
	}
	if !act.connChanged.IsZero() && !a.store.ConnChanged.Equal(act.connChanged) {
		return false
	}
	if a.store.Conn.Phase == client.Live && !act.lastLive.IsZero() && a.store.LastLive.After(act.lastLive) {
		return false
	}
	if err == nil && !navOffline {
		if st != nil {
			st.lastProbedFailSig = act.failSig
		}
		return false
	}
	a.applyBrowserOffline(st)
	return true
}

// planBrowserConnTick reconciles Store.Conn transitions (including brief
// Connecting -> Live blips detected via ConnChanged), bumps probeSeq on any
// connection or database-epoch transition to invalidate in-flight probes, and
// decides whether a bounded up- or down-probe should run.
func (a *App) planBrowserConnTick(st *browserConnState, navOffline bool) browserProbeAction {
	if a.demo != nil || a.store == nil || a.quitting {
		return browserProbeAction{}
	}
	connGen := a.store.ConnGen()
	dbEpoch := a.store.DBEpoch()
	phase := a.store.Conn.Phase
	changed := a.store.ConnChanged
	if st != nil {
		if st.observed && (connGen != st.lastConnGen || dbEpoch != st.lastDBEpoch) {
			st.probeSeq++
			st.lastProbedFailSig = ""
			st.observed = false
		}
		transitioned := st.observed && (phase != st.prevPhase || !changed.Equal(st.lastConnChanged))
		reconnected := transitioned && phase == client.Live
		if transitioned {
			st.probeSeq++
		}
		st.observed = true
		st.prevPhase = phase
		st.lastConnChanged = changed
		st.lastConnGen = connGen
		st.lastDBEpoch = dbEpoch
		if phase != client.Live {
			st.lastProbedFailSig = ""
		}
		if reconnected {
			st.lastProbedFailSig = ""
			retryFailedBrowserViews(a.store)
		}
	}
	if a.settings.Mode != mode.Remote || navOffline {
		return browserProbeAction{}
	}
	c := a.store.Client()
	if c == nil {
		return browserProbeAction{}
	}
	var seq uint64
	if st != nil {
		seq = st.probeSeq
	}
	if phase == client.Offline && a.store.Conn.Err == errBrowserOffline {
		return browserProbeAction{
			kind:        browserProbeUp,
			client:      c,
			connGen:     connGen,
			dbEpoch:     dbEpoch,
			seq:         seq,
			connChanged: changed,
			lastLive:    a.store.LastLive,
		}
	}
	if phase == client.Live {
		if failSig := browserFailureFingerprint(a.store); failSig != "" && (st == nil || failSig != st.lastProbedFailSig) {
			return browserProbeAction{
				kind:        browserProbeDown,
				client:      c,
				connGen:     connGen,
				dbEpoch:     dbEpoch,
				seq:         seq,
				connChanged: changed,
				lastLive:    a.store.LastLive,
				failSig:     failSig,
			}
		}
	}
	return browserProbeAction{}
}

func (a *App) applyBrowserResume(st *browserConnState) browserProbeAction {
	if a.demo != nil || a.store == nil || a.quitting {
		return browserProbeAction{}
	}
	if a.settings.Mode == mode.Remote && a.store.Conn.Phase == client.Offline {
		return a.beginBrowserOnlineRecovery(st)
	}
	retryFailedBrowserViews(a.store)
	return browserProbeAction{}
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
