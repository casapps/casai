package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/backup"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
	"github.com/casapps/casai/src/server/service"
	"github.com/casapps/casai/src/support"
	"golang.org/x/term"
)

type maintenanceBackupCommand struct {
	action      string
	filename    string
	includeSSL  bool
	includeData bool
	startup     []string
}

// RunMaintenance handles offline backup, backup verification, and restore.
func RunMaintenance(args []string) error {
	if isMaintenanceSecretCommand(args) {
		return runMaintenanceSecret(args)
	}
	if isMaintenanceDataCommand(args) {
		return runMaintenanceData(args)
	}
	if isMaintenanceTokenCommand(args) {
		return runMaintenanceToken(args)
	}
	if isMaintenanceModeCommand(args) {
		return runMaintenanceMode(args)
	}
	if isMaintenanceEmailCommand(args) {
		return runMaintenanceEmail(args)
	}
	if isMaintenanceSchedulerCommand(args) {
		return runMaintenanceScheduler(args)
	}
	if isMaintenanceConfigCommand(args) {
		return runMaintenanceConfig(args, os.Stdout)
	}
	if isPGPMaintenanceCommand(args) {
		return runMaintenancePGP(args)
	}
	command, err := parseMaintenanceBackupCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if command.action == "help" {
		_, err := fmt.Fprintln(os.Stdout, "Maintenance commands:\n  backup [file] [--include-ssl] [--include-data]\n  backup test [file]\n  restore [file]\n  update [check|yes|branch <name>]\n  mode {production|development|debug}\n  secret rotate {installation_secret|encryption_key}\n  config show\n  email test [--to ADDRESS] [--dry-run]\n  token {list|revoke <prefix> [--yes]}\n  data export|delete (--user <username>|--owner <owner-id-or-primary-prefix>)\n  compliance report\n  scheduler {list|show|history|run|enable|disable}\n  security {list|show|export|update}\n  pgp {generate|rotate|publish|export|import|delete}")
		return err
	}
	overrides, err := parseStartupArgs(command.startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := loadMaintenanceSettings(overrides)
	if err != nil {
		return err
	}
	store, err := database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if command.action != "restore" {
		if err := store.InitializeAppSecrets(context.Background()); err != nil {
			return err
		}
	}
	runtime, err := maintenanceBackupRuntime(settings, store)
	if err != nil {
		return err
	}
	switch command.action {
	case "backup":
		info, err := runtime.CreateManual(context.Background(), command.includeSSL, command.includeData)
		if err != nil {
			return err
		}
		if command.filename != "" {
			manager, err := runtime.ReadManager(context.Background())
			if err != nil {
				return err
			}
			file, _, err := manager.OpenDownload(context.Background(), info.Filename)
			if err != nil {
				return err
			}
			destination, err := filepath.Abs(command.filename)
			if err != nil {
				_ = file.Close()
				return err
			}
			if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
				_ = file.Close()
				return err
			}
			output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				_ = file.Close()
				return err
			}
			_, copyErr := io.Copy(output, file)
			closeErr := errors.Join(output.Close(), file.Close())
			if err := errors.Join(copyErr, closeErr); err != nil {
				_ = os.Remove(destination)
				return err
			}
			_, err = fmt.Fprintln(os.Stdout, destination)
			return err
		}
		_, err = fmt.Fprintln(os.Stdout, info.Filename)
		return err
	case "test":
		manager, err := runtime.ReadManager(context.Background())
		if err != nil {
			return err
		}
		passwordName := command.filename
		if passwordName == "" {
			items, listErr := manager.List(context.Background())
			if listErr != nil {
				return listErr
			}
			for _, item := range items {
				if strings.HasSuffix(item.Filename, ".enc") {
					passwordName = item.Filename
					break
				}
			}
		}
		password, err := maintenanceArchivePassword(passwordName)
		if err != nil {
			return err
		}
		var results []backup.TestResult
		var testErr error
		if command.filename != "" && filepath.Base(command.filename) != command.filename {
			results, testErr = manager.TestPath(context.Background(), command.filename, password)
		} else {
			results, testErr = manager.Test(context.Background(), command.filename, password)
		}
		for _, result := range results {
			status := "passed"
			if !result.Valid {
				status = "failed: " + result.Error
				if auditErr := store.RecordBackupEvent(context.Background(), "backup.verification_failed", "error", "filename="+result.Filename+" check="+result.Error); auditErr != nil {
					return errors.Join(testErr, auditErr)
				}
			}
			if _, err := fmt.Fprintf(os.Stdout, "%s: %s\n", result.Filename, status); err != nil {
				return err
			}
		}
		return testErr
	case "restore":
		manager, err := runtime.ReadManager(context.Background())
		if err != nil {
			return err
		}
		filename := command.filename
		if filename == "" {
			filename, err = manager.NewestFull()
			if err != nil {
				return err
			}
		}
		hasData, dataErr := store.HasApplicationData(context.Background())
		if dataErr != nil {
			return dataErr
		}
		if !platform.IsPrivileged() && hasData {
			provided, authErr := readMaintenanceSecret("Enter server token: ", "")
			if authErr != nil {
				return authErr
			}
			if subtle.ConstantTimeCompare(provided, []byte(settings.operatorToken)) != 1 {
				return commandError{code: 77, err: errors.New("restore authorization failed")}
			}
		}
		password, err := maintenanceArchivePassword(filename)
		if err != nil {
			return err
		}
		var prepared *backup.PreparedRestore
		if filepath.Base(filename) != filename {
			prepared, err = manager.PrepareRestorePath(context.Background(), filename, password)
		} else {
			prepared, err = manager.PrepareRestore(context.Background(), filename, password)
		}
		if err != nil {
			return err
		}
		defer func() { _ = prepared.Close() }()
		if warning := backupVersionMismatchWarning(prepared.Manifest.AppVersion, support.Version); warning != "" {
			_, _ = fmt.Fprintln(os.Stderr, warning)
		}
		newPassword := []byte(nil)
		if prepared.Manifest.Encrypted {
			newPassword, err = maintenanceNewBackupPassword()
			if err != nil {
				return err
			}
		}
		if err := confirmMaintenanceRestore(filename); err != nil {
			return err
		}
		keyMaterialMismatch := false
		mismatchReason := ""
		remoteDataPresent := false
		remoteSecretsPresent := false
		if settings.databaseDriver != "sqlite" {
			keyMaterialMismatch, mismatchReason, err = archivedKeyMaterialMismatch(store, prepared.Directory)
			if err != nil {
				return err
			}
			remoteDataPresent, err = store.HasApplicationData(context.Background())
			if err != nil {
				return err
			}
			remoteSecrets, secretErr := store.ListAppSecrets(context.Background())
			if secretErr != nil {
				return secretErr
			}
			remoteSecretsPresent = len(remoteSecrets) > 0
			if keyMaterialMismatch {
				if err := removeArchivedKeyMaterial(prepared.Directory); err != nil {
					return err
				}
			}
		}
		restartService, err := stopServiceForRestore(settings)
		if err != nil {
			return err
		}
		restoreErr := func() (result error) {
			if err := store.Close(); err != nil {
				return fmt.Errorf("close database before restore: %w", err)
			}
			store = nil
			transaction, transactionErr := beginPreparedRestore(settings, prepared.Directory)
			if transactionErr != nil {
				return transactionErr
			}
			defer func() {
				if result != nil {
					result = errors.Join(result, rollbackPreparedRestore(store, transaction))
					store = nil
				}
				result = errors.Join(result, transaction.close())
			}()
			if err := transaction.apply(settings, prepared.Directory); err != nil {
				return err
			}
			restoreConfig := databaseConfigForSettings(settings, "server")
			restoreConfig.Path = sqliteRestorePath(settings)
			store, err = database.Open(context.Background(), restoreConfig)
			if err != nil {
				return fmt.Errorf("reopen restored database: %w", err)
			}
			if settings.databaseDriver == "sqlite" {
				secretExport, secretErr := os.ReadFile(filepath.Join(prepared.Directory, "app_secrets.json"))
				if secretErr != nil {
					return fmt.Errorf("read restored application secrets: %w", secretErr)
				}
				if err := store.RestoreAppSecrets(context.Background(), secretExport); err != nil {
					return err
				}
			} else {
				seedSQLite, restoreSecrets := remoteRestoreActions(
					prepared.Manifest.SourceDriver,
					prepared.Manifest.Contents,
					remoteDataPresent,
					remoteSecretsPresent,
					keyMaterialMismatch,
				)
				if seedSQLite {
					localDB := filepath.Join(prepared.Directory, "server.db")
					if _, statErr := os.Lstat(localDB); statErr != nil {
						return fmt.Errorf("SQLite backup has no server.db to seed remote database: %w", statErr)
					}
					if _, err := store.SeedFromSQLiteIfEmpty(context.Background(), localDB); err != nil {
						return err
					}
				}
				if restoreSecrets {
					secretExport, secretErr := os.ReadFile(filepath.Join(prepared.Directory, "app_secrets.json"))
					if secretErr != nil {
						return fmt.Errorf("read restored application secrets: %w", secretErr)
					}
					if _, err := store.RestoreAppSecretsIfEmpty(context.Background(), secretExport); err != nil {
						return err
					}
				}
				if keyMaterialMismatch {
					if _, err := fmt.Fprintf(os.Stderr, "WARN restore.key_material_kept mismatch=%s\n", mismatchReason); err != nil {
						return err
					}
					if err := store.RecordBackupEvent(context.Background(), "restore.key_material_kept", "warn", "mismatch="+mismatchReason); err != nil {
						return err
					}
				}
			}
			if prepared.Manifest.Encrypted {
				if err := config.WriteEffectiveConfigValue(settings.directories.Config, "backup.encryption.password", string(newPassword), settings.sources["backup.encryption.password"]); err != nil {
					return fmt.Errorf("save scheduled backup password: %w", err)
				}
			}
			if err := store.RecordBackupEvent(context.Background(), "backup.restored", "info", "filename="+filename); err != nil {
				return err
			}
			return transaction.commit()
		}()
		return errors.Join(restoreErr, restartService())
	default:
		return commandError{code: 2, err: errors.New("unsupported maintenance command")}
	}
}

