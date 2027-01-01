package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/blocklist"
	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/geoip"
	"github.com/casapps/casai/src/server/logrotation"
	serverscheduler "github.com/casapps/casai/src/server/scheduler"
	"github.com/casapps/casai/src/server/security"
	"github.com/casapps/casai/src/support"
)

type maintenanceSchedulerCommand struct {
	action  string
	taskID  string
	startup []string
}

func isMaintenanceSchedulerCommand(args []string) bool {
	for index := 0; index+1 < len(args); index++ {
		if args[index] == "--maintenance" {
			return args[index+1] == "scheduler"
		}
	}
	return false
}

func parseMaintenanceSchedulerCommand(args []string) (maintenanceSchedulerCommand, error) {
	command := maintenanceSchedulerCommand{}
	maintenanceIndex := -1
	for index, argument := range args {
		if argument == "--maintenance" {
			if maintenanceIndex >= 0 {
				return command, errors.New("multiple maintenance commands supplied")
			}
			maintenanceIndex = index
		}
	}
	if maintenanceIndex < 0 || maintenanceIndex+1 >= len(args) || args[maintenanceIndex+1] != "scheduler" {
		return command, errors.New("scheduler maintenance command is required")
	}
	command.startup = append(command.startup, args[:maintenanceIndex]...)
	positionals := make([]string, 0, 2)
	for index := maintenanceIndex + 2; index < len(args); index++ {
		argument := args[index]
		if strings.HasPrefix(argument, "-") {
			command.startup = append(command.startup, argument)
			if maintenanceFlagHasValue(argument) {
				if index+1 >= len(args) {
					return command, fmt.Errorf("startup option %s requires a value", argument)
				}
				index++
				command.startup = append(command.startup, args[index])
			}
			continue
		}
		positionals = append(positionals, argument)
	}
	if len(positionals) < 1 || len(positionals) > 2 {
		return command, errors.New("scheduler command requires one action and at most one task id")
	}
	command.action = positionals[0]
	switch command.action {
	case "list":
		if len(positionals) != 1 {
			return command, errors.New("scheduler list does not accept a task id")
		}
	case "show", "history", "run", "enable", "disable":
		if len(positionals) != 2 || !validSchedulerTaskID(positionals[1]) {
			return command, errors.New("scheduler action requires a valid task id")
		}
		command.taskID = positionals[1]
	default:
		return command, errors.New("scheduler action must be list, show, history, run, enable, or disable")
	}
	return command, nil
}

func validSchedulerTaskID(id string) bool {
	if _, ok := schedulerDefinition(id); !ok {
		return false
	}
	return true
}

