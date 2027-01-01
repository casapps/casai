package database

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
)

func (store *Store) openMirror(ctx context.Context) error {
	if store == nil || store.driver != "libsql" {
		return nil
	}
	if store.mirrorPath == "" {
		return errors.New("remote database mirror path is required")
	}
	if err := os.MkdirAll(filepath.Dir(store.mirrorPath), 0o700); err != nil {
		return fmt.Errorf("create mirror directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(store.mirrorPath), 0o700); err != nil {
		return fmt.Errorf("secure mirror directory: %w", err)
	}
	base := sqliteDSN(store.mirrorPath)
	writeDB, err := openInstrumentedSQLite(base+"&_txlock=immediate", store.metricsRef)
	if err != nil {
		return fmt.Errorf("open mirror write pool: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	readDB, err := openInstrumentedSQLite(base+"&_pragma=query_only(1)", store.metricsRef)
	if err != nil {
		_ = writeDB.Close()
		return fmt.Errorf("open mirror read pool: %w", err)
	}
	readDB.SetMaxOpenConns(defaultMaxOpen)
	readDB.SetMaxIdleConns(defaultMaxIdle)
	if err := ping(ctx, writeDB); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return err
	}
	if err := checkWAL(ctx, writeDB, store.mirrorPath); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return err
	}
	if err := os.Chmod(store.mirrorPath, 0o600); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return fmt.Errorf("secure mirror file: %w", err)
	}
	if err := ping(ctx, readDB); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return err
	}
	mirrorSchema := &Store{writeDB: writeDB, readDB: readDB, driver: "libsql", namespace: store.namespace}
	if err := mirrorSchema.EnsureSchema(ctx); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return fmt.Errorf("initialize local mirror schema: %w", err)
	}
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS mirror_control (id INTEGER PRIMARY KEY CHECK (id = 1), enabled INTEGER NOT NULL DEFAULT 0, syncing INTEGER NOT NULL DEFAULT 0)",
		"INSERT INTO mirror_control (id, enabled) VALUES (1, 0) ON CONFLICT(id) DO NOTHING",
		"CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY, synced_at INTEGER NOT NULL, watermark TEXT NOT NULL DEFAULT '0')",
		"CREATE TABLE IF NOT EXISTS mirror_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT, table_name TEXT NOT NULL, row_key TEXT NOT NULL, op TEXT NOT NULL CHECK (op IN ('insert', 'update', 'delete')), row_data TEXT, base_updated_at TEXT, base_row TEXT, written_at TEXT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS mirror_conflicts (seq INTEGER PRIMARY KEY, table_name TEXT NOT NULL, row_key TEXT NOT NULL, op TEXT NOT NULL, row_data TEXT, base_updated_at TEXT, base_row TEXT, conflicted_at TEXT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS mirror_state (id INTEGER PRIMARY KEY CHECK (id = 1), synced INTEGER NOT NULL DEFAULT 0, dirty INTEGER NOT NULL DEFAULT 0, degraded_since TEXT, recovery_pending INTEGER NOT NULL DEFAULT 0, last_outage_ns INTEGER NOT NULL DEFAULT 0, last_replayed INTEGER NOT NULL DEFAULT 0, last_conflicts INTEGER NOT NULL DEFAULT 0)",
		"INSERT INTO mirror_state (id, synced, dirty) VALUES (1, 0, 0) ON CONFLICT(id) DO NOTHING",
	} {
		if _, err := writeDB.ExecContext(ctx, statement); err != nil {
			_ = writeDB.Close()
			_ = readDB.Close()
			return fmt.Errorf("initialize mirror metadata: %w", err)
		}
	}
	if _, err := writeDB.ExecContext(ctx, "UPDATE mirror_control SET syncing = 0 WHERE id = 1"); err != nil {
		_ = writeDB.Close()
		_ = readDB.Close()
		return err
	}
	store.mirrorWriteDB = writeDB
	store.mirrorReadDB = readDB
	if err := store.validateMirrorSecrets(ctx); err != nil {
		store.mirrorWriteDB = nil
		store.mirrorReadDB = nil
		_ = writeDB.Close()
		_ = readDB.Close()
		return err
	}
	var synced, dirty int
	var degradedSince sql.NullString
	var pending int
	var outageNS int64
	if err := writeDB.QueryRowContext(ctx, "SELECT synced, dirty, degraded_since, recovery_pending, last_outage_ns, last_replayed, last_conflicts FROM mirror_state WHERE id = 1").Scan(&synced, &dirty, &degradedSince, &pending, &outageNS, &store.lastReplayed, &store.lastConflicts); err == nil {
		store.mirrorState = "ready"
		store.mirrorDirty = dirty != 0
		store.recoveryPending = pending != 0
		store.lastOutage = time.Duration(outageNS)
		if degradedSince.Valid {
			store.degradedSince, _ = time.Parse(time.RFC3339Nano, degradedSince.String)
		}
		if synced == 0 {
			store.mirrorState = "empty"
		}
	}
	return nil
}