func rollbackPreparedRestore(store *database.Store, transaction *preparedRestoreTransaction) error {
	var closeErr error
	if store != nil {
		closeErr = store.Close()
	}
	return errors.Join(closeErr, transaction.rollback())
}

func remoteRestoreActions(sourceDriver string, contents []string, remoteDataPresent, remoteSecretsPresent, keyMaterialMismatch bool) (seedSQLite, restoreSecrets bool) {
	if sourceDriver == "" && manifestContains(contents, "server.db") {
		sourceDriver = "sqlite"
	}
	seedSQLite = !remoteDataPresent && sourceDriver == "sqlite"
	restoreSecrets = manifestContains(contents, "app_secrets.json") && !remoteSecretsPresent && !keyMaterialMismatch
	return seedSQLite, restoreSecrets
}

func backupVersionMismatchWarning(archivedVersion, runningVersion string) string {
	if archivedVersion == "" || archivedVersion == runningVersion {
		return ""
	}
	return fmt.Sprintf("warning: backup version %s differs from running version %s", archivedVersion, runningVersion)
}

func parseMaintenanceBackupCommand(args []string) (maintenanceBackupCommand, error) {
	command := maintenanceBackupCommand{action: "help"}
	seenMaintenance := false
	positionals := make([]string, 0, 3)
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--maintenance" {
			seenMaintenance = true
			continue
		}
		if !seenMaintenance {
			command.startup = append(command.startup, arg)
			continue
		}
		switch arg {
		case "--include-ssl":
			command.includeSSL = true
		case "--include-data":
			command.includeData = true
		case "backup", "restore":
			if command.action != "help" {
				return command, errors.New("multiple maintenance commands supplied")
			}
			command.action = arg
		case "test":
			if command.action != "backup" {
				return command, errors.New("backup test must follow backup")
			}
			command.action = "test"
		case "--help", "-h":
			command.action = "help"
		default:
			if strings.HasPrefix(arg, "-") {
				command.startup = append(command.startup, arg)
				if (arg == "--server" || arg == "--config" || arg == "--data" || arg == "--cache" || arg == "--log") && index+1 < len(args) {
					index++
					command.startup = append(command.startup, args[index])
				}
				continue
			}
			positionals = append(positionals, arg)
		}
	}
	if !seenMaintenance {
		return command, errors.New("--maintenance is required")
	}
	if command.action == "backup" && len(positionals) == 2 && positionals[0] == "test" {
		command.action = "test"
		positionals = positionals[1:]
	}
	if command.action == "help" {
		if len(positionals) > 0 {
			return command, fmt.Errorf("unknown maintenance command %q", positionals[0])
		}
		return command, nil
	}
	if len(positionals) > 1 {
		return command, errors.New("maintenance command accepts at most one filename")
	}
	if len(positionals) == 1 {
		command.filename = positionals[0]
	}
	if command.action == "test" && command.filename == "" && len(positionals) > 1 {
		return command, errors.New("backup test accepts at most one filename")
	}
	return command, nil
}

