package server

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	modelprovider "github.com/casapps/casai/src/common/provider"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/backup"
	serverbanner "github.com/casapps/casai/src/server/banner"
	"github.com/casapps/casai/src/server/blocklist"
	servercache "github.com/casapps/casai/src/server/cache"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/geoip"
	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/logrotation"
	servermetrics "github.com/casapps/casai/src/server/metrics"
	serverscheduler "github.com/casapps/casai/src/server/scheduler"
	"github.com/casapps/casai/src/server/security"
	serverservice "github.com/casapps/casai/src/server/service"
	"github.com/casapps/casai/src/server/web"
	"github.com/casapps/casai/src/support"
)

type startupOverrides struct {
	configDir   string
	serverScope string
	mode        string
	address     string
	port        string
	basePath    string
	dataDir     string
	cacheDir    string
	logDir      string
	backupDir   string
	pidFile     string
	addressSet  bool
	portSet     bool
	basePathSet bool
	dataSet     bool
	cacheSet    bool
	logSet      bool
	backupSet   bool
	pidFileSet  bool
	modeSet     bool
	debug       bool
	debugSet    bool
	status      bool
	daemon      bool
}

//go:embed template/email/*.tmpl
var emailTemplateFiles embed.FS

// StartupOptions contains explicit command-line overrides for the server.
type StartupOptions struct {
	ConfigDir  string
	Mode       string
	Debug      bool
	DebugSet   bool
	Address    string
	Port       string
	DataDir    string
	CacheDir   string
	LogDir     string
	BackupDir  string
	PIDFile    string
	AddressSet bool
	PortSet    bool
	DataSet    bool
	CacheSet   bool
	LogSet     bool
	BackupSet  bool
	PIDFileSet bool
}

type systemWebChildRuntime struct {
	brokerClient         *instances.SystemWebChildRPCClient
	listeners            []net.Listener
	operatorTokenCreated bool
	remoteResetRequired  bool
}

type serverSettings struct {
	serverScope          string
	mode                 string
	debugEnabled         bool
	address              string
	ports                []int
	persist              bool
	rootHealthAlias      bool
	pidFile              string
	pidEnabled           bool
	directories          config.Directories
	databaseDir          string
	databaseDriver       string
	databaseURL          string
	databaseToken        string
	operatorToken        string
	operatorTokenCreated bool
	values               map[string]any
	sources              map[string]config.ConfigSource
	environmentOverrides map[string]any
	flagOverrides        map[string]any
	portSource           config.ConfigSource
	remoteResetRequired  bool
}

type commandError struct {
	code int
	err  error
}

func (err commandError) Error() string { return err.err.Error() }
func (err commandError) Unwrap() error { return err.err }

// ExitCode returns a requested server CLI exit status or the generic failure status.
func ExitCode(err error) int {
	var command commandError
	if errors.As(err, &command) {
		return command.code
	}
	return 1
}

// Run starts the foreground server using PART 5 listener precedence and
// persisted first-run port selection.
func Run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return RunContext(ctx, args)
}

// RunContext starts the foreground server and shuts it down when ctx is canceled.
func RunContext(ctx context.Context, args []string) error {
	if ctx == nil {
		return errors.New("server context is required")
	}
	for _, arg := range args {
		if arg == "--maintenance" {
			return RunMaintenance(args)
		}
	}
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			if _, err := fmt.Fprint(os.Stdout, startupHelpText(filepath.Base(os.Args[0]), startupHelpLanguage(args))); err != nil {
				return err
			}
			return nil
		}
	}
	overrides, err := parseStartupArgs(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if err := validateStartupCLIOverrides(overrides); err != nil {
		return commandError{code: 2, err: err}
	}
	if overrides.serverScope == "agent" {
		return commandError{code: 2, err: errors.New("agent server mode is unavailable for this project")}
	}
	if overrides.status && overrides.daemon {
		return commandError{code: 2, err: errors.New("--status and --daemon cannot be used together")}
	}
	if overrides.status {
		return commandError{code: 69, err: errors.New("status query requires the local server broker")}
	}
	if overrides.daemon {
		parent, err := daemonizeServer(args)
		if err != nil {
			return err
		}
		if parent {
			return nil
		}
	}
	return runWithOverridesContext(ctx, overrides)
}

func validateStartupCLIOverrides(overrides startupOverrides) error {
	if overrides.addressSet {
		if _, err := normalizeAddress(overrides.address); err != nil {
			return fmt.Errorf("invalid --address: %w", err)
		}
	}
	if overrides.portSet {
		if _, err := parsePorts(overrides.port); err != nil {
			return fmt.Errorf("invalid --port: %w", err)
		}
	}
	return nil
}

// StartupHelpText returns the server usage with the running binary's name.
func StartupHelpText(binaryName string) string {
	return startupHelpText(binaryName, "")
}

func startupHelpText(binaryName, language string) string {
	if binaryName == "" || binaryName == "." {
		binaryName = "casai"
	}
	locale, err := i18n.Load(language)
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	return fmt.Sprintf("%s: %s\n%s\n", locale.Text("cli.help.usage"), i18n.TranslateFormat(locale, "cli.help.server.options", map[string]string{"binary": binaryName}), locale.Text("cli.help.server.port_note"))
}

