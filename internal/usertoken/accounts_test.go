package usertoken

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/internal/wrapper"
)

type nativeCall struct {
	instance     string
	forceRefresh bool
}

// instanceNative answers native token reads per instance: tokens[id], or
// ErrNoToken when absent.
type instanceNative struct {
	mu     sync.Mutex
	tokens map[string]string
	calls  []nativeCall
	err    error
}

func (w *instanceNative) fetch(_ context.Context, instance string, forceRefresh bool) (wrapper.TokenReply, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, nativeCall{instance: instance, forceRefresh: forceRefresh})
	if w.err != nil {
		return wrapper.TokenReply{}, w.err
	}
	tok, ok := w.tokens[instance]
	if !ok {
		return wrapper.TokenReply{}, wrapper.ErrNoToken
	}
	return wrapper.TokenReply{MusicToken: tok, NextRefreshAt: time.Now().Add(time.Hour).Unix()}, nil
}

func (w *instanceNative) askedFor(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.calls {
		if c.instance == id {
			return true
		}
	}
	return false
}

var (
	usTok = strings.Repeat("U", 200)
	jpTok = strings.Repeat("J", 200)
)

func accountsProvider(w *instanceNative) *Provider {
	p := New()
	p.UseNative(NativeSource{Fetch: w.fetch, Logger: slog.New(slog.DiscardHandler)})
	return p
}

// Each active account reads directly from the native engine by instance id,
// and TokenFor picks the account of the storefront, else the default.
func TestTokenPerAccountAndByStorefront(t *testing.T) {
	t.Parallel()
	w := &instanceNative{tokens: map[string]string{"us-id": usTok, "jp-id": jpTok}}
	p := accountsProvider(w)
	p.SetAccounts([]Account{
		{ID: "jp-id", Region: "JP", Position: 1, Active: true},
		{ID: "us-id", Region: "us", Position: 0, Active: true},
		{ID: "gone", Region: "kr", Position: 2, Active: false},
	})
	cfg := cfg0()
	if p.Account(cfg, "us-id").Value != usTok || p.Account(cfg, "jp-id").Value != jpTok {
		t.Fatal("the accounts' tokens were not fetched")
	}
	if w.askedFor("") || w.askedFor("gone") {
		t.Fatalf("asked for %v; want only the active instances", w.calls)
	}
	if got := p.TokenFor(cfg, "jp"); got.Value != jpTok || got.Account != "jp-id" {
		t.Fatalf("TokenFor(jp) = %s from %q", got.Source, got.Account)
	}
	if got := p.TokenFor(cfg, "kr"); got.Value != usTok || got.Account != "us-id" {
		t.Fatalf("TokenFor(kr), served by no active account, = %s from %q, want the default's", got.Source, got.Account)
	}
	if got := p.Token(cfg); got.Account != "us-id" || got.Value != usTok {
		t.Fatalf("Token = %q", got.Account)
	}
	if !p.Serves("JP") || p.Serves("kr") || p.DefaultRegion() != "us" {
		t.Fatalf("Serves(JP)=%v Serves(kr)=%v DefaultRegion=%q", p.Serves("JP"), p.Serves("kr"), p.DefaultRegion())
	}
	// An inactive account stops serving and is never queried.
	if got := p.Account(cfg, "gone"); got.Value != "" {
		t.Fatalf("an inactive account returned %s", got.Source)
	}
}

// Two accounts of one region: the lower position's token is used.
func TestSameRegionLowerPositionWins(t *testing.T) {
	t.Parallel()
	w := &instanceNative{tokens: map[string]string{"a": usTok, "b": jpTok}}
	p := accountsProvider(w)
	p.SetAccounts([]Account{{ID: "b", Region: "us", Position: 1, Active: true}, {ID: "a", Region: "us", Position: 0, Active: true}})
	cfg := cfg0()
	if got := p.TokenFor(cfg, "us"); got.Account != "a" || got.Value != usTok {
		t.Fatalf("TokenFor(us) = %q, want a", got.Account)
	}
	p.SetAccounts([]Account{{ID: "b", Region: "us", Position: 0, Active: true}, {ID: "a", Region: "us", Position: 1, Active: true}})
	if got := p.TokenFor(cfg, "us"); got.Account != "b" {
		t.Fatalf("after the move TokenFor(us) = %q, want b", got.Account)
	}
}

