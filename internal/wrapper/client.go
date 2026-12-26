// Package wrapper adapts github.com/SyngUp/amcore-hiro-go's in-process native
// Apple Music engine (*amcore.Manager) and optional remote wrapper client
// (SyngUp/wrapper wrapper-lite, multi-region relays, and
// AMDL-Web/native-lite) to amdl's account, token, playback, decryption, and
// /api/v1/wrapper/* contracts.
package wrapper

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/buildinfo"
	"amdl/internal/config"
	"amdl/internal/credstore"
	"amdl/internal/logging"

	"github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"
)

var (
	ErrAuthenticationFailed = errors.New("authentication failed")
	ErrAlreadyLoggedIn      = errors.New("account already logged in")
	ErrLoginPending         = errors.New("login already pending")
	ErrLoginSessionNotFound = errors.New("login session not found")
	ErrLoginSessionBusy     = errors.New("login session busy")
	ErrLoginTimeout         = errors.New("login timed out")
	ErrAccountNotFound      = errors.New("account not found")
	ErrAccountLimit         = errors.New("account limit reached")
	ErrWrapperResponse      = errors.New("unexpected engine response")
	ErrLoginUnsupported     = errors.New("login unsupported")
	ErrCredentialsUnusable  = errors.New("credentials contain invalid characters")
	ErrInvalidTwoStepCode   = errors.New("invalid two-step verification code")
	ErrUnavailable          = errors.New("native Apple Music engine unavailable")
	ErrUnauthorized         = errors.New("unauthorized")
	ErrTokenUnsupported     = errors.New("token unsupported")
	ErrNoToken              = errors.New("no logged-in account")
	ErrSessionExpired       = errors.New("session expired")
	ErrReauthRequired       = errors.New("fresh authentication required")
	ErrDeviceLimitReached   = errors.New("device slot limit reached")
	ErrCredentialLocked     = errors.New("account credentials are locked")
	ErrAccountExists        = errors.New("account already exists")
)

const (
	LoginStatusLoggedIn     = amcore.LoginStatusLoggedIn
	LoginStatusNeedsTwoStep = amcore.LoginStatusNeedsTwoStep

	hybridRemoteStatusTimeout = 8 * time.Second
	deviceLimitCooldown       = 5 * time.Minute
)

// SampleDecrypter decrypts a single FairPlay sample in place.
// *fairplay.Key implements this interface (as well as FastPath).
type SampleDecrypter interface {
	DecryptSample(sample []byte)
}

// Instance describes one authenticated Apple Music account.
type Instance struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Region             string `json:"region"`
	Ready              bool   `json:"ready"`
	Locked             bool   `json:"locked,omitempty"`
	NeedsLogin         bool   `json:"needs_login,omitempty"`
	DeviceLimitReached bool   `json:"device_limit_reached,omitempty"`
}

// LoginResult is returned by StartLogin and SubmitTwoStepCode.
type LoginResult struct {
	Status  string `json:"status"`
	LoginID string `json:"login_id,omitempty"`
}

// TokenReply holds an account's minted media-user-token and refresh metadata.
type TokenReply struct {
	MusicToken    string `json:"music_token"`
	Region        string `json:"region"`
	RefreshedAt   int64  `json:"refreshed_at"`
	NextRefreshAt int64  `json:"next_refresh_at"`
}

// LyricsRequestOptions controls lyric language/variant fetching.
type LyricsRequestOptions struct {
	Language string
	Script   string
	Syllable bool
}

// ReplyError carries an HTTP-style upstream status code (used by media lyrics
// 404 fallback detection).
type ReplyError struct {
	Code int
	Body string
}

func (e *ReplyError) Error() string {
	if e == nil {
		return ""
	}
	if e.Body != "" {
		return fmt.Sprintf("upstream status %d: %s", e.Code, e.Body)
	}
	return fmt.Sprintf("upstream status %d", e.Code)
}

// RemoteCapabilities mirrors the capability flags advertised by a remote
// decryption backend's /status endpoint. Legacy wrapper-lite backends omit it.
type RemoteCapabilities struct {
	Key             bool     `json:"key"`
	KeyFormats      []string `json:"key_formats,omitempty"`
	WebPlayback     bool     `json:"web_playback,omitempty"`
	License         bool     `json:"license,omitempty"`
	LicenseDRMTypes []string `json:"license_drm_types,omitempty"`
	MVFairPlayKey   bool     `json:"mv_fairplay_key,omitempty"`
	Classic         bool     `json:"classic,omitempty"`
}

// RemoteLimits mirrors the server-declared concurrency and rate ceilings
// returned by GET /status (data.limits), plus the effective active RPS after
// clamping local wrapper.max_requests_per_second against the server ceiling.
type RemoteLimits struct {
	MaxConcurrency        int     `json:"max_concurrency,omitempty"`
	MaxRequestsPerSecond  float64 `json:"max_requests_per_second,omitempty"`
	MaxRequestsPerMinute  int     `json:"max_requests_per_minute,omitempty"`
	EdgeRequestsPerSecond float64 `json:"edge_requests_per_second,omitempty"`
	Tier                  string  `json:"tier,omitempty"`
	EffectiveRPS          float64 `json:"effective_requests_per_second,omitempty"`
}

// RemoteStatus summarizes the configured remote decryption backend.
type RemoteStatus struct {
	Configured   bool                `json:"configured"`
	Active       bool                `json:"active"`
	Address      string              `json:"address,omitempty"`
	Ready        bool                `json:"ready"`
	Regions      []string            `json:"regions"`
	ClientCount  int                 `json:"client_count,omitempty"`
	Degraded     int                 `json:"degraded,omitempty"`
	CompactKey   bool                `json:"compact_key,omitempty"`
	Capabilities *RemoteCapabilities `json:"capabilities,omitempty"`
	Limits       *RemoteLimits       `json:"limits,omitempty"`
	Error        string              `json:"error,omitempty"`
}

// Status is the engine's account and region state as GET /api/v1/wrapper/status
// returns it. Regions is never nil, so it encodes as [] when empty.
type Status struct {
	Ready                bool              `json:"ready"`
	LoggedIn             bool              `json:"logged_in"`
	Regions              []string          `json:"regions"`
	LoginSupported       bool              `json:"login_supported"`
	CredentialProtection *credstore.Status `json:"credential_protection,omitempty"`
	Remote               *RemoteStatus     `json:"remote,omitempty"`
	Instances            []Instance        `json:"-"`
	Listed               bool              `json:"-"`
	Name                 string            `json:"-"`
}

// Client wraps an in-process *amcore.Manager together with an optional
// decrypt-only remote wrapper (*amwrapper.Client).
type Client struct {
	cloudMu        sync.Mutex
	cloudClients   map[string]cloudSession
	mgr            *amcore.Manager
	credProtection *credstore.Status

	stateMu             sync.RWMutex
	health              amcore.AccountHealth
	accountOrder        []string
	schedulingExcluded  []string
	onSessionExpired    func(accountID string)
	onDeviceLimit       func(accountID string)
	onPlaybackChange    func()
	nextPlaybackSubID   int
	playbackSubscribers map[int]func()

	remoteMu           sync.RWMutex
	remoteProbeMu      sync.Mutex
	remoteCfg          config.WrapperConfig
	remote             *amwrapper.Client
	remoteCtx          context.Context
	remoteCancel       context.CancelFunc
	remoteRegions      []string
	remoteRegionsKnown bool
	remoteReady        bool
	remoteCaps         amwrapper.Capabilities
	remoteCapsKnown    bool
	remoteLastSeq      uint64
	remoteLastStatus   amwrapper.Status
	remoteHasStatus    bool
	remoteLastErr      error
	remoteStatusSeq    atomic.Uint64
	remoteProbeAt      time.Time
	oldRemotes         []*amwrapper.Client
	httpClient         *http.Client
	userAgent          string

	// Test seams (nil in production, where calls go to c.mgr / time.Now).
	localAccountsFn              func() []amcore.AccountInfo
	nativeM3U8Fn                 func(ctx context.Context, adamID string) (string, error)
	nativeClassicDispatchFn      func(ctx context.Context, adamID string) (*amcore.ClassicDispatch, error)
	nativeKeyFn                  func(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error)
	nativeLyricsFn               func(ctx context.Context, adamID string, opts amcore.LyricsOptions) (string, error)
	nativeWebPlaybackMVFn        func(ctx context.Context, adamID string) (ampapi.WebPlaybackVideo, error)
	nativeAcquireDRMLicenseFn    func(ctx context.Context, adamID, keySystem, keyURI string, challenge []byte) ([]byte, error)
	nativeAcquireFairPlayMVKeyFn func(ctx context.Context, adamID, keyURI string, opts amcore.FairPlayMusicVideoKeyOptions) (*amcore.KeyMaterial, error)
	nowFn                        func() time.Time
}

func (c *Client) now() time.Time {
	if c != nil && c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

// SetSessionExpiredHandler registers a callback invoked whenever an account's
// Store session is rejected by Apple with ErrSessionExpired.
func (c *Client) SetSessionExpiredHandler(fn func(accountID string)) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.onSessionExpired = fn
	c.stateMu.Unlock()
}

// SetDeviceLimitHandler registers a callback invoked whenever an account
// transitions into or out of Apple's 10-device authorization limit (3058).
func (c *Client) SetDeviceLimitHandler(fn func(accountID string)) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.onDeviceLimit = fn
	c.stateMu.Unlock()
}

// SetAccountOrder records the preferred account ID order (default first,
// matching SQLite accounts.position) so region selectors honor user-chosen
// defaults and fail over across same-region accounts in priority order. When
// the in-process manager is present, its persisted default account is also
// updated to the first known account ID.
func (c *Client) SetAccountOrder(ids []string) {
	if c == nil {
		return
	}
	order := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		order = append(order, id)
	}
	c.stateMu.Lock()
	c.accountOrder = order
	c.stateMu.Unlock()

	if c.mgr != nil {
		c.mgr.SetAccountOrder(order)
		for _, id := range order {
			if c.mgr.SetDefault(id) == nil {
				break
			}
		}
	}
	c.playbackChanged()
}

