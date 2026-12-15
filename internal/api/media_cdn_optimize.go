package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	amhls "github.com/SyngUp/amcore-hiro-go/hls"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

const (
	mediaCDNOptimizeStateIdle      = "idle"
	mediaCDNOptimizeStateRunning   = "running"
	mediaCDNOptimizeStateCompleted = "completed"
	mediaCDNOptimizeStateStale     = "stale"
	mediaCDNOptimizeStateCancelled = "cancelled"
	mediaCDNOptimizeStateFailed    = "failed"

	mediaCDNOptimizePhaseDiscovering      = "discovering"
	mediaCDNOptimizePhaseProbing          = "probing"
	mediaCDNOptimizePhaseBenchmarking     = "benchmarking"
	mediaCDNOptimizePhaseBenchmarkingCold = "benchmarking_cold"
	mediaCDNOptimizePhasePools            = "comparing_pools"
	mediaCDNOptimizePhaseValidation       = "validating"
	mediaCDNOptimizePhaseDone             = "done"

	mediaCDNClassDomestic = "domestic_cdn"
	mediaCDNClassApple    = "apple_edge"

	mediaCDNPresetDNS      = "dns"
	mediaCDNPresetCurrent  = "current"
	mediaCDNPresetSubnet   = "subnet"
	mediaCDNPresetSingle   = "single"
	mediaCDNPresetBalanced = "balanced"
	mediaCDNPresetFast     = "fast"
	mediaCDNPresetStable   = "stable"

	mediaCDNOptimizeTotalTimeout  = 2 * time.Minute
	mediaCDNDiscoveryTimeout      = 3500 * time.Millisecond
	mediaCDNDoHQueryTimeout       = 2200 * time.Millisecond
	mediaCDNTriageTimeout         = 1800 * time.Millisecond
	mediaCDNTriageConcurrency     = 16
	mediaCDNMaxCandidatesPerSlash = 2
	mediaCDNMaxDiscoveryCount     = 48
	mediaCDNBenchmarkFinalists    = 12
	mediaCDNBenchmarkPerClass     = 6
	mediaCDNColdFinalists         = 6
	mediaCDNColdPerClass          = 3
	mediaCDNBenchmarkRangeBytes   = 6 << 20 // 6 MiB hot Range request per finalist
	mediaCDNColdRangeOffset       = 4 << 20 // 4 MiB offset to avoid cached head chunks
	mediaCDNColdRangeBytes        = 4 << 20 // 4 MiB cold origin-fill Range request
	mediaCDNBenchmarkTransferCap  = 1200 * time.Millisecond
	mediaCDNColdTransferCap       = 1500 * time.Millisecond
	mediaCDNBenchmarkDialTimeout  = 1500 * time.Millisecond
	mediaCDNBenchmarkTotalCap     = 2400 * time.Millisecond
	mediaCDNColdTotalCap          = 2800 * time.Millisecond
	mediaCDNFinalistMaxTriageMS   = 500
	mediaCDNProbeAssetCacheTTL    = 30 * time.Minute
	mediaCDNMinMeasuredBytes      = 64 << 10 // 64 KiB minimum valid media payload
)

type mediaCDNOptimizeRequest struct {
	CurrentValue *string `json:"current_value,omitempty"`
}

// MediaCDNOptimizeSnapshot is the response of GET/POST
// /api/v1/config/media-cdn/optimize and POST
// /api/v1/config/media-cdn/optimize/cancel.
type MediaCDNOptimizeSnapshot struct {
	CurrentValue     string               `json:"current_value,omitempty"`
	Validation       string               `json:"validation,omitempty"`
	ValidationTracks []string             `json:"validation_tracks,omitempty"`
	ValidationBytes  int64                `json:"validation_bytes,omitempty"`
	State            string               `json:"state"`
	Phase            string               `json:"phase,omitempty"`
	Done             int                  `json:"done,omitempty"`
	Total            int                  `json:"total,omitempty"`
	CurrentIP        string               `json:"current_ip,omitempty"`
	Discovered       int                  `json:"discovered,omitempty"`
	Reachable        int                  `json:"reachable,omitempty"`
	Benchmarked      int                  `json:"benchmarked,omitempty"`
	ThroughputTested bool                 `json:"throughput_tested"`
	ColdTested       bool                 `json:"cold_tested"`
	HotTrack         string               `json:"hot_track,omitempty"`
	ColdTrack        string               `json:"cold_track,omitempty"`
	MeasuredAt       *time.Time           `json:"measured_at,omitempty"`
	Note             string               `json:"note,omitempty"`
	Error            string               `json:"error,omitempty"`
	Presets          []MediaCDNPreset     `json:"presets"`
	Alternatives     []MediaCDNPreset     `json:"alternatives,omitempty"`
	Nodes            []MediaCDNNodeResult `json:"nodes"`
}

// MediaCDNPreset is a tested route. The dns preset clears download.media_cdn_ip.
type MediaCDNPreset struct {
	ValidationMBps []float64 `json:"validation_mbps,omitempty"`
	ID             string    `json:"id"`
	IPs            []string  `json:"ips"`
	Value          string    `json:"value"`
	Recommended    bool      `json:"recommended,omitempty"`
	PoolMBps       float64   `json:"pool_mbps,omitempty"`
	Samples        []float64 `json:"samples_mbps,omitempty"`
	Timeouts       []bool    `json:"sample_timeouts,omitempty"`
	PeakMBps       float64   `json:"peak_mbps,omitempty"`
	AvgMBps        float64   `json:"avg_mbps,omitempty"`
	ColdMBps       float64   `json:"cold_mbps,omitempty"`
	BestMS         int64     `json:"best_ms,omitempty"`
}

// MediaCDNNodeResult is the measured probe/throughput outcome for one edge IP.
type MediaCDNNodeResult struct {
	IP          string  `json:"ip"`
	Class       string  `json:"class"`
	Provider    string  `json:"provider,omitempty"`
	PoP         string  `json:"pop,omitempty"`
	Region      string  `json:"region,omitempty"`
	LatencyMS   int64   `json:"latency_ms"`
	SpeedMBps   float64 `json:"speed_mbps,omitempty"`
	HotCache    string  `json:"hot_cache,omitempty"`
	ColdMBps    float64 `json:"cold_mbps,omitempty"`
	ColdCache   string  `json:"cold_cache,omitempty"`
	BytesTested int64   `json:"bytes_tested,omitempty"`
	Configured  bool    `json:"configured,omitempty"`
}

type mediaCDNCandidate struct {
	Addr       netip.Addr
	CNAME      string
	Region     string
	Local      bool // observed on system DNS or via DoH without an ECS override
	Configured bool
}

type mediaCDNProbeAsset struct {
	TrackID    string
	ISRC       string
	URL        string
	Host       string
	Label      string
	Storefront string
	RangeStart int64
	RangeLen   int64
	FetchedAt  time.Time
}

type mediaCDNTriageOutcome struct {
	OK        bool
	LatencyMS int64
	Via       string
	Server    string
	XCache    string
}

type mediaCDNBenchOutcome struct {
	OK          bool
	LatencyMS   int64
	SpeedMBps   float64
	BytesTested int64
	Via         string
	Server      string
	XCache      string
	CacheStatus string // "hit" | "miss" | ""
}

type triagedMediaCDN struct {
	cand mediaCDNCandidate
	node MediaCDNNodeResult
}

type mediaCDNChartCatalog interface {
	ChartSongs(ctx context.Context, storefront string, limit int) ([]applemusic.Song, error)
}

