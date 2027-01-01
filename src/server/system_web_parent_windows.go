//go:build windows

package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/service"
)

func runPlatformSystemWebParent(ctx context.Context, overrides startupOverrides) error {
	if ctx == nil {
		return errors.New("system server context is required")
	}
	currentUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || currentUser.User.Sid.String() != "S-1-5-18" {
		return commandError{code: 77, err: errors.New("system server mode requires the LocalSystem service")}
	}
	settings, err := prepareWindowsSystemWebParent(overrides)
	if err != nil {
		return err
	}
	overrides.configDir = settings.directories.Config
	if err := prepareWindowsSystemWebPaths(settings); err != nil {
		return err
	}
	if err := refreshInstalledWindowsSystemService(ctx, settings); err != nil {
		return fmt.Errorf("refresh installed Windows service definition: %w", err)
	}
	listeners, err := bindSystemWebParentListeners(&settings)
	if err != nil {
		return err
	}
	defer closeListeners(listeners)
	if settings.persist {
		if err := saveSelectedPort(overrides.configDir, settings.ports[0], settings.portSource); err != nil {
			return fmt.Errorf("save selected system server port: %w", err)
		}
	}
	registryPath := filepath.Join(settings.directories.Data, "broker", "instances.json")
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o700); err != nil {
		return fmt.Errorf("prepare LocalSystem instance registry: %w", err)
	}
	if err := setWindowsBrokerPathACL(filepath.Dir(registryPath)); err != nil {
		return fmt.Errorf("protect LocalSystem instance registry: %w", err)
	}
	instanceBroker, err := instances.StartSystemBroker("", registryPath, func() any {
		statusContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return statusDocumentForSettings(statusContext, settings)
	})
	if err != nil {
		return fmt.Errorf("start LocalSystem instance broker: %w", err)
	}
	defer func() { _ = instanceBroker.Close() }()
	webBroker := &instances.WebChildBroker{
		Registry: instanceBroker.Registry(),
		System:   instances.NewSystemWebChildBroker(instanceBroker.Registry(), nil, instances.NewProcessSystemUserRelayStarter("")),
	}
	restrictedToken, err := createRestrictedSystemWebToken()
	if err != nil {
		return fmt.Errorf("create restricted system web token: %w", err)
	}
	defer restrictedToken.Close()
	binary, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve system server executable: %w", err)
	}
	arguments := append(systemWebChildArguments(overrides), instances.SystemWebChildMode)
	if settings.operatorTokenCreated {
		arguments = append(arguments, instances.SystemWebChildTokenCreated)
	}
	if settings.remoteResetRequired {
		arguments = append(arguments, instances.SystemWebChildRemoteResetRequired)
	}
	command := exec.Command(binary, arguments...)
	inheritSystemWebChildStderr(command)
	command.Env = os.Environ()
	command.Dir = settings.directories.Data
	command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(restrictedToken)}
	inheritedListeners := make([]net.Listener, 0, len(listeners))
	for _, listener := range listeners {
		if scoped, ok := listener.(scopedListener); ok {
			inheritedListeners = append(inheritedListeners, scoped.Listener)
		} else {
			inheritedListeners = append(inheritedListeners, listener)
		}
	}
	child, err := instances.StartSystemWebChild(command, webBroker, inheritedListeners...)
	if err != nil {
		return fmt.Errorf("start restricted system web child: %w", err)
	}
	wait := make(chan error, 1)
	go func() { wait <- child.Wait() }()
	select {
	case err := <-wait:
		if err != nil {
			return fmt.Errorf("system web child stopped: %w", err)
		}
		return nil
	case <-ctx.Done():
		_ = child.Process.Signal(os.Interrupt)
		select {
		case <-wait:
			return nil
		case <-time.After(10 * time.Second):
			_ = child.Process.Kill()
			<-wait
			return nil
		}
	}
}

func refreshInstalledWindowsSystemService(ctx context.Context, settings serverSettings) error {
	binary, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve Windows service binary path: %w", err)
	}
	manager, err := service.New(ctx, service.Spec{
		ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
		BinaryPath: binary, ConfigDir: settings.directories.Config, DataDir: settings.directories.Data,
		CacheDir: settings.directories.Cache, LogDir: settings.directories.Log,
		BackupDir: settings.directories.Backup, System: true,
	}, nil, nil, true)
	if err != nil {
		return err
	}
	_, err = manager.RefreshInstalled(ctx)
	return err
}

func prepareWindowsSystemWebParent(overrides startupOverrides) (serverSettings, error) {
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir == "" {
		directories, err := config.SystemDirectories("casapps", "casai")
		if err != nil {
			return serverSettings{}, fmt.Errorf("resolve system config directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	safePath, err := config.SafeDirPath(overrides.configDir)
	if err != nil {
		return serverSettings{}, fmt.Errorf("invalid system config directory: %w", err)
	}
	overrides.configDir = safePath
	if err := config.EnforceConfigPermissions(overrides.configDir, true, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("system configuration directory is not private: %w", err)}
	}
	if err := config.EnforceConfigPermissions(filepath.Join(overrides.configDir, "server.yml"), false, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("system server configuration is not private: %w", err)}
	}
	remoteResetRequired, err := prepareSystemWebParentTemplateReset(overrides)
	if err != nil {
		return serverSettings{}, err
	}
	if !remoteResetRequired {
		if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, func(message string) { fmt.Fprintf(os.Stderr, "warning: %s\n", message) }); err != nil {
			return serverSettings{}, err
		}
		if err := config.EnsureBaseConfigFile(overrides.configDir); err != nil {
			return serverSettings{}, err
		}
		if err := config.EnsureEncryptionKey(overrides.configDir); err != nil {
			return serverSettings{}, err
		}
	}
	var settings serverSettings
	if remoteResetRequired {
		settings, err = resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	} else {
		settings, err = resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	}
	if err != nil {
		return serverSettings{}, err
	}
	settings.remoteResetRequired = remoteResetRequired
	if !remoteResetRequired {
		if err := ensureMetricsTokens(&settings); err != nil {
			return serverSettings{}, err
		}
	}
	if err := prepareServerDirectories(settings); err != nil {
		return serverSettings{}, err
	}
	return settings, nil
}

