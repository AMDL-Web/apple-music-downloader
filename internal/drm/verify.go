package drm

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playready"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

// ProbeProvider resolves a single account and its public storefront chart.
// Downloads only require LiveProvider; they do not need chart access.
type ProbeProvider interface {
	LiveProvider
	ProbeAccount(context.Context) (context.Context, string)
	ChartMusicVideoIDs(context.Context, string, bool) ([]string, error)
}

// LiveProvider supplies authenticated Apple Music MV manifest and license calls
// for read-only credential verification without consuming device slots or
// downloading media payloads.
type LiveProvider interface {
	HasReadyAccount() bool
	WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error)
	AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error)
	HTTPClient() *http.Client
}

// verifyOutcome captures the result of one live probe against Apple Music.
type verifyOutcome struct {
	status     Status
	maxQ       string
	latencyMS  int64
	detail     string
	errMsg     string
	errCode    string
	incomplete bool
}

// Only cache catalog IDs, never signed playlist URLs or account material.
// The cached title still has to pass the current account's manifest check.
type probeKey struct {
	storefront string
	kind       Kind
	quality    string
}

const probeLimit = 12

func (s *Store) rememberProbe(key probeKey, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probes == nil {
		s.probes = make(map[probeKey]string)
	}
	s.probes[key] = id
}

func (s *Store) cachedProbe(key probeKey) (id string, exact bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id = s.probes[key]; id != "" {
		return id, true
	}
	// A verified MV in the same storefront almost always carries all key
	// formats (and 4K MVs also carry 1080p renditions), so reuse it as a
	// zero-cost first candidate before fetching the storefront chart.
	for k, v := range s.probes {
		if k.storefront != key.storefront || v == "" {
			continue
		}
		if key.quality == Quality2160p && k.quality != Quality2160p {
			continue
		}
		return v, false
	}
	return "", false
}

type licenseCapabilityProvider interface {
	SupportsDRMLicense(keySystem string) bool
}

type remoteStatusPreparer interface {
	PrepareRemoteStatus(ctx context.Context)
}

func liveSupportsLicense(ctx context.Context, live LiveProvider, keySystem string) bool {
	if live == nil {
		return false
	}
	if prep, ok := live.(remoteStatusPreparer); ok {
		prep.PrepareRemoteStatus(ctx)
	}
	if capProv, ok := live.(licenseCapabilityProvider); ok {
		return capProv.SupportsDRMLicense(keySystem)
	}
	return live.HasReadyAccount()
}

func probeCredentialLiveNeedsNoOnline(ctx context.Context, live LiveProvider, keySystem string) bool {
	return live == nil || !liveSupportsLicense(ctx, live, keySystem)
}

func (s *Store) probeCredentialLive(ctx context.Context, live ProbeProvider, parsed *parsedCredential) verifyOutcome {
	meta := parsed.meta
	local := verifyOutcome{status: StatusLocalOK, maxQ: meta.MaxQuality, detail: localOKDetail(meta.Kind)}
	if probeCredentialLiveNeedsNoOnline(ctx, live, meta.Kind.KeySystem()) {
		return local
	}
	local.incomplete = true
	ctx, sf := live.ProbeAccount(ctx)
	if sf == "" {
		return local
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	key := probeKey{sf, meta.Kind, meta.MaxQuality}
	cached, cachedExact := s.cachedProbe(key)

	failed := func(err error) verifyOutcome {
		return verifyOutcome{status: StatusError, maxQ: meta.MaxQuality, errMsg: shortProbeError(err)}
	}
	try := func(id string) verifyOutcome {
		vid, err := live.WebPlaybackMusicVideo(ctx, id)
		if err != nil {
			// amcore reports a catalog video without HLS as a non-retryable
			// playback result. Skip that title, not the entire storefront.
			var noPlaylist ampapi.NonRetryableError
			if isProbeUnavailable(err) || ampapi.IsNotFound(err) || errors.As(err, &noPlaylist) {
				return local
			}
			return failed(err)
		}
		if strings.TrimSpace(vid.HLSPlaylistURL) == "" {
			return local
		}
		master, err := fetchMasterPlaylist(ctx, live.HTTPClient(), vid.HLSPlaylistURL)
		if err != nil {
			if errors.Is(err, errPlaylistGone) {
				return local
			}
			return failed(err)
		}
		res := probeMasterLicense(ctx, live, id, master, parsed)
		if res.incomplete {
			return local
		}
		if res.status == StatusVerified {
			s.rememberProbe(key, id)
		}
		return res
	}
	if cached != "" {
		if res := try(cached); !res.incomplete {
			return res
		}
		if cachedExact {
			s.mu.Lock()
			if s.probes[key] == cached {
				delete(s.probes, key)
			}
			s.mu.Unlock()
		}
	}
	if err := ctx.Err(); err != nil {
		return failed(err)
	}
	ids, err := live.ChartMusicVideoIDs(ctx, sf, meta.MaxQuality == Quality2160p)
	if err != nil {
		return failed(err)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return failed(err)
		}
		if id == "" || id == cached || seen[id] {
			continue
		}
		seen[id] = true
		if res := try(id); !res.incomplete {
			return res
		}
		if len(seen) == probeLimit {
			break
		}
	}
	return local
}