func runMaintenanceScheduler(args []string) error {
	command, err := parseMaintenanceSchedulerCommand(args)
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
	ctx := context.Background()
	store, err := database.Open(ctx, databaseConfigForSettings(settings, "server"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		return err
	}
	actor, err := authorizeMaintenanceScheduler(ctx, settings)
	if err != nil {
		return commandError{code: 77, err: err}
	}
	if err := attachMaintenanceAuditSink(store, settings); err != nil {
		return err
	}
	if command.action == "run" {
		return runMaintenanceSchedulerTask(ctx, command.taskID, settings, store, actor)
	}
	if command.action == "enable" || command.action == "disable" {
		return changeMaintenanceSchedulerEnabled(ctx, command, settings, store, actor)
	}
	return printMaintenanceScheduler(ctx, command, settings, store)
}

func authorizeMaintenanceScheduler(_ context.Context, settings serverSettings) (PGPActionActor, error) {
	current, err := user.Current()
	if err != nil {
		return PGPActionActor{}, errors.New("cannot identify the local operator")
	}
	if platform.IsPrivileged() {
		return PGPActionActor{Type: "root", ID: "uid:" + current.Uid, OSUsername: current.Username}, nil
	}
	provided, err := readMaintenanceSecret("Enter server token: ", "")
	if err != nil {
		return PGPActionActor{}, err
	}
	if subtle.ConstantTimeCompare(provided, []byte(settings.operatorToken)) != 1 {
		return PGPActionActor{}, errors.New("scheduler maintenance authorization failed")
	}
	return PGPActionActor{Type: "server_token", ID: "operator", OSUsername: current.Username}, nil
}

func attachMaintenanceAuditSink(store *database.Store, settings serverSettings) error {
	name := stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log")
	if name == "" || !validUpdateAuditFilename(name) {
		name = "audit.log"
	}
	if settings.serverScope == "user" {
		if strings.TrimSpace(stringValueAtPath(settings.values, "logging.audit_log.group", "")) != "" {
			fmt.Fprintln(os.Stderr, "WARN log.audit.group_ignored scope=user")
		}
		if err := prepareUserAuditPermissions(settings.directories.Log, name); err != nil {
			return fmt.Errorf("prepare user audit permissions: %w", err)
		}
	}
	path := filepath.Join(settings.directories.Log, name)
	if err := logrotation.VerifyAudit(path); err != nil {
		if reportErr := logrotation.ReportAuditIntegrityFormat(path, err, stringValueAtPath(settings.values, "logging.audit_log.format", "ocsf"), auditProductMetadata()); reportErr != nil {
			return fmt.Errorf("audit chain verification failed: %w", reportErr)
		}
	}
	remote := &auditRemotePublisher{enabled: strings.TrimSpace(stringValueAtPath(settings.values, "metric.loki.url", "")) != "" || strings.TrimSpace(stringValueAtPath(settings.values, "logging.syslog.address", "")) != ""}
	store.SetAuditSink(func(entry database.AuditEntry) (string, error) {
		return appendDatabaseAudit(path, entry, configuredSecretValues(settings.values), remote, auditOutputOptionsFor(settings.values))
	})
	return nil
}

func changeMaintenanceSchedulerEnabled(ctx context.Context, command maintenanceSchedulerCommand, settings serverSettings, store *database.Store, actor PGPActionActor) error {
	definition, found := schedulerDefinition(command.taskID)
	if !found {
		return commandError{code: 2, err: errors.New("unknown scheduler task")}
	}
	enabled := command.action == "enable"
	if !enabled && !definition.Skippable {
		return commandError{code: 2, err: errors.New("scheduler task cannot be disabled")}
	}
	key := "scheduler." + command.taskID + ".enabled"
	oldEnabled := definition.Enabled
	if configured, ok := valueAtPath(settings.values, key).(bool); ok {
		oldEnabled = configured
	}
	var writeErr error
	if oldEnabled != enabled {
		writeErr = config.WriteEffectiveConfigValue(settings.directories.Config, key, enabled, settings.sources[key])
	}
	action := "task_disabled"
	if enabled {
		action = "task_enabled"
	}
	auditErr := store.RecordSchedulerAction(ctx, database.SchedulerActionAudit{
		Action: action, TaskID: command.taskID, ActorType: actor.Type, ActorID: actor.ID,
		OldEnabled: &oldEnabled, NewEnabled: &enabled, Succeeded: writeErr == nil, Error: schedulerAuditError(writeErr, settings.values),
	})
	if err := errors.Join(writeErr, auditErr); err != nil {
		return err
	}
	_, err := fmt.Fprintf(os.Stdout, "%s %s\n", command.taskID, schedulerEnabledWord(enabled))
	return err
}

func schedulerEnabledWord(enabled bool) string {
	if enabled {
		return "enabled"
	}
	return "disabled"
}

func runMaintenanceSchedulerTask(ctx context.Context, id string, settings serverSettings, store *database.Store, actor PGPActionActor) (resultErr error) {
	if _, found := schedulerDefinition(id); !found {
		return commandError{code: 2, err: errors.New("unknown scheduler task")}
	}
	defer func() {
		auditErr := store.RecordSchedulerAction(ctx, database.SchedulerActionAudit{
			Action: "task_manual_run", TaskID: id, ActorType: actor.Type, ActorID: actor.ID,
			Succeeded: resultErr == nil, Error: schedulerAuditError(resultErr, settings.values),
		})
		resultErr = errors.Join(resultErr, auditErr)
	}()
	var userStore *database.Store
	if settings.serverScope == "system" {
		var err error
		userStore, err = database.OpenUserStoreRecovering(ctx, databaseConfigForSettings(settings, "user"))
		if err != nil {
			if userStore != nil {
				_ = userStore.Close()
			}
			return err
		}
		defer func() { _ = userStore.Close() }()
	}
	tlsSettings, err := readTLSSettingsForMode(settings.directories.Config, stringValueAtPath(settings.values, "server.mode", "production"))
	if err != nil {
		return err
	}
	tlsConfig, err := tlsSettings.configForListeners(settings.ports)
	if err != nil {
		return err
	}
	monitor := NewHealthMonitor(HealthProbeFuncs{})
	geoIPManager, err := geoip.NewManager(filepath.Join(settings.directories.Data, "security", "geoip"), nil, "casai/"+support.Version)
	if err != nil {
		return err
	}
	defer func() { _ = geoIPManager.Close() }()
	blocklistManager, err := blocklist.NewManager(filepath.Join(settings.directories.Data, "security", "blocklists"), nil)
	if err != nil {
		return err
	}
	defer func() { _ = blocklistManager.Close() }()
	sources, invalid := blocklistSources(valueAtPath(settings.values, "security.blocklists.sources"))
	for _, source := range invalid {
		fmt.Fprintln(os.Stderr, "WARN blocklist.source_invalid", source)
	}
	if err := blocklistManager.Configure(sources); err != nil {
		return err
	}
	var cacheStore servercache.Store = servercache.NewMemory(stringValueAtPath(settings.values, "db.cache.key_prefix", "casai:"), 10000, time.Hour)
	if cacheSettings, cacheSettingsErr := cacheSettingsFrom(settings.values, settings.directories.Config); cacheSettingsErr == nil {
		if configuredCache, _, cacheOpenErr := openConfiguredCache(cacheSettings); cacheOpenErr == nil && configuredCache != nil {
			cacheStore = configuredCache
		}
	}
	defer func() {
		if err := cacheStore.Close(); err != nil {
			fmt.Fprintln(os.Stderr, "WARN cache.close_failed")
		}
	}()
	warmDatasetCache := func(ctx context.Context) error {
		return warmSecurityDatasetCache(ctx, cacheStore, blocklistManager, geoIPManager)
	}
	var pgpManager *security.PGPManager
	var pgpPublisher *PGPKeyserverPublisher
	if id == "keyserver_retry" {
		pgpManager, err = newRuntimePGPManager(ctx, settings, store, tlsSettings.fqdn)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR project PGP service unavailable")
			pgpManager = nil
		}
	}
	if pgpManager != nil {
		if metadataStore, metadataErr := newPGPDatabaseStore(store); metadataErr == nil {
			pgpPublisher = &PGPKeyserverPublisher{Manager: pgpManager, StatePath: filepath.Join(settings.directories.Config, "security", "keyservers.state"), RecordPublished: metadataStore.RecordPublished}
		}
	}
	currentValues := func() map[string]any { return settings.values }
	_, logFile, runErr := startServerScheduler(settings, store, userStore, monitor, geoIPManager, blocklistManager, tlsSettings.acme, pgpManager, pgpPublisher, configuredPGPKeyservers(valueAtPath(settings.values, "web.security_txt.keyservers")), nil, nil, tlsConfig, currentValues, nil, platform.IsPrivileged(), nil, id, warmDatasetCache, ctx, nil)
	if logFile != nil {
		defer func() { _ = logFile.Close() }()
	}
	if runErr != nil {
		return runErr
	}
	_, err = fmt.Fprintf(os.Stdout, "%s completed\n", id)
	return err
}

