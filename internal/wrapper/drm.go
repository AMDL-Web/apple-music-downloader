package wrapper

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

const (
	drmHTTPTimeout               = 30 * time.Second
	drmHTTPDialTimeout           = 30 * time.Second
	drmHTTPTLSHandshakeTimeout   = 15 * time.Second
	drmHTTPResponseHeaderTimeout = 30 * time.Second
)

var defaultDRMHTTPClient = &http.Client{
	Timeout: drmHTTPTimeout,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   drmHTTPDialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   drmHTTPTLSHandshakeTimeout,
		ResponseHeaderTimeout: drmHTTPResponseHeaderTimeout,
	},
}

// HasReadyAccount reports whether the in-process engine has at least one
// signed-in account ready for authenticated Apple Music API calls.
func (c *Client) HasReadyAccount() bool {
	if c == nil || (c.mgr == nil && c.localAccountsFn == nil) {
		return false
	}
	return c.HasReadyLocalAccount("")
}

// SupportsDRMLicense reports whether a ready local account or active remote
// decryption backend can acquire PlayReady/Widevine licenses for keySystem
// (empty string queries whether any license type is supported).
func (c *Client) SupportsDRMLicense(keySystem string) bool {
	return c.HasReadyAccount()
}

// SupportsFairPlayMV reports whether a ready local account or active remote
// decryption backend can acquire built-in FairPlay music-video keys.
func (c *Client) SupportsFairPlayMV() bool {
	return c.HasReadyAccount()
}

// SupportsClassic reports whether a ready local account or active remote
// decryption backend can resolve Classic (.m4p / .m4v) dispatches.
func (c *Client) SupportsClassic() bool {
	return c.HasReadyAccount()
}

// ProbeAccount pins both playback and verification to the selected account.
// An unavailable default must not silently turn into a different storefront.
func (c *Client) ProbeAccount(ctx context.Context) (context.Context, string) {
	accounts := c.orderedLocalAccounts()
	if len(accounts) == 0 {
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
// catalog music video adamID via amcore.Manager's pooled routing, health
// observation, bounded LRU cache, and singleflight.
func (c *Client) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if c == nil || (c.mgr == nil && c.nativeWebPlaybackMVFn == nil) {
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
// metadata for adamID on the underlying amcore.Manager.
func (c *Client) InvalidateWebPlaybackMusicVideo(ctx context.Context, adamID string) {
	if c != nil && c.mgr != nil {
		c.mgr.InvalidateWebPlaybackMusicVideo(ctx, adamID)
	}
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge against
// Apple's acquireWebPlaybackLicense endpoint via amcore.Manager's account pool.
func (c *Client) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if c == nil || (c.mgr == nil && c.nativeAcquireDRMLicenseFn == nil) {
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
// video track via amcore.Manager's pooled routing and bounded key cache.
func (c *Client) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if c == nil || (c.mgr == nil && c.nativeAcquireFairPlayMVKeyFn == nil) {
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

// InvalidateMusicVideoKey evicts keyURI from amcore.Manager's in-memory
// music-video FairPlay key cache.
func (c *Client) InvalidateMusicVideoKey(keyURI string) {
	if c != nil && c.mgr != nil {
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