func probeMasterLicense(ctx context.Context, live LiveProvider, adamID string, master *hls.MasterPlaylist, parsed *parsedCredential) verifyOutcome {
	want4K := parsed.meta.MaxQuality == Quality2160p
	v, ok := pickProbeVariant(master.Variants, parsed.meta.Kind, want4K)
	if !ok {
		return verifyOutcome{incomplete: true}
	}
	res := probeVariantLicense(ctx, live, adamID, v, parsed)
	if res.status == StatusVerified || res.status == StatusError {
		res.maxQ = parsed.meta.MaxQuality
	}
	// A lower tier is informative only after an explicit 4K rejection, not
	// when the chart title simply lacks a compatible 4K rendition.
	if want4K && res.status == StatusRejected {
		if hd, ok := pickProbeVariant(master.Variants, parsed.meta.Kind, false); ok {
			lower := probeVariantLicense(ctx, live, adamID, hd, parsed)
			switch {
			case lower.incomplete:
				return lower
			case lower.status == StatusError:
				lower.maxQ = parsed.meta.MaxQuality
				return lower
			case lower.status == StatusVerified:
				lower.maxQ = Quality1080p
				lower.detail = "4K tier rejected; verified up to 1080p"
				return lower
			}
		}
	}
	return res
}

func pickProbeVariant(variants []hls.VideoVariant, kind Kind, want4K bool) (hls.VideoVariant, bool) {
	var best hls.VideoVariant
	found := false
	for _, v := range variants {
		if !v.IsVideo() || strings.TrimSpace(v.URI) == "" {
			continue
		}
		is4K := v.EffectiveHeight() >= 2160
		if want4K != is4K || v.EffectiveHeight() < 1080 {
			continue
		}
		if !v.AllowsDRM(kind.KeyFormat(), want4K) {
			continue
		}
		if !found || v.EffectiveHeight() > best.EffectiveHeight() || (v.EffectiveHeight() == best.EffectiveHeight() && v.Bandwidth > best.Bandwidth) {
			best, found = v, true
		}
	}
	return best, found
}

func probeVariantLicense(ctx context.Context, live LiveProvider, adamID string, variant hls.VideoVariant, parsed *parsedCredential) verifyOutcome {
	pl, err := fetchMediaPlaylist(ctx, live.HTTPClient(), variant.URI)
	if errors.Is(err, errPlaylistGone) {
		return verifyOutcome{incomplete: true}
	}
	if err != nil {
		return verifyOutcome{status: StatusError, errMsg: shortProbeError(err)}
	}
	t0 := time.Now()
	switch parsed.meta.Kind {
	case KindPlayReady:
		key, ok := pl.KeyFor(hls.PlayReadyKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return verifyOutcome{incomplete: true}
		}
		sess, err := parsed.playReady.NewSessionFromInitData(key.InitData)
		if err != nil {
			return verifyOutcome{status: StatusError, errMsg: err.Error()}
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemPlayReady, key.URI, sess.Challenge)
		latency := time.Since(t0).Milliseconds()
		if err != nil {
			return classifyLicenseError(err, latency)
		}
		keys, err := sess.Keys(licRaw)
		if err != nil || len(keys) == 0 {
			msg := "license unwrap failed"
			if err != nil {
				msg = err.Error()
			}
			return verifyOutcome{status: StatusRejected, latencyMS: latency, errMsg: msg}
		}
		return verifyOutcome{
			status:    StatusVerified,
			latencyMS: latency,
			detail:    "Apple license verified",
		}
	case KindWidevine:
		key, ok := pl.KeyFor(hls.WidevineKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return verifyOutcome{incomplete: true}
		}
		sess, err := parsed.widevine.NewSessionFromPSSH(key.InitData)
		if err != nil {
			return verifyOutcome{status: StatusError, errMsg: err.Error()}
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemWidevine, key.URI, sess.Challenge)
		latency := time.Since(t0).Milliseconds()
		if err != nil {
			return classifyLicenseError(err, latency)
		}
		keys, err := sess.ContentKeys(licRaw)
		if err != nil || len(keys) == 0 {
			msg := "license unwrap failed"
			if err != nil {
				msg = err.Error()
			}
			return verifyOutcome{status: StatusRejected, latencyMS: latency, errMsg: msg}
		}
		return verifyOutcome{
			status:    StatusVerified,
			latencyMS: latency,
			detail:    "Apple license verified",
		}
	default:
		return verifyOutcome{status: StatusError, errMsg: "unsupported credential kind"}
	}
}

