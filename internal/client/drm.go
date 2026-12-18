package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"amdl/internal/drm"
)

// DRMCredentials returns the ordered PlayReady/Widevine credential pool and
// derived music-video capability flags.
func (c *Client) DRMCredentials(ctx context.Context) (drm.Snapshot, error) {
	var out drm.Snapshot
	err := c.do(ctx, http.MethodGet, "/api/v1/drm/credentials", nil, nil, &out)
	return out, err
}

// ImportDRMCredential uploads a .prd or .wvd credential blob to the backend.
func (c *Client) ImportDRMCredential(ctx context.Context, fileName string, data []byte, verify bool) (drm.Credential, error) {
	var out drm.Credential
	q := url.Values{}
	if name := strings.TrimSpace(fileName); name != "" {
		q.Set("filename", name)
	}
	if !verify {
		q.Set("verify", "false")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/api/v1/drm/credentials", q), bytes.NewReader(data))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if name := strings.TrimSpace(fileName); name != "" {
		req.Header.Set("X-Filename", name)
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, decodeAPIError(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("decode drm import response: %w", err)
	}
	return out, nil
}

// ReorderDRMCredentials sets the enabled credential IDs in priority order.
// Omitted stored credentials stay in the pool as disabled.
func (c *Client) ReorderDRMCredentials(ctx context.Context, enabledIDs []string) (drm.Snapshot, error) {
	var out drm.Snapshot
	if enabledIDs == nil {
		enabledIDs = []string{}
	}
	body := struct {
		IDs []string `json:"ids"`
	}{IDs: enabledIDs}
	err := c.do(ctx, http.MethodPut, "/api/v1/drm/credentials/order", nil, body, &out)
	return out, err
}

// VerifyDRMCredential runs a read-only Apple Music live license probe for id.
func (c *Client) VerifyDRMCredential(ctx context.Context, id string) (drm.Credential, error) {
	var out drm.Credential
	err := c.do(ctx, http.MethodPost, "/api/v1/drm/credentials/"+url.PathEscape(id)+"/verify", nil, nil, &out)
	return out, err
}

// VerifyAllDRMCredentials probes all stored credentials against Apple Music.
func (c *Client) VerifyAllDRMCredentials(ctx context.Context) (drm.Snapshot, error) {
	var out drm.Snapshot
	err := c.do(ctx, http.MethodPost, "/api/v1/drm/credentials/verify", nil, nil, &out)
	return out, err
}

// DeleteDRMCredential removes credential id and its stored private key.
func (c *Client) DeleteDRMCredential(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/drm/credentials/"+url.PathEscape(id), nil, nil, nil)
}
