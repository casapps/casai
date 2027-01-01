//go:build darwin || freebsd || linux || netbsd || openbsd

package server

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

func daemonizeServer(args []string) (bool, error) {
	executable, err := os.Executable()
	if err != nil {
		return false, fmt.Errorf("resolve executable for daemon: %w", err)
	}
	childArgs := daemonChildArgs(args)
	command := exec.Command(executable, childArgs...)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return false, fmt.Errorf("open null device for daemon: %w", err)
	}
	command.Stdin = devNull
	command.Stdout = devNull
	command.Stderr = devNull
	if err := command.Start(); err != nil {
		_ = devNull.Close()
		return false, fmt.Errorf("start daemon: %w", err)
	}
	_ = devNull.Close()
	pid := command.Process.Pid
	if err := command.Process.Release(); err != nil {
		return false, fmt.Errorf("detach daemon process: %w", err)
	}
	_, _ = fmt.Fprintf(os.Stdout, "Daemon started with PID %d\n", pid)
	return true, nil
}

func daemonChildArgs(args []string) []string {
	childArgs := make([]string, 0, len(args)-1)
	hasServer := false
	for _, arg := range args {
		if arg != "--daemon" {
			childArgs = append(childArgs, arg)
		}
		if arg == "--server" || len(arg) > len("--server=") && arg[:len("--server=")] == "--server=" {
			hasServer = true
		}
	}
	if !hasServer {
		childArgs = append([]string{"--server", "user"}, childArgs...)
	}
	return childArgs
}
