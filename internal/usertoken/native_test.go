package usertoken

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/wrapper"
)

var (
	nativeTok1 = strings.Repeat("A", 200)
	nativeTok2 = strings.Repeat("B", 200)
)

func TestNativeCachingExpiryAndNoteRejectedForceRefresh(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	var mu sync.Mutex
	var calls []nativeCall
	currentTok := nativeTok1
	nextExp := now.Add(time.Hour)

	p := New()
	p.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	p.UseNative(NativeSource{
		Fetch: func(_ context.Context, instance string, forceRefresh bool) (wrapper.TokenReply, error) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, nativeCall{instance: instance, forceRefresh: forceRefresh})
			if forceRefresh {
				currentTok = nativeTok2
			}
			return wrapper.TokenReply{
				Region:        "cn",
				MusicToken:    currentTok,
				RefreshedAt:   now.Unix(),
				NextRefreshAt: nextExp.Unix(),
			}, nil
		},
		Logger: slog.New(slog.DiscardHandler),
	})
	p.SetAccounts([]Account{{ID: "cn-id", Region: "cn", Active: true}})

	// First read fetches once and caches until NextRefreshAt.
	if got := p.Account(cfg0(), "cn-id"); got != (Token{Value: nativeTok1, Source: SourceWrapper, Account: "cn-id"}) {
		t.Fatalf("first read = %+v", got)
	}
	if got := p.Account(cfg0(), "cn-id"); got.Value != nativeTok1 {
		t.Fatalf("cached read = %+v", got)
	}
	if len(calls) != 1 || calls[0].forceRefresh {
		t.Fatalf("calls = %+v, want 1 non-forced call", calls)
	}

	// NoteRejected triggers immediate forceRefresh=true on the very next read.
	p.NoteRejected(nativeTok1)
	if got := p.Account(cfg0(), "cn-id"); got.Value != nativeTok2 {
		t.Fatalf("after NoteRejected = %+v, want fresh token", got)
	}
	if len(calls) != 2 || !calls[1].forceRefresh {
		t.Fatalf("calls after NoteRejected = %+v, want 2nd call forceRefresh=true", calls)
	}

	// Advancing past NextRefreshAt triggers a non-forced refresh.
	mu.Lock()
	now = nextExp.Add(time.Second)
	nextExp = now.Add(time.Hour)
	mu.Unlock()
	if got := p.Account(cfg0(), "cn-id"); got.Value != nativeTok2 {
		t.Fatalf("after expiry = %+v", got)
	}
	p.workers.Wait()
	if len(calls) != 3 || calls[2].forceRefresh {
		t.Fatalf("calls after expiry = %+v, want 3rd call forceRefresh=false", calls)
	}
}

func TestNativeRefreshSoonAndLogoutClearsCache(t *testing.T) {
	t.Parallel()
	w := &instanceNative{tokens: map[string]string{"us-id": nativeTok1}}
	p := accountsProvider(w)
	p.SetAccounts([]Account{{ID: "us-id", Region: "us", Active: true}})

	if got := p.Account(cfg0(), "us-id"); got.Value != nativeTok1 {
		t.Fatalf("initial = %+v", got)
	}
	// Simulate logout in native engine + RefreshSoon notification.
	w.mu.Lock()
	delete(w.tokens, "us-id")
	w.mu.Unlock()
	p.RefreshSoon()

	if got := p.Account(cfg0(), "us-id"); got.Value != "" || got.Source != SourceNone {
		t.Fatalf("after logout + RefreshSoon = %+v, want empty", got)
	}

	// Simulate login again + RefreshSoon breaks the ErrNoToken cooldown immediately.
	w.mu.Lock()
	w.tokens["us-id"] = nativeTok2
	w.mu.Unlock()
	p.RefreshSoon()

	if got := p.Account(cfg0(), "us-id"); got.Value != nativeTok2 {
		t.Fatalf("after re-login + RefreshSoon = %+v, want new token", got)
	}
}

