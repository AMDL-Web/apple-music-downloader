package setup

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/ffmpeg"
	localffmpeg "amdl/internal/local/ffmpeg"
	"amdl/internal/wrapperhost"
)

// harness runs a Setup whose posts queue up until the test drains them,
// as the UI thread would run them.
type harness struct {
	*Setup
	q chan func()
}

func newHarness(t *testing.T, deps Deps) *harness {
	t.Helper()
	h := &harness{q: make(chan func(), 1024)}
	if deps.Home.Dir == "" {
		deps.Home = wrapperhost.Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
	}
	if deps.LookPath == nil {
		deps.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	}
	if deps.Exists == nil {
		deps.Exists = func(string) bool { return false }
	}
	if deps.FFmpeg == nil {
		deps.FFmpeg = func(string) (string, string, error) { return "", "", errors.New("ffmpeg not found") }
	}
	h.Setup = New(func(fn func()) { h.q <- fn }, deps)
	return h
}

// until runs posted functions until ok holds, failing after a few seconds.
func (h *harness) until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for !ok() {
		select {
		case fn := <-h.q:
			fn()
		case <-deadline:
			t.Fatalf("waited for %s", what)
		}
	}
}

func files(names ...string) func(string) bool {
	return func(p string) bool {
		for _, n := range names {
			if p == n {
				return true
			}
		}
		return false
	}
}

func TestCheckOffersThePlatformsPackageManager(t *testing.T) {
	// From Finder, Homebrew is off PATH but where it installs itself.
	h := newHarness(t, Deps{GOOS: "darwin", Exists: files("/opt/homebrew/bin/brew")})
	h.Check("")
	if h.FFmpeg.State != Missing || h.FFmpeg.Install.Command != "brew install ffmpeg" ||
		strings.Join(h.FFmpeg.Install.Args, " ") != "/opt/homebrew/bin/brew install ffmpeg" {
		t.Errorf("ffmpeg on a Mac with Homebrew: %+v", h.FFmpeg)
	}
	if h.QEMU.State != Missing || h.QEMU.Install.Command != "brew install qemu" || len(h.QEMU.Install.Args) == 0 {
		t.Errorf("QEMU on a Mac with Homebrew: %+v", h.QEMU)
	}
	if h.Guest.State != Missing || h.Guest.Size != wrapperhost.Builtin.Size+wrapperhost.Builtin.Lite.Size {
		t.Errorf("guest before any install: %+v", h.Guest)
	}

	h = newHarness(t, Deps{GOOS: "darwin"})
	h.Check("")
	if in := h.FFmpeg.Install; in.Args != nil || in.URL != "https://brew.sh" {
		t.Errorf("without Homebrew the app cannot install ffmpeg: %+v", in)
	}

	h = newHarness(t, Deps{GOOS: "windows", LookPath: func(n string) (string, error) {
		if n == "winget" {
			return `C:\Users\me\AppData\Local\Microsoft\WindowsApps\winget.exe`, nil
		}
		return "", errors.New("not found")
	}})
	h.Check("")
	if in := h.QEMU.Install; !strings.Contains(in.Command, "--accept-source-agreements") || !strings.HasSuffix(in.Args[0], "winget.exe") {
		t.Errorf("winget must run without prompts, as shown: %+v", in)
	}

	h = newHarness(t, Deps{GOOS: "linux", LookPath: func(n string) (string, error) {
		if n == "apt-get" {
			return "/usr/bin/apt-get", nil
		}
		return "", errors.New("not found")
	}})
	h.Check("")
	if in := h.FFmpeg.Install; in.Command != "sudo apt-get install ffmpeg" || in.Args != nil {
		t.Errorf("a sudo install is only shown: %+v", in)
	}
}

