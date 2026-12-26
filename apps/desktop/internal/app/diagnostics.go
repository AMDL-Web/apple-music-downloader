package app

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/audio"

	"amdl/internal/buildinfo"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/logging"
)

func newClientLogging(diskPath string) *logging.System {
	cfg := config.LoggingConfig{
		Level:      "info",
		Console:    true,
		BufferSize: 0,
	}
	sys, err := logging.NewWithOptions(cfg, logging.Options{
		Console:        os.Stderr,
		DiskPath:       diskPath,
		DiskMaxBytes:   2 << 20, // 2 MiB x 2 = 4 MiB max for desktop client log
		FlightCapacity: 1000,
		ErrorCapacity:  200,
	})
	if err != nil {
		// Fall back to stderr-only logger if initialization ever fails.
		return &logging.System{
			Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})),
		}
	}
	return sys
}

func (a *App) clientDiagnosticMode() string {
	switch {
	case a.demo != nil:
		return "demo"
	case a.settings.Mode != "":
		return string(a.settings.Mode)
	case runtime.GOOS == "js":
		return "wasm"
	default:
		return "standalone"
	}
}

func (a *App) formatDesktopLogHeader() string {
	info := buildinfo.Get()
	var b strings.Builder
	fmt.Fprintf(&b, "# AMDL Client Diagnostics\n")
	fmt.Fprintf(&b, "# Version: %s (commit %s, built %s)\n", info.Version, info.Commit, info.BuildDate)
	out := audio.Status()
	outputDesc := "inactive"
	if out.Backend != "" || out.SampleRate > 0 {
		backend := out.Backend
		if backend == "" {
			backend = "default"
		}
		outputDesc = fmt.Sprintf("%s %dHz", backend, out.SampleRate)
		if out.HardwareRate > 0 && out.HardwareRate != out.SampleRate {
			outputDesc += fmt.Sprintf(" (hw %dHz)", out.HardwareRate)
		}
		if out.Format != "" {
			outputDesc += " " + out.Format
		}
		if out.BitPerfect {
			outputDesc += " bit-perfect"
		}
	}
	fmt.Fprintf(&b, "# Runtime: %s %s/%s | Mode: %s | Output: %s\n",
		runtime.Version(), runtime.GOOS, runtime.GOARCH, a.clientDiagnosticMode(), outputDesc)
	return b.String()
}

func (a *App) formatDesktopLog(homeDir string) string {
	if a.clientLogs == nil || a.clientLogs.Flight == nil {
		return ""
	}
	entries := a.clientLogs.Flight.Snapshot(logging.Filter{})
	var b strings.Builder
	b.WriteString(a.formatDesktopLogHeader())
	for _, e := range entries {
		clean := logging.SanitizeEntry(e, homeDir)
		b.WriteString(logging.FormatTextLine(clean))
		b.WriteByte('\n')
	}
	return b.String()
}

// buildDiagnosticBundle fetches the backend flight-recorder .zip bundle (when
// reachable) and merges desktop.log, falling back to a local sanitized bundle
// if the backend cannot be reached.
func (a *App) buildDiagnosticBundle(cli *client.Client, startErr, dataDir string, isDemo bool, now time.Time) ([]byte, error) {
	homeDir := logging.DefaultHomeDir()

	var backendZip []byte
	if cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		raw, _, _, expErr := cli.ExportLogs(ctx, url.Values{"format": {"zip"}})
		cancel()
		if expErr == nil && len(raw) > 0 {
			backendZip = raw
		} else if expErr != nil {
			a.log.Warn("backend diagnostic export failed; falling back to local logs", "error", expErr)
		}
	}

	desktopLog := a.formatDesktopLog(homeDir)
	if len(backendZip) > 0 {
		bundle, err := mergeDesktopLogIntoZip(backendZip, desktopLog, now)
		if err == nil {
			return bundle, nil
		}
		// Never return an unvalidated raw backendZip on merge/validation failure.
		a.log.Warn("rejected invalid backend diagnostic bundle; falling back to local logs", "error", err)
		desktopLog = a.formatDesktopLog(homeDir)
	}

	localDir := dataDir
	if isDemo {
		localDir = ""
	}
	return buildLocalFallbackZip(startErr, desktopLog, localDir, homeDir, now)
}

const (
	maxDiagZipEntries    = 64
	maxDiagZipEntryBytes = 32 << 20
	maxDiagZipTotalBytes = 64 << 20
)

func validateDiagZipEntryName(name string, infoIsDir bool) (clean string, isDir bool, err error) {
	if name == "" {
		return "", false, errors.New("diagnostic zip contains empty entry name")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", false, fmt.Errorf("diagnostic zip entry %q contains control character", name)
		}
	}
	if strings.ContainsRune(name, '\\') {
		return "", false, fmt.Errorf("diagnostic zip entry %q contains backslash", name)
	}
	if strings.HasPrefix(name, "/") {
		return "", false, fmt.Errorf("diagnostic zip entry %q is absolute", name)
	}
	if len(name) >= 2 && name[1] == ':' && ((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return "", false, fmt.Errorf("diagnostic zip entry %q has drive prefix", name)
	}
	trailingSlash := strings.HasSuffix(name, "/")
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return "", false, fmt.Errorf("diagnostic zip entry %q is unsafe", name)
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, ':') {
			return "", false, fmt.Errorf("diagnostic zip entry %q contains unsafe path segment", name)
		}
	}
	return strings.Join(parts, "/"), infoIsDir || trailingSlash, nil
}

