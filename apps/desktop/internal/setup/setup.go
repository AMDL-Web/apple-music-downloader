// Package setup checks what each mode needs and installs what standalone
// mode needs on this computer: ffmpeg and QEMU with the platform's package
// manager, after the user agrees to the exact command, and the wrapper guest
// from the guest artifact (internal/wrapperhost). The Setup's fields belong
// to the UI thread; background work hands its results back through post.
package setup

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"amdl/apps/desktop/internal/ffmpeg"
	"amdl/internal/buildinfo"
	localffmpeg "amdl/internal/local/ffmpeg"
	"amdl/internal/wrapperhost"
)

// State is where a requirement stands.
type State int

// The states, from not looked at to met.
const (
	Unchecked State = iota
	Checking
	// Missing needs an action: an install, a download, a sign-in.
	Missing
	// Working is an action under way.
	Working
	Failed
	Ready
)

// Install is how to put a missing tool on this computer.
type Install struct {
	// Command is what runs, exactly as the user is shown it.
	Command string
	// Args are the program, by its full path, and its arguments, set when
	// the app may run Command for the user once they agree: a package
	// manager that needs no sudo (Homebrew, winget).
	Args []string
	// URL is where to get the package manager or the tool when the app
	// cannot install it.
	URL string
}

// Tool is ffmpeg or QEMU on this computer.
type Tool struct {
	State State
	Path  string
	// Source says where ffmpeg was found: built in, downloaded, system or settings.
	Source string
	// Version is the detected ffmpeg version (e.g. "8.1.4"), when known.
	Version string
	// Outdated is true when a detected ffmpeg is older than RecommendedMajor.
	Outdated bool
	// InvalidOverride is true when an explicit settings override failed lookup.
	InvalidOverride bool
	Err             string
	Install         Install
}

// Deps are what Setup reaches outside the process through, replaced in
// tests.
type Deps struct {
	GOOS    string
	GOARCH  string
	DataDir string
	// LookPath finds a program on PATH; Exists reports a file.
	LookPath func(string) (string, error)
	Exists   func(string) bool
	// FFmpeg finds ffmpeg as the app runs it, from the settings' override.
	FFmpeg func(override string) (path, source string, err error)
	// FFmpegPin returns the compiled-in minimal LGPL FFmpeg pin for goos/goarch.
	FFmpegPin func(goos, goarch string) (ffmpeg.Pin, ffmpeg.PlatformPin, bool)
	// DownloadFFmpeg installs the pinned minimal LGPL FFmpeg under dataDir.
	DownloadFFmpeg func(ctx context.Context, dataDir string, pin ffmpeg.Pin, plat ffmpeg.PlatformPin, report func(wrapperhost.Progress)) (localffmpeg.Record, error)
	// FFmpegVersion probes path -version off the UI thread, when non-nil.
	FFmpegVersion func(ctx context.Context, path string) (string, error)
	// CurrentFFmpegOverride returns the app's current Settings.FFmpeg override
	// on the UI thread so async completions recheck against current settings.
	CurrentFFmpegOverride func() string
	// OnFFmpegChanged runs on the UI thread when an ffmpeg install or download
	// finishes, letting App refresh motion covers and setup state.
	OnFFmpegChanged func()
	Home            wrapperhost.Home
	// NativeHost is whether this computer can run the wrapper natively
	// without QEMU (wrapperhost.NativeHost).
	NativeHost bool
	// Pin names the QEMU guest download; NativePin names the native-lite
	// runtime manifest; Fetcher fetches either.
	Pin       func(context.Context) (wrapperhost.Pin, error)
	NativePin func(context.Context) (wrapperhost.NativePin, error)
	Fetcher   wrapperhost.Fetcher
	// Exec runs args to the end, writing what it prints to out.
	Exec func(ctx context.Context, args []string, out func(string)) error
	// Diagnose tests the amdl at address, as TestServer asks; nil tests it
	// over the network with Diagnose.
	Diagnose func(ctx context.Context, address string) Server
	Now      func() time.Time
}

