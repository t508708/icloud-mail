package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	if ready, err := s.isSchemaRuntimeGuardCurrent(ctx); err != nil {
		return fmt.Errorf("check postgres migration fast path: %w", err)
	} else if ready {
		return nil
	}
	return s.withPostgresMigrationSession(ctx, func(conn *sql.Conn) error {
		if ready, err := s.isSchemaRuntimeGuardCurrentOnConn(ctx, conn); err != nil {
			return fmt.Errorf("recheck postgres migration fast path: %w", err)
		} else if ready {
			return nil
		}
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
	if err := s.convergePostgresAliasCredentialMode(ctx, tx); err != nil {
		return fmt.Errorf("converge postgres alias credential schema: %w", err)
	}
	if err := s.convergePostgresMailGroupSchema(ctx, tx); err != nil {
		return fmt.Errorf("converge postgres mail group schema: %w", err)
	}
	if err := s.convergePostgresSchema(ctx, tx); err != nil {
		return fmt.Errorf("converge postgres schema: %w", err)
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
	kind text;
	relation_name text;
	event_name text;
	refs text;
BEGIN
	CREATE OR REPLACE FUNCTION icloud_notify_mailbox_epoch() RETURNS trigger LANGUAGE plpgsql AS $fn$
	DECLARE
		source_sql text;
		kind text;
		ids text[];
		slots text[];
		lo integer := 1;
		hi integer;
		payload text;
	BEGIN
		IF TG_OP = 'TRUNCATE' OR TG_NARGS = 0 THEN
			PERFORM pg_notify('icloud_mailbox_epoch_v2', 'g:' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA);
			PERFORM pg_notify('icloud_mailbox_epoch', TG_TABLE_SCHEMA);
			RETURN NULL;
		END IF;
		kind := TG_ARGV[0];
		source_sql := CASE TG_OP
			WHEN 'INSERT' THEN 'SELECT * FROM new_rows'
			WHEN 'DELETE' THEN 'SELECT * FROM old_rows'
			ELSE 'SELECT * FROM old_rows UNION ALL SELECT * FROM new_rows' END;
		IF kind = 'k' THEN
			IF TG_OP = 'UPDATE' THEN
				source_sql := $changes$
					SELECT COALESCE(o.id,n.id) AS id, o.api_key_hash AS old_key, n.api_key_hash AS new_key
					FROM old_rows o FULL JOIN new_rows n USING (id)
					WHERE (to_jsonb(o) - 'last_accessed_at')
						IS DISTINCT FROM (to_jsonb(n) - 'last_accessed_at')
				$changes$;
			ELSE
				source_sql := format('SELECT id, api_key_hash AS old_key, api_key_hash AS new_key FROM (%s) r', source_sql);
			END IF;
			-- One slot string per id keeps both sides of a rotation in the same packet.
			EXECUTE format($keys$
				SELECT array_agg(id::text ORDER BY id), array_agg(concat_ws(',', prev, NULLIF(curr,prev)) ORDER BY id)
				FROM (SELECT id,
					CASE WHEN octet_length(old_key) >= 2 THEN get_byte(old_key,0)*256 + get_byte(old_key,1) ELSE 0 END AS prev,
					CASE WHEN octet_length(new_key) >= 2 THEN get_byte(new_key,0)*256 + get_byte(new_key,1) ELSE 0 END AS curr
					FROM (%s) changed LIMIT 257) keys
			$keys$, source_sql) INTO ids, slots;
		ELSE
			IF TG_TABLE_NAME = 'archived_messages' THEN
				-- Cascading deletes also publish former owners through alias_messages.
				source_sql := format('SELECT am.alias_id FROM (%s) r JOIN %I.alias_messages am ON am.message_id = r.id', source_sql, TG_TABLE_SCHEMA);
			END IF;
			EXECUTE format('SELECT array_agg(k) FROM (SELECT DISTINCT %I::text AS k FROM (%s) changed LIMIT 257) keys',
				CASE WHEN kind = 'm' THEN 'alias_id' ELSE 'id' END, source_sql) INTO ids;
		END IF;
		IF ids IS NULL THEN RETURN NULL; END IF;
		-- Older instances listen for one schema-wide notification per transaction.
		PERFORM pg_notify('icloud_mailbox_epoch', TG_TABLE_SCHEMA);
		IF cardinality(ids) > 256 OR EXISTS (SELECT 1 FROM unnest(ids) v
			WHERE v IS NULL OR v LIKE '%,%' OR v = '' OR v <> btrim(v)) THEN
			PERFORM pg_notify('icloud_mailbox_epoch_v2', 'g:' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA);
			RETURN NULL;
		END IF;
		WHILE lo <= cardinality(ids) LOOP
			hi := LEAST(lo + 63, cardinality(ids));
			LOOP
				payload := kind || ':' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA || ':' ||
					CASE WHEN kind = 'k' THEN array_to_string(slots[lo:hi], ',') || '|' ELSE '' END || array_to_string(ids[lo:hi], ',');
				EXIT WHEN octet_length(payload) < 7000;
				IF hi = lo THEN
					PERFORM pg_notify('icloud_mailbox_epoch_v2', 'g:' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA);
					RETURN NULL;
				END IF;
				hi := (lo + hi) / 2;
			END LOOP;
			PERFORM pg_notify('icloud_mailbox_epoch_v2', payload);
			lo := hi + 1;
		END LOOP;
		RETURN NULL;
	END;
	$fn$;

	CREATE OR REPLACE FUNCTION icloud_notify_runtime_membership() RETURNS trigger LANGUAGE plpgsql AS $fn$
	BEGIN
		PERFORM pg_notify('icloud_mailbox_epoch_v2', 'rt:' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA || ':changed');
		RETURN NULL;
	END;
	$fn$;
	IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass(format('%I.runtime_instances',schema_name))
		AND tgname = 'icloud_runtime_membership_trg') THEN
		EXECUTE format('CREATE TRIGGER icloud_runtime_membership_trg AFTER INSERT OR DELETE OR UPDATE OF stopped_at ON %I.runtime_instances FOR EACH ROW EXECUTE FUNCTION %I.icloud_notify_runtime_membership()', schema_name, schema_name);
	END IF;

	CREATE OR REPLACE FUNCTION icloud_notify_fastpath_lease() RETURNS trigger LANGUAGE plpgsql AS $fn$
	BEGIN
		PERFORM pg_notify('icloud_mailbox_epoch_v2', 'fp:' || octet_length(TG_TABLE_SCHEMA)::text || ':' || TG_TABLE_SCHEMA || ':' || COALESCE(NEW.holder_id, '') || ':' || CASE WHEN NEW.revoked THEN '1' ELSE '0' END);
		RETURN NULL;
	END;
	$fn$;
	IF to_regclass(format('%I.credential_publish_fastpath_lease', schema_name)) IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass(format('%I.credential_publish_fastpath_lease', schema_name))
			AND tgname = 'icloud_fastpath_lease_trg') THEN
		EXECUTE format('CREATE TRIGGER icloud_fastpath_lease_trg AFTER UPDATE OF holder_id, revoked ON %I.credential_publish_fastpath_lease FOR EACH ROW WHEN (OLD.holder_id IS DISTINCT FROM NEW.holder_id OR OLD.revoked IS DISTINCT FROM NEW.revoked) EXECUTE FUNCTION %I.icloud_notify_fastpath_lease()', schema_name, schema_name);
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
		'alias_receive_revisions',
		'pool_clients',
		'pool_leases',
		'credential_publication_generation'
	] LOOP
		relation_name := format('%I.%I', schema_name, tbl);
		IF to_regclass(relation_name) IS NULL THEN CONTINUE; END IF;
		kind := CASE tbl WHEN 'accounts' THEN 'ac' WHEN 'aliases' THEN 'k'
			WHEN 'pool_clients' THEN 'pc' WHEN 'pool_leases' THEN 'pl'
			WHEN 'latest_messages' THEN 'm' WHEN 'alias_messages' THEN 'm'
			WHEN 'archived_messages' THEN 'm' WHEN 'alias_receive_revisions' THEN 'm' END;
		IF kind IS NULL THEN
			IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgrelid = to_regclass(relation_name) AND tgname = 'icloud_mailbox_epoch_trg') THEN
				EXECUTE format('CREATE TRIGGER icloud_mailbox_epoch_trg AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON %s FOR EACH STATEMENT EXECUTE FUNCTION %I.icloud_notify_mailbox_epoch()', relation_name, schema_name);
			END IF;
			CONTINUE;
		END IF;
		IF (SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass(relation_name) AND tgname IN
			('icloud_mailbox_epoch_trg_insert','icloud_mailbox_epoch_trg_update','icloud_mailbox_epoch_trg_delete','icloud_mailbox_epoch_trg_truncate')) = 4 THEN CONTINUE; END IF;
		EXECUTE format('DROP TRIGGER IF EXISTS icloud_mailbox_epoch_trg ON %s', relation_name);
		FOREACH event_name IN ARRAY ARRAY['INSERT','UPDATE','DELETE','TRUNCATE'] LOOP
			refs := CASE event_name
				WHEN 'INSERT' THEN 'REFERENCING NEW TABLE AS new_rows'
				WHEN 'DELETE' THEN 'REFERENCING OLD TABLE AS old_rows'
				WHEN 'UPDATE' THEN 'REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows'
				ELSE '' END;
			EXECUTE format('DROP TRIGGER IF EXISTS icloud_mailbox_epoch_trg_%s ON %s', lower(event_name), relation_name);
			EXECUTE format('CREATE TRIGGER icloud_mailbox_epoch_trg_%s AFTER %s ON %s %s FOR EACH STATEMENT EXECUTE FUNCTION %I.icloud_notify_mailbox_epoch(%L)',
				lower(event_name), event_name, relation_name, refs, schema_name, kind);
		END LOOP;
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
	if !changed {
		idxExists, err := s.pgIndexExists(ctx, tx, "mail_groups", "mail_groups_name_key_uidx")
		if err != nil {
			return fmt.Errorf("check mail group name key unique index: %w", err)
		}
		if idxExists {
			return nil
		}
	}
	if _, err := s.txExecContext(ctx, tx,
		`CREATE UNIQUE INDEX IF NOT EXISTS mail_groups_name_key_uidx ON mail_groups(name_key)`); err != nil {
		return fmt.Errorf("create mail group name key unique index: %w", err)
	}
	return nil
}