func (store *Store) validateMirrorSecrets(ctx context.Context) error {
	for _, table := range []string{"srv_app_secrets", "usr_app_secrets"} {
		var exists int
		if err := store.mirrorReadDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			continue
		}
		secretRows, err := store.mirrorReadDB.QueryContext(ctx, "SELECT name, value FROM "+quoteSQLiteIdentifier(table))
		if err != nil {
			return err
		}
		for secretRows.Next() {
			var name, value string
			if err := secretRows.Scan(&name, &value); err != nil {
				_ = secretRows.Close()
				return err
			}
			if !strings.HasPrefix(value, "enc:v1:") {
				_ = secretRows.Close()
				return errors.New("local database mirror contains an unencrypted application secret")
			}
			if _, err := store.decryptMirrorSecret(name, value); err != nil {
				_ = secretRows.Close()
				return errors.New("local database mirror application secret authentication failed")
			}
		}
		if err := secretRows.Err(); err != nil {
			_ = secretRows.Close()
			return err
		}
		if err := secretRows.Close(); err != nil {
			return err
		}
	}
	return nil
}

func (store *Store) mirrorIsReady(ctx context.Context) bool {
	if store == nil || store.mirrorReadDB == nil {
		return false
	}
	var synced int
	if err := store.mirrorReadDB.QueryRowContext(ctx, "SELECT synced FROM mirror_state WHERE id = 1").Scan(&synced); err != nil {
		return false
	}
	return synced == 1
}

func (store *Store) mirrorIsFresh(ctx context.Context) bool {
	if store == nil || store.mirrorReadDB == nil || !store.mirrorIsReady(ctx) {
		return false
	}
	var oldest sql.NullInt64
	if err := store.mirrorReadDB.QueryRowContext(ctx, "SELECT MIN(synced_at) FROM cache_meta").Scan(&oldest); err != nil || !oldest.Valid {
		return false
	}
	maxAge := store.mirrorMaxAge
	if maxAge <= 0 {
		maxAge = time.Hour
	}
	return time.Since(time.Unix(oldest.Int64, 0).UTC()) <= maxAge
}

// SyncMirror replays pending degraded writes and refreshes the local read replica.
func (store *Store) SyncMirror(ctx context.Context) error {
	if store == nil || store.driver != "libsql" {
		return nil
	}
	if err := store.ensureConnected(ctx); err != nil {
		if store.mirrorIsReady(ctx) {
			store.switchToMirror(ctx, err)
		}
		return err
	}
	return store.syncMirrorFull(ctx)
}