// Setup is the state of this computer's requirements and of what installs
// them.
type Setup struct {
	post func(func())
	deps Deps

	FFmpeg   Tool
	FFmpegDL FFmpegDownload
	QEMU     Tool
	// Native is whether the wrapper runs, or would install to run, without
	// QEMU (wrapperhost.Home.NativeNext); QEMU is then Ready and not shown.
	Native bool
	Guest  Guest
	// Run is the package manager command running or last run, or nil.
	Run *Run
	// Server is the last finished test of a remote amdl; it stays while
	// the next one runs, until its answer replaces it. Testing is the
	// address under test, or "".
	Server  Server
	Testing string

	checked        time.Time
	updateChecked  time.Time
	testGen        int
	ffmpegVerKey   string
	ffmpegVer      string
	ffmpegOutdated bool
}

// New returns a Setup that hands background results to post, which runs a
// function on the UI thread.
func New(post func(func()), deps Deps) *Setup {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Diagnose == nil {
		deps.Diagnose = func(ctx context.Context, address string) Server {
			return Diagnose(ctx, address, buildinfo.Get().Version)
		}
	}
	return &Setup{post: post, deps: deps}
}

// SystemDeps are the real dependencies: this computer's files and programs,
// with the app's resources for the built-in ffmpeg, dataDir for app-managed
// ffmpeg downloads, and home for the guest.
func SystemDeps(resources, dataDir string, home wrapperhost.Home, fetcher wrapperhost.Fetcher, pin func(context.Context) (wrapperhost.Pin, error)) Deps {
	return Deps{
		GOOS:     runtime.GOOS,
		GOARCH:   runtime.GOARCH,
		DataDir:  dataDir,
		LookPath: exec.LookPath,
		Exists:   exists,
		FFmpeg: func(override string) (string, string, error) {
			p, src, err := ffmpeg.Find(override, resources, dataDir)
			return p, src.String(), err
		},
		FFmpegPin: func(goos, goarch string) (ffmpeg.Pin, ffmpeg.PlatformPin, bool) {
			plat, ok := ffmpeg.BuiltinPin.Platform(goos, goarch)
			return ffmpeg.BuiltinPin, plat, ok
		},
		DownloadFFmpeg: func(ctx context.Context, dir string, pin ffmpeg.Pin, plat ffmpeg.PlatformPin, report func(wrapperhost.Progress)) (localffmpeg.Record, error) {
			return ffmpeg.Install(ctx, dir, pin, plat, report, ffmpeg.InstallOptions{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH})
		},
		FFmpegVersion: ffmpeg.Version,
		Home:          home,
		NativeHost:    wrapperhost.NativeHost(runtime.GOOS, runtime.GOARCH),
		Pin:           pin,
		NativePin: func(ctx context.Context) (wrapperhost.NativePin, error) {
			p, _, err := wrapperhost.CurrentNativePin(ctx, &http.Client{}, runtime.GOOS, runtime.GOARCH)
			return p, err
		},
		Fetcher: fetcher,
		Exec:    execCommand,
		Now:     time.Now,
	}
}

// NativeHost reports whether this computer can run the native-lite wrapper
// without QEMU.
func (s *Setup) NativeHost() bool { return s.deps.NativeHost }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// recheckEvery spaces the checks Check runs when asked again: a tool
// installed in a terminal shows within this.
const recheckEvery = 2 * time.Second

// Check looks again for ffmpeg, QEMU and the guest, unless it did within
// recheckEvery: the files are on this computer, so it answers at once. An
// action under way keeps its state.
func (s *Setup) Check(ffmpegOverride string) {
	now := s.deps.Now()
	if !s.checked.IsZero() && now.Sub(s.checked) < recheckEvery {
		return
	}
	s.checked = now
	s.refreshFFmpegPin()
	if !s.running("ffmpeg") && !s.downloadingFFmpeg() {
		s.FFmpeg = s.findFFmpeg(ffmpegOverride)
	}
	s.Native = s.deps.Home.NativeNext(s.deps.NativeHost)
	if !s.running("QEMU") {
		s.QEMU = s.findQEMU()
	}
	if s.Guest.State != Working {
		s.checkGuest()
	}
}

// Recheck makes the next Check look again at once.
func (s *Setup) Recheck() { s.checked = time.Time{} }

func (s *Setup) running(tool string) bool {
	return s.Run != nil && s.Run.Tool == tool && s.Run.State == Working
}

