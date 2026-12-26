//go:build !unix && !windows

package media

func isPlatformStorageFatalError(error) bool { return false }

func checkDirWritable(string) error { return nil }
