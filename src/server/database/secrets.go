package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var secretNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

var generatedAppSecretNames = []string{
	"installation_secret",
	"cookie_signing_key",
	"csrf_token_secret",
}

// SecretRecord is an internal database value. Callers must never serialize it
// into an API response or log its Value field.
type SecretRecord struct {
	Name      string
	Value     string
	UpdatedAt time.Time
}

// InitializeAppSecrets atomically creates each required generated secret only
// when its row is missing. Concurrent starts converge on the first committed
// row because conflicts never replace an existing value.
func (store *Store) InitializeAppSecrets(ctx context.Context) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	ctx = secretContext(ctx)
	if store.isDegraded() {
		for _, name := range generatedAppSecretNames {
			if _, found, err := store.GetAppSecret(ctx, name); err != nil {
				return err
			} else if !found {
				return errors.New("required application secrets are unavailable in the local database mirror")
			}
		}
		return nil
	}
	values := make(map[string]string, len(generatedAppSecretNames))
	for _, name := range generatedAppSecretNames {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return fmt.Errorf("generate %s: %w", name, err)
		}
		values[name] = base64.StdEncoding.EncodeToString(value)
	}
	updatedAt := time.Now().UTC().Format(time.RFC3339Nano)
	return store.Write(ctx, func(tx *sql.Tx) error {
		for _, name := range generatedAppSecretNames {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO NOTHING",
				name, values[name], updatedAt,
			); err != nil {
				return fmt.Errorf("initialize app secret %s: %w", name, err)
			}
		}
		return nil
	})
}

// GetAppSecret returns one raw app_secrets row. The raw value may be standard
// base64, a timestamp, or a versioned encrypted value according to its name.
func (store *Store) GetAppSecret(ctx context.Context, name string) (SecretRecord, bool, error) {
	if store == nil {
		return SecretRecord{}, false, errors.New("database unavailable")
	}
	if !validSecretName(name) {
		return SecretRecord{}, false, errors.New("invalid secret name")
	}
	ctx = secretContext(ctx)
	var record SecretRecord
	err := store.Read(ctx, func(query ReadQuerier) error {
		var updatedAt string
		err := query.QueryRowContext(ctx,
			"SELECT name, value, updated_at FROM "+store.table("app_secrets")+" WHERE name = ?", name,
		).Scan(&record.Name, &record.Value, &updatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return errSecretNotFound
		}
		if err != nil {
			return err
		}
		record.Value, err = store.decryptMirrorSecret(record.Name, record.Value)
		if err != nil {
			return err
		}
		parsed, err := ParseSecretTimestamp(updatedAt)
		if err != nil {
			return fmt.Errorf("parse app secret updated_at: %w", err)
		}
		record.UpdatedAt = parsed
		return nil
	})
	if errors.Is(err, errSecretNotFound) {
		return SecretRecord{}, false, nil
	}
	if err != nil {
		return SecretRecord{}, false, err
	}
	return record, true, nil
}

// ListAppSecrets returns every app_secrets row for protected backup export.
func (store *Store) ListAppSecrets(ctx context.Context) ([]SecretRecord, error) {
	if store == nil {
		return nil, errors.New("database unavailable")
	}
	ctx = secretContext(ctx)
	records := make([]SecretRecord, 0)
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, "SELECT name, value, updated_at FROM "+store.table("app_secrets")+" ORDER BY name")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var record SecretRecord
			var updatedAt any
			if err := rows.Scan(&record.Name, &record.Value, &updatedAt); err != nil {
				return err
			}
			record.Value, err = store.decryptMirrorSecret(record.Name, record.Value)
			if err != nil {
				return err
			}
			parsed, err := ParseSecretTimestamp(updatedAt)
			if err != nil {
				return errors.New("app secret has an invalid update timestamp")
			}
			record.UpdatedAt = parsed
			records = append(records, record)
		}
		return rows.Err()
	})
	return records, err
}

// RestoreAppSecrets replaces every local application secret from a verified backup export.
func (store *Store) RestoreAppSecrets(ctx context.Context, content []byte) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	if store.isDegraded() {
		return errors.New("application secret restore requires the remote database")
	}
	records, err := decodeSecretBackup(content)
	if err != nil {
		return err
	}
	ctx = secretContext(ctx)
	return store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")); err != nil {
			return fmt.Errorf("clear application secrets for restore: %w", err)
		}
		for _, record := range records {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?)",
				record.Name, record.Value, record.UpdatedAt.UTC().Format(time.RFC3339Nano),
			); err != nil {
				return fmt.Errorf("restore application secret %s: %w", record.Name, err)
			}
		}
		return nil
	})
}

