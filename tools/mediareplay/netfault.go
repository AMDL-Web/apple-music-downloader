package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// netProfile configures deterministic WAN shaping and fault injection across
// TLS handshakes, per-host RTT, bandwidth caps, slow edges, mid-stream 0 B/s
// stalls (for verifying Range tail-hedging), and HTTP 429/503 retries.
type netProfile struct {
	HandshakeMS       int               `json:"handshake_ms,omitempty"`
	HandshakeJitterMS int               `json:"handshake_jitter_ms,omitempty"`
	RTTMS             int               `json:"rtt_ms,omitempty"`
	RTTJitterMS       int               `json:"rtt_jitter_ms,omitempty"`
	HostRTTMS         map[string]int    `json:"host_rtt_ms,omitempty"` // glob prefix/suffix e.g. "aod.*", "amp-api*"
	RateMBps          float64           `json:"rate_mbps,omitempty"`   // global total MB/s cap (0 = unlimited)
	ConnRateMBps      float64           `json:"conn_rate_mbps,omitempty"`
	SlowEdge          *slowEdgeConfig   `json:"slow_edge,omitempty"`
	Stall             *stallConfig      `json:"stall,omitempty"`
	StatusFaults      []statusFaultRule `json:"status_faults,omitempty"`
	Seed              uint64            `json:"seed,omitempty"`
}

type slowEdgeConfig struct {
	HostPattern string  `json:"host_pattern,omitempty"` // default "aod.*"
	EveryN      int     `json:"every_n"`                // inject slow edge on every Nth matching request
	TTFBMS      int     `json:"ttfb_ms,omitempty"`
	RateKBps    float64 `json:"rate_kbps,omitempty"`
}

type stallConfig struct {
	HostPattern     string `json:"host_pattern,omitempty"` // default "aod.*"
	EveryN          int    `json:"every_n"`                // inject 0 B/s stall on every Nth matching request
	AfterBytes      int64  `json:"after_bytes,omitempty"`  // bytes to send before stalling (default 64 KiB)
	DurationMS      int    `json:"duration_ms"`            // how long to hold at 0 B/s (e.g. 15000ms)
	OnlyRangeChunks bool   `json:"only_range_chunks,omitempty"`
	MaxInjections   int    `json:"max_injections,omitempty"` // 0 = unlimited
}

type statusFaultRule struct {
	HostPattern string `json:"host_pattern,omitempty"` // e.g. "aod.*", "amp-api*"
	PathPrefix  string `json:"path_prefix,omitempty"`
	StatusCode  int    `json:"status_code"`           // e.g. 429 or 503
	RetryAfter  string `json:"retry_after,omitempty"` // e.g. "1"
	FailFirstN  int    `json:"fail_first_n"`          // fail the first N matching requests, then succeed
}

type stallEvent struct {
	Key        string `json:"key"`
	Range      string `json:"range"`
	AfterBytes int64  `json:"after_bytes"`
	WaitedMS   int64  `json:"waited_ms"`
	Outcome    string `json:"outcome"` // "hedged_superseded", "aborted", "completed"
	HedgeRange string `json:"hedge_range,omitempty"`
}

type activeStall struct {
	key        string
	start      int64
	end        int64 // -1 means open-ended
	rangeHdr   string
	hedged     bool
	hedgeRange string
}

type netController struct {
	mu             sync.Mutex
	prof           netProfile
	rng            *rand.Rand
	globalLim      *rate.Limiter
	slowCounter    atomic.Int64
	stallCounter   atomic.Int64
	stallHit       atomic.Int64
	ruleCounts     map[int]*atomic.Int64
	faultCounts    map[string]*atomic.Int64
	activeStalls   map[string][]*activeStall
	stallEvents    []stallEvent
	onStallEntered func()
}

func newNetController(prof netProfile) *netController {
	seed := prof.Seed
	if seed == 0 {
		seed = 1
	}
	nc := &netController{
		prof:         prof,
		rng:          rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		ruleCounts:   map[int]*atomic.Int64{},
		faultCounts:  map[string]*atomic.Int64{},
		activeStalls: map[string][]*activeStall{},
	}
	nc.rebuildLocked()
	return nc
}

func loadNetProfile(path string) (netProfile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return netProfile{}, err
	}
	var prof netProfile
	if err := json.Unmarshal(raw, &prof); err != nil {
		return netProfile{}, fmt.Errorf("parse net profile %s: %w", path, err)
	}
	return prof, nil
}