func TestCheckFindsInstalledTools(t *testing.T) {
	h := newHarness(t, Deps{GOOS: "darwin", Exists: files("/opt/homebrew/bin/qemu-system-x86_64"),
		FFmpeg: func(string) (string, string, error) { return "/opt/homebrew/bin/ffmpeg", "system", nil }})
	h.Check("")
	if h.FFmpeg.State != Ready || h.FFmpeg.Source != "system" || h.QEMU.State != Ready || h.QEMU.Path != "/opt/homebrew/bin/qemu-system-x86_64" {
		t.Errorf("ffmpeg %+v, QEMU %+v", h.FFmpeg, h.QEMU)
	}
}

// installing is a Setup on a Mac with Homebrew whose ffmpeg appears once
// found is set.
func installing(t *testing.T, run func(ctx context.Context, out func(string)) error) (*harness, *bool) {
	found := false
	var mu sync.Mutex
	h := newHarness(t, Deps{GOOS: "darwin", Exists: files("/opt/homebrew/bin/brew"),
		FFmpeg: func(string) (string, string, error) {
			mu.Lock()
			defer mu.Unlock()
			if found {
				return "/opt/homebrew/bin/ffmpeg", "system", nil
			}
			return "", "", errors.New("not found")
		},
		Exec: func(ctx context.Context, args []string, out func(string)) error {
			if args[0] != "/opt/homebrew/bin/brew" {
				return errors.New("ran " + args[0])
			}
			err := run(ctx, out)
			if err == nil {
				mu.Lock()
				found = true
				mu.Unlock()
			}
			return err
		}})
	h.Check("")
	return h, &found
}

func TestInstallStreamsTheOutputThenChecksAgain(t *testing.T) {
	h, _ := installing(t, func(_ context.Context, out func(string)) error {
		out("==> Fetching ffmpeg\n")
		out("####   10.0%\r#########  100.0%\n")
		out("==> Pouring ffmpeg")
		return nil
	})
	h.Install("ffmpeg", "")
	if h.Run == nil || h.Run.State != Working || h.FFmpeg.State != Working {
		t.Fatalf("run %+v, ffmpeg %+v", h.Run, h.FFmpeg)
	}
	h.until(t, "the run to end", func() bool { return h.Run.State != Working })
	want := []string{"==> Fetching ffmpeg", "#########  100.0%", "==> Pouring ffmpeg"}
	if h.Run.State != Ready || strings.Join(h.Run.Lines, "|") != strings.Join(want, "|") {
		t.Errorf("run %v, lines %q, want %q", h.Run.State, h.Run.Lines, want)
	}
	if h.FFmpeg.State != Ready {
		t.Errorf("ffmpeg after its install: %+v", h.FFmpeg)
	}
}

func TestInstallFailsOrIsCanceled(t *testing.T) {
	h, _ := installing(t, func(_ context.Context, out func(string)) error {
		out("Error: no bottle available\n")
		return errors.New("exit status 1")
	})
	h.Install("ffmpeg", "")
	h.until(t, "the run to fail", func() bool { return h.Run.State != Working })
	if h.Run.State != Failed || h.Run.Err != "exit status 1" || h.Run.Lines[0] != "Error: no bottle available" || h.FFmpeg.State != Missing {
		t.Errorf("run %+v, ffmpeg %+v", h.Run, h.FFmpeg)
	}

	h, _ = installing(t, func(ctx context.Context, _ func(string)) error {
		<-ctx.Done()
		return ctx.Err()
	})
	h.Install("ffmpeg", "")
	h.CancelRun()
	h.until(t, "the run to stop", func() bool { return h.Run.State != Working })
	if !h.Run.Canceled || h.FFmpeg.State != Missing {
		t.Errorf("canceled run %+v, ffmpeg %+v", h.Run, h.FFmpeg)
	}
}

