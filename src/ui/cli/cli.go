// Package cli implements casai's non-interactive command-line surface,
// the required baseline per AI.md PART 3 → "CLI" and IDEA.md → "App
// surfaces in scope".
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/casapps/casai/src/app"
	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/common/license"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/support"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

var shellActions = []string{"completions", "init", "help"}
var shellNames = []string{"bash", "zsh", "fish", "sh", "dash", "ksh", "powershell", "pwsh"}
var completionCommandShells = []string{"bash", "zsh", "fish", "powershell"}

var errShellOutput = errors.New("shell output failed")

// NewRootCommand builds the casai root cobra command.
func NewRootCommand() *cobra.Command {
	return newRootCommand(config.DefaultCLIPaths)
}

func newRootCommand(resolvePaths func(string, string) (config.CLIPaths, error)) *cobra.Command {
	showLicensesFlag := false
	root := &cobra.Command{
		Use:           shellBinaryName(),
		Short:         "casai is a model-agnostic, Claude-Code-compatible AI coding agent",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       support.Version,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if showLicensesFlag {
				if err := license.WriteTo(cmd.OutOrStdout()); err != nil {
					return err
				}
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "\nVersion: %s\nCommit: %s\nBuilt: %s\n", support.Version, support.CommitID, support.BuildDate)
				return err
			}
			return cmd.Help()
		},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if showLicensesFlag {
				return nil
			}
			if cmd.Name() == "completion" {
				return nil
			}
			paths, err := resolvePaths("casapps", "casai")
			if err != nil {
				return err
			}
			preferences, err := config.LoadCLIConfig(paths, os.Getenv)
			if err != nil {
				return fmt.Errorf("load CLI preferences: %w", err)
			}
			_, err = config.LoadOrCreateSystemToken(paths.ConfigDir, func() (string, error) {
				return auth.Generate(auth.KindSystem)
			})
			if err != nil {
				return fmt.Errorf("load system user token: %w", err)
			}
			for _, warning := range preferences.Warnings() {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning:", warning)
			}
			debug, err := cmd.Flags().GetBool("debug")
			if err != nil {
				return err
			}
			debug = resolveDebugPreference(debug, cmd.Flags().Changed("debug"), os.Getenv("DEBUG"), preferences.Bool("debug"))
			colorFlag, err := cmd.Flags().GetString("color")
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("color") {
				if err := config.ApplyCLIOverrides(&preferences, map[string]any{"terminal.color": colorFlag}); err != nil {
					return err
				}
			} else {
				colorFlag = preferences.String("terminal.color")
			}
			format, err := cmd.Flags().GetString("format")
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("format") {
				if err := config.ApplyCLIOverrides(&preferences, map[string]any{"output.format": format}); err != nil {
					return err
				}
			} else {
				format = preferences.String("output.format")
			}
			language, err := cmd.Flags().GetString("lang")
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("lang") {
				if err := config.ApplyCLIOverrides(&preferences, map[string]any{"defaults.lang": language}); err != nil {
					return err
				}
			}
			support.Logger = support.NewLogger(debug)
			support.ColorEnabled = support.ResolveColor(colorFlag)
			support.OutputFormat = format
			return nil
		},
	}

	root.PersistentFlags().Bool("debug", false, "Enable debug output")
	root.PersistentFlags().String("color", "auto", "Color output: auto, on, off (truthy/falsy values also accepted)")
	root.PersistentFlags().String("format", "table", "Output format: table, json, or plain")
	root.PersistentFlags().String("lang", "auto", "Output language")
	root.PersistentFlags().BoolVar(&showLicensesFlag, "licenses", false, "Show open source licenses and attributions")
	root.PersistentFlags().BoolVar(&showLicensesFlag, "credits", false, "Alias for --licenses")
	root.PersistentFlags().String("shell", "", fmt.Sprintf("Shell integration: %s", strings.Join(shellActions, ", ")))
	_ = root.RegisterFlagCompletionFunc("shell", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return append([]string(nil), shellActions...), cobra.ShellCompDirectiveNoFileComp
	})
	root.ValidArgsFunction = func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 1 && (args[0] == "completions" || args[0] == "init") {
			return append([]string(nil), shellNames...), cobra.ShellCompDirectiveNoFileComp
		}
		if len(args) == 0 {
			return append([]string(nil), shellActions...), cobra.ShellCompDirectiveNoFileComp
		}
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	// Cobra only auto-creates a bare --version flag from Command.Version;
	// AI.md PART 7 requires the -v shorthand too, so define it ourselves —
	// cobra skips its own registration when a "version" flag already exists.
	root.Flags().BoolP("version", "v", false, "Show version and exit")

	root.SetVersionTemplate(
		fmt.Sprintf("%s %s (commit %s, built %s)\n", shellBinaryName(), support.Version, support.CommitID, support.BuildDate),
	)
	root.AddCommand(newCompletionCommand())
	root.AddCommand(newAskCommand(resolvePaths))
	root.AddCommand(newConfigCommand())
	root.AddCommand(newTokenCommand(resolvePaths))
	setCLIHelpFunc(root)
	return root
}

