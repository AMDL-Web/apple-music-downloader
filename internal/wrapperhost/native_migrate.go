package wrapperhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"amdl/internal/ext4"
)

const (
	migrateMaxFileBytes  = 128 << 20
	migrateMaxTotalBytes = 512 << 20
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// MigrationResult describes accounts migrated into the native-lite account
// store from an older QEMU disk or legacy Linux wrapper-manager directory.
type MigrationResult struct {
	FromRunner string `json:"from_runner,omitempty"`
	Accounts   int    `json:"accounts"`
	BackupPath string `json:"backup_path,omitempty"`
}

// NativeAvailable reports whether goos/goarch supports native-lite and this
// Home currently has an older QEMU or legacy Linux native manager installed.
func (h Home) NativeAvailable(goos, goarch string) bool {
	if !NativeLiteHost(goos, goarch) {
		return false
	}
	in, err := h.Current()
	if err != nil {
		return false
	}
	return !in.NativeLite()
}

func (h Home) checkStoppedForMigration() error {
	if st, err := h.ReadState(); err == nil {
		if st.PID != 0 || st.Mode == "starting" || st.Mode == "serving" || st.Mode == "login" {
			return errors.New("stop the local wrapper before migrating accounts to native-lite")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// MigrateAccountsToNativeLite losslessly copies signed-in accounts from a
// stopped QEMU data.img or a legacy Linux native/ wrapper-manager directory
// into native-lite/, preserving the original store as a backup.
func (h Home) MigrateAccountsToNativeLite(goos string) (MigrationResult, error) {
	res, finalize, _, err := h.stageMigrateAccounts(goos)
	if err != nil {
		return MigrationResult{}, err
	}
	if finalize != nil {
		if err := finalize(); err != nil {
			return MigrationResult{}, err
		}
	}
	return res, nil
}

// stageMigrateAccounts copies accounts into native-lite/ and returns finalize
// and rollback callbacks for moving the legacy store to its backup path.
func (h Home) stageMigrateAccounts(goos string) (MigrationResult, func() error, func() error, error) {
	if err := h.checkStoppedForMigration(); err != nil {
		return MigrationResult{}, nil, nil, err
	}
	if err := os.MkdirAll(h.path(nativeLiteDir, "instances"), 0o700); err != nil {
		return MigrationResult{}, nil, nil, err
	}

	// Prefer QEMU data.img when present; otherwise check legacy Linux native/.
	if st, err := os.Stat(h.ImagePath()); err == nil && st.Mode().IsRegular() {
		return h.migrateFromQEMUDisk(goos)
	}
	legacyReg := h.path(nativeDir, "data", "instances.json")
	if st, err := os.Stat(legacyReg); err == nil && st.Mode().IsRegular() {
		return h.migrateFromLegacyNative(goos)
	}
	return MigrationResult{}, nil, nil, nil
}

// RestoreQEMUBackup restores a backed-up data-qemu-backup.img to data.img when
// switching back to QEMU.
func (h Home) RestoreQEMUBackup() error {
	if _, err := os.Stat(h.ImagePath()); err == nil {
		return nil
	}
	backup := h.path(qemuBackupImageName)
	if _, err := os.Stat(backup); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return os.Rename(backup, h.ImagePath())
}

type registryEntry struct {
	ID     string `json:"id"`
	Region string `json:"region"`
	Port   int    `json:"port,omitempty"`
	Name   string `json:"name"`
}

func (h Home) migrateFromQEMUDisk(goos string) (MigrationResult, func() error, func() error, error) {
	imgPath := h.ImagePath()
	backup := h.path(qemuBackupImageName)
	finalize := func() error {
		_ = os.Remove(backup)
		if err := os.Rename(imgPath, backup); err != nil {
			return fmt.Errorf("back up %s: %w", imgPath, err)
		}
		return nil
	}
	rollback := func() error {
		return os.Rename(backup, imgPath)
	}

	f, err := os.Open(imgPath)
	if err != nil {
		return MigrationResult{}, nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return MigrationResult{}, nil, nil, err
	}

	fsys, err := ext4.Open(f, st.Size())
	if err != nil {
		f.Close()
		return MigrationResult{}, nil, nil, fmt.Errorf("open ext4 image %s: %w", imgPath, err)
	}
	rawReg, err := fsys.ReadFile("/data/instances.json", 64<<10)
	if errors.Is(err, fs.ErrNotExist) {
		f.Close()
		return MigrationResult{FromRunner: "qemu", Accounts: 0, BackupPath: backup}, finalize, rollback, nil
	}
	if err != nil {
		f.Close()
		return MigrationResult{}, nil, nil, fmt.Errorf("read /data/instances.json from %s: %w", imgPath, err)
	}
	var srcEntries []registryEntry
	if err := json.Unmarshal(rawReg, &srcEntries); err != nil {
		f.Close()
		return MigrationResult{}, nil, nil, fmt.Errorf("parse /data/instances.json: %w", err)
	}

	stageDir := h.path(nativeLiteDir, "instances.migrating")
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		f.Close()
		return MigrationResult{}, nil, nil, err
	}

	var migrated []registryEntry
	var totalBytes int64
	for _, entry := range srcEntries {
		id := strings.ToLower(strings.TrimSpace(entry.ID))
		if !canonicalUUID.MatchString(id) {
			continue
		}
		srcAcct := "/data/wrapper/rootfs/data/instances/" + id
		dstAcct := filepath.Join(stageDir, id)
		if err := extractExt4Dir(fsys, srcAcct, dstAcct, &totalBytes); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			f.Close()
			_ = os.RemoveAll(stageDir)
			return MigrationResult{}, nil, nil, fmt.Errorf("extract account %s from %s: %w", id, imgPath, err)
		}
		if err := prepareNativeAccountDir(dstAcct, goos); err != nil {
			f.Close()
			_ = os.RemoveAll(stageDir)
			return MigrationResult{}, nil, nil, err
		}
		if entry.Name != "" {
			if err := writeFileDurably(filepath.Join(dstAcct, "APPLE_ID"), []byte(entry.Name+"\n"), 0o600); err != nil {
				f.Close()
				_ = os.RemoveAll(stageDir)
				return MigrationResult{}, nil, nil, err
			}
		}
		entry.ID = id
		entry.Port = 0
		entry.Region = strings.ToLower(strings.TrimSpace(entry.Region))
		migrated = append(migrated, entry)
	}
	f.Close()

	if err := h.commitMigratedAccounts(stageDir, migrated); err != nil {
		_ = os.RemoveAll(stageDir)
		return MigrationResult{}, nil, nil, err
	}
	_ = os.RemoveAll(stageDir)
	return MigrationResult{FromRunner: "qemu", Accounts: len(migrated), BackupPath: backup}, finalize, rollback, nil
}

func (h Home) migrateFromLegacyNative(goos string) (MigrationResult, func() error, func() error, error) {
	legacyRoot := h.path(nativeDir)
	backup := h.path("native-legacy-backup")
	finalize := func() error {
		_ = os.RemoveAll(backup)
		if err := os.Rename(legacyRoot, backup); err != nil {
			return fmt.Errorf("back up legacy native directory: %w", err)
		}
		return nil
	}
	rollback := func() error {
		return os.Rename(backup, legacyRoot)
	}

	rawReg, err := os.ReadFile(filepath.Join(legacyRoot, "data", "instances.json"))
	if err != nil {
		return MigrationResult{}, nil, nil, err
	}
	var srcEntries []registryEntry
	if err := json.Unmarshal(rawReg, &srcEntries); err != nil {
		return MigrationResult{}, nil, nil, fmt.Errorf("parse legacy instances.json: %w", err)
	}

	stageDir := h.path(nativeLiteDir, "instances.migrating")
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		return MigrationResult{}, nil, nil, err
	}

	var migrated []registryEntry
	for _, entry := range srcEntries {
		id := strings.ToLower(strings.TrimSpace(entry.ID))
		if !canonicalUUID.MatchString(id) {
			continue
		}
		srcAcct := filepath.Join(legacyRoot, "data", "wrapper", "rootfs", "data", "instances", id)
		if !isDirPath(srcAcct) {
			continue
		}
		dstAcct := filepath.Join(stageDir, id)
		if err := copyPrivateTree(srcAcct, dstAcct); err != nil {
			_ = os.RemoveAll(stageDir)
			return MigrationResult{}, nil, nil, fmt.Errorf("copy legacy account %s: %w", id, err)
		}
		if err := prepareNativeAccountDir(dstAcct, goos); err != nil {
			_ = os.RemoveAll(stageDir)
			return MigrationResult{}, nil, nil, err
		}
		if entry.Name != "" {
			if err := writeFileDurably(filepath.Join(dstAcct, "APPLE_ID"), []byte(entry.Name+"\n"), 0o600); err != nil {
				_ = os.RemoveAll(stageDir)
				return MigrationResult{}, nil, nil, err
			}
		}
		entry.ID = id
		entry.Port = 0
		entry.Region = strings.ToLower(strings.TrimSpace(entry.Region))
		migrated = append(migrated, entry)
	}

	if err := h.commitMigratedAccounts(stageDir, migrated); err != nil {
		_ = os.RemoveAll(stageDir)
		return MigrationResult{}, nil, nil, err
	}
	_ = os.RemoveAll(stageDir)
	return MigrationResult{FromRunner: NativeRunner, Accounts: len(migrated), BackupPath: backup}, finalize, rollback, nil
}

func (h Home) commitMigratedAccounts(stageDir string, migrated []registryEntry) error {
	instancesDir := h.path(nativeLiteDir, "instances")
	regPath := h.path(nativeLiteDir, "instances.json")
	existing, _ := readNativeRegistry(regPath)
	seen := map[string]bool{}
	for _, e := range existing {
		seen[strings.ToLower(e.ID)] = true
	}
	for _, e := range migrated {
		dst := filepath.Join(instancesDir, e.ID)
		if isDirPath(dst) && hasNativeSessionFiles(dst) {
			// Keep an already-present native-lite session over an older backup.
			continue
		}
		_ = os.RemoveAll(dst)
		if err := os.Rename(filepath.Join(stageDir, e.ID), dst); err != nil {
			return err
		}
		if !seen[e.ID] {
			existing = append(existing, e)
			seen[e.ID] = true
		}
	}
	return writeNativeRegistry(regPath, existing)
}

func extractExt4Dir(fsys *ext4.FS, srcDir, dstDir string, totalBytes *int64) error {
	entries, err := fsys.ReadDir(srcDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		srcChild := path.Join(srcDir, e.Name)
		dstChild := filepath.Join(dstDir, e.Name)
		if e.IsDir {
			if err := extractExt4Dir(fsys, srcChild, dstChild, totalBytes); err != nil {
				return err
			}
			continue
		}
		data, err := fsys.ReadFile(srcChild, migrateMaxFileBytes)
		if err != nil {
			return err
		}
		*totalBytes += int64(len(data))
		if *totalBytes > migrateMaxTotalBytes {
			return fmt.Errorf("account data exceeds %d MB migration limit", migrateMaxTotalBytes>>20)
		}
		if err := writeStagedFile(dstChild, data, 0o600); err != nil {
			return err
		}
	}
	// Sync the directory once after staging all its files instead of per file.
	if d, derr := os.Open(dstDir); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func writeStagedFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func copyPrivateTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return copyFile(p, target, 0o600)
	})
}

