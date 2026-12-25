//go:build !windows

package sysproc

// RestrictPrivateFileACL is a no-op outside Windows, where POSIX file mode
// bits (0600) already restrict access to the owning user.
func RestrictPrivateFileACL(string) error { return nil }
