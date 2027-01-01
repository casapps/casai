package database

import (
	"context"
	"database/sql"
	"net/netip"
	"path/filepath"
	"testing"
	"time"
)

func TestCleanupExpiredTokensAndCaptchaChallenges(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "cleanup-owner", now.Unix(), now.Unix()); err != nil {
			return err
		}
		for _, token := range []struct {
			id      string
			expires int64
		}{
			{"expired", now.Add(-time.Second).Unix()},
			{"active", now.Add(time.Hour).Unix()},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc, created_at, expires_at) VALUES (?, ?, 'linked', 'read', ?, 'own_12345678', '1234', 'ciphertext', ?, ?)", token.id, "cleanup-owner", "hash-"+token.id, now.Unix(), token.expires); err != nil {
				return err
			}
		}
		for _, challenge := range []struct {
			id      string
			expires string
		}{
			{"expired-challenge", now.Add(-time.Second).Format(time.RFC3339)},
			{"active-challenge", now.Add(time.Hour).Format(time.RFC3339)},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO captcha_challenges (id, answer_hash, expires_at) VALUES (?, ?, ?)", challenge.id, "hash", challenge.expires); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupExpiredTokens(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		for _, check := range []struct {
			table, id string
			want      int
		}{
			{"api_tokens", "expired", 0}, {"api_tokens", "active", 1},
			{"captcha_challenges", "expired-challenge", 0}, {"captcha_challenges", "active-challenge", 1},
		} {
			var count int
			if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+check.table+" WHERE id = ?", check.id).Scan(&count); err != nil {
				return err
			}
			if count != check.want {
				t.Errorf("%s %s count = %d, want %d", check.table, check.id, count, check.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupExpiredSystemSessions(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store, err := OpenUserStore(ctx, Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO system_users (username, uid, token_hash) VALUES ('operator', '1000', 'token-hash')"); err != nil {
			return err
		}
		for _, session := range []struct {
			hash    string
			created time.Time
			expires time.Time
		}{{"expired-session", now.Add(-2 * time.Second), now.Add(-time.Second)}, {"active-session", now, now.Add(time.Hour)}} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO system_sessions (session_hash, token_hash, username, uid, token_generation, relay_id, created_at, last_activity_at, expires_at) VALUES (?, 'token-hash', 'operator', '1000', 0, 'relay', ?, ?, ?)", session.hash, session.created.Unix(), session.created.Unix(), session.expires.Unix()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupExpiredSystemSessions(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		for _, check := range []struct {
			hash string
			want int
		}{{"expired-session", 0}, {"active-session", 1}} {
			var count int
			if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM system_sessions WHERE session_hash = ?", check.hash).Scan(&count); err != nil {
				return err
			}
			if count != check.want {
				t.Errorf("session %s count = %d, want %d", check.hash, count, check.want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCountActiveSystemSessionsExcludesExpiredRows(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	store, err := OpenUserStore(ctx, Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO system_users (username, uid, token_hash) VALUES ('operator', '1000', 'token-hash')"); err != nil {
			return err
		}
		for _, session := range []struct {
			hash       string
			generation int
			created    time.Time
			expires    time.Time
		}{{"expired-session", 0, now.Add(-2 * time.Second), now.Add(-time.Second)}, {"active-session", 0, now, now.Add(time.Hour)}, {"revoked-generation-session", 1, now, now.Add(time.Hour)}} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO system_sessions (session_hash, token_hash, username, uid, token_generation, relay_id, created_at, last_activity_at, expires_at) VALUES (?, 'token-hash', 'operator', '1000', ?, 'relay', ?, ?, ?)", session.hash, session.generation, session.created.Unix(), session.created.Unix(), session.expires.Unix()); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	count, err := store.CountActiveSystemSessions(ctx, now)
	if err != nil || count != 1 {
		t.Fatalf("active sessions = %d, err=%v; want 1", count, err)
	}
	users, err := store.CountSystemUsers(ctx)
	if err != nil || users != 1 {
		t.Fatalf("system users = %d, err=%v; want 1", users, err)
	}
	activeUsers, err := store.CountRecentlyActiveSystemUsers(ctx, now)
	if err != nil || activeUsers != 1 {
		t.Fatalf("recently active system users = %d, err=%v; want 1", activeUsers, err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE system_users SET status = 'revoked' WHERE username = 'operator'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	count, err = store.CountActiveSystemSessions(ctx, now)
	if err != nil || count != 0 {
		t.Fatalf("active sessions after revocation = %d, err=%v; want 0", count, err)
	}
	activeUsers, err = store.CountRecentlyActiveSystemUsers(ctx, now)
	if err != nil || activeUsers != 0 {
		t.Fatalf("recently active system users after revocation = %d, err=%v; want 0", activeUsers, err)
	}
}

func TestCountActiveAPITokensExcludesExpiredAndRevoked(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO owners (id, created_at, last_seen_at) VALUES ('metrics-owner', ?, ?)", now.Unix(), now.Unix()); err != nil {
			return err
		}
		for _, token := range []struct {
			id        string
			expiresAt any
			revokedAt any
		}{{"active", nil, nil}, {"expired", now.Add(-time.Second).Unix(), nil}, {"revoked", nil, now.Unix()}} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc, created_at, expires_at, revoked_at) VALUES (?, 'metrics-owner', 'linked', 'read', ?, 'own_12345678', '1234', 'ciphertext', ?, ?, ?)", token.id, "hash-"+token.id, now.Unix(), token.expiresAt, token.revokedAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	count, err := store.CountActiveAPITokens(ctx, now)
	if err != nil || count != 1 {
		t.Fatalf("active API tokens = %d, err=%v; want 1", count, err)
	}
}

func TestCleanupExpiredIPBlocks(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		for _, block := range []struct {
			ip      string
			expires int64
		}{{"192.0.2.1", now.Add(-time.Second).Unix()}, {"192.0.2.2", now.Add(time.Hour).Unix()}} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO ip_blocks (ip, reason, blocked_at, expires_at, offense_count, auto_blocked) VALUES (?, 'rate limit abuse', ?, ?, 1, TRUE)", block.ip, now.Unix(), block.expires); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupExpiredIPBlocks(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		var expired, active int
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM ip_blocks WHERE ip = ?", "192.0.2.1").Scan(&expired); err != nil {
			return err
		}
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM ip_blocks WHERE ip = ?", "192.0.2.2").Scan(&active); err != nil {
			return err
		}
		if expired != 0 || active != 1 {
			t.Errorf("expired block rows = %d, active block rows = %d", expired, active)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTemporaryIPBlockLifecycleAndAudit(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ip := netip.MustParseAddr("192.0.2.8")
	if recorded, err := store.RecordRequestFlood(ctx, ip.String(), now); err != nil || !recorded {
		t.Fatalf("record request flood = %t, err=%v", recorded, err)
	}
	if err := store.AddTemporaryIPBlock(ctx, ip, "request flood: read", now, time.Hour); err != nil {
		t.Fatal(err)
	}
	blocked, err := store.IsIPBlocked(ctx, ip, now)
	if err != nil || !blocked {
		t.Fatalf("new temporary block active=%t err=%v", blocked, err)
	}
	if err := store.ReleaseAllowlistedIPBlocks(ctx, []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}); err != nil {
		t.Fatal(err)
	}
	blocked, err = store.IsIPBlocked(ctx, ip, now)
	if err != nil || blocked {
		t.Fatalf("allowlisted temporary block active=%t err=%v", blocked, err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		var count int
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE category = ? AND action = ? AND actor_ip = ?", "abuse", "request_flood", ip.String()).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("request flood audit count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecurityCleanupPrunesAuditMirrorAndExpiredPreviousSecrets(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit_log (timestamp, category, action) VALUES (?, 'test', 'old')", now.Add(-48*time.Hour).Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit_log (timestamp, category, action) VALUES (?, 'test', 'new')", now.Add(-time.Hour).Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO app_secrets (name, value, updated_at) VALUES (?, ?, ?), (?, ?, ?)", "cookie_signing_key_previous", "old", now.Format(time.RFC3339), "cookie_signing_key_previous_until", now.Add(-time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneAuditMirror(ctx, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupSecurityMetadata(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		var auditCount, previousCount int
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log").Scan(&auditCount); err != nil {
			return err
		}
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM app_secrets WHERE name LIKE 'cookie_signing_key_previous%'").Scan(&previousCount); err != nil {
			return err
		}
		if auditCount != 1 || previousCount != 0 {
			t.Errorf("remaining audit rows = %d, previous secret rows = %d", auditCount, previousCount)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupClosedSecurityReportsHonorsRetentionBoundaryAndKeepsOpenRows(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "security-report-retention.db"))
	ctx := context.Background()
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Date(2026, 12, 30, 3, 30, 0, 0, time.UTC)
	rows := []struct {
		id       string
		closedAt any
	}{
		{"sec_0000000000000001", cutoff.Add(-time.Second).Format(time.RFC3339Nano)},
		{"sec_0000000000000002", cutoff.Format(time.RFC3339Nano)},
		{"sec_0000000000000003", cutoff.Add(time.Second).Format(time.RFC3339Nano)},
		{"sec_0000000000000004", nil},
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		for _, row := range rows {
			if _, err := tx.ExecContext(ctx, "INSERT INTO security_reports (tracking_id, id_window, severity, component, status, body_enc, body_alg, contact_enc, token_hash, closed_at) VALUES (?, 1, 'low', 'api', 'disclosed', ?, 'aes-256-gcm', ?, 'digest', ?)", row.id, []byte("ciphertext"), []byte("contact"), row.closedAt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	removed, err := store.CleanupClosedSecurityReports(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("removed %d reports, want 2", removed)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		for _, row := range rows {
			var count int
			if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM security_reports WHERE tracking_id = ?", row.id).Scan(&count); err != nil {
				return err
			}
			want := 1
			if row.id == "sec_0000000000000001" || row.id == "sec_0000000000000002" {
				want = 0
			}
			if count != want {
				t.Errorf("report %s count = %d, want %d", row.id, count, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
