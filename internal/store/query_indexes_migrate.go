package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

func (s *Store) migrateAppleSessionProjections(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{appleAccountSessionTable, appleWebSessionTable} {
		for _, col := range []struct{ name, definition string }{
			{"next_refresh_at", "BIGINT NULL"},
			{"refresh_state", "TEXT NOT NULL DEFAULT ''"},
			{"projection_source_updated_at", "BIGINT NOT NULL DEFAULT 0"},
		} {
			optional := "IF NOT EXISTS "
			if _, err := s.txExecContext(ctx, tx, "ALTER TABLE "+table+" ADD COLUMN "+optional+col.name+" "+col.definition); err != nil {
				return fmt.Errorf("extend Apple session projection %s.%s: %w", table, col.name, err)
			}
		}
	}
	return nil
}

type queryIndex struct{ name, definition string }

func inboxMessageSearchExpression(prefix string) string {
	return "LOWER(" + prefix + "subject || chr(10) || " + prefix + "from_json || chr(10) || " + prefix + "to_json || chr(10) || " + prefix + "cc_json || chr(10) || " + prefix + "search_text || chr(10) || " + prefix + "search_body)"
}

func inboxAliasSearchExpression(prefix string) string {
	return "LOWER(" + prefix + "address || chr(10) || " + prefix + "label)"
}

const queryIndexesAdvisoryLockClass = 69636768

var additiveQueryIndexes = []queryIndex{
	{"pool_clients_active_webhooks_idx", "ON pool_clients(id) WHERE enabled AND webhook_enabled AND webhook_url <> ''"},
	{"account_jobs_account_status_idx", "ON account_jobs(account_id, status, job_type)"},
	{"aliases_normalized_address_idx", "ON aliases(lower(trim(address)))"},
	{"pool_requests_created_at_idx", "ON pool_requests(created_at)"},
	{"pool_webhook_pending_client_idx", "ON pool_webhook_deliveries(client_id) WHERE status IN ('pending', 'sending')"},
	{"pool_leases_client_created_desc_idx", "ON pool_leases(client_id, created_at DESC)"},
	{"pool_leases_client_live_expiry_idx", "ON pool_leases(client_id, state, expires_at) WHERE state IN ('used', 'leased')"},
	{"pool_client_daily_stats_day_utc_idx", "ON pool_client_daily_stats(day_utc)"},
	{"apple_account_sessions_refresh_due_idx", "ON apple_account_sessions(next_refresh_at, account_id) WHERE next_refresh_at IS NOT NULL AND projection_source_updated_at = updated_at"},
	{"apple_web_sessions_refresh_due_idx", "ON apple_web_sessions(next_refresh_at, account_id) WHERE next_refresh_at IS NOT NULL AND projection_source_updated_at = updated_at"},
	{"apple_account_sessions_projection_pending_idx", "ON apple_account_sessions(account_id) WHERE projection_source_updated_at != updated_at OR refresh_state = '' OR (next_refresh_at IS NULL AND refresh_state IN ('healthy', 'retry_wait'))"},
	{"apple_web_sessions_projection_pending_idx", "ON apple_web_sessions(account_id) WHERE projection_source_updated_at != updated_at OR refresh_state = '' OR (next_refresh_at IS NULL AND refresh_state IN ('healthy', 'retry_wait'))"},
	{"pool_members_available_acct_alias_idx", "ON pool_members(account_id, alias_id) WHERE state = 'available'"},
}

var obsoleteQueryIndexes = []string{
	"account_runtime_leases_until_idx",
	"idx_alias_messages_alias_created_msg",
	"account_jobs_ready_idx",
	"idx_account_jobs_due_pending",
	"apple_family_snapshots_checked_idx",
	"aliases_auto_enroll_account_id_idx",
	"aliases_account_id_idx",
	"alias_messages_alias_uid_idx",
	"alias_messages_alias_otp",
	"pool_webhook_deliveries_done_created_idx",
	"account_jobs_status_updated_at_idx",
	"account_jobs_due_active_idx",
	"audit_logs_resource_action_result_created_idx",
	"archived_messages_created_at_idx",
}

type hotTableFillfactor struct {
	table      string
	fillfactor int
}

