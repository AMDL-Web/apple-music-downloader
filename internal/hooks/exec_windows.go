//go:build windows

package hooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const execWindowsPipeWait = 5 * time.Second

// runExecCommand runs entry.Command natively on Windows through cmd.exe
// (/d /s /c "<command>") with CREATE_NO_WINDOW and assigns the suspended child
// to a Windows Job Object (JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE) before resuming
// its main thread so no descendant process can escape timeout/cancel cleanup.
func runExecCommand(ctx context.Context, entry Entry, stdin []byte, env []string, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	job, err := createKillOnCloseJob()
	if err != nil {
		return fmt.Errorf("create job object: %w", err)
	}
	defer func() {
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
	}()

	stdinR, stdinW, err := createPipe(true)
	if err != nil {
		return fmt.Errorf("create stdin pipe: %w", err)
	}
	defer closeHandleIfValid(&stdinR)
	defer closeHandleIfValid(&stdinW)

	stderrR, stderrW, err := createPipe(false)
	if err != nil {
		return fmt.Errorf("create stderr pipe: %w", err)
	}
	defer closeHandleIfValid(&stderrR)
	defer closeHandleIfValid(&stderrW)

	var stdoutR, stdoutW windows.Handle
	if stdout == nil {
		stdoutW, err = openNulForWrite()
	} else {
		stdoutR, stdoutW, err = createPipe(false)
	}
	defer closeHandleIfValid(&stdoutR)
	if err != nil {
		return fmt.Errorf("open stdout: %w", err)
	}
	defer closeHandleIfValid(&stdoutW)

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return fmt.Errorf("create proc thread attribute list: %w", err)
	}
	defer attrList.Delete()

	inherited := []windows.Handle{stdinR, stdoutW, stderrW}
	if err := attrList.Update(
		windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&inherited[0]),
		uintptr(len(inherited))*unsafe.Sizeof(inherited[0]),
	); err != nil {
		return fmt.Errorf("set handle list attribute: %w", err)
	}

	comspec := resolveComSpec()
	appName, err := windows.UTF16PtrFromString(comspec)
	if err != nil {
		return fmt.Errorf("encode comspec: %w", err)
	}
	cmdLine, err := windows.UTF16PtrFromString(buildCmdExeLine(entry.Command))
	if err != nil {
		return fmt.Errorf("encode command: %w", err)
	}
	var workdirPtr *uint16
	if entry.Workdir != "" {
		workdirPtr, err = windows.UTF16PtrFromString(entry.Workdir)
		if err != nil {
			return fmt.Errorf("encode workdir: %w", err)
		}
	}
	envBlock, err := createUnicodeEnvBlock(env)
	if err != nil {
		return fmt.Errorf("encode environment: %w", err)
	}

	var si windows.StartupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.StartupInfo.ShowWindow = windows.SW_HIDE
	si.StartupInfo.StdInput = stdinR
	si.StartupInfo.StdOutput = stdoutW
	si.StartupInfo.StdErr = stderrW
	si.ProcThreadAttributeList = attrList.List()

	flags := uint32(windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(
		appName,
		cmdLine,
		nil,
		nil,
		true,
		flags,
		&envBlock[0],
		workdirPtr,
		&si.StartupInfo,
		&pi,
	); err != nil {
		runtime.KeepAlive(inherited)
		return err
	}
	runtime.KeepAlive(inherited)
	// Release child-side handles in parent immediately so EOF works cleanly.
	closeHandleIfValid(&stdinR)
	closeHandleIfValid(&stdoutW)
	closeHandleIfValid(&stderrW)

	defer windows.CloseHandle(pi.Process)

	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		return fmt.Errorf("assign process to job object: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(pi.Thread)
		return fmt.Errorf("resume process: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)

	// Transfer pipe ownership to *os.File for clean goroutine I/O.
	stdinFile := os.NewFile(uintptr(stdinW), "hook-stdin")
	stdinW = 0
	stderrFile := os.NewFile(uintptr(stderrR), "hook-stderr")
	stderrR = 0

	go func() {
		_, _ = io.Copy(stdinFile, bytes.NewReader(stdin))
		_ = stdinFile.Close()
	}()

	stderrDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(stderr, stderrFile)
		_ = stderrFile.Close()
		close(stderrDone)
	}()

	stdoutDone := make(chan error, 1)
	if stdout != nil {
		stdoutFile := os.NewFile(uintptr(stdoutR), "hook-stdout")
		stdoutR = 0
		go func() {
			_, err := io.Copy(stdout, stdoutFile)
			_ = stdoutFile.Close()
			stdoutDone <- err
		}()
	} else {
		stdoutDone <- nil
	}
	waitCh := make(chan error, 1)
	go func() {
		event, waitErr := windows.WaitForSingleObject(pi.Process, windows.INFINITE)
		if waitErr != nil {
			waitCh <- waitErr
			return
		}
		if event != windows.WAIT_OBJECT_0 {
			waitCh <- fmt.Errorf("unexpected wait result %d", event)
			return
		}
		var code uint32
		if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
			waitCh <- err
			return
		}
		if code != 0 {
			waitCh <- fmt.Errorf("exit status %d", code)
			return
		}
		waitCh <- nil
	}()

	select {
	case err := <-waitCh:
		// Wait briefly for stderr pipe drain, then close the job handle so any
		// lingering background descendants are terminated immediately.
		waitDrain(stderrDone, execWindowsPipeWait)
		_ = windows.TerminateJobObject(job, 0)
		_ = windows.CloseHandle(job)
		job = 0
		<-stderrDone
		return errors.Join(err, <-stdoutDone)
	case <-ctx.Done():
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		job = 0
		select {
		case <-waitCh:
		case <-time.After(execWindowsPipeWait):
		}
		<-stderrDone
		<-stdoutDone
		return ctx.Err()
	}
}

