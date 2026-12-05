package wrapperhost

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// nativeUnpackTotalLimit caps the total extracted size of one native-runtime archive.
const nativeUnpackTotalLimit = 512 << 20

// InstallNativeLite downloads, verifies, and unpacks the pinned native-lite
// runtime for goos/goarch. Signed-in accounts in native-lite/ survive updates.
func (h Home) InstallNativeLite(ctx context.Context, f Fetcher, p NativePin, goos, goarch string, now time.Time, report func(Progress)) (Installed, error) {
	staged, zipPath, err := h.stageNativeLite(ctx, f, p, goos, goarch, now, report)
	if err != nil {
		return Installed{}, err
	}
	in, err := h.recordNativeLite(staged)
	if err == nil {
		_ = os.Remove(zipPath)
	}
	return in, err
}

// SwitchToNativeLite atomically switches a stopped QEMU or legacy Linux native
// install to native-lite: it downloads and stages the runtime first, then
// copies signed-in accounts, and only commits the backup rename and
// installed.json once both succeed. Any failure leaves the existing runner,
// assets, and account store untouched.
func (h Home) SwitchToNativeLite(ctx context.Context, f Fetcher, p NativePin, goos, goarch string, now time.Time, onMigrating func(), report func(Progress)) (Installed, MigrationResult, error) {
	if err := h.checkStoppedForMigration(); err != nil {
		return Installed{}, MigrationResult{}, err
	}
	prev, prevErr := h.Current()
	staged, zipPath, err := h.stageNativeLite(ctx, f, p, goos, goarch, now, report)
	if err != nil {
		return Installed{}, MigrationResult{}, err
	}
	cleanupStaged := func() {
		if prevErr != nil || prev.ID != staged.ID {
			_ = os.RemoveAll(h.nativeLiteRuntimeDir(staged))
		}
	}
	if onMigrating != nil {
		onMigrating()
	}
	mig, finalizeBackup, rollbackBackup, err := h.stageMigrateAccounts(goos)
	if err != nil {
		cleanupStaged()
		return Installed{}, MigrationResult{}, err
	}
	if finalizeBackup != nil {
		if err := finalizeBackup(); err != nil {
			cleanupStaged()
			return Installed{}, MigrationResult{}, err
		}
	}
	in, err := h.recordNativeLite(staged)
	if err != nil {
		if rollbackBackup != nil {
			_ = rollbackBackup()
		}
		cleanupStaged()
		return Installed{}, MigrationResult{}, err
	}
	_ = os.Remove(zipPath)
	return in, mig, nil
}

func (h Home) stageNativeLite(ctx context.Context, f Fetcher, p NativePin, goos, goarch string, now time.Time, report func(Progress)) (Installed, string, error) {
	plat, err := p.Platform(goos, goarch)
	if err != nil {
		return Installed{}, "", err
	}
	if err := p.valid(goos, goarch); err != nil {
		return Installed{}, "", err
	}
	if err := h.prepare(); err != nil {
		return Installed{}, "", err
	}
	if report == nil {
		report = func(Progress) {}
	}
	zipPath := h.path("download-native-" + plat.SHA256[:12] + ".zip")
	if err := Download(ctx, f, plat.AssetInfo(), zipPath, report); err != nil {
		return Installed{}, "", err
	}
	report(Progress{Phase: Unpacking})
	short := p.Commit[:min(12, len(p.Commit))]
	in := Installed{
		ID:              short,
		Commit:          p.Commit,
		SHA256:          plat.SHA256,
		Source:          "release " + p.Tag,
		At:              now,
		ProtocolVersion: p.ProtocolVersion,
	}
	if err := h.stageNativeTree(zipPath, goos, in); err != nil {
		return Installed{}, "", err
	}
	return in, zipPath, nil
}

// ImportNativeLite installs a local native-runtime-<os>-<arch>.zip or extracted
// native-runtime directory for goos/goarch.
func (h Home) ImportNativeLite(src, goos, goarch string, now time.Time) (Installed, error) {
	if !NativeLiteHost(goos, goarch) {
		return Installed{}, fmt.Errorf("native-lite is not supported on %s/%s", goos, goarch)
	}
	if err := h.prepare(); err != nil {
		return Installed{}, err
	}
	sum, err := fileSHA256(src)
	if err != nil {
		return Installed{}, err
	}
	in := Installed{
		ID:              "import-" + sum[:12],
		SHA256:          sum,
		Source:          "import of " + filepath.Base(src),
		At:              now,
		ProtocolVersion: NativeProtocolVersion,
	}
	if err := h.stageNativeTree(src, goos, in); err != nil {
		return Installed{}, err
	}
	return h.recordNativeLite(in)
}

