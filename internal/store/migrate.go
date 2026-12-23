package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Keep the durable schema version at v8 for compatibility with deployments
// that already recorded v8. Mail groups are additive and are converged in
// place below, so upgrading does not force an unnecessary version boundary.
const schemaVersion = 8

// Migrate applies schema changes transactionally. Repeated calls are safe.
func (s *Store) Migrate(ctx context.Context) error {
	return s.migratePostgres(ctx)
}

func (s *Store) migratePostgres(ctx context.Context) error {
	return s.withPostgresMigrationSession(ctx, func(conn *sql.Conn) error {
		return s.migratePostgresOnConn(ctx, conn)
	})
}

func (s *Store) migratePostgresOnConn(ctx context.Context, conn *sql.Conn) error {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin postgres migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := s.txExecContext(ctx, tx, `SET LOCAL lock_timeout = '5s'`); err != nil {
		return fmt.Errorf("set postgres migration lock timeout: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(69636767, hashtext(COALESCE(current_schema(), 'public')))`); err != nil {
		return fmt.Errorf("lock postgres migrations: %w", err)
	}
	for _, statement := range postgresMigrationBootstrap {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("bootstrap postgres migrations: %w", err)
		}
	}

	var current int
	if err := s.txQueryRowContext(ctx, tx,
		`SELECT version FROM schema_migrations WHERE id = 1 FOR UPDATE`,
	).Scan(&current); err != nil {
		return fmt.Errorf("read postgres schema version: %w", err)
	}
	if current > schemaVersion {
		return fmt.Errorf("database schema version %d is newer than supported version %d", current, schemaVersion)
	}

	var statements []string
	var migrationName string
	switch current {
	case 0:
		statements = append([]string{}, postgresSchemaV8WithMailGroups...)
		migrationName = "postgres schema v8"
	case 3:
		statements = append([]string{}, postgresMigrateV3ToV4...)
		statements = append(statements, postgresMigrateV4ToV5...)
		statements = append(statements, postgresMigrateV5ToV6...)
		statements = append(statements, postgresMigrateV6ToV7...)
		statements = append(statements, postgresMigrateV7ToV8...)
		statements = append(statements, postgresMailGroupSchema...)
		migrationName = "postgres migration v3 to v8"
	case 4:
		statements = append([]string{}, postgresMigrateV4ToV5...)
		statements = append(statements, postgresMigrateV5ToV6...)
		statements = append(statements, postgresMigrateV6ToV7...)
		statements = append(statements, postgresMigrateV7ToV8...)
		statements = append(statements, postgresMailGroupSchema...)
		migrationName = "postgres migration v4 to v8"
	case 5:
		statements = append([]string{}, postgresV5CompatibilityMigration...)
		statements = append(statements, postgresMigrateV6ToV7...)
		statements = append(statements, postgresMigrateV7ToV8...)
		statements = append(statements, postgresMailGroupSchema...)
		migrationName = "postgres migration v5 to v8"
	case 6:
		for _, statement := range postgresLegacyCompatibilityRepair {
			if _, err := s.txExecContext(ctx, tx, statement); err != nil {
				return fmt.Errorf("repair PostgreSQL legacy compatibility schema: %w", err)
			}
		}
		statements = append([]string{}, postgresMigrateV6ToV7...)
		statements = append(statements, postgresMigrateV7ToV8...)
		statements = append(statements, postgresMailGroupSchema...)
		migrationName = "postgres migration v6 to v8"
	case 7:
		statements = append([]string{}, postgresMigrateV7ToV8...)
		statements = append(statements, postgresMailGroupSchema...)
		migrationName = "postgres migration v7 to v8"
	case schemaVersion:
		migrationName = "postgres schema v8 convergence"
	default:
		return fmt.Errorf("postgres schema version %d has no migration path to version %d", current, schemaVersion)
	}

	for _, statement := range statements {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("apply %s: %w", migrationName, err)
		}
	}
	if current != schemaVersion {
		if _, err := s.txExecContext(ctx, tx,
			`UPDATE schema_migrations SET version = ?, updated_at = ? WHERE id = 1`,
			schemaVersion, timestamp(s.now()),
		); err != nil {
			return fmt.Errorf("set postgres schema version: %w", err)
		}
	}
	for _, statement := range postgresAliasCredentialModeConvergence {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("converge postgres alias credential schema: %w", err)
		}
	}
	if err := s.convergePostgresMailGroupSchema(ctx, tx); err != nil {
		return fmt.Errorf("converge postgres mail group schema: %w", err)
	}
	for _, statement := range postgresSchemaConvergence {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return fmt.Errorf("converge postgres schema: %w", err)
		}
	}
	if err := s.migrateSchemaRevisions(ctx, tx); err != nil {
		return err
	}
	if err := s.migrateAppleAppPasswords(ctx, tx); err != nil {
		return fmt.Errorf("migrate apple app passwords: %w", err)
	}
	if current == 0 {
		for _, index := range additiveQueryIndexes {
			if _, err := s.txExecContext(ctx, tx, "CREATE INDEX IF NOT EXISTS "+index.name+" "+index.definition); err != nil {
				return fmt.Errorf("bootstrap query index %s: %w", index.name, err)
			}
		}
	}
	if err := s.migrateMailboxEpochTriggers(ctx, tx); err != nil {
		return fmt.Errorf("migrate mailbox epoch triggers: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit postgres migration: %w", err)
	}
	return s.finishSchemaRevisions(ctx, conn)
}

