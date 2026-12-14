package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"

	"amdl/internal/config"
)

const (
	mediaCDNPoolRounds       = 3
	mediaCDNPoolTrialTimeout = 3 * time.Second
	mediaCDNPoolMaxSample    = 16 << 20
)

type mediaCDNPoolBenchmark func(context.Context, mediaCDNProbeAsset, []netip.Addr, int64) float64

// Use the same media object within each round, a common byte target and
// fresh connections for every route. Rotate the starting route each round
// to avoid giving one route every first fetch. Only one trial runs at once.
func compareMediaCDNPools(ctx context.Context, trials [mediaCDNPoolRounds]mediaCDNProbeAsset, current string, proposals []MediaCDNPreset, bench mediaCDNPoolBenchmark, progress func(int, int)) []MediaCDNPreset {
	if bench == nil {
		bench = benchmarkMediaCDNPool
	}
	pools := []MediaCDNPreset{{ID: mediaCDNPresetDNS, IPs: []string{}}}
	original := 0
	if current != "" {
		addrs, err := config.ParseMediaCDNIPs(current)
		if err != nil {
			return nil
		}
		var ips []string
		for _, a := range addrs {
			ips = append(ips, a.String())
		}
		original = 1
		pools = append(pools, MediaCDNPreset{ID: mediaCDNPresetCurrent, IPs: ips, Value: strings.Join(ips, ", ")})
	}
	key := canonicalIPSetKey(pools[original].IPs)
	var peak float64
	for _, p := range proposals {
		peak = max(peak, p.PeakMBps)
		if canonicalIPSetKey(p.IPs) != key {
			pools = append(pools, p)
		}
	}

	// Scale down for slower links, without changing the target mid-comparison.
	target := int64(mediaCDNPoolMaxSample)
	for target > 1<<20 && float64(target)/(1<<20) > 2*peak {
		target /= 2
	}
	total := len(pools) * mediaCDNPoolRounds
	progress(0, total)
	for round, asset := range trials {
		for step := range pools {
			if ctx.Err() != nil {
				return nil
			}
			i := (step + round*len(pools)/mediaCDNPoolRounds) % len(pools)
			p := &pools[i]
			addrs, err := config.ParseMediaCDNIPs(p.Value)
			if err != nil {
				return nil
			}
			trial, cancel := context.WithTimeout(ctx, mediaCDNPoolTrialTimeout)
			speed := bench(trial, asset, addrs, target)
			cancel()
			p.Samples = append(p.Samples, speed)
			progress(round*len(pools)+step+1, total)
		}
	}
	return rankMediaCDNPools(pools, original)
}

// A challenger must win on the median and in at least two of the three
// paired rounds. Prefer not changing a working configuration for noise.
func beatsMediaCDNPool(challenger, baseline MediaCDNPreset) bool {
	if slices.Contains(challenger.Samples, 0) || challenger.PoolMBps*10 < baseline.PoolMBps*11 {
		return false
	}
	// Also compare the time to transfer equal amounts of data. A long
	// stall can outweigh two wins even when the median looks excellent.
	wins := 0
	var challengerTime, baselineTime float64
	for i, speed := range challenger.Samples {
		base := baseline.Samples[i]
		if speed*10 >= base*11 {
			wins++
		}
		challengerTime += 1 / speed
		if base > 0 {
			baselineTime += 1 / base
		}
	}
	return wins >= 2 && (slices.Contains(baseline.Samples, 0) || challengerTime < baselineTime)
}

