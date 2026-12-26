package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestBrowserOnlineProbeBeforeSSEReconnectRefreshesStaleConfig(t *testing.T) {
	t.Parallel()

	var (
		mu             sync.Mutex
		workers        = 2
		configCalls    int
		streamNum      atomic.Int32
		firstStream    = make(chan struct{})
		closeFirstSSE  = make(chan struct{})
		allowSecondSSE = make(chan struct{})
		secondSSEOpen  = make(chan struct{})
		closeOnce1     sync.Once
		closeOnce2     sync.Once
	)
	t.Cleanup(func() {
		closeOnce1.Do(func() { close(closeFirstSSE) })
		closeOnce2.Do(func() { close(allowSecondSSE) })
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.DownloadList{
				Downloads:   []domain.Job{},
				EventCursor: 5,
			})
		case "/api/v1/downloads/events":
			n := streamNum.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				close(firstStream)
				select {
				case <-closeFirstSSE:
				case <-r.Context().Done():
				}
				return
			}
			select {
			case <-allowSecondSSE:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if n == 2 {
				close(secondSSEOpen)
			}
			<-r.Context().Done()
		case "/api/v1/config":
			mu.Lock()
			configCalls++
			wVal := workers
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"config":          map[string]any{"download": map[string]any{"workers": wVal}},
				"persisted":       true,
				"pending_restart": []string{},
			})
		case "/api/v1/accounts":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accounts":[]}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	c.RetryMin = 5 * time.Millisecond
	c.RetryMax = 15 * time.Millisecond

	posted := make(chan func(), 128)
	s := store.New(func(fn func()) { posted <- fn }, nil)
	s.SetAfter(func(_ time.Duration, fn func()) { go fn() })
	defer s.Close()

	settle := func(done func() bool) {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for !done() {
			select {
			case fn := <-posted:
				fn()
			case <-deadline:
				t.Fatal("timed out waiting for store to settle")
			}
		}
	}

	a := &App{
		store:    s,
		settings: mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
	}
	connState := &browserConnState{}

	s.Connect(c)
	select {
	case <-firstStream:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial SSE stream")
	}
	settle(func() bool { return s.Conn.Phase == client.Live })

	// Load initial config: workers = 2.
	s.WatchConfig()
	settle(func() bool { return s.Config.Value("download.workers") == float64(2) })

	// Drop SSE and mark browser offline while backend updates workers 2 -> 5.
	mu.Lock()
	workers = 5
	mu.Unlock()
	closeOnce1.Do(func() { close(closeFirstSSE) })
	settle(func() bool { return s.Conn.Phase != client.Live })
	a.applyBrowserOffline(connState)

	// HTTP online probe succeeds BEFORE SSE stream #2 opens.
	act := a.beginBrowserOnlineRecovery(connState)
	if act.kind != browserProbeUp {
		t.Fatalf("beginBrowserOnlineRecovery = %+v, want browserProbeUp", act)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	list, err := executeBrowserOnlineProbe(ctx, act.client)
	if err != nil || list == nil {
		t.Fatalf("executeBrowserOnlineProbe: list=%v err=%v", list, err)
	}
	if !a.finishBrowserOnlineRecovery(connState, act, false, list, nil) {
		t.Fatal("finishBrowserOnlineRecovery returned false")
	}
	if s.Conn.Phase != client.Live {
		t.Fatalf("Conn.Phase after HTTP recovery = %v, want Live", s.Conn.Phase)
	}

	// HTTP online recovery must refresh stale workers=2 -> 5 even before SSE reconnects.
	settle(func() bool { return s.Config.Value("download.workers") == float64(5) })

	// Now suppose backend changes workers 5 -> 7 BEFORE SSE stream #2 finishes connecting
	// (no SSE beacon could be delivered while the stream was still down).
	mu.Lock()
	workers = 7
	mu.Unlock()
	prevInvSeq := s.Config.InvSeq()

	closeOnce2.Do(func() { close(allowSecondSSE) })
	select {
	case <-secondSSEOpen:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE stream #2")
	}
	settle(func() bool { return s.Config.InvSeq() > prevInvSeq && s.Config.Stale() })

	s.WatchConfig()
	settle(func() bool { return s.Config.Value("download.workers") == float64(7) })

	mu.Lock()
	gotCalls := configCalls
	mu.Unlock()
	if gotCalls < 3 {
		t.Fatalf("GET /api/v1/config calls = %d, want >= 3", gotCalls)
	}
}
