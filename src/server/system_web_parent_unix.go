//go:build darwin || freebsd || openbsd || netbsd

package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/service"
)

func runPlatformSystemWebParent(ctx context.Context, overrides startupOverrides) error {
	if os.Geteuid() != 0 {
		return commandError{code: 77, err: errors.New("system server mode requires root")}
	}
	preflight, err := resolveSystemWebParentPreflight(overrides)
	if err != nil {
		return err
	}
	updateBoot, err := recoverStagedUpdate(preflight, true)
	if err != nil {
		return fmt.Errorf("update recovery: %w", err)
	}
	notifyUpdateFailure(updateBoot, preflight)
	notifyUpdateInstalled(updateBoot, preflight)
	stopWatchdog := startUpdateWatchdog(updateBoot)
	defer stopWatchdog()
	account, err := ensureUnixSystemWebAccount(ctx, preflight.directories.Data)
	if err != nil {
		return err
	}
	settings, err := prepareSystemWebParent(ctx, overrides)
	if err != nil {
		return err
	}
	overrides.configDir = settings.directories.Config
	if settings.directories.Data != preflight.directories.Data {
		return errors.New("system data directory changed after service account setup")
	}
	if err := refreshInstalledSystemService(ctx, settings); err != nil {
		return fmt.Errorf("refresh installed system service definition: %w", err)
	}
	if err := prepareSystemWebParentPaths(settings, account); err != nil {
		return err
	}
	cleanupPID, err := acquireServerPID(settings, true, isAppContainer())
	if err != nil {
		return err
	}
	if cleanupPID != nil {
		defer func() {
			if err := cleanupPID(); err != nil {
				fmt.Fprintf(os.Stderr, "warning removing server PID file: %v\n", err)
			}
		}()
	}
	listenerSet, err := bindSystemWebParentListeners(&settings)
	if err != nil {
		return err
	}
	defer closeListeners(listenerSet)
	inheritedListeners := make([]net.Listener, 0, len(listenerSet))
	for _, listener := range listenerSet {
		if scoped, ok := listener.(scopedListener); ok {
			inheritedListeners = append(inheritedListeners, scoped.Listener)
		} else {
			inheritedListeners = append(inheritedListeners, listener)
		}
	}
	if settings.persist {
		if err := saveSelectedPort(overrides.configDir, settings.ports[0], settings.portSource); err != nil {
			return fmt.Errorf("saving selected server port: %w", err)
		}
	}
	brokerPath := filepath.Join("/var/run", "casapps", "casai", "casai_server.sock")
	registryPath := filepath.Join(settings.directories.Data, "broker", "instances.json")
	if err := os.MkdirAll(filepath.Dir(registryPath), 0o700); err != nil {
		return fmt.Errorf("prepare root-owned instance registry: %w", err)
	}
	if err := os.Chmod(filepath.Dir(registryPath), 0o700); err != nil {
		return fmt.Errorf("protect root-owned instance registry: %w", err)
	}
	instanceBroker, err := instances.StartSystemBroker(brokerPath, registryPath, func() any {
		statusContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return statusDocumentForSettings(statusContext, settings)
	})
	if err != nil {
		return fmt.Errorf("start system instance broker: %w", err)
	}
	defer func() { _ = instanceBroker.Close() }()
	webBroker := &instances.WebChildBroker{
		Registry: instanceBroker.Registry(),
		System: instances.NewSystemWebChildBroker(
			instanceBroker.Registry(), nil, instances.NewProcessSystemUserRelayStarter(""),
		),
	}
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
	if err := configureUnixSystemWebChild(command, account); err != nil {
		return err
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
		_ = child.Process.Signal(syscall.SIGTERM)
		select {
		case waitErr := <-wait:
			if waitErr != nil {
				if _, writeErr := fmt.Fprintf(os.Stderr, "system web child shutdown: %v\n", waitErr); writeErr != nil {
					return writeErr
				}
			}
			return nil
		case <-time.After(10 * time.Second):
			if killErr := child.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
				return fmt.Errorf("kill system web child: %w", killErr)
			}
			waitErr := <-wait
			if waitErr != nil {
				if _, writeErr := fmt.Fprintf(os.Stderr, "system web child shutdown: %v\n", waitErr); writeErr != nil {
					return writeErr
				}
			}
			return nil
		}
	}
}

func refreshInstalledSystemService(ctx context.Context, settings serverSettings) error {
	binary, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve service binary path: %w", err)
	}
	manager, err := service.New(ctx, service.Spec{
		ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
		BinaryPath: binary, DocsURL: "https://github.com/casapps/casai/tree/main/docs", ConfigDir: settings.directories.Config, DataDir: settings.directories.Data,
		CacheDir: settings.directories.Cache, LogDir: settings.directories.Log,
		BackupDir: settings.directories.Backup, PIDDir: filepath.Join("/var/run", "casapps", "casai"),
		System: true,
	}, nil, nil, true)
	if errors.Is(err, service.ErrUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = manager.RefreshInstalled(ctx)
	return err
}