// SetSchedulingExcluded marks the listed account IDs as opted out of pooled
// playback scheduling (same-region sibling balancing and cross-region EAFP
// borrowing) in the in-process native engine. Passing nil or an empty slice
// re-enables scheduling for all accounts.
func (c *Client) SetSchedulingExcluded(ids []string) {
	if c == nil {
		return
	}
	excluded := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		excluded = append(excluded, id)
	}
	c.stateMu.Lock()
	c.schedulingExcluded = excluded
	c.stateMu.Unlock()

	if c.mgr != nil {
		c.mgr.SetSchedulingExcluded(excluded)
	}
	c.playbackChanged()
}

func (c *Client) isSchedulingExcluded(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	for _, sel := range c.schedulingExcluded {
		if strings.EqualFold(sel, id) {
			return true
		}
	}
	return false
}

func (c *Client) orderedLocalAccounts() []amcore.AccountInfo {
	accts := c.localAccounts()
	if len(accts) <= 1 {
		return accts
	}
	c.stateMu.RLock()
	order := append([]string(nil), c.accountOrder...)
	c.stateMu.RUnlock()
	out := append([]amcore.AccountInfo(nil), accts...)
	if len(order) == 0 {
		for i, a := range out {
			if a.Default && i > 0 {
				copy(out[1:i+1], out[:i])
				out[0] = a
				break
			}
		}
		return out
	}
	rank := make(map[string]int, len(order))
	for i, id := range order {
		rank[strings.ToLower(id)] = i
	}
	rankOf := func(id string) int {
		if r, ok := rank[strings.ToLower(id)]; ok {
			return r
		}
		return len(order)
	}
	for i := 1; i < len(out); i++ {
		cur := out[i]
		curRank := rankOf(cur.ID)
		j := i
		for j > 0 && rankOf(out[j-1].ID) > curRank {
			out[j] = out[j-1]
			j--
		}
		out[j] = cur
	}
	return out
}

func (c *Client) resolveAccountID(selector string) string {
	if c == nil {
		return strings.TrimSpace(selector)
	}
	sel := strings.TrimSpace(selector)
	accts := c.orderedLocalAccounts()
	if len(accts) == 0 {
		return sel
	}
	if sel == "" {
		return accts[0].ID
	}
	if ids, explicit := c.health.Candidates(accts, sel, c.now()); explicit {
		if len(ids) == 1 {
			return ids[0]
		}
		return ""
	}
	for _, a := range accts {
		if strings.EqualFold(a.Region, sel) {
			return a.ID
		}
	}
	return sel
}

func (c *Client) clearAccountFailures(selector string) {
	c.observeError(context.Background(), selector, nil)
}

func (c *Client) accountLabelByID(id string) string {
	for _, a := range c.localAccounts() {
		if strings.EqualFold(a.ID, id) {
			if name := strings.TrimSpace(a.Name); name != "" {
				return name
			}
			return a.ID
		}
	}
	return id
}

// isSessionExpiredError recognizes Apple Store / media-user-token session
// expiry via canonical sentinel errors and structured AMP API auth rejections.
func isSessionExpiredError(err error) bool {
	return errors.Is(err, ErrSessionExpired) ||
		errors.Is(err, amcore.ErrSessionExpired) ||
		ampapi.IsUserTokenRejected(err)
}

// Normalize errors that have already crossed the wrapper adapter.
func nativeOutcome(err error) error {
	switch {
	case isSessionExpiredError(err):
		return amcore.ErrSessionExpired
	case errors.Is(err, ErrDeviceLimitReached):
		return amcore.ErrDeviceLimitReached
	}
	return err
}

func isAccountFailoverError(err error) bool {
	return amcore.IsAccountFailure(nativeOutcome(err))
}

func (c *Client) observeError(ctx context.Context, selector string, err error) {
	if c == nil {
		return
	}
	if strings.TrimSpace(selector) == "" {
		if amcore.RegionFromContext(ctx) != "" {
			return
		}
		selector = amcore.AccountFromContext(ctx)
	}
	id := c.resolveAccountID(selector)
	if id == "" {
		return
	}
	now := c.now()
	before, after := c.health.Observe(id, nativeOutcome(err), now, deviceLimitCooldown)
	c.stateMu.RLock()
	expired, limited := c.onSessionExpired, c.onDeviceLimit
	c.stateMu.RUnlock()
	if before != after {
		c.playbackChanged()
	}
	if !before.SessionExpired && after.SessionExpired && expired != nil {
		expired(id)
	}
	if limited != nil && (now.Before(before.DeviceLimitUntil) != now.Before(after.DeviceLimitUntil) ||
		!before.DeviceLimitUntil.IsZero() && after.DeviceLimitUntil.IsZero()) {
		limited(id)
	}
}

// OpenOptions configures Open for the in-process native Apple Music engine and
// optional remote wrapper compatibility backend.
type OpenOptions struct {
	KeyCacheDir          string
	MigrateFrom          string
	HTTPClient           *http.Client
	AMPClient            *ampapi.Client
	Wrapper              config.WrapperConfig
	StorageCodec         amcore.StorageCodec
	CredentialProtection *credstore.Status
	// UserAgent optionally overrides the HTTP User-Agent sent to remote
	// wrappers. When empty, [buildinfo.WrapperUserAgent] is used.
	UserAgent string
}

// PlaybackRouteObserver receives pooled playback routing events (same-region
// and cross-region load balancing) emitted by the in-process engine for calls
// executing under a context tagged with [WithPlaybackRouteObserver].
type PlaybackRouteObserver func(amcore.PlaybackRouteEvent)

type playbackRouteObserverKey struct{}

// WithPlaybackRouteObserver attaches fn to ctx so *Client forwards matching
// amcore.PlaybackRouteEvent notifications for requests belonging to that job.
func WithPlaybackRouteObserver(ctx context.Context, fn PlaybackRouteObserver) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, playbackRouteObserverKey{}, fn)
}

// NotifyPlaybackRoute forwards a pooled route to the observing job.
func NotifyPlaybackRoute(ctx context.Context, ev amcore.PlaybackRouteEvent) {
	if ctx != nil {
		if obs, ok := ctx.Value(playbackRouteObserverKey{}).(PlaybackRouteObserver); ok {
			obs(ev)
		}
	}
}

type playbackCacheObserverKey struct{}

// WithPlaybackCacheObserver scopes playback cache hits to the calling job.
func WithPlaybackCacheObserver(ctx context.Context, fn func(amcore.PlaybackCacheEvent)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, playbackCacheObserverKey{}, fn)
}

// NotifyPlaybackCacheHit forwards a manifest or key cache hit to the observing job.
func NotifyPlaybackCacheHit(ctx context.Context, ev amcore.PlaybackCacheEvent) {
	if ctx != nil {
		if obs, ok := ctx.Value(playbackCacheObserverKey{}).(func(amcore.PlaybackCacheEvent)); ok {
			obs(ev)
		}
	}
}

// CrossRegionRefusalObserver receives peer-storefront regional refusal events
// emitted by the in-process engine under [amcore.CrossRegionEAFP] so batch
// callers can trigger on-demand peer verification after a failure.
type CrossRegionRefusalObserver func(amcore.CrossRegionRefusalEvent)

type crossRegionRefusalObserverKey struct{}

// WithCrossRegionRefusalObserver attaches fn to ctx so *Client forwards
// matching amcore.CrossRegionRefusalEvent notifications for that job.
// Preserve earlier observers so peer verification and telemetry can coexist.
func WithCrossRegionRefusalObserver(ctx context.Context, fn CrossRegionRefusalObserver) context.Context {
	if fn == nil {
		return ctx
	}
	if prev, ok := ctx.Value(crossRegionRefusalObserverKey{}).(CrossRegionRefusalObserver); ok {
		next := fn
		fn = func(ev amcore.CrossRegionRefusalEvent) {
			prev(ev)
			next(ev)
		}
	}
	return context.WithValue(ctx, crossRegionRefusalObserverKey{}, fn)
}

// NotifyCrossRegionRefusal invokes any [CrossRegionRefusalObserver] attached
// to ctx via [WithCrossRegionRefusalObserver].
func NotifyCrossRegionRefusal(ctx context.Context, ev amcore.CrossRegionRefusalEvent) {
	if ctx == nil {
		return
	}
	if obs, ok := ctx.Value(crossRegionRefusalObserverKey{}).(CrossRegionRefusalObserver); ok && obs != nil {
		obs(ev)
	}
}

// Open opens (or initializes) a native Apple Music state directory and
// configures any optional remote wrapper backend from opts.Wrapper.
func Open(stateDir string, opts OpenOptions) (*Client, error) {
	if opts.MigrateFrom != "" {
		migrateLegacyHiroAccounts(opts.MigrateFrom, stateDir)
	}
	c := &Client{
		httpClient: opts.HTTPClient,
		userAgent:  strings.TrimSpace(opts.UserAgent),
	}
	if opts.CredentialProtection != nil {
		cp := *opts.CredentialProtection
		c.credProtection = &cp
	}
	mgr, err := amcore.Open(stateDir, amcore.ManagerOptions{
		KeyCacheDir:     opts.KeyCacheDir,
		HTTPClient:      opts.HTTPClient,
		AMPClient:       opts.AMPClient,
		CrossRegionMode: amcore.CrossRegionEAFP,
		Health:          &c.health,
		StorageCodec:    opts.StorageCodec,
		OnAccountOutcome: func(accountID string, err error) {
			c.observeError(context.Background(), accountID, err)
		},
		OnPlaybackRoute:      NotifyPlaybackRoute,
		OnPlaybackCacheHit:   NotifyPlaybackCacheHit,
		OnCrossRegionRefusal: NotifyCrossRegionRefusal,
	})
	if err != nil {
		return nil, err
	}
	c.mgr = mgr
	if err := c.ConfigureRemote(opts.Wrapper); err != nil {
		_ = mgr.Close()
		return nil, err
	}
	return c, nil
}

// NewFromManager wraps an existing *amcore.Manager.
func NewFromManager(mgr *amcore.Manager) *Client {
	return &Client{mgr: mgr}
}

