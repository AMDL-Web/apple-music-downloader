package setup

import (
	"context"
	"errors"
	"os"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/wrapperhost"
)

// Guest is the wrapper guest this computer runs in QEMU, or its manager run
// natively (Setup.Native).
type Guest struct {
	State     State
	Installed wrapperhost.Installed
	// Size is the download's size in bytes, the guest's and, unless it is
	// here, its payload's: the pin's once a download started, the built-in
	// pin's before.
	Size     int64
	Progress wrapperhost.Progress
	// Rate is the download's speed in bytes per second, smoothed.
	Rate float64
	Err  string
	// Latest is the QEMU guest the pin names now, once CheckGuestUpdate read
	// it; LatestNative is the native-lite pin when running native-lite.
	Latest       wrapperhost.Pin
	LatestNative wrapperhost.NativePin
	// Removing is an uninstall under way, as opposed to a download.
	Removing bool
	// Migrating is set while SwitchToNative copies existing accounts into the
	// newly installed native-lite runtime.
	Migrating bool
	// Migrated is the number of accounts copied by the last SwitchToNative.
	Migrated int
	// Replaced is an install over a guest this build cannot run (NeedsUpdate):
	// the backend that is running started without a wrapper, and starts
	// again to run the new one.
	Replaced bool

	cancel  context.CancelFunc
	sampled time.Time
	sampleN int64
}

func (s *Setup) checkGuest() {
	in, err := s.deps.Home.Current()
	switch {
	case err == nil:
		s.Guest = Guest{State: Ready, Installed: in}
	case errors.Is(err, wrapperhost.ErrNotInstalled):
		if s.Guest.State != Failed {
			s.Guest = Guest{State: Missing}
		}
	default:
		s.Guest = Guest{State: Failed, Err: err.Error()}
	}
	if s.Guest.Size == 0 && !s.deps.EnableHiro {
		if s.Native {
			if plat, err := wrapperhost.BuiltinNative.Platform(s.deps.GOOS, s.deps.GOARCH); err == nil && plat.Size > 0 {
				s.Guest.Size = plat.Size
			} else {
				s.Guest.Size = 32 << 20
			}
		} else {
			s.Guest.Size = wrapperhost.Builtin.Size
			if !s.deps.Home.HasPayload(wrapperhost.Builtin.Lite) {
				s.Guest.Size += wrapperhost.Builtin.Lite.Size
			}
		}
	}
}

// reportEvery spaces the download progress handed to the UI thread.
const reportEvery = 100 * time.Millisecond

// InstallGuest downloads the current wrapper runtime (native-lite on supported
// hosts, or the QEMU manager guest otherwise), checks its sha256 and installs
// it, resuming a download a failure or a cancel left.
func (s *Setup) InstallGuest() {
	if s.deps.EnableHiro {
		s.installHiro()
		return
	}
	if s.deps.Home.NativeLiteNext(s.deps.NativeHost) {
		s.installNativeLite(false)
		return
	}
	s.installGuest()
}

func (s *Setup) installHiro() {
	if s.Guest.State == Working {
		return
	}
	g := &s.Guest
	replaces := g.NeedsUpdate()
	*g = Guest{State: Working}
	go func() {
		resume, err := s.pauseGuest()
		var in wrapperhost.Installed
		if err == nil {
			in, err = s.deps.Home.InstallHiro(s.deps.Now())
		}
		if resume != nil {
			err = errors.Join(err, resume())
		}
		s.post(func() {
			if err != nil {
				*g = Guest{State: Failed, Err: err.Error()}
				return
			}
			*g = Guest{State: Ready, Installed: in, Replaced: replaces}
			s.Recheck()
		})
	}()
}

// SwitchToNative downloads the pinned native-lite runtime and migrates
// existing signed-in accounts from the installed QEMU disk or legacy Linux
// native directory without requiring a fresh login.
func (s *Setup) SwitchToNative() {
	if !s.deps.NativeHost {
		return
	}
	s.installNativeLite(true)
}