// Compile-time static whitelist of high-churn tables whose UPDATE paths rely on
// Heap-Only Tuple (HOT) headroom to avoid index write amplification.
var hotTableFillfactors = []hotTableFillfactor{
	{table: "account_runtime_leases", fillfactor: 70},
	{table: "account_jobs", fillfactor: 75},
	{table: "pool_leases", fillfactor: 80},
	{table: "pool_members", fillfactor: 80},
}

// Poll before opening a transaction; waiting SELECTs must not retain snapshots
// that concurrent index creation needs to finish.
func (s *Store) withPostgresMigrationSession(ctx context.Context, run func(*sql.Conn) error) (resultErr error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	for {
		var locked bool
		if err := conn.QueryRowContext(ctx, fmt.Sprintf(`SELECT pg_try_advisory_lock(%d, hashtext(COALESCE(current_schema(), 'public')))`, queryIndexesAdvisoryLockClass)).Scan(&locked); err != nil {
			// Cancellation can hide a successful lock acquisition.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			return fmt.Errorf("lock query index convergence: %w", err)
		}
		if locked {
			break
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait for query index convergence: %w", ctx.Err())
		case <-timer.C:
		}
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, fmt.Sprintf(`SELECT pg_advisory_unlock(%d, hashtext(COALESCE(current_schema(), 'public')))`, queryIndexesAdvisoryLockClass)); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if resultErr == nil {
				resultErr = fmt.Errorf("unlock query index convergence: %w", err)
			}
		}
	}()
	return run(conn)
}

func (s *Store) migratePostgresQueryIndexes(ctx context.Context, conn *sql.Conn) error {
	// Extension installation and its indexes are optional on restricted hosts.
	if _, err := conn.ExecContext(ctx, `DO $$ BEGIN
		CREATE EXTENSION IF NOT EXISTS pg_trgm;
		CREATE INDEX IF NOT EXISTS archived_messages_search_trgm_idx ON archived_messages USING gin ((`+inboxMessageSearchExpression("")+`) gin_trgm_ops);
		CREATE INDEX IF NOT EXISTS aliases_search_trgm_idx ON aliases USING gin ((`+inboxAliasSearchExpression("")+`) gin_trgm_ops);
	EXCEPTION WHEN insufficient_privilege OR undefined_file OR feature_not_supported OR undefined_object THEN NULL;
	END $$;`); err != nil {
		return fmt.Errorf("create optional inbox search indexes: %w", err)
	}
	for _, index := range additiveQueryIndexes {
		var valid bool
		err := conn.QueryRowContext(ctx, `SELECT indisvalid FROM pg_index WHERE indexrelid = to_regclass($1)`, index.name).Scan(&valid)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read query index %s: %w", index.name, err)
		}
		if err == nil && valid {
			continue
		}
		if err == nil && !valid {
			if _, err := conn.ExecContext(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+index.name); err != nil {
				return fmt.Errorf("remove interrupted query index %s: %w", index.name, err)
			}
		}
		if _, err := conn.ExecContext(ctx, "CREATE INDEX CONCURRENTLY IF NOT EXISTS "+index.name+" "+index.definition); err != nil {
			return fmt.Errorf("create query index %s: %w", index.name, err)
		}
	}
	for _, name := range obsoleteQueryIndexes {
		if _, err := conn.ExecContext(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+name); err != nil {
			return fmt.Errorf("drop obsolete query index %s: %w", name, err)
		}
	}
	for _, target := range hotTableFillfactors {
		option := fmt.Sprintf("fillfactor=%d", target.fillfactor)
		var alreadyConfigured bool
		err := conn.QueryRowContext(ctx, `SELECT NOT EXISTS (
			SELECT 1
			FROM pg_class c
			WHERE c.oid = to_regclass($1)
			  AND c.relkind IN ('r', 'p')
			  AND NOT ($2 = ANY(COALESCE(c.reloptions, ARRAY[]::text[])))
		)`, target.table, option).Scan(&alreadyConfigured)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return fmt.Errorf("read table fillfactor %s: %w", target.table, err)
		}
		if alreadyConfigured {
			continue
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s SET (fillfactor = %d)", target.table, target.fillfactor)); err != nil {
			return fmt.Errorf("set table fillfactor %s=%d: %w", target.table, target.fillfactor, err)
		}
	}
	return nil
}
