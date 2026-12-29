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
	"log"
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

// Prepared holds verified files that have not replaced the running application.
type Prepared interface {
	Commit() error
	Discard() error
}

// Release is a desktop version found by a check.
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
	// Prepare downloads and verifies the update. It is nil when the
	// running build cannot update itself (for example a .deb package).
	Prepare func(ctx context.Context, progress func(downloaded, total int64)) (Prepared, error)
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
	// Probe checks a different channel against the running build without
	// changing the subscription or disturbing a pending download.
	Probe func(ctx context.Context, current string, channel Channel) (*Release, error)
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

type systemDepsConfig struct {
	transport      http.RoundTripper
	channelsURL    string
	mainFeedBase   string
	githubAPI      string
	githubBase     string
	repo           string
	goos           string
	goarch         string
	now            func() time.Time
	enabled        func() bool
	currentVersion func() string
	buildInfo      func() buildinfo.Info
	setSource      func(mygo.UpdateSource, bool)
	checkSource    func(ctx context.Context, src mygo.UpdateSource, pre bool, accept func(string) (bool, error)) (*mygo.Update, error)
	relaunch       func()
}

// SystemDeps returns Deps backed by amdl.dev's unified channels index,
// mygo.Updater, GitHub Releases web endpoints, and the signed Main update feed.
func SystemDeps() Deps {
	return newSystemDeps(systemDepsConfig{})
}