func startupHelpLanguage(args []string) string {
	code := ""
	for index, argument := range args {
		if argument == "--lang" && index+1 < len(args) {
			code = args[index+1]
		} else if strings.HasPrefix(argument, "--lang=") {
			code = strings.TrimPrefix(argument, "--lang=")
		}
	}
	if strings.TrimSpace(code) == "" || strings.EqualFold(strings.TrimSpace(code), "auto") {
		code = os.Getenv("LC_ALL")
		if strings.TrimSpace(code) == "" {
			code = os.Getenv("LANG")
		}
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if separator := strings.IndexAny(code, "_.@"); separator >= 0 {
		code = code[:separator]
	}
	return code
}

// RunSystemWebChildContext runs the system-mode web process with a private
// broker client and listeners inherited from the root broker parent.
func RunSystemWebChildContext(ctx context.Context, args []string, brokerClient *instances.SystemWebChildRPCClient, listeners []net.Listener, childState ...bool) error {
	if ctx == nil || brokerClient == nil || len(listeners) == 0 {
		return errors.New("system web child runtime is incomplete")
	}
	if err := verifySystemWebChildIdentity(); err != nil {
		return err
	}
	overrides, err := parseStartupArgs(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if overrides.serverScope != "system" {
		return commandError{code: 2, err: errors.New("internal web child requires system server mode")}
	}
	created := len(childState) > 0 && childState[0]
	remoteResetRequired := len(childState) > 1 && childState[1]
	return runWithRuntimeContext(ctx, overrides, &systemWebChildRuntime{brokerClient: brokerClient, listeners: listeners, operatorTokenCreated: created, remoteResetRequired: remoteResetRequired})
}

// RunWithOptions starts the server with the supplied command-line settings.
func RunWithOptions(options StartupOptions) error {
	return runWithOverridesContext(context.Background(), startupOverrides{
		configDir:  options.ConfigDir,
		address:    options.Address,
		port:       options.Port,
		dataDir:    options.DataDir,
		cacheDir:   options.CacheDir,
		logDir:     options.LogDir,
		backupDir:  options.BackupDir,
		pidFile:    options.PIDFile,
		mode:       options.Mode,
		modeSet:    options.Mode != "",
		debug:      options.Debug,
		debugSet:   options.DebugSet,
		addressSet: options.AddressSet,
		portSet:    options.PortSet,
		dataSet:    options.DataSet,
		cacheSet:   options.CacheSet,
		logSet:     options.LogSet,
		backupSet:  options.BackupSet,
		pidFileSet: options.PIDFileSet,
	})
}

func runWithOverridesContext(ctx context.Context, overrides startupOverrides) error {
	if overrides.serverScope == "system" {
		return runSystemWebParent(ctx, overrides)
	}
	return runWithRuntimeContext(ctx, overrides, nil)
}

func runWithRuntimeContext(ctx context.Context, overrides startupOverrides, systemChild *systemWebChildRuntime) error {
	startedElevated := platform.IsPrivileged() && systemChild == nil
	startedAt := time.Now().UTC()
	var generatedContactSecrets []string
	var contactSecretErr error
	serverContext, stopServer := context.WithCancel(ctx)
	defer stopServer()
	if overrides.serverScope == "" {
		overrides.serverScope = "user"
	}
	if overrides.serverScope == "agent" {
		return commandError{code: 2, err: errors.New("agent server mode is unavailable for this project")}
	}
	if overrides.serverScope == "system" && !platform.IsPrivileged() && systemChild == nil {
		return commandError{code: 77, err: errors.New("system server mode requires root or Administrator")}
	}
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir != "" {
		safePath, err := config.SafeDirPath(overrides.configDir)
		if err != nil {
			return fmt.Errorf("invalid configuration directory: %w", err)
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
			return fmt.Errorf("resolving configuration directory: %w", err)
		}
		overrides.configDir = directories.Config
	}
	instanceLock, err := acquireStartupInstanceLock(overrides.configDir)
	if err != nil {
		return fmt.Errorf("starting server: %w", err)
	}
	defer func() {
		if err := instanceLock.close(); err != nil {
			fmt.Fprintf(os.Stderr, "WARN could not release instance lock: %v\n", err)
		}
	}()
	if err := checkRuntimeEarlyServerPID(overrides, isAppContainer(), systemChild); err != nil {
		return err
	}
	if err := enforceStartupConfigPermissions(overrides.configDir, startupPermissionWarning); err != nil {
		return commandError{code: 78, err: fmt.Errorf("private path enforcement failed; fix the named path: %w", err)}
	}
	preflightSettings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return fmt.Errorf("checking template reset cutoff: %w", err)
	}
	preflightCacheConfig, err := cacheSettingsFrom(preflightSettings.values, overrides.configDir)
	if err != nil {
		return fmt.Errorf("checking template reset cache configuration: %w", err)
	}
	cutoffWarningLogged := false
	var reset bool
	var recordedVersion string
	remoteResetRequired := systemChild != nil && systemChild.remoteResetRequired
	if remoteResetRequired {
		fmt.Fprintln(os.Stderr, "ERROR required remote application reset could not complete; entering maintenance mode")
	}
	if systemChild == nil {
		reset, recordedVersion, err = prepareSpecVersionWithResetLock(overrides.configDir, preflightSettings.databaseDir, preflightSettings.databaseDriver, preflightSettings.databaseURL, preflightSettings.databaseToken, preflightCacheConfig, instanceLock.acquireExclusiveForReset, preflightSettings.directories)
		remoteResetRequired = errors.Is(err, errRemoteTemplateResetRequired)
		if err != nil {
			if !remoteResetRequired {
				return fmt.Errorf("template reset cutoff: %w", err)
			}
			fmt.Fprintln(os.Stderr, "ERROR required remote application reset could not complete; entering maintenance mode")
		}
	}
	if reset {
		fmt.Fprintf(os.Stderr, "WARN installation reset: recorded specification version %q is older than required %s\n", recordedVersion, requiredSpecVersion())
		cutoffWarningLogged = true
	} else if !AppReset && AppResetFloor == "" && recordedVersion != "" && !versionAtOrAboveCutoff(recordedVersion) {
		fmt.Fprintf(os.Stderr, "WARN installation specification version %q is older than required %s; no reset is configured\n", recordedVersion, requiredSpecVersion())
		cutoffWarningLogged = true
	}
	if overrides.serverScope == "user" {
		cliPaths, err := config.DefaultCLIPaths("casapps", "casai")
		if err != nil {
			return fmt.Errorf("resolving user CLI paths: %w", err)
		}
		_, _, _, err = prepareSystemUserToken(cliPaths, func() (string, error) {
			return auth.Generate(auth.KindSystem)
		})
		if err != nil {
			return fmt.Errorf("preparing system user token: %w", err)
		}
	}
	if !remoteResetRequired {
		if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, func(message string) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", message)
		}); err != nil {
			return fmt.Errorf("seeding first-run configuration: %w", err)
		}
		if err := config.EnsureBaseConfigFile(overrides.configDir); err != nil {
			return fmt.Errorf("creating base configuration: %w", err)
		}
		if err := ensureSpecVersion(overrides.configDir, nil); err != nil {
			return err
		}
		if err := config.EnsureEncryptionKey(overrides.configDir); err != nil {
			return fmt.Errorf("preparing at-rest encryption key: %w", err)
		}
		if err := config.MoveOperatorCredentialsToSecrets(overrides.configDir, startupPermissionWarning); err != nil {
			return fmt.Errorf("protecting configured credentials: %w", err)
		}
		generated, secretErr := config.EnsureContactWebhookSecrets(overrides.configDir)
		if secretErr != nil {
			contactSecretErr = errors.Join(contactSecretErr, secretErr)
			fmt.Fprintf(os.Stderr, "ERROR %v; starting in maintenance mode\n", secretErr)
		} else {
			generatedContactSecrets = append(generatedContactSecrets, generated...)
		}
	}
	var settings serverSettings
	if remoteResetRequired {
		settings, err = resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	} else {
		settings, err = resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	}
	if err != nil {
		return err
	}
	if !remoteResetRequired {
		resetCacheConfig, cacheConfigErr := cacheSettingsFrom(settings.values, overrides.configDir)
		if cacheConfigErr != nil {
			return fmt.Errorf("checking reset cache configuration: %w", cacheConfigErr)
		}
		resetAfterSeed := false
		var recordedAfterSeed string
		var cutoffErr error
		if systemChild == nil {
			resetAfterSeed, recordedAfterSeed, cutoffErr = prepareSpecVersionWithResetLock(overrides.configDir, settings.databaseDir, settings.databaseDriver, settings.databaseURL, settings.databaseToken, resetCacheConfig, instanceLock.acquireExclusiveForReset, settings.directories)
		}
		if errors.Is(cutoffErr, errRemoteTemplateResetRequired) {
			remoteResetRequired = true
			fmt.Fprintln(os.Stderr, "ERROR required remote application reset could not complete; entering maintenance mode")
		} else if cutoffErr != nil {
			return fmt.Errorf("template reset cutoff after first-run seed: %w", cutoffErr)
		} else if resetAfterSeed {
			fmt.Fprintf(os.Stderr, "WARN installation reset: recorded specification version %q is older than required %s\n", recordedAfterSeed, requiredSpecVersion())
			if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, startupPermissionWarning); err != nil {
				return fmt.Errorf("seeding reset configuration: %w", err)
			}
			if err := config.EnsureBaseConfigFile(overrides.configDir); err != nil {
				return fmt.Errorf("creating reset configuration: %w", err)
			}
			if err := ensureSpecVersion(overrides.configDir, nil); err != nil {
				return err
			}
			if err := config.EnsureEncryptionKey(overrides.configDir); err != nil {
				return fmt.Errorf("preparing reset at-rest encryption key: %w", err)
			}
			if err := config.MoveOperatorCredentialsToSecrets(overrides.configDir, startupPermissionWarning); err != nil {
				return fmt.Errorf("protecting reset configuration credentials: %w", err)
			}
			generated, secretErr := config.EnsureContactWebhookSecrets(overrides.configDir)
			if secretErr != nil {
				contactSecretErr = errors.Join(contactSecretErr, secretErr)
				fmt.Fprintf(os.Stderr, "ERROR %v; starting in maintenance mode\n", secretErr)
			} else {
				generatedContactSecrets = append(generatedContactSecrets, generated...)
			}
			settings, err = resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
			if err != nil {
				return err
			}
		} else if !cutoffWarningLogged && !AppReset && AppResetFloor == "" && recordedAfterSeed != "" && !versionAtOrAboveCutoff(recordedAfterSeed) {
			fmt.Fprintf(os.Stderr, "WARN installation specification version %q is older than required %s; no reset is configured\n", recordedAfterSeed, requiredSpecVersion())
		}
	}
	lokiURL := configuredLokiURL(settings.values)
	if err := ensureMetricsTokens(&settings); err != nil {
		return fmt.Errorf("preparing metrics service tokens: %w", err)
	}
	if err := prepareServerDirectories(settings); err != nil {
		return err
	}
	if err := cleanupClaimedUpdateNotices(filepath.Join(settings.directories.Data, "update")); err != nil {
		return fmt.Errorf("update notice cleanup: %w", err)
	}
	if systemChild == nil {
		cleanupPID, err := acquireServerPID(settings, settings.serverScope == "system", isAppContainer())
		if err != nil {
			return err
		}
		defer func() {
			if cleanupPID != nil {
				if err := cleanupPID(); err != nil {
					fmt.Fprintf(os.Stderr, "warning removing server PID file: %v\n", err)
				}
			}
		}()
	}
	if err := recoverInterruptedRestores(settings.directories.Cache); err != nil {
		return fmt.Errorf("restore recovery: %w", err)
	}
	updateBoot, err := recoverStagedUpdate(settings, startedElevated)
	if err != nil {
		notifyUpdateFailure(updateBoot, settings)
		return fmt.Errorf("update recovery: %w", err)
	}
	notifyUpdateFailure(updateBoot, settings)
	notifyUpdateInstalled(updateBoot, settings)
	stopUpdateWatchdog := startUpdateWatchdog(updateBoot)
	defer stopUpdateWatchdog()
	setOriginLearner(nil)
	setURLResolver(settings)
	invalidHostInput, unresolvedHost, cleanedDomains := hostnameInputWarnings(settings)
	for _, entry := range cleanedDomains {
		fmt.Fprintf(os.Stderr, "INFO hostname.domain_normalized entry=%s\n", entry)
	}
	if invalidHostInput {
		fmt.Fprintln(os.Stderr, "WARN hostname.input_invalid source=DOMAIN,HOSTNAME action=skip_invalid")
	}
	if unresolvedHost {
		fmt.Fprintln(os.Stderr, "WARN hostname.unresolved action=omit_absolute_urls")
	}
	configState, err := NewConfigState(config.ReloadEvent{Values: settings.values, Sources: settings.sources})
	if err != nil {
		return fmt.Errorf("initializing configuration state: %w", err)
	}
	if systemChild != nil && systemChild.operatorTokenCreated {
		settings.operatorTokenCreated = true
	}
	var listeners []net.Listener
	if systemChild != nil {
		if len(systemChild.listeners) != len(settings.ports) {
			return errors.New("inherited system listener count does not match configured ports")
		}
		scope, err := parseListenScope(settings.address)
		if err != nil {
			return err
		}
		for _, inherited := range systemChild.listeners {
			listeners = append(listeners, scopedListener{Listener: inherited, scope: scope})
		}
	} else if len(settings.ports) == 0 {
		listener, port, err := openRandomListener(settings.address)
		if err != nil {
			return err
		}
		listeners = []net.Listener{listener}
		settings.ports = []int{port}
	} else {
		listeners, err = openListeners(settings.address, settings.ports)
		if err != nil {
			return err
		}
	}
	setURLResolver(settings)
	defer closeListeners(listeners)
	if settings.persist {
		if err := saveSelectedPort(overrides.configDir, settings.ports[0], settings.portSource); err != nil {
			return fmt.Errorf("saving selected server port: %w", err)
		}
	}
	tlsSettings, err := readTLSSettingsForMode(overrides.configDir, settings.mode)
	if err != nil {
		return err
	}
	tlsConfig, err := tlsSettings.configForListeners(settings.ports)
	if err != nil {
		return err
	}
	auditName := stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log")
	if auditName == "" || !validUpdateAuditFilename(auditName) {
		auditName = "audit.log"
	}
	if settings.serverScope == "user" && strings.TrimSpace(stringValueAtPath(settings.values, "logging.audit_log.group", "")) != "" {
		fmt.Fprintln(os.Stderr, "WARN log.audit.group_ignored scope=user")
	}
	if settings.serverScope == "user" {
		if err := prepareUserAuditPermissions(settings.directories.Log, auditName); err != nil {
			return fmt.Errorf("prepare user audit permissions: %w", err)
		}
	}
	auditPath := filepath.Join(settings.directories.Log, auditName)
	auditRemote := &auditRemotePublisher{enabled: strings.TrimSpace(stringValueAtPath(settings.values, "metric.loki.url", "")) != "" || strings.TrimSpace(stringValueAtPath(settings.values, "logging.syslog.address", "")) != ""}
	if integrityErr := logrotation.VerifyAudit(auditPath); integrityErr != nil {
		if appendErr := logrotation.ReportAuditIntegrityFormat(auditPath, integrityErr, stringValueAtPath(settings.values, "logging.audit_log.format", "ocsf"), auditProductMetadata()); appendErr != nil {
			fmt.Fprintf(os.Stderr, "ERROR audit chain verification failed and could not be recorded: %v\n", appendErr)
		}
	}
	if err := appendGeneratedSecretAudit(auditPath, generatedContactSecrets, stringValueAtPath(settings.values, "logging.audit_log.format", "ocsf")); err != nil {
		return fmt.Errorf("recording generated contact webhook secrets: %w", err)
	}
	var store *database.Store
	var databaseErr error
	if remoteResetRequired {
		databaseErr = errRemoteTemplateResetRequired
	} else {
		store, databaseErr = database.OpenRecovering(context.Background(), databaseConfigForSettings(settings, "server"))
	}
	databaseErr = errors.Join(databaseErr, contactSecretErr)
	if store != nil {
		recordedVersion, _, stateErr := store.GetServerState(context.Background(), "spec_version")
		if stateErr == nil {
			stateErr = runMigrations(context.Background(), store, recordedVersion, migrationSteps)
		}
		if stateErr != nil {
			databaseErr = errors.Join(databaseErr, stateErr)
			fmt.Fprintln(os.Stderr, "ERROR database migrations could not be applied; starting in maintenance mode")
		} else if err := ensureSpecVersion(overrides.configDir, store); err != nil {
			databaseErr = errors.Join(databaseErr, err)
			fmt.Fprintln(os.Stderr, "ERROR specification version could not be recorded; starting in maintenance mode")
		}
		store.SetAuditSink(func(entry database.AuditEntry) (string, error) {
			values := configState.Snapshot().Values
			return appendDatabaseAudit(auditPath, entry, configuredSecretValues(values), auditRemote, auditOutputOptionsFor(values))
		})
		defer func() {
			if err := store.Close(); err != nil {
				_, _ = fmt.Fprintf(os.Stderr, "warning closing server database: %v\n", err)
			}
		}()
	}
	if databaseErr != nil && contactSecretErr == nil && store != nil && store.MirrorState() == "degraded" {
		databaseErr = nil
	}
	var userStore *database.Store
	if databaseErr != nil {
		fmt.Fprintln(os.Stderr, "ERROR server database unavailable; starting in maintenance mode")
	}
	if store != nil {
		if databaseErr == nil {
			if err := store.InitializeAppSecrets(context.Background()); err != nil {
				databaseErr = fmt.Errorf("initialize application secrets: %w", err)
				fmt.Fprintln(os.Stderr, "ERROR server secret storage unavailable; starting in maintenance mode")
			} else if err := store.CleanupExpiredIPBlocks(context.Background(), time.Now().UTC()); err != nil {
				databaseErr = fmt.Errorf("cleanup expired IP blocks: %w", err)
				fmt.Fprintln(os.Stderr, "ERROR expired IP block cleanup unavailable; starting in maintenance mode")
			} else if err := store.ReleaseAllowlistedIPBlocks(context.Background(), geoip.PolicyFromValues(settings.values).Allowlist); err != nil {
				databaseErr = fmt.Errorf("release allowlisted IP blocks: %w", err)
				fmt.Fprintln(os.Stderr, "ERROR allowlist IP block cleanup unavailable; starting in maintenance mode")
			}
			configureOriginLearner(store, settings)
		}
	}
	if settings.serverScope == "system" {
		userStore, err = database.OpenUserStoreRecovering(context.Background(), databaseConfigForSettings(settings, "user"))
		if err != nil {
			databaseErr = errors.Join(databaseErr, fmt.Errorf("open system user database: %w", err))
			fmt.Fprintln(os.Stderr, "ERROR system user database unavailable; starting in maintenance mode")
		}
		if userStore != nil {
			userStore.SetAuditSink(func(entry database.AuditEntry) (string, error) {
				values := configState.Snapshot().Values
				return appendDatabaseAudit(auditPath, entry, configuredSecretValues(values), auditRemote, auditOutputOptionsFor(values))
			})
			defer func() {
				if err := userStore.Close(); err != nil {
					_, _ = fmt.Fprintf(os.Stderr, "warning closing system user database: %v\n", err)
				}
			}()
		}
	}
	maintenance, maintenanceErr := newMaintenanceRecovery(settings.directories.Data, filepath.Join(settings.directories.Log, auditName), func() string {
		return stringValueAtPath(configState.Snapshot().Values, "logging.audit_log.format", "ocsf")
	})
	if maintenanceErr != nil {
		fmt.Fprintln(os.Stderr, "ERROR maintenance state could not be loaded; database writes remain gated")
		maintenance = &maintenanceRecovery{statePath: filepath.Join(settings.directories.Data, "maintenance-state.json"), auditPath: filepath.Join(settings.directories.Log, auditName), active: true, record: maintenanceRecord{Reason: "database_connection", Since: startedAt.UTC().Format(time.RFC3339), Phase: "open"}}
	}
	currentMaintenanceValues := func() map[string]any { return configState.Snapshot().Values }
	smtpRuntime := servercontact.NewSMTPRuntime()
	smtpHost, smtpPort, smtpAvailable := probeSMTPRuntime(context.Background(), smtpRuntime, currentMaintenanceValues())
	if smtpAvailable && strings.TrimSpace(stringValueAtPath(currentMaintenanceValues(), "notify.email.smtp.host", "")) == "" {
		fmt.Fprintf(os.Stderr, "INFO smtp.autodetected host=%s port=%s\n", smtpHost, smtpPort)
	} else if !smtpAvailable && strings.TrimSpace(stringValueAtPath(currentMaintenanceValues(), "notify.email.smtp.host", "")) != "" {
		fmt.Fprintln(os.Stderr, "WARN smtp.configured_unavailable action=email_disabled")
	}
	if smtpAvailable {
		logSMTPVerificationPolicy(slog.New(slog.NewTextHandler(os.Stderr, nil)), currentMaintenanceValues())
	}
	maintenanceNotifier := servercontact.NewAdminNotifier(currentMaintenanceValues, smtpRuntime)
	maintenanceNotify := func(ctx context.Context, event string) error {
		values := currentMaintenanceValues()
		if !maintenanceNoticeEnabled(values, event) {
			return nil
		}
		recipient := stringValueAtPath(values, "contact.admin.email", "")
		fqdn := resolvedFQDN()
		if fqdn == "" {
			_, fqdn, _ = GetURLVars(nil)
		}
		if strings.TrimSpace(recipient) == "" || !smtpRuntime.SMTPAvailability(values) || fqdn == "" {
			return nil
		}
		language := stringValueAtPath(values, "i18n.default_language", "en")
		locale, localeErr := i18n.Load(language)
		if localeErr != nil {
			locale, _ = i18n.Load("en")
		}
		templateName := event
		subjectKey := "email.maintenance_entered.subject"
		bodyKey := "email.maintenance_entered.body"
		switch event {
		case "maintenance_recovered":
			subjectKey = "email.maintenance_recovered.subject"
			bodyKey = "email.maintenance_recovered.body"
		case "self_healing_exhausted":
			templateName = "self_healing_exhausted"
			subjectKey = "email.self_healing_exhausted.subject"
			bodyKey = "email.self_healing_exhausted.body"
		}
		appName := stringValueAtPath(values, "branding.title", "casai")
		appURL, _ := BuildStartupURL("/server")
		healthURL, _ := BuildStartupURL("/server/healthz")
		now := time.Now().UTC()
		variables := map[string]string{
			"app_name": appName, "app_url": appURL, "health_url": healthURL, "fqdn": fqdn, "timestamp": formatOperatorEmailTimestamp(values, now),
			"year": strconv.Itoa(now.Year()), "notification_reply_to": stringValueAtPath(values, "notify.email.reply_to", ""),
			"attempts": "0", "reason": "database_connection", "cause": "self_healing", "since": formatOperatorEmailTimestamp(values, now),
			"recovered_at": formatOperatorEmailTimestamp(values, now), "status": "healthy",
			"maintenance_message": locale.Text("health.maintenance.message.database_connection"),
			"since_label":         locale.Text("health.maintenance.since"), "recovery_state": locale.Text("health.self_healing.exhausted"),
		}
		if maintenance != nil {
			record := maintenance.Snapshot()
			variables["since"] = record.Since
			if sinceTime, parseErr := time.Parse(time.RFC3339, record.Since); parseErr == nil {
				variables["since"] = formatOperatorEmailTimestamp(values, sinceTime)
			}
			variables["attempts"] = strconv.Itoa(record.Attempts)
			variables["cause"], variables["status"] = maintenanceRecoveryDisplayValues(locale, record.Cause, variables["status"])
		}
		localizedVariables := map[string]string{
			"app": appName, "host": fqdn, "time": formatOperatorEmailTimestamp(values, now), "reason": "database_connection",
			"since": variables["since"], "health_url": healthURL, "cause": variables["cause"],
			"recovered_at": variables["recovered_at"], "status": variables["status"], "attempts": variables["attempts"], "url": appURL,
		}
		subject := i18n.TranslateFormat(locale, subjectKey, map[string]string{"app": appName})
		body := i18n.TranslateFormat(locale, bodyKey, localizedVariables)
		renderedSubject, renderedBody, renderErr := renderBackupEmailTemplate(settings.directories.Config, templateName, subject, body, variables)
		if renderErr != nil {
			return renderErr
		}
		noticeContext, cancelNotice := context.WithTimeout(ctx, 15*time.Second)
		defer cancelNotice()
		webhookEvent, ok := maintenanceWebhookEvent(event)
		if !ok {
			return fmt.Errorf("maintenance notice event %q has no webhook event", event)
		}
		return maintenanceNotifier.SendAdminEvent(noticeContext, webhookEvent, renderedSubject, renderedBody)
	}
	canSendMaintenanceNotice := func(event string) bool {
		values := currentMaintenanceValues()
		if !maintenanceNoticeEnabled(values, event) {
			return false
		}
		fqdn := resolvedFQDN()
		if fqdn == "" {
			_, fqdn, _ = GetURLVars(nil)
		}
		return strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) != "" && smtpRuntime.SMTPAvailability(values) && fqdn != ""
	}
	enterMaintenance := func(writeErr error) {
		if maintenance == nil {
			return
		}
		created, stateErr := maintenance.Enter("database_connection")
		if stateErr != nil {
			fmt.Fprintln(os.Stderr, "ERROR could not persist maintenance state")
		}
		if created {
			fmt.Fprintln(os.Stderr, "ERROR server entered maintenance mode; database writes are unavailable")
			if stateErr == nil && canSendMaintenanceNotice("maintenance_entered") {
				go func() {
					if err := maintenanceNotify(context.Background(), "maintenance_entered"); err != nil {
						fmt.Fprintln(os.Stderr, "WARN maintenance notification could not be sent")
					}
				}()
			}
		}
		_ = writeErr
	}
	if store != nil {
		store.SetWriteFailureHandler(enterMaintenance)
	}
	if userStore != nil {
		userStore.SetWriteFailureHandler(enterMaintenance)
	}
	if maintenance != nil && (databaseErr != nil || maintenance.Active()) {
		enterMaintenance(nil)
	}
	if maintenance != nil && maintenance.Active() && databaseErr == nil {
		if err := maintenance.Recover(context.Background(), "operator_restart", canSendMaintenanceNotice("maintenance_recovered"), func(ctx context.Context) error {
			return maintenanceNotify(ctx, "maintenance_recovered")
		}); err != nil {
			if maintenance.Active() {
				fmt.Fprintln(os.Stderr, "ERROR maintenance recovery could not be completed")
			} else {
				fmt.Fprintln(os.Stderr, "WARN maintenance recovery notification could not be sent")
			}
		}
	}
	setURLResolver(settings)
	cacheSettings, cacheSettingsErr := cacheSettingsFrom(settings.values, overrides.configDir)
	var cacheStore servercache.Store
	var cacheExternal bool
	cacheOpenErr := cacheSettingsErr
	if cacheSettingsErr != nil {
		fmt.Fprintln(os.Stderr, "WARN cache.configuration_unavailable action=use_memory_fallback")
		cacheStore = servercache.NewMemory(stringValueAtPath(settings.values, "db.cache.key_prefix", "casai:"), 10000, time.Hour)
		cacheExternal = configuredExternalCache(settings.values)
	} else {
		cacheStore, cacheExternal, cacheOpenErr = openConfiguredCache(cacheSettings)
	}
	defer func() {
		if err := cacheStore.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "WARN cache.close_failed")
		}
	}()
	if store != nil {
		config.SetDNSCredentialChangeHook(func() error {
			return store.ClearDNSValidatedAt(context.Background())
		})
		defer config.SetDNSCredentialChangeHook(nil)
		fingerprint := config.DNSCredentialFingerprint(tlsSettings.letsEncrypt.dnsProvider, tlsSettings.letsEncrypt.dnsCreds)
		if err := store.UpdateDNSCredentialFingerprint(context.Background(), fingerprint); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR could not update DNS credential validation state")
		}
	}
	if tlsSettings.acme != nil {
		if store != nil {
			tlsSettings.acme.onAttemptState = func(ctx context.Context, attemptedAt time.Time, errorCode *string) error {
				return store.SetACMERenewalState(ctx, attemptedAt, errorCode)
			}
			tlsSettings.acme.onDNSIssued = func(validatedAt time.Time) error {
				return store.SetDNSValidatedAt(context.Background(), validatedAt)
			}
		}
	}
	authenticator := auth.NewAuthenticator(settings.operatorToken, databaseTokenStore{store: store, driver: settings.databaseDriver},
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "prometheus", Scope: auth.ScopeRead, Raw: stringValueAtPath(settings.values, "metric.prometheus.token", "")},
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "grafana", Scope: auth.ScopeRead, Raw: stringValueAtPath(settings.values, "metric.grafana.token", "")},
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "loki", Scope: auth.ScopeRead, Raw: stringValueAtPath(settings.values, "metric.loki.status_token", "")},
	)
	var rateCache servercache.Store
	if cacheExternal {
		rateCache = cacheStore
	}
	rateLimiter := security.NewRateLimiter(store, rateCache)
	securityNotifier := servercontact.NewAdminNotifier(func() map[string]any { return configState.Snapshot().Values }, smtpRuntime)
	rateLimiter.SetSecurityAlert(func(ctx context.Context, event, ip, details string) {
		values := configState.Snapshot().Values
		if !securityAlertEmailEnabled(values, event) {
			return
		}
		if err := sendSecurityAlertEmail(ctx, securityNotifier, settings.directories.Config, values, event, ip, details); err != nil {
			slog.Warn("security_alert.delivery_failed")
		}
	})
	var taskScheduler *serverscheduler.Scheduler
	pageOptions := pageOptionsFor(settings)
	pageOptions.DebugEndpointFor = func(request *http.Request, name string) (any, bool) {
		return runtimeDebugEndpointData(request, name, configState.Snapshot().Values, cacheStore, cacheSettings.Type, store, userStore, taskScheduler)
	}
	pageOptions.DatabaseSyncing = func() bool {
		return store != nil && store.MirrorSyncing() || userStore != nil && userStore.MirrorSyncing()
	}
	var announcementConfigMu sync.Mutex
	var announcementConfigKey string
	var announcementConfig []web.SiteAnnouncement
	pageOptions.AnnouncementsFor = func() []web.SiteAnnouncement {
		values := configState.Snapshot().Values
		messageValue := valueAtPath(values, "announcements.messages")
		enabled := len(configuredSiteAnnouncements(messageValue)) > 0
		encoded, err := json.Marshal(struct {
			Enabled  bool `json:"enabled"`
			Messages any  `json:"messages"`
		}{Enabled: enabled, Messages: messageValue})
		if err != nil {
			return nil
		}
		announcementConfigMu.Lock()
		defer announcementConfigMu.Unlock()
		if string(encoded) != announcementConfigKey {
			announcementConfigKey = string(encoded)
			announcementConfig = nil
			if enabled {
				announcementConfig = configuredSiteAnnouncements(messageValue)
			}
		}
		return append([]web.SiteAnnouncement(nil), announcementConfig...)
	}
	pageOptions.RobotsFor = func() ([]string, []string) {
		values := configState.Snapshot().Values
		return configuredStringList(valueAtPath(values, "web.robots.allow"), []string{"/", "/api"}), configuredStringList(valueAtPath(values, "web.robots.deny"), nil)
	}
	pageOptions.SitemapMaxURLsFor = func() int {
		value := integerValueAtPath(configState.Snapshot().Values, "seo.sitemap.max_urls", 50000)
		if value < 1 || value > 50000 {
			return 50000
		}
		return value
	}
	pageOptions.FeedTitleFor = func() string {
		return stringValueAtPath(configState.Snapshot().Values, "seo.feed.title", "")
	}
	pageOptions.CORSPolicyFor = func(*http.Request) string {
		return stringValueAtPath(configState.Snapshot().Values, "web.cors", "*")
	}
	pageOptions.CSRFSecureFor = func(request *http.Request) bool {
		return csrfCookieSecureFromSettings(request, valueAtPath(configState.Snapshot().Values, "web.csrf.secure"))
	}
	pageOptions.CSRFSecretFor = func() ([]byte, error) {
		if store == nil {
			return nil, errors.New("application secrets are unavailable")
		}
		secret, _, found, err := store.GetAppSecretBytes(context.Background(), "csrf_token_secret")
		if err != nil {
			return nil, err
		}
		if !found || len(secret) != 32 {
			return nil, web.ErrCSRFSecret
		}
		return secret, nil
	}
	pageOptions.PrivacyFor = func(_ *http.Request, _ string) web.PrivacyPageData {
		return privacyPageDataFromValues(configState.Snapshot().Values)
	}
	pageOptions.ContactEnabled = boolValueAtPath(settings.values, "page.contact.enabled", true)
	pageOptions.ContactEnabledFor = func() bool {
		return boolValueAtPath(configState.Snapshot().Values, "page.contact.enabled", true)
	}
	if systemChild != nil {
		systemSessions, err := web.NewSystemSessions(web.SystemSessionOptions{
			Store: databaseSystemSessionStore{
				store: userStore, driver: settings.databaseDriver,
				config: databaseConfigForSettings(settings, "user"),
			},
			Resolver:     brokerSystemSessionResolver{client: systemChild.brokerClient},
			OnFlushError: func(error) { slog.Warn("system_session.activity_flush_failed") },
			AuthenticationResult: func(method, status string) {
				if pageOptions.AuthenticationResult != nil {
					pageOptions.AuthenticationResult(method, status)
				}
			},
			AuthenticationAttempt: func(request *http.Request, failed bool, prefixHash string) (bool, int) {
				if pageOptions.AuthenticationAttempt == nil {
					return false, 0
				}
				if prefixHash != "" && failed {
					return rateLimiter.AuthenticationAttemptWithPrefixHash(request, true, configuredRateLimits(configState.Snapshot().Values), prefixHash)
				}
				return pageOptions.AuthenticationAttempt(request, failed)
			},
			CSRFSecretFor: pageOptions.CSRFSecretFor,
			CSRFSecureFor: pageOptions.CSRFSecureFor,
			OnCSRFFailure: func(request *http.Request) {
				if pageOptions.ReportLog != nil {
					pageOptions.ReportLog("security.csrf_failure", "ip", remoteClientIP(request), "endpoint", request.URL.Path, "reason", "missing_or_invalid_token")
				}
			},
			ClearSiteDataOnTokenRevocation: func() bool {
				return boolValueAtPath(configState.Snapshot().Values, "web.headers.clear_site_data_on_token_revocation", true)
			},
			ClearSiteDataExecutionContexts: func() bool {
				return boolValueAtPath(configState.Snapshot().Values, "web.headers.clear_site_data_execution_contexts", false)
			},
		})
		if err != nil {
			return fmt.Errorf("initialize system-user sessions: %w", err)
		}
		pageOptions.AuthLoginSubmit = systemSessions.LoginHandler()
		pageOptions.AuthLogoutSubmit = systemSessions.LogoutHandler()
		pageOptions.IsAuthenticated = systemSessions.IsAuthenticated
		pageOptions.AuthFor = systemSessions.PageData
		pageOptions.AgentIdentityFor = func(request *http.Request) (web.AgentIdentity, bool) {
			identity, ok := systemSessions.Identity(request)
			return web.AgentIdentity(identity), ok
		}
		pageOptions.UserPreferencesFor = func(request *http.Request) (map[string]string, bool) {
			identity, ok := pageOptions.AgentIdentityFor(request)
			if !ok {
				return nil, false
			}
			result, err := systemChild.brokerClient.RelayRequest(request.Context(), identity.RelayID, "preferences.get", json.RawMessage(`{}`))
			if err != nil {
				return nil, false
			}
			var values map[string]string
			if json.Unmarshal(result, &values) != nil {
				return nil, false
			}
			return values, true
		}
		pageOptions.SaveUserPreferencesFor = func(request *http.Request, values map[string]string) error {
			identity, ok := pageOptions.AgentIdentityFor(request)
			if !ok {
				return errors.New("signed-in preference relay is unavailable")
			}
			params, err := json.Marshal(map[string]any{"values": values})
			if err != nil {
				return err
			}
			_, err = systemChild.brokerClient.RelayRequest(request.Context(), identity.RelayID, "preferences.set", params)
			return err
		}
		pageOptions.AgentService = web.NewAgentService(nil, pageOptions.AgentIdentityFor, systemChild.brokerClient.RelayRequest)
		pageOptions.AgentService.SetProviderFor(func() web.AgentToolCallingProvider {
			return adaptServerAgentProvider(serverAgentProvider(configState.Snapshot().Values))
		})
		go func(service *web.AgentService) {
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-serverContext.Done():
					return
				case <-ticker.C:
					service.SweepExpired()
				}
			}
		}(pageOptions.AgentService)
		instanceBackend, err := NewSystemInstanceActionBackend(systemChild.brokerClient)
		if err != nil {
			return fmt.Errorf("initialize system instance actions: %w", err)
		}
		pageOptions.AuthFor = func(request *http.Request, language string) web.AuthPageData {
			data := systemSessions.PageData(request, language)
			identity, authenticated := systemSessions.Identity(request)
			if !authenticated {
				return data
			}
			data.AttachURL = "/server/instances/attach"
			data.CreateURL = "/server/instances/create"
			data.CloseURL = "/server/instances/close"
			instances, listErr := instanceBackend.ListInstances(request.Context(), identity)
			if listErr != nil {
				return data
			}
			data.Instances = instances
			selected := strings.TrimSpace(request.URL.Query().Get("instance"))
			if selected == "" {
				if cookie, cookieErr := request.Cookie(web.CurrentInstanceCookieName); cookieErr == nil {
					selected = strings.TrimSpace(cookie.Value)
				}
			}
			for _, instance := range instances {
				if instance.ID != selected || instance.Stale {
					continue
				}
				data.CurrentInstanceID = instance.ID
				data.CurrentInstance = instance.Title
				if data.CurrentInstance == "" {
					data.CurrentInstance = instance.ID
				}
				encoded := url.QueryEscape(instance.ID)
				data.StreamURL = "/server/instances/stream?instance=" + encoded
				data.InputURL = "/server/instances/input"
				data.ResizeURL = "/server/instances/resize"
				data.RefreshURL = "/?instance=" + encoded
				break
			}
			return data
		}
		pageOptions.InstanceAction = web.NewInstanceActionHandlerWithCSRF(instanceBackend, systemSessions.Identity, pageOptions.CSRFSecretFor, func(request *http.Request) {
			if pageOptions.ReportLog != nil {
				pageOptions.ReportLog("security.csrf_failure", "ip", remoteClientIP(request), "endpoint", request.URL.Path, "reason", "missing_or_invalid_token")
			}
		})
		flushContext, stopFlushing := context.WithCancel(serverContext)
		flushDone := make(chan error, 1)
		go func() { flushDone <- systemSessions.RunActivityFlusher(flushContext) }()
		defer func() {
			stopFlushing()
			if err := <-flushDone; err != nil {
				slog.Warn("system_session.activity_shutdown_flush_failed")
			}
		}()
		if userStore == nil {
			slog.Warn("system_user_database.unavailable", "action", "serve_maintenance_mode_and_retry")
		}
		mirrorStore := databaseSystemTokenMirrorStore{
			store:  userStore,
			driver: settings.databaseDriver,
			config: databaseConfigForSettings(settings, "user"),
		}
		mirror := &web.TokenMirror{Broker: systemChild.brokerClient, Store: mirrorStore}
		go func() {
			if err := mirror.Run(serverContext); err != nil && !errors.Is(err, context.Canceled) {
				slog.Warn("system_token_mirror.stopped", "error", err)
			}
		}()
	}
	var databaseStats func() (int, int)
	if store != nil || userStore != nil {
		databaseStats = func() (int, int) {
			open, inUse := 0, 0
			if store != nil {
				storeOpen, storeInUse := store.ConnectionStats()
				open += storeOpen
				inUse += storeInUse
			}
			if userStore != nil {
				userOpen, userInUse := userStore.ConnectionStats()
				open += userOpen
				inUse += userInUse
			}
			return open, inUse
		}
	}
	var activeSessions func() (int, error)
	if userStore != nil {
		activeSessions = func() (int, error) {
			ctx, cancel := context.WithTimeout(serverContext, 2*time.Second)
			defer cancel()
			return userStore.CountActiveSystemSessions(ctx, time.Now().UTC())
		}
	}
	businessCounts := func() (int64, int64, int64, error) {
		ctx, cancel := context.WithTimeout(serverContext, 2*time.Second)
		defer cancel()
		var users, active, tokens int64
		if userStore != nil {
			var err error
			users, err = userStore.CountSystemUsers(ctx)
			if err != nil {
				return 0, 0, 0, err
			}
			active, err = userStore.CountRecentlyActiveSystemUsers(ctx, time.Now().UTC())
			if err != nil {
				return 0, 0, 0, err
			}
		}
		if store != nil {
			var err error
			tokens, err = store.CountActiveAPITokens(ctx, time.Now().UTC())
			if err != nil {
				return 0, 0, 0, err
			}
		}
		return users, active, tokens, nil
	}
	metricsRuntime := servermetrics.New(servermetrics.Options{Version: support.Version, Commit: support.CommitID, BuildDate: support.BuildDate, IncludeSystem: boolValueAtPath(settings.values, "metric.include_system", true), IncludeRuntime: boolValueAtPath(settings.values, "metric.include_runtime", true), DataDirectory: settings.directories.Data, DatabaseStats: databaseStats, ActiveSessions: activeSessions, BusinessCounts: businessCounts})
	metricsRuntime.SetClientIPResolver(func(request *http.Request) string { return geoip.ClientAddress(request).String() })
	syslogEnabled := strings.TrimSpace(stringValueAtPath(settings.values, "logging.syslog.address", "")) != ""
	var syslogSink *servermetrics.SyslogSink
	if syslogEnabled {
		transport := stringValueAtPath(settings.values, "logging.syslog.transport", "udp")
		var tlsConfig *tls.Config
		if transport == "tls" {
			var tlsErr error
			tlsConfig, tlsErr = configuredSyslogTLS(settings.directories.Config, settings.values)
			if tlsErr != nil {
				return fmt.Errorf("configuring syslog TLS: %w", tlsErr)
			}
		}
		var lastDropWarning atomic.Int64
		var sinkErr error
		syslogSink, sinkErr = servermetrics.NewSyslogSink(servermetrics.SyslogSinkConfig{
			Address: stringValueAtPath(settings.values, "logging.syslog.address", ""), Transport: transport,
			AppName: "casai", Facility: stringValueAtPath(settings.values, "logging.syslog.facility", "user"),
			ForwardDebug: boolValueAtPath(settings.values, "logging.syslog.debug", false), Secrets: configuredSecretValues(settings.values), TLSConfig: tlsConfig,
			OnDrop: func() {
				metricsRuntime.RecordRemoteLogDropped("syslog")
				now := time.Now().Unix()
				previous := lastDropWarning.Load()
				if now-previous >= 60 && lastDropWarning.CompareAndSwap(previous, now) {
					fmt.Fprintln(os.Stderr, "WARN log.syslog.queue_full dropped_events=true")
				}
			},
		})
		if sinkErr != nil {
			return fmt.Errorf("configuring remote syslog: %w", sinkErr)
		}
		defer func() {
			closeContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := syslogSink.Close(closeContext); err != nil {
				fmt.Fprintln(os.Stderr, "WARN log.syslog.shutdown_flush_failed")
			}
		}()
	}
	lokiEnabled := strings.TrimSpace(stringValueAtPath(settings.values, "metric.loki.url", "")) != ""
	var lastLokiDropWarning atomic.Int64
	lokiSink, lokiErr := servermetrics.NewLokiSink(servermetrics.LokiSinkConfig{
		URL:          lokiURL,
		BearerToken:  stringValueAtPath(settings.values, "metric.loki.push_token", ""),
		Username:     stringValueAtPath(settings.values, "metric.loki.user", ""),
		Password:     stringValueAtPath(settings.values, "metric.loki.password", ""),
		Tenant:       stringValueAtPath(settings.values, "metric.loki.tenant", ""),
		Environment:  stringValueAtPath(settings.values, "metric.loki.environment", ""),
		ForwardDebug: boolValueAtPath(settings.values, "metric.loki.debug", false),
		Secrets:      configuredSecretValues(settings.values),
		OnStatus:     metricsRuntime.SetLokiStatus,
		OnDrop: func() {
			metricsRuntime.RecordLokiDropped()
			now := time.Now().Unix()
			previous := lastLokiDropWarning.Load()
			if now-previous >= 60 && lastLokiDropWarning.CompareAndSwap(previous, now) {
				fmt.Fprintln(os.Stderr, "WARN metrics.loki.queue_full dropped_events=true")
			}
		},
	})
	if lokiErr != nil {
		return fmt.Errorf("configuring Loki log delivery: %w", lokiErr)
	}
	auditRemote.SetSinks(lokiSink, syslogSink)
	defer func() {
		closeContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := lokiSink.Close(closeContext); err != nil {
			fmt.Fprintln(os.Stderr, "WARN metrics.loki.shutdown_flush_failed")
		}
	}()
	if err := os.MkdirAll(settings.directories.Log, 0o700); err != nil {
		return fmt.Errorf("creating log directory: %w", err)
	}
	serverLogPath := configuredLogFile(settings.directories.Log, settings.values, "logging.server_log.file", "server.log")
	if err := ensureServerDirectory(filepath.Dir(serverLogPath), 0o700); err != nil {
		return fmt.Errorf("prepare server log directory: %w", err)
	}
	serverLogFile, err := os.OpenFile(serverLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening server log: %w", err)
	}
	if err := serverLogFile.Chmod(0o600); err != nil {
		_ = serverLogFile.Close()
		return fmt.Errorf("securing server log: %w", err)
	}
	defer func() {
		if err := serverLogFile.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "WARN server.log.close_failed")
		}
	}()
	logLevel := strings.ToLower(strings.TrimSpace(stringValueAtPath(settings.values, "logging.level", "")))
	if logLevel == "" {
		logLevel = "info"
		if settings.mode == "debug" || settings.debugEnabled {
			logLevel = "debug"
		}
	}
	debugLogging := logLevel == "debug" && settings.debugEnabled
	if logLevel == "debug" && !settings.debugEnabled {
		logLevel = "info"
	}
	errorLogPath := configuredLogFile(settings.directories.Log, settings.values, "logging.error_log.file", "error.log")
	if err := ensureServerDirectory(filepath.Dir(errorLogPath), 0o700); err != nil {
		return fmt.Errorf("prepare error log directory: %w", err)
	}
	errorLogFile, err := os.OpenFile(errorLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening error log: %w", err)
	}
	if err := errorLogFile.Chmod(0o600); err != nil {
		_ = errorLogFile.Close()
		return fmt.Errorf("securing error log: %w", err)
	}
	defer func() {
		if err := errorLogFile.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "WARN error.log.close_failed")
		}
	}()
	var debugLogFile *os.File
	if debugLogging {
		debugLogPath := configuredLogFile(settings.directories.Log, settings.values, "logging.debug_log.file", "debug.log")
		if err := ensureServerDirectory(filepath.Dir(debugLogPath), 0o700); err != nil {
			return fmt.Errorf("prepare debug log directory: %w", err)
		}
		debugLogFile, err = os.OpenFile(debugLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("opening debug log: %w", err)
		}
		if err := debugLogFile.Chmod(0o600); err != nil {
			_ = debugLogFile.Close()
			return fmt.Errorf("securing debug log: %w", err)
		}
		defer func() {
			if err := debugLogFile.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "WARN debug.log.close_failed")
			}
		}()
	}
	var loggerLevel slog.LevelVar
	loggerLevel.Set(serverLogLevel(logLevel))
	logger := support.NewServerLoggerWithLevelVar(&loggerLevel, serverLogFile, "text", errorLogFile, "nginx", debugLogFile)
	accessLogPath := configuredLogFile(settings.directories.Log, settings.values, "logging.access_log.file", "access.log")
	if err := ensureServerDirectory(filepath.Dir(accessLogPath), 0o700); err != nil {
		return fmt.Errorf("prepare access log directory: %w", err)
	}
	accessLogFile, err := os.OpenFile(accessLogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening access log: %w", err)
	}
	if err := accessLogFile.Chmod(0o600); err != nil {
		_ = accessLogFile.Close()
		return fmt.Errorf("securing access log: %w", err)
	}
	defer func() {
		if err := accessLogFile.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "WARN access.log.close_failed")
		}
	}()
	accessFormat := stringValueAtPath(settings.values, "logging.access_log.format", "apache")
	accessCustom := stringValueAtPath(settings.values, "logging.access_log.pattern", "")
	if accessFormat == "custom" && (accessCustom == "" || !validAccessCustomFormat(accessCustom)) {
		fmt.Fprintln(os.Stderr, "WARN log.access.custom_invalid using=apache")
		accessFormat = "apache"
	}
	accessSecrets := configuredSecretValues(settings.values)
	var accessLogMu sync.Mutex
	var accessWriteWarning sync.Once
	metricsRuntime.SetAccessLogger(func(event servermetrics.AccessEvent) {
		event.RemoteIP = redactConfiguredText(event.RemoteIP, accessSecrets)
		event.Path = redactConfiguredText(event.Path, accessSecrets)
		event.Query = redactConfiguredText(event.Query, accessSecrets)
		event.UserAgent = redactConfiguredText(event.UserAgent, accessSecrets)
		event.RequestID = redactConfiguredText(event.RequestID, accessSecrets)
		line := formatAccessLog(event, accessFormat, accessCustom)
		accessLogMu.Lock()
		_, writeErr := accessLogFile.WriteString(line + "\n")
		accessLogMu.Unlock()
		if writeErr != nil {
			accessWriteWarning.Do(func() { slog.Warn("access.log.write_failed") })
		}
		level := "info"
		if event.Status >= 500 {
			level = "error"
		} else if event.Status >= 400 {
			level = "warn"
		}
		remoteLine := formatAccessLog(event, "json", "")
		remote := servermetrics.LokiEvent{Timestamp: event.Time, Line: remoteLine, Level: level, Stream: "access"}
		lokiSink.Write(remote)
		if syslogSink != nil {
			syslogSink.Write(remote)
		}
	})
	var forwardLog func(time.Time, string, string, bool)
	if lokiEnabled || syslogEnabled {
		forwardLog = func(timestamp time.Time, line, level string, debug bool) {
			stream := "server"
			if debug {
				stream = "debug"
			} else if strings.EqualFold(level, "error") || strings.EqualFold(level, "critical") {
				stream = "error"
			}
			event := servermetrics.LokiEvent{Timestamp: timestamp, Line: line, Level: level, Stream: stream, Debug: debug}
			lokiSink.Write(event)
			if syslogSink != nil {
				syslogSink.Write(event)
			}
		}
	}
	logger = support.NewForwardingLogger(logger, forwardLog, accessSecrets)
	previousLogger := slog.Default()
	previousSupportLogger := support.Logger
	slog.SetDefault(logger)
	support.Logger = logger
	defer func() {
		slog.SetDefault(previousLogger)
		support.Logger = previousSupportLogger
	}()
	if store != nil {
		store.SetMetrics(metricsRuntime)
	}
	if userStore != nil {
		userStore.SetMetrics(metricsRuntime)
	}
	if cacheStore != nil {
		cacheStore = metricsRuntime.InstrumentCache(cacheStore, "api")
		if cacheExternal {
			rateLimiter.SetCache(cacheStore)
		}
	}
	rateLimiter.SetMetrics(metricsRuntime)
	pageOptions.AuthenticationResult = metricsRuntime.RecordAuthentication
	pageOptions.MetricsEnabled = boolValueAtPath(settings.values, "metric.enabled", true)
	pageOptions.MetricsRootEnabled = boolValueAtPath(settings.values, "metric.root_alias", true)
	pageOptions.MetricsAllowUnauthenticated = boolValueAtPath(settings.values, "metric.allow_unauthenticated", false)
	pageOptions.MetricsPrometheus = metricsRuntime.PrometheusHandler()
	pageOptions.MetricsGrafana = metricsRuntime.GrafanaHandler()
	pageOptions.MetricsLoki = metricsRuntime.LokiStatusHandler()
	pageOptions.MetricsMiddleware = metricsRuntime.Middleware
	pgpManager, pgpErr := newRuntimePGPManager(context.Background(), settings, store, tlsSettings.fqdn)
	if pgpErr != nil {
		fmt.Fprintln(os.Stderr, "ERROR project PGP service unavailable")
	}
	var pgpPublisher *PGPKeyserverPublisher
	if pgpManager != nil {
		if metadataStore, metadataErr := newPGPDatabaseStore(store); metadataErr == nil {
			pgpPublisher = &PGPKeyserverPublisher{
				Manager:         pgpManager,
				StatePath:       filepath.Join(settings.directories.Config, "security", "keyservers.state"),
				RecordPublished: metadataStore.RecordPublished,
				Logf:            func(message string, values ...any) { slog.Info(message, values...) },
			}
		}
	}
	pgpKeyservers := configuredPGPKeyservers(valueAtPath(settings.values, "web.security_txt.keyservers"))
	encryptSecurityReport := func(ctx context.Context, plaintext []byte, researcherPublicKey string) ([]byte, string, error) {
		if pgpManager == nil {
			return nil, "", errors.New("project security encryption is unavailable")
		}
		return pgpManager.EncryptSecurityReport(ctx, plaintext, researcherPublicKey)
	}
	if pgpManager != nil {
		pageOptions.SecurityPGPKey = http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if !pgpManager.Available() {
				http.NotFound(w, request)
				return
			}
			publicKey, err := pgpManager.ExportPublicKey()
			if err != nil {
				http.NotFound(w, request)
				return
			}
			w.Header().Set("Content-Type", "application/pgp-keys")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			if request.Method != http.MethodHead {
				_, _ = w.Write(publicKey)
			}
		})
		previousSecurityOverview := pageOptions.SecurityOverviewFor
		pageOptions.SecurityOverviewFor = func(request *http.Request, language string) web.SecurityOverviewData {
			data := previousSecurityOverview(request, language)
			if pgpManager.Available() {
				fingerprint, err := pgpManager.Fingerprint()
				keyURL, safeURL := BuildAbsoluteURL(request, "/.well-known/pgp-key.asc")
				if err == nil && safeURL {
					data.PGP = web.SecurityPGP{Available: true, URL: &keyURL, Fingerprint: &fingerprint}
				}
			}
			return data
		}
	}
	if store != nil {
		installationSecret, _, found, secretErr := store.GetAppSecretBytes(context.Background(), "installation_secret")
		if secretErr == nil && found {
			var previousInstallationSecret []byte
			var previousInstallationSecretUntil time.Time
			previousRecord, previousFound, previousErr := store.GetAppSecret(context.Background(), "installation_secret_previous")
			untilRecord, untilFound, untilErr := store.GetAppSecret(context.Background(), "installation_secret_previous_until")
			if previousErr == nil && untilErr == nil && previousFound && untilFound {
				previousInstallationSecret, previousErr = base64.StdEncoding.DecodeString(previousRecord.Value)
				if previousErr == nil {
					previousInstallationSecretUntil, previousErr = database.ParseSecretTimestamp(untilRecord.Value)
				}
				if previousErr != nil || len(previousInstallationSecret) != 32 || !time.Now().Before(previousInstallationSecretUntil) {
					previousInstallationSecret = nil
				}
			}
			encryptionKey, encryptionErr := base64.StdEncoding.DecodeString(stringValueAtPath(settings.values, "security.encryption_key", ""))
			if encryptionErr != nil || len(encryptionKey) != 32 {
				encryptionKey = nil
			}
			contactService, contactErr := servercontact.New(context.Background(), servercontact.Options{
				Enabled:                         pageOptions.ContactEnabled,
				EnabledFor:                      func() bool { return boolValueAtPath(configState.Snapshot().Values, "page.contact.enabled", true) },
				CurrentValues:                   func() map[string]any { return configState.Snapshot().Values },
				SMTPRuntime:                     smtpRuntime,
				SuccessMessage:                  stringValueAtPath(settings.values, "page.contact.success_message", "Thank you for your message. We'll respond soon."),
				CaptchaProvider:                 stringValueAtPath(settings.values, "page.contact.captcha.provider", "simple"),
				CaptchaSiteKey:                  stringValueAtPath(settings.values, "page.contact.captcha.site_key", ""),
				CaptchaSecret:                   stringValueAtPath(settings.values, "page.contact.captcha.secret_key", ""),
				TemplateDirectory:               settings.directories.Config,
				InstallationSecret:              installationSecret,
				PreviousInstallationSecret:      previousInstallationSecret,
				PreviousInstallationSecretUntil: previousInstallationSecretUntil,
				EncryptionKey:                   encryptionKey,
				EncryptSecurityReport:           encryptSecurityReport,
				AppVersion:                      support.Version,
				CommitHash:                      support.CommitID,
				Values:                          settings.values,
				Store:                           store,
				ResolveHost:                     func(request *http.Request) string { _, hostname, _ := GetURLVars(request); return hostname },
				AllowedHosts:                    currentDomainHosts,
				BuildURL:                        BuildAbsoluteURL,
				RouteExists: func(request *http.Request, path string) bool {
					if !web.PublicPageRouteExists(path) {
						return false
					}
					const reportPrefix = "/server/security/report/"
					if !strings.HasPrefix(path, reportPrefix) {
						return true
					}
					trackingID := strings.TrimPrefix(path, reportPrefix)
					if len(trackingID) != 20 || !strings.HasPrefix(trackingID, "sec_") {
						return false
					}
					exists, err := store.SecurityReportExists(request.Context(), trackingID)
					return err == nil && exists
				},
				LogWarning: func(key string) {
					slog.Warn("contact CAPTCHA provider configuration is missing", "key", key)
				},
				LogBlocked: func(reason, ip string) { pageOptions.ReportLog("contact.spam_blocked", "reason", reason, "ip", ip) },
				LogSecurityReport: func(trackingID string, notified bool, severity, component string) {
					pageOptions.ReportLog("security.report_received", "tracking_id", trackingID, "notified", notified, "severity", severity, "component", component)
				},
				LogSecurityReportUpdate: func(trackingID, oldStatus, status string) {
					pageOptions.ReportLog("security.report_updated", "tracking_id", trackingID, "old_status", oldStatus, "status", status)
				},
				LogInvalidSecurityID: func(ip, userAgent, hashPrefix string) {
					pageOptions.ReportLog("security.security_id_invalid", "ip", ip, "user_agent", userAgent, "id_sha256_prefix", hashPrefix)
				},
			})
			if contactErr != nil {
				fmt.Fprintln(os.Stderr, "ERROR contact service unavailable")
			} else {
				pageOptions.ContactPageFor = contactService.PageFor
				pageOptions.ContactSubmit = http.HandlerFunc(contactService.Submit)
				pageOptions.ContactAPI = http.HandlerFunc(contactService.API)
				pageOptions.SecurityReportStatusFor = contactService.SecurityStatus
				previousSecurityOverview := pageOptions.SecurityOverviewFor
				pageOptions.SecurityOverviewFor = func(request *http.Request, language string) web.SecurityOverviewData {
					data := previousSecurityOverview(request, language)
					data.ContactEnabled = contactService.PageFor(request, language, "").Enabled
					if data.ContactEnabled {
						securityID := security.GenerateSecurityID(installationSecret, time.Now())
						if absolute, ok := BuildAbsoluteURL(request, "/server/contact?security_id="+securityID); ok {
							entry := web.SecurityContact{Type: "contact_form", Value: absolute}
							insertAt := 0
							if len(data.Contacts) > 0 && data.Contacts[0].Type == "github" {
								insertAt = 1
							}
							data.Contacts = append(data.Contacts, web.SecurityContact{})
							copy(data.Contacts[insertAt+1:], data.Contacts[insertAt:])
							data.Contacts[insertAt] = entry
							data.ReportURL = &absolute
						}
					}
					return data
				}
			}
		} else {
			fmt.Fprintln(os.Stderr, "ERROR contact installation secret unavailable")
		}
	}
	pageOptions.SecurityHeadersFor = func(request *http.Request) http.Header {
		return securityHeadersFor(request, pageOptions.PublicURLs, configState.Snapshot().Values)
	}
	pageOptions.ReportingHeadersFor = func(request *http.Request) http.Header {
		return reportingHeadersFor(request, pageOptions.PublicURLs, configState.Snapshot().Values)
	}
	pageOptions.ClearSiteDataOnConsentWithdrawal = func() bool {
		return boolValueAtPath(configState.Snapshot().Values, "web.headers.clear_site_data_on_consent_withdrawal", true)
	}
	pageOptions.ReportsRateLimits = func() (int, int) {
		values := configState.Snapshot().Values
		return integerValueAtPath(values, "web.reports.rate_limit_per_minute", 60), integerValueAtPath(values, "web.reports.rate_limit_per_ip_burst", 10)
	}
	pageOptions.CSPReportsSampleRate = func() float64 {
		return floatValueAtPath(configState.Snapshot().Values, "web.csp.reports_sample_rate", 1)
	}
	pageOptions.CSPReportsEnabled = func() bool {
		return boolValueAtPath(configState.Snapshot().Values, "web.csp.reports_enabled", true)
	}
	securityLogPath := configuredLogFile(settings.directories.Log, settings.values, "logging.security_log.file", "security.log")
	if err := ensureServerDirectory(filepath.Dir(securityLogPath), 0o700); err != nil {
		return fmt.Errorf("prepare security log directory: %w", err)
	}
	pageOptions.ReportLog = securityEventLogger(securityLogPath, stringValueAtPath(settings.values, "logging.security_log.format", "fail2ban"), func(timestamp time.Time, line, level string, debug bool) {
		event := servermetrics.LokiEvent{Timestamp: timestamp, Line: line, Level: level, Stream: "security", Debug: debug}
		lokiSink.Write(event)
		if syslogSink != nil {
			syslogSink.Write(event)
		}
	}, configuredSecretValues(configState.Snapshot().Values))
	pageOptions.AuthenticationFailure = func(request *http.Request, reason string) {
		if request == nil || pageOptions.ReportLog == nil {
			return
		}
		source := "api"
		if request.URL.Path == "/mcp" || request.URL.Path == "/api/mcp" || request.URL.Path == "/api/v1/server/mcp" {
			source = "mcp"
		}
		pageOptions.ReportLog("security.suspicious_activity",
			"request_id", request.Header.Get("X-Request-ID"),
			"ip", geoip.ClientAddress(request).String(),
			"endpoint", request.URL.Path,
			"source", source,
			"activity_type", "authentication_failure",
			"details", reason,
		)
	}
	pageOptions.AuthenticationAttempt = func(request *http.Request, failed bool) (bool, int) {
		return rateLimiter.AuthenticationAttempt(request, failed, configuredRateLimits(configState.Snapshot().Values))
	}
	pageOptions.APICache = cacheStore
	if store != nil {
		pageOptions.SecurityThanksFor = func(request *http.Request, _ string) []web.SecurityThanksEntry {
			stored, err := store.ListSecurityThanks(request.Context())
			if err != nil {
				return []web.SecurityThanksEntry{}
			}
			entries := make([]web.SecurityThanksEntry, 0, len(stored))
			for _, entry := range stored {
				entries = append(entries, web.SecurityThanksEntry{Credit: entry.Credit, Date: entry.Date, Severity: entry.Severity})
			}
			return entries
		}
	}
	geoIPManager, geoIPErr := geoip.NewManager(filepath.Join(settings.directories.Data, "security", "geoip"), nil, "casai/"+support.Version)
	if geoIPErr != nil {
		fmt.Fprintln(os.Stderr, "WARN geoip.manager_unavailable")
	}
	if geoIPManager != nil {
		defer func() {
			if err := geoIPManager.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "WARN geoip.close_failed")
			}
		}()
	}
	blocklistManager, blocklistErr := blocklist.NewManager(filepath.Join(settings.directories.Data, "security", "blocklists"), nil)
	if blocklistErr != nil {
		fmt.Fprintln(os.Stderr, "WARN blocklist.manager_unavailable")
	} else {
		sources, invalidSources := blocklistSources(valueAtPath(settings.values, "security.blocklists.sources"))
		for _, invalid := range invalidSources {
			fmt.Fprintln(os.Stderr, "WARN blocklist.source_invalid", invalid)
		}
		if err := blocklistManager.Configure(sources); err != nil {
			fmt.Fprintln(os.Stderr, "WARN blocklist.configuration_invalid")
		}
		defer func() {
			if err := blocklistManager.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "WARN blocklist.close_failed")
			}
		}()
	}
	warmDatasetCache := func(ctx context.Context) error {
		return warmSecurityDatasetCache(ctx, cacheStore, blocklistManager, geoIPManager)
	}
	warmContext, cancelWarm := context.WithTimeout(context.Background(), 5*time.Second)
	if err := warmDatasetCache(warmContext); err != nil {
		fmt.Fprintln(os.Stderr, "WARN cache.dataset_warm_failed")
	}
	cancelWarm()
	var contentRestrictionWarning sync.Once
	warnUnsupportedContentRestrictions := func(values map[string]any) {
		restrictions, _ := valueAtPath(values, "geoip.content_restrictions").(map[string]any)
		if len(restrictions) > 0 {
			contentRestrictionWarning.Do(func() { fmt.Fprintln(os.Stderr, "WARN geoip.content_restriction_type_unsupported") })
		}
	}
	warnUnsupportedContentRestrictions(settings.values)
	var monitor *HealthMonitor
	pageOptions.GeoIPMiddleware = func(next http.Handler) http.Handler {
		return geoip.GeoIPMiddleware(geoIPManager, func() geoip.Policy {
			return geoip.PolicyFromValues(configState.Snapshot().Values)
		}, next, func(string, ...any) { logger.Warn("geoip_unavailable") })
	}
	pageOptions.RateLimitMiddleware = rateLimiter.Middleware(authenticator, func() security.Limits {
		return configuredRateLimits(configState.Snapshot().Values)
	}, geoip.IsAllowlisted, func(message string, arguments ...any) {
		fmt.Fprintln(os.Stderr, message, arguments)
	})
	pageOptions.BlocklistMiddleware = func(next http.Handler) http.Handler {
		if blocklistManager == nil {
			return next
		}
		return blocklistManager.MiddlewareFor(func() (bool, string, string, bool) {
			values := configState.Snapshot().Values
			if monitor != nil && boolValueAtPath(values, "security.blocklists.enabled", true) {
				for _, status := range blocklistManager.Statuses() {
					blocklistID := status.ID
					_ = monitor.Register("blocklist_"+blocklistID, false, func(context.Context) (string, error) {
						for _, current := range blocklistManager.Statuses() {
							if current.ID == blocklistID {
								return current.State, nil
							}
						}
						return "degraded", nil
					})
				}
			}
			return boolValueAtPath(values, "security.blocklists.enabled", true),
				stringValueAtPath(values, "security.blocklists.action", "reject"),
				stringValueAtPath(values, "security.blocklists.message", ""),
				boolValueAtPath(values, "security.blocklists.log_blocked", true)
		}, geoip.IsAllowlisted,
			func(message string, arguments ...any) { fmt.Fprintln(os.Stderr, message, arguments) },
		)(next)
	}
	pageOptions.AllowlistMiddleware = func(next http.Handler) http.Handler {
		allowlist := geoip.AllowlistMiddlewareFor(func() []netip.Prefix {
			return geoip.PolicyFromValues(configState.Snapshot().Values).Allowlist
		}, next)
		return geoip.ClientIPMiddlewareFor(func() []netip.Prefix {
			values := configState.Snapshot().Values
			listenAddress := netip.Addr{}
			if len(listeners) > 0 {
				if address, ok := listeners[0].Addr().(*net.TCPAddr); ok && address.IP != nil && !address.IP.IsUnspecified() {
					listenAddress = netip.MustParseAddr(address.IP.String())
				}
			}
			prefixes, _ := geoip.CompileTrustedProxies(geoip.ParseAllowlistValues(valueAtPath(values, "proxy.trusted")), listenAddress)
			return prefixes
		}, func() string {
			return stringValueAtPath(configState.Snapshot().Values, "proxy.ip_header", "auto")
		}, allowlist)
	}
	stats := newHealthStatsCollector()
	if store != nil {
		persisted, err := store.LoadHealthStats(context.Background())
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR could not restore server health statistics")
		} else {
			stats.restore(persistedHealthStats{RequestsTotal: persisted.RequestsTotal, Hourly: persisted.Hourly})
		}
		defer func() {
			persisted := stats.persistenceSnapshot()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := store.SaveHealthStats(ctx, database.HealthStats{RequestsTotal: persisted.RequestsTotal, Hourly: persisted.Hourly}); err != nil {
				fmt.Fprintln(os.Stderr, "ERROR could not persist server health statistics")
			}
		}()
	}
	monitor = NewHealthMonitor(HealthProbeFuncs{
		Database: func(ctx context.Context) error {
			if store == nil {
				err := errors.New("database unavailable")
				enterMaintenance(err)
				return err
			}
			if err := store.CheckHealth(ctx); err != nil {
				enterMaintenance(err)
				return err
			}
			if userStore != nil {
				if err := userStore.CheckHealth(ctx); err != nil {
					enterMaintenance(err)
					return err
				}
			}
			return nil
		},
		Cache: func(ctx context.Context) error {
			if cacheOpenErr != nil {
				return cacheOpenErr
			}
			return cacheStore.Ping(ctx)
		},
		CacheExternal: cacheExternal,
		Disk:          func(ctx context.Context) error { return checkHealthDisk(ctx, settings.directories.Data) },
		Scheduler:     func(context.Context) error { return errors.New("scheduler unavailable") },
	})
	monitor.probes.DatabaseStatus = func(ctx context.Context) (string, error) {
		if store == nil {
			return "error", errors.New("database unavailable")
		}
		if _, err := store.CheckRemote(ctx); err != nil {
			if store.MirrorState() == "degraded" {
				return "degraded", nil
			}
			enterMaintenance(err)
			return "error", err
		}
		if userStore != nil {
			if _, err := userStore.CheckRemote(ctx); err != nil {
				if userStore.MirrorState() == "degraded" {
					return "degraded", nil
				}
				enterMaintenance(err)
				return "error", err
			}
		}
		return "ok", nil
	}
	for _, id := range []string{"asn", "country", "city_ipv4", "city_ipv6"} {
		databaseID := id
		if err := monitor.Register("geoip_"+databaseID, false, func(context.Context) (string, error) {
			if geoIPManager == nil {
				return "degraded", nil
			}
			for _, status := range geoIPManager.Statuses() {
				if status.ID == databaseID {
					return status.Status, nil
				}
			}
			return "degraded", nil
		}); err != nil {
			return fmt.Errorf("register GeoIP health check: %w", err)
		}
	}
	if blocklistManager != nil && boolValueAtPath(settings.values, "security.blocklists.enabled", true) {
		for _, status := range blocklistManager.Statuses() {
			blocklistID := status.ID
			if err := monitor.Register("blocklist_"+blocklistID, false, func(context.Context) (string, error) {
				for _, current := range blocklistManager.Statuses() {
					if current.ID == blocklistID {
						return current.State, nil
					}
				}
				return "degraded", nil
			}); err != nil {
				return fmt.Errorf("register blocklist health check: %w", err)
			}
		}
	}
	var updateRestart atomic.Bool
	var startupWork sync.WaitGroup
	if store != nil {
		var schedulerLog *os.File
		taskScheduler, schedulerLog, err = startServerScheduler(settings, store, userStore, monitor, geoIPManager, blocklistManager, tlsSettings.acme, pgpManager, pgpPublisher, pgpKeyservers, metricsRuntime, listeners, tlsConfig, func() map[string]any { return configState.Snapshot().Values }, smtpRuntime, startedElevated, func() { updateRestart.Store(true); stopServer() }, "", warmDatasetCache, serverContext, &startupWork)
		if err != nil {
			return fmt.Errorf("start scheduler: %w", err)
		}
		defer func() {
			stopServer()
			startupWork.Wait()
		}()
		defer func() {
			if err := schedulerLog.Close(); err != nil {
				fmt.Fprintln(os.Stderr, "WARN scheduler.log.close_failed")
			}
		}()
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := taskScheduler.Stop(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "ERROR scheduler shutdown incomplete")
			}
		}()
		monitor.probes.Scheduler = func(context.Context) error {
			if taskScheduler.Running() {
				return nil
			}
			return errors.New("scheduler is not running")
		}
	}
	refreshHealth := func() {
		monitor.Refresh(context.Background())
	}
	refreshHealth()
	healthContext, stopHealth := context.WithCancel(context.Background())
	if store != nil {
		defer func() {
			flushContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := rateLimiter.Flush(flushContext); err != nil {
				fmt.Fprintln(os.Stderr, "ERROR rate_limit.flush_failed")
			}
		}()
		go func() {
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-healthContext.Done():
					return
				case <-ticker.C:
					flushContext, cancel := context.WithTimeout(healthContext, 5*time.Second)
					if err := rateLimiter.Flush(flushContext); err != nil {
						fmt.Fprintln(os.Stderr, "ERROR rate_limit.flush_failed")
					}
					cancel()
				}
			}
		}()
	}
	var healthWorkers sync.WaitGroup
	defer func() {
		stopHealth()
		healthWorkers.Wait()
	}()
	type databaseHealingSnapshot struct {
		attempts  int
		exhausted bool
		last      *string
		next      *string
	}
	var healingMu sync.RWMutex
	healing := databaseHealingSnapshot{}
	databaseRetryInterval := durationValueAtPath(settings.values, "maintenance.self_healing.retry_interval", 30*time.Second)
	databaseMaxAttempts := integerValueAtPath(settings.values, "maintenance.self_healing.max_attempts", 0)
	if databaseRetryInterval <= 0 {
		databaseRetryInterval = 30 * time.Second
	}
	if maintenance != nil && maintenance.Active() {
		next := time.Now().UTC().Add(databaseRetryInterval).Format(time.RFC3339)
		healing.next = &next
	}
	if store != nil {
		healthWorkers.Add(1)
		go func() {
			defer healthWorkers.Done()
			ticker := time.NewTicker(databaseRetryInterval)
			defer ticker.Stop()
			for {
				select {
				case <-healthContext.Done():
					return
				case <-ticker.C:
				}
				healingMu.RLock()
				exhausted := healing.exhausted
				healingMu.RUnlock()
				if exhausted {
					continue
				}
				now := time.Now().UTC()
				stamp := now.Format(time.RFC3339)
				healingMu.Lock()
				healing.last = &stamp
				healing.attempts++
				attempt := healing.attempts
				healing.next = nil
				if databaseMaxAttempts > 0 && attempt >= databaseMaxAttempts {
					healing.exhausted = true
				}
				healingMu.Unlock()
				ctx, cancel := context.WithTimeout(healthContext, 10*time.Second)
				err := store.EnsureAvailable(ctx)
				if err == nil {
					err = store.InitializeAppSecrets(ctx)
				}
				if err == nil {
					err = store.CleanupExpiredIPBlocks(ctx, time.Now().UTC())
				}
				if err == nil {
					err = store.ReleaseAllowlistedIPBlocks(ctx, geoip.PolicyFromValues(settings.values).Allowlist)
				}
				if err == nil {
					err = store.CheckHealth(ctx)
				}
				if err == nil && userStore != nil {
					err = userStore.EnsureAvailable(ctx)
				}
				if err == nil && userStore != nil {
					err = userStore.CheckHealth(ctx)
				}
				cancel()
				if err == nil {
					recovered := true
					if maintenance != nil && maintenance.Active() {
						if recoverErr := maintenance.Recover(context.Background(), "self_healing", canSendMaintenanceNotice("maintenance_recovered"), func(ctx context.Context) error {
							return maintenanceNotify(ctx, "maintenance_recovered")
						}); recoverErr != nil {
							if maintenance.Active() {
								recovered = false
								fmt.Fprintln(os.Stderr, "ERROR maintenance recovery could not be completed")
							} else {
								fmt.Fprintln(os.Stderr, "WARN maintenance recovery notification could not be sent")
							}
						} else {
							fmt.Fprintln(os.Stderr, "INFO server database recovered; leaving maintenance mode")
						}
					}
					if recovered {
						healingMu.Lock()
						healing = databaseHealingSnapshot{}
						healingMu.Unlock()
					}
				} else if databaseMaxAttempts == 0 || attempt < databaseMaxAttempts {
					next := now.Add(databaseRetryInterval).Format(time.RFC3339)
					healingMu.Lock()
					healing.next = &next
					healingMu.Unlock()
				} else if databaseMaxAttempts > 0 && attempt >= databaseMaxAttempts {
					fmt.Fprintln(os.Stderr, "ERROR server self-healing exhausted; operator action is required")
					if maintenance != nil {
						shouldNotify, exhaustErr := maintenance.MarkExhausted(attempt)
						if exhaustErr != nil {
							fmt.Fprintln(os.Stderr, "ERROR could not persist self-healing exhaustion")
						} else if shouldNotify && canSendMaintenanceNotice("self_healing_exhausted") {
							go func() {
								if err := maintenanceNotify(context.Background(), "self_healing_exhausted"); err != nil {
									fmt.Fprintln(os.Stderr, "WARN exhaustion notification could not be sent")
								}
							}()
						}
					}
				}
				refreshHealth()
			}
		}()
	}
	healthWorkers.Add(1)
	go func() {
		defer healthWorkers.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-healthContext.Done():
				return
			case <-ticker.C:
				refreshHealth()
			}
		}
	}()
	if store != nil {
		healthWorkers.Add(1)
		go func() {
			defer healthWorkers.Done()
			ticker := time.NewTicker(60 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-healthContext.Done():
					return
				case <-ticker.C:
					persisted := stats.persistenceSnapshot()
					ctx, cancel := context.WithTimeout(healthContext, 5*time.Second)
					if err := store.SaveHealthStats(ctx, database.HealthStats{RequestsTotal: persisted.RequestsTotal, Hourly: persisted.Hourly}); err != nil {
						fmt.Fprintln(os.Stderr, "ERROR could not persist server health statistics")
					}
					cancel()
				}
			}
		}()
	}
	baseHealthResponseFor := newHealthResponseProvider(settings, nil, startedAt)
	healthResponseFor := func() any {
		response := baseHealthResponseFor().(healthResponse)
		response.RestartReason = configState.PendingRestart()
		response.PendingRestart = len(response.RestartReason) > 0
		response.Stats = stats.snapshot()
		snapshot := monitor.Snapshot()
		response.Checks = snapshot.Checks
		if snapshot.Checks.Database == "error" || maintenance != nil && maintenance.Active() {
			response.Status = "maintenance"
			record := maintenanceRecord{}
			if maintenance != nil {
				record = maintenance.Snapshot()
			}
			since := record.Since
			if since == "" {
				since = startedAt.UTC().Format(time.RFC3339)
			}
			healingMu.RLock()
			healingStatus := healing
			healingMu.RUnlock()
			response.Maintenance = &healthMaintenance{
				Reason: "database_connection", Message: "The database is unavailable.", Since: since,
				SelfHealing: healthSelfHealing{Enabled: !healingStatus.exhausted, Exhausted: healingStatus.exhausted, Attempts: healingStatus.attempts, LastAttempt: healingStatus.last, NextAttempt: healingStatus.next},
			}
		} else {
			response.Status = snapshot.Status
			response.Maintenance = nil
		}
		response.Features.Cache.Fallback = snapshot.CacheFallback
		response.Features.Database.Fallback = store != nil && store.MirrorState() == "degraded"
		return response
	}
	pageOptions.HealthJSONFor = healthResponseFor
	pageOptions.HealthStatusCodeFor = func() int { return healthStatusCode(healthResponseFor()) }
	pageOptions.HealthFor = func(_ *http.Request, lang string) web.HealthPageData {
		response := healthResponseFor().(healthResponse)
		page := web.HealthPageData{
			Project: response.Project.Name, Tagline: response.Project.Tagline, Description: response.Project.Description,
			Status: response.Status, PendingRestart: response.PendingRestart,
			RestartReason: append([]string(nil), response.RestartReason...), DegradedReasons: append([]string(nil), response.DegradedReasons...),
			Version: response.Version, GoVersion: response.GoVersion, BuildCommit: response.Build.Commit, BuildDate: response.Build.Date,
			Mode: response.Mode, Timestamp: response.Timestamp, CacheFallback: response.Features.Cache.Fallback,
			RequestsTotal: response.Stats.RequestsTotal, Requests24h: response.Stats.Requests24h,
			ActiveConnections: response.Stats.ActiveConns, StartedAt: startedAt, CheckedAt: response.Timestamp,
			Uptime: time.Since(startedAt), UptimeText: response.Uptime,
			Features: []web.HealthFeature{{Key: "geoip", Value: response.Features.GeoIP}, {Key: "cache_fallback", Value: map[bool]string{false: "disabled", true: "enabled"}[response.Features.Cache.Fallback]}},
			Checks: []web.HealthCheck{
				{Key: "database", Status: response.Checks.Database}, {Key: "cache", Status: response.Checks.Cache},
				{Key: "disk", Status: response.Checks.Disk}, {Key: "scheduler", Status: response.Checks.Scheduler},
			},
			Statistics: []web.HealthStatistic{
				{Key: "requests_total", Value: i18n.FormatNumber(float64(response.Stats.RequestsTotal), lang)},
				{Key: "requests_24h", Value: i18n.FormatNumber(float64(response.Stats.Requests24h), lang)},
				{Key: "active_connections", Value: i18n.FormatNumber(float64(response.Stats.ActiveConns), lang)},
			},
		}
		if response.Maintenance != nil {
			maintenance := response.Maintenance
			page.Maintenance = &web.HealthMaintenanceData{
				Reason: maintenance.Reason, Message: maintenance.Message, Since: maintenance.Since,
				SelfHealing: web.HealthSelfHealingData{
					Enabled: maintenance.SelfHealing.Enabled, Exhausted: maintenance.SelfHealing.Exhausted,
					Attempts: maintenance.SelfHealing.Attempts, LastAttempt: maintenance.SelfHealing.LastAttempt,
					NextAttempt: maintenance.SelfHealing.NextAttempt,
				},
			}
			if locale, err := i18n.Load(lang); err == nil {
				page.Maintenance.Message = locale.Text("health.maintenance.message.database_connection")
			}
		}
		for _, key := range response.Checks.Order {
			page.Checks = append(page.Checks, web.HealthCheck{Key: key, Status: response.Checks.Additional[key]})
		}
		return page
	}
	pageOptions.Health.Status = "healthy"
	handler := NewHandlerWithOptions(settings.rootHealthAlias, authenticator, pageOptions)
	handler = BodyLoggingMiddleware(BodyLogOptions{
		Enabled: boolValueAtPath(settings.values, "debug.log_bodies", false),
		Debug:   settings.debugEnabled,
		MaxSize: bodyLogSize(stringValueAtPath(settings.values, "debug.max_body_log_size", "10KB")),
		Logger:  logger,
		Settings: func() BodyLogSettings {
			values := configState.Snapshot().Values
			return BodyLogSettings{
				Enabled: boolValueAtPath(values, "debug.log_bodies", false),
				MaxSize: bodyLogSize(stringValueAtPath(values, "debug.max_body_log_size", "10KB")),
			}
		},
	})(handler)
	if maintenance != nil {
		retryAfter := int(databaseRetryInterval / time.Second)
		if retryAfter < 1 {
			retryAfter = 1
		}
		healingEnabled := func() bool {
			healingMu.RLock()
			defer healingMu.RUnlock()
			return !healing.exhausted
		}
		readBackendAvailable := func() bool {
			current := monitor.Snapshot()
			return current.Checks.Database != "error" || current.CacheFallback
		}
		maintenanceDashboardRequired := func() bool {
			if !readBackendAvailable() {
				return true
			}
			if settings.serverScope != "system" {
				return false
			}
			if userStore == nil {
				return true
			}
			return userStore.CheckHealth(context.Background()) != nil
		}
		maintenancePublic := func() maintenancePublicState {
			record := maintenance.Snapshot()
			healingMu.RLock()
			current := healing
			healingMu.RUnlock()
			return maintenancePublicState{Reason: "database_connection", Message: "The database is unavailable.", Since: record.Since, Enabled: !current.exhausted, Exhausted: current.exhausted, Attempts: current.attempts}
		}
		handler = maintenanceGate(handler, maintenance.Active, healingEnabled, readBackendAvailable, maintenanceDashboardRequired, maintenancePublic, retryAfter)
	}
	watchContext, stopWatching := context.WithCancel(serverContext)
	defer stopWatching()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		watchErr := config.WatchFiles(watchContext, overrides.configDir, settings.directories.Data, config.DefaultValues(), config.ExplicitEmptyKeys(), settings.environmentOverrides, settings.flagOverrides, 5*time.Second, startupPermissionWarning, func(event config.ReloadEvent, reloadErr error) {
			previousSnapshot := configState.Snapshot()
			var pendingACMESettings *acmeSettings
			changedKeys := changedConfigKeys(previousSnapshot.Values, event.Values)
			if reloadErr == nil && tlsSettings.acme != nil && acmeConfigChanged(changedKeys) {
				if hasConfigChange(changedKeys, "ssl.letsencrypt.challenge") && boolValueAtPath(event.Values, "ssl.letsencrypt.enabled", false) && strings.EqualFold(stringValueAtPath(event.Values, "ssl.letsencrypt.challenge", "http-01"), "http-01") && len(settings.ports) != 2 {
					logger.Warn("acme.http01_requires_http_listener", "action", "using_tls_alpn")
				}
				nextSettings, settingsErr := acmeSettingsFromValues(event.Values, tlsSettings, settings.ports)
				if settingsErr != nil {
					logger.Warn("config.reload_rejected", "action", "keep_last_known_good", "error", settingsErr.Error())
					return
				}
				pendingACMESettings = &nextSettings
			}
			result, applyErr := configState.Apply(event, reloadErr)
			if applyErr != nil {
				logger.Warn("config.reload_rejected", "action", "keep_last_known_good", "error", applyErr.Error())
				return
			}
			if pendingACMESettings != nil {
				if err := tlsSettings.acme.Reconfigure(*pendingACMESettings); err != nil {
					logger.Error("acme.config_reload_failed", "action", "retain_last_known_good_manager")
				}
			}
			if hasConfigChange(result.LiveChanged, "security.ip_block.addresses") {
				notifyConfiguredIPBlockAdditions(watchContext, logger, securityNotifier, settings.directories.Config, previousSnapshot.Values, result.Snapshot.Values)
			}
			if len(result.RestartRequired) > 0 {
				logger.Warn("config.restart_required", "keys", result.RestartRequired, "action", "restart")
			}
			if hasConfigChange(result.LiveChanged, "logging.level") {
				activeLevel := strings.ToLower(strings.TrimSpace(stringValueAtPath(result.Snapshot.Values, "logging.level", "")))
				if activeLevel == "" {
					activeLevel = "info"
					if settings.mode == "debug" || settings.debugEnabled {
						activeLevel = "debug"
					}
				}
				if activeLevel == "debug" && !settings.debugEnabled {
					activeLevel = "info"
				}
				loggerLevel.Set(serverLogLevel(activeLevel))
			}
			if store != nil {
				if err := store.ReleaseAllowlistedIPBlocks(watchContext, geoip.PolicyFromValues(result.Snapshot.Values).Allowlist); err != nil {
					logger.Warn("ip_block.allowlist_release_failed")
				}
			}
			if blocklistManager != nil {
				sources, invalid := blocklistSources(valueAtPath(result.Snapshot.Values, "security.blocklists.sources"))
				for _, sourceErr := range invalid {
					logger.Warn("blocklist.source_invalid", "error", sourceErr)
				}
				if err := blocklistManager.Configure(sources); err != nil {
					logger.Warn("blocklist.configuration_invalid")
				} else if err := warmDatasetCache(watchContext); err != nil {
					logger.Warn("cache.dataset_warm_failed", "dataset", "blocklist")
				}
			}
			warnUnsupportedContentRestrictions(result.Snapshot.Values)
			activeSettings := settings
			activeSettings.values = result.Snapshot.Values
			if smtpRuntime != nil && smtpConfigurationChanged(result.LiveChanged) {
				host, port, available := probeSMTPRuntime(watchContext, smtpRuntime, result.Snapshot.Values)
				if available && strings.TrimSpace(stringValueAtPath(result.Snapshot.Values, "notify.email.smtp.host", "")) == "" {
					logger.Info("smtp.autodetected", "host", host, "port", port)
				} else if !available && strings.TrimSpace(stringValueAtPath(result.Snapshot.Values, "notify.email.smtp.host", "")) != "" {
					logger.Warn("smtp.configured_unavailable", "action", "email_disabled")
				}
				if available {
					logSMTPVerificationPolicy(logger, result.Snapshot.Values)
				}
			}
			if taskScheduler != nil && schedulerConfigurationChanged(result.LiveChanged) {
				if err := applyLiveSchedulerConfiguration(watchContext, taskScheduler, result.Snapshot.Values); err != nil {
					logger.Warn("scheduler.config_reload_failed", "action", "keep_last_known_good")
				}
			}
			if originLearningSettingsChanged(append(append([]string(nil), result.LiveChanged...), result.GracefulReloadRequired...)) {
				configureOriginLearner(store, activeSettings)
			}
			setURLResolverContext(watchContext, activeSettings)
			if len(result.LiveChanged) > 0 || len(result.GracefulReloadRequired) > 0 {
				logger.Info("config.reloaded", "live", result.LiveChanged, "graceful", result.GracefulReloadRequired)
			}
		})
		if watchErr != nil && !errors.Is(watchErr, context.Canceled) {
			logger.Warn("config.watcher_stopped", "error", watchErr.Error())
		}
	}()
	var readyCallback func() error
	if updateBoot != nil {
		readyCallback = func() error { return updateReadyMarker(updateBoot) }
	}
	mode := stringValueAtPath(settings.values, "server.mode", "production")
	publicIPv4, publicIPv6 := publicAddressSnapshot()
	if strings.EqualFold(strings.TrimSpace(settings.address), "private") {
		publicIPv4, publicIPv6 = "", ""
	}
	listenHost := serverbanner.PrimaryListenHost(publicIPv4, publicIPv6)
	listenPort := 0
	for _, port := range settings.ports {
		if port > 0 {
			listenPort = port
			break
		}
	}
	urls := startupBannerURLs(settings)
	processUser, processGroup := serverbanner.ProcessIdentity()
	operatorToken := ""
	if settings.operatorTokenCreated {
		operatorToken = settings.operatorToken
	}
	support.ColorEnabled = support.ResolveColor(stringValueAtPath(settings.values, "terminal.color", "auto"))
	if err := serverbanner.PrintServerStartupBanner(serverbanner.ServerBannerInfo{
		AppName: stringValueAtPath(settings.values, "branding.title", "casai"), Version: support.Version,
		Mode: mode, Debugging: settings.debugEnabled, User: processUser, Group: processGroup,
		ListeningHost: listenHost, ListeningPort: listenPort, URLs: urls,
		OperatorToken: operatorToken,
		StartedAt:     time.Now(), Timezone: resolveServerTimeZone(os.Getenv, nil),
		Language:    stringValueAtPath(settings.values, "i18n.default_language", "en"),
		OutputEmoji: boolValueAtPath(settings.values, "terminal.emoji", true),
	}); err != nil {
		return fmt.Errorf("print server startup banner: %w", err)
	}
	logger.Info("Listening on", "address", settings.address, "port", listenPort)
	logger.Info("Mode", "mode", mode)
	valuesForLifecycle := func() map[string]any { return configState.Snapshot().Values }
	lifecycleNotifier := servercontact.NewAdminNotifier(valuesForLifecycle, smtpRuntime)
	serveErr := serveListenersUntilSignal(serverContext, listeners, settings.ports, tlsConfig, tlsSettings, settings.rootHealthAlias, stats, handler,
		durationValueAtPath(configState.Snapshot().Values, "limit.timeout.read", 30*time.Second),
		durationValueAtPath(configState.Snapshot().Values, "limit.timeout.write", 30*time.Second), readyCallback,
		func() {
			logger.Info("server.started", "version", support.Version, "mode", mode)
			if notificationEventEnabled(valuesForLifecycle(), "startup") {
				if err := sendLifecycleEmail(context.Background(), lifecycleNotifier, settings.directories.Config, valuesForLifecycle(), "startup", ""); err != nil {
					logger.Warn("startup notification could not be sent")
				}
			}
		},
		func(reason string) {
			if updateRestart.Load() {
				reason = "update restart"
			}
			logger.Info("server.stopped", "reason", reason)
			if notificationEventEnabled(valuesForLifecycle(), "shutdown") {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := sendLifecycleEmail(ctx, lifecycleNotifier, settings.directories.Config, valuesForLifecycle(), "shutdown", reason); err != nil {
					logger.Warn("shutdown notification could not be sent")
				}
			}
		})
	stopWatching()
	<-watchDone
	if updateRestart.Load() {
		// The update task requests a graceful shutdown only after checksum verification and staging.
		// Preserve the supervisor restart contract's EX_TEMPFAIL code.
		return commandError{code: 75, err: errors.New("verified update staged; supervisor restart requested")}
	}
	return serveErr
}