func TestNativeSingleflightDeduplicatesConcurrentFetches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()

		p := New()
		defer p.Close()
		p.UseNative(NativeSource{
			Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
				calls.Add(1)
				select {
				case started <- struct{}{}:
				default:
				}
				<-release
				return wrapper.TokenReply{MusicToken: nativeTok1, NextRefreshAt: time.Now().Add(time.Hour).Unix()}, nil
			},
			Logger: slog.New(slog.DiscardHandler),
		})
		p.SetAccounts([]Account{{ID: "us-id", Region: "us", Active: true}})

		var wg sync.WaitGroup
		results := make([]Token, 8)
		for i := range 8 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx] = p.Account(cfg0(), "us-id")
			}(i)
		}
		<-started
		synctest.Wait()
		released = true
		close(release)
		wg.Wait()

		if calls.Load() != 1 {
			t.Fatalf("native fetch called %d times, want 1", calls.Load())
		}
		for i, got := range results {
			if got.Value != nativeTok1 || got.Source != SourceWrapper {
				t.Fatalf("caller %d got %+v", i, got)
			}
		}
	})
}

func TestNativeTransientErrorRespectsCooldownAndFallsBackToManual(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	var calls atomic.Int32
	p := New()
	p.now = func() time.Time { return now }
	if err := p.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual("us-id", nativeTok2, ManualFallback); err != nil {
		t.Fatal(err)
	}
	p.UseNative(NativeSource{
		Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			calls.Add(1)
			return wrapper.TokenReply{}, errors.New("apple store 503")
		},
		Logger: slog.New(slog.DiscardHandler),
	})
	p.SetAccounts([]Account{{ID: "us-id", Region: "us", Active: true}})

	// First call fails transiently -> falls back to manual token and starts cooldown.
	if got := p.Account(cfg0(), "us-id"); got.Value != nativeTok2 || got.Source != SourceManual {
		t.Fatalf("first read = %+v, want manual fallback", got)
	}
	// Second immediate read hits cooldown without calling Fetch again.
	if got := p.Account(cfg0(), "us-id"); got.Value != nativeTok2 || got.Source != SourceManual {
		t.Fatalf("cooldown read = %+v, want manual fallback", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls during cooldown = %d, want 1", calls.Load())
	}
}

func TestNativeSoftExpiryReturnsBeforeRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		calls := 0
		p.UseNative(NativeSource{Fetch: func(ctx context.Context, id string, force bool) (wrapper.TokenReply, error) {
			calls++
			if calls > 1 {
				<-ctx.Done()
				return wrapper.TokenReply{}, ctx.Err()
			}
			return wrapper.TokenReply{MusicToken: nativeTok1, NextRefreshAt: time.Now().Add(time.Hour).Unix()}, nil
		}, Logger: slog.New(slog.DiscardHandler)})
		_ = p.Account(cfg0(), "A")
		time.Sleep(time.Hour)
		results := make(chan Token, 8)
		for range cap(results) {
			go func() { results <- p.Account(cfg0(), "A") }()
		}
		synctest.Wait()
		if len(results) != cap(results) || calls != 2 {
			t.Errorf("early returns %d, refreshes %d", len(results), calls-1)
		}
		for range cap(results) {
			if (<-results).Value != nativeTok1 {
				t.Fatal("missing usable token")
			}
		}
		time.Sleep(nativeFetchTimeout + time.Second)
		if p.Account(cfg0(), "A").Value != nativeTok1 || calls != 2 {
			t.Fatal("temporary failure broke cooldown")
		}
		time.Sleep(time.Hour)
		if p.Account(cfg0(), "A").Value != "" {
			t.Fatal("returned stale value after hard limit")
		}
	})
}

func TestNativeRejectedValueNeverServedDuringCooldown(t *testing.T) {
	t.Parallel()
	for _, replacement := range []string{"bad", nativeTok1} {
		p := New()
		calls := 0
		p.UseNative(NativeSource{Fetch: func(ctx context.Context, id string, force bool) (wrapper.TokenReply, error) {
			calls++
			if force {
				return wrapper.TokenReply{MusicToken: replacement}, nil
			}
			return wrapper.TokenReply{MusicToken: nativeTok1}, nil
		}})
		p.NoteRejected(p.Account(cfg0(), "A").Value)
		for range 2 {
			if p.Account(cfg0(), "A").Value != "" {
				t.Error("rejected token reused")
			}
		}
		if calls != 2 {
			t.Errorf("calls=%d", calls)
		}
	}
}