func (n *netController) update(prof netProfile) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.prof = prof
	seed := prof.Seed
	if seed == 0 {
		seed = 1
	}
	n.rng = rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	n.slowCounter.Store(0)
	n.stallCounter.Store(0)
	n.stallHit.Store(0)
	n.rebuildLocked()
}

func (n *netController) rebuildLocked() {
	if n.prof.RateMBps > 0 {
		bps := n.prof.RateMBps * 1e6
		n.globalLim = rate.NewLimiter(rate.Limit(bps), int(bps/10)+64<<10)
	} else {
		n.globalLim = nil
	}
	n.ruleCounts = make(map[int]*atomic.Int64, len(n.prof.StatusFaults))
	for i := range n.prof.StatusFaults {
		n.ruleCounts[i] = &atomic.Int64{}
	}
}

func (n *netController) resetCounters() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.slowCounter.Store(0)
	n.stallCounter.Store(0)
	n.stallHit.Store(0)
	for _, c := range n.ruleCounts {
		c.Store(0)
	}
	n.faultCounts = map[string]*atomic.Int64{}
	n.activeStalls = map[string][]*activeStall{}
	n.stallEvents = nil
}

func (n *netController) stallEventSnapshot() []stallEvent {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.stallEvents) == 0 {
		return nil
	}
	out := make([]stallEvent, len(n.stallEvents))
	copy(out, n.stallEvents)
	return out
}

func (n *netController) beginStall(key, rangeHdr string) *activeStall {
	s, e := parseByteRange(rangeHdr)
	st := &activeStall{key: key, start: s, end: e, rangeHdr: rangeHdr}
	n.mu.Lock()
	n.activeStalls[key] = append(n.activeStalls[key], st)
	cb := n.onStallEntered
	n.mu.Unlock()
	n.recordFault("stall_entered")
	if cb != nil {
		cb()
	}
	return st
}

func (n *netController) endStall(st *activeStall, afterBytes int64, waited time.Duration, aborted bool) {
	n.mu.Lock()
	list := n.activeStalls[st.key]
	for i, cur := range list {
		if cur == st {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(n.activeStalls, st.key)
	} else {
		n.activeStalls[st.key] = list
	}
	hedged := st.hedged
	hedgeRng := st.hedgeRange
	outcome := "completed"
	if aborted {
		if hedged {
			outcome = "hedged_superseded"
		} else {
			outcome = "aborted"
		}
	}
	if len(n.stallEvents) < 64 {
		n.stallEvents = append(n.stallEvents, stallEvent{
			Key:        st.key,
			Range:      st.rangeHdr,
			AfterBytes: afterBytes,
			WaitedMS:   waited.Milliseconds(),
			Outcome:    outcome,
			HedgeRange: hedgeRng,
		})
	}
	n.mu.Unlock()

	if aborted {
		n.recordFault("stall_aborted")
		if hedged {
			n.recordFault("stall_hedged_superseded")
		}
	} else {
		n.recordFault("stall_completed")
	}
}

// noteCompletedRange marks any currently paused stall on the same object key
// whose byte range overlaps this freshly completed sibling request as
// superseded by a winning concurrent hedge.
func (n *netController) noteCompletedRange(key, rangeHdr string) {
	s, e := parseByteRange(rangeHdr)
	n.mu.Lock()
	for _, st := range n.activeStalls[key] {
		if rangesOverlap(st.start, st.end, s, e) {
			st.hedged = true
			if st.hedgeRange == "" {
				st.hedgeRange = rangeHdr
			}
		}
	}
	n.mu.Unlock()
}

func parseByteRange(hdr string) (int64, int64) {
	hdr = strings.TrimSpace(hdr)
	if !strings.HasPrefix(hdr, "bytes=") {
		return 0, -1
	}
	spec := strings.TrimPrefix(hdr, "bytes=")
	if idx := strings.IndexByte(spec, ','); idx >= 0 {
		spec = spec[:idx]
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, -1
	}
	start, err1 := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
	if err1 != nil {
		return 0, -1
	}
	if strings.TrimSpace(b) == "" {
		return start, -1
	}
	end, err2 := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
	if err2 != nil {
		return start, -1
	}
	return start, end
}

func rangesOverlap(aStart, aEnd, bStart, bEnd int64) bool {
	if aEnd >= 0 && bStart > aEnd {
		return false
	}
	if bEnd >= 0 && aStart > bEnd {
		return false
	}
	return true
}

func (n *netController) recordFault(kind string) {
	n.mu.Lock()
	c := n.faultCounts[kind]
	if c == nil {
		c = &atomic.Int64{}
		n.faultCounts[kind] = c
	}
	n.mu.Unlock()
	c.Add(1)
}

func (n *netController) faultSnapshot() map[string]int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make(map[string]int64, len(n.faultCounts))
	for k, v := range n.faultCounts {
		out[k] = v.Load()
	}
	return out
}

