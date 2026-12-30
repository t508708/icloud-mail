package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	schemaRuntimeGuardSlug       = "schema_runtime_guard_v1"
	currentSchemaContentRevision = "rc21-2026-12-30-shared-pool-v1"
)

type schemaRevision struct {
	Slug  string
	Apply func(*Store, context.Context, *sql.Tx) error
}

// Positions are permanent revision numbers. Keep retired entries as no-ops.
var orderedSchemaRevisions = []schemaRevision{
	{"pool", (*Store).migratePool},
	{"alias_creation_events", (*Store).migrateAliasCreationEvents},
	{"hme_creation_intents", (*Store).migrateHMECreationIntents},
	{"alias_imap_sync", (*Store).migrateAliasIMAPSync},
	{"alias_receive_revisions", (*Store).migrateAliasReceiveRevisions},
	{"apple_account_session", func(_ *Store, c context.Context, t *sql.Tx) error { return migrateAppleAccountSession(c, t) }},
	{"apple_session_projections", (*Store).migrateAppleSessionProjections},
	{"mail_transport", func(_ *Store, c context.Context, t *sql.Tx) error { return migrateMailTransport(c, t) }},
	{"account_auto_login", func(_ *Store, c context.Context, t *sql.Tx) error { return migrateAccountAutoLogin(c, t) }},
	{"account_auto_login_demand", (*Store).migrateAccountAutoLoginDemand},
	{"mail_receivers", (*Store).migrateMailReceivers},
	{"account_receive_identity", (*Store).migrateAccountReceiveIdentity},
	{"native_receive_checks", (*Store).migrateNativeReceiveChecks},
	{"account_proxy", (*Store).migrateAccountProxy},
	{"apple_native", (*Store).migrateAppleNative},
	{"enterprise_extensions", (*Store).migrateEnterpriseExtensions},
	{"device_first", (*Store).migrateDeviceFirst},
	{"native_receive_accounts", (*Store).migrateNativeReceiveAccounts},
	{"legacy_account_receivers", (*Store).migrateLegacyAccountReceiversTx},
	{"forward_sources", (*Store).migrateForwardSources},
	{"p2_commercial_and_security", (*Store).migrateP2},
	{"wave3_batch_rbac_roi", (*Store).migrateWave3},
	{"native_sqlite_receive", nil},
	{"query_indexes", nil},
	{"device_app_passwords", (*Store).migrateDeviceAppPasswords},
	{"mail_journey_events", (*Store).migrateMailJourneyEvents},
	{"account_self_heal", (*Store).migrateAccountSelfHeal},
	{"webhook_delivery_journal", (*Store).migrateWebhookDeliveries},
	{"pool_intents", (*Store).migratePoolIntents},
	{"account_adaptive_pacing", (*Store).migrateAccountPacing},
	{"inbox_search", (*Store).migrateInboxSearch},
	{"archive_alias_dedup", (*Store).migrateArchiveAliasDedup},
	{"admin_session_metadata", (*Store).migrateAdminSessionMetadata},
	{"family_storage_source", (*Store).migrateFamilyStorageSource},
	{"system_settings", (*Store).migrateSystemSettings},
	{"account_risk_states", (*Store).migrateAccountRiskStates},
	{"egress_breaker_states", (*Store).migrateEgressBreakerStates},
	{"account_proxy_egress_profiles", (*Store).migrateAccountProxyEgressProfiles},
	{"account_antiban_events_and_warmup", (*Store).migrateAccountAntiBanEventsAndWarmup},
	{"system_default_proxy_config", (*Store).migrateSystemDefaultProxyConfig},
	{"pool_members_account_id", (*Store).migratePoolMembersAccountID},
	{"pool_members_sync_triggers_schema_safe", (*Store).migratePoolMembersSyncTriggersSchemaSafe},
	{"shared_pool_redesign", (*Store).migrateSharedPoolRedesign},
	{schemaRuntimeGuardSlug, (*Store).migrateSchemaRuntimeGuardV1},
}

func ExpectedUnifiedSchemaRevision() int { return len(orderedSchemaRevisions) }

type SchemaMigrationRevision struct {
	Revision    int       `json:"revision"`
	Slug        string    `json:"slug"`
	Description string    `json:"description"`
	Checksum    string    `json:"checksum"`
	AppliedAt   time.Time `json:"applied_at"`
}