func (s *Setup) findFFmpeg(override string) Tool {
	p, src, err := s.deps.FFmpeg(override)
	if err == nil {
		t := Tool{State: Ready, Path: p, Source: src}
		if src == ffmpeg.Managed.String() && s.deps.DataDir != "" {
			if rec, ok := ffmpeg.InstalledRecord(s.deps.DataDir); ok && rec.Version != "" {
				t.Version = rec.Version
				t.Outdated = ffmpeg.Outdated(rec.Version)
				return t
			}
		}
		key := ffmpegFileKey(p)
		if s.ffmpegVerKey == key && s.ffmpegVer != "" {
			t.Version = s.ffmpegVer
			t.Outdated = s.ffmpegOutdated
		} else {
			s.probeFFmpegVersion(p, key)
		}
		return t
	}
	t := Tool{State: Missing, Install: s.ffmpegInstall()}
	if override != "" {
		t.Err = err.Error()
		t.InvalidOverride = true
	}
	return t
}

func (s *Setup) findQEMU() Tool {
	if s.Native {
		return Tool{State: Ready}
	}
	configured := ""
	if in, err := s.deps.Home.Current(); err == nil {
		configured = in.QEMU
	}
	p, err := wrapperhost.FindQEMU(configured, s.deps.GOOS, s.deps.LookPath, s.deps.Exists)
	if err == nil {
		return Tool{State: Ready, Path: p}
	}
	cmd, runnable := wrapperhost.QEMUInstall(s.deps.GOOS, s.has)
	t := Tool{State: Missing, Install: s.install(cmd, runnable)}
	if configured != "" {
		t.Err = err.Error()
	}
	return t
}

// managerDirs are where package managers put themselves, tried after PATH:
// an app opened from Finder gets launchd's PATH, which holds none of them.
var managerDirs = map[string][]string{
	"darwin": {"/opt/homebrew/bin", "/usr/local/bin"},
}

// find returns a program's full path, from PATH or managerDirs.
func (s *Setup) find(name string) (string, bool) {
	if p, err := s.deps.LookPath(name); err == nil {
		return p, true
	}
	for _, d := range managerDirs[s.deps.GOOS] {
		if p := filepath.Join(d, name); s.deps.Exists(p) {
			return p, true
		}
	}
	return "", false
}

func (s *Setup) has(name string) bool {
	_, ok := s.find(name)
	return ok
}

// wingetQuiet keeps winget from waiting on a prompt no one sees: the user
// agreed to the command they were shown, which includes these.
const wingetQuiet = " --accept-package-agreements --accept-source-agreements --disable-interactivity"

var firstURL = regexp.MustCompile(`https://\S+`)

// install completes a package manager's command: the app runs it by the
// manager's full path, and winget without prompts.
func (s *Setup) install(cmd string, runnable bool) Install {
	in := Install{Command: cmd}
	if !runnable {
		in.URL = strings.TrimRight(firstURL.FindString(cmd), ",.")
		return in
	}
	if strings.HasPrefix(cmd, "winget ") {
		cmd += wingetQuiet
		in.Command = cmd
	}
	args := strings.Fields(cmd)
	if p, ok := s.find(args[0]); ok {
		args[0] = p
		in.Args = args
	}
	return in
}

// ffmpegInstall is how to install ffmpeg on this computer, after
// wrapperhost.QEMUInstall's choice of package managers.
func (s *Setup) ffmpegInstall() Install {
	switch s.deps.GOOS {
	case "darwin":
		if s.has("brew") {
			return s.install("brew install ffmpeg", true)
		}
		return s.install("install Homebrew from https://brew.sh, then brew install ffmpeg", false)
	case "windows":
		if s.has("winget") {
			return s.install("winget install --id Gyan.FFmpeg -e", true)
		}
		return s.install("install ffmpeg from https://ffmpeg.org/download.html", false)
	}
	for _, w := range []struct{ manager, cmd string }{
		{"apt-get", "sudo apt-get install ffmpeg"},
		{"dnf", "sudo dnf install ffmpeg"},
		{"pacman", "sudo pacman -S ffmpeg"},
		{"apk", "sudo apk add ffmpeg"},
	} {
		if s.has(w.manager) {
			return s.install(w.cmd, false)
		}
	}
	return s.install("install ffmpeg from https://ffmpeg.org/download.html", false)
}