func writeFileDurably(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, derr := os.Open(filepath.Dir(path)); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func readNativeRegistry(path string) ([]registryEntry, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []registryEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeNativeRegistry(path string, entries []registryEntry) error {
	if entries == nil {
		entries = []registryEntry{}
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileDurably(path, append(raw, '\n'), 0o600)
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func hasNativeSessionFiles(dir string) bool {
	return isRegularFile(filepath.Join(dir, "MUSIC_TOKEN")) &&
		isRegularFile(filepath.Join(dir, "STOREFRONT_ID"))
}

func readTrimmedFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// prepareNativeAccountDir normalizes migrated account metadata from QEMU or
// legacy Linux wrapper-manager layouts into native-lite's session directory
// (ANDROID_ID <-> device-id, plus flat sqlitedb on darwin).
func prepareNativeAccountDir(dir, goos string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	androidIDPath := filepath.Join(dir, "ANDROID_ID")
	deviceIDPath := filepath.Join(dir, "device-id")
	hasAndroid := isRegularFile(androidIDPath)
	hasDevice := isRegularFile(deviceIDPath)
	switch {
	case hasAndroid && !hasDevice:
		if id := readTrimmedFile(androidIDPath); id != "" {
			_ = writeFileDurably(deviceIDPath, []byte(id), 0o600)
		}
	case hasDevice && !hasAndroid:
		if id := readTrimmedFile(deviceIDPath); id != "" {
			_ = writeFileDurably(androidIDPath, []byte(id+"\n"), 0o600)
		}
	}
	if goos == "darwin" {
		mplDir := filepath.Join(dir, "mpl_db")
		if entries, err := os.ReadDir(mplDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.Contains(ent.Name(), ".sqlitedb") {
					continue
				}
				src := filepath.Join(mplDir, ent.Name())
				dst := filepath.Join(dir, ent.Name())
				srcInfo, serr := os.Stat(src)
				if serr != nil || !srcInfo.Mode().IsRegular() {
					continue
				}
				dstInfo, derr := os.Stat(dst)
				if derr == nil && !srcInfo.ModTime().After(dstInfo.ModTime()) {
					continue
				}
				if err := copyFile(src, dst, 0o600); err != nil {
					return fmt.Errorf("flatten macOS session database %s: %w", ent.Name(), err)
				}
			}
			// Remove mpl_db after flattening so subsequent boots never
			// overwrite live database updates with the original copies.
			if err := os.RemoveAll(mplDir); err != nil {
				return fmt.Errorf("remove migrated mpl_db: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
