package wrapperhost

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
)

// NativeRunner is Installed.Runner for a manager that runs as a process of
// this machine instead of in a QEMU guest. The guest is a Linux x86_64 VM, so
// on a Linux x86_64 host whose kernel allows unprivileged user namespaces,
// which wrapper-lite-rootless needs, the guest's own manager binary runs here
// directly.
const NativeRunner = "native"

// NativeAccel is State.Accel for a native manager: there is no emulator.
const NativeAccel = "native"

// managerName is the manager binary at the root of the guest's initramfs
// (manager/guest/build.sh in GuestRepo).
const managerName = "wrapper-manager"

// nativeDir is the native manager's working directory: it keeps its
// registry, accounts and the wrapper-lite payload in data/ under it. Like
// data.img it holds the accounts, so only a purge removes it.
const nativeDir = "native"

// NativeHost reports whether this machine can run the local wrapper natively
// without QEMU: darwin/arm64, linux/amd64, or windows/amd64 via native-lite
// (requiring neither QEMU nor Linux user namespaces).
func NativeHost(goos, goarch string) bool {
	return NativeLiteHost(goos, goarch)
}

// NativeNext reports whether an install now runs without QEMU: the host can
// run natively and no QEMU guest disk holds accounts.
func (h Home) NativeNext(host bool) bool {
	if !host {
		return false
	}
	if in, err := h.Current(); err == nil && !in.Native() && in.Kind == ManagerGuest {
		return false
	}
	_, err := os.Stat(h.ImagePath())
	return errors.Is(err, os.ErrNotExist)
}

// NativeLiteNext reports whether a fresh install or ordinary update should use
// native-lite directly (without migrating accounts): true only on a native-lite
// host when neither a QEMU guest/disk nor a legacy Linux native wrapper/store
// is present. Existing QEMU or legacy Linux native installs switch via
// SwitchToNativeLite so signed-in accounts are migrated rather than dropped.
func (h Home) NativeLiteNext(host bool) bool {
	if !h.NativeNext(host) {
		return false
	}
	if in, err := h.Current(); err == nil && !in.NativeLite() && in.Kind == ManagerGuest {
		return false
	}
	if _, err := os.Stat(h.path(nativeDir, "data", "instances.json")); err == nil {
		return false
	}
	return true
}

// NativeLite reports whether in runs native-lite-server processes directly
// through the built-in multi-account hub.
func (in Installed) NativeLite() bool { return in.Runner == NativeLiteRunner }

// Native reports whether in runs as a process of this machine without QEMU
// (pure-Go Hiro, native-lite, or the legacy Linux wrapper-manager runner).
func (in Installed) Native() bool {
	return in.Runner == NativeRunner || in.Runner == NativeLiteRunner || in.Runner == HiroRunner
}

// managerPath is the native manager binary of in.
func (h Home) managerPath(in Installed) string { return h.path("assets", in.ID, managerName) }

// extractManager copies the manager binary out of the gzipped newc cpio
// archive at initrd into dst.
func extractManager(initrd, dst string) error {
	f, err := os.Open(initrd)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", initrd, err)
	}
	r := bufio.NewReader(z)
	for {
		name, size, mode, err := cpioHeader(r)
		if err != nil {
			return fmt.Errorf("%s: %w", initrd, err)
		}
		if name == "TRAILER!!!" {
			return fmt.Errorf("%s has no %s", initrd, managerName)
		}
		if path.Clean(strings.TrimPrefix(name, "./")) == managerName && mode&0o170000 == 0o100000 {
			if size > unpackLimit {
				return fmt.Errorf("%s in %s is larger than %d MB", managerName, initrd, unpackLimit>>20)
			}
			return writeFile(io.LimitReader(r, size), dst, 0o700)
		}
		if _, err := io.CopyN(io.Discard, r, pad4(size)); err != nil {
			return fmt.Errorf("%s: %w", initrd, err)
		}
	}
}

// cpioHeader reads one newc header and its name, leaving r at the entry's
// data.
func cpioHeader(r *bufio.Reader) (name string, size int64, mode uint32, err error) {
	var hdr [110]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return "", 0, 0, err
	}
	if string(hdr[:6]) != "070701" && string(hdr[:6]) != "070702" {
		return "", 0, 0, errors.New("not a newc cpio archive")
	}
	field := func(i int) (uint64, error) { return strconv.ParseUint(string(hdr[6+8*i:14+8*i]), 16, 32) }
	m, err1 := field(1)
	sz, err2 := field(6)
	n, err3 := field(11)
	if err := errors.Join(err1, err2, err3); err != nil || n == 0 || n > 4096 {
		return "", 0, 0, errors.New("bad cpio header")
	}
	// The name and its NUL end where header and name together fill 4 bytes.
	raw := make([]byte, pad4(110+int64(n))-110)
	if _, err := io.ReadFull(r, raw); err != nil {
		return "", 0, 0, err
	}
	return string(raw[:n-1]), int64(sz), uint32(m), nil
}

func pad4(n int64) int64 { return (n + 3) &^ 3 }

// managerCommand runs the native manager on the loopback port, installing the
// pinned payload from payloadURL.
func (h Home) managerCommand(in Installed, payloadURL string) *exec.Cmd {
	cmd := exec.Command(h.managerPath(in), "-host", "127.0.0.1", "-port", strconv.Itoa(in.Port),
		"-payload-url", payloadURL, "-payload-sha256", in.Lite.SHA256)
	cmd.Dir = h.path(nativeDir)
	return cmd
}