func smtpConfigurationChanged(keys []string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, "notify.email.") {
			return true
		}
	}
	return false
}

func sendLifecycleEmail(ctx context.Context, notifier *servercontact.AdminNotifier, configDirectory string, values map[string]any, template, reason string) error {
	if notifier == nil || !notifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
		return nil
	}
	fqdn := strings.TrimSpace(resolvedFQDN())
	if fqdn == "" || strings.Contains(fqdn, "{") {
		_, fqdn, _ = GetURLVars(nil)
	}
	if fqdn == "" {
		return errors.New("lifecycle email is unavailable")
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("resolve lifecycle hostname: %w", err)
	}
	appName := stringValueAtPath(values, "branding.title", "casai")
	mode := stringValueAtPath(values, "server.mode", "production")
	now := time.Now().UTC()
	appURL, _ := BuildStartupURL("/server")
	variables := map[string]string{
		"app_name": appName, "app_url": appURL, "fqdn": fqdn, "hostname": hostname,
		"version": support.Version, "mode": mode, "timestamp": formatOperatorEmailTimestamp(values, now),
		"year": strconv.Itoa(now.Year()), "notification_reply_to": stringValueAtPath(values, "notify.email.reply_to", ""),
		"reason": reason, "app": appName, "host": fqdn, "time": formatOperatorEmailTimestamp(values, now), "url": appURL,
	}
	locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	subject := i18n.TranslateFormat(locale, "email."+template+".subject", variables)
	body := i18n.TranslateFormat(locale, "email."+template+".body", variables)
	subject, body, err = renderBackupEmailTemplate(configDirectory, template, subject, body, variables)
	if err != nil {
		return err
	}
	webhookEvent, ok := lifecycleWebhookEvent(template)
	if !ok {
		return fmt.Errorf("lifecycle notification template %q has no webhook event", template)
	}
	return notifier.SendAdminEvent(ctx, webhookEvent, subject, body)
}

