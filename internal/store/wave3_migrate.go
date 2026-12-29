package store

import (
	"context"
	"database/sql"
	"fmt"
)

func (s *Store) migrateWave3(ctx context.Context, tx *sql.Tx) error {
	for _, col := range []struct{ table, name, definition string }{
		{"admins", "role_template", "TEXT NOT NULL DEFAULT 'super_admin'"},
		{"admins", "disabled", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"admins", "pool_client_id", "TEXT NOT NULL DEFAULT ''"},
		{"apple_creation_cooldowns", "throttle_count", "BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_cooldowns", "last_throttled_at", "BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_cooldowns", "last_observed_at", "BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_channel_cooldowns", "throttle_count", "BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_channel_cooldowns", "last_throttled_at", "BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_channel_cooldowns", "last_observed_at", "BIGINT NOT NULL DEFAULT 0"},
	} {
		has, err := s.hasSourceColumnTx(ctx, tx, col.table, col.name)
		if err != nil {
			return err
		}
		if !has {
			if _, err = s.txExecContext(ctx, tx, "ALTER TABLE "+col.table+" ADD COLUMN "+col.name+" "+col.definition); err != nil {
				return err
			}
		}
	}
	pk := "BIGSERIAL PRIMARY KEY"
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS batch_jobs (id ` + pk + `, kind TEXT NOT NULL, status TEXT NOT NULL, created_by_admin_id BIGINT NOT NULL, created_by_username TEXT NOT NULL, idempotency_key TEXT NOT NULL DEFAULT '',
		payload_fingerprint TEXT NOT NULL, options_json TEXT NOT NULL DEFAULT '{}', shard_size INTEGER NOT NULL, shard_cursor INTEGER NOT NULL DEFAULT 0, total_items INTEGER NOT NULL, completed_items INTEGER NOT NULL DEFAULT 0,
		succeeded_items INTEGER NOT NULL DEFAULT 0, failed_items INTEGER NOT NULL DEFAULT 0, dead_letter_items INTEGER NOT NULL DEFAULT 0,
		skipped_items INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL, last_error TEXT NOT NULL DEFAULT '', created_at BIGINT NOT NULL, started_at BIGINT NOT NULL DEFAULT 0, updated_at BIGINT NOT NULL, finished_at BIGINT NOT NULL DEFAULT 0)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS batch_jobs_idempotency ON batch_jobs(created_by_admin_id,idempotency_key) WHERE idempotency_key<>''`,
		`CREATE TABLE IF NOT EXISTS batch_job_items (id ` + pk + `, job_id BIGINT NOT NULL REFERENCES batch_jobs(id) ON DELETE CASCADE, seq INTEGER NOT NULL, account_id BIGINT NOT NULL, target_id BIGINT NOT NULL DEFAULT 0, target_label TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL DEFAULT '{}', status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, max_attempts INTEGER NOT NULL,
		next_retry_at BIGINT NOT NULL DEFAULT 0, result_summary TEXT NOT NULL DEFAULT '', error_code TEXT NOT NULL DEFAULT '', error_message TEXT NOT NULL DEFAULT '', updated_at BIGINT NOT NULL, UNIQUE(job_id,seq))`,
		`CREATE INDEX IF NOT EXISTS batch_job_items_due ON batch_job_items(status,next_retry_at,job_id,seq)`,
		`ALTER TABLE batch_job_items ADD COLUMN IF NOT EXISTS locked_until TIMESTAMPTZ`,
		`CREATE INDEX IF NOT EXISTS batch_running_account ON batch_job_items(account_id) WHERE status='running'`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return fmt.Errorf("migrate batch jobs: %w", err)
		}
	}
	return nil
}
