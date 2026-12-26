package wasmconsole

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"amdl/internal/buildinfo"
)

// DefaultBaseURL is the GitHub Releases download prefix for official AMDL
// WASM console archives (amdl-wasm_<version>.tar.gz + SHA256SUMS).
const DefaultBaseURL = "https://github.com/AMDL-Web/apple-music-downloader/releases/download"

const (
	maxArchiveBytes  = 48 << 20 // compressed .tar.gz ceiling
	maxFileBytes     = 64 << 20 // single extracted file ceiling
	maxTotalBytes    = 80 << 20 // total extracted directory ceiling
	checksumMaxBytes = 256 << 10
	managedMarker    = ".amdl-wasm-managed"
)

// State describes the availability of the WebAssembly console on this server.
type State string

const (
	StateReady           State = "ready"
	StateNotInstalled    State = "not_installed"
	StateUpdateAvailable State = "update_available"
	StateDownloading     State = "downloading"
	StateUnavailable     State = "unavailable"
	StateError           State = "error"
)

// Status is the JSON snapshot returned by GET /api/v1/system/wasm and
// POST /api/v1/system/wasm/install.
type Status struct {
	State            State  `json:"state"`
	Version          string `json:"version"`
	InstalledVersion string `json:"installed_version,omitempty"`
	CanInstall       bool   `json:"can_install"`
	Source           string `json:"source"` // "custom_dir", "managed", or "none"
	Stage            string `json:"stage,omitempty"`
	DownloadedBytes  int64  `json:"downloaded_bytes,omitempty"`
	TotalBytes       int64  `json:"total_bytes,omitempty"`
	BundleBytes      int64  `json:"bundle_bytes,omitempty"`
	Error            string `json:"error,omitempty"`
}

// Options configures a Manager.
type Options struct {
	// Version is the running backend version (e.g. "v2.6.0" or "dev").
	Version string
	// CustomDir overrides ManagedDir with an explicit pre-built bundle
	// directory (--wasm-dir / AMDL_WASM_DIR). Manager never downloads into or
	// overwrites CustomDir.
	CustomDir string
	// ManagedDir is the writable directory where on-demand downloads are stored
	// (typically <dataDir>/wasm).
	ManagedDir string
	// BaseURL overrides DefaultBaseURL for mirrors or tests.
	BaseURL string
	// ProxyURL optionally returns the configured proxy URL (e.g. catalog.proxy)
	// used when downloading the release bundle.
	ProxyURL func() *url.URL
	// HTTPClient optionally overrides the client used for downloads (tests).
	HTTPClient *http.Client
	// Logger receives install diagnostics; nil uses slog.Default().
	Logger *slog.Logger
}