func prepareSystemWebParent(ctx context.Context, overrides startupOverrides) (serverSettings, error) {
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir == "" {
		directories, err := config.SystemDirectories("casapps", "casai")
		if err != nil {
			return serverSettings{}, fmt.Errorf("resolve system configuration directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	safePath, err := config.SafeDirPath(overrides.configDir)
	if err != nil {
		return serverSettings{}, fmt.Errorf("invalid configuration directory: %w", err)
	}
	overrides.configDir = safePath
	if err := config.EnforceConfigPermissions(overrides.configDir, true, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("configuration directory is not private: %w", err)}
	}
	if err := config.EnforceConfigPermissions(filepath.Join(overrides.configDir, "server.yml"), false, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("server configuration is not private: %w", err)}
	}
	remoteResetRequired, err := prepareSystemWebParentTemplateReset(overrides)
	if err != nil {
		return serverSettings{}, err
	}
	if !remoteResetRequired {
		if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, func(message string) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", message)
		}); err != nil {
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
	if settings.databaseDir != "" {
		if err := os.MkdirAll(settings.databaseDir, 0o755); err != nil {
			return serverSettings{}, fmt.Errorf("prepare system database directory: %w", err)
		}
	}
	return settings, nil
}

func resolveSystemWebParentPreflight(overrides startupOverrides) (serverSettings, error) {
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir == "" {
		directories, err := config.SystemDirectories("casapps", "casai")
		if err != nil {
			return serverSettings{}, fmt.Errorf("resolve system configuration directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	safePath, err := config.SafeDirPath(overrides.configDir)
	if err != nil {
		return serverSettings{}, fmt.Errorf("invalid configuration directory: %w", err)
	}
	overrides.configDir = safePath
	if err := config.EnforceConfigPermissions(overrides.configDir, true, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("configuration directory is not private: %w", err)}
	}
	if err := config.EnforceConfigPermissions(filepath.Join(overrides.configDir, "server.yml"), false, startupPermissionWarning); err != nil {
		return serverSettings{}, commandError{code: 78, err: fmt.Errorf("server configuration is not private: %w", err)}
	}
	settings, err := resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return serverSettings{}, err
	}
	return settings, nil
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

func ensureUnixSystemWebAccount(ctx context.Context, home string) (*user.User, error) {
	name := "casai"
	goos := runtime.GOOS
	account, userErr := user.Lookup(name)
	group, groupErr := user.LookupGroup(name)
	if userErr == nil || groupErr == nil {
		if userErr != nil || groupErr != nil {
			return nil, errors.New("system service account and group are inconsistent")
		}
		uid, uidErr := strconv.Atoi(account.Uid)
		gid, gidErr := strconv.Atoi(account.Gid)
		groupID, groupIDErr := strconv.Atoi(group.Gid)
		if uidErr != nil || gidErr != nil || groupIDErr != nil || gid != groupID || account.HomeDir != home {
			return nil, errors.New("existing system service account does not match the required identity or home")
		}
		shell, err := unixAccountShell(name)
		if err != nil {
			return nil, err
		}
		planned, err := service.PlanAccount(goos, name, home, shell, uid, gid, nil, nil)
		if err != nil {
			return nil, err
		}
		if _, err := service.EnsureAccount(ctx, service.ExecRunner{}, goos, planned); err != nil {
			return nil, fmt.Errorf("verify system service account: %w", err)
		}
		return account, nil
	}
	if !errors.Is(userErr, user.UnknownUserError(name)) || !errors.Is(groupErr, user.UnknownGroupError(name)) {
		return nil, errors.New("system service account lookup failed")
	}
	usedUID, usedGID, err := unixSystemIDs()
	if err != nil {
		return nil, err
	}
	planned, err := service.PlanAccount(goos, name, home, "", 0, 0, usedUID, usedGID)
	if err != nil {
		return nil, err
	}
	if _, err := service.EnsureAccount(ctx, service.ExecRunner{}, goos, planned); err != nil {
		return nil, fmt.Errorf("create system service account: %w", err)
	}
	account, err = user.Lookup(name)
	if err != nil || account.HomeDir != home || account.Uid == "0" {
		return nil, errors.New("created system service account could not be verified")
	}
	group, err = user.LookupGroup(name)
	if err != nil || account.Gid != group.Gid {
		return nil, errors.New("created system service group could not be verified")
	}
	return account, nil
}

func unixAccountShell(name string) (shell string, err error) {
	if runtime.GOOS == "darwin" {
		output, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Users/"+name, "UserShell").Output()
		if err != nil {
			return "", errors.New("system service account shell could not be verified")
		}
		fields := strings.Fields(string(output))
		if len(fields) == 2 && fields[0] == "UserShell" {
			return fields[1], nil
		}
		return "", errors.New("system service account shell could not be verified")
	}
	file, err := os.Open("/etc/passwd")
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), ":")
		if len(fields) == 7 && fields[0] == name {
			return fields[6], nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", errors.New("system service account shell could not be verified")
}

func unixSystemIDs() (map[int]bool, map[int]bool, error) {
	usedUID, usedGID := make(map[int]bool), make(map[int]bool)
	for path, target := range map[string]map[int]bool{"/etc/passwd": usedUID, "/etc/group": usedGID} {
		file, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			fields := strings.Split(scanner.Text(), ":")
			if len(fields) < 3 {
				continue
			}
			id, parseErr := strconv.Atoi(fields[2])
			if parseErr == nil {
				target[id] = true
			}
		}
		closeErr := file.Close()
		if scanner.Err() != nil {
			return nil, nil, scanner.Err()
		}
		if closeErr != nil {
			return nil, nil, closeErr
		}
	}
	return usedUID, usedGID, nil
}

func prepareSystemWebParentPaths(settings serverSettings, account *user.User) error {
	paths := []string{settings.directories.Config, settings.directories.Data, settings.directories.Cache, settings.directories.Cache + string(os.PathSeparator) + "tmp", settings.directories.Log, settings.databaseDir, "/var/run/casapps/casai"}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.MkdirAll(path, 0o755); err != nil {
			return fmt.Errorf("create system service path: %w", err)
		}
	}
	for path, mode := range map[string]os.FileMode{
		settings.directories.Config:                      0o700,
		settings.directories.Data:                        0o755,
		settings.directories.Cache:                       0o755,
		filepath.Join(settings.directories.Cache, "tmp"): 0o755,
		settings.directories.Log:                         0o755,
		settings.databaseDir:                             0o755,
		"/var/run/casapps/casai":                         0o755,
	} {
		if path == "" {
			continue
		}
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("set system service path mode: %w", err)
		}
	}
	if settings.directories.Backup != "" {
		if err := os.MkdirAll(settings.directories.Backup, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "WARN backup.directory_unavailable path=%q fallback=%q\n", settings.directories.Backup, filepath.Join(settings.directories.Data, "backup"))
		}
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return errors.New("system service account UID is invalid")
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return errors.New("system service account GID is invalid")
	}
	owned := []string{settings.directories.Config, settings.directories.Data, settings.directories.Cache, settings.directories.Log, settings.databaseDir}
	for _, path := range owned {
		if path == "" {
			continue
		}
		if err := chownSystemPath(path, uid, gid, settings.directories.Data); err != nil {
			return fmt.Errorf("set system service path ownership: %w", err)
		}
	}
	if settings.directories.Backup != "" {
		if err := os.Chown(settings.directories.Backup, uid, gid); err != nil {
			fmt.Fprintf(os.Stderr, "WARN backup.directory_chown_failed path=%q\n", settings.directories.Backup)
		}
	}
	if err := prepareSystemAuditPermissions(settings.directories.Log, stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log"), stringValueAtPath(settings.values, "logging.audit_log.group", ""), uid, gid); err != nil {
		return fmt.Errorf("prepare system audit permissions: %w", err)
	}
	if err := os.Chown("/var/run/casapps/casai", 0, 0); err != nil {
		return fmt.Errorf("protect system broker socket directory: %w", err)
	}
	return nil
}

