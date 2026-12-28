// Package client talks to an amdl backend over its REST, playback RPC and SSE API
// (internal/api/openapi.yaml): typed requests, one SSE connection with a
// silence watchdog, and followers that keep a job list or one job current
// across disconnects. Every Go client of the backend shares it: the amdl CLI,
// its MCP server and TUI, and the desktop app; a backend embedded in the same
// process is just another base URL on 127.0.0.1.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
)

// requestTimeout bounds every non-streaming call; POST /lookup is bounded
// server-side at 15 s, so this leaves it room to answer.
const requestTimeout = 25 * time.Second

// headerTimeout bounds the wait for a response's headers, a stream's too.
var headerTimeout = 20 * time.Second

// Client is one backend. Its methods are safe for concurrent use.
type Client struct {
	base   string
	api    *http.Client
	stream *http.Client
	// Watchdog ends an SSE connection that delivers nothing, not even the
	// server's 15 s keepalive comment, for this long. A half-open TCP
	// connection (a NAS reboot, a laptop waking from sleep) otherwise blocks
	// the read forever.
	Watchdog time.Duration
	// RetryMin and RetryMax bound the backoff of the followers between
	// failed attempts: 1 s doubling up to 30 s unless set.
	RetryMin, RetryMax time.Duration
	// StreamYield, when non-nil, is called periodically while scanning an SSE
	// stream so single-threaded hosts (such as js/wasm) can yield between
	// bursts without blocking animation frames.
	StreamYield func(context.Context)
}

// New returns a client for the backend at base, such as
// "http://192.168.3.5:18570". A path, query or trailing slash is dropped:
// every route lives under /api/v1 of the origin.
func New(base string) (*Client, error) {
	origin, err := NormalizeBase(base)
	if err != nil {
		return nil, err
	}
	return newClient(origin, newTransport(runtime.GOOS)), nil
}

// NewAtBase returns a client for a backend hosted under an optional path prefix
// (such as "https://nas.example/amdl" behind a reverse proxy).
func NewAtBase(base string) (*Client, error) {
	resolved, err := NormalizeBaseWithPath(base)
	if err != nil {
		return nil, err
	}
	return newClient(resolved, newTransport(runtime.GOOS)), nil
}