func (store *Store) syncMirrorFull(ctx context.Context) error {
	if store == nil || store.driver != "libsql" || store.writeDB == nil || store.mirrorWriteDB == nil {
		return errors.New("remote and local mirror databases are required for full sync")
	}
	store.mu.Lock()
	if store.mirrorSyncing {
		store.mu.Unlock()
		return errors.New("database mirror sync is already running")
	}
	store.mirrorSyncing = true
	store.mu.Unlock()
	result, err := store.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_control SET syncing = 1 WHERE id = 1 AND syncing = 0")
	if err != nil {
		store.mu.Lock()
		store.mirrorSyncing = false
		store.mu.Unlock()
		return fmt.Errorf("gate writes for database mirror sync: %w", err)
	}
	claimed, err := result.RowsAffected()
	if err != nil || claimed != 1 {
		store.mu.Lock()
		store.mirrorSyncing = false
		store.mu.Unlock()
		if err != nil {
			return fmt.Errorf("confirm database mirror sync gate: %w", err)
		}
		return errors.New("database mirror sync is already running")
	}
	defer func() {
		clearCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, _ = store.mirrorWriteDB.ExecContext(clearCtx, "UPDATE mirror_control SET syncing = 0 WHERE id = 1")
		cancel()
		store.mu.Lock()
		store.mirrorSyncing = false
		store.mu.Unlock()
	}()
	replayed, conflicts, err := store.replayMirrorJournal(ctx)
	if err != nil {
		return fmt.Errorf("replay local database mirror journal: %w", err)
	}
	tables, err := store.remoteTableNames(ctx)
	if err != nil {
		return err
	}
	if store.journalCount(ctx) != 0 {
		return errors.New("database mirror journal must be replayed before full sync")
	}
	for _, table := range tables {
		if err := store.syncMirrorTable(ctx, table); err != nil {
			return fmt.Errorf("sync mirror table %s: %w", table, err)
		}
	}
	if _, err := store.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET synced = 1, dirty = 0 WHERE id = 1"); err != nil {
		return fmt.Errorf("mark mirror synchronized: %w", err)
	}
	outage := time.Duration(0)
	pending := 0
	degradedSince := any(nil)
	if !store.degradedSince.IsZero() {
		outage = time.Since(store.degradedSince)
		pending = 1
		degradedSince = store.degradedSince.Format(time.RFC3339Nano)
	}
	if _, err := store.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET degraded_since = ?, recovery_pending = ?, last_outage_ns = ?, last_replayed = ?, last_conflicts = ? WHERE id = 1", degradedSince, pending, int64(outage), replayed, conflicts); err != nil {
		return fmt.Errorf("clear mirror degraded timestamp: %w", err)
	}
	store.mu.Lock()
	store.lastOutage = outage
	store.lastReplayed = replayed
	store.lastConflicts = conflicts
	store.recoveryPending = pending != 0
	store.mirrorState = "ready"
	store.mirrorDirty = false
	store.mu.Unlock()
	return nil
}

type mirrorJournalEntry struct {
	seq           int64
	table         string
	rowKey        string
	op            string
	rowData       sql.NullString
	baseUpdatedAt sql.NullString
	baseRow       sql.NullString
}

func (store *Store) replayMirrorJournal(ctx context.Context) (int, int, error) {
	replayed, conflicts := 0, 0
	for {
		var entry mirrorJournalEntry
		err := store.mirrorReadDB.QueryRowContext(ctx, "SELECT seq, table_name, row_key, op, row_data, base_updated_at, base_row FROM mirror_journal ORDER BY seq LIMIT 1").Scan(&entry.seq, &entry.table, &entry.rowKey, &entry.op, &entry.rowData, &entry.baseUpdatedAt, &entry.baseRow)
		if errors.Is(err, sql.ErrNoRows) {
			return replayed, conflicts, nil
		}
		if err != nil {
			return replayed, conflicts, err
		}
		if err := store.replayMirrorEntry(ctx, entry); errors.Is(err, errMirrorConflict) {
			conflicts++
		} else if err != nil {
			return replayed, conflicts, err
		} else {
			replayed++
		}
	}
}

var errMirrorConflict = errors.New("remote database row changed during degraded operation")

func (store *Store) replayMirrorEntry(ctx context.Context, entry mirrorJournalEntry) error {
	columns, keys, hasUpdatedAt, err := store.remoteTableColumns(ctx, entry.table)
	if err != nil {
		return err
	}
	key, err := decodeJSONObject(entry.rowKey)
	if err != nil {
		return errors.New("mirror journal row key is invalid")
	}
	where, args, err := makeKeyWhere(keys, key)
	if err != nil {
		return err
	}
	remoteRow, err := readRemoteRow(ctx, store.readDB, entry.table, columns, where, args)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var desired map[string]any
	if entry.rowData.Valid {
		desired, err = decodeJSONObject(entry.rowData.String)
		if err != nil {
			return errors.New("mirror journal row data is invalid")
		}
	}
	if strings.HasSuffix(entry.table, "app_secrets") {
		if err := store.decryptSecretRow(desired); err != nil {
			return err
		}
	}
	if entry.op == "delete" && remoteRow == nil || entry.op != "delete" && remoteRow != nil && rowsEqual(remoteRow, desired, columns) {
		return store.removeJournalEntry(ctx, entry.seq)
	}
	baseMatches := false
	if entry.op == "insert" {
		baseMatches = remoteRow == nil
	} else if remoteRow != nil {
		if hasUpdatedAt && entry.baseUpdatedAt.Valid {
			baseMatches = equalJSONValue(remoteRow["updated_at"], entry.baseUpdatedAt.String)
		} else if entry.baseRow.Valid {
			base, decodeErr := decodeJSONObject(entry.baseRow.String)
			if decodeErr == nil && strings.HasSuffix(entry.table, "app_secrets") {
				decodeErr = store.decryptSecretRow(base)
			}
			baseMatches = decodeErr == nil && rowsEqual(remoteRow, base, columns)
		}
	}
	if !baseMatches {
		if err := store.recordMirrorConflict(ctx, entry, remoteRow); err != nil {
			return err
		}
		return errMirrorConflict
	}
	remoteTx, err := store.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if entry.op == "delete" {
		_, err = remoteTx.ExecContext(ctx, "DELETE FROM "+quoteSQLiteIdentifier(entry.table)+" WHERE "+where, args...)
	} else {
		err = writeRemoteRow(ctx, remoteTx, entry.table, columns, keys, desired)
	}
	if err != nil {
		_ = remoteTx.Rollback()
		return err
	}
	if err := remoteTx.Commit(); err != nil {
		return err
	}
	return store.removeJournalEntry(ctx, entry.seq)
}

