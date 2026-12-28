package updater

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"amdl/apps/desktop/locales"
)

var errOlderChannel = errors.New("target channel is behind the running build")
var errUnknownCommit = errors.New("could not verify the target revision")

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
	endpoint := fmt.Sprintf("%s/repos/%s/compare/%s...%s?per_page=1", api, repo, url.PathEscape(base), url.PathEscape(head))
	var result struct {
		Status string `json:"status"`
	}
	if err := getGitHubJSON(ctx, hc, endpoint, &result); err != nil {
		return err
	}
	switch result.Status {
	case "identical", "ahead":
		return nil
	case "behind":
		return errOlderChannel
	default:
		return errUnknownCommit
	}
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
				case errors.Is(err, errOlderChannel):
					u.ChannelError = locales.UpdatesChannelOlder(ch.Label())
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
