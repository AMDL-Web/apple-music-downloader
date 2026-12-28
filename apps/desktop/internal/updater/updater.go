// Package updater manages desktop application update checks, downloads,
// installation, and preferences. Signed in-place updates (Windows installer
// installs, Linux tarballs, writable macOS app bundles) run through
// mygo.Updater; read-only installs such as Debian packages fall back to
// checking GitHub Releases so users still learn about new versions and can
// open the release page.
//
// Exported fields of Updater belong to the UI thread; background work hands
// results back through post.
package updater

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
)

// Phase is where the updater stands.
type Phase int

const (
	PhaseIdle Phase = iota
	PhaseChecking
	PhaseUpToDate
	PhaseAvailable
	PhaseDownloading
	PhaseReadyToRestart
	PhaseFailed
)

// Preferences are the user's update choices, mirrored from mode.Settings.
type Preferences struct {
	AutoCheck      bool
	AutoDownload   bool
	Channel        Channel
	SkippedVersion string
}

// Release is a newer desktop version found by a check.
type Release struct {
	Version    string
	Notes      string
	Parsed     *ParsedReleaseNotes
	Date       time.Time
	ReleaseURL string
	// CommitURL links to the GitHub commit for Main builds (which have no
	// GitHub Release tag).
	CommitURL string
	// DownloadURL is the direct downloadable package URL for read-only
	// installations (such as a Linux .deb package or Main archive).
	DownloadURL string
	// Install downloads and applies the update in place; nil when the
	// running build cannot update itself (for example a .deb package).
	Install func(ctx context.Context, progress func(downloaded, total int64)) error
}

// ParsedNotes returns the structured release notes for r, parsing r.Notes on
// demand when r.Parsed has not been populated yet.
func (r *Release) ParsedNotes() *ParsedReleaseNotes {
	if r == nil {
		return nil
	}
	if r.Parsed == nil {
		r.Parsed = ParseReleaseNotes(r.Version, r.Notes)
	}
	return r.Parsed
}

// EffectiveLevel returns the highest impact tier of r.
func (r *Release) EffectiveLevel() ReleaseLevel {
	if r == nil {
		return LevelStandard
	}
	return r.ParsedNotes().Level
}

// RequiresManualInstall reports whether r disables automatic background
// installation (for example because it contains breaking changes).
func (r *Release) RequiresManualInstall() bool {
	if r == nil {
		return false
	}
	return r.ParsedNotes().RequiresManualInstall()
}

// Deps are the external capabilities Updater reaches through, replaced in
// tests.
type Deps struct {
	// Enabled reports whether mygo.Updater can self-update this installation.
	Enabled func() bool
	// CurrentVersion returns the running build's version string.
	CurrentVersion func() string
	// SetChannel selects the underlying update source/channel.
	SetChannel func(Channel)
	// Check asks the signed update feed for a newer version on channel.
	Check func(ctx context.Context, channel Channel) (*Release, error)
	// CheckFallback checks for newer versions when Enabled is false on a
	// packaged release build (for instance a Linux .deb package).
	CheckFallback func(ctx context.Context, current string, channel Channel) (*Release, error)
	// Relaunch restarts the application into the installed update.
	Relaunch func()
	// Now returns the current time.
	Now func() time.Time
	// Repo is the GitHub repository ("owner/name") used for release/commit links.
	Repo string
	// GOOS and GOARCH identify the running target, defaulting to runtime.
	GOOS   string
	GOARCH string
	// Demo disables network checks for demo and screenshot runs.
	Demo bool
	// Intervals for background checks. When CheckInterval is 0, per-channel
	// defaults (15m Main / 30m RC / 120m Stable) are used.
	FirstDelay    time.Duration
	CheckInterval time.Duration
	RetryInterval time.Duration
}

const (
	defaultFirstDelay    = 10 * time.Second
	defaultRetryInterval = time.Hour
	checkTimeout         = 30 * time.Second
)

