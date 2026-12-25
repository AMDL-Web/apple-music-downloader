//go:build !windows && !js

package app

import (
	"os"

	"amdl/internal/sysproc"
)

func createPrivateTemp(dir, pattern string) (*os.File, error) {
	return sysproc.CreatePrivateTemp(dir, pattern)
}