func (s *Store) migrateMailboxEpochTriggers(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `
DO $icloud_epoch$
DECLARE
	schema_name text := current_schema();
	tbl text;
BEGIN
	IF to_regproc(format('%I.icloud_notify_mailbox_epoch', schema_name)) IS NULL THEN
		CREATE OR REPLACE FUNCTION icloud_notify_mailbox_epoch() RETURNS trigger LANGUAGE plpgsql AS $fn$
		BEGIN
			PERFORM pg_notify('icloud_mailbox_epoch', TG_TABLE_SCHEMA);
			RETURN NULL;
		END;
		$fn$;
	END IF;

	FOREACH tbl IN ARRAY ARRAY[
		'accounts',
		'aliases',
		'account_mailbox_settings',
		'account_mail_transports',
		'account_proxy_configs',
		'hme_forwarding_snapshots',
		'mail_groups',
		'latest_messages',
		'alias_messages',
		'archived_messages',
		'alias_receive_revisions'
	] LOOP
		IF to_regclass(format('%I.%I', schema_name, tbl)) IS NOT NULL AND NOT EXISTS (
			SELECT 1
			FROM pg_trigger t
			JOIN pg_class c ON c.oid = t.tgrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = schema_name
			  AND c.relname = tbl
			  AND t.tgname = 'icloud_mailbox_epoch_trg'
			  AND NOT t.tgisinternal
		) THEN
			EXECUTE format(
				'CREATE TRIGGER icloud_mailbox_epoch_trg AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON %I.%I FOR EACH STATEMENT EXECUTE FUNCTION icloud_notify_mailbox_epoch()',
				schema_name, tbl
			);
		END IF;
	END LOOP;
END
$icloud_epoch$;`)
	return err
}

// Progress snapshots are additive v8 schema convergence in PostgreSQL.
// BIGINT uses the store's existing Unix-nanosecond timestamp encoding. There
// are deliberately no credentials or foreign keys to aliases: deleted alias
// IDs and their confirmed results must survive for administrator inspection.
const createAliasDeletionJobsTable = `CREATE TABLE IF NOT EXISTS alias_deletion_jobs (
		id TEXT NOT NULL CHECK(length(trim(id)) BETWEEN 1 AND 128),
		admin_id BIGINT NOT NULL REFERENCES admins(id) ON DELETE CASCADE CHECK(admin_id > 0),
		request_id TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL CHECK(status IN ('queued', 'running', 'completed', 'interrupted')),
		items_json TEXT NOT NULL DEFAULT '[]',
		created_at BIGINT NOT NULL,
		started_at BIGINT NOT NULL DEFAULT 0,
		updated_at BIGINT NOT NULL,
		PRIMARY KEY(admin_id, id)
	)`

const alterAliasDeletionJobsAddStartedAt = `ALTER TABLE alias_deletion_jobs
		ADD COLUMN IF NOT EXISTS started_at BIGINT NOT NULL DEFAULT 0`

