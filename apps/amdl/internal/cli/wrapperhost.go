package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"amdl/internal/local"
	"amdl/internal/wrapperhost"
)

func wrapperHome() (wrapperhost.Home, error) {
	dirs, err := local.DefaultDirs()
	if err != nil {
		return wrapperhost.Home{}, err
	}
	return wrapperhost.Home{Dir: dirs.WrapperDir()}, nil
}

// managedView is what the managed-wrapper commands print.
type managedView struct {
	Installed       *wrapperhost.Installed       `json:"installed,omitempty"`
	QEMU            string                       `json:"qemu,omitempty"`
	Accel           string                       `json:"accel,omitempty"`
	URL             string                       `json:"url,omitempty"`
	Enabled         *bool                        `json:"enabled,omitempty"`
	State           *wrapperhost.State           `json:"state,omitempty"`
	NeedsUpdate     bool                         `json:"needs_update,omitempty"`
	NativeAvailable bool                         `json:"native_available,omitempty"`
	Migration       *wrapperhost.MigrationResult `json:"migration,omitempty"`
	Log             string                       `json:"log,omitempty"`
	Next            string                       `json:"next,omitempty"`
}

// viewOf describes h; the log is named only while it exists.
func viewOf(h wrapperhost.Home) managedView {
	var v managedView
	if exists(h.LogPath()) {
		v.Log = h.LogPath()
	}
	if in, err := h.Current(); err == nil {
		on := h.Enabled() // meaningless without an installed guest, so absent then
		v.Installed, v.URL, v.Enabled = &in, in.URL(), &on
		v.NeedsUpdate = in.NeedsUpdate()
		v.NativeAvailable = h.NativeAvailable(runtime.GOOS, runtime.GOARCH)
		if in.NativeLiteIncompatible() {
			v.Next = "the installed native-lite runtime uses an older protocol; run: amdl wrapper update (signed-in accounts are preserved)"
		}
		if in.Native() {
			v.Accel = wrapperhost.NativeAccel
		} else {
			v.QEMU = in.QEMU
			if v.QEMU == "" {
				v.QEMU, _ = wrapperhost.FindQEMU("", runtime.GOOS, exec.LookPath, exists) // empty when missing
			}
			v.Accel = wrapperhost.Accel(runtime.GOOS, runtime.GOARCH, wrapperhost.KVMUsable())
		}
	}
	if st, err := h.ReadState(); err == nil {
		v.State = &st
	}
	return v
}

// nativeHost reports whether this machine can run the wrapper's manager
// without QEMU.
func nativeHost() bool { return wrapperhost.NativeHost(runtime.GOOS, runtime.GOARCH) }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// qemuInstallWait bounds a package manager installing QEMU for the user.
const qemuInstallWait = 30 * time.Minute

// ensureQEMU finds QEMU, or with the user's consent installs it with the
// package manager that needs no sudo (Homebrew, winget).
func (e *env) ensureQEMU(configured string) (string, error) {
	q, err := wrapperhost.FindQEMU(configured, runtime.GOOS, exec.LookPath, exists)
	if !errors.Is(err, wrapperhost.ErrNoQEMU) {
		return q, err
	}
	cmd, runnable := wrapperhost.QEMUInstall(runtime.GOOS, func(m string) bool { _, err := exec.LookPath(m); return err == nil })
	missing := &cliError{Code: "qemu_missing", exit: exitUnavailable,
		Message: "the local wrapper runs in QEMU, which is not installed", Hint: cmd + ", then run this again"}
	if !runnable {
		return "", missing
	}
	if err := e.confirm("QEMU is not installed; install it now with: " + cmd); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(e.ctx, qemuInstallWait)
	defer cancel()
	f := strings.Fields(cmd)
	c := exec.CommandContext(ctx, f[0], f[1:]...)
	c.Stdout, c.Stderr = e.Stderr, e.Stderr // the package manager's progress, not our JSON
	if err := c.Run(); err != nil {
		missing.Message = cmd + " failed: " + err.Error()
		return "", missing
	}
	return wrapperhost.FindQEMU("", runtime.GOOS, exec.LookPath, exists)
}

