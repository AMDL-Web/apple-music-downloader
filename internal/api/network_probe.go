package api

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/wrapper"
)

const (
	networkTestTargetCatalogProxy  = "catalog_proxy"
	networkTestTargetMediaCDNIP    = "media_cdn_ip"
	networkTestTargetRemoteWrapper = "remote_wrapper"

	networkProbeTimeout      = 10 * time.Second
	catalogProbeURL          = "https://amp-api.music.apple.com/v1/catalog/us/storefronts"
	mediaCDNProbeHost        = "aod.itunes.apple.com"
	mediaCDNProbeDefaultPort = "443"
)

type networkTestRequest struct {
	Target string `json:"target"`
	Value  string `json:"value"`
	Token  string `json:"token,omitempty"`
}

// NetworkTestResult is the response of POST /api/v1/config/test-network.
type NetworkTestResult struct {
	Succeeded bool   `json:"succeeded"`
	LatencyMS int64  `json:"latency_ms"`
	Detail    string `json:"detail,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) testNetwork(w http.ResponseWriter, r *http.Request) {
	var req networkTestRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), networkProbeTimeout)
	defer cancel()

	switch req.Target {
	case networkTestTargetCatalogProxy:
		value := req.Value
		if saved := s.savedConfig().Catalog.Proxy; saved != "" && value == config.RedactProxyURL(saved) {
			value = saved
		}
		proxyURL, err := config.ParseCatalogProxy(value)
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			return
		}
		probe := s.probeCatalogProxy
		if probe == nil {
			probe = defaultProbeCatalogProxy
		}
		writeJSON(w, http.StatusOK, probe(ctx, proxyURL))
	case networkTestTargetMediaCDNIP:
		if err := config.ValidateMediaCDNIP(req.Value); err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			return
		}
		probe := s.probeMediaCDNIP
		if probe == nil {
			probe = defaultProbeMediaCDNIP
		}
		writeJSON(w, http.StatusOK, probe(ctx, req.Value))
	case networkTestTargetRemoteWrapper:
		saved := s.savedConfig().Wrapper
		addr := strings.TrimSpace(req.Value)
		tok := strings.TrimSpace(req.Token)
		if addr != "" && saved.Address != "" && addr == config.RedactWrapperAddress(saved.Address) {
			addr = saved.Address
		}
		if tok == secretMask {
			tok = saved.Token
		}
		if addr == "" {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, "wrapper.address is required to test a remote wrapper")
			return
		}
		probeCfg := config.NormalizeWrapperConfig(config.WrapperConfig{
			Address:        addr,
			Token:          tok,
			TimeoutSeconds: int(networkProbeTimeout.Seconds()),
		})
		testCfg := config.Default()
		testCfg.Wrapper = probeCfg
		if err := testCfg.Validate(); err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			return
		}
		probe := s.probeRemoteWrapper
		if probe == nil {
			probe = defaultProbeRemoteWrapper
		}
		writeJSON(w, http.StatusOK, probe(ctx, probeCfg))
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "target must be catalog_proxy, media_cdn_ip, or remote_wrapper")
	}
}

func defaultProbeCatalogProxy(ctx context.Context, proxyURL *url.URL) NetworkTestResult {
	return probeCatalogProxyURL(ctx, catalogProbeURL, proxyURL)
}

func probeCatalogProxyURL(ctx context.Context, endpoint string, proxyURL *url.URL) NetworkTestResult {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.TLSHandshakeTimeout = 8 * time.Second
	tr.ResponseHeaderTimeout = networkProbeTimeout
	if proxyURL != nil {
		tr.Proxy = http.ProxyURL(proxyURL)
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	defer tr.CloseIdleConnections()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint, nil)
	if err != nil {
		return NetworkTestResult{Succeeded: false, Error: err.Error()}
	}
	httpReq.Header.Set("Origin", "https://music.apple.com")
	httpReq.Header.Set("User-Agent", "Mozilla/5.0")

	start := time.Now()
	resp, err := (&http.Client{Transport: tr}).Do(httpReq)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: latency,
			Error:     redactProxyErrMessage(err.Error(), proxyURL),
		}
	}
	_ = resp.Body.Close()

	host := httpReq.URL.Hostname()
	if resp.StatusCode == http.StatusUnauthorized || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return NetworkTestResult{
			Succeeded: true,
			LatencyMS: latency,
			Detail:    host,
		}
	}
	return NetworkTestResult{
		Succeeded: false,
		LatencyMS: latency,
		Error:     fmt.Sprintf("%s returned %s", host, resp.Status),
	}
}

func defaultProbeMediaCDNIP(ctx context.Context, ip string) NetworkTestResult {
	return probeMediaCDNTarget(ctx, mediaCDNProbeHost, mediaCDNProbeDefaultPort, ip, nil)
}

func probeMediaCDNTarget(ctx context.Context, serverName, port, ip string, tlsCfg *tls.Config) NetworkTestResult {
	targetHost := serverName
	if ip != "" {
		targetHost = ip
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	cfg := tlsCfg
	if cfg == nil {
		cfg = &tls.Config{
			ServerName: serverName,
			MinVersion: tls.VersionTLS12,
		}
	}

	start := time.Now()
	rawConn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(targetHost, port))
	if err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		}
	}
	defer rawConn.Close()

	tlsConn := tls.Client(rawConn, cfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		}
	}
	latency := time.Since(start).Milliseconds()
	detail := serverName
	if rawConn.RemoteAddr() != nil {
		if host, _, splitErr := net.SplitHostPort(rawConn.RemoteAddr().String()); splitErr == nil && host != "" {
			detail = host
		}
	}
	return NetworkTestResult{
		Succeeded: true,
		LatencyMS: latency,
		Detail:    detail,
	}
}

func redactProxyErrMessage(msg string, proxyURL *url.URL) string {
	if proxyURL == nil || proxyURL.User == nil {
		return msg
	}
	pass, ok := proxyURL.User.Password()
	if !ok || pass == "" {
		return msg
	}
	for _, secret := range []string{pass, url.QueryEscape(pass), url.PathEscape(pass)} {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, "...")
		}
	}
	return msg
}

func defaultProbeRemoteWrapper(ctx context.Context, cfg config.WrapperConfig) NetworkTestResult {
	start := time.Now()
	st, err := wrapper.ProbeRemote(ctx, cfg)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: latency,
			Error:     err.Error(),
		}
	}
	parts := make([]string, 0, 3)
	if len(st.Regions) > 0 {
		preview := st.Regions
		suffix := ""
		if len(preview) > 6 {
			preview = preview[:6]
			suffix = ", ..."
		}
		parts = append(parts, fmt.Sprintf("%d regions (%s%s)", len(st.Regions), strings.Join(preview, ", "), suffix))
	} else {
		parts = append(parts, "0 regions")
	}
	if st.CompactKey {
		parts = append(parts, "aes128cbc")
	}
	if !st.Ready {
		parts = append(parts, "not ready")
	}
	return NetworkTestResult{
		Succeeded: st.Ready && len(st.Regions) > 0,
		LatencyMS: latency,
		Detail:    strings.Join(parts, " · "),
		Error: func() string {
			if !st.Ready {
				return "remote wrapper is reachable but not ready"
			}
			if len(st.Regions) == 0 {
				return "remote wrapper reported no active regions"
			}
			return ""
		}(),
	}
}