func lifecycleWebhookEvent(template string) (string, bool) {
	switch template {
	case "startup":
		return "server.started", true
	case "shutdown":
		return "server.stopped", true
	default:
		return "", false
	}
}

func maintenanceWebhookEvent(event string) (string, bool) {
	switch event {
	case "maintenance_entered":
		return "server.maintenance_entered", true
	case "maintenance_recovered":
		return "server.maintenance_exited", true
	case "self_healing_exhausted":
		return "server.self_healing_exhausted", true
	default:
		return "", false
	}
}

func securityAlertEmailVariables(values map[string]any, event, ip, details string, now time.Time) map[string]string {
	appName := stringValueAtPath(values, "branding.title", "casai")
	fqdn := strings.TrimSpace(resolvedFQDN())
	if fqdn == "" || strings.Contains(fqdn, "{") {
		_, fqdn, _ = GetURLVars(nil)
	}
	appURL, _ := BuildStartupURL("/server")
	return map[string]string{
		"app": appName, "app_name": appName, "app_url": appURL,
		"fqdn": fqdn, "host": fqdn, "event": event, "ip": ip, "details": details,
		"time":      formatOperatorEmailTimestamp(values, now),
		"timestamp": formatOperatorEmailTimestamp(values, now),
		"year":      strconv.Itoa(now.UTC().Year()), "url": appURL,
		"notification_reply_to": stringValueAtPath(values, "notify.email.reply_to", ""),
	}
}

type configuredIPBlock struct {
	CIDR        string
	Description string
}

func securityAlertEmailEnabled(values map[string]any, event string) bool {
	if event == "IP blocked" {
		return notificationEventEnabled(values, "ip_blocked")
	}
	if event == "Request flood" || event == "API abuse" {
		return true
	}
	return true
}

func hasConfigChange(changed []string, key string) bool {
	for _, candidate := range changed {
		if candidate == key {
			return true
		}
	}
	return false
}

func sendSecurityAlertEmail(ctx context.Context, notifier *servercontact.AdminNotifier, configDirectory string, values map[string]any, event, ip, details string) error {
	if notifier == nil || !notifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
		return nil
	}
	variables := securityAlertEmailVariables(values, event, ip, details, time.Now().UTC())
	locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
	if err != nil {
		locale, err = i18n.Load("en")
		if err != nil {
			return fmt.Errorf("load fallback notification locale: %w", err)
		}
	}
	subject := i18n.TranslateFormat(locale, "email.security_alert.subject", variables)
	body := i18n.TranslateFormat(locale, "email.security_alert.body", variables)
	renderedSubject, renderedBody, err := renderBackupEmailTemplate(configDirectory, "security_alert", subject, body, variables)
	if err != nil {
		return err
	}
	webhookEvent, ok := securityWebhookEvent(event)
	if !ok {
		return fmt.Errorf("security notification event %q has no webhook event", event)
	}
	return notifier.SendAdminEvent(ctx, webhookEvent, renderedSubject, renderedBody)
}

func securityWebhookEvent(event string) (string, bool) {
	switch event {
	case "IP blocked":
		return "security.ip_blocked", true
	case "Request flood":
		return "abuse.request_flood", true
	case "API abuse":
		return "abuse.api_abuse", true
	default:
		return "", false
	}
}

func configuredIPBlockAdditions(previous, current map[string]any) []configuredIPBlock {
	old := configuredIPBlocks(valueAtPath(previous, "security.ip_block.addresses"))
	newEntries := configuredIPBlocks(valueAtPath(current, "security.ip_block.addresses"))
	added := make([]configuredIPBlock, 0, len(newEntries))
	for _, entry := range newEntries {
		if _, exists := old[entry.CIDR]; !exists {
			added = append(added, entry)
		}
	}
	return added
}

func configuredIPBlocks(value any) map[string]configuredIPBlock {
	entries, ok := value.([]any)
	if !ok {
		return nil
	}
	result := make(map[string]configuredIPBlock, len(entries))
	for _, raw := range entries {
		var cidr, description string
		switch entry := raw.(type) {
		case string:
			cidr = entry
		case map[string]any:
			cidr, _ = entry["cidr"].(string)
			description, _ = entry["description"].(string)
		default:
			continue
		}
		canonical, ok := canonicalIPBlockCIDR(cidr)
		if !ok {
			continue
		}
		result[canonical] = configuredIPBlock{CIDR: canonical, Description: strings.TrimSpace(description)}
	}
	return result
}

func canonicalIPBlockCIDR(value string) (string, bool) {
	if prefix, err := netip.ParsePrefix(strings.TrimSpace(value)); err == nil {
		return prefix.Masked().String(), true
	}
	address, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		return "", false
	}
	address = address.Unmap()
	bits := 128
	if address.Is4() {
		bits = 32
	}
	return netip.PrefixFrom(address, bits).String(), true
}

func configuredIPBlockEmailNotices(previous, current, values map[string]any) []configuredIPBlock {
	if !securityAlertEmailEnabled(values, "IP blocked") {
		return nil
	}
	return configuredIPBlockAdditions(previous, current)
}

func notifyConfiguredIPBlockAdditions(ctx context.Context, logger *slog.Logger, notifier *servercontact.AdminNotifier, configDirectory string, previous, current map[string]any) {
	added := configuredIPBlockAdditions(previous, current)
	values := current
	for _, entry := range added {
		reason := entry.Description
		if reason == "" {
			reason = "Configured permanent IP block"
		}
		logger.Warn("security.ip_blocked", "ip", entry.CIDR, "reason", reason, "source", "configuration")
	}
	for _, entry := range configuredIPBlockEmailNotices(previous, current, values) {
		details := entry.Description
		if details == "" {
			details = "A permanent IP block was added to configuration."
		}
		if err := sendSecurityAlertEmail(ctx, notifier, configDirectory, values, "IP blocked", entry.CIDR, details); err != nil {
			logger.Warn("security.ip_blocked.notification_failed", "ip", entry.CIDR)
		}
	}
}

func formatOperatorEmailTimestamp(values map[string]any, at time.Time) string {
	language := stringValueAtPath(values, "i18n.default_language", "en")
	return i18n.FormatTimeInZone(at, language, resolveServerTimeZone(os.Getenv, nil))
}

func operatorEmailText(locale i18n.Locale, template string, variables map[string]string) (string, string, error) {
	subjectKey := "email." + template + ".subject"
	bodyKey := "email." + template + ".body"
	subject := i18n.TranslateFormat(locale, subjectKey, variables)
	body := i18n.TranslateFormat(locale, bodyKey, variables)
	if subject == subjectKey || body == bodyKey {
		return "", "", fmt.Errorf("embedded translation for %s is unavailable", template)
	}
	return subject, body, nil
}

func formatDiskBytes(value uint64, language string) string {
	const unit = uint64(1024)
	if value < unit {
		return fmt.Sprintf("%s B", i18n.FormatNumber(float64(value), language))
	}
	amount := float64(value)
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	index := -1
	for amount >= float64(unit) && index+1 < len(units) {
		amount /= float64(unit)
		index++
	}
	return fmt.Sprintf("%s %s", i18n.FormatNumber(amount, language), units[index])
}

func certificatesForReminder(acme *acmeManager, tlsConfig *tls.Config) []*x509.Certificate {
	certificates := make([]*x509.Certificate, 0)
	if acme != nil {
		if certificate := acme.currentCertificate(); certificate != nil {
			leaf := certificate.Leaf
			if leaf == nil && len(certificate.Certificate) > 0 {
				leaf, _ = x509.ParseCertificate(certificate.Certificate[0])
			}
			if leaf != nil {
				certificates = append(certificates, leaf)
			}
		}
	}
	if tlsConfig != nil {
		for _, certificate := range tlsConfig.Certificates {
			leaf := certificate.Leaf
			if leaf == nil && len(certificate.Certificate) > 0 {
				leaf, _ = x509.ParseCertificate(certificate.Certificate[0])
			}
			if leaf != nil {
				certificates = append(certificates, leaf)
			}
		}
	}
	return certificates
}

func sendSSLExpiryReminders(ctx context.Context, store *sslReminderStore, certificates []*x509.Certificate, notifier *servercontact.AdminNotifier, configDirectory string, values map[string]any, logger *slog.Logger) error {
	if store == nil {
		return errors.New("SSL reminder state is unavailable")
	}
	now := time.Now().UTC()
	for _, certificate := range certificates {
		leaf, fingerprint, valid := sslCertificateLeaf(certificate)
		if !valid {
			continue
		}
		days := sslExpiryDays(now, leaf.NotAfter)
		if days != 30 && days != 14 && days != 7 && days != 3 && days != 1 {
			continue
		}
		for _, domain := range sslCertificateDomains(leaf) {
			key := fmt.Sprintf("%s|%s|%d", fingerprint, domain, days)
			claimed, err := store.markOnce(key)
			if err != nil {
				return err
			}
			if !claimed {
				continue
			}
			logger.Warn("ssl.certificate_expiring", "fqdn", domain, "expires_in_days", days)
			if days > 7 || !notificationEventEnabled(values, "ssl_expiring") {
				continue
			}
			if notifier == nil || !smtpRuntimeFromNotifier(notifier, values) {
				continue
			}
			if err := sendSSLTemplateNotice(ctx, notifier, configDirectory, values, "ssl_expiring", domain, days, leaf.NotAfter); err != nil {
				logger.Warn("ssl.expiring_notification_failed", "fqdn", domain)
			}
		}
	}
	return nil
}

func smtpRuntimeFromNotifier(notifier *servercontact.AdminNotifier, values map[string]any) bool {
	return notifier != nil && notifier.Available(values)
}

func sendSSLTemplateNotice(ctx context.Context, notifier *servercontact.AdminNotifier, configDirectory string, values map[string]any, template, domain string, days int, expiry time.Time) error {
	if notifier == nil || !notifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
		return nil
	}
	appName := stringValueAtPath(values, "branding.title", "casai")
	fqdn := strings.TrimSpace(resolvedFQDN())
	if fqdn == "" {
		_, fqdn, _ = GetURLVars(nil)
	}
	appURL, _ := BuildStartupURL("/server")
	locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	now := time.Now().UTC()
	zone := resolveServerTimeZone(os.Getenv, nil)
	localizedTime := i18n.FormatTimeInZone(now, locale.Meta.Code, zone)
	expiryDate := i18n.FormatTimeInZone(expiry, locale.Meta.Code, zone)
	variables := map[string]string{
		"app": appName, "app_name": appName, "host": fqdn, "fqdn": domain, "time": localizedTime,
		"timestamp": formatOperatorEmailTimestamp(values, now), "expires_in": strconv.Itoa(days), "expiry_date": expiryDate,
		"valid_until": expiryDate, "url": appURL, "app_url": appURL,
		"notification_reply_to": stringValueAtPath(values, "notify.email.reply_to", ""),
	}
	subject, body, err := operatorEmailText(locale, template, variables)
	if err != nil {
		return err
	}
	subject, body, err = renderBackupEmailTemplate(configDirectory, template, subject, body, variables)
	if err != nil {
		return err
	}
	webhookEvent, ok := sslWebhookEvent(template)
	if !ok {
		return fmt.Errorf("SSL notification template %q has no webhook event", template)
	}
	return notifier.SendAdminEvent(ctx, webhookEvent, subject, body)
}

func sslWebhookEvent(template string) (string, bool) {
	switch template {
	case "ssl_expiring":
		return "ssl.expiring", true
	case "ssl_renewed":
		return "ssl.renewed", true
	case "ssl_renewal_failed":
		return "ssl.renewal_failed", true
	default:
		return "", false
	}
}

func probeSMTPRuntime(parent context.Context, runtime *servercontact.SMTPRuntime, values map[string]any) (string, string, bool) {
	if runtime == nil {
		return "", "", false
	}
	fqdn := resolvedFQDN()
	if fqdn == "" {
		_, fqdn, _ = GetURLVars(nil)
	}
	ipv4, _ := publicAddressSnapshot()
	candidates := servercontact.SMTPDetectionCandidates(fqdn, ipv4)
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	return runtime.Probe(ctx, values, candidates)
}

func logSMTPVerificationPolicy(logger *slog.Logger, values map[string]any) {
	host := strings.TrimSpace(stringValueAtPath(values, "notify.email.smtp.host", ""))
	mode := strings.ToLower(strings.TrimSpace(stringValueAtPath(values, "notify.email.smtp.tls.mode", "auto")))
	if host == "" || mode == "none" {
		return
	}
	address, err := netip.ParseAddr(strings.Trim(host, "[]"))
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	if err == nil && (address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() || address.Is4() && cgnat.Contains(address)) {
		logger.Info("SMTP host " + host + " is a private address: TLS certificate verification skipped")
	}
}

func schedulerConfigurationChanged(keys []string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, "scheduler.") || key == "security.blocklists.enabled" {
			return true
		}
	}
	return false
}

func acmeConfigChanged(keys []string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, "ssl.letsencrypt.") {
			return true
		}
	}
	return false
}

func applyLiveSchedulerConfiguration(ctx context.Context, engine *serverscheduler.Scheduler, values map[string]any) error {
	timezoneName := stringValueAtPath(values, "scheduler.timezone", "America/New_York")
	location, err := time.LoadLocation(timezoneName)
	if err != nil {
		location, err = time.LoadLocation("America/New_York")
		if err != nil {
			location = time.UTC
		}
	}
	if current := engine.Location(); current.String() != location.String() {
		if err := engine.SetLocation(ctx, location); err != nil {
			return err
		}
	}
	for _, current := range engine.Tasks() {
		if current.ID == "blocklist_update" {
			continue
		}
		definition, found := schedulerDefinition(current.ID)
		if !found || !schedulerTaskEnabledConfigurable(current.ID) {
			continue
		}
		prefix := "scheduler." + current.ID
		updated := current
		updated.Enabled = boolValueAtPath(values, prefix+".enabled", definition.Enabled)
		updated.Expression = stringValueAtPath(values, prefix+".schedule", current.Expression)
		schedule, err := serverscheduler.ParseSchedule(updated.Expression)
		if err != nil {
			return fmt.Errorf("invalid %s.schedule", prefix)
		}
		updated.Schedule = schedule
		updated.Timeout = serverscheduler.DefaultTimeoutForSchedule(schedule, engine.Location(), time.Now())
		if err := engine.ConfigureTask(ctx, updated); err != nil {
			return err
		}
	}
	if task, found := engine.ModeBoundTemplate("blocklist_update"); found {
		definition, _ := schedulerDefinition(task.ID)
		prefix := "scheduler." + task.ID
		task.Enabled = boolValueAtPath(values, prefix+".enabled", definition.Enabled)
		task.Expression = stringValueAtPath(values, prefix+".schedule", task.Expression)
		schedule, err := serverscheduler.ParseSchedule(task.Expression)
		if err != nil {
			return fmt.Errorf("invalid %s.schedule", prefix)
		}
		task.Schedule = schedule
		task.Timeout = serverscheduler.DefaultTimeoutForSchedule(schedule, engine.Location(), time.Now())
		featureActive := boolValueAtPath(values, "security.blocklists.enabled", true)
		if err := engine.ConfigureModeBoundTask(ctx, task, featureActive); err != nil {
			return err
		}
	}
	return nil
}