func (store *Store) decryptSecretRow(row map[string]any) error {
	if row == nil {
		return nil
	}
	name, nameOK := row["name"].(string)
	value, valueOK := row["value"].(string)
	if !nameOK || !valueOK {
		return errors.New("app_secrets mirror row is invalid")
	}
	plaintext, err := store.decryptMirrorSecret(name, value)
	if err != nil {
		return err
	}
	row["value"] = plaintext
	return nil
}

func (store *Store) remoteTableColumns(ctx context.Context, table string) ([]string, []string, bool, error) {
	rows, err := store.readDB.QueryContext(ctx, "PRAGMA table_info("+quoteSQLiteIdentifier(table)+")")
	if err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = rows.Close() }()
	type item struct {
		name string
		pk   int
	}
	items := make([]item, 0)
	hasUpdatedAt := false
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			return nil, nil, false, err
		}
		items = append(items, item{name: name, pk: primary})
		if strings.EqualFold(name, "updated_at") {
			hasUpdatedAt = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, false, err
	}
	columns, keys := make([]string, 0, len(items)), make([]string, 0)
	for _, item := range items {
		columns = append(columns, item.name)
	}
	for _, item := range items {
		if item.pk > 0 {
			keys = append(keys, item.name)
		}
	}
	if len(columns) == 0 || len(keys) == 0 {
		return nil, nil, false, fmt.Errorf("mirror journal table %s has no usable schema", table)
	}
	return columns, keys, hasUpdatedAt, nil
}

func readRemoteRow(ctx context.Context, db *sql.DB, table string, columns []string, where string, args []any) (map[string]any, error) {
	quoted := make([]string, len(columns))
	for index, column := range columns {
		quoted[index] = quoteSQLiteIdentifier(column)
	}
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for index := range values {
		dest[index] = &values[index]
	}
	if err := db.QueryRowContext(ctx, "SELECT "+strings.Join(quoted, ",")+" FROM "+quoteSQLiteIdentifier(table)+" WHERE "+where, args...).Scan(dest...); err != nil {
		return nil, err
	}
	row := make(map[string]any, len(columns))
	for index, column := range columns {
		row[column] = normalizeDBValue(values[index])
	}
	return row, nil
}

func writeRemoteRow(ctx context.Context, tx *sql.Tx, table string, columns, keys []string, row map[string]any) error {
	quoted, placeholders, values := make([]string, 0, len(columns)), make([]string, 0, len(columns)), make([]any, 0, len(columns))
	updates := make([]string, 0, len(columns)-len(keys))
	keySet := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		keySet[key] = struct{}{}
	}
	for _, column := range columns {
		value, ok := row[column]
		if !ok {
			return errors.New("mirror journal row is missing a column")
		}
		quoted = append(quoted, quoteSQLiteIdentifier(column))
		placeholders = append(placeholders, "?")
		values = append(values, normalizeDBValue(value))
		if _, isKey := keySet[column]; !isKey {
			updates = append(updates, quoteSQLiteIdentifier(column)+" = excluded."+quoteSQLiteIdentifier(column))
		}
	}
	query := "INSERT INTO " + quoteSQLiteIdentifier(table) + " (" + strings.Join(quoted, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ") ON CONFLICT (" + joinQuoted(keys) + ") DO UPDATE SET " + strings.Join(updates, ",")
	_, err := tx.ExecContext(ctx, query, values...)
	return err
}

