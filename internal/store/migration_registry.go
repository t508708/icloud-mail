package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"time"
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
	sum := sha256.Sum256([]byte(fmt.Sprintf("%04d:%s:%s", i+1, slug, description)))
	return SchemaMigrationRevision{Revision: i + 1, Slug: slug, Description: description, Checksum: fmt.Sprintf("%x", sum[:8])}
}

func (s *Store) recordSchemaRevision(ctx context.Context, tx *sql.Tx, i int) error {
	r := revisionInfo(i)
	_, err := s.txExecContext(ctx, tx, `INSERT INTO schema_migration_revisions(revision,slug,description,checksum,applied_at) VALUES(?,?,?,?,?) ON CONFLICT(revision) DO UPDATE SET checksum=excluded.checksum`, r.Revision, r.Slug, r.Description, r.Checksum, timestamp(s.now()))
	return err
}

func revisionError(i int, err error) error {
	return fmt.Errorf("schema revision %04d (%s): %w", i+1, orderedSchemaRevisions[i].Slug, err)
}

func (s *Store) migrateSchemaRevisions(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `CREATE TABLE IF NOT EXISTS schema_migration_revisions (revision INTEGER PRIMARY KEY,slug TEXT NOT NULL UNIQUE,description TEXT NOT NULL,checksum TEXT NOT NULL,applied_at BIGINT NOT NULL)`); err != nil {
		return err
	}
	for i, step := range orderedSchemaRevisions {
		if step.Apply == nil {
			continue
		}
		if err := step.Apply(s, ctx, tx); err != nil {
			return revisionError(i, err)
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
	for _, i := range []int{12, 17, 22, 23} {
		if err := s.recordSchemaRevision(ctx, tx, i); err != nil {
			return revisionError(i, err)
		}
	}
	return tx.Commit()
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
