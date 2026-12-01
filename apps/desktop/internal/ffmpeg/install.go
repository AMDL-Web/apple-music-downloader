package ffmpeg

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"

	localffmpeg "amdl/internal/local/ffmpeg"
	"amdl/internal/wrapperhost"
)

const (
	// downloadTimeout bounds a single HTTP attempt; interrupted downloads
	// resume from the partial archive on the next try.
	downloadTimeout = 15 * time.Minute
	// maxUnpackedBytes bounds total extracted bytes across all entries in the
	// minimal FFmpeg archive.
	maxUnpackedBytes = 64 << 20
)

var (
	// ErrBusy is returned when another process is installing managed FFmpeg in
	// the same user data directory.
	ErrBusy = errors.New("another ffmpeg installation is already in progress")
	// ErrChecksum is returned when the downloaded archive fails size or SHA-256
	// verification.
	ErrChecksum = errors.New("ffmpeg download checksum mismatch")
)

// InstallOptions customizes Install for tests. Zero values use production
// defaults (netproxy transport, GitHub host allowlist, real ffmpeg -version probe).
type InstallOptions struct {
	Client *http.Client
	GOOS   string
	GOARCH string
	Now    func() time.Time
	// Probe validates the unpacked binary and returns its reported version.
	// Nil runs Version(ctx, binPath).
	Probe func(ctx context.Context, binPath string) (string, error)
	// AllowAnyHost relaxes the GitHub download/redirect host allowlist for
	// local httptest servers in tests.
	AllowAnyHost bool
}

// Install downloads plat into dataDir's managed FFmpeg directory, verifies its
// size and SHA-256, safely unpacks into an immutable version directory, probes
// the binary's version against pin.Version, and atomically updates installed.json.
//
// Previous immutable version directories are preserved so an already-running
// backend or service process is never disrupted.
func Install(
	ctx context.Context,
	dataDir string,
	pin Pin,
	plat PlatformPin,
	report func(wrapperhost.Progress),
	opts InstallOptions,
) (localffmpeg.Record, error) {
	if dataDir == "" {
		return localffmpeg.Record{}, errors.New("empty data directory")
	}
	if !plat.Valid() || pin.Tag == "" || pin.Version == "" {
		return localffmpeg.Record{}, errors.New("incomplete ffmpeg release pin")
	}
	if report == nil {
		report = func(wrapperhost.Progress) {}
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	probe := opts.Probe
	if probe == nil {
		probe = Version
	}

	root := localffmpeg.Dir(dataDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return localffmpeg.Record{}, err
	}
	lock, err := acquireLock(filepath.Join(root, localffmpeg.LockFile))
	if err != nil {
		return localffmpeg.Record{}, err
	}
	defer lock.Close()

	platKey := PlatformKey(goos, goarch)
	dlDir := filepath.Join(root, localffmpeg.DownloadsDir)
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		return localffmpeg.Record{}, err
	}
	zipPath := filepath.Join(dlDir, fmt.Sprintf("%s-%s.zip", platKey, plat.SHA256[:12]))

	client := opts.Client
	if client == nil {
		client = defaultHTTPClient()
	}
	if err := downloadAndVerify(ctx, client, plat, zipPath, opts.AllowAnyHost, report); err != nil {
		return localffmpeg.Record{}, err
	}

	report(wrapperhost.Progress{Phase: wrapperhost.Unpacking, Done: plat.Size, Total: plat.Size})

	versionID := sanitizeSegment(pin.Tag) + "-" + plat.SHA256[:12]
	versionsRoot := filepath.Join(root, localffmpeg.VersionsDir)
	if err := os.MkdirAll(versionsRoot, 0o755); err != nil {
		return localffmpeg.Record{}, err
	}
	binName := localffmpeg.BinaryName(goos)
	finalDir := filepath.Join(versionsRoot, versionID)
	finalBin := filepath.Join(finalDir, binName)

	// If this exact immutable version directory is already unpacked and passes
	// the version probe, reuse it without touching its files.
	reused := false
	if fi, err := os.Stat(finalBin); err == nil && !fi.IsDir() {
		if gotVer, perr := probe(ctx, finalBin); perr == nil && gotVer == pin.Version {
			reused = true
		}
	}

	if !reused {
		stageDir, err := os.MkdirTemp(versionsRoot, ".staging-*")
		if err != nil {
			return localffmpeg.Record{}, err
		}
		cleanupStage := true
		defer func() {
			if cleanupStage {
				_ = os.RemoveAll(stageDir)
			}
		}()

		if err := unpackArchive(zipPath, stageDir, binName, goos); err != nil {
			return localffmpeg.Record{}, err
		}
		stagedBin := filepath.Join(stageDir, binName)
		gotVer, err := probe(ctx, stagedBin)
		if err != nil {
			return localffmpeg.Record{}, fmt.Errorf("ffmpeg self-check failed: %w", err)
		}
		if gotVer != pin.Version {
			return localffmpeg.Record{}, fmt.Errorf("ffmpeg self-check reported version %q, want %q", gotVer, pin.Version)
		}

		if err := os.Rename(stageDir, finalDir); err != nil {
			// If a corrupt/incomplete directory stood at finalDir, move it aside
			// into a unique sibling name (safe even if locked on Windows) and retry.
			if _, statErr := os.Stat(finalDir); statErr == nil {
				stale := fmt.Sprintf("%s.stale-%d", finalDir, now().UnixNano())
				_ = os.Rename(finalDir, stale)
				if rerr := os.Rename(stageDir, finalDir); rerr != nil {
					return localffmpeg.Record{}, fmt.Errorf("activate ffmpeg %s: %w", versionID, rerr)
				}
				_ = os.RemoveAll(stale)
			} else {
				return localffmpeg.Record{}, fmt.Errorf("activate ffmpeg %s: %w", versionID, err)
			}
		}
		cleanupStage = false
	}

	rec := localffmpeg.Record{
		Version:     pin.Version,
		Tag:         pin.Tag,
		Platform:    platKey,
		SHA256:      plat.SHA256,
		RelPath:     path.Join(localffmpeg.VersionsDir, versionID, binName),
		InstalledAt: now().UTC(),
	}
	if err := localffmpeg.WriteRecord(dataDir, rec); err != nil {
		return localffmpeg.Record{}, err
	}
	_ = os.Remove(zipPath)
	return rec, nil
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Transport: netproxy.Transport(),
	}
}