type mediaCDNOptimizer struct {
	mu                sync.Mutex
	snap              MediaCDNOptimizeSnapshot
	runID             uint64
	coldSeq           uint64
	network           func(netip.Addr) mediaCDNNetwork
	startedOn         mediaCDNNetwork
	edge              netip.Addr
	lookupDNS         func(context.Context, string) []netip.Addr
	validatedDNS      map[string][]netip.Addr
	networkCheckedAt  time.Time
	resolveValidation func(context.Context, uint64, mediaCDNProbeAsset, mediaCDNProbeAsset) []mediaCDNProbeAsset
	benchValidation   mediaCDNValidationBenchmark
	cancel            context.CancelFunc
	assetMu           sync.Mutex
	hotAssets         map[string]mediaCDNProbeAsset
	discover          func(ctx context.Context, currentValue string) []mediaCDNCandidate
	triage            func(ctx context.Context, cand mediaCDNCandidate) mediaCDNTriageOutcome
	resolveHot        func(ctx context.Context, preferCN bool) (mediaCDNProbeAsset, error)
	resolveCold       func(ctx context.Context, seq uint64) (mediaCDNProbeAsset, error)
	benchPool         mediaCDNPoolBenchmark
	bench             func(ctx context.Context, cand mediaCDNCandidate, asset mediaCDNProbeAsset, transferCap time.Duration) mediaCDNBenchOutcome
}

func newMediaCDNOptimizer() *mediaCDNOptimizer {
	return &mediaCDNOptimizer{
		network:   currentMediaCDNNetwork,
		lookupDNS: lookupMediaCDNDNS,
		snap: MediaCDNOptimizeSnapshot{
			State:   mediaCDNOptimizeStateIdle,
			Presets: []MediaCDNPreset{},
			Nodes:   []MediaCDNNodeResult{},
		},
		hotAssets: map[string]mediaCDNProbeAsset{},
	}
}

func cloneMediaCDNOptimizeSnapshot(s MediaCDNOptimizeSnapshot) MediaCDNOptimizeSnapshot {
	cp := s
	if s.MeasuredAt != nil {
		t := *s.MeasuredAt
		cp.MeasuredAt = &t
	}
	cp.ValidationTracks = slices.Clone(s.ValidationTracks)
	cp.Presets = cloneMediaCDNPresets(s.Presets)
	cp.Alternatives = cloneMediaCDNPresets(s.Alternatives)
	cp.Nodes = slices.Clone(s.Nodes)
	if cp.Nodes == nil {
		cp.Nodes = []MediaCDNNodeResult{}
	}
	return cp
}

func cloneMediaCDNPresets(presets []MediaCDNPreset) []MediaCDNPreset {
	out := make([]MediaCDNPreset, len(presets))
	for i, p := range presets {
		p.IPs = slices.Clone(p.IPs)
		p.ValidationMBps = slices.Clone(p.ValidationMBps)
		p.Samples = slices.Clone(p.Samples)
		p.Timeouts = slices.Clone(p.Timeouts)
		out[i] = p
	}
	return out
}

func (o *mediaCDNOptimizer) cancelRun(now func() time.Time) MediaCDNOptimizeSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.invalidateIfStale(now(), false)
	if o.snap.State == mediaCDNOptimizeStateRunning {
		if o.cancel != nil {
			o.cancel()
			o.cancel = nil
		}
		o.snap.State = mediaCDNOptimizeStateCancelled
		o.snap.CurrentIP = ""
	}
	return cloneMediaCDNOptimizeSnapshot(o.snap)
}

func (s *Server) getMediaCDNOptimize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.mediaCDNOpt.snapshot(r.Context(), s.mediaCDNNow))
}

func (s *Server) cancelMediaCDNOptimize(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.mediaCDNOpt.cancelRun(s.mediaCDNNow))
}

func (s *Server) startMediaCDNOptimize(w http.ResponseWriter, r *http.Request) {
	var req mediaCDNOptimizeRequest
	if !decodeOptionalJSONBody(w, r, &req) {
		return
	}
	currentVal := s.currentConfig().Download.MediaCDNIP
	if req.CurrentValue != nil {
		currentVal = strings.TrimSpace(*req.CurrentValue)
	}
	if err := config.ValidateMediaCDNIP(currentVal); err != nil {
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
		return
	}

	opt := s.mediaCDNOpt
	opt.mu.Lock()
	opt.invalidateIfStale(s.mediaCDNNow(), true)
	if opt.snap.State == mediaCDNOptimizeStateRunning {
		snap := cloneMediaCDNOptimizeSnapshot(opt.snap)
		opt.mu.Unlock()
		writeJSON(w, http.StatusAccepted, snap)
		return
	}
	parentCtx := s.streams
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	resume := s.pauseMediaCDNAuto()
	run := s.prepareMediaCDNOptimize(parentCtx, opt, currentVal)
	snap := cloneMediaCDNOptimizeSnapshot(opt.snap)
	opt.mu.Unlock()
	go func() {
		defer resume()
		run()
	}()
	writeJSON(w, http.StatusAccepted, snap)
}

// Called with opt.mu held. Interactive and automatic tests use the same
// algorithm, but separate snapshots, cancellation handles and asset caches.
// The background worker runs the returned function synchronously.
func (s *Server) prepareMediaCDNOptimize(parentCtx context.Context, opt *mediaCDNOptimizer, currentVal string) func() {
	opt.validatedDNS = nil
	opt.edge, opt.startedOn.edge = netip.Addr{}, netip.Addr{}
	network := opt.network(opt.edge)
	if network != opt.startedOn || opt.snap.State == mediaCDNOptimizeStateStale {
		opt.assetMu.Lock()
		clear(opt.hotAssets)
		opt.assetMu.Unlock()
	}
	opt.startedOn, opt.networkCheckedAt = network, s.mediaCDNNow()
	opt.runID++
	opt.coldSeq++
	runID := opt.runID
	coldSeq := opt.coldSeq
	ctx, cancel := context.WithTimeout(parentCtx, mediaCDNOptimizeTotalTimeout)
	opt.cancel = cancel
	opt.snap = MediaCDNOptimizeSnapshot{
		CurrentValue: currentVal,
		State:        mediaCDNOptimizeStateRunning,
		Phase:        mediaCDNOptimizePhaseDiscovering,
		Presets:      []MediaCDNPreset{},
		Nodes:        []MediaCDNNodeResult{},
	}
	return func() { s.runMediaCDNOptimize(ctx, opt, cancel, runID, coldSeq, currentVal) }
}