func loadMaintenanceSettings(overrides startupOverrides) (serverSettings, error) {
	if overrides.serverScope == "" {
		overrides.serverScope = "user"
	}
	if overrides.serverScope == "system" && !platform.IsPrivileged() {
		return serverSettings{}, commandError{code: 77, err: errors.New("system maintenance requires root or Administrator")}
	}
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir == "" {
		if overrides.serverScope == "system" {
			directories, err := config.SystemDirectories("casapps", "casai")
			if err != nil {
				return serverSettings{}, err
			}
			overrides.configDir = directories.Config
		} else {
			directories, err := config.UserDirectories("casapps", "casai")
			if err != nil {
				return serverSettings{}, err
			}
			overrides.configDir = filepath.Join(directories.Config, "server")
		}
	}
	safeConfig, err := config.SafeDirPath(overrides.configDir)
	if err != nil {
		return serverSettings{}, fmt.Errorf("invalid configuration directory: %w", err)
	}
	overrides.configDir = safeConfig
	if err := config.EnforceConfigPermissions(overrides.configDir, true, startupPermissionWarning); err != nil {
		return serverSettings{}, err
	}
	if err := config.SeedInitOnlyEnvironment(overrides.configDir, os.Getenv, func(message string) { fmt.Fprintf(os.Stderr, "warning: %s\n", message) }); err != nil {
		return serverSettings{}, err
	}
	if err := config.EnsureBaseConfigFile(overrides.configDir); err != nil {
		return serverSettings{}, err
	}
	if err := config.EnsureEncryptionKey(overrides.configDir); err != nil {
		return serverSettings{}, err
	}
	settings, err := resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return serverSettings{}, err
	}
	setURLResolver(settings)
	if err := prepareServerDirectories(settings); err != nil {
		return serverSettings{}, err
	}
	return settings, nil
}

func maintenanceBackupRuntime(settings serverSettings, store *database.Store) (*backup.Runtime, error) {
	retention := backup.RetentionPolicy{
		MaxBackups:  integerValueAtPath(settings.values, "backup.retention.daily", 1),
		KeepWeekly:  integerValueAtPath(settings.values, "backup.retention.weekly", 0),
		KeepMonthly: integerValueAtPath(settings.values, "backup.retention.monthly", 0),
		KeepYearly:  integerValueAtPath(settings.values, "backup.retention.yearly", 0),
	}
	smtpRuntime := servercontact.NewSMTPRuntime()
	probeSMTPRuntime(context.Background(), smtpRuntime, settings.values)
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values }, smtpRuntime)
	warnings := make([]string, 0)
	runtime, runtimeErr := backup.NewRuntime(backup.RuntimeOptions{
		Primary: settings.directories.Backup, ConfigDir: settings.directories.Config,
		DataDir: settings.directories.Data, CacheDir: settings.directories.Cache,
		Project: "casai", InternalName: "casai", AppVersion: support.Version,
		SourceDriver: settings.databaseDriver, DatabasePath: settings.databaseURL,
		Password:   []byte(stringValueAtPath(settings.values, "backup.encryption.password", "")),
		Compliance: len(enabledComplianceStandards(settings.values)) > 0,
		Retention:  retention, RetentionValue: stringValueAtPath(settings.values, "backup.retention.max_size", "10%"),
		Store: store, Values: settings.values,
		Warn: func(message string, args ...any) {
			warnings = append(warnings, fmt.Sprintf(message, args...))
		},
		Notify: func(ctx context.Context, event, _, body string) error {
			return sendMaintenanceBackupNotice(ctx, settings, notifier, event, body)
		},
		PrimaryExplicit: settings.sources["backup.dir"].Kind != "" && settings.sources["backup.dir"].Kind != "default",
	})
	for _, warning := range warnings {
		if _, err := fmt.Fprintf(os.Stderr, "warning: %s\n", warning); err != nil {
			return nil, errors.Join(runtimeErr, err)
		}
	}
	return runtime, runtimeErr
}

