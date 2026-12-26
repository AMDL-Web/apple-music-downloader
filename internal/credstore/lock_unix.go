//go:build unix

package credstore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func privateRuntimeLockDir() string {
	dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if dir == "" || !filepath.IsAbs(dir) {
		return ""
	}
	if err := verifyPrivateDirLstat(dir); err != nil {
		return ""
	}
	return dir
}

func verifyPrivateDirLstat(dir string) error {
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return err
	}
	return checkPrivateDirStat(dir, &st)
}

func checkPrivateDirStat(dir string, st *unix.Stat_t) error {
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("credstore: lock dir %q is not a directory", dir)
	}
	if st.Uid != uint32(os.Getuid()) {
		return fmt.Errorf("credstore: lock dir %q owned by uid %d, want %d", dir, st.Uid, os.Getuid())
	}
	if st.Mode&0o077 != 0 || st.Mode&0o700 != 0o700 {
		return fmt.Errorf("credstore: lock dir %q has insecure permissions %04o (want 0700)", dir, st.Mode&0o7777)
	}
	return nil
}

func openLockFile(lockPath string, requirePrivateDir bool) (*os.File, error) {
	dir := filepath.Dir(lockPath)
	base := filepath.Base(lockPath)
	if base == "" || base == "." || base == ".." || strings.ContainsRune(base, filepath.Separator) {
		return nil, fmt.Errorf("credstore: invalid lock filename %q", lockPath)
	}

	dirFlags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC
	if requirePrivateDir {
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				return nil, err
			}
			if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return nil, err
			}
		} else if err != nil {
			return nil, err
		}
		dirFlags |= unix.O_NOFOLLOW
	} else {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}

	dirFD, err := unix.Open(dir, dirFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("credstore: open lock dir %q: %w", dir, err)
	}
	defer unix.Close(dirFD)

	if requirePrivateDir {
		var dst unix.Stat_t
		if err := unix.Fstat(dirFD, &dst); err != nil {
			return nil, err
		}
		if err := checkPrivateDirStat(dir, &dst); err != nil {
			return nil, err
		}
	}

	fd, err := unix.Openat(dirFD, base, unix.O_RDWR|unix.O_CREAT|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("credstore: open lock file %q: %w", lockPath, err)
	}
	var fst unix.Stat_t
	if err := unix.Fstat(fd, &fst); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	if fst.Mode&unix.S_IFMT != unix.S_IFREG {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("credstore: lock file %q is not a regular file", lockPath)
	}
	if fst.Uid != uint32(os.Getuid()) {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("credstore: lock file %q owned by uid %d, want %d", lockPath, fst.Uid, os.Getuid())
	}
	return os.NewFile(uintptr(fd), lockPath), nil
}

func lockFileExclusive(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX)
}

func unlockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