// SystemDeps returns Deps backed by mygo.Updater, GitHub Releases, and the
// signed Main update feed.
func SystemDeps() Deps {
	tr := newUpdateTransport()
	hc := &http.Client{Transport: tr, Timeout: checkTimeout}
	ghSrc := newGitHubUpdateSource(DefaultGitHubAPI, DefaultGitHubBase, DefaultRepo, runtime.GOOS, runtime.GOARCH, tr)
	mainSrc := newMainUpdateSource(DefaultMainFeedBase, runtime.GOOS, runtime.GOARCH, tr)
	setChannel := func(ch Channel) {
		eff := NormalizeChannelForTarget(ch, runtime.GOOS, runtime.GOARCH)
		switch eff {
		case ChannelMain:
			mygo.Updater.SetSource(mainSrc)
			mygo.Updater.SetPrereleases(true)
		case ChannelRC:
			mygo.Updater.SetSource(ghSrc)
			mygo.Updater.SetPrereleases(true)
		default:
			mygo.Updater.SetSource(ghSrc)
			mygo.Updater.SetPrereleases(false)
		}
	}
	setChannel(ChannelStable)
	return Deps{
		Enabled: mygo.Updater.Enabled,
		CurrentVersion: func() string {
			if v := strings.TrimSpace(mygo.App.Version()); v != "" && v != "0.0.0" {
				return v
			}
			return buildinfo.Get().Version
		},
		SetChannel: setChannel,
		Check: func(ctx context.Context, _ Channel) (*Release, error) {
			// Only the UI thread sets MyGo's process-wide source. A cancelled
			// worker may start late and must never restore an old channel.
			up, err := mygo.Updater.Check(ctx)
			if err != nil || up == nil {
				return nil, err
			}
			ver := strings.TrimPrefix(strings.TrimSpace(up.Version), "v")
			notes := up.Notes
			var relURL, commitURL string
			if commit, ok := ParseMainVersion(ver); ok {
				commitURL = CommitURL(DefaultRepo, commit)
			} else {
				relURL = ReleaseURL(DefaultRepo, ver)
				if strings.TrimSpace(notes) == "" {
					notesCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
					body, htmlURL, ferr := FetchGitHubReleaseNotes(notesCtx, hc, DefaultGitHubAPI, DefaultRepo, ver)
					cancel()
					if ferr == nil {
						if strings.TrimSpace(body) != "" {
							notes = body
						}
						if htmlURL != "" {
							relURL = htmlURL
						}
					}
				}
			}
			return &Release{
				Version:    ver,
				Notes:      notes,
				Parsed:     ParseReleaseNotes(ver, notes),
				Date:       up.Date,
				ReleaseURL: relURL,
				CommitURL:  commitURL,
				Install:    up.Install,
			}, nil
		},
		CheckFallback: func(ctx context.Context, current string, ch Channel) (*Release, error) {
			eff := NormalizeChannelForTarget(ch, runtime.GOOS, runtime.GOARCH)
			if eff == ChannelMain {
				return CheckMainManifestForTarget(ctx, hc, DefaultMainFeedBase, DefaultGitHubAPI, DefaultRepo, current, runtime.GOOS, runtime.GOARCH)
			}
			return CheckGitHubReleaseForTarget(ctx, hc, DefaultGitHubAPI, DefaultRepo, current, eff == ChannelRC, runtime.GOOS, runtime.GOARCH)
		},
		Relaunch: func() { mygo.App.Relaunch() },
		Now:      time.Now,
		Repo:     DefaultRepo,
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
	}
}

// DemoDeps returns inert Deps for browser demo and screenshot runs: no
// network checks run, and the current version shows cleanly.
func DemoDeps(version string) Deps {
	if version == "" {
		version = buildinfo.Get().Version
	}
	return Deps{
		Enabled:        func() bool { return false },
		CurrentVersion: func() string { return version },
		SetChannel:     func(Channel) {},
		Relaunch:       func() {},
		Now:            time.Now,
		Repo:           DefaultRepo,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		Demo:           true,
	}
}

// Updater coordinates automatic and manual desktop updates.
type Updater struct {
	post func(func())
	deps Deps

	// UI-thread state.
	State              Phase
	Current            string
	CanInstall         bool
	Demo               bool
	Available          *Release
	AutoInstallBlocked bool
	TargetVersion      string
	Installed          string
	Downloaded         int64
	Total              int64
	CheckedAt          time.Time
	CheckedSince       time.Time
	Err                string
	Manual             bool
	Prefs              Preferences
	retryInstall       bool // meaningful only in PhaseFailed

	mu           sync.Mutex
	closed       bool
	started      bool
	timer        *time.Timer
	cancel       context.CancelFunc
	opGen        int
	autoChecked  bool
	lastAutoFail bool
}

