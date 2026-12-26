//go:build windows

package app

import (
	"os"

	"amdl/internal/sysproc"
)

// createPrivateTemp atomically creates a temporary file with a protected
// owner-only NTFS DACL from creation time so other local Windows accounts
// cannot observe or read exported credential archives.
func createPrivateTemp(dir, pattern string) (*os.File, error) {
	return sysproc.CreatePrivateTemp(dir, pattern)
}
