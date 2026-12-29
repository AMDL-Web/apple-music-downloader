package updater

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
)

var ErrOlderChannel = errors.New("target channel is behind the running build")
var errUnknownCommit = errors.New("could not verify the target revision")

// buildIdentity describes a build's version and main-spine lineage metadata
// so updates and channel switches can be ordered locally without calling
// api.github.com.
type buildIdentity struct {
	Version  string
	Commit   string
	Revision int
	Linear   bool
	Known    bool
}

func normalizeHexCommit(s string) string {
	c := strings.ToLower(strings.TrimSpace(s))
	if len(c) < 7 || len(c) > 40 || !isASCIIHex(c) {
		return ""
	}
	return c
}

func commitsMatch(a, b string) bool {
	a = normalizeHexCommit(a)
	b = normalizeHexCommit(b)
	if a == "" || b == "" {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func resolveCurrentIdentity(current string, info buildinfo.Info, idx *channelsIndex) buildIdentity {
	if sha, seq, ok := ParseMainVersionRev(current); ok {
		return buildIdentity{
			Version:  current,
			Commit:   sha,
			Revision: seq,
			Linear:   true,
			Known:    true,
		}
	}
	id := buildIdentity{Version: current}
	if DisplayVersion(info.Version) == DisplayVersion(current) {
		if c := normalizeHexCommit(info.Commit); c != "" {
			id.Commit = c
		}
		if info.Revision > 0 {
			id.Revision = info.Revision
			id.Linear = true
			id.Known = true
		}
	}
	if !id.Known && idx != nil && len(idx.Revisions) > 0 {
		key := strings.TrimPrefix(strings.TrimSpace(current), "v")
		if rec, ok := idx.Revisions[key]; ok {
			if id.Commit == "" {
				id.Commit = normalizeHexCommit(rec.Commit)
			}
			id.Revision = rec.Revision
			id.Linear = rec.Linear
			id.Known = true
		} else if id.Commit != "" {
			for _, rec := range idx.Revisions {
				if commitsMatch(rec.Commit, id.Commit) {
					id.Revision = rec.Revision
					id.Linear = rec.Linear
					id.Known = true
					break
				}
			}
		}
	}
	return id
}

func resolveTargetIdentity(version string, entry *channelFeedEntry, manifestCommit string, manifestRev int, idx *channelsIndex) buildIdentity {
	id := buildIdentity{Version: version}
	if entry != nil && DisplayVersion(entry.Version) == DisplayVersion(version) {
		id.Commit = normalizeHexCommit(entry.Commit)
		id.Revision = entry.Revision
		id.Linear = entry.Linear
		if entry.Revision > 0 || !entry.Linear {
			id.Known = true
		}
	}
	if id.Commit == "" {
		id.Commit = normalizeHexCommit(manifestCommit)
	}
	if !id.Known && manifestRev > 0 {
		id.Revision = manifestRev
		id.Linear = true
		id.Known = true
	}
	if !id.Known {
		if sha, seq, ok := ParseMainVersionRev(version); ok {
			id.Commit = sha
			id.Revision = seq
			id.Linear = true
			id.Known = true
		} else if idx != nil && len(idx.Revisions) > 0 {
			key := strings.TrimPrefix(strings.TrimSpace(version), "v")
			if rec, ok := idx.Revisions[key]; ok {
				if id.Commit == "" {
					id.Commit = normalizeHexCommit(rec.Commit)
				}
				id.Revision = rec.Revision
				id.Linear = rec.Linear
				id.Known = true
			}
		}
	}
	return id
}

// compareBuildIdentities orders cur and tgt locally whenever linear main
// revisions, matching commits, or same-channel Stable SemVer suffice.
// Returns decided=false only when a fallback GitHub comparison is required
// (for example an off-main hotfix branch or an unindexed legacy build while
// amdl.dev is unreachable).
func compareBuildIdentities(cur, tgt buildIdentity) (decided bool, err error) {
	if DisplayVersion(cur.Version) == DisplayVersion(tgt.Version) {
		return true, nil
	}
	if commitsMatch(cur.Commit, tgt.Commit) {
		return true, nil
	}
	if cur.Linear && cur.Revision > 0 && tgt.Linear && tgt.Revision > 0 {
		switch {
		case tgt.Revision > cur.Revision:
			return true, nil
		case tgt.Revision < cur.Revision:
			return true, ErrOlderChannel
		default:
			if cur.Commit != "" && tgt.Commit != "" {
				return true, errUnknownCommit
			}
			return true, nil
		}
	}
	curOffMain := cur.Known && !cur.Linear
	tgtOffMain := tgt.Known && !tgt.Linear
	if !curOffMain && !tgtOffMain &&
		VersionChannel(cur.Version) == ChannelStable &&
		VersionChannel(tgt.Version) == ChannelStable {
		if CompareVersions(tgt.Version, cur.Version) >= 0 {
			return true, nil
		}
		return true, ErrOlderChannel
	}
	return false, nil
}

// A Main build embeds the commit in the version. Releases have stable Git
// tags, even when the release's target_commitish names a moving branch.
func revision(version string) (string, error) {
	if sha, ok := ParseMainVersion(version); ok {
		return sha, nil
	}
	if IsDevVersion(version) || strings.ContainsAny(version, "/\\?#%") || strings.Contains(version, "..") {
		return "", errUnknownCommit
	}
	return DisplayVersion(version), nil
}

type compareCacheKey struct {
	repo string
	base string
	head string
}

// githubCompareCache memoizes immutable (base, head) ancestry verdicts and
// honors GitHub rate-limit reset headers so fallback comparisons never hammer
// api.github.com.
type githubCompareCache struct {
	mu             sync.Mutex
	results        map[compareCacheKey]error
	rateLimitUntil time.Time
	now            func() time.Time
}

func newGitHubCompareCache(now func() time.Time) *githubCompareCache {
	if now == nil {
		now = time.Now
	}
	return &githubCompareCache{
		results: make(map[compareCacheKey]error),
		now:     now,
	}
}

func (c *githubCompareCache) isRateLimited() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	until := c.rateLimitUntil
	c.mu.Unlock()
	return !until.IsZero() && c.now().Before(until)
}

func (c *githubCompareCache) recordRateLimit(until time.Time) {
	if c == nil || until.IsZero() {
		return
	}
	c.mu.Lock()
	if until.After(c.rateLimitUntil) {
		c.rateLimitUntil = until
	}
	c.mu.Unlock()
}

func (c *githubCompareCache) Compare(ctx context.Context, hc *http.Client, api, repo, current, target string) error {
	base, err := revision(current)
	if err != nil {
		return err
	}
	head, err := revision(target)
	if err != nil {
		return err
	}
	if base == head {
		return nil
	}
	key := compareCacheKey{repo: repo, base: base, head: head}
	if c != nil {
		c.mu.Lock()
		if cached, ok := c.results[key]; ok {
			c.mu.Unlock()
			return cached
		}
		if !c.rateLimitUntil.IsZero() && c.now().Before(c.rateLimitUntil) {
			c.mu.Unlock()
			return fmt.Errorf("%w (429 cooldown)", errGitHubRateLimit)
		}
		c.mu.Unlock()
	}

	resetAt, err := compareBuildsWithReset(ctx, hc, api, repo, base, head, c.nowOrDefault())
	if !resetAt.IsZero() {
		c.recordRateLimit(resetAt)
	}
	// Cache only conclusive ancestry outcomes (ahead/identical, behind, or
	// diverged); never cache transient network or rate-limit errors.
	if c != nil && (err == nil || errors.Is(err, ErrOlderChannel) || errors.Is(err, errUnknownCommit)) {
		c.mu.Lock()
		c.results[key] = err
		c.mu.Unlock()
	}
	return err
}

func (c *githubCompareCache) nowOrDefault() func() time.Time {
	if c != nil && c.now != nil {
		return c.now
	}
	return time.Now
}

func compareBuilds(ctx context.Context, hc *http.Client, api, repo, current, target string) error {
	base, err := revision(current)
	if err != nil {
		return err
	}
	head, err := revision(target)
	if err != nil {
		return err
	}
	if base == head {
		return nil
	}
	_, err = compareBuildsWithReset(ctx, hc, api, repo, base, head, time.Now)
	return err
}

func compareBuildsWithReset(ctx context.Context, hc *http.Client, api, repo, base, head string, now func() time.Time) (time.Time, error) {
	endpoint := fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=1", api, repo, url.PathEscape(base), url.PathEscape(head))
	var result struct {
		Status string `json:"status"`
	}
	resetAt, err := getGitHubJSONWithReset(ctx, hc, endpoint, &result, now)
	if err != nil {
		return resetAt, err
	}
	switch result.Status {
	case "identical", "ahead":
		return time.Time{}, nil
	case "behind":
		return time.Time{}, ErrOlderChannel
	default:
		return time.Time{}, errUnknownCommit
	}
}

func parseGitHubRateLimitReset(resp *http.Response, now time.Time) time.Time {
	if resp == nil {
		return time.Time{}
	}
	if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
			return now.Add(time.Duration(secs) * time.Second)
		}
		if t, err := http.ParseTime(ra); err == nil && t.After(now) {
			return t
		}
	}
	if reset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); reset != "" {
		if unix, err := strconv.ParseInt(reset, 10, 64); err == nil {
			t := time.Unix(unix, 0)
			if t.After(now) {
				return t
			}
		}
	}
	return now.Add(5 * time.Minute)
}

