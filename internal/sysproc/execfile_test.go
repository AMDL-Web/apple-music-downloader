package sysproc

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

// TestWriteExecutableFileAvoidsETXTBSY hammers concurrent executable writes
// and child process launches in parallel goroutines. Without ForkLock
// synchronization on Unix, Linux transiently fails execve with ETXTBSY when a
// sibling fork inherits the writable descriptor before its own exec closes it.
func TestWriteExecutableFileAvoidsETXTBSY(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell script execution")
	}
	dir := t.TempDir()
	const workers = 8
	const iters = 25

	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := range workers {
		wg.Go(func() {
			for i := range iters {
				p := filepath.Join(dir, fmt.Sprintf("script-%d-%d.sh", w, i))
				if err := WriteExecutableFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
					errs <- fmt.Errorf("write %s: %w", p, err)
					return
				}
				if out, err := exec.Command(p).CombinedOutput(); err != nil {
					errs <- fmt.Errorf("exec %s: %w (output: %q)", p, err, out)
					return
				}
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}