const createAliasDeletionJobsLatestIndex = `CREATE INDEX IF NOT EXISTS alias_deletion_jobs_admin_created_idx
		ON alias_deletion_jobs(admin_id, created_at DESC, id DESC)`

const createAliasDeletionJobsActiveIndex = `CREATE UNIQUE INDEX IF NOT EXISTS alias_deletion_jobs_active_admin_idx
		ON alias_deletion_jobs(admin_id) WHERE status IN ('queued', 'running')`

type mailGroupNameKeyMigrationRow struct {
	id      int64
	name    string
	nameKey sql.NullString
}

// convergeMailGroupNameKeys uses the same normalization as new writes. Detect collisions
// before mutating anything to return an actionable migration error.
func (s *Store) convergeMailGroupNameKeys(ctx context.Context, tx *sql.Tx) error {
	rows, err := s.txQueryContext(ctx, tx,
		`SELECT id, name, name_key FROM mail_groups ORDER BY id`)
	if err != nil {
		return fmt.Errorf("read mail groups for name key migration: %w", err)
	}
	groups := make([]mailGroupNameKeyMigrationRow, 0)
	for rows.Next() {
		var group mailGroupNameKeyMigrationRow
		if err := rows.Scan(&group.id, &group.name, &group.nameKey); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan mail group for name key migration: %w", err)
		}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate mail groups for name key migration: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close mail group name key migration rows: %w", err)
	}

	seen := make(map[string]mailGroupNameKeyMigrationRow, len(groups))
	changed := false
	for index := range groups {
		key := mailGroupNameKey(groups[index].name)
		if previous, exists := seen[key]; exists {
			return fmt.Errorf(
				"mail group name normalization conflict: %q (id %d) and %q (id %d) resolve to the same name key; rename one group before retrying migration",
				previous.name, previous.id, groups[index].name, groups[index].id,
			)
		}
		seen[key] = groups[index]
		if !groups[index].nameKey.Valid || groups[index].nameKey.String != key {
			changed = true
		}
		groups[index].nameKey = sql.NullString{String: key, Valid: true}
	}

	if changed {
		// A partially applied earlier migration may already have this index and
		// stale keys. Rebuilding it inside the transaction avoids update-order
		// conflicts while preserving atomicity on failure.
		if _, err := s.txExecContext(ctx, tx,
			`DROP INDEX IF EXISTS mail_groups_name_key_uidx`); err != nil {
			return fmt.Errorf("drop stale mail group name key index: %w", err)
		}
		for _, group := range groups {
			if _, err := s.txExecContext(ctx, tx,
				`UPDATE mail_groups SET name_key = ? WHERE id = ?`, group.nameKey.String, group.id); err != nil {
				return fmt.Errorf("backfill mail group %d name key: %w", group.id, err)
			}
		}
	}
	if _, err := s.txExecContext(ctx, tx,
		`CREATE UNIQUE INDEX IF NOT EXISTS mail_groups_name_key_uidx ON mail_groups(name_key)`); err != nil {
		return fmt.Errorf("create mail group name key unique index: %w", err)
	}
	return nil
}

func (s *Store) convergePostgresMailGroupSchema(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range postgresMailGroupSchema {
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return err
		}
	}
	if err := s.convergeMailGroupNameKeys(ctx, tx); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx,
		`ALTER TABLE mail_groups ALTER COLUMN name_key SET NOT NULL`); err != nil {
		return fmt.Errorf("enforce non-null mail group name keys: %w", err)
	}
	return nil
}