func sendMaintenanceBackupNotice(ctx context.Context, settings serverSettings, notifier *servercontact.AdminNotifier, event, body string) error {
	if notifier == nil || !notifier.Available(settings.values) || strings.TrimSpace(stringValueAtPath(settings.values, "contact.admin.email", "")) == "" {
		return nil
	}
	subject, renderedBody, enabled, err := renderMaintenanceBackupNotice(settings, event, body)
	if err != nil || !enabled {
		return err
	}
	webhookEvent := "backup.failed"
	if event == "backup_complete" {
		webhookEvent = "backup.created"
	}
	return notifier.SendAdminEvent(ctx, webhookEvent, subject, renderedBody)
}

func renderMaintenanceBackupNotice(settings serverSettings, event, body string) (subject, renderedBody string, enabled bool, resultErr error) {
	values := settings.values
	notificationEvent := "backup_failed"
	messageKey := "notice.backup_failed"
	subjectKey := "notice.backup_failed_subject"
	templateName := "backup_failed"
	defaultSubject := "Backup Failed - {app_name}"
	if event == "backup_complete" {
		notificationEvent = "backup_complete"
		messageKey = "notice.backup_complete"
		subjectKey = "notice.backup_complete_subject"
		templateName = "backup_complete"
		defaultSubject = "Backup Complete - {app_name}"
	}
	if event != "backup.failed" && event != "backup_complete" {
		return "", "", false, nil
	}
	if !notificationEventEnabled(values, notificationEvent) {
		return "", "", false, nil
	}
	fqdn := resolvedFQDN()
	if fqdn == "" || strings.Contains(fqdn, "{") {
		_, fqdn, _ = GetURLVars(nil)
	}
	locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
	if err != nil {
		return "", "", false, err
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
	if event == "backup_complete" && localizedSubject == "" {
		localizedSubject = defaultSubject
	}
	renderedSubject, renderedBody, err := renderBackupEmailTemplate(settings.directories.Config, templateName, localizedSubject, message, variables)
	if err != nil {
		return "", "", false, err
	}
	if !strings.Contains(renderedBody, appName) || fqdn != "" && !strings.Contains(renderedBody, fqdn) {
		renderedBody += fmt.Sprintf("\n\n%s (%s)", appName, fqdn)
	}
	if appURL != "" && !strings.Contains(renderedBody, appURL) {
		renderedBody += "\n" + appURL
	}
	return renderedSubject, renderedBody, true, nil
}

func maintenanceArchivePassword(filename string) ([]byte, error) {
	if !strings.HasSuffix(filename, ".enc") {
		return nil, nil
	}
	if value := os.Getenv("CASAI_BACKUP_PASSWORD"); value != "" {
		return []byte(value), nil
	}
	return readMaintenanceSecret("Enter backup password: ", "CASAI_BACKUP_PASSWORD")
}

func maintenanceNewBackupPassword() ([]byte, error) {
	if value := os.Getenv("CASAI_BACKUP_PASSWORD_NEW"); value != "" {
		return []byte(value), nil
	}
	first, err := readMaintenanceSecret("Enter new scheduled backup password: ", "CASAI_BACKUP_PASSWORD_NEW")
	if err != nil {
		return nil, err
	}
	second, err := readMaintenanceSecret("Confirm new scheduled backup password: ", "CASAI_BACKUP_PASSWORD_NEW")
	if err != nil {
		return nil, err
	}
	if string(first) != string(second) {
		return nil, errors.New("scheduled backup passwords do not match")
	}
	return first, nil
}

func readMaintenanceSecret(prompt, environmentVariable string) ([]byte, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		if environmentVariable != "" {
			return nil, fmt.Errorf("interactive input unavailable; set %s for non-interactive use", environmentVariable)
		}
		return nil, errors.New("interactive input is required")
	}
	if _, err := fmt.Fprint(os.Stderr, prompt); err != nil {
		return nil, err
	}
	value, err := term.ReadPassword(int(os.Stdin.Fd()))
	_, _ = fmt.Fprintln(os.Stderr)
	return value, err
}

func confirmMaintenanceRestore(filename string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("restore requires an interactive typed confirmation")
	}
	if _, err := fmt.Fprint(os.Stderr, "Type RESTORE to continue: "); err != nil {
		return err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !validMaintenanceRestoreConfirmation(line) {
		return errors.New("restore confirmation did not match")
	}
	return nil
}

func validMaintenanceRestoreConfirmation(value string) bool {
	value = strings.TrimSuffix(value, "\n")
	value = strings.TrimSuffix(value, "\r")
	return value == "RESTORE"
}

type preparedRestoreTransaction struct {
	targets      []restoreTarget
	rollbackRoot string
	preserve     bool
	committed    bool
	rolledBack   bool
}

type restoreJournal struct {
	Targets []restoreJournalTarget `json:"targets"`
}

type restoreJournalTarget struct {
	Path      string `json:"path"`
	Backup    string `json:"backup"`
	Existed   bool   `json:"existed"`
	Directory bool   `json:"directory"`
}

func beginPreparedRestore(settings serverSettings, stage string) (*preparedRestoreTransaction, error) {
	targets, err := preparedBackupTargets(settings, stage)
	if err != nil {
		return nil, err
	}
	rollbackRoot, err := os.MkdirTemp(filepath.Join(settings.directories.Cache, "tmp"), "casai-restore-rollback-")
	if err != nil {
		return nil, fmt.Errorf("create restore rollback staging directory: %w", err)
	}
	rollback, err := captureRestoreTargets(targets, rollbackRoot)
	if err != nil {
		_ = os.RemoveAll(rollbackRoot)
		return nil, err
	}
	if err := writeRestoreJournal(rollbackRoot, rollback); err != nil {
		_ = os.RemoveAll(rollbackRoot)
		return nil, fmt.Errorf("persist restore rollback journal: %w", err)
	}
	return &preparedRestoreTransaction{targets: rollback, rollbackRoot: rollbackRoot}, nil
}

