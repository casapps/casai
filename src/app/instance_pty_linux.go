//go:build linux

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

type PTYProcess struct {
	command   *exec.Cmd
	master    *os.File
	mu        sync.Mutex
	closed    bool
	exitCode  int
	waitOnce  sync.Once
	closeOnce sync.Once
	closeErr  error
	done      chan struct{}
}

func StartPTYProcess(ctx context.Context, binary string, rows, cols int) (*PTYProcess, error) {
	if binary == "" || rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return nil, errors.New("PTY process parameters are invalid")
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, fmt.Errorf("open PTY master: %w", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("unlock PTY: %w", err)
	}
	ptyNumber, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("read PTY number: %w", err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(ptyNumber), os.O_RDWR, 0)
	if err != nil {
		_ = master.Close()
		return nil, fmt.Errorf("open PTY slave: %w", err)
	}
	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)}); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, fmt.Errorf("set PTY size: %w", err)
	}
	command := exec.CommandContext(ctx, binary)
	command.Stdin, command.Stdout, command.Stderr = slave, slave, slave
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := command.Start(); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, fmt.Errorf("start interactive instance: %w", err)
	}
	_ = slave.Close()
	process := &PTYProcess{command: command, master: master, done: make(chan struct{})}
	process.startWait()
	return process, nil
}

func (process *PTYProcess) ReadOutput(destination []byte) (int, error) {
	return process.master.Read(destination)
}

func (process *PTYProcess) PID() int { return process.command.Process.Pid }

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
	return process.master.Write(data)
}

func (process *PTYProcess) Resize(rows, cols int) (int, int, error) {
	if rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return 0, 0, errors.New("terminal dimensions are invalid")
	}
	if err := unix.IoctlSetWinsize(int(process.master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)}); err != nil {
		return 0, 0, err
	}
	return rows, cols, nil
}

func (process *PTYProcess) Close() error {
	process.closeOnce.Do(func() {
		process.mu.Lock()
		closed := process.closed
		process.mu.Unlock()
		if !closed && process.command.Process != nil {
			_ = process.command.Process.Kill()
		}
		process.startWait()
		process.closeErr = process.master.Close()
		<-process.done
	})
	return process.closeErr
}

func (process *PTYProcess) startWait() {
	process.waitOnce.Do(func() { go process.wait() })
}

func (process *PTYProcess) wait() {
	err := process.command.Wait()
	process.mu.Lock()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			process.exitCode = exit.ExitCode()
		} else {
			process.exitCode = 1
		}
	}
	process.closed = true
	process.mu.Unlock()
	close(process.done)
}
