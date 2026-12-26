package drm

import (
	"context"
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
		fetchCtx := playlistFetchContext(ctx, live)
		master, err := fetchMasterPlaylist(fetchCtx, live.HTTPClient(), vid.HLSPlaylistURL)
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
	pl, err := fetchMediaPlaylist(playlistFetchContext(ctx, live), live.HTTPClient(), variant.URI)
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
	maxPlaylistRedirects    = 5
	verifyHTTPTimeout       = 30 * time.Second
	verifyDialTimeout       = 15 * time.Second
	verifyTLSHandshakeLimit = 15 * time.Second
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

type loopbackURLAllowProvider interface {
	AllowsLoopbackRemoteURLs() bool
}

type allowLoopbackPlaylistKey struct{}

func withAllowLoopbackPlaylist(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, allowLoopbackPlaylistKey{}, true)
}

func allowsLoopbackPlaylist(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	allow, _ := ctx.Value(allowLoopbackPlaylistKey{}).(bool)
	return allow
}

func playlistFetchContext(ctx context.Context, live LiveProvider) context.Context {
	if p, ok := live.(loopbackURLAllowProvider); ok && p.AllowsLoopbackRemoteURLs() {
		return withAllowLoopbackPlaylist(ctx)
	}
	return ctx
}

var (
	defaultVerifyHTTPClient = newGuardedVerifyHTTPClient()
	ipv4LoopbackAddr        = netip.MustParseAddr("127.0.0.1")
	ipv6LoopbackAddr        = netip.MustParseAddr("::1")
)

type verifyGuardedTransport struct {
	base http.RoundTripper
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
	if _, err := validateApplePlaylistURL(req.URL.String(), allowsLoopbackPlaylist(req.Context())); err != nil {
		return nil, err
	}
	return t.base.RoundTrip(req)
}

// NewGuardedProxyHTTPClient constructs a production *http.Client backed by
// cdnhttp.ProxyTransport that dynamically follows proxyURL (falling back to
// http.ProxyFromEnvironment when empty), retains scoped Apple GSA Root CAs,
// and enforces Apple host allowlist and redirect safety at the URL layer
// without blocking DNS-resolved Fake-IP, TUN, or local proxy routes at dial time.
// When baseTransport is non-nil (for example on js/wasm Wisp transports), it is
// cloned as the underlying proxy transport base.
func NewGuardedProxyHTTPClient(maxParallel int, proxyURL func() string, baseTransport *http.Transport) *http.Client {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	pt := cdnhttp.NewProxyTransport(proxyURL, cdnhttp.ProxyOptions{
		MaxParallel:           maxParallel,
		DialTimeout:           verifyDialTimeout,
		TLSHandshakeTimeout:   verifyTLSHandshakeLimit,
		ResponseHeaderTimeout: verifyHTTPTimeout,
		BaseTransport:         baseTransport,
	})
	return &http.Client{
		Timeout: verifyHTTPTimeout,
		Transport: &verifyGuardedTransport{
			base: pt,
		},
		CheckRedirect: checkPlaylistRedirect(true),
	}
}

func newGuardedVerifyHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   verifyDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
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
		CheckRedirect: checkPlaylistRedirect(true),
	}
}

func canonicalPlaylistHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isExplicitLoopbackPlaylistHost(rawHost string) bool {
	h := strings.ToLower(strings.TrimSpace(rawHost))
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	if err != nil || !addr.IsValid() || addr.Zone() != "" || addr.Is4In6() {
		return false
	}
	return addr == ipv4LoopbackAddr || addr == ipv6LoopbackAddr
}

func isValidPublicPlaylistHostname(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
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
		".icloud.com",
		".shazam.com",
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

func validateApplePlaylistURL(rawURL string, allowLoopback bool) (*url.URL, error) {
	u, err := validatePlaylistURLSyntax(rawURL)
	if err != nil {
		return nil, err
	}
	rawHost := u.Hostname()
	if allowLoopback && isExplicitLoopbackPlaylistHost(rawHost) {
		return u, nil
	}
	host := canonicalPlaylistHost(rawHost)
	if !isApplePlaylistCDNHost(host) {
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

func checkPlaylistRedirect(requireAppleHost bool) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxPlaylistRedirects {
			return unsafePlaylistURLError{reason: "too many redirects"}
		}
		if req == nil || req.URL == nil {
			return unsafePlaylistURLError{reason: "missing redirect URL"}
		}
		allowLoopback := allowsLoopbackPlaylist(req.Context())
		if requireAppleHost {
			if _, err := validateApplePlaylistURL(req.URL.String(), allowLoopback); err != nil {
				return err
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
			if _, err := validateApplePlaylistURL(req.URL.String(), false); err != nil {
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

func isGuardedPlaylistClient(hc *http.Client) bool {
	if hc == nil || hc == http.DefaultClient {
		return true
	}
	if hc.Transport == nil {
		return false
	}
	if g, ok := hc.Transport.(ssrfGuardedTransport); ok && g.SSRFGuarded() {
		return true
	}
	switch hc.Transport.(type) {
	case *cdnhttp.ProxyTransport, *cdnhttp.EdgeTransport:
		return true
	default:
		return false
	}
}

func fetchPlaylistText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	if hc == nil || hc == http.DefaultClient {
		hc = defaultVerifyHTTPClient
	}
	requireAppleHost := isGuardedPlaylistClient(hc)
	var (
		parsed *url.URL
		err    error
	)
	if requireAppleHost {
		parsed, err = validateApplePlaylistURL(rawURL, allowsLoopbackPlaylist(ctx))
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
	client := *hc
	if client.CheckRedirect == nil {
		client.CheckRedirect = checkPlaylistRedirect(requireAppleHost)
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
