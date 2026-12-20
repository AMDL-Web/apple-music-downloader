package wrapper

import (
	"context"
	"errors"
	"net/http"
	"strings"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// HasReadyAccount reports whether the in-process engine has at least one
// signed-in account ready for authenticated Apple Music API calls.
func (c *Client) HasReadyAccount() bool {
	if c == nil || c.mgr == nil {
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

// WebPlaybackMusicVideo resolves the multi-DRM HLS master playlist metadata for
// catalog music video adamID using an active signed-in local account.
func (c *Client) WebPlaybackMusicVideo(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error) {
	if c == nil || c.mgr == nil {
		return ampapi.WebPlaybackVideo{}, errors.New("wrapper: in-process Apple Music engine unavailable")
	}
	return c.mgr.WebPlaybackMusicVideo(ctx, adamID)
}

// AcquireDRMLicense exchanges a PlayReady or Widevine license challenge against
// Apple's acquireWebPlaybackLicense endpoint using an active signed-in account.
func (c *Client) AcquireDRMLicense(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error) {
	if c == nil || c.mgr == nil {
		return nil, errors.New("wrapper: in-process Apple Music engine unavailable")
	}
	return c.mgr.AcquireDRMLicense(ctx, adamID, keySystem, keyURI, challenge)
}

// AcquireFairPlayMusicVideoKey acquires and unwraps a built-in FairPlay content
// key (including out-of-band ContentIV when present) for an enhanced-HLS music
// video track using an active signed-in local account.
func (c *Client) AcquireFairPlayMusicVideoKey(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error) {
	if c == nil || c.mgr == nil {
		return nil, errors.New("wrapper: in-process Apple Music engine unavailable")
	}
	return c.mgr.AcquireFairPlayMusicVideoKey(ctx, adamID, keyURI, opts)
}

// HTTPClient returns an HTTP client suitable for fetching Apple HLS manifests
// during read-only DRM verification and MV downloads.
func (c *Client) HTTPClient() *http.Client {
	return http.DefaultClient
}