// New creates an Updater whose background updates deliver via post.
func New(post func(func()), deps Deps) *Updater {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Repo == "" {
		deps.Repo = DefaultRepo
	}
	if deps.GOOS == "" {
		deps.GOOS = runtime.GOOS
	}
	if deps.GOARCH == "" {
		deps.GOARCH = runtime.GOARCH
	}
	if deps.Enabled == nil {
		deps.Enabled = func() bool { return false }
	}
	if deps.CurrentVersion == nil {
		deps.CurrentVersion = func() string { return "dev" }
	}
	if deps.SetChannel == nil {
		deps.SetChannel = func(Channel) {}
	}
	if deps.Relaunch == nil {
		deps.Relaunch = func() {}
	}
	if deps.FirstDelay <= 0 {
		deps.FirstDelay = defaultFirstDelay
	}
	rawVer := strings.TrimSpace(deps.CurrentVersion())
	canInstall := !deps.Demo && deps.Enabled()
	return &Updater{
		post:       post,
		deps:       deps,
		Current:    DisplayVersion(rawVer),
		CanInstall: canInstall,
		Demo:       deps.Demo,
		Prefs:      Preferences{Channel: ChannelStable},
	}
}

// SupportsMain reports whether the running platform supports the Main channel.
func (u *Updater) SupportsMain() bool {
	if u == nil {
		return SupportsMainTarget(runtime.GOOS, runtime.GOARCH)
	}
	return SupportsMainTarget(u.deps.GOOS, u.deps.GOARCH)
}

// Channel returns the effective subscribed update channel for this platform.
func (u *Updater) Channel() Channel {
	if u == nil {
		return ChannelStable
	}
	return NormalizeChannelForTarget(u.Prefs.Channel, u.deps.GOOS, u.deps.GOARCH)
}

// CanSwitchChannel reports whether switching update channels is currently safe.
// Switching is disallowed while an update is downloading or already installed
// and waiting for a restart.
func (u *Updater) CanSwitchChannel() bool {
	if u == nil {
		return true
	}
	return u.State != PhaseDownloading && u.State != PhaseReadyToRestart
}

// CurrentCommitURL returns the GitHub commit URL for the running Main build,
// or "" when the running build is not a Main build.
func (u *Updater) CurrentCommitURL() string {
	if u == nil {
		return ""
	}
	if commit, ok := ParseMainVersion(u.Current); ok {
		return CommitURL(u.deps.Repo, commit)
	}
	return ""
}

// WaitingForChannel reports whether the running build is newer than (or from a
// faster stream than) the currently subscribed channel and must wait for a
// newer release because MyGo never downgrades automatically.
func (u *Updater) WaitingForChannel() bool {
	if u == nil || u.Demo || u.IsDev() {
		return false
	}
	if u.State != PhaseIdle && u.State != PhaseUpToDate {
		return false
	}
	sub := u.Channel()
	if run := VersionChannel(u.Current); run != "" && channelRank(run) > channelRank(sub) {
		return true
	}
	return u.State == PhaseUpToDate && u.TargetVersion != "" && CompareVersions(u.TargetVersion, u.Current) < 0
}

func (u *Updater) checkInterval() time.Duration {
	if u.deps.CheckInterval > 0 {
		return u.deps.CheckInterval
	}
	return CheckIntervalForChannel(u.Channel())
}

func (u *Updater) retryInterval() time.Duration {
	if u.deps.RetryInterval > 0 {
		return u.deps.RetryInterval
	}
	return min(CheckIntervalForChannel(u.Channel()), defaultRetryInterval)
}

// IsDev reports whether the running build is a development build.
func (u *Updater) IsDev() bool {
	return IsDevVersion(u.Current)
}

// CanCheck reports whether this build can query for newer releases (either
// through mygo.Updater or through the read-only GitHub Releases fallback).
func (u *Updater) CanCheck() bool {
	if u.Demo {
		return false
	}
	if u.CanInstall {
		return u.deps.Check != nil
	}
	return !u.IsDev() && u.deps.CheckFallback != nil
}

// ReleaseURL returns the GitHub release page for the available update, the
// commit page for Main builds, or the repository's releases page when none is
// known.
func (u *Updater) ReleaseURL() string {
	if u.Available != nil {
		if u.Available.ReleaseURL != "" {
			return u.Available.ReleaseURL
		}
		if u.Available.CommitURL != "" {
			return u.Available.CommitURL
		}
		return ReleaseURL(u.deps.Repo, u.Available.Version)
	}
	return ReleaseURL(u.deps.Repo, "")
}

