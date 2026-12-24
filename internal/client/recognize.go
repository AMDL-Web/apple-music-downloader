package client

import (
	"context"
	"net/http"
	"strings"
)

// RecognizeSignature is a wire-ready Shazam signature window.
type RecognizeSignature struct {
	URI      string  `json:"uri"`
	SampleMS int     `json:"sample_ms"`
	StartSec float64 `json:"start_sec,omitempty"`
}

// RecognizeMatch holds the raw Shazam identification metadata.
type RecognizeMatch struct {
	Matched      bool    `json:"matched"`
	ShazamKey    string  `json:"shazam_key,omitempty"`
	Title        string  `json:"title,omitempty"`
	Artist       string  `json:"artist,omitempty"`
	Album        string  `json:"album,omitempty"`
	ISRC         string  `json:"isrc,omitempty"`
	AppleMusicID string  `json:"apple_music_id,omitempty"`
	CoverURL     string  `json:"cover_url,omitempty"`
	OffsetSec    float64 `json:"offset_sec,omitempty"`
	WindowStart  float64 `json:"window_start_sec,omitempty"`
	RetryMS      int     `json:"retry_ms,omitempty"`
}

// RecognizeResult is the response of POST /api/v1/recognize.
type RecognizeResult struct {
	Matched    bool           `json:"matched"`
	Storefront string         `json:"storefront,omitempty"`
	Match      RecognizeMatch `json:"match"`
	Song       *SearchHit     `json:"song,omitempty"`
	Editions   []SearchHit    `json:"editions,omitempty"`
}

// RecognizeSignatures submits client-computed Shazam signatures to the backend
// for matching and authoritative Apple Music catalog enrichment.
func (c *Client) RecognizeSignatures(ctx context.Context, storefront string, sigs []RecognizeSignature) (RecognizeResult, error) {
	var out RecognizeResult
	req := struct {
		Storefront string               `json:"storefront,omitempty"`
		Signatures []RecognizeSignature `json:"signatures"`
	}{
		Storefront: strings.TrimSpace(storefront),
		Signatures: sigs,
	}
	err := c.do(ctx, http.MethodPost, "/api/v1/recognize", nil, req, &out, http.StatusOK)
	return out, err
}