var postgresAliasCredentialModeConvergence = []string{
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS api_key_prefix TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS credential_ciphertext TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS imap_password_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS oauth_client_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS refresh_token_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS credential_version BIGINT NOT NULL DEFAULT 0`,
	`DO $migration$
	DECLARE
		credential_mode_missing BOOLEAN;
	BEGIN
		SELECT NOT EXISTS(
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = current_schema()
			  AND table_name = 'aliases'
			  AND column_name = 'credential_mode'
		) INTO credential_mode_missing;
		IF credential_mode_missing THEN
			ALTER TABLE aliases ADD COLUMN credential_mode TEXT NOT NULL DEFAULT 'legacy'
				CHECK(credential_mode IN ('legacy', 'v2'));
			UPDATE aliases
			SET credential_mode = 'v2'
			WHERE credential_version > 0
			  AND length(trim(credential_ciphertext)) > 0
			  AND octet_length(api_key_hash) = 32
			  AND octet_length(imap_password_hash) = 32
			  AND length(trim(oauth_client_id)) > 0
			  AND octet_length(refresh_token_hash) = 32;
		END IF;
	END;
	$migration$`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS mailbox_uid_validity BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_validity BETWEEN 1 AND 4294967295)`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS mailbox_uid_next BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_next BETWEEN 1 AND 4294967295)`,
}

var postgresMigrationBootstrap = []string{
	`CREATE EXTENSION IF NOT EXISTS citext`,
	`CREATE TABLE IF NOT EXISTS schema_migrations (
		id SMALLINT PRIMARY KEY CHECK(id = 1),
		version INTEGER NOT NULL CHECK(version >= 0),
		updated_at BIGINT NOT NULL
	)`,
	`INSERT INTO schema_migrations(id, version, updated_at)
	 VALUES(1, 0, 0)
	 ON CONFLICT(id) DO NOTHING`,
	`CREATE TABLE IF NOT EXISTS app_metadata (
		name TEXT PRIMARY KEY CHECK(length(trim(name)) > 0),
		value BYTEA NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
}

var postgresSchemaV4 = []string{
	`CREATE TABLE admins (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		username CITEXT NOT NULL UNIQUE,
		password_hash TEXT NOT NULL,
		password_version BIGINT NOT NULL DEFAULT 1 CHECK(password_version >= 1),
		created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE admin_sessions (
		token_hash BYTEA PRIMARY KEY,
		admin_id BIGINT NOT NULL REFERENCES admins(id) ON DELETE CASCADE,
		password_version BIGINT NOT NULL CHECK(password_version >= 1),
		csrf TEXT NOT NULL,
		expires_at BIGINT NOT NULL,
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX admin_sessions_expires_at_idx ON admin_sessions(expires_at)`,
	`CREATE INDEX admin_sessions_admin_id_idx ON admin_sessions(admin_id)`,
	`CREATE TABLE accounts (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		name TEXT NOT NULL,
		email CITEXT NOT NULL UNIQUE,
		imap_host TEXT NOT NULL,
		imap_port INTEGER NOT NULL CHECK(imap_port BETWEEN 1 AND 65535),
		imap_username TEXT NOT NULL,
		password_ciphertext TEXT NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		last_sync_status TEXT NOT NULL DEFAULT 'pending',
		last_sync_error TEXT NOT NULL DEFAULT '',
		last_synced_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX accounts_enabled_email_idx ON accounts(email, id) WHERE enabled`,
	`CREATE TABLE aliases (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		address CITEXT NOT NULL UNIQUE,
		label TEXT NOT NULL DEFAULT '',
		api_key_hash BYTEA NOT NULL UNIQUE CHECK(octet_length(api_key_hash) > 0),
		api_key_prefix TEXT NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		last_sync_status TEXT NOT NULL DEFAULT 'pending',
		last_sync_error TEXT NOT NULL DEFAULT '',
		last_synced_at BIGINT,
		last_accessed_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX aliases_account_id_idx ON aliases(account_id)`,
	`CREATE INDEX aliases_account_address_idx ON aliases(account_id, address, id)`,
	`CREATE INDEX aliases_enabled_account_address_idx ON aliases(account_id, address, id) WHERE enabled`,
	`CREATE TABLE latest_messages (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		message_id TEXT NOT NULL DEFAULT '',
		internal_date BIGINT NOT NULL,
		header_date BIGINT,
		from_json TEXT NOT NULL DEFAULT '[]',
		to_json TEXT NOT NULL DEFAULT '[]',
		cc_json TEXT NOT NULL DEFAULT '[]',
		subject TEXT NOT NULL DEFAULT '',
		text_body TEXT NOT NULL DEFAULT '',
		html_body TEXT NOT NULL DEFAULT '',
		attachments_json TEXT NOT NULL DEFAULT '[]',
		body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
		synced_at BIGINT NOT NULL
	)`,
	`CREATE TABLE audit_logs (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		admin_id BIGINT REFERENCES admins(id) ON DELETE SET NULL,
		username TEXT NOT NULL DEFAULT '',
		action TEXT NOT NULL,
		resource_type TEXT NOT NULL DEFAULT '',
		resource_id TEXT NOT NULL DEFAULT '',
		result TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		request_id TEXT NOT NULL DEFAULT '',
		detail TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL
	)`,
	`CREATE INDEX audit_logs_created_at_idx ON audit_logs(created_at DESC, id DESC)`,
	`CREATE INDEX audit_logs_admin_id_idx ON audit_logs(admin_id)`,
	`CREATE TABLE apple_web_sessions (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		session_ciphertext TEXT NOT NULL CHECK(length(trim(session_ciphertext)) > 0),
		apple_id TEXT NOT NULL CHECK(length(trim(apple_id)) > 0),
		region TEXT NOT NULL DEFAULT '',
		authenticated BOOLEAN NOT NULL DEFAULT FALSE,
		last_validated_at BIGINT,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE imap_sync_states (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		last_uid BIGINT NOT NULL DEFAULT 0 CHECK(last_uid BETWEEN 0 AND 4294967295),
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE data_migrations (
		name TEXT PRIMARY KEY,
		applied_at BIGINT NOT NULL
	)`,
}

