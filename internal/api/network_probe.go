package api

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"amdl/internal/alacrepair"
	"amdl/internal/config"
	"amdl/internal/wrapper"
)

const (
	networkTestTargetCatalogProxy     = "catalog_proxy"
	networkTestTargetMediaCDNIP       = "media_cdn_ip"
	networkTestTargetRemoteWrapper    = "remote_wrapper"
	networkTestTargetALACRepairRemote = "alac_repair_remote"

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
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, "wrapper.address is required to test a remote decryption backend")
			return
		}
		tokLocked := s.lockedKeys()["wrapper.token"] != ""
		if !tokLocked {
			if probe := config.NormalizeWrapperConfig(config.WrapperConfig{Address: addr}); probe.Token != "" && (tok == "" || tok == saved.Token) {
				addr = probe.Address
				tok = probe.Token
			}
		}
		probeCfg := config.NormalizeWrapperConfig(config.WrapperConfig{
			Enabled:        true,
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
	case networkTestTargetALACRepairRemote:
		saved := s.savedConfig().Download
		endpoint := strings.TrimSpace(req.Value)
		tok := strings.TrimSpace(req.Token)
		if tok == secretMask {
			tok = saved.ALACRepairRemoteToken
		}
		if endpoint == "" {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, "download.alac_repair_remote_url is required to test an ALAC repair service")
			return
		}
		if err := config.ValidateALACRepairRemoteURL(endpoint); err != nil {
			writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			return
		}
		probe := s.probeALACRepairRemote
		if probe == nil {
			probe = defaultProbeALACRepairRemote
		}
		writeJSON(w, http.StatusOK, probe(ctx, endpoint, tok))
	default:
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "target must be catalog_proxy, media_cdn_ip, remote_wrapper, or alac_repair_remote")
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

func defaultProbeMediaCDNIP(ctx context.Context, raw string) NetworkTestResult {
	return probeMediaCDNTarget(ctx, mediaCDNProbeHost, mediaCDNProbeDefaultPort, raw, nil)
}

func probeMediaCDNTarget(ctx context.Context, serverName, port, raw string, tlsCfg *tls.Config) NetworkTestResult {
	addrs, err := config.ParseMediaCDNIPs(raw)
	if err != nil {
		return NetworkTestResult{Succeeded: false, Error: err.Error()}
	}
	if len(addrs) == 0 {
		return probeSingleMediaCDNTarget(ctx, serverName, port, "", tlsCfg)
	}
	if len(addrs) == 1 {
		return probeSingleMediaCDNTarget(ctx, serverName, port, addrs[0].String(), tlsCfg)
	}
	return probeMediaCDNPool(ctx, serverName, port, addrs, tlsCfg)
}

func probeMediaCDNPool(ctx context.Context, serverName, port string, addrs []netip.Addr, tlsCfg *tls.Config) NetworkTestResult {
	return probeMediaCDNPoolWith(addrs, func(ip string) NetworkTestResult {
		return probeSingleMediaCDNTarget(ctx, serverName, port, ip, tlsCfg)
	})
}

