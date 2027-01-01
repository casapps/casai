package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
)

type maintenanceSecretCommand struct {
	name    string
	startup []string
}

func isMaintenanceSecretCommand(args []string) bool {
	for index, arg := range args {
		if arg == "--maintenance" && index+1 < len(args) && args[index+1] == "secret" {
			return true
		}
	}
	return false
}

func parseMaintenanceSecretCommand(args []string) (maintenanceSecretCommand, error) {
	command := maintenanceSecretCommand{}
	maintenance, secret := false, false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--maintenance" {
			if maintenance {
				return command, errors.New("multiple maintenance commands supplied")
			}
			maintenance = true
			continue
		}
		if !maintenance {
			command.startup = append(command.startup, arg)
			continue
		}
		if !secret {
			if arg != "secret" {
				return command, errors.New("maintenance secret command is required")
			}
			secret = true
			continue
		}
		if command.name == "" {
			if arg != "rotate" {
				return command, errors.New("maintenance secret requires rotate")
			}
			command.name = "rotate"
			continue
		}
		if command.name == "rotate" && (arg == "installation_secret" || arg == "encryption_key") {
			command.name = arg
			continue
		}
		if strings.HasPrefix(arg, "-") && maintenanceFlagHasValue(arg) && index+1 < len(args) {
			command.startup = append(command.startup, arg, args[index+1])
			index++
			continue
		}
		return command, fmt.Errorf("unexpected secret rotation argument %q", arg)
	}
	if !maintenance || !secret || command.name != "installation_secret" && command.name != "encryption_key" {
		return command, errors.New("usage: --maintenance secret rotate <installation_secret|encryption_key>")
	}
	return command, nil
}

func runMaintenanceSecret(args []string) error {
	command, err := parseMaintenanceSecretCommand(args)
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
	if err := attachMaintenanceAuditSink(store, settings); err != nil {
		return err
	}
	guard, err := newMaintenancePGPGuard(store, settings.operatorToken)
	if err != nil {
		return err
	}
	actor, err := guard.Authorize(ctx, "secret.rotate")
	if err != nil {
		return commandError{code: 77, err: err}
	}
	if err := guard.FreshAuthenticate(ctx, actor); err != nil {
		return commandError{code: 77, err: err}
	}
	phrase := "ROTATE " + command.name
	warning := "This changes a live server cryptographic secret and preserves the previous value only for its documented grace period."
	typed, reason, err := guard.Confirm(ctx, actor, phrase, warning)
	if err != nil {
		return err
	}
	if !pgpConfirmationMatches(phrase, typed) || strings.TrimSpace(reason) == "" {
		return errors.New("secret rotation confirmation or reason was invalid")
	}
	if command.name == "encryption_key" {
		return errors.New("encryption key rotation cannot run until all encrypted data stores are available to the rotation service")
	}
	oldSecret, _, found, err := store.GetAppSecretBytes(ctx, "installation_secret")
	if err != nil {
		return err
	}
	if !found || len(oldSecret) != 32 {
		return errors.New("installation_secret is unavailable")
	}
	manager, err := newRuntimePGPManager(ctx, settings, store, resolvedFQDN())
	if err != nil {
		return err
	}
	if manager != nil && manager.Available() {
		privateKey, exportErr := manager.ExportPrivateKey()
		if exportErr != nil {
			return exportErr
		}
		for index := range privateKey {
			privateKey[index] = 0
		}
	}
	nextSecret := make([]byte, 32)
	if _, err := rand.Read(nextSecret); err != nil {
		return err
	}
	if err := store.RotateInstallationSecret(ctx, oldSecret, nextSecret, time.Now().UTC()); err != nil {
		return err
	}
	if manager != nil && manager.Available() {
		if _, err := newRuntimePGPManager(ctx, settings, store, resolvedFQDN()); err != nil {
			return fmt.Errorf("installation secret rotated; PGP recovery remains pending: %w", err)
		}
	}
	if err := store.RecordSecurityAction(ctx, "security.installation_secret_rotated", actor.Type, actor.ID, strings.TrimSpace(reason), "success"); err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, "installation_secret rotated; the previous value remains valid for 7 days.")
	return err
}