func waitDrain(done <-chan struct{}, limit time.Duration) {
	select {
	case <-done:
	case <-time.After(limit):
	}
}

func createKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

// createPipe creates an anonymous pipe with ONLY the child side inheritable:
// when childReads is true, the read end is inheritable (stdin); otherwise the
// write end is inheritable (stderr).
func createPipe(childReads bool) (r, w windows.Handle, err error) {
	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	if err := windows.CreatePipe(&r, &w, &sa, 0); err != nil {
		return 0, 0, err
	}
	parentEnd := w
	if !childReads {
		parentEnd = r
	}
	if err := windows.SetHandleInformation(parentEnd, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		_ = windows.CloseHandle(r)
		_ = windows.CloseHandle(w)
		return 0, 0, err
	}
	return r, w, nil
}

func openNulForWrite() (windows.Handle, error) {
	sa := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	name, err := windows.UTF16PtrFromString("NUL")
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(
		name,
		windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		&sa,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
}

func closeHandleIfValid(h *windows.Handle) {
	if *h != 0 && *h != windows.InvalidHandle {
		_ = windows.CloseHandle(*h)
		*h = 0
	}
}

func resolveComSpec() string {
	if v := strings.TrimSpace(os.Getenv("ComSpec")); v != "" {
		return v
	}
	if root := strings.TrimSpace(os.Getenv("SystemRoot")); root != "" {
		return filepath.Join(root, "System32", "cmd.exe")
	}
	return "cmd.exe"
}

// buildCmdExeLine wraps command in `/d /s /c "<command>"` so cmd.exe always
// strips only the single outer pair of quotes and executes command verbatim,
// preserving inner quotes, spaces, pipelines, and redirections.
func buildCmdExeLine(command string) string {
	return `cmd.exe /d /s /c "` + command + `"`
}

func createUnicodeEnvBlock(env []string) ([]uint16, error) {
	var out []uint16
	for _, kv := range env {
		if strings.IndexByte(kv, 0) >= 0 {
			return nil, errors.New("environment entry contains NUL byte")
		}
		out = append(out, utf16.Encode([]rune(kv))...)
		out = append(out, 0)
	}
	if len(out) == 0 {
		out = append(out, 0)
	}
	out = append(out, 0)
	return out, nil
}
