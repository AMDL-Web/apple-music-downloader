//go:build js && amdl_browser_app

package app

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"syscall/js"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/local"
)

// Quit closes the page's shared audio output. Both the player's final RPC
// and the in-page backend shutdown may depend on another JS event.
func TestBrowserQuitDrainsPlayerBeforeStoppingBackend(t *testing.T) {
	ui.TakeTurn(t)
	a := &App{view: &appui.App{}}
	a.initPlayer()
	a.settings.ListeningHistory = true
	a.bindPlayer(&listening.Library{}, nil, true)
	drained := make(chan struct{})
	a.player.lastDone = drained
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.backend = &ownBackend{cancel: cancel, done: make(chan struct{})}
	defer close(a.backend.done)
	returned := make(chan struct{})
	go func() {
		a.quit()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(time.Second):
		close(drained)
		t.Fatal("quit waited on the browser callback stack")
	}
	if ctx.Err() != nil {
		close(drained)
		t.Fatal("backend stopped before the player drained")
	}
	close(drained)
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("backend was not stopped after player shutdown")
	}
}

// The request can start in a frame handler. SQLite must not run until
// the browser has regained control even once.
func TestBrowserReadLeavesTheFrameBeforeQuerying(t *testing.T) {
	t.Parallel()
	var turn atomic.Bool
	callback := js.FuncOf(func(js.Value, []js.Value) any {
		turn.Store(true)
		return nil
	})
	defer callback.Release()
	transport := local.NewInProcTransport()
	transport.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !turn.Load() {
			t.Error("read ran in the caller's browser task")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	r, err := http.NewRequest(http.MethodGet, browserInProcBaseURL+"/api/v1/apple-library/albums", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json")
	defer js.Global().Call("clearTimeout", js.Global().Call("setTimeout", callback, 0))
	response, err := newBrowserTransport(transport).RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
}

func TestBrowserReadCancelsBeforeDispatch(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	callback := js.FuncOf(func(js.Value, []js.Value) any {
		cancel()
		return nil
	})
	defer callback.Release()
	transport := local.NewInProcTransport()
	transport.Set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("request reached the backend after cancellation")
		w.WriteHeader(http.StatusNoContent)
	}))
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, browserInProcBaseURL+"/api/v1/apple-library/songs", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json")
	defer js.Global().Call("clearTimeout", js.Global().Call("setTimeout", callback, 0))
	if res, err := newBrowserTransport(transport).RoundTrip(r); !errors.Is(err, context.Canceled) {
		if res != nil {
			res.Body.Close()
		}
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
}

func TestBrowserReadPacesFollowingPages(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := newBrowserTransport(local.NewInProcTransport())
	started, release := make(chan struct{}), make(chan struct{})
	var next atomic.Bool
	b.Set(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("offset") {
		case "200":
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case "400":
			next.Store(true)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	read := func(ctx context.Context, path string) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, browserInProcBaseURL+"/api/v1/"+path, nil)
		if err != nil {
			return err
		}
		r.Header.Set("Accept", "application/json")
		res, err := b.RoundTrip(r)
		if res != nil {
			res.Body.Close()
		}
		return err
	}
	first := make(chan error, 1)
	go func() { first <- read(ctx, "apple-library/songs?offset=200") }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	pending, drop := context.WithCancel(ctx)
	defer drop()
	queued := make(chan error, 1)
	go func() { queued <- read(pending, "apple-library/songs?offset=400") }()
	// Advance several browser turns while the background page is held.
	for _, path := range []string{"apple-library/albums", "apple-library/status", "search?offset=20"} {
		if err := read(ctx, path); err != nil {
			t.Fatalf("%s blocked behind a library page: %v", path, err)
		}
	}
	drop()
	if err := <-queued; !errors.Is(err, context.Canceled) || next.Load() {
		t.Fatalf("canceled page: started=%v, err=%v", next.Load(), err)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := read(ctx, "apple-library/songs?offset=400"); err != nil || !next.Load() {
		t.Fatalf("page slot not released: started=%v, err=%v", next.Load(), err)
	}
}
