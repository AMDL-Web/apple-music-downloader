package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

const (
	mediaCDNValidationTracks   = 4
	mediaCDNValidationRounds   = 2
	mediaCDNValidationMaxBytes = 4 << 20
	mediaCDNValidationTimeout  = 4 * time.Second
)

type mediaCDNValidationBenchmark func(context.Context, []mediaCDNProbeAsset, []netip.Addr, int64) (float64, map[string][]netip.Addr)

type mediaCDNValidation struct {
	status string
	tracks []string
	target int64
	dns    map[string][]netip.Addr
}

// rankMediaCDNPools puts a winning challenger first, followed by the original
// route, then DNS if distinct. Only these routes participate in the holdout.
// Keep the short trials visible even if the independent check cannot finish.
func (s *Server) validateMediaCDNSwitch(ctx context.Context, opt *mediaCDNOptimizer, seq uint64, hot, cold mediaCDNProbeAsset, ranked []MediaCDNPreset, progress func(int, int)) mediaCDNValidation {
	routes := ranked[:2]
	if len(ranked) > 2 && ranked[2].ID == mediaCDNPresetDNS {
		routes = ranked[:3]
	}
	check := s.compareMediaCDNValidation(ctx, opt, seq, hot, cold, routes, progress)
	if check.status != "passed" {
		routes[0].Recommended = false
		routes[0], routes[1] = routes[1], routes[0]
		routes[0].Recommended = check.status == "rejected" && routes[0].PoolMBps > 0
	}
	return check
}

func (s *Server) compareMediaCDNValidation(ctx context.Context, opt *mediaCDNOptimizer, seq uint64, hot, cold mediaCDNProbeAsset, routes []MediaCDNPreset, progress func(int, int)) mediaCDNValidation {
	check := mediaCDNValidation{status: "unavailable"}
	total := len(routes) * mediaCDNValidationRounds
	progress(0, total)
	// Leave time to publish an inconclusive result if the earlier phases
	// consumed most of the run's budget.
	if end, ok := ctx.Deadline(); ok {
		capped, cancel := context.WithDeadline(ctx, end.Add(-500*time.Millisecond))
		defer cancel()
		ctx = capped
	}
	resolve := opt.resolveValidation
	if resolve == nil {
		resolve = s.resolveMediaCDNValidationAssets
	}
	resolveCtx, stop := context.WithTimeout(ctx, 8*time.Second)
	tracks := resolve(resolveCtx, seq, hot, cold)
	stop()
	if len(tracks) != mediaCDNValidationTracks || ctx.Err() != nil {
		return check
	}
	for _, a := range tracks {
		check.tracks = append(check.tracks, a.Label)
	}

	// Aim for about two seconds on the slower route. All tracks get
	// exactly the same byte target across routes and rounds.
	slowest := routes[0].PoolMBps
	for _, route := range routes[1:] {
		slowest = min(slowest, route.PoolMBps)
	}
	check.target = mediaCDNPoolMinSample
	for check.target < mediaCDNValidationMaxBytes && float64(2*check.target*mediaCDNValidationTracks)/(1<<20) <= 2*slowest {
		check.target *= 2
	}
	bench := opt.benchValidation
	if bench == nil {
		bench = benchmarkMediaCDNTracks
	}
	// Record the actual DNS-route peers that served the validation trials
	// when DNS would remove an existing pin. Untested DNS answers must not
	// keep the result fresh after the tested subnets disappear.
	var dnsPeers map[string][]netip.Addr
	for round := range mediaCDNValidationRounds {
		for step := range routes {
			if ctx.Err() != nil {
				return check
			}
			i := step
			if round == 1 {
				i = len(routes) - 1 - step
			}
			p := &routes[i]
			ips, err := config.ParseMediaCDNIPs(p.Value)
			if err != nil {
				return check
			}
			trial, cancel := context.WithTimeout(ctx, mediaCDNValidationTimeout)
			rate, peers := bench(trial, tracks, ips, check.target)
			complete := trial.Err() == nil && rate > 0
			cancel()
			progress(round*len(routes)+step+1, total)
			if !complete {
				return check
			}
			if p.ID == mediaCDNPresetDNS && routes[0].ID == mediaCDNPresetDNS {
				dnsPeers = mergeMediaCDNDNSPeers(dnsPeers, peers)
			}
			p.ValidationMBps = append(p.ValidationMBps, rate)
		}
	}
	if routes[0].ID == mediaCDNPresetDNS {
		if !hasValidatedDNSPeers(tracks, dnsPeers) {
			return check
		}
		check.dns = dnsPeers
	}
	check.status = "passed"
	for _, control := range routes[1:] {
		for i, rate := range routes[0].ValidationMBps {
			if rate*10 < control.ValidationMBps[i]*11 {
				check.status = "rejected"
			}
		}
	}
	return check
}

type mediaCDNPeerTracker struct {
	base  http.RoundTripper
	mu    sync.Mutex
	peers map[string][]netip.Addr
}

func (t *mediaCDNPeerTracker) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn == nil || info.Conn.RemoteAddr() == nil || host == "" {
				return
			}
			var addr netip.Addr
			if ta, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				addr = ta.AddrPort().Addr().Unmap()
			} else if ap, err := netip.ParseAddrPort(info.Conn.RemoteAddr().String()); err == nil {
				addr = ap.Addr().Unmap()
			}
			if !addr.IsValid() {
				return
			}
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.peers == nil {
				t.peers = map[string][]netip.Addr{}
			}
			if !slices.Contains(t.peers[host], addr) {
				t.peers[host] = append(t.peers[host], addr)
			}
		},
	}
	return t.base.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}

func (t *mediaCDNPeerTracker) snapshot() map[string][]netip.Addr {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cloneMediaCDNDNSPeers(t.peers)
}