func (s *Store) convergePostgresAliasCredentialMode(ctx context.Context, tx *sql.Tx) error {
	columns := []struct {
		column string
		stmt   string
	}{
		{"api_key_prefix", postgresAliasCredentialModeConvergence[0]},
		{"credential_ciphertext", postgresAliasCredentialModeConvergence[1]},
		{"imap_password_hash", postgresAliasCredentialModeConvergence[2]},
		{"oauth_client_id", postgresAliasCredentialModeConvergence[3]},
		{"refresh_token_hash", postgresAliasCredentialModeConvergence[4]},
		{"credential_version", postgresAliasCredentialModeConvergence[5]},
		{"credential_mode", postgresAliasCredentialModeConvergence[6]},
		{"mailbox_uid_validity", postgresAliasCredentialModeConvergence[7]},
		{"mailbox_uid_next", postgresAliasCredentialModeConvergence[8]},
	}
	for _, item := range columns {
		exists, err := s.pgColumnExists(ctx, tx, "aliases", item.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := s.txExecContext(ctx, tx, item.stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) convergePostgresMailGroupSchema(ctx context.Context, tx *sql.Tx) error {
	mailGroupsExists, err := s.pgTableExists(ctx, tx, "mail_groups")
	if err != nil {
		return err
	}
	if !mailGroupsExists {
		if _, err := s.txExecContext(ctx, tx, postgresMailGroupSchema[0]); err != nil {
			return err
		}
	}
	hasNameKey, err := s.pgColumnExists(ctx, tx, "mail_groups", "name_key")
	if err != nil {
		return err
	}
	if !hasNameKey {
		if _, err := s.txExecContext(ctx, tx, postgresMailGroupSchema[1]); err != nil {
			return err
		}
	}
	hasLegacyConstraint, err := s.pgConstraintExists(ctx, tx, "mail_groups", "mail_groups_name_key")
	if err != nil {
		return err
	}
	if hasLegacyConstraint {
		if _, err := s.txExecContext(ctx, tx, postgresMailGroupSchema[2]); err != nil {
			return err
		}
	}
	hasGroupID, err := s.pgColumnExists(ctx, tx, "aliases", "group_id")
	if err != nil {
		return err
	}
	if !hasGroupID {
		if _, err := s.txExecContext(ctx, tx, postgresMailGroupSchema[3]); err != nil {
			return err
		}
	}
	hasGroupIdx, err := s.pgIndexExists(ctx, tx, "aliases", "aliases_group_id_idx")
	if err != nil {
		return err
	}
	if !hasGroupIdx {
		if _, err := s.txExecContext(ctx, tx, postgresMailGroupSchema[4]); err != nil {
			return err
		}
	}
	if err := s.convergeMailGroupNameKeys(ctx, tx); err != nil {
		return err
	}
	nameKeyNotNull, err := s.pgColumnIsNotNull(ctx, tx, "mail_groups", "name_key")
	if err != nil {
		return err
	}
	if !nameKeyNotNull {
		if _, err := s.txExecContext(ctx, tx,
			`ALTER TABLE mail_groups ALTER COLUMN name_key SET NOT NULL`); err != nil {
			return fmt.Errorf("enforce non-null mail group name keys: %w", err)
		}
	}
	return nil
}

func parseDDLTarget(statement string) (kind, table, name string) {
	fields := strings.Fields(statement)
	if len(fields) < 4 {
		return "", "", ""
	}
	cleanIdent := func(tok string) string {
		if idx := strings.IndexByte(tok, '('); idx >= 0 {
			tok = tok[:idx]
		}
		return strings.ToLower(strings.Trim(tok, `" `))
	}
	switch {
	case strings.EqualFold(fields[0], "CREATE") && strings.EqualFold(fields[1], "TABLE") &&
		len(fields) >= 6 && strings.EqualFold(fields[2], "IF") && strings.EqualFold(fields[3], "NOT") && strings.EqualFold(fields[4], "EXISTS"):
		return "table", cleanIdent(fields[5]), ""
	case strings.EqualFold(fields[0], "CREATE"):
		idxPos := 1
		if strings.EqualFold(fields[idxPos], "UNIQUE") {
			idxPos++
		}
		if idxPos+5 < len(fields) && strings.EqualFold(fields[idxPos], "INDEX") &&
			strings.EqualFold(fields[idxPos+1], "IF") && strings.EqualFold(fields[idxPos+2], "NOT") && strings.EqualFold(fields[idxPos+3], "EXISTS") {
			idxName := cleanIdent(fields[idxPos+4])
			if idxPos+6 < len(fields) && strings.EqualFold(fields[idxPos+5], "ON") {
				return "index", cleanIdent(fields[idxPos+6]), idxName
			}
		}
	}
	return "", "", ""
}

func (s *Store) convergePostgresSchema(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range postgresSchemaConvergence {
		if statement == alterAliasDeletionJobsAddStartedAt {
			exists, err := s.pgColumnExists(ctx, tx, "alias_deletion_jobs", "started_at")
			if err != nil {
				return err
			}
			if exists {
				continue
			}
		} else {
			kind, table, name := parseDDLTarget(statement)
			switch kind {
			case "table":
				exists, err := s.pgTableExists(ctx, tx, table)
				if err != nil {
					return err
				}
				if exists {
					continue
				}
			case "index":
				exists, err := s.pgIndexExists(ctx, tx, table, name)
				if err != nil {
					return err
				}
				if exists {
					continue
				}
			}
		}
		if _, err := s.txExecContext(ctx, tx, statement); err != nil {
			return err
		}
	}
	return nil
}

const (
	postgresLatestMessagesTable = `latest_messages (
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
	)`

	postgresImapSyncStatesTable = `imap_sync_states (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		last_uid BIGINT NOT NULL DEFAULT 0 CHECK(last_uid BETWEEN 0 AND 4294967295),
		updated_at BIGINT NOT NULL
	)`

	postgresDataMigrationsTable = `data_migrations (
		name TEXT PRIMARY KEY,
		applied_at BIGINT NOT NULL
	)`

	postgresAliasCreationSchedulesTable = `alias_creation_schedules (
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
	)`

	postgresPendingAliasApiKeysTable = `pending_alias_api_keys (
		alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		api_key_ciphertext TEXT NOT NULL CHECK(length(trim(api_key_ciphertext)) > 0),
		created_at BIGINT NOT NULL
	)`

	postgresConsumedMessagesTable = `consumed_messages (
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, uid_validity, uid)
	)`

	postgresImapSeenTasksTable = `imap_seen_tasks (
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		uid_validity BIGINT NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
		uid BIGINT NOT NULL CHECK(uid BETWEEN 1 AND 4294967295),
		created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id, uid_validity, uid)
	)`

	postgresAccountMailboxSettingsTable = `account_mailbox_settings (
		account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		mailbox_type TEXT NOT NULL DEFAULT 'icloud'
			CHECK(mailbox_type IN ('icloud', 'custom')),
		email_suffix TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		updated_at BIGINT NOT NULL
	)`

	postgresCredentialCiphertextColumn = `credential_ciphertext TEXT NOT NULL DEFAULT ''`

	postgresImapPasswordHashColumn = `imap_password_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`

	postgresOauthClientIdColumn = `oauth_client_id TEXT NOT NULL DEFAULT ''`

	postgresRefreshTokenHashColumn = `refresh_token_hash BYTEA NOT NULL DEFAULT decode('', 'hex')`

	postgresCredentialVersionColumn = `credential_version BIGINT NOT NULL DEFAULT 0`

	postgresMailboxUidValidityColumn = `mailbox_uid_validity BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_validity BETWEEN 1 AND 4294967295)`

	postgresMailboxUidNextColumn = `mailbox_uid_next BIGINT NOT NULL DEFAULT 1
		CHECK(mailbox_uid_next BETWEEN 1 AND 4294967295)`
)

var postgresAliasCredentialModeConvergence = []string{
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS api_key_prefix TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresCredentialCiphertextColumn,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresImapPasswordHashColumn,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresOauthClientIdColumn,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresRefreshTokenHashColumn,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresCredentialVersionColumn,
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
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresMailboxUidValidityColumn,
	`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS ` + postgresMailboxUidNextColumn,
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
	`CREATE INDEX aliases_account_address_idx ON aliases(account_id, address, id)`,
	`CREATE INDEX aliases_enabled_account_address_idx ON aliases(account_id, address, id) WHERE enabled`,
	`CREATE TABLE ` + postgresLatestMessagesTable,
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
	`CREATE TABLE ` + postgresImapSyncStatesTable,
	`CREATE TABLE ` + postgresDataMigrationsTable,
}

var postgresMigrateV4ToV5 = []string{
	`CREATE TABLE ` + postgresAliasCreationSchedulesTable,
	`CREATE INDEX alias_creation_schedules_due_idx
		ON alias_creation_schedules(enabled, next_run_at, account_id)`,
	`CREATE TABLE ` + postgresPendingAliasApiKeysTable,
}

var postgresSchemaV5 = append(append([]string{}, postgresSchemaV4...), postgresMigrateV4ToV5...)

var postgresMigrateV5ToV6 = []string{
	`CREATE TABLE ` + postgresConsumedMessagesTable,
	`CREATE TABLE ` + postgresImapSeenTasksTable,
	`CREATE INDEX imap_seen_tasks_account_created_idx
		ON imap_seen_tasks(account_id, created_at, uid_validity, uid)`,
}

var postgresLegacyCompatibilityRepair = []string{
	`CREATE TABLE IF NOT EXISTS ` + postgresLatestMessagesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresPendingAliasApiKeysTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresConsumedMessagesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresImapSeenTasksTable,
	`CREATE INDEX IF NOT EXISTS imap_seen_tasks_account_created_idx
		ON imap_seen_tasks(account_id, created_at, uid_validity, uid)`,
}

var postgresSchemaV6 = append(append([]string{}, postgresSchemaV5...), postgresMigrateV5ToV6...)

var postgresMigrateV6ToV7 = []string{
	`ALTER TABLE aliases ADD COLUMN ` + postgresCredentialCiphertextColumn,
	`ALTER TABLE aliases ADD COLUMN ` + postgresImapPasswordHashColumn,
	`ALTER TABLE aliases ADD COLUMN ` + postgresOauthClientIdColumn,
	`ALTER TABLE aliases ADD COLUMN ` + postgresRefreshTokenHashColumn,
	`ALTER TABLE aliases ADD COLUMN ` + postgresCredentialVersionColumn,
	`ALTER TABLE aliases ADD COLUMN credential_mode TEXT NOT NULL DEFAULT 'legacy'
		CHECK(credential_mode IN ('legacy', 'v2'))`,
	`ALTER TABLE aliases ADD COLUMN ` + postgresMailboxUidValidityColumn,
	`ALTER TABLE aliases ADD COLUMN ` + postgresMailboxUidNextColumn,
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
		dedup_message_id TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id, message_id),
		UNIQUE(alias_id, mailbox_uid)
	)`,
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
	`CREATE TABLE IF NOT EXISTS ` + postgresAccountMailboxSettingsTable,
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
	`CREATE TABLE IF NOT EXISTS ` + postgresAliasCreationSchedulesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresPendingAliasApiKeysTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresConsumedMessagesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresImapSeenTasksTable,
}

var postgresMigrateV3ToV4 = []string{
	`CREATE INDEX IF NOT EXISTS accounts_enabled_email_idx ON accounts(email, id) WHERE enabled`,
	`CREATE INDEX IF NOT EXISTS aliases_account_address_idx ON aliases(account_id, address, id)`,
	`CREATE INDEX IF NOT EXISTS aliases_enabled_account_address_idx ON aliases(account_id, address, id) WHERE enabled`,
	`CREATE TABLE ` + postgresImapSyncStatesTable,
	`CREATE TABLE ` + postgresDataMigrationsTable,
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
	`CREATE TABLE IF NOT EXISTS ` + postgresAccountMailboxSettingsTable,
	`CREATE INDEX IF NOT EXISTS account_mailbox_settings_type_idx
		ON account_mailbox_settings(mailbox_type, account_id)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS account_mailbox_settings_custom_suffix_idx
		ON account_mailbox_settings(LOWER(email_suffix))
		WHERE mailbox_type = 'custom'`,
	`CREATE TABLE IF NOT EXISTS ` + postgresLatestMessagesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresPendingAliasApiKeysTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresConsumedMessagesTable,
	`CREATE TABLE IF NOT EXISTS ` + postgresImapSeenTasksTable,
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
	`CREATE INDEX IF NOT EXISTS alias_messages_alias_otp_idx
		ON alias_messages(alias_id, created_at DESC, message_id DESC) WHERE otp <> ''`,
}

func init() {
	additiveQueryIndexes = append(additiveQueryIndexes, wave1PerformanceQueryIndexes...)
}

var wave1PerformanceQueryIndexes = []queryIndex{
	{
		"idx_aliases_pool_enroll_candidates",
		"ON aliases (account_id, id) WHERE enabled = TRUE AND auto_enroll_eligible = TRUE AND credential_mode = 'v2' AND credential_version > 0",
	},
	{
		"idx_account_pacing_events_account_observed",
		"ON account_pacing_events (account_id, observed_at)",
	},
	{
		"idx_archived_messages_account_created_bytes",
		"ON archived_messages (account_id, created_at DESC) INCLUDE (content_bytes)",
	},
	{
		"idx_alias_messages_alias_dedup_message_id",
		"ON alias_messages (alias_id, dedup_message_id) WHERE dedup_message_id <> ''",
	},
}