func (transaction *preparedRestoreTransaction) apply(settings serverSettings, stage string) error {
	if transaction == nil {
		return errors.New("restore transaction is unavailable")
	}
	return applyPreparedBackupUnsafe(settings, stage)
}

func (transaction *preparedRestoreTransaction) rollback() error {
	if transaction == nil {
		return nil
	}
	if err := rollbackRestoreTargets(transaction.targets); err != nil {
		transaction.preserve = true
		return fmt.Errorf("restore rollback failed; recovery files preserved at %s: %w", transaction.rollbackRoot, err)
	}
	transaction.rolledBack = true
	return nil
}

func (transaction *preparedRestoreTransaction) commit() error {
	if transaction == nil || transaction.rollbackRoot == "" {
		return errors.New("restore transaction is unavailable")
	}
	committedPath := filepath.Join(transaction.rollbackRoot, "committed")
	if committed, err := readRestoreCommitMarker(committedPath); err != nil {
		return err
	} else if committed {
		transaction.committed = true
		return nil
	}
	file, err := os.CreateTemp(transaction.rollbackRoot, ".commit-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write([]byte("committed\n")); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, committedPath); err != nil {
		return err
	}
	if err := syncMaintenanceDirectory(transaction.rollbackRoot); err != nil {
		return err
	}
	transaction.committed = true
	return nil
}

func (transaction *preparedRestoreTransaction) close() error {
	if transaction == nil || transaction.rollbackRoot == "" || transaction.preserve {
		return nil
	}
	if !transaction.committed && !transaction.rolledBack {
		return errors.New("restore transaction cannot be removed before commit or rollback")
	}
	if err := os.RemoveAll(transaction.rollbackRoot); err != nil {
		return fmt.Errorf("remove restore rollback staging directory %s: %w", transaction.rollbackRoot, err)
	}
	return syncMaintenanceDirectory(filepath.Dir(transaction.rollbackRoot))
}

func applyPreparedBackup(settings serverSettings, stage string) error {
	transaction, err := beginPreparedRestore(settings, stage)
	if err != nil {
		return err
	}
	if err := applyPreparedBackupUnsafe(settings, stage); err != nil {
		return errors.Join(err, transaction.rollback(), transaction.close())
	}
	if err := transaction.commit(); err != nil {
		return errors.Join(err, transaction.rollback(), transaction.close())
	}
	return transaction.close()
}

func writeRestoreJournal(root string, targets []restoreTarget) error {
	journal := restoreJournal{Targets: make([]restoreJournalTarget, 0, len(targets))}
	for _, target := range targets {
		journal.Targets = append(journal.Targets, restoreJournalTarget{
			Path: target.path, Backup: target.backup, Existed: target.existed, Directory: target.directory,
		})
	}
	data, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	path := filepath.Join(root, "journal.json")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return syncMaintenanceDirectory(root)
}

func recoverInterruptedRestores(cacheDir string) error {
	root := filepath.Join(cacheDir, "tmp")
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "casai-restore-rollback-") {
			continue
		}
		stage := filepath.Join(root, entry.Name())
		info, err := os.Lstat(stage)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("restore recovery path is not a real directory: %s", stage)
		}
		journalPath := filepath.Join(stage, "journal.json")
		journalFile, err := openUpdateFileNoFollow(journalPath, os.O_RDONLY)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if removeErr := os.RemoveAll(stage); removeErr != nil {
					return removeErr
				}
				continue
			}
			return err
		}
		var journal restoreJournal
		decodeErr := json.NewDecoder(io.LimitReader(journalFile, 1<<20)).Decode(&journal)
		closeErr := journalFile.Close()
		if err := errors.Join(decodeErr, closeErr); err != nil {
			return fmt.Errorf("read restore recovery journal: %w", err)
		}
		targets := make([]restoreTarget, 0, len(journal.Targets))
		for _, target := range journal.Targets {
			backup := ""
			if target.Existed {
				backup, err = filepath.Abs(target.Backup)
				if err != nil || filepath.Dir(backup) != stage {
					return errors.New("restore recovery journal contains an invalid backup path")
				}
			}
			if target.Path == "" || !filepath.IsAbs(target.Path) {
				return errors.New("restore recovery journal contains an invalid target path")
			}
			targets = append(targets, restoreTarget{path: target.Path, backup: backup, existed: target.Existed, directory: target.Directory})
		}
		committed, err := readRestoreCommitMarker(filepath.Join(stage, "committed"))
		if err != nil {
			return err
		}
		if committed {
			if err := os.RemoveAll(stage); err != nil {
				return err
			}
			if err := syncMaintenanceDirectory(root); err != nil {
				return err
			}
			continue
		}
		if err := rollbackRestoreTargets(targets); err != nil {
			return fmt.Errorf("recover interrupted restore %s: %w", entry.Name(), err)
		}
		if err := os.RemoveAll(stage); err != nil {
			return err
		}
		if err := syncMaintenanceDirectory(root); err != nil {
			return err
		}
	}
	return nil
}

func readRestoreCommitMarker(path string) (bool, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 16))
	if err != nil {
		return false, err
	}
	if string(data) != "committed\n" {
		return false, errors.New("restore commit marker is invalid")
	}
	return true, nil
}

