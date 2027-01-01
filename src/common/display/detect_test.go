package display

import "testing"

func TestDetectDisplayEnv(t *testing.T) {
	tests := []struct {
		name        string
		goos        string
		stdoutTTY   bool
		stdinTTY    bool
		env         map[string]string
		wantMode    DisplayMode
		wantDisplay string
	}{
		{name: "headless", goos: "linux", wantMode: DisplayModeHeadless, wantDisplay: "none"},
		{name: "stdin only terminal is CLI not headless", goos: "linux", stdinTTY: true, wantMode: DisplayModeCLI, wantDisplay: "none"},
		{name: "stdout only terminal is CLI not headless", goos: "linux", stdoutTTY: true, wantMode: DisplayModeCLI, wantDisplay: "none"},
		{name: "interactive terminal", goos: "linux", stdoutTTY: true, stdinTTY: true, env: map[string]string{"TERM": "xterm-256color"}, wantMode: DisplayModeTUI, wantDisplay: "none"},
		{name: "wayland wins over x11", goos: "linux", env: map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, wantMode: DisplayModeGUI, wantDisplay: "wayland"},
		{name: "x11 fallback", goos: "linux", env: map[string]string{"DISPLAY": ":0"}, wantMode: DisplayModeGUI, wantDisplay: "x11"},
		{name: "ssh blocks gui", goos: "linux", stdoutTTY: true, stdinTTY: true, env: map[string]string{"DISPLAY": ":0", "SSH_TTY": "/dev/pts/1"}, wantMode: DisplayModeTUI, wantDisplay: "x11"},
		{name: "dumb terminal uses cli", goos: "linux", stdoutTTY: true, stdinTTY: true, env: map[string]string{"TERM": "dumb"}, wantMode: DisplayModeCLI, wantDisplay: "none"},
		{name: "NO_COLOR disables TUI", goos: "linux", stdoutTTY: true, stdinTTY: true, env: map[string]string{"TERM": "xterm", "NO_COLOR": "false"}, wantMode: DisplayModeCLI, wantDisplay: "none"},
		{name: "windows session", goos: "windows", env: map[string]string{"SESSIONNAME": "Console"}, wantMode: DisplayModeGUI, wantDisplay: "windows"},
		{name: "windows service", goos: "windows", env: map[string]string{"SESSIONNAME": "Services"}, wantMode: DisplayModeHeadless, wantDisplay: "none"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			getenv := func(key string) string { return test.env[key] }
			got := detectDisplayEnv(getenv, test.stdoutTTY, test.stdinTTY, test.goos)
			if got.Mode != test.wantMode {
				t.Errorf("Mode = %v, want %v", got.Mode, test.wantMode)
			}
			if got.DisplayType != test.wantDisplay {
				t.Errorf("DisplayType = %q, want %q", got.DisplayType, test.wantDisplay)
			}
		})
	}
}

func TestResolveModeHonorsServiceCommandAndConfigPriority(t *testing.T) {
	terminal := DisplayEnv{IsTerminal: true, HasDisplay: true}
	if mode, err := ResolveMode(terminal, ModeRequest{Preference: "gui", ServiceManager: true}); mode != DisplayModeHeadless || err != nil {
		t.Fatalf("service manager mode = %v, %v; want headless", mode, err)
	}
	if mode, err := ResolveMode(terminal, ModeRequest{Preference: "gui", HasCommand: true}); mode != DisplayModeCLI || err != nil {
		t.Fatalf("command mode = %v, %v; want CLI", mode, err)
	}
	if mode, err := ResolveMode(terminal, ModeRequest{Preference: "tui", TUIEnabled: true}); mode != DisplayModeTUI || err != nil {
		t.Fatalf("configured TUI mode = %v, %v", mode, err)
	}
	if mode, err := ResolveMode(terminal, ModeRequest{Preference: "gui", GUISupported: false, TUIEnabled: true}); mode != DisplayModeGUI || err != ErrGUIUnavailable {
		t.Fatalf("configured unavailable GUI mode = %v, %v", mode, err)
	}
	dumbDesktop := DisplayEnv{HasDisplay: true, TerminalType: "dumb"}
	if mode, err := ResolveMode(dumbDesktop, ModeRequest{Preference: "gui", GUISupported: true}); mode != DisplayModeGUI || err != nil {
		t.Fatalf("forced GUI with TERM=dumb = %v, %v; want GUI", mode, err)
	}
}

func TestResolveModeAutomaticAndUnavailableCases(t *testing.T) {
	tests := []struct {
		name string
		env  DisplayEnv
		req  ModeRequest
		mode DisplayMode
		err  error
	}{
		{name: "local GUI", env: DisplayEnv{HasDisplay: true}, req: ModeRequest{GUISupported: true, TUIEnabled: true}, mode: DisplayModeGUI},
		{name: "remote TUI", env: DisplayEnv{HasDisplay: true, IsTerminal: true, IsSSH: true}, req: ModeRequest{GUISupported: true, TUIEnabled: true}, mode: DisplayModeTUI},
		{name: "no session", env: DisplayEnv{}, req: ModeRequest{TUIEnabled: true}, mode: DisplayModeHeadless},
		{name: "display without a GUI backend", env: DisplayEnv{HasDisplay: true}, req: ModeRequest{TUIEnabled: true}, mode: DisplayModeCLI},
		{name: "forced TUI without terminal", env: DisplayEnv{}, req: ModeRequest{Preference: "tui", TUIEnabled: true}, mode: DisplayModeTUI, err: ErrTUIUnavailable},
		{name: "dumb terminal", env: DisplayEnv{IsTerminal: true, TerminalType: "dumb"}, req: ModeRequest{TUIEnabled: true}, mode: DisplayModeCLI},
		{name: "NO_COLOR blocks TUI", env: DisplayEnv{IsTerminal: true, NoColor: true}, req: ModeRequest{TUIEnabled: true}, mode: DisplayModeCLI},
		{name: "automation blocks TUI", env: DisplayEnv{IsTerminal: true, IsCI: true}, req: ModeRequest{TUIEnabled: true}, mode: DisplayModeCLI},
		{name: "forced TUI rejects NO_COLOR", env: DisplayEnv{IsTerminal: true, NoColor: true}, req: ModeRequest{Preference: "tui", TUIEnabled: true}, mode: DisplayModeTUI, err: ErrTUIUnavailable},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			mode, err := ResolveMode(test.env, test.req)
			if mode != test.mode || err != test.err {
				t.Fatalf("ResolveMode() = %v, %v; want %v, %v", mode, err, test.mode, test.err)
			}
		})
	}
}