func (s *Server) runMediaCDNOptimize(ctx context.Context, opt *mediaCDNOptimizer, cancel context.CancelFunc, runID, coldSeq uint64, currentVal string) {
	defer cancel()
	update := func(fn func(*MediaCDNOptimizeSnapshot)) bool {
		opt.mu.Lock()
		defer opt.mu.Unlock()
		if opt.runID != runID || opt.snap.State != mediaCDNOptimizeStateRunning {
			return false
		}
		fn(&opt.snap)
		return true
	}
	finishErr := func(msg string) {
		opt.mu.Lock()
		defer opt.mu.Unlock()
		if opt.runID != runID || opt.snap.State != mediaCDNOptimizeStateRunning {
			return
		}
		if opt.invalidateIfStale(s.mediaCDNNow(), true) {
			return
		}
		opt.cancel = nil
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			msg = "CDN benchmark timed out"
		} else if ctx.Err() != nil {
			opt.snap.State = mediaCDNOptimizeStateCancelled
			opt.snap.CurrentIP = ""
			return
		}
		opt.snap.State = mediaCDNOptimizeStateFailed
		opt.snap.CurrentIP = ""
		opt.snap.Error = msg
	}

	discoverFn := opt.discover
	if discoverFn == nil {
		discoverFn = discoverMediaCDNCandidates
	}
	triageFn := opt.triage
	if triageFn == nil {
		triageFn = defaultTriageMediaCDNNode
	}
	resolveHotFn := opt.resolveHot
	if resolveHotFn == nil {
		resolveHotFn = func(ctx context.Context, cn bool) (mediaCDNProbeAsset, error) {
			return s.resolveMediaCDNHotProbeAsset(ctx, opt, cn)
		}
	}
	resolveColdFn := opt.resolveCold
	if resolveColdFn == nil {
		resolveColdFn = s.resolveMediaCDNColdProbeAsset
	}
	benchFn := opt.bench
	if benchFn == nil {
		benchFn = defaultBenchmarkMediaCDNNode
	}

	// Stage 1a: Discover candidate edge IPs via system DNS + multi-DoH/ECS.
	dCtx, dCancel := context.WithTimeout(ctx, mediaCDNDiscoveryTimeout)
	candidates := discoverFn(dCtx, currentVal)
	dCancel()
	if ctx.Err() != nil {
		finishErr("")
		return
	}
	if len(candidates) == 0 {
		finishErr("no reachable DNS candidates found for " + mediaCDNProbeHost)
		return
	}
	if !update(func(sn *MediaCDNOptimizeSnapshot) {
		sn.Phase = mediaCDNOptimizePhaseProbing
		sn.Discovered = len(candidates)
		sn.Done = 0
		sn.Total = len(candidates)
	}) {
		return
	}

	// Detect whether mainland CN domestic edges appeared in discovery so we
	// pick CN Charts as the hot probe track when testing CN CDNs (maximizing
	// real edge cache hit rate) while resolving hot & cold assets in parallel
	// with Stage 1b HEAD triage.
	preferCNHot := false
	for _, c := range candidates {
		cl, _ := classifyMediaEdge(c.Addr, c.CNAME, c.Region, "", "", "")
		if cl == mediaCDNClassDomestic {
			preferCNHot = true
			break
		}
	}

	var hotAsset, coldAsset mediaCDNProbeAsset
	var hotAssetErr, coldAssetErr error
	hotDone := make(chan struct{})
	coldDone := make(chan struct{})
	go func() {
		defer close(hotDone)
		aCtx, aCancel := context.WithTimeout(ctx, 8*time.Second)
		defer aCancel()
		hotAsset, hotAssetErr = resolveHotFn(aCtx, preferCNHot)
	}()
	go func() {
		defer close(coldDone)
		aCtx, aCancel := context.WithTimeout(ctx, 10*time.Second)
		defer aCancel()
		coldAsset, coldAssetErr = resolveColdFn(aCtx, coldSeq)
	}()

	// Even an early return (for instance a download preempting the test)
	// must drain both lookups before the next run or server shutdown.
	defer func() {
		cancel()
		<-hotDone
		<-coldDone
	}()

	// Stage 1b: Concurrent TLS + HTTP/1.1 HEAD reachability & latency triage.
	results := make([]triagedMediaCDN, len(candidates))
	valid := make([]bool, len(candidates))
	sem := make(chan struct{}, mediaCDNTriageConcurrency)
	var wg sync.WaitGroup

	for i, cand := range candidates {
		wg.Add(1)
		go func(idx int, c mediaCDNCandidate) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			tCtx, tCancel := context.WithTimeout(ctx, mediaCDNTriageTimeout)
			out := triageFn(tCtx, c)
			tCancel()

			if out.OK {
				class, provider := classifyMediaEdge(c.Addr, c.CNAME, c.Region, out.Via, out.Server, out.XCache)
				results[idx] = triagedMediaCDN{
					cand: c,
					node: MediaCDNNodeResult{
						IP:         c.Addr.String(),
						Class:      class,
						Provider:   provider,
						PoP:        extractMediaEdgePoP(out.Via),
						Region:     c.Region,
						LatencyMS:  max(int64(1), out.LatencyMS),
						Configured: c.Configured,
					},
				}
				valid[idx] = true
			}

			update(func(sn *MediaCDNOptimizeSnapshot) {
				sn.Done++
				if out.OK {
					sn.Reachable++
				}
			})
		}(i, cand)
	}
	wg.Wait()
	if ctx.Err() != nil {
		finishErr("")
		return
	}

	var reachable []triagedMediaCDN
	for i, ok := range valid {
		if ok {
			reachable = append(reachable, results[i])
		}
	}
	if len(reachable) == 0 {
		finishErr("none of the discovered CDN edges passed TLS/HTTP verification")
		return
	}

	select {
	case <-hotDone:
	case <-ctx.Done():
		finishErr("")
		return
	}

	// Stage 2a: Sequential Hot-Cache Range throughput test on up to 12 balanced finalists.
	finalists := selectMediaCDNFinalists(reachable)
	if !update(func(_ *MediaCDNOptimizeSnapshot) {
		opt.edge = finalists[0].cand.Addr
		opt.startedOn.edge = opt.network(opt.edge).edge
	}) {
		return
	}
	measured := make([]MediaCDNNodeResult, 0, len(finalists))
	candByIP := make(map[string]mediaCDNCandidate, len(finalists))
	for _, f := range finalists {
		candByIP[f.node.IP] = f.cand
	}
	throughputTested := false
	coldTested := false
	var coldLabel string
	note := ""

	if hotAssetErr != nil || hotAsset.URL == "" {
		for _, f := range finalists {
			measured = append(measured, f.node)
		}
		sortMediaCDNNodes(measured, false)
		note = "rtt_only"
	} else {
		if !update(func(sn *MediaCDNOptimizeSnapshot) {
			sn.Phase = mediaCDNOptimizePhaseBenchmarking
			sn.Done = 0
			sn.Total = len(finalists)
			sn.HotTrack = hotAsset.Label
			sn.Nodes = []MediaCDNNodeResult{}
		}) {
			return
		}
		for i, f := range finalists {
			if ctx.Err() != nil {
				finishErr("")
				return
			}
			if !update(func(sn *MediaCDNOptimizeSnapshot) {
				sn.CurrentIP = f.node.IP
				sn.Done = i
				sn.Total = len(finalists)
			}) {
				return
			}

			bCtx, bCancel := context.WithTimeout(ctx, mediaCDNBenchmarkTotalCap)
			out := benchFn(bCtx, f.cand, hotAsset, mediaCDNBenchmarkTransferCap)
			bCancel()

			if ctx.Err() != nil {
				finishErr("")
				return
			}

			node := f.node
			if out.OK && out.SpeedMBps > 0 {
				throughputTested = true
				node.SpeedMBps = round1(out.SpeedMBps)
				node.BytesTested = out.BytesTested
				node.HotCache = out.CacheStatus
				if out.LatencyMS > 0 {
					node.LatencyMS = out.LatencyMS
				}
				if pop := extractMediaEdgePoP(out.Via); pop != "" && (node.PoP == "" || !strings.HasSuffix(pop, "-3p-pfe")) {
					node.PoP = pop
				}
				if out.Via != "" || out.Server != "" || out.XCache != "" {
					class, provider := classifyMediaEdge(f.cand.Addr, f.cand.CNAME, f.cand.Region, out.Via, out.Server, out.XCache)
					if node.Provider == "" || node.Provider == "cdn" || class == node.Class {
						node.Class = class
						node.Provider = provider
					}
				}
			}
			measured = append(measured, node)

			liveNodes := slices.Clone(measured)
			sortMediaCDNNodes(liveNodes, throughputTested)
			update(func(sn *MediaCDNOptimizeSnapshot) {
				sn.Done = i + 1
				sn.Benchmarked = len(liveNodes)
				sn.ThroughputTested = throughputTested
				sn.Nodes = liveNodes
			})
		}
		if !throughputTested {
			note = "rtt_only"
		}
		sortMediaCDNNodes(measured, throughputTested)

		// Stage 2b: Cold Origin-Fill benchmark on top 6 balanced finalists
		// (up to 3 fastest domestic + 3 fastest Apple edges) using a fresh
		// mid-track Range from an obscure long classical ALAC track.
		if throughputTested {
			select {
			case <-coldDone:
			case <-ctx.Done():
				finishErr("")
				return
			}
			if coldAssetErr == nil && coldAsset.URL != "" {
				coldLabel = coldAsset.Label
				coldTargets := selectMediaCDNColdTargets(measured)
				if len(coldTargets) > 0 {
					if !update(func(sn *MediaCDNOptimizeSnapshot) {
						sn.Phase = mediaCDNOptimizePhaseBenchmarkingCold
						sn.Done = 0
						sn.Total = len(coldTargets)
						sn.ColdTrack = coldAsset.Label
					}) {
						return
					}
					idxByIP := make(map[string]int, len(measured))
					for idx, n := range measured {
						idxByIP[n.IP] = idx
					}
					for i, ip := range coldTargets {
						if ctx.Err() != nil {
							finishErr("")
							return
						}
						if !update(func(sn *MediaCDNOptimizeSnapshot) {
							sn.CurrentIP = ip
							sn.Done = i
							sn.Total = len(coldTargets)
						}) {
							return
						}
						cand := candByIP[ip]
						cCtx, cCancel := context.WithTimeout(ctx, mediaCDNColdTotalCap)
						out := benchFn(cCtx, cand, coldAsset, mediaCDNColdTransferCap)
						cCancel()
						if ctx.Err() != nil {
							finishErr("")
							return
						}
						if out.OK && out.SpeedMBps > 0 {
							idx := idxByIP[ip]
							measured[idx].ColdCache = out.CacheStatus
							// An obscure track may already be warm. Only an explicit
							// MISS is evidence about an uncached transfer.
							if out.CacheStatus == "miss" {
								measured[idx].ColdMBps = round1(out.SpeedMBps)
								coldTested = true
							}
						}
						liveNodes := slices.Clone(measured)
						sortMediaCDNNodes(liveNodes, throughputTested)
						update(func(sn *MediaCDNOptimizeSnapshot) {
							sn.Done = i + 1
							sn.ColdTested = coldTested
							sn.Nodes = liveNodes
						})
					}
				}
			}
		}
	}

	var validation mediaCDNValidation
	presets := synthesizeMediaCDNPresets(measured, throughputTested, coldTested)
	if throughputTested {
		// Reserve the second track for the per-edge MISS measurements. With
		// overlapping pools, testing it again rewards whichever pool runs last.
		presets = compareMediaCDNPools(ctx, hotAsset, currentVal, presets, opt.benchPool, func(done, total int) {
			update(func(sn *MediaCDNOptimizeSnapshot) {
				sn.Phase = mediaCDNOptimizePhasePools
				sn.CurrentIP = ""
				sn.Done, sn.Total = done, total
			})
		})
		if ctx.Err() != nil {
			finishErr("")
			return
		}
		if len(presets) == 0 || !presets[0].Recommended {
			note = "inconclusive"
		} else if presets[0].ID == mediaCDNPresetCurrent || (currentVal == "" && presets[0].ID == mediaCDNPresetDNS) {
			note = "keep"
		} else {
			validation = s.validateMediaCDNSwitch(ctx, opt, coldSeq, hotAsset, coldAsset, presets, func(done, total int) {
				update(func(sn *MediaCDNOptimizeSnapshot) {
					sn.Phase = mediaCDNOptimizePhaseValidation
					sn.Done, sn.Total = done, total
				})
			})
			if ctx.Err() != nil {
				finishErr("")
				return
			}
			switch validation.status {
			case "rejected":
				note = "keep"
			case "unavailable":
				note = "inconclusive"
			}
		}
	}
	opt.mu.Lock()
	defer opt.mu.Unlock()
	now := s.mediaCDNNow()
	if opt.runID != runID || opt.snap.State != mediaCDNOptimizeStateRunning {
		return
	}
	if opt.invalidateIfStale(now, true) {
		return
	}
	opt.cancel = nil
	if validation.status == "passed" {
		opt.validatedDNS = validation.dns
	}
	opt.snap = MediaCDNOptimizeSnapshot{
		CurrentValue:     currentVal,
		Validation:       validation.status,
		ValidationTracks: validation.tracks,
		ValidationBytes:  validation.target,
		State:            mediaCDNOptimizeStateCompleted,
		Phase:            mediaCDNOptimizePhaseDone,
		Done:             len(measured),
		Total:            len(measured),
		Discovered:       len(candidates),
		Reachable:        len(reachable),
		Benchmarked:      len(measured),
		ThroughputTested: throughputTested,
		ColdTested:       coldTested,
		HotTrack:         hotAsset.Label,
		ColdTrack:        coldLabel,
		MeasuredAt:       &now,
		Note:             note,
		Presets:          presets[:min(3, len(presets))],
		Alternatives:     presets[min(3, len(presets)):],
		Nodes:            measured,
	}
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func subnet24Key(addr netip.Addr) string {
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])
	}
	if p, err := addr.Prefix(48); err == nil {
		return p.Masked().String()
	}
	return addr.String()
}