// A regional refusal or an explicit-content restriction (3082) rules out
// this sample only. Do not retry it with another account.
func isProbeUnavailable(err error) bool {
	var playback ampapi.PlaybackError
	return errors.Is(err, amcore.ErrRegionalUnavailable) || ampapi.IsRegionUnavailable(err) ||
		(errors.As(err, &playback) && playback.FailureType == "3082")
}

func classifyLicenseError(err error, latency int64) verifyOutcome {
	if isProbeUnavailable(err) {
		return verifyOutcome{
			status:     StatusError,
			latencyMS:  latency,
			incomplete: true,
			errMsg:     shortProbeError(err),
		}
	}
	var licErr ampapi.LicenseError
	if errors.As(err, &licErr) {
		if licErr.Status == 429 || licErr.Status >= 500 {
			return verifyOutcome{status: StatusError, latencyMS: latency, errMsg: shortProbeError(err)}
		}
		code := licErr.ErrorCode
		if code == "" && licErr.Status != 0 {
			code = fmt.Sprintf("%d", licErr.Status)
		}
		msg := "Apple license server rejected credential"
		if code != "" {
			msg = fmt.Sprintf("Apple rejected license (%s)", code)
		}
		return verifyOutcome{
			status:    StatusRejected,
			latencyMS: latency,
			errCode:   code,
			errMsg:    msg,
		}
	}
	return verifyOutcome{
		status:    StatusError,
		latencyMS: latency,
		errMsg:    shortProbeError(err),
	}
}

func fetchMasterPlaylist(ctx context.Context, hc *http.Client, rawURL string) (*hls.MasterPlaylist, error) {
	body, err := fetchPlaylistText(ctx, hc, rawURL)
	if err != nil {
		return nil, err
	}
	return hls.ParseMasterPlaylist(body, rawURL)
}

func fetchMediaPlaylist(ctx context.Context, hc *http.Client, rawURL string) (hls.EncryptedMediaPlaylist, error) {
	body, err := fetchPlaylistText(ctx, hc, rawURL)
	if err != nil {
		return hls.EncryptedMediaPlaylist{}, err
	}
	return hls.ParseEncryptedMediaPlaylist(body, rawURL)
}

var (
	errPlaylistGone = errors.New("playlist unavailable")

	// ErrUnsafePlaylistURL reports that a manifest or variant playlist URL
	// failed scheme, host, private-IP, or redirect safety validation.
	ErrUnsafePlaylistURL = errors.New("drm: unsafe playlist URL")
)

const (
	maxPlaylistRedirects       = 5
	verifyHTTPTimeout          = 30 * time.Second
	verifyDialTimeout          = 15 * time.Second
	verifyTLSHandshakeLimit    = 15 * time.Second
	verifyHappyEyeballsDelay   = 300 * time.Millisecond
	verifyMinPerAddrDialBudget = 2 * time.Second
)

type unsafePlaylistURLError struct {
	reason string
}

func (e unsafePlaylistURLError) Error() string {
	return fmt.Sprintf("%s: %s", ErrUnsafePlaylistURL, e.reason)
}

