// Command fetchffmpeg downloads, verifies, and stages pinned LGPL FFmpeg
// archives into MyGo's per-platform resources directory (apps/desktop/resources)
// before `make desktop` packages the desktop app.
package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxUnpackedBytes = 64 << 20 // 64 MiB cap on total extracted payload
	maxRedirects     = 10
	downloadAttempts = 3
)

type pinFile struct {
	Version   string                 `json:"version"`
	Release   string                 `json:"release"`
	License   string                 `json:"license"`
	SourceURL string                 `json:"source_url"`
	Platforms map[string]platformPin `json:"platforms"`
}

type platformPin struct {
	Asset        string   `json:"asset"`
	URL          string   `json:"url"`
	SHA256       string   `json:"sha256"`
	Size         int64    `json:"size"`
	Binary       string   `json:"binary"`
	LicenseFiles []string `json:"license_files"`
}

type fetcher struct {
	client       *http.Client
	allowHost    func(host string) bool
	retryBackoff time.Duration
	stderr       io.Writer
}

func defaultFetcher() *fetcher {
	f := &fetcher{
		allowHost:    isAllowedGitHubHost,
		retryBackoff: 2 * time.Second,
		stderr:       os.Stderr,
	}
	f.client = &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("too many redirects (%d)", len(via))
			}
			return f.validateURL(req.URL)
		},
	}
	return f
}

func isAllowedGitHubHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "github.com" || h == "githubusercontent.com" || strings.HasSuffix(h, ".githubusercontent.com")
}

func (f *fetcher) validateURL(u *url.URL) error {
	if u == nil {
		return errors.New("empty URL")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("disallowed URL scheme %q (want https)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" || !f.allowHost(host) {
		return fmt.Errorf("disallowed host %q", host)
	}
	return nil
}

func main() {
	var (
		pinPath   = flag.String("pin", "apps/desktop/ffmpeg-pin.json", "path to ffmpeg pin JSON")
		platforms = flag.String("platforms", "", "comma- or space-separated list of GOOS/GOARCH targets")
		outDir    = flag.String("out", "apps/desktop/resources", "resources root directory")
		cacheDir  = flag.String("cache", "apps/desktop/.cache/ffmpeg", "directory to cache verified zip archives")
		clean     = flag.Bool("clean", false, "remove staged ffmpeg resources for the requested platforms (or all) instead of fetching")
		strict    = flag.Bool("strict", false, "fail when a requested non-web platform has no bundled FFmpeg pin")
	)
	flag.Parse()

	if err := run(context.Background(), defaultFetcher(), *pinPath, *platforms, *outDir, *cacheDir, *clean, *strict); err != nil {
		fmt.Fprintf(os.Stderr, "fetchffmpeg: %v\n", err)
		os.Exit(1)
	}
}

func isWebTarget(target string) bool {
	return target == "web" || target == "js-wasm"
}

func dirsForTarget(target string) []string {
	if isWebTarget(target) {
		return nil
	}
	if target == "darwin-universal" {
		// MyGo merges resources/darwin-arm64 and resources/darwin-amd64 into a
		// universal macOS app bundle, so cleaning darwin/universal must clear
		// both architecture directories as well.
		return []string{"darwin-universal", "darwin-arm64", "darwin-amd64"}
	}
	return []string{target}
}

func run(ctx context.Context, f *fetcher, pinPath, platformsArg, outDir, cacheDir string, clean, strict bool) error {
	targets, err := parsePlatforms(platformsArg)
	if err != nil {
		return err
	}
	if clean {
		return cleanTargets(outDir, targets)
	}
	if len(targets) == 0 {
		return errors.New("no platforms specified")
	}
	pin, err := loadPin(pinPath)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if isWebTarget(target) {
			continue
		}
		plat, ok := pin.Platforms[target]
		if !ok {
			if strict {
				return fmt.Errorf("platform %q is not pinned in %s", target, pinPath)
			}
			if err := cleanTargets(outDir, []string{target}); err != nil {
				return fmt.Errorf("%s: clean stale resources: %w", target, err)
			}
			if f.stderr != nil {
				fmt.Fprintf(f.stderr, "fetchffmpeg: %s has no bundled FFmpeg pin; building with system FFmpeg fallback\n", target)
			}
			continue
		}
		if err := f.stagePlatform(ctx, pin, target, plat, outDir, cacheDir); err != nil {
			return fmt.Errorf("%s: %w", target, err)
		}
	}
	return nil
}

func cleanTargets(outDir string, targets []string) error {
	if len(targets) == 0 {
		return os.RemoveAll(outDir)
	}
	for _, target := range targets {
		for _, dir := range dirsForTarget(target) {
			if err := os.RemoveAll(filepath.Join(outDir, dir)); err != nil {
				return err
			}
		}
	}
	return nil
}

func parsePlatforms(raw string) ([]string, error) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	var out []string
	seen := map[string]bool{}
	for _, item := range fields {
		t := strings.TrimSpace(item)
		if t == "" {
			continue
		}
		if t != "web" {
			t = strings.ReplaceAll(t, "/", "-")
			parts := strings.Split(t, "-")
			if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
				return nil, fmt.Errorf("invalid platform %q (want GOOS/GOARCH)", item)
			}
			if strings.ContainsAny(t, `.\\`) {
				return nil, fmt.Errorf("invalid platform %q", item)
			}
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out, nil
}

func loadPin(path string) (pinFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pinFile{}, err
	}
	var pin pinFile
	if err := json.Unmarshal(raw, &pin); err != nil {
		return pinFile{}, fmt.Errorf("decode %s: %w", path, err)
	}
	if err := pin.validate(); err != nil {
		return pinFile{}, fmt.Errorf("invalid pin %s: %w", path, err)
	}
	return pin, nil
}