var postgresMigrateV4ToV5 = []string{
	`CREATE TABLE alias_creation_schedules (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		enabled BOOLEAN NOT NULL DEFAULT FALSE,
		planned_at_json TEXT NOT NULL DEFAULT '[]',
		next_run_at BIGINT,
		last_attempted_at BIGINT,
		last_created_at BIGINT,
		last_alias_address TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX alias_creation_schedules_due_idx
		ON alias_creation_schedules(enabled, next_run_at, account_id)`,
	`CREATE TABLE pending_alias_api_keys (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		api_key_ciphertext TEXT NOT NULL CHECK(length(trim(api_key_ciphertext)) > 0),
		created_at BIGINT NOT NULL
	)`,
}

var postgresSchemaV5 = append(append([]string{}, postgresSchemaV4...), postgresMigrateV4ToV5...)

var postgresMigrateV5ToV6 = []string{
	`CREATE TABLE consumed_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, uid_validity, uid)
	)`,
	`CREATE TABLE imap_seen_tasks (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, uid_validity, uid)
	)`,
	`CREATE INDEX imap_seen_tasks_account_created_idx
		ON imap_seen_tasks(account_id, created_at, uid_validity, uid)`,
}

var postgresLegacyCompatibilityRepair = []string{
	`CREATE TABLE IF NOT EXISTS latest_messages (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		message_id TEXT NOT NULL DEFAULT '',
		internal_date BIGINT NOT NULL,
		header_date BIGINT,
		from_json TEXT NOT NULL DEFAULT '[]',
		to_json TEXT NOT NULL DEFAULT '[]',
		cc_json TEXT NOT NULL DEFAULT '[]',
		subject TEXT NOT NULL DEFAULT '',
		text_body TEXT NOT NULL DEFAULT '',
		html_body TEXT NOT NULL DEFAULT '',
		attachments_json TEXT NOT NULL DEFAULT '[]',
		body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
		synced_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS pending_alias_api_keys (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		api_key_ciphertext TEXT NOT NULL CHECK(length(trim(api_key_ciphertext)) > 0),
		created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS consumed_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, uid_validity, uid)
	)`,
	`CREATE TABLE IF NOT EXISTS imap_seen_tasks (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, uid_validity, uid)
	)`,
	`CREATE INDEX IF NOT EXISTS imap_seen_tasks_account_created_idx
		ON imap_seen_tasks(account_id, created_at, uid_validity, uid)`,
}

var postgresSchemaV6 = append(append([]string{}, postgresSchemaV5...), postgresMigrateV5ToV6...)