func (e unsafePlaylistURLError) Unwrap() error      { return ErrUnsafePlaylistURL }
func (e unsafePlaylistURLError) NonRetryable() bool { return true }

type ssrfGuardedTransport interface {
	SSRFGuarded() bool
}

type verifyProxyAddrKey struct{}

var (
	defaultVerifyHTTPClient = newGuardedVerifyHTTPClient()
	resolvePlaylistIPs      = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}
)

type verifyGuardedTransport struct {
	base     http.RoundTripper
	proxyURL func() string
}

func (t *verifyGuardedTransport) SSRFGuarded() bool { return true }

func (t *verifyGuardedTransport) CloseIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

func (t *verifyGuardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.URL == nil {
		return nil, unsafePlaylistURLError{reason: "missing request URL"}
	}
	if _, err := validatePublicPlaylistURL(req.URL.String()); err != nil {
		return nil, err
	}
	var (
		proxyU *url.URL
		err    error
	)
	if t.proxyURL != nil {
		if raw := t.proxyURL(); raw != "" {
			proxyU, err = cdnhttp.ParseProxyURL(raw)
			if err != nil {
				return nil, err
			}
		}
	}
	if proxyU == nil {
		proxyU, err = http.ProxyFromEnvironment(req)
		if err != nil {
			return nil, err
		}
	}
	if proxyU != nil {
		if proxyAddr := normalizedProxyHostPort(proxyU); proxyAddr != "" {
			req = req.WithContext(context.WithValue(req.Context(), verifyProxyAddrKey{}, proxyAddr))
		}
	}
	return t.base.RoundTrip(req)
}

func newGuardedPlaylistDialContext(
	timeout time.Duration,
	fallbackDelay time.Duration,
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error),
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = verifyDialTimeout
	}
	if fallbackDelay <= 0 {
		fallbackDelay = verifyHappyEyeballsDelay
	}
	if lookupFn == nil {
		lookupFn = resolvePlaylistIPs
	}
	if dialFn == nil {
		d := &net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		}
		dialFn = d.DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if proxyAddr, ok := ctx.Value(verifyProxyAddrKey{}).(string); ok && proxyAddr != "" && strings.EqualFold(addr, proxyAddr) {
			return dialFn(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			if !isPublicGlobalIP(ip) {
				return nil, unsafePlaylistURLError{reason: fmt.Sprintf("non-public IP %s", ip.Unmap())}
			}
			dialCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return dialFn(dialCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
		}
		canon := canonicalPlaylistHost(host)
		if !isValidPublicPlaylistHostname(canon) {
			return nil, unsafePlaylistURLError{reason: fmt.Sprintf("disallowed host %q", canon)}
		}
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		ips, err := lookupFn(dialCtx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("drm: no IP addresses resolved for %q", canon)
		}
		allowed := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if !isPublicGlobalIP(ip) {
				return nil, unsafePlaylistURLError{reason: fmt.Sprintf("%s resolved to non-public IP %s", canon, ip.Unmap())}
			}
			allowed = append(allowed, ip.Unmap())
		}
		return dialPublicPlaylistIPs(dialCtx, network, port, allowed, fallbackDelay, dialFn)
	}
}

