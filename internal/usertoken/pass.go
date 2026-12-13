package usertoken

import (
	"context"
	"sync"
	"sync/atomic"
)

// A login spans token rotations, but never a change of account, storefront,
// or manual identity. Only accounts with a personal read need a lifetime.
type login struct {
	context.Context
	cancel context.CancelFunc
}

func identity(accounts []Account, id string) Account {
	for _, a := range accounts {
		if a.ID == id {
			a.Position = 0 // Changing the default does not retarget an active pass.
			return a
		}
	}
	return Account{}
}

func (p *Provider) endLoginLocked(id string) {
	if l, ok := p.logins[id]; ok {
		l.cancel()
		delete(p.logins, id)
	}
}

func (p *Provider) endAllLoginsLocked() {
	for id := range p.logins {
		p.endLoginLocked(id)
	}
}

func (p *Provider) manualChangedLocked(id string) {
	if id == implicitID {
		for other := range p.logins {
			if _, own := p.manual[other]; !own {
				p.endLoginLocked(other)
			}
		}
	}
	p.endLoginLocked(id)
}

// Pass pins the identity for a personal read. Parallel playlist readers share
// one renewal. An override or fallback must never renew into a different
// library, even if the native engine comes online during the scan.
type Pass struct {
	provider    *Provider
	login       login
	initial     Token
	value       string // guarded by provider.mu
	once        sync.Once
	renewed     string
	renewErr    error
	triedNative atomic.Bool
}

// BeginPass returns nil if no usable credential belongs to this login.
func (p *Provider) BeginPass(ctx context.Context, id string) *Pass {
	return p.beginPass(ctx, id, true)
}

// OptionalPass starts a cold lookup but does not delay a public read for it.
func (p *Provider) OptionalPass(ctx context.Context, id string) *Pass {
	return p.beginPass(ctx, id, false)
}

func (p *Provider) beginPass(ctx context.Context, id string, wait bool) *Pass {
	if p == nil || ctx.Err() != nil {
		return nil
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	if p.logins == nil {
		p.logins = make(map[string]login)
	}
	l, ok := p.logins[id]
	if !ok {
		l.Context, l.cancel = context.WithCancel(context.Background())
		p.logins[id] = l
	}
	p.mu.Unlock()
	initial := p.account(ctx, id, wait)
	if initial.Value == "" || l.Err() != nil || ctx.Err() != nil {
		return nil
	}
	return &Pass{provider: p, login: l, initial: initial, value: initial.Value}
}

// Initial is the key used by the library adapter to select this pass.
func (s *Pass) Initial() string { return s.initial.Value }

// Current checks the bound login, including after an in-flight SDK call.
func (s *Pass) Current() bool { return s.login.Err() == nil }

// LoginContext ends with the login, independently of individual requests.
// It carries no credentials and can bound bookkeeping after a pass times out.
func (s *Pass) LoginContext() context.Context { return s.login.Context }

func (s *Pass) Value() string {
	s.provider.mu.Lock()
	defer s.provider.mu.Unlock()
	return s.value
}

type passKey struct{}

// Bind once, on the scan's lifetime (which may outlive its triggering HTTP
// request). Callers install renewal only at the operation that sent the
// token. A shared storefront lookup must never inherit one waiter's hook.
func (s *Pass) Bind(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.login.Context, cancel)
	if !s.Current() {
		cancel()
	}
	bound := context.WithValue(ctx, passKey{}, s)
	return bound, func() { stop(); cancel() }
}

func (s *Pass) renewWithContext(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.once.Do(func() { s.renewed, s.renewErr = s.renew(ctx) })
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return s.renewed, s.renewErr
}

// TriedNativeRefresh reports whether AMP has already asked this login for a
// replacement. A refusal at this point must not restart the same operation.
func (s *Pass) TriedNativeRefresh() bool { return s.triedNative.Load() }

func (s *Pass) renew(ctx context.Context) (string, error) {
	if !s.Reject() || s.initial.Source != SourceWrapper {
		return "", ctx.Err()
	}
	s.triedNative.Store(true)
	next, err := s.provider.wrapper(ctx, s.initial.Account, true)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil || next == "" || next == s.Initial() {
		s.provider.noteErr(err)
		// Keep AMP's original refusal when renewal is unavailable.
		return "", nil
	}
	s.provider.mu.Lock()
	defer s.provider.mu.Unlock()
	if !s.Current() {
		return "", context.Canceled
	}
	s.value = next
	return next, nil
}

// BoundPass never attaches a personal identity to an unrelated request.
func BoundPass(ctx context.Context, token string) *Pass {
	if s, ok := ctx.Value(passKey{}).(*Pass); ok && token == s.Initial() {
		return s
	}
	return nil
}

// Refresh does not retry a second refused credential.
func (s *Pass) Refresh(ctx context.Context, sent string) (string, error) {
	if !s.Current() {
		return "", context.Canceled
	}
	if sent != s.Initial() {
		return "", nil
	}
	return s.renewWithContext(ctx)
}

// Reject records a definitive refusal only while this login is current.
func (s *Pass) Reject() bool {
	s.provider.mu.Lock()
	defer s.provider.mu.Unlock()
	if !s.Current() {
		return false
	}
	s.provider.rejectLocked(s.value)
	return true
}