type dohQuerySpec struct {
	resolver string
	ecs      string
	region   string
}

var mediaCDNDoHQueries = []dohQuerySpec{
	// User's own egress view across CN + global DoH resolvers (no ECS).
	{resolver: "https://223.5.5.5/resolve", region: "local"},
	{resolver: "https://doh.pub/resolve", region: "local"},
	{resolver: "https://dns.google/resolve", region: "local"},
	// Major CN ISP hubs (AliDNS & DNSPod work direct in mainland China).
	{resolver: "https://223.5.5.5/resolve", ecs: "221.231.0.0/16", region: "CN"},
	{resolver: "https://doh.pub/resolve", ecs: "221.231.0.0/16", region: "CN"},
	{resolver: "https://223.5.5.5/resolve", ecs: "114.80.0.0/16", region: "CN"},
	{resolver: "https://223.5.5.5/resolve", ecs: "113.108.0.0/16", region: "CN"},
	{resolver: "https://doh.pub/resolve", ecs: "36.156.0.0/16", region: "CN"},
	{resolver: "https://223.5.5.5/resolve", ecs: "36.156.0.0/16", region: "CN"},
	{resolver: "https://223.5.5.5/resolve", ecs: "221.179.0.0/16", region: "CN"},
	{resolver: "https://doh.pub/resolve", ecs: "202.106.0.0/16", region: "CN"},
	// APAC & Global Apple AS714 / ISP Embedded Cache / Akamai PoPs.
	{resolver: "https://223.5.5.5/resolve", ecs: "203.185.0.0/16", region: "HK"},
	{resolver: "https://doh.pub/resolve", ecs: "203.185.0.0/16", region: "HK"},
	{resolver: "https://dns.google/resolve", ecs: "203.198.0.0/16", region: "HK"},
	{resolver: "https://dns.google/resolve", ecs: "223.118.0.0/16", region: "HK"},
	{resolver: "https://223.5.5.5/resolve", ecs: "202.232.0.0/16", region: "JP"},
	{resolver: "https://doh.pub/resolve", ecs: "202.232.0.0/16", region: "JP"},
	{resolver: "https://doh.pub/resolve", ecs: "203.117.0.0/16", region: "SG"},
	{resolver: "https://dns.google/resolve", ecs: "203.117.0.0/16", region: "SG"},
	{resolver: "https://dns.google/resolve", ecs: "168.95.0.0/16", region: "TW"},
	{resolver: "https://dns.google/resolve", ecs: "168.126.0.0/16", region: "KR"},
	{resolver: "https://dns.google/resolve", ecs: "17.253.0.0/16", region: "US"},
	{resolver: "https://dns.google/resolve", ecs: "80.156.0.0/16", region: "EU"},
}

type mediaCDNDNSAnswer struct {
	addrs         []netip.Addr
	cname, region string
}

// Merge in a stable order after the concurrent queries. A quick regional
// response must not consume the local resolver's slots in the 48-edge budget.
func mergeMediaCDNCandidates(currentValue string, answers []mediaCDNDNSAnswer) []mediaCDNCandidate {
	seen := map[netip.Addr]int{}
	slashCount := map[string]int{}
	var out []mediaCDNCandidate

	add := func(addr netip.Addr, cname, region string, configured bool) {
		addr = addr.Unmap()
		if !addr.IsValid() {
			return
		}
		if !configured && (!addr.IsGlobalUnicast() || addr.IsPrivate()) {
			return
		}
		local := region == "local" && !configured
		if idx, exists := seen[addr]; exists {
			out[idx].Local = out[idx].Local || local
			if out[idx].CNAME == "" && cname != "" {
				out[idx].CNAME = cname
			}
			if (out[idx].Region == "" || out[idx].Region == "local") && region != "" && region != "local" {
				out[idx].Region = region
			}
			return
		}
		sub := subnet24Key(addr)
		if !configured && (len(out) >= mediaCDNMaxDiscoveryCount || slashCount[sub] >= mediaCDNMaxCandidatesPerSlash) {
			return
		}
		seen[addr] = len(out)
		slashCount[sub]++
		out = append(out, mediaCDNCandidate{
			Addr:       addr,
			CNAME:      cname,
			Region:     region,
			Local:      local,
			Configured: configured,
		})
	}

	if existing, err := config.ParseMediaCDNIPs(currentValue); err == nil {
		for _, addr := range existing {
			add(addr, "", "local", true)
		}
	}

	maxAnswers := 0
	for _, ans := range answers {
		if ans.region == "local" {
			for _, a := range ans.addrs {
				add(a, ans.cname, ans.region, false)
			}
		} else {
			maxAnswers = max(maxAnswers, len(ans.addrs))
		}
	}
	// Take one address per ECS view at a time to keep broad responses
	// from filling the remaining slots before other regions get a turn.
	for i := range maxAnswers {
		for _, ans := range answers {
			if ans.region != "local" && i < len(ans.addrs) {
				add(ans.addrs[i], ans.cname, ans.region, false)
			}
		}
	}
	return out
}

