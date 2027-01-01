package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/logrotation"
	"golang.org/x/term"
)

type maintenanceDataCommand struct {
	action, username, owner, output string
	yes                             bool
	startup                         []string
}

func isMaintenanceDataCommand(args []string) bool {
	for index, arg := range args {
		if arg == "--maintenance" && index+1 < len(args) && (args[index+1] == "data" || args[index+1] == "compliance") {
			return true
		}
	}
	return false
}

func parseMaintenanceDataCommand(args []string) (maintenanceDataCommand, error) {
	command := maintenanceDataCommand{}
	maintenance := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "--maintenance" {
			maintenance = true
			continue
		}
		if !maintenance {
			command.startup = append(command.startup, arg)
			continue
		}
		if command.action == "" {
			if arg == "data" {
				if index+1 >= len(args) {
					return command, errors.New("maintenance data requires export or delete")
				}
				index++
				command.action = "data " + args[index]
				if command.action != "data export" && command.action != "data delete" {
					return command, errors.New("maintenance data requires export or delete")
				}
				continue
			}
			if arg == "compliance" {
				if index+1 >= len(args) || args[index+1] != "report" {
					return command, errors.New("maintenance compliance requires report")
				}
				index++
				command.action = "compliance report"
				continue
			}
			return command, fmt.Errorf("unsupported maintenance data command %q", arg)
		}
		if command.action == "compliance report" {
			return command, fmt.Errorf("unexpected compliance report argument %q", arg)
		}
		if arg == "--user" || arg == "--owner" || arg == "--output" {
			if index+1 >= len(args) || strings.HasPrefix(args[index+1], "--") {
				return command, fmt.Errorf("%s requires a value", arg)
			}
			index++
			value := args[index]
			switch arg {
			case "--user":
				if command.username != "" {
					return command, errors.New("--user may be specified once")
				}
				command.username = value
			case "--owner":
				if command.owner != "" {
					return command, errors.New("--owner may be specified once")
				}
				command.owner = value
			case "--output":
				if command.output != "" {
					return command, errors.New("--output may be specified once")
				}
				command.output = value
			}
			continue
		}
		if arg == "--yes" && command.action == "data delete" && !command.yes {
			command.yes = true
			continue
		}
		return command, fmt.Errorf("unexpected maintenance data argument %q", arg)
	}
	if command.action == "" || command.action != "compliance report" && ((command.username == "") == (command.owner == "")) || command.action == "data export" && command.yes || command.action == "data delete" && command.output != "" || command.action == "compliance report" && (command.username != "" || command.owner != "" || command.output != "" || command.yes) {
		return command, errors.New("usage: --maintenance data export|delete (--user <username> | --owner <owner-id-or-primary-prefix>) [--output FILE|--yes]")
	}
	return command, nil
}

