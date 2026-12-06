package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/fairplay"
	"amdl/internal/ids"
	"amdl/internal/limits"
	"amdl/internal/wrapper"
)

const (
	// WrapperHopHeader tracks AMDL server instance IDs across forwarded
	// wrapper requests to prevent recursive self-proxying or A->B->A loops.
	WrapperHopHeader = "X-AMDL-Hop"
	maxWrapperHops   = 4
	maxWrapperBody   = 16 << 20
	// playbackPriority outranks download jobs (which use positive queue order
	// ranks) so interactive desktop/Ringo playback never stalls behind bulk
	// album downloads.
	playbackPriority = -1
)

// WrapperGateway proxies the standard wrapper / native-lite protocol at the
// AMDL server root (/, outside /api/v1) so the decrypt core is a strict
// protocol subset of an AMDL server.
type WrapperGateway struct {
	// InstanceID uniquely identifies this AMDL server in X-AMDL-Hop. When
	// empty, NewWrapperGateway assigns a random ID.
	InstanceID string
	// UpstreamBase returns the current upstream wrapper base URL (e.g.
	// http://127.0.0.1:12340).
	UpstreamBase func() string
	// UpstreamToken returns the optional bearer token for upstream wrapper
	// requests.
	UpstreamToken func() string
	// KeyLookup resolves a FairPlay key URI through AMDL's shared template
	// cache and priority semaphore. When set, GET /key?format=aes128cbc hits
	// the shared cache first and upgrades legacy white-box wrappers to ~81 B
	// compact AES-128-CBC responses.
	KeyLookup func(ctx context.Context, adamID, keyURI string) (wrapper.SampleDecrypter, error)
	// OnAccountMutate runs after a mutating account endpoint (/login, /logout,
	// /accounts/login, /accounts/2fa, DELETE /accounts/{id}) succeeds so AMDL
	// invalidates cached FairPlay templates.
	OnAccountMutate func()
	// HTTPClient performs upstream requests. Defaults to a dedicated transport
	// with sensible timeouts when nil.
	HTTPClient *http.Client
}

// NewWrapperGateway returns a WrapperGateway with defaults populated.
func NewWrapperGateway(g WrapperGateway) *WrapperGateway {
	if g.InstanceID == "" {
		g.InstanceID = ids.NewID("amdl")
	}
	if g.HTTPClient == nil {
		g.HTTPClient = &http.Client{
			Timeout: 3 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &g
}

type wrapperEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data,omitempty"`
}

func writeWrapperJSON(w http.ResponseWriter, status int, code int, msg string, data any) {
	raw, _ := json.Marshal(wrapperEnvelope{Code: code, Msg: msg, Data: data})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// wrapperGatewayRoutes returns the root-mounted wrapper / native-lite routes
// when a WrapperGateway is wired into Server. None of these collide with /{$},
// /console/, or /api/v1/*.
func (s *Server) wrapperGatewayRoutes() []route {
	if s.wrapperGateway == nil {
		return nil
	}
	gw := s.wrapperGateway
	h := func(mutates bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.serveWrapperGateway(gw, w, r, mutates)
		})
	}
	return []route{
		{http.MethodGet, "/status", h(false)},
		{http.MethodGet, "/check", h(false)},
		{http.MethodGet, "/accounts", h(false)},
		{http.MethodPost, "/accounts/login", h(true)},
		{http.MethodPost, "/accounts/2fa", h(true)},
		{http.MethodDelete, "/accounts/{id}", h(true)},
		{http.MethodGet, "/token", h(false)},
		{http.MethodPost, "/login", h(true)},
		{http.MethodPost, "/logout", h(true)},
		{http.MethodGet, "/m3u8", h(false)},
		{http.MethodGet, "/key", h(false)},
		{http.MethodGet, "/lyrics", h(false)},
		{http.MethodGet, "/webplayback", h(false)},
		{http.MethodPost, "/license", h(false)},
		{http.MethodPost, "/decrypt-sample", h(false)},
	}
}

