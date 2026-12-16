//go:build darwin

package cliinstall

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func currentUnixEnv() unixEnv {
	home, _ := os.UserHomeDir()
	return unixEnv{
		goos:        "darwin",
		sourcePath:  resolveCurrentExe(),
		homeDir:     home,
		pathEnv:     os.Getenv("PATH"),
		lookPath:    defaultUnixLookPath,
		canWriteDir: dirWritable,
		elevate:     runMacElevated,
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

func runMacElevated(shellCmd string) error {
	script := fmt.Sprintf("do shell script %s with administrator privileges", appleScriptStringLiteral(shellCmd))
	out, err := exec.Command("/usr/bin/osascript", "-e", script).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if strings.Contains(msg, "(-128)") || strings.Contains(strings.ToLower(msg), "user canceled") {
			return ErrCanceled
		}
		if msg != "" {
			return fmt.Errorf("administrator authorization failed: %s", msg)
		}
		return err
	}
	return nil
}