// RestoreAppSecretsIfEmpty seeds a remote app_secrets table without replacing live rows.
func (store *Store) RestoreAppSecretsIfEmpty(ctx context.Context, content []byte) (bool, error) {
	if store == nil || store.driver == "sqlite" {
		return false, errors.New("conditional application secret restore requires a remote database")
	}
	if store.isDegraded() {
		return false, errors.New("application secret restore requires the remote database")
	}
	records, err := decodeSecretBackup(content)
	if err != nil {
		return false, err
	}
	ctx = secretContext(ctx)
	restored := false
	err = store.Write(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table("app_secrets")+" LIMIT 1)").Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		for _, record := range records {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?)",
				record.Name, record.Value, record.UpdatedAt.UTC().Format(time.RFC3339Nano),
			); err != nil {
				return fmt.Errorf("restore application secret %s: %w", record.Name, err)
			}
		}
		restored = true
		return nil
	})
	return restored, err
}

func decodeSecretBackup(content []byte) ([]SecretRecord, error) {
	var records []SecretRecord
	if err := json.Unmarshal(content, &records); err != nil {
		return nil, fmt.Errorf("decode application secrets backup: %w", err)
	}
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if !validSecretName(record.Name) || record.Value == "" || record.UpdatedAt.IsZero() {
			return nil, errors.New("application secrets backup contains an invalid record")
		}
		if _, exists := seen[record.Name]; exists {
			return nil, errors.New("application secrets backup contains duplicate names")
		}
		seen[record.Name] = struct{}{}
	}
	return records, nil
}

// GetAppSecretBytes decodes one standard-base64 secret row.
func (store *Store) GetAppSecretBytes(ctx context.Context, name string) ([]byte, time.Time, bool, error) {
	record, found, err := store.GetAppSecret(ctx, name)
	if err != nil || !found {
		return nil, time.Time{}, found, err
	}
	value, err := base64.StdEncoding.DecodeString(record.Value)
	if err != nil {
		return nil, record.UpdatedAt, true, fmt.Errorf("decode app secret %s: invalid base64 value", name)
	}
	return value, record.UpdatedAt, true, nil
}

// SetAppSecretRaw stores a non-empty encoded or timestamp value with a
// canonical RFC 3339 UTC updated_at value.
func (store *Store) SetAppSecretRaw(ctx context.Context, name, value string, updatedAt time.Time) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	if !validSecretName(name) || value == "" || updatedAt.IsZero() {
		return errors.New("app secret name, value, and update time are required")
	}
	ctx = secretContext(ctx)
	if store.isDegraded() {
		encoded, err := store.encryptMirrorSecret(name, value)
		if err != nil {
			return err
		}
		return store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", name, encoded, updatedAt.UTC().Format(time.RFC3339Nano))
			return err
		})
	}
	err := storeSecretExec(ctx, store, name, value, updatedAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("store app secret %s: %w", name, err)
	}
	return nil
}

// SetServerState stores one non-secret server state value.
func (store *Store) SetServerState(ctx context.Context, name, value string) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	if !validSecretName(name) || value == "" {
		return errors.New("server state name and value are required")
	}
	ctx = secretContext(ctx)
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("server_state")+" (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", name, value, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	})
}

