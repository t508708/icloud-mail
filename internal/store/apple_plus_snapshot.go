package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type ApplePlusSnapshot struct {
	AccountID     int64
	AppleID       string
	ProxyRevision int64
	NativeVersion string
	StoreVersion  string
	Generation    int64
	JSON          string
	ObservedAt    time.Time
}

func (s *Store) migratePlusSnapshots(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS apple_plus_snapshots (account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,apple_id TEXT NOT NULL,proxy_revision BIGINT NOT NULL,native_version TEXT NOT NULL,store_version TEXT NOT NULL,snapshot_json TEXT NOT NULL CHECK(length(snapshot_json)<4096),observed_at BIGINT NOT NULL,generation BIGINT NOT NULL DEFAULT 0)`); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE apple_plus_snapshots ADD COLUMN IF NOT EXISTS generation BIGINT NOT NULL DEFAULT 0`)
	return err
}

func (s *Store) GetApplePlusSnapshot(ctx context.Context, id int64) (ApplePlusSnapshot, error) {
	var row ApplePlusSnapshot
	var at int64
	err := s.queryRowContext(ctx, `SELECT account_id,apple_id,proxy_revision,native_version,store_version,snapshot_json,observed_at,generation FROM apple_plus_snapshots WHERE account_id=?`, id).Scan(&row.AccountID, &row.AppleID, &row.ProxyRevision, &row.NativeVersion, &row.StoreVersion, &row.JSON, &at, &row.Generation)
	if err == nil && row.JSON == "" {
		return ApplePlusSnapshot{}, ErrNotFound
	}
	row.ObservedAt = timeFromTimestamp(at)
	return row, err
}

func (s *Store) GetApplePlusSnapshotGeneration(ctx context.Context, id int64) (int64, error) {
	var generation int64
	err := s.queryRowContext(ctx, `SELECT generation FROM apple_plus_snapshots WHERE account_id=?`, id).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return generation, err
}

func (s *Store) SaveApplePlusSnapshot(ctx context.Context, row ApplePlusSnapshot, nativeCipher, storeCipher string) error {
	if len(row.JSON) >= 4096 || !json.Valid([]byte(row.JSON)) {
		return errors.New("invalid compact subscription snapshot")
	}
	return s.nativeWriteTx(ctx, row.AccountID, row.AppleID, &row.ProxyRevision, func(tx *sql.Tx) error {
		var generation int64
		err := s.txQueryRowContext(ctx, tx, `SELECT generation FROM apple_plus_snapshots WHERE account_id=?`, row.AccountID).Scan(&generation)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if generation != row.Generation {
			return ErrNativeAccountChanged
		}
		for _, check := range []struct{ query, want string }{{`SELECT session_ciphertext FROM apple_native_sessions WHERE account_id=?`, nativeCipher}, {`SELECT encrypted_payload FROM apple_store_sessions WHERE account_id=?`, storeCipher}} {
			var got string
			err := s.txQueryRowContext(ctx, tx, check.query, row.AccountID).Scan(&got)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if got != check.want {
				return ErrNativeAccountChanged
			}
		}
		result, err := s.txExecContext(ctx, tx, `INSERT INTO apple_plus_snapshots(account_id,apple_id,proxy_revision,native_version,store_version,snapshot_json,observed_at,generation) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(account_id) DO UPDATE SET apple_id=excluded.apple_id,proxy_revision=excluded.proxy_revision,native_version=excluded.native_version,store_version=excluded.store_version,snapshot_json=excluded.snapshot_json,observed_at=excluded.observed_at WHERE apple_plus_snapshots.generation=excluded.generation`, row.AccountID, row.AppleID, row.ProxyRevision, row.NativeVersion, row.StoreVersion, row.JSON, timestamp(row.ObservedAt), row.Generation)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrNativeAccountChanged
		}
		return nil
	})
}
