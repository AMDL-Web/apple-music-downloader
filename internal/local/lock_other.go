//go:build !unix && !windows

package local

import "os"

func tryLock(*os.File) error { return nil }