func configuredSiteAnnouncements(value any) []web.SiteAnnouncement {
	var entries []any
	switch list := value.(type) {
	case []any:
		entries = list
	case []map[string]any:
		entries = make([]any, len(list))
		for index := range list {
			entries[index] = list[index]
		}
	default:
		return nil
	}
	result := make([]web.SiteAnnouncement, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for index, entry := range entries {
		fields, ok := entry.(map[string]any)
		if !ok {
			slog.Warn("web.announcement_invalid", "position", index+1, "reason", "not_a_map")
			continue
		}
		id, _ := fields["id"].(string)
		if !web.ValidAnnouncementID(id) {
			slog.Warn("web.announcement_invalid", "position", index+1, "reason", "invalid_id")
			continue
		}
		if _, duplicate := seen[id]; duplicate {
			slog.Warn("web.announcement_invalid", "position", index+1, "reason", "duplicate_id")
			continue
		}
		seen[id] = struct{}{}
		kind, _ := fields["type"].(string)
		if kind == "" {
			kind = "info"
		}
		if kind != "info" && kind != "warning" && kind != "error" && kind != "success" {
			slog.Warn("web.announcement_invalid", "position", index+1, "reason", "invalid_type")
			continue
		}
		start, validStart := parseAnnouncementTime(fields["start"])
		end, validEnd := parseAnnouncementTime(fields["end"])
		if !validStart || !validEnd || !end.IsZero() && !start.IsZero() && !end.After(start) {
			slog.Warn("web.announcement_invalid", "position", index+1, "reason", "invalid_window")
			continue
		}
		title, _ := fields["title"].(string)
		message, _ := fields["message"].(string)
		dismissible, _ := fields["dismissible"].(bool)
		result = append(result, web.SiteAnnouncement{ID: id, Type: kind, Title: title, Message: message, Start: start, End: end, Dismissible: dismissible})
	}
	return result
}

func parseAnnouncementTime(value any) (time.Time, bool) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return time.Time{}, true
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func startupBannerURLs(settings serverSettings) []string {
	basePath := strings.TrimSpace(stringValueAtPath(settings.values, "server.base_path", "/"))
	if basePath == "/" {
		basePath = ""
	}
	base, ok := BuildStartupURL(basePath)
	if !ok {
		return nil
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Hostname() == "" {
		return []string{base}
	}
	hosts := []string{parsed.Hostname()}
	activeURLResolver.RLock()
	if activeURLResolver.value != nil && len(activeURLResolver.value.domainHosts) > 0 {
		hosts = append([]string(nil), activeURLResolver.value.domainHosts...)
	}
	activeURLResolver.RUnlock()
	type listenerURL struct {
		scheme string
		port   int
	}
	listeners := []listenerURL{{scheme: parsed.Scheme}}
	if len(settings.ports) >= 2 {
		listeners = listeners[:0]
		if settings.ports[0] > 0 {
			listeners = append(listeners, listenerURL{scheme: "http", port: settings.ports[0]})
		}
		if settings.ports[1] > 0 {
			listeners = append(listeners, listenerURL{scheme: "https", port: settings.ports[1]})
		}
	}
	urls := make([]string, 0, len(hosts)*len(listeners))
	for _, hostname := range hosts {
		rawHost := strings.Trim(hostname, "[]")
		for _, listener := range listeners {
			copyURL := *parsed
			copyURL.Scheme = listener.scheme
			copyURL.Host = rawHost
			port := listener.port
			defaultPort := 80
			if listener.scheme == "https" {
				defaultPort = 443
			}
			if port == 0 {
				port, _ = strconv.Atoi(parsed.Port())
			}
			if port != 0 && port != defaultPort {
				copyURL.Host = net.JoinHostPort(rawHost, strconv.Itoa(port))
			} else if address, parseErr := netip.ParseAddr(rawHost); parseErr == nil && address.Is6() {
				copyURL.Host = "[" + rawHost + "]"
			}
			urls = append(urls, copyURL.String())
		}
	}
	return urls
}

func configuredLokiURL(values map[string]any) string {
	return strings.TrimSpace(stringValueAtPath(values, "metric.loki.url", ""))
}

func startServerScheduler(settings serverSettings, store, userStore *database.Store, monitor *HealthMonitor, geoIPManager *geoip.Manager, blocklistManager *blocklist.Manager, acme *acmeManager, pgpManager *security.PGPManager, pgpPublisher *PGPKeyserverPublisher, pgpKeyservers []string, metricsRuntime *servermetrics.Metrics, listeners []net.Listener, tlsConfig *tls.Config, currentValues func() map[string]any, smtpRuntime *servercontact.SMTPRuntime, startedElevated bool, requestUpdateRestart func(), manualRunTaskID string, warmDatasetCache func(context.Context) error, backgroundContext context.Context, backgroundWork *sync.WaitGroup) (*serverscheduler.Scheduler, *os.File, error) {
	if store == nil {
		return nil, nil, errors.New("scheduler requires the server database")
	}
	if smtpRuntime == nil {
		smtpRuntime = servercontact.NewSMTPRuntime()
		probeSMTPRuntime(context.Background(), smtpRuntime, settings.values)
	}
	configuredTimezone := stringValueAtPath(settings.values, "scheduler.timezone", "America/New_York")
	locationName := configuredTimezone
	location, err := time.LoadLocation(locationName)
	if err != nil {
		locationName = "America/New_York"
		location, err = time.LoadLocation(locationName)
		if err != nil {
			locationName = "UTC"
			location = time.UTC
		}
	}
	logFile, err := os.OpenFile(filepath.Join(settings.directories.Log, "scheduler.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open scheduler log: %w", err)
	}
	if err := logFile.Chmod(0o600); err != nil {
		_ = logFile.Close()
		return nil, nil, fmt.Errorf("protect scheduler log: %w", err)
	}
	logger := slog.New(slog.NewJSONHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if locationName != configuredTimezone {
		logger.Warn("invalid scheduler timezone; using fallback", "key", "scheduler.timezone", "configured", configuredTimezone, "fallback", locationName)
	}
	var nodeIDBytes [16]byte
	if _, err := rand.Read(nodeIDBytes[:]); err != nil {
		_ = logFile.Close()
		return nil, nil, fmt.Errorf("generate scheduler node id: %w", err)
	}
	recorder, err := serverscheduler.NewDatabaseRecorder(store, fmt.Sprintf("server:%x", nodeIDBytes[:]), location)
	if err != nil {
		_ = logFile.Close()
		return nil, nil, err
	}
	recorder.SetProcessAlive(serverPIDProcessRunning)
	engine := serverscheduler.New(location, recorder, logger)
	engine.SetErrorFormatter(func(taskErr error) string {
		return schedulerAuditError(taskErr, currentValues())
	})
	schedules := make(map[string]string)
	enabled := make(map[string]bool)
	for _, definition := range serverscheduler.BuiltInDefinitions() {
		key := "scheduler." + definition.ID
		schedule := definition.DefaultSchedule
		if schedulerTaskScheduleConfigurable(definition.ID) {
			schedule = stringValueAtPath(settings.values, key+".schedule", definition.DefaultSchedule)
		}
		if schedule == "{random}" || schedule == "" && definition.DefaultSchedule == "" {
			schedule, err = serverscheduler.RandomizedSchedule(definition.ID)
			if err != nil {
				_ = logFile.Close()
				return nil, nil, err
			}
			if err := config.WriteEffectiveConfigValue(settings.directories.Config, key+".schedule", schedule, settings.sources[key+".schedule"]); err != nil {
				_ = logFile.Close()
				return nil, nil, fmt.Errorf("persist randomized %s schedule: %w", definition.ID, err)
			}
		}
		schedules[definition.ID] = schedule
		if value, ok := valueAtPath(settings.values, key+".enabled").(bool); ok && schedulerTaskEnabledConfigurable(definition.ID) {
			enabled[definition.ID] = value
		} else {
			enabled[definition.ID] = definition.Enabled
		}
	}
	handlers := make(map[string]func(context.Context) error)
	backupAuditMu := sync.Mutex{}
	backupFailureAudited := make(map[string]bool)
	complianceEnabled := len(enabledComplianceStandards(settings.values)) > 0
	backupRetention := backup.RetentionPolicy{
		MaxBackups:  integerValueAtPath(settings.values, "backup.retention.daily", 1),
		KeepWeekly:  integerValueAtPath(settings.values, "backup.retention.weekly", 0),
		KeepMonthly: integerValueAtPath(settings.values, "backup.retention.monthly", 0),
		KeepYearly:  integerValueAtPath(settings.values, "backup.retention.yearly", 0),
		Warn:        func(message string) { logger.Warn(message) },
	}
	backupSource := settings.sources["backup.dir"]
	if smtpRuntime == nil {
		smtpRuntime = servercontact.NewSMTPRuntime()
		probeSMTPRuntime(context.Background(), smtpRuntime, settings.values)
	}
	backupNotifier := servercontact.NewAdminNotifier(currentValues, smtpRuntime)
	if err := notifyStagedUpdateNotice(settings, filepath.Join(settings.directories.Data, "update", "update_staged.notice")); err != nil {
		logger.Warn("staged update notification could not be sent")
	}
	var databaseNotificationState operatorEventTracker
	var databaseDegradedLogState operatorEventTracker
	notifyDatabaseProblem := func(notifyContext context.Context, cause error) {
		now := time.Now().UTC()
		values := currentValues()
		shouldSend, since := databaseNotificationState.failure("database", now, 3, 24*time.Hour, true)
		safeError := safeDatabaseError(cause, values)
		message := "Database degraded: the remote database is unreachable (" + safeError + "); running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns."
		logger.Error(message)
		fmt.Fprintln(os.Stderr, "ERROR "+message)
		databaseDegradedLogState.sent("database", now)
		if !shouldSend || !smtpRuntime.SMTPAvailability(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
			return
		}
		appName := stringValueAtPath(values, "branding.title", "casai")
		fqdn := resolvedFQDN()
		if fqdn == "" {
			_, fqdn, _ = GetURLVars(nil)
		}
		locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
		if err != nil {
			locale, _ = i18n.Load("en")
		}
		appURL, _ := BuildStartupURL("/server")
		variables := map[string]string{
			"app": appName, "app_name": appName, "host": fqdn,
			"time":  i18n.FormatTimeInZone(now, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil)),
			"since": i18n.FormatTimeInZone(since, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil)),
			"error": safeError, "url": appURL,
		}
		subject, body, templateErr := operatorEmailText(locale, "database_error", variables)
		if templateErr == nil {
			subject, body, templateErr = renderBackupEmailTemplate(settings.directories.Config, "database_error", subject, body, variables)
		}
		if templateErr == nil {
			if notifyContext == nil {
				notifyContext = context.Background()
			}
			sendContext, cancel := context.WithTimeout(notifyContext, 15*time.Second)
			if sendErr := backupNotifier.SendAdminEvent(sendContext, "db.degraded", subject, body); sendErr != nil {
				logger.Warn("database.error_notification_failed")
			}
			cancel()
		}
		databaseNotificationState.sent("database", now)
	}
	if store != nil {
		store.SetMirrorDegradedHandler(notifyDatabaseProblem)
		if store.MirrorState() == "degraded" {
			if err := store.RecordMirrorDegraded(context.Background()); err != nil {
				logger.Warn("database.degraded_audit_failed")
			}
			notifyDatabaseProblem(context.Background(), errors.New("remote database connection failed"))
		}
	}
	var diskNotificationState operatorEventTracker
	sslReminders := newSSLReminderStore(settings.directories.Data)
	var renewalNotices renewalNoticeLimiter
	if acme != nil {
		acme.onRenewalFailed = func(ctx context.Context, failure acmeRenewalFailure) error {
			noticeAt := time.Now().UTC()
			if !renewalNotices.CanSend(noticeAt) {
				return nil
			}
			values := currentValues()
			slog.Warn("ssl_renewal_failed", "fqdn", failure.fqdn, "error_class", failure.errorCode)
			if !notificationEventEnabled(values, "ssl_renewal_failed") {
				return nil
			}
			if !backupNotifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
				return nil
			}
			expiresIn := "unknown"
			expiryDate := "unknown"
			if failure.expiresAt != nil {
				expiryDate = formatOperatorEmailTimestamp(values, *failure.expiresAt)
				remaining := time.Until(*failure.expiresAt)
				if remaining < 0 {
					remaining = 0
				}
				expiresIn = strconv.Itoa(int((remaining + 24*time.Hour - 1) / (24 * time.Hour)))
			}
			appName := stringValueAtPath(values, "branding.title", "casai")
			nextRetry := "unknown"
			if expression := schedules["ssl_renewal"]; expression != "" {
				if schedule, scheduleErr := serverscheduler.ParseSchedule(expression); scheduleErr == nil {
					location, locationErr := time.LoadLocation(stringValueAtPath(values, "scheduler.timezone", "America/New_York"))
					if locationErr != nil {
						location = time.UTC
					}
					nextRetry = formatOperatorEmailTimestamp(values, schedule.Next(time.Now().UTC(), location))
				}
			}
			variables := map[string]string{
				"app_name": appName, "fqdn": failure.fqdn, "error": failure.errorCode,
				"expires_in": expiresIn, "expiry_date": expiryDate,
				"next_retry": nextRetry,
				"app_url":    func() string { value, _ := BuildStartupURL("/server"); return value }(),
				"timestamp":  formatOperatorEmailTimestamp(values, time.Now().UTC()),
			}
			locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
			if localeErr != nil {
				locale, _ = i18n.Load("en")
			}
			localized := map[string]string{"app": appName, "host": failure.fqdn, "time": variables["timestamp"], "domain": failure.fqdn, "error": failure.errorCode, "expires_in": expiresIn, "expiry_date": expiryDate, "next_retry": nextRetry, "url": variables["app_url"]}
			subject := i18n.TranslateFormat(locale, "email.ssl_renewal_failed.subject", map[string]string{"app": appName})
			body := i18n.TranslateFormat(locale, "email.ssl_renewal_failed.body", localized)
			renderedSubject, renderedBody, renderErr := renderBackupEmailTemplate(settings.directories.Config, "ssl_renewal_failed", subject, body, variables)
			if renderErr != nil {
				return renderErr
			}
			renewalNotices.MarkAttempted(noticeAt)
			if err := backupNotifier.SendAdminEvent(ctx, "ssl.renewal_failed", renderedSubject, renderedBody); err != nil {
				return err
			}
			return nil
		}
		acme.onRenewalSuccess = func(ctx context.Context, certificate *tls.Certificate) {
			renewalNotices.Reset()
			if certificate == nil || certificate.Leaf == nil {
				return
			}
			domains := sslCertificateDomains(certificate.Leaf)
			if err := sslReminders.clearDomains(domains); err != nil {
				logger.Warn("ssl.expiry_reminder_state_reset_failed")
			}
			values := currentValues()
			if !notificationEventEnabled(values, "ssl_renewed") || !smtpRuntime.SMTPAvailability(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
				return
			}
			for _, domain := range domains {
				if err := sendSSLTemplateNotice(ctx, backupNotifier, settings.directories.Config, values, "ssl_renewed", domain, sslExpiryDays(time.Now().UTC(), certificate.Leaf.NotAfter), certificate.Leaf.NotAfter); err != nil {
					logger.Warn("ssl.renewed_notification_failed", "fqdn", domain)
				}
			}
		}
	}
	var backupFailureNoticeLimiter taskNotificationLimiter
	backupRuntime, backupErr := backup.NewRuntime(backup.RuntimeOptions{
		Primary: settings.directories.Backup, ConfigDir: settings.directories.Config,
		DataDir: settings.directories.Data, CacheDir: settings.directories.Cache,
		Project: "casai", InternalName: "casai", AppVersion: support.Version,
		SourceDriver: settings.databaseDriver, DatabasePath: settings.databaseURL,
		Password:   []byte(stringValueAtPath(settings.values, "backup.encryption.password", "")),
		Compliance: complianceEnabled, Retention: backupRetention,
		RetentionValue: stringValueAtPath(settings.values, "backup.retention.max_size", "10%"),
		CurrentValues:  currentValues, Store: store, Values: settings.values,
		Notify: func(ctx context.Context, event, subject, body string) error {
			taskID, scheduledFailure := scheduledBackupFailureTask(ctx, event)
			if scheduledFailure && !backupFailureNoticeLimiter.CanSend(taskID, time.Now().UTC()) {
				return nil
			}
			values := currentValues()
			notificationEvent := "backup_failed"
			messageKey := "notice.backup_failed"
			subjectKey := "notice.backup_failed_subject"
			templateName := "backup_failed"
			if event == "backup_complete" {
				notificationEvent = "backup_complete"
				messageKey = "notice.backup_complete"
				subjectKey = "notice.backup_complete_subject"
				templateName = "backup_complete"
			}
			if !notificationEventEnabled(values, notificationEvent) {
				return nil
			}
			if !backupNotifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
				return nil
			}
			fqdn := resolvedFQDN()
			if fqdn == "" || strings.Contains(fqdn, "{") {
				_, fqdn, _ = GetURLVars(nil)
			}
			locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
			if localeErr != nil {
				return localeErr
			}
			message := i18n.TranslateFormat(locale, messageKey, map[string]string{
				"app": "casai", "host": fqdn, "reason": event, "details": body,
			})
			localizedSubject := i18n.TranslateFormat(locale, subjectKey, map[string]string{"app": "casai", "host": fqdn})
			appURL, _ := BuildStartupURL("/server")
			appName := stringValueAtPath(values, "branding.title", "casai")
			filename, size := backupNoticeFileDetails(body)
			variables := map[string]string{
				"app_name":              appName,
				"app_url":               appURL,
				"fqdn":                  fqdn,
				"notification_reply_to": stringValueAtPath(values, "notify.email.reply_to", ""),
				"timestamp":             formatOperatorEmailTimestamp(values, time.Now().UTC()),
				"year":                  strconv.Itoa(time.Now().UTC().Year()),
				"filename":              filename,
				"size":                  size,
				"error":                 body,
			}
			renderedSubject, renderedBody, renderErr := renderBackupEmailTemplate(
				settings.directories.Config, templateName, localizedSubject, message, variables,
			)
			if renderErr != nil {
				return renderErr
			}
			if !strings.Contains(renderedBody, appName) || fqdn != "" && !strings.Contains(renderedBody, fqdn) {
				renderedBody += fmt.Sprintf("\n\n%s (%s)", appName, fqdn)
			}
			if appURL != "" && !strings.Contains(renderedBody, appURL) {
				renderedBody += "\n" + appURL
			}
			if scheduledFailure {
				backupFailureNoticeLimiter.MarkAttempted(taskID, time.Now().UTC())
			}
			webhookEvent := "backup.failed"
			if event == "backup_complete" {
				webhookEvent = "backup.created"
			}
			if err := backupNotifier.SendAdminEvent(ctx, webhookEvent, renderedSubject, renderedBody); err != nil {
				return err
			}
			return nil
		},
		PrimaryExplicit: backupSource.Kind != "" && backupSource.Kind != "default",
		Warn:            func(message string, args ...any) { logger.Warn(message, args...) },
	})
	if backupErr != nil {
		_ = logFile.Close()
		return nil, nil, fmt.Errorf("configure scheduled backups: %w", backupErr)
	}
	cveDirectory := filepath.Join(settings.directories.Data, "security", "cve")
	trivyEnabled := boolValueAtPath(settings.values, "data.trivy.enabled", false)
	trivyDirectory := filepath.Join(settings.directories.Data, "security", "trivy")
	cveUpdater := &serverscheduler.CVEUpdater{
		Directory: cveDirectory,
		Source:    stringValueAtPath(settings.values, "data.nvd.url", "https://nvd.nist.gov/feeds/json/cve/2.0"),
		Warn:      func(message string, args ...any) { logger.Warn(message, args...) },
	}
	var cveErrMu sync.RWMutex
	var cveUpdateErr error
	if err := monitor.Register("cve_nvd", false, func(context.Context) (string, error) {
		data, dataErr := os.ReadFile(filepath.Join(cveDirectory, "nvd.json"))
		var records []json.RawMessage
		if dataErr != nil || json.Unmarshal(data, &records) != nil || len(records) == 0 {
			return "error", nil
		}
		cveErrMu.RLock()
		lastErr := cveUpdateErr
		cveErrMu.RUnlock()
		if lastErr != nil {
			var statusErr *serverscheduler.HTTPStatusError
			if errors.As(lastErr, &statusErr) && (statusErr.Status == http.StatusNotFound || statusErr.Status == http.StatusGone || statusErr.Status == http.StatusUnauthorized || statusErr.Status == http.StatusForbidden || statusErr.Status == http.StatusMethodNotAllowed) {
				return "error", nil
			}
			return "degraded", nil
		}
		marker, err := os.ReadFile(filepath.Join(cveDirectory, ".last_updated"))
		if err != nil {
			return "degraded", nil
		}
		updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
		if err != nil || time.Since(updated) > 72*time.Hour {
			return "degraded", nil
		}
		return "ok", nil
	}); err != nil {
		return nil, nil, fmt.Errorf("register CVE health check: %w", err)
	}
	var trivyErr error
	var trivyErrMu sync.RWMutex
	if trivyEnabled {
		if err := monitor.Register("trivy_db", false, func(context.Context) (string, error) {
			databasePath := filepath.Join(trivyDirectory, "trivy.db")
			info, err := os.Stat(databasePath)
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				return "error", nil
			}
			metadata, err := os.ReadFile(filepath.Join(trivyDirectory, "metadata.json"))
			if err != nil {
				return "error", nil
			}
			var value struct {
				NextUpdate time.Time `json:"NextUpdate"`
			}
			if json.Unmarshal(metadata, &value) != nil || value.NextUpdate.IsZero() {
				return "error", nil
			}
			trivyErrMu.RLock()
			lastErr := trivyErr
			trivyErrMu.RUnlock()
			if lastErr != nil {
				var statusErr *serverscheduler.HTTPStatusError
				if errors.As(lastErr, &statusErr) && (statusErr.Status == http.StatusNotFound || statusErr.Status == http.StatusGone || statusErr.Status == http.StatusUnauthorized || statusErr.Status == http.StatusForbidden || statusErr.Status == http.StatusMethodNotAllowed) {
					return "error", nil
				}
				return "degraded", nil
			}
			marker, err := os.ReadFile(filepath.Join(trivyDirectory, ".last_updated"))
			if err != nil {
				return "degraded", nil
			}
			updated, err := time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
			if err != nil || time.Since(updated) > 72*time.Hour || time.Now().After(value.NextUpdate.Add(72*time.Hour)) {
				return "degraded", nil
			}
			return "ok", nil
		}); err != nil {
			return nil, nil, fmt.Errorf("register Trivy health check: %w", err)
		}
	}
	handlers["cve_update"] = func(ctx context.Context) error {
		nvdErr := cveUpdater.Refresh(ctx)
		var trivyUpdateErr error
		if trivyEnabled {
			trivyUpdateErr = (&serverscheduler.TrivyUpdater{Directory: trivyDirectory, Source: stringValueAtPath(settings.values, "data.trivy.url", "ghcr.io/aquasecurity/trivy-db:2")}).Refresh(ctx)
			trivyErrMu.Lock()
			trivyErr = trivyUpdateErr
			trivyErrMu.Unlock()
		}
		cveErrMu.Lock()
		cveUpdateErr = nvdErr
		cveErrMu.Unlock()
		err := errors.Join(nvdErr, trivyUpdateErr)
		if nvdErr != nil {
			logger.Warn("data source update failed", "source", "cve_nvd", "error", nvdErr)
		}
		if trivyUpdateErr != nil {
			logger.Warn("data source update failed", "source", "trivy_db", "error", trivyUpdateErr)
		}
		monitor.Refresh(ctx)
		return err
	}
	handlers["update_check"] = func(ctx context.Context) error {
		channel := stringValueAtPath(settings.values, "update.branch", "stable")
		deferDuration, err := config.ParseBoundedDuration(valueAtPath(settings.values, "update.defer"), 24*time.Hour, 365*24*time.Hour)
		if err != nil {
			return fmt.Errorf("invalid update.defer duration: %w", err)
		}
		apiURL := "https://api.github.com/repos/casapps/casai/releases?per_page=100"
		buildEpoch, _ := strconv.ParseInt(support.BuildEpoch, 10, 64)
		latest, available, err := serverscheduler.CheckReleaseChannel(ctx, nil, apiURL, channel, support.Version, deferDuration, time.Now().UTC(), time.Unix(buildEpoch, 0).UTC())
		if err != nil {
			return err
		}
		previousLatest, previousAvailable := "", false
		if err := store.Read(ctx, func(query database.ReadQuerier) error {
			return query.QueryRowContext(ctx, "SELECT latest_version, available FROM update_check_state WHERE id = ?", "server").Scan(&previousLatest, &previousAvailable)
		}); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := time.Now().UTC().Unix()
		if err := store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO update_check_state (id, channel, current_version, latest_version, available, checked_at) VALUES ('server', ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET channel = excluded.channel, current_version = excluded.current_version, latest_version = excluded.latest_version, available = excluded.available, checked_at = excluded.checked_at", channel, support.Version, latest, available, now)
			return err
		}); err != nil {
			return err
		}
		if available && (!previousAvailable || previousLatest != latest) {
			autoInstall := boolValueAtPath(settings.values, "update.auto_install", false)
			if notificationEventEnabled(settings.values, "update_available") {
				body := fmt.Sprintf("casai version %s is available on the %s channel. Current version: %s.", latest, channel, support.Version)
				if err := sendUpdateEmail(ctx, backupNotifier, settings, "update_available", "Update Available - casai", body, map[string]string{"current_version": support.Version, "new_version": latest, "channel": channel}); err != nil {
					logger.Warn("update available notification could not be sent", "version", latest)
				}
			}
			if autoInstall && startedElevated && runtime.GOOS != "windows" {
				if err := serverscheduler.StageRelease(ctx, nil, apiURL, latest, filepath.Join(settings.directories.Data, "update")); err != nil {
					cleanupErr := serverscheduler.DiscardStagedRelease(filepath.Join(settings.directories.Data, "update"))
					if auditErr := recordUpdateFailureBeforeNotice(settings, latest, "checksum", "release_download_failed", func() {
						notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: latest, InstallPath: os.Args[0], FailureStage: "checksum", Reason: "release_download_failed"}
						notifyUpdateFailure(&updateBootState{rolledBack: &notice, directory: filepath.Join(settings.directories.Data, "update")}, settings)
					}); auditErr != nil {
						logger.Error("update failure audit could not be recorded", "version", latest)
						return errors.Join(err, cleanupErr, auditErr)
					}
					logger.Warn("update staging failed", "version", latest, "error", err)
					return errors.Join(err, cleanupErr)
				}
				if err := setUpdateStageOwner(settings, latest); err != nil {
					cleanupErr := serverscheduler.DiscardStagedRelease(filepath.Join(settings.directories.Data, "update"))
					if auditErr := recordUpdateFailureBeforeNotice(settings, latest, "replace", "ownership_transfer_failed", func() {
						notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: latest, InstallPath: os.Args[0], FailureStage: "replace", Reason: "ownership_transfer_failed"}
						notifyUpdateFailure(&updateBootState{rolledBack: &notice, directory: filepath.Join(settings.directories.Data, "update")}, settings)
					}); auditErr != nil {
						logger.Error("update failure audit could not be recorded", "version", latest)
						return errors.Join(err, cleanupErr, auditErr)
					}
					logger.Warn("update staging ownership failed", "version", latest, "error", err)
					return errors.Join(err, cleanupErr)
				}
				noticePath := filepath.Join(settings.directories.Data, "update", "update_staged.notice")
				notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: latest, InstallPath: os.Args[0]}
				if err := persistStagedUpdateNotice(settings, noticePath, notice); err != nil {
					return errors.Join(err, serverscheduler.DiscardStagedRelease(filepath.Join(settings.directories.Data, "update")))
				}
				manager, managerErr := serverservice.New(ctx, serverservice.Spec{ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps", BinaryPath: os.Args[0], ConfigDir: settings.directories.Config, DataDir: settings.directories.Data, CacheDir: settings.directories.Cache, LogDir: settings.directories.Log, BackupDir: settings.directories.Backup, System: settings.serverScope == "system"}, nil, nil, startedElevated)
				restartsOnFailure := managerErr == nil && (manager.Kind == serverservice.Systemd || manager.Kind == serverservice.Launchd || manager.Kind == serverservice.Runit || manager.Kind == serverservice.S6 || manager.Kind == serverservice.BSDRCD)
				if restartsOnFailure {
					logger.Warn("update staged; requesting supervisor restart", "version", latest)
				} else {
					logger.Warn("update staged; restart required to apply update", "version", latest)
				}
				noticeErr, restartErr := runStagedUpdateActions(restartsOnFailure, func() error {
					return notifyStagedUpdateNotice(settings, noticePath)
				}, func() error {
					if requestUpdateRestart == nil {
						return errors.New("update restart callback is unavailable")
					}
					requestUpdateRestart()
					return nil
				})
				if noticeErr != nil {
					logger.Warn("staged update notification could not be sent", "version", latest)
				}
				if restartErr != nil {
					return restartErr
				}
			} else {
				if autoInstall {
					reason := "not_elevated"
					if runtime.GOOS == "windows" {
						reason = "windows_service"
					}
					manualCommand := "casai --update yes"
					if settings.serverScope == "system" && runtime.GOOS != "windows" {
						manualCommand = "sudo casai --update yes"
					}
					if err := appendUpdateAudit(settings, "warn", "update.install_skipped", latest, "reason="+reason+" version="+latest); err != nil {
						return err
					}
					logger.Warn("update available", "version", latest)
					logger.Warn("automatic update installation skipped; use the manual update command", "version", latest, "reason", reason, "command", manualCommand)
				} else {
					logger.Warn("update available", "version", latest)
				}
			}
		}
		return nil
	}
	handlers["geoip_update"] = func(ctx context.Context) error {
		if geoIPManager == nil {
			return errors.New("GeoIP manager is unavailable")
		}
		err := geoIPManager.Refresh(ctx)
		monitor.Refresh(ctx)
		if err == nil {
			err = warmDatasetCache(ctx)
		}
		return err
	}
	blocklistsEnabled := boolValueAtPath(settings.values, "security.blocklists.enabled", true)
	blocklistUpdateHandler := func(ctx context.Context) error {
		values := currentValues()
		if !boolValueAtPath(values, "security.blocklists.enabled", true) || !boolValueAtPath(values, "security.blocklists.auto_update", true) {
			return nil
		}
		if blocklistManager == nil {
			return errors.New("blocklist manager is unavailable")
		}
		err := blocklistManager.Refresh(ctx, false)
		monitor.Refresh(ctx)
		if err == nil {
			err = warmDatasetCache(ctx)
		}
		return err
	}
	if blocklistsEnabled {
		handlers["blocklist_update"] = blocklistUpdateHandler
	}
	handlers["database_check"] = func(ctx context.Context) error {
		checks := []func(context.Context) (bool, error){store.CheckRemote}
		if userStore != nil {
			checks = append(checks, userStore.CheckRemote)
		}
		recovered, err := runDatabaseChecks(ctx, checks...)
		now := time.Now().UTC()
		if err == nil {
			if recovered {
				outage, replayed, conflicts := store.MirrorRecoveryStats()
				since := now.Add(-outage).UTC()
				details := fmt.Sprintf("recovery_id=%s duration=%s replayed_writes=%d conflicts=%d", since.Format(time.RFC3339Nano), outage.Round(time.Second), replayed, conflicts)
				auditTable := "audit_log"
				if settings.databaseDriver == "libsql" {
					auditTable = "srv_audit_log"
				}
				if auditErr := store.Write(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, "INSERT INTO "+auditTable+" (level, category, action, details, success) SELECT 'info', 'database', 'db.recovered', ?, 1 WHERE NOT EXISTS (SELECT 1 FROM "+auditTable+" WHERE action = 'db.recovered' AND details = ?)", details, details)
					return err
				}); auditErr != nil {
					return auditErr
				}
				logger.Info("Database connection recovered, mirror synced", "duration", outage.Round(time.Second).String(), "replayed_writes", replayed, "conflicts", conflicts)
				notifyRecovery, claimErr := store.ClaimMirrorRecoveryNotification(ctx)
				if claimErr != nil {
					return claimErr
				}
				if userStore != nil {
					if ackErr := userStore.AcknowledgeMirrorRecovery(ctx); ackErr != nil {
						return ackErr
					}
				}
				values := currentValues()
				if notifyRecovery && smtpRuntime.SMTPAvailability(values) && strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) != "" {
					locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
					if localeErr != nil {
						locale, _ = i18n.Load("en")
					}
					appName := stringValueAtPath(values, "branding.title", "casai")
					fqdn := resolvedFQDN()
					if fqdn == "" {
						_, fqdn, _ = GetURLVars(nil)
					}
					appURL, _ := BuildStartupURL("/server")
					variables := map[string]string{
						"app": appName, "app_name": appName, "host": fqdn, "time": i18n.FormatTimeInZone(now, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil)),
						"since": i18n.FormatTimeInZone(since, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil)), "duration": outage.Round(time.Second).String(),
						"replayed": strconv.Itoa(replayed), "conflicts": strconv.Itoa(conflicts), "url": appURL,
					}
					subject, body, templateErr := operatorEmailText(locale, "database_recovered", variables)
					if templateErr == nil {
						subject, body, templateErr = renderBackupEmailTemplate(settings.directories.Config, "database_recovered", subject, body, variables)
					}
					if templateErr == nil {
						if sendErr := backupNotifier.SendAdminEvent(ctx, "db.recovered", subject, body); sendErr != nil {
							logger.Warn("database.recovered_notification_failed")
						}
					} else {
						logger.Warn("database.recovered_template_failed")
					}
				}
			}
			if databaseNotificationState.recovered("database") {
				logger.Info("database.connection_recovered")
			}
			return nil
		}
		values := currentValues()
		remote := settings.databaseDriver == "libsql"
		if remote {
			logNow, _ := databaseDegradedLogState.failure("database", now, 1, 15*time.Minute, true)
			if logNow {
				message := "Database degraded: the remote database is unreachable; running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns."
				logger.Error(message)
				fmt.Fprintln(os.Stderr, "ERROR "+message)
				databaseDegradedLogState.sent("database", now)
			}
		}
		shouldSend, since := databaseNotificationState.failure("database", now, 3, 24*time.Hour, remote)
		if shouldSend {
			logger.Error("database.connection_probe_failed", "reason", "database_probe_failed")
			databaseNotificationState.sent("database", now)
		}
		if shouldSend && smtpRuntime.SMTPAvailability(values) && strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) != "" {
			appName := stringValueAtPath(values, "branding.title", "casai")
			fqdn := resolvedFQDN()
			if fqdn == "" {
				_, fqdn, _ = GetURLVars(nil)
			}
			locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
			if localeErr == nil {
				appURL, _ := BuildStartupURL("/server")
				localizedSince := i18n.FormatTimeInZone(since, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil))
				safeError := safeDatabaseError(err, values)
				variables := map[string]string{"app": appName, "app_name": appName, "host": fqdn, "fqdn": fqdn, "time": formatOperatorEmailTimestamp(values, now), "timestamp": formatOperatorEmailTimestamp(values, now), "since": localizedSince, "error": safeError, "url": appURL, "app_url": appURL}
				subject, body, templateErr := operatorEmailText(locale, "database_error", variables)
				if templateErr == nil {
					subject, body, templateErr = renderBackupEmailTemplate(settings.directories.Config, "database_error", subject, body, variables)
				}
				if templateErr == nil {
					if sendErr := backupNotifier.SendAdminEvent(ctx, "db.degraded", subject, body); sendErr != nil {
						logger.Warn("database.error_notification_failed")
					}
				} else {
					logger.Warn("database.error_notification_template_failed")
				}
			} else {
				logger.Warn("database.error_notification_locale_failed")
			}
		}
		return err
	}
	handlers["disk_check"] = func(ctx context.Context) error {
		values := currentValues()
		{
			threshold := diskLowThreshold(values)
			repeat := 24 * time.Hour
			volumes := make(map[string]string)
			for _, directory := range []string{settings.directories.Data, settings.directories.Log, settings.directories.Backup} {
				if threshold == 0 {
					break
				}
				volume, total, free, err := diskVolumeUsage(directory)
				if err != nil || total == 0 {
					continue
				}
				if _, found := volumes[volume]; found {
					continue
				}
				volumes[volume] = directory
				used := diskUsedPercent(total, free)
				now := time.Now().UTC()
				send, recovered := diskNotificationState.diskCrossed(volume, used, threshold, now, repeat)
				if recovered {
					logger.Info("disk.space_recovered", "path", directory)
				}
				if !send {
					continue
				}
				logger.Warn("disk.space_low", "path", directory, "used_percent", used, "threshold_percent", threshold)
				diskNotificationState.sent(volume, now)
				if !smtpRuntime.SMTPAvailability(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
					continue
				}
				locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
				if localeErr != nil {
					logger.Warn("disk.low_notification_locale_failed")
					continue
				}
				appName := stringValueAtPath(values, "branding.title", "casai")
				fqdn := resolvedFQDN()
				if fqdn == "" {
					_, fqdn, _ = GetURLVars(nil)
				}
				appURL, _ := BuildStartupURL("/server")
				variables := map[string]string{"app": appName, "app_name": appName, "host": fqdn, "fqdn": fqdn, "time": formatOperatorEmailTimestamp(values, now), "timestamp": formatOperatorEmailTimestamp(values, now), "path": directory, "used_percent": i18n.FormatNumber(used, locale.Meta.Code), "free": formatDiskBytes(free, locale.Meta.Code), "threshold_percent": i18n.FormatNumber(threshold, locale.Meta.Code), "url": appURL, "app_url": appURL}
				subject, body, templateErr := operatorEmailText(locale, "disk_low", variables)
				if templateErr == nil {
					subject, body, templateErr = renderBackupEmailTemplate(settings.directories.Config, "disk_low", subject, body, variables)
				}
				if templateErr == nil {
					if sendErr := backupNotifier.SendAdminEvent(ctx, "disk.low", subject, body); sendErr != nil {
						logger.Warn("disk.low_notification_failed")
					}
				} else {
					logger.Warn("disk.low_notification_template_failed")
				}
			}
		}
		return backupRuntime.SyncBackContext(ctx)
	}
	wrapBackupTask := func(taskID string, run func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) (runErr error) {
			audited := &atomic.Bool{}
			runContext := database.WithBackupFailureAuditObserver(ctx, func() { audited.Store(true) })
			runContext = withScheduledBackupTask(runContext, taskID)
			defer func() {
				backupAuditMu.Lock()
				backupFailureAudited[taskID] = audited.Load()
				backupAuditMu.Unlock()
			}()
			runErr = run(runContext)
			if runErr == nil {
				backupFailureNoticeLimiter.Reset(taskID)
			}
			return runErr
		}
	}
	handlers["backup_daily"] = wrapBackupTask("backup_daily", backupRuntime.RunDaily)
	handlers["backup_hourly"] = wrapBackupTask("backup_hourly", backupRuntime.RunHourly)
	handlers["token_cleanup"] = func(ctx context.Context) error {
		now := time.Now().UTC()
		if store != nil {
			if err := store.CleanupExpiredTokens(ctx, now); err != nil {
				return err
			}
		}
		if userStore != nil {
			return userStore.CleanupExpiredSystemSessions(ctx, now)
		}
		return nil
	}
	handlers["cookie_key_rotation"] = func(ctx context.Context) error {
		_, invalidTimestamp, err := store.RotateCookieSigningKey(ctx, time.Now().UTC())
		if errors.Is(err, database.ErrCookieKeyRotationDegraded) {
			logger.Warn("cookie_key_rotation.deferred", "reason", "remote_database_degraded")
			return nil
		}
		if invalidTimestamp != "" {
			fmt.Fprintf(os.Stderr, "WARN app_secret.timestamp_invalid row=cookie_signing_key value=%q\n", invalidTimestamp)
		}
		return err
	}
	handlers["ip_block_cleanup"] = func(ctx context.Context) error { return store.CleanupExpiredIPBlocks(ctx, time.Now().UTC()) }
	handlers["keyserver_retry"] = func(ctx context.Context) error {
		if pgpPublisher == nil || pgpManager == nil || !pgpManager.Available() {
			return nil
		}
		return pgpPublisher.RetryDue(ctx, pgpKeyservers)
	}
	handlers["security_cleanup"] = func(ctx context.Context) error {
		now := time.Now().UTC()
		values := currentValues()
		retentionText := stringValueAtPath(values, "security.reports.retention", "365d")
		retention, err := config.ParseDuration(retentionText, 24*time.Hour)
		if err != nil {
			return errors.New("security report retention is invalid")
		}
		if _, err := store.CleanupClosedSecurityReports(ctx, now.Add(-retention)); err != nil {
			return err
		}
		if err := cleanupRetiredPGPKey(ctx, settings.directories.Config, now); err != nil {
			return err
		}
		if err := store.CleanupSecurityMetadata(ctx, now); err != nil {
			return err
		}
		if err := store.PruneRateLimits(ctx, now); err != nil {
			return err
		}
		if err := store.PruneLearnedOrigins(ctx, now); err != nil {
			return err
		}
		cutoff, keepAuditForever := auditMirrorCutoff(valueAtPath(values, "logging.audit_log.retention"), values, now)
		if !keepAuditForever {
			if err := store.PruneAuditMirror(ctx, cutoff); err != nil {
				return err
			}
		}
		return store.PruneSchedulerHistory(ctx, 100)
	}
	handlers["log_rotation"] = func(ctx context.Context) error {
		globalPolicy := stringValueAtPath(settings.values, "logging.rotate", "weekly,50MB")
		globalKeep := retentionValueAtPath(settings.values, "logging.retention", "0")
		globalCompress := boolValueAtPath(settings.values, "logging.compress", true)
		accessPolicy := stringValueAtPath(settings.values, "logging.access_log.rotate", "monthly")
		auditPolicy := stringValueAtPath(settings.values, "logging.audit_log.rotate", "daily")
		auditKeep := retentionValueAtPath(settings.values, "logging.audit_log.retention", globalKeep)
		auditCompress := globalCompress
		serverPath := configuredLogFile(settings.directories.Log, settings.values, "logging.server_log.file", "server.log")
		errorPath := configuredLogFile(settings.directories.Log, settings.values, "logging.error_log.file", "error.log")
		securityPath := configuredLogFile(settings.directories.Log, settings.values, "logging.security_log.file", "security.log")
		debugPath := configuredLogFile(settings.directories.Log, settings.values, "logging.debug_log.file", "debug.log")
		accessPath := configuredLogFile(settings.directories.Log, settings.values, "logging.access_log.file", "access.log")
		auditPath := filepath.Join(settings.directories.Log, stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log"))
		return logrotation.Rotate(ctx, []logrotation.File{
			{Path: accessPath, Policy: accessPolicy, Keep: globalKeep, Compress: globalCompress},
			{Path: serverPath, Policy: globalPolicy, Keep: globalKeep, Compress: globalCompress},
			{Path: errorPath, Policy: globalPolicy, Keep: globalKeep, Compress: globalCompress},
			{Path: auditPath, Policy: auditPolicy, Keep: auditKeep, Compress: auditCompress, Audit: true},
			{Path: securityPath, Policy: globalPolicy, Keep: globalKeep, Compress: globalCompress},
			{Path: debugPath, Policy: globalPolicy, Keep: globalKeep, Compress: globalCompress},
		}, time.Now().UTC())
	}
	handlers["public_ip_refresh"] = func(ctx context.Context) error {
		if err := refreshPublicAddresses(ctx); err != nil {
			return err
		}
		setURLResolverContext(ctx, settings)
		return nil
	}
	handlers["health_probe"] = func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		monitor.Refresh(ctx)
		return nil
	}
	handlers["healthcheck_self"] = func(ctx context.Context) error {
		if !nestedBool(settings.values, "web", "enabled") {
			return nil
		}
		return schedulerSelfHealthCheck(ctx, listeners, tlsConfig)
	}
	if tlsConfig != nil {
		handlers["ssl_renewal"] = func(ctx context.Context) error {
			values := currentValues()
			certificates := certificatesForReminder(acme, tlsConfig)
			if err := sendSSLExpiryReminders(ctx, sslReminders, certificates, backupNotifier, settings.directories.Config, values, logger); err != nil {
				logger.Warn("ssl.expiry_check_failed")
			}
			if acme != nil {
				err := acme.RenewCertificate(ctx)
				if err == nil {
					renewalNotices.Reset()
				}
				return err
			}
			return nil
		}
	}
	if metricsRuntime != nil {
		for task, handler := range handlers {
			handlers[task] = metricsRuntime.WrapScheduler(task, handler)
		}
		if handlers["blocklist_update"] == nil {
			blocklistUpdateHandler = metricsRuntime.WrapScheduler("blocklist_update", blocklistUpdateHandler)
		} else {
			blocklistUpdateHandler = handlers["blocklist_update"]
		}
	}
	if err := engine.RegisterBuiltIns(handlers, schedules, enabled); err != nil {
		_ = logFile.Close()
		return nil, nil, err
	}
	blocklistSchedule, err := serverscheduler.ParseSchedule(schedules["blocklist_update"])
	if err != nil {
		_ = logFile.Close()
		return nil, nil, fmt.Errorf("parse blocklist_update schedule: %w", err)
	}
	blocklistTimeout := serverscheduler.DefaultTimeoutForSchedule(blocklistSchedule, location, time.Now())
	blocklistTemplate := serverscheduler.Task{
		ID: "blocklist_update", Expression: schedules["blocklist_update"], Schedule: blocklistSchedule,
		Enabled: enabled["blocklist_update"], Skippable: true, ModeBound: true, Timeout: blocklistTimeout,
		RetryOnFail: true, RetryDelay: time.Hour, Run: blocklistUpdateHandler,
	}
	if err := engine.SetModeBoundTemplate(blocklistTemplate); err != nil {
		_ = logFile.Close()
		return nil, nil, err
	}
	type schedulerFailureState struct {
		consecutive int
		lastNotice  time.Time
	}
	var schedulerNoticeMu sync.Mutex
	schedulerNotices := make(map[string]schedulerFailureState)
	engine.SetResultHandler(func(result serverscheduler.Result, nextRun time.Time) {
		backupFailureCovered := false
		if result.TaskID == "backup_daily" || result.TaskID == "backup_hourly" {
			backupAuditMu.Lock()
			backupFailureCovered = backupFailureAudited[result.TaskID]
			delete(backupFailureAudited, result.TaskID)
			backupAuditMu.Unlock()
		}
		if err := recordSchedulerFailure(context.Background(), store, result, backupFailureCovered, settings.values); err != nil {
			if result.Status == "failed" && !backupFailureCovered {
				logger.Error("scheduler failure audit event could not be recorded", "task", result.TaskID, "error", schedulerAuditError(err, currentValues()))
			}
		}
		if result.Status == "success" {
			schedulerNoticeMu.Lock()
			delete(schedulerNotices, result.TaskID)
			schedulerNoticeMu.Unlock()
			return
		}
		if result.Status != "failed" {
			return
		}
		if result.RetryScheduled {
			return
		}
		schedulerNoticeMu.Lock()
		state := schedulerNotices[result.TaskID]
		state.consecutive++
		schedulerNotices[result.TaskID] = state
		shouldSend := time.Since(state.lastNotice) >= 24*time.Hour
		if result.TaskID == "geoip_update" || result.TaskID == "blocklist_update" || result.TaskID == "cve_update" {
			shouldSend = shouldSend && state.consecutive >= 3
		}
		suppress := result.TaskID == "backup_daily" || result.TaskID == "backup_hourly" || result.TaskID == "ssl_renewal" || result.TaskID == "database_check"
		schedulerNoticeMu.Unlock()
		if !shouldSend || suppress {
			return
		}
		values := currentValues()
		if !notificationEventEnabled(values, "scheduler_error") {
			return
		}
		fqdn := resolvedFQDN()
		if fqdn == "" {
			_, fqdn, _ = GetURLVars(nil)
		}
		if fqdn == "" || !smtpRuntime.SMTPAvailability(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
			return
		}
		locale, localeErr := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
		if localeErr != nil {
			slog.Warn("scheduler_error notification locale unavailable", "task", result.TaskID)
			return
		}
		appName := stringValueAtPath(values, "branding.title", "casai")
		appURL, _ := BuildStartupURL("/server")
		failureText := safeOperatorError(result.Err, values, "The task failed. See the server log for details.")
		localizedValues := map[string]string{
			"app": appName, "host": fqdn, "time": formatOperatorEmailTimestamp(values, result.FinishedAt), "task": result.TaskID,
			"error": failureText, "next_run": formatOperatorEmailTimestamp(values, nextRun), "url": appURL,
		}
		templateValues := map[string]string{
			"app_name": appName, "app_url": appURL, "fqdn": fqdn, "timestamp": localizedValues["time"],
			"task_name": result.TaskID, "error": failureText, "next_run": localizedValues["next_run"],
		}
		subject := i18n.TranslateFormat(locale, "email.scheduler_error.subject", map[string]string{"app": appName})
		body := i18n.TranslateFormat(locale, "email.scheduler_error.body", localizedValues)
		renderedSubject, renderedBody, renderErr := renderBackupEmailTemplate(settings.directories.Config, "scheduler_error", subject, body, templateValues)
		if renderErr != nil {
			slog.Warn("scheduler_error notification template unavailable", "task", result.TaskID)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		schedulerNoticeMu.Lock()
		state = schedulerNotices[result.TaskID]
		state.lastNotice = time.Now().UTC()
		schedulerNotices[result.TaskID] = state
		schedulerNoticeMu.Unlock()
		if err := backupNotifier.SendAdminEvent(ctx, "scheduler.task_failed", renderedSubject, renderedBody); err != nil {
			slog.Warn("scheduler_error notification failed", "task", result.TaskID)
			return
		}
	})
	if manualRunTaskID != "" {
		definition, found := schedulerDefinition(manualRunTaskID)
		if !found || handlers[manualRunTaskID] == nil {
			_ = logFile.Close()
			return nil, nil, fmt.Errorf("scheduler task %q is unavailable", manualRunTaskID)
		}
		if !enabled[manualRunTaskID] {
			_ = logFile.Close()
			return nil, nil, fmt.Errorf("scheduler task %q is disabled", manualRunTaskID)
		}
		expression := schedules[manualRunTaskID]
		parsed, parseErr := serverscheduler.ParseSchedule(expression)
		if parseErr != nil {
			_ = logFile.Close()
			return nil, nil, parseErr
		}
		timeout := serverscheduler.DefaultTimeoutForSchedule(parsed, location, time.Now())
		task := serverscheduler.Task{
			ID: definition.ID, Expression: expression, Schedule: parsed,
			Enabled: enabled[manualRunTaskID], Skippable: definition.Skippable,
			Timeout: timeout, RetryOnFail: definition.RetryOnFail, RetryDelay: definition.RetryDelay,
			Run: handlers[manualRunTaskID],
		}
		now := time.Now()
		if err := recorder.RegisterTask(context.Background(), task, task.Schedule.Next(now, location)); err != nil {
			_ = logFile.Close()
			return nil, nil, fmt.Errorf("register manual scheduler task %s: %w", manualRunTaskID, err)
		}
		return engine, logFile, engine.RunNow(context.Background(), manualRunTaskID)
	}
	if err := engine.Start(context.Background()); err != nil {
		_ = logFile.Close()
		return nil, nil, err
	}
	if enabled["public_ip_refresh"] {
		go func() { _ = engine.RunNow(context.Background(), "public_ip_refresh") }()
	}
	if backgroundContext != nil && backgroundWork != nil {
		startStartupWork(backgroundContext, backgroundWork, 30*time.Second, func(ctx context.Context) error {
			return backupRuntime.SyncBackContext(ctx)
		}, func(err error) {
			if !errors.Is(err, context.Canceled) {
				logger.Warn("backup startup sync failed", "error", err)
			}
		})
	}
	if geoIPManager != nil && enabled["geoip_update"] {
		go func() { _ = engine.RunNow(context.Background(), "geoip_update") }()
	}
	if shouldRefreshCVEAtStartup(enabled["cve_update"], cveDirectory, trivyDirectory, trivyEnabled) {
		go func() { _ = engine.RunNow(context.Background(), "cve_update") }()
	}
	if blocklistManager != nil && boolValueAtPath(settings.values, "security.blocklists.enabled", true) {
		if backgroundContext != nil && backgroundWork != nil {
			startStartupWork(backgroundContext, backgroundWork, 30*time.Minute, func(ctx context.Context) error {
				if err := blocklistManager.Refresh(ctx, false); err != nil {
					return err
				}
				if ctx.Err() == nil {
					monitor.Refresh(ctx)
				}
				return nil
			}, nil)
		}
	}
	return engine, logFile, nil
}

