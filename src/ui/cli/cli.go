// Package cli implements casai's non-interactive command-line surface,
// the required baseline per AI.md PART 3 → "CLI" and IDEA.md → "App
// surfaces in scope".
package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/casapps/casai/src/server"
	"github.com/casapps/casai/src/support"
)

// NewRootCommand builds the casai root cobra command.
func NewRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "casai",
		Short:         "casai is a model-agnostic, Claude-Code-compatible AI coding agent",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       support.Version,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			uiMode, err := cmd.Flags().GetString("ui")
			if err != nil {
				return err
			}
			switch strings.ToLower(strings.TrimSpace(uiMode)) {
			case "", "gui", "tui", "cli":
			default:
				return fmt.Errorf("invalid interface %q: choose gui, tui, or cli", uiMode)
			}
			debug, err := cmd.Flags().GetBool("debug")
			if err != nil {
				return err
			}
			debug = support.ResolveDebug(debug, cmd.Flags().Changed("debug"), os.Getenv("DEBUG"))
			colorFlag, err := cmd.Flags().GetString("color")
			if err != nil {
				return err
			}
			colorFlag = resolveColorFlag(colorFlag, cmd.Flags().Changed("color"), os.Getenv("CASAI_OUTPUT_COLOR"))
			support.Logger = support.NewLogger(debug)
			support.ColorEnabled = support.ResolveColor(colorFlag)
			return nil
		},
	}

	root.PersistentFlags().Bool("debug", false, "Enable debug output")
	root.PersistentFlags().String("color", "auto", "Color output: auto, on, off (truthy/falsy values also accepted)")
	root.PersistentFlags().String("ui", "", "Select the interface: gui, tui, or cli")
	// Cobra only auto-creates a bare --version flag from Command.Version;
	// AI.md PART 7 requires the -v shorthand too, so define it ourselves —
	// cobra skips its own registration when a "version" flag already exists.
	root.Flags().BoolP("version", "v", false, "Show version and exit")

	root.SetVersionTemplate(
		fmt.Sprintf("casai %s (commit %s, built %s)\n", support.Version, support.CommitID, support.BuildDate),
	)
	root.AddCommand(newCompletionCommand())
	root.AddCommand(newServerCommand())
	return root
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
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		RunE: func(cmd *cobra.Command, args []string) error {
			writer := cmd.OutOrStdout()
			switch args[0] {
			case "bash":
				return cmd.Root().GenBashCompletionV2(writer, true)
			case "zsh":
				return cmd.Root().GenZshCompletion(writer)
			case "fish":
				return cmd.Root().GenFishCompletion(writer, true)
			case "powershell":
				return cmd.Root().GenPowerShellCompletionWithDesc(writer)
			default:
				return fmt.Errorf("unsupported shell %q", args[0])
			}
		},
	}
	command.Flags().SetInterspersed(false)
	return command
}

func newServerCommand() *cobra.Command {
	var configDir, address, port string
	command := &cobra.Command{
		Use:     "server",
		Aliases: []string{"serve"},
		Short:   "Start the foreground server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return server.RunWithOptions(server.StartupOptions{
				ConfigDir:  configDir,
				Address:    address,
				Port:       port,
				AddressSet: cmd.Flags().Changed("address"),
				PortSet:    cmd.Flags().Changed("port"),
			})
		},
	}
	command.Flags().StringVar(&configDir, "config", "", "Configuration directory")
	command.Flags().StringVar(&address, "address", "", "Listen address")
	command.Flags().StringVar(&port, "port", "", "Listen port or HTTP,HTTPS port pair")
	command.Flags().SetInterspersed(false)
	return command
}

// Run executes the CLI surface for the given args (excluding argv[0]).
func Run(args []string) int {
	root := NewRootCommand()
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}