// newTransport builds the default HTTP transport for goos. Non-browser targets
// dial loopback and LAN backends directly without consulting system proxies;
// js/wasm leaves the custom dialers nil so net/http falls back to the browser
// Fetch API instead of failing on raw DNS/TCP sockets.
func newTransport(goos string) *http.Transport {
	t := &http.Transport{
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
	}
	if goos != "js" {
		t.DialContext = (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return t
}

// NewWith returns a client for base whose requests go through rt instead of
// the network, such as a backend served in the same process.
func NewWith(base string, rt http.RoundTripper) (*Client, error) {
	origin, err := NormalizeBase(base)
	if err != nil {
		return nil, err
	}
	return newClient(origin, rt), nil
}

func newClient(origin string, rt http.RoundTripper) *Client {
	return &Client{
		base:     origin,
		api:      &http.Client{Transport: rt, Timeout: requestTimeout},
		stream:   &http.Client{Transport: rt},
		Watchdog: 45 * time.Second,
	}
}

// NormalizeBase returns the origin of a backend address typed by a person:
// a scheme defaults to http, and only scheme and host are kept.
func NormalizeBase(base string) (string, error) {
	u, err := parseBaseURL(base)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}

// NormalizeBaseWithPath normalizes a backend base URL while preserving any
// reverse-proxy path prefix (without trailing slash, query, or fragment).
func NormalizeBaseWithPath(base string) (string, error) {
	u, err := parseBaseURL(base)
	if err != nil {
		return "", err
	}
	p := strings.TrimRight(u.EscapedPath(), "/")
	return u.Scheme + "://" + u.Host + p, nil
}

func parseBaseURL(base string) (*url.URL, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil, errors.New("no server address")
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("server address %q: %w", base, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("server address %q: scheme must be http or https", base)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("server address %q has no host", base)
	}
	return u, nil
}

// Base returns the backend's origin.
func (c *Client) Base() string { return c.base }

// APIError is a non-2xx answer: the HTTP status and the backend's
// ErrorResponse, when the body held one.
type APIError struct {
	Status  int
	Code    string
	Message string
	// Details is error.details as sent, such as the BatchSubmitResponse of
	// no_urls_accepted or {"link": …} of a lookup error.
	Details json.RawMessage
}

func (e *APIError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d %s: %s", e.Status, e.Code, e.Message)
}

// ErrorCode returns the backend error code of err, or "" when err is not an
// APIError.
func ErrorCode(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}

func (c *Client) url(path string, query url.Values) string {
	u := c.base + path
	if len(query) > 0 {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		u += sep + query.Encode()
	}
	return u
}

// Call sends one request and returns the body of a 2xx answer as is, nil for an
// empty one, for callers that pass the backend's JSON through unchanged.
func (c *Client) Call(ctx context.Context, method, path string, query url.Values, body any) (json.RawMessage, error) {
	cl := c
	if isLongHookAction(method, path) && cl.api.Timeout > 0 && cl.api.Timeout < HookActionWait {
		cl = cl.WithTimeout(HookActionWait)
	}
	var raw json.RawMessage
	err := cl.do(ctx, method, path, query, body, &raw)
	if err == nil && method == http.MethodGet && path == "/api/v1/library/check" && query.Has("check_id") {
		if err := verifyCheckID(query, raw); err != nil {
			return nil, err
		}
	}
	return raw, err
}

func isLongHookAction(method, path string) bool {
	if method != http.MethodPost || !strings.HasPrefix(path, "/api/v1/hooks/") {
		return false
	}
	return strings.HasSuffix(path, "/test") || strings.HasSuffix(path, "/replay")
}

// LoginWait bounds a wrapper login or two-step request: longer than a wrapper
// amdl runs may take (wrapperhost.LoginLimit, which a test checks) and than
// wrapper.login_timeout_seconds' default for a wrapper-manager.
const LoginWait = 10 * time.Minute

// HookActionWait bounds synchronous webhook actions (test, replay), leaving
// headroom above the backend's 120 s maximum webhook timeout.
const HookActionWait = 135 * time.Second

// WithTimeout returns a client whose non-streaming calls wait up to d, for the
// response headers too; c keeps its own bounds.
func (c *Client) WithTimeout(d time.Duration) *Client {
	rt := c.api.Transport
	if t, ok := rt.(*http.Transport); ok {
		t = t.Clone()
		t.ResponseHeaderTimeout = d
		rt = t
	}
	cp := *c
	cp.api = &http.Client{Transport: rt, Timeout: d}
	return &cp
}

// do sends one request and decodes a 2xx JSON body into out (when non-nil).
// okStatus lists the statuses that count as success; empty means any 2xx.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any, okStatus ...int) error {
	return c.doWithHeaders(ctx, method, path, query, nil, body, out, okStatus...)
}

func (c *Client) doWithHeaders(ctx context.Context, method, path string, query url.Values, headers http.Header, body, out any, okStatus ...int) error {
	var reader io.Reader
	var contentType string
	if body != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return err
		}
		reader = bytes.NewReader(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
		contentType = "application/json"
	}
	return c.doRawWithHeaders(ctx, method, path, query, contentType, headers, reader, out, okStatus...)
}

func (c *Client) doRaw(ctx context.Context, method, path string, query url.Values, contentType string, body io.Reader, out any, okStatus ...int) error {
	return c.doRawWithHeaders(ctx, method, path, query, contentType, nil, body, out, okStatus...)
}

