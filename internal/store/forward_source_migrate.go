package store

import (
	"context"
	"database/sql"
)

func (s *Store) hasSourceColumnTx(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	var present bool
	err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=? AND column_name=?)`, table, column).Scan(&present)
	return present, err
}

func (s *Store) migrateForwardSources(ctx context.Context, tx *sql.Tx) error {
	present, err := s.hasSourceColumnTx(ctx, tx, "archived_messages", "source_receiver_id")
	if err != nil {
		return err
	}
	archiveMigrating := !present
	if !present {
		for _, query := range []string{
			`ALTER TABLE archived_messages ADD COLUMN source_receiver_id BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE archived_messages ADD COLUMN source_version BIGINT NOT NULL DEFAULT 0`,
			`ALTER TABLE archived_messages DROP CONSTRAINT IF EXISTS archived_messages_account_id_uid_validity_upstream_uid_key`,
			`CREATE UNIQUE INDEX archived_messages_source_identity ON archived_messages(account_id,source_receiver_id,source_version,uid_validity,upstream_uid)`,
		} {
			if _, err = tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	for _, column := range []string{"source_receiver_id", "source_version"} {
		present, err := s.hasSourceColumnTx(ctx, tx, "latest_messages", column)
		if err != nil {
			return err
		}
		if !present {
			if _, err = tx.ExecContext(ctx, "ALTER TABLE latest_messages ADD COLUMN "+column+" BIGINT NOT NULL DEFAULT 0"); err != nil {
				return err
			}
		}
	}
	// Mark only unassigned historical rows. Later receiver switches preserve
	// the original provenance rather than relabelling old mail.
	if archiveMigrating {
		if _, err = s.txExecContext(ctx, tx, `UPDATE archived_messages SET source_receiver_id=COALESCE((SELECT receiver_id FROM accounts WHERE id=archived_messages.account_id),0),source_version=COALESCE((SELECT r.source_version FROM accounts a JOIN mail_receivers r ON r.id=a.receiver_id WHERE a.id=archived_messages.account_id),0)`); err != nil {
			return err
		}
		if _, err = s.txExecContext(ctx, tx, `UPDATE latest_messages SET source_receiver_id=COALESCE((SELECT a.receiver_id FROM aliases al JOIN accounts a ON a.id=al.account_id WHERE al.id=latest_messages.alias_id),0),source_version=COALESCE((SELECT r.source_version FROM aliases al JOIN accounts a ON a.id=al.account_id JOIN mail_receivers r ON r.id=a.receiver_id WHERE al.id=latest_messages.alias_id),0)`); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS receiver_consumed_messages(
		alias_id BIGINT NOT NULL REFERENCES aliases(id) ON DELETE CASCADE,
		receiver_id BIGINT NOT NULL,source_version BIGINT NOT NULL,uid_validity BIGINT NOT NULL,uid BIGINT NOT NULL,consumed_at BIGINT NOT NULL,
		PRIMARY KEY(alias_id,receiver_id,source_version,uid_validity,uid))`)
	if err != nil {
		return err
	}
	if archiveMigrating {
		if _, err = s.txExecContext(ctx, tx, `INSERT INTO receiver_consumed_messages(alias_id,receiver_id,source_version,uid_validity,uid,consumed_at)
			SELECT c.alias_id,COALESCE(a.receiver_id,0),COALESCE(r.source_version,0),c.uid_validity,c.uid,c.consumed_at FROM consumed_messages c JOIN aliases al ON al.id=c.alias_id JOIN accounts a ON a.id=al.account_id LEFT JOIN mail_receivers r ON r.id=a.receiver_id WHERE TRUE
			ON CONFLICT(alias_id,receiver_id,source_version,uid_validity,uid) DO NOTHING`); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS receiver_seen_tasks(
		account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		receiver_id BIGINT NOT NULL REFERENCES mail_receivers(id) ON DELETE CASCADE,
		source_version BIGINT NOT NULL,uid_validity BIGINT NOT NULL,uid BIGINT NOT NULL,created_at BIGINT NOT NULL,
		PRIMARY KEY(account_id,receiver_id,source_version,uid_validity,uid))`)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO receiver_seen_tasks(account_id,receiver_id,source_version,uid_validity,uid,created_at)
		SELECT t.account_id,r.id,r.source_version,t.uid_validity,t.uid,t.created_at FROM imap_seen_tasks t JOIN accounts a ON a.id=t.account_id JOIN mail_receivers r ON r.id=a.receiver_id
		WHERE r.receiver_type='imap' AND r.owner_account_id=a.id
		ON CONFLICT(account_id,receiver_id,source_version,uid_validity,uid) DO NOTHING`)
	return err
}
