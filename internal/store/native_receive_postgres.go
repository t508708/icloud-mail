package store

import (
	"context"
	"database/sql"

	"icloud-api/internal/domain"
)

// Extend only the receive-mode checks; unrelated constraints keep their names.
func (s *Store) migrateNativeReceiveChecks(ctx context.Context, tx *sql.Tx) error {
	for _, item := range []struct {
		table, column, values string
		requiredTokens        []string
	}{
		{"accounts", "receive_mode", "'none','imap','webmail','apple_native'", []string{"'none'", "'imap'", "'webmail'", "'apple_native'"}},
		{"account_mail_transports", "transport", "'imap','webmail','apple_native'", []string{"'imap'", "'webmail'", "'apple_native'"}},
		{"apple_alias_creation_candidates", "channel", "'apple_account','icloud_web','apple_native'", []string{"'apple_account'", "'icloud_web'", "'apple_native'"}},
	} {
		name := item.table + "_" + item.column + "_check"
		matched, err := s.pgConstraintContainsAll(ctx, tx, item.table, name, item.requiredTokens...)
		if err != nil {
			return err
		}
		if matched {
			continue
		}
		for _, query := range []string{
			"ALTER TABLE " + item.table + " DROP CONSTRAINT IF EXISTS " + name,
			"ALTER TABLE " + item.table + " ADD CONSTRAINT " + name + " CHECK(" + item.column + " IN (" + item.values + "))",
		} {
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) defaultUnboundReceiveModeTx(ctx context.Context, tx *sql.Tx, accountID int64) (string, error) {
	var eligible bool
	err := s.txQueryRowContext(ctx, tx, `SELECT a.enabled AND
		COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id=a.id),'icloud')='icloud' AND
		EXISTS(SELECT 1 FROM apple_native_sessions ns WHERE ns.account_id=a.id AND ns.status='authenticated'
			AND ns.session_ciphertext<>'' AND LOWER(TRIM(ns.apple_id))=LOWER(TRIM(CASE WHEN TRIM(a.apple_login_id)<>'' THEN a.apple_login_id ELSE a.email END)))
		FROM accounts a WHERE a.id=?`, accountID).Scan(&eligible)
	if err != nil {
		return "", err
	}
	if eligible {
		return domain.ReceiveModeNative, nil
	}
	return domain.ReceiveModeNone, nil
}

func (s *Store) migrateNativeReceiveAccounts(ctx context.Context, tx *sql.Tx) error {
	// Once receiver migration is complete, "none" is an explicit choice.
	rows, err := s.txQueryContext(ctx, tx, `SELECT a.id FROM accounts a
		WHERE a.enabled=TRUE AND a.receiver_migrated=FALSE AND a.receive_mode='none' AND a.receiver_id IS NULL ORDER BY a.id`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		version, err := s.lockAccountVersionForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		mode, err := s.defaultUnboundReceiveModeTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if mode != domain.ReceiveModeNative {
			continue
		}
		identity, err := s.hmeForwardingIdentityTx(ctx, tx, id)
		if err != nil {
			return err
		}
		result, err := s.txExecContext(ctx, tx, `UPDATE accounts SET receive_mode=?,receiver_migrated=TRUE,
			imap_host=?,imap_port=?,imap_username=email WHERE id=? AND updated_at=? AND receiver_migrated=FALSE AND receive_mode='none' AND receiver_id IS NULL`,
			mode, domain.DefaultIMAPHost, domain.DefaultIMAPPort, id, version)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			continue
		}
		next, err := s.bumpAccountVersionTx(ctx, tx, id, version)
		if err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE account_mailbox_settings SET updated_at=? WHERE account_id=?`, next, id); err != nil {
			return err
		}
		if err := s.saveAccountReceiveModeTx(ctx, tx, id, mode, next); err != nil {
			return err
		}
		if err := s.retainHMEForwardingSnapshotTx(ctx, tx, identity); err != nil {
			return err
		}
	}
	return nil
}
