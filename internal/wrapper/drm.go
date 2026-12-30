package wrapper

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/appleurl"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

const (
	drmHTTPTimeout               = 30 * time.Second
	drmHTTPDialTimeout           = 30 * time.Second
	drmHTTPTLSHandshakeTimeout   = 15 * time.Second
	drmHTTPResponseHeaderTimeout = 30 * time.Second
	maxDRMRedirects              = 5
)

// ErrUnsafeRemoteURL reports that a remote wrapper returned or redirected to a
// disallowed URL (non-HTTP(S), non-Apple host, or unsafe redirect).
var ErrUnsafeRemoteURL = amwrapper.ErrUnsafeRemoteURL

func drmRemoteURLPolicy(requireAppleHost bool) appleurl.Policy {
	return appleurl.Policy{
		AllowedSuffixes:  appleurl.DRMHostSuffixes,
		MaxRedirects:     maxDRMRedirects,
		ErrUnsafe:        ErrUnsafeRemoteURL,
		RequireAppleHost: requireAppleHost,
	}
}

var defaultDRMHTTPClient = newDefaultDRMHTTPClient()

func newDefaultDRMHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   drmHTTPDialTimeout,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   drmHTTPTLSHandshakeTimeout,
		ResponseHeaderTimeout: drmHTTPResponseHeaderTimeout,
	}
	policy := drmRemoteURLPolicy(true)
	return &http.Client{
		Timeout:       drmHTTPTimeout,
		Transport:     appleurl.NewGuardedTransport(tr, policy),
		CheckRedirect: policy.CheckRedirect,
	}
}

// AllowsLoopbackRemoteURLs reports whether the active remote wrapper targets a
// loopback host (localhost, 127.0.0.1, ::1), matching amcore-hiro-go/wrapper's
// loopback exception for local/dev wrappers.
func (c *Client) AllowsLoopbackRemoteURLs() bool {
	if c == nil {
		return false
	}
	c.remoteMu.RLock()
	active := c.remote != nil && c.remoteCfg.Enabled && strings.TrimSpace(c.remoteCfg.Address) != ""
	addr := strings.TrimSpace(c.remoteCfg.Address)
	c.remoteMu.RUnlock()
	if !active {
		return false
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil {
		return false
	}
	return appleurl.IsExplicitLoopbackHost(u.Hostname())
}

func (c *Client) enforcesPublicRemoteURLs() bool {
	if c == nil {
		return true
	}
	return appleurl.IsGuardedClient(c.httpClient)
}

func (c *Client) validateRemoteWebPlaybackVideo(vid ampapi.WebPlaybackVideo) error {
	allowLoopback := c.AllowsLoopbackRemoteURLs()
	policy := drmRemoteURLPolicy(c.enforcesPublicRemoteURLs())
	if _, err := policy.ValidateURL(vid.HLSPlaylistURL, allowLoopback); err != nil {
		return fmt.Errorf("remote webPlayback m3u8: %w", err)
	}
	if strings.TrimSpace(vid.KeyServerURL) != "" {
		if _, err := policy.ValidateURL(vid.KeyServerURL, allowLoopback); err != nil {
			return fmt.Errorf("remote webPlayback keyServer: %w", err)
		}
	}
	if strings.TrimSpace(vid.KeyCertURL) != "" {
		if _, err := policy.ValidateURL(vid.KeyCertURL, allowLoopback); err != nil {
			return fmt.Errorf("remote webPlayback keyCert: %w", err)
		}
	}
	return nil
}

func drmTypeForKeySystem(keySystem string) string {
	switch strings.ToLower(strings.TrimSpace(keySystem)) {
	case "":
		return ""
	case "wv", ampapi.KeySystemWidevine:
		return "wv"
	case "pr", ampapi.KeySystemPlayReady:
		return "pr"
	default:
		return strings.ToLower(strings.TrimSpace(keySystem))
	}
}

// routeRemoteForCapability decides whether an extended MV/DRM/Classic call
// should route to the active remote decryption backend, fall back to local
// accounts (in hybrid mode when remote lacks the capability), or fail closed
// (in pure-remote mode with zero unauthorized HTTP requests).
func (c *Client) routeRemoteForCapability(
	ctx context.Context,
	need func(amwrapper.Capabilities) bool,
) (rc *amwrapper.Client, callCtx context.Context, useRemote bool, failClosed bool) {
	if c == nil {
		return nil, ctx, false, false
	}
	_, curRC := c.remoteSnapshot()
	if curRC == nil {
		return nil, ctx, false, false
	}
	sel, regionOnly := selectorFromContext(ctx)
	if sel != "" {
		if !ampapi.ValidStorefront(strings.ToLower(sel)) {
			return nil, ctx, false, false
		}
		if !regionOnly {
			if _, explicit := c.localCandidates(sel); explicit {
				return nil, ctx, false, false
			}
		}
		if c.HasReadyLocalAccount(sel) {
			return nil, ctx, false, false
		}
	}
	c.ensureRemoteStatus(ctx)
	rc, wantRemote := c.routeRemote(ctx)
	if !wantRemote || rc == nil {
		return nil, ctx, false, false
	}
	if caps, ready := c.remoteCapabilitiesFor(rc); ready && need != nil && need(caps) {
		reg := strings.ToLower(strings.TrimSpace(amwrapper.RegionFromContext(ctx)))
		if reg == "" {
			reg = strings.ToLower(strings.TrimSpace(amcore.RegionFromContext(ctx)))
		}
		outCtx := ctx
		if reg != "" && ampapi.ValidStorefront(reg) {
			outCtx = amwrapper.WithRegion(outCtx, reg)
		}
		return rc, outCtx, true, false
	}
	// Hybrid setups fall back locally when the remote lacks this capability;
	// pure-remote setups fail closed without hitting unsupported endpoints.
	if len(c.localAccounts()) > 0 {
		return nil, ctx, false, false
	}
	return nil, ctx, false, true
}

// HasReadyAccount reports whether the in-process engine has a ready local
// account or the active remote decryption backend advertises WebPlayback with
// FairPlay MV or DRM license support.
func (c *Client) HasReadyAccount() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && (caps.MVFairPlayKey || caps.SupportsLicense(""))
}