func setCLIHelpFunc(command *cobra.Command) {
	command.SetHelpFunc(writeCommandHelp)
	for _, child := range command.Commands() {
		setCLIHelpFunc(child)
	}
}

func writeCommandHelp(command *cobra.Command, args []string) {
	locale := cliHelpLocaleFromArgs(args)
	if helpFlag := command.Flags().Lookup("help"); helpFlag != nil {
		helpFlag.Usage = locale.Text("cli.help.flag.help")
	}
	_, _ = fmt.Fprintf(command.OutOrStdout(), "%s\n\n%s: %s\n", cliCommandShort(locale, command), locale.Text("cli.help.usage"), command.UseLine())
	if command.HasAvailableSubCommands() {
		_, _ = fmt.Fprintf(command.OutOrStdout(), "\n%s:\n", locale.Text("cli.help.commands"))
		commands := command.Commands()
		for _, child := range commands {
			if child.IsAvailableCommand() {
				_, _ = fmt.Fprintf(command.OutOrStdout(), "  %-*s %s\n", command.NamePadding(), child.Name(), cliCommandShort(locale, child))
			}
		}
	}
	localFlags := command.LocalFlags()
	translateCLIFlagUsages(locale, command, localFlags)
	if localFlags.HasAvailableFlags() {
		_, _ = fmt.Fprintf(command.OutOrStdout(), "\n%s:\n%s", locale.Text("cli.help.flags"), localFlags.FlagUsages())
	}
	inheritedFlags := command.InheritedFlags()
	translateCLIFlagUsages(locale, command.Root(), inheritedFlags)
	if inheritedFlags.HasAvailableFlags() {
		_, _ = fmt.Fprintf(command.OutOrStdout(), "\n%s:\n%s", locale.Text("cli.help.global_flags"), inheritedFlags.FlagUsages())
	}
	if command.HasAvailableSubCommands() {
		_, _ = fmt.Fprintf(command.OutOrStdout(), "\n%s\n", i18n.TranslateFormat(locale, "cli.help.more_info", map[string]string{"command": command.Name()}))
	}
}

func cliHelpLocale(languageFlag *pflag.Flag) i18n.Locale {
	code := ""
	if languageFlag != nil {
		code = languageFlag.Value.String()
	}
	return loadCLIHelpLocale(code)
}

func cliHelpLocaleFromArgs(args []string) i18n.Locale {
	code := ""
	for index, argument := range args {
		if argument == "--lang" && index+1 < len(args) {
			code = args[index+1]
		} else if strings.HasPrefix(argument, "--lang=") {
			code = strings.TrimPrefix(argument, "--lang=")
		}
	}
	return loadCLIHelpLocale(code)
}