func applyPreparedBackupUnsafe(settings serverSettings, stage string) error {
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() && !entry.IsDir() {
			continue
		}
		name := entry.Name()
		source := filepath.Join(stage, name)
		if entry.IsDir() {
			var destination string
			switch name {
			case "server.d", "security", "template", "ssl":
				destination = filepath.Join(settings.directories.Config, name)
			case "assets":
				destination = filepath.Join(settings.directories.Data, "assets")
			case "data":
				destination = settings.directories.Data
			case "tls":
				if err := restoreReferencedTLS(settings, source); err != nil {
					return err
				}
				continue
			case "ssl-external":
				if err := restoreExternalTLS(settings, source); err != nil {
					return err
				}
				continue
			default:
				continue
			}
			if err := replaceMaintenanceTree(source, destination); err != nil {
				return err
			}
			continue
		}
		var destination string
		switch name {
		case "server.yml", "secrets.yml":
			destination = filepath.Join(settings.directories.Config, name)
		case "server.db":
			if settings.databaseDriver != "sqlite" {
				continue
			}
			destination = sqliteRestorePath(settings)
		case "app_secrets.json":
			continue
		default:
			continue
		}
		if err := copyMaintenanceFile(source, destination, name == "secrets.yml" || name == "server.db"); err != nil {
			return err
		}
	}
	return nil
}

type restoreTarget struct {
	path      string
	backup    string
	existed   bool
	directory bool
}

func preparedBackupTargets(settings serverSettings, stage string) ([]restoreTarget, error) {
	entries, err := os.ReadDir(stage)
	if err != nil {
		return nil, err
	}
	hasData := false
	for _, entry := range entries {
		if entry.Name() == "data" && entry.IsDir() {
			hasData = true
		}
	}
	paths := make(map[string]bool)
	add := func(path string) {
		if path != "" {
			paths[filepath.Clean(path)] = true
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			switch name {
			case "server.d", "security", "template", "ssl":
				add(filepath.Join(settings.directories.Config, name))
			case "assets":
				if !hasData {
					add(filepath.Join(settings.directories.Data, "assets"))
				}
			case "data":
				add(settings.directories.Data)
			case "tls":
				for _, item := range []struct{ archiveName, key string }{
					{"cache-ca", "db.cache.tls.ca"}, {"cache-cert", "db.cache.tls.cert"}, {"cache-key", "db.cache.tls.key"},
					{"syslog-ca", "logging.syslog.tls.ca"}, {"syslog-client-cert", "logging.syslog.tls.cert"}, {"syslog-client-key", "logging.syslog.tls.key"},
				} {
					if _, statErr := os.Lstat(filepath.Join(stage, name, item.archiveName)); statErr == nil {
						configured := stringValueAtPath(settings.values, item.key, "")
						if configured != "" && !filepath.IsAbs(configured) {
							configured = filepath.Join(settings.directories.Config, configured)
						}
						add(configured)
					}
				}
			case "ssl-external":
				add(filepath.Join(settings.directories.Config, "ssl"))
				add(filepath.Join(settings.directories.Config, "server.yml"))
				for _, key := range []string{"ssl.cert", "ssl.key"} {
					source := settings.sources[key]
					if source.Kind == "file" {
						add(source.Name)
					}
				}
			}
			continue
		}
		switch name {
		case "server.yml":
			add(filepath.Join(settings.directories.Config, name))
		case "secrets.yml":
			add(filepath.Join(settings.directories.Config, name))
		case "server.db":
			if settings.databaseDriver == "sqlite" {
				add(sqliteRestorePath(settings))
			}
		}
	}
	result := make([]restoreTarget, 0, len(paths))
	for path := range paths {
		result = append(result, restoreTarget{path: path})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].path < result[j].path })
	return result, nil
}

func captureRestoreTargets(targets []restoreTarget, rollbackRoot string) ([]restoreTarget, error) {
	for index := range targets {
		info, err := os.Lstat(targets[index].path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("restore target is not a regular file or directory: %s", targets[index].path)
		}
		targets[index].existed = true
		targets[index].directory = info.IsDir()
		targets[index].backup = filepath.Join(rollbackRoot, fmt.Sprintf("%06d", index))
		if info.IsDir() {
			if err := copyMaintenanceTree(targets[index].path, targets[index].backup); err != nil {
				return nil, err
			}
		} else if err := copyMaintenanceFile(targets[index].path, targets[index].backup, info.Mode().Perm()&0o077 == 0); err != nil {
			return nil, err
		}
	}
	return targets, nil
}

func rollbackRestoreTargets(targets []restoreTarget) error {
	var failures []error
	for index := len(targets) - 1; index >= 0; index-- {
		target := targets[index]
		if err := os.RemoveAll(target.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, fmt.Errorf("remove partial restore target %s: %w", target.path, err))
			continue
		}
		if !target.existed {
			if err := syncMaintenanceDirectory(filepath.Dir(target.path)); err != nil {
				failures = append(failures, fmt.Errorf("sync removed restore target parent for %s: %w", target.path, err))
			}
			continue
		}
		var err error
		if target.directory {
			err = replaceMaintenanceTree(target.backup, target.path)
		} else {
			err = copyMaintenanceFile(target.backup, target.path, true)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("restore prior target %s: %w", target.path, err))
			continue
		}
		if err := syncMaintenanceDirectory(filepath.Dir(target.path)); err != nil {
			failures = append(failures, fmt.Errorf("sync restored target parent for %s: %w", target.path, err))
		}
	}
	return errors.Join(failures...)
}

