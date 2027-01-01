// Command mediareplay is a transparent HTTPS MITM proxy, corpus recorder,
// structured offline Apple Music download server, and deterministic WAN/fault
// injector for benchmarking and E2E testing amdl without live Apple CDNs.
//
// Modes:
//   - record  : fetch misses from origin, save complete 200/3xx responses to
//     the object store AND index Apple Music entities (albums, songs, playlists,
//     lyrics, subPlaybackDispatch plists, artwork stems) into the structured corpus.
//   - augment : like record, but only fetches entries missing from the existing
//     corpus/object cache (preserves already-recorded media across versions).
//   - replay  : answer from the structured Fake AM Server + object store with
//     Range/If-Range support, optional WAN shaping and fault injection. Pass
//     -strict to forbid all origin fetches (misses immediately fail with 599).
//
// Control endpoints (sent directly to the proxy address without CONNECT):
//   - GET  /__stats  : JSON counters (hits, structured_hits, misses, tls_handshakes, faults, ...)
//   - GET  /__reset  : reset counters (keeps cached corpus and active fault rules)
//   - GET  /__corpus : corpus inventory summary
//   - POST /__faults : hot-swap netProfile JSON at runtime
//   - POST /__rules  : hot-swap edgeRules JSON (refuse_3076, partial_unavailable, 404s)
//   - POST /__vpl    : register a virtual playlist JSON at runtime
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