func (n *netController) jitter(baseMS, jitterMS int) time.Duration {
	if baseMS <= 0 && jitterMS <= 0 {
		return 0
	}
	n.mu.Lock()
	delta := 0
	if jitterMS > 0 {
		delta = n.rng.IntN(2*jitterMS+1) - jitterMS
	}
	n.mu.Unlock()
	ms := baseMS + delta
	if ms < 0 {
		ms = 0
	}
	return time.Duration(ms) * time.Millisecond
}

func (n *netController) sleepHandshake(ctx context.Context) bool {
	n.mu.Lock()
	base, jit := n.prof.HandshakeMS, n.prof.HandshakeJitterMS
	n.mu.Unlock()
	d := n.jitter(base, jit)
	return sleepContext(ctx, d)
}

func (n *netController) sleepRTT(ctx context.Context, host string) bool {
	n.mu.Lock()
	base, jit := n.prof.RTTMS, n.prof.RTTJitterMS
	for pat, ms := range n.prof.HostRTTMS {
		if matchHostPattern(pat, host) {
			base = ms
			break
		}
	}
	n.mu.Unlock()
	d := n.jitter(base, jit)
	return sleepContext(ctx, d)
}

// maybeInjectStatus checks StatusFaults and writes a synthetic HTTP error if a
// rule fires on this request. Returns true when an error response was written.
func (n *netController) maybeInjectStatus(w http.ResponseWriter, r *http.Request) bool {
	n.mu.Lock()
	rules := n.prof.StatusFaults
	counts := n.ruleCounts
	n.mu.Unlock()

	host := r.URL.Hostname()
	path := r.URL.Path
	for i, rule := range rules {
		if rule.StatusCode < 400 || rule.FailFirstN <= 0 {
			continue
		}
		if rule.HostPattern != "" && !matchHostPattern(rule.HostPattern, host) {
			continue
		}
		if rule.PathPrefix != "" && !strings.HasPrefix(path, rule.PathPrefix) {
			continue
		}
		cnt := counts[i].Add(1)
		if int(cnt) <= rule.FailFirstN {
			n.recordFault("status_" + strconv.Itoa(rule.StatusCode))
			if rule.RetryAfter != "" {
				w.Header().Set("Retry-After", rule.RetryAfter)
			}
			w.Header().Set("X-MediaReplay-Fault", "status")
			http.Error(w, fmt.Sprintf("mediareplay injected HTTP %d", rule.StatusCode), rule.StatusCode)
			return true
		}
	}
	return false
}

type streamFault struct {
	extraTTFB   time.Duration
	perConnLim  *rate.Limiter
	stallAfter  int64
	stallDur    time.Duration
	isSlowEdge  bool
	isStallEdge bool
}

