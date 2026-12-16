//go:build linux

package cliinstall

import "os"

func currentUnixEnv() unixEnv {
	home, _ := os.UserHomeDir()
	return unixEnv{
		goos:        "linux",
		sourcePath:  resolveCurrentExe(),
		homeDir:     home,
		pathEnv:     os.Getenv("PATH"),
		lookPath:    defaultUnixLookPath,
		canWriteDir: dirWritable,
	}
}

func checkPlatform() Status {
	return currentUnixEnv().check()
}

func installPlatform(force bool) (Status, error) {
	return currentUnixEnv().install(force)
}

func uninstallPlatform() (Status, error) {
	return currentUnixEnv().uninstall()
}
