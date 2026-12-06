//go:build !js

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"amdl/apps/desktop/internal/ffmpeg"
	"amdl/internal/local"
)

// Standalone mode keeps the rule every amdl client on this computer shares
// (internal/local): one backend per data directory. The app attaches to one
// that already runs, such as amdl service or amdl serve --local, through its
// runtime file, and otherwise runs its own, which those then attach to.

// busyWait bounds the wait for a backend another process is starting.
const busyWait = 30 * time.Second

// sharedPoll is how often the app checks a backend another process runs.
const sharedPoll = 3 * time.Second

// takeoverGrace is how long the app waits, once the backend another process
// ran stops answering, for one to take its place before it runs its own. It
// outlasts a service's restart delay (RestartSec and ThrottleInterval in
// apps/amdl/internal/service#unit and #plist), so a service that restarts
// finds its data directory free rather than waiting for the app to quit.
const takeoverGrace = 20 * time.Second

// standaloneBackend is what standalone mode follows: backend, the one this app
// runs, or shared, the one another program on this computer runs that it
// uses instead.
type standaloneBackend struct {
	backend *ownBackend
	shared  local.Runtime
}

// ownBackend is the backend this app runs, and the log file it writes.
type ownBackend struct {
	*local.Running
	log io.Closer
}

func (a *App) localDirs() local.Dirs {
	return local.Dirs{Data: a.dirs.Data, Cache: a.dirs.Cache, Music: a.dirs.Music}
}

// wrapperDir is where the setup screen and amdl wrapper install put the
// wrapper's guest.
func (a *App) wrapperDir() string { return a.localDirs().WrapperDir() }

// localBackend is the backend standalone mode runs, from the settings. Unless
// the setup screen chose another machine's wrapper, it runs the wrapper the
// setup screen or amdl wrapper install installed, when there is one, in
// place of WrapperAddress. config.yaml owns the wrapper
// address: the setting is written there only on a first start and after
// Apply changed it, so a change made in Settings or the console stays. The
// downloads folder is config.yaml's too, which Settings changes through the
// API.
func (a *App) localBackend() local.Backend {
	b := local.Backend{Dirs: a.localDirs(), ManageWrapper: !a.settings.WrapperElsewhere}
	if a.opts.DataDir == "" {
		// Prefer the well-known AMDL port on loopback (falling back to :0 if
		// occupied) so browser extensions and local tools can discover the
		// desktop backend automatically.
		b.PreferListen = "127.0.0.1:18080"
	}
	if _, err := os.Stat(b.ConfigPath()); a.wrapperApplied || err != nil {
		b.Wrapper = a.settings.WrapperAddress
		if b.Wrapper == "" && a.settings.RemoteURL != "" {
			// Every AMDL server exposes the wrapper subset at root /, so a
			// local backend with no local wrapper can reuse the remote server.
			b.Wrapper = a.settings.RemoteURL
		}
	}
	a.wrapperApplied = false
	if path, _, err := ffmpeg.Find(a.settings.FFmpeg); err == nil {
		b.FFmpeg = path
	} else if a.settings.FFmpeg != "" {
		a.log.Warn("configured optional ffmpeg override not found", "path", a.settings.FFmpeg, "error", err)
	}
	return b
}

