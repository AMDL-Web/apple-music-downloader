package usertoken

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"amdl/internal/sysproc"
)

const (
	// StoreDirName is the directory, next to the database file, that holds
	// manually provided per-account media-user-tokens. It is created 0700.
	StoreDirName = "usertoken"
	// StoreFileName is the file stem for the implicit account; named accounts
	// use accountFilePrefix plus a sanitized account id.
	StoreFileName     = "wrapper-token.json"
	accountFilePrefix = "account-"
	maxStoreRead      = 64 << 10
)

// storeFileName is the per-account file stem: StoreFileName for the implicit
// account, account-<id>.json for another, the id reduced to characters safe in
// a file name.
func storeFileName(accountID string) string {
	if accountID == "" || accountID == implicitID {
		return StoreFileName
	}
	var b strings.Builder
	for _, r := range accountID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return accountFilePrefix + b.String() + ".json"
}

// StoreDir is the directory amdl keeps manual per-account tokens in, for a
// database at dbPath.
func StoreDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), StoreDirName)
}

type tokenStore struct {
	dir  string
	name string
}

func (s tokenStore) file() string {
	if s.name == "" {
		return StoreFileName
	}
	return s.name
}

func (s tokenStore) path() string { return filepath.Join(s.dir, s.file()) }

// saveJSON writes st to a temporary file in the store directory, created
// atomically with mode 0600 (and a protected owner-only NTFS DACL on Windows),
// and renames it over the target file, so readers see either old or new state.
func (s tokenStore) saveJSON(st any) error {
	return s.saveJSONWithCreate(st, sysproc.CreatePrivateTemp)
}

func (s tokenStore) saveJSONWithCreate(st any, createPrivateTemp func(dir, pattern string) (*os.File, error)) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	// MkdirAll leaves an existing directory's mode alone.
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if createPrivateTemp == nil {
		createPrivateTemp = sysproc.CreatePrivateTemp
	}
	tmp, err := createPrivateTemp(s.dir, s.file()+".*.tmp")
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path()); err != nil {
		return err
	}
	done = true
	return nil
}

// drop removes the file and any temporary file a crashed save left; a missing
// file is not an error.
func (s tokenStore) drop() error {
	err := os.Remove(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return errors.Join(err, s.sweep())
}

// sweep removes temporary files a save left behind when the process died
// between creating and renaming one.
func (s tokenStore) sweep() error {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, s.file()+".") || !strings.HasSuffix(name, ".tmp") {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
