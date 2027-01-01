package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestListAndRevokeAPITokens(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO owners (id) VALUES (?)", "owner-a"); err != nil {
			return err
		}
		for _, token := range []struct{ id, kind, prefix string }{
			{"primary-a", "primary", "own_primary"}, {"linked-a", "linked", "own_linked"},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc) VALUES (?, 'owner-a', ?, 'read', ?, ?, '1234', 'ciphertext')", token.id, token.kind, "hash-"+token.id, token.prefix); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tokens, err := store.ListAPITokens(ctx)
	if err != nil || len(tokens) != 2 {
		t.Fatalf("ListAPITokens() = %#v, %v", tokens, err)
	}
	owner, kind, err := store.LookupAPITokenPrefix(ctx, "own_linked")
	if err != nil || owner != "owner-a" || kind != "linked" {
		t.Fatalf("LookupAPITokenPrefix() = %q %q %v", owner, kind, err)
	}
	if _, _, err := store.RevokeAPITokenPrefix(ctx, "own_linked", time.Now()); err != nil {
		t.Fatal(err)
	}
	var revoked int
	if err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_tokens WHERE token_prefix = ? AND revoked_at IS NOT NULL", "own_linked").Scan(&revoked)
	}); err != nil || revoked != 1 {
		t.Fatalf("linked token revoked count = %d, %v", revoked, err)
	}
	if _, _, err := store.RevokeAPITokenPrefix(ctx, "own_primary", time.Now()); err != nil {
		t.Fatal(err)
	}
	var owners, remaining int
	if err := store.Read(ctx, func(query ReadQuerier) error {
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM owners WHERE id = ?", "owner-a").Scan(&owners); err != nil {
			return err
		}
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM api_tokens WHERE owner_id = ?", "owner-a").Scan(&remaining)
	}); err != nil || owners != 0 || remaining != 0 {
		t.Fatalf("primary token revoke left owner/tokens = %d/%d, %v", owners, remaining, err)
	}
}

func TestLookupAPITokenPrefixRejectsAmbiguousPrefix(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		for _, owner := range []string{"owner-a", "owner-b"} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO owners (id) VALUES (?)", owner); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc) VALUES (?, ?, 'primary', 'read-write', ?, 'own_same', '1234', 'ciphertext')", owner, owner, "hash-"+owner); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.LookupAPITokenPrefix(ctx, "own_same"); err == nil {
		t.Fatal("ambiguous token prefix was accepted")
	}
}