// ConfigureRemote applies cfg at runtime without restarting the backend.
// Changing only MaxRequestsPerSecond updates the active remote client's rate
// limiter in place without discarding caches or interrupting playback.
// Previously active remote clients are retired cleanly on Close so in-flight
// track requests are never aborted mid-flight.
func (c *Client) ConfigureRemote(cfg config.WrapperConfig) error {
	if c == nil {
		return nil
	}
	norm := config.NormalizeWrapperConfig(cfg)
	c.remoteMu.Lock()
	if c.remote != nil && norm.Address != "" && norm.Enabled &&
		c.remoteCfg.Enabled == norm.Enabled &&
		c.remoteCfg.Address == norm.Address &&
		c.remoteCfg.Token == norm.Token &&
		c.remoteCfg.TimeoutSeconds == norm.TimeoutSeconds &&
		c.remoteCfg.MaxRequestsPerSecond != norm.MaxRequestsPerSecond {
		c.remoteCfg = norm
		rc := c.remote
		serverManagedRPS := c.remoteHasStatus && c.remoteLastStatus.Limits != nil && c.remoteLastStatus.Limits.MaxRequestsPerSecond > 0
		c.remoteMu.Unlock()
		if serverManagedRPS {
			rc.SetRateLimit(0)
		} else {
			rc.SetRateLimit(float64(norm.MaxRequestsPerSecond))
		}
		return nil
	}
	c.remoteMu.Unlock()

	var nextRemote *amwrapper.Client
	if norm.Address != "" && norm.Enabled {
		var ks amwrapper.KeyStore
		if c.mgr != nil {
			ks = c.mgr.KeyStore()
		}
		rc, err := amwrapper.NewClient(amwrapper.Config{
			Address:   norm.Address,
			Token:     norm.Token,
			Timeout:   norm.Timeout(),
			DataLimit: config.MaxParallelWrapperRequests,
			RateLimit: float64(norm.MaxRequestsPerSecond),
			KeyStore:  ks,
			UserAgent: c.effectiveUserAgent(),
		})
		if err != nil {
			return err
		}
		nextRemote = rc
	}
	c.remoteMu.Lock()
	oldCancel := c.remoteCancel
	if c.remote != nil {
		c.oldRemotes = append(c.oldRemotes, c.remote)
	}
	c.remoteCfg = norm
	c.remote = nextRemote
	if nextRemote != nil {
		c.remoteCtx, c.remoteCancel = context.WithCancel(context.Background())
	} else {
		c.remoteCtx, c.remoteCancel = nil, nil
	}
	c.remoteRegions = nil
	c.remoteRegionsKnown = false
	c.remoteReady = false
	c.remoteCaps = amwrapper.Capabilities{}
	c.remoteCapsKnown = false
	c.remoteLastSeq = 0
	c.remoteLastStatus = amwrapper.Status{}
	c.remoteHasStatus = false
	c.remoteLastErr = nil
	c.remoteProbeAt = time.Time{}
	c.remoteMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	c.playbackChanged()
	return nil
}

func (c *Client) effectiveUserAgent() string {
	if c != nil && c.userAgent != "" {
		return c.userAgent
	}
	return buildinfo.WrapperUserAgent()
}

// ProbeRemote connects to cfg.Address with a temporary client and queries
// GET /status so settings and setup screens can verify reachability, auth, and
// regions before saving.
func ProbeRemote(ctx context.Context, cfg config.WrapperConfig) (RemoteStatus, error) {
	norm := config.NormalizeWrapperConfig(cfg)
	if norm.Address == "" {
		return RemoteStatus{}, errors.New("wrapper address is required")
	}
	rc, err := amwrapper.NewClient(amwrapper.Config{
		Address:   norm.Address,
		Token:     norm.Token,
		Timeout:   norm.Timeout(),
		RateLimit: float64(norm.MaxRequestsPerSecond),
		UserAgent: buildinfo.WrapperUserAgent(),
	})
	if err != nil {
		return RemoteStatus{}, err
	}
	defer rc.Close()

	st, err := rc.Status(ctx)
	if err != nil {
		mapped := mapError(err)
		return RemoteStatus{
			Configured: true,
			Active:     true,
			Address:    rc.Address(),
			Ready:      false,
			Regions:    []string{},
			Error:      mapped.Error(),
		}, mapped
	}
	if st.Limits != nil && st.Limits.MaxRequestsPerSecond > 0 {
		rc.SetRateLimit(0)
	}
	return RemoteStatus{
		Configured:   true,
		Active:       true,
		Address:      rc.Address(),
		Ready:        st.Ready,
		Regions:      append([]string{}, st.Regions...),
		ClientCount:  st.ClientCount,
		Degraded:     st.Degraded,
		CompactKey:   rc.SupportsCompactKey(),
		Capabilities: toRemoteCapabilities(st.Capabilities),
		Limits:       toRemoteLimits(st.Limits, rc.RateLimit()),
	}, nil
}

func toRemoteLimits(lim *amwrapper.Limits, effectiveRPS float64) *RemoteLimits {
	if lim == nil {
		return nil
	}
	return &RemoteLimits{
		MaxConcurrency:        lim.MaxConcurrency,
		MaxRequestsPerSecond:  lim.MaxRequestsPerSecond,
		MaxRequestsPerMinute:  lim.MaxRequestsPerMinute,
		EdgeRequestsPerSecond: lim.EdgeRequestsPerSecond,
		Tier:                  lim.Tier,
		EffectiveRPS:          effectiveRPS,
	}
}

func toRemoteCapabilities(caps *amwrapper.Capabilities) *RemoteCapabilities {
	if caps == nil {
		return nil
	}
	return &RemoteCapabilities{
		Key:             caps.Key,
		KeyFormats:      slices.Clone(caps.KeyFormats),
		WebPlayback:     caps.WebPlayback,
		License:         caps.License,
		LicenseDRMTypes: slices.Clone(caps.LicenseDRMTypes),
		MVFairPlayKey:   caps.MVFairPlayKey,
		Classic:         caps.Classic,
	}
}

func capabilitiesEqual(a, b amwrapper.Capabilities) bool {
	return a.Key == b.Key &&
		a.DecryptSample == b.DecryptSample &&
		a.WebPlayback == b.WebPlayback &&
		a.License == b.License &&
		a.MVFairPlayKey == b.MVFairPlayKey &&
		a.Classic == b.Classic &&
		slices.Equal(a.KeyFormats, b.KeyFormats) &&
		slices.Equal(a.LicenseDRMTypes, b.LicenseDRMTypes)
}

func (c *Client) effectiveRemoteCapsLocked() amwrapper.Capabilities {
	if !c.remoteReady {
		return amwrapper.Capabilities{}
	}
	return c.remoteCaps.Clone()
}

func (c *Client) remoteCapabilitiesFor(rc *amwrapper.Client) (amwrapper.Capabilities, bool) {
	if c == nil || rc == nil {
		return amwrapper.Capabilities{}, false
	}
	c.remoteMu.RLock()
	defer c.remoteMu.RUnlock()
	if c.remote != rc || !c.remoteReady {
		return amwrapper.Capabilities{}, false
	}
	return c.remoteCaps.Clone(), true
}

func (c *Client) activeRemoteCaps() (*amwrapper.Client, amwrapper.Capabilities, []string, bool) {
	if c == nil {
		return nil, amwrapper.Capabilities{}, nil, false
	}
	c.remoteMu.RLock()
	defer c.remoteMu.RUnlock()
	if c.remote == nil || !c.remoteReady {
		return nil, amwrapper.Capabilities{}, nil, false
	}
	return c.remote, c.remoteCaps.Clone(), append([]string(nil), c.remoteRegions...), true
}

// syncRemoteCapsFromClient mirrors any runtime lazy demotion recorded inside
// amwrapper.Client (e.g. a deprecated relay answering 404/405 on an inferred
// baseline /webplayback or /license route) into AMDL's cached capability
// snapshot and notifies playback listeners when capabilities narrow.
func (c *Client) syncRemoteCapsFromClient(rc *amwrapper.Client) {
	if c == nil || rc == nil {
		return
	}
	liveCaps := rc.Capabilities()
	c.remoteMu.Lock()
	if c.remote != rc || !c.remoteReady {
		c.remoteMu.Unlock()
		return
	}
	if capabilitiesEqual(c.remoteCaps, liveCaps) {
		c.remoteMu.Unlock()
		return
	}
	c.remoteCaps = liveCaps.Clone()
	if c.remoteHasStatus {
		if liveCaps.Key || liveCaps.WebPlayback || liveCaps.License || liveCaps.MVFairPlayKey || liveCaps.Classic || len(liveCaps.KeyFormats) > 0 {
			cp := liveCaps.Clone()
			c.remoteLastStatus.Capabilities = &cp
		} else {
			c.remoteLastStatus.Capabilities = nil
		}
	}
	c.remoteMu.Unlock()
	c.playbackChanged()
}

func classicReplyToDispatch(reply *amwrapper.ClassicReply, accountID string) *amcore.ClassicDispatch {
	if reply == nil {
		return nil
	}
	return amcore.NewClassicDispatch(amcore.ClassicDispatchConfig{
		Title:      reply.Title,
		AccountID:  accountID,
		CDNHeaders: reply.CDNHeaders,
		Assets:     reply.Assets,
	})
}

// TokenSet reports whether a remote wrapper Bearer token is configured.
func (c *Client) TokenSet() bool {
	if c == nil {
		return false
	}
	c.remoteMu.RLock()
	defer c.remoteMu.RUnlock()
	return strings.TrimSpace(c.remoteCfg.Token) != ""
}

func (c *Client) remoteSnapshot() (cfg config.WrapperConfig, rc *amwrapper.Client) {
	if c == nil {
		return config.WrapperConfig{}, nil
	}
	c.remoteMu.RLock()
	cfg = c.remoteCfg
	rc = c.remote
	c.remoteMu.RUnlock()
	return cfg, rc
}

func (c *Client) localAccounts() []amcore.AccountInfo {
	if c == nil {
		return nil
	}
	if c.localAccountsFn != nil {
		return c.localAccountsFn()
	}
	if c.mgr == nil {
		return nil
	}
	return c.mgr.Accounts()
}

// HasReadyLocalAccount reports whether the in-process Hiro engine has a ready,
// non-expired, non-device-limited account matching selector (or any healthy
// account when selector is empty).
func (c *Client) HasReadyLocalAccount(selector string) bool {
	if c == nil {
		return false
	}
	sel := strings.TrimSpace(selector)
	now := c.now()
	for _, a := range c.localAccounts() {
		if !a.Ready || c.isSchedulingExcluded(a.ID) || c.health.State(a.ID).Degraded(now) {
			continue
		}
		if sel == "" || strings.EqualFold(a.Region, sel) {
			return true
		}
	}
	return false
}

