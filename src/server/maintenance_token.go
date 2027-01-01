package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
)

type maintenanceTokenCommand struct {
	action  string
	prefix  string
	yes     bool
	startup []string
}

func isMaintenanceTokenCommand(args []string) bool {
	for index, arg := range args {
		if arg == "--maintenance" && index+1 < len(args) && args[index+1] == "token" {
			return true
		}
	}
	return false
}

func parseMaintenanceTokenCommand(args []string) (maintenanceTokenCommand, error) {
	command := maintenanceTokenCommand{}
	seenMaintenance := false
	seenToken := false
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
		if !seenToken {
			if arg != "token" {
				return command, errors.New("--maintenance token is required")
			}
			seenToken = true
			continue
		}
		if command.action == "" {
			if arg != "list" && arg != "revoke" {
				return command, errors.New("maintenance token requires list or revoke")
			}
			command.action = arg
			continue
		}
		if strings.HasPrefix(arg, "-") {
			if arg != "--yes" || command.yes {
				return command, fmt.Errorf("unsupported maintenance token option %q", arg)
			}
			command.yes = true
			continue
		}
		if command.prefix != "" || command.action != "revoke" {
			return command, fmt.Errorf("unexpected maintenance token argument %q", arg)
		}
		command.prefix = arg
	}
	if !seenMaintenance || !seenToken || command.action == "" || command.action == "revoke" && command.prefix == "" || command.action == "list" && (command.prefix != "" || command.yes) {
		return command, errors.New("usage: --maintenance token list | --maintenance token revoke <prefix> [--yes]")
	}
	return command, nil
}

func runMaintenanceToken(args []string) error {
	command, err := parseMaintenanceTokenCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	ctx := context.Background()
	overrides, err := parseStartupArgs(command.startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	settings, err := loadMaintenanceSettings(overrides)
	if err != nil {
		return err
	}
	store, err := database.Open(ctx, databaseConfigForSettings(settings, "server"))
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	actor, err := authorizeMaintenanceScheduler(ctx, settings)
	if err != nil {
		return commandError{code: 77, err: err}
	}
	if err := attachMaintenanceAuditSink(store, settings); err != nil {
		return err
	}
	if command.action == "list" {
		return listMaintenanceTokens(ctx, settings, store)
	}
	ownerID, kind, err := store.LookupAPITokenPrefix(ctx, command.prefix)
	if err != nil {
		return fmt.Errorf("find token: %w", err)
	}
	if !command.yes {
		confirmation := command.prefix
		if kind == "primary" {
			confirmation = ownerID
		}
		if err := confirmMaintenanceTokenRevocation(confirmation); err != nil {
			return err
		}
	}
	ownerID, kind, err = store.RevokeAPITokenPrefixAudited(ctx, command.prefix, time.Now().UTC(), actor.Type, actor.ID)
	if err != nil {
		return fmt.Errorf("revoke token: %w", err)
	}
	target := ownerID
	if kind != "primary" {
		target = command.prefix
	}
	_, err = fmt.Fprintf(os.Stdout, "Revoked token %s for owner %s.\n", command.prefix, target)
	return err
}

func listMaintenanceTokens(ctx context.Context, settings serverSettings, store *database.Store) error {
	tokens, err := store.ListAPITokens(ctx)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(os.Stdout, "prefix\tscope\towner\tkind\tlast4"); err != nil {
		return err
	}
	lastFour := settings.operatorToken
	if len(lastFour) > 4 {
		lastFour = lastFour[len(lastFour)-4:]
	}
	if _, err := fmt.Fprintf(os.Stdout, "adm_…%s\tglobal\toperator\toperator\t%s\n", lastFour, lastFour); err != nil {
		return err
	}
	for _, token := range tokens {
		if _, err := fmt.Fprintf(os.Stdout, "%s\t%s\t%s\t%s\t%s\n", token.Prefix, token.Scope, token.OwnerID, token.Kind, token.LastFour); err != nil {
			return err
		}
	}
	return nil
}

func confirmMaintenanceTokenRevocation(value string) error {
	if !isInteractiveFile(os.Stdin) {
		return errors.New("token revoke requires an interactive terminal or --yes")
	}
	if _, err := fmt.Fprintf(os.Stderr, "Type %s to confirm token revocation: ", value); err != nil {
		return err
	}
	answer, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		return errors.New("could not read token revocation confirmation")
	}
	if strings.TrimSpace(answer) != value {
		return errors.New("token revocation confirmation did not match")
	}
	return nil
}
