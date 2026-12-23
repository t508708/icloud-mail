package store

import (
	"context"
	"database/sql"
	"fmt"
)

// The additive tables use SQL types and partial indexes supported by both engines.
func (s *Store) migrateDeviceFirst(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range deviceFirstSchema {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("migrate device-first data: %w", err)
		}
	}
	if err := s.migrateFamilyMemberChallengePurpose(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateCapabilityStandby(ctx, tx); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `ALTER TABLE admins ADD COLUMN IF NOT EXISTS account_grants_configured BOOLEAN NOT NULL DEFAULT FALSE`)
	return err
}

var deviceFirstSchema = []string{
	`CREATE TABLE IF NOT EXISTS account_runtime_leases (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		owner_id TEXT NOT NULL DEFAULT '',
		owner_epoch BIGINT NOT NULL CHECK(owner_epoch > 0),
		lease_until BIGINT NOT NULL,
		draining BOOLEAN NOT NULL DEFAULT FALSE,
		closed_ack_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS account_runtime_leases_until_idx ON account_runtime_leases(lease_until)`,
	`CREATE TABLE IF NOT EXISTS account_jobs (
		id TEXT PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		job_type TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','running','completed','failed','cancelled')),
		dedupe_key TEXT NOT NULL DEFAULT '',
		priority INTEGER NOT NULL DEFAULT 0,
		egress_group TEXT NOT NULL DEFAULT '',
		owner_epoch BIGINT NOT NULL DEFAULT 0,
		locked_by TEXT NOT NULL DEFAULT '',
		locked_until BIGINT,
		attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts >= 0),
		max_attempts INTEGER NOT NULL DEFAULT 3 CHECK(max_attempts > 0),
		payload_json TEXT NOT NULL DEFAULT '{}',
		result_json TEXT NOT NULL DEFAULT '{}',
		last_error_code TEXT NOT NULL DEFAULT '',
		last_error_message TEXT NOT NULL DEFAULT '',
		next_run_at BIGINT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS account_jobs_dedupe_idx ON account_jobs(dedupe_key)
		WHERE dedupe_key <> '' AND status IN ('pending','running')`,
	`CREATE INDEX IF NOT EXISTS account_jobs_ready_idx ON account_jobs(next_run_at, id) WHERE status='pending'`,
	`CREATE INDEX IF NOT EXISTS account_jobs_due_active_idx ON account_jobs (next_run_at) WHERE status IN ('pending', 'running')`,
	`CREATE TABLE IF NOT EXISTS device_generations (
		id TEXT PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		generation_no INTEGER NOT NULL CHECK(generation_no > 0),
		profile_revision INTEGER NOT NULL CHECK(profile_revision > 0),
		status TEXT NOT NULL CHECK(status IN ('candidate','active','retired','recovery_required')),
		provider TEXT NOT NULL DEFAULT '',
		device_id_hash TEXT NOT NULL DEFAULT '',
		key_id TEXT NOT NULL DEFAULT '',
		profile_sha256 TEXT NOT NULL DEFAULT '',
		encrypted_bundle TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		activated_at BIGINT,
		updated_at BIGINT NOT NULL,
		UNIQUE(account_id, generation_no)
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS device_generations_active_idx ON device_generations(account_id) WHERE status = 'active'`,
	`CREATE TABLE IF NOT EXISTS capability_sessions (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		capability TEXT NOT NULL,
		status TEXT NOT NULL CHECK(status IN ('not_configured','ready','refreshing','backoff','action_required','revoked','standby')),
		session_revision BIGINT NOT NULL CHECK(session_revision >= 0),
		device_generation INTEGER NOT NULL CHECK(device_generation >= 0),
		last_success_at BIGINT,
		last_error_code TEXT NOT NULL DEFAULT '',
		last_error_message TEXT NOT NULL DEFAULT '',
		next_retry_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, capability)
	)`,
	`CREATE TABLE IF NOT EXISTS auth_challenges (
		challenge_id TEXT PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		purpose TEXT NOT NULL CHECK(purpose IN ('native_login','device_onboard','store_login','family_member_add','account_web','icloud_web','aps_approval','circle_pairing')),
		channel TEXT NOT NULL,
		status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','consumed','approved','denied','expired','failed')),
		session_revision BIGINT NOT NULL CHECK(session_revision >= 0),
		device_generation INTEGER NOT NULL CHECK(device_generation >= 0),
		owner_epoch BIGINT NOT NULL DEFAULT 0 CHECK(owner_epoch >= 0),
		initiator_admin_id BIGINT NOT NULL,
		resolver_admin_id BIGINT,
		summary_json TEXT NOT NULL DEFAULT '{}',
		expires_at BIGINT NOT NULL,
		created_at BIGINT NOT NULL,
		resolved_at BIGINT
	)`,
	`CREATE INDEX IF NOT EXISTS auth_challenges_pending_idx ON auth_challenges(status, account_id, purpose, expires_at)`,
	`CREATE INDEX IF NOT EXISTS auth_challenges_status_expiry_idx ON auth_challenges(status, expires_at)`,
	`CREATE INDEX IF NOT EXISTS auth_challenges_account_status_idx ON auth_challenges(account_id, status)`,
	`CREATE TABLE IF NOT EXISTS account_grants (
		account_id BIGINT NOT NULL CHECK(account_id >= 0),
		admin_id BIGINT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
		permissions_json TEXT NOT NULL,
		granted_by BIGINT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, admin_id)
	)`,
}
