package app

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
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

func (a *App) formatDesktopLog(homeDir string) string {
	if a.clientLogs == nil || a.clientLogs.Flight == nil {
		return ""
	}
	entries := a.clientLogs.Flight.Snapshot(logging.Filter{})
	var b strings.Builder
	for _, e := range entries {
		clean := logging.SanitizeEntry(e, homeDir)
		b.WriteString(logging.FormatTextLine(clean))
		b.WriteByte('\n')
	}
	return b.String()
}

// ExportDiagnostics opens the native save dialog and writes a sanitized
// troubleshooting .zip bundle (backend flight-recorder bundle + desktop client
// log, with local disk fallback if the backend is unreachable).
func (a *App) ExportDiagnostics(done func(path, err string)) {
	now := time.Now().UTC()
	defaultName := fmt.Sprintf("amdl-diagnostics-%s.zip", now.Format("20060102-150405"))
	cli := a.store.Client()
	startErr := a.startErr
	dataDir := a.dirs.Data
	isDemo := a.demo != nil

	go func() {
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      a.win,
			Title:       locales.DialogExportLogs(),
			DefaultPath: defaultDiagnosticsExportPath(defaultName),
			Filters: []mygo.FileFilter{
				{Name: "ZIP Archive", Extensions: []string{"zip"}},
			},
		})
		if err != nil {
			a.log.Warn("export diagnostics dialog failed", "error", err)
			a.post(func() { done("", err.Error()) })
			return
		}
		if dest == "" {
			a.post(func() { done("", "") })
			return
		}

		homeDir := logging.DefaultHomeDir()
		desktopLog := a.formatDesktopLog(homeDir)

		var bundle []byte
		if cli != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			backendZip, _, _, expErr := cli.ExportLogs(ctx, url.Values{"format": {"zip"}})
			cancel()
			if expErr == nil && len(backendZip) > 0 {
				bundle, err = mergeDesktopLogIntoZip(backendZip, desktopLog, now)
				if err != nil {
					a.log.Warn("failed to merge desktop.log into backend bundle", "error", err)
					bundle = backendZip
				}
			} else if expErr != nil {
				a.log.Warn("backend diagnostic export failed; falling back to local logs", "error", expErr)
			}
		}
		if len(bundle) == 0 {
			localDir := dataDir
			if isDemo {
				localDir = ""
			}
			bundle, err = buildLocalFallbackZip(startErr, desktopLog, localDir, homeDir, now)
			if err != nil {
				a.post(func() { done("", err.Error()) })
				return
			}
		}

		if err := os.WriteFile(dest, bundle, 0o600); err != nil {
			a.log.Error("write diagnostic bundle failed", "error", err)
			a.post(func() { done("", err.Error()) })
			return
		}
		a.log.Info("exported diagnostic bundle", "bytes", len(bundle))
		a.post(func() { done(dest, "") })
	}()
}

// mergeDesktopLogIntoZip copies every entry from backendZip into a fresh zip
// archive and appends desktop.log when non-empty.
func mergeDesktopLogIntoZip(backendZip []byte, desktopLog string, now time.Time) ([]byte, error) {
	if strings.TrimSpace(desktopLog) == "" {
		return backendZip, nil
	}
	zr, err := zip.NewReader(bytes.NewReader(backendZip), int64(len(backendZip)))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, f := range zr.File {
		if f.Name == "desktop.log" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		hdr := f.FileHeader
		w, err := zw.CreateHeader(&hdr)
		if err != nil {
			_ = rc.Close()
			_ = zw.Close()
			return nil, err
		}
		_, copyErr := io.Copy(w, rc)
		_ = rc.Close()
		if copyErr != nil {
			_ = zw.Close()
			return nil, copyErr
		}
	}
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:     "desktop.log",
		Method:   zip.Deflate,
		Modified: now.UTC(),
	})
	if err != nil {
		_ = zw.Close()
		return nil, err
	}
	if _, err := w.Write([]byte(desktopLog)); err != nil {
		_ = zw.Close()
		return nil, err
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