var postgresMigrateV6ToV7 = []string{
	`ALTER TABLE aliases ADD COLUMN credential_ciphertext TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN imap_password_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`,
	`ALTER TABLE aliases ADD COLUMN oauth_client_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN refresh_token_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`,
	`ALTER TABLE aliases ADD COLUMN credential_version BIGINT NOT NULL DEFAULT 0`,
	`ALTER TABLE aliases ADD COLUMN credential_mode TEXT NOT NULL DEFAULT 'legacy'
		CHECK(credential_mode IN ('legacy', 'v2'))`,
	`ALTER TABLE aliases ADD COLUMN mailbox_uid_validity BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_validity BETWEEN 1 AND 4294967295)`,
	`ALTER TABLE aliases ADD COLUMN mailbox_uid_next BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_next BETWEEN 1 AND 4294967295)`,
	`CREATE UNIQUE INDEX aliases_oauth_client_id_idx
		ON aliases(oauth_client_id) WHERE oauth_client_id <> ''`,
	`CREATE INDEX aliases_imap_password_hash_idx ON aliases(imap_password_hash)`,
	`CREATE TABLE archived_messages (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		upstream_uid BIGINT NOT NULL CHECK(upstream_uid BETWEEN 1 AND 4294967295),
		message_id TEXT NOT NULL DEFAULT '',
		internal_date BIGINT NOT NULL,
		header_date BIGINT,
		from_json TEXT NOT NULL DEFAULT '[]',
		to_json TEXT NOT NULL DEFAULT '[]',
		cc_json TEXT NOT NULL DEFAULT '[]',
		subject TEXT NOT NULL DEFAULT '',
		content_path TEXT NOT NULL DEFAULT '',
		content_bytes BIGINT NOT NULL DEFAULT 0 CHECK(content_bytes >= 0),
		content_sha256 TEXT NOT NULL DEFAULT '',
		content_state TEXT NOT NULL DEFAULT 'metadata_only',
		body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
		synced_at BIGINT NOT NULL,
		created_at BIGINT NOT NULL,
		UNIQUE(account_id, uid_validity, upstream_uid)
	)`,
	`CREATE INDEX archived_messages_retention_idx
		ON archived_messages(content_state, internal_date, id)`,
	`CREATE TABLE alias_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		message_id BIGINT NOT NULL REFERENCES archived_messages(id) ON DELETE CASCADE,
		mailbox_uid BIGINT NOT NULL CHECK(mailbox_uid BETWEEN 1 AND 4294967295),
		otp TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, message_id),
		UNIQUE(alias_id, mailbox_uid)
	)`,
	`CREATE INDEX alias_messages_alias_uid_idx
		ON alias_messages(alias_id, mailbox_uid DESC)`,
	`CREATE INDEX alias_messages_alias_otp_idx
		ON alias_messages(alias_id, created_at DESC, message_id DESC) WHERE otp <> ''`,
	`INSERT INTO archived_messages(
		account_id, uid_validity, upstream_uid, message_id, internal_date, header_date,
		from_json, to_json, cc_json, subject, content_path, content_bytes,
		content_sha256, content_state, body_truncated, synced_at, created_at
	)
	SELECT DISTINCT ON (al.account_id, lm.uid_validity, lm.uid)
		al.account_id, lm.uid_validity, lm.uid, lm.message_id, lm.internal_date,
		lm.header_date, lm.from_json, lm.to_json, lm.cc_json, lm.subject,
		'', 0, '', 'metadata_only', FALSE, lm.synced_at, lm.synced_at
	FROM latest_messages lm
	JOIN aliases al ON al.id = lm.alias_id
	ORDER BY al.account_id, lm.uid_validity, lm.uid, lm.alias_id
	ON CONFLICT(account_id, uid_validity, upstream_uid) DO NOTHING`,
	`INSERT INTO alias_messages(alias_id, message_id, mailbox_uid, otp, created_at)
	SELECT lm.alias_id, archived.id, 1, '', lm.internal_date
	FROM latest_messages lm
	JOIN aliases al ON al.id = lm.alias_id
	JOIN archived_messages archived
	  ON archived.account_id = al.account_id
	 AND archived.uid_validity = lm.uid_validity
	 AND archived.upstream_uid = lm.uid
	ON CONFLICT(alias_id, message_id) DO NOTHING`,
	`UPDATE aliases SET mailbox_uid_next = 2
		WHERE id IN (SELECT alias_id FROM alias_messages)`,
}

var postgresSchemaV7 = append(append([]string{}, postgresSchemaV6...), postgresMigrateV6ToV7...)

