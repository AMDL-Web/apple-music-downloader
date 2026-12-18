package wrapper

import (
	"context"
	"errors"
	"net/http"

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

// HTTPClient returns an HTTP client suitable for fetching Apple HLS manifests
// during read-only DRM verification and MV downloads.
func (c *Client) HTTPClient() *http.Client {
	return http.DefaultClient
}
