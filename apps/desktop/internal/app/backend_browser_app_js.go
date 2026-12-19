//go:build js && amdl_browser_app

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall/js"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/browsernet"
	"amdl/internal/browserturn"
	"amdl/internal/client"
	"amdl/internal/local"
	"amdl/internal/server"
)

const (
	browserInProcBaseURL = "http://amdl.browser"
	browserWispURLKey    = "amdl:wasm:wispURL"
)

func browserWispURL() string {
	loc := js.Global().Get("location")
	if !loc.IsUndefined() && !loc.IsNull() {
		raw := strings.TrimPrefix(strings.TrimSpace(loc.Get("search").String()), "?")
		if raw != "" {
			if q, err := url.ParseQuery(raw); err == nil {
				if u := strings.TrimSpace(q.Get("wisp")); u != "" {
					return u
				}
			}
		}
	}
	if u := loadBrowserWispURL(); u != "" {
		return u
	}
	if u := strings.TrimSpace(os.Getenv("BROWSER_WISP_URL")); u != "" {
		return u
	}
	return ""
}

func loadBrowserWispURL() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	v := storage.Call("getItem", browserWispURLKey)
	if v.Type() != js.TypeString {
		return ""
	}
	return strings.TrimSpace(v.String())
}

type standaloneBackend struct {
	backend *ownBackend
}

type ownBackend struct {
	base      string
	transport *local.InProcTransport
	cancel    context.CancelFunc
	done      chan struct{}
	stopOnce  sync.Once
}

// browserTransport lets a browser task finish before a local JSON
// read runs SQLite and encodes its result. Starting a Go goroutine alone
// would run all that work inside the same input or animation callback.
// Writes, streams and the remote client keep their normal scheduling.
type browserTransport struct {
	*local.InProcTransport
	pageSlot chan struct{}
}

func newBrowserTransport(t *local.InProcTransport) browserTransport {
	return browserTransport{InProcTransport: t, pageSlot: make(chan struct{}, 1)}
}

func (b browserTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodGet && r.Header.Get("Accept") == "application/json" {
		// A batch of SQLite pages can schedule all its timers together and
		// run back to back before the next paint. Schedule the next page
		// after the previous one has reached response headers. Keep first
		// pages, status reads and network-backed searches independent.
		path := r.URL.Path
		library := strings.HasPrefix(path, "/api/v1/apple-library/") || strings.HasPrefix(path, "/api/v1/library/")
		if library && r.URL.Query().Has("offset") {
			select {
			case b.pageSlot <- struct{}{}:
				defer func() { <-b.pageSlot }()
			case <-r.Context().Done():
				return b.InProcTransport.RoundTrip(r)
			}
		}
		browserturn.Yield(r.Context())
	}
	// InProcTransport checks cancellation and closes the body before
	// it starts the handler, including when cancelled during the wait.
	return b.InProcTransport.RoundTrip(r)
}

func (b *ownBackend) stop() {
	if b == nil {
		return
	}
	b.stopOnce.Do(func() {
		if b.cancel != nil {
			b.cancel()
		}
		if b.done != nil {
			<-b.done
		}
	})
}

func (a *App) startLocal(gen int, old *ownBackend) {
	a.starting = true
	dirs := a.dirs
	if dirs.Data == "" {
		dirs.Data = "/amdl/data"
	}
	if dirs.Music == "" {
		dirs.Music = "/amdl/music"
	}
	if dirs.Cache == "" {
		dirs.Cache = "/amdl/cache"
	}
	tempDir := "/amdl/temp"

	wispURL := browserWispURL()
	browsernet.SetWispURL(wispURL)
	browsernet.SetEnabled(true)

	go func() {
		if old != nil {
			old.stop()
		}
		// Don't open SQLite in the same browser task that mounted
		// the window and started compiling its WebGL programs.
		browserturn.Yield(context.Background())
		own, err := startBrowserBackend(dirs.Data, dirs.Music, tempDir)
		posted := a.tryPost(func() {
			if gen != a.gen || a.quitting {
				if own != nil {
					go own.stop()
				}
				return
			}
			a.starting = false
			if err != nil {
				a.startErr = err.Error()
				a.log.Error("browser embedded backend did not start", "error", err)
				return
			}
			a.backend, a.startErr = own, ""
			c, cerr := client.NewWith(own.base, newBrowserTransport(own.transport))
			if cerr != nil {
				a.startErr = cerr.Error()
				return
			}
			a.store.Connect(c)
			a.store.AutoRestart = true
			a.attachRemotePlayer(c, true)
		})
		if !posted && own != nil {
			own.stop()
		}
	}()
}

func startBrowserBackend(dataDir, musicDir, tempDir string) (*ownBackend, error) {
	for _, dir := range []string{dataDir, musicDir, tempDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create browser dir %s: %w", dir, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	tr := local.NewInProcTransport()
	ready := make(chan error, 1)
	var readyOnce sync.Once
	signalReady := func(err error) {
		readyOnce.Do(func() { ready <- err })
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			err := server.Run(ctx, server.Options{
				LocalMode:         true,
				InProcOnly:        true,
				DatabasePath:      filepath.Join(dataDir, "amdl.db"),
				LocalDownloadsDir: musicDir,
				LocalTempDir:      tempDir,
				LogOutput:         os.Stdout,
				OnHandler: func(h http.Handler) {
					tr.Set(h)
					if h != nil {
						signalReady(nil)
					}
				},
			})
			if errors.Is(err, server.ErrRestart) && ctx.Err() == nil {
				continue
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				signalReady(err)
			} else {
				signalReady(ctx.Err())
			}
			return
		}
	}()

	if err := <-ready; err != nil {
		cancel()
		<-done
		return nil, err
	}
	return &ownBackend{
		base:      browserInProcBaseURL,
		transport: tr,
		cancel:    cancel,
		done:      done,
	}, nil
}

func (a *App) stopBackend(r *ownBackend) {
	if r != nil {
		r.stop()
	}
}

func (a *App) wrapperDir() string { return "" }

func (a *App) detectLegacyWrapper() (*mode.LegacyWrapper, error) { return nil, nil }

func (a *App) clearLegacyWrapper(context.Context) error { return nil }

func (a *App) Shared() string { return "" }