func discoverMediaCDNCandidates(ctx context.Context, currentValue string) []mediaCDNCandidate {
	answers := make([]mediaCDNDNSAnswer, 1+len(mediaCDNDoHQueries))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		lCtx, cancel := context.WithTimeout(ctx, mediaCDNDoHQueryTimeout)
		defer cancel()
		addrs, err := net.DefaultResolver.LookupNetIP(lCtx, "ip", mediaCDNProbeHost)
		if err != nil {
			return
		}
		answers[0] = mediaCDNDNSAnswer{addrs: addrs, region: "local"}
	}()

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = false
	tr.MaxIdleConnsPerHost = 4
	httpClient := &http.Client{Transport: tr, Timeout: mediaCDNDoHQueryTimeout}
	defer tr.CloseIdleConnections()

	sem := make(chan struct{}, 8)
	for i, q := range mediaCDNDoHQueries {
		wg.Add(1)
		go func(spec dohQuerySpec) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()

			qCtx, cancel := context.WithTimeout(ctx, mediaCDNDoHQueryTimeout)
			defer cancel()
			addrs, cname := queryDoHJSON(qCtx, httpClient, spec.resolver, mediaCDNProbeHost, spec.ecs)
			answers[i+1] = mediaCDNDNSAnswer{addrs: addrs, cname: cname, region: spec.region}
		}(q)
	}
	wg.Wait()
	return mergeMediaCDNCandidates(currentValue, answers)
}

func queryDoHJSON(ctx context.Context, client *http.Client, baseURL, name, ecs string) ([]netip.Addr, string) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, ""
	}
	q := u.Query()
	q.Set("name", name)
	q.Set("type", "A")
	if ecs != "" {
		q.Set("edns_client_subnet", ecs)
	}
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ""
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ""
	}
	var payload struct {
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&payload); err != nil {
		return nil, ""
	}
	var addrs []netip.Addr
	var lastCNAME string
	for _, ans := range payload.Answer {
		switch ans.Type {
		case 5:
			lastCNAME = strings.ToLower(strings.TrimSpace(ans.Data))
		case 1:
			if a, err := netip.ParseAddr(strings.TrimSpace(ans.Data)); err == nil {
				addrs = append(addrs, a)
			}
		}
	}
	return addrs, lastCNAME
}

func classifyMediaEdge(addr netip.Addr, cname, region, via, server, xcache string) (class, provider string) {
	cn := strings.ToLower(cname)
	v := strings.ToLower(via)
	sv := strings.ToLower(server)
	xc := strings.ToLower(xcache)

	isAppleNet := addr.Is4() && addr.As4()[0] == 17
	if isAppleNet {
		return mediaCDNClassApple, "apple"
	}
	if strings.Contains(v, ".ec.edge.apple") {
		return mediaCDNClassApple, "isp_cache"
	}
	if strings.Contains(cn, "akamai") || strings.Contains(cn, "edgesuite") || strings.Contains(sv, "akamai") {
		return mediaCDNClassApple, "akamai"
	}
	if strings.Contains(v, ".ts.apple.com") && !strings.Contains(v, "-3p-pfe") {
		return mediaCDNClassApple, "apple"
	}

	if strings.Contains(cn, "alikunlun") || strings.Contains(cn, "tushuokeji") || strings.Contains(cn, "so666gslb") ||
		strings.Contains(sv, "tengine") || strings.Contains(v, "ens-cache") {
		return mediaCDNClassDomestic, "alibaba"
	}
	if strings.Contains(cn, "ks-cdn") || strings.Contains(cn, "ksyuncdn") || strings.Contains(cn, "cloudcsp") ||
		strings.Contains(cn, "yebinnet") || strings.Contains(cn, "fclouddns") || strings.Contains(cn, "51yidun") ||
		strings.Contains(xc, "ks-cloud") || strings.Contains(v, "-3p-pfe") {
		return mediaCDNClassDomestic, "kingsoft"
	}
	if strings.EqualFold(region, "CN") {
		return mediaCDNClassDomestic, "cdn"
	}
	return mediaCDNClassApple, "cdn"
}

// parseMediaCacheStatus interprets CDN cache headers (X-Cache / Age) from
// Apple, Alibaba, Kingsoft, and Akamai edge responses.
func parseMediaCacheStatus(xcache, age string) string {
	// Read status tokens, including TCP_MEM_HIT and TCP_MISS. Hostnames
	// after "from" and unrelated words must not create a cache observation.
	var status string
	for hop := range strings.SplitSeq(strings.ToLower(xcache), ",") {
		fields := strings.Fields(hop)
		if len(fields) == 0 {
			continue
		}
		for token := range strings.SplitSeq(fields[0], "_") {
			switch token {
			case "hit", "miss":
				status = token
			}
		}
	}
	if status != "" {
		return status // Last reported hop, closest to the client.
	}
	if n, err := strconv.Atoi(strings.TrimSpace(age)); err == nil && n > 0 {
		return "hit"
	}
	return ""
}

func defaultTriageMediaCDNNode(ctx context.Context, cand mediaCDNCandidate) mediaCDNTriageOutcome {
	dialer := &net.Dialer{Timeout: mediaCDNTriageTimeout}
	cfg := &tls.Config{
		ServerName: mediaCDNProbeHost,
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
	}

	start := time.Now()
	rawConn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(cand.Addr.String(), mediaCDNProbeDefaultPort))
	if err != nil {
		return mediaCDNTriageOutcome{}
	}
	defer rawConn.Close()

	tlsConn := tls.Client(rawConn, cfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return mediaCDNTriageOutcome{}
	}

	deadline := time.Now().Add(mediaCDNTriageTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = tlsConn.SetDeadline(deadline)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = tlsConn.SetDeadline(time.Now())
	})
	defer stopCancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+mediaCDNProbeHost+"/", nil)
	if err != nil {
		return mediaCDNTriageOutcome{}
	}
	req.Host = mediaCDNProbeHost
	req.Close = true
	req.Header.Set("User-Agent", "Mozilla/5.0")

	if err := req.Write(tlsConn); err != nil {
		return mediaCDNTriageOutcome{}
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return mediaCDNTriageOutcome{}
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 500 {
		return mediaCDNTriageOutcome{}
	}
	return mediaCDNTriageOutcome{
		OK:        true,
		LatencyMS: latency,
		Via:       resp.Header.Get("Via"),
		Server:    resp.Header.Get("Server"),
		XCache:    resp.Header.Get("X-Cache"),
	}
}

