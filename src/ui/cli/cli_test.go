package cli

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/support"
)

func TestNewRootCommand(t *testing.T) {
	root := NewRootCommand()
	if root.Use != shellBinaryName() {
		t.Errorf("root.Use = %q, want invoked binary name %q", root.Use, shellBinaryName())
	}
	if !root.SilenceUsage || !root.SilenceErrors {
		t.Error("root command must silence cobra's default usage/error printing")
	}
	for _, command := range root.Commands() {
		if command.Name() == "server" || command.Name() == "serve" {
			t.Fatal("server command is not part of the native CLI")
		}
	}
	askCommand, _, err := root.Find([]string{"ask"})
	if err != nil || askCommand.Use != "ask <prompt>" {
		t.Fatalf("ask command = %v, error = %v", askCommand, err)
	}
	configCommand, _, err := root.Find([]string{"config", "set"})
	if err != nil || configCommand.Use != "set <key> <yaml-value>" {
		t.Fatalf("config command = %v, error = %v", configCommand, err)
	}
	if root.PersistentFlags().Lookup("shell") == nil {
		t.Fatal("root command is missing --shell integration flag")
	}
	if root.PersistentFlags().Lookup("licenses") == nil {
		t.Fatal("root command is missing --licenses flag")
	}
	if root.PersistentFlags().Lookup("credits") == nil {
		t.Fatal("root command is missing --credits alias")
	}
	values, _ := root.ValidArgsFunction(root, []string{"completions"}, "")
	if !containsShell(values, "bash") || !containsShell(values, "pwsh") {
		t.Fatalf("shell argument completion values = %#v", values)
	}
}

func TestCLILicensesAreAvailableWithoutCreatingPreferences(t *testing.T) {
	for _, flag := range []string{"--licenses", "--credits"} {
		t.Run(flag, func(t *testing.T) {
			preferencesLoaded := false
			root := newRootCommand(func(string, string) (config.CLIPaths, error) {
				preferencesLoaded = true
				return config.CLIPaths{}, nil
			})
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetArgs([]string{flag})
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if preferencesLoaded {
				t.Fatalf("%s loaded or created CLI preferences", flag)
			}
			for _, expected := range []string{"# 1. Source Code", "# 2. Built Binaries", "# 3. Attributions", "Version:", "Commit:", "Built:"} {
				if !strings.Contains(output.String(), expected) {
					t.Errorf("%s output omitted %q", flag, expected)
				}
			}
		})
	}
}

func TestCLIHelpUsesExplicitLanguageAndSystemLocaleFallback(t *testing.T) {
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANG", "de_DE.UTF-8")
	root := NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"--lang", "es", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Uso:") || !strings.Contains(output.String(), "Administra los archivos de configuración del servidor") {
		t.Fatalf("explicit Spanish help was not translated:\n%s", output.String())
	}

	root = NewRootCommand()
	output.Reset()
	root.SetOut(&output)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Utilisation:") || strings.Contains(output.String(), "Verwendung:") {
		t.Fatalf("help did not prefer LC_ALL over LANG:\n%s", output.String())
	}
}

func TestCLICommandHelpTranslatesInheritedAndLocalFlagUsage(t *testing.T) {
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "en_US.UTF-8")
	root := NewRootCommand()
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"config", "set", "--lang", "fr", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Écrire un paramètre", "Portée de configuration du serveur", "Langue de sortie"} {
		if !strings.Contains(output.String(), expected) {
			t.Errorf("command help does not contain %q:\n%s", expected, output.String())
		}
	}
}

