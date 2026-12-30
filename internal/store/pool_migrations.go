package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Pool tables have their own additive migration, independent of upstream v8.
func (s *Store) migratePool(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS pool_lock (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO pool_lock(id, revision) VALUES (1, 0) ON CONFLICT(id) DO NOTHING`,
		`CREATE TABLE IF NOT EXISTS pool_clients (id TEXT PRIMARY KEY, project TEXT NOT NULL UNIQUE,
		 token_hash TEXT NOT NULL UNIQUE, enabled BOOLEAN NOT NULL DEFAULT TRUE, created_at BIGINT NOT NULL)`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS token_ciphertext TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS deleted_at BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'exclusive'`,
		`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS pool_track TEXT NOT NULL DEFAULT 'unclaimed'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_clients_live_project ON pool_clients(project) WHERE deleted_at=0`,
		`ALTER TABLE pool_clients DROP CONSTRAINT IF EXISTS pool_clients_project_key`,
		`CREATE TABLE IF NOT EXISTS pool_accounts (account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		 auto_enroll BOOLEAN NOT NULL DEFAULT FALSE, target INTEGER NOT NULL DEFAULT 0 CHECK(target BETWEEN 0 AND 10000),
		 enroll_after BIGINT NOT NULL DEFAULT 0)`,
		`CREATE TABLE IF NOT EXISTS pool_members (alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		 state TEXT NOT NULL CHECK(state IN ('available','leased','used','paused')), updated_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pool_suspended_members (alias_id BIGINT PRIMARY KEY REFERENCES aliases(id) ON DELETE CASCADE,
		 state TEXT NOT NULL CHECK(state IN ('available','leased','used','paused')), updated_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pool_requests (client_id TEXT NOT NULL REFERENCES pool_clients(id),
		 request_id TEXT NOT NULL, fingerprint TEXT NOT NULL, created_at BIGINT NOT NULL,
		 PRIMARY KEY(client_id, request_id))`,
		`CREATE TABLE IF NOT EXISTS pool_leases (id TEXT PRIMARY KEY, alias_id BIGINT REFERENCES aliases(id) ON DELETE SET NULL,
		 address TEXT NOT NULL, client_id TEXT NOT NULL REFERENCES pool_clients(id), request_id TEXT NOT NULL,
		 state TEXT NOT NULL CHECK(state IN ('leased','used','retiring','retired','released','expired')),
		 lease_mode TEXT NOT NULL DEFAULT 'exclusive',
		 created_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, updated_at BIGINT NOT NULL,
		 FOREIGN KEY(client_id,request_id) REFERENCES pool_requests(client_id,request_id))`,
		`ALTER TABLE pool_leases ADD COLUMN IF NOT EXISTS lease_mode TEXT NOT NULL DEFAULT 'exclusive'`,
		`CREATE TABLE IF NOT EXISTS pool_consumed_addresses (address_normalized TEXT PRIMARY KEY,
		 first_lease_id TEXT NOT NULL DEFAULT '', consumed_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pool_project_aliases (
			client_id TEXT NOT NULL REFERENCES pool_clients(id) ON DELETE CASCADE,
			alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
			created_at BIGINT NOT NULL,
			PRIMARY KEY(client_id,alias_id))`,
		`CREATE INDEX IF NOT EXISTS pool_project_aliases_alias ON pool_project_aliases(alias_id)`,
		`CREATE INDEX IF NOT EXISTS pool_members_available_alias_idx ON pool_members(alias_id) WHERE state='available'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_exclusive_live_lease ON pool_leases(alias_id) WHERE lease_mode='exclusive' AND state IN ('leased','used','retiring')`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_shared_claim_per_project ON pool_leases(client_id, alias_id) WHERE lease_mode='shared' AND alias_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS pool_leases_shared_alias_used_idx ON pool_leases(alias_id, client_id) WHERE lease_mode='shared' AND state='used'`,
		`CREATE INDEX IF NOT EXISTS pool_leases_exclusive_expiry_idx ON pool_leases(state, expires_at) WHERE lease_mode='exclusive' AND state='leased'`,
		`CREATE INDEX IF NOT EXISTS pool_lease_expiry ON pool_leases(state, expires_at)`,
		`CREATE INDEX IF NOT EXISTS pool_lease_request ON pool_leases(client_id, request_id)`,
		`CREATE INDEX IF NOT EXISTS pool_webhook_pending_client_idx ON pool_webhook_deliveries(client_id) WHERE status IN ('pending', 'sending')`,
		`CREATE INDEX IF NOT EXISTS pool_leases_client_created_desc_idx ON pool_leases(client_id, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS pool_leases_client_live_expiry_idx ON pool_leases(client_id, state, expires_at) WHERE state IN ('used', 'leased')`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return fmt.Errorf("migrate mailbox pool: %w", err)
		}
	}
	if err := s.migratePoolLeaseStates(ctx, tx); err != nil {
		return err
	}
	for _, table := range []string{"pool_members", "pool_suspended_members"} {
		for _, column := range [][2]string{{"paused_reason", "TEXT NOT NULL DEFAULT ''"}, {"paused_reason_updated_at", "BIGINT NOT NULL DEFAULT 0"}} {
			if _, err := s.txExecContext(ctx, tx, `ALTER TABLE `+table+` ADD COLUMN IF NOT EXISTS `+column[0]+` `+column[1]); err != nil {
				return fmt.Errorf("migrate pool pause reasons: %w", err)
			}
		}
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS pool_lease_consumed_address
		ON pool_leases(lower(trim(address))) WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')`); err != nil {
		return fmt.Errorf("index consumed pool addresses: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_consumed_addresses(address_normalized,first_lease_id,consumed_at)
		SELECT address_normalized,id,consumed_at FROM (
			SELECT lower(trim(address)) AS address_normalized,id,
			COALESCE(NULLIF(updated_at,0),created_at) AS consumed_at,
			ROW_NUMBER() OVER (PARTITION BY lower(trim(address)) ORDER BY COALESCE(NULLIF(updated_at,0),created_at),id) AS rn
			FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired') AND trim(address)<>''
		) consumed_history WHERE rn=1 ON CONFLICT(address_normalized) DO NOTHING`); err != nil {
		return fmt.Errorf("record historical consumed pool addresses: %w", err)
	}
	if err := s.migratePoolAliasRetirementJobs(ctx, tx); err != nil {
		return err
	}
	if err := s.migratePoolCommercial(ctx, tx); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_suspended_members(alias_id,state,updated_at,paused_reason,paused_reason_updated_at)
		SELECT m.alias_id,`+poolSnapshotMemberStateSQL+`,m.updated_at,m.paused_reason,m.paused_reason_updated_at FROM pool_members m
		JOIN aliases al ON al.id=m.alias_id JOIN accounts a ON a.id=al.account_id
		WHERE a.enabled=FALSE ON CONFLICT(alias_id) DO NOTHING`); err != nil {
		return fmt.Errorf("snapshot disabled-account pool members: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_members WHERE alias_id IN (
		SELECT m.alias_id FROM pool_members m JOIN aliases al ON al.id=m.alias_id
		JOIN accounts a ON a.id=al.account_id WHERE a.enabled=FALSE)`); err != nil {
		return fmt.Errorf("remove disabled-account pool members: %w", err)
	}
	return nil
}

// Existing counters stay on stripe zero. Only replace the legacy two-column key.
func (s *Store) migratePoolDailyStatsStripes(ctx context.Context, tx *sql.Tx) error {
	if _, err := s.txExecContext(ctx, tx, `ALTER TABLE pool_client_daily_stats
		ADD COLUMN IF NOT EXISTS stripe SMALLINT NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("add pool daily stats stripe: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `DO $$
	DECLARE pk_name text;
	BEGIN
		SELECT conname INTO pk_name FROM pg_constraint
		WHERE conrelid = 'pool_client_daily_stats'::regclass AND contype = 'p'
		  AND array_length(conkey, 1) = 2;
		IF pk_name IS NOT NULL THEN
			EXECUTE format('ALTER TABLE pool_client_daily_stats DROP CONSTRAINT %I,
				ADD CONSTRAINT %I PRIMARY KEY (client_id, day_utc, stripe)', pk_name, pk_name);
		END IF;
	END $$`); err != nil {
		return fmt.Errorf("upgrade pool daily stats primary key: %w", err)
	}
	return nil
}

func (s *Store) migratePoolLeaseStates(ctx context.Context, tx *sql.Tx) error {

	if _, err := s.txExecContext(ctx, tx, `DO $$
	DECLARE constraint_name text;
	BEGIN
		SELECT conname INTO constraint_name FROM pg_constraint
		WHERE conrelid = 'pool_leases'::regclass AND contype = 'c'
		  AND pg_get_constraintdef(oid) LIKE '%state%';
		IF constraint_name IS NOT NULL THEN
			EXECUTE format('ALTER TABLE pool_leases DROP CONSTRAINT %I', constraint_name);
		END IF;
	END $$`); err != nil {
		return fmt.Errorf("replace PostgreSQL pool lease state check: %w", err)
	}
	for _, query := range []string{
		`ALTER TABLE pool_leases DROP CONSTRAINT IF EXISTS pool_leases_state_check`,
		`ALTER TABLE pool_leases ADD CONSTRAINT pool_leases_state_check CHECK(state IN ('leased','used','retiring','retired','released','expired'))`,
		`DROP INDEX IF EXISTS pool_one_live_lease`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_exclusive_live_lease ON pool_leases(alias_id) WHERE lease_mode='exclusive' AND state IN ('leased','used','retiring')`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_shared_claim_per_project ON pool_leases(client_id, alias_id) WHERE lease_mode='shared' AND alias_id IS NOT NULL`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return fmt.Errorf("upgrade PostgreSQL pool lease states: %w", err)
		}
	}
	return nil
}

func (s *Store) migratePoolAliasRetirementJobs(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS pool_alias_retirement_jobs (
			operation_id TEXT PRIMARY KEY, client_id TEXT NOT NULL REFERENCES pool_clients(id), project TEXT NOT NULL,
			fingerprint TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('queued','running','completed','review','interrupted')),
			request_id TEXT NOT NULL, created_at BIGINT NOT NULL, updated_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS pool_alias_retirement_job_items (
			operation_id TEXT NOT NULL REFERENCES pool_alias_retirement_jobs(operation_id) ON DELETE CASCADE,
			ordinal INTEGER NOT NULL, alias_id BIGINT NOT NULL, lease_id TEXT NOT NULL REFERENCES pool_leases(id),
			account_id BIGINT NOT NULL, address TEXT NOT NULL,
			state TEXT NOT NULL CHECK(state IN ('retiring','retired','used','review')),
			result_code TEXT NOT NULL DEFAULT '', result_message TEXT NOT NULL DEFAULT '', updated_at BIGINT NOT NULL,
			PRIMARY KEY(operation_id, ordinal), UNIQUE(operation_id, lease_id))`,
		// A retired or explicitly failed lease remains historical, so this is a
		// lookup index rather than a global uniqueness rule. State='retiring'
		// itself prevents a second live retirement from being accepted.
		`DROP INDEX IF EXISTS pool_retirement_one_job_per_lease`,
		`CREATE INDEX IF NOT EXISTS pool_retirement_lease_lookup ON pool_alias_retirement_job_items(lease_id)`,
		`CREATE INDEX IF NOT EXISTS pool_retirement_job_client ON pool_alias_retirement_jobs(client_id, updated_at)`,
		`CREATE INDEX IF NOT EXISTS pool_retirement_job_status_updated ON pool_alias_retirement_jobs(status, updated_at, operation_id)`,
		`CREATE INDEX IF NOT EXISTS pool_retirement_item_observation ON pool_alias_retirement_job_items(operation_id, state)`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return fmt.Errorf("migrate pool alias retirement jobs: %w", err)
		}
	}
	return nil
}

// migrateSharedPoolRedesign adds the consumer-decided exclusive/shared track
// columns and partial unique indexes, and backfills legacy pool_project_aliases
// links into the unified pool_leases ledger.
func (s *Store) migrateSharedPoolRedesign(ctx context.Context, tx *sql.Tx) error {
	for _, query := range []string{
		`ALTER TABLE aliases ADD COLUMN IF NOT EXISTS pool_track TEXT NOT NULL DEFAULT 'unclaimed'`,
		`ALTER TABLE aliases DROP CONSTRAINT IF EXISTS aliases_pool_track_check`,
		`ALTER TABLE aliases ADD CONSTRAINT aliases_pool_track_check CHECK(pool_track IN ('unclaimed','exclusive','shared'))`,
		`CREATE INDEX IF NOT EXISTS aliases_pool_track_shared_idx ON aliases(account_id, id) WHERE enabled=TRUE AND pool_track IN ('unclaimed','shared')`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS mode TEXT NOT NULL DEFAULT 'exclusive'`,
		`ALTER TABLE pool_clients DROP CONSTRAINT IF EXISTS pool_clients_mode_check`,
		`ALTER TABLE pool_clients ADD CONSTRAINT pool_clients_mode_check CHECK(mode IN ('exclusive','shared'))`,
		`ALTER TABLE pool_leases ADD COLUMN IF NOT EXISTS lease_mode TEXT NOT NULL DEFAULT 'exclusive'`,
		`ALTER TABLE pool_leases DROP CONSTRAINT IF EXISTS pool_leases_lease_mode_check`,
		`ALTER TABLE pool_leases ADD CONSTRAINT pool_leases_lease_mode_check CHECK(lease_mode IN ('exclusive','shared'))`,
		`DROP INDEX IF EXISTS pool_one_live_lease`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_exclusive_live_lease ON pool_leases(alias_id) WHERE lease_mode='exclusive' AND state IN ('leased','used','retiring')`,
		`CREATE UNIQUE INDEX IF NOT EXISTS pool_one_shared_claim_per_project ON pool_leases(client_id, alias_id) WHERE lease_mode='shared' AND alias_id IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS pool_leases_shared_alias_used_idx ON pool_leases(alias_id, client_id) WHERE lease_mode='shared' AND state='used'`,
		`CREATE INDEX IF NOT EXISTS pool_leases_exclusive_expiry_idx ON pool_leases(state, expires_at) WHERE lease_mode='exclusive' AND state='leased'`,
		`DROP INDEX IF EXISTS pool_lease_consumed_address`,
		`CREATE INDEX IF NOT EXISTS pool_lease_consumed_address ON pool_leases(lower(trim(address))) WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired')`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return fmt.Errorf("migrate shared pool redesign schema: %w", err)
		}
	}

	nowTS := timestamp(s.now())
	// 1. Mark aliases that have shared links or shared leases as shared track.
	if _, err := s.txExecContext(ctx, tx, `UPDATE aliases al SET pool_track='shared'
		WHERE al.pool_track<>'shared' AND (
			EXISTS (SELECT 1 FROM pool_project_aliases p WHERE p.alias_id=al.id)
			OR EXISTS (SELECT 1 FROM pool_leases l WHERE l.alias_id=al.id AND l.lease_mode='shared')
		)`); err != nil {
		return fmt.Errorf("backfill shared pool track: %w", err)
	}
	// 2. Pause available exclusive members for aliases already on shared track.
	for _, tbl := range []string{"pool_members", "pool_suspended_members"} {
		if _, err := s.txExecContext(ctx, tx, `UPDATE `+tbl+` m SET state='paused', updated_at=?, paused_reason='shared_lease', paused_reason_updated_at=?
			FROM aliases al WHERE al.id=m.alias_id AND al.pool_track='shared' AND m.state='available'`, nowTS, nowTS); err != nil {
			return fmt.Errorf("pause shared track %s: %w", tbl, err)
		}
	}
	// 3. Upgrade legacy shared projects to mode='shared', migrate pool_project_aliases
	// into unified shared pool_leases, and clear migrated legacy link rows.
	if _, err := s.txExecContext(ctx, tx, `UPDATE pool_clients c SET mode='shared'
		WHERE c.mode<>'shared' AND EXISTS (SELECT 1 FROM pool_project_aliases p WHERE p.client_id=c.id)`); err != nil {
		return fmt.Errorf("upgrade legacy shared pool clients: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_requests(client_id,request_id,fingerprint,created_at)
		SELECT DISTINCT p.client_id,'migrated_shared_' || p.client_id,'{"migrated":"pool_project_aliases"}',CAST(? AS BIGINT)
		FROM pool_project_aliases p
		JOIN pool_clients c ON c.id=p.client_id
		ON CONFLICT(client_id,request_id) DO NOTHING`, nowTS); err != nil {
		return fmt.Errorf("seed migrated shared pool requests: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_leases(id,alias_id,address,client_id,request_id,state,lease_mode,created_at,expires_at,updated_at)
		SELECT 'shl_' || substr(md5(p.client_id || ':' || p.alias_id::text), 1, 24),
			p.alias_id, al.address, p.client_id, 'migrated_shared_' || p.client_id,
			'used', 'shared', COALESCE(NULLIF(p.created_at,0), CAST(? AS BIGINT)), 0, COALESCE(NULLIF(p.created_at,0), CAST(? AS BIGINT))
		FROM pool_project_aliases p
		JOIN aliases al ON al.id=p.alias_id
		WHERE NOT EXISTS (
			SELECT 1 FROM pool_leases existing
			WHERE existing.client_id=p.client_id AND existing.alias_id=p.alias_id AND existing.lease_mode='shared'
		)
		ON CONFLICT DO NOTHING`, nowTS, nowTS); err != nil {
		return fmt.Errorf("migrate legacy project aliases into shared leases: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_project_aliases p
		WHERE EXISTS (
			SELECT 1 FROM pool_leases l
			WHERE l.client_id=p.client_id AND l.alias_id=p.alias_id AND l.lease_mode='shared'
		)`); err != nil {
		return fmt.Errorf("clean migrated legacy project aliases: %w", err)
	}
	// 4. Mark remaining exclusively leased/consumed aliases as exclusive track.
	if _, err := s.txExecContext(ctx, tx, `UPDATE aliases al SET pool_track='exclusive'
		WHERE al.pool_track='unclaimed' AND (
			EXISTS (SELECT 1 FROM pool_leases l WHERE l.alias_id=al.id AND l.lease_mode='exclusive' AND l.state IN ('leased','used','retiring','retired'))
			OR EXISTS (SELECT 1 FROM pool_consumed_addresses c WHERE c.address_normalized=lower(trim(al.address)))
		)`); err != nil {
		return fmt.Errorf("backfill exclusive pool track: %w", err)
	}
	return nil
}