// SupportsDRMLicense reports whether a ready local account or active remote
// decryption backend can acquire PlayReady/Widevine licenses for keySystem
// (empty string queries whether any license type is supported).
func (c *Client) SupportsDRMLicense(keySystem string) bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && caps.SupportsLicense(drmTypeForKeySystem(keySystem))
}

// SupportsFairPlayMV reports whether a ready local account or active remote
// decryption backend can acquire built-in FairPlay music-video keys.
func (c *Client) SupportsFairPlayMV() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.WebPlayback && caps.MVFairPlayKey
}

// SupportsClassic reports whether a ready local account or active remote
// decryption backend can resolve Classic (.m4p / .m4v) dispatches.
func (c *Client) SupportsClassic() bool {
	if c == nil {
		return false
	}
	if (c.mgr != nil || c.localAccountsFn != nil) && c.HasReadyLocalAccount("") {
		return true
	}
	_, caps, _, ok := c.activeRemoteCaps()
	return ok && caps.Classic
}

// ProbeAccount pins both playback and verification to the selected account.
// An unavailable default must not silently turn into a different storefront.
func (c *Client) ProbeAccount(ctx context.Context) (context.Context, string) {
	accounts := c.orderedLocalAccounts()
	if len(accounts) == 0 {
		sel, regionOnly := selectorFromContext(ctx)
		reqSF := ""
		if sel != "" {
			normSel := normalizeStorefront(sel)
			if !ampapi.ValidStorefront(normSel) {
				// Explicit non-storefront local account selector must never redirect to remote.
				return ctx, ""
			}
			if !regionOnly {
				// Account selector matching a valid storefront code still honors that storefront.
				reqSF = normSel
			} else {
				reqSF = normSel
			}
		}
		c.ensureRemoteStatus(ctx)
		if _, caps, regions, ok := c.activeRemoteCaps(); ok && caps.WebPlayback && caps.SupportsLicense("") {
			if reqSF != "" {
				for _, r := range regions {
					if normalizeStorefront(r) == reqSF {
						return amwrapper.WithRegion(amcore.WithRegion(ctx, reqSF), reqSF), reqSF
					}
				}
				return ctx, ""
			}
			for _, r := range regions {
				if sf := normalizeStorefront(r); sf != "" && ampapi.ValidStorefront(sf) {
					return amwrapper.WithRegion(amcore.WithRegion(ctx, sf), sf), sf
				}
			}
		}
		return ctx, ""
	}
	id := accounts[0].ID
	if sel, _ := selectorFromContext(ctx); sel != "" {
		_, _, ids, _ := c.localCandidatesForContext(ctx)
		if len(ids) == 0 {
			return ctx, ""
		}
		id = ids[0]
	}
	for _, a := range accounts {
		if a.ID == id && a.Ready && !c.isSchedulingExcluded(id) && !c.health.State(id).Degraded(c.now()) {
			return amcore.WithAccount(ctx, id), strings.ToLower(strings.TrimSpace(a.Region))
		}
	}
	return ctx, ""
}