// resolveHLSMediaURI fetches masterURL, picks a lossless ALAC rendition
// (preferring standard 44.1/48 kHz when preferStandardLossless is true for
// maximum CDN cache hit rate), and extracts its fMP4 media URL.
func resolveHLSMediaURI(ctx context.Context, masterURL string, preferStandardLossless bool, minSize int64) (mediaURI, host string, err error) {
	httpClient := &http.Client{Timeout: 6 * time.Second}
	fetchText := func(u string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0")
		resp, err := httpClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("playlist returned %s", resp.Status)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}

	masterBody, err := fetchText(masterURL)
	if err != nil {
		return "", "", err
	}
	variants := amhls.ParseAudioMaster(masterBody, masterURL)
	if len(variants) == 0 {
		return "", "", errors.New("empty HLS master playlist")
	}
	var chosen amhls.AudioVariant
	if preferStandardLossless {
		chosen, err = amhls.SelectAudioVariant(variants, amhls.CodecALAC, amhls.SelectOptions{
			MaxSampleRate: 48000,
			MaxBitDepth:   24,
		})
	}
	if err != nil || chosen.URI == "" {
		chosen, err = amhls.SelectAudioVariant(variants, amhls.CodecALAC, amhls.SelectOptions{
			MaxSampleRate: 192000,
			MaxBitDepth:   24,
		})
	}
	if err != nil || chosen.URI == "" {
		chosen = variants[0]
		for _, v := range variants {
			if v.Bandwidth > chosen.Bandwidth && v.URI != "" {
				chosen = v
			}
		}
	}
	if chosen.URI == "" {
		return "", "", errors.New("no playable variant URI in HLS master")
	}

	mediaBody, err := fetchText(chosen.URI)
	if err != nil {
		return "", "", err
	}
	mediaPL, err := amhls.ParseMediaPlaylist(mediaBody, chosen.URI)
	if err != nil {
		return "", "", err
	}
	mediaURI = strings.TrimSpace(mediaPL.MediaURI)
	if mediaURI == "" && len(mediaPL.Segments) > 0 {
		mediaURI = strings.TrimSpace(mediaPL.Segments[0].URI)
	}
	if mediaURI == "" {
		return "", "", errors.New("no media asset URI in HLS playlist")
	}
	parsed, err := url.Parse(mediaURI)
	if err != nil || parsed.Hostname() == "" {
		return "", "", errors.New("invalid probe asset URL")
	}
	if minSize > 0 && shortMediaCDNObject(mediaPL, mediaURI, minSize) {
		return "", "", errors.New("track too small for segmented downloads")
	}
	return mediaURI, parsed.Hostname(), nil
}

// Use the byte ranges resolved by the HLS parser without fetching the media
// over DNS ahead of the race. Unknown sizes are checked during the transfer.
func shortMediaCDNObject(pl amhls.MediaPlaylist, uri string, minSize int64) bool {
	if !pl.EndList || len(pl.Segments) == 0 {
		return false
	}
	for _, seg := range pl.Segments {
		r := seg.ByteRange
		if seg.URI != uri || r == nil || r.Offset+r.Length >= minSize {
			return false
		}
	}
	return true
}

func (s *Server) resolveMediaCDNHotProbeAsset(ctx context.Context, opt *mediaCDNOptimizer, preferCN bool) (mediaCDNProbeAsset, error) {
	storefronts := []string{}
	addSF := func(sf string) {
		sf = strings.ToLower(strings.TrimSpace(sf))
		if sf != "" && !slices.Contains(storefronts, sf) {
			storefronts = append(storefronts, sf)
		}
	}
	if preferCN {
		addSF("cn")
	}
	if s.accountStorefront != nil {
		if sf, err := s.accountStorefront(ctx); err == nil {
			addSF(sf)
		}
	}
	addSF(s.currentConfig().Catalog.DefaultStorefront)
	addSF("us")
	addSF("jp")

	opt.assetMu.Lock()
	for _, sf := range storefronts {
		if cached, ok := opt.hotAssets[sf]; ok && time.Since(cached.FetchedAt) < mediaCDNProbeAssetCacheTTL {
			opt.assetMu.Unlock()
			return cached, nil
		}
	}
	opt.assetMu.Unlock()

	if s.catalog == nil {
		return mediaCDNProbeAsset{}, errors.New("catalog service unavailable")
	}

	chartCat, hasCharts := s.catalog.(mediaCDNChartCatalog)
	var candidates []applemusic.Song
	var pickedSF string
	collect := func(songs []applemusic.Song, sf string) {
		// Preserve chart order within each group. Duration is only a hint,
		// since quiet or short tracks can compress below the segment threshold.
		for _, long := range []bool{true, false} {
			for _, song := range songs {
				if strings.TrimSpace(song.EnhancedHLS) != "" && (song.DurationInMillis >= 120_000) == long {
					candidates = append(candidates, song)
					pickedSF = sf
				}
			}
		}
	}
	if hasCharts {
		for _, sf := range storefronts {
			if songs, err := chartCat.ChartSongs(ctx, sf, 12); err == nil {
				collect(songs, sf)
			}
			if len(candidates) > 0 {
				break
			}
		}
	}
	if len(candidates) == 0 {
		sf := storefronts[0]
		if res, err := s.catalog.Search(ctx, sf, "top hits", []applemusic.SearchType{applemusic.SearchSongs}, 10, 0, ""); err == nil {
			collect(res.Songs, sf)
		}
	}
	// Bound retries within the existing asset resolution deadline.
	for _, song := range candidates[:min(len(candidates), 3)] {
		if err := ctx.Err(); err != nil {
			return mediaCDNProbeAsset{}, err
		}
		uri, host, err := resolveHLSMediaURI(ctx, strings.TrimSpace(song.EnhancedHLS), true, cdnhttp.DefaultMinSegmentedBytes)
		if err != nil || !slices.Contains(cdnhttp.DefaultMediaCDNHosts(), host) {
			continue
		}
		label := strings.ToUpper(pickedSF)
		if name := strings.TrimSpace(song.Name); name != "" {
			label = name + " · " + label
		}
		asset := mediaCDNProbeAsset{
			URL: uri, Host: host, Label: label, Storefront: pickedSF,
			TrackID: song.ID, ISRC: song.ISRC,
			RangeLen: mediaCDNBenchmarkRangeBytes, FetchedAt: time.Now(),
		}
		opt.assetMu.Lock()
		if ctx.Err() == nil {
			opt.hotAssets[pickedSF] = asset
		}
		opt.assetMu.Unlock()
		return asset, nil
	}
	return mediaCDNProbeAsset{}, errors.New("no suitable enhanced HLS chart track available")
}

// Rotate the second sample to reduce repeated hits. The response cache
// status, not the choice of track, determines whether it counts as a miss.
var mediaCDNColdSearchQueries = []string{
	"Brian Ferneyhough",
	"Iannis Xenakis",
	"Karlheinz Stockhausen",
	"Helmut Lachenmann",
	"Luigi Nono",
	"Gérard Grisey",
}

func (s *Server) resolveMediaCDNColdProbeAsset(ctx context.Context, seq uint64) (mediaCDNProbeAsset, error) {
	return s.resolveMediaCDNCatalogAsset(ctx, seq, 0)
}

func (s *Server) resolveMediaCDNCatalogAsset(ctx context.Context, seq uint64, minSize int64, exclude ...mediaCDNProbeAsset) (mediaCDNProbeAsset, error) {
	if s.catalog == nil {
		return mediaCDNProbeAsset{}, errors.New("catalog service unavailable")
	}
	sf := "us"
	if s.accountStorefront != nil {
		if aSF, err := s.accountStorefront(ctx); err == nil && strings.TrimSpace(aSF) != "" {
			sf = strings.ToLower(strings.TrimSpace(aSF))
		}
	} else if def := strings.TrimSpace(s.currentConfig().Catalog.DefaultStorefront); def != "" {
		sf = strings.ToLower(def)
	}

	qIdx := int(seq % uint64(len(mediaCDNColdSearchQueries)))
	offset := int((seq/uint64(len(mediaCDNColdSearchQueries)))%3) * 10

	var lastErr error
	for attempt := 0; attempt < 2 && ctx.Err() == nil; attempt++ {
		term := mediaCDNColdSearchQueries[(qIdx+attempt)%len(mediaCDNColdSearchQueries)]
		res, err := s.catalog.Search(ctx, sf, term, []applemusic.SearchType{applemusic.SearchSongs}, 12, offset, "")
		if err != nil {
			continue
		}
		// Pick a long track (>= 4 min) so a 4 MiB mid-track Range starting at
		// 4 MiB stays well inside the ALAC payload. Search omits extendedAssetUrls,
		// so fetch SongMetadata for up to 3 long candidates to get enhancedHls.
		var cands []applemusic.Song
		for _, song := range res.Songs {
			if song.ID != "" && song.DurationInMillis >= 240_000 {
				cands = append(cands, song)
			}
		}
		if len(cands) == 0 {
			for _, song := range res.Songs {
				if song.ID != "" && song.DurationInMillis >= 150_000 {
					cands = append(cands, song)
				}
			}
		}
		for _, song := range cands[:min(len(cands), 3)] {
			if err := ctx.Err(); err != nil {
				return mediaCDNProbeAsset{}, err
			}
			if strings.TrimSpace(song.EnhancedHLS) == "" {
				full, err := s.catalog.SongMetadata(ctx, sf, song.ID)
				if err != nil || strings.TrimSpace(full.EnhancedHLS) == "" {
					continue
				}
				song = full
			}
			// A long recording can still compress below the segmentation
			// threshold. Try the next candidate within the same deadline.
			uri, host, err := resolveHLSMediaURI(ctx, strings.TrimSpace(song.EnhancedHLS), false, minSize)
			if err != nil {
				lastErr = err
				continue
			}
			asset := mediaCDNProbeAsset{
				URL: uri, Host: host, TrackID: song.ID, ISRC: song.ISRC,
				Label: strings.TrimSpace(song.Name), Storefront: sf,
				RangeStart: mediaCDNColdRangeOffset, RangeLen: mediaCDNColdRangeBytes, FetchedAt: time.Now(),
			}
			if validMediaCDNAsset(asset) && !asset.duplicates(exclude) {
				return asset, nil
			}
		}
	}
	if ctx.Err() != nil {
		return mediaCDNProbeAsset{}, ctx.Err()
	}
	if lastErr == nil {
		lastErr = errors.New("no suitable catalog probe track available")
	}
	return mediaCDNProbeAsset{}, lastErr
}

