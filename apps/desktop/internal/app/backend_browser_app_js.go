//go:build js && amdl_browser_app

package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/browsernet"
	"amdl/internal/client"
	"amdl/internal/local"
	"amdl/internal/server"
)

const browserInProcBaseURL = "http://amdl.browser"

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
			c, cerr := client.NewWith(own.base, own.transport)
			if cerr != nil {
				a.startErr = cerr.Error()
				return
			}
			a.store.Connect(c)
			a.store.AutoRestart = true
			a.onRemoteConnected()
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