// EnsureNativeLiteBundle imports src into h when no native-lite runtime is
// installed yet, its runtime binary is missing, or its SHA-256 differs from
// src (for example after a container image upgrade). Signed-in accounts under
// native-lite/ and the assigned loopback port are preserved across updates.
func (h Home) EnsureNativeLiteBundle(src, goos, goarch string, now time.Time) (Installed, bool, error) {
	if !NativeLiteHost(goos, goarch) {
		return Installed{}, false, fmt.Errorf("native-lite is not supported on %s/%s", goos, goarch)
	}
	sum, err := fileSHA256(src)
	if err != nil {
		return Installed{}, false, err
	}
	if cur, err := h.Current(); err == nil && cur.NativeLite() && cur.SHA256 == sum {
		bin := filepath.Join(h.nativeLiteRuntimeDir(cur), nativeServerBinary(goos))
		if st, statErr := os.Stat(bin); statErr == nil && st.Mode().IsRegular() {
			return cur, false, nil
		}
	}
	in, err := h.ImportNativeLite(src, goos, goarch, now)
	if err != nil {
		return Installed{}, false, err
	}
	return in, true, nil
}

// nativeLiteRuntimeDir returns the unpacked native-runtime directory for in.
func (h Home) nativeLiteRuntimeDir(in Installed) string {
	return h.path("assets", in.ID)
}

func (h Home) stageNativeTree(src, goos string, in Installed) error {
	dst := h.nativeLiteRuntimeDir(in)
	tmp := dst + ".tmp"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if err := extractNativeTree(src, tmp, goos); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	srvName := nativeServerBinary(goos)
	sentinel := filepath.FromSlash(nativeSentinelFile(goos))
	for _, req := range []string{srvName, sentinel} {
		st, err := os.Stat(filepath.Join(tmp, req))
		if err != nil || !st.Mode().IsRegular() {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("%s has no %s; expected a native-runtime archive for %s", src, req, goos)
		}
	}
	if goos != "windows" {
		if err := os.Chmod(filepath.Join(tmp, srvName), 0o755); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
	}
	_ = os.RemoveAll(dst)
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return nil
}

func (h Home) recordNativeLite(in Installed) (Installed, error) {
	if err := os.MkdirAll(h.path(nativeLiteDir, "instances"), 0o700); err != nil {
		return Installed{}, err
	}
	port := h.preservedPort()
	if port == 0 {
		var err error
		if port, err = freePort(); err != nil {
			return Installed{}, err
		}
	}
	in.Kind = ManagerGuest
	in.Runner = NativeLiteRunner
	in.ProtocolVersion = NativeProtocolVersion
	in.QEMU = ""
	in.Lite = LitePin{}
	in.Port = port
	if err := writeJSON(h.path("native.json"), map[string]int{"port": in.Port}); err != nil {
		return Installed{}, err
	}
	return h.record(in)
}

// preservedPort returns the loopback port previously assigned to any local
// wrapper install (installed.json, native.json, or disk.json) so wrapper.address
// stays valid across migrations and reinstalls.
func (h Home) preservedPort() int {
	if prev, err := h.Current(); err == nil && prev.Port != 0 {
		return prev.Port
	}
	for _, name := range []string{"native.json", "disk.json"} {
		raw, err := os.ReadFile(h.path(name))
		if err != nil {
			continue
		}
		var kept struct {
			Port int `json:"port"`
		}
		if json.Unmarshal(raw, &kept) == nil && kept.Port != 0 {
			return kept.Port
		}
	}
	return 0
}