func probeMediaCDNPoolWith(addrs []netip.Addr, probeOne func(ip string) NetworkTestResult) NetworkTestResult {
	start := time.Now()
	results := make([]NetworkTestResult, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		wg.Add(1)
		go func(idx int, ip string) {
			defer wg.Done()
			results[idx] = probeOne(ip)
		}(i, addr.String())
	}
	wg.Wait()

	var okSummaries, failSummaries []string
	bestMS := int64(-1)
	for i, r := range results {
		ip := addrs[i].String()
		if r.Succeeded {
			if bestMS < 0 || r.LatencyMS < bestMS {
				bestMS = r.LatencyMS
			}
			label := fmt.Sprintf("%s (%dms)", ip, r.LatencyMS)
			if pop := strings.TrimPrefix(strings.TrimPrefix(r.Detail, ip), " "); pop != "" {
				pop = strings.TrimSuffix(strings.TrimPrefix(pop, "("), ")")
				if pop != "" {
					label = fmt.Sprintf("%s (%dms, %s)", ip, r.LatencyMS, pop)
				}
			}
			okSummaries = append(okSummaries, label)
		} else {
			failSummaries = append(failSummaries, fmt.Sprintf("%s: %s", ip, r.Error))
		}
	}
	if bestMS < 0 {
		bestMS = time.Since(start).Milliseconds()
	}

	preview := okSummaries
	suffix := ""
	if len(preview) > 3 {
		preview = preview[:3]
		suffix = ", ..."
	}
	detail := ""
	if len(okSummaries) > 0 {
		detail = fmt.Sprintf("%d/%d ok · %s%s", len(okSummaries), len(addrs), strings.Join(preview, ", "), suffix)
	}
	if len(failSummaries) > 0 {
		failPreview := failSummaries
		failSuffix := ""
		if len(failPreview) > 2 {
			failPreview = failPreview[:2]
			failSuffix = ", ..."
		}
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: bestMS,
			Detail:    detail,
			Error:     fmt.Sprintf("%d/%d failed: %s%s", len(failSummaries), len(addrs), strings.Join(failPreview, "; "), failSuffix),
		}
	}
	return NetworkTestResult{
		Succeeded: true,
		LatencyMS: bestMS,
		Detail:    detail,
	}
}

func probeSingleMediaCDNTarget(ctx context.Context, serverName, port, ip string, tlsCfg *tls.Config) NetworkTestResult {
	targetHost := serverName
	if ip != "" {
		targetHost = ip
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second}
	var cfg *tls.Config
	if tlsCfg != nil {
		cfg = tlsCfg.Clone()
		if len(cfg.NextProtos) == 0 {
			cfg.NextProtos = []string{"http/1.1"}
		}
	} else {
		cfg = &tls.Config{
			ServerName: serverName,
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"http/1.1"},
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

	// Send a minimal HTTP/1.1 HEAD probe over the verified TLS connection so
	// LatencyMS reflects real edge HTTP response time (not just local proxy/SYN
	// or TLS handshake) and exposes Via edge PoP metadata when present.
	deadline := time.Now().Add(8 * time.Second)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = tlsConn.SetDeadline(deadline)
	stopCancel := context.AfterFunc(ctx, func() {
		_ = tlsConn.SetDeadline(time.Now())
	})
	defer stopCancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+serverName+"/", nil)
	if err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		}
	}
	req.Host = serverName
	req.Close = true
	req.Header.Set("User-Agent", "Mozilla/5.0")

	if err := req.Write(tlsConn); err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: time.Since(start).Milliseconds(),
			Error:     err.Error(),
		}
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: latency,
			Error:     err.Error(),
		}
	}
	_ = resp.Body.Close()

	if resp.StatusCode >= 500 {
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: latency,
			Error:     fmt.Sprintf("%s returned %s", targetHost, resp.Status),
		}
	}

	detail := serverName
	if ip != "" {
		detail = ip
	} else if rawConn.RemoteAddr() != nil {
		if host, _, splitErr := net.SplitHostPort(rawConn.RemoteAddr().String()); splitErr == nil && host != "" {
			detail = host
		}
	}
	if pop := extractMediaEdgePoP(resp.Header.Get("Via")); pop != "" {
		detail = fmt.Sprintf("%s (%s)", detail, pop)
	}
	return NetworkTestResult{
		Succeeded: true,
		LatencyMS: latency,
		Detail:    detail,
	}
}

