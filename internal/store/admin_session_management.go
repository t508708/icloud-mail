package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
)

var ErrCurrentAdminSession = errors.New("CURRENT_SESSION")

type AdminSessionInfo struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	ClientIP  string    `json:"client_ip"`
	UserAgent string    `json:"user_agent"`
	IsCurrent bool      `json:"is_current"`
}

func sessionMetadataText(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

func (s *Store) ListOwnAdminSessions(ctx context.Context, adminID int64, currentHash []byte) ([]AdminSessionInfo, error) {
	rows, err := s.queryContext(ctx, `SELECT s.display_id,s.created_at,s.expires_at,s.client_ip,s.user_agent,s.token_hash=?
		FROM admin_sessions s JOIN admins a ON a.id=s.admin_id AND a.password_version=s.password_version
		WHERE s.admin_id=? AND s.expires_at>? AND a.disabled=FALSE
		AND EXISTS(SELECT 1 FROM admin_sessions current_session WHERE current_session.token_hash=? AND current_session.admin_id=a.id AND current_session.password_version=a.password_version AND current_session.expires_at>?)
		ORDER BY s.created_at DESC,s.display_id`, currentHash, adminID, timestamp(s.now()), currentHash, timestamp(s.now()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AdminSessionInfo{}
	for rows.Next() {
		var item AdminSessionInfo
		var created, expires int64
		if err := rows.Scan(&item.ID, &created, &expires, &item.ClientIP, &item.UserAgent, &item.IsCurrent); err != nil {
			return nil, err
		}
		item.CreatedAt = timeFromTimestamp(created)
		item.ExpiresAt = timeFromTimestamp(expires)
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) RevokeOwnAdminSession(ctx context.Context, adminID int64, currentHash []byte, displayID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Serialize owner changes and recheck the caller after acquiring the lock.
	if _, err = s.txExecContext(ctx, tx, `UPDATE admins SET id=id WHERE id=?`, adminID); err != nil {
		return err
	}
	query := `SELECT s.display_id FROM admin_sessions s JOIN admins a ON a.id=s.admin_id AND a.password_version=s.password_version WHERE s.token_hash=? AND s.admin_id=? AND s.expires_at>? AND a.disabled=FALSE`
	query += ` FOR UPDATE OF s`
	var currentID string
	err = s.txQueryRowContext(ctx, tx, query, currentHash, adminID, timestamp(s.now())).Scan(&currentID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrCredentialsChanged
	}
	if err != nil {
		return err
	}
	if currentID == displayID {
		return ErrCurrentAdminSession
	}
	result, err := s.txExecContext(ctx, tx, `DELETE FROM admin_sessions WHERE display_id=? AND admin_id=? AND expires_at>? AND password_version=(SELECT password_version FROM admins WHERE id=?)`, displayID, adminID, timestamp(s.now()), adminID)
	if err != nil {
		return err
	}
	if err = requireAffected(result, "session"); err != nil {
		return err
	}
	return tx.Commit()
}
