package store

import (
	"context"
	"database/sql"
	"fmt"
)

// Call after migrateMailTransport and migrateAccountAutoLogin on both databases.
func (s *Store) migrateAccountReceiveIdentity(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []struct {
		name    string
		columns []struct{ name, definition string }
	}{
		{"accounts", []struct{ name, definition string }{
			{"account_role", "TEXT NOT NULL DEFAULT 'primary' CHECK(account_role IN ('primary','member'))"},
			{"receiver_id", "BIGINT REFERENCES mail_receivers(id) ON DELETE RESTRICT"},
			{"receiver_migrated", "BOOLEAN NOT NULL DEFAULT FALSE"},
			{"apple_login_id", "TEXT NOT NULL DEFAULT ''"},
			{"receive_mode", "TEXT NOT NULL DEFAULT 'imap' CHECK(receive_mode IN ('none','imap','webmail','apple_native'))"},
		}},
		{"account_auto_login_configs", []struct{ name, definition string }{
			{"code_source", "TEXT NOT NULL DEFAULT 'external_url' CHECK(code_source IN ('external_url','trusted_device_local'))"},
		}},
	} {
		for _, col := range table.columns {
			var present bool
			if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns
				WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?)`, table.name, col.name).Scan(&present); err != nil {
				return err
			}
			if present {
				continue
			}
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table.name+" ADD COLUMN "+col.name+" "+col.definition); err != nil {
				return fmt.Errorf("migrate %s.%s: %w", table.name, col.name, err)
			}
			if table.name == "accounts" && col.name == "receive_mode" {
				if _, err := tx.ExecContext(ctx, `UPDATE accounts SET receive_mode = COALESCE(
					(SELECT transport FROM account_mail_transports WHERE account_id = accounts.id), 'imap')`); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