func revisionInfo(i int) SchemaMigrationRevision {
	slug := orderedSchemaRevisions[i].Slug
	description := "Ensure " + slug
	payload := fmt.Sprintf("%04d:%s:%s", i+1, slug, description)
	if slug == schemaRuntimeGuardSlug {
		payload += ":" + currentSchemaContentRevision
	}
	sum := sha256.Sum256([]byte(payload))
	return SchemaMigrationRevision{Revision: i + 1, Slug: slug, Description: description, Checksum: fmt.Sprintf("%x", sum[:8])}
}

func (s *Store) recordSchemaRevision(ctx context.Context, tx *sql.Tx, i int) error {
	r := revisionInfo(i)
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM schema_migration_revisions WHERE slug=? AND revision<>?`, r.Slug, r.Revision); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO schema_migration_revisions(revision,slug,description,checksum,applied_at) VALUES(?,?,?,?,?) ON CONFLICT(revision) DO UPDATE SET slug=excluded.slug,description=excluded.description,checksum=excluded.checksum,applied_at=excluded.applied_at`, r.Revision, r.Slug, r.Description, r.Checksum, timestamp(s.now()))
	return err
}

func revisionError(i int, err error) error {
	return fmt.Errorf("schema revision %04d (%s): %w", i+1, orderedSchemaRevisions[i].Slug, err)
}

