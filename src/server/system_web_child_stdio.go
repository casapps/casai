package server

import (
	"os"
	"os/exec"
)

func inheritSystemWebChildStderr(command *exec.Cmd) {
	command.Stderr = os.Stderr
}