// Manager coordinates serving and on-demand installation of the WASM console.
type Manager struct {
	version    string
	customDir  string
	managedDir string
	baseURL    string
	proxyURL   func() *url.URL
	httpClient *http.Client
	logger     *slog.Logger

	mu                 sync.Mutex
	activeDir          string
	activeManifest     Manifest
	hasActive          bool
	installedVersion   string
	customManifestMod  time.Time
	customManifestSize int64
	downloading        bool
	stage              string
	downloadedBytes    int64
	totalBytes         int64
	lastErr            string

	cancelMu sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// NewManager creates a Manager and inspects any already-present bundle on disk.
func NewManager(opts Options) *Manager {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	m := &Manager{
		version:    strings.TrimSpace(opts.Version),
		customDir:  strings.TrimSpace(opts.CustomDir),
		managedDir: strings.TrimSpace(opts.ManagedDir),
		baseURL:    baseURL,
		proxyURL:   opts.ProxyURL,
		httpClient: opts.HTTPClient,
		logger:     log,
	}
	m.refreshLocked()
	return m
}

// Close cancels any in-flight download and waits for it to stop.
func (m *Manager) Close() {
	m.cancelMu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// Ready reports whether a valid WASM bundle is currently ready to serve.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maybeRefreshCustomLocked()
	return m.hasActive
}

func (m *Manager) activeBundle() (string, Manifest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.maybeRefreshCustomLocked()
	if !m.hasActive {
		return "", Manifest{}, false
	}
	return m.activeDir, m.activeManifest, true
}

func (m *Manager) reloadCustomBundle() (string, Manifest, bool) {
	if m.customDir == "" {
		return "", Manifest{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshLocked()
	if !m.hasActive {
		return "", Manifest{}, false
	}
	return m.activeDir, m.activeManifest, true
}

func (m *Manager) maybeRefreshCustomLocked() {
	if m.customDir == "" {
		return
	}
	info, err := os.Stat(filepath.Join(m.customDir, ManifestName))
	if err != nil {
		if m.hasActive {
			m.refreshLocked()
		}
		return
	}
	if m.hasActive && info.ModTime().Equal(m.customManifestMod) && info.Size() == m.customManifestSize {
		return
	}
	m.refreshLocked()
}

func (m *Manager) canInstallLocked() bool {
	if m.customDir != "" || m.managedDir == "" {
		return false
	}
	return isReleaseVersion(m.version) || m.baseURL != DefaultBaseURL
}

// isReleaseVersion reports whether v looks like a published semver tag (e.g.
// v2.6.0 or v2.6.0-rc.1) rather than a local dev or dirty build.
func isReleaseVersion(v string) bool {
	if !strings.HasPrefix(v, "v") || len(v) < 6 {
		return false
	}
	if strings.Contains(v, "dirty") || strings.Contains(v, " ") || strings.Contains(v, "/") {
		return false
	}
	// Reject git-describe pseudo-versions like v2.5.4-12-gabcdef0.
	if idx := strings.LastIndex(v, "-g"); idx > 0 {
		prefix := v[:idx]
		if dash := strings.LastIndex(prefix, "-"); dash > 0 {
			allDigits := true
			for i := dash + 1; i < len(prefix); i++ {
				if prefix[i] < '0' || prefix[i] > '9' {
					allDigits = false
					break
				}
			}
			if allDigits && dash+1 < len(prefix) {
				return false
			}
		}
	}
	return strings.Count(v, ".") >= 2
}

// Status returns the current WASM console availability and download progress.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.downloading {
		m.refreshLocked()
	}
	st := Status{
		Version:          m.version,
		InstalledVersion: m.installedVersion,
		CanInstall:       m.canInstallLocked(),
		Source:           "none",
	}
	switch {
	case m.customDir != "":
		st.Source = "custom_dir"
	case m.managedDir != "":
		st.Source = "managed"
	}
	switch {
	case m.downloading:
		st.State = StateDownloading
		st.Stage = m.stage
		st.DownloadedBytes = m.downloadedBytes
		st.TotalBytes = m.totalBytes
	case m.hasActive:
		st.State = StateReady
		st.BundleBytes = m.activeBundleBytesLocked()
	case m.lastErr != "":
		st.State = StateError
		st.Error = m.lastErr
	case m.installedVersion != "" && m.canInstallLocked():
		st.State = StateUpdateAvailable
	case m.canInstallLocked():
		st.State = StateNotInstalled
	default:
		st.State = StateUnavailable
	}
	return st
}

// refreshLocked inspects CustomDir or ManagedDir/current for a valid bundle.
func (m *Manager) refreshLocked() {
	m.hasActive = false
	m.activeDir = ""
	m.activeManifest = Manifest{}
	m.installedVersion = ""
	m.customManifestMod = time.Time{}
	m.customManifestSize = 0

	if m.customDir != "" {
		info, statErr := os.Stat(filepath.Join(m.customDir, ManifestName))
		manifest, err := LoadManifest(m.customDir)
		if err == nil {
			m.activeDir = m.customDir
			m.activeManifest = manifest
			m.installedVersion = manifest.Version
			m.hasActive = true
			if statErr == nil {
				m.customManifestMod = info.ModTime()
				m.customManifestSize = info.Size()
			}
		}
		return
	}
	if m.managedDir == "" {
		return
	}
	cur := filepath.Join(m.managedDir, "current")
	manifest, err := LoadManifest(cur)
	if err != nil {
		return
	}
	m.installedVersion = manifest.Version
	// Accept exact version match, or any bundle when running a dev build.
	if m.version == "" || m.version == "dev" || manifest.Version == m.version {
		m.activeDir = cur
		m.activeManifest = manifest
		m.hasActive = true
	}
}

// StartInstall begins downloading and installing the matching release bundle in
// the background. It returns the current status and whether a new download was
// started (or is already running).
func (m *Manager) StartInstall(baseCtx context.Context) (Status, error) {
	m.mu.Lock()
	if m.downloading {
		st := m.statusSnapshotLocked()
		m.mu.Unlock()
		return st, nil
	}
	m.refreshLocked()
	if m.hasActive {
		st := m.statusSnapshotLocked()
		m.mu.Unlock()
		return st, nil
	}
	if !m.canInstallLocked() {
		m.mu.Unlock()
		if m.customDir != "" {
			return m.Status(), errors.New("wasm console directory is manually configured (--wasm-dir) and has no valid bundle")
		}
		return m.Status(), fmt.Errorf("on-demand wasm console download is only available for release builds (current version: %s); use --wasm-dir for local builds", m.version)
	}
	m.downloading = true
	m.stage = "checksum"
	m.downloadedBytes = 0
	m.totalBytes = 0
	m.lastErr = ""
	st := m.statusSnapshotLocked()
	m.mu.Unlock()

	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(baseCtx)
	m.cancelMu.Lock()
	m.cancel = cancel
	m.cancelMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer cancel()
		err := m.install(ctx)
		m.mu.Lock()
		m.downloading = false
		m.stage = ""
		if err != nil {
			m.lastErr = err.Error()
			m.logger.Warn("wasm console install failed", "version", m.version, "error", err)
		} else {
			m.lastErr = ""
			m.refreshLocked()
			m.logger.Info("wasm console installed", "version", m.version, "dir", m.activeDir)
		}
		m.mu.Unlock()
	}()
	return st, nil
}