func replaceMaintenanceTree(source, destination string) error {
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return fmt.Errorf("create restore target parent: %w", err)
	}
	staged, err := os.MkdirTemp(parent, ".casai-restore-new-")
	if err != nil {
		return fmt.Errorf("stage restored directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(staged) }()
	if err := copyMaintenanceTree(source, staged); err != nil {
		return err
	}
	if err := os.Chmod(staged, 0o700); err != nil {
		return err
	}
	backupPath := ""
	if _, err := os.Lstat(destination); err == nil {
		backupPath, err = os.MkdirTemp(parent, ".casai-restore-old-")
		if err != nil {
			return fmt.Errorf("stage previous restore directory: %w", err)
		}
		if err := os.Remove(backupPath); err != nil {
			return err
		}
		if err := os.Rename(destination, backupPath); err != nil {
			return fmt.Errorf("move previous restore directory: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(staged, destination); err != nil {
		if backupPath != "" {
			return errors.Join(fmt.Errorf("install restored directory: %w", err), os.Rename(backupPath, destination))
		}
		return fmt.Errorf("install restored directory: %w", err)
	}
	if backupPath != "" {
		if err := os.RemoveAll(backupPath); err != nil {
			return fmt.Errorf("remove previous restore directory: %w", err)
		}
	}
	return syncMaintenanceDirectory(parent)
}

func manifestContains(contents []string, target string) bool {
	for _, item := range contents {
		if item == target {
			return true
		}
	}
	return false
}

func archivedKeyMaterialMismatch(store *database.Store, stage string) (bool, string, error) {
	content, err := os.ReadFile(filepath.Join(stage, "app_secrets.json"))
	if err != nil {
		return false, "", fmt.Errorf("read archived application secrets: %w", err)
	}
	var archived []database.SecretRecord
	if err := json.Unmarshal(content, &archived); err != nil {
		return false, "", fmt.Errorf("decode archived application secrets: %w", err)
	}
	archivedSecret := ""
	for _, record := range archived {
		if record.Name == "installation_secret" {
			archivedSecret = record.Value
			break
		}
	}
	if archivedSecret == "" {
		return false, "", errors.New("archived installation_secret is missing")
	}
	installationMismatch := false
	decoded, decodeErr := base64.StdEncoding.DecodeString(archivedSecret)
	if decodeErr != nil || len(decoded) != 32 {
		return false, "", errors.New("archived installation_secret is invalid")
	}
	liveSecret, _, found, secretErr := store.GetAppSecretBytes(context.Background(), "installation_secret")
	if secretErr != nil {
		return false, "", secretErr
	}
	liveSecrets, listErr := store.ListAppSecrets(context.Background())
	if listErr != nil {
		return false, "", listErr
	}
	if found && subtle.ConstantTimeCompare(decoded, liveSecret) != 1 || !found && len(liveSecrets) > 0 {
		installationMismatch = true
	}
	archivedFingerprint, archivedHasPGP, err := pgpFingerprint(filepath.Join(stage, "security"))
	if err != nil {
		return false, "", fmt.Errorf("read archived PGP fingerprint: %w", err)
	}
	metadataStore, err := newPGPDatabaseStore(store)
	if err != nil {
		return false, "", err
	}
	liveMetadata, err := metadataStore.GetPGPMetadata(context.Background())
	if err != nil && !errors.Is(err, security.ErrPGPMetadataNotFound) {
		return false, "", fmt.Errorf("read live PGP metadata: %w", err)
	}
	liveHasPGP := liveMetadata != nil && !liveMetadata.Revoked
	liveFingerprint := ""
	if liveHasPGP {
		liveFingerprint = liveMetadata.Fingerprint
	}
	pgpMismatch := pgpKeyMaterialMismatch(archivedFingerprint, archivedHasPGP, liveFingerprint, liveHasPGP)
	if installationMismatch {
		if pgpMismatch {
			return true, "installation_secret,pgp_fingerprint", nil
		}
		return true, "installation_secret", nil
	}
	if pgpMismatch {
		return true, "pgp_fingerprint", nil
	}
	return false, "", nil
}

func pgpKeyMaterialMismatch(archivedFingerprint string, archivedAvailable bool, liveFingerprint string, liveAvailable bool) bool {
	if archivedAvailable != liveAvailable {
		return true
	}
	return archivedAvailable && !strings.EqualFold(archivedFingerprint, liveFingerprint)
}

func pgpFingerprint(directory string) (string, bool, error) {
	publicKey := filepath.Join(directory, "pgp.pub.asc")
	info, err := os.Lstat(publicKey)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() {
		return "", false, errors.New("PGP public key path is not a regular file")
	}
	zeroKey := bytes.Repeat([]byte{0}, 32)
	manager, err := security.NewPGPManager(security.PGPOptions{
		Directory: directory, InstallationSecret: zeroKey, EncryptionKey: zeroKey,
		IdentityName: "casai Security", IdentityEmail: "security@example.invalid",
	})
	if err != nil {
		return "", false, err
	}
	fingerprint, err := manager.Fingerprint()
	return fingerprint, true, err
}

func removeArchivedKeyMaterial(stage string) error {
	for _, path := range []string{
		filepath.Join(stage, "secrets.yml"),
		filepath.Join(stage, "security", "pgp.pub.asc"),
		filepath.Join(stage, "security", "pgp.priv.asc.enc"),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("preserve live key material while restoring: %w", err)
		}
	}
	return nil
}

func stopServiceForRestore(settings serverSettings) (func() error, error) {
	noRestart := func() error { return nil }
	binaryPath, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate server binary for restore coordination: %w", err)
	}
	binaryPath, err = filepath.Abs(binaryPath)
	if err != nil {
		return nil, err
	}
	managerContext, cancelManager := context.WithTimeout(context.Background(), 30*time.Second)
	manager, err := service.New(managerContext, service.Spec{
		ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
		BinaryPath: binaryPath, DocsURL: "https://github.com/casapps/casai/tree/main/docs",
		ConfigDir: settings.directories.Config, DataDir: settings.directories.Data,
		CacheDir: settings.directories.Cache, LogDir: settings.directories.Log,
		BackupDir: settings.directories.Backup, PIDDir: servicePIDDirectory(settings.serverScope),
		System: settings.serverScope == "system",
	}, service.ExecRunner{}, nil, platform.IsPrivileged())
	cancelManager()
	if errors.Is(err, service.ErrUnavailable) {
		return noRestart, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect server service before restore: %w", err)
	}
	definition := manager.DefinitionPath()
	if manager.Kind != service.WindowsService && manager.Kind != service.TaskScheduler && !filepath.IsAbs(definition) {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil {
			return nil, homeErr
		}
		definition = filepath.Join(home, definition)
	}
	if manager.Kind != service.WindowsService && manager.Kind != service.TaskScheduler {
		if _, err := os.Lstat(definition); errors.Is(err, os.ErrNotExist) {
			return noRestart, nil
		} else if err != nil {
			return nil, fmt.Errorf("inspect server service definition: %w", err)
		}
	}
	statusContext, cancelStatus := context.WithTimeout(context.Background(), 30*time.Second)
	status, statusErr := manager.Status(statusContext)
	cancelStatus()
	text := strings.ToLower(string(status))
	if statusErr != nil {
		text += " " + strings.ToLower(statusErr.Error())
	}
	active, inactive := serviceStatusState(manager.Kind, text)
	if inactive {
		return noRestart, nil
	}
	if !active {
		return nil, errors.New("cannot determine whether the server service is running; restore refused")
	}
	stopContext, cancelStop := context.WithTimeout(context.Background(), 30*time.Second)
	stopErr := manager.Stop(stopContext)
	cancelStop()
	if stopErr != nil {
		return nil, fmt.Errorf("stop server before restore: %w", stopErr)
	}
	return func() error {
		startContext, cancelStart := context.WithTimeout(context.Background(), 90*time.Second)
		startErr := manager.Start(startContext)
		cancelStart()
		if startErr != nil {
			return fmt.Errorf("restart server after restore: %w", startErr)
		}
		return nil
	}, nil
}

func serviceStatusState(kind service.ManagerKind, status string) (active, inactive bool) {
	switch kind {
	case service.Systemd, service.UserSystemd:
		return strings.Contains(status, "active (running)") || strings.Contains(status, "active (exited)"),
			strings.Contains(status, "inactive") || strings.Contains(status, "failed") || strings.Contains(status, "not loaded") || strings.Contains(status, "could not be found")
	case service.OpenRC:
		return strings.Contains(status, "started"), strings.Contains(status, "stopped")
	case service.Runit:
		return strings.Contains(status, "run:"), strings.Contains(status, "down:")
	case service.S6:
		return strings.HasPrefix(strings.TrimSpace(status), "up "), strings.HasPrefix(strings.TrimSpace(status), "down ")
	case service.Launchd:
		return strings.Contains(status, "pid =") || strings.Contains(status, "pid "), strings.Contains(status, "could not find")
	case service.LaunchAgent:
		return strings.Contains(status, "state = running"), strings.Contains(status, "could not find") || strings.Contains(status, "not found")
	case service.WindowsService:
		return strings.Contains(status, "running"), strings.Contains(status, "stopped")
	case service.TaskScheduler:
		return strings.Contains(status, "running"), strings.Contains(status, "ready") || strings.Contains(status, "disabled")
	case service.BSDRCD:
		return strings.Contains(status, "is running"), strings.Contains(status, "is not running")
	case service.SysVinit:
		return strings.Contains(status, "is running"), strings.Contains(status, "not running") || strings.Contains(status, "stopped")
	default:
		return false, false
	}
}

func sqliteRestorePath(settings serverSettings) string {
	path := settings.databaseURL
	if parsed, err := url.Parse(path); err == nil && parsed.Scheme == "file" {
		path = parsed.Path
	}
	if path == "" || strings.Contains(path, "://") {
		path = filepath.Join(settings.databaseDir, "server.db")
	}
	return path
}

func restoreReferencedTLS(settings serverSettings, sourceRoot string) error {
	files := map[string]struct {
		key, fallback string
		private       bool
	}{
		"cache-ca": {"db.cache.tls.ca", "", false}, "cache-cert": {"db.cache.tls.cert", "", false}, "cache-key": {"db.cache.tls.key", "", true},
		"syslog-ca": {"logging.syslog.tls.ca", "", false}, "syslog-client-cert": {"logging.syslog.tls.cert", "", false}, "syslog-client-key": {"logging.syslog.tls.key", "", true},
	}
	entries, err := os.ReadDir(sourceRoot)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		item, ok := files[entry.Name()]
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		configured := stringValueAtPath(settings.values, item.key, "")
		if configured == "" {
			continue
		}
		destination := configured
		if !filepath.IsAbs(destination) {
			destination = filepath.Join(settings.directories.Config, destination)
		}
		if err := copyMaintenanceFile(filepath.Join(sourceRoot, entry.Name()), destination, item.private); err != nil {
			return err
		}
	}
	return nil
}