// startOrAttach returns this computer's backend: another process's, named by
// the runtime file, or a new one run here. While another process holds the
// data directory without answering yet, it waits up to busyWait for that
// process to name its backend.
func startOrAttach(b local.Backend) (*ownBackend, local.Runtime, error) {
	ctx, cancel := context.WithTimeout(context.Background(), busyWait)
	defer cancel()
	for {
		if rt, ok := local.ReadRuntime(ctx, b.Dirs); ok {
			return nil, rt, nil
		}
		var logFile io.Closer
		if f, err := local.OpenLog(b.Dirs); err == nil {
			b.LogOutput, b.LogFile, logFile = f, f.Name(), f
		}
		r, err := b.Start()
		if err == nil {
			return &ownBackend{Running: r, log: logFile}, local.Runtime{}, nil
		}
		if logFile != nil {
			// Start's error says why the backend did not run; a failed
			// close of its log would add nothing to it.
			_ = logFile.Close()
		}
		if !errors.Is(err, local.ErrBusy) {
			return nil, local.Runtime{}, err
		}
		select {
		case <-ctx.Done():
			return nil, local.Runtime{}, errors.New("another program has this computer's backend files, but its backend does not answer")
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// startLocal connects standalone mode, starting or attaching off the UI
// thread after old has stopped.
func (a *App) startLocal(gen int, old *ownBackend) {
	a.starting = true
	b := a.localBackend()
	go func() {
		if old != nil {
			a.stopBackend(old)
		}
		own, shared, err := startOrAttach(b)
		posted := a.tryPost(func() {
			if gen != a.gen || a.quitting {
				if own != nil {
					go a.stopBackend(own)
				}
				return
			}
			a.starting = false
			if err != nil {
				a.startErr = err.Error()
				a.log.Error("this computer's backend did not start", "error", err)
				return
			}
			a.useLocal(gen, b, own, shared)
		})
		if !posted && own != nil {
			a.stopBackend(own)
		}
	}()
}

// useLocal follows own, or the backend another process runs.
func (a *App) useLocal(gen int, b local.Backend, own *ownBackend, shared local.Runtime) {
	a.backend, a.shared, a.startErr = own, local.Runtime{}, ""
	base := shared.URL
	if own != nil {
		base = own.Base
	} else {
		a.shared = shared
		a.log.Info("using this computer's running backend", "url", shared.URL, "pid", shared.PID, "version", shared.Version)
	}
	c, err := a.newClient(base)
	if err != nil {
		a.startErr = err.Error()
		return
	}
	a.store.Connect(c)
	// A key saved for a restart applies at once on the backend this app runs.
	a.store.AutoRestart = own != nil
	if own == nil {
		go a.watchShared(gen, b, shared.URL)
	}
}

// watchShared follows the backend another process runs. When it stops, the
// app attaches to the one that takes its place, or after takeoverGrace runs
// its own, so the queue carries on while the app is open.
func (a *App) watchShared(gen int, b local.Backend, url string) {
	var gone time.Time
	stop := a.stopCh()
	for {
		timer := time.NewTimer(sharedPoll)
		select {
		case <-stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		ok := false
		if !a.runOnMain(func() { ok = a.gen == gen && !a.quitting }) || !ok {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		rt, ok := local.ReadRuntime(ctx, b.Dirs)
		cancel()
		if !replaceShared(rt, ok, url, &gone, time.Now()) {
			continue
		}
		own, shared, err := startOrAttach(b)
		done := make(chan bool, 1)
		posted := a.tryPost(func() {
			if a.gen != gen || a.quitting {
				if own != nil {
					go a.stopBackend(own)
				}
				done <- true
				return
			}
			if err != nil {
				a.startErr = err.Error()
				a.log.Error("this computer's backend stopped and none took its place", "error", err)
				done <- false
				return
			}
			a.log.Info("this computer's backend changed", "from", url)
			a.useLocal(gen, b, own, shared)
			done <- true
		})
		if !posted {
			if own != nil {
				a.stopBackend(own)
			}
			return
		}
		select {
		case finished := <-done:
			if finished {
				return
			}
		case <-stop:
			return
		}
	}
}

// replaceShared reports whether watchShared stops following url after a read
// of the runtime file (rt, ok) at now: at once when another backend took its
// place, and after takeoverGrace when none answers. gone holds when url
// stopped answering, zero while it answers.
func replaceShared(rt local.Runtime, ok bool, url string, gone *time.Time, now time.Time) bool {
	switch {
	case ok && rt.URL == url:
		*gone = time.Time{}
		return false
	case ok:
		return true
	case gone.IsZero():
		*gone = now
	}
	return now.Sub(*gone) >= takeoverGrace
}

func (a *App) stopBackend(r *ownBackend) {
	if err := r.Stop(); err != nil && err != context.Canceled {
		a.log.Warn("embedded backend stopped with an error", "error", err)
	}
	if r.log != nil {
		if err := r.log.Close(); err != nil {
			a.log.Warn("the embedded backend's log did not close", "error", err)
		}
	}
}

// Shared names the backend another program on this computer runs, which
// standalone mode uses instead of its own, or "".
func (a *App) Shared() string {
	if a.shared.URL == "" {
		return ""
	}
	return fmt.Sprintf("PID %d · amdl %s", a.shared.PID, a.shared.Version)
}

// ensureBackgroundLocal starts or attaches to this computer's local backend in
// the background while the UI views a remote server (KeepLocalRunning).
func (a *App) ensureBackgroundLocal() {
	if a.backend != nil || a.shared.URL != "" {
		return
	}
	b := a.localBackend()
	go func() {
		own, shared, err := startOrAttach(b)
		if err != nil {
			a.log.Warn("background local backend did not start", "error", err)
			return
		}
		posted := a.tryPost(func() {
			if a.quitting || !a.settings.KeepLocalRunning {
				if own != nil {
					go a.stopBackend(own)
				}
				return
			}
			if a.backend == nil && a.shared.URL == "" {
				a.backend, a.shared = own, shared
			} else if own != nil {
				go a.stopBackend(own)
			}
		})
		if !posted && own != nil {
			a.stopBackend(own)
		}
	}()
}

// reuseLocal connects to an already-running embedded backend instead of
// restarting it when switching back from remote mode.
func (a *App) reuseLocal(gen int, old *ownBackend) bool {
	if old == nil || a.wrapperApplied {
		return false
	}
	a.useLocal(gen, a.localBackend(), old, a.shared)
	return true
}

// resolveLocalTargetURL returns the URL of this computer's local backend,
// starting or attaching to it on demand.
func (a *App) resolveLocalTargetURL() (string, error) {
	if a.backend != nil {
		return a.backend.Base, nil
	}
	if a.shared.URL != "" {
		return a.shared.URL, nil
	}
	own, shared, err := startOrAttach(a.localBackend())
	if err != nil {
		return "", err
	}
	if own != nil {
		a.post(func() {
			if a.backend == nil && !a.quitting {
				a.backend = own
			} else {
				go a.stopBackend(own)
			}
		})
		return own.Base, nil
	}
	return shared.URL, nil
}