func loadCLIHelpLocale(code string) i18n.Locale {
	if strings.TrimSpace(code) == "" || strings.EqualFold(strings.TrimSpace(code), "auto") {
		code = os.Getenv("LC_ALL")
		if strings.TrimSpace(code) == "" {
			code = os.Getenv("LANG")
		}
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if separator := strings.IndexAny(code, "_.@"); separator >= 0 {
		code = code[:separator]
	}
	locale, err := i18n.Load(code)
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	return locale
}

func cliCommandShort(locale i18n.Locale, command *cobra.Command) string {
	key := "cli.help.root.short"
	switch command.Name() {
	case "config":
		key = "cli.help.config.short"
	case "token":
		key = "cli.help.token.short"
	case "rotate":
		key = "cli.help.token.rotate.short"
	case "set":
		key = "cli.help.config.set.short"
	case "ask":
		key = "cli.help.ask.short"
	case "completion":
		key = "cli.help.completion.short"
	}
	return locale.Text(key)
}

func translateCLIFlagUsages(locale i18n.Locale, command *cobra.Command, flags *pflag.FlagSet) {
	flags.VisitAll(func(flag *pflag.Flag) {
		key := ""
		switch flag.Name {
		case "help":
			key = "cli.help.flag.help"
		case "debug":
			key = "cli.help.flag.debug"
		case "color":
			key = "cli.help.flag.color"
		case "format":
			key = "cli.help.flag.format"
		case "lang":
			key = "cli.help.flag.lang"
		case "shell":
			key = "cli.help.flag.shell"
		case "version":
			key = "cli.help.flag.version"
		case "licenses", "credits":
			key = "cli.help.flag.licenses"
		case "server":
			if command.Name() == "set" {
				key = "cli.help.flag.server_scope"
			}
		case "config":
			if command.Name() == "set" {
				key = "cli.help.flag.config_dir"
			}
		}
		if key != "" {
			flag.Usage = locale.Text(key)
		}
	})
}

type systemTokenSetter interface {
	SetSystemToken(context.Context, string) error
}

func newTokenCommand(resolvePaths func(string, string) (config.CLIPaths, error)) *cobra.Command {
	command := &cobra.Command{Use: "token", Short: "Manage the system user token"}
	command.AddCommand(&cobra.Command{
		Use:   "rotate",
		Short: "Rotate this OS user's system token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := resolvePaths("casapps", "casai")
			if err != nil {
				return err
			}
			locale := cliHelpLocale(cmd.Flags().Lookup("lang"))
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
			defer cancel()
			return runTokenRotate(ctx, paths, app.NewLocalInstances(paths.SocketDir, nil), func() (string, error) {
				return auth.Generate(auth.KindSystem)
			}, cmd.OutOrStdout(), locale.Text("cli.token.rotate.success"))
		},
	})
	return command
}

func runTokenRotate(ctx context.Context, paths config.CLIPaths, setter systemTokenSetter, generate func() (string, error), output io.Writer, success string) error {
	if paths.ConfigDir == "" || setter == nil || generate == nil || output == nil || success == "" {
		return errors.New("system token rotation is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lock, err := config.LockSystemToken(ctx, paths.ConfigDir)
	if err != nil {
		return fmt.Errorf("lock system token: %w", err)
	}
	defer func() { _ = lock.Close() }()
	current, err := config.LoadOrCreateSystemToken(paths.ConfigDir, generate)
	if err != nil {
		return fmt.Errorf("load system user token: %w", err)
	}
	replacement, err := generate()
	if err != nil {
		return fmt.Errorf("generate replacement system token: %w", err)
	}
	if replacement == current {
		return errors.New("system token generator repeated the current token")
	}
	if err := setter.SetSystemToken(ctx, replacement); err != nil {
		return fmt.Errorf("register replacement system token: %w", err)
	}
	if err := config.ReplaceSystemToken(paths.ConfigDir, current, replacement); err != nil {
		if errors.Is(err, config.ErrSystemTokenChanged) || errors.Is(err, config.ErrSystemTokenDurability) {
			return fmt.Errorf("replace system token file: %w", err)
		}
		if rollbackErr := setter.SetSystemToken(ctx, current); rollbackErr != nil {
			return errors.Join(fmt.Errorf("replace system token file: %w", err), fmt.Errorf("restore previous broker token: %w", rollbackErr))
		}
		return fmt.Errorf("replace system token file: %w", err)
	}
	if _, err := fmt.Fprintln(output, success); err != nil {
		return fmt.Errorf("write token rotation status: %w", err)
	}
	return nil
}

func newConfigCommand() *cobra.Command {
	command := &cobra.Command{Use: "config", Short: "Manage server configuration files"}
	set := &cobra.Command{
		Use:   "set <key> <yaml-value>",
		Short: "Write a setting to the file that currently supplies it",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			serverScope, err := cmd.Flags().GetString("server")
			if err != nil {
				return err
			}
			configDir, err := cmd.Flags().GetString("config")
			if err != nil {
				return err
			}
			if serverScope != "user" && serverScope != "system" {
				return errors.New("--server requires user or system")
			}
			if serverScope == "system" && !platform.IsPrivileged() {
				return errors.New("system configuration requires root or Administrator")
			}
			if configDir == "" {
				var directories config.Directories
				if serverScope == "system" {
					directories, err = config.SystemDirectories("casapps", "casai")
				} else {
					directories, err = config.UserDirectories("casapps", "casai")
					if err == nil {
						directories.Config = filepath.Join(directories.Config, "server")
					}
				}
				if err != nil {
					return err
				}
				configDir = directories.Config
			}
			configDir, err = config.SafeDirPath(configDir)
			if err != nil {
				return fmt.Errorf("invalid configuration directory: %w", err)
			}
			value, err := parseConfigCLIValue(args[1])
			if err != nil {
				return err
			}
			environment := config.EnvironmentOverrides(os.Getenv, "casai", func(message string) {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning:", message)
			})
			_, sources, err := config.LoadEffectiveWithSources(configDir, config.DefaultValues(), config.ExplicitEmptyKeys(), environment, nil, func(message string) {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "warning:", message)
			})
			if err != nil {
				return fmt.Errorf("load server configuration: %w", err)
			}
			if err := config.WriteEffectiveConfigValue(configDir, args[0], value, sources[args[0]]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "updated %s\n", args[0])
			return err
		},
	}
	set.Flags().String("server", "user", "Server configuration scope: user or system")
	set.Flags().String("config", "", "Configuration directory override")
	command.AddCommand(set)
	return command
}

