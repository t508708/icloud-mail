package store

import (
	"context"
	"database/sql"
)

// Explicit channel demand is additive to schema v8 on both supported databases.
func (s *Store) migrateAccountAutoLoginDemand(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `ALTER TABLE account_auto_login_states ADD COLUMN IF NOT EXISTS demanded_at BIGINT`)
	return err
}
