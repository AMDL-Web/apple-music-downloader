package drm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/appleurl"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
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
	maxPlaylistRedirects    = appleurl.DefaultMaxRedirects
	verifyHTTPTimeout       = 30 * time.Second
	verifyDialTimeout       = 15 * time.Second
	verifyTLSHandshakeLimit = 15 * time.Second
)

type loopbackURLAllowProvider interface {
	AllowsLoopbackRemoteURLs() bool
}

func withAllowLoopbackPlaylist(ctx context.Context) context.Context {
	return appleurl.WithAllowLoopback(ctx)
}

func allowsLoopbackPlaylist(ctx context.Context) bool {
	return appleurl.AllowsLoopback(ctx)
}

func playlistFetchContext(ctx context.Context, live LiveProvider) context.Context {
	if p, ok := live.(loopbackURLAllowProvider); ok && p.AllowsLoopbackRemoteURLs() {
		return withAllowLoopbackPlaylist(ctx)
	}
	return ctx
}

func drmPlaylistPolicy(requireAppleHost bool) appleurl.Policy {
	return appleurl.Policy{
		AllowedSuffixes:   appleurl.DRMHostSuffixes,
		MaxRedirects:      maxPlaylistRedirects,
		ErrUnsafe:         ErrUnsafePlaylistURL,
		RequireAppleHost:  requireAppleHost,
		AllowLoopbackFunc: appleurl.AllowsLoopback,
	}
}

var defaultVerifyHTTPClient = newGuardedVerifyHTTPClient()

// NewGuardedProxyHTTPClient constructs a production *http.Client backed by
// cdnhttp.ProxyTransport that dynamically follows proxyURL (falling back to
// http.ProxyFromEnvironment when empty), retains scoped Apple GSA Root CAs,
// and enforces Apple host allowlist and redirect safety at the URL layer
// without blocking DNS-resolved Fake-IP, TUN, or local proxy routes at dial time.
// When baseTransport is non-nil (for example on js/wasm Wisp transports), it is
// cloned as the underlying proxy transport base.
func NewGuardedProxyHTTPClient(maxParallel int, proxyURL func() string, baseTransport *http.Transport) *http.Client {
	return appleurl.NewGuardedProxyHTTPClientWithPolicy(maxParallel, proxyURL, baseTransport, drmPlaylistPolicy(true))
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
	policy := drmPlaylistPolicy(true)
	return &http.Client{
		Timeout:       verifyHTTPTimeout,
		Transport:     appleurl.NewGuardedTransport(tr, policy),
		CheckRedirect: policy.CheckRedirect,
	}
}

func checkPlaylistRedirect(requireAppleHost bool) func(req *http.Request, via []*http.Request) error {
	return drmPlaylistPolicy(requireAppleHost).CheckRedirect
}

func isGuardedPlaylistClient(hc *http.Client) bool {
	return appleurl.IsGuardedClient(hc)
}

func fetchPlaylistText(ctx context.Context, hc *http.Client, rawURL string) (string, error) {
	if hc == nil || hc == http.DefaultClient {
		hc = defaultVerifyHTTPClient
	}
	requireAppleHost := isGuardedPlaylistClient(hc)
	policy := drmPlaylistPolicy(requireAppleHost)
	parsed, err := policy.ValidateURL(rawURL, allowsLoopbackPlaylist(ctx))
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	client := *hc
	if client.CheckRedirect == nil {
		client.CheckRedirect = policy.CheckRedirect
	}
	// Omit browser User-Agent so Apple retains 4K SL3000/L1 variants in the master playlist.
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			if errors.Is(ue.Err, ErrUnsafePlaylistURL) {
				return "", ue.Err
			}
			if errors.Is(ue.Err, appleurl.ErrUnsafeURL) {
				return "", fmt.Errorf("%w: %w", ErrUnsafePlaylistURL, ue.Err)
			}
		}
		if errors.Is(err, appleurl.ErrUnsafeURL) && !errors.Is(err, ErrUnsafePlaylistURL) {
			return "", fmt.Errorf("%w: %w", ErrUnsafePlaylistURL, err)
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
