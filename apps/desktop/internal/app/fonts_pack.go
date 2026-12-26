package app

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/internal/buildinfo"
	"amdl/internal/client"
	"amdl/internal/fontpack"
)

type fontPackHost struct {
	mgr              *fontpack.Manager
	status           fontpack.Status
	systemInstalled  bool
	nativeRegistered bool
	browserLoaded    bool
	browserLoading   bool
	browserErr       string
	pollCancel       context.CancelFunc
	activateOnReady  bool
}

func supportsManagedNativeFontPack() bool {
	return runtime.GOOS == "linux" || runtime.GOOS == "windows"
}

func (a *App) initFontPack() {
	if a.demo != nil {
		a.fontPack.status = fontpack.Status{
			State:   fontpack.StateUnavailable,
			PackID:  fontpack.PackID,
			Version: fontpack.PackVersion,
		}
		return
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		a.fontPack.status = fontpack.Status{
			State:      fontpack.StateNotInstalled,
			PackID:     fontpack.PackID,
			Version:    fontpack.PackVersion,
			Format:     fontpack.FormatWOFF2,
			CanInstall: true,
			TotalBytes: fontpack.TotalSize(fontpack.FormatWOFF2),
		}
		return
	}
	if !supportsManagedNativeFontPack() || a.dirs.Cache == "" {
		a.fontPack.status = fontpack.Status{
			State:   fontpack.StateUnavailable,
			PackID:  fontpack.PackID,
			Version: fontpack.PackVersion,
		}
		return
	}
	a.fontPack.mgr = fontpack.NewManager(fontpack.Options{
		Format:     fontpack.FormatOTF,
		ManagedDir: filepath.Join(a.dirs.Cache, "fonts"),
		UserAgent:  buildinfo.UserAgent(),
		OnChange: func(st fontpack.Status) {
			a.post(func() {
				a.handleNativeFontPackChange(st)
			})
		},
		Logger: a.log,
	})
	a.fontPack.status = a.fontPack.mgr.Status()
	if a.fontPack.mgr.Ready() && a.settings.Font == "plex" {
		if err := a.registerNativePlexFonts(); err != nil {
			a.log.Warn("cached font pack unreadable", "error", err)
		}
	}
	// Detect already-installed system IBM Plex Sans + SC/JP off the UI thread so
	// startup never blocks on OS font enumeration.
	if a.opts.Shots == "" {
		go func() {
			hasLatin, hasSC, hasJP := false, false, false
			for _, f := range ui.FontFamilies() {
				if f.Registered {
					continue
				}
				switch {
				case strings.EqualFold(f.Name, fontpack.FamilyLatin):
					hasLatin = true
				case strings.EqualFold(f.Name, fontpack.FamilySC):
					hasSC = true
				case strings.EqualFold(f.Name, fontpack.FamilyJP):
					hasJP = true
				}
			}
			if !hasLatin || !hasSC || !hasJP {
				return
			}
			a.post(func() {
				a.fontPack.systemInstalled = true
				if a.view != nil {
					a.view.Sync()
				}
			})
		}()
	}
}

func (a *App) closeFontPack() {
	if a.fontPack.pollCancel != nil {
		a.fontPack.pollCancel()
		a.fontPack.pollCancel = nil
	}
	if a.fontPack.mgr != nil {
		a.fontPack.mgr.Close()
	}
}

func (a *App) registerNativePlexFonts() error {
	if a.fontPack.nativeRegistered {
		return nil
	}
	if a.fontPack.mgr == nil {
		return nil
	}
	faces, err := a.fontPack.mgr.LoadFaces()
	if err != nil {
		return err
	}
	for _, f := range faces {
		if err := ui.RegisterFont(f.Data, f.Family); err != nil {
			return err
		}
	}
	a.fontPack.nativeRegistered = true
	return nil
}