func (s *Store) migrateSchemaRevisions(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS schema_migration_revisions (revision INTEGER PRIMARY KEY,slug TEXT NOT NULL UNIQUE,description TEXT NOT NULL,checksum TEXT NOT NULL,applied_at BIGINT NOT NULL)`); err != nil {
		return err
	}
	type appliedRevision struct {
		slug     string
		checksum string
	}
	applied := make(map[int]appliedRevision, len(orderedSchemaRevisions))
	rows, err := s.txQueryContext(ctx, tx, `SELECT revision, slug, checksum FROM schema_migration_revisions`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			rev int
			rec appliedRevision
		)
		if err := rows.Scan(&rev, &rec.slug, &rec.checksum); err != nil {
			_ = rows.Close()
			return err
		}
		applied[rev] = rec
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for i, step := range orderedSchemaRevisions {
		if step.Apply == nil {
			continue
		}
		info := revisionInfo(i)
		// Skip already-applied historical revisions whose slug and checksum still
		// match so online upgrades (e.g. Rev 42 -> Rev 43) do not re-run legacy DDL
		// like migratePool and risk lock-order deadlocks against live traffic.
		if step.Slug != schemaRuntimeGuardSlug {
			if rec, ok := applied[info.Revision]; ok && rec.slug == info.Slug && rec.checksum == info.Checksum {
				continue
			}
		}
		if err := step.Apply(s, ctx, tx); err != nil {
			return revisionError(i, err)
		}
		// Defer recording the final runtime guard revision until finishSchemaRevisions
		// succeeds so interrupted index convergence never triggers the fast path.
		if step.Slug == schemaRuntimeGuardSlug {
			continue
		}
		if err := s.recordSchemaRevision(ctx, tx, i); err != nil {
			return revisionError(i, err)
		}
	}
	return nil
}

func (s *Store) finishSchemaRevisions(ctx context.Context, conn *sql.Conn) error {
	var err error
	err = s.migratePostgresQueryIndexes(ctx, conn)
	if err != nil {
		return revisionError(23, err)
	}
	var tx *sql.Tx
	if conn != nil {
		tx, err = conn.BeginTx(ctx, nil)
	} else {
		tx, err = s.db.BeginTx(ctx, nil)
	}
	if err != nil {
		return err
	}
	defer tx.Rollback()
	finalRevisions := []int{12, 17, 22, 23}
	if lastIdx := len(orderedSchemaRevisions) - 1; lastIdx >= 0 && orderedSchemaRevisions[lastIdx].Slug == schemaRuntimeGuardSlug {
		finalRevisions = append(finalRevisions, lastIdx)
	}
	for _, i := range finalRevisions {
		if err := s.recordSchemaRevision(ctx, tx, i); err != nil {
			return revisionError(i, err)
		}
	}
	return tx.Commit()
}

func (s *Store) migrateSchemaRuntimeGuardV1(ctx context.Context, tx *sql.Tx) error {
	// Idempotently repair historical in-place additive columns before recording the
	// explicit content-revision anchor. Every column is prechecked via catalog views
	// so already-converged tables take zero AccessExclusiveLocks.
	type additiveColumn struct {
		table  string
		column string
		ddl    string
	}
	columns := []additiveColumn{
		{"apple_aps_devices", "device_name", "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS device_name TEXT NOT NULL DEFAULT ''"},
		{"apple_aps_devices", "device_registered", "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS device_registered BOOLEAN NOT NULL DEFAULT FALSE"},
		{"apple_aps_devices", "last_registered_at", "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS last_registered_at BIGINT"},
		{"apple_aps_devices", "rotation_reregister_pending", "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS rotation_reregister_pending BOOLEAN NOT NULL DEFAULT FALSE"},
		{"apple_store_sessions", "store_framework_state_enc", "ALTER TABLE apple_store_sessions ADD COLUMN IF NOT EXISTS store_framework_state_enc TEXT"},
		{"apple_purchase_attempts", "resolution_note", "ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolution_note TEXT NOT NULL DEFAULT ''"},
		{"apple_purchase_attempts", "resolved_by_admin_id", "ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolved_by_admin_id BIGINT NOT NULL DEFAULT 0"},
		{"apple_purchase_attempts", "resolved_at", "ALTER TABLE apple_purchase_attempts ADD COLUMN IF NOT EXISTS resolved_at BIGINT"},
		{"alias_deletion_jobs", "started_at", alterAliasDeletionJobsAddStartedAt},
		{"apple_creation_cooldowns", "last_observed_at", "ALTER TABLE apple_creation_cooldowns ADD COLUMN IF NOT EXISTS last_observed_at BIGINT NOT NULL DEFAULT 0"},
		{"apple_creation_channel_cooldowns", "last_observed_at", "ALTER TABLE apple_creation_channel_cooldowns ADD COLUMN IF NOT EXISTS last_observed_at BIGINT NOT NULL DEFAULT 0"},
	}
	for _, item := range columns {
		tableExists, err := s.pgTableExists(ctx, tx, item.table)
		if err != nil {
			return err
		}
		if !tableExists {
			continue
		}
		exists, err := s.pgColumnExists(ctx, tx, item.table, item.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := s.txExecContext(ctx, tx, item.ddl); err != nil {
			return fmt.Errorf("ensure %s.%s: %w", item.table, item.column, err)
		}
	}
	return nil
}

func (s *Store) isSchemaRuntimeGuardCurrent(ctx context.Context) (bool, error) {
	return s.checkSchemaRuntimeGuardCurrent(ctx, func(ctx context.Context, query string, args ...any) rowScanner {
		return s.queryRowContext(ctx, query, args...)
	})
}

func (s *Store) isSchemaRuntimeGuardCurrentOnConn(ctx context.Context, conn *sql.Conn) (bool, error) {
	return s.checkSchemaRuntimeGuardCurrent(ctx, func(ctx context.Context, query string, args ...any) rowScanner {
		return conn.QueryRowContext(ctx, s.rebind(query), args...)
	})
}

func (s *Store) checkSchemaRuntimeGuardCurrent(ctx context.Context, queryFn func(context.Context, string, ...any) rowScanner) (bool, error) {
	var hasSchema, hasRevisions bool
	err := queryFn(ctx, `SELECT to_regclass(format('%I.schema_migrations', current_schema())) IS NOT NULL, to_regclass(format('%I.schema_migration_revisions', current_schema())) IS NOT NULL`).
		Scan(&hasSchema, &hasRevisions)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !hasSchema || !hasRevisions {
		return false, nil
	}
	var currentVersion int
	err = queryFn(ctx, `SELECT version FROM schema_migrations WHERE id = 1`).Scan(&currentVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if currentVersion != schemaVersion {
		return false, nil
	}
	expected := ExpectedUnifiedSchemaRevision()
	latest := revisionInfo(expected - 1)
	var (
		first           int
		last            int
		count           int
		hasQueryIndexes bool
		latestChecksum  string
	)
	err = queryFn(ctx, `SELECT
			COALESCE(MIN(revision), 0),
			COALESCE(MAX(revision), 0),
			COUNT(*),
			COALESCE(BOOL_OR(revision = 24 AND slug = 'query_indexes'), FALSE),
			COALESCE(MAX(CASE WHEN revision = ? AND slug = ? THEN checksum END), '')
		FROM schema_migration_revisions`, latest.Revision, latest.Slug).
		Scan(&first, &last, &count, &hasQueryIndexes, &latestChecksum)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return first == 1 &&
		last == expected &&
		count == expected &&
		hasQueryIndexes &&
		latestChecksum == latest.Checksum, nil
}

func (s *Store) pgTableExists(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM information_schema.tables
		WHERE table_schema = current_schema()
		  AND table_name = ?
	)`, table).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func (s *Store) pgColumnExists(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = ?
		  AND column_name = ?
	)`, table, column).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func (s *Store) pgColumnIsNotNull(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	var notNull bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = ?
		  AND column_name = ?
		  AND is_nullable = 'NO'
	)`, table, column).Scan(&notNull)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return notNull, err
}