func parseConfigCLIValue(raw string) (any, error) {
	decoder := yaml.NewDecoder(strings.NewReader(raw))
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("parse configuration value: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return nil, errors.New("configuration value must contain exactly one YAML document")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse configuration value: %w", err)
	}
	return value, nil
}

func newAskCommand(resolvePaths func(string, string) (config.CLIPaths, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "ask <prompt>",
		Short: "Send a prompt to the configured model",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			paths, err := resolvePaths("casapps", "casai")
			if err != nil {
				return err
			}
			preferences, err := config.LoadCLIConfig(paths, os.Getenv)
			if err != nil {
				return fmt.Errorf("load CLI preferences: %w", err)
			}
			timeout, err := time.ParseDuration(preferences.String("provider.timeout"))
			if err != nil {
				return errors.New("provider.timeout is invalid")
			}
			agent, err := app.NewProviderAgent(app.ProviderConfig{
				Type: preferences.String("provider.type"), BaseURL: preferences.String("provider.base_url"),
				Model: preferences.String("provider.model"), APIKey: os.Getenv("CASAI_PROVIDER_API_KEY"), Timeout: timeout, UserAgent: "casai/" + support.Version,
			})
			if err != nil {
				return err
			}
			workspace, err := app.OpenWorkspace(".")
			if err != nil {
				return err
			}
			defer func() { _ = workspace.Close() }()
			answer, err := app.NewWorkspaceSession(agent, workspace, cliChangeApproval(command.InOrStdin(), command.ErrOrStderr())).Send(command.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(command.OutOrStdout(), answer)
			return err
		},
	}
}

func cliChangeApproval(input io.Reader, output io.Writer) app.ChangeApproval {
	file, ok := input.(*os.File)
	interactive := ok && term.IsTerminal(int(file.Fd()))
	return func(change app.FileChange, before []byte) bool {
		if !interactive {
			return false
		}
		if _, err := fmt.Fprintf(output, "\nProposed change to %s\n--- current ---\n%s\n--- proposed ---\n%s\nApply this change? [y/N] ", change.Path, before, change.Content); err != nil {
			return false
		}
		line, err := bufio.NewReader(input).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false
		}
		return strings.EqualFold(strings.TrimSpace(line), "y") || strings.EqualFold(strings.TrimSpace(line), "yes")
	}
}