func makeKeyWhere(keys []string, row map[string]any) (string, []any, error) {
	parts, args := make([]string, 0, len(keys)), make([]any, 0, len(keys))
	for _, key := range keys {
		value, ok := row[key]
		if !ok {
			return "", nil, errors.New("mirror journal key is incomplete")
		}
		parts = append(parts, quoteSQLiteIdentifier(key)+" = ?")
		args = append(args, normalizeDBValue(value))
	}
	return strings.Join(parts, " AND "), args, nil
}

func joinQuoted(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = quoteSQLiteIdentifier(value)
	}
	return strings.Join(quoted, ",")
}

func decodeJSONObject(value string) (map[string]any, error) {
	var result map[string]any
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil || result == nil {
		return nil, errors.New("invalid JSON object")
	}
	for key, item := range result {
		if marker, ok := item.(map[string]any); ok && len(marker) == 1 {
			if encoded, ok := marker["$mirror_blob"].(string); ok {
				decoded, err := hex.DecodeString(encoded)
				if err != nil {
					return nil, errors.New("invalid encoded mirror blob")
				}
				result[key] = decoded
				continue
			}
		}
		result[key] = normalizeDBValue(item)
	}
	return result, nil
}

func normalizeDBValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer
		}
		if decimal, err := typed.Float64(); err == nil {
			return decimal
		}
		return typed.String()
	case []byte:
		return append([]byte(nil), typed...)
	default:
		return typed
	}
}

func rowsEqual(left, right map[string]any, columns []string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	for _, column := range columns {
		if !equalJSONValue(left[column], right[column]) {
			return false
		}
	}
	return true
}

func equalJSONValue(left, right any) bool {
	left = normalizeDBValue(left)
	right = normalizeDBValue(right)
	return fmt.Sprintf("%T:%v", left, left) == fmt.Sprintf("%T:%v", right, right)
}

func (store *Store) removeJournalEntry(ctx context.Context, seq int64) error {
	_, err := store.mirrorWriteDB.ExecContext(ctx, "DELETE FROM mirror_journal WHERE seq = ?", seq)
	return err
}