func (p pinFile) validate() error {
	if strings.TrimSpace(p.Version) == "" || strings.TrimSpace(p.Release) == "" || strings.TrimSpace(p.License) == "" || strings.TrimSpace(p.SourceURL) == "" {
		return errors.New("version, release, license, and source_url are required")
	}
	if len(p.Platforms) == 0 {
		return errors.New("platforms map is empty")
	}
	for target, plat := range p.Platforms {
		if plat.Asset == "" || strings.ContainsAny(plat.Asset, `/\`) {
			return fmt.Errorf("%s: invalid asset name %q", target, plat.Asset)
		}
		if plat.URL == "" {
			return fmt.Errorf("%s: empty url", target)
		}
		if plat.Size <= 0 {
			return fmt.Errorf("%s: invalid size %d", target, plat.Size)
		}
		if len(plat.SHA256) != 64 {
			return fmt.Errorf("%s: invalid sha256 length %d", target, len(plat.SHA256))
		}
		if _, err := hex.DecodeString(plat.SHA256); err != nil {
			return fmt.Errorf("%s: invalid sha256: %w", target, err)
		}
		if plat.Binary == "" || strings.ContainsAny(plat.Binary, `/\`) {
			return fmt.Errorf("%s: invalid binary name %q", target, plat.Binary)
		}
		if len(plat.LicenseFiles) == 0 {
			return fmt.Errorf("%s: license_files is empty", target)
		}
		for _, lf := range plat.LicenseFiles {
			if lf == "" || lf == "." || lf == ".." || strings.ContainsAny(lf, `/\`) {
				return fmt.Errorf("%s: invalid license file %q", target, lf)
			}
		}
	}
	return nil
}

func (f *fetcher) stagePlatform(ctx context.Context, pin pinFile, target string, plat platformPin, outDir, cacheDir string) error {
	zipPath, err := f.ensureArchive(ctx, plat, cacheDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(outDir, ".stage-"+target+"-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)

	if err := extractZip(zipPath, stageDir, pin, plat); err != nil {
		return err
	}
	destDir := filepath.Join(outDir, target)
	return swapDir(stageDir, destDir)
}

func (f *fetcher) ensureArchive(ctx context.Context, plat platformPin, cacheDir string) (string, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	cachePath := filepath.Join(cacheDir, plat.Asset)
	if err := verifyFile(cachePath, plat.Size, plat.SHA256); err == nil {
		return cachePath, nil
	}
	var lastErr error
	for attempt := 1; attempt <= downloadAttempts; attempt++ {
		if err := f.downloadVerified(ctx, plat, cachePath); err == nil {
			return cachePath, nil
		} else {
			lastErr = err
			if !isRetryable(err) || attempt == downloadAttempts {
				break
			}
			if f.stderr != nil {
				fmt.Fprintf(f.stderr, "fetchffmpeg: download attempt %d/%d failed for %s: %v\n", attempt, downloadAttempts, plat.Asset, err)
			}
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(f.retryBackoff * time.Duration(attempt)):
			}
		}
	}
	return "", lastErr
}

type retryableError struct{ err error }

func (e retryableError) Error() string { return e.err.Error() }
func (e retryableError) Unwrap() error { return e.err }

func isRetryable(err error) bool {
	var re retryableError
	return errors.As(err, &re)
}

func (f *fetcher) downloadVerified(ctx context.Context, plat platformPin, destPath string) error {
	u, err := url.Parse(plat.URL)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if err := f.validateURL(u); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "amdl-fetchffmpeg")

	resp, err := f.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var ue *url.Error
		if errors.As(err, &ue) && strings.Contains(ue.Err.Error(), "disallowed") {
			return err
		}
		return retryableError{err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
		return retryableError{err: fmt.Errorf("GET %s: HTTP %d", plat.URL, resp.StatusCode)}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: HTTP %d", plat.URL, resp.StatusCode)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".download-*.zip")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, plat.Size+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return retryableError{err: fmt.Errorf("read %s: %w", plat.Asset, copyErr)}
	}
	if closeErr != nil {
		return fmt.Errorf("close temp archive: %w", closeErr)
	}
	if n != plat.Size {
		return fmt.Errorf("size mismatch for %s: got %d bytes, want %d", plat.Asset, n, plat.Size)
	}
	gotHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(gotHash, plat.SHA256) {
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", plat.Asset, gotHash, plat.SHA256)
	}
	return os.Rename(tmpPath, destPath)
}

func verifyFile(path string, wantSize int64, wantSHA256 string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() || fi.Size() != wantSize {
		return fmt.Errorf("size mismatch: got %d, want %d", fi.Size(), wantSize)
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return err
	}
	got := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(got, wantSHA256) {
		return fmt.Errorf("sha256 mismatch: got %s, want %s", got, wantSHA256)
	}
	return nil
}

type extractTarget struct {
	relPath string
	mode    os.FileMode
}

func extractZip(zipPath, stageDir string, pin pinFile, plat platformPin) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer zr.Close()

	allowed := map[string]extractTarget{
		plat.Binary: {relPath: filepath.Join("bin", plat.Binary), mode: 0o755},
	}
	for _, lf := range plat.LicenseFiles {
		allowed[lf] = extractTarget{relPath: filepath.Join("licenses", "ffmpeg", lf), mode: 0o644}
	}

	seen := map[string]bool{}
	var totalBytes int64

	for _, entry := range zr.File {
		name := entry.Name
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("unexpected zip entry path %q", name)
		}
		mode := entry.Mode()
		if entry.FileInfo().IsDir() || mode&os.ModeSymlink != 0 || !mode.IsRegular() {
			return fmt.Errorf("non-regular zip entry %q (mode %s)", name, mode)
		}
		target, ok := allowed[name]
		if !ok {
			return fmt.Errorf("unexpected zip entry %q", name)
		}
		if seen[name] {
			return fmt.Errorf("duplicate zip entry %q", name)
		}
		seen[name] = true

		remaining := maxUnpackedBytes - totalBytes
		if remaining < 0 {
			return fmt.Errorf("unpacked payload exceeds %d bytes", maxUnpackedBytes)
		}
		written, err := writeZipEntry(entry, filepath.Join(stageDir, target.relPath), target.mode, remaining)
		if err != nil {
			return fmt.Errorf("extract %q: %w", name, err)
		}
		totalBytes += written
		if totalBytes > maxUnpackedBytes {
			return fmt.Errorf("unpacked payload exceeds %d bytes", maxUnpackedBytes)
		}
	}

	for name := range allowed {
		if !seen[name] {
			return fmt.Errorf("missing expected zip entry %q", name)
		}
	}

	sourceNotice := fmt.Sprintf(
		"FFmpeg %s (%s)\n"+
			"License: %s\n"+
			"Build release and corresponding source archives (ffmpeg, zlib, and build scripts):\n"+
			"%s\n",
		pin.Version, pin.Release, pin.License, pin.SourceURL,
	)
	if err := writeFileChecked(filepath.Join(stageDir, "licenses", "ffmpeg", "SOURCE.txt"), []byte(sourceNotice), 0o644); err != nil {
		return fmt.Errorf("write SOURCE.txt: %w", err)
	}
	return nil
}

func writeZipEntry(entry *zip.File, destPath string, mode os.FileMode, limit int64) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return 0, err
	}
	rc, err := entry.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	out, err := os.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(out, io.LimitReader(rc, limit+1))
	chmodErr := out.Chmod(mode)
	closeErr := out.Close()
	if copyErr != nil {
		return 0, copyErr
	}
	if chmodErr != nil {
		return 0, chmodErr
	}
	if closeErr != nil {
		return 0, closeErr
	}
	if n > limit {
		return n, fmt.Errorf("entry exceeds unpacked size limit (%d bytes)", limit)
	}
	return n, nil
}

func writeFileChecked(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func swapDir(stageDir, destDir string) error {
	var backup string
	if _, err := os.Stat(destDir); err == nil {
		backup = stageDir + ".old"
		if err := os.Rename(destDir, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(stageDir, destDir); err != nil {
		if backup != "" {
			_ = os.Rename(backup, destDir)
		}
		return err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return nil
}