func TestNativeLogoutDiscardsOldValueAndLateFetch(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{wrapper.ErrSessionExpired, wrapper.ErrReauthRequired, wrapper.ErrNoToken, wrapper.ErrUnauthorized} {
		p := New()
		n := 0
		p.UseNative(NativeSource{Fetch: func(context.Context, string, bool) (wrapper.TokenReply, error) {
			n++
			if n > 1 {
				return wrapper.TokenReply{}, failure
			}
			return wrapper.TokenReply{MusicToken: nativeTok1}, nil
		}})
		_ = p.Account(cfg0(), "A")
		p.RefreshSoon()
		if p.Account(cfg0(), "A").Value != "" {
			t.Errorf("kept stale token after %v", failure)
		}
	}
}

func TestNativeRejectionRacingOrdinaryRefresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		defer p.Close()
		calls := 0
		release := make(chan struct{})
		p.UseNative(NativeSource{Fetch: func(ctx context.Context, id string, force bool) (wrapper.TokenReply, error) {
			calls++
			if calls == 2 {
				<-release
			}
			if force {
				return wrapper.TokenReply{MusicToken: nativeTok2}, nil
			}
			return wrapper.TokenReply{MusicToken: nativeTok1}, nil
		}})
		_ = p.Account(cfg0(), "A")
		time.Sleep(time.Hour)
		if p.Account(cfg0(), "A").Value != nativeTok1 {
			t.Fatal("expected a soft hit")
		}
		synctest.Wait()
		p.NoteRejected(nativeTok1)
		close(release)
		if p.Account(cfg0(), "A").Value != nativeTok2 || calls != 3 {
			t.Fatalf("failed to replace rejected value, calls=%d", calls)
		}
		p.NoteRejected(nativeTok1)
		if p.Account(cfg0(), "A").Value != nativeTok2 || calls != 3 {
			t.Fatal("late rejection evicted fresh value")
		}
	})
}

func TestNativeDetachedWaitAndAccountRetirement(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := New()
		p.SetAccounts([]Account{{ID: "A", Active: true}})
		calls := 0
		p.UseNative(NativeSource{Fetch: func(ctx context.Context, id string, force bool) (wrapper.TokenReply, error) {
			calls++
			if calls == 1 {
				<-ctx.Done()
				return wrapper.TokenReply{MusicToken: nativeTok1}, nil
			}
			return wrapper.TokenReply{MusicToken: nativeTok2}, nil
		}})
		ctx, cancel := context.WithCancel(t.Context())
		early, other := make(chan Token, 1), make(chan Token, 1)
		go func() { early <- p.AccountContext(ctx, cfg0(), "A") }()
		go func() { other <- p.Account(cfg0(), "A") }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if len(early) != 1 || (<-early).Value != "" || len(other) != 0 || calls != 1 {
			t.Fatal("cancellation leaked across readers")
		}
		p.RefreshSoon()
		if p.Account(cfg0(), "A").Value != nativeTok2 || (<-other).Value != "" {
			t.Fatal("account replacement leaked a retired token")
		}
		p.SetAccounts(nil)
		p.Close()
		if p.Account(cfg0(), "A").Value != "" || calls != 2 {
			t.Fatal("closed provider started another lookup")
		}
	})
}

func TestNativeRestoredLoginHonorsFixedRefreshWindow(t *testing.T) {
	t.Parallel()
	for _, hours := range []int{13, 25} {
		synctest.Test(t, func(t *testing.T) {
			p := New()
			defer p.Close()
			calls := 0
			p.UseNative(NativeSource{Fetch: func(ctx context.Context, id string, force bool) (wrapper.TokenReply, error) {
				calls++
				if force {
					return wrapper.TokenReply{MusicToken: nativeTok2, RefreshedAt: time.Now().Unix()}, nil
				}
				return wrapper.TokenReply{MusicToken: nativeTok1, RefreshedAt: time.Now().Add(-time.Duration(hours) * time.Hour).Unix(), NextRefreshAt: time.Now().Add(12 * time.Hour).Unix()}, nil
			}})
			got := p.Account(cfg0(), "A")
			if hours > 24 && got.Value == nativeTok1 {
				t.Error("returned a hard-expired restored token")
			}
			synctest.Wait()
			if p.Account(cfg0(), "A").Value != nativeTok2 || calls != 2 {
				t.Errorf("age %d hours, calls %d", hours, calls)
			}
		})
	}
}