func dialPublicPlaylistIPs(
	ctx context.Context,
	network, port string,
	addrs []netip.Addr,
	fallbackDelay time.Duration,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (net.Conn, error) {
	filtered := filterPlaylistIPsForNetwork(network, addrs)
	if len(filtered) == 0 {
		return nil, fmt.Errorf("drm: no suitable IP addresses for network %q", network)
	}
	primaryIsV6 := filtered[0].Is6()
	var primaries, fallbacks []netip.Addr
	for _, ip := range filtered {
		if ip.Is6() == primaryIsV6 {
			primaries = append(primaries, ip)
		} else {
			fallbacks = append(fallbacks, ip)
		}
	}
	if len(fallbacks) == 0 || fallbackDelay <= 0 {
		return dialPlaylistSerial(ctx, network, port, primaries, dialFn)
	}

	raceCtx, raceCancel := context.WithCancel(ctx)
	defer raceCancel()
	returned := make(chan struct{})
	defer close(returned)

	type dialResult struct {
		conn    net.Conn
		err     error
		primary bool
	}
	results := make(chan dialResult)
	primaryFailed := make(chan struct{})

	startRacer := func(primary bool) {
		var list []netip.Addr
		if primary {
			list = primaries
		} else {
			list = fallbacks
		}
		conn, err := dialPlaylistSerial(raceCtx, network, port, list, dialFn)
		select {
		case results <- dialResult{conn: conn, err: err, primary: primary}:
		case <-returned:
			if conn != nil {
				_ = conn.Close()
			}
		}
	}

	go startRacer(true)
	go func() {
		timer := time.NewTimer(fallbackDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-primaryFailed:
		case <-raceCtx.Done():
			select {
			case results <- dialResult{err: raceCtx.Err(), primary: false}:
			case <-returned:
			}
			return
		}
		startRacer(false)
	}()

	var primaryErr, fallbackErr error
	for range 2 {
		res := <-results
		if res.err == nil {
			raceCancel()
			return res.conn, nil
		}
		if res.primary {
			primaryErr = res.err
			close(primaryFailed)
		} else {
			fallbackErr = res.err
		}
	}
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, fallbackErr
}

func filterPlaylistIPsForNetwork(network string, addrs []netip.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, ip := range addrs {
		ip = ip.Unmap()
		switch network {
		case "tcp4":
			if !ip.Is4() {
				continue
			}
		case "tcp6":
			if !ip.Is6() {
				continue
			}
		}
		out = append(out, ip)
	}
	return out
}

func dialPlaylistSerial(
	ctx context.Context,
	network, port string,
	addrs []netip.Addr,
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) (net.Conn, error) {
	var lastErr error
	for i, ip := range addrs {
		if err := ctx.Err(); err != nil {
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, err
		}
		attemptCtx := ctx
		var cancel context.CancelFunc
		if dl, ok := ctx.Deadline(); ok && len(addrs)-i > 1 {
			rem := time.Until(dl)
			if rem <= 0 {
				if lastErr != nil {
					return nil, lastErr
				}
				return nil, context.DeadlineExceeded
			}
			share := rem / time.Duration(len(addrs)-i)
			if share < verifyMinPerAddrDialBudget {
				share = min(rem, verifyMinPerAddrDialBudget)
			}
			attemptCtx, cancel = context.WithTimeout(ctx, share)
		}
		conn, err := dialFn(attemptCtx, network, net.JoinHostPort(ip.String(), port))
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// NewGuardedProxyHTTPClient constructs a production *http.Client backed by
// cdnhttp.ProxyTransport that dynamically follows proxyURL (falling back to
// http.ProxyFromEnvironment when empty), retains scoped Apple GSA Root CAs,
// and enforces DNS-pinned public-IP Happy Eyeballs dialing and redirect guards
// at actual dial time. When baseTransport is non-nil (for example on js/wasm
// Wisp transports), it is cloned as the underlying proxy transport base.
func NewGuardedProxyHTTPClient(maxParallel int, proxyURL func() string, baseTransport *http.Transport) *http.Client {
	return newGuardedProxyHTTPClientWith(maxParallel, proxyURL, baseTransport, verifyDialTimeout, verifyHappyEyeballsDelay, nil, nil)
}

func newGuardedProxyHTTPClientWith(
	maxParallel int,
	proxyURL func() string,
	baseTransport *http.Transport,
	dialTimeout time.Duration,
	fallbackDelay time.Duration,
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error),
	dialFn func(ctx context.Context, network, addr string) (net.Conn, error),
) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	if dialTimeout <= 0 {
		dialTimeout = verifyDialTimeout
	}
	var base *http.Transport
	if baseTransport != nil {
		base = baseTransport.Clone()
	} else {
		base = &http.Transport{
			DialContext:           newGuardedPlaylistDialContext(dialTimeout, fallbackDelay, lookupFn, dialFn),
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          max(64, maxParallel*4),
			MaxIdleConnsPerHost:   max(16, maxParallel*2),
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   verifyTLSHandshakeLimit,
			ResponseHeaderTimeout: verifyHTTPTimeout,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		}
	}
	pt := cdnhttp.NewProxyTransport(proxyURL, cdnhttp.ProxyOptions{
		MaxParallel:           maxParallel,
		DialTimeout:           dialTimeout,
		TLSHandshakeTimeout:   verifyTLSHandshakeLimit,
		ResponseHeaderTimeout: verifyHTTPTimeout,
		BaseTransport:         base,
	})
	return &http.Client{
		Timeout: verifyHTTPTimeout,
		Transport: &verifyGuardedTransport{
			base:     pt,
			proxyURL: proxyURL,
		},
		CheckRedirect: checkPlaylistRedirect(true, true),
	}
}

func newGuardedVerifyHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           newGuardedPlaylistDialContext(verifyDialTimeout, verifyHappyEyeballsDelay, nil, nil),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   verifyTLSHandshakeLimit,
		ResponseHeaderTimeout: verifyHTTPTimeout,
	}
	return &http.Client{
		Timeout:       verifyHTTPTimeout,
		Transport:     &verifyGuardedTransport{base: tr},
		CheckRedirect: checkPlaylistRedirect(true, true),
	}
}

