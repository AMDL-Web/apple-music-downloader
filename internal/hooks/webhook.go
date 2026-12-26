package hooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"amdl/internal/buildinfo"
)

// SignatureHeader is the HTTP header carrying the HMAC-SHA256 digest of the
// exact rendered request body when Entry.Secret is configured.
const SignatureHeader = "X-AMDL-Signature-256"

// noWebhookRedirect refuses HTTP redirects for all webhooks (signed and
// unsigned) so custom auth headers, URL-borne secrets via Referer, HMAC
// signatures, and 307/308 POST bodies are never forwarded to another target.
func noWebhookRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

var webhookClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 64
	transport.MaxIdleConnsPerHost = 16
	transport.IdleConnTimeout = 90 * time.Second
	return &http.Client{
		Transport:     transport,
		CheckRedirect: noWebhookRedirect,
	}
}()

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
	needsTemplateData := (method != http.MethodGet && entry.Body != "")
	if !needsTemplateData {
		for _, v := range entry.Headers {
			if hasTemplateBraces(v) {
				needsTemplateData = true
				break
			}
		}
	}
	var tmplData map[string]any
	if needsTemplateData {
		var err error
		tmplData, err = payloadTemplateData(payload)
		if err != nil {
			return fmt.Errorf("build template data: %w", err)
		}
	}

	var rawBody []byte
	var body io.Reader
	if method != http.MethodGet {
		var err error
		if entry.Body != "" {
			rawBody, err = renderTemplateData(entry.Body, tmplData)
		} else {
			rawBody, err = json.Marshal(payload)
		}
		if err != nil {
			return fmt.Errorf("build body: %w", err)
		}
		body = bytes.NewReader(rawBody)
	}

	req, err := http.NewRequestWithContext(ctx, method, entry.URL, body)
	if err != nil {
		return fmt.Errorf("build request: %w", redactURLError(err))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range entry.Headers {
		rendered, err := renderHeaderValue(v, tmplData)
		if err != nil {
			return fmt.Errorf("build header %q: %w", k, err)
		}
		req.Header.Set(k, rendered)
	}
	if _, exists := req.Header["User-Agent"]; !exists {
		req.Header.Set("User-Agent", buildinfo.UserAgent())
	}
	if entry.Secret != "" {
		mac := hmac.New(sha256.New, []byte(entry.Secret))
		mac.Write(rawBody)
		req.Header.Set(SignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}

	client := r.client
	if client == nil || client == webhookClient {
		client = webhookClient
	} else {
		cp := *client
		cp.CheckRedirect = noWebhookRedirect
		client = &cp
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request: %w", redactURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.CopyN(io.Discard, resp.Body, maxSubsonicResponseBytes)
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	if entry.Preset == "navidrome" {
		return checkSubsonicResponse(resp.Body)
	}
	_, _ = io.CopyN(io.Discard, resp.Body, maxSubsonicResponseBytes)
	return nil
}

// redactURLError strips paths, query parameters, and userinfo from any
// *url.Error so transport failures logged, recorded in hook_failed events, or
// returned by POST /hooks/{name}/test never leak URL-borne credentials (such
// as Navidrome's Subsonic token/salt or a Telegram bot token).
func redactURLError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	redacted := *ue
	if u, parseErr := url.Parse(ue.URL); parseErr == nil && u.Scheme != "" && u.Host != "" {
		redacted.URL = u.Scheme + "://" + u.Host
	} else {
		redacted.URL = "<redacted>"
	}
	return &redacted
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
