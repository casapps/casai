package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
)

type maintenanceEmailCommand struct {
	recipient string
	dryRun    bool
	startup   []string
}

func isMaintenanceEmailCommand(args []string) bool {
	for index := 0; index+2 < len(args); index++ {
		if args[index] == "--maintenance" && args[index+1] == "email" {
			return args[index+2] == "test"
		}
	}
	return false
}

func parseMaintenanceEmailCommand(args []string) (maintenanceEmailCommand, error) {
	command := maintenanceEmailCommand{}
	maintenanceIndex := -1
	for index, argument := range args {
		if argument == "--maintenance" {
			if maintenanceIndex >= 0 {
				return command, errors.New("multiple maintenance commands supplied")
			}
			maintenanceIndex = index
		}
	}
	if maintenanceIndex < 0 || maintenanceIndex+2 >= len(args) || args[maintenanceIndex+1] != "email" || args[maintenanceIndex+2] != "test" {
		return command, errors.New("email test maintenance command is required")
	}
	command.startup = append(command.startup, args[:maintenanceIndex]...)
	for index := maintenanceIndex + 3; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--dry-run":
			command.dryRun = true
		case "--to":
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "-") {
				return command, errors.New("--to requires an email address")
			}
			index++
			command.recipient = strings.TrimSpace(args[index])
		default:
			if !strings.HasPrefix(argument, "-") {
				return command, fmt.Errorf("unexpected email test argument %q", argument)
			}
			command.startup = append(command.startup, argument)
			if maintenanceFlagHasValue(argument) {
				if index+1 >= len(args) {
					return command, fmt.Errorf("startup option %s requires a value", argument)
				}
				index++
				command.startup = append(command.startup, args[index])
			}
		}
	}
	return command, nil
}

func runMaintenanceEmail(args []string) error {
	command, err := parseMaintenanceEmailCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	overrides, err := parseStartupArgs(command.startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	var settings serverSettings
	if command.dryRun {
		settings, err = loadMaintenanceSettingsReadOnly(overrides)
	} else {
		settings, err = loadMaintenanceSettings(overrides)
	}
	if err != nil {
		return err
	}
	actor, err := authorizeMaintenanceScheduler(context.Background(), settings)
	if err != nil {
		return commandError{code: 77, err: err}
	}
	recipient := command.recipient
	if recipient == "" {
		recipient = strings.TrimSpace(stringValueAtPath(settings.values, "notify.email.reply_to", ""))
	}
	if recipient == "" {
		recipient = strings.TrimSpace(stringValueAtPath(settings.values, "contact.admin.email", ""))
	}
	parsed, err := mail.ParseAddress(recipient)
	if err != nil || parsed.Address != recipient {
		return commandError{code: 2, err: errors.New("email test requires a valid --to address or configured reply-to/admin address")}
	}
	if command.dryRun {
		_, err := fmt.Fprintln(os.Stdout, "dry run: no email sent")
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	smtpRuntime := servercontact.NewSMTPRuntime()
	probeSMTPRuntime(ctx, smtpRuntime, settings.values)
	if !smtpRuntime.SMTPAvailability(settings.values) {
		return commandError{code: 69, err: errors.New("email is unavailable because SMTP is not configured or responding")}
	}
	store, err := database.Open(ctx, databaseConfigForSettings(settings, "server"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		return err
	}
	if err := attachMaintenanceAuditSink(store, settings); err != nil {
		return err
	}
	appName := stringValueAtPath(settings.values, "branding.title", "casai")
	fqdn := strings.TrimSpace(resolvedFQDN())
	if fqdn == "" {
		_, fqdn, _ = GetURLVars(nil)
	}
	appURL, _ := BuildStartupURL("/server")
	now := time.Now().UTC()
	locale, localeErr := i18n.Load(stringValueAtPath(settings.values, "i18n.default_language", "en"))
	if localeErr != nil {
		locale, _ = i18n.Load("en")
	}
	variables := map[string]string{
		"app": appName, "app_name": appName, "host": fqdn, "fqdn": fqdn,
		"time":      i18n.FormatTimeInZone(now, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil)),
		"timestamp": formatOperatorEmailTimestamp(settings.values, now), "url": appURL, "app_url": appURL,
		"year": fmt.Sprint(now.Year()), "notification_reply_to": strings.TrimSpace(stringValueAtPath(settings.values, "notify.email.reply_to", "")),
	}
	subject, body, err := operatorEmailText(locale, "test", variables)
	if err != nil {
		return err
	}
	subject = "[TEST] " + subject
	subject, body, err = renderBackupEmailTemplate(settings.directories.Config, "test", subject, body, variables)
	if err != nil {
		return err
	}
	sendErr := servercontact.SendTestNotice(ctx, settings.values, recipient, subject, body, smtpRuntime)
	auditErr := store.Write(ctx, func(tx *sql.Tx) error {
		level := "info"
		success := 1
		if sendErr != nil {
			level = "error"
			success = 0
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO audit_log (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, ?, 'email', 'email.template_test', 'template', 'test', ?, ?)", now.Unix(), level, "actor="+actor.Type+" template=test", success)
		return err
	})
	if err := errors.Join(sendErr, auditErr); err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout, "test email sent to %s\n", maskMaintenanceEmail(recipient))
	return err
}

func maskMaintenanceEmail(value string) string {
	parsed, err := mail.ParseAddress(value)
	if err != nil {
		return "masked"
	}
	address := parsed.Address
	separator := strings.LastIndexByte(address, '@')
	if separator < 1 {
		return "masked"
	}
	return address[:1] + "***@" + address[separator+1:]
}

func loadMaintenanceSettingsReadOnly(overrides startupOverrides) (serverSettings, error) {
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
		var err error
		if overrides.serverScope == "system" {
			var directories config.Directories
			directories, err = config.SystemDirectories("casapps", "casai")
			overrides.configDir = directories.Config
		} else {
			var directories config.Directories
			directories, err = config.UserDirectories("casapps", "casai")
			overrides.configDir = filepath.Join(directories.Config, "server")
		}
		if err != nil {
			return serverSettings{}, err
		}
	}
	configDirectory, err := config.SafeDirPath(overrides.configDir)
	if err != nil {
		return serverSettings{}, err
	}
	overrides.configDir = configDirectory
	settings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return serverSettings{}, err
	}
	setURLResolver(settings)
	return settings, nil
}