func (store *Store) recordMirrorConflict(ctx context.Context, entry mirrorJournalEntry, remote map[string]any) error {
	localUpdated := ""
	if entry.rowData.Valid {
		if row, err := decodeJSONObject(entry.rowData.String); err == nil {
			localUpdated = fmt.Sprint(row["updated_at"])
		}
	}
	remoteUpdated := ""
	if remote != nil {
		remoteUpdated = fmt.Sprint(remote["updated_at"])
	}
	details := fmt.Sprintf("mirror_seq=%d table=%s row_key=%s local_updated_at=%s remote_updated_at=%s", entry.seq, entry.table, entry.rowKey, localUpdated, remoteUpdated)
	tx, err := store.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	sink := store.auditSinkForWrite()
	var auditStart int64
	if sink != nil {
		auditStart, err = auditStartID(ctx, tx, "srv_audit_log")
		if err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO srv_audit_log (level, category, action, details, success) SELECT 'error', 'database', 'db.sync_conflict', ?, 0 WHERE NOT EXISTS (SELECT 1 FROM srv_audit_log WHERE action = 'db.sync_conflict' AND details = ?)", details, details); err != nil {
		return err
	}
	var auditEntries []AuditEntry
	if sink != nil {
		auditEntries, err = collectAuditEntries(ctx, tx, "srv_audit_log", auditStart)
		if err != nil {
			return err
		}
		for _, audit := range auditEntries {
			if _, err := store.emitAudit(audit, sink); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sink != nil {
		store.markAuditSeen(auditEntries)
	}
	mirrorTx, err := store.mirrorWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = mirrorTx.Rollback() }()
	if _, err := mirrorTx.ExecContext(ctx, "INSERT INTO mirror_conflicts (seq, table_name, row_key, op, row_data, base_updated_at, base_row, conflicted_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)", entry.seq, entry.table, entry.rowKey, entry.op, nullStringArg(entry.rowData), nullStringArg(entry.baseUpdatedAt), nullStringArg(entry.baseRow), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	if _, err := mirrorTx.ExecContext(ctx, "DELETE FROM mirror_journal WHERE seq = ?", entry.seq); err != nil {
		return err
	}
	return mirrorTx.Commit()
}

func nullStringArg(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

func (store *Store) remoteTableNames(ctx context.Context) ([]string, error) {
	rows, err := store.readDB.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND (name LIKE 'srv_%' OR name LIKE 'usr_%') ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	tables := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if strings.HasSuffix(name, "rate_limits") {
			continue
		}
		tables = append(tables, name)
	}
	return tables, rows.Err()
}

func (store *Store) syncMirrorTable(ctx context.Context, table string) error {
	rows, err := store.readDB.QueryContext(ctx, "SELECT * FROM "+quoteSQLiteIdentifier(table))
	if err != nil {
		return err
	}
	columns, err := rows.Columns()
	if err != nil {
		_ = rows.Close()
		return err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
	quotedColumns := make([]string, len(columns))
	for index, column := range columns {
		quotedColumns[index] = quoteSQLiteIdentifier(column)
	}
	insert := "INSERT OR REPLACE INTO " + quoteSQLiteIdentifier(table) + " (" + strings.Join(quotedColumns, ",") + ") VALUES (" + placeholders + ")"
	tx, err := store.mirrorWriteDB.BeginTx(ctx, nil)
	if err != nil {
		_ = rows.Close()
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "UPDATE mirror_control SET enabled = 0 WHERE id = 1"); err != nil {
		_ = rows.Close()
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+quoteSQLiteIdentifier(table)); err != nil {
		_ = rows.Close()
		return err
	}
	for rows.Next() {
		values := make([]any, len(columns))
		destinations := make([]any, len(columns))
		for index := range values {
			destinations[index] = &values[index]
		}
		if err := rows.Scan(destinations...); err != nil {
			_ = rows.Close()
			return err
		}
		if strings.HasSuffix(table, "app_secrets") {
			nameIndex, valueIndex := -1, -1
			for index, column := range columns {
				switch column {
				case "name":
					nameIndex = index
				case "value":
					valueIndex = index
				}
			}
			if nameIndex < 0 || valueIndex < 0 {
				_ = rows.Close()
				return errors.New("app_secrets mirror schema is incomplete")
			}
			name, nameOK := values[nameIndex].(string)
			value, valueOK := values[valueIndex].(string)
			if !nameOK || !valueOK {
				_ = rows.Close()
				return errors.New("app_secrets mirror row is invalid")
			}
			values[valueIndex], err = store.encryptMirrorSecret(name, value)
			if err != nil {
				_ = rows.Close()
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, insert, values...); err != nil {
			_ = rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var watermark any = int64(0)
	for _, column := range columns {
		if strings.EqualFold(column, "updated_at") {
			if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(updated_at), '0') FROM "+quoteSQLiteIdentifier(table)).Scan(&watermark); err != nil {
				return err
			}
			break
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO cache_meta (table_name, synced_at, watermark) VALUES (?, ?, ?) ON CONFLICT(table_name) DO UPDATE SET synced_at = excluded.synced_at, watermark = excluded.watermark", table, time.Now().UTC().Unix(), watermark); err != nil {
		return err
	}
	if err := installJournalTriggers(ctx, tx, table); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE mirror_control SET enabled = 1 WHERE id = 1"); err != nil {
		return err
	}
	return tx.Commit()
}

func (store *Store) encryptMirrorSecret(name, value string) (string, error) {
	if strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	if len(store.mirrorEncryptionKey) != 32 {
		return "", errors.New("database mirror encryption key is unavailable")
	}
	return config.EncryptAtRest(store.mirrorEncryptionKey, value)
}

func (store *Store) decryptMirrorSecret(name, value string) (string, error) {
	if !strings.HasPrefix(value, "enc:v1:") {
		return value, nil
	}
	if len(store.mirrorEncryptionKey) != 32 {
		return "", errors.New("database mirror encryption key is unavailable")
	}
	plaintext, err := config.DecryptAtRest(store.mirrorEncryptionKey, value)
	if err != nil {
		return "", errors.New("database mirror secret authentication failed")
	}
	return plaintext, nil
}

func (store *Store) journalCount(ctx context.Context) int {
	if store == nil || store.mirrorReadDB == nil {
		return 0
	}
	var count int
	if err := store.mirrorReadDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM mirror_journal").Scan(&count); err != nil {
		return 0
	}
	return count
}

type mirrorColumn struct {
	name string
	kind string
	pk   int
}

func installJournalTriggers(ctx context.Context, tx *sql.Tx, table string) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info("+quoteSQLiteIdentifier(table)+")")
	if err != nil {
		return err
	}
	columns := make([]mirrorColumn, 0)
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			_ = rows.Close()
			return err
		}
		columns = append(columns, mirrorColumn{name: name, kind: kind, pk: primary})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	keyColumns := make([]mirrorColumn, 0)
	for _, column := range columns {
		if column.pk > 0 {
			keyColumns = append(keyColumns, column)
		}
	}
	if len(keyColumns) == 0 {
		return fmt.Errorf("mirror table %s has no primary key", table)
	}
	keyObject := jsonObject("OLD", keyColumns)
	newKeyObject := jsonObject("NEW", keyColumns)
	oldRow := jsonObject("OLD", columns)
	newRow := jsonObject("NEW", columns)
	updatedAt := "NULL"
	for _, column := range columns {
		if strings.EqualFold(column.name, "updated_at") {
			updatedAt = "OLD." + quoteSQLiteIdentifier(column.name)
			break
		}
	}
	triggerPrefix := "mirror_journal_" + strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(table)
	statements := []string{
		"DROP TRIGGER IF EXISTS " + quoteSQLiteIdentifier(triggerPrefix+"_insert"),
		"DROP TRIGGER IF EXISTS " + quoteSQLiteIdentifier(triggerPrefix+"_update"),
		"DROP TRIGGER IF EXISTS " + quoteSQLiteIdentifier(triggerPrefix+"_delete"),
		"CREATE TRIGGER " + quoteSQLiteIdentifier(triggerPrefix+"_insert") + " AFTER INSERT ON " + quoteSQLiteIdentifier(table) + " WHEN (SELECT enabled FROM mirror_control WHERE id = 1) = 1 BEGIN INSERT INTO mirror_journal (table_name, row_key, op, row_data, base_updated_at, base_row, written_at) VALUES ('" + strings.ReplaceAll(table, "'", "''") + "', " + newKeyObject + ", 'insert', " + newRow + ", NULL, NULL, strftime('%Y-%m-%dT%H:%M:%fZ','now')); END",
		"CREATE TRIGGER " + quoteSQLiteIdentifier(triggerPrefix+"_update") + " AFTER UPDATE ON " + quoteSQLiteIdentifier(table) + " WHEN (SELECT enabled FROM mirror_control WHERE id = 1) = 1 BEGIN INSERT INTO mirror_journal (table_name, row_key, op, row_data, base_updated_at, base_row, written_at) VALUES ('" + strings.ReplaceAll(table, "'", "''") + "', " + newKeyObject + ", 'update', " + newRow + ", " + updatedAt + ", " + oldRow + ", strftime('%Y-%m-%dT%H:%M:%fZ','now')); END",
		"CREATE TRIGGER " + quoteSQLiteIdentifier(triggerPrefix+"_delete") + " AFTER DELETE ON " + quoteSQLiteIdentifier(table) + " WHEN (SELECT enabled FROM mirror_control WHERE id = 1) = 1 BEGIN INSERT INTO mirror_journal (table_name, row_key, op, row_data, base_updated_at, base_row, written_at) VALUES ('" + strings.ReplaceAll(table, "'", "''") + "', " + keyObject + ", 'delete', NULL, " + updatedAt + ", " + oldRow + ", strftime('%Y-%m-%dT%H:%M:%fZ','now')); END",
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func jsonObject(prefix string, columns []mirrorColumn) string {
	parts := make([]string, 0, len(columns)*2)
	for _, column := range columns {
		value := prefix + "." + quoteSQLiteIdentifier(column.name)
		if strings.Contains(strings.ToUpper(column.kind), "BLOB") {
			value = "json_object('$mirror_blob', hex(" + value + "))"
		}
		parts = append(parts, "'"+strings.ReplaceAll(column.name, "'", "''")+"'", value)
	}
	return "json_object(" + strings.Join(parts, ",") + ")"
}

func quoteSQLiteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func (store *Store) setMirrorDirty(ctx context.Context) {
	if store == nil || store.mirrorWriteDB == nil {
		return
	}
	_, err := store.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET dirty = 1 WHERE id = 1")
	if err == nil {
		store.mu.Lock()
		store.mirrorDirty = true
		store.mu.Unlock()
	}
}