func (m *Manager) activeBundleBytesLocked() int64 {
	if !m.hasActive {
		return 0
	}
	if m.activeManifest.WASMGzipBytes > 0 {
		return m.activeManifest.WASMGzipBytes
	}
	if m.activeDir != "" && m.activeManifest.WASMGzipFile != "" {
		if info, err := os.Stat(filepath.Join(m.activeDir, m.activeManifest.WASMGzipFile)); err == nil && info.Size() > 0 {
			return info.Size()
		}
	}
	return 0
}

func (m *Manager) statusSnapshotLocked() Status {
	st := Status{
		Version:          m.version,
		InstalledVersion: m.installedVersion,
		CanInstall:       m.canInstallLocked(),
		Source:           "none",
	}
	switch {
	case m.customDir != "":
		st.Source = "custom_dir"
	case m.managedDir != "":
		st.Source = "managed"
	}
	switch {
	case m.downloading:
		st.State = StateDownloading
		st.Stage = m.stage
		st.DownloadedBytes = m.downloadedBytes
		st.TotalBytes = m.totalBytes
	case m.hasActive:
		st.State = StateReady
		st.BundleBytes = m.activeBundleBytesLocked()
	case m.lastErr != "":
		st.State = StateError
		st.Error = m.lastErr
	case m.installedVersion != "" && m.canInstallLocked():
		st.State = StateUpdateAvailable
	case m.canInstallLocked():
		st.State = StateNotInstalled
	default:
		st.State = StateUnavailable
	}
	return st
}

func (m *Manager) setProgress(stage string, downloaded, total int64) {
	m.mu.Lock()
	m.stage = stage
	m.downloadedBytes = downloaded
	m.totalBytes = total
	m.mu.Unlock()
}

