package server

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/term"

	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func isPGPMaintenanceCommand(args []string) bool {
	seenMaintenance := false
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--maintenance" {
			if seenMaintenance {
				return false
			}
			seenMaintenance = true
			continue
		}
		if !seenMaintenance {
			continue
		}
		if strings.HasPrefix(argument, "-") {
			if maintenanceFlagHasValue(argument) && index+1 < len(args) {
				index++
			}
			continue
		}
		return argument == "pgp" || argument == "security"
	}
	return false
}

func runMaintenancePGP(args []string) error {
	if isSecurityMaintenanceCommand(args) {
		return runMaintenanceSecurity(args)
	}
	parsed, err := ParseMaintenancePGPCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if parsed.Action == "help" {
		return (&PGPMaintenanceRuntime{}).Run(context.Background(), args)
	}
	overrides, err := parseStartupArgs(parsed.Startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := loadMaintenanceSettings(overrides)
	if err != nil {
		return err
	}
	if settings.operatorTokenCreated {
		if err := writeOperatorTokenDisclosure(os.Stdout, settings.operatorToken, term.IsTerminal(int(os.Stdout.Fd()))); err != nil {
			return err
		}
	}
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{
		Driver: settings.databaseDriver,
		URL:    settings.databaseURL,
		Token:  settings.databaseToken,
		Path:   filepath.Join(settings.databaseDir, "server.db"),
	})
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
	manager, err := newRuntimePGPManager(ctx, settings, store, stringValueAtPath(settings.values, "server.fqdn", ""))
	if err != nil {
		return err
	}
	metadataStore, err := newPGPDatabaseStore(store)
	if err != nil {
		return err
	}
	lifecycle, err := security.NewPGPLifecycle(manager, metadataStore)
	if err != nil {
		return err
	}
	guard, err := newMaintenancePGPGuard(store, settings.operatorToken)
	if err != nil {
		return err
	}
	keyservers := configuredPGPKeyservers(valueAtPath(settings.values, "web.security.keyservers"))
	publisher := &PGPKeyserverPublisher{
		Manager:         manager,
		StatePath:       filepath.Join(settings.directories.Config, "security", "keyservers.state"),
		RecordPublished: metadataStore.RecordPublished,
		Logf: func(message string, values ...any) {
			slog.Info(message, values...)
		},
	}
	runtime := &PGPMaintenanceRuntime{
		Lifecycle:             lifecycle,
		Manager:               manager,
		Publisher:             publisher,
		Guard:                 guard,
		Keyservers:            keyservers,
		RemoveSecurityTxtLine: removeGeneratedSecurityTXTLine,
	}
	return runtime.Run(ctx, args)
}

func runMaintenanceSecurity(args []string) error {
	command, err := parseMaintenanceSecurityCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if command.Action == "help" {
		return (&securityMaintenanceRuntime{}).Run(context.Background(), args)
	}
	overrides, err := parseStartupArgs(command.Startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := loadMaintenanceSettings(overrides)
	if err != nil {
		return err
	}
	if settings.operatorTokenCreated {
		if err := writeOperatorTokenDisclosure(os.Stdout, settings.operatorToken, term.IsTerminal(int(os.Stdout.Fd()))); err != nil {
			return err
		}
	}
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Driver: settings.databaseDriver, URL: settings.databaseURL, Token: settings.databaseToken, Path: filepath.Join(settings.databaseDir, "server.db")})
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		return err
	}
	guard, err := newMaintenancePGPGuard(store, settings.operatorToken)
	if err != nil {
		return err
	}
	runtime := &securityMaintenanceRuntime{Store: store, Guard: guard}
	if command.Action == "update" {
		installationSecret, _, found, secretErr := store.GetAppSecretBytes(ctx, "installation_secret")
		if secretErr != nil {
			return secretErr
		}
		if !found || len(installationSecret) != 32 {
			return errors.New("installation_secret is unavailable")
		}
		encryptionKey, decodeErr := base64.StdEncoding.DecodeString(stringValueAtPath(settings.values, "security.encryption_key", ""))
		if decodeErr != nil || len(encryptionKey) != 32 {
			return errors.New("security.encryption_key is unavailable")
		}
		manager, managerErr := newRuntimePGPManager(ctx, settings, store, stringValueAtPath(settings.values, "server.fqdn", ""))
		if managerErr != nil {
			return managerErr
		}
		service, serviceErr := servercontact.New(ctx, servercontact.Options{Store: store, Values: settings.values, InstallationSecret: installationSecret, EncryptionKey: encryptionKey, EncryptSecurityReport: manager.EncryptSecurityReport, TemplateDirectory: settings.directories.Config})
		if serviceErr != nil {
			return serviceErr
		}
		runtime.SendStatusNotice = service.SendSecurityReportStatusNotice
	}
	return runtime.Run(ctx, args)
}

// removeGeneratedSecurityTXTLine needs no file write because security.txt is rendered from live key availability.
func removeGeneratedSecurityTXTLine(context.Context) error { return nil }

func configuredPGPKeyservers(value any) []string {
	var values []string
	switch entries := value.(type) {
	case []string:
		values = append(values, entries...)
	case []any:
		for _, entry := range entries {
			if host, ok := entry.(string); ok {
				values = append(values, host)
			}
		}
	}
	result := make([]string, 0, len(values))
	for _, host := range values {
		if host = strings.TrimSpace(host); host != "" {
			result = append(result, host)
		}
	}
	return result
}
