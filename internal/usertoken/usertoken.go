// Package usertoken decides which Apple Music media-user-token the backend
// uses for which account. The in-process native engine (amcore.Manager) owns
// each account's session.json and mints or refreshes tokens on demand; amdl
// reads them directly in memory without background polling loops or duplicate
// disk copies. The user may also supply a manual token per account (manual.go),
// kept in <database dir>/usertoken/manual-*.json, which amdl never refreshes.
//
// Accounts are the rows of the accounts table (internal/db), which account
// discovery (internal/accounts) passes in with SetAccounts. The account at
// position 0 is the default. Before the first SetAccounts, the implicit
// account (domain.ImplicitAccountID) is the only one.
//
// Where an account's token comes from, first match wins:
//
//  0. A token the user gave for the account (SetManual, PUT
//     /accounts/{id}/media-user-token) in override mode.
//  1. The in-process native engine (amcore.Manager.MediaUserToken), cached in
//     memory until its next refresh time or invalidated by RefreshSoon /
//     NoteRejected.
//  2. A token the user gave in fallback mode, used when the native engine has
//     no token for the account.
//
// TokenFor picks by storefront: the active account of that region with the
// lowest position, else the default account.
package usertoken

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/wrapper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
)

// Source says where an effective token came from.
type Source string

const (
	// SourceNone means amdl has no token for the account.
	SourceNone Source = ""
	// SourceWrapper is the native Apple Music engine's media-user-token.
	SourceWrapper Source = "wrapper"
	// SourceManual is a token the user gave (SetManual).
	SourceManual Source = "manual"
)

// Token is an effective media-user-token, where it came from and the
// account it belongs to. Value is empty when Source is SourceNone.
type Token struct {
	Value   string
	Source  Source
	Account string
}

const (
	implicitID = domain.ImplicitAccountID

	nativeFetchTimeout = 15 * time.Second
	nativeDefaultTTL   = time.Hour
	nativeErrorRetry   = 10 * time.Second
)

// ErrInvalid means a value is not a media-user-token. The error never
// includes the value.
var ErrInvalid = errors.New("not a media-user-token")

// Account is what the provider knows of one account: its id, storefront
// (lower case), position (0 is the default) and whether the engine reported
// it active at the last discovery.
type Account struct {
	ID       string
	Region   string
	Position int
	Active   bool
}

// NativeSource supplies an account's media-user-token directly from the
// in-process native Apple Music engine (amcore.Manager.MediaUserToken).
type NativeSource struct {
	Fetch  func(ctx context.Context, instance string, forceRefresh bool) (wrapper.TokenReply, error)
	Logger *slog.Logger
}

type nativeFlight struct {
	done  chan struct{}
	token string
	err   error
}

type nativeSlot struct {
	token        string
	nextRefresh  time.Time
	forceRefresh bool
	retryAfter   time.Time
	lastErr      string
	flight       *nativeFlight
}

// Provider reads native engine tokens and manual overrides and picks the
// effective one. The zero value and a nil *Provider both behave as "no token".
// It is safe for concurrent use.
type Provider struct {
	// read is NewReading's test source, nil without one.
	read func(accountID string) (string, error)
	now  func() time.Time

	mu           sync.Mutex
	native       *NativeSource
	accounts     []Account
	extraRegions map[string]bool
	slots        map[string]*nativeSlot

	// manualDir and manual are the tokens the user gave (manual.go); manual
	// is nil until LoadManual.
	manualDir string
	manual    map[string]manualEntry

	errMu   sync.Mutex
	lastErr string
}

// New returns a Provider without a native source; UseNative adds one.
func New() *Provider {
	return &Provider{}
}

// NewReading returns a Provider that reads an account's raw token with read,
// "" when it has none. Tests use it to stand in for a native engine.
func NewReading(read func(accountID string) (string, error)) *Provider {
	return &Provider{read: read}
}