// WebPlaybackMusicVideo resolves the multi-DRM HLS master playlist metadata for
// catalog music video adamID via an active capable remote backend or
// amcore.Manager's pooled routing, health observation, bounded LRU cache, and
// singleflight.
func (c *Client) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if c == nil {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback
	}); useRemote {
		vid, err := rc.WebPlayback(callCtx, adamID)
		if err != nil {
			c.syncRemoteCapsFromClient(rc)
			return ampapi.WebPlaybackVideo{}, mapError(err)
		}
		if err := c.validateRemoteWebPlaybackVideo(vid); err != nil {
			return ampapi.WebPlaybackVideo{}, err
		}
		return vid, nil
	} else if failClosed {
		return ampapi.WebPlaybackVideo{}, ErrNoToken
	}
	if c.mgr == nil && c.nativeWebPlaybackMVFn == nil {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	var (
		vid ampapi.WebPlaybackVideo
		err error
	)
	if c.nativeWebPlaybackMVFn != nil {
		vid, err = c.nativeWebPlaybackMVFn(ctx, adamID)
	} else {
		vid, err = c.mgr.WebPlaybackMusicVideo(ctx, adamID)
	}
	if err != nil {
		return ampapi.WebPlaybackVideo{}, mapError(err)
	}
	return vid, nil
}

// InvalidateWebPlaybackMusicVideo evicts cached music-video webPlayback
// metadata for adamID on both the active remote backend and amcore.Manager.
func (c *Client) InvalidateWebPlaybackMusicVideo(ctx context.Context, adamID string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateWebPlayback(adamID)
	}
	if c.mgr != nil {
		c.mgr.InvalidateWebPlaybackMusicVideo(ctx, adamID)
	}
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge against
// Apple's acquireWebPlaybackLicense endpoint via an active capable remote
// backend or amcore.Manager's account pool.
func (c *Client) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	drmType := drmTypeForKeySystem(keySystem)
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback && caps.SupportsLicense(drmType)
	}); useRemote {
		raw, err := rc.AcquireLicense(callCtx, adamID, keySystem, keyURI, challenge)
		if err != nil {
			c.syncRemoteCapsFromClient(rc)
			return nil, mapError(err)
		}
		return raw, nil
	} else if failClosed {
		return nil, ErrNoToken
	}
	if c.mgr == nil && c.nativeAcquireDRMLicenseFn == nil {
		return nil, ErrUnavailable
	}
	var (
		raw []byte
		err error
	)
	if c.nativeAcquireDRMLicenseFn != nil {
		raw, err = c.nativeAcquireDRMLicenseFn(ctx, adamID, keySystem, keyURI, challenge)
	} else {
		raw, err = c.mgr.AcquireDRMLicense(ctx, adamID, keySystem, keyURI, challenge)
	}
	if err != nil {
		return nil, mapError(err)
	}
	return raw, nil
}

// AcquireFairPlayMusicVideoKey acquires and unwraps a built-in FairPlay content
// key (including out-of-band ContentIV when present) for an enhanced-HLS music
// video track via an active capable remote backend or amcore.Manager.
func (c *Client) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.WebPlayback && caps.MVFairPlayKey
	}); useRemote {
		k, err := rc.MVFairPlayKey(callCtx, adamID, keyURI, amwrapper.MVKeyOptions{
			KeyServerURL: opts.KeyServerURL,
			KeyCertURL:   opts.KeyCertURL,
		})
		if err != nil {
			return nil, mapError(err)
		}
		return &amcore.KeyMaterial{
			Key:       k,
			KeyURI:    strings.TrimSpace(keyURI),
			ContentIV: k.IVBytes(),
		}, nil
	} else if failClosed {
		return nil, ErrNoToken
	}
	if c.mgr == nil && c.nativeAcquireFairPlayMVKeyFn == nil {
		return nil, ErrUnavailable
	}
	var (
		km  *amcore.KeyMaterial
		err error
	)
	if c.nativeAcquireFairPlayMVKeyFn != nil {
		km, err = c.nativeAcquireFairPlayMVKeyFn(ctx, adamID, keyURI, opts)
	} else {
		km, err = c.mgr.AcquireFairPlayMusicVideoKey(ctx, adamID, keyURI, opts)
	}
	if err != nil {
		return nil, mapError(err)
	}
	return km, nil
}

// InvalidateMusicVideoKey evicts keyURI from both the active remote backend
// and amcore.Manager's in-memory music-video FairPlay key cache.
func (c *Client) InvalidateMusicVideoKey(keyURI string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateMVKey(keyURI)
	}
	if c.mgr != nil {
		c.mgr.InvalidateMusicVideoKey(keyURI)
	}
}

// HTTPClient returns a bounded HTTP client suitable for fetching Apple HLS
// manifests during read-only DRM verification and MV downloads.
func (c *Client) HTTPClient() *http.Client {
	if c != nil && c.httpClient != nil {
		return c.httpClient
	}
	return defaultDRMHTTPClient
}