// guestZip is a manager-qemu-guest artifact holding the guest's three files.
func guestZip(t *testing.T) ([]byte, wrapperhost.Pin) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, name := range []string{"vmlinuz-lite-qemu", "wrapper-manager-initramfs.cpio.gz", "data.img"} {
		// Stored, not deflated, so the download takes many chunks.
		w, err := z.CreateHeader(&zip.FileHeader{Name: "manager-qemu-guest/" + name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		w.Write(bytes.Repeat([]byte(name), 512))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), wrapperhost.Pin{Artifact: wrapperhost.GuestArtifact, Commit: "bde3335f47a30518e1f53f79cbae94bf76b27fb3",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(buf.Len()), Lite: payloadPin}
}

// payload is the wrapper-lite payload the test pins name, which fetcher
// serves for payloadPin's asset.
var payload = bytes.Repeat([]byte("wrapper-lite"), 300)

var payloadPin = func() wrapperhost.LitePin {
	sum := sha256.Sum256(payload)
	return wrapperhost.LitePin{Artifact: wrapperhost.LiteArtifact, Commit: "1111111111111111", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))}
}()

// clock is a Now that moves a second each time it is read, so no progress
// report falls under reportEvery.
func clock() func() time.Time {
	var n atomic.Int64
	return func() time.Time { return time.Unix(n.Add(1), 0) }
}

// fetcher serves body from an offset in small chunks; hold, when set, is
// closed by the test to let the rest through.
type fetcher struct {
	body    []byte
	offsets []int64
	hold    chan struct{}
	mu      sync.Mutex
}

