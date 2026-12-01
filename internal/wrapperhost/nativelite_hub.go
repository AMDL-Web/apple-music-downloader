package wrapperhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	hubPrefetchKeyURI     = "skd://itunes.apple.com/P000000000/s1/e1"
	hubSlotWait           = 15 * time.Second
	hubUpstreamLimit      = 30 * time.Second
	hubRequestBudget      = 45 * time.Second
	hubMaxLiteReply       = 64 << 20
	hubRestartMin         = 2 * time.Second
	hubRestartMax         = 30 * time.Second
	hubHealthPollInterval = 15 * time.Second
	hubDegradeThreshold   = 3
)

type hubReply struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data,omitempty"`
}

func hubSuccess(data any) hubReply {
	return hubReply{Code: 0, Msg: "SUCCESS", Data: data}
}

func hubFailure(code int, msg string) hubReply {
	if code == 0 {
		code = 1
	}
	return hubReply{Code: code, Msg: msg}
}

func (r hubReply) write(w http.ResponseWriter) {
	raw, _ := json.Marshal(r)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// nativeAccount represents one signed-in Apple Music account supervised by
// nativeHub as a dedicated native-lite-server child process.
type nativeAccount struct {
	id         string
	name       string
	slots      chan struct{}
	tokenSlots chan struct{}

	// Guarded by nativeHub.mu.
	region      string
	port        int
	degraded    bool
	keyFails    int
	epochBase   uint64
	lastChildEp uint64
	pubEpoch    uint64
	proc        *nativeChild
	stopCh      chan struct{}
	doneCh      chan struct{}
	stopOnce    sync.Once
	graceful    bool
}

func newNativeAccount(id, name, region string) *nativeAccount {
	return &nativeAccount{
		id:         id,
		name:       name,
		region:     strings.ToLower(strings.TrimSpace(region)),
		slots:      make(chan struct{}, 2),
		tokenSlots: make(chan struct{}, 2),
	}
}

func (a *nativeAccount) readyLocked() bool { return a.port != 0 && a.region != "" && !a.degraded }

func (a *nativeAccount) end(graceful bool) {
	if a.stopCh == nil {
		return
	}
	a.stopOnce.Do(func() {
		a.graceful = graceful
		close(a.stopCh)
	})
}

// nativeHub runs an in-process loopback HTTP server exposing wrapper-manager's
// multi-account API directly over per-account native-lite-server child processes.
type nativeHub struct {
	runtimeDir    string
	serverBin     string
	dataDir       string
	instancesDir  string
	registryPath  string
	goos          string
	port          int
	log           io.Writer
	onEpochChange func()
	lites         *http.Client
	catalog       *nativeCatalog

	srv  *http.Server
	ln   net.Listener
	done chan struct{}

	mu       sync.Mutex
	regMu    sync.Mutex
	accounts []*nativeAccount
	logins   map[string]*nativeLogin
	pending  map[string]bool
	ready    bool
	stopping bool
}

type nativeHubOpts struct {
	RuntimeDir    string
	DataDir       string
	GOOS          string
	Port          int
	Log           io.Writer
	OnEpochChange func()
	// CatalogURL overrides amp-api for tests; empty uses production Apple Music URLs.
	CatalogClient *http.Client
}

func startNativeHub(opts nativeHubOpts) (*nativeHub, error) {
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	serverBin := filepath.Join(opts.RuntimeDir, nativeServerBinary(opts.GOOS))
	if !isRegularFile(serverBin) {
		return nil, fmt.Errorf("missing native-lite server binary at %s", serverBin)
	}
	instancesDir := filepath.Join(opts.DataDir, "instances")
	if err := os.MkdirAll(instancesDir, 0o700); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", opts.Port))
	if err != nil {
		return nil, fmt.Errorf("listen on 127.0.0.1:%d: %w", opts.Port, err)
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	liteTransport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     15 * time.Second,
	}
	catClient := opts.CatalogClient
	if catClient == nil {
		catClient = &http.Client{Timeout: 30 * time.Second}
	}
	h := &nativeHub{
		runtimeDir:    opts.RuntimeDir,
		serverBin:     serverBin,
		dataDir:       opts.DataDir,
		instancesDir:  instancesDir,
		registryPath:  filepath.Join(opts.DataDir, "instances.json"),
		goos:          opts.GOOS,
		port:          actualPort,
		log:           opts.Log,
		onEpochChange: opts.OnEpochChange,
		lites:         &http.Client{Transport: liteTransport},
		catalog:       newNativeCatalog(catClient),
		ln:            ln,
		done:          make(chan struct{}),
		logins:        map[string]*nativeLogin{},
		pending:       map[string]bool{},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/status", h.handleStatus)
	mux.HandleFunc("/token", h.handleToken)
	mux.HandleFunc("/login", h.handleLogin)
	mux.HandleFunc("/logout", h.handleLogout)
	mux.HandleFunc("/check", h.handleCheck)
	mux.HandleFunc("/m3u8", h.handleResource("/m3u8"))
	mux.HandleFunc("/key", h.handleResource("/key"))
	mux.HandleFunc("/lyrics", h.handleResource("/lyrics"))
	mux.HandleFunc("/webplayback", h.handleResource("/webplayback"))
	mux.HandleFunc("/license", h.handleLicense)

	h.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	h.bootAccounts()

	go func() {
		defer close(h.done)
		if err := h.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.logLine(fmt.Sprintf("[amdl] native-lite hub HTTP error: %v", err))
		}
	}()
	return h, nil
}

func (h *nativeHub) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	logins := make([]*nativeLogin, 0, len(h.logins))
	for _, l := range h.logins {
		logins = append(logins, l)
	}
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = h.srv.Shutdown(ctx)
	cancel()
	<-h.done

	for _, l := range logins {
		l.abort()
		l.waitSettled(5 * time.Second)
	}
	// Snapshot accounts only after HTTP requests and pending logins have
	// settled (and h.stopping prevents new children from starting).
	h.mu.Lock()
	accounts := make([]*nativeAccount, len(h.accounts))
	copy(accounts, h.accounts)
	h.mu.Unlock()

	var wg sync.WaitGroup
	for _, a := range accounts {
		a.end(true)
		if a.doneCh != nil {
			wg.Add(1)
			go func(ch <-chan struct{}) {
				defer wg.Done()
				<-ch
			}(a.doneCh)
		}
	}
	wg.Wait()
	h.lites.CloseIdleConnections()
}

