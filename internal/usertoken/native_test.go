package usertoken

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})

	p := New()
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
	time.Sleep(10 * time.Millisecond)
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