func (n *netController) planStreamFault(r *http.Request) streamFault {
	n.mu.Lock()
	prof := n.prof
	n.mu.Unlock()

	host := r.URL.Hostname()
	var sf streamFault
	if prof.ConnRateMBps > 0 {
		bps := prof.ConnRateMBps * 1e6
		sf.perConnLim = rate.NewLimiter(rate.Limit(bps), int(bps/10)+32<<10)
	}
	if prof.Stall != nil && prof.Stall.EveryN > 0 && prof.Stall.DurationMS > 0 {
		pat := prof.Stall.HostPattern
		if pat == "" {
			pat = "aod.*"
		}
		if matchHostPattern(pat, host) && (!prof.Stall.OnlyRangeChunks || r.Header.Get("Range") != "") {
			seq := n.stallCounter.Add(1)
			if seq%int64(prof.Stall.EveryN) == 0 {
				if prof.Stall.MaxInjections <= 0 || n.stallHit.Add(1) <= int64(prof.Stall.MaxInjections) {
					after := prof.Stall.AfterBytes
					if after <= 0 {
						after = 64 << 10
					}
					sf.stallAfter = after
					sf.stallDur = time.Duration(prof.Stall.DurationMS) * time.Millisecond
					sf.isStallEdge = true
					n.recordFault("stall_planned")
					return sf
				}
			}
		}
	}
	if prof.SlowEdge != nil && prof.SlowEdge.EveryN > 0 {
		pat := prof.SlowEdge.HostPattern
		if pat == "" {
			pat = "aod.*"
		}
		if matchHostPattern(pat, host) {
			seq := n.slowCounter.Add(1)
			if seq%int64(prof.SlowEdge.EveryN) == 0 {
				sf.extraTTFB = time.Duration(prof.SlowEdge.TTFBMS) * time.Millisecond
				if prof.SlowEdge.RateKBps > 0 {
					bps := prof.SlowEdge.RateKBps * 1e3
					sf.perConnLim = rate.NewLimiter(rate.Limit(bps), int(bps/10)+16<<10)
				}
				sf.isSlowEdge = true
				n.recordFault("slow_edge")
			}
		}
	}
	return sf
}

func (n *netController) globalLimiter() *rate.Limiter {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.globalLim
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func matchHostPattern(pattern, host string) bool {
	p := strings.ToLower(strings.TrimSpace(pattern))
	h := strings.ToLower(strings.TrimSpace(host))
	if p == "" || p == "*" {
		return true
	}
	if strings.HasPrefix(p, "*") && strings.HasSuffix(p, "*") {
		return strings.Contains(h, strings.Trim(p, "*"))
	}
	if strings.HasPrefix(p, "*") {
		return strings.HasSuffix(h, strings.TrimPrefix(p, "*"))
	}
	if strings.HasSuffix(p, "*") {
		return strings.HasPrefix(h, strings.TrimSuffix(p, "*"))
	}
	return h == p
}

// shapedSeeker wraps an *os.File for http.ServeContent with global/per-conn
// bandwidth caps and deterministic mid-stream 0 B/s stall injection.
type shapedSeeker struct {
	*os.File
	ctx       context.Context
	net       *netController
	key       string
	rangeHdr  string
	globalLim *rate.Limiter
	connLim   *rate.Limiter
	fault     streamFault
	sent      int64
	stalled   bool
}

func (s *shapedSeeker) Read(b []byte) (int, error) {
	if s.fault.isStallEdge && !s.stalled && s.sent >= s.fault.stallAfter {
		s.stalled = true
		var active *activeStall
		start := time.Now()
		if s.net != nil {
			active = s.net.beginStall(s.key, s.rangeHdr)
		}
		ok := sleepContext(s.ctx, s.fault.stallDur)
		if s.net != nil && active != nil {
			s.net.endStall(active, s.sent, time.Since(start), !ok)
		}
		if !ok {
			return 0, s.ctx.Err()
		}
	}
	if (s.globalLim != nil || s.connLim != nil) && len(b) > 32<<10 {
		b = b[:32<<10]
	}
	n, err := s.File.Read(b)
	if n > 0 {
		s.sent += int64(n)
		if s.connLim != nil {
			if werr := s.connLim.WaitN(s.ctx, n); werr != nil {
				return n, werr
			}
		}
		if s.globalLim != nil {
			if werr := s.globalLim.WaitN(s.ctx, n); werr != nil {
				return n, werr
			}
		}
	}
	return n, err
}

type shapedReader struct {
	r         io.Reader
	ctx       context.Context
	globalLim *rate.Limiter
	connLim   *rate.Limiter
}

func (s *shapedReader) Read(b []byte) (int, error) {
	if (s.globalLim != nil || s.connLim != nil) && len(b) > 32<<10 {
		b = b[:32<<10]
	}
	n, err := s.r.Read(b)
	if n > 0 {
		if s.connLim != nil {
			if werr := s.connLim.WaitN(s.ctx, n); werr != nil {
				return n, werr
			}
		}
		if s.globalLim != nil {
			if werr := s.globalLim.WaitN(s.ctx, n); werr != nil {
				return n, werr
			}
		}
	}
	return n, err
}