func (ch Channel) Label() string {
	switch ch {
	case ChannelMain:
		return locales.UpdatesChannelMain()
	case ChannelRC:
		return locales.UpdatesChannelRC()
	default:
		return locales.UpdatesChannelStable()
	}
}

// AcceptsChannel also guards non-UI settings writes. Startup only restores a
// saved preference, and development builds have no installed release to order.
func (u *Updater) AcceptsChannel(ch Channel) bool {
	u.mu.Lock()
	started := u.started
	u.mu.Unlock()
	return u.CanSwitchChannel() && (!started || u.IsDev() || u.deps.Probe == nil || u.approved == ch)
}

func (u *Updater) stopProbe() {
	u.probeID++
	if u.probeCancel != nil {
		u.probeCancel()
		u.probeCancel = nil
	}
	u.Switching = ""
	u.ChannelError = ""
}

// SwitchChannel probes the target independently. The caller persists the
// choice synchronously on the UI thread only after authorization. Until
// then a failure leaves the original source, download and ready files intact.
func (u *Updater) SwitchChannel(ch Channel, save func()) {
	if !u.CanSwitchChannel() || ch == u.Channel() || NormalizeChannelForTarget(ch, u.deps.GOOS, u.deps.GOARCH) != ch {
		return
	}
	if u.deps.Probe == nil || u.IsDev() {
		save()
		return
	}
	u.stopProbe()
	u.forgetChoice(ch)
	id := u.probeID
	u.Switching = ch
	current := u.Current
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	u.probeCancel = cancel
	go func() {
		defer cancel()
		rel, err := u.deps.Probe(ctx, current, ch)
		if err == nil {
			err = ctx.Err()
		}
		u.postIfOpen(func() {
			if id != u.probeID {
				return
			}
			u.stopProbe()
			if err != nil {
				switch {
				case errors.Is(err, ErrOlderChannel):
					u.choices[ch] = &channelAvailability{checked: u.deps.Now(), older: true}
				case errors.Is(err, errUnknownCommit):
					u.ChannelError = locales.UpdatesChannelUnknown()
				default:
					u.ChannelError = formatUpdateError(err, stageCheck, current, ch)
				}
				return
			}
			u.approved, u.approvedRelease = ch, rel
			save()
			u.approved, u.approvedRelease = "", nil
			if u.Channel() != ch || u.State == PhaseReadyToRestart || u.State == PhaseDownloading {
				return
			}
			u.finishCheck(checkSwitch, ch, rel, current, nil)
		})
	}()
}