// LockedAccountIDs returns the IDs of local accounts whose encrypted on-disk
// credentials could not be unlocked at startup (in-memory read, zero network I/O).
func (c *Client) LockedAccountIDs() []string {
	if c == nil {
		return nil
	}
	var ids []string
	for _, a := range c.localAccounts() {
		if a.Locked && a.ID != "" {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

// SetPlaybackChangeHandler notifies the embedded player after a scheduling
// change. The handler may consult the pool again, outside the state lock.
func (c *Client) SetPlaybackChangeHandler(f func()) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.onPlaybackChange = f
	c.stateMu.Unlock()
}

// AddPlaybackChangeHandler registers an additional listener notified after a
// scheduling change and returns a function that unregisters it.
func (c *Client) AddPlaybackChangeHandler(f func()) func() {
	if c == nil || f == nil {
		return func() {}
	}
	c.stateMu.Lock()
	if c.playbackSubscribers == nil {
		c.playbackSubscribers = map[int]func(){}
	}
	c.nextPlaybackSubID++
	id := c.nextPlaybackSubID
	c.playbackSubscribers[id] = f
	c.stateMu.Unlock()
	return func() {
		c.stateMu.Lock()
		delete(c.playbackSubscribers, id)
		c.stateMu.Unlock()
	}
}

func (c *Client) playbackChanged() {
	c.stateMu.RLock()
	f := c.onPlaybackChange
	var subs []func()
	if len(c.playbackSubscribers) > 0 {
		subs = make([]func(), 0, len(c.playbackSubscribers))
		for _, sub := range c.playbackSubscribers {
			subs = append(subs, sub)
		}
	}
	c.stateMu.RUnlock()
	if f != nil {
		f()
	}
	for _, sub := range subs {
		sub()
	}
}

// LocalPlaybackAccount selects the first eligible native login and returns
// the earliest time a higher-priority account can become eligible again.
func (c *Client) LocalPlaybackAccount() (string, time.Time) {
	return c.LocalPlaybackAccountFor("", "")
}

// LocalPlaybackAccountFor selects the best eligible native login for an
// optional preferred account ID and/or storefront, falling back to the
// highest-priority eligible login when no matching account is available.
// It also returns the earliest time a higher-priority preferred account can
// recover from a temporary device-limit cooldown.
func (c *Client) LocalPlaybackAccountFor(account, storefront string) (string, time.Time) {
	exactID, _, anyID, _, retry := c.selectLocalPlayback(account, storefront)
	if exactID != "" {
		return exactID, retry
	}
	if anyID != "" {
		return anyID, retry
	}
	return "", time.Time{}
}

// selectLocalPlayback evaluates eligible local Hiro logins in priority order
// and separates an exact account/storefront match from a generic local fallback
// so SelectPlayback can apply the same storefront precedence as routeRemote.
func (c *Client) selectLocalPlayback(account, storefront string) (exactID, exactSF, anyID, anySF string, retry time.Time) {
	if c == nil {
		return "", "", "", "", time.Time{}
	}
	ordered := c.orderedLocalAccounts()
	if len(ordered) == 0 {
		return "", "", "", "", time.Time{}
	}
	now := c.now()
	acct := strings.TrimSpace(account)
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if sf == "" && acct != "" {
		for _, a := range ordered {
			if strings.EqualFold(a.ID, acct) {
				sf = strings.ToLower(strings.TrimSpace(a.Region))
				break
			}
		}
	}

	noteRetry := func(until time.Time) {
		if !until.IsZero() && (retry.IsZero() || until.Before(retry)) {
			retry = until
		}
	}
	pick := func(match func(amcore.AccountInfo) bool) (string, string, bool) {
		for _, a := range ordered {
			if !a.Ready || c.isSchedulingExcluded(a.ID) || !match(a) {
				continue
			}
			state := c.health.State(a.ID)
			if !state.Degraded(now) {
				return a.ID, strings.ToLower(strings.TrimSpace(a.Region)), true
			}
			if !state.SessionExpired {
				noteRetry(state.DeviceLimitUntil)
			}
		}
		return "", "", false
	}

	if acct != "" {
		if id, reg, ok := pick(func(a amcore.AccountInfo) bool { return strings.EqualFold(a.ID, acct) }); ok {
			return id, reg, id, reg, retry
		}
	}
	if sf != "" {
		if id, reg, ok := pick(func(a amcore.AccountInfo) bool { return strings.EqualFold(a.Region, sf) }); ok {
			return id, reg, id, reg, retry
		}
	}
	if id, reg, ok := pick(func(amcore.AccountInfo) bool { return true }); ok {
		return "", "", id, reg, retry
	}
	return "", "", "", "", retry
}

func selectorFromContext(ctx context.Context) (sel string, regionOnly bool) {
	if ctx == nil {
		return "", false
	}
	if reg := strings.TrimSpace(amcore.RegionFromContext(ctx)); reg != "" {
		return reg, true
	}
	return strings.TrimSpace(amcore.AccountFromContext(ctx)), false
}

func (c *Client) localRegionCandidates(region string) []string {
	ordered := c.orderedLocalAccounts()
	if len(ordered) == 0 {
		return nil
	}
	enabled := make([]amcore.AccountInfo, 0, len(ordered))
	for _, a := range ordered {
		if !c.isSchedulingExcluded(a.ID) {
			enabled = append(enabled, a)
		}
	}
	if len(enabled) == 0 {
		return nil
	}
	return c.health.RegionCandidates(enabled, region, c.now())
}

// localCandidates resolves the ordered local account IDs to try for selector.
// An explicit account ID/name/DSID returns only that single account with
// explicit=true (never failing over to a sibling). A region or empty selector
// returns enabled same-region accounts in priority order, preferring healthy
// accounts and strictly omitting disabled accounts.
func (c *Client) localCandidates(selector string) (ids []string, explicit bool) {
	if strings.TrimSpace(selector) == "" {
		return c.localRegionCandidates(""), false
	}
	ids, explicit = c.health.Candidates(c.orderedLocalAccounts(), selector, c.now())
	if explicit || len(ids) == 0 {
		return ids, explicit
	}
	enabled := make([]string, 0, len(ids))
	for _, id := range ids {
		if !c.isSchedulingExcluded(id) {
			enabled = append(enabled, id)
		}
	}
	return enabled, false
}

func (c *Client) localCandidatesForContext(ctx context.Context) (sel string, regionOnly bool, ids []string, explicit bool) {
	sel, regionOnly = selectorFromContext(ctx)
	if regionOnly || sel == "" {
		return sel, regionOnly, c.localRegionCandidates(sel), false
	}
	ids, explicit = c.localCandidates(sel)
	return sel, false, ids, explicit
}

func (c *Client) remoteFallbackFor(ctx context.Context, selector string) (*amwrapper.Client, bool) {
	_, rc := c.remoteSnapshot()
	if rc == nil {
		return nil, false
	}
	sel := strings.TrimSpace(selector)
	c.ensureRemoteRegions(ctx)
	if c.remoteCovers(sel) {
		return rc, true
	}
	return nil, false
}

func runLocalWithFailover[T any](
	c *Client,
	ctx context.Context,
	localOp func(ctx context.Context) (T, error),
	remoteOp func(ctx context.Context, rc *amwrapper.Client) (T, error),
) (T, error) {
	var zero T
	if rc, ok := c.routeRemote(ctx); ok {
		return remoteOp(ctx, rc)
	}
	sel, regionOnly, candidates, explicit := c.localCandidatesForContext(ctx)
	if len(candidates) == 0 {
		v, err := localOp(ctx)
		if !regionOnly && sel != "" {
			c.observeError(ctx, sel, err)
		}
		return v, err
	}
	var (
		lastErr        error
		failedAccounts []string
		triedAny       bool
	)
	for _, id := range candidates {
		if !explicit && c.isSchedulingExcluded(id) {
			continue
		}
		triedAny = true
		acctCtx := amcore.WithAccount(ctx, id)
		v, err := localOp(acctCtx)
		c.observeError(acctCtx, id, err)
		if err == nil {
			return v, nil
		}
		lastErr = err
		if ctx != nil && ctx.Err() != nil {
			return zero, err
		}
		if isAccountFailoverError(err) {
			if lbl := strings.TrimSpace(c.accountLabelByID(id)); lbl != "" {
				failedAccounts = append(failedAccounts, lbl)
			}
		}
		if explicit || !isAccountFailoverError(err) {
			if len(failedAccounts) > 0 && isAccountFailoverError(err) {
				return zero, fmt.Errorf("account %s: %w", strings.Join(failedAccounts, ", "), err)
			}
			return zero, err
		}
	}
	if !triedAny {
		v, err := localOp(ctx)
		if !regionOnly && sel != "" {
			c.observeError(ctx, sel, err)
		}
		return v, err
	}
	if !explicit && isAccountFailoverError(lastErr) {
		if rc, ok := c.remoteFallbackFor(ctx, sel); ok {
			return remoteOp(ctx, rc)
		}
	}
	if len(failedAccounts) > 0 && isAccountFailoverError(lastErr) {
		return zero, fmt.Errorf("account %s: %w", strings.Join(failedAccounts, ", "), lastErr)
	}
	return zero, lastErr
}

// runPooledLocal delegates stateless playback calls (M3U8, Key) with region or
// default selectors directly to *amcore.Manager so its built-in same-region
// and EAFP cross-region load-balancing pools remain active. Explicit
// single-account selectors and unit-test mock seams continue through
// runLocalWithFailover.
func runPooledLocal[T any](
	c *Client,
	ctx context.Context,
	useNativePool bool,
	localOp func(ctx context.Context) (T, error),
	remoteOp func(ctx context.Context, rc *amwrapper.Client) (T, error),
) (T, error) {
	if !useNativePool || c.mgr == nil {
		return runLocalWithFailover(c, ctx, localOp, remoteOp)
	}
	if rc, ok := c.routeRemote(ctx); ok {
		return remoteOp(ctx, rc)
	}
	sel, _, _, explicit := c.localCandidatesForContext(ctx)
	if explicit {
		return runLocalWithFailover(c, ctx, localOp, remoteOp)
	}
	v, err := localOp(ctx)
	if err == nil {
		return v, nil
	}
	if ctx != nil && ctx.Err() != nil {
		var zero T
		return zero, err
	}
	if isAccountFailoverError(err) {
		if rc, ok := c.remoteFallbackFor(ctx, sel); ok {
			return remoteOp(ctx, rc)
		}
	}
	var zero T
	return zero, err
}

const remoteRegionRetryCooldown = 15 * time.Second

// ensureRemoteRegions lazily probes GET /status once if no Status call has
// populated the remote storefront list and capability snapshot yet.
func (c *Client) ensureRemoteRegions(ctx context.Context) {
	if c == nil {
		return
	}
	c.remoteMu.RLock()
	known := c.remoteRegionsKnown && c.remoteCapsKnown
	rc := c.remote
	lastProbe := c.remoteProbeAt
	c.remoteMu.RUnlock()
	if rc == nil || known {
		return
	}
	if !lastProbe.IsZero() && time.Since(lastProbe) < remoteRegionRetryCooldown {
		return
	}

	c.remoteProbeMu.Lock()
	defer c.remoteProbeMu.Unlock()

	c.remoteMu.RLock()
	known = c.remoteRegionsKnown && c.remoteCapsKnown
	rc = c.remote
	cfg := c.remoteCfg
	lastProbe = c.remoteProbeAt
	c.remoteMu.RUnlock()
	if rc == nil || known || (!lastProbe.IsZero() && time.Since(lastProbe) < remoteRegionRetryCooldown) {
		return
	}

	probeCtx := ctx
	if probeCtx == nil {
		probeCtx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(probeCtx, min(cfg.Timeout(), hybridRemoteStatusTimeout))
	defer cancel()
	seq := c.remoteStatusSeq.Add(1)
	st, err := rc.Status(probeCtx)
	_, _, _ = c.recordRemoteStatus(seq, rc, st, err)
}

func (c *Client) ensureRemoteStatus(ctx context.Context) {
	c.ensureRemoteRegions(ctx)
}

// PrepareRemoteStatus lazily warms remote decryption backend status once when
// no local ready account exists and remote capabilities have not been probed.
func (c *Client) PrepareRemoteStatus(ctx context.Context) {
	if c == nil || c.HasReadyLocalAccount("") {
		return
	}
	c.ensureRemoteStatus(ctx)
}

func (c *Client) remoteCovers(selector string) bool {
	if c == nil {
		return false
	}
	sel := strings.ToLower(strings.TrimSpace(selector))
	if sel != "" && !ampapi.ValidStorefront(sel) {
		return false
	}
	c.remoteMu.RLock()
	defer c.remoteMu.RUnlock()
	if len(c.remoteRegions) == 0 {
		return false
	}
	if sel == "" {
		return true
	}
	for _, r := range c.remoteRegions {
		if strings.EqualFold(strings.TrimSpace(r), sel) {
			return true
		}
	}
	return false
}

// UsesRemoteFor reports whether playback, key, and lyrics calls for ctx's
// storefront route to the remote wrapper rather than the local Hiro engine.
func (c *Client) UsesRemoteFor(ctx context.Context) bool {
	_, ok := c.routeRemote(ctx)
	return ok
}

// routeStorefrontRemote applies the single local-vs-remote storefront routing
// policy shared by download decryption (routeRemote) and online playback
// (SelectPlayback / PreparePlayback) using cached remote regions:
//  1. If a ready local Hiro account covers storefront, stay local.
//  2. Otherwise, if storefront is valid and the remote wrapper covers it,
//     route directly to the remote wrapper (bypassing unrelated local accounts).
//  3. With no exact storefront match, prefer any ready local account if
//     present, else route to the remote wrapper.
func (c *Client) routeStorefrontRemote(storefront string) (*amwrapper.Client, bool) {
	_, rc := c.remoteSnapshot()
	if rc == nil {
		return nil, false
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if sf != "" && ampapi.ValidStorefront(sf) {
		if c.HasReadyLocalAccount(sf) {
			return nil, false
		}
		if c.remoteCovers(sf) {
			return rc, true
		}
	}
	if c.HasReadyLocalAccount("") {
		return nil, false
	}
	return rc, true
}

func (c *Client) routeStorefrontRemoteWithProbe(ctx context.Context, storefront string) (*amwrapper.Client, bool) {
	_, rc := c.remoteSnapshot()
	if rc == nil {
		return nil, false
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if sf != "" && ampapi.ValidStorefront(sf) && !c.HasReadyLocalAccount(sf) {
		c.ensureRemoteRegions(ctx)
	}
	return c.routeStorefrontRemote(sf)
}

// routeRemote picks the remote *amwrapper.Client when ctx should be served by
// the remote wrapper instead of the local Hiro engine. Explicit local logins
// never change identity; storefront selectors follow routeStorefrontRemote.
func (c *Client) routeRemote(ctx context.Context) (*amwrapper.Client, bool) {
	_, rc := c.remoteSnapshot()
	if rc == nil {
		return nil, false
	}
	sel, regionOnly := selectorFromContext(ctx)
	if sel != "" {
		// A removed login or a legacy alias is not a remote storefront, even
		// if no ready local account remains to match it.
		if !ampapi.ValidStorefront(strings.ToLower(sel)) {
			return nil, false
		}
		if !regionOnly {
			if _, explicit := c.localCandidates(sel); explicit {
				return nil, false
			}
		}
		return c.routeStorefrontRemoteWithProbe(ctx, sel)
	}
	if !c.HasReadyLocalAccount("") {
		c.ensureRemoteStatus(ctx)
	}
	return c.routeStorefrontRemote("")
}

// Manager returns the underlying *amcore.Manager.
func (c *Client) Manager() *amcore.Manager {
	if c == nil {
		return nil
	}
	return c.mgr
}

// RadioEngine returns the underlying live-radio engine (*amcore.Manager).
func (c *Client) RadioEngine() amhelper.RadioEngine {
	if c == nil || c.mgr == nil {
		return nil
	}
	return c.mgr
}

// Close releases resources held by the underlying native and remote engines.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.remoteMu.Lock()
	rc := c.remote
	oldCancel := c.remoteCancel
	old := c.oldRemotes
	c.remote = nil
	c.remoteCtx = nil
	c.remoteCancel = nil
	c.oldRemotes = nil
	c.remoteMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	if rc != nil {
		_ = rc.Close()
	}
	for _, prev := range old {
		if prev != nil {
			_ = prev.Close()
		}
	}
	if c.mgr == nil {
		return nil
	}
	return c.mgr.Close()
}

type statusBatchKey struct{}
type statusBatch struct {
	mu     sync.Mutex
	remote *amwrapper.Client
	status amwrapper.Status
}

// WithStatusBatch shares a successful remote probe only for the validation
// phase of one submission. Each Status still samples the local accounts.
func WithStatusBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, statusBatchKey{}, new(statusBatch))
}

func (c *Client) remoteStatus(ctx context.Context, rc *amwrapper.Client, timeout time.Duration) (amwrapper.Status, error) {
	b, _ := ctx.Value(statusBatchKey{}).(*statusBatch)
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return amwrapper.Status{}, err
		}
		if b.remote == rc {
			if _, current := c.remoteSnapshot(); current != rc {
				return amwrapper.Status{}, ErrUnavailable
			}
			return b.status, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, min(timeout, hybridRemoteStatusTimeout))
	defer cancel()
	seq := c.remoteStatusSeq.Add(1)
	st, err := rc.Status(ctx)
	effSt, effErr, ok := c.recordRemoteStatus(seq, rc, st, err)
	if !ok {
		return amwrapper.Status{}, ErrUnavailable
	}
	if b != nil && effErr == nil && effSt.Ready && len(effSt.Regions) > 0 {
		b.remote, b.status = rc, effSt
	}
	return effSt, effErr
}

// Status reports authenticated accounts and covered storefronts across the
// in-process Hiro engine and any configured remote wrapper.
func (c *Client) Status(ctx context.Context) (Status, error) {
	if c == nil || c.mgr == nil {
		return Status{}, ErrUnavailable
	}
	cfg, rc := c.remoteSnapshot()
	accts := c.orderedLocalAccounts()
	localRegions := make([]string, 0, len(accts))
	seenRegions := make(map[string]struct{}, len(accts))
	for _, a := range accts {
		if a.Locked || c.isSchedulingExcluded(a.ID) {
			continue
		}
		reg := strings.ToLower(strings.TrimSpace(a.Region))
		if reg == "" {
			continue
		}
		if _, dup := seenRegions[reg]; !dup {
			seenRegions[reg] = struct{}{}
			localRegions = append(localRegions, reg)
		}
	}
	instances := make([]Instance, 0, len(accts))
	now := c.now()
	hasReadyLocal := false
	for _, a := range accts {
		if a.Locked {
			instances = append(instances, Instance{
				ID:         a.ID,
				Name:       a.Name,
				Region:     a.Region,
				Ready:      false,
				Locked:     true,
				NeedsLogin: false,
			})
			continue
		}
		state := c.health.State(a.ID)
		expired := state.SessionExpired
		deviceLimited := now.Before(state.DeviceLimitUntil)
		ready := a.Ready && !expired && !deviceLimited
		if ready {
			hasReadyLocal = true
		}
		instances = append(instances, Instance{
			ID:                 a.ID,
			Name:               a.Name,
			Region:             a.Region,
			Ready:              ready,
			NeedsLogin:         expired || !a.Ready,
			DeviceLimitReached: deviceLimited,
		})
	}

	var credProt *credstore.Status
	if c.credProtection != nil {
		cp := *c.credProtection
		credProt = &cp
	}

	out := Status{
		Ready:                true,
		LoggedIn:             hasReadyLocal,
		Regions:              append([]string{}, localRegions...),
		LoginSupported:       true,
		CredentialProtection: credProt,
		Instances:            instances,
		Listed:               true,
	}

	if rc != nil {
		rst, err := c.remoteStatus(ctx, rc, cfg.Timeout())
		if ctx.Err() != nil {
			return Status{}, ctx.Err()
		}
		if errors.Is(err, ErrUnavailable) {
			return Status{}, err
		}
		if err != nil {
			out.Remote = &RemoteStatus{
				Configured: true,
				Active:     true,
				Address:    rc.Address(),
				Ready:      false,
				Regions:    []string{},
				Error:      mapError(err).Error(),
			}
		} else {
			out.Remote = &RemoteStatus{
				Configured:   true,
				Active:       true,
				Address:      rc.Address(),
				Ready:        rst.Ready,
				Regions:      append([]string{}, rst.Regions...),
				ClientCount:  rst.ClientCount,
				Degraded:     rst.Degraded,
				CompactKey:   rc.SupportsCompactKey(),
				Capabilities: toRemoteCapabilities(rst.Capabilities),
				Limits:       toRemoteLimits(rst.Limits, rc.RateLimit()),
			}
			if rst.Ready && len(rst.Regions) > 0 {
				out.Regions = mergeRegions(out.Regions, rst.Regions)
				out.LoggedIn = true
			}
		}
	} else if cfg.Address != "" {
		out.Remote = &RemoteStatus{
			Configured: true,
			Active:     false,
			Address:    config.RedactWrapperAddress(cfg.Address),
			Ready:      false,
			Regions:    []string{},
		}
	}
	return out, nil
}

func isRemoteStatusUnsupported(err error) bool {
	var replyErr *amwrapper.ReplyError
	if !errors.As(err, &replyErr) {
		return false
	}
	return replyErr.HTTPStatus == http.StatusNotFound ||
		replyErr.HTTPStatus == http.StatusMethodNotAllowed ||
		replyErr.HTTPStatus == http.StatusNotImplemented
}

func cloneWrapperStatus(st amwrapper.Status) amwrapper.Status {
	out := st
	if st.Regions != nil {
		out.Regions = append([]string(nil), st.Regions...)
	}
	if st.Capabilities != nil {
		c := st.Capabilities.Clone()
		out.Capabilities = &c
	}
	if st.Limits != nil {
		out.Limits = st.Limits.Clone()
	}
	if st.Instances != nil {
		out.Instances = append([]amwrapper.Instance(nil), st.Instances...)
	}
	return out
}

// A status request outlives its configuration when the user changes
// remotes. Neither its regions nor its error cooldown belong to the new one.
func (c *Client) recordRemoteStatus(seq uint64, rc *amwrapper.Client, st amwrapper.Status, err error) (amwrapper.Status, error, bool) {
	c.remoteMu.Lock()
	if c.remote != rc {
		c.remoteMu.Unlock()
		return amwrapper.Status{}, nil, false
	}
	if seq < c.remoteLastSeq {
		if c.remoteHasStatus {
			eff := cloneWrapperStatus(c.remoteLastStatus)
			c.remoteMu.Unlock()
			return eff, nil, true
		}
		if c.remoteLastErr != nil {
			effErr := c.remoteLastErr
			c.remoteMu.Unlock()
			return amwrapper.Status{}, effErr, true
		}
		c.remoteMu.Unlock()
		return cloneWrapperStatus(st), err, true
	}
	c.remoteProbeAt = time.Now()
	if err != nil && !isRemoteStatusUnsupported(err) {
		// Transient/canceled probe errors must neither wipe last confirmed
		// coverage/capabilities nor advance remoteLastSeq past an in-flight
		// definitive downgrade.
		c.remoteMu.Unlock()
		return amwrapper.Status{}, err, true
	}
	c.remoteLastSeq = seq
	prevReady := c.remoteReady
	prevRegions := append([]string(nil), c.remoteRegions...)
	prevCaps := c.effectiveRemoteCapsLocked()
	if err != nil {
		// Explicit 404/405/501 on /status signals a legacy backend without
		// status/extended protocol support: fail closed on extended capabilities.
		c.remoteReady = false
		c.remoteRegions = nil
		c.remoteRegionsKnown = false
		c.remoteCaps = amwrapper.Capabilities{}
		c.remoteCapsKnown = true
		c.remoteLastStatus = amwrapper.Status{}
		c.remoteHasStatus = false
		c.remoteLastErr = err
	} else if st.Ready {
		c.remoteReady = true
		c.remoteRegions = append([]string(nil), st.Regions...)
		c.remoteRegionsKnown = true
		if st.Capabilities != nil {
			c.remoteCaps = st.Capabilities.Clone()
		} else {
			c.remoteCaps = amwrapper.Capabilities{}
		}
		c.remoteCapsKnown = true
		c.remoteLastStatus = cloneWrapperStatus(st)
		c.remoteHasStatus = true
		c.remoteLastErr = nil
	} else {
		// An unready status clears both active coverage and capabilities
		// (fail-closed even if st.Capabilities is non-empty), while keeping
		// known flags false so lazy probes retry after remoteRegionRetryCooldown.
		c.remoteReady = false
		c.remoteRegions = nil
		c.remoteRegionsKnown = false
		c.remoteCaps = amwrapper.Capabilities{}
		c.remoteCapsKnown = false
		c.remoteLastStatus = cloneWrapperStatus(st)
		c.remoteHasStatus = true
		c.remoteLastErr = nil
	}
	nextCaps := c.effectiveRemoteCapsLocked()
	changed := prevReady != c.remoteReady || !slices.Equal(prevRegions, c.remoteRegions) || !capabilitiesEqual(prevCaps, nextCaps)
	localRPS := float64(c.remoteCfg.MaxRequestsPerSecond)
	serverManagedRPS := err == nil && st.Ready && st.Limits != nil && st.Limits.MaxRequestsPerSecond > 0
	c.remoteMu.Unlock()
	// When the remote wrapper explicitly advertises a rate limit, let it
	// govern the client limiter directly (matching the locked Settings input)
	// instead of silently throttling below it with AMDL's legacy default (5);
	// restore the local rate limit whenever the server omits maxRequestsPerSecond.
	if serverManagedRPS {
		rc.SetRateLimit(0)
	} else if err == nil || isRemoteStatusUnsupported(err) {
		rc.SetRateLimit(localRPS)
	}
	if changed {
		c.playbackChanged()
	}
	return cloneWrapperStatus(st), err, true
}

func mergeRegions(primary, secondary []string) []string {
	out := make([]string, 0, len(primary)+len(secondary))
	seen := make(map[string]struct{}, len(primary)+len(secondary))
	for _, r := range primary {
		k := strings.ToLower(strings.TrimSpace(r))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	for _, r := range secondary {
		k := strings.ToLower(strings.TrimSpace(r))
		if k == "" {
			continue
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

// StartLogin authenticates an Apple ID natively in-process.
func (c *Client) StartLogin(ctx context.Context, username, password string) (LoginResult, error) {
	started := time.Now()
	maskedAccount := logging.MaskAccount(username)
	if c == nil || c.mgr == nil {
		logging.FromContext(ctx, nil).Warn("native wrapper login unavailable",
			"account", maskedAccount,
			"error", ErrUnavailable.Error(),
		)
		return LoginResult{}, ErrUnavailable
	}
	res, err := c.mgr.StartLogin(ctx, username, password)
	if err != nil {
		mapped := mapError(err)
		cfg, _ := c.remoteSnapshot()
		attrs := []any{
			"account", maskedAccount,
			"local_accounts", len(c.localAccounts()),
			"remote_configured", cfg.Address != "",
			"duration_ms", time.Since(started).Milliseconds(),
			"error", logging.RedactString(mapped.Error()),
		}
		if trimmed := strings.TrimSpace(username); trimmed != "" {
			attrs = append(attrs, "account_id", amcore.AccountID(trimmed))
		}
		logging.FromContext(ctx, nil).Debug("native wrapper login failed", attrs...)
		return LoginResult{}, mapped
	}
	if res.Status == LoginStatusLoggedIn {
		c.clearAccountFailures(username)
		if res.Account != nil && res.Account.ID != "" {
			c.clearAccountFailures(res.Account.ID)
		}
	}
	return LoginResult{
		Status:  res.Status,
		LoginID: res.LoginID,
	}, nil
}

// SubmitTwoStepCode completes a pending two-factor authentication flow.
func (c *Client) SubmitTwoStepCode(ctx context.Context, loginID, code string) (LoginResult, error) {
	started := time.Now()
	safeLoginID := logging.RedactString(strings.TrimSpace(loginID))
	if c == nil || c.mgr == nil {
		logging.FromContext(ctx, nil).Warn("native wrapper 2fa unavailable",
			"login_id", safeLoginID,
			"error", ErrUnavailable.Error(),
		)
		return LoginResult{}, ErrUnavailable
	}
	res, err := c.mgr.SubmitTwoFactor(ctx, loginID, code)
	if err != nil {
		mapped := mapError(err)
		logging.FromContext(ctx, nil).Debug("native wrapper 2fa failed",
			"login_id", safeLoginID,
			"duration_ms", time.Since(started).Milliseconds(),
			"error", logging.RedactString(mapped.Error()),
		)
		return LoginResult{}, mapped
	}
	if res.Status == LoginStatusLoggedIn {
		c.clearAccountFailures(loginID)
		if res.Account != nil && res.Account.ID != "" {
			c.clearAccountFailures(res.Account.ID)
		}
	}
	return LoginResult{
		Status:  res.Status,
		LoginID: res.LoginID,
	}, nil
}

// Logout removes the local Hiro account matching username.
func (c *Client) Logout(_ context.Context, username string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	c.clearAccountFailures(username)
	return mapError(c.mgr.RemoveAccount(username))
}

// LogoutAccount removes the local Hiro account matching id.
func (c *Client) LogoutAccount(_ context.Context, id string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	c.clearAccountFailures(id)
	return mapError(c.mgr.RemoveAccount(id))
}

// ExportAccountFiles returns validated plaintext account files for in-process
// desktop export. Never exposed over unauthenticated HTTP.
func (c *Client) ExportAccountFiles(selector string) (amcore.AccountFiles, error) {
	if c == nil || c.mgr == nil {
		return amcore.AccountFiles{}, ErrUnavailable
	}
	files, err := c.mgr.ExportAccountFiles(selector)
	if err != nil {
		return amcore.AccountFiles{}, mapError(err)
	}
	return files, nil
}

// ImportAccountFiles imports validated plaintext account files in-process.
func (c *Client) ImportAccountFiles(ctx context.Context, files amcore.AccountFiles, overwrite bool) (amcore.AccountInfo, error) {
	if c == nil || c.mgr == nil {
		return amcore.AccountInfo{}, ErrUnavailable
	}
	info, err := c.mgr.ImportAccountFiles(ctx, files, overwrite)
	if err != nil {
		return amcore.AccountInfo{}, mapError(err)
	}
	if info.ID != "" {
		c.clearAccountFailures(info.ID)
	}
	if info.Name != "" {
		c.clearAccountFailures(info.Name)
	}
	c.playbackChanged()
	return info, nil
}

// ResolveWrapperDir resolves a user-chosen Wrapper or Native Lite folder to
// the directory containing ANDROID_ID (supporting direct session/data folders
// as well as parent wrapper roots containing data/ or rootfs/data/).
func ResolveWrapperDir(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	if info, err := os.Stat(filepath.Join(trimmed, "ANDROID_ID")); err == nil && info.Mode().IsRegular() {
		return trimmed
	}
	for _, sub := range []string{"data", filepath.Join("rootfs", "data")} {
		cand := filepath.Join(trimmed, sub)
		if info, err := os.Stat(filepath.Join(cand, "ANDROID_ID")); err == nil && info.Mode().IsRegular() {
			return cand
		}
	}
	return trimmed
}

// ImportWrapperDir reads and imports a legacy Wrapper or Native Lite data
// directory in-process via amcore.Manager.ImportWrapperDir.
func (c *Client) ImportWrapperDir(ctx context.Context, srcDir string, overwrite bool) (amcore.WrapperImportResult, error) {
	if c == nil || c.mgr == nil {
		return amcore.WrapperImportResult{}, ErrUnavailable
	}
	res, err := c.mgr.ImportWrapperDir(ctx, ResolveWrapperDir(srcDir), overwrite)
	if err != nil {
		return amcore.WrapperImportResult{}, mapError(err)
	}
	if res.Account.ID != "" {
		c.clearAccountFailures(res.Account.ID)
	}
	if res.Account.Name != "" {
		c.clearAccountFailures(res.Account.Name)
	}
	c.playbackChanged()
	return res, nil
}

// ResetLockedAccount explicitly removes confirmed credential files of a locked
// account so the user can sign in again.
func (c *Client) ResetLockedAccount(selector string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	if err := c.mgr.ResetLockedAccount(selector); err != nil {
		return mapError(err)
	}
	c.clearAccountFailures(selector)
	c.playbackChanged()
	return nil
}

// MusicToken mints or returns a cached media-user-token for instance (empty
// selects the default account).
func (c *Client) MusicToken(ctx context.Context, instance string) (TokenReply, error) {
	return c.MusicTokenWithRefresh(ctx, instance, false)
}

func (c *Client) resolveCallSelector(ctx context.Context, selector string) (string, error) {
	if strings.TrimSpace(selector) != "" {
		return selector, nil
	}
	if reg := strings.TrimSpace(amcore.RegionFromContext(ctx)); reg != "" {
		_, info, err := c.mgr.AccountForRegion(reg)
		if err != nil {
			return "", err
		}
		return info.ID, nil
	}
	return "", nil
}

// MusicTokenWithRefresh reads or force-refreshes a media-user-token directly
// from the in-process native Apple Music engine.
func (c *Client) MusicTokenWithRefresh(ctx context.Context, instance string, forceRefresh bool) (TokenReply, error) {
	if c == nil || c.mgr == nil {
		return TokenReply{}, ErrUnavailable
	}
	resolved, err := c.resolveCallSelector(ctx, instance)
	if err != nil {
		if errors.Is(err, amcore.ErrNoAccount) || errors.Is(err, amcore.ErrAccountNotFound) {
			return TokenReply{}, ErrNoToken
		}
		return TokenReply{}, mapError(err)
	}
	tok, err := c.mgr.MediaUserToken(ctx, resolved, forceRefresh)
	observed := resolved
	if err == nil && tok.AccountID != "" {
		observed = tok.AccountID
	}
	c.observeError(ctx, observed, err)
	if err != nil {
		if errors.Is(err, amcore.ErrNoAccount) || errors.Is(err, amcore.ErrAccountNotFound) {
			return TokenReply{}, ErrNoToken
		}
		return TokenReply{}, mapError(err)
	}
	return TokenReply{
		MusicToken:    tok.MusicToken,
		Region:        tok.Region,
		RefreshedAt:   tok.RefreshedAt.Unix(),
		NextRefreshAt: tok.NextRefreshAt.Unix(),
	}, nil
}

func (c *Client) nativeM3U8(ctx context.Context, adamID string) (string, error) {
	if c.nativeM3U8Fn != nil {
		return c.nativeM3U8Fn(ctx, adamID)
	}
	if c.mgr == nil {
		return "", ErrUnavailable
	}
	return c.mgr.M3U8(ctx, adamID)
}

func (c *Client) nativeKey(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error) {
	if c.nativeKeyFn != nil {
		return c.nativeKeyFn(ctx, adamID, keyURI)
	}
	if c.mgr == nil {
		return nil, ErrUnavailable
	}
	return c.mgr.Key(ctx, adamID, keyURI)
}

func (c *Client) nativeLyrics(ctx context.Context, adamID string, opts amcore.LyricsOptions) (string, error) {
	if c.nativeLyricsFn != nil {
		return c.nativeLyricsFn(ctx, adamID, opts)
	}
	if c.mgr == nil {
		return "", ErrUnavailable
	}
	return c.mgr.Lyrics(ctx, adamID, opts)
}

// WarmCrossRegionEligibility pre-checks cross-region eligibility across loaded
// storefronts for targetSongs (under CrossRegionEAFP, peer storefronts are
// checked by exact song adamID and playable asset availability).
func (c *Client) WarmCrossRegionEligibility(ctx context.Context, storefront string, targetSongs []ampapi.Song) error {
	if c == nil || c.mgr == nil || len(targetSongs) == 0 {
		return nil
	}
	if _, ok := c.routeRemote(amcore.WithRegion(ctx, storefront)); ok {
		return nil
	}
	return c.mgr.WarmCrossRegionEligibilityWithTarget(ctx, storefront, targetSongs)
}

// NoteTargetCatalog attests target-storefront playability for songs already
// fetched from storefront's AMP catalog (zero HTTP calls) so CrossRegionEAFP
// preserves the target storefront's availability boundary without upfront peer
// catalog queries.
func (c *Client) NoteTargetCatalog(storefront string, targetSongs []ampapi.Song) {
	if c == nil || c.mgr == nil || len(targetSongs) == 0 {
		return
	}
	if _, ok := c.routeRemote(amcore.WithRegion(context.Background(), storefront)); ok {
		return
	}
	c.mgr.NoteTargetCatalog(storefront, targetSongs)
}

// WarmCrossRegionPeer verifies exact song adamID and playable asset
// availability for targetSongs against a single peer storefront on demand
// (used by EAFP jobs after a peer regional refusal).
func (c *Client) WarmCrossRegionPeer(ctx context.Context, storefront, peerRegion string, targetSongs []ampapi.Song) error {
	if c == nil || c.mgr == nil || len(targetSongs) == 0 {
		return nil
	}
	if _, ok := c.routeRemote(amcore.WithRegion(ctx, storefront)); ok {
		return nil
	}
	return c.mgr.WarmCrossRegionPeerWithTarget(ctx, storefront, peerRegion, targetSongs)
}

// M3U8 returns the device master HLS playlist URL for adamID.
func (c *Client) M3U8(ctx context.Context, adamID string) (string, error) {
	if c == nil {
		return "", ErrUnavailable
	}
	u, err := runPooledLocal(c, ctx, c.nativeM3U8Fn == nil,
		func(callCtx context.Context) (string, error) {
			return c.nativeM3U8(callCtx, adamID)
		},
		func(callCtx context.Context, rc *amwrapper.Client) (string, error) {
			return rc.M3U8(callCtx, adamID)
		},
	)
	if err != nil {
		return "", mapError(err)
	}
	return u, nil
}

// ClassicDispatch resolves Classic non-fragmented assets (.m4p/.m4v) and their
// key derivation context for adamID via an active remote decryption backend
// advertising classic=true or the local native manager. Remote-only backends
// without classic support return nil, nil without making unauthorized HTTP calls.
func (c *Client) ClassicDispatch(ctx context.Context, adamID string) (*amcore.ClassicDispatch, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	if rc, callCtx, useRemote, failClosed := c.routeRemoteForCapability(ctx, func(caps amwrapper.Capabilities) bool {
		return caps.Classic
	}); useRemote {
		reply, err := rc.Classic(callCtx, adamID, amwrapper.ClassicOptions{})
		if err != nil {
			return nil, mapError(err)
		}
		return classicReplyToDispatch(reply, remoteScopeID(rc)), nil
	} else if failClosed {
		return nil, nil
	}
	if c.nativeClassicDispatchFn == nil && c.mgr == nil {
		return nil, nil
	}
	var (
		disp *amcore.ClassicDispatch
		err  error
	)
	if c.nativeClassicDispatchFn != nil {
		disp, err = c.nativeClassicDispatchFn(ctx, adamID)
	} else {
		disp, err = c.mgr.ClassicDispatch(ctx, adamID)
	}
	if err != nil {
		return nil, mapError(err)
	}
	return disp, nil
}

// InvalidateM3U8 evicts cached master HLS playlist URLs and Classic dispatches
// for adamID.
func (c *Client) InvalidateM3U8(ctx context.Context, adamID string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateM3U8(adamID)
		rc.InvalidateClassic(adamID)
	}
	if c.mgr == nil {
		return
	}
	// Manager invalidates both region pools and individual login scopes.
	c.mgr.InvalidateM3U8(ctx, adamID)
}

// PrepareKeys fetches any uncached keys for adamID concurrently at normal priority.
func (c *Client) PrepareKeys(ctx context.Context, adamID string, keys []string) error {
	if c == nil {
		return ErrUnavailable
	}
	if len(keys) == 0 {
		return nil
	}
	_, err := runPooledLocal(c, ctx, c.nativeKeyFn == nil,
		func(callCtx context.Context) (struct{}, error) {
			if c.nativeKeyFn == nil && c.mgr != nil {
				_, err := c.mgr.PrepareKeys(callCtx, "", adamID, keys)
				return struct{}{}, err
			}
			return struct{}{}, c.fetchKeysWithMock(callCtx, adamID, keys)
		},
		func(callCtx context.Context, rc *amwrapper.Client) (struct{}, error) {
			return struct{}{}, rc.PrepareKeys(callCtx, adamID, keys)
		},
	)
	return mapError(err)
}

// PrefetchKeys speculatively fetches keys for adamID at lower priority so
// decrypt-ready PrepareKeys/Key calls always cut ahead of background warming.
func (c *Client) PrefetchKeys(ctx context.Context, adamID string, keys []string) error {
	if c == nil {
		return ErrUnavailable
	}
	if len(keys) == 0 {
		return nil
	}
	if rc, ok := c.routeRemote(ctx); ok {
		return mapError(rc.PrefetchKeys(ctx, adamID, keys))
	}
	return c.PrepareKeys(ampapi.WithPriority(ctx, ampapi.BackgroundPriority), adamID, keys)
}

// PrefetchKeysAsync fires non-blocking background FairPlay key warming directly
// via amcore.Manager.PrefetchKeys.
func (c *Client) PrefetchKeysAsync(ctx context.Context, adamID string, keys []string) {
	if c == nil || c.mgr == nil || len(keys) == 0 {
		return
	}
	if _, ok := c.routeRemote(ctx); ok {
		return
	}
	c.mgr.PrefetchKeys(ctx, "", adamID, keys)
}

func (c *Client) fetchKeysWithMock(ctx context.Context, adamID string, keys []string) error {
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		if _, err := c.nativeKey(ctx, adamID, k); err != nil {
			return err
		}
	}
	return nil
}

// Key returns keyURI's hardware-accelerated FairPlay key from cache, local
// Apple FPS, or the remote wrapper.
func (c *Client) Key(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	k, err := runPooledLocal(c, ctx, c.nativeKeyFn == nil,
		func(callCtx context.Context) (SampleDecrypter, error) {
			return c.nativeKey(callCtx, adamID, keyURI)
		},
		func(callCtx context.Context, rc *amwrapper.Client) (SampleDecrypter, error) {
			return rc.Key(callCtx, adamID, keyURI)
		},
	)
	if err != nil {
		return nil, mapError(err)
	}
	return k, nil
}

// InvalidateKey evicts keyURI from memory and disk key caches.
func (c *Client) InvalidateKey(keyURI string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateKey(keyURI)
	}
	if c.mgr != nil {
		c.mgr.InvalidateKey(keyURI)
	}
}

// Lyrics fetches TTML lyrics for adamID via the routed engine.
func (c *Client) Lyrics(ctx context.Context, adamID string, opts LyricsRequestOptions) (string, error) {
	if c == nil {
		return "", ErrUnavailable
	}
	doc, err := runLocalWithFailover(c, ctx,
		func(callCtx context.Context) (string, error) {
			return c.nativeLyrics(callCtx, adamID, amcore.LyricsOptions{
				Language: opts.Language,
				Script:   opts.Script,
			})
		},
		func(callCtx context.Context, rc *amwrapper.Client) (string, error) {
			return rc.Lyrics(callCtx, adamID, amwrapper.LyricsRequestOptions{
				Language: opts.Language,
				Syllable: opts.Syllable,
				Script:   opts.Script,
			})
		},
	)
	if err != nil {
		var reqErr ampapi.RequestError
		if errors.As(err, &reqErr) && reqErr.NotFound() {
			return "", &ReplyError{Code: http.StatusNotFound, Body: err.Error()}
		}
		return "", mapError(err)
	}
	return doc, nil
}

// Check runs a live FairPlay key health check against Apple FPS.
func (c *Client) Check(ctx context.Context, selector string) (amcore.CheckResult, error) {
	if c == nil || c.mgr == nil {
		return amcore.CheckResult{}, ErrUnavailable
	}
	res, err := c.mgr.Check(ctx, selector)
	c.observeError(ctx, selector, err)
	if err != nil {
		return amcore.CheckResult{}, mapError(err)
	}
	return res, nil
}

// SubscriptionStatus queries the Apple Music subscription state of selector.
func (c *Client) SubscriptionStatus(ctx context.Context, selector string) (amcore.SubscriptionStatus, error) {
	if c == nil || c.mgr == nil {
		return amcore.SubscriptionStatus{}, ErrUnavailable
	}
	res, err := c.mgr.SubscriptionStatus(ctx, selector)
	c.observeError(ctx, selector, err)
	if err != nil {
		return amcore.SubscriptionStatus{}, mapError(err)
	}
	return res, nil
}

// ListDeviceSlots lists all remote device slots bound to selector (10 max).
func (c *Client) ListDeviceSlots(ctx context.Context, selector string) (*amcore.DeviceSlotList, error) {
	if c == nil || c.mgr == nil {
		return nil, ErrUnavailable
	}
	res, err := c.mgr.ListDeviceSlots(ctx, selector)
	c.observeError(ctx, selector, err)
	if err != nil {
		return nil, mapError(err)
	}
	return res, nil
}

// RemoveDeviceSlot unbinds a remote device slot by GUID from selector.
func (c *Client) RemoveDeviceSlot(ctx context.Context, selector, guid string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	err := c.mgr.RemoveDeviceSlot(ctx, selector, guid)
	c.observeError(ctx, selector, err)
	return mapError(err)
}

// EnsurePlaybackLease starts or renews an active subscription playback lease for selector.
func (c *Client) EnsurePlaybackLease(ctx context.Context, selector, adamID string) (*amcore.LeaseState, error) {
	if c == nil || c.mgr == nil {
		return nil, ErrUnavailable
	}
	resolved, err := c.resolveCallSelector(ctx, selector)
	if err != nil {
		return nil, mapError(err)
	}
	lease, err := c.mgr.EnsurePlaybackLease(ctx, resolved, adamID)
	c.observeError(ctx, resolved, err)
	if err != nil {
		return nil, mapError(err)
	}
	return lease, nil
}

// DownloadLease requests a download-scoped subscription lease for (selector, adamID).
func (c *Client) DownloadLease(ctx context.Context, selector, adamID string) (*amcore.LeaseState, error) {
	if c == nil || c.mgr == nil {
		return nil, ErrUnavailable
	}
	resolved, err := c.resolveCallSelector(ctx, selector)
	if err != nil {
		return nil, mapError(err)
	}
	lease, err := c.mgr.DownloadLease(ctx, resolved, adamID)
	c.observeError(ctx, resolved, err)
	if err != nil {
		return nil, mapError(err)
	}
	return lease, nil
}

// StopLease drops the local playback lease state for selector.
func (c *Client) StopLease(selector string) {
	if c == nil || c.mgr == nil {
		return
	}
	c.mgr.StopLease(selector)
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, amwrapper.ErrNoClassicAssets) {
		return fmt.Errorf("%w: %v", amcore.ErrNoClassicAssets, err)
	}
	var remoteReply *amwrapper.ReplyError
	if errors.As(err, &remoteReply) {
		code := remoteReply.Code
		if code == 0 {
			code = remoteReply.HTTPStatus
		}
		return &ReplyError{Code: code, Body: remoteReply.Msg}
	}
	switch {
	case errors.Is(err, amwrapper.ErrUnsafeRemoteURL):
		return fmt.Errorf("%w: %w", ErrWrapperResponse, err)
	case errors.Is(err, amwrapper.ErrUnauthorized):
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	case errors.Is(err, amwrapper.ErrUnsafeRemoteURL):
		return fmt.Errorf("%w: %v", ErrUnsafeRemoteURL, err)
	case errors.Is(err, amwrapper.ErrWrapperResponse):
		return fmt.Errorf("%w: %v", ErrWrapperResponse, err)
	case isSessionExpiredError(err):
		return fmt.Errorf("%w: %w", ErrSessionExpired, err)
	case errors.Is(err, amcore.ErrReauthRequired):
		return fmt.Errorf("%w: %v", ErrReauthRequired, err)
	case errors.Is(err, amcore.ErrDeviceLimitReached):
		return fmt.Errorf("%w: %w", ErrDeviceLimitReached, err)
	case errors.Is(err, amcore.ErrCredentialsUnusable):
		return fmt.Errorf("%w: %v", ErrCredentialsUnusable, err)
	case errors.Is(err, amcore.ErrAuthenticationFailed):
		return fmt.Errorf("%w: %v", ErrAuthenticationFailed, err)
	case errors.Is(err, amcore.ErrInvalidTwoStepCode):
		return fmt.Errorf("%w: %v", ErrInvalidTwoStepCode, err)
	case errors.Is(err, amcore.ErrAlreadyLoggedIn):
		return fmt.Errorf("%w: %v", ErrAlreadyLoggedIn, err)
	case errors.Is(err, amcore.ErrAccountLimit):
		return fmt.Errorf("%w: %v", ErrAccountLimit, err)
	case errors.Is(err, amcore.ErrLoginPending):
		return fmt.Errorf("%w: %v", ErrLoginPending, err)
	case errors.Is(err, amcore.ErrLoginSessionBusy):
		return fmt.Errorf("%w: %v", ErrLoginSessionBusy, err)
	case errors.Is(err, amcore.ErrLoginSessionNotFound):
		return fmt.Errorf("%w: %v", ErrLoginSessionNotFound, err)
	case errors.Is(err, amcore.ErrAccountNotFound):
		return fmt.Errorf("%w: %v", ErrAccountNotFound, err)
	case errors.Is(err, amcore.ErrCredentialLocked):
		return fmt.Errorf("%w: %v", ErrCredentialLocked, err)
	case errors.Is(err, amcore.ErrAccountExists):
		return fmt.Errorf("%w: %v", ErrAccountExists, err)
	case errors.Is(err, amcore.ErrNoAccount):
		return fmt.Errorf("%w: %v", ErrNoToken, err)
	case errors.Is(err, amcore.ErrUnauthorized):
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%w: %v", ErrLoginTimeout, err)
	default:
		return err
	}
}

// migrateLegacyHiroAccounts copies any accounts from an earlier local Hiro test
// layout (<legacyDir>/instances/*) into <stateDir>/accounts/ when <stateDir>
// does not yet hold any accounts. Legacy folder names (including two-letter
// storefront names such as instances/jp) are preserved verbatim so SQLite
// account settings (enabled, position, library_sync) and owned library rows
// remain attached to the existing account ID while WithRegion handles pooled
// storefront routing.
func migrateLegacyHiroAccounts(legacyDir, stateDir string) {
	dstAccounts := filepath.Join(stateDir, "accounts")
	dstEntries, err := os.ReadDir(dstAccounts)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return
		}
	} else if len(dstEntries) > 0 {
		return
	}
	srcInstances := filepath.Join(legacyDir, "instances")
	entries, err := os.ReadDir(srcInstances)
	if err != nil || len(entries) == 0 {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		src := filepath.Join(srcInstances, e.Name())
		dst := filepath.Join(dstAccounts, e.Name())
		_ = copyDirNonDestructive(src, dst)
	}
}

func copyDirNonDestructive(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}