func resolveDebugPreference(flagValue, flagChanged bool, environmentValue string, configured bool) bool {
	if flagChanged {
		return flagValue
	}
	if strings.TrimSpace(environmentValue) != "" {
		if value, err := config.ParseBool(environmentValue); err == nil {
			return value
		}
	}
	return configured
}

func resolveColorFlag(flagValue string, flagChanged bool, environmentValue string) string {
	if !flagChanged && environmentValue != "" {
		return environmentValue
	}
	return flagValue
}

func newCompletionCommand() *cobra.Command {
	command := &cobra.Command{
		Use:       "completion <shell>",
		Short:     "Generate shell completion scripts",
		Args:      cobra.ExactArgs(1),
		ValidArgs: completionCommandShells,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !containsShell(completionCommandShells, args[0]) {
				return fmt.Errorf("unsupported shell %q", args[0])
			}
			if err := generateShellCompletions(cmd.Root(), cmd.OutOrStdout(), args[0], cmd.Root().Name()); err != nil {
				return fmt.Errorf("%w: %v", errShellOutput, err)
			}
			return nil
		},
	}
	command.Flags().SetInterspersed(false)
	return command
}

// Run executes the CLI surface for the given args (excluding argv[0]).
func Run(args []string) int {
	root := NewRootCommand()
	invocation, found := findShellInvocation(args)
	if found && invocation.flagHelp {
		return writeShellHelp(os.Stdout, os.Stderr, shellBinaryName(), cliHelpLocaleFromArgs(args))
	}
	if hasImmediateExitFlag(args) {
		return executeRoot(root, args)
	}
	if found {
		return runShellAction(root, invocation, shellBinaryName(), os.Getenv("SHELL"), os.Stdout, os.Stderr, cliHelpLocaleFromArgs(args))
	}
	return executeRoot(root, args)
}

func hasImmediateExitFlag(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--help", "-h", "--version", "-v":
			return true
		}
	}
	return false
}

func executeRoot(root *cobra.Command, args []string) int {
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if errors.Is(err, errShellOutput) {
			return 74
		}
		return 1
	}
	return 0
}

type shellInvocation struct {
	action   string
	args     []string
	flagHelp bool
}

func findShellInvocation(args []string) (shellInvocation, bool) {
	for index, arg := range args {
		if arg == "--shell" {
			if index+1 < len(args) && (args[index+1] == "--help" || args[index+1] == "-h") {
				return shellInvocation{flagHelp: true}, true
			}
			if index+1 >= len(args) {
				return shellInvocation{}, true
			}
			return shellInvocation{action: args[index+1], args: append([]string(nil), args[index+2:]...)}, true
		}
		if strings.HasPrefix(arg, "--shell=") {
			return shellInvocation{action: strings.TrimPrefix(arg, "--shell="), args: append([]string(nil), args[index+1:]...)}, true
		}
	}
	return shellInvocation{}, false
}

func shellBinaryName() string {
	name := filepath.Base(os.Args[0])
	if name == "" || name == "." {
		return "casai"
	}
	return name
}

func runShellAction(root *cobra.Command, invocation shellInvocation, binaryName, shellPath string, stdout, stderr io.Writer, locales ...i18n.Locale) int {
	locale, _ := i18n.Load("en")
	if len(locales) > 0 {
		locale = locales[0]
	}
	if invocation.action == "" {
		writeShellUsage(stderr, binaryName, locale)
		return 2
	}
	if invocation.action == "help" {
		if len(invocation.args) != 0 {
			writeShellUsage(stderr, binaryName, locale)
			return 2
		}
		return writeShellHelp(stdout, stderr, binaryName, locale)
	}
	if invocation.action != "completions" && invocation.action != "init" {
		writeShellUsage(stderr, binaryName, locale)
		return 2
	}
	if len(invocation.args) > 1 {
		writeShellUsage(stderr, binaryName, locale)
		return 2
	}
	shell := detectShell(shellPath)
	if len(invocation.args) == 1 {
		shell = invocation.args[0]
	}
	if invocation.action == "init" {
		return writeShellInit(stdout, shell, binaryName, stderr)
	}
	return writeShellCompletions(root, stdout, shell, binaryName, stderr)
}

