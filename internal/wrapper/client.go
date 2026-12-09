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
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"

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
)

const (
	LoginStatusLoggedIn     = amcore.LoginStatusLoggedIn
	LoginStatusNeedsTwoStep = amcore.LoginStatusNeedsTwoStep

	hybridRemoteStatusTimeout = 8 * time.Second
)

// SampleDecrypter decrypts a single FairPlay sample in place.
// *fairplay.Key implements this interface (as well as FastPath).
type SampleDecrypter interface {
	DecryptSample(sample []byte)
}

// Instance describes one authenticated Apple Music account.
type Instance struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Region     string `json:"region"`
	Ready      bool   `json:"ready"`
	NeedsLogin bool   `json:"needs_login,omitempty"`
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

// RemoteStatus summarizes the configured remote wrapper compatibility backend.
type RemoteStatus struct {
	Configured  bool     `json:"configured"`
	Active      bool     `json:"active"`
	Address     string   `json:"address,omitempty"`
	Ready       bool     `json:"ready"`
	Regions     []string `json:"regions"`
	ClientCount int      `json:"client_count,omitempty"`
	Degraded    int      `json:"degraded,omitempty"`
	CompactKey  bool     `json:"compact_key,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// Status is the engine's account and region state as GET /api/v1/wrapper/status
// returns it. Regions is never nil, so it encodes as [] when empty.
type Status struct {
	Ready          bool          `json:"ready"`
	LoggedIn       bool          `json:"logged_in"`
	Regions        []string      `json:"regions"`
	LoginSupported bool          `json:"login_supported"`
	Remote         *RemoteStatus `json:"remote,omitempty"`
	Instances      []Instance    `json:"-"`
	Listed         bool          `json:"-"`
	Name           string        `json:"-"`
}

// Client wraps an in-process *amcore.Manager together with an optional
// decrypt-only remote wrapper (*amwrapper.Client).
type Client struct {
	mgr *amcore.Manager

	stateMu          sync.RWMutex
	expired          map[string]bool
	onSessionExpired func(accountID string)

	remoteMu           sync.RWMutex
	remoteProbeMu      sync.Mutex
	remoteCfg          config.WrapperConfig
	remote             *amwrapper.Client
	remoteRegions      []string
	remoteRegionsKnown bool
	remoteProbeAt      time.Time
	oldRemotes         []*amwrapper.Client

	// localAccountsFn is nil in production (using c.mgr.Accounts()) and may be
	// overridden in unit tests to simulate ready local accounts without network login.
	localAccountsFn func() []amcore.AccountInfo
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

func (c *Client) resolveAccountID(selector string) string {
	if c == nil || c.mgr == nil {
		return strings.TrimSpace(selector)
	}
	sel := strings.TrimSpace(selector)
	accts := c.mgr.Accounts()
	if sel == "" {
		if len(accts) > 0 {
			return accts[0].ID
		}
		return ""
	}
	for _, a := range accts {
		if strings.EqualFold(a.ID, sel) || strings.EqualFold(a.Name, sel) || strings.EqualFold(a.Region, sel) {
			return a.ID
		}
	}
	return sel
}

func (c *Client) markSessionExpired(selector string) {
	if c == nil {
		return
	}
	id := c.resolveAccountID(selector)
	if id == "" {
		return
	}
	c.stateMu.Lock()
	if c.expired == nil {
		c.expired = make(map[string]bool)
	}
	changed := !c.expired[id]
	c.expired[id] = true
	cb := c.onSessionExpired
	c.stateMu.Unlock()
	if changed && cb != nil {
		cb(id)
	}
}

func (c *Client) clearSessionExpired(selector string) {
	if c == nil {
		return
	}
	id := c.resolveAccountID(selector)
	if id == "" {
		return
	}
	c.stateMu.Lock()
	delete(c.expired, id)
	c.stateMu.Unlock()
}

func (c *Client) isSessionExpired(id string) bool {
	if c == nil {
		return false
	}
	c.stateMu.RLock()
	exp := c.expired[id]
	c.stateMu.RUnlock()
	return exp
}

func (c *Client) observeError(ctx context.Context, selector string, err error) {
	if c == nil {
		return
	}
	if selector == "" && ctx != nil {
		selector = amcore.AccountFromContext(ctx)
	}
	if err == nil {
		c.clearSessionExpired(selector)
		return
	}
	if errors.Is(err, amcore.ErrSessionExpired) {
		c.markSessionExpired(selector)
	}
}

// OpenOptions configures Open for the in-process native Apple Music engine and
// optional remote wrapper compatibility backend.
type OpenOptions struct {
	KeyCacheDir string
	MigrateFrom string
	HTTPClient  *http.Client
	AMPClient   *ampapi.Client
	Wrapper     config.WrapperConfig
}

// Open opens (or initializes) a native Apple Music state directory and
// configures any optional remote wrapper backend from opts.Wrapper.
func Open(stateDir string, opts OpenOptions) (*Client, error) {
	if opts.MigrateFrom != "" {
		migrateLegacyHiroAccounts(opts.MigrateFrom, stateDir)
	}
	mgr, err := amcore.Open(stateDir, amcore.ManagerOptions{
		KeyCacheDir: opts.KeyCacheDir,
		HTTPClient:  opts.HTTPClient,
		AMPClient:   opts.AMPClient,
	})
	if err != nil {
		return nil, err
	}
	c := &Client{mgr: mgr}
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
// Previously active remote clients are retired cleanly on Close so in-flight
// track requests are never aborted mid-flight.
func (c *Client) ConfigureRemote(cfg config.WrapperConfig) error {
	if c == nil {
		return nil
	}
	norm := config.NormalizeWrapperConfig(cfg)
	var nextRemote *amwrapper.Client
	if norm.Address != "" {
		var ks amwrapper.KeyStore
		if c.mgr != nil {
			ks = c.mgr.KeyStore()
		}
		rc, err := amwrapper.NewClient(amwrapper.Config{
			Address:   norm.Address,
			Token:     norm.Token,
			Timeout:   norm.Timeout(),
			DataLimit: config.MaxParallelWrapperRequests,
			KeyStore:  ks,
		})
		if err != nil {
			return err
		}
		nextRemote = rc
	}
	c.remoteMu.Lock()
	if c.remote != nil {
		c.oldRemotes = append(c.oldRemotes, c.remote)
	}
	c.remoteCfg = norm
	c.remote = nextRemote
	c.remoteRegions = nil
	c.remoteRegionsKnown = false
	c.remoteProbeAt = time.Time{}
	c.remoteMu.Unlock()
	return nil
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
		Address: norm.Address,
		Token:   norm.Token,
		Timeout: norm.Timeout(),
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
	return RemoteStatus{
		Configured:  true,
		Active:      true,
		Address:     rc.Address(),
		Ready:       st.Ready,
		Regions:     st.Regions,
		ClientCount: st.ClientCount,
		Degraded:    st.Degraded,
		CompactKey:  rc.SupportsCompactKey(),
	}, nil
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

// hasReadyLocalAccount reports whether the in-process Hiro engine has a ready,
// non-expired account matching selector (or any ready account when selector is empty).
func (c *Client) hasReadyLocalAccount(selector string) bool {
	if c == nil {
		return false
	}
	sel := strings.TrimSpace(selector)
	for _, a := range c.localAccounts() {
		if !a.Ready || c.isSessionExpired(a.ID) {
			continue
		}
		if sel == "" || strings.EqualFold(a.ID, sel) || strings.EqualFold(a.Name, sel) || strings.EqualFold(a.Region, sel) {
			return true
		}
	}
	return false
}

const remoteRegionRetryCooldown = 15 * time.Second

// ensureRemoteRegions lazily probes GET /status once in hybrid mode if no
// Status call has populated the remote storefront list yet.
func (c *Client) ensureRemoteRegions(ctx context.Context) {
	if c == nil {
		return
	}
	c.remoteMu.RLock()
	known := c.remoteRegionsKnown
	rc := c.remote
	cfg := c.remoteCfg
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
	known = c.remoteRegionsKnown
	rc = c.remote
	cfg = c.remoteCfg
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
	st, err := rc.Status(probeCtx)
	if err != nil {
		c.remoteMu.Lock()
		c.remoteProbeAt = time.Now()
		c.remoteMu.Unlock()
		return
	}
	if st.Ready {
		c.setRemoteRegions(st.Regions)
	} else {
		c.setRemoteRegions(nil)
	}
}

func (c *Client) remoteCovers(selector string) bool {
	if c == nil {
		return false
	}
	sel := strings.ToLower(strings.TrimSpace(selector))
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

// routeRemote picks the remote *amwrapper.Client when ctx should be served by
// the remote wrapper instead of the local Hiro engine.
//
// Routing order when a remote wrapper is configured:
//  1. If a ready local Hiro account covers the requested storefront, use local.
//  2. Otherwise, if the remote wrapper covers that storefront, route directly
//     to the remote wrapper (bypassing unrelated local accounts).
//  3. With no exact storefront match, prefer any ready local account if present,
//     else route to the remote wrapper.
func (c *Client) routeRemote(ctx context.Context) (*amwrapper.Client, bool) {
	_, rc := c.remoteSnapshot()
	if rc == nil {
		return nil, false
	}
	sel := ""
	if ctx != nil {
		sel = strings.TrimSpace(amcore.AccountFromContext(ctx))
	}
	if sel != "" && c.hasReadyLocalAccount(sel) {
		return nil, false
	}
	c.ensureRemoteRegions(ctx)
	if sel != "" && c.remoteCovers(sel) {
		return rc, true
	}
	if c.hasReadyLocalAccount("") {
		return nil, false
	}
	return rc, true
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
	old := c.oldRemotes
	c.remote = nil
	c.oldRemotes = nil
	c.remoteMu.Unlock()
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

// Status reports authenticated accounts and covered storefronts across the
// in-process Hiro engine and any configured remote wrapper.
func (c *Client) Status(ctx context.Context) (Status, error) {
	if c == nil || c.mgr == nil {
		return Status{}, ErrUnavailable
	}
	cfg, rc := c.remoteSnapshot()
	accts := c.mgr.Accounts()
	localRegions := c.mgr.Regions()
	if localRegions == nil {
		localRegions = []string{}
	}
	instances := make([]Instance, 0, len(accts))
	for _, a := range accts {
		expired := c.isSessionExpired(a.ID)
		instances = append(instances, Instance{
			ID:         a.ID,
			Name:       a.Name,
			Region:     a.Region,
			Ready:      a.Ready && !expired,
			NeedsLogin: expired || !a.Ready,
		})
	}

	out := Status{
		Ready:          true,
		LoggedIn:       len(accts) > 0,
		Regions:        append([]string{}, localRegions...),
		LoginSupported: true,
		Instances:      instances,
		Listed:         true,
	}

	if rc != nil {
		probeTimeout := min(cfg.Timeout(), hybridRemoteStatusTimeout)
		probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
		rst, err := rc.Status(probeCtx)
		cancel()
		if err != nil {
			c.setRemoteRegions(nil)
			out.Remote = &RemoteStatus{
				Configured: true,
				Active:     true,
				Address:    rc.Address(),
				Ready:      false,
				Regions:    []string{},
				Error:      mapError(err).Error(),
			}
		} else {
			c.setRemoteRegions(rst.Regions)
			out.Remote = &RemoteStatus{
				Configured:  true,
				Active:      true,
				Address:     rc.Address(),
				Ready:       rst.Ready,
				Regions:     rst.Regions,
				ClientCount: rst.ClientCount,
				Degraded:    rst.Degraded,
				CompactKey:  rc.SupportsCompactKey(),
			}
			if rst.Ready && len(rst.Regions) > 0 {
				out.Regions = mergeRegions(out.Regions, rst.Regions)
				out.LoggedIn = true
			}
		}
	}
	return out, nil
}

func (c *Client) setRemoteRegions(regions []string) {
	c.remoteMu.Lock()
	if len(regions) == 0 {
		c.remoteRegions = nil
	} else {
		c.remoteRegions = append([]string(nil), regions...)
	}
	c.remoteRegionsKnown = true
	c.remoteProbeAt = time.Now()
	c.remoteMu.Unlock()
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
	if c == nil || c.mgr == nil {
		return LoginResult{}, ErrUnavailable
	}
	res, err := c.mgr.StartLogin(ctx, username, password)
	if err != nil {
		return LoginResult{}, mapError(err)
	}
	if res.Status == LoginStatusLoggedIn {
		c.clearSessionExpired(username)
		if res.Account != nil && res.Account.ID != "" {
			c.clearSessionExpired(res.Account.ID)
		}
	}
	return LoginResult{
		Status:  res.Status,
		LoginID: res.LoginID,
	}, nil
}

// SubmitTwoStepCode completes a pending two-factor authentication flow.
func (c *Client) SubmitTwoStepCode(ctx context.Context, loginID, code string) (LoginResult, error) {
	if c == nil || c.mgr == nil {
		return LoginResult{}, ErrUnavailable
	}
	res, err := c.mgr.SubmitTwoFactor(ctx, loginID, code)
	if err != nil {
		return LoginResult{}, mapError(err)
	}
	if res.Status == LoginStatusLoggedIn {
		c.clearSessionExpired(loginID)
		if res.Account != nil && res.Account.ID != "" {
			c.clearSessionExpired(res.Account.ID)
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
	c.clearSessionExpired(username)
	return mapError(c.mgr.RemoveAccount(username))
}

// LogoutAccount removes the local Hiro account matching id.
func (c *Client) LogoutAccount(_ context.Context, id string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	c.clearSessionExpired(id)
	return mapError(c.mgr.RemoveAccount(id))
}

// MusicToken mints or returns a cached media-user-token for instance (empty
// selects the default account).
func (c *Client) MusicToken(ctx context.Context, instance string) (TokenReply, error) {
	return c.MusicTokenWithRefresh(ctx, instance, false)
}

// MusicTokenWithRefresh reads or force-refreshes a media-user-token directly
// from the in-process native Apple Music engine.
func (c *Client) MusicTokenWithRefresh(ctx context.Context, instance string, forceRefresh bool) (TokenReply, error) {
	if c == nil || c.mgr == nil {
		return TokenReply{}, ErrUnavailable
	}
	tok, err := c.mgr.MediaUserToken(ctx, instance, forceRefresh)
	c.observeError(ctx, instance, err)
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

// prefetchKeyPriority places speculative background key prefetches behind
// interactive / decrypt-ready requests inside amcore's per-account StoreGate.
const prefetchKeyPriority int64 = 1 << 30

// M3U8 returns the device master HLS playlist URL for adamID.
func (c *Client) M3U8(ctx context.Context, adamID string) (string, error) {
	if c == nil {
		return "", ErrUnavailable
	}
	if rc, ok := c.routeRemote(ctx); ok {
		u, err := rc.M3U8(forwardRemotePriority(ctx), adamID)
		if err != nil {
			return "", mapError(err)
		}
		return u, nil
	}
	if c.mgr == nil {
		return "", ErrUnavailable
	}
	u, err := c.mgr.M3U8(ctx, adamID)
	c.observeError(ctx, "", err)
	if err != nil {
		return "", mapError(err)
	}
	return u, nil
}

// InvalidateM3U8 evicts cached master HLS playlist URLs for adamID.
func (c *Client) InvalidateM3U8(ctx context.Context, adamID string) {
	if c == nil {
		return
	}
	if _, rc := c.remoteSnapshot(); rc != nil {
		rc.InvalidateM3U8(adamID)
	}
	if c.mgr != nil {
		c.mgr.InvalidateM3U8(ctx, adamID)
	}
}

// PrepareKeys fetches any uncached keys for adamID concurrently at normal priority.
func (c *Client) PrepareKeys(ctx context.Context, adamID string, keys []string) error {
	if c == nil {
		return ErrUnavailable
	}
	if rc, ok := c.routeRemote(ctx); ok {
		return mapError(rc.PrepareKeys(forwardRemotePriority(ctx), adamID, keys))
	}
	return c.fetchKeys(ctx, adamID, keys)
}

// PrefetchKeys speculatively fetches keys for adamID at lower priority so
// decrypt-ready PrepareKeys/Key calls always cut ahead of background warming.
func (c *Client) PrefetchKeys(ctx context.Context, adamID string, keys []string) error {
	if c == nil {
		return ErrUnavailable
	}
	if rc, ok := c.routeRemote(ctx); ok {
		return mapError(rc.PrefetchKeys(forwardRemotePriority(ctx), adamID, keys))
	}
	return c.fetchKeys(ampapi.WithPriority(ctx, prefetchKeyPriority), adamID, keys)
}

func (c *Client) fetchKeys(ctx context.Context, adamID string, keys []string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	if len(keys) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(keys))
	uniq := make([]string, 0, len(keys))
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		uniq = append(uniq, k)
	}
	if len(uniq) == 0 {
		return nil
	}
	if len(uniq) == 1 {
		_, err := c.mgr.Key(ctx, adamID, uniq[0])
		c.observeError(ctx, "", err)
		return mapError(err)
	}
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for _, uri := range uniq {
		wg.Add(1)
		go func(keyURI string) {
			defer wg.Done()
			if _, err := c.mgr.Key(ctx, adamID, keyURI); err != nil {
				c.observeError(ctx, "", err)
				mu.Lock()
				if firstErr == nil {
					firstErr = mapError(err)
				}
				mu.Unlock()
			}
		}(uri)
	}
	wg.Wait()
	return firstErr
}

// Key returns keyURI's hardware-accelerated FairPlay key from cache, local
// Apple FPS, or the remote wrapper.
func (c *Client) Key(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error) {
	if c == nil {
		return nil, ErrUnavailable
	}
	if rc, ok := c.routeRemote(ctx); ok {
		k, err := rc.Key(forwardRemotePriority(ctx), adamID, keyURI)
		if err != nil {
			return nil, mapError(err)
		}
		return k, nil
	}
	if c.mgr == nil {
		return nil, ErrUnavailable
	}
	k, err := c.mgr.Key(ctx, adamID, keyURI)
	c.observeError(ctx, "", err)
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
	if rc, ok := c.routeRemote(ctx); ok {
		doc, err := rc.Lyrics(forwardRemotePriority(ctx), adamID, amwrapper.LyricsRequestOptions{
			Language: opts.Language,
			Syllable: opts.Syllable,
			Script:   opts.Script,
		})
		if err != nil {
			return "", mapError(err)
		}
		return doc, nil
	}
	if c.mgr == nil {
		return "", ErrUnavailable
	}
	doc, err := c.mgr.Lyrics(ctx, adamID, amcore.LyricsOptions{
		Language: opts.Language,
		Script:   opts.Script,
	})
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
	lease, err := c.mgr.EnsurePlaybackLease(ctx, selector, adamID)
	c.observeError(ctx, selector, err)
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
	lease, err := c.mgr.DownloadLease(ctx, selector, adamID)
	c.observeError(ctx, selector, err)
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

func forwardRemotePriority(ctx context.Context) context.Context {
	if p, ok := limits.PriorityFromContext(ctx); ok {
		ctx = amwrapper.WithPriority(ctx, p)
	}
	if sub, ok := limits.SubpriorityFromContext(ctx); ok {
		ctx = amwrapper.WithSubpriority(ctx, sub)
	}
	return ctx
}

func mapError(err error) error {
	if err == nil {
		return nil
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
	case errors.Is(err, amwrapper.ErrUnauthorized):
		return fmt.Errorf("%w: %v", ErrUnauthorized, err)
	case errors.Is(err, amwrapper.ErrTokenUnsupported):
		return fmt.Errorf("%w: %v", ErrTokenUnsupported, err)
	case errors.Is(err, amwrapper.ErrNoToken):
		return fmt.Errorf("%w: %v", ErrNoToken, err)
	case errors.Is(err, amwrapper.ErrWrapperResponse):
		return fmt.Errorf("%w: %v", ErrWrapperResponse, err)
	case errors.Is(err, amcore.ErrSessionExpired):
		return fmt.Errorf("%w: %v", ErrSessionExpired, err)
	case errors.Is(err, amcore.ErrReauthRequired):
		return fmt.Errorf("%w: %v", ErrReauthRequired, err)
	case errors.Is(err, amcore.ErrDeviceLimitReached):
		return fmt.Errorf("%w: %v", ErrDeviceLimitReached, err)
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
// does not yet hold any accounts.
func migrateLegacyHiroAccounts(legacyDir, stateDir string) {
	dstAccounts := filepath.Join(stateDir, "accounts")
	if entries, err := os.ReadDir(dstAccounts); err == nil && len(entries) > 0 {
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