// installNativeLite downloads and installs the native-lite runtime, optionally
// migrating existing accounts from QEMU or legacy Linux native storage.
func (s *Setup) installNativeLite(migrate bool) {
	if s.Guest.State == Working {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &s.Guest
	replaces := g.NeedsUpdate() || migrate
	*g = Guest{State: Working, Size: g.Size, Progress: wrapperhost.Progress{Phase: wrapperhost.Downloading}, cancel: cancel}
	var last time.Time
	report := func(p wrapperhost.Progress) {
		now := s.deps.Now()
		if p.Phase == wrapperhost.Downloading && p.Done < p.Total && now.Sub(last) < reportEvery {
			return
		}
		last = now
		s.post(func() {
			if g.State == Working && g.cancel != nil {
				g.update(p, now)
			}
		})
	}
	go func() {
		var (
			npin     wrapperhost.NativePin
			plat     wrapperhost.NativePlatformPin
			in       wrapperhost.Installed
			resume   func() error
			migrated int
			err      error
		)
		if s.deps.NativePin == nil {
			err = errors.New(locales.SetupErrNoNativePin())
		} else {
			npin, err = s.deps.NativePin(ctx)
		}
		if err == nil {
			plat, err = npin.Platform(s.deps.GOOS, s.deps.GOARCH)
		}
		if err == nil {
			s.post(func() {
				if g.State == Working {
					g.Size = plat.Size
				}
			})
			resume, err = s.pauseGuest()
		}
		if err == nil {
			if migrate {
				var mig wrapperhost.MigrationResult
				in, mig, err = s.deps.Home.SwitchToNativeLite(ctx, s.deps.Fetcher, npin, s.deps.GOOS, s.deps.GOARCH, s.deps.Now(), func() {
					s.post(func() {
						if g.State == Working {
							g.Migrating = true
						}
					})
				}, report)
				migrated = mig.Accounts
			} else {
				in, err = s.deps.Home.InstallNativeLite(ctx, s.deps.Fetcher, npin, s.deps.GOOS, s.deps.GOARCH, s.deps.Now(), report)
			}
		}
		canceled := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		if resume != nil {
			err = errors.Join(err, resume())
		}
		s.post(func() {
			size := g.Size
			switch {
			case err == nil:
				*g = Guest{State: Ready, Installed: in, Size: size, LatestNative: npin, Replaced: replaces, Migrated: migrated}
				s.Recheck()
			case canceled:
				*g = Guest{Size: size}
				s.checkGuest()
			default:
				*g = Guest{State: Failed, Err: err.Error(), Size: size}
			}
		})
	}()
}

// installGuest stops the guest before replacing any files, then restores
// whether it was enabled, including after a canceled or failed install.
func (s *Setup) installGuest() {
	if s.Guest.State == Working {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g := &s.Guest
	replaces := g.NeedsUpdate()
	keepLegacyNative := g.Installed.Runner == wrapperhost.NativeRunner
	*g = Guest{State: Working, Size: g.Size, Progress: wrapperhost.Progress{Phase: wrapperhost.Downloading}, cancel: cancel}
	var last time.Time
	report := func(p wrapperhost.Progress) {
		now := s.deps.Now()
		if p.Phase == wrapperhost.Downloading && p.Done < p.Total && now.Sub(last) < reportEvery {
			return
		}
		last = now
		s.post(func() {
			if g.State == Working && g.cancel != nil {
				g.update(p, now)
			}
		})
	}
	go func() {
		pin, err := s.deps.Pin(ctx)
		var in wrapperhost.Installed
		var resume func() error
		if err == nil {
			resume, err = s.pauseGuest()
		}
		if err == nil {
			size := pin.Size
			if !s.deps.Home.HasPayload(pin.Lite) {
				size += pin.Lite.Size
			}
			s.post(func() {
				if g.State == Working {
					g.Size = size
				}
			})
			in, err = s.deps.Home.Install(ctx, s.deps.Fetcher, pin, keepLegacyNative, s.deps.Now(), report)
		}
		canceled := errors.Is(ctx.Err(), context.Canceled)
		cancel()
		if resume != nil {
			err = errors.Join(err, resume())
		}
		s.post(func() {
			size := g.Size
			switch {
			case err == nil:
				*g = Guest{State: Ready, Installed: in, Size: size, Latest: pin, Replaced: replaces}
				s.Recheck()
			case canceled:
				*g = Guest{State: Missing, Size: size}
			default:
				*g = Guest{State: Failed, Err: err.Error(), Size: size}
			}
		})
	}()
}

// update takes a progress report, keeping the speed as a moving average
// over the reports of the last seconds.
func (g *Guest) update(p wrapperhost.Progress, now time.Time) {
	if p.Phase == wrapperhost.Downloading && !g.sampled.IsZero() {
		if dt := now.Sub(g.sampled).Seconds(); dt > 0 && p.Done >= g.sampleN {
			rate := float64(p.Done-g.sampleN) / dt
			if g.Rate == 0 {
				g.Rate = rate
			} else {
				g.Rate = 0.8*g.Rate + 0.2*rate
			}
		}
	}
	g.Progress, g.sampled, g.sampleN = p, now, p.Done
	if p.Total > 0 {
		g.Size = p.Total
	}
}

// CancelGuest stops the download under way; the next InstallGuest resumes
// it.
func (s *Setup) CancelGuest() {
	if s.Guest.cancel != nil {
		s.Guest.cancel()
	}
}

// ImportGuest installs a native-runtime or manager guest zip or directory.
func (s *Setup) ImportGuest(path string) {
	if s.Guest.State == Working {
		return
	}
	g := &s.Guest
	*g = Guest{State: Working, Size: g.Size, Progress: wrapperhost.Progress{Phase: wrapperhost.Unpacking}}
	go func() {
		resume, err := s.pauseGuest()
		var in wrapperhost.Installed
		if err == nil {
			in, err = s.deps.Home.ImportAuto(path, s.deps.GOOS, s.deps.GOARCH, s.deps.Now())
		}
		if resume != nil {
			err = errors.Join(err, resume())
		}
		s.post(func() {
			if err != nil {
				*g = Guest{State: Failed, Err: err.Error(), Size: g.Size}
				return
			}
			*g = Guest{State: Ready, Installed: in, Size: g.Size}
			s.Recheck()
		})
	}()
}

// StartGuest lets a stopped guest run again: the backend's supervisor
// boots it within a few seconds.
func (s *Setup) StartGuest() error { return s.deps.Home.SetEnabled(true) }

// GuestLog is the guest's console log.
func (s *Setup) GuestLog() string { return s.deps.Home.LogPath() }

// NativeAvailable reports whether this host can switch its installed QEMU or
// legacy native wrapper to native-lite.
func (g Guest) NativeAvailable(nativeHost bool) bool {
	return g.State == Ready && nativeHost && !g.Installed.NativeLite() && !g.Installed.Hiro()
}

// UpdateAvailable reports whether the installed runtime can update: always for
// one this build cannot run (NeedsUpdate), whose update reads the pin itself,
// and else when CheckGuestUpdate found a build newer than the one installed,
// or a guest that pins another wrapper-lite payload. A local import with no
// commit is not compared.
func (g Guest) UpdateAvailable() bool {
	if g.NeedsUpdate() {
		return true
	}
	if g.State != Ready || g.Installed.Commit == "" {
		return false
	}
	if g.Installed.NativeLite() {
		return g.LatestNative.Commit != "" && g.LatestNative.Commit != g.Installed.Commit
	}
	return g.Latest.Commit != "" && (g.Latest.Commit != g.Installed.Commit || g.Latest.Lite.SHA256 != g.Installed.Lite.SHA256)
}

// NeedsUpdate reports an installed runtime this build cannot run, such as a
// bare-lite guest from before the manager or a protocol-v1 native-lite runtime:
// the backend runs no wrapper until it updates.
func (g Guest) NeedsUpdate() bool {
	return g.State == Ready && g.Installed.NeedsUpdate()
}

// CheckGuestUpdate reads the current pin, at most once every updateEvery.
func (s *Setup) CheckGuestUpdate() {
	if s.Guest.State != Ready || s.Guest.Installed.Hiro() || s.deps.Now().Sub(s.updateChecked) < updateEvery {
		return
	}
	s.updateChecked = s.deps.Now()
	isNative := s.Guest.Installed.NativeLite()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if isNative {
			if s.deps.NativePin == nil {
				return
			}
			npin, err := s.deps.NativePin(ctx)
			if err != nil {
				return
			}
			s.post(func() {
				if s.Guest.State == Ready {
					s.Guest.LatestNative = npin
				}
			})
			return
		}
		pin, err := s.deps.Pin(ctx)
		if err != nil {
			return // no answer is no update; the next check asks again
		}
		s.post(func() {
			if s.Guest.State == Ready {
				s.Guest.Latest = pin
			}
		})
	}()
}

// updateEvery spaces the reads of the current pin.
const updateEvery = 10 * time.Minute

// UpdateGuest installs the current runtime over the one installed, keeping
// signed-in accounts, then restores its running state.
func (s *Setup) UpdateGuest() {
	if !s.Guest.UpdateAvailable() {
		return
	}
	if s.Guest.Installed.NativeLite() {
		s.installNativeLite(false)
		return
	}
	s.InstallGuest()
}

// StopGuest stops the running guest; StartGuest lets it run again.
func (s *Setup) StopGuest() error { return s.deps.Home.SetEnabled(false) }

// stopWait bounds how long a stop waits for the guest to exit.
const stopWait = 30 * time.Second

// waitStopped waits until no guest process runs, as the supervisor reports
// it, or stopWait passes.
func (s *Setup) waitStopped() error {
	deadline := time.Now().Add(stopWait)
	for {
		st, err := s.deps.Home.ReadState()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if st.PID == 0 && (st.Mode == "stopped" || st.Mode == "") {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New(locales.SetupErrWrapperDidNotStop(stopWait.String()))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// pauseGuest protects old disks from replacement while QEMU still writes.
func (s *Setup) pauseGuest() (func() error, error) {
	if _, err := s.deps.Home.Current(); errors.Is(err, wrapperhost.ErrNotInstalled) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	enabled := s.deps.Home.Enabled()
	if err := s.StopGuest(); err != nil {
		return nil, err
	}
	resume := func() error {
		if enabled {
			return s.StartGuest()
		}
		return nil
	}
	if err := s.waitStopped(); err != nil {
		return resume, err
	}
	return resume, nil
}

// UninstallGuest stops the guest and removes it. With purge it also deletes
// the account's disk, so the account has to log in again after a new
// install; without it the disk stays for the next install, which runs at
// once.
func (s *Setup) UninstallGuest(purge bool) {
	if s.Guest.State != Ready {
		return
	}
	g := &s.Guest
	*g = Guest{State: Working, Size: g.Size, Removing: true}
	go func() {
		err := s.StopGuest()
		if err == nil {
			err = s.waitStopped()
		}
		if err == nil {
			err = s.deps.Home.Uninstall(purge)
		}
		if err == nil && !purge {
			err = s.StartGuest()
		}
		s.post(func() {
			if err != nil {
				*g = Guest{State: Failed, Err: err.Error(), Size: g.Size}
				return
			}
			*g = Guest{State: Missing, Size: g.Size}
			s.Recheck()
		})
	}()
}