func normalizedProxyHostPort(u *url.URL) string {
	if u == nil || u.Hostname() == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

// isPublicGlobalIP mirrors internal/config.IsPublicGlobalIP so internal/drm
// remains a leaf package with no internal/* imports.
func isPublicGlobalIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 0 || b[0] >= 240 {
			return false
		}
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return false
		}
		if b[0] == 192 && b[1] == 0 && b[2] == 2 {
			return false
		}
		if b[0] == 198 && (b[1] == 18 || b[1] == 19 || (b[1] == 51 && b[2] == 100)) {
			return false
		}
		if b[0] == 203 && b[1] == 0 && b[2] == 113 {
			return false
		}
	} else if addr.Is6() {
		b := addr.As16()
		// Reject NAT64 (64:ff9b::/96, 64:ff9b:1::/48), SIIT (::ffff:0:0:0/96),
		// Teredo (2001::/32), 6to4 (2002::/16), and documentation (2001:db8::/32).
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
			((b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0) ||
				(b[4] == 0 && b[5] == 1)) {
			return false
		}
		if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x00 && b[3] == 0x00 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x02 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x0d && b[3] == 0xb8 {
			return false
		}
	}
	return true
}

func canonicalPlaylistHost(host string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isValidPublicPlaylistHostname(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if host == "localhost" ||
		host == "metadata.goog" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".localdomain") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".home.arpa") ||
		strings.HasSuffix(host, ".metadata.goog") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if strings.HasPrefix(tld, "0x") {
		return false
	}
	allDigits := true
	for i := 0; i < len(tld); i++ {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

func isApplePlaylistCDNHost(host string) bool {
	h := canonicalPlaylistHost(host)
	if !isValidPublicPlaylistHostname(h) {
		return false
	}
	for _, suffix := range []string{
		".apple.com",
		".cdn-apple.com",
		".mzstatic.com",
		".aaplimg.com",
		".akamaized.net",
		".akadns.net",
	} {
		if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func validatePlaylistURLSyntax(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsFunc(trimmed, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return nil, unsafePlaylistURLError{reason: "invalid URL syntax"}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, unsafePlaylistURLError{reason: "malformed URL"}
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return nil, unsafePlaylistURLError{reason: "scheme must be http or https with a host"}
	}
	if u.User != nil {
		return nil, unsafePlaylistURLError{reason: "embedded credentials are not allowed"}
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return nil, unsafePlaylistURLError{reason: "invalid host or port"}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, unsafePlaylistURLError{reason: "invalid port"}
		}
	}
	return u, nil
}

func validatePublicPlaylistURL(rawURL string) (*url.URL, error) {
	u, err := validatePlaylistURLSyntax(rawURL)
	if err != nil {
		return nil, err
	}
	host := canonicalPlaylistHost(u.Hostname())
	if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
		if !isPublicGlobalIP(ip) {
			return nil, unsafePlaylistURLError{reason: fmt.Sprintf("non-public IP %s", ip.Unmap())}
		}
		return u, nil
	}
	if !isValidPublicPlaylistHostname(host) {
		return nil, unsafePlaylistURLError{reason: fmt.Sprintf("disallowed host %q", host)}
	}
	return u, nil
}

func effectivePlaylistPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func samePlaylistOriginOrUpgrade(prev, next *url.URL) bool {
	if canonicalPlaylistHost(prev.Hostname()) != canonicalPlaylistHost(next.Hostname()) {
		return false
	}
	if effectivePlaylistPort(prev) == effectivePlaylistPort(next) {
		return true
	}
	return strings.EqualFold(prev.Scheme, "http") && effectivePlaylistPort(prev) == "80" &&
		strings.EqualFold(next.Scheme, "https") && effectivePlaylistPort(next) == "443"
}

func isStandardPlaylistPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "80" || p == "443"
}