func newSystemDeps(cfg systemDepsConfig) Deps {
	tr := cfg.transport
	if tr == nil {
		tr = newUpdateTransport()
	}
	if cfg.channelsURL == "" {
		cfg.channelsURL = DefaultChannelsIndexURL
	}
	if cfg.mainFeedBase == "" {
		cfg.mainFeedBase = DefaultMainFeedBase
	}
	if cfg.githubAPI == "" {
		cfg.githubAPI = DefaultGitHubAPI
	}
	if cfg.githubBase == "" {
		cfg.githubBase = DefaultGitHubBase
	}
	if cfg.repo == "" {
		cfg.repo = DefaultRepo
	}
	if cfg.goos == "" {
		cfg.goos = runtime.GOOS
	}
	if cfg.goarch == "" {
		cfg.goarch = runtime.GOARCH
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.enabled == nil {
		cfg.enabled = mygo.Updater.Enabled
	}
	if cfg.buildInfo == nil {
		cfg.buildInfo = buildinfo.Get
	}
	if cfg.currentVersion == nil {
		cfg.currentVersion = func() string {
			if v := strings.TrimSpace(mygo.App.Version()); v != "" && v != "0.0.0" {
				return v
			}
			return cfg.buildInfo().Version
		}
	}
	if cfg.setSource == nil {
		cfg.setSource = func(src mygo.UpdateSource, pre bool) {
			mygo.Updater.SetSource(src)
			mygo.Updater.SetPrereleases(pre)
		}
	}
	if cfg.checkSource == nil {
		cfg.checkSource = mygo.Updater.CheckSource
	}
	if cfg.relaunch == nil {
		cfg.relaunch = func() { mygo.App.Relaunch() }
	}

	hc := &http.Client{Transport: tr, Timeout: checkTimeout}
	ghSrc := newGitHubUpdateSource(cfg.githubAPI, cfg.githubBase, cfg.repo, cfg.goos, cfg.goarch, tr)
	mainSrc := newMainUpdateSource(cfg.mainFeedBase, cfg.goos, cfg.goarch, tr)
	channelsClient := newChannelsIndexClient(hc, cfg.channelsURL, cfg.now)
	compareCache := newGitHubCompareCache(cfg.now)

	setChannel := func(ch Channel) {
		eff := NormalizeChannelForTarget(ch, cfg.goos, cfg.goarch)
		switch eff {
		case ChannelMain:
			cfg.setSource(mainSrc, true)
		case ChannelRC:
			cfg.setSource(ghSrc, true)
		default:
			cfg.setSource(ghSrc, false)
		}
	}
	setChannel(ChannelStable)

	// A probe must not change the process-wide source. Its result carries
	// the exact source and manifest used for the subsequent download.
	check := func(ctx context.Context, current string, ch Channel, switching bool) (*Release, error) {
		// Ensure manifest peeking always has a metadata slot even on Probe calls.
		if _, ok := ctx.Value(feedVersionKey{}).(*feedVersionSlot); !ok {
			ctx = withFeedVersionSlot(ctx, &feedVersionSlot{})
		}

		var (
			idx   *channelsIndex
			entry *channelFeedEntry
		)
		if fetched, err := channelsClient.Get(ctx, !switching); err == nil && fetched != nil {
			idx = fetched
			entry = selectChannelEntry(idx, cfg.goos, cfg.goarch, ch, switching && ch == ChannelRC)
		}

		curID := resolveCurrentIdentity(current, cfg.buildInfo(), idx)
		sameVersion := false
		eligible := func(version string) (bool, error) {
			if DisplayVersion(version) == DisplayVersion(current) {
				sameVersion = true
				return false, nil
			}
			_, mCommit, mRev := readFeedMeta(ctx)
			tgtID := resolveTargetIdentity(version, entry, mCommit, mRev, idx)
			if decided, err := compareBuildIdentities(curID, tgtID); decided {
				return err == nil, err
			}
			if err := compareCache.Compare(ctx, hc, cfg.githubAPI, cfg.repo, current, version); err != nil {
				return false, err
			}
			return true, nil
		}

		// Fast path: when channels.json already tells us this channel is on
		// the exact running build or strictly behind it, decide locally with
		// zero manifest downloads and zero GitHub API calls.
		if entry != nil && entry.Version != "" {
			recordFeedMeta(ctx, entry.Version, entry.Commit, entry.Revision)
			if DisplayVersion(entry.Version) == DisplayVersion(current) {
				return nil, nil
			}
			tgtID := resolveTargetIdentity(entry.Version, entry, "", 0, idx)
			if decided, err := compareBuildIdentities(curID, tgtID); decided && err != nil {
				return nil, err
			}
		}

		if !cfg.enabled() {
			if entry != nil && entry.Version != "" {
				if ok, err := eligible(entry.Version); !ok {
					return nil, err
				}
				dt, _ := time.Parse(time.RFC3339, strings.TrimSpace(entry.Date))
				rel := &Release{
					Version: strings.TrimPrefix(strings.TrimSpace(entry.Version), "v"),
					Date:    dt,
				}
				if isTrustedChannelURL(entry.DownloadURL, cfg.mainFeedBase, cfg.githubBase, cfg.repo) {
					rel.DownloadURL = entry.DownloadURL
				}
				if commit, ok := ParseMainVersion(rel.Version); ok {
					rel.CommitURL = CommitURL(cfg.repo, commit)
				} else if isTrustedChannelURL(entry.ReleaseURL, cfg.mainFeedBase, cfg.githubBase, cfg.repo) {
					rel.ReleaseURL = entry.ReleaseURL
				} else {
					rel.ReleaseURL = ReleaseURL(cfg.repo, rel.Version)
				}
				if isTrustedChannelURL(entry.ManifestURL, cfg.mainFeedBase, cfg.githubBase, cfg.repo) {
					rel.Notes = fetchManifestNotes(ctx, hc, entry.ManifestURL)
				}
				return rel, nil
			}

			// Fallback when channels.json is unavailable: read Main feed or
			// github.com web endpoints first (avoiding api.github.com).
			var rel *Release
			var err error
			if ch == ChannelMain {
				apiForNotes := cfg.githubAPI
				if compareCache.isRateLimited() {
					apiForNotes = ""
				}
				rel, err = CheckMainManifestForTarget(ctx, hc, cfg.mainFeedBase, apiForNotes, cfg.repo, "dev", cfg.goos, cfg.goarch)
			} else {
				selection := releaseSelection{includeRC: ch == ChannelRC, preferRC: switching && ch == ChannelRC}
				if cfg.githubBase != "" {
					rel, err = checkGitHubReleaseFromWeb(ctx, hc, cfg.githubBase, cfg.repo, "dev", selection, cfg.goos, cfg.goarch)
				}
				if (rel == nil && err == nil) || (err != nil && shouldFallbackFromAtom(err)) {
					if !compareCache.isRateLimited() {
						rel, err = checkGitHubReleaseForTarget(ctx, hc, cfg.githubAPI, cfg.githubBase, cfg.repo, "dev", selection, cfg.goos, cfg.goarch)
					}
				}
			}
			if err != nil {
				return nil, err
			}
			if rel == nil {
				return nil, errUnknownCommit
			}
			if ok, err := eligible(rel.Version); !ok {
				return nil, err
			}
			return rel, nil
		}

		var src mygo.UpdateSource
		if entry != nil && isTrustedChannelURL(entry.ManifestURL, cfg.mainFeedBase, cfg.githubBase, cfg.repo) {
			opener := ghSrc.Open
			if ch == ChannelMain {
				opener = mainSrc.Open
			}
			src = &directManifestSource{
				manifestURL: entry.ManifestURL,
				open:        opener,
			}
		} else if ch == ChannelMain {
			src = mainSrc
		} else if switching && ch == ChannelRC {
			rc := *ghSrc
			rc.preferRC = true
			src = &rc
		} else {
			src = ghSrc
		}

		up, err := cfg.checkSource(ctx, src, ch != ChannelStable, eligible)
		if err == nil && up == nil && !sameVersion {
			return nil, errUnknownCommit
		}
		if err != nil || up == nil {
			return nil, err
		}
		ver := strings.TrimPrefix(strings.TrimSpace(up.Version), "v")
		notes := up.Notes
		var relURL, commitURL string
		if commit, ok := ParseMainVersion(ver); ok {
			commitURL = CommitURL(cfg.repo, commit)
		} else {
			relURL = ReleaseURL(cfg.repo, ver)
			if strings.TrimSpace(notes) == "" && !compareCache.isRateLimited() {
				notesCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				body, htmlURL, ferr := FetchGitHubReleaseNotes(notesCtx, hc, cfg.githubAPI, cfg.repo, ver)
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
			Prepare: func(ctx context.Context, progress func(int64, int64)) (Prepared, error) {
				p, err := up.Prepare(ctx, progress)
				if err != nil {
					return nil, err
				}
				return p, nil
			},
		}, nil
	}
	regular := func(ctx context.Context, current string, ch Channel) (*Release, error) {
		r, err := check(ctx, current, ch, false)
		if errors.Is(err, ErrOlderChannel) {
			return nil, nil
		}
		return r, err
	}
	return Deps{
		Enabled:        cfg.enabled,
		CurrentVersion: cfg.currentVersion,
		SetChannel:     setChannel,
		Probe: func(ctx context.Context, current string, ch Channel) (*Release, error) {
			return check(ctx, current, ch, true)
		},
		Check:         func(ctx context.Context, ch Channel) (*Release, error) { return regular(ctx, cfg.currentVersion(), ch) },
		CheckFallback: regular,
		Relaunch:      cfg.relaunch,
		Now:           cfg.now,
		Repo:          cfg.repo,
		GOOS:          cfg.goos,
		GOARCH:        cfg.goarch,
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
	Switching          Channel
	ChannelError       string
	probeCancel        context.CancelFunc
	probeID            uint64
	choices            map[Channel]*channelAvailability
	approved           Channel
	approvedRelease    *Release
	retryInstall       bool // meaningful only in PhaseFailed

	mu           sync.Mutex
	closed       bool
	started      bool
	timer        *time.Timer
	cancel       context.CancelFunc
	prepared     Prepared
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
		choices:    make(map[Channel]*channelAvailability),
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
// Downloads can be superseded because preparation never replaces the app.
func (u *Updater) CanSwitchChannel() bool {
	return u == nil || u.Switching == ""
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
	p := u.prepared
	u.prepared = nil
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	u.stopProbe()
	for ch := range u.choices {
		u.forgetChoice(ch)
	}
	discard(p)
}

// ApplyPreferences updates the user's preferences on the UI thread and
// adjusts background scheduling immediately. A validated channel change
// invalidates both the old check and any uncommitted files.
func (u *Updater) ApplyPreferences(p Preferences) {
	prev := u.Prefs
	prevCh := u.Channel()
	nextCh := NormalizeChannelForTarget(p.Channel, u.deps.GOOS, u.deps.GOARCH)
	if nextCh != prevCh && !u.AcceptsChannel(nextCh) {
		nextCh = prevCh
	}
	p.Channel = nextCh
	u.Prefs = p
	channelChanged := nextCh != prevCh
	if channelChanged {
		u.forgetChoice(nextCh)
	}
	// Stable and RC can point at the very same platform release. Only
	// reuse an exact build, never another build from the same commit.
	if channelChanged && u.approvedRelease != nil && u.Available != nil &&
		(u.State == PhaseReadyToRestart || u.State == PhaseDownloading) &&
		DisplayVersion(u.Available.Version) == DisplayVersion(u.approvedRelease.Version) {
		u.deps.SetChannel(nextCh)
		u.CheckedAt = u.deps.Now()
		u.stopTimer()
		return
	}
	if channelChanged {
		// Cancel any in-flight check and invalidate its generation so stale
		// responses from the previous channel can never overwrite state.
		u.mu.Lock()
		u.opGen++
		cancel := u.cancel
		u.cancel = nil
		pending := u.prepared
		u.prepared = nil
		u.mu.Unlock()
		discard(pending)
		if cancel != nil {
			cancel()
		}
		u.deps.SetChannel(nextCh)
		u.Installed = ""
		u.ChannelError = ""
		u.Downloaded, u.Total = 0, 0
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
	if !u.CanInstall || !u.CanCheck() || u.Available == nil || u.Available.Prepare == nil {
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

// Cancel discards a pending update or cancels a check or download.
// Supersede queued results even if preparation completed before the click.
func (u *Updater) Cancel() (skip string) {
	if u.State != PhaseDownloading && u.State != PhaseReadyToRestart && !(u.State == PhaseChecking && u.Available != nil) {
		return
	}
	if u.State != PhaseChecking && u.Available != nil {
		skip = u.Available.Version
		u.Prefs.SkippedVersion = skip
	}
	u.stopProbe()
	u.mu.Lock()
	u.opGen++
	cancel, p := u.cancel, u.prepared
	u.cancel, u.prepared = nil, nil
	u.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	discard(p)
	u.Installed = ""
	u.Downloaded, u.Total = 0, 0
	u.State = PhaseAvailable
	u.syncAutoInstallBlocked()
	if u.Prefs.AutoCheck && u.CanCheck() {
		u.schedule(u.checkInterval())
	}
	return skip
}

func discard(p Prepared) {
	if p != nil {
		if err := p.Discard(); err != nil {
			log.Printf("discarding prepared desktop update: %v", err)
		}
	}
}

// CommitPending runs at the last point before a normal quit or restart.
// A completed download still queued for UI delivery is not a ready update.
func (u *Updater) CommitPending() error {
	if u.State != PhaseReadyToRestart {
		return nil
	}
	u.stopProbe()
	u.mu.Lock()
	p := u.prepared
	u.prepared = nil
	u.mu.Unlock()
	if p == nil {
		return nil
	}
	if err := p.Commit(); err != nil {
		u.Installed = ""
		u.State = PhaseFailed
		u.retryInstall = true
		u.Err = formatUpdateError(err, stageInstall, u.Current, u.Channel())
		return err
	}
	return nil
}

// Restart commits the verified package before relaunching.
func (u *Updater) Restart() {
	if u.State == PhaseReadyToRestart && u.CommitPending() == nil {
		u.deps.Relaunch()
	}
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
	checkSwitch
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
	case checkAutomatic, checkSwitch:
		install = u.Prefs.AutoCheck && u.Prefs.AutoDownload && !u.isSkipped(rel.Version) && !rel.RequiresManualInstall()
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
	if install && u.CanInstall && rel.Prepare != nil {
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
		pending, err := rel.Prepare(ctx, func(downloaded, total int64) {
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
		// Transfer ownership before posting. Close, Cancel or a switch can
		// now reclaim the files even if the window never runs this post.
		u.mu.Lock()
		if u.closed || u.opGen != gen {
			u.mu.Unlock()
			discard(pending)
			return
		}
		if err == nil {
			u.prepared = pending
		}
		u.mu.Unlock()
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