var postgresMigrateV7ToV8 = []string{
	`CREATE TABLE IF NOT EXISTS account_mailbox_settings (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		mailbox_type TEXT NOT NULL DEFAULT 'icloud'
			CHECK(mailbox_type IN ('icloud', 'custom')),
		email_suffix TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS account_mailbox_settings_type_idx
		ON account_mailbox_settings(mailbox_type, account_id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS account_mailbox_settings_custom_suffix_idx
		ON account_mailbox_settings(LOWER(email_suffix))
		WHERE mailbox_type = 'custom'`,
}

var postgresSchemaV8 = append(append([]string{}, postgresSchemaV7...), postgresMigrateV7ToV8...)

var postgresMailGroupSchema = []string{
	`CREATE TABLE IF NOT EXISTS mail_groups (
		id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
		name TEXT NOT NULL,
		name_key TEXT NOT NULL,
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`ALTER TABLE mail_groups ADD COLUMN IF NOT EXISTS name_key TEXT`,
	// Older builds used a CITEXT UNIQUE column. Its generated constraint would
	// otherwise retain PostgreSQL/locale-specific comparison semantics.
	`ALTER TABLE mail_groups DROP CONSTRAINT IF EXISTS mail_groups_name_key`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS group_id BIGINT REFERENCES mail_groups(id) ON DELETE SET NULL`,
	`CREATE INDEX IF NOT EXISTS aliases_group_id_idx ON aliases(group_id, address, id)`,
}

var postgresSchemaV8WithMailGroups = append(append([]string{}, postgresSchemaV8...), postgresMailGroupSchema...)

// Version 5 was released with two distinct feature-table layouts. These
// idempotent statements preserve either layout while filling its missing half.
var postgresV5CompatibilityMigration = []string{
	`DO $migration$
	DECLARE
		automatic_alias_table_count INTEGER :=
			(CASE WHEN pg_catalog.to_regclass('alias_creation_schedules') IS NULL THEN 0 ELSE 1 END) +
			(CASE WHEN pg_catalog.to_regclass('pending_alias_api_keys') IS NULL THEN 0 ELSE 1 END);
		seen_table_count INTEGER :=
			(CASE WHEN pg_catalog.to_regclass('consumed_messages') IS NULL THEN 0 ELSE 1 END) +
			(CASE WHEN pg_catalog.to_regclass('imap_seen_tasks') IS NULL THEN 0 ELSE 1 END);
	BEGIN
		IF automatic_alias_table_count NOT IN (0, 2) THEN
			RAISE EXCEPTION 'PostgreSQL schema v5 has incomplete automatic alias table group (% of 2 tables)',
				automatic_alias_table_count;
		END IF;
		IF seen_table_count NOT IN (0, 2) THEN
			RAISE EXCEPTION 'PostgreSQL schema v5 has incomplete message consumption and IMAP Seen table group (% of 2 tables)',
				seen_table_count;
		END IF;
		IF automatic_alias_table_count = 0 AND seen_table_count = 0 THEN
			RAISE EXCEPTION 'PostgreSQL schema v5 contains neither recognized v5 table group';
		END IF;
	END;
	$migration$`,
	`CREATE TABLE IF NOT EXISTS alias_creation_schedules (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		enabled BOOLEAN NOT NULL DEFAULT FALSE,
		planned_at_json TEXT NOT NULL DEFAULT '[]',
		next_run_at BIGINT,
		last_attempted_at BIGINT,
		last_created_at BIGINT,
		last_alias_address TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS pending_alias_api_keys (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		api_key_ciphertext TEXT NOT NULL CHECK(length(trim(api_key_ciphertext)) > 0),
		created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS consumed_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, uid_validity, uid)
	)`,
	`CREATE TABLE IF NOT EXISTS imap_seen_tasks (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, uid_validity, uid)
	)`,
}

var postgresMigrateV3ToV4 = []string{
	`CREATE INDEX IF NOT EXISTS accounts_enabled_email_idx ON accounts(email, id) WHERE enabled`,
	`CREATE INDEX IF NOT EXISTS aliases_account_address_idx ON aliases(account_id, address, id)`,
	`CREATE INDEX IF NOT EXISTS aliases_enabled_account_address_idx ON aliases(account_id, address, id) WHERE enabled`,
	`CREATE TABLE imap_sync_states (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		last_uid BIGINT NOT NULL DEFAULT 0 CHECK(last_uid BETWEEN 0 AND 4294967295),
		updated_at BIGINT NOT NULL
	)`,
	`CREATE TABLE data_migrations (
		name TEXT PRIMARY KEY,
		applied_at BIGINT NOT NULL
	)`,
}

