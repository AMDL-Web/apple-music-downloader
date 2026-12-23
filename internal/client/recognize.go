package client

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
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

// RecognizeResult is the response of POST /api/v1/recognize and /api/v1/recognize/file.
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

// RecognizeFile uploads an audio clip to POST /api/v1/recognize/file for
// server-side decoding, fingerprinting, and Apple Music catalog resolution.
func (c *Client) RecognizeFile(ctx context.Context, storefront, filename string, audio io.Reader) (RecognizeResult, error) {
	var out RecognizeResult
	var framing bytes.Buffer
	mw := multipart.NewWriter(&framing)
	if sf := strings.TrimSpace(storefront); sf != "" {
		if err := mw.WriteField("storefront", sf); err != nil {
			return out, err
		}
	}
	offset := 0
	if _, err := mw.CreateFormFile("file", filepath.Base(filename)); err != nil {
		return out, err
	}
	header := bytes.NewReader(framing.Bytes()[offset:])
	offset = framing.Len()
	if err := mw.Close(); err != nil {
		return out, err
	}
	trailer := bytes.NewReader(framing.Bytes()[offset:])
	body := io.MultiReader(header, audio, trailer)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/api/v1/recognize/file", nil), body)
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	err = c.sendRequest(req, &out, http.StatusOK)
	return out, err
}
