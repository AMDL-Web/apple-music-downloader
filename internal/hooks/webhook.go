package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

var webhookClient = &http.Client{}

type webhookRunner struct {
	client *http.Client
}

// Run sends entry's request: its method, POST when unset, with its body
// template rendered over the payload, or the JSON payload itself when it has
// none; a GET carries no body. Content-Type is application/json, unless the
// entry's headers name another.
func (r *webhookRunner) Run(ctx context.Context, entry Entry, payload Payload) error {
	method := entry.Method
	if method == "" {
		method = http.MethodPost
	}
	var body io.Reader
	if method != http.MethodGet {
		var raw []byte
		var err error
		if entry.Body != "" {
			raw, err = renderBody(entry.Body, payload)
		} else {
			raw, err = json.Marshal(payload)
		}
		if err != nil {
			return fmt.Errorf("build body: %w", err)
		}
		body = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, entry.URL, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range entry.Headers {
		req.Header.Set(k, v)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if entry.Preset == "navidrome" {
		return checkSubsonicResponse(resp.Body)
	}
	return nil
}

// maxSubsonicResponseBytes caps the Subsonic status envelope read from a
// library-scan response; /rest/startScan replies are a few hundred bytes.
const maxSubsonicResponseBytes = 64 << 10

// checkSubsonicResponse validates the JSON envelope Subsonic/Navidrome
// endpoints return. Subsonic reports auth and permission failures (codes 40,
// 50, etc.) inside an HTTP 200 response rather than a 4xx status.
func checkSubsonicResponse(body io.Reader) error {
	raw, err := io.ReadAll(io.LimitReader(body, maxSubsonicResponseBytes))
	if err != nil {
		return fmt.Errorf("read Navidrome response: %w", err)
	}
	var envelope struct {
		Subsonic *struct {
			Status string `json:"status"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"subsonic-response"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Subsonic == nil {
		return fmt.Errorf("unexpected response from Navidrome (not a Subsonic JSON reply)")
	}
	if envelope.Subsonic.Status != "ok" {
		if e := envelope.Subsonic.Error; e != nil && e.Message != "" {
			return fmt.Errorf("subsonic error %d: %s", e.Code, e.Message)
		}
		return fmt.Errorf("subsonic status %q", envelope.Subsonic.Status)
	}
	return nil
}