func schedulerAuditError(err error, values map[string]any) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	secrets := configuredSecretValues(values)
	sort.Slice(secrets, func(left, right int) bool { return len(secrets[left]) > len(secrets[right]) })
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	message = strings.NewReplacer("\r", " ", "\n", " ", "\x00", " ").Replace(message)
	if len(message) > 512 {
		message = message[:512]
	}
	return message
}

func recordSchedulerFailure(ctx context.Context, store *database.Store, result serverscheduler.Result, subsystemFailureAudited bool, values map[string]any) error {
	if result.Status != "failed" || subsystemFailureAudited {
		return nil
	}
	failure := schedulerAuditError(result.Err, values)
	if failure == "" {
		failure = "task failed"
	}
	return store.RecordSchedulerFailure(ctx, result.TaskID, result.TaskID, failure)
}

func printMaintenanceScheduler(ctx context.Context, command maintenanceSchedulerCommand, settings serverSettings, store *database.Store) error {
	tasks, err := maintenanceSchedulerTasks(ctx, settings, store)
	if err != nil {
		return err
	}
	location := maintenanceSchedulerLocation(settings.values)
	if command.action == "list" {
		for _, task := range tasks {
			last, next := "-", "-"
			if task.LastRun != nil {
				last = time.Unix(*task.LastRun, 0).In(location).Format("2006-01-02 15:04:05 MST")
			}
			if task.NextRun != nil {
				next = time.Unix(*task.NextRun, 0).In(location).Format("2006-01-02 15:04:05 MST")
			}
			status := task.LastStatus
			if status == "" {
				status = "pending"
			}
			if _, err := fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\t%s\t%s\n", task.ID, schedulerEnabledWord(task.Enabled), task.Schedule, last, next, status); err != nil {
				return err
			}
		}
		return nil
	}
	task, found := findMaintenanceSchedulerTask(tasks, command.taskID)
	if !found {
		return commandError{code: 2, err: errors.New("scheduler task is not present in the database")}
	}
	if command.action == "history" {
		history, err := store.SchedulerHistory(ctx, task.ID, 20)
		if err != nil {
			return err
		}
		for _, run := range history {
			message := schedulerAuditError(errors.New(run.Error), settings.values)
			if run.Error == "" {
				message = "-"
			}
			if _, err := fmt.Fprintf(os.Stdout, "%s\t%s\t%dms\t%s\n", time.Unix(run.FinishedAt, 0).In(location).Format("2006-01-02 15:04:05 MST"), run.Status, run.DurationMS, message); err != nil {
				return err
			}
		}
		return nil
	}
	lastRun, nextRun := "-", "-"
	if task.LastRun != nil {
		lastRun = time.Unix(*task.LastRun, 0).In(location).Format("2006-01-02 15:04:05 MST")
	}
	if task.NextRun != nil {
		nextRun = time.Unix(*task.NextRun, 0).In(location).Format("2006-01-02 15:04:05 MST")
	}
	_, err = fmt.Fprintf(os.Stdout, "Task: %s\nStatus: %s\nSchedule: %s\nLast run: %s\nNext run: %s\nRuns: %d successful, %d failed\n", task.Name, schedulerEnabledWord(task.Enabled), task.Schedule, lastRun, nextRun, task.RunCount, task.FailCount)
	return err
}

