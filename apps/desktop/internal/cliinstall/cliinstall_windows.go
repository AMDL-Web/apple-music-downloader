//go:build windows

package cliinstall

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const (
	wmSettingChange  = 0x001A
	hwndBroadcast    = 0xFFFF
	smtoAbortIfHung  = 0x0002
	broadcastTimeout = 5000
)

func resolveWindowsStub() (binDir, stubPath string, ok bool) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", false
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	binDir = filepath.Join(filepath.Dir(exe), "bin")
	stubPath = filepath.Join(binDir, "amdl.exe")
	info, err := os.Stat(stubPath)
	if err != nil || info.IsDir() {
		return binDir, stubPath, false
	}
	return binDir, stubPath, true
}

func readUserPath() (val string, valType uint32, err error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", registry.EXPAND_SZ, nil
		}
		return "", 0, err
	}
	defer k.Close()

	val, valType, err = k.GetStringValue("Path")
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", registry.EXPAND_SZ, nil
		}
		return "", 0, err
	}
	if valType != registry.SZ && valType != registry.EXPAND_SZ {
		valType = registry.EXPAND_SZ
	}
	return val, valType, nil
}

func writeUserPath(val string, valType uint32) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if valType == registry.SZ {
		err = k.SetStringValue("Path", val)
	} else {
		err = k.SetExpandStringValue("Path", val)
	}
	if err != nil {
		return err
	}
	broadcastEnvironmentChange()
	return nil
}

func broadcastEnvironmentChange() {
	user32 := syscall.NewLazyDLL("user32.dll")
	sendMsgTimeout := user32.NewProc("SendMessageTimeoutW")
	envPtr, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var res uintptr
	_, _, _ = sendMsgTimeout.Call(
		uintptr(hwndBroadcast),
		uintptr(wmSettingChange),
		0,
		uintptr(unsafe.Pointer(envPtr)),
		uintptr(smtoAbortIfHung),
		uintptr(broadcastTimeout),
		uintptr(unsafe.Pointer(&res)),
	)
}

func checkPlatform() Status {
	binDir, stubPath, ok := resolveWindowsStub()
	if !ok {
		return Status{State: StateUnavailable, Reason: ReasonMissingStub, TargetPath: stubPath}
	}
	st := Status{
		TargetPath: stubPath,
		SourcePath: stubPath,
	}
	userPath, _, err := readUserPath()
	if err != nil || !pathListContainsDir(userPath, binDir, ";", true) {
		st.State = StateNotInstalled
		if active, err := exec.LookPath("amdl"); err == nil && !sameFileOrPath(active, stubPath) {
			st.ActivePath = active
		}
		return st
	}
	if active, err := exec.LookPath("amdl"); err == nil && !sameFileOrPath(active, stubPath) {
		st.State = StateShadowed
		st.ActivePath = active
		return st
	}
	st.State = StateInstalled
	st.ActivePath = stubPath
	return st
}

func installPlatform(_ bool) (Status, error) {
	binDir, stubPath, ok := resolveWindowsStub()
	if !ok {
		return Status{State: StateUnavailable, Reason: ReasonMissingStub, TargetPath: stubPath},
			errors.New("bundled bin/amdl.exe launcher is missing")
	}
	cur, valType, err := readUserPath()
	if err != nil {
		return checkPlatform(), err
	}
	next, changed := appendDirToPath(cur, binDir, ";", true)
	if changed {
		if err := writeUserPath(next, valType); err != nil {
			return checkPlatform(), err
		}
	}
	// Update current process PATH too so immediate LookPath reflects the change.
	if procPath, updated := appendDirToPath(os.Getenv("PATH"), binDir, ";", true); updated {
		_ = os.Setenv("PATH", procPath)
	}
	return checkPlatform(), nil
}

func uninstallPlatform() (Status, error) {
	exe, err := os.Executable()
	if err != nil {
		return checkPlatform(), err
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	binDir := filepath.Join(filepath.Dir(exe), "bin")
	cur, valType, err := readUserPath()
	if err != nil {
		return checkPlatform(), err
	}
	next, changed := removeDirFromPath(cur, binDir, ";", true)
	if changed {
		if err := writeUserPath(next, valType); err != nil {
			return checkPlatform(), err
		}
	}
	if procPath, updated := removeDirFromPath(os.Getenv("PATH"), binDir, ";", true); updated {
		_ = os.Setenv("PATH", procPath)
	}
	return checkPlatform(), nil
}