func stripPlaylistRedirectHeaders(req *http.Request) {
	for _, h := range []string{
		"Authorization",
		"Cookie",
		"Proxy-Authorization",
		"Media-User-Token",
		"X-Apple-Music-User-Token",
		"Referer",
	} {
		req.Header.Del(h)
	}
}

func checkPlaylistRedirect(requirePublic, dialGuarded bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxPlaylistRedirects {
			return unsafePlaylistURLError{reason: "too many redirects"}
		}
		if req == nil || req.URL == nil {
			return unsafePlaylistURLError{reason: "missing redirect URL"}
		}
		if requirePublic {
			if _, err := validatePublicPlaylistURL(req.URL.String()); err != nil {
				return err
			}
			if !dialGuarded {
				if err := precheckDirectPlaylistDNS(req.Context(), req); err != nil {
					return err
				}
			}
		} else {
			if _, err := validatePlaylistURLSyntax(req.URL.String()); err != nil {
				return err
			}
		}
		if len(via) == 0 || via[len(via)-1] == nil || via[len(via)-1].URL == nil {
			return nil
		}
		prev := via[len(via)-1].URL
		if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return unsafePlaylistURLError{reason: "HTTPS to HTTP redirect downgrade blocked"}
		}
		sameOrigin := samePlaylistOriginOrUpgrade(prev, req.URL)
		if !sameOrigin {
			if !isApplePlaylistCDNHost(prev.Hostname()) || !isApplePlaylistCDNHost(req.URL.Hostname()) || !isStandardPlaylistPort(req.URL) {
				return unsafePlaylistURLError{reason: fmt.Sprintf("cross-host redirect from %s to %s blocked", prev.Host, req.URL.Host)}
			}
			if _, err := validatePublicPlaylistURL(req.URL.String()); err != nil {
				return err
			}
		}
		if canonicalPlaylistHost(prev.Hostname()) != canonicalPlaylistHost(req.URL.Hostname()) ||
			effectivePlaylistPort(prev) != effectivePlaylistPort(req.URL) ||
			!strings.EqualFold(prev.Scheme, req.URL.Scheme) {
			stripPlaylistRedirectHeaders(req)
		}
		return nil
	}
}

func precheckDirectPlaylistDNS(ctx context.Context, req *http.Request) error {
	return precheckDirectPlaylistDNSWith(ctx, req, http.ProxyFromEnvironment, resolvePlaylistIPs)
}

func precheckDirectPlaylistDNSWith(
	ctx context.Context,
	req *http.Request,
	proxyFn func(*http.Request) (*url.URL, error),
	lookupFn func(ctx context.Context, host string) ([]netip.Addr, error),
) error {
	if req == nil || req.URL == nil {
		return nil
	}
	host := canonicalPlaylistHost(req.URL.Hostname())
	if _, parseErr := netip.ParseAddr(host); parseErr == nil {
		return nil
	}
	if proxyFn != nil {
		proxyURL, perr := proxyFn(req)
		if perr != nil {
			return perr
		}
		if proxyURL != nil {
			return nil
		}
	}
	ips, derr := lookupFn(ctx, host)
	if derr != nil {
		return derr
	}
	if len(ips) == 0 {
		return fmt.Errorf("drm: no IP addresses resolved for %q", host)
	}
	for _, ip := range ips {
		if !isPublicGlobalIP(ip) {
			return unsafePlaylistURLError{reason: fmt.Sprintf("%s resolved to non-public IP %s", host, ip.Unmap())}
		}
	}
	return nil
}

func isGuardedPlaylistClient(hc *http.Client) (guarded bool, dialGuarded bool) {
	if hc == nil || hc == http.DefaultClient {
		return true, true
	}
	if hc.Transport == nil {
		return false, false
	}
	if g, ok := hc.Transport.(ssrfGuardedTransport); ok && g.SSRFGuarded() {
		return true, true
	}
	switch hc.Transport.(type) {
	case *cdnhttp.ProxyTransport, *cdnhttp.EdgeTransport:
		return true, false
	default:
		return false, false
	}
}

