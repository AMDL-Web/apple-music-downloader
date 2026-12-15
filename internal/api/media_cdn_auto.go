package api

import (
	"context"
	"net/netip"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

const (
	mediaCDNQuietTime   = 3 * time.Second
	mediaCDNRecentUse   = 5 * time.Minute
	mediaCDNRetryDelay  = 2 * time.Minute
	mediaCDNDNSInterval = 30 * time.Second
)

// One worker per backend. Everything below is in memory. The mutex never
// spans a resolver request or a benchmark. The transfer path can revoke the
// worker's permission to commit a result without waiting for it to exit.
type mediaCDNAuto struct {
	mu                  sync.Mutex
	wake                chan struct{}
	opt                 *mediaCDNOptimizer
	cancel              context.CancelFunc
	manual, transfers   int
	quietUntil, lastUse time.Time
	interrupted         time.Time
	enabled             bool
	saved               string
	pending             bool
	retryAfter          time.Time
	route               mediaCDNRoute
	generation          uint64
	health              mediaCDNHealth
}

type mediaCDNRoute struct {
	value    string
	measured time.Time
	edge     netip.Addr
	network  mediaCDNNetwork
	dns      map[string][]netip.Addr
	lastDNS  time.Time
}

type mediaCDNStatus struct {
	State          string     `json:"state"`
	EffectiveValue string     `json:"effective_value"`
	MeasuredAt     *time.Time `json:"measured_at,omitempty"`
}

func newMediaCDNAuto() *mediaCDNAuto {
	return &mediaCDNAuto{opt: newMediaCDNOptimizer(), wake: make(chan struct{}, 1)}
}

func (a *mediaCDNAuto) signal() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// stop leaves a pending request queued for the next quiet period.
func (a *mediaCDNAuto) stop() {
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
}

// Separate albums arriving a few seconds apart must not repeatedly start
// and discard a large benchmark. After two interruptions within a minute,
// wait for a longer gap. A foreground transfer never waits for this delay.
func (a *mediaCDNAuto) yieldToForeground(now time.Time) {
	if a.cancel != nil {
		a.stop()
		if now.Sub(a.interrupted) < time.Minute {
			a.quietUntil = now.Add(30 * time.Second)
		}
		a.interrupted = now
	}
}

func (a *mediaCDNAuto) waitForQuiet(now time.Time) {
	if until := now.Add(mediaCDNQuietTime); until.After(a.quietUntil) {
		a.quietUntil = until
	}
}

func (a *mediaCDNAuto) reset(network mediaCDNNetwork) {
	a.stop()
	a.generation++
	a.route = mediaCDNRoute{value: a.saved, network: network}
	a.health = mediaCDNHealth{}
	a.retryAfter = time.Time{}
}

func (a *mediaCDNAuto) configure(cfg config.Config, now time.Time) {
	enabled := cfg.Download.MediaCDNAuto && !cfg.Simulate.Enabled
	if a.enabled == enabled && a.saved == cfg.Download.MediaCDNIP {
		return
	}
	a.enabled, a.saved = enabled, cfg.Download.MediaCDNIP
	a.interrupted, a.quietUntil = time.Time{}, time.Time{}
	a.pending = enabled
	var network mediaCDNNetwork
	if enabled {
		network = a.opt.network(netip.Addr{})
		a.lastUse = now
	}
	a.reset(network)
	a.signal()
}

func (s *Server) configureMediaCDNAuto() {
	if a := s.mediaCDNAuto; a != nil {
		a.mu.Lock()
		a.configure(s.currentConfig(), s.mediaCDNNow())
		a.mu.Unlock()
	}
}

// Recheck the kernel's route before giving a track an override, even if
// the worker is asleep (e.g. the machine just resumed on another network).
func (a *mediaCDNAuto) check(now time.Time) {
	current := a.opt.network(a.route.edge)
	if current != a.route.network {
		current.edge = netip.Addr{}
		a.reset(current)
		a.pending = now.Sub(a.lastUse) < mediaCDNRecentUse
		a.waitForQuiet(now)
	} else if t := a.route.measured; !t.IsZero() && (now.Before(t) || now.Sub(t) >= mediaCDNResultTTL) {
		current.edge = netip.Addr{}
		a.reset(current)
		// Expiry alone does not spend bandwidth. An active download
		// still needs a fresh selection once the link is quiet.
		a.pending = a.pending || a.transfers > 0
	}
}

func (a *mediaCDNAuto) state() string {
	switch {
	case !a.enabled:
		return ""
	case a.route.network == (mediaCDNNetwork{}):
		return "offline"
	case a.cancel != nil:
		return "testing"
	case a.pending:
		return "pending"
	case !a.retryAfter.IsZero():
		return "unavailable"
	case !a.route.measured.IsZero():
		return "ready"
	default:
		return "standby"
	}
}

func (s *Server) mediaCDNAutoStatus(cfg config.Config) mediaCDNStatus {
	status := mediaCDNStatus{State: "pending", EffectiveValue: cfg.Download.MediaCDNIP}
	if cfg.Simulate.Enabled {
		status.State = "simulated"
		return status
	}
	a := s.mediaCDNAuto
	if a == nil {
		return status
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.enabled && a.saved == cfg.Download.MediaCDNIP {
		status.State, status.EffectiveValue = a.state(), a.route.value
		if measured := a.route.measured; !measured.IsZero() {
			status.MeasuredAt = &measured
		}
	}
	return status
}

// An interactive test owns its draft and cannot install a runtime route.
func (s *Server) pauseMediaCDNAuto() func() {
	a := s.mediaCDNAuto
	if a == nil {
		return func() {}
	}
	a.mu.Lock()
	a.manual++
	a.yieldToForeground(s.mediaCDNNow())
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.manual--
		a.waitForQuiet(s.mediaCDNNow())
		a.signal()
	}
}

// CurrentMediaCDNRoute lets audio manifests use a fresh choice without
// counting a metadata request as an audio transfer or waking an idle test.
func (s *Server) CurrentMediaCDNRoute() string {
	a := s.mediaCDNAuto
	a.mu.Lock()
	defer a.mu.Unlock()
	now := s.mediaCDNNow()
	a.configure(s.currentConfig(), now)
	a.checkChoice(now)
	return a.route.value
}

// BeginMediaCDNPlaylist returns the active media route for audio playlist
// fetches and records generation-scoped transport failures so a broken
// automatic override falls back to the saved route instead of stranding retries.
func (s *Server) BeginMediaCDNPlaylist() (string, func(error)) {
	a := s.mediaCDNAuto
	a.mu.Lock()
	defer a.mu.Unlock()
	now := s.mediaCDNNow()
	a.configure(s.currentConfig(), now)
	a.checkChoice(now)
	gen := a.generation
	return a.route.value, func(err error) {
		if err == nil {
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.enabled || gen != a.generation {
			return
		}
		if a.health.observePlaylistError(err) {
			now := s.mediaCDNNow()
			if a.health.failures >= 2 && a.route.value != a.saved {
				a.reset(a.opt.network(netip.Addr{}))
			}
			a.pending = true
			a.lastUse = now
			a.waitForQuiet(now)
			a.signal()
		}
	}
}

func (a *mediaCDNAuto) checkChoice(now time.Time) {
	if a.route.measured.IsZero() {
		return
	}
	a.check(now)
	// After a long sleep we cannot assume a DNS winner still resolves
	// to a tested subnet. Never block a track on DNS.
	if len(a.route.dns) > 0 && now.Sub(a.route.lastDNS) >= 2*mediaCDNDNSInterval {
		a.reset(a.opt.network(netip.Addr{}))
	}
}

// BeginMediaCDNTransfer fixes the route for an audio transfer, including
// all its ranges, reconnects and hedges. Always call the returned function,
// including on cancellation and failure.
func (s *Server) BeginMediaCDNTransfer() (string, func(cdnhttp.DownloadResult, error)) {
	a := s.mediaCDNAuto
	a.mu.Lock()
	defer a.mu.Unlock()
	now := s.mediaCDNNow()
	a.configure(s.currentConfig(), now)
	if a.enabled {
		a.yieldToForeground(now)
		a.lastUse = now
		a.checkChoice(now)
		// An inconclusive retest can leave a verified choice in place.
		// Retry on the first use after cooldown, even with that choice.
		if (a.route.measured.IsZero() || !a.retryAfter.IsZero()) && !now.Before(a.retryAfter) {
			a.pending = true
		}
		a.signal()
	}
	a.health.begin(now, a.transfers)
	a.transfers++
	gen := a.generation
	return a.route.value, func(res cdnhttp.DownloadResult, err error) {
		a.mu.Lock()
		defer a.mu.Unlock()
		now := s.mediaCDNNow()
		a.transfers--
		a.waitForQuiet(now)
		if !a.enabled {
			return
		}
		a.lastUse = now
		if gen == a.generation && a.health.observe(now, a.transfers, res, err) {
			// Repeated transport failures can strand a long queue. Drop
			// only our override. Speed alone never changes a route.
			if a.health.failures >= 2 && a.route.value != a.saved {
				a.reset(a.opt.network(netip.Addr{}))
			}
			a.pending = true
		}
		a.signal()
	}
}

// RunMediaCDNAuto belongs to the server's background wait group. No timer
// runs while disabled. After inactivity the next download wakes the worker.
func (s *Server) RunMediaCDNAuto(ctx context.Context) {
	a := s.mediaCDNAuto
	s.configureMediaCDNAuto()
	var published, publishedRoute string
	for ctx.Err() == nil {
		a.mu.Lock()
		now := s.mediaCDNNow()
		if a.enabled {
			a.check(now)
			if a.transfers == 0 && now.Sub(a.lastUse) >= mediaCDNRecentUse {
				a.pending = false
			}
		}
		ready := a.enabled && a.transfers == 0 && a.manual == 0 && !now.Before(a.quietUntil) &&
			a.route.network != (mediaCDNNetwork{})
		run := ready && a.pending && !now.Before(a.retryAfter) &&
			now.Sub(a.route.measured) >= mediaCDNRetryDelay
		checkDNS := !run && now.Sub(a.lastUse) < mediaCDNRecentUse && len(a.route.dns) > 0 && now.Sub(a.route.lastDNS) >= mediaCDNDNSInterval
		var work context.Context
		if run {
			work, a.cancel = context.WithCancel(ctx)
		}
		state, current := a.state(), a.route.value
		active := a.enabled && (a.pending || !a.route.measured.IsZero() || now.Sub(a.lastUse) < mediaCDNRecentUse)
		a.mu.Unlock()

		// Settings already follows config invalidations. Only publish state
		// transitions, never every byte, range or progress update.
		if state != published || state != "" && current != publishedRoute {
			published, publishedRoute = state, current
			s.invalidate(domain.StateConfig)
		}
		if run {
			s.measureMediaCDNAuto(work, current)
			continue
		}
		if checkDNS {
			s.recheckMediaCDNDNS(ctx)
			continue
		}
		var tick <-chan time.Time
		if active {
			tick = time.After(2 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-tick:
		}
	}
}

// A DNS winner that removes a pin depends on the winning subnet remaining
// available. Recheck off the download path. Rotation withdraws that override
// without launching a new bandwidth test on every resolver change.
func (s *Server) recheckMediaCDNDNS(ctx context.Context) {
	a := s.mediaCDNAuto
	a.mu.Lock()
	gen := a.generation
	validated := cloneMediaCDNDNSPeers(a.route.dns)
	a.mu.Unlock()
	if len(validated) == 0 {
		return
	}
	fresh := sharesMediaCDNDNSPeers(ctx, validated, a.opt.lookupDNS)
	a.mu.Lock()
	defer a.mu.Unlock()
	if gen != a.generation || ctx.Err() != nil {
		return
	}
	a.route.lastDNS = s.mediaCDNNow()
	if len(a.route.dns) > 0 && !fresh {
		a.reset(a.opt.network(netip.Addr{}))
	}
}

func (s *Server) measureMediaCDNAuto(ctx context.Context, current string) {
	a := s.mediaCDNAuto
	opt := a.opt
	opt.mu.Lock()
	run := s.prepareMediaCDNOptimize(ctx, opt, current)
	opt.mu.Unlock()
	run()
	snap := opt.snapshot(ctx, s.mediaCDNNow)
	a.mu.Lock()
	now := s.mediaCDNNow()
	a.configure(s.currentConfig(), now)
	if a.enabled {
		a.check(now)
	}
	// Changing the control or starting a transfer revokes this result.
	inconclusive := false
	if ctx.Err() == nil {
		a.pending = false
		a.interrupted = time.Time{}
		if !a.accept(snap, now) {
			a.retryAfter = now.Add(mediaCDNRetryDelay)
			inconclusive = true
		}
	}
	a.stop()
	a.mu.Unlock()
	if inconclusive && s.logger != nil {
		s.logger.Warn("automatic media CDN test inconclusive", "state", snap.State, "note", snap.Note, "error", snap.Error)
	}
}

// Only a validated switch can replace the live route. A verified win for
// the incumbent refreshes its lifetime without changing the saved setting.
func (a *mediaCDNAuto) accept(snap MediaCDNOptimizeSnapshot, now time.Time) bool {
	if snap.State != mediaCDNOptimizeStateCompleted || !snap.ThroughputTested ||
		len(snap.Presets) == 0 || !snap.Presets[0].Recommended || snap.MeasuredAt == nil {
		return false
	}
	winner := snap.Presets[0]
	if snap.Validation == "passed" {
		if !a.health.keepLiveRoute(winner) {
			a.route.value = winner.Value
			a.route.dns, a.route.lastDNS = cloneMediaCDNDNSPeers(a.opt.validatedDNS), now
		}
	} else {
		incumbent := winner.ID == mediaCDNPresetCurrent || (a.route.value == "" && winner.ID == mediaCDNPresetDNS)
		if snap.Note != "keep" || !incumbent {
			return false
		}
	}
	a.generation++
	a.route.edge, a.route.network = a.opt.edge, a.opt.startedOn
	a.route.measured = *snap.MeasuredAt
	a.retryAfter = time.Time{}
	a.health = mediaCDNHealth{}
	return true
}
