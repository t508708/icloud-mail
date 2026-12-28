package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

func (s *Store) migrateAppleNative(ctx context.Context, tx *sql.Tx) error {
	const deviceIdentityIndex = `CREATE UNIQUE INDEX IF NOT EXISTS apple_native_devices_device_id_hash_uidx ON apple_native_devices (device_id_hash) WHERE device_id_hash <> ''`
	const deviceProviderDefault = `ALTER TABLE apple_native_devices ALTER COLUMN provider SET DEFAULT 'sidecar_adi'`
	statements := []string{
		`CREATE TABLE IF NOT EXISTS mail_setup_progress (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			state TEXT NOT NULL CHECK (state IN ('submitted','unconfirmed','ready','missing')),
			candidate_email TEXT NOT NULL,
			operation_id TEXT NOT NULL,
			updated_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, apple_id)
		)`,
		`CREATE TABLE IF NOT EXISTS mail_forward_intents (
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			target_email TEXT NOT NULL,
			forward_status TEXT NOT NULL,
			forward_id TEXT NOT NULL,
			updated_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, apple_id)
		)`,
		`CREATE TABLE IF NOT EXISTS apple_device_list_snapshots (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			devices_json TEXT NOT NULL DEFAULT '[]',
			current_device_visible BOOLEAN NOT NULL DEFAULT FALSE,
			devices_synced_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS hme_forwarding_snapshots (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			identity_digest TEXT NOT NULL,
			known BOOLEAN NOT NULL DEFAULT FALSE,
			complete BOOLEAN NOT NULL DEFAULT FALSE,
			source TEXT NOT NULL DEFAULT '',
			selected_forward_to TEXT NOT NULL DEFAULT '',
			forward_to_emails_json TEXT NOT NULL DEFAULT '[]',
			refreshed_at BIGINT NOT NULL DEFAULT 0,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apple_native_devices (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
				provider TEXT NOT NULL DEFAULT 'sidecar_adi',
			device_id_hash TEXT NOT NULL DEFAULT '',
			provisioned BOOLEAN NOT NULL DEFAULT FALSE,
			has_aps_credential BOOLEAN NOT NULL DEFAULT FALSE,
			device_ciphertext TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		deviceIdentityIndex,
		deviceProviderDefault,
		`CREATE TABLE IF NOT EXISTS apple_native_sessions (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			status TEXT NOT NULL,
			has_mme_token BOOLEAN NOT NULL DEFAULT FALSE,
			has_family_token BOOLEAN NOT NULL DEFAULT FALSE,
			delegate_profile TEXT NOT NULL DEFAULT 'iosbuddy',
			last_error_code TEXT NOT NULL DEFAULT '',
			session_ciphertext TEXT NOT NULL,
			authenticated_at BIGINT,
			last_validated_at BIGINT,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apple_family_snapshots (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			member BOOLEAN NOT NULL DEFAULT FALSE,
			organizer BOOLEAN NOT NULL DEFAULT FALSE,
			eligible BOOLEAN NOT NULL DEFAULT FALSE,
			eligibility_known BOOLEAN NOT NULL DEFAULT FALSE,
			members_count INTEGER NOT NULL DEFAULT 0,
			organizers_count INTEGER NOT NULL DEFAULT 0,
			self_count INTEGER NOT NULL DEFAULT 0,
			children_count INTEGER NOT NULL DEFAULT 0,
			invitations_count INTEGER NOT NULL DEFAULT 0,
			pending_count INTEGER NOT NULL DEFAULT 0,
			storage_known BOOLEAN NOT NULL DEFAULT FALSE,
			storage_participating BOOLEAN NOT NULL DEFAULT FALSE,
			storage_available BOOLEAN NOT NULL DEFAULT FALSE,
			storage_enabled BOOLEAN NOT NULL DEFAULT FALSE,
			storage_bytes BIGINT NOT NULL DEFAULT 0,
			storage_shared_service BOOLEAN NOT NULL DEFAULT FALSE,
			purchase_sharing_known BOOLEAN NOT NULL DEFAULT FALSE,
			purchase_sharing_enabled BOOLEAN NOT NULL DEFAULT FALSE,
			location_sharing_known BOOLEAN NOT NULL DEFAULT FALSE,
			location_sharing_enabled BOOLEAN NOT NULL DEFAULT FALSE,
			aps_token_used BOOLEAN NOT NULL DEFAULT FALSE,
			last_error_code TEXT NOT NULL DEFAULT '',
			checked_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS apple_native_sessions_status_idx ON apple_native_sessions(status, account_id)`,
		`CREATE TABLE IF NOT EXISTS apple_family_invitations (
			id TEXT PRIMARY KEY,
			owner_admin_id BIGINT NOT NULL,
			organizer_account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			target_account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			target_email_hash TEXT NOT NULL,
			encrypted_invite_code TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending','accepted','expired','failed')),
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL,
			consumed_at BIGINT
		)`,
		`CREATE INDEX IF NOT EXISTS apple_family_invites_organizer_idx ON apple_family_invitations(organizer_account_id, owner_admin_id)`,
		`CREATE INDEX IF NOT EXISTS apple_family_invites_target_idx ON apple_family_invitations(target_account_id, owner_admin_id)`,
		`CREATE INDEX IF NOT EXISTS apple_family_invites_expiry_idx ON apple_family_invitations(status, expires_at)`,
		`CREATE TABLE IF NOT EXISTS apple_aps_devices (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			enabled BOOLEAN NOT NULL DEFAULT FALSE,
			cert_subject TEXT NOT NULL DEFAULT '',
			cert_not_after BIGINT NOT NULL,
			push_token_fingerprint TEXT NOT NULL DEFAULT '',
			encrypted_payload TEXT NOT NULL,
			connection_state TEXT NOT NULL DEFAULT 'disconnected'
				CHECK (connection_state IN ('disconnected','connecting','connected','error')),
			last_connected_at BIGINT,
			last_error_message TEXT NOT NULL DEFAULT '',
			device_name TEXT NOT NULL DEFAULT '',
			device_registered BOOLEAN NOT NULL DEFAULT FALSE,
			last_registered_at BIGINT,
			rotation_reregister_pending BOOLEAN NOT NULL DEFAULT FALSE,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apple_store_sessions (
			account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			guid TEXT NOT NULL,
			store_front TEXT NOT NULL,
			pod TEXT NOT NULL,
			currency TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('not_configured','authenticated','expired','error')),
			encrypted_payload TEXT NOT NULL,
			store_framework_state_enc TEXT,
			last_error_code TEXT NOT NULL DEFAULT '',
			last_error_message TEXT NOT NULL DEFAULT '',
			updated_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apple_purchase_attempts (
			idempotency_key TEXT PRIMARY KEY,
			owner_admin_id BIGINT NOT NULL,
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			action TEXT NOT NULL CHECK (action IN ('subscribe','cancel_auto_renew','resume_auto_renew')),
			offer_name TEXT NOT NULL,
			currency TEXT NOT NULL,
			price_minor BIGINT NOT NULL,
			terms_version TEXT NOT NULL,
			state TEXT NOT NULL CHECK (state IN ('pending','completed','verification_pending','unknown','failed')),
			subscription_id TEXT NOT NULL DEFAULT '',
			quota_verified BOOLEAN NOT NULL DEFAULT FALSE,
			error_code TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			resolution_note TEXT NOT NULL DEFAULT '',
			resolved_by_admin_id BIGINT NOT NULL DEFAULT 0,
			resolved_at BIGINT,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS apple_purchase_unresolved_idx
			ON apple_purchase_attempts(account_id,apple_id) WHERE state IN ('pending','verification_pending')`,
		`CREATE INDEX IF NOT EXISTS apple_purchase_recent_idx
			ON apple_purchase_attempts(account_id,apple_id,owner_admin_id,created_at)`,
	}
	for _, stmt := range statements {
		if stmt == deviceIdentityIndex {
			if err := s.checkAppleNativeDeviceIdentityConflicts(ctx, tx); err != nil {
				return err
			}
		}
		if stmt == deviceProviderDefault {
			matched, err := s.pgColumnDefaultContains(ctx, tx, "apple_native_devices", "provider", "'sidecar_adi'")
			if err != nil {
				return fmt.Errorf("check apple_native_devices provider default: %w", err)
			}
			if matched {
				continue
			}
		}
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate native Apple data: %w", err)
		}
	}
	if err := s.ensureApplePurchaseResolution(ctx, tx); err != nil {
		return err
	}
	if err := s.ensureApplePurchaseResume(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateAppleStoreLedger(ctx, tx); err != nil {
		return err
	}
	if err := s.migratePlusSnapshots(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateFamilySnapshotMembers(ctx, tx); err != nil {
		return err
	}
	if err := s.ensureAppleStoreFrameworkStateColumn(ctx, tx); err != nil {
		return err
	}
	return s.ensureAppleAPSRegistrationColumns(ctx, tx)
}

func (s *Store) ensureAppleStoreFrameworkStateColumn(ctx context.Context, tx *sql.Tx) error {
	exists, err := s.pgColumnExists(ctx, tx, "apple_store_sessions", "store_framework_state_enc")
	if err != nil {
		return fmt.Errorf("check apple_store_sessions store_framework_state_enc: %w", err)
	}
	if exists {
		return nil
	}
	if _, err := s.txExecContext(ctx, tx, `ALTER TABLE apple_store_sessions ADD COLUMN IF NOT EXISTS store_framework_state_enc TEXT`); err != nil {
		return fmt.Errorf("migrate apple_store_sessions store_framework_state_enc: %w", err)
	}
	return nil
}

func (s *Store) migrateAppleStoreLedger(ctx context.Context, tx *sql.Tx) error {
	giftCardCodesSQL := "'" + strings.Join(appleGiftCardErrorCodes, "','") + "'"
	id := "BIGSERIAL PRIMARY KEY"
	statements := []string{
		`CREATE TABLE IF NOT EXISTS apple_gift_card_attempts (
			idempotency_key TEXT PRIMARY KEY NOT NULL,
			account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
			apple_id TEXT NOT NULL,
			account_email TEXT NOT NULL,
			owner_admin_id BIGINT NOT NULL CHECK (owner_admin_id > 0),
			proxy_revision BIGINT NOT NULL,
			code_hmac TEXT NOT NULL CHECK (length(code_hmac)=64 AND code_hmac=lower(code_hmac)),
			code_hint TEXT NOT NULL CHECK (length(code_hint)=8 AND substr(code_hint,1,4)='****'),
			state TEXT NOT NULL CHECK (state IN ('prepared','pending','completed','unknown','failed','rejected','confirmation_required')),
			error_code TEXT NOT NULL DEFAULT '' CHECK (error_code IN (` + giftCardCodesSQL + `)),
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL,
			consumed_at BIGINT,
			CHECK ((state='prepared') = (consumed_at IS NULL))
		)`,
		`CREATE INDEX IF NOT EXISTS apple_gift_card_owner_idx
			ON apple_gift_card_attempts(account_id,apple_id,owner_admin_id,created_at)`,
		// A consumed code stays reserved even after its account is removed.
		`CREATE TABLE IF NOT EXISTS apple_gift_card_claims (
			code_hmac TEXT PRIMARY KEY NOT NULL CHECK (length(code_hmac)=64 AND code_hmac=lower(code_hmac)),
			consumed_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apple_store_events (
			id ` + id + `,
			kind TEXT NOT NULL CHECK (kind IN ('purchase','gift_card')),
			idempotency_key TEXT NOT NULL,
			account_id BIGINT NOT NULL,
			owner_admin_id BIGINT NOT NULL,
			actor_admin_id BIGINT NOT NULL,
			event_type TEXT NOT NULL CHECK (event_type IN ('snapshot','reserve','finish','reconcile','resolve','prepare','consume')),
			previous_state TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL,
			error_code TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			CHECK (kind <> 'gift_card' OR (error_message='' AND error_code IN (` + giftCardCodesSQL + `)))
		)`,
		`CREATE INDEX IF NOT EXISTS apple_store_events_attempt_idx
			ON apple_store_events(kind,idempotency_key,account_id,id)`,
		`INSERT INTO apple_store_events
			(kind,idempotency_key,account_id,owner_admin_id,actor_admin_id,event_type,state,error_code,error_message,created_at)
			SELECT 'purchase',p.idempotency_key,p.account_id,p.owner_admin_id,
				CASE WHEN p.resolved_by_admin_id>0 THEN p.resolved_by_admin_id ELSE p.owner_admin_id END,
				'snapshot',p.state,p.error_code,p.error_message,p.updated_at
			FROM apple_purchase_attempts p WHERE NOT EXISTS (
				SELECT 1 FROM apple_store_events e WHERE e.kind='purchase'
				AND e.idempotency_key=p.idempotency_key AND e.account_id=p.account_id)`,
	}
	for _, stmt := range statements {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate Apple Store ledger: %w", err)
		}
	}
	triggerExists, err := s.pgTriggerExists(ctx, tx, "apple_store_events", "apple_store_events_immutable")
	if err != nil {
		return fmt.Errorf("check Apple Store ledger trigger: %w", err)
	}
	if !triggerExists {
		for _, stmt := range []string{
			`CREATE OR REPLACE FUNCTION apple_store_events_immutable() RETURNS trigger LANGUAGE plpgsql
				AS $$ BEGIN RAISE EXCEPTION 'Apple Store events are append-only'; END $$`,
			`DROP TRIGGER IF EXISTS apple_store_events_immutable ON apple_store_events`,
			`CREATE TRIGGER apple_store_events_immutable BEFORE UPDATE OR DELETE ON apple_store_events
				FOR EACH ROW EXECUTE FUNCTION apple_store_events_immutable()`,
		} {
			if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
				return fmt.Errorf("migrate Apple Store ledger: %w", err)
			}
		}
	}
	return nil
}

func (s *Store) checkAppleNativeDeviceIdentityConflicts(ctx context.Context, tx *sql.Tx) error {
	rows, err := s.txQueryContext(ctx, tx, `SELECT account_id FROM apple_native_devices
		WHERE device_id_hash <> '' AND device_id_hash IN (
			SELECT device_id_hash FROM apple_native_devices WHERE device_id_hash <> ''
			GROUP BY device_id_hash HAVING COUNT(*) > 1)
		ORDER BY account_id`)
	if err != nil {
		return fmt.Errorf("check native Apple device identity conflicts: %w", err)
	}
	defer rows.Close()
	var accountIDs []int64
	for rows.Next() {
		var accountID int64
		if err := rows.Scan(&accountID); err != nil {
			return fmt.Errorf("read native Apple device identity conflicts: %w", err)
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read native Apple device identity conflicts: %w", err)
	}
	if len(accountIDs) > 0 {
		return fmt.Errorf("native Apple device identity conflict: duplicate non-empty device_id_hash for account_id %v; existing rows unchanged", accountIDs)
	}
	return nil
}

func (s *Store) ensureApplePurchaseResume(ctx context.Context, tx *sql.Tx) error {
	matched, err := s.pgConstraintContainsAll(ctx, tx, "apple_purchase_attempts", "apple_purchase_attempts_action_check",
		"'subscribe'", "'cancel_auto_renew'", "'resume_auto_renew'")
	if err != nil {
		return err
	}
	if matched {
		return nil
	}
	for _, stmt := range []string{`ALTER TABLE apple_purchase_attempts DROP CONSTRAINT IF EXISTS apple_purchase_attempts_action_check`, `ALTER TABLE apple_purchase_attempts ADD CONSTRAINT apple_purchase_attempts_action_check CHECK (action IN ('subscribe','cancel_auto_renew','resume_auto_renew'))`} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ensureApplePurchaseResolution(ctx context.Context, tx *sql.Tx) error {
	cols := []struct {
		name string
		stmt string
	}{
		{"resolution_note", `ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolution_note TEXT NOT NULL DEFAULT ''`},
		{"resolved_by_admin_id", `ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolved_by_admin_id BIGINT NOT NULL DEFAULT 0`},
		{"resolved_at", `ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolved_at BIGINT`},
	}
	for _, col := range cols {
		exists, err := s.pgColumnExists(ctx, tx, "apple_purchase_attempts", col.name)
		if err != nil {
			return fmt.Errorf("check Apple purchase resolution column %s: %w", col.name, err)
		}
		if exists {
			continue
		}
		if _, err := s.txExecContext(ctx, tx, col.stmt); err != nil {
			return fmt.Errorf("migrate Apple purchase resolution: %w", err)
		}
	}
	stateMatched, err := s.pgConstraintContainsAll(ctx, tx, "apple_purchase_attempts", "apple_purchase_attempts_state_check",
		"'pending'", "'completed'", "'verification_pending'", "'unknown'", "'failed'")
	if err != nil {
		return fmt.Errorf("check Apple purchase state constraint: %w", err)
	}
	if !stateMatched {
		for _, stmt := range []string{
			`ALTER TABLE apple_purchase_attempts DROP CONSTRAINT IF EXISTS apple_purchase_attempts_state_check`,
			`ALTER TABLE apple_purchase_attempts ADD CONSTRAINT apple_purchase_attempts_state_check CHECK (state IN ('pending','completed','verification_pending','unknown','failed'))`,
		} {
			if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
				return fmt.Errorf("migrate Apple purchase resolution: %w", err)
			}
		}
	}
	unresolvedMatched, err := s.pgIndexContainsAll(ctx, tx, "apple_purchase_attempts", "apple_purchase_unresolved_idx",
		"'pending'", "'verification_pending'", "'unknown'")
	if err != nil {
		return fmt.Errorf("check Apple purchase unresolved index: %w", err)
	}
	if !unresolvedMatched {
		for _, stmt := range []string{
			`DROP INDEX IF EXISTS apple_purchase_unresolved_idx`,
			`CREATE UNIQUE INDEX apple_purchase_unresolved_idx ON apple_purchase_attempts(account_id,apple_id) WHERE state IN ('pending','verification_pending','unknown')`,
		} {
			if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
				return fmt.Errorf("migrate Apple purchase indexes: %w", err)
			}
		}
	}
	recentExists, err := s.pgIndexExists(ctx, tx, "apple_purchase_attempts", "apple_purchase_recent_idx")
	if err != nil {
		return fmt.Errorf("check Apple purchase recent index: %w", err)
	}
	if !recentExists {
		if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS apple_purchase_recent_idx ON apple_purchase_attempts(account_id,apple_id,owner_admin_id,created_at)`); err != nil {
			return fmt.Errorf("migrate Apple purchase indexes: %w", err)
		}
	}
	return nil
}

func (s *Store) ensureAppleAPSRegistrationColumns(ctx context.Context, tx *sql.Tx) error {
	cols := []struct {
		name string
		def  string
	}{
		{"device_name", "TEXT NOT NULL DEFAULT ''"},
		{"device_registered", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"last_registered_at", "BIGINT"},
		{"rotation_reregister_pending", "BOOLEAN NOT NULL DEFAULT FALSE"},
	}
	for _, col := range cols {
		exists, err := s.pgColumnExists(ctx, tx, "apple_aps_devices", col.name)
		if err != nil {
			return fmt.Errorf("check apple_aps_devices column %s: %w", col.name, err)
		}
		if exists {
			continue
		}
		if _, err := s.txExecContext(ctx, tx, "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS "+col.name+" "+col.def); err != nil {
			return fmt.Errorf("migrate apple_aps_devices column %s: %w", col.name, err)
		}
	}
	return nil
}