func (s *Server) serveWrapperGateway(gw *WrapperGateway, w http.ResponseWriter, r *http.Request, mutates bool) {
	cfg := s.currentConfig()
	if !cfg.Wrapper.Expose {
		writeWrapperJSON(w, http.StatusNotFound, http.StatusNotFound, "wrapper endpoints are disabled (set wrapper.expose: true)", nil)
		return
	}
	if r.URL.Path == "/token" && !cfg.Wrapper.ExposeToken {
		writeWrapperJSON(w, http.StatusForbidden, http.StatusForbidden, "wrapper /token endpoint is disabled (set wrapper.expose_token: true)", nil)
		return
	}

	// Cycle guard: reject requests that already traversed this server or
	// exceeded maxWrapperHops.
	hops := parseHopHeader(r.Header.Get(WrapperHopHeader))
	for _, id := range hops {
		if id == gw.InstanceID {
			writeWrapperJSON(w, http.StatusLoopDetected, http.StatusLoopDetected, "wrapper proxy loop detected", nil)
			return
		}
	}
	if len(hops) >= maxWrapperHops {
		writeWrapperJSON(w, http.StatusLoopDetected, http.StatusLoopDetected, "wrapper proxy hop limit exceeded", nil)
		return
	}

	// Fast path for GET /key?format=aes128cbc: serve directly from AMDL's
	// shared TemplateStore cache and priority queue, upgrading legacy
	// white-box wrappers to compact ~81 B AES-128-CBC replies.
	if r.Method == http.MethodGet && r.URL.Path == "/key" && gw.KeyLookup != nil {
		if s.tryServeCompactKey(gw, w, r) {
			return
		}
	}

	baseStr := ""
	if gw.UpstreamBase != nil {
		baseStr = strings.TrimSpace(gw.UpstreamBase())
	}
	if baseStr == "" {
		baseStr = strings.TrimSpace(cfg.Wrapper.Address)
	}
	base, err := url.Parse(baseStr)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		writeWrapperJSON(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "wrapper upstream address is not configured", nil)
		return
	}

	target := base.JoinPath(r.URL.Path)
	target.RawQuery = r.URL.RawQuery

	var bodyReader io.Reader
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxWrapperBody+1))
		if err != nil {
			writeWrapperJSON(w, http.StatusBadRequest, http.StatusBadRequest, "read request body: "+err.Error(), nil)
			return
		}
		if len(raw) > maxWrapperBody {
			writeWrapperJSON(w, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge, "request body too large", nil)
			return
		}
		if len(raw) > 0 {
			bodyReader = bytes.NewReader(raw)
		}
	}

	timeout := cfg.Wrapper.Timeout()
	if mutates {
		timeout = cfg.Wrapper.LoginTimeout() + 30*time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), bodyReader)
	if err != nil {
		writeWrapperJSON(w, http.StatusBadGateway, http.StatusBadGateway, err.Error(), nil)
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	if accept := r.Header.Get("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set(WrapperHopHeader, strings.Join(append(hops, gw.InstanceID), ","))
	token := ""
	if gw.UpstreamToken != nil {
		token = strings.TrimSpace(gw.UpstreamToken())
	} else {
		token = strings.TrimSpace(cfg.Wrapper.Token)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := gw.HTTPClient.Do(req)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeWrapperJSON(w, status, status, "wrapper upstream unavailable: "+err.Error(), nil)
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxWrapperBody))
	if err != nil {
		writeWrapperJSON(w, http.StatusBadGateway, http.StatusBadGateway, "read wrapper reply: "+err.Error(), nil)
		return
	}

	if r.Method == http.MethodGet && r.URL.Path == "/status" && resp.StatusCode == http.StatusOK && gw.KeyLookup != nil {
		respBody = advertiseKeyCompact(respBody)
	}

	if mutates && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if s.tokens != nil {
			s.tokens.RefreshSoon()
		}
		s.nudgeAccounts()
		if gw.OnAccountMutate != nil {
			gw.OnAccountMutate()
		}
	}

	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

// tryServeCompactKey serves GET /key?format=aes128cbc via AMDL's shared
// wrapper.Client cache when no per-account selector is present. It returns true
// if it wrote the response.
func (s *Server) tryServeCompactKey(gw *WrapperGateway, w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	if !strings.EqualFold(strings.TrimSpace(q.Get("format")), "aes128cbc") {
		return false
	}
	// If the caller asked for a specific account or storefront, forward
	// directly so multi-account routing on the upstream wrapper is preserved.
	if q.Get("account") != "" || q.Get("instance") != "" || q.Get("storefront") != "" {
		return false
	}
	adamID := strings.TrimSpace(q.Get("adamId"))
	keyURI := strings.TrimSpace(q.Get("uri"))
	if keyURI == "" {
		return false
	}
	if keyURI == wrapper.PrefetchKeyURI && adamID == "" {
		adamID = wrapper.PrefetchAdamID
	}
	if adamID == "" {
		return false
	}
	ctx := limits.WithPriority(r.Context(), playbackPriority)
	dec, err := gw.KeyLookup(ctx, adamID, keyURI)
	if err != nil {
		// Fall through on unsupported errors or report upstream failures with
		// the standard wrapper envelope so callers see clear diagnostics.
		status := http.StatusBadGateway
		if errors.Is(err, wrapper.ErrUnauthorized) {
			status = http.StatusUnauthorized
		} else if errors.Is(err, wrapper.ErrUnavailable) {
			status = http.StatusServiceUnavailable
		}
		writeWrapperJSON(w, status, status, err.Error(), nil)
		return true
	}
	tmpl, ok := dec.(*fairplay.Template)
	if !ok || !tmpl.FastPath() {
		return false
	}
	compact, ok := tmpl.CompactJSON()
	if !ok {
		return false
	}
	writeWrapperJSON(w, http.StatusOK, 0, "SUCCESS", json.RawMessage(compact))
	return true
}

// advertiseKeyCompact ensures GET /status replies from older wrappers still
// advertise capabilities.keyCompact=true when AMDL's compact /key fast-path is
// enabled (unless the upstream explicitly disabled /key in favor of
// decryptSample).
func advertiseKeyCompact(raw []byte) []byte {
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		return raw
	}
	code, ok := env["code"].(float64)
	if !ok || code != 0 {
		return raw
	}
	data, ok := env["data"].(map[string]any)
	if !ok {
		return raw
	}
	caps, _ := data["capabilities"].(map[string]any)
	if caps == nil {
		caps = map[string]any{"key": true, "keyCompact": true}
		data["capabilities"] = caps
	} else {
		if keyCap, hasKey := caps["key"].(bool); hasKey && !keyCap {
			return raw
		}
		caps["keyCompact"] = true
	}
	out, err := json.Marshal(env)
	if err != nil {
		return raw
	}
	return out
}

func parseHopHeader(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}
