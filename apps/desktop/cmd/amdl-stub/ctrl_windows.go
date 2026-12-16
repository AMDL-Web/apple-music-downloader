//go:build windows

package main

import "syscall"

// ignoreParentCtrlC instructs Windows not to terminate this launcher stub on
// CTRL_C_EVENT so the attached child (AMDL.exe running in CLI mode) receives
// the interrupt and exits cleanly before the stub returns its exit code.
func ignoreParentCtrlC() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	setCtrlHandler := kernel32.NewProc("SetConsoleCtrlHandler")
	_, _, _ = setCtrlHandler.Call(0, 1)
}
