package usertoken

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/wrapper"
)

func TestPassCoalescesRejectionAndPinsLogin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		defer p.Close()
		var forced atomic.Int32
		p.UseNative(NativeSource{Fetch: func(_ context.Context, id string, force bool) (wrapper.TokenReply, error) {
			if id != "jp" {
				t.Errorf("wrong login %q", id)
			}
			if force {
				forced.Add(1)
				return wrapper.TokenReply{MusicToken: nativeTok2}, nil
			}
			return wrapper.TokenReply{MusicToken: nativeTok1}, nil
		}})
		account := Account{ID: "jp", Active: true, Region: "jp"}
		p.SetAccounts([]Account{account})
		pass := p.BeginPass(t.Context(), "jp")
		if pass == nil {
			t.Fatal("missing initial credential")
		}
		ctx, cancel := pass.Bind(t.Context())
		defer cancel()
		account.Position = 1
		p.SetAccounts([]Account{{ID: "us", Active: true, Region: "us"}, account})
		if !pass.Current() || BoundPass(ctx, nativeTok2) != nil {
			t.Fatal("unrelated account change retargeted a pass")
		}
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				next, err := pass.Refresh(ctx, nativeTok1)
				if err != nil || next != nativeTok2 {
					t.Errorf("renewal failed: %v", err)
				}
			})
		}
		group.Wait()
		if next, err := pass.Refresh(ctx, nativeTok2); err != nil || next != "" || forced.Load() != 1 {
			t.Fatalf("second refusal replayed; forced=%d err=%v", forced.Load(), err)
		}
		p.RefreshSoon()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
			t.Fatal("login change did not cancel pass")
		}
		if _, err := pass.Refresh(ctx, nativeTok1); !errors.Is(err, context.Canceled) || pass.Reject() {
			t.Fatal("old pass accepted after relogin")
		}
	})
}

func TestManualPassNeverFallsThroughToAnotherIdentity(t *testing.T) {
	t.Parallel()
	p := NewReading(func(string) (string, error) { t.Error("used a different source"); return nativeTok2, nil })
	if err := p.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual(implicitID, nativeTok1, ManualOverride); err != nil {
		t.Fatal(err)
	}
	pass := p.BeginPass(t.Context(), "a")
	if pass == nil {
		t.Fatal("missing manual credential")
	}
	ctx, release := pass.Bind(t.Context())
	defer release()
	if next, err := pass.Refresh(ctx, nativeTok1); err != nil || next != "" {
		t.Fatal("manual credential was replaced automatically")
	}
	if m, ok := p.ManualFor("a"); !ok || !m.Rejected {
		t.Fatal("manual refusal not recorded")
	}
	if _, err := p.SetManual(implicitID, nativeTok1, ManualOverride); err != nil {
		t.Fatal(err)
	}
	if pass.Current() || pass.Reject() {
		t.Fatal("new credential on same account accepted stale refusal")
	}
	if m, _ := p.ManualFor("a"); m.Rejected {
		t.Fatal("new manual rejected")
	}
}

func TestPassCancellationAbandonsRenewalWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		p := New()
		defer p.Close()
		p.UseNative(NativeSource{Fetch: func(ctx context.Context, _ string, force bool) (wrapper.TokenReply, error) {
			if force {
				close(started)
				<-ctx.Done()
				return wrapper.TokenReply{}, ctx.Err()
			}
			return wrapper.TokenReply{MusicToken: nativeTok1}, nil
		}})
		pass := p.BeginPass(t.Context(), "a")
		ctx, release := pass.Bind(t.Context())
		done := make(chan error, 1)
		go func() { _, err := pass.Refresh(ctx, nativeTok1); done <- err }()
		<-started
		release()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("blocked on detached renewal")
		}
	})
}