func (a *App) handleNativeFontPackChange(st fontpack.Status) {
	a.fontPack.status = st
	if st.State == fontpack.StateReady {
		if err := a.registerNativePlexFonts(); err != nil {
			a.log.Warn("register downloaded font pack failed", "error", err)
			a.fontPack.status.State = fontpack.StateError
			a.fontPack.status.Error = err.Error()
		} else if a.fontPack.activateOnReady {
			a.fontPack.activateOnReady = false
			if a.settings.Font != "plex" {
				next := a.settings
				next.Font = "plex"
				a.ApplySettings(next)
			}
		}
	} else if st.State == fontpack.StateError {
		a.fontPack.activateOnReady = false
	}
	if a.view != nil {
		a.view.Sync()
	}
}

func (a *App) onFontPackConnected() {
	if !a.opts.BrowserConsole || runtime.GOOS != "js" || a.demo != nil {
		return
	}
	c := a.store.Client()
	if c == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		st, err := c.FontPackStatus(ctx)
		if err != nil {
			return
		}
		a.post(func() {
			a.fontPack.status = st
			if st.State == fontpack.StateDownloading {
				a.pollBrowserFontPack(c)
			} else if st.State == fontpack.StateReady && a.settings.Font == "plex" {
				a.ensureBrowserPlexLoaded(false)
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}

func (a *App) onFontSettingChanged(font string) {
	if font != "plex" {
		return
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		if a.fontPack.status.State == fontpack.StateReady {
			a.ensureBrowserPlexLoaded(false)
		}
		return
	}
	if a.fontPack.mgr != nil && a.fontPack.mgr.Ready() && !a.fontPack.nativeRegistered {
		if err := a.registerNativePlexFonts(); err != nil {
			a.log.Warn("register cached font pack failed", "error", err)
		}
	}
}

func (a *App) ensureBrowserPlexLoaded(activateAfter bool) {
	if a.fontPack.browserLoaded {
		if activateAfter && a.settings.Font != "plex" {
			next := a.settings
			next.Font = "plex"
			a.ApplySettings(next)
		}
		return
	}
	if a.fontPack.browserLoading {
		if activateAfter {
			a.fontPack.activateOnReady = true
		}
		return
	}
	a.fontPack.browserLoading = true
	a.fontPack.browserErr = ""
	if activateAfter {
		a.fontPack.activateOnReady = true
	}
	if a.view != nil {
		a.view.Sync()
	}
	loadBrowserPlexFonts(func(errMsg string) {
		a.post(func() {
			a.fontPack.browserLoading = false
			if errMsg != "" {
				a.fontPack.browserErr = errMsg
				a.fontPack.activateOnReady = false
			} else {
				a.fontPack.browserLoaded = true
				a.fontPack.browserErr = ""
				if a.fontPack.activateOnReady {
					a.fontPack.activateOnReady = false
					if a.settings.Font != "plex" {
						next := a.settings
						next.Font = "plex"
						a.ApplySettings(next)
					}
				}
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	})
}

func (a *App) pollBrowserFontPack(c *client.Client) {
	if a.fontPack.pollCancel != nil {
		a.fontPack.pollCancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.fontPack.pollCancel = cancel
	go func() {
		ticker := time.NewTicker(350 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				reqCtx, reqCancel := context.WithTimeout(ctx, 10*time.Second)
				st, err := c.FontPackStatus(reqCtx)
				reqCancel()
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					continue
				}
				done := st.State != fontpack.StateDownloading
				a.post(func() {
					a.fontPack.status = st
					if st.State == fontpack.StateReady {
						a.ensureBrowserPlexLoaded(a.fontPack.activateOnReady)
					} else if st.State == fontpack.StateError {
						a.fontPack.activateOnReady = false
					}
					if a.view != nil {
						a.view.Sync()
					}
				})
				if done {
					return
				}
			}
		}
	}()
}

// FontPackStatus returns the current on-demand IBM Plex Sans SC/JP pack status.
func (a *App) FontPackStatus() fontpack.Status {
	st := a.fontPack.status
	if a.fontPack.systemInstalled {
		st.SystemInstalled = true
		if st.State == fontpack.StateNotInstalled || st.State == fontpack.StateError {
			st.State = fontpack.StateReady
		}
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		if a.fontPack.browserLoading && st.State == fontpack.StateReady {
			st.State = fontpack.StateDownloading
		}
		if a.fontPack.browserErr != "" && st.State != fontpack.StateDownloading {
			st.State = fontpack.StateError
			st.Error = a.fontPack.browserErr
		}
	}
	return st
}

// PlexFontsReady reports whether IBM Plex Sans SC/JP is loaded and ready to render.
func (a *App) PlexFontsReady() bool {
	if a.demo != nil {
		return false
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		return a.fontPack.status.State == fontpack.StateReady && a.fontPack.browserLoaded
	}
	return a.fontPack.systemInstalled || a.fontPack.nativeRegistered
}

// InstallFontPack downloads and verifies the optional IBM Plex Sans SC/JP pack.
func (a *App) InstallFontPack() {
	if a.demo != nil {
		return
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		c := a.store.Client()
		if c == nil {
			return
		}
		a.fontPack.activateOnReady = true
		a.fontPack.browserErr = ""
		if a.fontPack.status.State == fontpack.StateReady {
			a.ensureBrowserPlexLoaded(true)
			return
		}
		a.fontPack.status.State = fontpack.StateDownloading
		a.fontPack.status.Error = ""
		if a.view != nil {
			a.view.Sync()
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			st, err := c.InstallFontPack(ctx)
			a.post(func() {
				if err != nil {
					a.fontPack.activateOnReady = false
					a.fontPack.status.State = fontpack.StateError
					a.fontPack.status.Error = err.Error()
					if a.view != nil {
						a.view.Sync()
					}
					return
				}
				a.fontPack.status = st
				switch st.State {
				case fontpack.StateReady:
					a.ensureBrowserPlexLoaded(true)
				case fontpack.StateDownloading:
					a.pollBrowserFontPack(c)
				}
				if a.view != nil {
					a.view.Sync()
				}
			})
		}()
		return
	}
	if a.fontPack.mgr == nil {
		return
	}
	a.fontPack.activateOnReady = true
	st, err := a.fontPack.mgr.StartInstall(context.Background())
	if err != nil {
		a.fontPack.activateOnReady = false
		a.fontPack.status.State = fontpack.StateError
		a.fontPack.status.Error = err.Error()
	} else {
		a.fontPack.status = st
		if st.State == fontpack.StateReady {
			a.handleNativeFontPackChange(st)
		}
	}
	if a.view != nil {
		a.view.Sync()
	}
}

// UninstallFontPack removes the managed font pack cache and falls back to the
// system interface font when IBM Plex is not installed at the OS level.
func (a *App) UninstallFontPack() {
	if a.demo != nil {
		return
	}
	if a.opts.BrowserConsole && runtime.GOOS == "js" {
		c := a.store.Client()
		if c == nil {
			return
		}
		if a.fontPack.pollCancel != nil {
			a.fontPack.pollCancel()
			a.fontPack.pollCancel = nil
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			st, err := c.UninstallFontPack(ctx)
			a.post(func() {
				if err != nil {
					a.fontPack.status.State = fontpack.StateError
					a.fontPack.status.Error = err.Error()
				} else {
					a.fontPack.status = st
					a.fontPack.browserLoaded = false
					a.fontPack.browserErr = ""
					resetBrowserPlexFonts()
					if a.settings.Font == "plex" {
						next := a.settings
						next.Font = ""
						a.ApplySettings(next)
					}
				}
				if a.view != nil {
					a.view.Sync()
				}
			})
		}()
		return
	}
	if a.fontPack.mgr == nil {
		return
	}
	go func() {
		st, err := a.fontPack.mgr.Uninstall()
		a.post(func() {
			if err != nil {
				a.fontPack.status.State = fontpack.StateError
				a.fontPack.status.Error = err.Error()
			} else {
				a.fontPack.status = st
				a.fontPack.nativeRegistered = false
				if a.settings.Font == "plex" && !a.fontPack.systemInstalled {
					next := a.settings
					next.Font = ""
					a.ApplySettings(next)
				}
			}
			if a.view != nil {
				a.view.Sync()
			}
		})
	}()
}