const (
	modeRecord  = "record"
	modeAugment = "augment"
	modeReplay  = "replay"

	// statusStrictMiss is returned when -strict is enabled and a request cannot
	// be answered offline.
	statusStrictMiss = 599
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "status", "run", "abba":
			if err := runSubcommand(os.Args[1:]); err != nil {
				fmt.Fprintf(os.Stderr, "mediareplay %s: %v\n", os.Args[1], err)
				os.Exit(1)
			}
			return
		}
	}
	listen := flag.String("listen", "127.0.0.1:18600", "proxy listen address")
	dir := flag.String("dir", "mediareplay-cache", "corpus/cache directory; holds ca.pem, structured assets, and obj/")
	mode := flag.String("mode", modeReplay, "record, augment, or replay")
	mbps := flag.Float64("rate", 0, "global response bandwidth cap in MB/s across all connections; 0 is unlimited")
	strict := flag.Bool("strict", false, "in replay mode, forbid origin pass-through and fail misses with HTTP 599")
	fakeAM := flag.Bool("fake-am", true, "enable structured offline Apple Music download endpoints from corpus")
	netProfilePath := flag.String("net-profile", "", "optional path to netProfile JSON for WAN latency and fault injection")
	originHTTP1 := flag.Bool("origin-http1", true, "force HTTP/1.1 to origin during record/augment to avoid Apple CDN H2 stream throttling")
	flag.Parse()

	if *mode != modeRecord && *mode != modeAugment && *mode != modeReplay {
		log.Fatalf("-mode must be record, augment, or replay, not %q", *mode)
	}
	var prof netProfile
	if *netProfilePath != "" {
		loaded, err := loadNetProfile(*netProfilePath)
		if err != nil {
			log.Fatal(err)
		}
		prof = loaded
	}
	if *mbps > 0 {
		prof.RateMBps = *mbps
	}
	p, err := newProxyWithOptions(proxyOptions{
		Dir:         *dir,
		Mode:        *mode,
		Strict:      *strict,
		FakeAM:      *fakeAM,
		NetProfile:  prof,
		OriginHTTP1: *originHTTP1,
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("mediareplay %s (strict=%v fake-am=%v) on %s, corpus %s, CA %s",
		*mode, *strict, *fakeAM, *listen, *dir, filepath.Join(*dir, "ca.pem"))
	srv := &http.Server{Addr: *listen, Handler: p, ReadHeaderTimeout: 30 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

type proxyOptions struct {
	Dir         string
	Mode        string
	Strict      bool
	FakeAM      bool
	NetProfile  netProfile
	OriginHTTP1 bool
}

type proxy struct {
	dir     string
	mode    string
	record  bool
	augment bool
	strict  bool
	fakeAM  bool
	corpus  *corpusStore
	net     *netController
	ca      tls.Certificate
	caCert  *x509.Certificate
	origin  *http.Client

	mu         sync.Mutex
	leaves     map[string]*tls.Certificate
	misses     map[string]int64
	missSample []string
	inflight   map[string]chan struct{}

	hits, structuredHits, recorded, served atomic.Int64
	tlsHandshakes, httpRequests            atomic.Int64
	strictRejects                          atomic.Int64
}

// newProxy preserves the compact constructor used by unit tests.
func newProxy(dir string, record bool, mbps float64) (*proxy, error) {
	m := modeReplay
	if record {
		m = modeRecord
	}
	return newProxyWithOptions(proxyOptions{
		Dir:        dir,
		Mode:       m,
		FakeAM:     true,
		NetProfile: netProfile{RateMBps: mbps},
	})
}

func newProxyWithOptions(opts proxyOptions) (*proxy, error) {
	if opts.Mode == "" {
		opts.Mode = modeReplay
	}
	corpus, err := openCorpusStore(opts.Dir)
	if err != nil {
		return nil, err
	}
	ca, caCert, err := loadOrCreateCA(opts.Dir)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// The proxy itself must never go through HTTPS_PROXY, which points at it.
	transport.Proxy = nil
	if opts.OriginHTTP1 {
		var protos http.Protocols
		protos.SetHTTP1(true)
		transport.Protocols = &protos
		transport.ForceAttemptHTTP2 = false
		transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		if transport.TLSClientConfig == nil {
			transport.TLSClientConfig = &tls.Config{}
		}
		transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	}
	p := &proxy{
		dir:     opts.Dir,
		mode:    opts.Mode,
		record:  opts.Mode == modeRecord || opts.Mode == modeAugment,
		augment: opts.Mode == modeAugment,
		strict:  opts.Strict,
		fakeAM:  opts.FakeAM,
		corpus:  corpus,
		net:     newNetController(opts.NetProfile),
		ca:      ca,
		caCert:  caCert,
		origin: &http.Client{
			Transport: transport,
			Timeout:   10 * time.Minute,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		leaves:   map[string]*tls.Certificate{},
		misses:   map[string]int64{},
		inflight: map[string]chan struct{}{},
	}
	return p, nil
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodConnect:
		p.tunnel(w, r)
	case r.URL.Host == "" && r.URL.Path == "/__stats":
		p.writeStats(w)
	case r.URL.Host == "" && r.URL.Path == "/__reset":
		p.resetStats()
		p.writeStats(w)
	case r.URL.Host == "" && r.URL.Path == "/__corpus":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p.corpus.summary())
	case r.URL.Host == "" && r.URL.Path == "/__faults" && r.Method == http.MethodPost:
		p.handleUpdateFaults(w, r)
	case r.URL.Host == "" && r.URL.Path == "/__rules" && r.Method == http.MethodPost:
		p.handleUpdateRules(w, r)
	case r.URL.Host == "" && r.URL.Path == "/__vpl" && r.Method == http.MethodPost:
		p.handleRegisterVPL(w, r)
	default:
		p.handle(w, r)
	}
}

func (p *proxy) resetStats() {
	p.mu.Lock()
	p.misses = map[string]int64{}
	p.missSample = nil
	p.mu.Unlock()
	p.hits.Store(0)
	p.structuredHits.Store(0)
	p.recorded.Store(0)
	p.served.Store(0)
	p.tlsHandshakes.Store(0)
	p.httpRequests.Store(0)
	p.strictRejects.Store(0)
	if p.net != nil {
		p.net.resetCounters()
	}
}

func (p *proxy) writeStats(w http.ResponseWriter) {
	p.mu.Lock()
	misses := make(map[string]int64, len(p.misses))
	for k, v := range p.misses {
		misses[k] = v
	}
	samples := append([]string(nil), p.missSample...)
	p.mu.Unlock()
	var faults map[string]int64
	var stallEvents []stallEvent
	if p.net != nil {
		faults = p.net.faultSnapshot()
		stallEvents = p.net.stallEventSnapshot()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"hits":            p.hits.Load(),
		"structured_hits": p.structuredHits.Load(),
		"recorded":        p.recorded.Load(),
		"served_bytes":    p.served.Load(),
		"tls_handshakes":  p.tlsHandshakes.Load(),
		"http_requests":   p.httpRequests.Load(),
		"strict_rejects":  p.strictRejects.Load(),
		"misses":          misses,
		"miss_samples":    samples,
		"faults":          faults,
		"stall_events":    stallEvents,
	})
}

func (p *proxy) handleUpdateFaults(w http.ResponseWriter, r *http.Request) {
	var prof netProfile
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&prof); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.net.update(prof)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (p *proxy) handleUpdateRules(w http.ResponseWriter, r *http.Request) {
	var rules edgeRules
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&rules); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	p.corpus.setEdgeRules(rules)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (p *proxy) handleRegisterVPL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string          `json:"id"`
		Playlist virtualPlaylist `json:"playlist"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil || req.ID == "" {
		http.Error(w, "invalid virtual playlist payload", http.StatusBadRequest)
		return
	}
	p.corpus.setVirtualPlaylist(req.ID, req.Playlist)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": req.ID})
}

func (p *proxy) recordFault(kind string) {
	if p.net != nil {
		p.net.recordFault(kind)
	}
}

// tunnel terminates the client's TLS with a leaf for the CONNECT host signed
// by the proxy CA and serves the requests inside it.
func (p *proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	p.tlsHandshakes.Add(1)
	if p.net != nil {
		if !p.net.sleepHandshake(r.Context()) {
			return
		}
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		conn.Close()
		return
	}
	tlsConn := tls.Server(conn, &tls.Config{
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name, _, _ = net.SplitHostPort(host)
			}
			return p.leaf(name)
		},
	})
	inner := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.URL.Scheme, r.URL.Host = "https", r.Host
			p.handle(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	_ = inner.Serve(&oneConnListener{conn: tlsConn})
}

func (p *proxy) leaf(name string) (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.leaves[name]; ok {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(30 * 24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.ca.PrivateKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, p.ca.Certificate[0]}, PrivateKey: key}
	p.leaves[name] = c
	return c, nil
}

// cacheKey names a response by host and path. Query strings are kept (and
// canonicalized) only for AMP catalog APIs, whose include/extend/ids parameters
// change the body; CDN media and artwork URLs carry rotating signatures.
func cacheKey(r *http.Request) string {
	host := strings.ToLower(r.URL.Hostname())
	if port := r.URL.Port(); port != "" && port != "443" && port != "80" {
		host += ":" + port
	}
	key := host + r.URL.Path
	if (strings.Contains(host, "api.") || strings.Contains(host, "amp-api")) && r.URL.RawQuery != "" {
		key += "?" + canonicalQuery(r.URL.RawQuery)
	}
	return key
}

type entry struct {
	Key    string      `json:"key"`
	Status int         `json:"status"`
	Header http.Header `json:"header"`
}

var keptHeaders = []string{"Content-Type", "Content-Encoding", "ETag", "Last-Modified", "Cache-Control", "Location"}

func (p *proxy) paths(key string) (string, string) {
	sum := sha256.Sum256([]byte(key))
	base := filepath.Join(p.dir, "obj", hex.EncodeToString(sum[:]))
	return base + ".body", base + ".json"
}

func (p *proxy) handle(w http.ResponseWriter, r *http.Request) {
	p.httpRequests.Add(1)

	// Inject configured HTTP status faults (429/503) in replay mode before
	// serving cached or structured responses.
	if !p.record && p.net != nil && p.net.maybeInjectStatus(w, r) {
		return
	}

	// Read small POST bodies (subPlaybackDispatch XML plist or webPlayback JSON)
	// once so both FakeAM dispatch routing and recording can inspect them.
	var reqBody []byte
	isDispatchPost := r.Method == http.MethodPost && isPlayHost(r.URL.Hostname()) &&
		(strings.HasSuffix(r.URL.Path, "/subPlaybackDispatch") || strings.HasSuffix(r.URL.Path, "/webPlayback"))
	if isDispatchPost {
		var err error
		reqBody, err = readBodyLimited(r.Body, 4<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(reqBody))
	}

	// 1. In replay or augment mode, try structured Fake AM endpoints first.
	// In augment mode we skip synthetic auth/storefront replies so real
	// credentials continue working against live Apple during augmentation.
	if (!p.record || p.augment) && p.serveFakeAM(w, r, reqBody, p.augment) {
		return
	}

	// 2. Non-GET/HEAD requests outside structured Fake AM: pass through in
	// record/augment mode (also mirroring dispatch responses), or reject in strict replay.
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !p.record {
			p.recordMiss(r, cacheKey(r))
			if p.strict {
				p.strictRejects.Add(1)
				w.Header().Set("X-MediaReplay-Miss", "1")
				http.Error(w, "mediareplay strict miss", statusStrictMiss)
				return
			}
		}
		p.pass(w, r, reqBody, false)
		return
	}

	// 3. Try exact content-addressed object cache.
	key := cacheKey(r)
	if p.tryServeObject(w, r, key) {
		return
	}

	// 4. Artwork dimension fallback: if any size of this mzstatic artwork stem
	// is already cached, serve it rather than missing on a different WxH.
	if !p.record && isArtworkHost(r.URL.Hostname()) {
		if stem, ok := artworkStem(r.URL); ok {
			if altKey, ok := p.corpus.lookupArtworkStem(stem); ok && altKey != key {
				if p.tryServeObject(w, r, altKey) {
					return
				}
			}
		}
	}

	// 5. Cache miss handling.
	if !p.record {
		p.recordMiss(r, key)
		if p.strict {
			p.strictRejects.Add(1)
			w.Header().Set("X-MediaReplay-Miss", "1")
			http.Error(w, "mediareplay strict miss: "+key, statusStrictMiss)
			return
		}
		p.pass(w, r, reqBody, false)
		return
	}

	// 6. Record / augment mode: when amdl sends concurrent Range requests for
	// an uncached media object, fetch the complete 200 object once (coalesced
	// per key) and then serve the exact Range from the cached file.
	if r.Method == http.MethodGet && r.Header.Get("Range") != "" {
		if p.fetchFullAndServeCached(w, r, key) {
			return
		}
	}

	// Record / augment mode: fetch from origin and persist complete 200 or 3xx.
	keep := r.Method == http.MethodGet && r.Header.Get("Range") == ""
	p.pass(w, r, reqBody, keep)
}

// fetchFullAndServeCached coalesces concurrent Range misses on the same media
// URL into a single full-object GET against origin, commits it atomically to
// obj/, and serves r (including its exact Range) from the cached file.
func (p *proxy) fetchFullAndServeCached(w http.ResponseWriter, r *http.Request, key string) bool {
	for {
		p.mu.Lock()
		waitCh, busy := p.inflight[key]
		if !busy {
			waitCh = make(chan struct{})
			p.inflight[key] = waitCh
			p.mu.Unlock()
			defer func() {
				p.mu.Lock()
				delete(p.inflight, key)
				close(waitCh)
				p.mu.Unlock()
			}()
			break
		}
		p.mu.Unlock()
		select {
		case <-waitCh:
			if p.tryServeObject(w, r, key) {
				return true
			}
		case <-r.Context().Done():
			return false
		}
	}

	if p.tryServeObject(w, r, key) {
		return true
	}

	out, err := http.NewRequestWithContext(r.Context(), http.MethodGet, r.URL.String(), nil)
	if err != nil {
		return false
	}
	for k, vs := range r.Header {
		if hopHeader(k) {
			continue
		}
		ck := http.CanonicalHeaderKey(k)
		if ck == "Range" || ck == "If-Range" {
			continue
		}
		out.Header[k] = vs
	}
	resp, err := p.origin.Do(out)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return false
	}

	bodyPath, metaPath := p.paths(key)
	tmp, err := os.CreateTemp(filepath.Dir(bodyPath), "rec-full-*")
	if err != nil {
		return false
	}
	n, copyErr := io.Copy(tmp, resp.Body)
	closeErr := tmp.Close()
	complete := copyErr == nil && closeErr == nil && (resp.ContentLength < 0 || n == resp.ContentLength)
	if !complete {
		_ = os.Remove(tmp.Name())
		return false
	}
	if !p.commitObject(r, resp, tmp.Name(), bodyPath, metaPath) {
		return false
	}
	return p.tryServeObject(w, r, key)
}

func (p *proxy) recordMiss(r *http.Request, key string) {
	p.mu.Lock()
	p.misses[r.URL.Host]++
	if len(p.missSample) < 50 {
		p.missSample = append(p.missSample, r.Method+" "+key)
	}
	p.mu.Unlock()
	log.Printf("miss %s %s", r.Method, key)
}

func (p *proxy) tryServeObject(w http.ResponseWriter, r *http.Request, key string) bool {
	body, meta := p.paths(key)
	raw, err := os.ReadFile(meta)
	if err != nil {
		return false
	}
	var e entry
	if json.Unmarshal(raw, &e) != nil {
		return false
	}
	f, err := os.Open(body)
	if err != nil {
		return false
	}
	defer f.Close()
	p.hits.Add(1)
	p.serveCached(w, r, f, e)
	return true
}

func (p *proxy) serveCached(w http.ResponseWriter, r *http.Request, f *os.File, e entry) {
	var fault streamFault
	if p.net != nil {
		if !p.net.sleepRTT(r.Context(), r.URL.Hostname()) {
			return
		}
		fault = p.net.planStreamFault(r)
		if fault.extraTTFB > 0 && !sleepContext(r.Context(), fault.extraTTFB) {
			return
		}
	}
	for k, vs := range e.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	var globalLim *rate.Limiter
	if p.net != nil {
		globalLim = p.net.globalLimiter()
	}
	if e.Status != http.StatusOK {
		w.WriteHeader(e.Status)
		if r.Method == http.MethodHead {
			return
		}
		reader := io.Reader(f)
		if globalLim != nil || fault.perConnLim != nil {
			reader = &shapedReader{r: f, ctx: r.Context(), globalLim: globalLim, connLim: fault.perConnLim}
		}
		n, _ := io.Copy(w, reader)
		p.served.Add(n)
		return
	}
	modTime := time.Time{}
	if lm := e.Header.Get("Last-Modified"); lm != "" {
		modTime, _ = http.ParseTime(lm)
	}
	cw := &countingWriter{ResponseWriter: w}
	seeker := &shapedSeeker{
		File:      f,
		ctx:       r.Context(),
		net:       p.net,
		key:       e.Key,
		rangeHdr:  r.Header.Get("Range"),
		globalLim: globalLim,
		connLim:   fault.perConnLim,
		fault:     fault,
	}
	http.ServeContent(cw, r, "", modTime, seeker)
	p.served.Add(cw.n)
	if p.net != nil && !fault.isStallEdge && r.Context().Err() == nil && cw.n > 0 {
		p.net.noteCompletedRange(e.Key, r.Header.Get("Range"))
	}
}

// pass forwards r to the origin. In record/augment mode, it mirrors recognized
// structured Apple Music responses into corpusStore and persists complete 200
// or 3xx object responses.
func (p *proxy) pass(w http.ResponseWriter, r *http.Request, reqBody []byte, keep bool) {
	var bodyReader io.Reader = r.Body
	if reqBody != nil {
		bodyReader = bytes.NewReader(reqBody)
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), bodyReader)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vs := range r.Header {
		if hopHeader(k) {
			continue
		}
		out.Header[k] = vs
	}
	resp, err := p.origin.Do(out)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if hopHeader(k) {
			continue
		}
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)

	shouldMirrorStructured := p.record && p.corpus != nil && resp.StatusCode == http.StatusOK &&
		(isAMPHost(r.URL.Hostname()) ||
			(isPlayHost(r.URL.Hostname()) && (strings.HasSuffix(r.URL.Path, "/subPlaybackDispatch") || strings.HasSuffix(r.URL.Path, "/webPlayback"))) ||
			isArtworkHost(r.URL.Hostname()))

	isRedirect := resp.StatusCode == http.StatusMovedPermanently ||
		resp.StatusCode == http.StatusFound ||
		resp.StatusCode == http.StatusTemporaryRedirect ||
		resp.StatusCode == http.StatusPermanentRedirect

	if (!keep || (resp.StatusCode != http.StatusOK && !isRedirect)) && !shouldMirrorStructured {
		_, _ = io.Copy(w, resp.Body)
		return
	}

	// Capture small structured metadata/dispatch payloads in memory to index them.
	if shouldMirrorStructured && !isArtworkHost(r.URL.Hostname()) {
		var mem bytes.Buffer
		var dst io.Writer = io.MultiWriter(w, &mem)
		var tmp *os.File
		bodyPath, metaPath := p.paths(cacheKey(r))
		if keep && resp.StatusCode == http.StatusOK {
			if f, ferr := os.CreateTemp(filepath.Dir(bodyPath), "rec-*"); ferr == nil {
				tmp = f
				dst = io.MultiWriter(w, &mem, tmp)
			}
		}
		n, copyErr := io.Copy(dst, resp.Body)
		var closeErr error
		if tmp != nil {
			closeErr = tmp.Close()
		}
		complete := copyErr == nil && closeErr == nil && (resp.ContentLength < 0 || n == resp.ContentLength)
		if complete {
			plain := maybeGunzip(resp.Header.Get("Content-Encoding"), mem.Bytes())
			p.corpus.ingestResponse(r, reqBody, resp.StatusCode, plain)
			if tmp != nil {
				p.commitObject(r, resp, tmp.Name(), bodyPath, metaPath)
			}
		} else if tmp != nil {
			_ = os.Remove(tmp.Name())
		}
		return
	}

	bodyPath, metaPath := p.paths(cacheKey(r))
	tmp, err := os.CreateTemp(filepath.Dir(bodyPath), "rec-*")
	if err != nil {
		_, _ = io.Copy(w, resp.Body)
		return
	}
	n, copyErr := io.Copy(io.MultiWriter(w, tmp), resp.Body)
	closeErr := tmp.Close()
	complete := copyErr == nil && closeErr == nil && (resp.ContentLength < 0 || n == resp.ContentLength)
	if !complete {
		_ = os.Remove(tmp.Name())
		return
	}
	if p.commitObject(r, resp, tmp.Name(), bodyPath, metaPath) && shouldMirrorStructured && isArtworkHost(r.URL.Hostname()) {
		p.corpus.ingestResponse(r, reqBody, resp.StatusCode, []byte{1})
	}
}

func (p *proxy) commitObject(r *http.Request, resp *http.Response, tmpName, bodyPath, metaPath string) bool {
	e := entry{Key: cacheKey(r), Status: resp.StatusCode, Header: http.Header{}}
	for _, k := range keptHeaders {
		if v := resp.Header.Get(k); v != "" {
			e.Header.Set(k, v)
		}
	}
	raw, _ := json.Marshal(e)
	if os.Rename(tmpName, bodyPath) == nil && writeFileAtomic(metaPath, raw, 0o644) == nil {
		p.recorded.Add(1)
		return true
	}
	_ = os.Remove(tmpName)
	return false
}

func maybeGunzip(contentEncoding string, raw []byte) []byte {
	if !strings.EqualFold(strings.TrimSpace(contentEncoding), "gzip") || len(raw) == 0 {
		return raw
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return raw
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		return raw
	}
	return out
}

func hopHeader(k string) bool {
	switch http.CanonicalHeaderKey(k) {
	case "Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade":
		return true
	}
	return false
}

type countingWriter struct {
	http.ResponseWriter
	n int64
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.n += int64(n)
	return n, err
}

// oneConnListener hands one connection to http.Server, then reports closed
// once that connection ends.
type oneConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	mu   sync.Mutex
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.done == nil {
		l.done = make(chan struct{})
	}
	done := l.done
	l.mu.Unlock()
	var c net.Conn
	l.once.Do(func() { c = &closeNotifyConn{Conn: l.conn, done: done} })
	if c != nil {
		return c, nil
	}
	<-done
	return nil, net.ErrClosed
}

func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *closeNotifyConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

func loadOrCreateCA(dir string) (tls.Certificate, *x509.Certificate, error) {
	certPath, keyPath := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "ca-key.pem")
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		return c, leaf, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return tls.Certificate{}, nil, fmt.Errorf("load CA: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mediareplay local CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(5 * 365 * 24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return tls.Certificate{}, nil, err
	}
	c, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	return c, leaf, err
}
