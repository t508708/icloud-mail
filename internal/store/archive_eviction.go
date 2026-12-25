package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (s *Store) reconcileArchiveEvictionIntents(ctx context.Context) error {
	if s.mailArchiveDir == "" {
		return nil
	}
	for {
		rows, err := s.queryContext(ctx, `SELECT message_id FROM archive_eviction_intents ORDER BY message_id LIMIT 128`)
		if err != nil {
			return err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		readErr := rows.Err()
		_ = rows.Close()
		if readErr != nil {
			return readErr
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			if _, err := s.finishArchiveEvictionIntent(ctx, id); err != nil {
				return err
			}
		}
	}
}

func (s *Store) stageArchiveEvictionIntent(ctx context.Context, id, accountID, version int64, path, digest string, syncedAt, aliasLinks int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if accountID > 0 {
		if lockErr := s.lockAccountForUpdate(ctx, tx, accountID); lockErr != nil {
			if errors.Is(lockErr, ErrNotFound) {
				return false, nil
			}
			return false, lockErr
		}
	}
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO archive_eviction_intents(message_id,content_version,content_path,content_bytes,content_sha256,created_at)
		SELECT id,content_version,content_path,content_bytes,content_sha256,? FROM archived_messages
		WHERE id=? AND content_state='available' AND content_version=? AND content_path=? AND content_sha256=?
		  AND synced_at=?
		  AND (SELECT COUNT(*) FROM alias_messages am WHERE am.message_id = archived_messages.id) = ?
		ON CONFLICT(message_id) DO NOTHING`,
		timestamp(s.now()), id, version, path, digest, syncedAt, aliasLinks,
	); err != nil {
		return false, err
	}
	var exists int
	if err := s.txQueryRowContext(ctx, tx, `SELECT 1 FROM archive_eviction_intents WHERE message_id = ?`, id).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.archiveUsageKnown.Store(false)
	return true, nil
}

func (s *Store) finishArchiveEvictionIntent(ctx context.Context, id int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var version, size int64
	var relative, digest string
	err = s.txQueryRowContext(ctx, tx, `SELECT content_version,content_path,content_bytes,content_sha256 FROM archive_eviction_intents WHERE message_id=?`, id).Scan(&version, &relative, &size, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if relative != "" {
		if _, ok := s.safeArchivePath(relative); !ok {
			return false, fmt.Errorf("evict archived content %d: unsafe content path", id)
		}
	}
	var accountID int64
	if accErr := s.txQueryRowContext(ctx, tx, `SELECT account_id FROM archived_messages WHERE id = ?`, id).Scan(&accountID); accErr == nil && accountID > 0 {
		if lockErr := s.lockAccountForUpdate(ctx, tx, accountID); lockErr != nil && !errors.Is(lockErr, ErrNotFound) {
			return false, lockErr
		}
	} else if accErr != nil && !errors.Is(accErr, sql.ErrNoRows) {
		return false, accErr
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE archived_messages SET content_path='',content_sha256='',content_state='evicted'
		WHERE id=? AND content_state='available' AND content_version=? AND content_path=? AND content_sha256=?`, id, version, relative, digest)
	if err != nil {
		return false, err
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM archive_eviction_intents WHERE message_id=? AND content_version=? AND content_path=? AND content_sha256=?`, id, version, relative, digest); err != nil {
		return false, err
	}
	if relative != "" {
		if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO archive_file_gc_intents(content_path,account_id,content_version,content_bytes,content_sha256,created_at)
			VALUES(?,?,?,?,?,?)
			ON CONFLICT(content_path) DO NOTHING`,
			relative, accountID, version, size, digest, timestamp(s.now()),
		); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.archiveUsageKnown.Store(false)
	changed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if relative != "" {
		if gcErr := s.finishArchiveFileGCIntent(ctx, relative); gcErr != nil {
			return changed > 0, gcErr
		}
	}
	return changed > 0, nil
}
