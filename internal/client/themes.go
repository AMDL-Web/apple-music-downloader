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

	"amdl/internal/themes"
)

// Themes returns the synced active theme selection and saved custom themes.
func (c *Client) Themes(ctx context.Context) (themes.Snapshot, error) {
	var out themes.Snapshot
	err := c.do(ctx, http.MethodGet, "/api/v1/themes", nil, nil, &out)
	return out, err
}

// SetActiveTheme updates the backend's synced active theme selection.
func (c *Client) SetActiveTheme(ctx context.Context, sel themes.Selection) (themes.Selection, error) {
	var out themes.Selection
	err := c.do(ctx, http.MethodPut, "/api/v1/themes/active", nil, sel, &out)
	return out, err
}

// PutTheme saves or updates custom theme id on the backend.
func (c *Client) PutTheme(ctx context.Context, id string, t themes.Theme) (themes.Theme, error) {
	var out themes.Theme
	err := c.do(ctx, http.MethodPut, "/api/v1/themes/"+url.PathEscape(id), nil, t, &out)
	return out, err
}

// DeleteTheme deletes custom theme id from the backend.
func (c *Client) DeleteTheme(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/themes/"+url.PathEscape(id), nil, nil, nil)
}

// UploadThemeAsset uploads a PNG/JPEG/WebP background image to the backend.
func (c *Client) UploadThemeAsset(ctx context.Context, contentType string, data []byte) (themes.AssetMeta, error) {
	var out themes.AssetMeta
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/api/v1/themes/assets", nil), bytes.NewReader(data))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", contentType)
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
		return out, fmt.Errorf("decode upload response: %w", err)
	}
	return out, nil
}

// ThemeAssetURL resolves a theme asset path or id into a full URL against this backend.
func (c *Client) ThemeAssetURL(assetIDOrPath string) string {
	s := strings.TrimSpace(assetIDOrPath)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return s
	}
	if strings.HasPrefix(s, "/api/v1/themes/assets/") {
		return c.base + s
	}
	return c.base + themes.AssetURL(s)
}

// FetchThemeAssetBytes downloads raw image bytes from rawURL using c's HTTP
// transport (working across native in-process, remote HTTP, demo, and js/wasm).
func (c *Client) FetchThemeAssetBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, themes.MaxAssetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > themes.MaxAssetBytes {
		return nil, fmt.Errorf("image exceeds %d bytes", themes.MaxAssetBytes)
	}
	return raw, nil
}
