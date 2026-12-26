// Command casai is the single entry point for casai's GUI, TUI, and CLI
// surfaces. It auto-detects which surface to present (AI.md PART 3) unless
// explicitly overridden by flag, config, or environment.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server"
	"github.com/casapps/casai/src/support"
	"github.com/casapps/casai/src/ui/cli"
)

// Build info - set via `-ldflags -X main.Version=...` (AI.md PART 6 →
// "Build Metadata"); ldflags -X only works against string vars declared
// directly in the target package, so these live here and are copied into
// the support package (the shared source every UI adapter reads from) in
// init below.
var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildEpoch   = "0"
	OfficialSite = ""
)

func init() {
	support.Version = Version
	support.CommitID = CommitID
	support.BuildEpoch = BuildEpoch
	support.OfficialSite = OfficialSite
	support.DeriveBuildDate()
}

func main() {
	os.Exit(run(os.Args[1:]))
}

// run selects a UI surface and dispatches to it. GUI and TUI adapters are
// not yet implemented (see TODO.AI.md); until they land, any GUI/TUI
// selection falls back to the CLI surface, which is the required baseline.
func run(args []string) int {
	args, modeCommand := extractUIModeCommand(args)
	uiFlag := extractUIFlag(args)
	if modeCommand != "" {
		if uiFlag != "" && uiFlag != modeCommand {
			fmt.Fprintf(os.Stderr, "error: interface subcommand %q conflicts with --ui %q\n", modeCommand, uiFlag)
			return 2
		}
		uiFlag = modeCommand
	}
	if exitsWithoutStartup(args) {
		return cli.Run(args)
	}
	if extractServerDirective(args) {
		uiFlag = "server"
	} else if uiFlag == "" {
		configuredMode, err := server.ConfigRuntimeMode(extractConfigDir(args))
		if err != nil {
			fmt.Fprintln(os.Stderr, "warning: unable to read runtime mode from configuration:", err)
		} else {
			uiFlag = configuredMode
		}
	}

	stdinTTY, stdoutTTY := platform.StdTTYCapabilities()
	caps := platform.Capabilities{
		// GUISupported becomes true once src/ui/gui is implemented.
		GUISupported: false,
		// TUISupported becomes true once src/ui/tui is implemented.
		TUISupported:           false,
		InteractiveLaunch:      stdinTTY && stdoutTTY,
		StdinTTY:               stdinTTY,
		StdoutTTY:              stdoutTTY,
		TUIRequiresFormatting:  true,
		MachineOutputRequested: false,
	}

	switch platform.DetectUIMode(platform.NewOSEnv(uiFlag), caps) {
	case platform.UIModeServer:
		if err := server.Run(args); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			return 1
		}
		return 0
	case platform.UIModeGUI, platform.UIModeTUI:
		// Neither surface is implemented yet; CLI is the mandatory fallback.
		return cli.Run(args)
	default:
		return cli.Run(args)
	}
}

func extractUIModeCommand(args []string) ([]string, string) {
	if len(args) == 0 {
		return args, ""
	}
	switch args[0] {
	case "gui", "tui", "cli":
		return args[1:], args[0]
	default:
		return args, ""
	}
}

func exitsWithoutStartup(args []string) bool {
	if len(args) > 0 && (args[0] == "completion" || args[0] == "help") {
		return true
	}
	for _, arg := range args {
		switch arg {
		case "--help", "-h", "--version", "-v":
			return true
		}
	}
	return false
}

func extractServerDirective(args []string) bool {
	if len(args) > 0 && (args[0] == "server" || args[0] == "serve") {
		return true
	}
	for index, arg := range args {
		switch arg {
		case "--serve", "--server=true":
			return true
		case "--server":
			if index+1 == len(args) || strings.HasPrefix(args[index+1], "-") {
				return true
			}
		}
	}
	return false
}

func extractConfigDir(args []string) string {
	for index, arg := range args {
		if arg == "--config" && index+1 < len(args) {
			return args[index+1]
		}
		if strings.HasPrefix(arg, "--config=") {
			return strings.TrimPrefix(arg, "--config=")
		}
	}
	return ""
}

// extractUIFlag does a minimal pre-scan for --ui=<mode>/--ui <mode> so mode
// detection can honor it before cobra parses the rest of the CLI's flags.
func extractUIFlag(args []string) string {
	for i, a := range args {
		switch {
		case a == "--ui" && i+1 < len(args):
			return args[i+1]
		case len(a) > 5 && a[:5] == "--ui=":
			return a[5:]
		}
	}
	return ""
}
