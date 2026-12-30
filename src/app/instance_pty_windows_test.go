//go:build windows

package app

import "testing"

func TestQuoteWindowsArgument(t *testing.T) {
	cases := map[string]string{
		`C:\casai\casai.exe`:                 `C:\casai\casai.exe`,
		`C:\Program Files\casai\casai.exe`:   `"C:\Program Files\casai\casai.exe"`,
		`C:\path with space\quoted"name.exe`: `"C:\path with space\quoted\"name.exe"`,
	}
	for input, expected := range cases {
		if actual := quoteWindowsArgument(input); actual != expected {
			t.Errorf("quoteWindowsArgument(%q) = %q, want %q", input, actual, expected)
		}
	}
}
