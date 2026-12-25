//go:build windows

package app

import "amdl/internal/sysproc"

// restrictPrivateFileACL replaces the file's DACL with a protected owner-only
// entry for the current process user SID so other local Windows accounts cannot
// read exported credential archives.
func restrictPrivateFileACL(path string) error {
	return sysproc.RestrictPrivateFileACL(path)
}