func mergeMediaCDNDNSPeers(dst, src map[string][]netip.Addr) map[string][]netip.Addr {
	for host, addrs := range src {
		if host == "" || len(addrs) == 0 {
			continue
		}
		if dst == nil {
			dst = map[string][]netip.Addr{}
		}
		for _, addr := range addrs {
			if addr.IsValid() && !slices.Contains(dst[host], addr) {
				dst[host] = append(dst[host], addr)
			}
		}
	}
	return dst
}

func hasValidatedDNSPeers(tracks []mediaCDNProbeAsset, peers map[string][]netip.Addr) bool {
	if len(peers) == 0 {
		return false
	}
	for _, track := range tracks {
		u, err := url.Parse(track.URL)
		if err != nil || u.Hostname() == "" {
			continue
		}
		if len(peers[u.Hostname()]) == 0 {
			return false
		}
	}
	return true
}

func benchmarkMediaCDNTracks(ctx context.Context, tracks []mediaCDNProbeAsset, ips []netip.Addr, target int64) (float64, map[string][]netip.Addr) {
	if len(tracks) != mediaCDNValidationTracks {
		return 0, nil
	}
	for _, track := range tracks {
		if !validMediaCDNAsset(track) {
			return 0, nil
		}
	}
	client, closeIdle := mediaCDNPoolClient(ips)
	defer closeIdle()
	var tracker *mediaCDNPeerTracker
	if len(ips) == 0 {
		tracker = &mediaCDNPeerTracker{base: client.Transport}
		client.Transport = tracker
	}
	rate := sampleMediaCDNTracks(ctx, mediaCDNSampler(client, target), tracks, target)
	if rate <= 0 || tracker == nil {
		return rate, nil
	}
	return rate, tracker.snapshot()
}

// One downloader per route shares its connection and byte budgets across the
// tracks. Time the whole batch through the last completion. Summing individual
// rates would hide a slow final track. Partial trials cannot confirm a switch.
func sampleMediaCDNTracks(ctx context.Context, dl *cdnhttp.SegmentedDownloader, tracks []mediaCDNProbeAsset, target int64) float64 {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	start := time.Now()
	for _, track := range tracks {
		wg.Go(func() {
			if sampleMediaCDNTrack(ctx, dl, track.URL, target) <= 0 {
				stop()
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)
	if ctx.Err() != nil || elapsed <= 0 {
		return 0
	}
	return float64(int64(len(tracks))*target) / (1 << 20) / elapsed.Seconds()
}

func sameMediaCDNTrack(a, b mediaCDNProbeAsset) bool {
	if (a.TrackID != "" && a.TrackID == b.TrackID) || (a.ISRC != "" && a.ISRC == b.ISRC) {
		return true
	}
	// Signed query strings and hostnames can differ for the same object.
	u, err := url.Parse(a.URL)
	v, otherErr := url.Parse(b.URL)
	return err == nil && otherErr == nil && u.Path != "" && u.Path == v.Path
}

func (a mediaCDNProbeAsset) duplicates(others []mediaCDNProbeAsset) bool {
	return slices.ContainsFunc(others, func(b mediaCDNProbeAsset) bool { return sameMediaCDNTrack(a, b) })
}

// Use two chart tracks and two independent catalog recordings. Chart hits
// alone can hide slow transfers on less popular tracks. A catalog lookup
// may consume two adjacent search terms. Start beyond the earlier probe.
func (s *Server) resolveMediaCDNValidationAssets(ctx context.Context, seq uint64, hot, cold mediaCDNProbeAsset) []mediaCDNProbeAsset {
	if s.catalog == nil || hot.Storefront == "" {
		return nil
	}
	var catalog [2]mediaCDNProbeAsset
	var wg sync.WaitGroup
	for i := range catalog {
		wg.Go(func() {
			track, err := s.resolveMediaCDNCatalogAsset(ctx, seq+uint64(2*(i+1)), cdnhttp.DefaultMinSegmentedBytes, hot, cold)
			if err == nil {
				catalog[i] = track
			}
		})
	}
	var songs []applemusic.Song
	if charts, ok := s.catalog.(mediaCDNChartCatalog); ok {
		songs, _ = charts.ChartSongs(ctx, hot.Storefront, 12)
	}
	if len(songs) == 0 {
		if res, err := s.catalog.Search(ctx, hot.Storefront, "top hits", []applemusic.SearchType{applemusic.SearchSongs}, 10, 0, ""); err == nil {
			songs = res.Songs
		}
	}
	wg.Wait()
	seen := []mediaCDNProbeAsset{hot, cold}
	for _, a := range catalog {
		if !validMediaCDNAsset(a) || a.duplicates(seen) {
			return nil
		}
		seen = append(seen, a)
	}
	attempts := 0
	for i := range songs {
		if ctx.Err() != nil || attempts >= 5 {
			break
		}
		song := songs[(int(seq%uint64(len(songs)))+i)%len(songs)]
		if song.EnhancedHLS == "" || song.DurationInMillis < 120_000 {
			continue
		}
		a := mediaCDNProbeAsset{TrackID: song.ID, ISRC: song.ISRC, Label: strings.TrimSpace(song.Name), Storefront: hot.Storefront}
		if a.duplicates(seen) {
			continue
		}
		attempts++
		uri, host, err := resolveHLSMediaURI(ctx, strings.TrimSpace(song.EnhancedHLS), true, cdnhttp.DefaultMinSegmentedBytes)
		a.URL, a.Host = uri, host
		if err != nil || !validMediaCDNAsset(a) || a.duplicates(seen) {
			continue
		}
		seen = append(seen, a)
		if len(seen) == 2+mediaCDNValidationTracks {
			return seen[2:]
		}
	}
	return nil
}