// Before any account is known the implicit account queries instance "";
// once instances are known SetAccounts switches to them immediately.
func TestImplicitAccountUntilAccountsAreKnown(t *testing.T) {
	t.Parallel()
	w := &instanceNative{tokens: map[string]string{"": usTok, "jp-id": jpTok}}
	p := accountsProvider(w)
	cfg := cfg0()
	if p.Token(cfg).Value != usTok {
		t.Fatal("no implicit token")
	}
	if p.DefaultAccount() != implicitID {
		t.Fatalf("default = %q", p.DefaultAccount())
	}
	p.SetAccounts([]Account{{ID: "jp-id", Region: "jp", Active: true}})
	if p.Token(cfg).Value != jpTok {
		t.Fatal("no jp token after SetAccounts")
	}
	if p.DefaultAccount() != "jp-id" {
		t.Fatalf("default after SetAccounts = %q", p.DefaultAccount())
	}
}

func TestDefaultAccountAndRegionSkipInactive(t *testing.T) {
	t.Parallel()
	w := &instanceNative{tokens: map[string]string{"cn-id": usTok, "jp-id": jpTok}}
	p := accountsProvider(w)
	cfg := cfg0()

	p.SetAccounts([]Account{
		{ID: "cn-id", Region: "cn", Position: 0, Active: false},
		{ID: "jp-id", Region: "jp", Position: 1, Active: true},
	})
	if got := p.DefaultAccount(); got != "jp-id" {
		t.Fatalf("DefaultAccount = %q, want jp-id", got)
	}
	if got := p.DefaultRegion(); got != "jp" {
		t.Fatalf("DefaultRegion = %q, want jp", got)
	}
	if got := p.Token(cfg); got.Account != "jp-id" || got.Value != jpTok {
		t.Fatalf("Token = %+v, want jp-id", got)
	}

	// When every account is inactive, DefaultRegion is empty and no native token is served.
	p.SetAccounts([]Account{
		{ID: "cn-id", Region: "cn", Position: 0, Active: false},
		{ID: "jp-id", Region: "jp", Position: 1, Active: false},
	})
	if got := p.DefaultRegion(); got != "" {
		t.Fatalf("DefaultRegion with all inactive = %q, want empty", got)
	}
	if got := p.Token(cfg); got.Value != "" {
		t.Fatalf("Token with all inactive = %+v, want empty", got)
	}
}

func TestServedRegionsOrdersActiveAccountsThenRemoteSorted(t *testing.T) {
	t.Parallel()
	p := New()
	p.SetAccounts([]Account{
		{ID: "jp-2", Region: "jp", Position: 3, Active: true},
		{ID: "disabled", Region: "kr", Position: 1, Active: true, Disabled: true},
		{ID: "cn-default", Region: "CN", Position: 0, Active: true},
		{ID: "jp-1", Region: "jp", Position: 2, Active: true},
		{ID: "inactive", Region: "au", Position: 4, Active: false},
	})
	p.SetExtraRegions([]string{"tw", "gb", "jp", " ", "CN"})

	got := p.ServedRegions()
	want := []string{"cn", "jp", "gb", "tw"}
	if !slices.Equal(got, want) {
		t.Fatalf("ServedRegions() = %v, want %v", got, want)
	}
}

// Forget drops a deleted account's in-memory token, manual token, and any
// legacy wrapper-era disk copy.
func TestForgetDropsAccountStateAndLegacyCopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := &instanceNative{tokens: map[string]string{"jp-id": jpTok}}
	p := accountsProvider(w)
	if err := p.LoadManual(dir); err != nil {
		t.Fatal(err)
	}
	p.SetAccounts([]Account{{ID: "jp-id", Region: "jp", Active: true}})
	if p.Account(cfg0(), "jp-id").Value != jpTok {
		t.Fatal("jp-id token was not fetched")
	}
	// Native mode writes no duplicate account-*.json copy to disk.
	legacyPath := filepath.Join(dir, "account-jp-id.json")
	if _, err := os.Stat(legacyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("native mode unexpectedly wrote duplicate disk copy: %v", err)
	}
	// Plant a legacy pre-fusion file and verify Forget cleans it up too.
	if err := os.WriteFile(legacyPath, []byte(`{"music_token":"legacy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual("jp-id", usTok, ManualFallback); err != nil {
		t.Fatal(err)
	}
	delete(w.tokens, "jp-id")
	if err := p.Forget("jp-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy copy still there: %v", err)
	}
	if _, ok := p.ManualFor("jp-id"); ok {
		t.Fatal("manual token survived Forget")
	}
	if got := p.Account(cfg0(), "jp-id"); got.Value != "" {
		t.Fatal("a forgotten account still has a token")
	}
}
