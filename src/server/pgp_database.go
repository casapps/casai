package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

type pgpDatabaseStore struct {
	store *database.Store
}

func newPGPDatabaseStore(store *database.Store) (*pgpDatabaseStore, error) {
	if store == nil {
		return nil, errors.New("PGP metadata database is unavailable")
	}
	return &pgpDatabaseStore{store: store}, nil
}

func (store *pgpDatabaseStore) GetPGPMetadata(ctx context.Context) (*security.PGPKeyMetadata, error) {
	table, err := store.store.TableName("security_pgp_key_metadata")
	if err != nil {
		return nil, err
	}
	var metadata security.PGPKeyMetadata
	var createdAt string
	var expiresAt, rotatedAt sql.NullString
	var publications string
	var revoked bool
	err = store.store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT fingerprint, created_at, expires_at, last_rotated_at, keyservers_published, revoked FROM "+table+" WHERE id = 1").Scan(&metadata.Fingerprint, &createdAt, &expiresAt, &rotatedAt, &publications, &revoked)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, security.ErrPGPMetadataNotFound
	}
	if err != nil {
		return nil, err
	}
	metadata.CreatedAt, err = parsePGPMetadataTime(createdAt)
	if err != nil {
		return nil, err
	}
	if expiresAt.Valid {
		value, parseErr := parsePGPMetadataTime(expiresAt.String)
		if parseErr != nil {
			return nil, parseErr
		}
		metadata.ExpiresAt = &value
	}
	if rotatedAt.Valid {
		value, parseErr := parsePGPMetadataTime(rotatedAt.String)
		if parseErr != nil {
			return nil, parseErr
		}
		metadata.LastRotatedAt = &value
	}
	if err := json.Unmarshal([]byte(publications), &metadata.KeyserversPublished); err != nil {
		return nil, fmt.Errorf("decode PGP publication metadata: %w", err)
	}
	metadata.Revoked = revoked
	return &metadata, nil
}

func (store *pgpDatabaseStore) PutPGPMetadata(ctx context.Context, metadata security.PGPKeyMetadata) error {
	table, err := store.store.TableName("security_pgp_key_metadata")
	if err != nil {
		return err
	}
	publications, err := json.Marshal(metadata.KeyserversPublished)
	if err != nil {
		return err
	}
	return store.store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+table+" (id, fingerprint, created_at, expires_at, last_rotated_at, keyservers_published, revoked) VALUES (1, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET fingerprint = excluded.fingerprint, created_at = excluded.created_at, expires_at = excluded.expires_at, last_rotated_at = excluded.last_rotated_at, keyservers_published = excluded.keyservers_published, revoked = excluded.revoked", metadata.Fingerprint, metadata.CreatedAt.UTC().Format(time.RFC3339Nano), nullablePGPTime(metadata.ExpiresAt), nullablePGPTime(metadata.LastRotatedAt), string(publications), metadata.Revoked)
		return err
	})
}

func (store *pgpDatabaseStore) RotatePGPKey(ctx context.Context, metadata security.PGPKeyMetadata, reencrypt func([]byte) ([]byte, error)) error {
	if reencrypt == nil {
		return errors.New("PGP report re-encryption callback is unavailable")
	}
	reportsTable, err := store.store.TableName("security_reports")
	if err != nil {
		return err
	}
	metadataTable, err := store.store.TableName("security_pgp_key_metadata")
	if err != nil {
		return err
	}
	publications, err := json.Marshal(metadata.KeyserversPublished)
	if err != nil {
		return err
	}
	return store.store.WriteWithTimeout(ctx, 5*time.Minute, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT tracking_id, body_enc FROM "+reportsTable+" WHERE body_alg = ?", "pgp")
		if err != nil {
			return err
		}
		type encryptedReport struct {
			trackingID string
			body       []byte
		}
		reports := make([]encryptedReport, 0)
		for rows.Next() {
			var report encryptedReport
			if err := rows.Scan(&report.trackingID, &report.body); err != nil {
				_ = rows.Close()
				return err
			}
			reports = append(reports, report)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, report := range reports {
			body, err := reencrypt(report.body)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE "+reportsTable+" SET body_enc = ?, updated_at = CURRENT_TIMESTAMP WHERE tracking_id = ? AND body_alg = ?", body, report.trackingID, "pgp"); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO "+metadataTable+" (id, fingerprint, created_at, expires_at, last_rotated_at, keyservers_published, revoked) VALUES (1, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET fingerprint = excluded.fingerprint, created_at = excluded.created_at, expires_at = excluded.expires_at, last_rotated_at = excluded.last_rotated_at, keyservers_published = excluded.keyservers_published, revoked = excluded.revoked", metadata.Fingerprint, metadata.CreatedAt.UTC().Format(time.RFC3339Nano), nullablePGPTime(metadata.ExpiresAt), nullablePGPTime(metadata.LastRotatedAt), string(publications), metadata.Revoked)
		return err
	})
}

func (store *pgpDatabaseStore) RevokePGPKey(ctx context.Context, fingerprint string) error {
	table, err := store.store.TableName("security_pgp_key_metadata")
	if err != nil {
		return err
	}
	return store.store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "UPDATE "+table+" SET revoked = ? WHERE id = 1 AND fingerprint = ?", true, fingerprint)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return security.ErrPGPMetadataNotFound
		}
		return nil
	})
}

func (store *pgpDatabaseStore) RecordPublished(ctx context.Context, fingerprint, host string, publishedAt time.Time) error {
	metadata, err := store.GetPGPMetadata(ctx)
	if err != nil {
		return err
	}
	if metadata.Fingerprint != fingerprint || metadata.Revoked {
		return security.ErrPGPUnavailable
	}
	for index := range metadata.KeyserversPublished {
		if metadata.KeyserversPublished[index].Host == host {
			metadata.KeyserversPublished[index].PublishedAt = publishedAt.UTC()
			return store.PutPGPMetadata(ctx, *metadata)
		}
	}
	metadata.KeyserversPublished = append(metadata.KeyserversPublished, security.PGPKeyserverPublication{Host: host, PublishedAt: publishedAt.UTC()})
	return store.PutPGPMetadata(ctx, *metadata)
}

func nullablePGPTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parsePGPMetadataTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse PGP metadata timestamp: %w", err)
	}
	return parsed.UTC(), nil
}