func detectShell(shellPath string) string {
	if strings.TrimSpace(shellPath) == "" {
		return "bash"
	}
	name := shellPath
	if separator := strings.LastIndexAny(name, `/\`); separator >= 0 {
		name = name[separator+1:]
	}
	return strings.TrimSuffix(strings.ToLower(name), ".exe")
}

func writeShellUsage(stderr io.Writer, binaryName string, locale i18n.Locale) {
	_, _ = fmt.Fprintf(stderr, "%s: %s --shell [%s] [SHELL]\n", locale.Text("cli.help.usage"), binaryName, strings.Join(shellActions, "|"))
}

func writeShellHelp(stdout, stderr io.Writer, binaryName string, locale i18n.Locale) int {
	lines := []string{
		i18n.TranslateFormat(locale, "cli.help.shell.title", map[string]string{"binary": binaryName}),
		fmt.Sprintf("  --shell %s [SHELL]  %s", shellActions[0], locale.Text("cli.help.shell.completions")),
		fmt.Sprintf("  --shell %s [SHELL]         %s", shellActions[1], locale.Text("cli.help.shell.init")),
		fmt.Sprintf("  --shell %s                  %s", shellActions[2], locale.Text("cli.help.shell.help")),
		fmt.Sprintf("  %s: %s (%s)", locale.Text("cli.help.shell.shells"), strings.Join(shellNames, ", "), locale.Text("cli.help.shell.auto_detect")),
		locale.Text("cli.help.shell.exit_codes") + ":",
		"  0   " + locale.Text("cli.help.shell.success"),
		"  1   " + locale.Text("cli.help.shell.unsupported_shell"),
		"  2   " + locale.Text("cli.help.shell.usage_error"),
		"  74  " + locale.Text("cli.help.shell.stdout_failure"),
	}
	for _, line := range lines {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			_, _ = fmt.Fprintf(stderr, "error: write shell help: %v\n", err)
			return 74
		}
	}
	return 0
}

func writeShellInit(stdout io.Writer, shell, binaryName string, stderr io.Writer) int {
	var line string
	switch shell {
	case "bash", "zsh":
		line = fmt.Sprintf("source <(%s --shell completions %s)", binaryName, shell)
	case "fish":
		line = fmt.Sprintf("%s --shell completions fish | source", binaryName)
	case "sh", "dash", "ksh":
		line = fmt.Sprintf("# %s: %s has no programmable completion, nothing to load", binaryName, shell)
	case "powershell", "pwsh":
		line = fmt.Sprintf("Invoke-Expression (& %s --shell completions powershell)", binaryName)
	default:
		_, _ = fmt.Fprintf(stderr, "error: unsupported shell %q\n", shell)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, line); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: write shell init: %v\n", err)
		return 74
	}
	return 0
}

func writeShellCompletions(root *cobra.Command, stdout io.Writer, shell, binaryName string, stderr io.Writer) int {
	switch shell {
	case "sh", "dash", "ksh":
		_, _ = fmt.Fprintf(stderr, "error: shell %q does not support programmable completion\n", shell)
		return 2
	case "bash", "zsh", "fish", "powershell", "pwsh":
	default:
		_, _ = fmt.Fprintf(stderr, "error: unsupported shell %q\n", shell)
		return 1
	}
	if err := generateShellCompletions(root, stdout, shell, binaryName); err != nil {
		_, _ = fmt.Fprintf(stderr, "error: write shell completions: %v\n", err)
		return 74
	}
	return 0
}

func generateShellCompletions(root *cobra.Command, stdout io.Writer, shell, binaryName string) error {
	originalUse := root.Use
	root.Use = binaryName
	defer func() { root.Use = originalUse }()
	var err error
	switch shell {
	case "bash":
		err = root.GenBashCompletionV2(stdout, true)
	case "zsh":
		err = root.GenZshCompletion(stdout)
	case "fish":
		err = root.GenFishCompletion(stdout, true)
	case "powershell", "pwsh":
		err = root.GenPowerShellCompletionWithDesc(stdout)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", errShellOutput, err)
	}
	return nil
}

func containsShell(shells []string, shell string) bool {
	for _, candidate := range shells {
		if candidate == shell {
			return true
		}
	}
	return false
}
