package instances

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestBindInheritedSystemWebListenersRequiresListener(t *testing.T) {
	command := exec.Command("unused")
	if _, err := BindInheritedSystemWebListeners(command, nil); err == nil {
		t.Fatal("binding an empty listener set succeeded")
	}
}

func TestBindInheritedSystemWebListenersPassesListenerAndCount(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	channelFile, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channelFile.Close(); err != nil {
			t.Error(err)
		}
	})
	command := exec.Command("unused")
	command.ExtraFiles = []*os.File{channelFile}
	files, err := BindInheritedSystemWebListeners(command, []net.Listener{listener})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	if len(files) != 1 {
		t.Fatalf("inherited listener file count = %d, want 1", len(files))
	}
	countFound := false
	for _, value := range command.Env {
		if value == PrivateWebChildListenerCountEnv+"=1" {
			countFound = true
		}
	}
	if !countFound {
		t.Fatalf("listener count missing from child environment: %q", strings.Join(command.Env, ","))
	}
}
