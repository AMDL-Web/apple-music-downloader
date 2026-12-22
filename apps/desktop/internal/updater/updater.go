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
	Prereleases    bool
	SkippedVersion string
}

// Release is a newer desktop version found by a check.
type Release struct {
	Version    string
	Notes      string
	Parsed     *ParsedReleaseNotes
	Date       time.Time
	ReleaseURL string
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
	// SetPrereleases toggles prereleases on the underlying updater.
	SetPrereleases func(bool)
	// Check asks the signed update feed for a newer version.
	Check func(ctx context.Context) (*Release, error)
	// CheckFallback checks GitHub Releases when Enabled is false on a
	// packaged release build (for instance a Linux .deb package).
	CheckFallback func(ctx context.Context, current string, prereleases bool) (*Release, error)
	// Relaunch restarts the application into the installed update.
	Relaunch func()
	// Now returns the current time.
	Now func() time.Time
	// Repo is the GitHub repository ("owner/name") used for release links.
	Repo string
	// GOOS is the operating system name, defaulting to runtime.GOOS.
	GOOS string
	// Demo disables network checks for demo and screenshot runs.
	Demo bool
	// Intervals for background checks.
	FirstDelay    time.Duration
	CheckInterval time.Duration
	RetryInterval time.Duration
}

const (
	defaultFirstDelay    = 10 * time.Second
	defaultCheckInterval = 24 * time.Hour
	defaultRetryInterval = time.Hour
	checkTimeout         = 30 * time.Second
)

