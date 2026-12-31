//go:build linux

package media

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

func isDiskBackedLinuxDir(dir string) bool {
	var sfs unix.Statfs_t
	if err := unix.Statfs(dir, &sfs); err != nil {
		return false
	}
	return sfs.Type != unix.TMPFS_MAGIC && sfs.Type != unix.RAMFS_MAGIC
}

func diskBackedTempDir(t *testing.T) string {
	t.Helper()
	if d := t.TempDir(); isDiskBackedLinuxDir(d) {
		return d
	}
	if isDiskBackedLinuxDir("/var/tmp") {
		d, err := os.MkdirTemp("/var/tmp", "amdl-fadvise-test-*")
		if err == nil {
			t.Cleanup(func() { _ = os.RemoveAll(d) })
			return d
		}
	}
	t.Skip("no disk-backed temp filesystem available for Linux mincore verification")
	return ""
}

func mincoreResidentPages(t *testing.T, path string, size int64) (resident, total int) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	pageSize := os.Getpagesize()
	total = int((size + int64(pageSize) - 1) / int64(pageSize))
	data, err := unix.Mmap(int(f.Fd()), 0, int(size), unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		t.Fatalf("mmap %s: %v", path, err)
	}
	defer unix.Munmap(data)
	vec := make([]byte, total)
	_, _, errno := syscall.Syscall(
		unix.SYS_MINCORE,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)),
		uintptr(unsafe.Pointer(&vec[0])),
	)
	if errno != 0 {
		t.Fatalf("mincore %s: %v", path, errno)
	}
	for _, b := range vec {
		if b&1 != 0 {
			resident++
		}
	}
	return resident, total
}

func TestFadviseDontNeedSafetyAndRace(t *testing.T) {
	t.Parallel()

	// nil and closed handles are safe best-effort no-ops.
	fadviseDontNeed(nil)
	dir := t.TempDir()
	f, err := os.CreateTemp(dir, "closed-*")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	fadviseDontNeed(f)

	// Concurrent same-FS commits exercising Sync + FADV_DONTNEED + Rename under -race.
	var wg sync.WaitGroup
	payload := bytes.Repeat([]byte("a"), 64<<10)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			src := filepath.Join(dir, fmt.Sprintf("src-%d.m4a", idx))
			dst := filepath.Join(dir, fmt.Sprintf("dst-%d.m4a", idx))
			if err := os.WriteFile(src, payload, 0o600); err != nil {
				t.Errorf("write %d: %v", idx, err)
				return
			}
			if _, err := commitToOutput(t.Context(), src, dst, nil, nil, nil); err != nil {
				t.Errorf("commit %d: %v", idx, err)
			}
		}(i)
	}
	wg.Wait()
}

func TestSameFSCommitEvictsLinuxPageCache(t *testing.T) {
	t.Parallel()

	dir := diskBackedTempDir(t)
	const size = 4 << 20 // 4 MiB (1024 x 4 KiB pages)
	payload := bytes.Repeat([]byte{0x5a, 0xa5, 0x3c, 0xc3}, size/4)

	src := filepath.Join(dir, "flat-cache.m4a")
	dst := filepath.Join(dir, "01. Evicted.m4a")
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	before, total := mincoreResidentPages(t, src, size)
	if before == 0 {
		t.Fatalf("expected freshly written file to have resident pages before commit, got 0/%d", total)
	}

	if _, err := commitToOutput(t.Context(), src, dst, nil, nil, nil); err != nil {
		t.Fatalf("commitToOutput: %v", err)
	}

	after, _ := mincoreResidentPages(t, dst, size)
	if after >= before || after > total/4 {
		t.Fatalf("committed same-FS file did not evict page cache after Sync+FADV_DONTNEED: after=%d/%d (before=%d)", after, total, before)
	}
}

func TestRealCrossFSCommitSkipsSourceSyncOnLinux(t *testing.T) {
	t.Parallel()

	dirA := t.TempDir()
	dirB := diskBackedTempDir(t)
	same, known := sameFilesystem(dirA, dirB)
	if !known || same {
		t.Skipf("t.TempDir() (%s) and %s share a filesystem (same=%v known=%v); skipping real cross-FS probe", dirA, dirB, same, known)
	}

	src := filepath.Join(dirA, "flat-real-cross.m4a")
	dst := filepath.Join(dirB, "01. RealCross.m4a")
	payload := bytes.Repeat([]byte("cross-fs-real"), 4096)
	if err := os.WriteFile(src, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	var synced []string
	ops := commitFileOps{
		syncFile: func(f *os.File) error {
			synced = append(synced, f.Name())
			return f.Sync()
		},
	}
	// Pass rename=nil and ops.sameFS=nil to exercise real production detection.
	written, err := commitToOutputWithOps(t.Context(), src, dst, nil, nil, nil, ops)
	if err != nil {
		t.Fatalf("real cross-FS commitToOutputWithOps: %v", err)
	}
	if written != int64(len(payload)) {
		t.Fatalf("written = %d, want %d", written, len(payload))
	}
	if len(synced) != 1 || synced[0] == src {
		t.Fatalf("synced = %v, want single destination sync without syncing src %q", synced, src)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("dst mismatch: err=%v len=%d want=%d", err, len(got), len(payload))
	}
}