func prepareWindowsSystemWebPaths(settings serverSettings) error {
	paths := []string{settings.directories.Config, settings.directories.Data, settings.directories.Cache, filepath.Join(settings.directories.Cache, "tmp"), settings.directories.Log, settings.databaseDir}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return fmt.Errorf("create system server directory: %w", err)
		}
		if err := setWindowsServicePathACL(path); err != nil {
			return fmt.Errorf("secure system server directory: %w", err)
		}
	}
	if settings.directories.Backup != "" {
		if err := os.MkdirAll(settings.directories.Backup, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "WARN backup.directory_unavailable path=%q\n", settings.directories.Backup)
		} else if err := setWindowsServiceDirectoryACL(settings.directories.Backup); err != nil {
			fmt.Fprintf(os.Stderr, "WARN backup.directory_acl_failed path=%q\n", settings.directories.Backup)
		}
	}
	return nil
}

func setWindowsServicePathACL(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("system server path contains a symlink")
		}
		return setWindowsPathACL(path, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;RC)")
	})
}

func setWindowsServiceDirectoryACL(path string) error {
	return setWindowsPathACL(path, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;RC)")
}

func setWindowsBrokerPathACL(root string) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("broker registry path contains a symlink")
		}
		return setWindowsDirectoryACL(path)
	})
}

func setWindowsDirectoryACL(path string) error {
	return setWindowsPathACL(path, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
}

func setWindowsPathACL(path, descriptor string) error {
	securityDescriptor, err := windows.SecurityDescriptorFromString(descriptor)
	if err != nil {
		return err
	}
	pathPointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	procedure := windows.NewLazySystemDLL("advapi32.dll").NewProc("SetFileSecurityW")
	if err := procedure.Find(); err != nil {
		return err
	}
	result, _, callErr := procedure.Call(uintptr(unsafe.Pointer(pathPointer)), uintptr(windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION), uintptr(unsafe.Pointer(securityDescriptor)))
	if result == 0 {
		return callErr
	}
	return nil
}

func createRestrictedSystemWebToken() (windows.Token, error) {
	current := windows.GetCurrentProcessToken()
	identity, err := current.GetTokenUser()
	if err != nil || identity.User.Sid.String() != "S-1-5-18" {
		return 0, errors.New("restricted web child requires LocalSystem")
	}
	restrictedCodeSID, err := windows.CreateWellKnownSid(windows.WinRestrictedCodeSid)
	if err != nil {
		return 0, err
	}
	usersSID, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		return 0, err
	}
	restrictions := []windows.SIDAndAttributes{{Sid: restrictedCodeSID}, {Sid: usersSID}}
	procedure := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	if err := procedure.Find(); err != nil {
		return 0, err
	}
	var token windows.Token
	result, _, callErr := procedure.Call(
		uintptr(current),
		uintptr(0x1),
		uintptr(0),
		uintptr(0),
		uintptr(0),
		uintptr(0),
		uintptr(len(restrictions)),
		uintptr(unsafe.Pointer(&restrictions[0])),
		uintptr(unsafe.Pointer(&token)),
	)
	if result == 0 {
		return 0, callErr
	}
	restrictedIdentity, err := token.GetTokenUser()
	if err != nil || restrictedIdentity.User.Sid.String() != "S-1-5-18" {
		_ = token.Close()
		return 0, errors.New("restricted web child token identity is invalid")
	}
	isRestricted, err := token.IsRestricted()
	if err != nil || !isRestricted {
		_ = token.Close()
		return 0, errors.New("web child token is not restricted")
	}
	return token, nil
}

func bindSystemWebParentListeners(settings *serverSettings) ([]net.Listener, error) {
	if len(settings.ports) == 0 {
		listener, port, err := openRandomListener(settings.address)
		if err != nil {
			return nil, err
		}
		settings.ports = []int{port}
		return []net.Listener{listener}, nil
	}
	return openListeners(settings.address, settings.ports)
}

func systemWebChildArguments(overrides startupOverrides) []string {
	arguments := []string{"--server", "system", "--config", overrides.configDir}
	for _, option := range []struct {
		set         bool
		name, value string
	}{
		{overrides.addressSet, "--address", overrides.address},
		{overrides.portSet, "--port", overrides.port},
		{overrides.dataSet, "--data", overrides.dataDir},
		{overrides.cacheSet, "--cache", overrides.cacheDir},
		{overrides.logSet, "--log", overrides.logDir},
		{overrides.backupSet, "--backup", overrides.backupDir},
	} {
		if option.set {
			arguments = append(arguments, option.name, option.value)
		}
	}
	return arguments
}