func wrapperInstallCmd(update bool) func(fs *flag.FlagSet) func(e *env, args []string) error {
	return func(fs *flag.FlagSet) func(e *env, args []string) error {
		qemuFlag := fs.String("qemu", "", "the qemu-system-x86_64 to run (default: PATH, then where installers put it)")
		return func(e *env, args []string) error {
			if len(args) > 0 {
				return usageErr("usage: amdl wrapper install [--qemu path]")
			}
			h, err := wrapperHome()
			if err != nil {
				return err
			}
			cur, curErr := h.Current()
			if update && curErr != nil {
				return &cliError{Code: "not_installed", exit: exitNotFound, Message: curErr.Error(), Hint: "amdl wrapper install"}
			}
			// Built-in pure-Go Hiro wrapper needs zero downloads or external runtimes.
			useHiro := *qemuFlag == "" && ((update && cur.Hiro()) || (!update && curErr != nil))
			if useHiro {
				if _, err := h.InstallHiro(time.Now()); err != nil {
					return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error()}
				}
				e.note("built-in pure-Go hiro wrapper ready (0 MB downloaded)")
				v := viewOf(h)
				v.Next = "amdl service install (or amdl serve --local) to run it, then amdl wrapper login"
				return e.out.result(v)
			}
			// On supported platforms (darwin/arm64, linux/amd64, windows/amd64),
			// fresh installs and native-lite updates use native-lite without QEMU.
			useNativeLite := *qemuFlag == "" && ((update && cur.NativeLite()) || (!update && h.NativeLiteNext(nativeHost())))
			if useNativeLite {
				pin, source, err := wrapperhost.CurrentNativePin(e.ctx, &http.Client{}, runtime.GOOS, runtime.GOARCH)
				if err != nil {
					return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error(),
						Hint: "download native-runtime-" + wrapperhost.NativePlatformKey(runtime.GOOS, runtime.GOARCH) + ".zip and run amdl wrapper import <zip>"}
				}
				plat, err := pin.Platform(runtime.GOOS, runtime.GOARCH)
				if err != nil {
					return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error()}
				}
				fetcher := wrapperhost.Releases{Client: &http.Client{}}
				rep := e.installReport()
				if curErr == nil && cur.NativeLite() && !cur.NativeLiteIncompatible() && cur.SHA256 == plat.SHA256 {
					e.note("the native-lite runtime from %s is already installed", pin.Commit[:12])
				} else {
					e.progressf("downloading the native-lite runtime (%d MB, commit %s, %s pin) and checking the sha256",
						plat.Size>>20, pin.Commit[:12], source)
					_, err := h.InstallNativeLite(e.ctx, fetcher, pin, runtime.GOOS, runtime.GOARCH, time.Now(), rep.report)
					rep.finish()
					if err != nil {
						return &cliError{Code: "wrapper_download_failed", exit: exitUnavailable, Message: err.Error(),
							Hint: "run it again to resume, or download the native-runtime release asset and run amdl wrapper import <zip>"}
					}
				}
				v := viewOf(h)
				v.Next = "amdl service install (or restart the service) to run it, then amdl wrapper login"
				return e.out.result(v)
			}
			// Legacy Linux native manager or QEMU guest path.
			native := *qemuFlag == "" && curErr == nil && cur.Runner == wrapperhost.NativeRunner
			qemu := ""
			if !native {
				if qemu, err = e.ensureQEMU(*qemuFlag); err != nil {
					return err
				}
			}
			pin, source, err := wrapperhost.CurrentPin(e.ctx, &http.Client{})
			if err != nil {
				return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error(),
					Hint: "download the manager-qemu-guest release asset and run amdl wrapper import <zip>"}
			}
			fetcher := wrapperhost.Releases{Client: &http.Client{}}
			rep := e.installReport()
			switch {
			case curErr == nil && cur.SHA256 == pin.SHA256 && cur.Lite.SHA256 == pin.Lite.SHA256 && h.HasPayload(pin.Lite):
				e.note("the wrapper guest from %s is already installed", pin.Commit[:12])
			case curErr == nil && cur.SHA256 == pin.SHA256 && cur.Lite.SHA256 == pin.Lite.SHA256:
				e.progressf("downloading the wrapper-lite payload (%d MB, commit %s) and checking its sha256", pin.Lite.Size>>20, pin.Lite.Commit[:12])
				err := h.FetchPayload(e.ctx, fetcher, pin.Lite, rep.report)
				rep.finish()
				if err != nil {
					return &cliError{Code: "wrapper_download_failed", exit: exitUnavailable, Message: err.Error(), Hint: "run it again to resume"}
				}
			default:
				size := pin.Size
				what := "the wrapper guest"
				if !h.HasPayload(pin.Lite) {
					size += pin.Lite.Size
					what += " and its wrapper-lite payload"
				}
				e.progressf("downloading %s (%d MB, commit %s, %s pin) and checking the sha256",
					what, size>>20, pin.Commit[:12], source)
				_, err := h.Install(e.ctx, fetcher, pin, native, time.Now(), rep.report)
				rep.finish()
				if err != nil {
					return &cliError{Code: "wrapper_download_failed", exit: exitUnavailable, Message: err.Error(),
						Hint: "run it again to resume, or download the manager-qemu-guest release asset and run amdl wrapper import <zip>"}
				}
			}
			if *qemuFlag != "" {
				if err := h.SetQEMU(qemu); err != nil {
					return err
				}
			}
			v := viewOf(h)
			if v.NativeAvailable {
				v.Next = "native-lite runtime is available (no QEMU needed, keeps signed-in accounts); run: amdl wrapper switch --native"
			} else {
				v.Next = "amdl service install (or restart the service) to run it, then amdl wrapper login"
			}
			return e.out.result(v)
		}
	}
}

func wrapperModeSwitchCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	toNative := fs.Bool("native", false, "switch to the native-lite runtime (no QEMU), migrating signed-in accounts")
	toQEMU := fs.Bool("qemu", false, "switch back to QEMU, restoring any backed-up data.img")
	qemuBin := fs.String("qemu-bin", "", "optional qemu-system-x86_64 path when switching to --qemu")
	return func(e *env, args []string) error {
		if len(args) > 0 || (*toNative == *toQEMU) {
			return usageErr("usage: amdl wrapper switch --native | --qemu [--qemu-bin path]")
		}
		h, err := wrapperHome()
		if err != nil {
			return err
		}
		if *toNative {
			if !nativeHost() {
				return &cliError{Code: "unsupported", exit: exitInput,
					Message: "native-lite is only supported on darwin/arm64, linux/amd64, and windows/amd64"}
			}
			cur, curErr := h.Current()
			if curErr == nil && cur.NativeLite() && !cur.NativeLiteIncompatible() {
				v := viewOf(h)
				v.Next = "already running on the native-lite runtime"
				return e.out.result(v)
			}
			pin, source, err := wrapperhost.CurrentNativePin(e.ctx, &http.Client{}, runtime.GOOS, runtime.GOARCH)
			if err != nil {
				return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error()}
			}
			plat, err := pin.Platform(runtime.GOOS, runtime.GOARCH)
			if err != nil {
				return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error()}
			}
			restore, err := pauseLocalWrapper(h)
			if err != nil {
				return &cliError{Code: "wrapper_busy", exit: exitUnavailable, Message: err.Error(),
					Hint: "stop the running wrapper (amdl wrapper stop) and run this again"}
			}
			defer func() { _ = restore() }()

			fetcher := wrapperhost.Releases{Client: &http.Client{}}
			rep := e.installReport()
			e.progressf("downloading the native-lite runtime (%d MB, commit %s, %s pin) and checking the sha256",
				plat.Size>>20, pin.Commit[:12], source)
			_, mig, err := h.SwitchToNativeLite(e.ctx, fetcher, pin, runtime.GOOS, runtime.GOARCH, time.Now(), func() {
				rep.finish()
				e.progressf("migrating signed-in accounts to native-lite")
			}, rep.report)
			rep.finish()
			if err != nil {
				return &cliError{Code: "wrapper_switch_failed", exit: exitUnavailable, Message: err.Error(),
					Hint: "the previous wrapper and accounts were left intact; run it again to retry"}
			}
			v := viewOf(h)
			v.Migration = &mig
			v.Next = "restart the backend/service to serve on native-lite; QEMU is no longer required"
			return e.out.result(v)
		}

		// Switch back to QEMU.
		qemu, err := e.ensureQEMU(*qemuBin)
		if err != nil {
			return err
		}
		pin, source, err := wrapperhost.CurrentPin(e.ctx, &http.Client{})
		if err != nil {
			return &cliError{Code: "wrapper_unavailable", exit: exitUnavailable, Message: err.Error()}
		}
		restore, err := pauseLocalWrapper(h)
		if err != nil {
			return &cliError{Code: "wrapper_busy", exit: exitUnavailable, Message: err.Error()}
		}
		defer func() { _ = restore() }()
		if err := h.RestoreQEMUBackup(); err != nil {
			return &cliError{Code: "migration_failed", exit: exitUnavailable, Message: err.Error()}
		}
		fetcher := wrapperhost.Releases{Client: &http.Client{}}
		rep := e.installReport()
		size := pin.Size
		if !h.HasPayload(pin.Lite) {
			size += pin.Lite.Size
		}
		e.progressf("downloading the wrapper guest (%d MB, commit %s, %s pin) and checking the sha256",
			size>>20, pin.Commit[:12], source)
		if _, err := h.Install(e.ctx, fetcher, pin, false, time.Now(), rep.report); err != nil {
			rep.finish()
			return &cliError{Code: "wrapper_download_failed", exit: exitUnavailable, Message: err.Error()}
		}
		rep.finish()
		if *qemuBin != "" {
			if err := h.SetQEMU(qemu); err != nil {
				return err
			}
		}
		v := viewOf(h)
		v.Next = "restart the backend/service to serve in QEMU"
		return e.out.result(v)
	}
}