func acquireLock(lockPath string) (*os.File, error) {
	f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := tryLockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func allowedDownloadHost(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid ffmpeg download URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("ffmpeg download URL must use https, got %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "github.com" || host == "githubusercontent.com" || strings.HasSuffix(host, ".githubusercontent.com") {
		return nil
	}
	return fmt.Errorf("disallowed ffmpeg download host %q", host)
}

func downloadAndVerify(
	ctx context.Context,
	baseClient *http.Client,
	plat PlatformPin,
	dst string,
	allowAnyHost bool,
	report func(wrapperhost.Progress),
) error {
	if !allowAnyHost {
		if err := allowedDownloadHost(plat.URL); err != nil {
			return err
		}
	}

	// Copy client so we can attach a strict redirect guard without mutating caller's client.
	client := *baseClient
	prevRedirect := baseClient.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !allowAnyHost {
			if err := allowedDownloadHost(req.URL.String()); err != nil {
				return err
			}
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}

	f, err := os.OpenFile(dst, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return err
	}
	have := st.Size()
	if have > plat.Size {
		if err := f.Truncate(0); err != nil {
			return err
		}
		have = 0
	}

	if have < plat.Size {
		if err := streamRange(ctx, &client, plat, f, have, report); err != nil {
			return err
		}
	}

	report(wrapperhost.Progress{Phase: wrapperhost.Verifying, Done: plat.Size, Total: plat.Size})
	if err := verifyFile(f, plat); err != nil {
		if errors.Is(err, ErrChecksum) {
			_ = f.Close()
			_ = os.Remove(dst)
		}
		return err
	}
	return nil
}

func streamRange(
	ctx context.Context,
	client *http.Client,
	plat PlatformPin,
	f *os.File,
	have int64,
	report func(wrapperhost.Progress),
) error {
	reqCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, plat.URL, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	switch {
	case have > 0 && resp.StatusCode == http.StatusPartialContent:
		wantPrefix := fmt.Sprintf("bytes %d-", have)
		if cr := resp.Header.Get("Content-Range"); cr != "" && !strings.HasPrefix(cr, wantPrefix) {
			return fmt.Errorf("unexpected Content-Range %q (want prefix %q)", cr, wantPrefix)
		}
		if _, err := f.Seek(have, io.SeekStart); err != nil {
			return err
		}
	case resp.StatusCode == http.StatusOK:
		// Server or proxy ignored Range (or fresh download): restart cleanly from byte 0.
		if have > 0 {
			if err := f.Truncate(0); err != nil {
				return err
			}
			have = 0
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && have > 0:
		// Reset corrupt partial file cleanly.
		if err := f.Truncate(0); err != nil {
			return err
		}
		return fmt.Errorf("server rejected resume range (HTTP 416); try again")
	default:
		return fmt.Errorf("download ffmpeg: HTTP %s", resp.Status)
	}

	remaining := plat.Size - have
	report(wrapperhost.Progress{Phase: wrapperhost.Downloading, Done: have, Total: plat.Size})

	// Enforce hard disk write bound: read at most remaining+1 bytes so an
	// oversized response is caught immediately without writing unbounded data.
	limited := io.LimitReader(resp.Body, remaining+1)
	buf := make([]byte, 64<<10)
	done := have
	for {
		n, rerr := limited.Read(buf)
		if n > 0 {
			if done+int64(n) > plat.Size {
				_ = f.Truncate(0)
				return fmt.Errorf("%w: server sent more than %d bytes", ErrChecksum, plat.Size)
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			report(wrapperhost.Progress{Phase: wrapperhost.Downloading, Done: done, Total: plat.Size})
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if done != plat.Size {
		return fmt.Errorf("download ended early: got %d of %d bytes", done, plat.Size)
	}
	return nil
}

func verifyFile(f *os.File, plat PlatformPin) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != plat.Size {
		return fmt.Errorf("%w: size %d, want %d", ErrChecksum, st.Size(), plat.Size)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != plat.SHA256 {
		return fmt.Errorf("%w: sha256 %s, want %s", ErrChecksum, got, plat.SHA256)
	}
	return nil
}

func unpackArchive(zipPath, dstDir, binName, goos string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open ffmpeg archive: %w", err)
	}
	defer zr.Close()

	allowed := map[string]bool{
		binName:            true,
		"COPYING.LGPLv2.1": true,
		"LICENSE.zlib":     true,
		"BUILD_INFO.txt":   true,
	}
	seen := make(map[string]bool, len(zr.File))
	var totalWritten int64
	foundBin := false

	for _, f := range zr.File {
		mode := f.Mode()
		if f.FileInfo().IsDir() {
			continue
		}
		// Reject symlinks, FIFOs, sockets, devices, etc.
		if !mode.IsRegular() {
			return fmt.Errorf("ffmpeg archive contains non-regular entry %q", f.Name)
		}
		norm := strings.ReplaceAll(f.Name, "\\", "/")
		if strings.HasPrefix(norm, "/") || strings.Contains(norm, ":") || strings.Contains(norm, "/") {
			return fmt.Errorf("ffmpeg archive contains unsafe entry path %q", f.Name)
		}
		clean := path.Clean(norm)
		if !allowed[clean] {
			return fmt.Errorf("ffmpeg archive contains unexpected entry %q", f.Name)
		}
		if seen[clean] {
			return fmt.Errorf("ffmpeg archive contains duplicate entry %q", clean)
		}
		seen[clean] = true

		target, ok := localffmpeg.SafeJoinUnder(dstDir, clean)
		if !ok {
			return fmt.Errorf("ffmpeg archive entry escapes destination: %q", f.Name)
		}

		perm := os.FileMode(0o644)
		if clean == binName {
			foundBin = true
			if goos != "windows" {
				perm = 0o755
			}
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}
		n, werr := extractRegularFile(rc, target, perm, maxUnpackedBytes-totalWritten)
		rc.Close()
		if werr != nil {
			return fmt.Errorf("extract %s: %w", clean, werr)
		}
		totalWritten += n
	}

	if !foundBin {
		return fmt.Errorf("ffmpeg archive does not contain %s", binName)
	}
	return nil
}

func extractRegularFile(r io.Reader, dst string, perm os.FileMode, limit int64) (int64, error) {
	if limit <= 0 {
		return 0, fmt.Errorf("archive exceeds %d MB unpacked limit", maxUnpackedBytes>>20)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, limit+1))
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		return 0, copyErr
	}
	if n > limit {
		_ = os.Remove(dst)
		return 0, fmt.Errorf("archive exceeds %d MB unpacked limit", maxUnpackedBytes>>20)
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return 0, closeErr
	}
	if err := os.Chmod(dst, perm); err != nil {
		_ = os.Remove(dst)
		return 0, err
	}
	return n, nil
}

func sanitizeSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "release"
	}
	return b.String()
}
