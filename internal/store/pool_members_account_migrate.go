package store

import (
	"context"
	"database/sql"
	"fmt"
)

// migratePoolMembersAccountID (Revision 41) denormalizes aliases.account_id
// onto pool_members so ClaimPool can perform per-account partial index scans
// via pool_members_available_acct_alias_idx without joining aliases first.
// Concurrent index creation runs outside transactions via additiveQueryIndexes.
func (s *Store) migratePoolMembersAccountID(ctx context.Context, tx *sql.Tx) error {
	statements := []string{
		`ALTER TABLE pool_members ADD COLUMN IF NOT EXISTS account_id BIGINT`,
		`UPDATE pool_members m
		 SET account_id = al.account_id
		 FROM aliases al
		 WHERE al.id = m.alias_id AND (m.account_id IS NULL OR m.account_id = 0)`,
		`DO $$
		BEGIN
			IF EXISTS (
				SELECT 1
				FROM pg_attribute
				WHERE attrelid = to_regclass(format('%I.pool_members', current_schema()))
				  AND attname = 'account_id'
				  AND NOT attnotnull
			) AND NOT EXISTS (SELECT 1 FROM pool_members WHERE account_id IS NULL) THEN
				ALTER TABLE pool_members ALTER COLUMN account_id SET NOT NULL;
			END IF;
		END $$`,
		poolMembersSyncAccountIDSQL,
		`DROP TRIGGER IF EXISTS pool_members_sync_account_id_trg ON pool_members`,
		`CREATE TRIGGER pool_members_sync_account_id_trg
		BEFORE INSERT OR UPDATE OF alias_id, account_id ON pool_members
		FOR EACH ROW
		EXECUTE FUNCTION pool_members_sync_account_id_fn()`,
		aliasesCascadePoolMembersAccountIDSQL,
		`DROP TRIGGER IF EXISTS aliases_cascade_pool_members_account_id_trg ON aliases`,
		`CREATE TRIGGER aliases_cascade_pool_members_account_id_trg
		AFTER UPDATE OF account_id ON aliases
		FOR EACH ROW
		WHEN (OLD.account_id IS DISTINCT FROM NEW.account_id)
		EXECUTE FUNCTION aliases_cascade_pool_members_account_id_fn()`,
	}
	for _, stmt := range statements {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate pool_members account_id: %w", err)
		}
	}
	return nil
}

// pg_restore can fire these triggers with an empty search_path.
const poolMembersSyncAccountIDSQL = `CREATE OR REPLACE FUNCTION pool_members_sync_account_id_fn()
		RETURNS trigger AS $fn$
		BEGIN
			IF NEW.account_id IS NULL OR NEW.account_id <= 0 OR (TG_OP = 'UPDATE' AND NEW.alias_id <> OLD.alias_id) THEN
				EXECUTE format('SELECT account_id FROM %I.aliases WHERE id = $1', TG_TABLE_SCHEMA)
					INTO NEW.account_id USING NEW.alias_id;
			END IF;
			RETURN NEW;
		END;
		$fn$ LANGUAGE plpgsql`

const aliasesCascadePoolMembersAccountIDSQL = `CREATE OR REPLACE FUNCTION aliases_cascade_pool_members_account_id_fn()
		RETURNS trigger AS $fn$
		BEGIN
			EXECUTE format('UPDATE %I.pool_members SET account_id = $1 WHERE alias_id = $2', TG_TABLE_SCHEMA)
				USING NEW.account_id, NEW.id;
			RETURN NEW;
		END;
		$fn$ LANGUAGE plpgsql`

func (s *Store) migratePoolMembersSyncTriggersSchemaSafe(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{poolMembersSyncAccountIDSQL, aliasesCascadePoolMembersAccountIDSQL} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("refresh schema-safe pool member triggers: %w", err)
		}
	}
	return nil
}