func (s *Store) pgColumnDefaultContains(ctx context.Context, tx *sql.Tx, table, column, needle string) (bool, error) {
	var def sql.NullString
	err := s.txQueryRowContext(ctx, tx, `SELECT column_default
		FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = ?
		  AND column_name = ?
		LIMIT 1`, table, column).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return def.Valid && strings.Contains(def.String, needle), nil
}

func (s *Store) pgConstraintExists(ctx context.Context, tx *sql.Tx, table, constraintName string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema()
		  AND t.relname = ?
		  AND c.conname = ?
	)`, table, constraintName).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func (s *Store) pgConstraintContainsAll(ctx context.Context, tx *sql.Tx, table, constraintName string, required ...string) (bool, error) {
	var def sql.NullString
	err := s.txQueryRowContext(ctx, tx, `SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema()
		  AND t.relname = ?
		  AND c.conname = ?
		LIMIT 1`, table, constraintName).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !def.Valid || def.String == "" {
		return false, nil
	}
	for _, needle := range required {
		if !strings.Contains(def.String, needle) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) pgIndexExists(ctx context.Context, tx *sql.Tx, table, indexName string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM pg_indexes
		WHERE schemaname = current_schema()
		  AND tablename = ?
		  AND indexname = ?
	)`, table, indexName).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func (s *Store) pgIndexContainsAll(ctx context.Context, tx *sql.Tx, table, indexName string, required ...string) (bool, error) {
	var def sql.NullString
	err := s.txQueryRowContext(ctx, tx, `SELECT indexdef
		FROM pg_indexes
		WHERE schemaname = current_schema()
		  AND tablename = ?
		  AND indexname = ?
		LIMIT 1`, table, indexName).Scan(&def)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !def.Valid || def.String == "" {
		return false, nil
	}
	for _, needle := range required {
		if !strings.Contains(def.String, needle) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) pgTriggerExists(ctx context.Context, tx *sql.Tx, table, triggerName string) (bool, error) {
	var exists bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(
		SELECT 1 FROM pg_trigger tg
		JOIN pg_class t ON t.oid = tg.tgrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		WHERE n.nspname = current_schema()
		  AND t.relname = ?
		  AND tg.tgname = ?
		  AND NOT tg.tgisinternal
	)`, table, triggerName).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return exists, err
}

func (s *Store) hasSchemaRevisionTable(ctx context.Context) (bool, error) {
	var found bool
	q := `SELECT to_regclass('schema_migration_revisions') IS NOT NULL`
	err := s.queryRowContext(ctx, q).Scan(&found)
	return found, err
}

func (s *Store) ListSchemaMigrationRevisions(ctx context.Context) ([]SchemaMigrationRevision, error) {
	items := []SchemaMigrationRevision{}
	found, err := s.hasSchemaRevisionTable(ctx)
	if err != nil || !found {
		return items, err
	}
	rows, err := s.queryContext(ctx, `SELECT revision,slug,description,checksum,applied_at FROM schema_migration_revisions ORDER BY revision`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r SchemaMigrationRevision
		var applied int64
		if err := rows.Scan(&r.Revision, &r.Slug, &r.Description, &r.Checksum, &applied); err != nil {
			return nil, err
		}
		r.AppliedAt = time.Unix(0, applied).UTC()
		items = append(items, r)
	}
	return items, rows.Err()
}
