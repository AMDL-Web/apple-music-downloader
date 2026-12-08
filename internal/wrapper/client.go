// Package wrapper adapts github.com/SyngUp/amcore-hiro-go's in-process native
// Apple Music engine (*amcore.Manager) to amdl's account, token, playback,
// decryption, and /api/v1/wrapper/* contracts.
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

	"github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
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

// Status is the native engine's account state as GET /api/v1/wrapper/status
// returns it. Regions is never nil, so it encodes as [] when empty.
type Status struct {
	Ready          bool       `json:"ready"`
	LoggedIn       bool       `json:"logged_in"`
	Regions        []string   `json:"regions"`
	LoginSupported bool       `json:"login_supported"`
	Instances      []Instance `json:"-"`
	Listed         bool       `json:"-"`
	Name           string     `json:"-"`
}

// Client wraps an in-process *amcore.Manager directly with zero loopback hops
// or external wrapper processes.
type Client struct {
	mgr *amcore.Manager

	stateMu          sync.RWMutex
	expired          map[string]bool
	onSessionExpired func(accountID string)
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

// OpenOptions configures Open for the in-process native Apple Music engine.
type OpenOptions struct {
	KeyCacheDir string
	MigrateFrom string
	HTTPClient  *http.Client
	AMPClient   *ampapi.Client
}

// Open opens (or initializes) a native Apple Music state directory. If
// opts.MigrateFrom is non-empty and stateDir has no accounts yet while
// opts.MigrateFrom contains accounts from an earlier local Hiro test layout,
// they are copied into <stateDir>/accounts/ non-destructively. When
// opts.HTTPClient or opts.AMPClient is non-nil it is shared across all managed
// accounts.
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
	return &Client{mgr: mgr}, nil
}

// NewFromManager wraps an existing *amcore.Manager.
func NewFromManager(mgr *amcore.Manager) *Client {
	return &Client{mgr: mgr}
}

// Manager returns the underlying *amcore.Manager.
func (c *Client) Manager() *amcore.Manager {
	if c == nil {
		return nil
	}
	return c.mgr
}

// RadioEngine returns the underlying live-radio engine (*amcore.Manager), or
// nil when unavailable.
func (c *Client) RadioEngine() amhelper.RadioEngine {
	if c == nil || c.mgr == nil {
		return nil
	}
	return c.mgr
}

// Close releases resources held by the underlying engine.
func (c *Client) Close() error {
	if c == nil || c.mgr == nil {
		return nil
	}
	return c.mgr.Close()
}

// Status reports all authenticated accounts in the native engine.
func (c *Client) Status(_ context.Context) (Status, error) {
	if c == nil || c.mgr == nil {
		return Status{}, ErrUnavailable
	}
	accts := c.mgr.Accounts()
	regions := c.mgr.Regions()
	if regions == nil {
		regions = []string{}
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
	return Status{
		Ready:          true,
		LoggedIn:       len(accts) > 0,
		Regions:        regions,
		LoginSupported: true,
		Instances:      instances,
		Listed:         true,
	}, nil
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

// Logout removes the account matching username.
func (c *Client) Logout(_ context.Context, username string) error {
	if c == nil || c.mgr == nil {
		return ErrUnavailable
	}
	c.clearSessionExpired(username)
	return mapError(c.mgr.RemoveAccount(username))
}

// LogoutAccount removes the account matching id.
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
	if c == nil || c.mgr == nil {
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
	if c == nil || c.mgr == nil {
		return
	}
	c.mgr.InvalidateM3U8(ctx, adamID)
}

// PrepareKeys fetches any uncached keys for adamID concurrently at normal priority.
func (c *Client) PrepareKeys(ctx context.Context, adamID string, keys []string) error {
	return c.fetchKeys(ctx, adamID, keys)
}

// PrefetchKeys speculatively fetches keys for adamID at lower StoreGate priority
// so decrypt-ready PrepareKeys/Key calls always cut ahead of background warming.
func (c *Client) PrefetchKeys(ctx context.Context, adamID string, keys []string) error {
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

// Key returns keyURI's hardware-accelerated FairPlay key from cache or Apple FPS.
func (c *Client) Key(ctx context.Context, adamID, keyURI string) (SampleDecrypter, error) {
	if c == nil || c.mgr == nil {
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
	if c == nil || c.mgr == nil {
		return
	}
	c.mgr.InvalidateKey(keyURI)
}

// Lyrics fetches TTML lyrics for adamID via the native engine.
func (c *Client) Lyrics(ctx context.Context, adamID string, opts LyricsRequestOptions) (string, error) {
	if c == nil || c.mgr == nil {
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

func mapError(err error) error {
	if err == nil {
		return nil
	}
	switch {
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