func TestConfigSetWritesWinningServerConfigFile(t *testing.T) {
	configDir := t.TempDir()
	basePath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(basePath, []byte("web:\n  cors: https://base.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dropInPath := filepath.Join(configDir, "server.d", "20-web.yml")
	if err := os.MkdirAll(filepath.Dir(dropInPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropInPath, []byte("web:\n  cors: https://old.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := newConfigCommand()
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetArgs([]string{"set", "web.cors", "https://new.example.test", "--config", configDir})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	dropIn, err := os.ReadFile(dropInPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "https://base.example.test") || !strings.Contains(string(dropIn), "https://new.example.test") {
		t.Fatalf("config set did not update only the winning file: base=%q drop-in=%q", base, dropIn)
	}
	if output.String() != "updated web.cors\n" {
		t.Fatalf("config set output = %q", output.String())
	}
}

func TestParseConfigCLIValueRejectsMultipleDocuments(t *testing.T) {
	if _, err := parseConfigCLIValue("true\n---\nfalse"); err == nil {
		t.Fatal("parseConfigCLIValue accepted multiple YAML documents")
	}
}

func TestCLIChangeApprovalDeclinesWithoutInteractiveTerminal(t *testing.T) {
	var output bytes.Buffer
	approve := cliChangeApproval(strings.NewReader("yes\n"), &output)
	if approve(app.FileChange{Path: "notes.txt", Content: []byte("after")}, []byte("before")) {
		t.Fatal("non-interactive change approval returned true")
	}
	if output.Len() != 0 {
		t.Fatalf("non-interactive approval wrote %q", output.String())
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

func TestShellInitPrintsEvalReadyCommands(t *testing.T) {
	tests := []struct {
		shell string
		want  string
	}{
		{"bash", "source <(casai --shell completions bash)\n"},
		{"zsh", "source <(casai --shell completions zsh)\n"},
		{"fish", "casai --shell completions fish | source\n"},
		{"powershell", "Invoke-Expression (& casai --shell completions powershell)\n"},
		{"pwsh", "Invoke-Expression (& casai --shell completions powershell)\n"},
		{"sh", "# casai: sh has no programmable completion, nothing to load\n"},
	}
	for _, test := range tests {
		t.Run(test.shell, func(t *testing.T) {
			var output, stderr bytes.Buffer
			if code := writeShellInit(&output, test.shell, "casai", &stderr); code != 0 {
				t.Fatalf("writeShellInit() = %d, stderr %q", code, stderr.String())
			}
			if output.String() != test.want {
				t.Fatalf("init output = %q, want %q", output.String(), test.want)
			}
		})
	}
}

func TestShellCompletionsAndExitCodes(t *testing.T) {
	root := NewRootCommand()
	var output, stderr bytes.Buffer
	if code := runShellAction(root, shellInvocation{action: "completions", args: []string{"bash"}}, "casai", "/bin/zsh", &output, &stderr); code != 0 {
		t.Fatalf("bash completions exit = %d, stderr %q", code, stderr.String())
	}
	if !bytes.Contains(output.Bytes(), []byte("casai")) || !bytes.Contains(output.Bytes(), []byte("__complete")) {
		t.Fatalf("completion script missed command or dynamic completion call: %q", output.String())
	}
	output.Reset()
	if code := runShellAction(root, shellInvocation{action: "completions"}, "casai", "/bin/fish", &output, &stderr); code != 0 || !bytes.Contains(output.Bytes(), []byte("fish")) {
		t.Fatalf("auto-detected fish completions exit=%d output=%q stderr=%q", code, output.String(), stderr.String())
	}
	output.Reset()
	if code := runShellAction(root, shellInvocation{action: "init"}, "casai", "/bin/zsh", &output, &stderr); code != 0 || output.String() != "source <(casai --shell completions zsh)\n" {
		t.Fatalf("auto-detected zsh init exit=%d output=%q stderr=%q", code, output.String(), stderr.String())
	}
	if code := runShellAction(root, shellInvocation{action: "completions", args: []string{"sh"}}, "casai", "", &output, &stderr); code != 2 {
		t.Fatalf("sh completions exit = %d, want usage exit 2", code)
	}
	if code := runShellAction(root, shellInvocation{action: "completions", args: []string{"unknown"}}, "casai", "", &output, &stderr); code != 1 {
		t.Fatalf("unknown shell completions exit = %d, want 1", code)
	}
	if code := runShellAction(root, shellInvocation{action: "unknown"}, "casai", "", &output, &stderr); code != 2 {
		t.Fatalf("unknown shell action exit = %d, want usage exit 2", code)
	}
	output.Reset()
	if code := runShellAction(root, shellInvocation{action: "help"}, "casai", "", &output, &stderr); code != 0 || !bytes.Contains(output.Bytes(), []byte("--shell init")) || !bytes.Contains(output.Bytes(), []byte("74")) {
		t.Fatalf("shell help exit=%d output=%q stderr=%q", code, output.String(), stderr.String())
	}
	if code := runShellAction(root, shellInvocation{action: "init", args: []string{"bash", "extra"}}, "casai", "", &output, &stderr); code != 2 {
		t.Fatalf("extra shell arguments exit = %d, want usage exit 2", code)
	}
}

func TestShellInvocationParsingAndAutoDetection(t *testing.T) {
	invocation, found := findShellInvocation([]string{"--debug", "--shell", "init", "fish"})
	if !found || invocation.action != "init" || len(invocation.args) != 1 || invocation.args[0] != "fish" {
		t.Fatalf("shell invocation = %+v, found %v", invocation, found)
	}
	if got := detectShell("/usr/bin/pwsh"); got != "pwsh" {
		t.Fatalf("detectShell() = %q, want pwsh", got)
	}
	if got := detectShell(`C:\Program Files\PowerShell\7\pwsh.exe`); got != "pwsh" {
		t.Fatalf("Windows detectShell() = %q, want pwsh", got)
	}
	if got := detectShell(""); got != "bash" {
		t.Fatalf("empty shell detection = %q, want bash", got)
	}
	invocation, found = findShellInvocation([]string{"--shell", "--help"})
	if !found || !invocation.flagHelp {
		t.Fatalf("shell flag help = %+v, found %v", invocation, found)
	}
	if !hasImmediateExitFlag([]string{"--shell", "completions", "bash", "--version"}) {
		t.Fatal("version was not treated as an immediate exit flag")
	}
}

func TestShellOutputFailuresUseEX_IOERR(t *testing.T) {
	root := NewRootCommand()
	if code := runShellAction(root, shellInvocation{action: "help"}, "casai", "", failingWriter{}, &bytes.Buffer{}); code != 74 {
		t.Fatalf("help output failure exit = %d, want 74", code)
	}
	if code := runShellAction(root, shellInvocation{action: "init", args: []string{"bash"}}, "casai", "", failingWriter{}, &bytes.Buffer{}); code != 74 {
		t.Fatalf("init output failure exit = %d, want 74", code)
	}
	if code := runShellAction(root, shellInvocation{action: "completions", args: []string{"bash"}}, "casai", "", failingWriter{}, &bytes.Buffer{}); code != 74 {
		t.Fatalf("completion output failure exit = %d, want 74", code)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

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
}

func TestRunReturnsNonZeroOnUnknownFlag(t *testing.T) {
	if code := Run([]string{"--definitely-not-a-real-flag"}); code == 0 {
		t.Error("Run(unknown flag) = 0, want non-zero")
	}
}

func TestPersistentPreRunEResolvesDebugAndColor(t *testing.T) {
	root, _ := testRootCommand(t)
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

func TestResolveDebugPreferencePrecedence(t *testing.T) {
	tests := []struct {
		name       string
		flagValue  bool
		flagSet    bool
		env        string
		configured bool
		want       bool
	}{
		{name: "flag false beats environment and config", flagSet: true, env: "true", configured: true},
		{name: "flag true beats environment and config", flagValue: true, flagSet: true, env: "false", want: true},
		{name: "environment beats config", env: "true", configured: false, want: true},
		{name: "false environment beats config", env: "false", configured: true},
		{name: "invalid environment falls through", env: "maybe", configured: true, want: true},
		{name: "config is used without environment", configured: true, want: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolveDebugPreference(test.flagValue, test.flagSet, test.env, test.configured); got != test.want {
				t.Fatalf("resolveDebugPreference() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestPersistentPreRunAppliesConfigFormatAndEnvironmentDebug(t *testing.T) {
	t.Setenv("CASAI_DEBUG", "oui")
	t.Setenv("CASAI_OUTPUT_FORMAT", "")
	root, paths := testRootCommand(t)
	var stderr bytes.Buffer
	root.SetErr(&stderr)
	if err := os.MkdirAll(paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ConfigFile, []byte("debug: false\noutput:\n  format: json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.ParseFlags(nil); err != nil {
		t.Fatal(err)
	}
	if err := root.PersistentPreRunE(root, nil); err != nil {
		t.Fatal(err)
	}
	if !support.Logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("CASAI_DEBUG did not override debug: false in cli.yml")
	}
	if support.OutputFormat != "json" {
		t.Fatalf("OutputFormat = %q, want configured json", support.OutputFormat)
	}
	tokenPath := filepath.Join(paths.ConfigDir, "user.token")
	tokenInfo, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("first CLI run did not create user.token: %v", err)
	}
	if tokenInfo.Mode().Perm() != 0o600 {
		t.Errorf("user.token permissions = %04o, want 0600", tokenInfo.Mode().Perm())
	}
	token, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read user.token: %v", err)
	}
	if !strings.HasPrefix(string(token), "sys_") || len(strings.TrimSpace(string(token))) != len("sys_")+32 {
		t.Errorf("user.token does not contain a canonical system token")
	}
	if strings.Contains(stderr.String(), strings.TrimSpace(string(token))) {
		t.Fatal("first CLI run disclosed the system token outside user.token")
	}
	stderr.Reset()
	if err := root.PersistentPreRunE(root, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr.String(), strings.TrimSpace(string(token))) {
		t.Fatal("existing system token was disclosed again")
	}
}

func TestPersistentPreRunDebugFlagOverridesEnvironmentAndFormatFlagOverridesConfig(t *testing.T) {
	t.Setenv("CASAI_DEBUG", "true")
	root, paths := testRootCommand(t)
	if err := os.MkdirAll(paths.ConfigDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.ConfigFile, []byte("debug: true\noutput:\n  format: json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.ParseFlags([]string{"--debug=false", "--format=plain"}); err != nil {
		t.Fatal(err)
	}
	if err := root.PersistentPreRunE(root, nil); err != nil {
		t.Fatal(err)
	}
	if support.Logger.Enabled(context.Background(), slog.LevelDebug) {
		t.Fatal("--debug=false did not override CASAI_DEBUG and cli.yml")
	}
	if support.OutputFormat != "plain" {
		t.Fatalf("OutputFormat = %q, want CLI override plain", support.OutputFormat)
	}
}

func testRootCommand(t *testing.T) (*cobra.Command, config.CLIPaths) {
	t.Helper()
	directory := t.TempDir()
	paths := config.CLIPaths{ConfigDir: directory, ConfigFile: filepath.Join(directory, "cli.yml")}
	return newRootCommand(func(string, string) (config.CLIPaths, error) { return paths, nil }), paths
}

func TestUIFlagsAreNotSupported(t *testing.T) {
	root := NewRootCommand()
	if err := root.ParseFlags([]string{"--ui", "tui"}); err == nil {
		t.Fatal("--ui was accepted even though display.mode is config-only")
	}
}