func (h *nativeHub) exited() bool {
	select {
	case <-h.done:
		return true
	default:
		return false
	}
}

func (h *nativeHub) logLine(line string) {
	if h.log == nil {
		return
	}
	fmt.Fprintln(h.log, tokenPrefix.ReplaceAllString(line, "$1=<redacted>"))
}

func (h *nativeHub) bootAccounts() {
	entries, err := readNativeRegistry(h.registryPath)
	if err != nil {
		h.logLine(fmt.Sprintf("[amdl] warning: reading native-lite registry: %v", err))
		entries = nil
	}
	seen := map[string]bool{}
	var toStart []*nativeAccount
	for _, e := range entries {
		id := strings.ToLower(strings.TrimSpace(e.ID))
		if !canonicalUUID.MatchString(id) || seen[id] {
			continue
		}
		dir := filepath.Join(h.instancesDir, id)
		if !hasNativeSessionFiles(dir) {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(e.Name)
		if name == "" {
			name = readTrimmedFile(filepath.Join(dir, "APPLE_ID"))
		}
		region := strings.ToLower(strings.TrimSpace(e.Region))
		if region == "" {
			region = strings.ToLower(readTrimmedFile(filepath.Join(dir, "STOREFRONT_ID")))
		}
		toStart = append(toStart, newNativeAccount(id, name, region))
	}
	// Pick up any account directories present on disk even if instances.json was absent.
	if dirs, err := os.ReadDir(h.instancesDir); err == nil {
		for _, de := range dirs {
			if !de.IsDir() {
				continue
			}
			id := strings.ToLower(de.Name())
			if !canonicalUUID.MatchString(id) || seen[id] {
				continue
			}
			dir := filepath.Join(h.instancesDir, de.Name())
			if !hasNativeSessionFiles(dir) {
				continue
			}
			seen[id] = true
			toStart = append(toStart, newNativeAccount(
				id,
				readTrimmedFile(filepath.Join(dir, "APPLE_ID")),
				strings.ToLower(readTrimmedFile(filepath.Join(dir, "STOREFRONT_ID"))),
			))
		}
	}
	if len(toStart) > MaxAccounts {
		toStart = toStart[:MaxAccounts]
	}

	h.mu.Lock()
	h.accounts = toStart
	if len(toStart) == 0 {
		h.ready = true
	} else {
		for _, a := range toStart {
			h.pending[a.id] = true
		}
	}
	for _, a := range toStart {
		h.startAccountLocked(a)
	}
	h.mu.Unlock()
}

func (h *nativeHub) startAccountLocked(a *nativeAccount) {
	a.stopCh = make(chan struct{})
	a.doneCh = make(chan struct{})
	a.stopOnce = sync.Once{}
	a.graceful = false
	go h.superviseAccount(a)
}

func (h *nativeHub) superviseAccount(a *nativeAccount) {
	defer close(a.doneCh)
	acctDir := filepath.Join(h.instancesDir, a.id)
	backoff := hubRestartMin

	for {
		if isClosed(a.stopCh) {
			return
		}
		if err := prepareNativeAccountDir(acctDir, h.goos); err != nil {
			h.logLine(fmt.Sprintf("[native-lite %s] prepare dir failed: %v", a.id[:8], err))
			h.clearPending(a.id)
			if !waitOrStop(a.stopCh, backoff) {
				return
			}
			backoff = min(backoff*2, hubRestartMax)
			continue
		}
		port, err := freePort()
		if err != nil {
			h.logLine(fmt.Sprintf("[native-lite %s] pick port failed: %v", a.id[:8], err))
			if !waitOrStop(a.stopCh, backoff) {
				return
			}
			backoff = min(backoff*2, hubRestartMax)
			continue
		}
		args, env := nativeServeArgs(h.runtimeDir, acctDir, h.goos, port)

		var (
			procMu      sync.Mutex
			procRef     *nativeChild
			recycleOnce sync.Once
		)
		maxRSSKB := nativeMaxRSSKB(h.goos)
		maxHandles := nativeMaxHandles(h.goos)
		p, err := startNativeChild(h.serverBin, h.runtimeDir, args, env, false, func(line string) {
			h.logLine(fmt.Sprintf("[native-lite %s] %s", a.id[:8], line))
			if maxRSSKB == 0 && maxHandles == 0 {
				return
			}
			if !strings.Contains(line, "rss_kb=") && !strings.Contains(line, "handles=") {
				return
			}
			rssKB, handles := parseNativeStats(line)
			if (maxHandles > 0 && handles >= maxHandles) || (maxRSSKB > 0 && rssKB >= maxRSSKB) {
				procMu.Lock()
				cur := procRef
				procMu.Unlock()
				if cur != nil {
					recycleOnce.Do(func() {
						h.logLine(fmt.Sprintf("[native-lite %s] exceeded budget (rss_kb=%d handles=%d); recycling", a.id[:8], rssKB, handles))
						cur.budgetRecycle.Store(true)
						go cur.kill()
					})
				}
			}
		})
		if err != nil {
			h.logLine(fmt.Sprintf("[native-lite %s] start failed: %v", a.id[:8], err))
			h.clearPending(a.id)
			if !waitOrStop(a.stopCh, backoff) {
				return
			}
			backoff = min(backoff*2, hubRestartMax)
			continue
		}
		procMu.Lock()
		procRef = p
		procMu.Unlock()

		h.mu.Lock()
		a.proc = p
		h.mu.Unlock()

		region, childEp, readyErr := h.waitChildStatus(a.stopCh, p, port, 60*time.Second)
		if readyErr != nil {
			if isClosed(a.stopCh) {
				p.terminate(5 * time.Second)
				return
			}
			p.kill()
			h.clearPending(a.id)
			h.logLine(fmt.Sprintf("[native-lite %s] did not become ready: %v", a.id[:8], readyErr))
			if !waitOrStop(a.stopCh, backoff) {
				return
			}
			backoff = min(backoff*2, hubRestartMax)
			continue
		}

		backoff = hubRestartMin
		var notifyStale bool
		h.mu.Lock()
		prevPub := a.pubEpoch
		if a.lastChildEp > 0 {
			a.epochBase += a.lastChildEp
		}
		if childEp == 0 {
			childEp = 1
		}
		a.lastChildEp = childEp
		a.pubEpoch = a.epochBase + childEp
		if prevPub != 0 && a.pubEpoch != prevPub {
			notifyStale = true
		}
		a.port = port
		a.region = region
		a.degraded = false
		a.keyFails = 0
		delete(h.pending, a.id)
		if len(h.pending) == 0 {
			h.ready = true
		}
		h.mu.Unlock()
		if notifyStale && h.onEpochChange != nil {
			h.onEpochChange()
		}

		// Monitor child health & keyEpoch until it exits or we are asked to stop.
		ticker := time.NewTicker(hubHealthPollInterval)
		exited := false
		for !exited {
			select {
			case <-a.stopCh:
				ticker.Stop()
				if a.graceful {
					p.terminate(5 * time.Second)
				} else {
					p.kill()
				}
				h.clearAccountPort(a)
				return
			case <-p.done:
				ticker.Stop()
				exited = true
			case <-ticker.C:
				if _, ep, ok := h.probeChildStatus(port); ok {
					h.mu.Lock()
					a.keyFails = 0
					a.degraded = false
					h.mu.Unlock()
					if ep > 0 {
						h.observeChildEpoch(a, ep)
					}
				}
			}
		}

		h.clearAccountPort(a)
		if isClosed(a.stopCh) {
			return
		}
		if p.budgetRecycle.Load() {
			continue
		}
		h.logLine(fmt.Sprintf("[native-lite %s] exited (code %d); restarting in %s", a.id[:8], p.exitCode(), backoff))
		if !waitOrStop(a.stopCh, backoff) {
			return
		}
		backoff = min(backoff*2, hubRestartMax)
	}
}

func (h *nativeHub) observeChildEpoch(a *nativeAccount, childEp uint64) {
	h.mu.Lock()
	var notify bool
	if childEp != a.lastChildEp {
		a.lastChildEp = childEp
		a.pubEpoch = a.epochBase + childEp
		notify = true
	}
	h.mu.Unlock()
	if notify && h.onEpochChange != nil {
		h.onEpochChange()
	}
}

func (h *nativeHub) clearAccountPort(a *nativeAccount) {
	h.mu.Lock()
	a.port = 0
	a.proc = nil
	h.mu.Unlock()
}

func (h *nativeHub) clearPending(id string) {
	h.mu.Lock()
	delete(h.pending, id)
	if len(h.pending) == 0 {
		h.ready = true
	}
	h.mu.Unlock()
}

func (h *nativeHub) probeChildStatus(port int) (region string, keyEpoch uint64, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/status", port), nil)
	if err != nil {
		return "", 0, false
	}
	resp, err := h.lites.Do(req)
	if err != nil {
		return "", 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, false
	}
	var env struct {
		Code *int `json:"code"`
		Data struct {
			Regions  []string `json:"regions"`
			KeyEpoch uint64   `json:"keyEpoch"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env) != nil {
		return "", 0, false
	}
	if env.Code != nil && *env.Code != 0 {
		return "", 0, false
	}
	if len(env.Data.Regions) == 0 {
		return "", 0, false
	}
	return strings.ToLower(strings.TrimSpace(env.Data.Regions[0])), env.Data.KeyEpoch, true
}

func (h *nativeHub) waitChildStatus(stop <-chan struct{}, p *nativeChild, port int, timeout time.Duration) (string, uint64, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(nativePollEvery)
	defer ticker.Stop()
	for {
		if region, ep, ok := h.probeChildStatus(port); ok {
			return region, ep, nil
		}
		select {
		case <-p.done:
			return "", 0, fmt.Errorf("process exited with code %d", p.exitCode())
		case <-stop:
			return "", 0, errors.New("stopped")
		case <-deadline.C:
			return "", 0, errors.New("timed out waiting for /status")
		case <-ticker.C:
		}
	}
}

func (h *nativeHub) stopAccountByID(id string, remove bool) {
	h.mu.Lock()
	var target *nativeAccount
	idx := -1
	for i, a := range h.accounts {
		if a.id == id {
			target = a
			idx = i
			break
		}
	}
	if remove && idx >= 0 {
		h.accounts = append(h.accounts[:idx], h.accounts[idx+1:]...)
		delete(h.pending, id)
		if len(h.pending) == 0 {
			h.ready = true
		}
	}
	h.mu.Unlock()
	if target != nil {
		target.end(false)
		if target.doneCh != nil {
			<-target.doneCh
		}
	}
}

func (h *nativeHub) upsertAccount(id, name, region string) {
	h.regMu.Lock()
	entries, _ := readNativeRegistry(h.registryPath)
	found := false
	for i := range entries {
		if strings.EqualFold(entries[i].ID, id) {
			if name != "" {
				entries[i].Name = name
			}
			if region != "" {
				entries[i].Region = strings.ToLower(strings.TrimSpace(region))
			}
			found = true
			break
		}
	}
	if !found {
		entries = append(entries, registryEntry{ID: id, Name: name, Region: strings.ToLower(strings.TrimSpace(region))})
	}
	_ = writeNativeRegistry(h.registryPath, entries)
	h.regMu.Unlock()

	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return
	}
	var acct *nativeAccount
	for _, a := range h.accounts {
		if a.id == id {
			acct = a
			if name != "" {
				acct.name = name
			}
			if region != "" {
				acct.region = region
			}
			break
		}
	}
	if acct == nil {
		acct = newNativeAccount(id, name, region)
		h.accounts = append(h.accounts, acct)
	}
	h.startAccountLocked(acct)
	h.mu.Unlock()
}

func (h *nativeHub) waitAccountReady(id string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		ready := false
		for _, a := range h.accounts {
			if a.id == id && a.readyLocked() {
				ready = true
				break
			}
		}
		stopping := h.stopping
		h.mu.Unlock()
		if ready {
			return nil
		}
		if stopping {
			return errors.New("stopped")
		}
		time.Sleep(150 * time.Millisecond)
	}
	return errors.New("timed out waiting for account")
}

// --- HTTP handlers ---

func (h *nativeHub) handleStatus(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	regionsSet := map[string]bool{}
	regions := []string{}
	instances := make([]map[string]any, 0, len(h.accounts))
	ready := h.ready
	for _, a := range h.accounts {
		rdy := a.readyLocked()
		if rdy && !regionsSet[a.region] {
			regionsSet[a.region] = true
			regions = append(regions, a.region)
		}
		inst := map[string]any{
			"id":       a.id,
			"region":   a.region,
			"name":     a.name,
			"ready":    rdy,
			"degraded": a.degraded,
		}
		if a.pubEpoch > 0 {
			inst["keyEpoch"] = a.pubEpoch
		}
		instances = append(instances, inst)
	}
	clientCount := len(h.accounts)
	h.mu.Unlock()

	hubSuccess(map[string]any{
		"regions":     regions,
		"clientCount": clientCount,
		"ready":       ready,
		"instances":   instances,
	}).write(w)
}

func (h *nativeHub) handleToken(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	wantInstance := strings.TrimSpace(q.Get("instance"))
	wantRegion := strings.ToLower(strings.TrimSpace(q.Get("region")))

	h.mu.Lock()
	var chosen *nativeAccount
	for _, a := range h.accounts {
		if !a.readyLocked() {
			continue
		}
		if wantInstance != "" {
			if a.id == wantInstance || strings.EqualFold(a.name, wantInstance) {
				chosen = a
				break
			}
			continue
		}
		if wantRegion != "" {
			if a.region == wantRegion {
				chosen = a
				break
			}
			continue
		}
		chosen = a
		break
	}
	h.mu.Unlock()

	if chosen == nil {
		raw, _ := json.Marshal(hubFailure(http.StatusServiceUnavailable, "no matching logged-in account"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(raw)
		return
	}
	reply, err := h.callChild(chosen, chosen.tokenSlots, http.MethodGet, "/token", "", nil)
	if err != nil {
		raw, _ := json.Marshal(hubFailure(http.StatusServiceUnavailable, err.Error()))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(raw)
		return
	}
	// Enrich response with account name and canonical instance ID.
	var env struct {
		Code int            `json:"code"`
		Msg  string         `json:"msg"`
		Data map[string]any `json:"data"`
	}
	if json.Unmarshal(reply, &env) == nil && env.Code == 0 && env.Data != nil {
		if chosen.name != "" {
			env.Data["account"] = chosen.name
		}
		env.Data["instance"] = chosen.id
		if enriched, err := json.Marshal(env); err == nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(enriched)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(reply)
}

func (h *nativeHub) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		hubFailure(http.StatusMethodNotAllowed, "method not allowed").write(w)
		return
	}
	var req struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		hubFailure(http.StatusBadRequest, "invalid logout request").write(w)
		return
	}
	selector := strings.TrimSpace(req.ID)
	if selector == "" {
		selector = strings.TrimSpace(req.Username)
	}
	if selector == "" {
		hubFailure(http.StatusBadRequest, "missing id or username").write(w)
		return
	}

	h.mu.Lock()
	targetID := ""
	for _, a := range h.accounts {
		if a.id == selector || (a.name != "" && strings.EqualFold(a.name, selector)) {
			targetID = a.id
			break
		}
	}
	if targetID == "" {
		if canonicalUUID.MatchString(strings.ToLower(selector)) {
			targetID = strings.ToLower(selector)
		} else {
			targetID = nativeInstanceID(selector)
		}
	}
	pending := h.logins[targetID]
	h.mu.Unlock()

	if pending != nil {
		pending.abort()
		pending.waitSettled(nativeCancelWait)
	}
	h.stopAccountByID(targetID, true)
	if dir, ok := safeJoinUnder(h.instancesDir, targetID); ok {
		_ = os.RemoveAll(dir)
	}
	if loginDir, ok := safeJoinUnder(h.instancesDir, targetID+".login"); ok {
		_ = os.RemoveAll(loginDir)
	}

	h.regMu.Lock()
	entries, _ := readNativeRegistry(h.registryPath)
	kept := entries[:0]
	for _, e := range entries {
		if !strings.EqualFold(e.ID, targetID) {
			kept = append(kept, e)
		}
	}
	_ = writeNativeRegistry(h.registryPath, kept)
	h.regMu.Unlock()

	if h.onEpochChange != nil {
		h.onEpochChange()
	}
	hubSuccess(map[string]any{}).write(w)
}

func (h *nativeHub) handleCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		hubFailure(http.StatusMethodNotAllowed, "method not allowed").write(w)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		hubFailure(http.StatusBadRequest, "invalid check request").write(w)
		return
	}
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		hubFailure(http.StatusServiceUnavailable, "wrapper hub is stopping").write(w)
		return
	}
	var acct *nativeAccount
	for _, a := range h.accounts {
		if a.id == req.ID || (req.ID == "" && a.port != 0) {
			acct = a
			break
		}
	}
	h.mu.Unlock()
	if acct == nil {
		hubFailure(http.StatusNotFound, "account not found").write(w)
		return
	}
	start := time.Now()
	reply, err := h.callChild(acct, acct.slots, http.MethodGet, "/key", "adamId=0&uri="+hubPrefetchKeyURI, nil)
	if err != nil {
		hubFailure(http.StatusServiceUnavailable, err.Error()).write(w)
		return
	}
	if code := hubReplyCode(reply); code != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(reply)
		return
	}
	h.mu.Lock()
	acct.degraded = false
	acct.keyFails = 0
	h.mu.Unlock()
	hubSuccess(map[string]any{"id": acct.id, "ms": time.Since(start).Milliseconds()}).write(w)
}

func (h *nativeHub) handleResource(route string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		adamID := q.Get("adamId")
		if adamID == "" {
			hubFailure(http.StatusBadRequest, "missing adamId").write(w)
			return
		}
		if route == "/key" {
			uri := q.Get("uri")
			if uri == "" {
				hubFailure(http.StatusBadRequest, "missing uri").write(w)
				return
			}
			if uri == hubPrefetchKeyURI && adamID != "0" {
				hubFailure(http.StatusBadRequest, "invalid uri: the prefetch key uri needs adamId 0").write(w)
				return
			}
		}
		h.forward(w, r.Method, route, r.URL.RawQuery, adamID, nil)
	}
}

func (h *nativeHub) handleLicense(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		hubFailure(http.StatusMethodNotAllowed, "method not allowed").write(w)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		hubFailure(http.StatusBadRequest, "read body failed").write(w)
		return
	}
	var body struct {
		AdamID    string `json:"adamId"`
		Challenge string `json:"challenge"`
		URI       string `json:"uri"`
	}
	if json.Unmarshal(raw, &body) != nil || body.AdamID == "" || body.Challenge == "" || body.URI == "" {
		hubFailure(http.StatusBadRequest, "adamId, challenge and uri must be non-empty strings").write(w)
		return
	}
	h.forward(w, http.MethodPost, "/license", r.URL.RawQuery, body.AdamID, raw)
}

func (h *nativeHub) forward(w http.ResponseWriter, method, route, rawQuery, adamID string, body []byte) {
	start := time.Now()
	candidates := h.candidates(adamID)
	if len(candidates) == 0 {
		hubFailure(http.StatusServiceUnavailable, "no logged-in wrapper account is ready").write(w)
		return
	}
	var last []byte
	for i, a := range candidates {
		if i >= 3 || time.Since(start) >= hubRequestBudget {
			break
		}
		reply, err := h.callChild(a, a.slots, method, route, rawQuery, body)
		if err != nil {
			h.logLine(fmt.Sprintf("[native-lite %s] %s adamId=%s failed: %v", a.id[:8], route, adamID, err))
			h.mu.Lock()
			a.keyFails++
			if a.keyFails >= hubDegradeThreshold {
				a.degraded = true
			}
			h.mu.Unlock()
			continue
		}
		code := hubReplyCode(reply)
		if code == 0 {
			h.mu.Lock()
			a.keyFails = 0
			a.degraded = false
			h.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(reply)
			return
		}
		if code == 400 || (route == "/lyrics" && code == 404) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(reply)
			return
		}
		// Do not mark the account degraded on per-track HTTP 5xx responses:
		// client retries of a single unplayable key must not poison healthy
		// tracks on the same account.
		last = reply
	}
	if last != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(last)
		return
	}
	hubFailure(http.StatusServiceUnavailable, "no wrapper account answered").write(w)
}

func (h *nativeHub) candidates(adamID string) []*nativeAccount {
	h.mu.Lock()
	var ready []*nativeAccount
	regions := map[string]bool{}
	for _, a := range h.accounts {
		if a.readyLocked() {
			ready = append(ready, a)
			regions[a.region] = true
		}
	}
	h.mu.Unlock()
	if len(ready) <= 1 || len(regions) <= 1 || adamID == "0" {
		rand.Shuffle(len(ready), func(i, j int) { ready[i], ready[j] = ready[j], ready[i] })
		return ready
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	serves := h.catalog.servingRegions(ctx, regions, adamID)
	if serves != nil {
		var filtered []*nativeAccount
		for _, a := range ready {
			if serves[a.region] {
				filtered = append(filtered, a)
			}
		}
		if len(filtered) > 0 {
			ready = filtered
		}
	}
	rand.Shuffle(len(ready), func(i, j int) { ready[i], ready[j] = ready[j], ready[i] })
	return ready
}

func (h *nativeHub) callChild(a *nativeAccount, slots chan struct{}, method, route, rawQuery string, body []byte) ([]byte, error) {
	select {
	case slots <- struct{}{}:
	case <-time.After(hubSlotWait):
		return nil, errors.New("the wrapper is busy")
	}
	defer func() { <-slots }()

	h.mu.Lock()
	port := a.port
	h.mu.Unlock()
	if port == 0 {
		return nil, errors.New("the wrapper is not running")
	}
	ctx, cancel := context.WithTimeout(context.Background(), hubUpstreamLimit)
	defer cancel()
	u := "http://127.0.0.1:" + strconv.Itoa(port) + route
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.lites.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(io.LimitReader(resp.Body, hubMaxLiteReply))
}

func hubReplyCode(body []byte) int {
	var env struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(body, &env) != nil || env.Code == nil {
		return 0
	}
	return *env.Code
}

func waitOrStop(stop <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-stop:
		return false
	case <-t.C:
		return true
	}
}

func nativeBudgetEnv(names []string, def uint64) uint64 {
	for _, name := range names {
		v := strings.TrimSpace(os.Getenv(name))
		if v == "" {
			continue
		}
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			return n
		}
	}
	return def
}

func nativeMaxHandles(goos string) uint64 {
	var def uint64
	if goos == "windows" {
		def = 500000
	}
	return nativeBudgetEnv([]string{"WRAPPERHOST_MAX_HANDLES", "NATIVE_MAX_HANDLES"}, def)
}

func nativeMaxRSSKB(goos string) uint64 {
	var defMB uint64
	if goos == "windows" {
		defMB = 1536
	}
	return nativeBudgetEnv([]string{"WRAPPERHOST_MAX_RSS_MB", "NATIVE_MAX_RSS_MB"}, defMB) * 1024
}

func parseNativeStats(line string) (rssKB, handles uint64) {
	for _, field := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(field, "rss_kb="); ok {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				rssKB = n
			}
		} else if v, ok := strings.CutPrefix(field, "handles="); ok {
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				handles = n
			}
		}
	}
	return rssKB, handles
}

// --- Lightweight multi-storefront catalog router ---

var (
	catIndexJS   = regexp.MustCompile(`/assets/index~[^"']+\.js`)
	catJWTPat    = regexp.MustCompile(`eyJ[A-Za-z0-9_\-=]+\.[A-Za-z0-9_\-=]+\.[A-Za-z0-9_\-=]+`)
	catRegionPat = regexp.MustCompile(`^[a-z]{2}$`)
	catIDPat     = regexp.MustCompile(`^[0-9]+$`)
)

type nativeCatalog struct {
	client *http.Client
	webURL string
	apiURL string

	tokenMu sync.Mutex
	jwt     string
	jwtAt   time.Time

	mu      sync.Mutex
	answers map[string]catAnswer
	flights map[string]*catFlight
	sem     chan struct{}
}

type catAnswer struct {
	serves bool
	until  time.Time
}

type catFlight struct {
	done          chan struct{}
	serves, known bool
}

func newNativeCatalog(client *http.Client) *nativeCatalog {
	return &nativeCatalog{
		client:  client,
		webURL:  "https://music.apple.com",
		apiURL:  "https://amp-api.music.apple.com",
		answers: map[string]catAnswer{},
		flights: map[string]*catFlight{},
		sem:     make(chan struct{}, 4),
	}
}

func (c *nativeCatalog) servingRegions(ctx context.Context, regions map[string]bool, adamID string) map[string]bool {
	if !catIDPat.MatchString(adamID) {
		return nil
	}
	flights := map[string]*catFlight{}
	for r := range regions {
		flights[r] = c.probe(r, adamID)
	}
	out := map[string]bool{}
	known := 0
	for r, f := range flights {
		select {
		case <-f.done:
		case <-ctx.Done():
			continue
		}
		if f.known {
			known++
			out[r] = f.serves
		}
	}
	if known == 0 {
		return nil
	}
	return out
}

func (c *nativeCatalog) probe(region, adamID string) *catFlight {
	key := region + "/" + adamID
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.answers[key]; ok && time.Now().Before(a.until) {
		f := &catFlight{done: make(chan struct{}), serves: a.serves, known: true}
		close(f.done)
		return f
	}
	if f := c.flights[key]; f != nil {
		return f
	}
	f := &catFlight{done: make(chan struct{})}
	c.flights[key] = f
	go func() {
		serves, err := c.ask(region, adamID)
		c.mu.Lock()
		if err == nil {
			f.serves, f.known = serves, true
			ttl := 24 * time.Hour
			if !serves {
				ttl = 5 * time.Minute
			}
			c.answers[key] = catAnswer{serves: serves, until: time.Now().Add(ttl)}
		}
		delete(c.flights, key)
		c.mu.Unlock()
		close(f.done)
	}()
	return f
}

func (c *nativeCatalog) ask(region, adamID string) (bool, error) {
	if !catRegionPat.MatchString(region) {
		return false, fmt.Errorf("region %q", region)
	}
	c.sem <- struct{}{}
	defer func() { <-c.sem }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tok, err := c.token(ctx)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiURL+"/v1/catalog/"+region+"/songs/"+adamID, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Origin", "https://music.apple.com")
	resp, err := c.client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("catalog HTTP %d", resp.StatusCode)
	}
	var body struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return false, err
	}
	return len(body.Data) > 0, nil
}

func (c *nativeCatalog) token(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.jwt != "" && time.Since(c.jwtAt) < 24*time.Hour {
		return c.jwt, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.webURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	html, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	jsPath := catIndexJS.FindString(string(html))
	if jsPath == "" {
		return "", errors.New("index js bundle not found")
	}
	req2, err := http.NewRequestWithContext(ctx, http.MethodGet, c.webURL+jsPath, nil)
	if err != nil {
		return "", err
	}
	resp2, err := c.client.Do(req2)
	if err != nil {
		return "", err
	}
	js, err := io.ReadAll(io.LimitReader(resp2.Body, 32<<20))
	resp2.Body.Close()
	if err != nil {
		return "", err
	}
	jwt := catJWTPat.FindString(string(js))
	if jwt == "" {
		return "", errors.New("developer token not found")
	}
	c.jwt = jwt
	c.jwtAt = time.Now()
	return jwt, nil
}
