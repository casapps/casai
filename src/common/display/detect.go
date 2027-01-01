package display

import (
	"errors"
	"os"
	"runtime"
	"strings"

	"github.com/casapps/casai/src/config"
	"golang.org/x/term"
)

type DisplayMode int

const (
	DisplayModeHeadless DisplayMode = iota
	DisplayModeCLI
	DisplayModeTUI
	DisplayModeGUI
)

type DisplayEnv struct {
	Mode         DisplayMode
	HasDisplay   bool
	DisplayType  string
	IsTerminal   bool
	StdinTTY     bool
	StdoutTTY    bool
	IsSSH        bool
	IsMosh       bool
	IsScreen     bool
	TerminalType string
	NoColor      bool
	IsCI         bool
	Cols         int
	Rows         int
}

type ModeRequest struct {
	Preference     string
	HasCommand     bool
	ServiceManager bool
	GUISupported   bool
	TUIEnabled     bool
}

var (
	ErrGUIUnavailable = errors.New("gui_unavailable: GUI is unavailable in this build or session")
	ErrTUIUnavailable = errors.New("tui_unavailable: requires an interactive terminal, TUI enabled, TERM not dumb, no NO_COLOR, and no CI automation")
	ErrInvalidMode    = errors.New("invalid display.mode; choose auto, gui, or tui")
)

func ResolveMode(env DisplayEnv, request ModeRequest) (DisplayMode, error) {
	if request.ServiceManager {
		return DisplayModeHeadless, nil
	}
	if request.HasCommand {
		return DisplayModeCLI, nil
	}
	preference := strings.ToLower(strings.TrimSpace(request.Preference))
	if preference == "" {
		preference = "auto"
	}
	switch preference {
	case "gui":
		if !request.GUISupported || !env.HasDisplay || env.IsSSH || env.IsMosh {
			return DisplayModeGUI, ErrGUIUnavailable
		}
		return DisplayModeGUI, nil
	case "tui":
		if !request.TUIEnabled || !env.IsTerminal || env.IsDumbTerminal() || env.NoColor || env.IsCI {
			return DisplayModeTUI, ErrTUIUnavailable
		}
		return DisplayModeTUI, nil
	case "auto":
	default:
		return DisplayModeCLI, ErrInvalidMode
	}
	if request.GUISupported && env.HasDisplay && !env.IsSSH && !env.IsMosh && !env.IsDumbTerminal() {
		return DisplayModeGUI, nil
	}
	if request.TUIEnabled && env.IsTerminal && !env.IsDumbTerminal() && !env.NoColor && !env.IsCI {
		return DisplayModeTUI, nil
	}
	if !env.IsTerminal && !env.HasDisplay {
		return DisplayModeHeadless, nil
	}
	return DisplayModeCLI, nil
}

func DetectDisplayEnv() DisplayEnv {
	getenv := os.Getenv
	stdout := int(os.Stdout.Fd())
	stdin := int(os.Stdin.Fd())
	return detectDisplayEnv(getenv, term.IsTerminal(stdout), term.IsTerminal(stdin), runtime.GOOS)
}

func detectDisplayEnv(getenv func(string) string, stdoutTTY, stdinTTY bool, goos string) DisplayEnv {
	env := DisplayEnv{
		IsTerminal:   stdoutTTY && stdinTTY,
		StdinTTY:     stdinTTY,
		StdoutTTY:    stdoutTTY,
		IsSSH:        getenv("SSH_CLIENT") != "" || getenv("SSH_TTY") != "" || getenv("SSH_CONNECTION") != "",
		IsMosh:       getenv("MOSH_IP") != "" || getenv("MOSH_KEY") != "" || getenv("MOSH") != "" || strings.Contains(strings.ToLower(getenv("TERM")), "mosh"),
		IsScreen:     getenv("STY") != "" || getenv("TMUX") != "",
		TerminalType: getenv("TERM"),
		NoColor:      getenv("NO_COLOR") != "",
		IsCI:         config.IsTruthy(getenv("CI")),
		DisplayType:  "none",
	}

	if env.IsTerminal {
		env.Cols, env.Rows, _ = term.GetSize(int(os.Stdout.Fd()))
	}

	switch goos {
	case "linux", "freebsd", "openbsd", "netbsd", "dragonfly":
		if getenv("WAYLAND_DISPLAY") != "" {
			env.HasDisplay = true
			env.DisplayType = "wayland"
		} else if getenv("DISPLAY") != "" {
			env.HasDisplay = true
			env.DisplayType = "x11"
		}
	case "darwin":
		if !env.IsSSH && !env.IsMosh && getenv("__CFBundleIdentifier") != "" {
			env.HasDisplay = true
			env.DisplayType = "macos"
		}
	case "windows":
		if getenv("SESSIONNAME") != "" && !strings.EqualFold(getenv("SESSIONNAME"), "services") {
			env.HasDisplay = true
			env.DisplayType = "windows"
		}
	}

	switch {
	case !env.StdinTTY && !env.StdoutTTY && !env.HasDisplay:
		env.Mode = DisplayModeHeadless
	case env.TerminalType == "dumb":
		env.Mode = DisplayModeCLI
	case env.HasDisplay && !env.IsSSH && !env.IsMosh:
		env.Mode = DisplayModeGUI
	case env.IsTerminal && !env.NoColor && !env.IsCI:
		env.Mode = DisplayModeTUI
	default:
		env.Mode = DisplayModeCLI
	}

	return env
}

func (e DisplayEnv) IsAutoDetectDisplayModeGUI() bool      { return e.Mode == DisplayModeGUI }
func (e DisplayEnv) IsAutoDetectDisplayModeTUI() bool      { return e.Mode == DisplayModeTUI }
func (e DisplayEnv) IsAutoDetectDisplayModeCLI() bool      { return e.Mode == DisplayModeCLI }
func (e DisplayEnv) IsAutoDetectDisplayModeHeadless() bool { return e.Mode == DisplayModeHeadless }
func (e DisplayEnv) IsDumbTerminal() bool                  { return e.TerminalType == "dumb" }
