package cli

import (
	"bytes"
	"testing"

	"github.com/casapps/casai/src/support"
)

func TestNewRootCommand(t *testing.T) {
	root := NewRootCommand()
	if root.Use != "casai" {
		t.Errorf("root.Use = %q, want %q", root.Use, "casai")
	}
	if !root.SilenceUsage || !root.SilenceErrors {
		t.Error("root command must silence cobra's default usage/error printing")
	}
	serverCommand, _, err := root.Find([]string{"server"})
	if err != nil || serverCommand.Use != "server" {
		t.Fatalf("server command = %v, error = %v", serverCommand, err)
	}
}

func TestCompletionCommandGeneratesShellScript(t *testing.T) {
	root := NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"completion", "bash"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(output.Bytes(), []byte("bash completion")) {
		t.Fatalf("completion output does not look like a bash script: %q", output.String())
	}
}

func TestResolveColorFlagUsesCommandLineBeforeEnvironment(t *testing.T) {
	if got := resolveColorFlag("auto", false, "off"); got != "off" {
		t.Fatalf("resolveColorFlag() = %q, want environment value", got)
	}
	if got := resolveColorFlag("on", true, "off"); got != "on" {
		t.Fatalf("resolveColorFlag() = %q, want explicit flag value", got)
	}
}

func TestRunReturnsZeroOnSuccess(t *testing.T) {
	if code := Run([]string{"--help"}); code != 0 {
		t.Errorf("Run([--help]) = %d, want 0", code)
	}
	if code := Run([]string{"--ui", "tui", "--help"}); code != 0 {
		t.Errorf("Run([--ui tui --help]) = %d, want 0", code)
	}
}

func TestRunReturnsNonZeroOnUnknownFlag(t *testing.T) {
	if code := Run([]string{"--definitely-not-a-real-flag"}); code == 0 {
		t.Error("Run(unknown flag) = 0, want non-zero")
	}
}

func TestPersistentPreRunEResolvesDebugAndColor(t *testing.T) {
	root := NewRootCommand()
	root.SetArgs([]string{"--debug", "--color=no"})
	if err := root.ParseFlags([]string{"--debug", "--color=no"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	if err := root.PersistentPreRunE(root, nil); err != nil {
		t.Fatalf("PersistentPreRunE: %v", err)
	}
	if support.Logger == nil {
		t.Error("support.Logger was not set by PersistentPreRunE")
	}
	if support.ColorEnabled {
		t.Error("support.ColorEnabled = true, want false with --color=no")
	}
}

func TestPersistentPreRunEValidatesUISelection(t *testing.T) {
	for _, test := range []struct {
		value string
		valid bool
	}{
		{value: "gui", valid: true},
		{value: "tui", valid: true},
		{value: "cli", valid: true},
		{value: "other"},
	} {
		root := NewRootCommand()
		if err := root.ParseFlags([]string{"--ui", test.value}); err != nil {
			t.Fatalf("ParseFlags(--ui %s): %v", test.value, err)
		}
		err := root.PersistentPreRunE(root, nil)
		if (err == nil) != test.valid {
			t.Errorf("PersistentPreRunE(--ui %s) error = %v, valid = %v", test.value, err, test.valid)
		}
	}
}
