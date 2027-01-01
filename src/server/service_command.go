package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/service"
)

type serviceRequest struct {
	action  string
	startup []string
	help    bool
}

// RunService executes an explicit service-management command.
func RunService(args []string) error {
	request, err := parseServiceRequest(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if request.help {
		_, err := fmt.Fprint(os.Stdout, serviceHelp)
		return err
	}
	overrides, err := parseStartupArgs(request.startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := prepareServiceSettings(overrides)
	if err != nil {
		return err
	}
	if settings.serverScope == "system" && request.action != "uninstall" && request.action != "disable" && request.action != "stop" {
		if err := prepareSystemServiceAccount(context.Background(), settings); err != nil {
			return fmt.Errorf("prepare system service account: %w", err)
		}
	}
	binaryPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate service executable: %w", err)
	}
	binaryPath, err = filepath.Abs(binaryPath)
	if err != nil {
		return fmt.Errorf("resolve service executable: %w", err)
	}
	manager, err := service.New(context.Background(), service.Spec{
		ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
		BinaryPath: binaryPath, DocsURL: "https://github.com/casapps/casai/tree/main/docs",
		ConfigDir: settings.directories.Config, DataDir: settings.directories.Data,
		CacheDir: settings.directories.Cache, LogDir: settings.directories.Log,
		BackupDir: settings.directories.Backup, PIDDir: servicePIDDirectory(settings.serverScope),
		System: settings.serverScope == "system",
	}, service.ExecRunner{}, nil, platform.IsPrivileged())
	if err != nil {
		if errors.Is(err, service.ErrUnavailable) {
			return commandError{code: 69, err: err}
		}
		return err
	}
	manager.Prepare = func(context.Context) error {
		if err := prepareServerDirectories(settings); err != nil {
			return err
		}
		if pidDir := servicePIDDirectory(settings.serverScope); pidDir != "" {
			if err := ensureServerDirectory(pidDir, 0o755); err != nil {
				return fmt.Errorf("prepare service PID directory %q: %w", pidDir, err)
			}
		}
		return nil
	}
	return runServiceAction(request, manager, bufio.NewReader(os.Stdin), os.Stdout)
}

func runServiceAction(request serviceRequest, manager *service.Manager, input *bufio.Reader, output *os.File) error {
	switch request.action {
	case "install":
		return manager.Install(context.Background())
	case "start":
		return manager.Start(context.Background())
	case "stop":
		return manager.Stop(context.Background())
	case "restart":
		return manager.Restart(context.Background())
	case "reload":
		result, err := manager.Action(context.Background(), "reload")
		if err != nil {
			return err
		}
		if len(result) == 0 {
			return nil
		}
		_, err = fmt.Fprintln(output, strings.TrimSpace(string(result)))
		return err
	case "disable":
		return manager.Disable(context.Background())
	case "status":
		status, statusErr := manager.Status(context.Background())
		if statusErr != nil {
			return statusErr
		}
		_, statusErr = fmt.Fprintln(output, strings.TrimSpace(string(status)))
		return statusErr
	case "uninstall":
		if !confirmServiceUninstall(input, output) {
			return errors.New("service uninstall cancelled")
		}
		return manager.UninstallAll(context.Background(), true, service.Account{})
	default:
		return commandError{code: 2, err: fmt.Errorf("unknown service action %q", request.action)}
	}
}

func servicePIDDirectory(scope string) string {
	if scope != "system" {
		return ""
	}
	return filepath.Join("/var/run", "casapps", "casai")
}

func parseServiceRequest(args []string) (serviceRequest, error) {
	request := serviceRequest{}
	serviceMode := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--service" {
			serviceMode = true
			continue
		}
		if serviceMode && (arg == "--help" || arg == "-h") {
			request.help = true
			continue
		}
		action := ""
		switch arg {
		case "--install", "install":
			action = "install"
		case "--disable", "disable":
			action = "disable"
		case "--uninstall", "uninstall":
			action = "uninstall"
		case "start", "stop", "restart", "reload", "status":
			action = arg
		}
		if action != "" {
			if request.action != "" {
				return serviceRequest{}, errors.New("only one service action may be specified")
			}
			request.action = action
			continue
		}
		if arg == "--server" && index+1 < len(args) {
			request.startup = append(request.startup, arg, args[index+1])
			index++
			continue
		}
		request.startup = append(request.startup, arg)
	}
	if !serviceMode {
		return serviceRequest{}, errors.New("service command requires --service")
	}
	if request.help {
		return request, nil
	}
	if request.action == "" {
		return serviceRequest{}, errors.New("service action is required; use --service --help")
	}
	return request, nil
}

func prepareServiceSettings(overrides startupOverrides) (serverSettings, error) {
	if overrides.serverScope == "" {
		overrides.serverScope = "user"
	}
	if overrides.serverScope == "agent" {
		return serverSettings{}, commandError{code: 2, err: errors.New("agent service mode is unavailable for this project")}
	}
	if overrides.serverScope == "system" && !platform.IsPrivileged() {
		return serverSettings{}, commandError{code: 77, err: errors.New("system service management requires root or Administrator")}
	}
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir != "" {
		safePath, err := config.SafeDirPath(overrides.configDir)
		if err != nil {
			return serverSettings{}, fmt.Errorf("invalid configuration directory: %w", err)
		}
		overrides.configDir = safePath
	}
	if overrides.configDir == "" {
		var directories config.Directories
		var err error
		if overrides.serverScope == "system" {
			directories, err = config.SystemDirectories("casapps", "casai")
		} else {
			directories, err = config.UserDirectories("casapps", "casai")
			if err == nil {
				directories.Config = filepath.Join(directories.Config, "server")
			}
		}
		if err != nil {
			return serverSettings{}, fmt.Errorf("resolve service configuration directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	if err := config.EnforceConfigPermissions(overrides.configDir, true, startupPermissionWarning); err != nil {
		return serverSettings{}, fmt.Errorf("prepare service configuration directory: %w", err)
	}
	if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, startupPermissionWarning); err != nil {
		return serverSettings{}, fmt.Errorf("seed service configuration: %w", err)
	}
	if err := config.EnsureBaseConfigFile(overrides.configDir); err != nil {
		return serverSettings{}, fmt.Errorf("create service configuration: %w", err)
	}
	if err := config.EnsureEncryptionKey(overrides.configDir); err != nil {
		return serverSettings{}, fmt.Errorf("prepare service encryption key: %w", err)
	}
	settings, err := resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return serverSettings{}, err
	}
	return settings, nil
}

func confirmServiceUninstall(input *bufio.Reader, output *os.File) bool {
	if _, err := fmt.Fprint(output, "This will delete ALL data, configs, and the system user. Continue? [y/N] "); err != nil {
		return false
	}
	answer, err := input.ReadString('\n')
	return err == nil && strings.EqualFold(strings.TrimSpace(answer), "y")
}

const serviceHelp = `Service management commands:

start                                 - Start the service
stop                                  - Stop the service
restart                               - Restart the service
reload                                - Reload configuration without restart

--install                              - Install, enable, and start service
--disable                              - Stop and disable service (keeps data)
--uninstall                            - Stop, disable, and remove everything (keeps binary)
status                                - Show service status

Exit codes: 0 success, 1 error, 2 usage, 69 service manager unavailable, 77 permission denied
`
