//go:build darwin

package shareext

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const pluginkitTimeout = 5 * time.Second

func bundledExtensionPath() (string, bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	// Packaged macOS executable lives at <App>.app/Contents/MacOS/<Name>.
	contentsDir := filepath.Dir(filepath.Dir(exe))
	appex := filepath.Join(contentsDir, "PlugIns", "AMDLShareExtension.appex")
	info, err := os.Stat(filepath.Join(appex, "Contents", "Info.plist"))
	if err != nil || info.IsDir() {
		return "", false
	}
	return appex, true
}

func runPluginkit(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), pluginkitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/pluginkit", args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func checkPlatform() Status {
	appex, ok := bundledExtensionPath()
	if !ok {
		return Status{State: StateUnavailable}
	}
	st := Status{
		State:       StateUndecided,
		ExtensionID: ExtensionID,
		BundlePath:  appex,
	}
	out, err := runPluginkit("-m", "-i", ExtensionID)
	if err != nil {
		return st
	}
	st.State = parsePluginkitOutput(out, ExtensionID)
	return st
}

func setEnabledPlatform(enable bool) (Status, error) {
	appex, ok := bundledExtensionPath()
	if !ok {
		return Status{State: StateUnavailable}, errors.New("macOS Share Extension is not bundled in this build")
	}
	if enable {
		// Ensure PlugInKit has discovered the extension inside this bundle before
		// electing it (helps immediately after drag-install or in-app update).
		_, _ = runPluginkit("-a", appex)
	}
	election := "ignore"
	if enable {
		election = "use"
	}
	out, err := runPluginkit("-e", election, "-i", ExtensionID)
	st := checkPlatform()
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg == "" {
			msg = err.Error()
		}
		return st, fmt.Errorf("pluginkit: %s", msg)
	}
	return st, nil
}
