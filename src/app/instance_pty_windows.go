//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

type PTYProcess struct {
	process   windows.Handle
	pid       int
	console   windows.Handle
	input     *os.File
	output    *os.File
	mu        sync.Mutex
	closed    bool
	exitCode  int
	waitOnce  sync.Once
	closeOnce sync.Once
	closeErr  error
	done      chan struct{}
}

func StartPTYProcess(_ context.Context, binary string, rows, cols int) (*PTYProcess, error) {
	if binary == "" || rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return nil, errors.New("PTY process parameters are invalid")
	}
	inputRead, inputWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create terminal input pipe: %w", err)
	}
	outputRead, outputWrite, err := os.Pipe()
	if err != nil {
		_ = inputRead.Close()
		_ = inputWrite.Close()
		return nil, fmt.Errorf("create terminal output pipe: %w", err)
	}
	cleanupPipes := func() { _ = inputRead.Close(); _ = inputWrite.Close(); _ = outputRead.Close(); _ = outputWrite.Close() }

	var console windows.Handle
	size := windows.Coord{X: int16(cols), Y: int16(rows)}
	if err := windows.CreatePseudoConsole(size, windows.Handle(inputRead.Fd()), windows.Handle(outputWrite.Fd()), 0, &console); err != nil {
		cleanupPipes()
		return nil, fmt.Errorf("create Windows pseudo console: %w", err)
	}
	_ = inputRead.Close()
	_ = outputWrite.Close()

	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(console)
		_ = inputWrite.Close()
		_ = outputRead.Close()
		return nil, fmt.Errorf("prepare process attributes: %w", err)
	}
	defer attributes.Delete()
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, unsafe.Pointer(&console), unsafe.Sizeof(console)); err != nil {
		windows.ClosePseudoConsole(console)
		_ = inputWrite.Close()
		_ = outputRead.Close()
		return nil, fmt.Errorf("attach pseudo console: %w", err)
	}
	startup := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{}))}, ProcThreadAttributeList: attributes.List()}
	commandLine, err := windows.UTF16PtrFromString(quoteWindowsArgument(binary))
	if err != nil {
		windows.ClosePseudoConsole(console)
		_ = inputWrite.Close()
		_ = outputRead.Close()
		return nil, err
	}
	application, err := windows.UTF16PtrFromString(binary)
	if err != nil {
		windows.ClosePseudoConsole(console)
		_ = inputWrite.Close()
		_ = outputRead.Close()
		return nil, err
	}
	var processInfo windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT)
	if err := windows.CreateProcess(application, commandLine, nil, nil, false, flags, nil, nil, &startup.StartupInfo, &processInfo); err != nil {
		windows.ClosePseudoConsole(console)
		_ = inputWrite.Close()
		_ = outputRead.Close()
		return nil, fmt.Errorf("start interactive instance: %w", err)
	}
	_ = windows.CloseHandle(processInfo.Thread)
	process := &PTYProcess{process: processInfo.Process, pid: int(processInfo.ProcessId), console: console, input: inputWrite, output: outputRead, done: make(chan struct{})}
	process.startWait()
	return process, nil
}

func quoteWindowsArgument(value string) string {
	if value != "" && !strings.ContainsAny(value, " \t\n\v\"") {
		return value
	}
	var result strings.Builder
	result.WriteByte('"')
	backslashes := 0
	for _, char := range value {
		if char == '\\' {
			backslashes++
			continue
		}
		if char == '"' {
			result.WriteString(strings.Repeat("\\", backslashes*2+1))
			result.WriteRune(char)
			backslashes = 0
			continue
		}
		result.WriteString(strings.Repeat("\\", backslashes))
		backslashes = 0
		result.WriteRune(char)
	}
	result.WriteString(strings.Repeat("\\", backslashes*2))
	result.WriteByte('"')
	return result.String()
}

func (process *PTYProcess) ReadOutput(destination []byte) (int, error) {
	return process.output.Read(destination)
}
func (process *PTYProcess) PID() int              { return process.pid }
func (process *PTYProcess) Done() <-chan struct{} { return process.done }
func (process *PTYProcess) ExitCode() int {
	process.mu.Lock()
	defer process.mu.Unlock()
	return process.exitCode
}
func (process *PTYProcess) WriteInput(data []byte) (int, error) {
	process.mu.Lock()
	closed := process.closed
	process.mu.Unlock()
	if closed {
		return 0, errors.New("PTY process is closed")
	}
	return process.input.Write(data)
}

func (process *PTYProcess) Resize(rows, cols int) (int, int, error) {
	if rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return 0, 0, errors.New("terminal dimensions are invalid")
	}
	if err := windows.ResizePseudoConsole(process.console, windows.Coord{X: int16(cols), Y: int16(rows)}); err != nil {
		return 0, 0, err
	}
	return rows, cols, nil
}

func (process *PTYProcess) Close() error {
	process.closeOnce.Do(func() {
		process.mu.Lock()
		closed := process.closed
		process.mu.Unlock()
		if !closed {
			_ = windows.TerminateProcess(process.process, 1)
		}
		process.startWait()
		process.closeErr = process.input.Close()
		if err := process.output.Close(); process.closeErr == nil {
			process.closeErr = err
		}
		windows.ClosePseudoConsole(process.console)
		<-process.done
	})
	return process.closeErr
}

func (process *PTYProcess) startWait() { process.waitOnce.Do(func() { go process.wait() }) }
func (process *PTYProcess) wait() {
	_, _ = windows.WaitForSingleObject(process.process, windows.INFINITE)
	var exitCode uint32
	_ = windows.GetExitCodeProcess(process.process, &exitCode)
	process.mu.Lock()
	process.exitCode = int(exitCode)
	process.closed = true
	process.mu.Unlock()
	_ = windows.CloseHandle(process.process)
	close(process.done)
}
