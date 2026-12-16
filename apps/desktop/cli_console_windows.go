//go:build windows

package main

import (
	"syscall"
)

const attachParentProcess = ^uintptr(0) // (DWORD)-1

// attachParentConsole attaches a GUI-subsystem Windows executable to its
// parent console when invoked via the console stub (bin/amdl.exe), so
// interactive TTY APIs (GetConsoleMode, CONIN$, CONOUT$) work for BubbleTea
// TUI and prompt flows. Errors are ignored because non-interactive invocations
// (pipes, Task Scheduler, MCP stdio) legitimately have no console window.
func attachParentConsole() {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getConsoleWindow := kernel32.NewProc("GetConsoleWindow")
	if r, _, _ := getConsoleWindow.Call(); r != 0 {
		return
	}
	attachConsole := kernel32.NewProc("AttachConsole")
	_, _, _ = attachConsole.Call(attachParentProcess)
}
