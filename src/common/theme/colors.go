package theme

import (
	"strconv"
	"strings"
)

type TerminalPalette struct {
	Foreground string `json:"foreground"`
	Muted      string `json:"muted"`
	Primary    string `json:"primary"`
	Success    string `json:"success"`
	Warning    string `json:"warning"`
	Error      string `json:"error"`
	Info       string `json:"info"`
	Border     string `json:"border"`
}

var TerminalPaletteDark = TerminalPalette{
	Foreground: "15",
	Muted:      "7",
	Primary:    "13",
	Success:    "10",
	Warning:    "11",
	Error:      "9",
	Info:       "12",
	Border:     "13",
}

var TerminalPaletteLight = TerminalPalette{
	Foreground: "0",
	Muted:      "8",
	Primary:    "4",
	Success:    "2",
	Warning:    "3",
	Error:      "1",
	Info:       "4",
	Border:     "4",
}

func ResolveTerminalTheme(configured, colorfgbg string) string {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "light":
		return "light"
	case "dark":
		return "dark"
	case "system":
		return detectTerminalTheme(colorfgbg)
	default:
		return "dark"
	}
}

func detectTerminalTheme(colorfgbg string) string {
	parts := strings.Split(colorfgbg, ";")
	if len(parts) == 0 {
		return "dark"
	}
	background, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil || background < 0 || background > 15 {
		return "dark"
	}
	if background >= 7 {
		return "light"
	}
	return "dark"
}

func TerminalPaletteFor(configured, colorfgbg string) TerminalPalette {
	if ResolveTerminalTheme(configured, colorfgbg) == "light" {
		return TerminalPaletteLight
	}
	return TerminalPaletteDark
}
