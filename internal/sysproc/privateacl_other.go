//go:build !windows

package sysproc

import (
	"errors"
	"os"
	"strings"
)

// CreatePrivateTemp creates a new temporary file in dir matching pattern with
// owner-only mode 0600 from creation time.
func CreatePrivateTemp(dir, pattern string) (*os.File, error) {
	if strings.ContainsAny(pattern, `/\`) {
		return nil, &os.PathError{Op: "createtemp", Path: pattern, Err: errors.New("pattern contains path separator")}
	}
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// RestrictPrivateFileACL is a no-op outside Windows, where POSIX file mode
// bits (0600) already restrict access to the owning user.
func RestrictPrivateFileACL(string) error { return nil }