func (m *Manager) client() *http.Client {
	if m.httpClient != nil {
		return m.httpClient
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if m.proxyURL != nil {
		if pu := m.proxyURL(); pu != nil {
			tr.Proxy = http.ProxyURL(pu)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   10 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if err := validateDownloadURL(req.URL); err != nil {
				return err
			}
			return nil
		},
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid wasm mirror base URL %q: %w", raw, err)
	}
	return validateDownloadURL(u)
}

func validateDownloadURL(u *url.URL) error {
	if u == nil || u.Host == "" {
		return fmt.Errorf("wasm download URL missing host")
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("wasm download URL must use https (got %s://%s)", u.Scheme, u.Host)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func (m *Manager) install(ctx context.Context) error {
	if err := validateBaseURL(m.baseURL); err != nil {
		return err
	}
	curDir := filepath.Join(m.managedDir, "current")
	if err := verifyOwnedCurrentDir(curDir); err != nil {
		return err
	}
	if err := os.MkdirAll(m.managedDir, 0o755); err != nil {
		return fmt.Errorf("create wasm directory: %w", err)
	}
	archiveName := ArchiveName(m.version)
	releaseBase := m.baseURL + "/" + url.PathEscape(m.version)
	httpClient := m.client()

	// 1. Fetch SHA256SUMS and resolve expected digest for the WASM archive.
	m.setProgress("checksum", 0, 0)
	wantHash, err := fetchExpectedSHA256(ctx, httpClient, releaseBase+"/SHA256SUMS", archiveName)
	if err != nil {
		return err
	}

	// 2. Download the archive to a temporary file while computing SHA-256.
	tmpFile, err := os.CreateTemp(m.managedDir, ".download-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)

	archiveURL := releaseBase + "/" + archiveName
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		_ = tmpFile.Close()
		return err
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := httpClient.Do(req)
	if err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("download %s: %w", archiveName, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = tmpFile.Close()
		return fmt.Errorf("download %s: HTTP %d", archiveName, resp.StatusCode)
	}
	total := resp.ContentLength
	if total > maxArchiveBytes {
		_ = tmpFile.Close()
		return fmt.Errorf("archive exceeds size limit (%d bytes)", total)
	}
	m.setProgress("downloading", 0, total)

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxArchiveBytes+1)
	buf := make([]byte, 32<<10)
	var written int64
	lastReport := time.Now()
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > maxArchiveBytes {
				_ = tmpFile.Close()
				return fmt.Errorf("archive exceeds size limit (%d bytes)", maxArchiveBytes)
			}
			if _, werr := tmpFile.Write(buf[:n]); werr != nil {
				_ = tmpFile.Close()
				return fmt.Errorf("write temp archive: %w", werr)
			}
			_, _ = hasher.Write(buf[:n])
			if time.Since(lastReport) >= 100*time.Millisecond {
				m.setProgress("downloading", written, total)
				lastReport = time.Now()
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("read %s: %w", archiveName, rerr)
		}
	}
	m.setProgress("verifying", written, total)
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp archive: %w", err)
	}

	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotHash, wantHash) {
		return fmt.Errorf("checksum mismatch for %s (got %s, want %s)", archiveName, gotHash, wantHash)
	}

	// 3. Extract safely into a staging directory and validate manifest.
	m.setProgress("extracting", written, total)
	stageDir, err := os.MkdirTemp(m.managedDir, ".stage-*")
	if err != nil {
		return fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	if err := extractTarGz(tmpPath, stageDir); err != nil {
		return fmt.Errorf("extract %s: %w", archiveName, err)
	}
	manifest, err := LoadManifest(stageDir)
	if err != nil {
		return fmt.Errorf("invalid extracted bundle: %w", err)
	}
	if m.version != "" && m.version != "dev" && manifest.Version != m.version {
		return fmt.Errorf("bundle version %q does not match backend version %q", manifest.Version, m.version)
	}
	if err := os.WriteFile(filepath.Join(stageDir, managedMarker), []byte("amdl-wasm-console\n"), 0o644); err != nil {
		return fmt.Errorf("write ownership marker: %w", err)
	}

	// 4. Re-verify ownership and atomically replace managedDir/current.
	if err := verifyOwnedCurrentDir(curDir); err != nil {
		return err
	}
	prevDir := filepath.Join(m.managedDir, ".prev-"+fmt.Sprintf("%d", time.Now().UnixNano()))
	hadPrev := false
	if _, err := os.Stat(curDir); err == nil {
		if err := os.Rename(curDir, prevDir); err != nil {
			return fmt.Errorf("move previous bundle aside: %w", err)
		}
		hadPrev = true
	}
	if err := os.Rename(stageDir, curDir); err != nil {
		if hadPrev {
			_ = os.Rename(prevDir, curDir)
		}
		return fmt.Errorf("activate wasm bundle: %w", err)
	}
	if hadPrev {
		_ = os.RemoveAll(prevDir)
	}
	return nil
}

// verifyOwnedCurrentDir refuses to replace or delete curDir if it already
// exists with non-empty contents that do not belong to an AMDL-managed WASM
// bundle.
func verifyOwnedCurrentDir(curDir string) error {
	info, err := os.Lstat(curDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", curDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to replace existing non-directory at %s", curDir)
	}
	entries, err := os.ReadDir(curDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", curDir, err)
	}
	if len(entries) == 0 {
		return nil
	}
	if _, err := os.Lstat(filepath.Join(curDir, managedMarker)); err == nil {
		return nil
	}
	manifest, err := LoadManifest(curDir)
	if err != nil {
		return fmt.Errorf("refusing to replace unrecognized directory %s (missing AMDL wasm manifest)", curDir)
	}
	known := map[string]bool{
		"index.html":          true,
		ManifestName:          true,
		managedMarker:         true,
		manifest.WASMFile:     true,
		manifest.WASMGzipFile: true,
		manifest.LoaderFile:   true,
		manifest.BootJSFile:   true,
		manifest.BootCSSFile:  true,
	}
	if manifest.WASMBrotli != "" {
		known[manifest.WASMBrotli] = true
	}
	if manifest.ArtworkWorkerFile != "" {
		known[manifest.ArtworkWorkerFile] = true
	}
	if manifest.WorkletJSFile != "" {
		known[manifest.WorkletJSFile] = true
	}
	if manifest.IconFile != "" {
		known[manifest.IconFile] = true
	}
	for _, e := range entries {
		if e.IsDir() || !known[e.Name()] {
			return fmt.Errorf("refusing to replace directory %s containing unrecognized entry %q", curDir, e.Name())
		}
	}
	return nil
}

