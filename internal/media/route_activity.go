package media

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/wrapper"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

// jobRouteTracker aggregates same-region load balancing and cross-region
// spillover telemetry for one download job and emits concise, low-noise
// domain.EventLoadBalanced entries for the side activity log.
type jobRouteTracker struct {
	jobID    string
	reporter jobs.Reporter
	eventCtx context.Context

	mu                 sync.Mutex
	targetRegion       string
	sameRegionAccounts map[string]struct{}
	primaryRequests    int
	crossRequests      int
	peerCounts         map[string]int
	announcedSame      bool
	announcedCross     bool
	summaryFlushed     bool
}

func (d *Downloader) attachRouteTracker(ctx context.Context, jobID string, reporter jobs.Reporter) (context.Context, func()) {
	if d == nil || d.cfg.Simulate.Enabled || reporter == nil || strings.TrimSpace(jobID) == "" {
		return ctx, func() {}
	}
	t := &jobRouteTracker{
		jobID:              jobID,
		reporter:           reporter,
		eventCtx:           ctx,
		sameRegionAccounts: make(map[string]struct{}),
		peerCounts:         make(map[string]int),
	}
	wrapped := wrapper.WithPlaybackRouteObserver(ctx, t.observe)
	return wrapped, t.flushSummary
}

func (t *jobRouteTracker) observe(ev amcore.PlaybackRouteEvent) {
	if t == nil {
		return
	}
	var (
		emitSame   bool
		sameCount  int
		emitCross  bool
		peerRegion string
		targetReg  string
	)
	t.mu.Lock()
	if t.targetRegion == "" && ev.TargetRegion != "" {
		t.targetRegion = strings.ToUpper(strings.TrimSpace(ev.TargetRegion))
	}
	targetReg = t.targetRegion
	if ev.CrossRegion {
		t.crossRequests++
		peer := strings.ToUpper(strings.TrimSpace(ev.AccountRegion))
		if peer != "" {
			t.peerCounts[peer]++
		}
		if !t.announcedCross {
			t.announcedCross = true
			emitCross = true
			peerRegion = peer
		}
	} else {
		t.primaryRequests++
		if ev.PrimaryCount > 1 && ev.AccountID != "" {
			t.sameRegionAccounts[ev.AccountID] = struct{}{}
			if !t.announcedSame && len(t.sameRegionAccounts) >= 2 {
				t.announcedSame = true
				emitSame = true
				sameCount = len(t.sameRegionAccounts)
			}
		}
	}
	t.mu.Unlock()

	if emitSame {
		msg := fmt.Sprintf("Same-region balance: %d %s accounts", sameCount, targetReg)
		t.emit("same_region", msg, map[string]any{
			"mode":                 "same_region",
			"target_region":        targetReg,
			"same_region_accounts": sameCount,
		})
	}
	if emitCross {
		msg := fmt.Sprintf("Cross-region spillover: %s busy, using %s", targetReg, peerRegion)
		t.emit("cross_region", msg, map[string]any{
			"mode":          "cross_region",
			"target_region": targetReg,
			"peer_region":   peerRegion,
		})
	}
}

func (t *jobRouteTracker) flushSummary() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.summaryFlushed {
		t.mu.Unlock()
		return
	}
	t.summaryFlushed = true
	sameAccounts := len(t.sameRegionAccounts)
	primary := t.primaryRequests
	cross := t.crossRequests
	targetReg := t.targetRegion
	peerCounts := make(map[string]int, len(t.peerCounts))
	for k, v := range t.peerCounts {
		peerCounts[k] = v
	}
	t.mu.Unlock()

	if sameAccounts < 2 && cross == 0 {
		return
	}
	peersText := formatPeerCounts(peerCounts)
	var msg string
	switch {
	case sameAccounts >= 2 && cross > 0:
		msg = fmt.Sprintf("Multi-account balanced: %s (%d accounts) %d, %s", targetReg, sameAccounts, primary, peersText)
	case cross > 0:
		msg = fmt.Sprintf("Cross-region balanced: %s %d, %s", targetReg, primary, peersText)
	default:
		msg = fmt.Sprintf("Same-region balanced: %d requests across %d %s accounts", primary, sameAccounts, targetReg)
	}
	t.emit("summary", msg, map[string]any{
		"mode":                  "summary",
		"target_region":         targetReg,
		"same_region_accounts":  sameAccounts,
		"primary_requests":      primary,
		"cross_region_requests": cross,
		"peer_counts":           peerCounts,
	})
}

func formatPeerCounts(m map[string]int) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

func (t *jobRouteTracker) emit(phase, message string, payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.eventCtx), 2*time.Second)
	defer cancel()
	_ = t.reporter.Event(ctx, domain.Event{
		JobID:   t.jobID,
		Type:    domain.EventLoadBalanced,
		Phase:   phase,
		Message: message,
		Payload: raw,
	})
}