func restoreExternalTLS(settings serverSettings, sourceRoot string) error {
	for _, item := range []struct {
		name, key, filename string
		private             bool
	}{
		{"cert.pem", "ssl.cert", "casai-restore-cert.pem", false},
		{"key.pem", "ssl.key", "casai-restore-key.pem", true},
	} {
		source := filepath.Join(sourceRoot, item.name)
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		destination := filepath.Join(settings.directories.Config, "ssl", item.filename)
		if err := copyMaintenanceFile(source, destination, item.private); err != nil {
			return err
		}
		if err := config.WriteEffectiveConfigValue(settings.directories.Config, item.key, destination, settings.sources[item.key]); err != nil {
			return fmt.Errorf("rewrite restored %s path: %w", item.key, err)
		}
	}
	return nil
}

func copyMaintenanceTree(source, destination string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if entry.Type().IsRegular() {
			return copyMaintenanceFile(path, target, privateRestoreFile(entry.Name()))
		}
		return nil
	})
}

func privateRestoreFile(name string) bool {
	name = strings.ToLower(name)
	for _, marker := range []string{"key", "priv", "secret", "token", "credential"} {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func copyMaintenanceFile(source, destination string, private bool) error {
	mode := os.FileMode(0o644)
	if private {
		mode = 0o600
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".casai-restore-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(destination))
}