func fetchPlaylistText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	if hc == nil || hc == http.DefaultClient {
		hc = defaultVerifyHTTPClient
	}
	requirePublic, dialGuarded := isGuardedPlaylistClient(hc)
	var (
		parsed *url.URL
		err    error
	)
	if requirePublic {
		parsed, err = validatePublicPlaylistURL(rawURL)
	} else {
		parsed, err = validatePlaylistURLSyntax(rawURL)
	}
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	// When using a production proxy/edge transport whose dialer is outside this
	// package (e.g. server.go's nativeHTTP), pre-check direct DNS resolution so
	// hostnames resolving to loopback/private IPs are rejected before dialing.
	if requirePublic && !dialGuarded {
		if err := precheckDirectPlaylistDNS(ctx, req); err != nil {
			return "", err
		}
	}
	client := *hc
	if client.CheckRedirect == nil {
		client.CheckRedirect = checkPlaylistRedirect(requirePublic, dialGuarded)
	}
	// Omit browser User-Agent so Apple retains 4K SL3000/L1 variants in the master playlist.
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && errors.Is(ue.Err, ErrUnsafePlaylistURL) {
			return "", ue.Err
		}
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		return "", errPlaylistGone
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("playlist HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func localOKDetail(kind Kind) string {
	if kind == KindPlayReady {
		return "Microsoft root chain verified"
	}
	return "WVD v2 key pair verified"
}

func shortProbeError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 140 {
		msg = msg[:140] + "…"
	}
	return msg
}

// AcquireContentKey exchanges a license for a single HLS DRM key using device.
func AcquireContentKey(ctx context.Context, live LiveProvider, adamID string, pl hls.EncryptedMediaPlaylist, dev LoadedDevice) ([]byte, error) {
	if live == nil {
		return nil, errors.New("drm: live license provider unavailable")
	}
	switch dev.Credential.Kind {
	case KindPlayReady:
		if dev.PlayReady == nil {
			return nil, errors.New("drm: PlayReady device not loaded")
		}
		key, ok := pl.KeyFor(hls.PlayReadyKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return nil, errors.New("drm: stream has no PlayReady key")
		}
		sess, err := dev.PlayReady.NewSessionFromInitData(key.InitData)
		if err != nil {
			return nil, err
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemPlayReady, key.URI, sess.Challenge)
		if err != nil {
			return nil, err
		}
		keys, err := sess.Keys(licRaw)
		if err != nil {
			return nil, err
		}
		if len(keys) == 0 || len(keys[0].Key) == 0 {
			return nil, errors.New("drm: PlayReady license contained no content key")
		}
		return keys[0].Key, nil
	case KindWidevine:
		if dev.Widevine == nil {
			return nil, errors.New("drm: Widevine device not loaded")
		}
		key, ok := pl.KeyFor(hls.WidevineKeyFormat)
		if !ok || len(key.InitData) == 0 {
			return nil, errors.New("drm: stream has no Widevine key")
		}
		sess, err := dev.Widevine.NewSessionFromPSSH(key.InitData)
		if err != nil {
			return nil, err
		}
		licRaw, err := live.AcquireDRMLicense(ctx, adamID, ampapi.KeySystemWidevine, key.URI, sess.Challenge)
		if err != nil {
			return nil, err
		}
		keys, err := sess.ContentKeys(licRaw)
		if err != nil {
			return nil, err
		}
		return keys[0].Key, nil
	default:
		return nil, fmt.Errorf("drm: unsupported credential kind %q", dev.Credential.Kind)
	}
}

// ParseLoadedDevice parses raw .prd or .wvd bytes into a live device.
func ParseLoadedDevice(meta Credential, raw []byte) (LoadedDevice, error) {
	switch meta.Kind {
	case KindPlayReady:
		dev, err := playready.ParsePRD(raw)
		if err != nil {
			return LoadedDevice{}, err
		}
		return LoadedDevice{Credential: meta, PlayReady: dev}, nil
	case KindWidevine:
		dev, err := widevine.ParseWVD(raw)
		if err != nil {
			return LoadedDevice{}, err
		}
		return LoadedDevice{Credential: meta, Widevine: dev}, nil
	default:
		return LoadedDevice{}, ErrUnsupported
	}
}