func startStartupWork(parent context.Context, workers *sync.WaitGroup, timeout time.Duration, run func(context.Context) error, onError func(error)) {
	if parent == nil || workers == nil || run == nil || timeout <= 0 {
		return
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) && onError != nil {
			onError(err)
		}
	}()
}

func shouldRefreshCVEAtStartup(enabled bool, cveDirectory, trivyDirectory string, trivyEnabled bool) bool {
	if !enabled || !hasScheduledData(cveDirectory, "nvd.json") {
		return enabled
	}
	if !hasScheduledData(cveDirectory, ".last_updated") {
		return true
	}
	if !trivyEnabled {
		return false
	}
	if !hasScheduledData(trivyDirectory, "trivy.db") || !hasScheduledData(trivyDirectory, ".last_updated") {
		return true
	}
	metadata, err := os.ReadFile(filepath.Join(trivyDirectory, "metadata.json"))
	if err != nil {
		return true
	}
	var value struct {
		NextUpdate time.Time `json:"NextUpdate"`
	}
	return json.Unmarshal(metadata, &value) != nil || value.NextUpdate.IsZero()
}

func hasScheduledData(directory, name string) bool {
	info, err := os.Lstat(filepath.Join(directory, name))
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	if name != ".last_updated" {
		return true
	}
	marker, err := os.ReadFile(filepath.Join(directory, name))
	if err != nil {
		return false
	}
	_, err = time.Parse(time.RFC3339, strings.TrimSpace(string(marker)))
	return err == nil
}

func schedulerDefinition(id string) (serverscheduler.Definition, bool) {
	for _, definition := range serverscheduler.BuiltInDefinitions() {
		if definition.ID == id {
			return definition, true
		}
	}
	return serverscheduler.Definition{}, false
}

func schedulerTaskEnabledConfigurable(id string) bool {
	switch id {
	case "geoip_update", "blocklist_update", "cve_update", "update_check", "public_ip_refresh", "backup_daily", "backup_hourly":
		return true
	default:
		return false
	}
}

func schedulerTaskScheduleConfigurable(id string) bool {
	return schedulerTaskEnabledConfigurable(id) && id != "public_ip_refresh"
}

func renderBackupEmailTemplate(configDirectory, name, defaultSubject, defaultBody string, variables map[string]string) (string, string, error) {
	switch name {
	case "security_alert", "backup_complete", "backup_failed", "ssl_expiring", "ssl_renewed", "ssl_renewal_failed", "scheduler_error", "startup", "shutdown", "disk_low", "database_error", "database_recovered", "update_available", "update_installed", "update_failed", "update_staged", "maintenance_entered", "self_healing_exhausted", "maintenance_recovered", "test":
	default:
		return "", "", errors.New("unsupported email template")
	}
	path := filepath.Join(configDirectory, "template", "email", name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		content, readErr := emailTemplateFiles.ReadFile("template/email/" + name + ".tmpl")
		if readErr != nil {
			return "", "", fmt.Errorf("read embedded %s email template: %w", name, readErr)
		}
		defaultVariables := make(map[string]string, len(variables)+2)
		for key, value := range variables {
			defaultVariables[key] = value
		}
		defaultVariables["subject"] = defaultSubject
		defaultVariables["body"] = defaultBody
		return parseBackupEmailTemplate(string(content), defaultVariables)
	}
	if err != nil {
		return "", "", fmt.Errorf("inspect %s email template: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s email template must be a regular file", name)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", "", fmt.Errorf("open %s email template: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, 64*1024+1))
	if err != nil {
		return "", "", fmt.Errorf("read %s email template: %w", name, err)
	}
	if len(content) > 64*1024 {
		return "", "", fmt.Errorf("%s email template exceeds 64 KiB", name)
	}
	return parseBackupEmailTemplate(string(content), variables)
}

func parseBackupEmailTemplate(content string, variables map[string]string) (string, string, error) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "Subject: ") || lines[1] != "---" {
		return "", "", errors.New("email template must begin with Subject: and a --- separator")
	}
	subject, err := substituteBackupTemplateVariables(strings.TrimSpace(strings.TrimPrefix(lines[0], "Subject: ")), variables)
	if err != nil {
		return "", "", err
	}
	if subject == "" || strings.ContainsAny(subject, "\r\n") {
		return "", "", errors.New("email template subject is empty or contains a newline")
	}
	body, err := substituteBackupTemplateVariables(strings.Join(lines[2:], "\n"), variables)
	if err != nil {
		return "", "", err
	}
	if strings.TrimSpace(body) == "" {
		return "", "", errors.New("email template body is empty")
	}
	return subject, body, nil
}

func substituteBackupTemplateVariables(value string, variables map[string]string) (string, error) {
	var rendered strings.Builder
	for index := 0; index < len(value); {
		switch value[index] {
		case '{':
			end := strings.IndexByte(value[index+1:], '}')
			if end < 0 {
				return "", errors.New("email template contains an unclosed variable")
			}
			end += index + 1
			name := value[index+1 : end]
			if name == "" || !validEmailTemplateVariableName(name) {
				return "", errors.New("email template contains an invalid variable")
			}
			replacement, ok := variables[name]
			if !ok {
				return "", fmt.Errorf("email template contains unknown variable %q", name)
			}
			rendered.WriteString(replacement)
			index = end + 1
		case '}':
			return "", errors.New("email template contains an unmatched closing brace")
		default:
			rendered.WriteByte(value[index])
			index++
		}
	}
	return rendered.String(), nil
}

func validEmailTemplateVariableName(value string) bool {
	for index, character := range value {
		if character == '_' || character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || index > 0 && character >= '0' && character <= '9' {
			continue
		}
		return false
	}
	return true
}

func backupNoticeFileDetails(details string) (string, string) {
	filename := ""
	size := ""
	for _, field := range strings.Fields(details) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "filename":
			filename = value
		case "size":
			size = value + " bytes"
		}
	}
	return filename, size
}

func schedulerSelfHealthCheck(ctx context.Context, listeners []net.Listener, serverTLS *tls.Config, requireReady ...bool) error {
	if len(listeners) == 0 {
		return errors.New("server listener is unavailable")
	}
	listener := listeners[0]
	if serverTLS != nil && len(listeners) > 1 {
		listener = listeners[len(listeners)-1]
	}
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return errors.New("server listener is not TCP")
	}
	host := address.IP.String()
	if address.IP.IsUnspecified() {
		if address.IP.To4() == nil {
			host = "::1"
		} else {
			host = "127.0.0.1"
		}
	}
	scheme := "http"
	transport := &http.Transport{Proxy: nil}
	if serverTLS != nil {
		scheme = "https"
		// #nosec G402: the probe targets only the loopback listener and checks service health, not certificate trust.
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer transport.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, scheme+"://"+net.JoinHostPort(host, strconv.Itoa(address.Port))+"/api/v1/server/healthz", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK && (len(requireReady) > 0 && requireReady[0] || response.StatusCode != http.StatusServiceUnavailable) {
		return fmt.Errorf("health endpoint returned HTTP %d", response.StatusCode)
	}
	return nil
}

