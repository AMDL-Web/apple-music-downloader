//go:build !darwin && !linux && !windows

package media

func tempDirIsFastLocal(string) bool {
	return false
}
