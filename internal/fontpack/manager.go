package fontpack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	managedMarker = ".amdl-fontpack-managed"
	manifestFile  = "manifest.json"
	maxFileBytes  = 16 << 20
)

type installedManifest struct {
	PackID  string `json:"pack_id"`
	Version string `json:"version"`
	Format  Format `json:"format"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
}

// Face holds one loaded font file and its target family name for registration.
type Face struct {
	Name   string
	Family string
	Data   []byte
}

// Options configures a Manager.
type Options struct {
	// Format selects FormatOTF (native desktop) or FormatWOFF2 (server /wasm/).
	Format Format
	// ManagedDir is the writable directory where on-demand downloads are stored
	// (e.g. <cacheDir>/fonts on desktop or <dataDir>/fonts on server).
	ManagedDir string
	// Assets overrides the default catalog for tests.
	Assets []Asset
	// BaseURLs overrides upstream mirror prefixes for tests or custom mirrors.
	// When set, each asset is fetched from <base>/<asset.Name>.
	BaseURLs []string
	// ProxyURL optionally returns a proxy URL used for outbound downloads.
	ProxyURL func() *url.URL
	// HTTPClient optionally overrides the HTTP client (tests).
	HTTPClient *http.Client
	// UserAgent optionally sets the outgoing HTTP User-Agent header.
	UserAgent string
	// OnChange is invoked asynchronously outside internal locks when status changes.
	OnChange func(Status)
	// Logger receives install diagnostics; nil uses slog.Default().
	Logger *slog.Logger
}

// Manager coordinates on-demand download, verification, removal, and serving
// of the IBM Plex Sans SC / JP font pack.
type Manager struct {
	format     Format
	managedDir string
	assets     []Asset
	totalBytes int64
	baseURLs   []string
	proxyURL   func() *url.URL
	httpClient *http.Client
	userAgent  string
	onChange   func(Status)
	logger     *slog.Logger

	mu              sync.Mutex
	activeDir       string
	hasActive       bool
	installedBytes  int64
	downloading     bool
	filesReady      int
	downloadedBytes int64
	lastErr         string

	cancelMu sync.Mutex
	cancel   context.CancelFunc
	wg       sync.WaitGroup
}

// NewManager creates a Manager and inspects any already-verified pack on disk.
func NewManager(opts Options) *Manager {
	assets := opts.Assets
	if len(assets) == 0 {
		assets = Assets(opts.Format)
	} else {
		cp := make([]Asset, len(assets))
		copy(cp, assets)
		assets = cp
	}
	var total int64
	for _, a := range assets {
		total += a.Size
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	var bases []string
	for _, raw := range opts.BaseURLs {
		if s := strings.TrimRight(strings.TrimSpace(raw), "/"); s != "" {
			bases = append(bases, s)
		}
	}
	m := &Manager{
		format:     opts.Format,
		managedDir: strings.TrimSpace(opts.ManagedDir),
		assets:     assets,
		totalBytes: total,
		baseURLs:   bases,
		proxyURL:   opts.ProxyURL,
		httpClient: opts.HTTPClient,
		userAgent:  strings.TrimSpace(opts.UserAgent),
		onChange:   opts.OnChange,
		logger:     log,
	}
	m.cleanupStaleStaging()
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

// Ready reports whether a complete, verified font pack is installed on disk.
func (m *Manager) Ready() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasActive
}

// Status returns a point-in-time snapshot of installation state and progress.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusSnapshotLocked()
}

// StartInstall begins downloading and verifying the font pack asynchronously.
// Calling StartInstall while already ready or downloading is idempotent.
func (m *Manager) StartInstall(ctx context.Context) (Status, error) {
	m.mu.Lock()
	if !m.canInstallLocked() {
		m.mu.Unlock()
		return Status{}, errors.New("font pack installation is unavailable")
	}
	if m.hasActive || m.downloading {
		st := m.statusSnapshotLocked()
		m.mu.Unlock()
		return st, nil
	}
	m.downloading = true
	m.filesReady = 0
	m.downloadedBytes = 0
	m.lastErr = ""
	st := m.statusSnapshotLocked()
	m.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	dlCtx, cancel := context.WithCancel(ctx)
	m.cancelMu.Lock()
	m.cancel = cancel
	m.cancelMu.Unlock()

	m.notify(st)

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			cancel()
			m.cancelMu.Lock()
			m.cancel = nil
			m.cancelMu.Unlock()
		}()

		err := m.install(dlCtx)

		m.mu.Lock()
		m.downloading = false
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				m.lastErr = err.Error()
			}
			m.logger.Warn("font pack install failed", "format", m.format, "error", err)
		} else {
			m.lastErr = ""
			m.refreshLocked()
			m.logger.Info("font pack installed", "format", m.format, "dir", m.activeDir)
		}
		finalSt := m.statusSnapshotLocked()
		m.mu.Unlock()

		m.notify(finalSt)
	}()
	return st, nil
}

// Uninstall removes the managed font pack directory from disk.
func (m *Manager) Uninstall() (Status, error) {
	m.mu.Lock()
	if m.downloading {
		m.mu.Unlock()
		return Status{}, errors.New("cannot remove font pack while downloading")
	}
	if m.managedDir == "" {
		st := m.statusSnapshotLocked()
		m.mu.Unlock()
		return st, nil
	}
	curDir := filepath.Join(m.managedDir, "current")
	if err := verifyOwnedDir(curDir); err != nil {
		m.mu.Unlock()
		return Status{}, err
	}
	if err := os.RemoveAll(curDir); err != nil {
		m.mu.Unlock()
		return Status{}, fmt.Errorf("remove font pack: %w", err)
	}
	m.lastErr = ""
	m.refreshLocked()
	st := m.statusSnapshotLocked()
	m.mu.Unlock()

	m.notify(st)
	return st, nil
}

// LoadFaces reads all installed font files from disk for runtime registration.
func (m *Manager) LoadFaces() ([]Face, error) {
	dir, ok := m.activeBundleDir()
	if !ok {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	faces := make([]Face, 0, len(m.assets))
	for _, a := range m.assets {
		if a.Family == "" {
			continue
		}
		data, err := root.ReadFile(a.Name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", a.Name, err)
		}
		faces = append(faces, Face{
			Name:   a.Name,
			Family: a.Family,
			Data:   data,
		})
	}
	return faces, nil
}

func (m *Manager) activeBundleDir() (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasActive || m.activeDir == "" {
		return "", false
	}
	return m.activeDir, true
}

func (m *Manager) canInstallLocked() bool {
	return m.managedDir != "" && len(m.assets) > 0
}

func (m *Manager) refreshLocked() {
	m.activeDir = ""
	m.hasActive = false
	m.installedBytes = 0
	if m.managedDir == "" || len(m.assets) == 0 {
		return
	}
	curDir := filepath.Join(m.managedDir, "current")
	if !m.validateDir(curDir) {
		return
	}
	m.activeDir = curDir
	m.hasActive = true
	m.installedBytes = m.totalBytes
}

func (m *Manager) validateDir(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	raw, err := root.ReadFile(manifestFile)
	if err != nil {
		return false
	}
	var mf installedManifest
	if err := json.Unmarshal(raw, &mf); err != nil {
		return false
	}
	if mf.PackID != PackID || mf.Version != PackVersion || mf.Format != m.format {
		return false
	}
	for _, a := range m.assets {
		info, err := root.Stat(a.Name)
		if err != nil || info.IsDir() || info.Size() != a.Size {
			return false
		}
	}
	return true
}

func (m *Manager) statusSnapshotLocked() Status {
	st := Status{
		PackID:     PackID,
		Version:    PackVersion,
		Format:     m.format,
		CanInstall: m.canInstallLocked(),
		FilesTotal: len(m.assets),
		TotalBytes: m.totalBytes,
	}
	switch {
	case m.downloading:
		st.State = StateDownloading
		st.FilesReady = m.filesReady
		st.DownloadedBytes = m.downloadedBytes
	case m.hasActive:
		st.State = StateReady
		st.FilesReady = len(m.assets)
		st.DownloadedBytes = m.totalBytes
		st.InstalledBytes = m.installedBytes
	case m.lastErr != "":
		st.State = StateError
		st.Error = m.lastErr
	case m.canInstallLocked():
		st.State = StateNotInstalled
	default:
		st.State = StateUnavailable
	}
	return st
}

func (m *Manager) notify(st Status) {
	if m.onChange != nil {
		m.onChange(st)
	}
}

func (m *Manager) cleanupStaleStaging() {
	if m.managedDir == "" {
		return
	}
	entries, err := os.ReadDir(m.managedDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".staging-") || strings.HasPrefix(e.Name(), ".prev-") {
			_ = os.RemoveAll(filepath.Join(m.managedDir, e.Name()))
		}
	}
}

func (m *Manager) client() *http.Client {
	if m.httpClient != nil {
		return m.httpClient
	}
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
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
			return validateDownloadURL(req.URL)
		},
	}
}

func validateDownloadURL(u *url.URL) error {
	if u == nil || u.Host == "" {
		return errors.New("font download URL missing host")
	}
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	if strings.EqualFold(u.Scheme, "http") && isLoopbackHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("font download URL must use https (got %s://%s)", u.Scheme, u.Host)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func (m *Manager) urlsFor(a Asset) []string {
	if len(m.baseURLs) > 0 {
		out := make([]string, 0, len(m.baseURLs))
		for _, base := range m.baseURLs {
			out = append(out, base+"/"+a.Name)
		}
		return out
	}
	escapedTag := url.PathEscape(a.Tag)
	// jsDelivr expects "@ibm/plex-sans-sc@1.1.0" with leading "@" encoded as "%40"
	// and slash preserved; raw.githubusercontent.com accepts full PathEscape(tag).
	jsdelivrTag := strings.ReplaceAll(a.Tag, "@", "%40")
	return []string{
		defaultPrimaryBase + jsdelivrTag + "/" + a.RepoPath,
		defaultFallbackBase + escapedTag + "/" + a.RepoPath,
	}
}

func (m *Manager) install(ctx context.Context) error {
	curDir := filepath.Join(m.managedDir, "current")
	if err := verifyOwnedDir(curDir); err != nil {
		return err
	}
	if err := os.MkdirAll(m.managedDir, 0o755); err != nil {
		return fmt.Errorf("create font directory: %w", err)
	}
	stageDir, err := os.MkdirTemp(m.managedDir, ".staging-")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	defer os.RemoveAll(stageDir)

	httpClient := m.client()
	var completedBytes int64
	for i, asset := range m.assets {
		if err := ctx.Err(); err != nil {
			return err
		}
		dstPath := filepath.Join(stageDir, asset.Name)
		if err := m.downloadAsset(ctx, httpClient, asset, dstPath, i, completedBytes); err != nil {
			return err
		}
		completedBytes += asset.Size
		m.updateProgress(i+1, completedBytes)
	}

	mf := installedManifest{
		PackID:  PackID,
		Version: PackVersion,
		Format:  m.format,
		Files:   len(m.assets),
		Bytes:   m.totalBytes,
	}
	rawMF, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stageDir, manifestFile), rawMF, 0o644); err != nil {
		return fmt.Errorf("write font manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, managedMarker), []byte(PackVersion+"\n"), 0o644); err != nil {
		return fmt.Errorf("write font marker: %w", err)
	}

	backupDir := filepath.Join(m.managedDir, ".prev-"+filepath.Base(stageDir))
	hadPrev := false
	if _, err := os.Stat(curDir); err == nil {
		if err := os.Rename(curDir, backupDir); err != nil {
			return fmt.Errorf("rotate existing font pack: %w", err)
		}
		hadPrev = true
	}
	if err := os.Rename(stageDir, curDir); err != nil {
		if hadPrev {
			_ = os.Rename(backupDir, curDir)
		}
		return fmt.Errorf("activate font pack: %w", err)
	}
	if hadPrev {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

func (m *Manager) downloadAsset(ctx context.Context, hc *http.Client, asset Asset, dstPath string, filesDone int, baseBytes int64) error {
	urls := m.urlsFor(asset)
	var lastErr error
	for _, rawURL := range urls {
		if err := ctx.Err(); err != nil {
			return err
		}
		u, err := url.Parse(rawURL)
		if err != nil {
			lastErr = err
			continue
		}
		if err := validateDownloadURL(u); err != nil {
			lastErr = err
			continue
		}
		err = m.fetchAndVerify(ctx, hc, rawURL, asset, dstPath, filesDone, baseBytes)
		if err == nil {
			return nil
		}
		lastErr = err
		_ = os.Remove(dstPath)
	}
	if lastErr == nil {
		return fmt.Errorf("download %s: no mirror URLs configured", asset.Name)
	}
	return fmt.Errorf("download %s: %w", asset.Name, lastErr)
}

func (m *Manager) fetchAndVerify(ctx context.Context, hc *http.Client, rawURL string, asset Asset, dstPath string, filesDone int, baseBytes int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	if m.userAgent != "" {
		req.Header.Set("User-Agent", m.userAgent)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()

	hasher := sha256.New()
	limit := asset.Size + 1
	if limit > maxFileBytes+1 {
		limit = maxFileBytes + 1
	}
	reader := io.LimitReader(resp.Body, limit)
	buf := make([]byte, 64<<10)
	var written int64
	var lastNotified int64
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				return err
			}
			_, _ = hasher.Write(buf[:n])
			written += int64(n)
			if written-lastNotified >= 128<<10 {
				lastNotified = written
				m.updateProgress(filesDone, min(baseBytes+written, m.totalBytes))
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if written != asset.Size {
		return fmt.Errorf("size mismatch: got %d bytes, want %d", written, asset.Size)
	}
	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotHash, asset.SHA256) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", gotHash, asset.SHA256)
	}
	return nil
}

func (m *Manager) updateProgress(filesReady int, downloaded int64) {
	m.mu.Lock()
	m.filesReady = filesReady
	m.downloadedBytes = downloaded
	st := m.statusSnapshotLocked()
	m.mu.Unlock()
	m.notify(st)
}

func verifyOwnedDir(curDir string) error {
	info, err := os.Stat(curDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect font directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("refusing to replace non-directory %s", curDir)
	}
	if _, err := os.Stat(filepath.Join(curDir, managedMarker)); err != nil {
		return fmt.Errorf("refusing to modify unmanaged font directory %s", curDir)
	}
	return nil
}