func auditMirrorCutoff(value any, values map[string]any, now time.Time) (time.Time, bool) {
	policy, _ := value.(string)
	policy = strings.ToLower(strings.TrimSpace(policy))
	if policy == "forever" {
		return time.Time{}, true
	}
	minimumYears := 0
	if nestedBool(values, "compliance", "gdpr") || nestedBool(values, "compliance", "ccpa") || nestedBool(values, "compliance", "soc2") || nestedBool(values, "compliance", "pci_dss") {
		minimumYears = 1
	}
	if nestedBool(values, "compliance", "iso27001") && minimumYears < 3 {
		minimumYears = 3
	}
	if nestedBool(values, "compliance", "hipaa") {
		minimumYears = 6
	}
	defaultCutoff := now.AddDate(0, 0, -90)
	if minimumYears > 0 {
		defaultCutoff = now.AddDate(-minimumYears, 0, 0)
	}
	if policy == "" || policy == "none" {
		return defaultCutoff, false
	}
	if _, err := strconv.Atoi(policy); err == nil {
		return defaultCutoff, false
	}
	if len(policy) < 2 {
		return defaultCutoff, false
	}
	amount, err := strconv.Atoi(policy[:len(policy)-1])
	if err != nil || amount < 0 {
		return defaultCutoff, false
	}
	var requested time.Time
	switch policy[len(policy)-1] {
	case 'd':
		requested = now.AddDate(0, 0, -amount)
	case 'w':
		requested = now.AddDate(0, 0, -amount*7)
	case 'm':
		requested = now.AddDate(0, -amount, 0)
	default:
		return defaultCutoff, false
	}
	if minimumYears > 0 && requested.After(defaultCutoff) {
		requested = defaultCutoff
	}
	return requested, false
}

func cleanupRetiredPGPKey(ctx context.Context, configDirectory string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(configDirectory, "security", "pgp.priv.old.asc.enc")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("retired PGP key is not a regular file")
	}
	if now.Sub(info.ModTime()) < 30*24*time.Hour {
		return nil
	}
	return os.Remove(path)
}

func checkHealthDisk(ctx context.Context, directory string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	probe, err := os.CreateTemp(directory, ".healthz-probe-*")
	if err != nil {
		return err
	}
	name := probe.Name()
	_, writeErr := probe.Write([]byte{1})
	if writeErr == nil {
		writeErr = probe.Sync()
	}
	closeErr := probe.Close()
	removeErr := os.Remove(name)
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil {
		return removeErr
	}
	freeBytes, err := availableDiskBytes(directory)
	if err != nil {
		return err
	}
	if freeBytes < 64*1024*1024 {
		return errors.New("data volume has less than 64 MiB free")
	}
	return nil
}

func ensureMetricsTokens(settings *serverSettings) error {
	if settings == nil || !boolValueAtPath(settings.values, "metric.enabled", true) {
		return nil
	}
	for _, key := range []string{"metric.prometheus.token", "metric.grafana.token", "metric.loki.status_token"} {
		token := stringValueAtPath(settings.values, key, "")
		if strings.TrimSpace(token) == "" {
			generated, err := auth.Generate(auth.KindMetrics)
			if err != nil {
				return fmt.Errorf("generate %s: %w", key, err)
			}
			source := settings.sources[key]
			if source.Kind == "" || source.Kind == "environment" || source.Kind == "flag" {
				source = config.ConfigSource{Kind: "default"}
			}
			if err := config.WriteEffectiveConfigValue(settings.directories.Config, key, generated, source); err != nil {
				return fmt.Errorf("persist %s in secrets.yml: %w", key, err)
			}
			token = generated
			settings.sources[key] = config.ConfigSource{Kind: "secrets", Name: filepath.Join(settings.directories.Config, "secrets.yml")}
			setDottedValue(settings.values, key, token)
		}
		kind, _, err := auth.ParseToken(token)
		if err != nil || kind != auth.KindMetrics {
			return fmt.Errorf("%s must be a valid metrics service token", key)
		}
	}
	return nil
}

func setDottedValue(values map[string]any, dotted string, value any) {
	segments := strings.Split(dotted, ".")
	current := values
	for _, segment := range segments[:len(segments)-1] {
		next, ok := current[segment].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[segment] = next
		}
		current = next
	}
	current[segments[len(segments)-1]] = value
}

func saveSelectedPort(configDir string, port int, source config.ConfigSource) error {
	return config.WriteEffectiveConfigValue(configDir, "server.port", port, source)
}

func parseStartupArgs(args []string) (startupOverrides, error) {
	overrides := startupOverrides{serverScope: "user"}
	filtered := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "--server":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return startupOverrides{}, errors.New("--server requires user or system")
			}
			index++
			overrides.serverScope = args[index]
			if overrides.serverScope != "user" && overrides.serverScope != "system" && overrides.serverScope != "agent" {
				return startupOverrides{}, errors.New("--server requires user or system")
			}
		case "--headless", "--no-console":
			continue
		case "--debug":
			overrides.debug = true
			overrides.debugSet = true
			continue
		case "--status":
			overrides.status = true
			continue
		case "--daemon":
			overrides.daemon = true
			continue
		case "--ui", "--color":
			if index+1 < len(args) {
				index++
			}
			continue
		case "--mode":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return startupOverrides{}, errors.New("--mode requires production, development, or debug")
			}
			index++
			overrides.mode = args[index]
			overrides.modeSet = true
		default:
			if strings.HasPrefix(arg, "--server=") {
				overrides.serverScope = strings.TrimPrefix(arg, "--server=")
				continue
			}
			if strings.HasPrefix(arg, "--ui=") || strings.HasPrefix(arg, "--color=") {
				continue
			}
			if strings.HasPrefix(arg, "--mode=") {
				overrides.mode = strings.TrimPrefix(arg, "--mode=")
				overrides.modeSet = true
				continue
			}
			if strings.HasPrefix(arg, "--debug=") {
				value, err := config.ParseBool(strings.TrimPrefix(arg, "--debug="))
				if err != nil {
					return startupOverrides{}, errors.New("--debug requires a boolean value")
				}
				overrides.debug = value
				overrides.debugSet = true
				continue
			}
			if strings.HasPrefix(arg, "--status=") || strings.HasPrefix(arg, "--daemon=") {
				return startupOverrides{}, fmt.Errorf("%s does not take a value", strings.SplitN(arg, "=", 2)[0])
			}
			filtered = append(filtered, arg)
		}
	}
	if overrides.serverScope != "user" && overrides.serverScope != "system" && overrides.serverScope != "agent" {
		return startupOverrides{}, fmt.Errorf("invalid --server scope %q", overrides.serverScope)
	}
	if overrides.modeSet && overrides.mode != "production" && overrides.mode != "development" && overrides.mode != "debug" {
		return startupOverrides{}, errors.New("--mode requires production, development, or debug")
	}
	flags := flag.NewFlagSet("casai server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&overrides.configDir, "config", "", "Configuration directory")
	flags.StringVar(&overrides.address, "address", "", "Listen scope (private, IP addresses, or CIDR ranges)")
	flags.StringVar(&overrides.port, "port", "", "Listen port or HTTP,HTTPS port pair")
	flags.StringVar(&overrides.basePath, "baseurl", "", "Application URL path prefix")
	flags.StringVar(&overrides.dataDir, "data", "", "Data directory")
	flags.StringVar(&overrides.cacheDir, "cache", "", "Cache directory")
	flags.StringVar(&overrides.logDir, "log", "", "Log directory")
	flags.StringVar(&overrides.backupDir, "backup", "", "Backup directory")
	flags.StringVar(&overrides.pidFile, "pid", "", "PID file path")
	if err := flags.Parse(filtered); err != nil {
		return startupOverrides{}, fmt.Errorf("invalid server arguments: %w", err)
	}
	if flags.NArg() > 0 {
		return startupOverrides{}, fmt.Errorf("unexpected server argument %q", flags.Arg(0))
	}
	overrides.addressSet = hasFlag(filtered, "address")
	overrides.portSet = hasFlag(filtered, "port")
	overrides.basePathSet = hasFlag(filtered, "baseurl")
	overrides.dataSet = hasFlag(filtered, "data")
	overrides.cacheSet = hasFlag(filtered, "cache")
	overrides.logSet = hasFlag(filtered, "log")
	overrides.backupSet = hasFlag(filtered, "backup")
	overrides.pidFileSet = hasFlag(filtered, "pid")
	return overrides, nil
}

func hasFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--"+name || strings.HasPrefix(arg, "--"+name+"=") {
			return true
		}
	}
	return false
}

func resolveSettings(overrides startupOverrides, listenEnv, portEnv string, appContainer bool) (serverSettings, error) {
	return resolveSettingsWithReadOnlyConfig(overrides, listenEnv, portEnv, appContainer, false)
}

func resolveSettingsReadOnly(overrides startupOverrides, listenEnv, portEnv string, appContainer bool) (serverSettings, error) {
	return resolveSettingsWithReadOnlyConfig(overrides, listenEnv, portEnv, appContainer, true)
}

func resolveSettingsWithReadOnlyConfig(overrides startupOverrides, listenEnv, portEnv string, appContainer, readOnly bool) (serverSettings, error) {
	if overrides.addressSet {
		if _, err := normalizeAddress(overrides.address); err != nil {
			return serverSettings{}, fmt.Errorf("invalid --address: %w", err)
		}
	}
	if overrides.portSet {
		if _, err := parsePorts(overrides.port); err != nil {
			return serverSettings{}, fmt.Errorf("invalid --port: %w", err)
		}
	}
	for _, directory := range []struct {
		name  string
		value string
		set   bool
	}{{"data", overrides.dataDir, overrides.dataSet}, {"cache", overrides.cacheDir, overrides.cacheSet}, {"log", overrides.logDir, overrides.logSet}, {"backup", overrides.backupDir, overrides.backupSet}} {
		if directory.set {
			if _, err := config.SafeDirPath(directory.value); err != nil {
				return serverSettings{}, fmt.Errorf("invalid --%s path: %w", directory.name, err)
			}
		}
	}
	getenv := func(name string) string {
		switch name {
		case "LISTEN":
			return listenEnv
		case "PORT":
			return portEnv
		default:
			return os.Getenv(name)
		}
	}
	environment := config.EnvironmentOverrides(getenv, "casai", startupPermissionWarning)
	flags := make(map[string]any)
	if overrides.addressSet {
		flags["server"] = map[string]any{"address": overrides.address}
	}
	if overrides.portSet {
		server, ok := flags["server"].(map[string]any)
		if !ok {
			server = make(map[string]any)
			flags["server"] = server
		}
		server["port"] = overrides.port
	}
	if overrides.basePathSet {
		server, ok := flags["server"].(map[string]any)
		if !ok {
			server = make(map[string]any)
			flags["server"] = server
		}
		server["base_path"] = overrides.basePath
	}
	if overrides.modeSet {
		server, ok := flags["server"].(map[string]any)
		if !ok {
			server = make(map[string]any)
			flags["server"] = server
		}
		server["mode"] = overrides.mode
	}
	for _, directory := range []struct {
		name  string
		value string
		set   bool
		key   string
	}{{"data", overrides.dataDir, overrides.dataSet, "data"}, {"cache", overrides.cacheDir, overrides.cacheSet, "cache"}, {"log", overrides.logDir, overrides.logSet, "log"}, {"backup", overrides.backupDir, overrides.backupSet, "backup"}} {
		if directory.set {
			flags[directory.key] = map[string]any{"dir": directory.value}
		}
	}
	var values map[string]any
	var sources map[string]config.ConfigSource
	var err error
	if readOnly {
		values, sources, err = config.LoadEffectiveWithSourcesReadOnly(overrides.configDir, config.DefaultValues(), config.ExplicitEmptyKeys(), environment, flags, startupPermissionWarning)
	} else {
		values, sources, err = config.LoadEffectiveWithSources(overrides.configDir, config.DefaultValues(), config.ExplicitEmptyKeys(), environment, flags, startupPermissionWarning)
	}
	if err != nil {
		return serverSettings{}, err
	}
	debugEnabled := strings.EqualFold(stringValueAtPath(values, "server.mode", "production"), "debug")
	if raw := strings.TrimSpace(os.Getenv("DEBUG")); raw != "" {
		if value, parseErr := config.ParseBool(raw); parseErr == nil {
			debugEnabled = value
		} else {
			fmt.Fprintln(os.Stderr, "WARN invalid DEBUG ignored")
		}
	}
	if overrides.debugSet {
		debugEnabled = overrides.debug
	}
	serverValues, _ := values["server"].(map[string]any)
	address, _ := serverValues["address"].(string)
	addressSource := sources["server.address"]
	if addressSource.Kind == "default" {
		address = "private"
	} else if normalized, err := normalizeAddress(address); err != nil {
		fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.address: %v\n", err)
		address = "private"
	} else {
		address = normalized
	}

	portSource := sources["server.port"]
	rootHealthAlias := boolValueAtPath(values, "healthz.root_alias", false)
	var ports []int
	portSet := portSource.Kind != "default"
	if portSet {
		ports, err = parsePortValue(serverValues["port"])
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.port from %s: %v\n", portSource.Name, err)
			ports = nil
		}
	}
	persist := portSource.Kind != "environment" && portSource.Kind != "flag" && (!portSet || len(ports) == 0)
	if !portSet {
		if appContainer {
			ports = []int{80}
		} else {
			ports = nil
		}
	}
	var directories config.Directories
	if overrides.serverScope == "system" {
		directories, err = config.SystemDirectories("casapps", "casai")
	} else {
		directories, err = config.UserDirectories("casapps", "casai")
		if err == nil {
			directories.Config = filepath.Join(directories.Config, "server")
			directories.Data = filepath.Join(directories.Data, "server")
			directories.Cache = filepath.Join(directories.Cache, "server")
			directories.Log = filepath.Join(directories.Log, "server")
		}
	}
	if err != nil {
		return serverSettings{}, fmt.Errorf("resolving default directories: %w", err)
	}
	directories.Config = overrides.configDir
	for _, item := range []struct {
		key      string
		fallback string
		target   *string
	}{{"data.dir", directories.Data, &directories.Data}, {"cache.dir", directories.Cache, &directories.Cache}, {"logging.dir", directories.Log, &directories.Log}, {"backup.dir", directories.Backup, &directories.Backup}} {
		if sources[item.key].Kind != "default" {
			if raw, ok := valueAtPath(values, item.key).(string); ok {
				safe, pathErr := config.SafeDirPath(raw)
				if pathErr != nil {
					fmt.Fprintf(os.Stderr, "warning: ignoring invalid %s: %v\n", item.key, pathErr)
				} else {
					absolute, absErr := filepath.Abs(safe)
					if absErr != nil {
						return serverSettings{}, fmt.Errorf("resolving %s: %w", item.key, absErr)
					}
					*item.target = absolute
				}
			}
		} else {
			*item.target = item.fallback
		}
	}
	databaseDir := os.Getenv("DATABASE_DIR")
	if databaseDir != "" {
		safe, pathErr := config.SafeDirPath(databaseDir)
		if pathErr != nil {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid DATABASE_DIR: %v\n", pathErr)
			databaseDir = ""
		} else {
			databaseDir = safe
		}
	}
	if databaseDir != "" {
		absolute, absErr := filepath.Abs(databaseDir)
		if absErr != nil {
			return serverSettings{}, fmt.Errorf("resolving DATABASE_DIR: %w", absErr)
		}
		databaseDir = absolute
	}
	if databaseDir == "" {
		databaseDir = filepath.Join(directories.Data, "db")
	}
	databaseDriver, _ := valueAtPath(values, "db.driver").(string)
	databaseURL, _ := valueAtPath(values, "db.url").(string)
	databaseToken, _ := valueAtPath(values, "db.token").(string)
	if databaseDriver == "" {
		databaseDriver = "sqlite"
	}
	if databaseDriver == "sqlite" && databaseURL == "" {
		databaseURL = filepath.Join(databaseDir, "server.db")
	}
	operatorToken, _ := valueAtPath(values, "server.operator_token").(string)
	operatorTokenCreated := strings.TrimSpace(operatorToken) == ""
	if strings.TrimSpace(operatorToken) == "" {
		operatorToken, err = auth.Generate(auth.KindOperator)
		if err != nil {
			return serverSettings{}, fmt.Errorf("generating operator token: %w", err)
		}
		if !readOnly {
			if err := config.WriteEffectiveConfigValue(overrides.configDir, "server.operator_token", operatorToken, sources["server.operator_token"]); err != nil {
				return serverSettings{}, fmt.Errorf("persisting generated operator token: %w", err)
			}
		}
	}
	pidEnabled := boolValueAtPath(values, "server.pid_file", true)
	pidFile := ""
	if pidEnabled && !appContainer && runtime.GOOS != "windows" {
		pidFile = overrides.pidFile
		if !overrides.pidFileSet {
			pidFile = os.Getenv("PID_FILE")
		}
		if strings.TrimSpace(pidFile) == "" {
			if overrides.serverScope == "system" {
				pidFile = filepath.Join(string(filepath.Separator), "var", "run", "casapps", "casai", "casai.pid")
			} else {
				pidFile = filepath.Join(directories.Data, "casai.pid")
			}
		}
		if safePath, pathErr := config.SafeDirPath(pidFile); pathErr != nil {
			return serverSettings{}, fmt.Errorf("invalid PID file path: %w", pathErr)
		} else if absolute, absErr := filepath.Abs(safePath); absErr != nil {
			return serverSettings{}, fmt.Errorf("resolving PID file path: %w", absErr)
		} else {
			pidFile = absolute
		}
	}
	return serverSettings{serverScope: overrides.serverScope, mode: stringValueAtPath(values, "server.mode", "production"), debugEnabled: debugEnabled, address: address, ports: ports, persist: persist, rootHealthAlias: rootHealthAlias, directories: directories, databaseDir: databaseDir, databaseDriver: databaseDriver, databaseURL: databaseURL, databaseToken: databaseToken, operatorToken: operatorToken, operatorTokenCreated: operatorTokenCreated, values: values, sources: sources, environmentOverrides: environment, flagOverrides: flags, portSource: portSource, pidFile: pidFile, pidEnabled: pidEnabled}, nil
}

func prepareServerDirectories(settings serverSettings) error {
	mode := os.FileMode(0o700)
	if settings.serverScope == "system" {
		mode = 0o755
	}
	for _, directory := range []string{settings.directories.Data, settings.directories.Cache, settings.directories.Log} {
		if err := ensureServerDirectory(directory, mode); err != nil {
			return fmt.Errorf("prepare server directory %q: %w", directory, err)
		}
	}
	if err := ensureServerDirectory(settings.directories.Backup, mode); err != nil {
		fmt.Fprintf(os.Stderr, "WARN backup.directory_unavailable path=%q fallback=%q\n", settings.directories.Backup, filepath.Join(settings.directories.Data, "backup"))
	}
	return nil
}

func ensureServerDirectory(directory string, mode os.FileMode) error {
	if strings.TrimSpace(directory) == "" {
		return errors.New("directory path is empty")
	}
	if err := os.MkdirAll(directory, mode); err != nil {
		return err
	}
	info, err := os.Stat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("path is not a directory")
	}
	if err := os.Chmod(directory, mode); err != nil {
		return err
	}
	return nil
}

func cacheSettingsFrom(values map[string]any, configDir string) (servercache.Config, error) {
	settings := servercache.Config{
		Type: stringValueAtPath(values, "db.cache.type", "memory"), URL: stringValueAtPath(values, "db.cache.url", ""),
		Host: stringValueAtPath(values, "db.cache.host", "localhost"), Username: stringValueAtPath(values, "db.cache.user", ""),
		Password: stringValueAtPath(values, "db.cache.password", ""), Prefix: stringValueAtPath(values, "db.cache.key_prefix", "casai:"),
		Port: integerValueAtPath(values, "db.cache.port", 6379), Database: integerValueAtPath(values, "db.cache.db", 0),
		PoolSize: integerValueAtPath(values, "db.cache.pool_size", 10),
		TLSMode:  stringValueAtPath(values, "db.cache.tls.mode", ""),
	}
	settings.Timeout = durationValueAtPath(values, "db.cache.timeout", 5*time.Second)
	settings.TTL = time.Hour
	sslDir := filepath.Join(configDir, "ssl")
	for _, item := range []struct {
		key    string
		target *string
	}{{"db.cache.tls.ca", &settings.TLSCA}, {"db.cache.tls.cert", &settings.TLSCert}, {"db.cache.tls.key", &settings.TLSKey}} {
		raw := stringValueAtPath(values, item.key, "")
		if raw == "" {
			continue
		}
		safePath, err := config.SafeFilePath(sslDir, raw)
		if err != nil {
			return servercache.Config{}, fmt.Errorf("invalid %s path", item.key)
		}
		*item.target = safePath
	}
	return settings, nil
}

func openConfiguredCache(settings servercache.Config) (servercache.Store, bool, error) {
	external := strings.EqualFold(settings.Type, "valkey") || strings.EqualFold(settings.Type, "redis")
	store, err := servercache.Open(context.Background(), settings)
	if err == nil {
		if !external {
			return store, false, nil
		}
		fallback := servercache.NewMemory(settings.Prefix, 10000, settings.TTL)
		return servercache.NewFailover(store, fallback, func() { fmt.Fprintln(os.Stderr, "WARN cache.backend_unavailable action=use_memory_fallback") }), true, nil
	}
	fallback := servercache.NewMemory(settings.Prefix, 10000, settings.TTL)
	if external {
		fmt.Fprintln(os.Stderr, "WARN cache.backend_unavailable action=use_memory_fallback")
		return fallback, true, err
	}
	fmt.Fprintln(os.Stderr, "WARN cache.configuration_unavailable action=use_memory_fallback")
	return fallback, false, err
}

func configuredExternalCache(values map[string]any) bool {
	cacheType := stringValueAtPath(values, "db.cache.type", "memory")
	return strings.EqualFold(cacheType, "valkey") || strings.EqualFold(cacheType, "redis")
}

func integerValueAtPath(values map[string]any, dotted string, fallback int) int {
	switch value := valueAtPath(values, dotted).(type) {
	case int:
		return value
	case int64:
		return int(value)
	case uint64:
		return int(value)
	case float64:
		return int(value)
	case string:
		parsed, err := strconv.Atoi(value)
		if err == nil {
			return parsed
		}
	}
	return fallback
}

func durationValueAtPath(values map[string]any, dotted string, fallback time.Duration) time.Duration {
	value, ok := valueAtPath(values, dotted).(string)
	if !ok || strings.TrimSpace(value) == "" {
		return fallback
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration <= 0 {
		return fallback
	}
	return duration
}

func decodeEncryptionKey(value string) []byte {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil || len(key) != 32 {
		return nil
	}
	return key
}

func databaseConfigForSettings(settings serverSettings, namespace string) database.Config {
	filename := "server.db"
	if namespace == "user" {
		filename = "users.db"
	}
	return database.Config{
		Driver: settings.databaseDriver, URL: settings.databaseURL, Token: settings.databaseToken,
		Path:                filepath.Join(settings.databaseDir, filename),
		MirrorPath:          filepath.Join(settings.databaseDir, "cache.db"),
		MirrorMaxAge:        time.Hour,
		MirrorSyncInterval:  30 * time.Second,
		MirrorEncryptionKey: decodeEncryptionKey(stringValueAtPath(settings.values, "security.encryption_key", "")),
	}
}

func resolveServerTimeZone(getenv func(string) string, warn func(string)) *time.Location {
	name := strings.TrimSpace(getenv("TZ"))
	if name == "" {
		name = "America/New_York"
	}
	location, err := time.LoadLocation(name)
	if err == nil {
		return location
	}
	if warn != nil {
		warn("WARN invalid TZ ignored; using America/New_York")
	}
	location, err = time.LoadLocation("America/New_York")
	if err != nil {
		return time.UTC
	}
	return location
}

func pageOptionsFor(settings serverSettings) web.Options {
	projectName := strings.TrimSpace(stringValueAtPath(settings.values, "branding.title", "casai"))
	if projectName == "" || projectName == "{app_name}" {
		projectName = "casai"
	}
	corsPolicy, hasCORSPolicy := valueAtPath(settings.values, "web.cors").(string)
	if !hasCORSPolicy {
		corsPolicy = "*"
	}
	options := web.Options{
		DebugEndpointsEnabled: settings.debugEnabled,
		ProjectName:           projectName,
		Version:               support.Version,
		BuildCommit:           support.CommitID,
		BuildTime:             support.BuildDate,
		DefaultLanguage:       stringValueAtPath(settings.values, "i18n.default_language", "en"),
		TimeZone:              resolveServerTimeZone(os.Getenv, func(message string) { fmt.Fprintln(os.Stderr, message) }),
		RepositoryURL:         "https://github.com/casapps/casai",
		PlatformRepositoryURL: "https://github.com/casapps/casai",
		DocsURL:               "https://github.com/casapps/casai/tree/main/docs",
		OfficialSite:          support.OfficialSite,
		ThemeColor:            stringValueAtPath(settings.values, "web.theme.color", ""),
		Tagline:               stringValueAtPath(settings.values, "branding.tagline", ""),
		Description:           stringValueAtPath(settings.values, "branding.description", ""),
		LLMSContactEmail:      strings.TrimSpace(stringValueAtPath(settings.values, "contact.general.email", "")),
		LLMSSecurityEmail:     strings.TrimSpace(stringValueAtPath(settings.values, "contact.security.email", "")),
		BuildURL:              BuildAbsoluteURL,
		PublicURLs:            configuredPublicURLs(settings),
		MCPOrigins:            explicitMCPOrigins(valueAtPath(settings.values, "web.cors")),
		CORSPolicy:            corsPolicy,
		CORSConfigured:        true,
	}
	if options.Version == "" {
		options.Version = "devel"
	}
	options.SecurityPolicyFor = func(_ *http.Request, _ string) string {
		return stringValueAtPath(settings.values, "web.security_txt.policy", "")
	}
	options.SecurityLanguages = configuredLanguages(valueAtPath(settings.values, "i18n.available_languages"))
	options.SecurityOverviewFor = func(request *http.Request, _ string) web.SecurityOverviewData {
		data := web.SecurityOverviewData{Contacts: []web.SecurityContact{}, Expires: securityExpiration(settings.values)}
		if reportURL := stringValueAtPath(settings.values, "web.security_txt.report_url", ""); reportURL != "" {
			data.Contacts = append(data.Contacts, web.SecurityContact{Type: "github", Value: reportURL})
		}
		if email := strings.TrimSpace(stringValueAtPath(settings.values, "contact.security.email", "")); email != "" {
			_, hostname, _ := GetURLVars(request)
			email = strings.ReplaceAll(email, "{fqdn}", hostname)
			if strings.Contains(email, "@") && !strings.ContainsAny(email, "{} \t\r\n") {
				data.Contacts = append(data.Contacts, web.SecurityContact{Type: "email", Value: "mailto:" + email})
			}
		}
		if policyURL, ok := BuildAbsoluteURL(request, "/server/security/policy"); ok {
			data.PolicyURL = &policyURL
		}
		if thanksURL, ok := BuildAbsoluteURL(request, "/server/security/thanks"); ok {
			data.ThanksURL = &thanksURL
		}
		return data
	}
	content := make(map[string]map[string]web.PageContent)
	for _, page := range []string{"about", "privacy", "terms"} {
		body, _ := valueAtPath(settings.values, "branding.content."+page+".body").(string)
		format, _ := valueAtPath(settings.values, "branding.content."+page+".format").(string)
		if body == "" {
			continue
		}
		content[page] = map[string]web.PageContent{"default": {Content: body, Format: format}}
	}
	if len(content) > 0 {
		options.PageContent = content
	}
	return options
}

type serverAgentProviderAdapter struct {
	provider modelprovider.ToolCallingAgent
}

func adaptServerAgentProvider(provider modelprovider.ToolCallingAgent) web.AgentToolCallingProvider {
	if provider == nil {
		return nil
	}
	return serverAgentProviderAdapter{provider: provider}
}

func (adapter serverAgentProviderAdapter) RespondWithTools(ctx context.Context, messages []web.AgentMessage, definitions []web.AgentToolDefinition) (web.AgentResponse, error) {
	providerMessages := make([]modelprovider.Message, len(messages))
	for index, message := range messages {
		providerMessages[index] = modelprovider.Message{Role: message.Role, Content: message.Content, ToolCallID: message.ToolCallID}
		for _, call := range message.ToolCalls {
			providerMessages[index].ToolCalls = append(providerMessages[index].ToolCalls, modelprovider.ToolCall{ID: call.ID, Name: call.Name, Arguments: append(json.RawMessage(nil), call.Arguments...)})
		}
	}
	providerDefinitions := make([]modelprovider.ToolDefinition, len(definitions))
	for index, definition := range definitions {
		providerDefinitions[index] = modelprovider.ToolDefinition{Name: definition.Name, Description: definition.Description, Parameters: definition.Parameters}
	}
	response, err := adapter.provider.RespondWithTools(ctx, providerMessages, providerDefinitions)
	if err != nil {
		return web.AgentResponse{}, err
	}
	result := web.AgentResponse{Content: response.Content}
	for _, call := range response.ToolCalls {
		result.ToolCalls = append(result.ToolCalls, web.AgentToolCall{ID: call.ID, Name: call.Name, Arguments: append(json.RawMessage(nil), call.Arguments...)})
	}
	return result, nil
}

func serverAgentProvider(values map[string]any) modelprovider.ToolCallingAgent {
	model := strings.TrimSpace(stringValueAtPath(values, "provider.model", ""))
	if model == "" {
		return nil
	}
	apiKey := stringValueAtPath(values, "provider.api_key", "")
	provider, err := modelprovider.NewProviderAgent(modelprovider.ProviderConfig{
		Type:    stringValueAtPath(values, "provider.type", "openai-compatible"),
		BaseURL: stringValueAtPath(values, "provider.base_url", ""),
		Model:   model,
		APIKey:  apiKey,
		Timeout: durationValueAtPath(values, "provider.timeout", 2*time.Minute),
	})
	if err != nil {
		slog.Warn("agent.provider_unavailable", "reason", "configuration_invalid")
		return nil
	}
	return provider
}

func bodyLogSize(value string) int {
	value = strings.ToUpper(strings.TrimSpace(value))
	units := []struct {
		suffix string
		factor int64
	}{{"KB", 1 << 10}, {"MB", 1 << 20}, {"GB", 1 << 30}}
	for _, unit := range units {
		if strings.HasSuffix(value, unit.suffix) {
			amount, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(value, unit.suffix)), 10, 64)
			if err != nil || amount < 1 || amount > int64(^uint(0)>>1)/unit.factor {
				return 10 << 10
			}
			return int(amount * unit.factor)
		}
	}
	return 10 << 10
}