func fetchExpectedSHA256(ctx context.Context, client *http.Client, sumsURL, target string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", buildinfo.UserAgent())
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download SHA256SUMS: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download SHA256SUMS: HTTP %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, checksumMaxBytes))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		hash := strings.TrimSpace(fields[0])
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if name == target {
			if len(hash) != 64 {
				return "", fmt.Errorf("invalid SHA256SUMS digest for %s", target)
			}
			if _, err := hex.DecodeString(hash); err != nil {
				return "", fmt.Errorf("invalid SHA256SUMS hex for %s", target)
			}
			return strings.ToLower(hash), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read SHA256SUMS: %w", err)
	}
	return "", fmt.Errorf("SHA256SUMS does not list %s", target)
}

func extractTarGz(archivePath, dstDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	root, err := os.OpenRoot(dstDir)
	if err != nil {
		return err
	}
	defer root.Close()
	dstClean := filepath.Clean(dstDir) + string(os.PathSeparator)

	tr := tar.NewReader(zr)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("unsupported tar entry type %q for %s", hdr.Typeflag, hdr.Name)
		}
		if strings.Contains(hdr.Name, `\`) {
			return fmt.Errorf("unsafe archive path %q", hdr.Name)
		}
		// Only accept flat files or a single leading folder (e.g. amdl-wasm_vX.Y.Z/<file>).
		clean := strings.TrimPrefix(path.Clean(hdr.Name), "./")
		if path.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Count(clean, "/") > 1 {
			return fmt.Errorf("unexpected nested archive path %q", hdr.Name)
		}
		base := path.Base(clean)
		if !isSafeAssetName(base) {
			return fmt.Errorf("unsafe archive path %q", hdr.Name)
		}
		destPath := filepath.Clean(filepath.Join(dstDir, base))
		if !strings.HasPrefix(destPath, dstClean) {
			return fmt.Errorf("archive path escapes destination: %q", hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > maxFileBytes {
			return fmt.Errorf("file %s exceeds size limit", base)
		}
		total += hdr.Size
		if total > maxTotalBytes {
			return fmt.Errorf("extracted bundle exceeds size limit")
		}
		out, err := root.OpenFile(base, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		n, copyErr := io.Copy(out, io.LimitReader(tr, maxFileBytes+1))
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if n > maxFileBytes {
			return fmt.Errorf("file %s exceeded size limit during extraction", base)
		}
	}
	return nil
}
