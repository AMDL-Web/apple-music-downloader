package api

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"time"
)

const mediaCDNResultTTL = 15 * time.Minute

type mediaCDNNetwork struct {
	v4, v6, edge netip.Addr
}

// Ask the kernel which source addresses it would use for the default paths
// and one verified media edge. A split tunnel may route only the latter.
// Reuse the same numeric destination throughout the measurement's lifetime.
// CDN DNS answers can rotate between unrelated subnets on a stationary host.
func currentMediaCDNNetwork(edge netip.Addr) mediaCDNNetwork {
	return mediaCDNNetwork{
		v4:   mediaCDNSource(netip.MustParseAddr("192.0.2.1")),
		v6:   mediaCDNSource(netip.MustParseAddr("2001:db8::1")),
		edge: mediaCDNSource(edge),
	}
}

// Connecting UDP sends no payload. Source addresses stay in memory. Ignore
// IPv6 privacy address rotation within a /64. The TTL bounds reuse when a
// change behind the same NAT is invisible to the backend.
func mediaCDNSource(dst netip.Addr) netip.Addr {
	if !dst.IsValid() {
		return netip.Addr{}
	}
	conn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(dst, 443)))
	if err != nil {
		return netip.Addr{}
	}
	src := conn.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
	_ = conn.Close()
	if src.Is6() {
		return netip.PrefixFrom(src, 64).Masked().Addr()
	}
	return src
}

func (s *Server) mediaCDNNow() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// Called with mu held. Invalidation is sticky even if the old network returns.
// Polling can stop a mixed-network run early. Always check again on completion
// and when serving results, including the read immediately before Apply.
func (o *mediaCDNOptimizer) invalidateIfStale(now time.Time, force bool) bool {
	var reason string
	switch o.snap.State {
	case mediaCDNOptimizeStateStale:
		// A handoff between networks may briefly leave the machine with
		// no route. Save the one automatic retry for when a route returns.
		if o.snap.Note == "offline" && o.network(o.edge) != (mediaCDNNetwork{}) {
			o.snap.Note = "network_changed"
		}
		return true
	case mediaCDNOptimizeStateCompleted:
		if t := o.snap.MeasuredAt; t == nil || now.Before(*t) || now.Sub(*t) >= mediaCDNResultTTL {
			reason = "expired"
		}
	case mediaCDNOptimizeStateRunning:
		if !force && now.Sub(o.networkCheckedAt) < 2*time.Second {
			return false
		}
	default:
		return false
	}
	o.networkCheckedAt = now
	// A laptop may resume on a new network after the result has also
	// expired. Prefer the actionable change so the open drawer can retest.
	if current := o.network(o.edge); current != o.startedOn {
		reason = "network_changed"
		if current == (mediaCDNNetwork{}) {
			reason = "offline"
		}
	}
	if reason == "" {
		return false
	}
	o.expire(reason)
	return true
}

func (o *mediaCDNOptimizer) expire(reason string) {
	if o.cancel != nil {
		o.cancel()
		o.cancel = nil
	}
	o.snap = MediaCDNOptimizeSnapshot{
		State:   mediaCDNOptimizeStateStale,
		Note:    reason,
		Presets: []MediaCDNPreset{},
		Nodes:   []MediaCDNNodeResult{},
	}
}

// Clearing a pinned route relies on the system resolver returning the
// edges that won validation. A different IP in the same subnet is normal.
// If none of the measured subnets remain, withdraw just this recommendation
// without triggering a bandwidth test every time DNS rotates.
func sharesMediaCDNSubnet(before, after []netip.Addr) bool {
	for _, a := range before {
		for _, b := range after {
			if subnet24Key(a) == subnet24Key(b) {
				return true
			}
		}
	}
	return false
}

func cloneMediaCDNDNSPeers(src map[string][]netip.Addr) map[string][]netip.Addr {
	if len(src) == 0 {
		return nil
	}
	dst := make(map[string][]netip.Addr, len(src))
	for host, addrs := range src {
		dst[host] = slices.Clone(addrs)
	}
	return dst
}

func sharesMediaCDNDNSPeers(ctx context.Context, validated map[string][]netip.Addr, lookup func(context.Context, string) []netip.Addr) bool {
	if len(validated) == 0 {
		return false
	}
	for host, tested := range validated {
		if len(tested) == 0 || ctx.Err() != nil {
			return false
		}
		current := lookup(ctx, host)
		if ctx.Err() != nil || !sharesMediaCDNSubnet(tested, current) {
			return false
		}
	}
	return true
}

func lookupMediaCDNDNS(ctx context.Context, host string) []netip.Addr {
	if host == "" {
		host = mediaCDNProbeHost
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	addrs, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	return addrs
}

func (o *mediaCDNOptimizer) snapshot(ctx context.Context, now func() time.Time) MediaCDNOptimizeSnapshot {
	o.mu.Lock()
	// Read the clock under the same lock as the measurement. Otherwise a
	// concurrent completion could appear to be dated in the future.
	o.invalidateIfStale(now(), false)
	if o.snap.State != mediaCDNOptimizeStateCompleted || len(o.validatedDNS) == 0 {
		defer o.mu.Unlock()
		return cloneMediaCDNOptimizeSnapshot(o.snap)
	}
	id, validated := o.runID, cloneMediaCDNDNSPeers(o.validatedDNS)
	o.mu.Unlock()

	// Avoid holding the lock across DNS. The user can close or restart the
	// optimizer during this lookup. Never expire a newer run or a cancelled GET.
	fresh := sharesMediaCDNDNSPeers(ctx, validated, o.lookupDNS)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.runID == id && o.snap.State == mediaCDNOptimizeStateCompleted &&
		!o.invalidateIfStale(now(), false) && ctx.Err() == nil && !fresh {
		o.expire("dns_changed")
	}
	return cloneMediaCDNOptimizeSnapshot(o.snap)
}
