package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
)

func newSessionDisplayID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Store) migrateAdminSessionMetadata(ctx context.Context, tx *sql.Tx) error {
	for _, col := range []struct{ table, name, declaration string }{
		{"admins", "email", "TEXT NOT NULL DEFAULT ''"},
		{"admins", "last_login_at", "BIGINT"},
		{"admins", "password_updated_at", "BIGINT"},
		{"admin_sessions", "display_id", "TEXT"},
		{"admin_sessions", "client_ip", "TEXT NOT NULL DEFAULT ''"},
		{"admin_sessions", "user_agent", "TEXT NOT NULL DEFAULT ''"},
	} {
		present, err := s.hasSourceColumnTx(ctx, tx, col.table, col.name)
		if err != nil {
			return err
		}
		if !present {
			if _, err := s.txExecContext(ctx, tx, "ALTER TABLE "+col.table+" ADD COLUMN "+col.name+" "+col.declaration); err != nil {
				return err
			}
		}
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT token_hash FROM admin_sessions WHERE display_id IS NULL OR display_id=''`)
	if err != nil {
		return err
	}
	var tokens [][]byte
	for rows.Next() {
		var token []byte
		if err := rows.Scan(&token); err != nil {
			rows.Close()
			return err
		}
		tokens = append(tokens, token)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, token := range tokens {
		id, err := newSessionDisplayID()
		if err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `UPDATE admin_sessions SET display_id=? WHERE token_hash=?`, id, token); err != nil {
			return err
		}
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE UNIQUE INDEX IF NOT EXISTS admin_sessions_display_id_idx ON admin_sessions(display_id)`); err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE admins SET password_updated_at=created_at WHERE password_updated_at IS NULL`)
	if err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE admins SET last_login_at=(SELECT MAX(created_at) FROM admin_sessions WHERE admin_id=admins.id) WHERE last_login_at IS NULL`)
	return err
}
