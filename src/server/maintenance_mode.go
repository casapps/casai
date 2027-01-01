package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
)

type maintenanceModeCommand struct {
	mode    string
	startup []string
}

func isMaintenanceModeCommand(args []string) bool {
	for index, arg := range args {
		if arg == "--maintenance" && index+1 < len(args) && args[index+1] == "mode" {
			return true
		}
	}
	return false
}

func parseMaintenanceModeCommand(args []string) (maintenanceModeCommand, error) {
	command := maintenanceModeCommand{}
	seenMaintenance := false
	seenMode := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--maintenance" {
			if seenMaintenance {
				return command, errors.New("multiple maintenance commands supplied")
			}
			seenMaintenance = true
			continue
		}
		if !seenMaintenance {
			command.startup = append(command.startup, arg)
			continue
		}
		if !seenMode {
			if arg != "mode" {
				return command, errors.New("--maintenance mode is required")
			}
			seenMode = true
			continue
		}
		if command.mode == "" && !strings.HasPrefix(arg, "-") {
			command.mode = arg
			continue
		}
		if strings.HasPrefix(arg, "-") {
			command.startup = append(command.startup, arg)
			if maintenanceFlagHasValue(arg) && index+1 < len(args) {
				index++
				command.startup = append(command.startup, args[index])
			}
			continue
		}
		return command, fmt.Errorf("unexpected maintenance mode argument %q", arg)
	}
	if !seenMaintenance || !seenMode || command.mode == "" {
		return command, errors.New("--maintenance mode requires production, development, or debug")
	}
	if command.mode != "production" && command.mode != "development" && command.mode != "debug" {
		return command, errors.New("--maintenance mode requires production, development, or debug")
	}
	return command, nil
}

func runMaintenanceMode(args []string) error {
	command, err := parseMaintenanceModeCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	overrides, err := parseStartupArgs(command.startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := loadMaintenanceSettings(overrides)
	if err != nil {
		return err
	}
	current, err := user.Current()
	if err != nil {
		return errors.New("cannot identify the local operator")
	}
	if platform.IsPrivileged() {
		fmt.Fprintln(os.Stderr, "Warning: changing server mode can relax production host validation.")
	} else {
		if current.Username != "casai" {
			return commandError{code: 77, err: errors.New("server mode changes require the server service user or root")}
		}
		if _, err := authorizeMaintenanceScheduler(context.Background(), settings); err != nil {
			return commandError{code: 77, err: err}
		}
	}
	if err := config.WriteConfigValues(filepath.Join(settings.directories.Config, "server.yml"), map[string]any{"server.mode": command.mode}, "Managed by casai."); err != nil {
		return fmt.Errorf("write server mode: %w", err)
	}
	_, err = fmt.Fprintf(os.Stdout, "Server mode set to %s; it applies after restart.\n", command.mode)
	return err
}
