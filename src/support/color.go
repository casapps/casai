package support

import (
	"os"
	"strings"

	"github.com/casapps/casai/src/config"
)

// ResolveColor applies the universal output rules to the current process.
func ResolveColor(flag string) bool {
	info, err := os.Stdout.Stat()
	stdoutTTY := err == nil && info.Mode()&os.ModeCharDevice != 0
	return ResolveColorForTerminal(flag, stdoutTTY, os.Getenv("NO_COLOR"), os.Getenv("TERM"))
}

// ResolveColorForTerminal applies color precedence for an explicit terminal state.
func ResolveColorForTerminal(flag string, stdoutTTY bool, noColor, term string) bool {
	if noColor != "" {
		return false
	}
	normalized := strings.ToLower(strings.TrimSpace(flag))
	if normalized == "auto" {
		return stdoutTTY && term != "dumb"
	}
	if value, err := config.ParseBool(normalized); err == nil {
		return value && stdoutTTY
	}
	return false
}

// ResolveDebug applies the explicit flag before the DEBUG environment value.
func ResolveDebug(flagEnabled, flagChanged bool, environmentValue string) bool {
	if flagChanged {
		return flagEnabled
	}
	value, err := config.ParseBool(environmentValue)
	return err == nil && value
}
