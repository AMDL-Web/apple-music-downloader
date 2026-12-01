//go:build !unix && !windows

package ffmpeg

import "os"

func tryLockFile(*os.File) error { return nil }