// extractNativeTree copies a native-runtime zip archive or directory into dst,
// stripping a leading "native-runtime/" directory when present.
func extractNativeTree(src, dst, goos string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if st.IsDir() {
		root := src
		if sub := filepath.Join(src, "native-runtime"); isDirPath(sub) {
			root = sub
		}
		var total int64
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			clean, ok := cleanArchiveRel(relSlash)
			if !ok {
				return fmt.Errorf("unsafe path %q in %s", relSlash, src)
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
			if total > nativeUnpackTotalLimit {
				return fmt.Errorf("%s exceeds %d MB unpacked limit", src, nativeUnpackTotalLimit>>20)
			}
			target, ok := safeJoinUnder(dst, clean)
			if !ok {
				return fmt.Errorf("unsafe path %q in %s", relSlash, src)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			perm := os.FileMode(0o600)
			if isNativeExecutable(goos, clean) || info.Mode()&0o111 != 0 {
				perm = 0o755
			}
			return copyFile(p, target, perm)
		})
	}

	z, err := zip.OpenReader(src)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	defer z.Close()

	var total int64
	for _, f := range z.File {
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		clean, ok := cleanArchiveRel(f.Name)
		if !ok {
			return fmt.Errorf("unsafe path %q in %s", f.Name, src)
		}
		if clean == "" {
			continue
		}
		if f.UncompressedSize64 > unpackLimit {
			return fmt.Errorf("%s in %s is larger than %d MB", f.Name, src, unpackLimit>>20)
		}
		total += int64(f.UncompressedSize64)
		if total > nativeUnpackTotalLimit {
			return fmt.Errorf("%s exceeds %d MB unpacked limit", src, nativeUnpackTotalLimit>>20)
		}
		target, ok := safeJoinUnder(dst, clean)
		if !ok {
			return fmt.Errorf("unsafe path %q in %s", f.Name, src)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		perm := os.FileMode(0o600)
		if isNativeExecutable(goos, clean) || f.Mode()&0o111 != 0 {
			perm = 0o755
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		err = writeFile(io.LimitReader(r, unpackLimit), target, perm)
		r.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// cleanArchiveRel normalizes a zip/relative path, stripping a leading
// "native-runtime/" segment if present and rejecting traversal or absolute paths.
func cleanArchiveRel(name string) (string, bool) {
	name = strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", false
	}
	cleaned := path.Clean(strings.TrimPrefix(name, "./"))
	if cleaned == "." || cleaned == "" {
		return "", true
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	if cleaned == "native-runtime" {
		return "", true
	}
	cleaned = strings.TrimPrefix(cleaned, "native-runtime/")
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

// safeJoinUnder joins a slash-separated relative path under dst and confirms
// the cleaned result stays strictly beneath dst (Zip Slip barrier).
func safeJoinUnder(dst, relSlash string) (string, bool) {
	if strings.Contains(relSlash, "..") {
		return "", false
	}
	rel := filepath.FromSlash(relSlash)
	if !filepath.IsLocal(rel) {
		return "", false
	}
	base, err := filepath.Abs(dst)
	if err != nil {
		return "", false
	}
	target := filepath.Clean(filepath.Join(base, rel))
	prefix := base + string(os.PathSeparator)
	if !strings.HasPrefix(target, prefix) {
		return "", false
	}
	return target, true
}

func isDirPath(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// ImportAuto inspects src (a zip or directory) and installs it via
// ImportNativeLite when it holds a native-lite runtime, or via Import (QEMU)
// when it holds a manager-qemu-guest artifact.
func (h Home) ImportAuto(src, goos, goarch string, now time.Time) (Installed, error) {
	if isNativeRuntimeArchive(src, goos) {
		return h.ImportNativeLite(src, goos, goarch, now)
	}
	return h.Import(src, false, now)
}

// isNativeRuntimeArchive reports whether src (a zip or directory) looks like a
// native-runtime package rather than a manager-qemu-guest artifact.
func isNativeRuntimeArchive(src, goos string) bool {
	srvName := nativeServerBinary(goos)
	st, err := os.Stat(src)
	if err != nil {
		return false
	}
	if st.IsDir() {
		if _, err := os.Stat(filepath.Join(src, srvName)); err == nil {
			return true
		}
		if _, err := os.Stat(filepath.Join(src, "native-runtime", srvName)); err == nil {
			return true
		}
		return false
	}
	z, err := zip.OpenReader(src)
	if err != nil {
		return false
	}
	defer z.Close()
	for _, f := range z.File {
		if clean, ok := cleanArchiveRel(f.Name); ok && clean == srvName {
			return true
		}
	}
	return false
}