// SystemDeps returns Deps backed by mygo.Updater and GitHub Releases.
func SystemDeps() Deps {
	tr := newUpdateTransport()
	hc := &http.Client{Transport: tr, Timeout: checkTimeout}
	mygo.Updater.SetSource(newGitHubUpdateSource(DefaultGitHubAPI, DefaultGitHubBase, DefaultRepo, runtime.GOOS, runtime.GOARCH, tr))
	return Deps{
		Enabled: mygo.Updater.Enabled,
		CurrentVersion: func() string {
			if v := strings.TrimSpace(mygo.App.Version()); v != "" && v != "0.0.0" {
				return v
			}
			return buildinfo.Get().Version
		},
		SetPrereleases: mygo.Updater.SetPrereleases,
		Check: func(ctx context.Context) (*Release, error) {
			up, err := mygo.Updater.Check(ctx)
			if err != nil || up == nil {
				return nil, err
			}
			notes := up.Notes
			relURL := ReleaseURL(DefaultRepo, up.Version)
			if strings.TrimSpace(notes) == "" {
				notesCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				body, htmlURL, ferr := FetchGitHubReleaseNotes(notesCtx, hc, DefaultGitHubAPI, DefaultRepo, up.Version)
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
			ver := strings.TrimPrefix(strings.TrimSpace(up.Version), "v")
			return &Release{
				Version:    ver,
				Notes:      notes,
				Parsed:     ParseReleaseNotes(ver, notes),
				Date:       up.Date,
				ReleaseURL: relURL,
				Install:    up.Install,
			}, nil
		},
		CheckFallback: func(ctx context.Context, current string, prereleases bool) (*Release, error) {
			return CheckGitHubRelease(ctx, hc, DefaultGitHubAPI, DefaultRepo, current, prereleases)
		},
		Relaunch: func() { mygo.App.Relaunch() },
		Now:      time.Now,
		Repo:     DefaultRepo,
		GOOS:     runtime.GOOS,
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
		SetPrereleases: func(bool) {},
		Relaunch:       func() {},
		Now:            time.Now,
		Repo:           DefaultRepo,
		GOOS:           runtime.GOOS,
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
	Installed          string
	Downloaded         int64
	Total              int64
	CheckedAt          time.Time
	CheckedSince       time.Time
	Err                string
	Manual             bool
	Prefs              Preferences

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
	if deps.Enabled == nil {
		deps.Enabled = func() bool { return false }
	}
	if deps.CurrentVersion == nil {
		deps.CurrentVersion = func() string { return "dev" }
	}
	if deps.SetPrereleases == nil {
		deps.SetPrereleases = func(bool) {}
	}
	if deps.Relaunch == nil {
		deps.Relaunch = func() {}
	}
	if deps.FirstDelay <= 0 {
		deps.FirstDelay = defaultFirstDelay
	}
	if deps.CheckInterval <= 0 {
		deps.CheckInterval = defaultCheckInterval
	}
	if deps.RetryInterval <= 0 {
		deps.RetryInterval = defaultRetryInterval
	}
	rawVer := strings.TrimSpace(deps.CurrentVersion())
	canInstall := !deps.Demo && deps.Enabled()
	return &Updater{
		post:       post,
		deps:       deps,
		Current:    DisplayVersion(rawVer),
		CanInstall: canInstall,
		Demo:       deps.Demo,
	}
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

// ReleaseURL returns the GitHub release page for the available update, or the
// repository's releases page when none is known.
func (u *Updater) ReleaseURL() string {
	if u.Available != nil {
		if u.Available.ReleaseURL != "" {
			return u.Available.ReleaseURL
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
	u.deps.SetPrereleases(u.Prefs.Prereleases)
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
// adjusts background scheduling immediately.
func (u *Updater) ApplyPreferences(p Preferences) {
	prev := u.Prefs
	u.Prefs = p
	if p.Prereleases != prev.Prereleases {
		u.deps.SetPrereleases(p.Prereleases)
		if u.State == PhaseUpToDate || u.State == PhaseAvailable || u.State == PhaseFailed {
			u.State = PhaseIdle
			u.Available = nil
			u.AutoInstallBlocked = false
			u.Err = ""
		}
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
	if !prev.AutoCheck {
		delay := u.deps.FirstDelay
		if autoChecked {
			delay = u.deps.CheckInterval
			if lastFail {
				delay = u.deps.RetryInterval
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
	u.beginCheck(true)
}

// Install downloads and installs the available update in place.
func (u *Updater) Install() {
	if u.State == PhaseDownloading || u.State == PhaseReadyToRestart {
		return
	}
	if !u.CanInstall || u.Available == nil || u.Available.Install == nil {
		return
	}
	u.beginInstall(u.Available)
}

// Cancel aborts an in-flight download and returns to PhaseAvailable.
func (u *Updater) Cancel() {
	if u.State != PhaseDownloading {
		return
	}
	u.mu.Lock()
	u.opGen++
	cancel := u.cancel
	u.cancel = nil
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	u.Downloaded, u.Total = 0, 0
	u.Err = ""
	if u.Available != nil {
		u.State = PhaseAvailable
	} else {
		u.State = PhaseIdle
	}
	u.syncAutoInstallBlocked()
	if u.Prefs.AutoCheck && u.CanCheck() {
		u.schedule(u.deps.CheckInterval)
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
				u.schedule(u.deps.CheckInterval)
				return
			}
			u.beginCheck(false)
		})
	})
	u.mu.Unlock()
}

func (u *Updater) beginCheck(manual bool) {
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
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
	pre := u.Prefs.Prereleases

	go func() {
		defer cancel()
		var (
			rel *Release
			err error
		)
		if canInstall {
			rel, err = u.deps.Check(ctx)
		} else {
			rel, err = u.deps.CheckFallback(ctx, current, pre)
		}
		u.deliver(gen, func() {
			u.finishCheck(manual, rel, err)
		})
	}()
}

func (u *Updater) finishCheck(manual bool, rel *Release, err error) {
	u.mu.Lock()
	u.cancel = nil
	if !manual {
		u.lastAutoFail = err != nil
	}
	u.mu.Unlock()

	if err != nil {
		if manual {
			u.State = PhaseFailed
			u.Err = formatUpdateError(err, stageCheck, u.Current, u.Prefs.Prereleases)
		}
		if u.Prefs.AutoCheck && u.CanCheck() {
			u.schedule(u.deps.RetryInterval)
		}
		return
	}

	u.CheckedAt = u.deps.Now()
	u.Err = ""

	if rel == nil {
		u.Available = nil
		u.AutoInstallBlocked = false
		u.State = PhaseUpToDate
		if u.Prefs.AutoCheck && u.CanCheck() {
			u.schedule(u.deps.CheckInterval)
		}
		return
	}

	// Normalize URL, version, and structured release notes.
	rel.Version = strings.TrimPrefix(strings.TrimSpace(rel.Version), "v")
	if rel.ReleaseURL == "" {
		rel.ReleaseURL = ReleaseURL(u.deps.Repo, rel.Version)
	}
	rel.Parsed = ParseReleaseNotes(rel.Version, rel.Notes)
	u.Available = rel

	manualOnly := rel.RequiresManualInstall()
	if !manual && u.isSkipped(rel.Version) {
		u.State = PhaseAvailable
		u.syncAutoInstallBlocked()
		if u.Prefs.AutoCheck && u.CanCheck() {
			u.schedule(u.deps.CheckInterval)
		}
		return
	}

	u.State = PhaseAvailable
	u.syncAutoInstallBlocked()
	// Breaking / manual-only updates override AutoDownload so users review
	// what changed and explicitly trigger installation.
	if !manual && u.Prefs.AutoDownload && u.CanInstall && rel.Install != nil && !manualOnly {
		u.beginInstall(rel)
		return
	}
	if u.Prefs.AutoCheck && u.CanCheck() {
		u.schedule(u.deps.CheckInterval)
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
						u.schedule(u.deps.CheckInterval)
					}
					return
				}
				u.State = PhaseFailed
				u.Err = formatUpdateError(err, stageInstall, u.Current, u.Prefs.Prereleases)
				if u.Prefs.AutoCheck && u.CanCheck() {
					u.schedule(u.deps.RetryInterval)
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