func runMaintenanceData(args []string) error {
	command, err := parseMaintenanceDataCommand(args)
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
	if command.action == "compliance report" {
		return printMaintenanceComplianceReport(ctx, settings, store, actor)
	}
	requestID, subjectID := "", ""
	if command.action == "data export" || command.action == "data delete" {
		requestID, err = newMaintenanceOpaqueID()
		if err != nil {
			return err
		}
		subjectID, err = newMaintenanceOpaqueID()
		if err != nil {
			return err
		}
		if err := store.RecordComplianceAction(ctx, map[bool]string{true: "compliance.data_export_requested", false: "compliance.data_deletion_requested"}[command.action == "data export"], actor.Type, actor.ID, "subject_id="+subjectID+" request_id="+requestID); err != nil {
			return err
		}
	}
	if command.owner != "" {
		ownerID, kind, lookupErr := store.LookupAPITokenPrefix(ctx, command.owner)
		if lookupErr == nil {
			if kind != "primary" {
				return commandError{code: 65, err: errors.New("linked token prefix is not an owner selector")}
			}
			command.owner = ownerID
		} else {
			found, ownerErr := store.OwnerExists(ctx, command.owner)
			if ownerErr != nil {
				return ownerErr
			}
			if !found {
				return lookupErr
			}
		}
	}
	if command.action == "data delete" && !command.yes {
		subject := command.username
		if subject == "" {
			subject = command.owner
		}
		if err := confirmMaintenanceDataDeletion(subject); err != nil {
			return err
		}
	}
	if command.action == "data export" {
		var payload any
		if command.username != "" {
			userStore, openErr := database.OpenUserStore(ctx, databaseConfigForSettings(settings, "user"))
			if openErr != nil {
				return openErr
			}
			defer func() { _ = userStore.Close() }()
			payload, err = userStore.ExportSystemUser(ctx, command.username)
		} else {
			payload, err = store.ExportOwner(ctx, command.owner)
		}
		if err != nil {
			return err
		}
		encoded, marshalErr := json.MarshalIndent(payload, "", "  ")
		if marshalErr != nil {
			return marshalErr
		}
		encoded = append(encoded, '\n')
		if command.output == "-" {
			if _, err = os.Stdout.Write(encoded); err != nil {
				return err
			}
			return store.RecordComplianceAction(ctx, "compliance.data_export_completed", actor.Type, actor.ID, fmt.Sprintf("subject_id=%s request_id=%s file_size=%d", subjectID, requestID, len(encoded)))
		}
		filename := command.output
		if filename == "" {
			subject := command.username
			if subject == "" {
				subject = command.owner
			}
			filename = fmt.Sprintf("casai-export-%s-%s.json", safeExportSubject(subject), time.Now().UTC().Format("20060102"))
		}
		absolute, absErr := filepath.Abs(filename)
		if absErr != nil {
			return absErr
		}
		file, openErr := os.OpenFile(absolute, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if openErr != nil {
			return openErr
		}
		if _, err = file.Write(encoded); err == nil {
			err = file.Sync()
		}
		closeErr := file.Close()
		if err != nil {
			_ = os.Remove(absolute)
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if err := store.RecordComplianceAction(ctx, "compliance.data_export_completed", actor.Type, actor.ID, fmt.Sprintf("subject_id=%s request_id=%s file_size=%d", subjectID, requestID, len(encoded))); err != nil {
			return err
		}
		_, err = fmt.Fprintf(os.Stdout, "Exported data to %s.\n", absolute)
		return err
	}
	var deleted int64
	if command.username != "" {
		userStore, openErr := database.OpenUserStore(ctx, databaseConfigForSettings(settings, "user"))
		if openErr != nil {
			return openErr
		}
		defer func() { _ = userStore.Close() }()
		deleted, err = userStore.DeleteSystemUser(ctx, command.username)
	} else {
		deleted, err = store.DeleteOwnerAudited(ctx, command.owner, actor.Type, actor.ID, requestID, subjectID)
	}
	if err != nil {
		return err
	}
	if command.username != "" {
		if err := store.RecordComplianceAction(ctx, "compliance.data_deletion_completed", actor.Type, actor.ID, "subject_id="+subjectID+" request_id="+requestID+" deleted="+fmt.Sprint(deleted)+" anonymized=0"); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(os.Stdout, "Deleted %d server records.\n", deleted)
	return err
}

func safeExportSubject(subject string) string {
	var builder strings.Builder
	for _, char := range subject {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-' || char == '_' {
			builder.WriteRune(char)
		} else {
			builder.WriteByte('_')
		}
	}
	if builder.Len() == 0 {
		return "subject"
	}
	return builder.String()
}

func newMaintenanceOpaqueID() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func confirmMaintenanceDataDeletion(subject string) error {
	if !maintenancePromptAvailable() {
		return errors.New("data deletion requires a terminal; use --yes only from an authorized script")
	}
	if _, err := fmt.Fprintf(os.Stderr, "Type %s to permanently delete its server records: ", subject); err != nil {
		return err
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && len(line) == 0 {
		return err
	}
	if strings.TrimSpace(line) != subject {
		return errors.New("data deletion confirmation did not match")
	}
	return nil
}

func printMaintenanceComplianceReport(ctx context.Context, settings serverSettings, store *database.Store, actor PGPActionActor) error {
	var tokens, reports int64
	var lastBackup sql.NullInt64
	var recentEvents []string
	tokenTable, err := store.TableName("api_tokens")
	if err != nil {
		return err
	}
	reportTable, err := store.TableName("security_reports")
	if err != nil {
		return err
	}
	backupTable, err := store.TableName("backups")
	if err != nil {
		return err
	}
	auditTable, err := store.TableName("audit_log")
	if err != nil {
		return err
	}
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		for _, item := range []struct {
			query  string
			target any
		}{{"SELECT COUNT(*) FROM " + tokenTable + " WHERE revoked_at IS NULL AND substr(token_prefix, 1, 4) = 'own_'", &tokens}, {"SELECT COUNT(*) FROM " + reportTable + " WHERE status NOT IN ('closed', 'resolved')", &reports}, {"SELECT MAX(created_at) FROM " + backupTable, &lastBackup}} {
			if err := query.QueryRowContext(ctx, item.query).Scan(item.target); err != nil {
				return err
			}
		}
		rows, err := query.QueryContext(ctx, "SELECT action, COUNT(*) FROM "+auditTable+" WHERE category = 'compliance' AND timestamp >= ? GROUP BY action ORDER BY action", time.Now().UTC().Add(-30*24*time.Hour).Unix())
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var action string
			var count int64
			if err := rows.Scan(&action, &count); err != nil {
				return err
			}
			recentEvents = append(recentEvents, fmt.Sprintf("%s=%d", action, count))
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	users, err := database.OpenUserStore(ctx, databaseConfigForSettings(settings, "user"))
	if err != nil {
		return err
	}
	defer func() { _ = users.Close() }()
	var userCount int64
	userTable, err := users.TableName("system_users")
	if err != nil {
		return err
	}
	if err := users.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+userTable).Scan(&userCount)
	}); err != nil {
		return err
	}
	auditName := filepath.Base(stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log"))
	auditPath := filepath.Join(settings.directories.Log, auditName)
	integrity := "intact"
	var integrityErr error
	if integrityErr = logrotation.VerifyAudit(auditPath); integrityErr != nil {
		var chainErr *logrotation.AuditIntegrityError
		if errors.As(integrityErr, &chainErr) {
			integrity = fmt.Sprintf("broken at %s:%d", filepath.Base(chainErr.File), chainErr.Line)
		} else {
			integrity = "unavailable"
		}
	}
	lastBackupText := "none"
	if lastBackup.Valid {
		lastBackupText = time.Unix(lastBackup.Int64, 0).UTC().Format(time.RFC3339)
	}
	if err := store.RecordComplianceAction(ctx, "compliance.report_generated", actor.Type, actor.ID, "report=summary"); err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout, "Enabled standards: %v\nActive owner tokens: %d\nSystem users: %d\nOpen security reports: %d\nRetention: backup.retention.daily=%v, security.reports.retention=%s\nCompliance events (30 days): %v\nLast backup: %s\nAudit log integrity: %s\n", enabledComplianceStandards(settings.values), tokens, userCount, reports, reportSetting(settings.values, "backup.retention.daily", "default"), stringValueAtPath(settings.values, "security.reports.retention", "default"), recentEvents, lastBackupText, integrity)
	return err
}

func reportSetting(values map[string]any, key string, fallback string) any {
	if value := valueAtPath(values, key); value != nil {
		return value
	}
	return fallback
}

func enabledComplianceStandards(values map[string]any) []string {
	raw, ok := valueAtPath(values, "compliance.standards").([]any)
	if !ok {
		return nil
	}
	standards := make([]string, 0, len(raw))
	for _, item := range raw {
		if standard, ok := item.(string); ok {
			standards = append(standards, standard)
		}
	}
	return standards
}

func maintenancePromptAvailable() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
