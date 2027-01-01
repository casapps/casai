package server

import (
	"os"
	"os/exec"
	"testing"
)

func TestSystemWebChildInheritsParentStderr(t *testing.T) {
	command := exec.Command("casai")
	inheritSystemWebChildStderr(command)
	if command.Stderr != os.Stderr {
		t.Fatal("system web child stderr does not inherit the service stderr")
	}
	if command.Stdout != nil {
		t.Fatal("system web child stdout must stay suppressed to protect one-time startup output")
	}
}