// mergeDesktopLogIntoZip validates and repacks every entry from backendZip
// into a fresh zip archive (enforcing entry-count, uncompressed size, and safe
// relative-path/non-symlink invariants) and appends desktop.log when non-empty.
func mergeDesktopLogIntoZip(backendZip []byte, desktopLog string, now time.Time) ([]byte, error) {
	if len(backendZip) > maxDiagZipTotalBytes {
		return nil, fmt.Errorf("diagnostic zip exceeds %d byte compressed limit", maxDiagZipTotalBytes)
	}
	zr, err := zip.NewReader(bytes.NewReader(backendZip), int64(len(backendZip)))
	if err != nil {
		return nil, err
	}
	if len(zr.File) > maxDiagZipEntries {
		return nil, fmt.Errorf("diagnostic zip has too many entries (%d > %d)", len(zr.File), maxDiagZipEntries)
	}

	hasDesktopLog := strings.TrimSpace(desktopLog) != ""
	var (
		out           bytes.Buffer
		totalExpanded int64
		seen          = make(map[string]bool, len(zr.File))
	)
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		if f.Mode()&(os.ModeSymlink|os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice|os.ModeIrregular) != 0 {
			_ = zw.Close()
			return nil, fmt.Errorf("diagnostic zip entry %q has disallowed file mode", f.Name)
		}
		cleanName, isDir, err := validateDiagZipEntryName(f.Name, f.FileInfo().IsDir())
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if hasDesktopLog && !isDir && cleanName == "desktop.log" {
			continue
		}
		if seen[cleanName] {
			_ = zw.Close()
			return nil, fmt.Errorf("diagnostic zip contains duplicate entry %q", cleanName)
		}
		seen[cleanName] = true
		if isDir {
			hdr := &zip.FileHeader{
				Name:     cleanName + "/",
				Method:   zip.Store,
				Modified: f.Modified,
			}
			hdr.SetMode(os.ModeDir | 0o755)
			if _, err := zw.CreateHeader(hdr); err != nil {
				_ = zw.Close()
				return nil, err
			}
			continue
		}
		if f.UncompressedSize64 > uint64(maxDiagZipEntryBytes) {
			_ = zw.Close()
			return nil, fmt.Errorf("diagnostic zip entry %q exceeds %d byte limit", cleanName, maxDiagZipEntryBytes)
		}
		remaining := int64(maxDiagZipTotalBytes) - totalExpanded
		if remaining < 0 {
			remaining = 0
		}
		limit := min(int64(maxDiagZipEntryBytes), remaining)

		rc, err := f.Open()
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		hdr := &zip.FileHeader{
			Name:     cleanName,
			Method:   zip.Deflate,
			Modified: f.Modified,
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = rc.Close()
			_ = zw.Close()
			return nil, err
		}
		n, copyErr := io.Copy(w, io.LimitReader(rc, limit+1))
		_ = rc.Close()
		if copyErr != nil {
			_ = zw.Close()
			return nil, copyErr
		}
		if n > limit {
			_ = zw.Close()
			return nil, fmt.Errorf("diagnostic zip exceeds uncompressed size limit (%d bytes)", maxDiagZipTotalBytes)
		}
		totalExpanded += n
	}
	if hasDesktopLog {
		hdr := &zip.FileHeader{
			Name:     "desktop.log",
			Method:   zip.Deflate,
			Modified: now.UTC(),
		}
		hdr.SetMode(0o644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := w.Write([]byte(desktopLog)); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// buildLocalFallbackZip creates a sanitized troubleshooting zip directly from
// Desktop's client log and any local backend log files on disk when the
// backend HTTP API cannot be reached.
func buildLocalFallbackZip(startErr, desktopLog, dataDir, homeDir string, now time.Time) ([]byte, error) {
	info := buildinfo.Get()
	var sum strings.Builder
	fmt.Fprintf(&sum, "AMDL Desktop Diagnostic Bundle (Local Fallback)\n")
	fmt.Fprintf(&sum, "Generated: %s\n", now.UTC().Format(time.RFC3339))
	fmt.Fprintf(&sum, "Version:   %s (commit %s, built %s)\n", info.Version, info.Commit, info.BuildDate)
	fmt.Fprintf(&sum, "Runtime:   %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&sum, "Backend:   unreachable\n")
	if startErr != "" {
		fmt.Fprintf(&sum, "StartErr:  %s\n", logging.SanitizeExportText(startErr, homeDir))
	}

	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	writeEntry := func(name string, data []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{
			Name:     name,
			Method:   zip.Deflate,
			Modified: now.UTC(),
		})
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if err := writeEntry("summary.txt", []byte(sum.String())); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if strings.TrimSpace(desktopLog) != "" {
		if err := writeEntry("desktop.log", []byte(desktopLog)); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if dataDir != "" {
		logsDir := filepath.Join(dataDir, "server", "logs")
		for _, candidate := range []struct {
			src  string
			dest string
		}{
			{filepath.Join(logsDir, "diagnostics.jsonl.1"), "server-diagnostics.1.jsonl"},
			{filepath.Join(logsDir, "diagnostics.jsonl"), "server-diagnostics.jsonl"},
			{filepath.Join(logsDir, "server.log"), "server.log"},
		} {
			if raw, err := readTailFile(candidate.src, 4<<20); err == nil && len(raw) > 0 {
				sanitized := logging.SanitizeExportText(string(raw), homeDir)
				if err := writeEntry(candidate.dest, []byte(sanitized)); err != nil {
					_ = zw.Close()
					return nil, err
				}
			}
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func readTailFile(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > maxBytes {
		if _, err := f.Seek(st.Size()-maxBytes, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func defaultDiagnosticsExportPath(defaultName string) string {
	if dir := defaultDiagnosticsExportDir(); dir != "" {
		return filepath.Join(dir, defaultName)
	}
	return defaultName
}

func firstExistingDir(candidates ...string) string {
	for _, dir := range candidates {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir
		}
	}
	return ""
}
