package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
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
	mediaCDNPoolMinSample    = 1 << 20
	mediaCDNPoolMaxSample    = 12 << 20
)

type mediaCDNPoolBenchmark func(context.Context, mediaCDNProbeAsset, []netip.Addr, int64) float64

// Use the same media object within each round, a common byte target and
// fresh connections for every route. Rotate the starting route each round
// to avoid giving one route every first fetch. Only one trial runs at once.
func compareMediaCDNPools(ctx context.Context, asset mediaCDNProbeAsset, current string, proposals []MediaCDNPreset, bench mediaCDNPoolBenchmark, progress func(int, int)) []MediaCDNPreset {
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
	target := int64(mediaCDNPoolMinSample)
	for target < mediaCDNPoolMaxSample {
		next := min(2*target, mediaCDNPoolMaxSample)
		if float64(next)/(1<<20) > 2*peak {
			break
		}
		target = next
	}
	total := len(pools) * mediaCDNPoolRounds
	progress(0, total)
	// Round the stride to the nearest third. For two routes this gives
	// AB, BA, AB instead of making A start both of the first two rounds.
	stride := (len(pools) + mediaCDNPoolRounds/2) / mediaCDNPoolRounds
	for round := range mediaCDNPoolRounds {
		for step := range pools {
			if ctx.Err() != nil {
				return nil
			}
			i := (step + round*stride) % len(pools)
			p := &pools[i]
			addrs, err := config.ParseMediaCDNIPs(p.Value)
			if err != nil {
				return nil
			}
			trial, cancel := context.WithTimeout(ctx, mediaCDNPoolTrialTimeout)
			speed := bench(trial, asset, addrs, target)
			timedOut := trial.Err() == context.DeadlineExceeded
			cancel()
			if ctx.Err() != nil {
				return nil
			}
			p.Samples = append(p.Samples, speed)
			p.Timeouts = append(p.Timeouts, timedOut)
			progress(round*len(pools)+step+1, total)
		}
	}
	return rankMediaCDNPools(pools, original)
}

// transferCost estimates seconds to transfer one MiB in each round. A
// failed transfer is never cheaper than a completed or measured partial one.
func (p MediaCDNPreset) transferCost() float64 {
	var seconds float64
	for _, speed := range p.Samples {
		if speed <= 0 {
			return math.Inf(1)
		}
		seconds += 1 / speed
	}
	return seconds
}

// A challenger must win on the median and in at least two of the three
// paired rounds. Prefer not changing a working configuration for noise.
func beatsMediaCDNPool(challenger, baseline MediaCDNPreset) bool {
	if challenger.PoolMBps*10 < baseline.PoolMBps*11 || challenger.transferCost() >= baseline.transferCost() {
		return false
	}
	wins := 0
	for i, speed := range challenger.Samples {
		base := baseline.Samples[i]
		// A partial sample can beat another partial or a failure, but
		// cannot claim a paired win over a completed transfer.
		if speed*10 >= base*11 && (!challenger.timedOut(i) || baseline.timedOut(i) || base == 0) {
			wins++
		}
	}
	return wins >= 2
}

func (p MediaCDNPreset) timedOut(i int) bool {
	return i < len(p.Timeouts) && p.Timeouts[i]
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
		// Once the controls are beaten, prefer the lowest total time
		// over a marginally higher median with a long stall.
		if p.transferCost() >= pools[winner].transferCost() {
			continue
		}
		if beatsMediaCDNPool(p, pools[original]) && beatsMediaCDNPool(p, pools[0]) {
			winner = i
		}
	}

	// Keep both controls among the first three, then offer the remaining
	// measured routes in descending speed order as manual alternatives.
	var result []MediaCDNPreset
	add := func(p MediaCDNPreset) {
		// Keep the controls visible even when their samples are inconclusive.
		if p.PoolMBps <= 0 && p.ID != mediaCDNPresetDNS && p.ID != mediaCDNPresetCurrent {
			return
		}
		if slices.ContainsFunc(result, func(r MediaCDNPreset) bool { return p.ID == r.ID }) {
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
	if !validMediaCDNAsset(asset) {
		return 0
	}
	client, closeIdle := mediaCDNPoolClient(ips)
	defer closeIdle()
	return sampleMediaCDNPool(ctx, client, asset.URL, target)
}

func validMediaCDNAsset(asset mediaCDNProbeAsset) bool {
	u, err := url.Parse(asset.URL)
	return err == nil && u.Scheme == "https" && slices.Contains(cdnhttp.DefaultMediaCDNHosts(), u.Hostname())
}

func mediaCDNPoolClient(ips []netip.Addr) (*http.Client, func()) {
	edge := cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{
		MaxParallel:           cdnhttp.DefaultPerTrackSegments,
		PinnedIPs:             func() []netip.Addr { return ips },
		DialTimeout:           mediaCDNBenchmarkDialTimeout,
		TLSHandshakeTimeout:   mediaCDNBenchmarkDialTimeout,
		ResponseHeaderTimeout: mediaCDNBenchmarkDialTimeout,
	})
	client := edge.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, edge.CloseIdleConnections
}

func mediaCDNSampler(client *http.Client, target int64) *cdnhttp.SegmentedDownloader {
	return cdnhttp.NewSegmentedDownloader(cdnhttp.SegmentedOptions{
		Client: client, ChunkBytes: target / cdnhttp.DefaultPerTrackSegments,
		SyncEvery: -1,
	})
}

func sampleMediaCDNPool(ctx context.Context, client *http.Client, uri string, target int64) float64 {
	return sampleMediaCDNTrack(ctx, mediaCDNSampler(client, target), uri, target)
}

func sampleMediaCDNTrack(ctx context.Context, dl *cdnhttp.SegmentedDownloader, uri string, target int64) float64 {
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
	trial, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	// OnProgress is serialized by the downloader and includes out-of-order
	// bytes that have not reached the checkpoint yet.
	var received int64
	start := time.Now()
	res, err := dl.DownloadToFile(trial, uri, filepath.Join(dir, "probe"), cdnhttp.DownloadOptions{
		OnProgress: func(done, total int64) {
			if total < cdnhttp.DefaultMinSegmentedBytes {
				stop(errors.New("probe media too small for segmented downloads"))
				return
			}
			received = done
			if done >= target && total > target {
				stop(errPoolSampleComplete)
			}
		},
	})
	elapsed := time.Since(start)
	if elapsed <= 0 {
		return 0
	}
	switch context.Cause(trial) {
	case errPoolSampleComplete:
		// Cap concurrent reads at the common target for all routes.
	case context.DeadlineExceeded:
		// A slow but working route can still provide a useful throughput
		// measurement. Include setup and all stalled time in its cost.
		if received < mediaCDNPoolMinSample {
			return 0
		}
		target = min(received, target)
	default:
		if ctx.Err() != nil || err != nil || !res.Segmented || res.Written != res.Total || res.Total < target {
			return 0
		}
	}
	return float64(target) / (1 << 20) / elapsed.Seconds()
}
