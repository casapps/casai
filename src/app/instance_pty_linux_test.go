//go:build linux

package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPTYProcessRunsInteractiveCommandAndCloses(t *testing.T) {
	process, err := StartPTYProcess(context.Background(), "/bin/sh", 24, 80)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Close() }()
	if process.PID() < 1 {
		t.Fatalf("PTY child PID = %d", process.PID())
	}
	if rows, cols, err := process.Resize(40, 120); err != nil || rows != 40 || cols != 120 {
		t.Fatalf("Resize() = (%d, %d, %v)", rows, cols, err)
	}
	if _, _, err := process.Resize(0, 120); err == nil {
		t.Fatal("invalid PTY dimensions were accepted")
	}
	if _, err := process.WriteInput([]byte("printf 'instance-test\\n'; exit\n")); err != nil {
		t.Fatal(err)
	}
	output := make(chan string, 1)
	go func() {
		buffer := make([]byte, 256)
		var collected strings.Builder
		for {
			count, readErr := process.ReadOutput(buffer)
			collected.Write(buffer[:count])
			if readErr != nil || strings.Contains(collected.String(), "instance-test") {
				output <- collected.String()
				return
			}
		}
	}()
	select {
	case text := <-output:
		if !strings.Contains(text, "instance-test") {
			t.Fatalf("PTY output = %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PTY command produced no output")
	}
	select {
	case <-process.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("PTY process did not exit")
	}
	if err := process.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := process.WriteInput([]byte("after-close")); err == nil {
		t.Fatal("input was accepted after close")
	}
}
