//go:build !darwin && !linux && !windows

package media

func tempDirIsFastLocal(string) bool {
	return false
}

func sameFilesystem(string, string) (bool, bool) {
	return false, false
}
