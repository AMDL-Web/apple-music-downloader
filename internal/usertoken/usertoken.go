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
	"slices"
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
	// Disabled is the account master switch. Unlike a temporarily missing
	// native login, a disabled account cannot supply a manual credential.
	Disabled bool
}

// NativeSource supplies an account's media-user-token directly from the
// in-process native Apple Music engine (amcore.Manager.MediaUserToken).
type NativeSource struct {
	Fetch  func(ctx context.Context, instance string, forceRefresh bool) (wrapper.TokenReply, error)
	Logger *slog.Logger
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
	logins       map[string]login
	closed       bool
	workers      sync.WaitGroup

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
		a.Active = a.Active && !a.Disabled
		sorted = append(sorted, a)
		if a.Active {
			active[a.ID] = true
		}
	}
	sortAccounts(sorted)
	p.mu.Lock()
	defer p.mu.Unlock()
	if identity(p.accounts, implicitID).Disabled != identity(sorted, implicitID).Disabled {
		p.manualChangedLocked(implicitID)
	}
	for id := range p.logins {
		if identity(p.accounts, id) != identity(sorted, id) {
			p.endLoginLocked(id)
		}
	}
	for id := range p.slots {
		if !active[id] || identity(p.accounts, id) != identity(sorted, id) {
			p.dropLocked(id)
		}
	}
	p.accounts = sorted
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

// RefreshAccount retires just the login that changed. A standalone wrapper
// uses the implicit slot until its first complete account listing.
func (p *Provider) RefreshAccount(id string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endLoginLocked(id)
	p.dropLocked(id)
	if len(p.accounts) == 0 || len(p.accounts) == 1 && p.accounts[0].ID == implicitID {
		p.endLoginLocked(implicitID)
		p.dropLocked(implicitID)
	}
}

// WarmAccount triggers a non-blocking native media-user-token lookup for an
// active account whose in-memory slot is cold (such as right after re-enabling
// an account), so subsequent account snapshots retain media_user_token without
// requiring a manual sync.
func (p *Provider) WarmAccount(id string) {
	p.WarmAccountNotify(id, nil)
}

// WarmAccountNotify starts a non-blocking native media-user-token lookup for an
// active account and invokes onReady once a token becomes available while the
// account is still active and enabled. If the account is disabled before the
// lookup completes, onReady is never called.
func (p *Provider) WarmAccountNotify(id string, onReady func()) {
	if p == nil {
		return
	}
	tok, err := p.fetchNative(context.Background(), id, false)
	if err == nil && tok != "" {
		if onReady != nil {
			onReady()
		}
		return
	}
	if onReady == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	s := p.slots[id]
	if s == nil || s.flight == nil {
		p.mu.Unlock()
		return
	}
	done := s.flight.done
	p.workers.Go(func() {
		<-done
		p.mu.Lock()
		ready := !p.closed && p.slots[id] == s && s.token != "" && p.clock().Before(s.hardExpiry)
		_, active := p.activeInstanceLocked(id)
		p.mu.Unlock()
		if ready && active {
			onReady()
		}
	})
	p.mu.Unlock()
}

// RefreshSoon starts new login generations after a global reconfiguration.
func (p *Provider) RefreshSoon() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.endAllLoginsLocked()
	for id := range p.slots {
		p.dropLocked(id)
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
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rejectLocked(value)
}