var postgresSchemaConvergence = []string{
	`CREATE TABLE IF NOT EXISTS pool_consumed_addresses (
		address_normalized TEXT PRIMARY KEY,
		first_lease_id TEXT NOT NULL DEFAULT '',
		consumed_at BIGINT NOT NULL
	)`,
	createAliasDeletionJobsTable,
	alterAliasDeletionJobsAddStartedAt,
	createAliasDeletionJobsLatestIndex,
	createAliasDeletionJobsActiveIndex,
	// This side table is intentionally
	// created with IF NOT EXISTS so convergence can repair an interrupted v8
	// migration without a destructive accounts-table rewrite.
	`CREATE TABLE IF NOT EXISTS account_mailbox_settings (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		mailbox_type TEXT NOT NULL DEFAULT 'icloud'
			CHECK(mailbox_type IN ('icloud', 'custom')),
		email_suffix TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS account_mailbox_settings_type_idx
		ON account_mailbox_settings(mailbox_type, account_id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS account_mailbox_settings_custom_suffix_idx
		ON account_mailbox_settings(LOWER(email_suffix))
		WHERE mailbox_type = 'custom'`,
	`CREATE TABLE IF NOT EXISTS latest_messages (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		message_id TEXT NOT NULL DEFAULT '',
		internal_date BIGINT NOT NULL,
		header_date BIGINT,
		from_json TEXT NOT NULL DEFAULT '[]',
		to_json TEXT NOT NULL DEFAULT '[]',
		cc_json TEXT NOT NULL DEFAULT '[]',
		subject TEXT NOT NULL DEFAULT '',
		text_body TEXT NOT NULL DEFAULT '',
		html_body TEXT NOT NULL DEFAULT '',
		attachments_json TEXT NOT NULL DEFAULT '[]',
		body_truncated BOOLEAN NOT NULL DEFAULT FALSE,
		synced_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS pending_alias_api_keys (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		api_key_ciphertext TEXT NOT NULL CHECK(length(trim(api_key_ciphertext)) > 0),
		created_at BIGINT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS consumed_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, uid_validity, uid)
	)`,
	`CREATE TABLE IF NOT EXISTS imap_seen_tasks (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, uid_validity, uid)
	)`,
	`CREATE INDEX IF NOT EXISTS imap_seen_tasks_account_created_idx
		ON imap_seen_tasks(account_id, created_at, uid_validity, uid)`,
	`CREATE INDEX IF NOT EXISTS admin_sessions_admin_id_idx ON admin_sessions(admin_id)`,
	`CREATE INDEX IF NOT EXISTS accounts_enabled_email_idx ON accounts(email, id) WHERE enabled`,
	`CREATE INDEX IF NOT EXISTS aliases_account_address_idx ON aliases(account_id, address, id)`,
	`CREATE INDEX IF NOT EXISTS aliases_enabled_account_address_idx ON aliases(account_id, address, id) WHERE enabled`,
	`CREATE INDEX IF NOT EXISTS alias_creation_schedules_due_idx ON alias_creation_schedules(enabled, next_run_at, account_id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS aliases_oauth_client_id_idx
		ON aliases(oauth_client_id) WHERE oauth_client_id <> ''`,
	`CREATE INDEX IF NOT EXISTS aliases_imap_password_hash_idx ON aliases(imap_password_hash)`,
	`CREATE INDEX IF NOT EXISTS archived_messages_retention_idx
		ON archived_messages(content_state, internal_date, id)`,
	`CREATE INDEX IF NOT EXISTS alias_messages_alias_uid_idx
		ON alias_messages(alias_id, mailbox_uid DESC)`,
	`CREATE INDEX IF NOT EXISTS alias_messages_alias_otp_idx
		ON alias_messages(alias_id, created_at DESC, message_id DESC) WHERE otp <> ''`,
}