func pauseLocalWrapper(h wrapperhost.Home) (func() error, error) {
	if _, err := h.Current(); err != nil {
		return func() error { return nil }, nil
	}
	wasEnabled := h.Enabled()
	if wasEnabled {
		if err := h.SetEnabled(false); err != nil {
			return nil, err
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, err := h.ReadState()
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			if wasEnabled {
				_ = h.SetEnabled(true)
			}
			return nil, err
		}
		if st.PID == 0 && (st.Mode == "stopped" || st.Mode == "") {
			break
		}
		if time.Now().After(deadline) {
			if wasEnabled {
				_ = h.SetEnabled(true)
			}
			return nil, errors.New("the local wrapper did not stop within 30s")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return func() error {
		if wasEnabled {
			return h.SetEnabled(true)
		}
		return nil
	}, nil
}

func wrapperImportCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) != 1 {
			return usageErr("usage: amdl wrapper import <native-runtime.zip|manager-qemu-guest.zip|dir>")
		}
		h, err := wrapperHome()
		if err != nil {
			return err
		}
		if _, err := h.ImportAuto(args[0], runtime.GOOS, runtime.GOARCH, time.Now()); err != nil {
			return &cliError{Code: "invalid_request", exit: exitInput, Message: err.Error()}
		}
		v := viewOf(h)
		v.Next = "amdl service install (or restart the service) to run it, then amdl wrapper login"
		return e.out.result(v)
	}
}

func wrapperUninstallCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	purge := fs.Bool("purge", false, "also delete the account's disk, which logs it out for good")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl wrapper uninstall [--purge]")
		}
		h, err := wrapperHome()
		if err != nil {
			return err
		}
		if *purge {
			if err := e.confirm("this deletes the local wrapper's account disk; the account has to log in again"); err != nil {
				return err
			}
		}
		if err := h.Uninstall(*purge); err != nil {
			return err
		}
		v := viewOf(h)
		if *purge {
			v.Next = "to remove amdl as well: amdl service uninstall, then delete the amdl binary"
		} else {
			v.Next = "the account's disk is kept for a later amdl wrapper install; until then the backend needs a wrapper elsewhere: " + otherWrapper
		}
		return e.out.result(v)
	}
}

func wrapperSwitchCmd(on bool) func(*flag.FlagSet) func(e *env, args []string) error {
	return func(*flag.FlagSet) func(e *env, args []string) error {
		return func(e *env, args []string) error {
			if len(args) > 0 {
				return usageErr("usage: amdl wrapper start|stop")
			}
			h, err := wrapperHome()
			if err != nil {
				return err
			}
			if _, err := h.Current(); err != nil {
				return &cliError{Code: "not_installed", exit: exitNotFound, Message: err.Error(), Hint: "amdl wrapper install"}
			}
			if err := h.SetEnabled(on); err != nil {
				return err
			}
			e.note("the backend applies this within a few seconds when it runs the wrapper (amdl serve --local, the service or the desktop app)")
			return e.out.result(viewOf(h))
		}
	}
}

func wrapperLogsCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	lines := fs.Int("lines", 100, "how many lines from the end")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl wrapper logs [--lines n]")
		}
		h, err := wrapperHome()
		if err != nil {
			return err
		}
		f, err := os.Open(h.LogPath())
		if err != nil {
			return &cliError{Code: "not_found", exit: exitNotFound, Message: "no wrapper log yet: " + h.LogPath()}
		}
		defer f.Close()
		var tail []string
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			tail = append(tail, sc.Text())
			if len(tail) > *lines {
				tail = tail[1:]
			}
		}
		return e.out.result(map[string]any{"log": h.LogPath(), "lines": tail})
	}
}