// GetServerState reads one non-secret server state value.
func (store *Store) GetServerState(ctx context.Context, name string) (string, bool, error) {
	if store == nil {
		return "", false, errors.New("database unavailable")
	}
	if !validSecretName(name) {
		return "", false, errors.New("invalid server state name")
	}
	ctx = secretContext(ctx)
	var value string
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT value FROM "+store.table("server_state")+" WHERE key = ?", name).Scan(&value)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

// SetAppSecretBytes stores a secret using standard RFC 4648 base64 encoding.
func (store *Store) SetAppSecretBytes(ctx context.Context, name string, value []byte, updatedAt time.Time) error {
	if len(value) == 0 {
		return errors.New("app secret value is required")
	}
	return store.SetAppSecretRaw(ctx, name, base64.StdEncoding.EncodeToString(value), updatedAt)
}

// SetAppSecretTimestamp stores a timestamp-valued row in canonical UTC form.
func (store *Store) SetAppSecretTimestamp(ctx context.Context, name string, value time.Time, updatedAt time.Time) error {
	if value.IsZero() {
		return errors.New("app secret timestamp is required")
	}
	return store.SetAppSecretRaw(ctx, name, value.UTC().Format(time.RFC3339Nano), updatedAt)
}

func (store *Store) RotateInstallationSecret(ctx context.Context, previous, next []byte, now time.Time) error {
	if store == nil || store.namespace != "server" || store.isDegraded() || len(previous) != 32 || len(next) != 32 || now.IsZero() {
		return errors.New("installation secret rotation is unavailable")
	}
	previousValue := base64.StdEncoding.EncodeToString(previous)
	nextValue := base64.StdEncoding.EncodeToString(next)
	nowText := now.UTC().Format(time.RFC3339Nano)
	until := now.UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339Nano)
	return store.Write(ctx, func(tx *sql.Tx) error {
		var stored string
		var graceUntil sql.NullString
		readErr := tx.QueryRowContext(ctx, "SELECT value, (SELECT value FROM "+store.table("app_secrets")+" WHERE name = 'installation_secret_previous_until') FROM "+store.table("app_secrets")+" WHERE name = 'installation_secret_previous'").Scan(&stored, &graceUntil)
		if readErr == nil {
			deadline, parseErr := ParseSecretTimestamp(graceUntil.String)
			if !graceUntil.Valid || parseErr != nil || now.Before(deadline) {
				return errors.New("installation secret rotation is blocked while the previous key remains in grace")
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")+" WHERE name IN ('installation_secret_previous', 'installation_secret_previous_until')"); err != nil {
				return err
			}
		} else if !errors.Is(readErr, sql.ErrNoRows) {
			return readErr
		}
		var current string
		if err := tx.QueryRowContext(ctx, "SELECT value FROM "+store.table("app_secrets")+" WHERE name = 'installation_secret'").Scan(&current); err != nil {
			return err
		}
		if current != previousValue {
			return errors.New("installation secret changed during rotation")
		}
		for _, record := range []struct{ name, value string }{{"installation_secret_previous", previousValue}, {"installation_secret_previous_until", until}, {"installation_secret", nextValue}} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", record.name, record.value, nowText); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetACMERenewalState stores the last certificate attempt and sanitized failure class.
func (store *Store) SetACMERenewalState(ctx context.Context, attemptedAt time.Time, errorCode *string) error {
	if store == nil || attemptedAt.IsZero() {
		return errors.New("ACME attempt state is invalid")
	}
	if store.isDegraded() {
		return errors.New("ACME secret state updates require the remote database")
	}
	if errorCode != nil && *errorCode != "" && !validACMEErrorCode(*errorCode) {
		return errors.New("ACME failure class is invalid")
	}
	ctx = secretContext(ctx)
	return store.Write(ctx, func(tx *sql.Tx) error {
		updatedAt := attemptedAt.UTC().Format(time.RFC3339Nano)
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES ('ssl_last_attempt_at', ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", updatedAt, updatedAt); err != nil {
			return err
		}
		if errorCode == nil {
			return nil
		}
		if *errorCode == "" {
			_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")+" WHERE name = 'ssl_last_error_code'")
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES ('ssl_last_error_code', ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", *errorCode, updatedAt)
		return err
	})
}

func validACMEErrorCode(value string) bool {
	switch value {
	case "timeout", "rate_limited", "challenge_failed", "account_failed", "certificate_failed", "network_failed", "issuance_failed":
		return true
	default:
		return false
	}
}

// ParseSecretTimestamp accepts the persisted SQL timestamp representations
// required by PART 11 and returns UTC.
func ParseSecretTimestamp(value any) (time.Time, error) {
	switch typed := value.(type) {
	case time.Time:
		return typed.UTC(), nil
	case []byte:
		return parseSecretTimestampText(string(typed))
	case string:
		return parseSecretTimestampText(typed)
	default:
		return time.Time{}, errors.New("unsupported timestamp value")
	}
}

func parseSecretTimestampText(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999", "2006-01-02 15:04:05.999999999 -0700 MST", "2006-01-02 15:04:05", "2006-01-02 15:04:05 -0700 MST"} {
		parsed, err := time.Parse(layout, value)
		if err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid secret timestamp")
}

var errSecretNotFound = errors.New("secret row not found")

// ReadSpecVersion inspects the remote template marker without creating or
// altering schema so startup can decide whether a reset is required first.
func ReadSpecVersion(ctx context.Context, cfg Config) (string, bool, error) {
	version, found, _, err := ReadRemoteTemplateState(ctx, cfg)
	return version, found, err
}

// ReadRemoteTemplateState reads the reset marker and whether app-owned tables
// exist without creating or altering any schema.
func ReadRemoteTemplateState(ctx context.Context, cfg Config) (string, bool, bool, error) {
	if cfg.Driver != "libsql" {
		return "", false, false, errors.New("remote template state inspection requires libsql")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	queryCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	connector, err := newLibSQLConnector(cfg.URL, cfg.Token)
	if err != nil {
		return "", false, false, err
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(queryCtx, "SELECT name FROM sqlite_master WHERE type = 'table' AND (name LIKE 'srv_%' OR name LIKE 'usr_%')")
	if err != nil {
		return "", false, false, fmt.Errorf("inspect remote application tables: %w", err)
	}
	hasTables := false
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return "", false, false, fmt.Errorf("read remote application table names: %w", err)
		}
		hasTables = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return "", false, false, fmt.Errorf("read remote application table names: %w", err)
	}
	if err := rows.Close(); err != nil {
		return "", false, false, fmt.Errorf("close remote application table list: %w", err)
	}
	var version string
	err = db.QueryRowContext(queryCtx, "SELECT value FROM srv_server_state WHERE key = 'spec_version'").Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(fmt.Sprint(err)), "no such table") {
		return "", false, hasTables, nil
	}
	if err != nil {
		return "", false, hasTables, fmt.Errorf("inspect remote specification version: %w", err)
	}
	return strings.TrimSpace(version), true, hasTables, nil
}

// ResetRemoteApplicationTables drops only tables in the app's reserved remote
// namespaces. The marker table is last so an interrupted reset is retried.
func ResetRemoteApplicationTables(ctx context.Context, cfg Config) error {
	if cfg.Driver != "libsql" {
		return errors.New("remote application reset requires libsql")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resetCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	connector, err := newLibSQLConnector(cfg.URL, cfg.Token)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer func() { _ = db.Close() }()
	if err := dropRemoteApplicationTables(resetCtx, db); err != nil {
		return err
	}
	return nil
}

func dropRemoteApplicationTables(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND (name LIKE 'srv_%' OR name LIKE 'usr_%')")
	if err != nil {
		return fmt.Errorf("list remote application tables: %w", err)
	}
	tables := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("read remote application table name: %w", err)
		}
		if !remoteApplicationTableName(name) {
			continue
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read remote application table names: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close remote application table list: %w", err)
	}
	sort.Slice(tables, func(left, right int) bool {
		leftRank, rightRank := remoteTableDropRank(tables[left]), remoteTableDropRank(tables[right])
		if leftRank == rightRank {
			return tables[left] < tables[right]
		}
		return leftRank < rightRank
	})
	for _, table := range tables {
		if _, err := db.ExecContext(ctx, "DROP TABLE IF EXISTS \""+table+"\""); err != nil {
			return fmt.Errorf("drop remote application table %q: %w", table, err)
		}
	}
	return nil
}

func remoteApplicationTableName(name string) bool {
	if !strings.HasPrefix(name, "srv_") && !strings.HasPrefix(name, "usr_") {
		return false
	}
	for _, character := range name {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_", character) {
			return false
		}
	}
	return true
}

func remoteTableDropRank(name string) int {
	switch name {
	case "srv_api_tokens", "usr_system_sessions":
		return 0
	case "srv_owners", "usr_system_users":
		return 2
	case "srv_server_state":
		return 3
	default:
		return 1
	}
}

func validSecretName(name string) bool { return secretNamePattern.MatchString(name) }

func secretContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func storeSecretExec(ctx context.Context, store *Store, name, value, updatedAt string) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at",
			name, value, updatedAt,
		)
		return err
	})
}
