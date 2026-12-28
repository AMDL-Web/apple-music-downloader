// Package local runs the amdl backend inside a client's own process, on a
// loopback port: the desktop app's standalone mode and `amdl --server embedded`.
// Both keep their files in the same place (Dirs), so one machine has one
// download history, and a runtime file names the backend that is running so a
// second client connects to it instead of opening the same database.
package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"amdl/configs"
	"amdl/internal/buildinfo"
	"amdl/internal/config"
	"amdl/internal/credstore"
	"amdl/internal/db"
	"amdl/internal/server"
)

// appName is the directory name under the user's config, cache and music
// directories; the desktop app's own name, so both use the same files.
const appName = "AMDL"

// Dirs are where an embedded backend keeps its files.
type Dirs struct {
	// Data holds, under server/, the backend's config, hooks, database and
	// runtime file: ~/Library/Application Support/AMDL, %AppData%\AMDL or
	// ~/.config/AMDL.
	Data string
	// Cache holds, under tmp/, the backend's scratch files, which it can
	// resume a track from after a restart.
	Cache string
	// Music is the user's music folder, the default parent of downloads.
	Music string
}

// DefaultDirs returns the per-user directories.
func DefaultDirs() (Dirs, error) {
	data, err := os.UserConfigDir()
	if err != nil {
		return Dirs{}, err
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return Dirs{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Dirs{}, err
	}
	return Dirs{Data: filepath.Join(data, appName), Cache: filepath.Join(cache, appName), Music: filepath.Join(home, "Music")}, nil
}

// AccountsDir holds the native Apple Music accounts state directory.
func (d Dirs) AccountsDir() string { return filepath.Join(d.Data, "accounts") }

// ServerDir holds the embedded backend's files.
func (d Dirs) ServerDir() string { return filepath.Join(d.Data, "server") }

// DBPath is the embedded backend's SQLite database (amdl.db).
func (d Dirs) DBPath() string { return filepath.Join(d.ServerDir(), "db", "amdl.db") }

// DefaultDownloads is where a first start writes unless told otherwise.
func (d Dirs) DefaultDownloads() string { return filepath.Join(d.Music, appName) }

// Backend describes the backend to run in-process.
type Backend struct {
	Dirs Dirs
	// LogOutput receives the backend's console log; nil discards it.
	LogOutput io.Writer
	// LogFile is the file LogOutput writes, recorded in the runtime file.
	LogFile string
	// Console serves the web console next to the API; nil serves the API alone.
	Console http.Handler
	// WASMDir optionally points to a pre-built WebAssembly console bundle directory.
	WASMDir string
	// WASMBaseURL optionally overrides the release download base URL.
	WASMBaseURL string
	// AttachLocal is for in-process consumers only (server.Options.AttachLocal).
	AttachLocal server.AttachLocal
	// CredentialVault optionally provides the OS credential store holding the
	// master key that protects local account credentials at rest.
	CredentialVault credstore.Vault
	// DisableCredentialVault forces file_0600 storage without touching
	// CredentialVault (used for isolated test data directories).
	DisableCredentialVault bool
}

// ConfigPath is the legacy embedded backend config.yaml path.
func (b Backend) ConfigPath() string { return filepath.Join(b.Dirs.ServerDir(), "config.yaml") }

// DBPath is the embedded backend's amdl.db path.
func (b Backend) DBPath() string { return b.Dirs.DBPath() }

// Status summarizes whether this machine's local backend is already initialized
// without mutating files on disk.
type Status struct {
	Configured   bool
	DatabasePath string
	DownloadsDir string
}

// Inspect checks whether this machine's local backend is configured (in amdl.db
// or a not-yet-migrated legacy config.yaml) without creating or modifying any
// files on disk (including older v12 databases). When a bootstrap or override
// config.yaml sets a custom database.path, Inspect probes that database just
// like local startup does.
func Inspect(dirs Dirs) Status {
	dbPath := dirs.DBPath()
	legacyPath := filepath.Join(dirs.ServerDir(), "config.yaml")
	var (
		fileExists   bool
		fileIsGen    bool
		fileCfg      config.Config
		fileExplicit map[string]bool
	)
	if raw, err := os.ReadFile(legacyPath); err == nil {
		fileIsGen = config.IsGeneratedFile(raw)
		if parsed, err := config.ParsePartial(legacyPath, raw, fileIsGen); err == nil {
			fileExists, fileCfg, fileExplicit = true, parsed.Config, parsed.Explicit
		}
		if fileExists && fileExplicit["database.path"] && fileCfg.Database.Path != "" {
			dbPath = fileCfg.Database.Path
		}
	}

	st := Status{DatabasePath: dbPath}
	if initialized, entries, err := db.InspectRuntimeConfig(context.Background(), dbPath); err == nil && (initialized || len(entries) > 0) {
		if cfg, _, applyErr := config.ApplyDBEntries(config.Default(), entries); applyErr == nil {
			st.Configured = true
			st.DownloadsDir = strings.TrimSpace(cfg.Download.DownloadsDir)
			if fileExists && !fileIsGen && fileExplicit["download.downloads_dir"] && strings.TrimSpace(fileCfg.Download.DownloadsDir) != "" {
				st.DownloadsDir = strings.TrimSpace(fileCfg.Download.DownloadsDir)
			}
			return st
		}
	}
	if fileExists && fileIsGen {
		st.Configured = true
		st.DownloadsDir = strings.TrimSpace(fileCfg.Download.DownloadsDir)
	}
	return st
}

// EnsureInitialized verifies or seeds this machine's amdl.db before starting
// a background service (amdl service install). When another backend already
// runs on Dirs it returns nil; otherwise it acquires the directory lock,
// migrates any legacy generated config.yaml, and seeds amdl.db directly
// without creating config.yaml.
func (b Backend) EnsureInitialized(ctx context.Context) (retErr error) {
	if _, ok := Find(ctx, b.Dirs); ok {
		return nil
	}

	l, err := lock(b.Dirs)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := l.Close(); closeErr != nil && retErr == nil {
			retErr = closeErr
		}
	}()

	dbPath := b.Dirs.DBPath()
	legacyPath := b.ConfigPath()
	var (
		legacyCfg      config.Config
		legacyExplicit map[string]bool
		legacyExists   bool
		legacyIsGen    bool
		legacyRaw      []byte
	)
	if raw, readErr := os.ReadFile(legacyPath); readErr == nil {
		legacyExists = true
		legacyIsGen = config.IsGeneratedFile(raw)
		parsed, err := config.ParsePartial(legacyPath, raw, legacyIsGen)
		if err != nil {
			return fmt.Errorf("read %s: %w", legacyPath, err)
		}
		legacyCfg, legacyExplicit, legacyRaw = parsed.Config, parsed.Explicit, raw
		if len(parsed.Dropped) > 0 && b.LogOutput != nil {
			fmt.Fprintf(b.LogOutput, "config.yaml: dropped %s, which this version no longer has (%s)\n", strings.Join(parsed.Dropped, ", "), config.UpgradeGuide)
		}
		if legacyExplicit["database.path"] && legacyCfg.Database.Path != "" {
			dbPath = legacyCfg.Database.Path
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return err
	}
	store, err := db.OpenWith(dbPath, db.Options{DownloadsDir: b.Dirs.DefaultDownloads()})
	if err != nil {
		return err
	}
	defer store.Close()

	// Only import and archive legacy client-generated config.yaml files.
	// Hand-written partial override files stay untouched on disk and never
	// copy their keys into amdl.db.
	if legacyExists && legacyIsGen {
		entries, err := config.EditableEntries(legacyCfg)
		if err != nil {
			return err
		}
		trialCfg, _, err := config.ApplyDBEntries(config.Default(), entries)
		if err != nil {
			return fmt.Errorf("validate legacy %s: %w", legacyPath, err)
		}
		config.ClampLimits(&trialCfg)
		if err := trialCfg.Validate(); err != nil {
			return fmt.Errorf("validate legacy %s: %w", legacyPath, err)
		}
		if _, err := store.ImportLegacyConfig(ctx, entries); err != nil {
			return err
		}
		archiveErr := config.BackupMigration(legacyPath, legacyRaw)
		if archiveErr == nil {
			if sameLocalPath(dbPath, b.Dirs.DBPath()) {
				archiveErr = os.Remove(legacyPath)
			} else {
				archiveErr = config.WriteBootstrapFile(legacyPath, "", dbPath)
			}
		}
		if archiveErr != nil && b.LogOutput != nil {
			fmt.Fprintf(b.LogOutput, "could not archive %s after migration: %v\n", legacyPath, archiveErr)
		}
	}

	_, initialized, err := store.GetConfigMeta(ctx, db.MetaConfigInitialized)
	if err != nil {
		return err
	}
	if !initialized {
		exCfg, err := config.FromExample(configs.Example)
		if err != nil {
			return err
		}
		exCfg.Download.TempDir = filepath.Join(b.Dirs.Cache, "tmp")
		exCfg.Download.DownloadsDir = b.Dirs.DefaultDownloads()
		if err := exCfg.Validate(); err != nil {
			return err
		}
		entries, err := config.EditableEntries(exCfg)
		if err != nil {
			return err
		}
		if _, err := store.SeedInitialConfig(ctx, entries); err != nil {
			return err
		}
	}
	if _, err := store.BackfillClassicAACQualityPriority(ctx); err != nil {
		return err
	}
	return nil
}

func sameLocalPath(a, b string) bool {
	ca := filepath.Clean(filepath.FromSlash(a))
	cb := filepath.Clean(filepath.FromSlash(b))
	if ca == cb || (runtime.GOOS == "windows" && strings.EqualFold(ca, cb)) {
		return true
	}
	absA, errA := filepath.Abs(ca)
	absB, errB := filepath.Abs(cb)
	if errA != nil || errB != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(absA, absB)
	}
	return absA == absB
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // gone after the rename; cleans up after a failure
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Runtime is the runtime file, server/runtime.json: the backend that is
// running on this machine, written once it answers and removed when it stops.
type Runtime struct {
	URL     string    `json:"url"`
	Listen  string    `json:"listen,omitempty"`
	PID     int       `json:"pid"`
	Version string    `json:"version"`
	Started time.Time `json:"started"`
	// Log is the backend's log file, when it writes one.
	Log string `json:"log,omitempty"`
}

// ConnectableAddr turns a wildcard TCP listen address (0.0.0.0:port, [::]:port,
// or :port) into a loopback host:port that local clients can dial on every OS
// (Windows rejects dialing 0.0.0.0 or ::). Specific addresses stay unchanged.
func ConnectableAddr(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if host == "" {
		return net.JoinHostPort("127.0.0.1", port)
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		if ip.To4() != nil {
			return net.JoinHostPort("127.0.0.1", port)
		}
		return net.JoinHostPort("::1", port)
	}
	return addr
}

// IsLoopbackAddr reports whether a TCP host:port targets a loopback interface.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runtimePath(d Dirs) string { return filepath.Join(d.ServerDir(), "runtime.json") }

// ReadRuntimeFile reads server/runtime.json without contacting the backend.
// A record can outlive its process. Use ReadRuntime to check that it answers.
func ReadRuntimeFile(d Dirs) (Runtime, bool) {
	raw, err := os.ReadFile(runtimePath(d))
	if err != nil {
		return Runtime{}, false
	}
	var r Runtime
	if json.Unmarshal(raw, &r) != nil || r.URL == "" {
		return Runtime{}, false
	}
	return r, true
}

// RuntimeFileURL returns the recorded URL without probing its health
// endpoint, or "" when no valid runtime file exists.
func RuntimeFileURL(d Dirs) string {
	r, _ := ReadRuntimeFile(d)
	return r.URL
}

// ReadRuntime returns the runtime file and whether the backend it names
// answers its health check.
func ReadRuntime(ctx context.Context, d Dirs) (Runtime, bool) {
	r, ok := ReadRuntimeFile(d)
	if !ok {
		return Runtime{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	return r, healthy(ctx, r.URL)
}

// Find returns the URL of a backend running on this machine, when the runtime
// file names one that answers its health check.
func Find(ctx context.Context, d Dirs) (string, bool) {
	r, ok := ReadRuntime(ctx, d)
	return r.URL, ok
}

func healthy(ctx context.Context, base string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// ErrBusy means another process holds the data directory's lock: a backend
// runs there or is starting.
var ErrBusy = errors.New("another backend is using this data directory")

// lock takes server/backend.lock, which the process running the backend holds
// for as long as it has the database open; the OS releases it when that
// process exits, however it exits.
func lock(d Dirs) (*os.File, error) {
	if err := os.MkdirAll(d.ServerDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(d.ServerDir(), "backend.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := tryLock(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Running is a backend this process started.
type Running struct {
	// Base is its loopback origin, such as http://127.0.0.1:52011.
	Base   string
	dirs   Dirs
	lock   *os.File
	cancel context.CancelFunc
	done   chan error
	inproc *inprocTransport
}

// Transport returns an in-process http.RoundTripper that dispatches requests
// directly to this running backend's HTTP handler without using TCP loopback.
// It transparently follows POST /api/v1/system/restart across handler swaps
// while the 127.0.0.1 listener stays open for other local clients.
func (r *Running) Transport() http.RoundTripper {
	return r.inproc
}

// healthDeadline bounds how long Start waits for the backend to answer.
const healthDeadline = 30 * time.Second

// Start writes the config and runs the backend on a free loopback port until
// Stop. It returns once the backend answers its health check and the runtime
// file names it, or with the error that ended its startup; ErrBusy when
// another process has the data directory, so the caller can wait for Find.
func (b Backend) Start() (*Running, error) {
	l, err := lock(b.Dirs)
	if err != nil {
		return nil, err
	}
	return b.launch("127.0.0.1:0", l)
}

// lockPoll is how often Serve retries the lock while another backend has it.
// It is a variable only so tests can shorten it.
var lockPoll = time.Second

// Serve runs the backend in the foreground on addr until ctx ends, as amdl
// serve --local does under a service manager. While another process has the
// data directory it waits, so a service that starts while the desktop app
// runs takes over when the app quits instead of failing and restarting.
func (b Backend) Serve(ctx context.Context, addr string) error {
	var l *os.File
	for {
		var err error
		if l, err = lock(b.Dirs); err == nil {
			break
		} else if !errors.Is(err, ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(lockPoll):
		}
	}
	r, err := b.launch(addr, l)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return r.Stop()
	case err := <-r.done:
		r.done <- err // Stop reads it
		if err == nil {
			err = errors.New("the backend stopped on its own")
		}
		_ = r.Stop() // cleans up; the backend's own error is what matters
		return err
	}
}

func (b Backend) launch(addr string, l *os.File) (*Running, error) {
	logOut := b.LogOutput
	if logOut == nil {
		logOut = io.Discard
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		l.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	inproc := &inprocTransport{}
	listenAddr := ln.Addr().String()
	r := &Running{Base: "http://" + ConnectableAddr(listenAddr), dirs: b.Dirs, lock: l, cancel: cancel, done: make(chan error, 1), inproc: inproc}
	go func() { r.done <- b.run(ctx, ln, logOut, inproc.set) }()
	if err := r.waitHealthy(); err != nil {
		_ = r.Stop() // the startup error is what matters
		return nil, err
	}
	rt := Runtime{URL: r.Base, PID: os.Getpid(), Version: buildinfo.Get().Version, // plain fields
		Started: buildinfo.StartedAt, Log: b.LogFile}
	if !IsLoopbackAddr(listenAddr) {
		rt.Listen = listenAddr
	}
	raw, _ := json.Marshal(rt)
	if err := writeAtomic(runtimePath(b.Dirs), raw, 0o600); err != nil {
		_ = r.Stop() // as above
		return nil, err
	}
	return r, nil
}

// run serves the backend on ln until ctx ends. When POST
// /api/v1/system/restart stops it, it listens again on the same address, so
// Base and the runtime file stay right, and runs it again from amdl.db.
func (b Backend) run(ctx context.Context, ln net.Listener, logOut io.Writer, onHandler func(http.Handler)) error {
	defer onHandler(nil)
	addr := ln.Addr().String()
	for {
		err := server.Run(ctx, server.Options{
			ConfigPath:             b.ConfigPath(),
			HooksPath:              filepath.Join(b.Dirs.ServerDir(), "hooks.yaml"),
			DatabasePath:           b.Dirs.DBPath(),
			LocalMode:              true,
			LocalDownloadsDir:      b.Dirs.DefaultDownloads(),
			LocalTempDir:           filepath.Join(b.Dirs.Cache, "tmp"),
			Listener:               ln,
			LogOutput:              logOut,
			Console:                b.Console,
			WASMDir:                b.WASMDir,
			WASMBaseURL:            b.WASMBaseURL,
			AccountsDir:            b.Dirs.AccountsDir(),
			LegacyAccountsDir:      filepath.Join(b.Dirs.Data, "wrapper", "hiro"),
			CredentialVault:        b.CredentialVault,
			DisableCredentialVault: b.DisableCredentialVault,
			OnHandler:              onHandler,
			AttachLocal:            b.AttachLocal,
		})
		if !errors.Is(err, server.ErrRestart) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if ln, err = net.Listen("tcp", addr); err != nil {
			return fmt.Errorf("listen on %s again after a restart: %w", addr, err)
		}
	}
}

func (r *Running) waitHealthy() error {
	deadline := time.Now().Add(healthDeadline)
	for time.Now().Before(deadline) {
		select {
		case err := <-r.done:
			r.done <- err // Stop reads it again
			if err == nil {
				err = errors.New("the backend stopped during startup")
			}
			return err
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ok := healthy(ctx, r.Base)
		cancel()
		if ok {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("the backend did not answer within %s", healthDeadline)
}

// stopDeadline bounds Stop: the backend drains requests and stops its workers,
// which finish the step they are in; unfinished jobs resume on the next start.
const stopDeadline = 20 * time.Second

// Stop shuts the backend down, removes the runtime file when it still names
// this backend, releases the lock and waits up to stopDeadline.
func (r *Running) Stop() error {
	if raw, err := os.ReadFile(runtimePath(r.dirs)); err == nil {
		var rt Runtime
		if json.Unmarshal(raw, &rt) == nil && rt.URL == r.Base {
			_ = os.Remove(runtimePath(r.dirs)) // a stale file is ignored: Find checks health
		}
	}
	r.cancel()
	defer r.lock.Close() // closing the file releases the lock
	select {
	case err := <-r.done:
		r.done <- err // a second Stop returns the same
		if server.Logged(err) {
			return errors.Unwrap(err)
		}
		return err
	case <-time.After(stopDeadline):
		return fmt.Errorf("the backend did not stop within %s", stopDeadline)
	}
}

// logLimit is the size past which OpenLog starts a new log file, keeping the
// previous one as server.log.1.
const logLimit = 10 << 20

// LogPath is the log file of a backend run as a service.
func (d Dirs) LogPath() string { return filepath.Join(d.ServerDir(), "logs", "server.log") }

// OpenLog opens LogPath for appending.
func OpenLog(d Dirs) (*os.File, error) {
	path := d.LogPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if st, err := os.Stat(path); err == nil && st.Size() > logLimit {
		_ = os.Rename(path, path+".1") // on failure the file keeps growing, which is no worse
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
}