func (c *Client) doRawWithHeaders(ctx context.Context, method, path string, query url.Values, contentType string, headers http.Header, body io.Reader, out any, okStatus ...int) error {
	req, err := http.NewRequestWithContext(ctx, method, c.url(path, query), body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	resp, err := c.api.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if !statusOK(resp.StatusCode, okStatus) {
		return decodeAPIError(resp.StatusCode, raw)
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}
	return nil
}

func statusOK(status int, ok []int) bool {
	if len(ok) == 0 {
		return status >= 200 && status < 300
	}
	for _, s := range ok {
		if s == status {
			return true
		}
	}
	return false
}

func decodeAPIError(status int, raw []byte) error {
	apiErr := &APIError{Status: status}
	var body struct {
		Error struct {
			Code    string          `json:"code"`
			Message string          `json:"message"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &body) == nil {
		apiErr.Code, apiErr.Message, apiErr.Details = body.Error.Code, body.Error.Message, body.Error.Details
	}
	return apiErr
}

// ExportLogs calls GET /api/v1/logs/export and returns the raw bytes (zip,
// jsonl, or text), suggested filename from Content-Disposition (if any), and
// Content-Type.
func (c *Client) ExportLogs(ctx context.Context, query url.Values) (data []byte, filename string, contentType string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/api/v1/logs/export", query), nil)
	if err != nil {
		return nil, "", "", err
	}
	resp, err := c.WithTimeout(60 * time.Second).api.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	defer resp.Body.Close()
	// Bound response size to 64 MiB so a misbehaving server cannot OOM a client.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, "", "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", "", decodeAPIError(resp.StatusCode, raw)
	}
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, perr := mime.ParseMediaType(cd); perr == nil {
			filename = params["filename"]
		}
	}
	return raw, filename, resp.Header.Get("Content-Type"), nil
}

// ExportConfig calls GET /api/v1/config/export and returns the formatted
// portable JSON bytes and suggested filename from Content-Disposition (default
// "amdl-config.json").
func (c *Client) ExportConfig(ctx context.Context) (data []byte, filename string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/api/v1/config/export", nil), nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", decodeAPIError(resp.StatusCode, raw)
	}
	filename = "amdl-config.json"
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, perr := mime.ParseMediaType(cd); perr == nil && params["filename"] != "" {
			filename = params["filename"]
		}
	}
	return raw, filename, nil
}

// ImportConfig sends a portable configuration JSON document verbatim to
// POST /api/v1/config/import and decodes the merged result.
func (c *Client) ImportConfig(ctx context.Context, raw []byte) (ConfigImportResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/api/v1/config/import", nil), bytes.NewReader(raw))
	if err != nil {
		return ConfigImportResult{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return ConfigImportResult{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return ConfigImportResult{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ConfigImportResult{}, decodeAPIError(resp.StatusCode, body)
	}
	var out ConfigImportResult
	if err := json.Unmarshal(body, &out); err != nil {
		return ConfigImportResult{}, fmt.Errorf("POST /api/v1/config/import: decode response: %w", err)
	}
	return out, nil
}

// Health reads GET /api/v1/health. A degraded backend answers 503 with the
// same Health JSON body (status != ""), which is returned without an error;
// a proxy 503 or non-AMDL response without a status field is returned as an error.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	err := c.do(ctx, http.MethodGet, "/api/v1/health", nil, nil, &h, http.StatusOK, http.StatusServiceUnavailable)
	if err != nil {
		return h, err
	}
	if strings.TrimSpace(h.Status) == "" {
		return Health{}, &APIError{
			Status:  http.StatusServiceUnavailable,
			Code:    "invalid_health_response",
			Message: "server did not return an AMDL health status",
		}
	}
	return h, nil
}

// System reads GET /api/v1/system.
func (c *Client) System(ctx context.Context) (SystemInfo, error) {
	var s SystemInfo
	err := c.do(ctx, http.MethodGet, "/api/v1/system", nil, nil, &s)
	return s, err
}

// ProbeStorage calls POST /api/v1/system/storage-probe to measure and cache
// sequential R/W speed across downloads_dir and temp_dir.
func (c *Client) ProbeStorage(ctx context.Context, refresh bool) (StorageProbeResult, error) {
	var res StorageProbeResult
	body := map[string]bool{"refresh": refresh}
	err := c.WithTimeout(20*time.Second).do(ctx, http.MethodPost, "/api/v1/system/storage-probe", nil, body, &res)
	return res, err
}

// GetMediaCDNOptimize reads GET /api/v1/config/media-cdn/optimize.
func (c *Client) GetMediaCDNOptimize(ctx context.Context) (MediaCDNOptimizeSnapshot, error) {
	var snap MediaCDNOptimizeSnapshot
	err := c.do(ctx, http.MethodGet, "/api/v1/config/media-cdn/optimize", nil, nil, &snap)
	return snap, err
}

// StartMediaCDNOptimize starts POST /api/v1/config/media-cdn/optimize.
func (c *Client) StartMediaCDNOptimize(ctx context.Context, currentValue string) (MediaCDNOptimizeSnapshot, error) {
	var snap MediaCDNOptimizeSnapshot
	body := map[string]string{"current_value": currentValue}
	err := c.do(ctx, http.MethodPost, "/api/v1/config/media-cdn/optimize", nil, body, &snap)
	return snap, err
}

// CancelMediaCDNOptimize calls POST /api/v1/config/media-cdn/optimize/cancel.
func (c *Client) CancelMediaCDNOptimize(ctx context.Context) (MediaCDNOptimizeSnapshot, error) {
	var snap MediaCDNOptimizeSnapshot
	err := c.do(ctx, http.MethodPost, "/api/v1/config/media-cdn/optimize/cancel", nil, nil, &snap)
	return snap, err
}

// WrapperStatus reads GET /api/v1/wrapper/status.
func (c *Client) WrapperStatus(ctx context.Context) (WrapperStatus, error) {
	var s WrapperStatus
	err := c.do(ctx, http.MethodGet, "/api/v1/wrapper/status", nil, nil, &s)
	return s, err
}

// Stats reads GET /api/v1/stats over the last days UTC days.
func (c *Client) Stats(ctx context.Context, days int) (Stats, error) {
	var s Stats
	err := c.do(ctx, http.MethodGet, "/api/v1/stats", url.Values{"days": {strconv.Itoa(days)}}, nil, &s)
	return s, err
}

// LibrarySync reads GET /api/v1/library-sync.
func (c *Client) LibrarySync(ctx context.Context) (LibrarySync, error) {
	var s LibrarySync
	err := c.do(ctx, http.MethodGet, "/api/v1/library-sync", nil, nil, &s)
	return s, err
}

// Hooks reads GET /api/v1/hooks.
func (c *Client) Hooks(ctx context.Context) (Hooks, error) {
	var h Hooks
	err := c.do(ctx, http.MethodGet, "/api/v1/hooks", nil, nil, &h)
	return h, err
}

// HookPresets reads GET /api/v1/hooks/presets.
func (c *Client) HookPresets(ctx context.Context) ([]HookPreset, error) {
	var r struct {
		Presets []HookPreset `json:"presets"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/hooks/presets", nil, nil, &r)
	return r.Presets, err
}

// SetHooksEnabled sets hooks.yaml's master switch (PUT /api/v1/hooks).
func (c *Client) SetHooksEnabled(ctx context.Context, on bool) (Hooks, error) {
	var h Hooks
	err := c.do(ctx, http.MethodPut, "/api/v1/hooks", nil, map[string]bool{"enabled": on}, &h)
	return h, err
}

// PutHookOptions controls conditional HTTP preconditions on PUT /api/v1/hooks/{name}.
type PutHookOptions struct {
	// CreateOnly sends If-None-Match: * so the server returns 409 hook_exists
	// if a webhook with the same name already exists.
	CreateOnly bool
	// IfMatch sends If-Match: "<revision>" so the server returns 409
	// hook_conflict if the stored webhook changed concurrently (or 404 if deleted).
	IfMatch string
}

// PutHook creates or changes the webhook hook name (PUT /api/v1/hooks/{name}).
func (c *Client) PutHook(ctx context.Context, name string, w HookWrite) (HookEntry, error) {
	return c.PutHookWithOptions(ctx, name, w, PutHookOptions{})
}

// PutHookCreateOnly creates the webhook hook name only if it does not already
// exist, sending If-None-Match: * so the server returns 409 hook_exists on
// concurrent same-name creation instead of silently overwriting.
func (c *Client) PutHookCreateOnly(ctx context.Context, name string, w HookWrite) (HookEntry, error) {
	return c.PutHookWithOptions(ctx, name, w, PutHookOptions{CreateOnly: true})
}

// PutHookWithOptions writes the webhook hook name with optional conditional
// concurrency headers (If-None-Match / If-Match).
func (c *Client) PutHookWithOptions(ctx context.Context, name string, w HookWrite, opts PutHookOptions) (HookEntry, error) {
	var e HookEntry
	var hdr http.Header
	if opts.CreateOnly || opts.IfMatch != "" {
		hdr = http.Header{}
		if opts.CreateOnly {
			hdr.Set("If-None-Match", "*")
		}
		if opts.IfMatch != "" {
			hdr.Set("If-Match", `"`+opts.IfMatch+`"`)
		}
	}
	err := c.doWithHeaders(ctx, http.MethodPut, "/api/v1/hooks/"+url.PathEscape(name), nil, hdr, w, &e)
	return e, err
}

// DeleteHook removes the webhook hook name.
func (c *Client) DeleteHook(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/hooks/"+url.PathEscape(name), nil, nil, nil)
}

// TestHook sends the webhook hook name once with a sample payload.
func (c *Client) TestHook(ctx context.Context, name string) (HookTest, error) {
	var t HookTest
	cl := c
	if cl.api.Timeout > 0 && cl.api.Timeout < HookActionWait {
		cl = cl.WithTimeout(HookActionWait)
	}
	err := cl.do(ctx, http.MethodPost, "/api/v1/hooks/"+url.PathEscape(name)+"/test", nil, nil, &t)
	return t, err
}

// JobHookPayload reads GET /api/v1/downloads/{id}/hook-payload.
func (c *Client) JobHookPayload(ctx context.Context, jobID string) (HookPayload, error) {
	var p HookPayload
	err := c.do(ctx, http.MethodGet, "/api/v1/downloads/"+url.PathEscape(jobID)+"/hook-payload", nil, nil, &p)
	return p, err
}

// ReplayHook sends the webhook hook name once using the reconstructed terminal
// payload of jobID (POST /api/v1/hooks/{name}/replay).
func (c *Client) ReplayHook(ctx context.Context, name, jobID string) (HookTest, error) {
	var t HookTest
	cl := c
	if cl.api.Timeout > 0 && cl.api.Timeout < HookActionWait {
		cl = cl.WithTimeout(HookActionWait)
	}
	err := cl.do(ctx, http.MethodPost, "/api/v1/hooks/"+url.PathEscape(name)+"/replay", nil, map[string]string{"job_id": jobID}, &t)
	return t, err
}

// ReloadHooks reloads read-only exec hooks from hooks.yaml (POST /api/v1/hooks/reload).
func (c *Client) ReloadHooks(ctx context.Context) (Hooks, error) {
	var h Hooks
	err := c.do(ctx, http.MethodPost, "/api/v1/hooks/reload", nil, nil, &h)
	return h, err
}

// Rules reads GET /api/v1/rules.
func (c *Client) Rules(ctx context.Context) (Rules, error) {
	var r Rules
	err := c.do(ctx, http.MethodGet, "/api/v1/rules", nil, nil, &r)
	return r, err
}

// RuleCatalog returns the processors for the rule picker.
func (c *Client) RuleCatalog(ctx context.Context) ([]RuleProcessor, error) {
	r, err := c.RuleCatalogDetails(ctx)
	return r.Processors, err
}

// RuleCatalogDetails includes the condition and template vocabulary of the server.
func (c *Client) RuleCatalogDetails(ctx context.Context) (RuleCatalogResponse, error) {
	var r RuleCatalogResponse
	err := c.do(ctx, http.MethodGet, "/api/v1/rules/catalog", nil, nil, &r)
	return r, err
}

// PutRule creates or updates a processing rule (PUT /api/v1/rules/{id}).
func (c *Client) PutRule(ctx context.Context, id string, w RuleWrite) (Rule, error) {
	var r Rule
	err := c.do(ctx, http.MethodPut, "/api/v1/rules/"+url.PathEscape(id), nil, w, &r)
	return r, err
}

// DeleteRule removes processing rule id (DELETE /api/v1/rules/{id}).
func (c *Client) DeleteRule(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/rules/"+url.PathEscape(id), nil, nil, nil)
}

// ReorderRules updates processing rule order (PUT /api/v1/rules/order).
func (c *Client) ReorderRules(ctx context.Context, ids []string) (Rules, error) {
	var r Rules
	err := c.do(ctx, http.MethodPut, "/api/v1/rules/order", nil, map[string][]string{"ids": ids}, &r)
	return r, err
}

// PreviewRules evaluates rules against sample metadata (POST /api/v1/rules/preview).
func (c *Client) PreviewRules(ctx context.Context, req RulePreviewRequest) (RulePreviewResponse, error) {
	var r RulePreviewResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/rules/preview", nil, req, &r)
	return r, err
}

// Downloads reads one page of GET /api/v1/downloads.
func (c *Client) Downloads(ctx context.Context, q ListQuery) (DownloadList, error) {
	var l DownloadList
	err := c.do(ctx, http.MethodGet, "/api/v1/downloads", q.values(), nil, &l)
	return l, err
}

// Download reads GET /api/v1/downloads/{id}.
func (c *Client) Download(ctx context.Context, id string) (DownloadDetail, error) {
	var d DownloadDetail
	err := c.do(ctx, http.MethodGet, "/api/v1/downloads/"+url.PathEscape(id), nil, nil, &d)
	return d, err
}

// SubmitOptions are a submit's choices beyond its links and overrides.
type SubmitOptions struct {
	// Include picks an artist link's releases: "all" (the default),
	// "albums" or "singles". It is ignored for every other link type.
	Include string
}

// Submit posts a batch to POST /api/v1/downloads. When no URL was accepted
// the backend answers with an error whose details are the batch result; Submit
// returns that result alongside the APIError, so a caller can show each URL's
// reason either way.
func (c *Client) Submit(ctx context.Context, urls []string, overrides *config.DownloadOverrides) (domain.BatchSubmitResponse, error) {
	return c.SubmitWith(ctx, urls, overrides, SubmitOptions{})
}

// SubmitWith is Submit with options, for a batch whose links need more than
// urls and overrides.
func (c *Client) SubmitWith(ctx context.Context, urls []string, overrides *config.DownloadOverrides, opts SubmitOptions) (domain.BatchSubmitResponse, error) {
	var res domain.BatchSubmitResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/downloads", nil,
		domain.DownloadRequest{URLs: urls, Overrides: overrides, Include: opts.Include}, &res, http.StatusAccepted)
	var apiErr *APIError
	if errors.As(err, &apiErr) && len(apiErr.Details) > 0 {
		// A details body that is not a batch result leaves res empty, and the
		// APIError still says what went wrong.
		_ = json.Unmarshal(apiErr.Details, &res)
	}
	return res, err
}

// Lookup previews one link with POST /api/v1/lookup.
func (c *Client) Lookup(ctx context.Context, link string) (Lookup, error) {
	var l Lookup
	err := c.do(ctx, http.MethodPost, "/api/v1/lookup", nil, map[string]string{"url": link}, &l, http.StatusOK)
	return l, err
}

// Cancel cancels a queued or running job.
func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/api/v1/downloads/"+url.PathEscape(id)+"/cancel", nil, nil, nil)
}

// Delete removes a finished job and its records with DELETE
// /api/v1/downloads/{id}; a queued or running one answers job_active.
func (c *Client) Delete(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/downloads/"+url.PathEscape(id), nil, nil, nil)
}

// ClearQueue empties the active download queue with POST
// /api/v1/downloads/clear-queue.
func (c *Client) ClearQueue(ctx context.Context, req ClearQueueRequest) (ClearQueueResult, error) {
	var out ClearQueueResult
	err := c.do(ctx, http.MethodPost, "/api/v1/downloads/clear-queue", nil, req, &out, http.StatusOK)
	return out, err
}

// ClearDownloads removes non-active download history matching scope
// ("completed", "failed" or "all") with POST /api/v1/downloads/clear.
func (c *Client) ClearDownloads(ctx context.Context, scope string) (ClearDownloadsResult, error) {
	var out ClearDownloadsResult
	err := c.do(ctx, http.MethodPost, "/api/v1/downloads/clear", nil, map[string]string{"scope": scope}, &out, http.StatusOK)
	return out, err
}

// Move places a queued job elsewhere in the run order with POST
// /api/v1/downloads/{id}/move and returns the job with its new queue_order. A
// job or anchor that is not queued answers job_not_queued.
func (c *Client) Move(ctx context.Context, id string, req domain.MoveRequest) (domain.Job, error) {
	var res struct {
		Job domain.Job `json:"job"`
	}
	err := c.do(ctx, http.MethodPost, "/api/v1/downloads/"+url.PathEscape(id)+"/move", nil, req, &res, http.StatusOK)
	return res.Job, err
}

// Retry starts a failed or cancelled job's download again as a new job:
// queued with that job, or, for a record's run, already_downloaded or
// waiting when no run is queued.
func (c *Client) Retry(ctx context.Context, id string) (RunAnswer, error) {
	var out RunAnswer
	err := c.do(ctx, http.MethodPost, "/api/v1/downloads/"+url.PathEscape(id)+"/retry", nil, nil, &out, http.StatusOK, http.StatusAccepted)
	return out, err
}
