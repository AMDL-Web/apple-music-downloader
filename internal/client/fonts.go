package client

import (
	"context"
	"net/http"

	"amdl/internal/fontpack"
)

// FontPackStatus returns the server's same-origin WOFF2 UI font pack status.
func (c *Client) FontPackStatus(ctx context.Context) (fontpack.Status, error) {
	var out fontpack.Status
	err := c.do(ctx, http.MethodGet, "/api/v1/system/fonts", nil, nil, &out)
	return out, err
}

// InstallFontPack starts on-demand download of the server's WOFF2 UI font pack.
func (c *Client) InstallFontPack(ctx context.Context) (fontpack.Status, error) {
	var out fontpack.Status
	err := c.do(ctx, http.MethodPost, "/api/v1/system/fonts/install", nil, nil, &out)
	return out, err
}

// UninstallFontPack removes the server's cached WOFF2 UI font pack.
func (c *Client) UninstallFontPack(ctx context.Context) (fontpack.Status, error) {
	var out fontpack.Status
	err := c.do(ctx, http.MethodDelete, "/api/v1/system/fonts", nil, nil, &out)
	return out, err
}