func defaultBenchmarkMediaCDNNode(ctx context.Context, cand mediaCDNCandidate, asset mediaCDNProbeAsset, transferCap time.Duration) mediaCDNBenchOutcome {
	parsed, err := url.Parse(asset.URL)
	if err != nil || parsed.Hostname() == "" {
		return mediaCDNBenchOutcome{}
	}
	host := parsed.Hostname()
	port := parsed.Port()
	if port == "" {
		port = mediaCDNProbeDefaultPort
	}
	dialer := &net.Dialer{Timeout: mediaCDNBenchmarkDialTimeout}
	tr := &http.Transport{
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   mediaCDNBenchmarkDialTimeout,
		ResponseHeaderTimeout: mediaCDNBenchmarkDialTimeout,
		ForceAttemptHTTP2:     false,
		TLSClientConfig: &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
		},
		DialContext: func(dctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(dctx, "tcp", net.JoinHostPort(cand.Addr.String(), port))
		},
	}
	defer tr.CloseIdleConnections()

	rangeLen := asset.RangeLen
	if rangeLen <= 0 {
		rangeLen = mediaCDNBenchmarkRangeBytes
	}
	rangeStart := max(int64(0), asset.RangeStart)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return mediaCDNBenchOutcome{}
	}
	req.Host = host
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", rangeStart, rangeStart+rangeLen-1))

	reqStart := time.Now()
	resp, err := (&http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return mediaCDNBenchOutcome{}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", rangeStart)) {
		return mediaCDNBenchOutcome{}
	}

	ttfbMS := time.Since(reqStart).Milliseconds()
	bodyStart := time.Now()
	if transferCap <= 0 {
		transferCap = mediaCDNBenchmarkTransferCap
	}
	deadlineTimer := time.AfterFunc(transferCap, func() {
		_ = resp.Body.Close()
	})
	defer deadlineTimer.Stop()

	totalBytes, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, rangeLen))
	elapsed := time.Since(bodyStart)
	// A partial transfer is expected only when our own sample timer fires.
	if ctx.Err() != nil || totalBytes < mediaCDNMinMeasuredBytes || (readErr != nil && elapsed < transferCap) {
		return mediaCDNBenchOutcome{}
	}
	if elapsed < 5*time.Millisecond {
		elapsed = 5 * time.Millisecond
	}
	mbps := (float64(totalBytes) / (1024 * 1024)) / elapsed.Seconds()
	xcache := resp.Header.Get("X-Cache")
	return mediaCDNBenchOutcome{
		OK:          true,
		LatencyMS:   max(int64(1), ttfbMS),
		SpeedMBps:   mbps,
		BytesTested: totalBytes,
		Via:         resp.Header.Get("Via"),
		Server:      resp.Header.Get("Server"),
		XCache:      xcache,
		CacheStatus: parseMediaCacheStatus(xcache, resp.Header.Get("Age")),
	}
}

func pickFinalistsFromClass(items []triagedMediaCDN, limit int, picked map[netip.Addr]bool) []triagedMediaCDN {
	var out []triagedMediaCDN
	usedSub := map[string]bool{}
	// A cluster of low-RTT siblings can otherwise exclude every local
	// edge from another provider before any media has been transferred.
	providers := map[string]bool{}
	for _, it := range items {
		if picked[it.cand.Addr] {
			providers[it.node.Provider] = true
		}
	}
	for _, it := range items {
		if len(out) >= limit {
			return out
		}
		a, provider := it.cand.Addr, it.node.Provider
		if !it.cand.Local || provider == "" || provider == "cdn" || providers[provider] || it.node.LatencyMS > mediaCDNFinalistMaxTriageMS {
			continue
		}
		providers[provider] = true
		usedSub[subnet24Key(a)] = true
		picked[a] = true
		out = append(out, it)
	}
	// Reserve one sibling of a low-latency edge even if there are
	// enough distinct subnets to fill the entire shortlist.
	var sibling bool
	for _, it := range items {
		if len(out) >= limit {
			return out
		}
		a := it.cand.Addr
		if picked[a] {
			continue
		}
		sub := subnet24Key(a)
		if usedSub[sub] {
			if sibling || limit < 3 {
				continue
			}
			sibling = true
		}
		usedSub[sub] = true
		picked[a] = true
		out = append(out, it)
	}
	for _, it := range items {
		if len(out) >= limit {
			return out
		}
		a := it.cand.Addr
		if picked[a] {
			continue
		}
		picked[a] = true
		out = append(out, it)
	}
	return out
}

func selectMediaCDNFinalists(reachable []triagedMediaCDN) []triagedMediaCDN {
	sorted := slices.Clone(reachable)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].node.LatencyMS != sorted[j].node.LatencyMS {
			return sorted[i].node.LatencyMS < sorted[j].node.LatencyMS
		}
		return sorted[i].node.IP < sorted[j].node.IP
	})

	picked := map[netip.Addr]bool{}
	var out []triagedMediaCDN

	domesticSlots, appleSlots := mediaCDNBenchmarkPerClass, mediaCDNBenchmarkPerClass
	for _, r := range sorted {
		if r.cand.Configured && len(out) < 3 && !picked[r.cand.Addr] {
			picked[r.cand.Addr] = true
			out = append(out, r)
			if r.node.Class == mediaCDNClassDomestic {
				domesticSlots--
			} else {
				appleSlots--
			}
		}
	}

	var domestic, apple []triagedMediaCDN
	for _, r := range sorted {
		if r.node.Class == mediaCDNClassDomestic {
			if r.node.LatencyMS <= mediaCDNFinalistMaxTriageMS || len(domestic) < 3 {
				domestic = append(domestic, r)
			}
		} else {
			if r.node.LatencyMS <= mediaCDNFinalistMaxTriageMS || len(apple) < 3 {
				apple = append(apple, r)
			}
		}
	}

	out = append(out, pickFinalistsFromClass(domestic, domesticSlots, picked)...)
	out = append(out, pickFinalistsFromClass(apple, appleSlots, picked)...)

	if len(out) < mediaCDNBenchmarkFinalists {
		out = append(out, pickFinalistsFromClass(sorted, mediaCDNBenchmarkFinalists-len(out), picked)...)
	}
	return out
}