func (p *Provider) clock() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// UseNative attaches the in-process native Apple Music engine token source.
// Call it before the Provider is shared.
func (p *Provider) UseNative(src NativeSource) {
	if p == nil || src.Fetch == nil {
		return
	}
	if src.Logger == nil {
		src.Logger = slog.Default().With("component", "usertoken")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.native = &src
	if p.slots == nil {
		p.slots = map[string]*nativeSlot{}
	}
}

// SetAccounts replaces the accounts the provider picks among. Inactive
// accounts drop their cached in-memory token so they stop serving immediately.
func (p *Provider) SetAccounts(accounts []Account) {
	if p == nil {
		return
	}
	sorted := make([]Account, 0, len(accounts))
	active := make(map[string]bool, len(accounts))
	for _, a := range accounts {
		if a.ID == "" {
			continue
		}
		a.Region = strings.ToLower(strings.TrimSpace(a.Region))
		sorted = append(sorted, a)
		if a.Active {
			active[a.ID] = true
		}
	}
	sortAccounts(sorted)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accounts = sorted
	for id := range p.slots {
		if len(sorted) > 0 && !active[id] {
			delete(p.slots, id)
		}
	}
}

func sortAccounts(accounts []Account) {
	for i := 1; i < len(accounts); i++ {
		for j := i; j > 0 && accounts[j].Position < accounts[j-1].Position; j-- {
			accounts[j], accounts[j-1] = accounts[j-1], accounts[j]
		}
	}
}

// Accounts returns the accounts SetAccounts passed, by position.
func (p *Provider) Accounts() []Account {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Account(nil), p.accounts...)
}

// RefreshSoon invalidates cached native token timestamps and transient error
// cooldowns so the next read re-queries the in-process native engine
// immediately (after a login, logout, or account deletion).
func (p *Provider) RefreshSoon() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, slot := range p.slots {
		slot.nextRefresh = time.Time{}
		slot.retryAfter = time.Time{}
	}
}

// NoteRejected marks every manual token equal to value as refused by Apple
// (for display in GET /accounts) and marks any matching cached native account
// token for immediate force-refresh on its next read. Tokens are compared by
// digest and never logged.
func (p *Provider) NoteRejected(value string) {
	if p == nil || value == "" {
		return
	}
	want := sha256.Sum256([]byte(value))
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, e := range p.manual {
		got := sha256.Sum256([]byte(e.value))
		if subtle.ConstantTimeCompare(want[:], got[:]) == 1 {
			e.Rejected = true
			p.manual[id] = e
		}
	}
	for _, slot := range p.slots {
		if slot.token == "" {
			continue
		}
		got := sha256.Sum256([]byte(slot.token))
		if subtle.ConstantTimeCompare(want[:], got[:]) == 1 {
			slot.forceRefresh = true
			slot.nextRefresh = time.Time{}
			slot.retryAfter = time.Time{}
		}
	}
}

// Forget drops what amdl keeps of a deleted account: its in-memory cached
// native token, its manual token, and any legacy stored wrapper copy on disk.
func (p *Provider) Forget(accountID string) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var manualErr error
	if p.manual != nil {
		delete(p.manual, accountID)
		manualErr = manualStore(p.manualDir, accountID).drop()
	}
	delete(p.slots, accountID)
	if p.manualDir != "" {
		// Best-effort cleanup of any legacy wrapper-era account-*.json copy.
		return errors.Join(manualErr, tokenStore{dir: p.manualDir, name: storeFileName(accountID)}.drop())
	}
	return manualErr
}

// DefaultAccount is the id of the default account: the first active account
// in position order, else position 0 when all accounts are inactive, or the
// implicit account before the first SetAccounts.
func (p *Provider) DefaultAccount() string {
	if p == nil {
		return implicitID
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.defaultLocked().ID
}

func (p *Provider) defaultLocked() Account {
	if len(p.accounts) == 0 {
		return Account{ID: implicitID, Active: true}
	}
	for _, a := range p.accounts {
		if a.Active {
			return a
		}
	}
	return p.accounts[0]
}

// DefaultRegion is the default active account's storefront, "" while unknown
// or when no account is active.
func (p *Provider) DefaultRegion() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	def := p.defaultLocked()
	if !def.Active {
		return ""
	}
	return def.Region
}