// HasPrompt reports whether the UI should highlight an available or installed
// update (for example in the sidebar or Settings navigation).
func (u *Updater) HasPrompt() bool {
	if u.State == PhaseReadyToRestart {
		return true
	}
	return u.State == PhaseAvailable && u.Available != nil && !u.isSkipped(u.Available.Version)
}

// ReleaseLevel returns the impact level of the currently available release.
func (u *Updater) ReleaseLevel() ReleaseLevel {
	if u == nil || u.Available == nil {
		return LevelStandard
	}
	return u.Available.EffectiveLevel()
}

// IsBreakingUpdate reports whether an unskipped breaking update is awaiting
// user review and manual installation.
func (u *Updater) IsBreakingUpdate() bool {
	if u == nil || u.State != PhaseAvailable || u.Available == nil || u.isSkipped(u.Available.Version) {
		return false
	}
	return u.Available.EffectiveLevel() == LevelBreaking
}

// RequiresManualInstall reports whether the available update overrides
// AutoDownload and requires explicit user installation.
func (u *Updater) RequiresManualInstall() bool {
	if u == nil || u.State != PhaseAvailable || u.Available == nil {
		return false
	}
	return u.Available.RequiresManualInstall()
}

func (u *Updater) isSkipped(ver string) bool {
	s := strings.TrimPrefix(strings.TrimSpace(u.Prefs.SkippedVersion), "v")
	v := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	return s != "" && v != "" && s == v
}

// Start begins background update checks when AutoCheck is enabled.
func (u *Updater) Start() {
	u.mu.Lock()
	if u.closed || u.started {
		u.mu.Unlock()
		return
	}
	u.started = true
	u.mu.Unlock()
	u.deps.SetChannel(u.Channel())
	if u.Prefs.AutoCheck && u.CanCheck() {
		u.schedule(u.deps.FirstDelay)
	}
}

// Close cancels any in-flight check or download and stops background timers.
func (u *Updater) Close() {
	u.mu.Lock()
	u.closed = true
	u.opGen++
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
	cancel := u.cancel
	u.cancel = nil
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ApplyPreferences updates the user's preferences on the UI thread and
// adjusts background scheduling immediately. Channel switches are ignored while
// an update is downloading or already installed and waiting for a restart.
func (u *Updater) ApplyPreferences(p Preferences) {
	prev := u.Prefs
	prevCh := u.Channel()
	nextCh := NormalizeChannelForTarget(p.Channel, u.deps.GOOS, u.deps.GOARCH)
	if !u.CanSwitchChannel() && nextCh != prevCh {
		nextCh = prevCh
	}
	p.Channel = nextCh
	u.Prefs = p
	channelChanged := nextCh != prevCh
	if channelChanged {
		// Cancel any in-flight check and invalidate its generation so stale
		// responses from the previous channel can never overwrite state.
		u.mu.Lock()
		u.opGen++
		cancel := u.cancel
		u.cancel = nil
		u.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		u.deps.SetChannel(nextCh)
		u.State = PhaseIdle
		u.Available = nil
		u.AutoInstallBlocked = false
		u.TargetVersion = ""
		u.Err = ""
		u.CheckedAt = time.Time{}
	}
	u.syncAutoInstallBlocked()
	u.mu.Lock()
	started := u.started && !u.closed
	autoChecked := u.autoChecked
	lastFail := u.lastAutoFail
	u.mu.Unlock()
	if !started {
		return
	}
	if !p.AutoCheck || !u.CanCheck() {
		u.stopTimer()
		return
	}
	if channelChanged {
		u.schedule(u.checkInterval())
		return
	}
	if !prev.AutoCheck {
		delay := u.deps.FirstDelay
		if autoChecked {
			delay = u.checkInterval()
			if lastFail {
				delay = u.retryInterval()
			}
		}
		u.schedule(delay)
	}
}

// CheckNow triggers a user-initiated check for updates. It shows updates even
// if the user previously skipped that version.
func (u *Updater) CheckNow() {
	if u.State == PhaseChecking || u.State == PhaseDownloading || u.State == PhaseReadyToRestart {
		return
	}
	u.retryInstall = false
	if u.Demo {
		u.State = PhaseFailed
		u.Err = locales.UpdaterErrDemoUnavailable()
		return
	}
	if !u.CanCheck() {
		u.State = PhaseFailed
		if u.IsDev() {
			u.Err = locales.UpdaterErrDevUnavailable()
		} else {
			u.Err = locales.UpdaterErrNotConfigured()
		}
		return
	}
	u.beginCheck(checkManual)
}

// Install rechecks the selected channel before using a signed installer.
// The prompt may have been open across several releases.
func (u *Updater) Install() {
	if u.State != PhaseAvailable {
		return
	}
	if !u.CanInstall || !u.CanCheck() || u.Available == nil || u.Available.Install == nil {
		return
	}
	u.beginCheck(checkForInstall)
}

// Retry repeats the failed action. A menu check can leave an earlier offer
// visible, so the presence of an installer does not imply consent to use it.
func (u *Updater) Retry() {
	if u.State != PhaseFailed {
		return
	}
	if u.retryInstall {
		u.beginCheck(checkForInstall)
	} else {
		u.CheckNow()
	}
}

// Cancel requests cancellation. Keep switching and retries locked until the
// installer acknowledges it. It may already have replaced the application and
// posted a successful result, in which case we must still prompt for restart.
func (u *Updater) Cancel() {
	checking := u.State == PhaseChecking && u.Available != nil
	if !checking && u.State != PhaseDownloading {
		return
	}
	u.mu.Lock()
	cancel := u.cancel
	if checking {
		// A check cannot have committed an install. Discard even a result
		// already queued on the UI thread before it can start the download.
		u.opGen++
		u.cancel = nil
	}
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if checking {
		u.State = PhaseAvailable
		u.syncAutoInstallBlocked()
	}
}

// Restart relaunches the app into the installed update.
func (u *Updater) Restart() {
	if u.State != PhaseReadyToRestart {
		return
	}
	u.deps.Relaunch()
}

func (u *Updater) stopTimer() {
	u.mu.Lock()
	if u.timer != nil {
		u.timer.Stop()
		u.timer = nil
	}
	u.mu.Unlock()
}

func (u *Updater) schedule(d time.Duration) {
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return
	}
	if u.timer != nil {
		u.timer.Stop()
	}
	u.timer = time.AfterFunc(d, func() {
		u.postIfOpen(func() {
			if !u.Prefs.AutoCheck || !u.CanCheck() {
				return
			}
			if u.State == PhaseChecking || u.State == PhaseDownloading || u.State == PhaseReadyToRestart {
				u.schedule(u.checkInterval())
				return
			}
			u.beginCheck(checkAutomatic)
		})
	})
	u.mu.Unlock()
}