func (p *Provider) rejectLocked(value string) {
	want := sha256.Sum256([]byte(value))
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
			slot.rejected = want
			slot.token = ""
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
	p.endLoginLocked(accountID)
	p.dropLocked(accountID)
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

// ServedRegions returns the distinct storefronts currently served by active
// local accounts (in position order, default first) followed by any extra
// storefronts served by an active remote wrapper (sorted alphabetically).
func (p *Provider) ServedRegions() []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	seen := make(map[string]bool, len(p.accounts)+len(p.extraRegions))
	for _, a := range p.accounts {
		if !a.Active || a.Region == "" || seen[a.Region] {
			continue
		}
		seen[a.Region] = true
		out = append(out, a.Region)
	}
	if len(p.extraRegions) > 0 {
		extra := make([]string, 0, len(p.extraRegions))
		for r := range p.extraRegions {
			if r == "" || seen[r] {
				continue
			}
			extra = append(extra, r)
		}
		slices.Sort(extra)
		out = append(out, extra...)
	}
	return out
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
// optional library artwork without blocking on a cold native exchange.
// Catalog metadata and tracks are public.
func (p *Provider) PlaylistCoverToken(ctx context.Context, storefront, id string) string {
	return p.playlistCoverToken(ctx, storefront, id, false)
}

// PlaylistCoverTokenWait consults the account for a shared playlist's custom
// library artwork and waits on a cold native lookup so persistent downloads and
// cover resets do not overwrite custom artwork with the public mosaic.
func (p *Provider) PlaylistCoverTokenWait(ctx context.Context, storefront, id string) string {
	return p.playlistCoverToken(ctx, storefront, id, true)
}

func (p *Provider) playlistCoverToken(ctx context.Context, storefront, id string, wait bool) string {
	if library.ClassifyPlaylistKind(library.Item{CatalogID: id}) != library.PlaylistShared {
		return ""
	}
	return p.account(ctx, p.AccountFor(storefront), wait).Value
}

// Account returns an account's effective token in the package comment's
// order (manual override, then native engine, then manual fallback), none when
// amdl has none for it.
func (p *Provider) Account(cfg config.Config, accountID string) Token {
	return p.AccountContext(context.Background(), cfg, accountID)
}

// AccountContext allows a request to abandon a cold lookup without
// canceling the shared exchange.
func (p *Provider) AccountContext(ctx context.Context, _ config.Config, accountID string) Token {
	return p.account(ctx, accountID, true)
}

func (p *Provider) account(ctx context.Context, accountID string, wait bool) Token {
	empty := Token{Account: accountID}
	if p == nil || ctx.Err() != nil {
		return empty
	}
	p.mu.Lock()
	if p.closed || identity(p.accounts, accountID).Disabled {
		p.mu.Unlock()
		return empty
	}
	given, hasGiven := p.manualLocked(accountID)
	p.mu.Unlock()
	if hasGiven && given.Mode == ManualOverride {
		if given.Rejected {
			return empty
		}
		return Token{Value: given.value, Source: SourceManual, Account: accountID}
	}
	v, err := p.wrapper(ctx, accountID, wait)
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return empty
	}
	p.noteErr(err)
	if err == nil && v != "" {
		return Token{Value: v, Source: SourceWrapper, Account: accountID}
	}
	if !wait && hasGiven && p.native != nil {
		// A pending native credential still takes precedence over a manual fallback.
		token, _ := p.Snapshot(accountID)
		return token
	}
	if hasGiven && !given.Rejected {
		return Token{Value: given.value, Source: SourceManual, Account: accountID}
	}
	return Token{Account: accountID}
}

// Wrapper returns an account's native engine token: "" with a nil error when
// there is none.
func (p *Provider) Wrapper(_ config.Config, accountID string) (string, error) {
	return p.wrapper(context.Background(), accountID, true)
}

func (p *Provider) wrapper(ctx context.Context, accountID string, wait bool) (string, error) {
	if p == nil {
		return "", nil
	}
	if v, err := p.fetchNative(ctx, accountID, wait); err != nil || v != "" {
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

// Snapshot returns the effective token if its source can be determined from
// local state. It never starts a lookup. A cold active account is unknown.
func (p *Provider) Snapshot(id string) (Token, bool) {
	empty := Token{Account: id}
	if p == nil {
		return empty, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || identity(p.accounts, id).Disabled {
		return empty, true
	}
	entry, manual := p.manualLocked(id)
	if manual && entry.Mode == ManualOverride {
		if entry.Rejected {
			return empty, true
		}
		return Token{Account: id, Value: entry.value, Source: SourceManual}, true
	}
	if _, active := p.activeInstanceLocked(id); active && (p.native != nil || p.read != nil) {
		slot := p.slots[id]
		now := p.clock()
		if slot != nil && slot.token != "" && now.Before(slot.hardExpiry) {
			return Token{Account: id, Value: slot.token, Source: SourceWrapper}, true
		}
		if slot == nil || !now.Before(slot.retryAfter) {
			return empty, false
		}
	}
	if manual && !entry.Rejected {
		return Token{Account: id, Value: entry.value, Source: SourceManual}, true
	}
	return empty, true
}