// SetExtraRegions records additional storefronts served by an active remote
// wrapper (such as a multi-region relay without per-account instances) so
// Serves recognizes them without synthesizing personal account rows.
func (p *Provider) SetExtraRegions(regions []string) {
	if p == nil {
		return
	}
	next := make(map[string]bool, len(regions))
	for _, r := range regions {
		r = strings.ToLower(strings.TrimSpace(r))
		if r != "" {
			next[r] = true
		}
	}
	p.mu.Lock()
	p.extraRegions = next
	p.mu.Unlock()
}

// Serves reports whether an active account or active remote wrapper serves
// storefront.
func (p *Provider) Serves(storefront string) bool {
	if p.accountFor(storefront) != "" {
		return true
	}
	if p == nil {
		return false
	}
	storefront = strings.ToLower(strings.TrimSpace(storefront))
	if storefront == "" {
		return false
	}
	p.mu.Lock()
	ok := p.extraRegions[storefront]
	p.mu.Unlock()
	return ok
}

// accountFor is the active account of storefront with the lowest position,
// "" when none.
func (p *Provider) accountFor(storefront string) string {
	if p == nil {
		return ""
	}
	storefront = strings.ToLower(strings.TrimSpace(storefront))
	if storefront == "" {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.accounts {
		if a.Active && a.Region == storefront {
			return a.ID
		}
	}
	return ""
}

// AccountFor is the account TokenFor reads storefront with: the active
// account of that region with the lowest position, else the default.
func (p *Provider) AccountFor(storefront string) string {
	if id := p.accountFor(storefront); id != "" {
		return id
	}
	return p.DefaultAccount()
}

// Token returns the default account's effective token for cfg (Account).
func (p *Provider) Token(cfg config.Config) Token {
	return p.Account(cfg, p.DefaultAccount())
}

// TokenFor returns the effective token of the account that serves
// storefront (AccountFor).
func (p *Provider) TokenFor(cfg config.Config, storefront string) Token {
	return p.Account(cfg, p.AccountFor(storefront))
}

// PlaylistCoverToken only consults the account for a shared playlist's
// optional library artwork. Catalog metadata and tracks are public.
func (p *Provider) PlaylistCoverToken(cfg config.Config, storefront, id string) string {
	if library.ClassifyPlaylistKind(library.Item{CatalogID: id}) != library.PlaylistShared {
		return ""
	}
	return p.TokenFor(cfg, storefront).Value
}

// Account returns an account's effective token in the package comment's
// order (manual override, then native engine, then manual fallback), none when
// amdl has none for it.
func (p *Provider) Account(cfg config.Config, accountID string) Token {
	// A token given for the implicit account, often before the engine listed
	// any, serves every account that has none of its own.
	given, hasGiven := p.manualToken(accountID)
	if hasGiven && given.Mode == ManualOverride {
		return Token{Value: given.value, Source: SourceManual, Account: accountID}
	}
	v, err := p.Wrapper(cfg, accountID)
	p.noteErr(err)
	if err == nil && v != "" {
		return Token{Value: v, Source: SourceWrapper, Account: accountID}
	}
	if hasGiven {
		return Token{Value: given.value, Source: SourceManual, Account: accountID}
	}
	return Token{Account: accountID}
}

// Wrapper returns an account's native engine token: "" with a nil error when
// there is none.
func (p *Provider) Wrapper(_ config.Config, accountID string) (string, error) {
	if p == nil {
		return "", nil
	}
	if v, err := p.fetchNative(accountID); err != nil || v != "" {
		return v, err
	}
	return p.readTest(accountID)
}

func (p *Provider) activeInstanceLocked(accountID string) (instance string, ok bool) {
	if len(p.accounts) == 0 {
		if accountID == "" || accountID == implicitID {
			return "", true
		}
		return accountID, true
	}
	for _, a := range p.accounts {
		if a.ID == accountID {
			if !a.Active {
				return "", false
			}
			if a.ID == implicitID {
				return "", true
			}
			return a.ID, true
		}
	}
	return "", false
}

func (p *Provider) fetchNative(accountID string) (string, error) {
	p.mu.Lock()
	if p.native == nil || p.native.Fetch == nil {
		p.mu.Unlock()
		return "", nil
	}
	instance, ok := p.activeInstanceLocked(accountID)
	if !ok {
		p.mu.Unlock()
		return "", nil
	}
	if p.slots == nil {
		p.slots = map[string]*nativeSlot{}
	}
	slot := p.slots[accountID]
	if slot == nil {
		slot = &nativeSlot{}
		p.slots[accountID] = slot
	}
	now := p.clock()
	if !slot.forceRefresh && slot.token != "" && !slot.nextRefresh.IsZero() && now.Before(slot.nextRefresh) {
		tok := slot.token
		p.mu.Unlock()
		return tok, nil
	}
	if !slot.retryAfter.IsZero() && now.Before(slot.retryAfter) {
		tok := slot.token
		p.mu.Unlock()
		return tok, nil
	}
	if f := slot.flight; f != nil {
		p.mu.Unlock()
		<-f.done
		return f.token, f.err
	}
	force := slot.forceRefresh
	f := &nativeFlight{done: make(chan struct{})}
	slot.flight = f
	fetch := p.native.Fetch
	logger := p.native.Logger
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), nativeFetchTimeout)
	reply, err := fetch(ctx, instance, force)
	cancel()

	var validated string
	if err == nil {
		validated, err = Validate(reply.MusicToken)
	}

	p.mu.Lock()
	slot.flight = nil
	stillPresent := p.slots[accountID] == slot
	finished := p.clock()
	switch {
	case !stillPresent:
		f.token, f.err = "", nil
	case err == nil:
		slot.token = validated
		slot.forceRefresh = false
		slot.retryAfter = time.Time{}
		slot.lastErr = ""
		if reply.NextRefreshAt > 0 {
			slot.nextRefresh = time.Unix(reply.NextRefreshAt, 0)
		} else {
			slot.nextRefresh = finished.Add(nativeDefaultTTL)
		}
		f.token, f.err = validated, nil
	case errors.Is(err, wrapper.ErrNoToken), errors.Is(err, wrapper.ErrAccountNotFound):
		slot.token = ""
		slot.nextRefresh = time.Time{}
		slot.forceRefresh = false
		slot.retryAfter = finished.Add(nativeErrorRetry)
		slot.lastErr = ""
		f.token, f.err = "", nil
	case errors.Is(err, ErrInvalid):
		slot.forceRefresh = false
		slot.retryAfter = finished.Add(nativeErrorRetry)
		f.token, f.err = "", err
	default:
		slot.retryAfter = finished.Add(nativeErrorRetry)
		if force {
			// The cached token was explicitly rejected by Apple and force-refresh
			// failed transiently: drop it so fallback tokens (if any) can serve,
			// while keeping forceRefresh=true for the next retry after cooldown.
			slot.token = ""
		}
		if msg := err.Error(); msg != slot.lastErr {
			slot.lastErr = msg
			if logger != nil {
				logger.Warn("native media-user-token fetch failed", "account", accountID, "force_refresh", force, "error", msg)
			}
		}
		f.token, f.err = slot.token, nil
	}
	p.mu.Unlock()
	close(f.done)
	return f.token, f.err
}

// readTest reads and validates NewReading's source; "" without one.
func (p *Provider) readTest(accountID string) (string, error) {
	if p.read == nil {
		return "", nil
	}
	raw, err := p.read(accountID)
	if err != nil || raw == "" {
		return "", err
	}
	return Validate(raw)
}

// noteErr logs a token error when it differs from the last one, so a bad value
// does not repeat on every download; nil forgets the last one.
func (p *Provider) noteErr(err error) {
	if p == nil {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	p.errMu.Lock()
	repeat := msg == p.lastErr
	p.lastErr = msg
	p.errMu.Unlock()
	if msg != "" && !repeat {
		slog.Default().Warn("the native media-user-token is unusable", "component", "usertoken", "error", msg)
	}
}

// Validate trims surrounding whitespace and checks what is left looks like a
// media-user-token via ampapi.ValidateMediaUserToken.
func Validate(raw string) (string, error) {
	if err := ampapi.ValidateMediaUserToken(raw); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return strings.TrimSpace(raw), nil
}
