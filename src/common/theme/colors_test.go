package theme

import "testing"

func TestResolveTerminalTheme(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		colorfgbg  string
		want       string
	}{
		{name: "dark explicit wins", configured: "dark", colorfgbg: "15;15", want: "dark"},
		{name: "light explicit wins", configured: "light", colorfgbg: "0;0", want: "light"},
		{name: "system dark background", configured: "system", colorfgbg: "15;0", want: "dark"},
		{name: "system light background", configured: "system", colorfgbg: "0;15", want: "light"},
		{name: "invalid background defaults dark", configured: "system", colorfgbg: "0;x", want: "dark"},
		{name: "unknown preference defaults dark", configured: "sepia", colorfgbg: "0;15", want: "dark"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ResolveTerminalTheme(test.configured, test.colorfgbg); got != test.want {
				t.Fatalf("ResolveTerminalTheme(%q, %q) = %q, want %q", test.configured, test.colorfgbg, got, test.want)
			}
		})
	}
}

func TestTerminalPaletteForSelectsSemanticPalette(t *testing.T) {
	if got := TerminalPaletteFor("light", ""); got != TerminalPaletteLight {
		t.Fatalf("TerminalPaletteFor(light) = %+v, want light palette", got)
	}
	if got := TerminalPaletteFor("dark", ""); got != TerminalPaletteDark {
		t.Fatalf("TerminalPaletteFor(dark) = %+v, want dark palette", got)
	}
}