// selectMediaCDNColdTargets picks up to 6 diverse finalists (up to 3 domestic
// + 3 Apple edges) for a second sample that may yield cache misses.
func selectMediaCDNColdTargets(measured []MediaCDNNodeResult) []string {
	var domestic, apple []MediaCDNNodeResult
	for _, n := range measured {
		if n.SpeedMBps <= 0 {
			continue
		}
		if n.Class == mediaCDNClassDomestic {
			domestic = append(domestic, n)
		} else {
			apple = append(apple, n)
		}
	}
	domPicks := pickDiverseNodes(domestic, mediaCDNColdPerClass, true)
	appPicks := pickDiverseNodes(apple, mediaCDNColdPerClass, false)

	var ips []string
	seen := map[string]bool{}
	add := func(list []MediaCDNNodeResult) {
		for _, n := range list {
			if n.SpeedMBps > 0 && !seen[n.IP] && len(ips) < mediaCDNColdFinalists {
				seen[n.IP] = true
				ips = append(ips, n.IP)
			}
		}
	}
	add(domPicks)
	add(appPicks)
	if len(ips) < mediaCDNColdFinalists {
		add(measured)
	}
	return ips
}

func sortMediaCDNNodes(nodes []MediaCDNNodeResult, bySpeed bool) {
	sort.Slice(nodes, func(i, j int) bool {
		if bySpeed {
			if nodes[i].SpeedMBps != nodes[j].SpeedMBps {
				return nodes[i].SpeedMBps > nodes[j].SpeedMBps
			}
		}
		if nodes[i].ColdMBps != nodes[j].ColdMBps {
			return nodes[i].ColdMBps > nodes[j].ColdMBps
		}
		if nodes[i].LatencyMS != nodes[j].LatencyMS {
			return nodes[i].LatencyMS < nodes[j].LatencyMS
		}
		return nodes[i].IP < nodes[j].IP
	})
}

func sortMediaCDNNodesByCold(nodes []MediaCDNNodeResult) []MediaCDNNodeResult {
	cp := slices.Clone(nodes)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].ColdMBps != cp[j].ColdMBps {
			return cp[i].ColdMBps > cp[j].ColdMBps
		}
		if cp[i].SpeedMBps != cp[j].SpeedMBps {
			return cp[i].SpeedMBps > cp[j].SpeedMBps
		}
		if cp[i].LatencyMS != cp[j].LatencyMS {
			return cp[i].LatencyMS < cp[j].LatencyMS
		}
		return cp[i].IP < cp[j].IP
	})
	return cp
}

func pickDiverseNodes(pool []MediaCDNNodeResult, maxN int, preferProviderDiversity bool) []MediaCDNNodeResult {
	if len(pool) == 0 || maxN <= 0 {
		return nil
	}
	var out []MediaCDNNodeResult
	usedIP := map[string]bool{}
	usedSub := map[string]bool{}
	usedProv := map[string]bool{}

	take := func(n MediaCDNNodeResult) {
		out = append(out, n)
		usedIP[n.IP] = true
		if a, err := netip.ParseAddr(n.IP); err == nil {
			usedSub[subnet24Key(a)] = true
		}
		if n.Provider != "" {
			usedProv[n.Provider] = true
		}
	}

	take(pool[0])

	for len(out) < maxN {
		var bestSame, bestDiff *MediaCDNNodeResult
		for i := range pool {
			n := &pool[i]
			if usedIP[n.IP] {
				continue
			}
			sub := n.IP
			if a, err := netip.ParseAddr(n.IP); err == nil {
				sub = subnet24Key(a)
			}
			if usedSub[sub] {
				continue
			}
			if bestSame == nil {
				bestSame = n
			}
			if preferProviderDiversity && n.Provider != "" && !usedProv[n.Provider] && bestDiff == nil {
				bestDiff = n
			}
		}
		if bestDiff != nil && bestSame != nil {
			if bestSame.SpeedMBps == 0 || bestDiff.SpeedMBps >= bestSame.SpeedMBps*0.70 {
				take(*bestDiff)
				continue
			}
		}
		if bestSame != nil {
			take(*bestSame)
			continue
		}
		added := false
		for i := range pool {
			if !usedIP[pool[i].IP] {
				take(pool[i])
				added = true
				break
			}
		}
		if !added {
			break
		}
	}
	return out
}

func canonicalIPSetKey(ips []string) string {
	cp := slices.Clone(ips)
	slices.Sort(cp)
	return strings.Join(cp, ",")
}

func buildMediaCDNPreset(id string, nodes []MediaCDNNodeResult) MediaCDNPreset {
	ips := make([]string, 0, len(nodes))
	var peak, sum, bestCold float64
	var speedCount int
	bestMS := int64(0)
	for _, n := range nodes {
		ips = append(ips, n.IP)
		if n.SpeedMBps > peak {
			peak = n.SpeedMBps
		}
		if n.SpeedMBps > 0 {
			sum += n.SpeedMBps
			speedCount++
		}
		if n.ColdCache == "miss" && n.ColdMBps > bestCold {
			bestCold = n.ColdMBps
		}
		if n.LatencyMS > 0 && (bestMS == 0 || n.LatencyMS < bestMS) {
			bestMS = n.LatencyMS
		}
	}
	avg := 0.0
	if speedCount > 0 {
		avg = round1(sum / float64(speedCount))
	}
	return MediaCDNPreset{
		ID:       id,
		IPs:      ips,
		Value:    strings.Join(ips, ", "),
		PeakMBps: round1(peak),
		AvgMBps:  avg,
		ColdMBps: round1(bestCold),
		BestMS:   bestMS,
	}
}

// synthesizeMediaCDNPresets proposes contenders only. Single-edge rates cannot
// predict a pool's throughput, and every pinned IP participates in rotation.
func synthesizeMediaCDNPresets(nodes []MediaCDNNodeResult, throughputTested, coldTested bool) []MediaCDNPreset {
	if len(nodes) == 0 {
		return nil
	}
	if !throughputTested {
		return []MediaCDNPreset{buildMediaCDNPreset("latency", pickDiverseNodes(nodes, 3, false))}
	}

	// Keep the spread pool competitive even if one class is much slower.
	// Sort before filtering so this also works with unsorted discovery results.
	hot := slices.Clone(nodes)
	sortMediaCDNNodes(hot, true)
	peak := hot[0].SpeedMBps
	if peak <= 0 {
		return nil
	}
	var pools []MediaCDNPreset
	seen := make(map[string]bool)
	add := func(id string, members []MediaCDNNodeResult) {
		p := buildMediaCDNPreset(id, members)
		key := canonicalIPSetKey(p.IPs)
		if len(p.IPs) > 0 && !seen[key] {
			seen[key] = true
			pools = append(pools, p)
		}
	}

	cut := len(hot)
	for i, n := range hot {
		if n.SpeedMBps < peak*0.7 {
			cut = i
			break
		}
	}
	fast := pickDiverseNodes(hot[:cut], 3, true)
	add(mediaCDNPresetFast, fast)
	add(mediaCDNPresetSingle, hot[:1])

	// Adjacent addresses can have independent per-IP limits. Give the
	// strongest pair a chance even if a single outlier ruled out both
	// members for the spread pool. Avoid pairs with a slow second edge.
	first := make(map[string]MediaCDNNodeResult)
	for _, n := range hot {
		if n.SpeedMBps <= 0 {
			break
		}
		addr, err := netip.ParseAddr(n.IP)
		if err != nil {
			continue
		}
		sub := subnet24Key(addr)
		if peer, ok := first[sub]; ok {
			if n.SpeedMBps >= peer.SpeedMBps*0.7 {
				add(mediaCDNPresetSubnet, []MediaCDNNodeResult{peer, n})
				break
			}
			continue
		}
		first[sub] = n
	}

	if coldTested {
		var misses []MediaCDNNodeResult
		for _, n := range nodes {
			if n.ColdCache == "miss" && n.ColdMBps > 0 && n.SpeedMBps > 0 {
				misses = append(misses, n)
			}
		}
		if len(misses) > 0 {
			misses = sortMediaCDNNodesByCold(misses)
			// Only add a mixed pool if its extra member brings new evidence.
			mix := slices.Clone(fast[:min(2, len(fast))])
			if !slices.ContainsFunc(mix, func(n MediaCDNNodeResult) bool { return n.IP == misses[0].IP }) {
				add(mediaCDNPresetBalanced, append(mix, misses[0]))
			}
			best := misses[0].ColdMBps
			misses = slices.DeleteFunc(misses, func(n MediaCDNNodeResult) bool { return n.ColdMBps < best*0.7 })
			add(mediaCDNPresetStable, pickDiverseNodes(misses, 3, false))
		}
	}
	return pools
}
