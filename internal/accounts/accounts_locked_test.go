package accounts

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"amdl/internal/config"
	"amdl/internal/db/dbtest"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

type lockedListerWrapper struct {
	*fakeWrapper
	lockedIDs []string
}

func (w *lockedListerWrapper) LockedAccountIDs() []string { return w.lockedIDs }

func TestLockedAccountsSeparateFromNeedsLoginAndExcludedFromTokens(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	w := &fakeWrapper{
		status: manager(
			wrapper.Instance{ID: "jp-locked", Name: "locked@example.com", Region: "", Ready: false, Locked: true, NeedsLogin: false},
			wrapper.Instance{ID: "us-ready", Name: "ready@example.com", Region: "us", Ready: true},
		),
	}
	store := dbtest.Open(t)
	tokens := usertoken.New()
	var minted []string
	tokens.UseNative(usertoken.NativeSource{
		Fetch: func(_ context.Context, id string, _ bool) (wrapper.TokenReply, error) {
			minted = append(minted, id)
			return wrapper.TokenReply{MusicToken: "MUT_" + id, Region: "us"}, nil
		},
	})
	svc := New(store, w, tokens, config.Default, slog.Default())

	var alerts []Alert
	svc.OnAlert(func(a Alert) { alerts = append(alerts, a) })

	if err := svc.Discover(ctx); err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(alerts) != 0 {
		t.Fatalf("locked account emitted unexpected alerts: %+v", alerts)
	}

	list, err := svc.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List len = %d, want 2", len(list))
	}

	var foundLocked bool
	for _, a := range list {
		if a.ID == "jp-locked" {
			foundLocked = true
			if !a.Locked || a.NeedsLogin || a.DeviceLimitReached {
				t.Fatalf("locked account flags = %+v, want Locked=true NeedsLogin=false DeviceLimitReached=false", a)
			}
		}
	}
	if !foundLocked {
		t.Fatal("jp-locked missing from List()")
	}

	// Token provider must never attempt to mint a token OR serve manual tokens
	// (override or fallback) for the locked account while still serving unlocked ones.
	if err := tokens.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := tokens.SetManual("jp-locked", strings.Repeat("M", 64), usertoken.ManualOverride); err != nil {
		t.Fatal(err)
	}
	if tok := tokens.AccountContext(ctx, config.Default(), "jp-locked"); tok.Value != "" {
		t.Fatalf("locked account unexpectedly returned token (override) %+v", tok)
	}
	if _, err := tokens.SetManual("jp-locked", strings.Repeat("F", 64), usertoken.ManualFallback); err != nil {
		t.Fatal(err)
	}
	if tok := tokens.AccountContext(ctx, config.Default(), "jp-locked"); tok.Value != "" {
		t.Fatalf("locked account unexpectedly returned token (fallback) %+v", tok)
	}
	if len(minted) != 0 {
		t.Fatalf("usertoken.Provider attempted to mint token for locked account: %v", minted)
	}
	if !tokens.Serves("us") {
		t.Fatal("usertoken.Provider should still serve unlocked storefront us")
	}
	if len(w.orders) == 0 || len(w.orders[len(w.orders)-1]) != 1 || w.orders[len(w.orders)-1][0] != "us-ready" {
		t.Fatalf("SetAccountOrder included locked account: %v", w.orders)
	}

	// On restart with an existing SQLite DB, Load() must seed locked IDs
	// synchronously from LockedAccountIDs() BEFORE any Discover() runs.
	tokensBoot := usertoken.New()
	if err := tokensBoot.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := tokensBoot.SetManual("jp-locked", strings.Repeat("B", 64), usertoken.ManualOverride); err != nil {
		t.Fatal(err)
	}
	bootMinted := 0
	tokensBoot.UseNative(usertoken.NativeSource{
		Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			bootMinted++
			return wrapper.TokenReply{MusicToken: "MUT_SHOULD_NOT_MINT", Region: "jp"}, nil
		},
	})
	bootSvc := New(store, &lockedListerWrapper{fakeWrapper: w, lockedIDs: []string{"jp-locked"}}, tokensBoot, config.Default, slog.Default())
	if err := bootSvc.Load(ctx); err != nil {
		t.Fatalf("Load(startup): %v", err)
	}
	bootList, err := bootSvc.List(ctx)
	if err != nil {
		t.Fatalf("List(before Discover): %v", err)
	}
	for _, a := range bootList {
		if a.ID == "jp-locked" && !a.Locked {
			t.Fatal("Load() did not synchronously mark jp-locked as Locked before first Discover")
		}
	}
	if tok := tokensBoot.AccountContext(ctx, config.Default(), "jp-locked"); tok.Value != "" || bootMinted != 0 {
		t.Fatalf("locked account served token before first Discover: tok=%+v minted=%d", tok, bootMinted)
	}

	// Even when the ONLY account is locked, usertoken.Provider must not mint for it.
	wOnlyLocked := &fakeWrapper{
		status: manager(
			wrapper.Instance{ID: "only-locked", Name: "only@example.com", Region: "", Ready: false, Locked: true},
		),
	}
	tokens2 := usertoken.New()
	minted2 := 0
	tokens2.UseNative(usertoken.NativeSource{
		Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			minted2++
			return wrapper.TokenReply{MusicToken: "MUT_SHOULD_NOT_HAPPEN", Region: "jp"}, nil
		},
	})
	svc2 := New(dbtest.Open(t), wOnlyLocked, tokens2, config.Default, slog.Default())
	if err := svc2.Discover(ctx); err != nil {
		t.Fatalf("Discover(only locked): %v", err)
	}
	if tok := tokens2.AccountContext(ctx, config.Default(), "only-locked"); tok.Value != "" || minted2 != 0 {
		t.Fatalf("only-locked attempted token mint: tok=%+v minted=%d", tok, minted2)
	}

	// Transition from locked -> unlocked must notify OnChange listeners.
	changes := 0
	svc.OnChange(func() { changes++ })
	w.status = manager(
		wrapper.Instance{ID: "jp-locked", Name: "locked@example.com", Region: "jp", Ready: true, Locked: false},
		wrapper.Instance{ID: "us-ready", Name: "ready@example.com", Region: "us", Ready: true},
	)
	if err := svc.Discover(ctx); err != nil {
		t.Fatalf("Discover(unlocked): %v", err)
	}
	if changes == 0 {
		t.Fatal("transition from locked to unlocked did not fire OnChange")
	}
	listAfter, _ := svc.List(ctx)
	for _, a := range listAfter {
		if a.ID == "jp-locked" && a.Locked {
			t.Fatal("jp-locked remained locked after unlock discovery")
		}
	}
}
