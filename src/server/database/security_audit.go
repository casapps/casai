package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// RecordSecurityAction writes a local maintenance action to the audit mirror.
func (store *Store) RecordSecurityAction(ctx context.Context, action, actorType, actorID, reason, outcome string) error {
	if store == nil {
		return errors.New("security audit store is unavailable")
	}
	action = strings.TrimSpace(action)
	actorType = strings.TrimSpace(actorType)
	actorID = strings.TrimSpace(actorID)
	reason = strings.TrimSpace(reason)
	if !strings.HasPrefix(action, "security.") || strings.ContainsAny(action+actorType+actorID+reason, "\r\n\x00") || actorType == "" || actorType != "anonymous" && actorID == "" || outcome == "" {
		return errors.New("security audit fields are invalid")
	}
	if len(reason) > 512 {
		return errors.New("security audit reason is too long")
	}
	if outcome != "authorized" && outcome != "success" && outcome != "rejected" {
		return errors.New("security audit outcome is invalid")
	}
	targetType := "pgp_key"
	if action == "security.installation_secret_rotated" || action == "security.encryption_key_rotated" {
		targetType = "secret"
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, details, success) VALUES (?, ?, 'security', ?, ?, ?, ?)", time.Now().UTC().Unix(), securityAuditLevel(outcome), action, targetType, "actor.type="+actorType+" actor.id="+actorID+" reason="+reason+" outcome="+outcome, outcome != "rejected")
		return err
	})
}

func securityAuditLevel(outcome string) string {
	if outcome == "rejected" {
		return "warn"
	}
	return "info"
}