func csrfCookieSecureFromSettings(request *http.Request, configured any) bool {
	switch value := configured.(type) {
	case bool:
		return value
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true":
			return true
		case "false":
			return false
		}
	}
	if request != nil && request.TLS != nil {
		return true
	}
	scheme, _, _ := GetURLVars(request)
	return strings.EqualFold(scheme, "https")
}

func remoteClientIP(request *http.Request) string {
	address, _, err := net.SplitHostPort(request.RemoteAddr)
	if err == nil {
		return address
	}
	return request.RemoteAddr
}

func privacyPageDataFromValues(values map[string]any) web.PrivacyPageData {
	data := web.PrivacyPageData{
		Sold:                       boolValueAtPath(values, "privacy.data.sold", false),
		StoredOnServer:             boolValueAtPath(values, "privacy.data.stored_on_server", true),
		PreferencesCookiesEnabled:  boolValueAtPath(values, "privacy.cookies.preferences_enabled", true),
		AnalyticsCookiesEnabled:    boolValueAtPath(values, "privacy.cookies.analytics_enabled", true),
		Retention:                  stringValueAtPath(values, "privacy.retention.period", ""),
		RetentionExportAvailable:   boolValueAtPath(values, "privacy.retention.export_available", false),
		RetentionDeletionAvailable: boolValueAtPath(values, "privacy.retention.deletion_available", false),
		TrackingType:               stringValueAtPath(values, "analytics.provider", ""),
		TrackingTypeName:           stringValueAtPath(values, "analytics.provider", ""),
		DPOName:                    stringValueAtPath(values, "contact.dpo.name", ""),
		DPOEmail:                   stringValueAtPath(values, "contact.dpo.email", ""),
		ConsentMessage:             stringValueAtPath(values, "privacy.consent.message", ""),
		ConsentMessageIfSold:       stringValueAtPath(values, "privacy.consent.message_sold", ""),
		OptOutURL:                  "/server/privacy#ccpa-opt-out",
	}
	data.AnalyticsEnabled = data.TrackingType != "" && data.TrackingType != "none"
	if data.DPOEmail == "" {
		data.DPOEmail = stringValueAtPath(values, "contact.general.email", "")
	}
	data.Sharing = privacySharingValues(valueAtPath(values, "privacy.data.sharing"))
	data.ThirdParties = privacyThirdPartyValues(valueAtPath(values, "privacy.third_party.services"))
	return data
}

func privacySharingValues(value any) []web.PrivacyShare {
	var entries []any
	switch list := value.(type) {
	case []any:
		entries = list
	case []map[string]any:
		entries = make([]any, len(list))
		for index := range list {
			entries[index] = list[index]
		}
	}
	result := make([]web.PrivacyShare, 0, len(entries))
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		condition, conditionOK := entry["condition"].(string)
		when, whenOK := entry["when"].(string)
		shared, sharedOK := entry["data"].(string)
		if conditionOK && whenOK && sharedOK {
			result = append(result, web.PrivacyShare{Condition: condition, When: when, Data: shared})
		}
	}
	return result
}

func privacyThirdPartyValues(value any) []web.PrivacyThirdParty {
	var entries []any
	switch list := value.(type) {
	case []any:
		entries = list
	case []map[string]any:
		entries = make([]any, len(list))
		for index := range list {
			entries[index] = list[index]
		}
	}
	result := make([]web.PrivacyThirdParty, 0, len(entries))
	for _, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name, nameOK := entry["name"].(string)
		purpose, purposeOK := entry["purpose"].(string)
		dataSent, dataOK := entry["data_sent"].(string)
		policyURL, urlOK := entry["policy_url"].(string)
		if nameOK && purposeOK && dataOK && urlOK {
			result = append(result, web.PrivacyThirdParty{Name: name, Purpose: purpose, DataSent: dataSent, PolicyURL: policyURL})
		}
	}
	return result
}

func configureOriginLearner(store *database.Store, settings serverSettings) {
	if store == nil {
		setOriginLearner(nil)
		return
	}
	learner, err := NewOriginLearner(store, currentDomainHosts(), integerValueAtPath(settings.values, "url_detection.min_samples", 3), durationValueAtPath(settings.values, "url_detection.sample_window", 5*time.Minute))
	if err != nil {
		setOriginLearner(nil)
		fmt.Fprintln(os.Stderr, "WARN url_learning.unavailable")
		return
	}
	learner.SetEnabled(nestedBool(settings.values, "url_detection", "learning"))
	setOriginLearner(learner)
}

func originLearningSettingsChanged(keys []string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, "url_detection.") {
			return true
		}
	}
	return false
}

func configuredLanguages(value any) []string {
	var entries []string
	switch values := value.(type) {
	case []string:
		entries = values
	case []any:
		for _, item := range values {
			if entry, ok := item.(string); ok {
				entries = append(entries, entry)
			}
		}
	}
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry != "" {
			result = append(result, entry)
		}
	}
	return result
}

func configuredStringList(value any, fallback []string) []string {
	result := make([]string, 0)
	valid := true
	switch entries := value.(type) {
	case []any:
		for _, entry := range entries {
			if item, ok := entry.(string); ok && strings.TrimSpace(item) != "" {
				result = append(result, strings.TrimSpace(item))
			}
		}
	case []string:
		for _, entry := range entries {
			if strings.TrimSpace(entry) != "" {
				result = append(result, strings.TrimSpace(entry))
			}
		}
	case string:
		for _, entry := range strings.Split(entries, ",") {
			if strings.TrimSpace(entry) != "" {
				result = append(result, strings.TrimSpace(entry))
			}
		}
	default:
		valid = false
	}
	if !valid {
		return append([]string(nil), fallback...)
	}
	return result
}

func securityExpiration(_ map[string]any) string {
	return time.Now().UTC().AddDate(1, 0, 0).Format(time.RFC3339)
}

func explicitMCPOrigins(value any) []string {
	configured, ok := value.(string)
	if !ok || strings.TrimSpace(configured) == "" || strings.TrimSpace(configured) == "*" {
		return nil
	}
	var origins []string
	for _, entry := range strings.Split(configured, ",") {
		candidate := strings.TrimSpace(entry)
		if candidate == "" || candidate == "fqdn" || candidate == "remote" {
			continue
		}
		parsed, err := url.Parse(candidate)
		if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			continue
		}
		origins = append(origins, parsed.Scheme+"://"+parsed.Host)
	}
	return origins
}

func configuredPublicURLs(settings serverSettings) func(*http.Request) []string {
	mode := strings.ToLower(strings.TrimSpace(stringValueAtPath(settings.values, "server.mode", "production")))
	configuredHosts, _ := domainHostsForMode(os.Getenv("DOMAIN"), mode)
	if len(configuredHosts) == 0 {
		if hostname, err := os.Hostname(); err == nil {
			if normalized, valid := validatedSystemHostname(hostname, mode); valid && !isLoopbackHostname(normalized) {
				configuredHosts = append(configuredHosts, normalized)
			}
		}
		if len(configuredHosts) == 0 {
			if hostname := strings.TrimSpace(os.Getenv("HOSTNAME")); hostname != "" {
				if normalized, valid := validatedSystemHostname(hostname, mode); valid && !isLoopbackHostname(normalized) {
					configuredHosts = append(configuredHosts, normalized)
				}
			}
		}
		if addresses, err := net.InterfaceAddrs(); err == nil {
			for _, address := range addresses {
				ip, _, parseErr := net.ParseCIDR(address.String())
				if parseErr == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
					configuredHosts = append(configuredHosts, ip.String())
				}
			}
		}
	}
	hosts := make([]string, 0, len(configuredHosts))
	seen := make(map[string]struct{}, len(configuredHosts))
	for _, entry := range configuredHosts {
		host := strings.TrimSpace(entry)
		if host == "" || strings.ContainsAny(host, "/?#@\r\n") {
			continue
		}
		if isLoopbackHostname(host) {
			continue
		}
		if _, exists := seen[strings.ToLower(host)]; exists {
			continue
		}
		seen[strings.ToLower(host)] = struct{}{}
		hosts = append(hosts, host)
	}
	tlsEnabled := nestedBool(settings.values, "ssl", "enabled")
	ports := append([]int(nil), settings.ports...)
	return func(request *http.Request) []string {
		urls := make([]string, 0, len(hosts)*2+8)
		seenURLs := make(map[string]struct{}, len(hosts)*2+8)
		requestContext := context.Background()
		if request != nil {
			requestContext = request.Context()
		}
		if absolute, ok := BuildAbsoluteURL(request, "/"); ok {
			if parsed, err := url.Parse(absolute); err == nil {
				origin := parsed.Scheme + "://" + parsed.Host
				urls = append(urls, origin)
				seenURLs[origin] = struct{}{}
			}
		}
		add := func(scheme string, port int) {
			for _, host := range hosts {
				originHost := host
				if port > 0 && (scheme != "http" || port != 80) && (scheme != "https" || port != 443) {
					originHost = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port))
				}
				if _, err := url.ParseRequestURI(scheme + "://" + originHost); err != nil {
					continue
				}
				origin := scheme + "://" + originHost
				if _, exists := seenURLs[origin]; !exists {
					urls = append(urls, origin)
					seenURLs[origin] = struct{}{}
				}
			}
		}
		if len(ports) == 2 && tlsEnabled {
			add("http", ports[0])
			add("https", ports[1])
		} else if tlsEnabled {
			port := 0
			if len(ports) == 1 {
				port = ports[0]
			}
			add("https", port)
		} else if len(ports) > 0 {
			add("http", ports[0])
		}
		if learner := currentOriginLearner(); learner != nil {
			learned, err := learner.Origins(requestContext)
			if err == nil {
				for _, origin := range learned {
					if !validInputHostname(hostnameWithoutPort(origin.Host), mode) {
						continue
					}
					schemes := []string{origin.Scheme}
					if origin.Scheme == "" {
						schemes = []string{"http"}
						if tlsEnabled {
							schemes = append(schemes, "https")
						}
					}
					for _, scheme := range schemes {
						if scheme != "http" && scheme != "https" {
							continue
						}
						originHost := origin.Host
						if _, explicitPort, ok := normalizeURLHost(originHost); ok && explicitPort != "" {
							originHost = net.JoinHostPort(strings.Trim(strings.Split(originHost, ":")[0], "[]"), explicitPort)
						} else if len(ports) == 2 && tlsEnabled {
							port := ports[0]
							if scheme == "https" {
								port = ports[1]
							}
							if port != 80 && port != 443 {
								originHost = net.JoinHostPort(originHost, strconv.Itoa(port))
							}
						} else if len(ports) == 1 && ports[0] != 80 && ports[0] != 443 {
							originHost = net.JoinHostPort(originHost, strconv.Itoa(ports[0]))
						}
						candidate := scheme + "://" + originHost
						if parsed, parseErr := url.Parse(candidate); parseErr == nil && parsed.Host != "" && parsed.User == nil {
							if _, exists := seenURLs[candidate]; !exists {
								urls = append(urls, candidate)
								seenURLs[candidate] = struct{}{}
							}
						}
					}
				}
			}
		}
		return urls
	}
}

func stringValueAtPath(values map[string]any, key, fallback string) string {
	value, ok := valueAtPath(values, key).(string)
	if !ok || value == "" {
		return fallback
	}
	return value
}

func configuredLogFile(logDir string, values map[string]any, key, fallback string) string {
	raw := stringValueAtPath(values, key, fallback)
	if filepath.IsAbs(raw) {
		safe, err := config.SafeDirPath(raw)
		if err == nil {
			return safe
		}
		return filepath.Join(logDir, fallback)
	}
	safe, err := config.SafeFilePath(logDir, raw)
	if err != nil {
		return filepath.Join(logDir, fallback)
	}
	return safe
}

func serverLogLevel(value string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

func retentionValueAtPath(values map[string]any, key, fallback string) string {
	value := valueAtPath(values, key)
	switch actual := value.(type) {
	case int:
		if actual >= 0 {
			return strconv.Itoa(actual)
		}
	case int64:
		if actual >= 0 {
			return strconv.FormatInt(actual, 10)
		}
	case string:
		if strings.TrimSpace(actual) != "" {
			return actual
		}
	}
	return fallback
}

func boolValueAtPath(values map[string]any, key string, fallback bool) bool {
	value, ok := valueAtPath(values, key).(bool)
	if !ok {
		return fallback
	}
	return value
}

func blocklistSources(value any) ([]blocklist.Source, []error) {
	var entries []any
	switch list := value.(type) {
	case []any:
		entries = list
	case []map[string]any:
		entries = make([]any, len(list))
		for index := range list {
			entries[index] = list[index]
		}
	}
	sources := make([]blocklist.Source, 0, len(entries))
	var invalid []error
	seen := map[string]bool{}
	for index, item := range entries {
		entry, ok := item.(map[string]any)
		if !ok {
			invalid = append(invalid, fmt.Errorf("entry %d must be an object", index))
			continue
		}
		id, idOK := entry["id"].(string)
		typeName, typeOK := entry["type"].(string)
		url, urlOK := entry["url"].(string)
		if !idOK || !typeOK || !urlOK {
			invalid = append(invalid, fmt.Errorf("entry %d requires string id, type, and url fields", index))
			continue
		}
		format, _ := entry["format"].(string)
		enabled, enabledOK := entry["enabled"].(bool)
		if !enabledOK {
			enabled = true
		}
		source := blocklist.Source{ID: id, Type: typeName, URL: url, Format: format, Enabled: enabled}
		if err := blocklist.ValidateSource(source); err != nil {
			invalid = append(invalid, fmt.Errorf("entry %d: %w", index, err))
			continue
		}
		if seen[id] {
			invalid = append(invalid, fmt.Errorf("entry %d: duplicate source id %q", index, id))
			continue
		}
		seen[id] = true
		sources = append(sources, source)
	}
	return sources, invalid
}

func configuredRateLimits(values map[string]any) security.Limits {
	defaults := security.DefaultLimits()
	count := func(key string, fallback int) int {
		value := integerValueAtPath(values, key, fallback)
		if value < 1 || value > 1_000_000 {
			return fallback
		}
		return value
	}
	return security.Limits{
		ReadRequests: count("limit.rate.read.requests", defaults.ReadRequests), ReadWindow: defaults.ReadWindow,
		WriteRequests: count("limit.rate.write.requests", defaults.WriteRequests), WriteWindow: defaults.WriteWindow,
		HealthRequests: count("limit.rate.health.requests", defaults.HealthRequests), HealthWindow: defaults.HealthWindow,
		StrictRequests: count("limit.rate.token_ops.requests", defaults.StrictRequests), StrictWindow: defaults.StrictWindow,
		FileUploadRequests: count("limit.rate.upload.requests", defaults.FileUploadRequests), FileUploadWindow: defaults.FileUploadWindow,
		GlobalBurst:        count("limit.rate.per_client_max", defaults.GlobalBurst),
		AuthFailureLimit:   count("limit.rate.auth_failures.per_ip", defaults.AuthFailureLimit),
		AuthFailureWindow:  defaults.AuthFailureWindow,
		AuthPrefixLimit:    defaults.AuthPrefixLimit,
		AuthGlobalLimit:    defaults.AuthGlobalLimit,
		IPBlockDuration:    durationValueAtPath(values, "security.ip_block.first_duration", defaults.IPBlockDuration),
		IPBlockEnabled:     boolValueAtPath(values, "security.ip_block.enabled", true),
		IPBlockEscalation:  boolValueAtPath(values, "security.ip_block.escalation", true),
		IPBlockMaxDuration: durationValueAtPath(values, "security.ip_block.max_duration", 7*24*time.Hour),
	}
}

func valueAtPath(values map[string]any, dotted string) any {
	var current any = values
	for _, segment := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = mapping[segment]
	}
	return current
}

func configuredSecretValues(values map[string]any) []string {
	var secrets []string
	var visit func(map[string]any, string)
	visit = func(current map[string]any, prefix string) {
		for key, value := range current {
			fullKey := key
			if prefix != "" {
				fullKey = prefix + "." + key
			}
			switch item := value.(type) {
			case map[string]any:
				visit(item, fullKey)
			case string:
				lower := strings.ToLower(fullKey)
				if strings.Contains(lower, "token") || strings.Contains(lower, "password") || strings.Contains(lower, "secret") || strings.Contains(lower, "api_key") || strings.Contains(lower, "private_key") || strings.HasSuffix(lower, ".url") {
					if item != "" {
						secrets = append(secrets, item)
					}
				}
			}
		}
	}
	visit(values, "")
	return secrets
}

func configuredSyslogTLS(configDirectory string, values map[string]any) (*tls.Config, error) {
	verifyPeer := boolValueAtPath(values, "logging.syslog.tls.verify", true)
	configuration := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: !verifyPeer}
	caName := stringValueAtPath(values, "logging.syslog.tls.ca", "")
	if caName != "" {
		path, err := syslogTLSFilePath(configDirectory, caName)
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading syslog CA file: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(data) {
			return nil, errors.New("syslog CA file contains no valid certificates")
		}
		configuration.RootCAs = pool
	}
	certificateName := stringValueAtPath(values, "logging.syslog.tls.cert", "")
	keyName := stringValueAtPath(values, "logging.syslog.tls.key", "")
	if (certificateName == "") != (keyName == "") {
		return nil, errors.New("syslog mutual TLS requires both client certificate and key files")
	}
	if certificateName != "" {
		certificatePath, err := syslogTLSFilePath(configDirectory, certificateName)
		if err != nil {
			return nil, err
		}
		keyPath, err := syslogTLSFilePath(configDirectory, keyName)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(keyPath)
		if err != nil {
			return nil, fmt.Errorf("checking syslog client key: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return nil, errors.New("syslog client private key must be a regular file with mode 0600")
		}
		pair, err := tls.LoadX509KeyPair(certificatePath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("loading syslog client certificate: %w", err)
		}
		configuration.Certificates = []tls.Certificate{pair}
	}
	return configuration, nil
}

func syslogTLSFilePath(configDirectory, name string) (string, error) {
	if filepath.IsAbs(name) || strings.ContainsRune(name, '\\') {
		return "", errors.New("syslog TLS files must be relative to the config ssl directory")
	}
	clean := filepath.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("syslog TLS file path escapes the config ssl directory")
	}
	root, err := filepath.Abs(filepath.Join(configDirectory, "ssl"))
	if err != nil {
		return "", err
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("checking config ssl directory: %w", err)
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("config ssl path must be a real directory")
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolving config ssl directory: %w", err)
	}
	path, err := filepath.Abs(filepath.Join(root, clean))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("syslog TLS file path escapes the config ssl directory")
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolving syslog TLS file: %w", err)
	}
	resolvedRelative, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil || resolvedRelative == ".." || strings.HasPrefix(resolvedRelative, ".."+string(filepath.Separator)) {
		return "", errors.New("syslog TLS file path escapes the config ssl directory")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("checking syslog TLS file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("syslog TLS file must be a regular file")
	}
	return path, nil
}

func nestedBool(values map[string]any, path ...string) bool {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current = object[key]
	}
	value, _ := current.(bool)
	return value
}

func readConfigSettings(configDir string) (string, []int, bool, error) {
	values, sources, err := config.LoadFilesWithSources(configDir, config.DefaultValues(), config.ExplicitEmptyKeys(), startupPermissionWarning)
	if err != nil {
		return "", nil, false, err
	}
	server, _ := values["server"].(map[string]any)
	address := ""
	if value, ok := server["address"].(string); ok && sources["server.address"].Kind != "default" {
		if normalized, err := normalizeAddress(value); err == nil {
			address = normalized
		} else {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.address in configuration: %v\n", err)
		}
	}
	var ports []int
	portSet := false
	if source := sources["server.port"]; source.Kind != "default" {
		if parsed, err := parsePortValue(server["port"]); err == nil {
			ports = parsed
			portSet = true
		} else {
			fmt.Fprintf(os.Stderr, "warning: ignoring invalid server.port from %s: %v\n", source.Name, err)
		}
	}
	return address, ports, portSet, nil
}

func startupPermissionWarning(message string) {
	fmt.Fprintln(os.Stderr, "warning:", message)
}

func parsePortValue(value any) ([]int, error) {
	switch typed := value.(type) {
	case int:
		return parsePorts(strconv.Itoa(typed))
	case int64:
		return parsePorts(strconv.FormatInt(typed, 10))
	case uint64:
		return parsePorts(strconv.FormatUint(typed, 10))
	case string:
		if strings.TrimSpace(typed) == "" || strings.TrimSpace(typed) == "{random}" {
			return nil, nil
		}
		return parsePorts(typed)
	default:
		return nil, errors.New("port must be an integer or port pair")
	}
}

func parsePorts(value string) ([]int, error) {
	parts := strings.Split(value, ",")
	if len(parts) < 1 || len(parts) > 2 {
		return nil, errors.New("expected one port or an HTTP,HTTPS pair")
	}
	ports := make([]int, 0, len(parts))
	for _, part := range parts {
		port, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("port %q is outside 1-65535", part)
		}
		ports = append(ports, port)
	}
	return ports, nil
}

func normalizeAddress(address string) (string, error) {
	return normalizeListenScope(address)
}

func openListeners(address string, ports []int) ([]net.Listener, error) {
	if len(ports) == 0 {
		return nil, errors.New("no server listener port supplied")
	}
	scope, err := parseListenScope(address)
	if err != nil {
		return nil, err
	}
	listeners := make([]net.Listener, 0, len(ports))
	bindHost := "::"
	if scope.ipv4WildcardOnly {
		bindHost = "0.0.0.0"
	}
	ipv4FallbackWarned := false
	for _, port := range ports {
		listener, fellBack, err := openWildcardListener(scope, port)
		if err != nil {
			closeListeners(listeners)
			return nil, listenerBindError(bindHost, port, err)
		}
		if fellBack && !ipv4FallbackWarned {
			fmt.Fprintln(os.Stderr, "warning: IPv6 is unavailable; listening on IPv4 only")
			ipv4FallbackWarned = true
		}
		listeners = append(listeners, scopedListener{Listener: listener, scope: scope})
	}
	return listeners, nil
}

func listenerBindError(address string, port int, err error) error {
	if port < 1024 && (errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)) {
		return fmt.Errorf("listening on %s:%d requires elevated privileges; choose an explicit port >=1024 or run with the required service privileges: %w", address, port, err)
	}
	return fmt.Errorf("listening on %s:%d: %w", address, port, err)
}

func openRandomListener(address string) (net.Listener, int, error) {
	scope, err := parseListenScope(address)
	if err != nil {
		return nil, 0, err
	}
	span := big.NewInt(1000)
	for attempt := 0; attempt < 1000; attempt++ {
		random, err := rand.Int(rand.Reader, span)
		if err != nil {
			return nil, 0, fmt.Errorf("selecting random server port: %w", err)
		}
		port := 64000 + int(random.Int64())
		listener, fellBack, err := openWildcardListener(scope, port)
		if err == nil {
			if fellBack {
				fmt.Fprintln(os.Stderr, "warning: IPv6 is unavailable; listening on IPv4 only")
			}
			return scopedListener{Listener: listener, scope: scope}, port, nil
		}
	}
	return nil, 0, errors.New("no unused port found in 64000-64999")
}

func openWildcardListener(scope listenScope, port int) (net.Listener, bool, error) {
	if scope.ipv4WildcardOnly {
		listener, err := net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
		return listener, false, err
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("::", strconv.Itoa(port)))
	if err == nil {
		return listener, false, nil
	}
	if !ipv6Unavailable(err) {
		return nil, false, err
	}
	listener, err = net.Listen("tcp4", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	return listener, true, err
}

func ipv6Unavailable(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "address family not supported") || strings.Contains(message, "address family for protocol not supported") || strings.Contains(message, "address incompatible with the requested protocol") || strings.Contains(message, "protocol family not supported") || strings.Contains(message, "protocol not supported")
}

func closeListeners(listeners []net.Listener) {
	for _, listener := range listeners {
		_ = listener.Close()
	}
}

func serveListenersUntilSignal(ctx context.Context, listeners []net.Listener, ports []int, tlsConfig *tls.Config, tlsSettings tlsSettings, rootHealthAlias bool, stats *healthStatsCollector, handler http.Handler, readTimeout, writeTimeout time.Duration, updateReady func() error, onReady func(), onShutdown func(string)) error {
	errCh := make(chan error, len(listeners))
	servers := make([]*http.Server, 0, len(listeners))
	for index, listener := range listeners {
		listenerHandler := handler
		if tlsSettings.acme != nil && len(listeners) == 2 && index == 0 {
			listenerHandler = tlsSettings.acme.HTTPHandler(listenerHandler)
		}
		useTLS := tlsConfig != nil && (len(listeners) == 1 || index == len(listeners)-1)
		if len(listeners) == 2 && index == 0 && tlsConfig != nil {
			listenerHandler = dualPortRedirectHandler(listenerHandler, tlsSettings.fqdn, tlsSettings.ownHosts, ports[1])
		}
		if useTLS {
			listenerHandler = hstsHandler(listenerHandler, tlsSettings)
		}
		listenerHandler = stats.trackRequests(listenerHandler)
		server := &http.Server{Handler: listenerHandler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: readTimeout, WriteTimeout: writeTimeout, ConnState: stats.connectionState}
		servers = append(servers, server)
		if useTLS {
			server.TLSConfig = tlsConfig
		}
		serveListener := listener
		if useTLS {
			serveListener = tls.NewListener(listener, tlsConfig)
		}
		go func(listener net.Listener) {
			err := server.Serve(listener)
			if !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}(serveListener)
	}
	if tlsSettings.acme != nil {
		if err := tlsSettings.acme.EnsureCertificate(ctx); err != nil {
			return fmt.Errorf("initial ACME certificate request failed: %w", err)
		}
	}
	if updateReady != nil {
		deadline := time.Now().Add(60 * time.Second)
		for {
			probeContext, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := schedulerSelfHealthCheck(probeContext, listeners, tlsConfig, true)
			cancel()
			if err == nil {
				if err := updateReady(); err != nil {
					return err
				}
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("updated server did not become ready: %w", err)
			}
			timer := time.NewTimer(500 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if onReady != nil {
		onReady()
	}
	select {
	case <-ctx.Done():
		shutdownErr := shutdownHTTPServers(servers, 10*time.Second)
		if shutdownErr == nil && onShutdown != nil {
			onShutdown("signal")
		}
		return shutdownErr
	case err := <-errCh:
		return err
	}
}

func shutdownHTTPServers(servers []*http.Server, timeout time.Duration) error {
	if len(servers) == 0 {
		return nil
	}
	shutdownContext, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	results := make(chan error, len(servers))
	for _, server := range servers {
		go func(server *http.Server) { results <- server.Shutdown(shutdownContext) }(server)
	}
	for range servers {
		select {
		case err := <-results:
			if err == nil || errors.Is(err, http.ErrServerClosed) {
				continue
			}
			closeErr := forceCloseHTTPServers(servers)
			if errors.Is(err, context.DeadlineExceeded) {
				return errors.Join(context.DeadlineExceeded, closeErr)
			}
			return errors.Join(errors.New("graceful server shutdown failed"), closeErr)
		case <-shutdownContext.Done():
			return errors.Join(shutdownContext.Err(), forceCloseHTTPServers(servers))
		}
	}
	return nil
}

func forceCloseHTTPServers(servers []*http.Server) error {
	failed := false
	for _, server := range servers {
		if err := server.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed = true
		}
	}
	if failed {
		return errors.New("force-closing server listeners failed")
	}
	return nil
}

func isAppContainer() bool {
	if os.Getenv("container") != "" || os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}