func rankMediaCDNPools(pools []MediaCDNPreset, original int) []MediaCDNPreset {
	// Median over all attempts, with failures recorded as zero. Never
	// recommend a route on the strength of a single successful burst.
	for i := range pools {
		p := &pools[i]
		samples := slices.Clone(p.Samples)
		slices.Sort(samples)
		p.PoolMBps = samples[1]
	}
	winner := original
	if original != 0 && pools[0].PoolMBps > 0 && beatsMediaCDNPool(pools[0], pools[original]) {
		winner = 0
	}
	for i := original + 1; i < len(pools); i++ {
		p := pools[i]
		if p.PoolMBps <= pools[winner].PoolMBps {
			continue
		}
		if beatsMediaCDNPool(p, pools[original]) && beatsMediaCDNPool(p, pools[0]) {
			winner = i
		}
	}

	// Keep the comparison visible even if a baseline ranks outside the
	// fastest three. The settings drawer has room for three cards.
	var result []MediaCDNPreset
	add := func(p MediaCDNPreset) {
		// A control that timed out is evidence too. Keep its individual
		// attempts visible instead of filling the slot with another route.
		if p.PoolMBps <= 0 && p.ID != mediaCDNPresetDNS && p.ID != mediaCDNPresetCurrent {
			return
		}
		if len(result) == 3 || slices.ContainsFunc(result, func(r MediaCDNPreset) bool { return p.ID == r.ID }) {
			return
		}
		p.PoolMBps = round1(p.PoolMBps)
		for j := range p.Samples {
			p.Samples[j] = round1(p.Samples[j])
		}
		result = append(result, p)
	}
	pools[winner].Recommended = pools[winner].PoolMBps > 0
	add(pools[winner])
	add(pools[original])
	add(pools[0])
	sort.SliceStable(pools, func(i, j int) bool { return pools[i].PoolMBps > pools[j].PoolMBps })
	for _, p := range pools {
		add(p)
	}
	return result
}

var errPoolSampleComplete = errors.New("CDN sample complete")

// Use the same pinned round-robin transport and segmented downloader as
// normal transfers. DownloadToMemory is single-stream, so use a private
// disposable checkpoint instead. Stop on aggregate progress across streams,
// not bytes flushed in file order. Never retain media or log signed URLs.
func benchmarkMediaCDNPool(ctx context.Context, asset mediaCDNProbeAsset, ips []netip.Addr, target int64) float64 {
	u, err := url.Parse(asset.URL)
	if err != nil || u.Scheme != "https" || !slices.Contains(cdnhttp.DefaultMediaCDNHosts(), u.Hostname()) {
		return 0
	}
	edge := cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		MaxParallel:           cdnhttp.DefaultPerTrackSegments,
		PinnedIPs:             func() []netip.Addr { return ips },
		DialTimeout:           mediaCDNBenchmarkDialTimeout,
		TLSHandshakeTimeout:   mediaCDNBenchmarkDialTimeout,
		ResponseHeaderTimeout: mediaCDNBenchmarkDialTimeout,
	})
	defer edge.CloseIdleConnections()
	client := edge.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return sampleMediaCDNPool(ctx, client, asset.URL, target)
}

func sampleMediaCDNPool(ctx context.Context, client *http.Client, uri string, target int64) float64 {
	dir, err := os.MkdirTemp("", "amdl-cdn-")
	if err != nil {
		slog.Warn("creating CDN benchmark checkpoint", "error", err)
		return 0
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			slog.Warn("removing CDN benchmark checkpoint", "error", err)
		}
	}()
	dl := cdnhttp.NewSegmentedDownloader(cdnhttp.SegmentedOptions{
		Client: client, ChunkBytes: target / cdnhttp.DefaultPerTrackSegments,
		MinBytes: target, SyncEvery: -1,
	})
	trial, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	start := time.Now()
	res, err := dl.DownloadToFile(trial, uri, filepath.Join(dir, "probe"), cdnhttp.DownloadOptions{
		OnProgress: func(done, total int64) {
			if total <= 0 {
				stop(errors.New("missing media length"))
			} else if done >= target && total > target {
				stop(errPoolSampleComplete)
			}
		},
	})
	elapsed := time.Since(start)
	if ctx.Err() != nil || elapsed <= 0 {
		return 0
	}
	if context.Cause(trial) != errPoolSampleComplete {
		if err != nil || res.Written < 1<<20 || res.Written != res.Total {
			return 0
		}
		target = res.Written
	}
	return float64(target) / (1 << 20) / elapsed.Seconds()
}
