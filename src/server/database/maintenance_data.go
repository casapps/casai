package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type SystemUserExport struct {
	Format  int                         `json:"format"`
	Subject string                      `json:"subject_type"`
	User    SystemUserMetadata          `json:"user"`
	Records map[string][]map[string]any `json:"records"`
}

type SystemUserMetadata struct {
	Username   string `json:"username"`
	UID        string `json:"uid"`
	Status     string `json:"status"`
	CreatedAt  int64  `json:"created_at"`
	RotatedAt  *int64 `json:"rotated_at"`
	LastUsedAt *int64 `json:"last_used_at"`
}

type OwnerExport struct {
	Format  int    `json:"format"`
	Subject string `json:"subject_type"`
	Owner   struct {
		ID         string `json:"id"`
		CreatedAt  int64  `json:"created_at"`
		LastSeenAt int64  `json:"last_seen_at"`
	} `json:"owner"`
	Tokens []OwnerTokenExport `json:"tokens"`
}

type OwnerTokenExport struct {
	Kind       string  `json:"kind"`
	Prefix     string  `json:"prefix"`
	Name       *string `json:"name"`
	Scope      string  `json:"scope"`
	CreatedAt  int64   `json:"created_at"`
	LastUsedAt *int64  `json:"last_used_at"`
	ExpiresAt  *int64  `json:"expires_at"`
	Status     string  `json:"status"`
}

func (store *Store) ExportSystemUser(ctx context.Context, username string) (SystemUserExport, error) {
	if store == nil || store.namespace != "user" || username == "" {
		return SystemUserExport{}, errors.New("system user export arguments are invalid")
	}
	result := SystemUserExport{Format: 1, Subject: "user", Records: make(map[string][]map[string]any)}
	err := store.Read(ctx, func(query ReadQuerier) error {
		if err := query.QueryRowContext(ctx, "SELECT username, uid, status, created_at, rotated_at, last_used_at FROM "+store.table("system_users")+" WHERE username = ?", username).Scan(&result.User.Username, &result.User.UID, &result.User.Status, &result.User.CreatedAt, &result.User.RotatedAt, &result.User.LastUsedAt); err != nil {
			return err
		}
		tables, err := query.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
		if err != nil {
			return err
		}
		var tableNames []string
		for tables.Next() {
			var table string
			if err := tables.Scan(&table); err != nil {
				_ = tables.Close()
				return err
			}
			tableNames = append(tableNames, table)
		}
		if err := tables.Err(); err != nil {
			_ = tables.Close()
			return err
		}
		if err := tables.Close(); err != nil {
			return err
		}
		usersTable := store.table("system_users")
		for _, table := range tableNames {
			if table == usersTable || !backupColumnName.MatchString(table) {
				continue
			}
			foreignKeys, err := query.QueryContext(ctx, "PRAGMA foreign_key_list("+quoteSQLiteIdentifier(table)+")")
			if err != nil {
				return err
			}
			foreignKeyColumns := make([]string, 0)
			for foreignKeys.Next() {
				var id, sequence int
				var parent, from, to, onUpdate, onDelete, match string
				if err := foreignKeys.Scan(&id, &sequence, &parent, &from, &to, &onUpdate, &onDelete, &match); err != nil {
					_ = foreignKeys.Close()
					return err
				}
				if parent == usersTable && to == "username" && backupColumnName.MatchString(from) {
					foreignKeyColumns = append(foreignKeyColumns, from)
				}
			}
			if err := foreignKeys.Err(); err != nil {
				_ = foreignKeys.Close()
				return err
			}
			if err := foreignKeys.Close(); err != nil {
				return err
			}
			if len(foreignKeyColumns) == 0 {
				continue
			}
			columns, err := query.QueryContext(ctx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
			if err != nil {
				return err
			}
			var names []string
			for columns.Next() {
				var column string
				if err := columns.Scan(&column); err != nil {
					_ = columns.Close()
					return err
				}
				if backupColumnName.MatchString(column) && !maintenanceSensitiveColumn(column) {
					names = append(names, column)
				}
			}
			if err := columns.Err(); err != nil {
				_ = columns.Close()
				return err
			}
			if err := columns.Close(); err != nil {
				return err
			}
			if len(names) == 0 {
				continue
			}
			predicate := make([]string, len(foreignKeyColumns))
			arguments := make([]any, len(foreignKeyColumns))
			for index, column := range foreignKeyColumns {
				predicate[index] = quoteSQLiteIdentifier(column) + " = ?"
				arguments[index] = username
			}
			selected := make([]string, len(names))
			for index, column := range names {
				selected[index] = quoteSQLiteIdentifier(column)
			}
			rows, err := query.QueryContext(ctx, "SELECT "+strings.Join(selected, ", ")+" FROM "+quoteSQLiteIdentifier(table)+" WHERE "+strings.Join(predicate, " OR "), arguments...)
			if err != nil {
				return err
			}
			entries := make([]map[string]any, 0)
			for rows.Next() {
				values := make([]any, len(names))
				destinations := make([]any, len(names))
				for index := range values {
					destinations[index] = &values[index]
				}
				if err := rows.Scan(destinations...); err != nil {
					_ = rows.Close()
					return err
				}
				entry := make(map[string]any, len(names))
				for index, name := range names {
					entry[name] = values[index]
				}
				entries = append(entries, entry)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if len(entries) != 0 {
				result.Records[strings.TrimPrefix(table, "usr_")] = entries
			}
		}
		return nil
	})
	return result, err
}

func maintenanceSensitiveColumn(name string) bool {
	lower := strings.ToLower(name)
	return lower != "token_generation" && strings.Contains(lower, "token") || strings.Contains(lower, "hash") || strings.Contains(lower, "secret") || strings.Contains(lower, "password")
}

func (store *Store) DeleteSystemUser(ctx context.Context, username string) (int64, error) {
	if store == nil || store.namespace != "user" || username == "" {
		return 0, errors.New("system user deletion arguments are invalid")
	}
	var deleted int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		referenced, err := countForeignKeyRows(ctx, tx, store.table("system_users"), "username", username)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("system_users")+" WHERE username = ?", username)
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 0 {
			return sql.ErrNoRows
		}
		deleted += referenced
		return nil
	})
	return deleted, err
}