type checkKind int

const (
	checkAutomatic checkKind = iota
	checkManual
	checkForInstall
)

func (u *Updater) beginCheck(kind checkKind) {
	manual := kind != checkAutomatic
	slot := &feedVersionSlot{}
	ctx, cancel := context.WithTimeout(withFeedVersionSlot(context.Background(), slot), checkTimeout)
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		cancel()
		return
	}
	u.opGen++
	gen := u.opGen
	prevCancel := u.cancel
	u.cancel = cancel
	if !manual {
		u.autoChecked = true
	}
	u.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	u.Manual = manual
	u.Err = ""
	u.CheckedSince = u.deps.Now()
	if manual {
		u.State = PhaseChecking
	}

	canInstall := u.CanInstall
	current := u.Current
	ch := u.Channel()

	go func() {
		defer cancel()
		var (
			rel *Release
			err error
		)
		if canInstall {
			rel, err = u.deps.Check(ctx, ch)
		} else {
			rel, err = u.deps.CheckFallback(ctx, current, ch)
		}
		targetVer := slot.get()
		u.deliver(gen, func() {
			u.finishCheck(kind, ch, rel, targetVer, err)
		})
	}()
}

func (u *Updater) finishCheck(kind checkKind, ch Channel, rel *Release, targetVer string, err error) {
	manual := kind != checkAutomatic
	u.mu.Lock()
	u.cancel = nil
	if !manual {
		u.lastAutoFail = err != nil
	}
	u.mu.Unlock()

	if err != nil {
		if manual {
			u.State = PhaseFailed
			u.retryInstall = kind == checkForInstall
			u.Err = formatUpdateError(err, stageCheck, u.Current, ch)
		}
		if u.Prefs.AutoCheck && u.CanCheck() {
			u.schedule(u.retryInterval())
		}
		return
	}

	u.CheckedAt = u.deps.Now()
	u.Err = ""
	u.TargetVersion = targetVer

	if rel == nil {
		u.Available = nil
		u.AutoInstallBlocked = false
		u.State = PhaseUpToDate
		if u.Prefs.AutoCheck && u.CanCheck() {
			u.schedule(u.checkInterval())
		}
		return
	}

	// Normalize URL, version, and structured release notes.
	rel.Version = strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")
	if commit, ok := ParseMainVersion(rel.Version); ok {
		if rel.CommitURL == "" {
			rel.CommitURL = CommitURL(u.deps.Repo, commit)
		}
		if strings.Contains(rel.ReleaseURL, "/releases/tag/") {
			rel.ReleaseURL = ""
		}
	} else if rel.ReleaseURL == "" {
		rel.ReleaseURL = ReleaseURL(u.deps.Repo, rel.Version)
	}
	rel.Parsed = ParseReleaseNotes(rel.Version, rel.Notes)
	u.TargetVersion = rel.Version
	previous := u.Available
	u.Available = rel
	u.State = PhaseAvailable
	u.syncAutoInstallBlocked()

	install := false
	switch kind {
	case checkAutomatic:
		install = u.Prefs.AutoDownload && !u.isSkipped(rel.Version) && !rel.RequiresManualInstall()
	case checkForInstall:
		// Explicit consent to a skipped or manual-only release applies only
		// to the version the user reviewed. Never silently step backwards.
		if rel.Version == previous.Version {
			install = !rel.RequiresManualInstall() || previous.RequiresManualInstall()
		} else {
			install = CompareVersions(rel.Version, previous.Version) > 0 &&
				!u.isSkipped(rel.Version) && !rel.RequiresManualInstall()
		}
	}
	if install && u.CanInstall && rel.Install != nil {
		u.beginInstall(rel)
		return
	}
	if u.Prefs.AutoCheck && u.CanCheck() {
		u.schedule(u.checkInterval())
	}
}

