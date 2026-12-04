//go:build !linux

package media

import "os"

func fadviseDontNeed(*os.File) {}