func (store *Store) ExportOwner(ctx context.Context, ownerID string) (OwnerExport, error) {
	if store == nil || store.namespace != "server" || ownerID == "" {
		return OwnerExport{}, errors.New("owner export arguments are invalid")
	}
	result := OwnerExport{Format: 1, Subject: "owner", Tokens: []OwnerTokenExport{}}
	err := store.Read(ctx, func(query ReadQuerier) error {
		if err := query.QueryRowContext(ctx, "SELECT id, created_at, last_seen_at FROM "+store.table("owners")+" WHERE id = ?", ownerID).Scan(&result.Owner.ID, &result.Owner.CreatedAt, &result.Owner.LastSeenAt); err != nil {
			return err
		}
		rows, err := query.QueryContext(ctx, "SELECT kind, token_prefix, name, scope, created_at, last_used_at, expires_at, CASE WHEN revoked_at IS NULL THEN 'active' ELSE 'revoked' END FROM "+store.table("api_tokens")+" WHERE owner_id = ? ORDER BY kind, token_prefix", ownerID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var token OwnerTokenExport
			if err := rows.Scan(&token.Kind, &token.Prefix, &token.Name, &token.Scope, &token.CreatedAt, &token.LastUsedAt, &token.ExpiresAt, &token.Status); err != nil {
				return err
			}
			result.Tokens = append(result.Tokens, token)
		}
		return rows.Err()
	})
	return result, err
}

func (store *Store) OwnerExists(ctx context.Context, ownerID string) (bool, error) {
	if store == nil || store.namespace != "server" || ownerID == "" {
		return false, errors.New("owner lookup arguments are invalid")
	}
	var found bool
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table("owners")+" WHERE id = ?)", ownerID).Scan(&found)
	})
	return found, err
}

func (store *Store) DeleteOwner(ctx context.Context, ownerID string) (int64, error) {
	return store.deleteOwner(ctx, ownerID, "", "", "")
}