// extractMediaEdgePoP pulls a short PoP identifier from Apple / 3rd-party CDN
// Via headers (e.g. "hkhkg1-edge-fx-014.ts.apple.com" -> "hkhkg1",
// "hkbn-hkhkg1a-fe-002.ec.edge.apple" -> "hkbn-hkhkg1a",
// "ens-cache14.cn7444[,403666]" -> "cn7444"). When a Via header contains
// multiple hops (upstream origin relay followed by the client-facing edge),
// direct edge PoP tags take precedence over upstream "-3p-pfe" relays and the
// last (closest-to-client) edge tag wins.
func extractMediaEdgePoP(via string) string {
	var edgePoP, relayPoP string
	for tok := range strings.FieldsSeq(via) {
		lower := strings.ToLower(strings.Trim(tok, ",;"))
		if idx := strings.Index(lower, "-edge-"); idx > 0 {
			edgePoP = lower[:idx]
			continue
		}
		if idx := strings.Index(lower, "-fe-"); idx > 0 && strings.Contains(lower, ".edge.apple") {
			edgePoP = lower[:idx]
			continue
		}
		if strings.Contains(lower, ".cn") {
			if _, after, ok := strings.Cut(lower, "."); ok {
				code, _, _ := strings.Cut(after, "[")
				code, _, _ = strings.Cut(code, ",")
				if strings.HasPrefix(code, "cn") && len(code) > 2 {
					edgePoP = code
					continue
				}
			}
		}
		if idx := strings.Index(lower, "-3p-pfe"); idx > 0 {
			relayPoP = lower[:idx+len("-3p-pfe")]
		}
	}
	if edgePoP != "" {
		return edgePoP
	}
	return relayPoP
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
	parts := make([]string, 0, 7)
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
	if caps := st.Capabilities; caps != nil {
		if caps.WebPlayback {
			parts = append(parts, "webPlayback")
		}
		if caps.MVFairPlayKey {
			parts = append(parts, "mvFairPlay")
		}
		if caps.License {
			if len(caps.LicenseDRMTypes) > 0 {
				parts = append(parts, fmt.Sprintf("license(%s)", strings.Join(caps.LicenseDRMTypes, ",")))
			} else {
				parts = append(parts, "license")
			}
		}
		if caps.Classic {
			parts = append(parts, "classic")
		}
	}
	if lim := st.Limits; lim != nil {
		if lim.MaxConcurrency > 0 {
			parts = append(parts, fmt.Sprintf("%d concurrent", lim.MaxConcurrency))
		}
		if lim.MaxRequestsPerSecond > 0 {
			parts = append(parts, fmt.Sprintf("%g req/s", lim.MaxRequestsPerSecond))
		}
		if lim.Tier != "" {
			parts = append(parts, lim.Tier)
		}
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
				return "remote decryption backend is reachable but not ready"
			}
			if len(st.Regions) == 0 {
				return "remote decryption backend reported no active regions"
			}
			return ""
		}(),
	}
}

func defaultProbeALACRepairRemote(ctx context.Context, endpoint, token string) NetworkTestResult {
	client, err := alacrepair.NewClient(alacrepair.Config{
		Endpoint: endpoint,
		Token:    token,
		Timeout:  networkProbeTimeout,
	})
	if err != nil {
		return NetworkTestResult{Succeeded: false, Error: err.Error()}
	}
	res, err := client.Probe(ctx)
	if err != nil {
		msg := err.Error()
		switch {
		case errors.Is(err, alacrepair.ErrUnauthorized):
			msg = "authentication failed (HTTP 401): check access token"
		case errors.Is(err, alacrepair.ErrProtocolMismatch):
			msg = "endpoint does not support v2 challenge-response protocol"
		case errors.Is(err, alacrepair.ErrUnsafeRedirect):
			msg = "endpoint returned an HTTP redirect, which is not permitted"
		}
		return NetworkTestResult{
			Succeeded: false,
			LatencyMS: res.LatencyMS,
			Error:     msg,
		}
	}
	return NetworkTestResult{
		Succeeded: true,
		LatencyMS: res.LatencyMS,
		Detail:    "protocol v2 ready",
	}
}
