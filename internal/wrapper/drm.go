package wrapper

import (
	"context"
	"fmt"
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

// runLocalDRMWithFailover executes a local-only MV webPlayback / DRM license
// call with the same candidate priority, fault observation, session-expiry
// circuit breaking, same-region failover, and error mapping used by audio.
func runLocalDRMWithFailover[T any](
	c *Client,
	ctx context.Context,
	localOp func(ctx context.Context) (T, error),
) (T, error) {
	var zero T
	sel, regionOnly, candidates, explicit := c.localCandidatesForContext(ctx)
	if len(candidates) == 0 {
		v, err := localOp(ctx)
		if !regionOnly && sel != "" {
			c.observeError(ctx, sel, err)
		}
		if err != nil {
			return zero, mapError(err)
		}
		return v, nil
	}
	var (
		lastErr        error
		failedAccounts []string
		triedAny       bool
	)
	for _, id := range candidates {
		if !explicit && c.isSchedulingExcluded(id) {
			continue
		}
		triedAny = true
		acctCtx := amcore.WithAccount(ctx, id)
		v, err := localOp(acctCtx)
		c.observeError(acctCtx, id, err)
		if err == nil {
			return v, nil
		}
		lastErr = err
		if ctx != nil && ctx.Err() != nil {
			return zero, mapError(err)
		}
		if isAccountFailoverError(err) {
			if lbl := strings.TrimSpace(c.accountLabelByID(id)); lbl != "" {
				failedAccounts = append(failedAccounts, lbl)
			}
		}
		if explicit || !isAccountFailoverError(err) {
			mapped := mapError(err)
			if len(failedAccounts) > 0 && isAccountFailoverError(err) {
				return zero, fmt.Errorf("account %s: %w", strings.Join(failedAccounts, ", "), mapped)
			}
			return zero, mapped
		}
	}
	if !triedAny {
		v, err := localOp(ctx)
		if !regionOnly && sel != "" {
			c.observeError(ctx, sel, err)
		}
		if err != nil {
			return zero, mapError(err)
		}
		return v, nil
	}
	mapped := mapError(lastErr)
	if len(failedAccounts) > 0 && isAccountFailoverError(lastErr) {
		return zero, fmt.Errorf("account %s: %w", strings.Join(failedAccounts, ", "), mapped)
	}
	return zero, mapped
}

// WebPlaybackMusicVideo resolves the multi-DRM HLS master playlist metadata for
// catalog music video adamID using an active signed-in local account.
func (c *Client) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if c == nil || (c.mgr == nil && c.nativeWebPlaybackMVFn == nil) {
		return ampapi.WebPlaybackVideo{}, ErrUnavailable
	}
	return runLocalDRMWithFailover(c, ctx, func(callCtx context.Context) (ampapi.WebPlaybackVideo, error) {
		if c.nativeWebPlaybackMVFn != nil {
			return c.nativeWebPlaybackMVFn(callCtx, adamID)
		}
		return c.mgr.WebPlaybackMusicVideo(callCtx, adamID)
	})
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge against
// Apple's acquireWebPlaybackLicense endpoint using an active signed-in account.
func (c *Client) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if c == nil || (c.mgr == nil && c.nativeAcquireDRMLicenseFn == nil) {
		return nil, ErrUnavailable
	}
	return runLocalDRMWithFailover(c, ctx, func(callCtx context.Context) ([]byte, error) {
		if c.nativeAcquireDRMLicenseFn != nil {
			return c.nativeAcquireDRMLicenseFn(callCtx, adamID, keySystem, keyURI, challenge)
		}
		return c.mgr.AcquireDRMLicense(callCtx, adamID, keySystem, keyURI, challenge)
	})
}

// AcquireFairPlayMusicVideoKey acquires and unwraps a built-in FairPlay content
// key (including out-of-band ContentIV when present) for an enhanced-HLS music
// video track using an active signed-in local account.
func (c *Client) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if c == nil || (c.mgr == nil && c.nativeAcquireFairPlayMVKeyFn == nil) {
		return nil, ErrUnavailable
	}
	return runLocalDRMWithFailover(c, ctx, func(callCtx context.Context) (*amcore.KeyMaterial, error) {
		if c.nativeAcquireFairPlayMVKeyFn != nil {
			return c.nativeAcquireFairPlayMVKeyFn(callCtx, adamID, keyURI, opts)
		}
		return c.mgr.AcquireFairPlayMusicVideoKey(callCtx, adamID, keyURI, opts)
	})
}

// HTTPClient returns a bounded HTTP client suitable for fetching Apple HLS
// manifests during read-only DRM verification and MV downloads.
func (c *Client) HTTPClient() *http.Client {
	if c != nil && c.httpClient != nil {
		return c.httpClient
	}
	return defaultDRMHTTPClient
}
