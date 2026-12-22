//go:build !unix && !windows

package credstore

import "os"

func lockFileExclusive(*os.File) error { return nil }
func unlockFile(*os.File) error        { return nil }