func (store *Store) DeleteOwnerAudited(ctx context.Context, ownerID, actorType, actorID, requestID, subjectID string) (int64, error) {
	if actorType == "" || actorID == "" || requestID == "" || subjectID == "" {
		return 0, errors.New("owner deletion audit details are invalid")
	}
	return store.deleteOwner(ctx, ownerID, actorType, actorID, requestID, subjectID)
}

func (store *Store) deleteOwner(ctx context.Context, ownerID, actorType, actorID string, auditIDs ...string) (int64, error) {
	if store == nil || store.namespace != "server" || ownerID == "" {
		return 0, errors.New("owner deletion arguments are invalid")
	}
	var deleted int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		referenced, err := countForeignKeyRows(ctx, tx, store.table("owners"), "id", ownerID)
		if err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("owners")+" WHERE id = ?", ownerID)
		if err != nil {
			return err
		}
		deleted, err = result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 0 {
			return sql.ErrNoRows
		}
		deleted += referenced
		if actorType != "" {
			_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, details, success) VALUES (?, 'info', 'compliance', 'compliance.data_deletion_completed', 'data_subject', ?, 1)", time.Now().UTC().Unix(), fmt.Sprintf("actor.type=%s actor.id=%s subject_id=%s request_id=%s deleted=%d anonymized=0", actorType, actorID, auditIDs[1], auditIDs[0], deleted))
			if err != nil {
				return err
			}
		}
		return nil
	})
	return deleted, err
}

func countForeignKeyRows(ctx context.Context, tx *sql.Tx, parent, parentColumn, value string) (int64, error) {
	if !backupColumnName.MatchString(parent) || !backupColumnName.MatchString(parentColumn) {
		return 0, errors.New("foreign key metadata contains an invalid identifier")
	}
	tables, err := tx.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return 0, err
	}
	var tableNames []string
	for tables.Next() {
		var table string
		if err := tables.Scan(&table); err != nil {
			_ = tables.Close()
			return 0, err
		}
		tableNames = append(tableNames, table)
	}
	if err := tables.Err(); err != nil {
		_ = tables.Close()
		return 0, err
	}
	if err := tables.Close(); err != nil {
		return 0, err
	}
	var count int64
	for _, table := range tableNames {
		if table == parent || !backupColumnName.MatchString(table) {
			continue
		}
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_list("+quoteSQLiteIdentifier(table)+")")
		if err != nil {
			return 0, err
		}
		columns := make(map[string]struct{})
		for rows.Next() {
			var id, sequence int
			var referenced, from, to, onUpdate, onDelete, match string
			if err := rows.Scan(&id, &sequence, &referenced, &from, &to, &onUpdate, &onDelete, &match); err != nil {
				_ = rows.Close()
				return 0, err
			}
			if referenced == parent && to == parentColumn && backupColumnName.MatchString(from) {
				columns[from] = struct{}{}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return 0, err
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		for column := range columns {
			var tableCount int64
			query := "SELECT COUNT(*) FROM " + quoteSQLiteIdentifier(table) + " WHERE " + quoteSQLiteIdentifier(column) + " = ?"
			if err := tx.QueryRowContext(ctx, query, value).Scan(&tableCount); err != nil {
				return 0, err
			}
			count += tableCount
		}
	}
	return count, nil
}

func (store *Store) RecordComplianceAction(ctx context.Context, action, actorType, actorID, details string) error {
	if store == nil || store.namespace != "server" || (action != "compliance.data_export_requested" && action != "compliance.data_export_completed" && action != "compliance.data_deletion_requested" && action != "compliance.data_deletion_completed" && action != "compliance.report_generated") || actorType == "" || actorID == "" {
		return errors.New("compliance audit fields are invalid")
	}
	if len(details) > 512 {
		return errors.New("compliance audit details are too long")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, details, success) VALUES (?, 'info', 'compliance', ?, 'data_subject', ?, 1)", time.Now().UTC().Unix(), action, fmt.Sprintf("actor.type=%s actor.id=%s %s", actorType, actorID, details))
		return err
	})
}