func (u *Updater) syncAutoInstallBlocked() {
	u.AutoInstallBlocked = u.State == PhaseAvailable &&
		u.Available != nil &&
		u.CanInstall &&
		u.Prefs.AutoDownload &&
		u.Available.RequiresManualInstall()
}

func (u *Updater) beginInstall(rel *Release) {
	ctx, cancel := context.WithCancel(context.Background())
	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		cancel()
		return
	}
	u.opGen++
	gen := u.opGen
	prevCancel := u.cancel
	u.cancel = cancel
	u.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	u.State = PhaseDownloading
	u.AutoInstallBlocked = false
	u.Downloaded, u.Total = 0, 0
	u.Err = ""
	u.stopTimer()

	var lastProgress time.Time
	go func() {
		defer cancel()
		err := rel.Install(ctx, func(downloaded, total int64) {
			now := u.deps.Now()
			if total > 0 && downloaded < total && !lastProgress.IsZero() && now.Sub(lastProgress) < 60*time.Millisecond {
				return
			}
			lastProgress = now
			u.deliver(gen, func() {
				if u.State == PhaseDownloading {
					u.Downloaded, u.Total = downloaded, total
				}
			})
		})
		u.deliver(gen, func() {
			u.mu.Lock()
			u.cancel = nil
			u.mu.Unlock()
			if err != nil {
				if errors.Is(err, context.Canceled) {
					u.Downloaded, u.Total = 0, 0
					u.State = PhaseAvailable
					u.syncAutoInstallBlocked()
					if u.Prefs.AutoCheck && u.CanCheck() {
						u.schedule(u.checkInterval())
					}
					return
				}
				u.State = PhaseFailed
				u.retryInstall = true
				u.Err = formatUpdateError(err, stageInstall, u.Current, u.Channel())
				if u.Prefs.AutoCheck && u.CanCheck() {
					u.schedule(u.retryInterval())
				}
				return
			}
			u.Downloaded, u.Total = 0, 0
			u.Installed = rel.Version
			u.Err = ""
			u.State = PhaseReadyToRestart
		})
	}()
}

func (u *Updater) postIfOpen(fn func()) {
	u.mu.Lock()
	closed := u.closed
	u.mu.Unlock()
	if closed {
		return
	}
	u.post(func() {
		u.mu.Lock()
		stillClosed := u.closed
		u.mu.Unlock()
		if !stillClosed {
			fn()
		}
	})
}

func (u *Updater) deliver(gen int, fn func()) {
	u.mu.Lock()
	stale := u.closed || u.opGen != gen
	u.mu.Unlock()
	if stale {
		return
	}
	u.post(func() {
		u.mu.Lock()
		stillStale := u.closed || u.opGen != gen
		u.mu.Unlock()
		if !stillStale {
			fn()
		}
	})
}