func (f *fetcher) Fetch(ctx context.Context, a wrapperhost.Asset, offset int64, w io.Writer) error {
	if a.SHA256 == payloadPin.SHA256 {
		_, err := w.Write(payload[offset:])
		return err
	}
	f.mu.Lock()
	f.offsets = append(f.offsets, offset)
	f.mu.Unlock()
	for i := offset; i < int64(len(f.body)); i += 1024 {
		if f.hold != nil && i >= int64(len(f.body))/2 {
			select {
			case <-f.hold:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if _, err := w.Write(f.body[i:min(i+1024, int64(len(f.body)))]); err != nil {
			return err
		}
	}
	return nil
}

func TestInstallGuestDownloadsChecksAndInstalls(t *testing.T) {
	body, pin := guestZip(t)
	f := &fetcher{body: body}
	h := newHarness(t, Deps{GOOS: "darwin", Now: clock(), Fetcher: f, Pin: func(context.Context) (wrapperhost.Pin, error) { return pin, nil }})
	h.Check("")
	h.InstallGuest()
	sawProgress := false
	h.until(t, "the install", func() bool {
		if h.Guest.State == Working && h.Guest.Progress.Done > 0 {
			sawProgress = true
		}
		return h.Guest.State != Working
	})
	if h.Guest.State != Ready || h.Guest.Installed.Commit != pin.Commit || h.Guest.Installed.SHA256 != pin.SHA256 {
		t.Fatalf("guest %+v", h.Guest)
	}
	if !sawProgress || h.Guest.Size != pin.Size+pin.Lite.Size {
		t.Errorf("progress shown %v, size %d want the guest's and its payload's %d", sawProgress, h.Guest.Size, pin.Size+pin.Lite.Size)
	}
	if _, err := os.Stat(h.deps.Home.ImagePath()); err != nil {
		t.Errorf("no account disk after the first install: %v", err)
	}
}

func TestInstallGuestRejectsABadDownload(t *testing.T) {
	body, pin := guestZip(t)
	body[len(body)/2] ^= 0xff
	h := newHarness(t, Deps{Fetcher: &fetcher{body: body}, Pin: func(context.Context) (wrapperhost.Pin, error) { return pin, nil }})
	h.InstallGuest()
	h.until(t, "the install to fail", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Failed || !strings.Contains(h.Guest.Err, "does not match") {
		t.Errorf("guest %+v", h.Guest)
	}
}

func TestCancelGuestKeepsTheDownloadForTheNextTry(t *testing.T) {
	body, pin := guestZip(t)
	f := &fetcher{body: body, hold: make(chan struct{})}
	h := newHarness(t, Deps{Now: clock(), Fetcher: f, Pin: func(context.Context) (wrapperhost.Pin, error) { return pin, nil }})
	h.InstallGuest()
	h.until(t, "half the download", func() bool { return h.Guest.Progress.Done >= pin.Size/2-1024 })
	h.CancelGuest()
	h.until(t, "the cancel", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Missing || h.Guest.Err != "" {
		t.Fatalf("canceled guest %+v", h.Guest)
	}
	close(f.hold)
	h.InstallGuest()
	h.until(t, "the resumed install", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Ready || len(f.offsets) != 2 || f.offsets[1] == 0 {
		t.Errorf("guest %+v, fetched from %v; the second try should resume", h.Guest, f.offsets)
	}
}

func TestPinFailureFailsTheGuest(t *testing.T) {
	h := newHarness(t, Deps{Pin: func(context.Context) (wrapperhost.Pin, error) {
		return wrapperhost.Pin{}, errors.New("no current wrapper download")
	}})
	h.InstallGuest()
	h.until(t, "the failure", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Failed || h.Guest.Err != "no current wrapper download" {
		t.Errorf("guest %+v", h.Guest)
	}
}

// An uninstall keeps the account's disk, and leaves the wrapper enabled for
// the next install, unless it purges, which removes the wrapper's directory.
func TestUninstallGuestKeepsTheAccountDiskUnlessPurged(t *testing.T) {
	body, pin := guestZip(t)
	h := newHarness(t, Deps{Now: clock(), Fetcher: &fetcher{body: body}, Pin: func(context.Context) (wrapperhost.Pin, error) { return pin, nil }})
	home := h.deps.Home
	install := func() {
		h.InstallGuest()
		h.until(t, "the install", func() bool { return h.Guest.State != Working })
		if h.Guest.State != Ready {
			t.Fatalf("guest %+v", h.Guest)
		}
	}
	install()
	h.UninstallGuest(false)
	h.until(t, "the uninstall", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Missing {
		t.Fatalf("after uninstall: %+v", h.Guest)
	}
	if _, err := home.Current(); !errors.Is(err, wrapperhost.ErrNotInstalled) {
		t.Errorf("still installed: %v", err)
	}
	if _, err := os.Stat(home.ImagePath()); err != nil {
		t.Errorf("account disk gone without purge: %v", err)
	}
	if !home.Enabled() {
		t.Error("the wrapper stays stopped for the next install")
	}
	install()
	h.UninstallGuest(true)
	h.until(t, "the purge", func() bool { return h.Guest.State != Working })
	if _, err := os.Stat(home.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("purge left %s: %v", home.Dir, err)
	}
}

// A newer pin shows as an update, and updating installs it.
func TestUpdateGuestInstallsTheNewerPin(t *testing.T) {
	body, pin := guestZip(t)
	current := pin
	h := newHarness(t, Deps{Now: clock(), Fetcher: &fetcher{body: body}, Pin: func(context.Context) (wrapperhost.Pin, error) { return current, nil }})
	h.InstallGuest()
	h.until(t, "the install", func() bool { return h.Guest.State != Working })
	if h.Guest.Latest.Commit != pin.Commit || h.Guest.UpdateAvailable() {
		t.Fatalf("the installed pin shows as an update: %+v", h.Guest)
	}
	current.Commit = "0123456789abcdef0123456789abcdef01234567"
	h.CheckGuestUpdate()
	h.until(t, "the second check", func() bool { return h.Guest.Latest.Commit == current.Commit })
	if !h.Guest.UpdateAvailable() {
		t.Fatalf("no update for a newer pin: %+v", h.Guest)
	}
	h.UpdateGuest()
	h.until(t, "the update", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Ready || h.Guest.Installed.Commit != current.Commit || h.Guest.UpdateAvailable() {
		t.Fatalf("after update: %+v", h.Guest)
	}
}

func TestLegacyGuestUpdatePreservesDiskAndPort(t *testing.T) {
	body, pin := guestZip(t)
	home := wrapperhost.Home{Dir: t.TempDir()}
	old := wrapperhost.Installed{ID: "legacy-lite", Port: 12345}
	raw, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(home.Dir, "installed.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home.ImagePath(), []byte("synthetic legacy state"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, Deps{Home: home, Now: clock(), Fetcher: &fetcher{body: body}, Pin: func(context.Context) (wrapperhost.Pin, error) { return pin, nil }})
	h.Check("")
	// The update is offered before the pin was ever read: this build
	// cannot run the guest at all.
	if !h.Guest.NeedsUpdate() || !h.Guest.UpdateAvailable() {
		t.Fatalf("a bare-lite guest did not offer the update: %+v", h.Guest)
	}
	h.Guest.Latest = pin
	if !h.Guest.UpdateAvailable() {
		t.Fatal("legacy import without commit did not offer manager upgrade")
	}
	h.UpdateGuest()
	h.until(t, "legacy guest update", func() bool { return h.Guest.State != Working })
	in := h.Guest.Installed
	if h.Guest.State != Ready || in.Kind != wrapperhost.ManagerGuest || in.LegacyDisk == "" || in.Port != 12345 || !h.Guest.Replaced || h.Guest.NeedsUpdate() {
		t.Fatalf("updated guest: %+v", h.Guest)
	}
	backup, err := os.ReadFile(filepath.Join(home.Dir, in.LegacyDisk))
	if err != nil || string(backup) != "synthetic legacy state" {
		t.Fatal("legacy disk was lost")
	}
	if !home.Enabled() {
		t.Fatal("enabled guest was not resumed")
	}
}

func TestUpdatePreservesManualStopAndResumesAfterFailure(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprint(enabled), func(t *testing.T) {
			body, pin := guestZip(t)
			current := pin
			h := newHarness(t, Deps{Now: clock(), Fetcher: &fetcher{body: body}, Pin: func(context.Context) (wrapperhost.Pin, error) { return current, nil }})
			h.InstallGuest()
			h.until(t, "install", func() bool { return h.Guest.State != Working })
			if h.Guest.State != Ready {
				t.Fatal(h.Guest.Err)
			}
			h.deps.Home.SetEnabled(enabled)
			current.Commit = "new-manager"
			current.SHA256 = strings.Repeat("a", 64)
			h.Guest.Latest = current
			h.UpdateGuest()
			h.until(t, "failed update", func() bool { return h.Guest.State != Working })
			if h.Guest.State != Failed {
				t.Fatal("invalid guest update did not fail")
			}
			if h.deps.Home.Enabled() != enabled {
				t.Fatal("update changed the wanted running state")
			}
		})
	}
}

func nativeRuntimeZip(t *testing.T, goos, goarch, commit string) ([]byte, wrapperhost.NativePin) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	files := map[string]string{
		"native-runtime/native-lite-server":   "#!/bin/sh\nexit 0\n",
		"native-runtime/runtime/wrapper-main": "fake-wrapper-main",
	}
	for name, content := range files {
		w, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	key := wrapperhost.NativePlatformKey(goos, goarch)
	tag := "runtime-" + commit[:min(12, len(commit))]
	asset := "native-runtime-" + key + ".zip"
	return buf.Bytes(), wrapperhost.NativePin{
		Repo:   wrapperhost.NativeLiteRepo,
		Tag:    tag,
		Commit: commit,
		Platforms: map[string]wrapperhost.NativePlatformPin{
			key: {
				Asset:  asset,
				URL:    "https://example.invalid/" + asset,
				SHA256: hex.EncodeToString(sum[:]),
				Size:   int64(buf.Len()),
			},
		},
	}
}

func TestNativeLiteInstallUpdateAndSwitch(t *testing.T) {
	body1, pin1 := nativeRuntimeZip(t, "darwin", "arm64", "1111111111111111111111111111111111111111")
	body2, pin2 := nativeRuntimeZip(t, "darwin", "arm64", "2222222222222222222222222222222222222222")
	current := pin1
	f := &fetcher{body: body1}
	now := time.Unix(1000, 0)
	h := newHarness(t, Deps{
		GOOS:       "darwin",
		GOARCH:     "arm64",
		NativeHost: true,
		Now:        func() time.Time { now = now.Add(time.Second); return now },
		Fetcher:    f,
		NativePin:  func(context.Context) (wrapperhost.NativePin, error) { return current, nil },
	})
	h.Check("")
	if !h.Native || h.QEMU.State != Ready || h.Guest.State != Missing {
		t.Fatalf("native host check: native=%v qemu=%+v guest=%+v", h.Native, h.QEMU, h.Guest)
	}
	h.InstallGuest()
	h.until(t, "native install", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Ready || !h.Guest.Installed.NativeLite() || h.Guest.Installed.Commit != pin1.Commit {
		t.Fatalf("installed native runtime: %+v", h.Guest)
	}
	if h.Guest.UpdateAvailable() || h.Guest.NativeAvailable(h.NativeHost()) {
		t.Fatalf("fresh native install should not report update or switch available: %+v", h.Guest)
	}

	// Update to newer native-lite commit.
	current = pin2
	f.body = body2
	now = now.Add(updateEvery + time.Second)
	h.CheckGuestUpdate()
	h.until(t, "native update check", func() bool { return h.Guest.LatestNative.Commit == pin2.Commit })
	if !h.Guest.UpdateAvailable() {
		t.Fatalf("expected UpdateAvailable for newer native commit: %+v", h.Guest)
	}
	h.UpdateGuest()
	h.until(t, "native update", func() bool { return h.Guest.State != Working })
	if h.Guest.State != Ready || h.Guest.Installed.Commit != pin2.Commit || h.Guest.UpdateAvailable() {
		t.Fatalf("after native update: %+v", h.Guest)
	}

	// SwitchToNative from an existing QEMU manager install.
	qemuBody, qemuPin := guestZip(t)
	h2 := newHarness(t, Deps{
		GOOS:       "darwin",
		GOARCH:     "arm64",
		NativeHost: true,
		Now:        clock(),
		Fetcher:    &fetcher{body: qemuBody},
		Pin:        func(context.Context) (wrapperhost.Pin, error) { return qemuPin, nil },
		NativePin:  func(context.Context) (wrapperhost.NativePin, error) { return pin1, nil },
	})
	// Install QEMU first (explicitly via internal installGuest to simulate existing QEMU user).
	h2.installGuest()
	h2.until(t, "qemu install", func() bool { return h2.Guest.State != Working })
	if h2.Guest.State != Ready || h2.Guest.Installed.NativeLite() || !h2.Guest.NativeAvailable(h2.NativeHost()) {
		t.Fatalf("qemu install before switch: %+v", h2.Guest)
	}
	// Remove synthetic non-ext4 data.img so MigrateAccountsToNativeLite sees a clean empty disk.
	_ = os.Remove(h2.deps.Home.ImagePath())
	h2.deps.Fetcher = &fetcher{body: body1}
	h2.SwitchToNative()
	h2.until(t, "switch to native", func() bool { return h2.Guest.State != Working })
	if h2.Guest.State != Ready || !h2.Guest.Installed.NativeLite() || h2.Guest.NativeAvailable(h2.NativeHost()) {
		t.Fatalf("after SwitchToNative: %+v", h2.Guest)
	}
}

func TestDownloadFFmpegLifecycleCancelStaleCallbackAndInvalidOverride(t *testing.T) {
	pin := ffmpeg.Pin{
		Repo:    ffmpeg.BuildsRepo,
		Tag:     "ffmpeg-8.1.4-amdl.1",
		Version: "8.1.4",
		License: ffmpeg.LicenseName,
	}
	plat := ffmpeg.PlatformPin{
		Asset:  "ffmpeg-8.1.4-darwin-arm64.zip",
		URL:    "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/ffmpeg-8.1.4-amdl.1/ffmpeg-8.1.4-darwin-arm64.zip",
		SHA256: strings.Repeat("a", 64),
		Size:   5 << 20,
	}

	var installed atomic.Bool
	var changed int
	var override string
	firstStarted := make(chan struct{})
	firstRelease := make(chan struct{})
	var attempts atomic.Int32

	h := newHarness(t, Deps{
		GOOS:     "darwin",
		GOARCH:   "arm64",
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Exists:   func(string) bool { return false },
		Now:      clock(),
		FFmpeg: func(ov string) (string, string, error) {
			if ov != "" {
				return "", "settings", errors.New("missing override")
			}
			if installed.Load() {
				return "/data/ffmpeg/versions/v1/ffmpeg", "downloaded", nil
			}
			return "", "system", ffmpeg.ErrNotFound
		},
		FFmpegPin: func(goos, goarch string) (ffmpeg.Pin, ffmpeg.PlatformPin, bool) {
			if goos == "darwin" && goarch == "arm64" {
				return pin, plat, true
			}
			return ffmpeg.Pin{}, ffmpeg.PlatformPin{}, false
		},
		CurrentFFmpegOverride: func() string { return override },
		OnFFmpegChanged:       func() { changed++ },
		DownloadFFmpeg: func(ctx context.Context, dataDir string, p ffmpeg.Pin, pl ffmpeg.PlatformPin, report func(wrapperhost.Progress)) (localffmpeg.Record, error) {
			n := attempts.Add(1)
			report(wrapperhost.Progress{Phase: wrapperhost.Downloading, Done: pl.Size / 2, Total: pl.Size})
			if n == 1 {
				close(firstStarted)
				<-ctx.Done()
				<-firstRelease
				// Emit a stale progress callback after cancel to ensure gen rejects it.
				report(wrapperhost.Progress{Phase: wrapperhost.Downloading, Done: 123, Total: pl.Size})
				return localffmpeg.Record{}, ctx.Err()
			}
			report(wrapperhost.Progress{Phase: wrapperhost.Verifying, Done: pl.Size, Total: pl.Size})
			report(wrapperhost.Progress{Phase: wrapperhost.Unpacking, Done: pl.Size, Total: pl.Size})
			installed.Store(true)
			return localffmpeg.Record{Version: p.Version, Tag: p.Tag}, nil
		},
	})

	// Invalid explicit override blocks DownloadFFmpeg until cleared.
	override = "/bad/ffmpeg"
	h.Check(override)
	if !h.FFmpeg.InvalidOverride || h.FFmpeg.State != Missing {
		t.Fatalf("invalid override state: %+v", h.FFmpeg)
	}
	h.DownloadFFmpeg()
	if h.FFmpegDL.State == Working {
		t.Fatal("DownloadFFmpeg started despite invalid override")
	}

	// Clear override and start attempt 1, then cancel and immediately start attempt 2.
	override = ""
	h.Recheck()
	h.Check("")
	if !h.FFmpegDL.Available || h.FFmpegDL.Size != plat.Size {
		t.Fatalf("FFmpegDL not ready: %+v", h.FFmpegDL)
	}

	h.DownloadFFmpeg()
	<-firstStarted
	h.CancelFFmpegDownload()
	// Allow attempt 1 to complete in background while attempt 2 starts.
	close(firstRelease)
	h.until(t, "cancel attempt 1", func() bool { return h.FFmpegDL.State != Working })
	if h.FFmpegDL.State != Missing || changed != 0 {
		t.Fatalf("after cancel: dl=%+v changed=%d", h.FFmpegDL, changed)
	}

	// Attempt 2 succeeds and fires OnFFmpegChanged.
	h.DownloadFFmpeg()
	h.until(t, "download attempt 2", func() bool { return h.FFmpeg.State == Ready && h.FFmpegDL.State != Working })
	if h.FFmpeg.Source != "downloaded" || changed != 1 {
		t.Fatalf("after download: ffmpeg=%+v changed=%d", h.FFmpeg, changed)
	}
}

func TestSetupCloseCancelsFFmpegDownloadAndPackageManagerCallsOnChanged(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	pin := ffmpeg.Pin{Tag: "ffmpeg-8.1.4-amdl.1", Version: "8.1.4"}
	plat := ffmpeg.PlatformPin{Asset: "a.zip", URL: "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/t/a.zip", SHA256: strings.Repeat("b", 64), Size: 1024}

	h := newHarness(t, Deps{
		GOOS:     "darwin",
		GOARCH:   "arm64",
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Exists:   func(string) bool { return false },
		Now:      clock(),
		FFmpeg:   func(string) (string, string, error) { return "", "system", ffmpeg.ErrNotFound },
		FFmpegPin: func(string, string) (ffmpeg.Pin, ffmpeg.PlatformPin, bool) {
			return pin, plat, true
		},
		DownloadFFmpeg: func(ctx context.Context, _ string, _ ffmpeg.Pin, _ ffmpeg.PlatformPin, _ func(wrapperhost.Progress)) (localffmpeg.Record, error) {
			close(started)
			<-ctx.Done()
			close(canceled)
			return localffmpeg.Record{}, ctx.Err()
		},
	})
	h.Check("")
	h.DownloadFFmpeg()
	<-started
	h.Close()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not cancel in-flight ffmpeg download")
	}

	// Package manager ffmpeg install also fires OnFFmpegChanged.
	var changed int
	h2 := newHarness(t, Deps{
		GOOS: "darwin",
		LookPath: func(name string) (string, error) {
			if name == "brew" {
				return "/opt/homebrew/bin/brew", nil
			}
			return "", errors.New("not found")
		},
		Exists:          func(string) bool { return false },
		Now:             clock(),
		FFmpeg:          func(string) (string, string, error) { return "", "system", ffmpeg.ErrNotFound },
		Exec:            func(context.Context, []string, func(string)) error { return nil },
		OnFFmpegChanged: func() { changed++ },
	})
	h2.Check("")
	h2.Install("ffmpeg", "")
	h2.until(t, "brew install ffmpeg", func() bool { return h2.Run != nil && h2.Run.State != Working })
	if changed != 1 {
		t.Fatalf("package manager ffmpeg install changed=%d, want 1", changed)
	}
}

func TestFFmpegVersionProbeRetriesAfterFailureAndDetectsInPlaceUpgrade(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(bin, []byte("v7"), 0o755); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	h := newHarness(t, Deps{
		GOOS:     "linux",
		GOARCH:   "amd64",
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
		Exists:   func(string) bool { return false },
		Now:      clock(),
		FFmpeg:   func(string) (string, string, error) { return bin, "system", nil },
		FFmpegVersion: func(context.Context, string) (string, error) {
			switch calls.Add(1) {
			case 1:
				return "", errors.New("transient error")
			case 2:
				return "7.0.2", nil
			default:
				return "8.1.4", nil
			}
		},
	})

	// Probe 1 fails: cache key must be cleared so the next Check retries.
	h.Check("")
	h.until(t, "probe 1 fail", func() bool { return calls.Load() == 1 && h.ffmpegVerKey == "" })

	// Probe 2 succeeds with 7.0.2 (outdated).
	h.Recheck()
	h.Check("")
	h.until(t, "probe 2 outdated", func() bool { return h.FFmpeg.Version == "7.0.2" && h.FFmpeg.Outdated })

	// In-place upgrade replaces file at the same path (different size/mtime): re-probes to 8.1.4.
	if err := os.WriteFile(bin, []byte("upgraded-v8-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.Recheck()
	h.Check("")
	h.until(t, "probe 3 upgraded", func() bool { return h.FFmpeg.Version == "8.1.4" && !h.FFmpeg.Outdated })
}
