package updater

import (
	"context"
	"errors"
	"time"

	"amdl/apps/desktop/locales"
)

var ErrOlderChannel = errors.New("target channel is behind the running build")
var errUnknownCommit = errors.New("could not verify the target revision")

// compareReleaseOrder orders target against current purely by SemVer.
// Releases strictly advance SemVer on main and Main snapshots are anchored
// between published releases (vX.Y.Z < vX.Y.(Z+1)-main.N < vX.Y.(Z+1)-rc.1
// < vX.Y.(Z+1)-rc.1.main.M < vX.Y.(Z+1)-rc.2 < vX.Y.(Z+1)), so SemVer is a
// total order across Stable, RC, and Main with zero api.github.com calls.
func compareReleaseOrder(current, target string) error {
	if IsDevVersion(current) || IsDevVersion(target) {
		return errUnknownCommit
	}
	if CompareVersions(target, current) < 0 {
		return ErrOlderChannel
	}
	return nil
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