// Availability is advisory. A click still probes the target before changing
// settings. Only a confirmed older build disables a choice; a network error
// must leave a way to retry.
type channelAvailability struct {
	checked time.Time
	cancel  context.CancelFunc
	older   bool
}

const ChannelRefreshInterval = 5 * time.Minute

func (u *Updater) ChannelOlder(ch Channel) bool {
	return u != nil && ch != u.Channel() && u.choices[ch] != nil && u.choices[ch].older
}

func (u *Updater) forgetChoice(ch Channel) {
	if old := u.choices[ch]; old != nil && old.cancel != nil {
		old.cancel()
	}
	delete(u.choices, ch)
}

// RefreshChannels runs only while the channel control is in view. Each
// result lands independently and never owns an installer or a preference.
func (u *Updater) RefreshChannels() {
	if u.deps.Probe == nil || u.IsDev() || u.Demo {
		return
	}
	for _, ch := range []Channel{ChannelStable, ChannelRC, ChannelMain} {
		if ch == u.Channel() || ch == u.Switching || ch == ChannelMain && !u.SupportsMain() {
			continue
		}
		old := u.choices[ch]
		if old != nil && (old.cancel != nil || u.deps.Now().Sub(old.checked) < ChannelRefreshInterval) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
		entry := &channelAvailability{cancel: cancel, checked: u.deps.Now(), older: u.ChannelOlder(ch)}
		u.choices[ch] = entry
		current := u.Current
		go func() {
			defer cancel()
			_, err := u.deps.Probe(ctx, current, ch)
			u.postIfOpen(func() {
				if u.choices[ch] != entry {
					return
				}
				entry.cancel = nil
				entry.older = errors.Is(err, ErrOlderChannel)
			})
		}()
	}
}