func maintenanceSchedulerTasks(ctx context.Context, settings serverSettings, store *database.Store) ([]database.SchedulerTask, error) {
	stored, err := store.ListSchedulerTasks(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]database.SchedulerTask, len(stored))
	for _, task := range stored {
		byID[task.ID] = task
	}
	for _, definition := range serverscheduler.BuiltInDefinitions() {
		key := "scheduler." + definition.ID
		task, exists := byID[definition.ID]
		if !exists {
			task = database.SchedulerTask{ID: definition.ID, Name: schedulerDisplayName(definition.ID), Enabled: definition.Enabled, Schedule: definition.DefaultSchedule}
		}
		if value, ok := valueAtPath(settings.values, key+".enabled").(bool); ok {
			task.Enabled = value
		}
		if configured := stringValueAtPath(settings.values, key+".schedule", ""); configured != "" && configured != "{random}" {
			task.Schedule = configured
		}
		if task.Schedule == "" {
			task.Schedule = "randomized on server start"
		}
		byID[definition.ID] = task
	}
	result := make([]database.SchedulerTask, 0, len(byID))
	for _, task := range byID {
		result = append(result, task)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].ID < result[right].ID })
	return result, nil
}

func findMaintenanceSchedulerTask(tasks []database.SchedulerTask, id string) (database.SchedulerTask, bool) {
	for _, task := range tasks {
		if task.ID == id {
			return task, true
		}
	}
	return database.SchedulerTask{}, false
}

func maintenanceSchedulerLocation(_ map[string]any) *time.Location {
	name := strings.TrimSpace(os.Getenv("TZ"))
	if name == "" {
		return time.Local
	}
	location, err := time.LoadLocation(name)
	if err == nil {
		return location
	}
	return time.Local
}

func schedulerDisplayName(id string) string {
	words := strings.Split(strings.ReplaceAll(id, "_", " "), " ")
	for index, word := range words {
		if word != "" {
			words[index] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, " ")
}
