package support

import "testing"

func TestResolveColor(t *testing.T) {
	tests := []struct {
		name      string
		flag      string
		stdout    bool
		noColor   string
		term      string
		wantColor bool
	}{
		{"truthy value on a terminal", "yes", true, "", "xterm", true},
		{"truthy value on a pipe", "on", false, "", "xterm", false},
		{"falsy value", "off", true, "", "xterm", false},
		{"NO_COLOR wins over an explicit value", "on", true, "1", "xterm", false},
		{"auto with dumb terminal", "auto", true, "", "dumb", false},
		{"auto with terminal", "auto", true, "", "xterm", true},
		{"empty NO_COLOR does not disable", "on", true, "", "dumb", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveColorForTerminal(tc.flag, tc.stdout, tc.noColor, tc.term)
			if got != tc.wantColor {
				t.Errorf("ResolveColorForTerminal(%q) = %t, want %t", tc.flag, got, tc.wantColor)
			}
		})
	}
}

func TestResolveDebugUsesFlagThenEnvironment(t *testing.T) {
	tests := []struct {
		name    string
		flag    bool
		flagSet bool
		env     string
		want    bool
	}{
		{name: "truthy environment", env: "oui", want: true},
		{name: "falsy environment", env: "never", want: false},
		{name: "explicit false wins", flagSet: true, env: "true", want: false},
		{name: "explicit true wins", flag: true, flagSet: true, env: "false", want: true},
		{name: "invalid environment is off", env: "maybe", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolveDebug(test.flag, test.flagSet, test.env); got != test.want {
				t.Errorf("ResolveDebug() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestResolveColorAutoWithoutNoColor(t *testing.T) {
	// Just exercise the TTY auto-detection path without asserting a
	// specific result — that depends on how `go test` is invoked.
	_ = ResolveColor("auto")
}