func chownSystemPath(path string, uid, gid int, dataDir string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	return filepath.WalkDir(resolved, func(entryPath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entryPath != resolved && filepath.Clean(path) == filepath.Clean(dataDir) && filepath.Base(entryPath) == "broker" {
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
				return errors.New("root broker registry path has an invalid type")
			}
			return filepath.SkipDir
		}
		if err := os.Lchown(entryPath, uid, gid); err != nil {
			return err
		}
		return nil
	})
}

func configureUnixSystemWebChild(command *exec.Cmd, account *user.User) error {
	if command == nil || account == nil {
		return errors.New("system web child process identity is unavailable")
	}
	groupIDs, err := account.GroupIds()
	if err != nil {
		return errors.New("system web child supplementary groups are unavailable")
	}
	return configureUnixSystemWebChildIdentity(command, account.Uid, account.Gid, groupIDs)
}

func configureUnixSystemWebChildIdentity(command *exec.Cmd, uidText, gidText string, groupIDs []string) error {
	if command == nil {
		return errors.New("system web child process identity is unavailable")
	}
	uid, err := strconv.ParseUint(uidText, 10, 32)
	if err != nil || uid == 0 {
		return errors.New("system web child UID is invalid")
	}
	gid, err := strconv.ParseUint(gidText, 10, 32)
	if err != nil || gid == 0 {
		return errors.New("system web child GID is invalid")
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		value, parseErr := strconv.ParseUint(groupID, 10, 32)
		if parseErr != nil || value == 0 {
			return errors.New("system web child supplementary group is invalid")
		}
		groups = append(groups, uint32(value))
	}
	primaryPresent := false
	for _, value := range groups {
		if value == uint32(gid) {
			primaryPresent = true
			break
		}
	}
	if !primaryPresent {
		groups = append(groups, uint32(gid))
	}
	command.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}}
	return nil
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
