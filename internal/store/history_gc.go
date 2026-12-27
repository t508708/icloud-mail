package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"
)

const (
	poolUsedLeaseHistoryRetention = 95 * 24 * time.Hour
	poolRequestArchiveBatchSize   = 500
)

const archivablePoolRequestPredicateSQL = `pr.created_at < ?
	AND NOT EXISTS (
		SELECT 1 FROM pool_leases l
		WHERE l.client_id = pr.client_id
		  AND l.request_id = pr.request_id
		  AND NOT (
			(l.state IN ('expired', 'released')
			 AND (CASE WHEN l.state='expired' THEN l.expires_at ELSE l.updated_at END) < ?)
			OR (
				l.state = 'retired'
				AND pr.created_at < ?
				AND COALESCE(NULLIF(l.updated_at, 0), l.created_at) < ?
				AND NOT EXISTS (
					SELECT 1 FROM pool_alias_retirement_job_items i
					WHERE i.lease_id = l.id
				)
			)
			OR (
				l.state = 'used'
				AND l.alias_id IS NULL
				AND pr.created_at < ?
				AND COALESCE(NULLIF(l.updated_at, 0), l.created_at) < ?
				AND NOT EXISTS (
					SELECT 1 FROM pool_alias_retirement_job_items i
					WHERE i.lease_id = l.id
				)
				AND NOT EXISTS (
					SELECT 1 FROM pool_clients c
					WHERE c.id = l.client_id
					  AND c.enabled = TRUE
				)
				AND NOT EXISTS (
					SELECT 1 FROM credential_publish_leases cpl
					WHERE cpl.expires_at > ?
					  AND (
						cpl.scope = '*'
						OR cpl.scope = ('client:' || l.client_id)
						OR (l.alias_id IS NOT NULL AND cpl.scope = ('alias:' || CAST(l.alias_id AS TEXT)))
					  )
				)
				AND NOT EXISTS (
					SELECT 1 FROM pool_webhook_deliveries wd
					WHERE wd.client_id = l.client_id
					  AND wd.status IN ('pending', 'sending')
					  AND (
						wd.alias_id = 0
						OR (l.alias_id IS NOT NULL AND wd.alias_id = l.alias_id)
						OR (l.alias_id IS NULL AND NOT EXISTS (SELECT 1 FROM aliases al WHERE al.id = wd.alias_id))
					  )
				)
			)
		  )
	)`

const postgresArchivePoolRequestsCTE = `WITH batch AS (
	SELECT pr.client_id, pr.request_id
	FROM pool_requests pr
	WHERE ` + archivablePoolRequestPredicateSQL + `
	ORDER BY pr.client_id, pr.request_id
	LIMIT 500 FOR UPDATE OF pr SKIP LOCKED
),
consumed_candidates AS (
	SELECT
		lower(trim(l.address)) AS address_normalized,
		l.id AS first_lease_id,
		COALESCE(NULLIF(l.updated_at, 0), l.created_at) AS consumed_at,
		ROW_NUMBER() OVER (
			PARTITION BY lower(trim(l.address))
			ORDER BY COALESCE(NULLIF(l.updated_at, 0), l.created_at), l.id
		) AS rn
	FROM pool_leases l
	JOIN batch b ON b.client_id = l.client_id AND b.request_id = l.request_id
	WHERE l.state IN ('used', 'retired') AND trim(l.address) <> ''
),
ins AS (
	INSERT INTO pool_consumed_addresses(address_normalized, first_lease_id, consumed_at)
	SELECT address_normalized, first_lease_id, consumed_at
	FROM consumed_candidates
	WHERE rn = 1
	ON CONFLICT(address_normalized) DO NOTHING
),
del_leases AS (
	DELETE FROM pool_leases l
	USING batch b
	WHERE l.client_id = b.client_id AND l.request_id = b.request_id
)
DELETE FROM pool_requests pr
USING batch b
WHERE pr.client_id = b.client_id AND pr.request_id = b.request_id`

func (s *Store) deleteHistoryBatches(ctx context.Context, query string, args ...any) error {
	for {
		result, err := s.execContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
	}
}

func (s *Store) pruneCompletePoolRequests(ctx context.Context, cutoff int64) error {
	now := s.now().UTC()
	// Preserve lease intervals for the 90-day reporting window.
	cutoff = min(cutoff, timestamp(now.Add(-poolUsedLeaseHistoryRetention)))
	return s.prunePoolRequestHistory(
		ctx,
		cutoff,
		timestamp(now.Add(-poolUsedLeaseHistoryRetention)),
		timestamp(now),
	)
}

func (s *Store) prunePoolRequestHistory(ctx context.Context, shortCutoff, usedCutoff, nowTS int64) error {
	predicateArgs := []any{
		shortCutoff,
		shortCutoff,
		usedCutoff,
		usedCutoff,
		usedCutoff,
		usedCutoff,
		nowTS,
	}
	for {
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
		if err != nil {
			return err
		}
		var deleted int64
		var result sql.Result
		var locked bool
		if err = s.txQueryRowContext(ctx, tx, "SELECT pg_try_advisory_xact_lock($1::bigint)", poolHistoryGate).Scan(&locked); err != nil {
			_ = tx.Rollback()
			return err
		}
		if !locked {
			_ = tx.Rollback()
			return nil
		}
		unlockLocal, busyScope := s.LockLocalPublishScopesForMutation([]string{"*"})
		if busyScope != "" {
			_ = tx.Rollback()
			return nil
		}
		if foreignBusy, foreignErr := s.checkForeignFastPathLeaseTx(ctx, tx); foreignErr != nil {
			_ = tx.Rollback()
			unlockLocal()
			return foreignErr
		} else if foreignBusy {
			_ = tx.Rollback()
			unlockLocal()
			return nil
		}
		result, err = s.txExecContext(ctx, tx, postgresArchivePoolRequestsCTE, predicateArgs...)
		if err == nil {
			deleted, err = result.RowsAffected()
		}
		if err != nil {
			_ = tx.Rollback()
			unlockLocal()
			return err
		}
		if err := tx.Commit(); err != nil {
			unlockLocal()
			return err
		}
		unlockLocal()
		if deleted < poolRequestArchiveBatchSize {
			return nil
		}
	}
}

func (s *Store) pruneTerminalAccountJobs(ctx context.Context) error {
	predicate := `status IN ('completed','failed','cancelled') AND updated_at<?
		AND NOT ((dedupe_key LIKE 'runtime:%' OR dedupe_key LIKE 'runtime-restore:%') AND EXISTS(
			SELECT 1 FROM account_runtime_leases l WHERE l.account_id=account_jobs.account_id AND l.owner_epoch=account_jobs.owner_epoch AND l.lease_until>?))`
	cutoff, now := s.now().Add(-90*24*time.Hour).UnixMilli(), s.now().UnixMilli()
	if err := s.deleteHistoryBatches(ctx, `WITH batch AS (
		SELECT id FROM account_jobs WHERE `+predicate+` ORDER BY id LIMIT 500)
		DELETE FROM account_jobs WHERE id IN (SELECT id FROM batch) AND `+predicate, cutoff, now, cutoff, now); err != nil {
		return err
	}
	return s.PruneMailJourneyEvents(ctx, 90*24*time.Hour)
}

func (s *Store) pruneOrphanArchives(ctx context.Context) error {
	if s.mailArchiveDir == "" {
		return nil
	}
	cutoff := timestamp(s.now().Add(-30 * time.Minute))
	for {
		rows, err := s.queryContext(ctx, `SELECT m.id,m.account_id,m.content_path,m.content_version FROM archived_messages m
			WHERE m.created_at<? AND NOT EXISTS(SELECT 1 FROM alias_messages a WHERE a.message_id=m.id)
			AND NOT EXISTS(SELECT 1 FROM unattributed_messages u WHERE u.raw_content_path=m.content_path AND u.raw_content_path<>'')
			AND NOT EXISTS(SELECT 1 FROM archive_eviction_intents e WHERE e.message_id=m.id)
			ORDER BY m.id LIMIT 500`, cutoff)
		if err != nil {
			return err
		}
		type candidate struct {
			id, account, version int64
			path                 string
		}
		var batch []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.id, &c.account, &c.path, &c.version); err != nil {
				_ = rows.Close()
				return err
			}
			batch = append(batch, c)
		}
		readErr := rows.Err()
		_ = rows.Close()
		if readErr != nil {
			return readErr
		}
		if len(batch) == 0 {
			return nil
		}
		for _, c := range batch {
			if err := s.deleteOrphanArchive(ctx, c.id, c.account, c.version, c.path, cutoff); err != nil {
				return err
			}
		}
	}
}

func (s *Store) deleteOrphanArchive(ctx context.Context, id, account, version int64, relative string, cutoff int64) error {
	unlock := s.lockMailArchiveAccount(account)
	defer unlock()
	if err := s.stageOrphanArchiveGC(ctx, id, account, version, relative, cutoff); err != nil {
		return err
	}
	return s.finishArchiveFileGCIntent(ctx, relative)
}

func (s *Store) stageOrphanArchiveGC(ctx context.Context, id, account, version int64, relative string, cutoff int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Source publication takes this same account row before installing references.
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, account); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	var size int64
	var digest string
	err = s.txQueryRowContext(ctx, tx, `DELETE FROM archived_messages WHERE id=? AND content_version=? AND content_path=? AND created_at<?
		AND NOT EXISTS(SELECT 1 FROM alias_messages WHERE message_id=archived_messages.id)
		AND NOT EXISTS(SELECT 1 FROM unattributed_messages WHERE raw_content_path=archived_messages.content_path AND raw_content_path<>'')
		AND NOT EXISTS(SELECT 1 FROM archive_eviction_intents WHERE message_id=archived_messages.id)
		RETURNING content_bytes,content_sha256`, id, version, relative, cutoff).Scan(&size, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if relative != "" {
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO archive_file_gc_intents(content_path,account_id,content_version,content_bytes,content_sha256,created_at) VALUES(?,?,?,?,?,?) ON CONFLICT(content_path) DO NOTHING`, relative, account, version, size, digest, timestamp(s.now())); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.archiveUsageKnown.Store(false)
	return nil
}

func (s *Store) finishArchiveFileGCIntent(ctx context.Context, relative string) error {
	if relative == "" {
		return nil
	}
	s.unattributedArchiveMu.Lock()
	defer s.unattributedArchiveMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var account, version int64
	err = s.txQueryRowContext(ctx, tx, `SELECT account_id,content_version FROM archive_file_gc_intents WHERE content_path=?`, relative).Scan(&account, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if account > 0 {
		if err := s.lockAccountForUpdate(ctx, tx, account); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	var references int
	if err := s.txQueryRowContext(ctx, tx, `SELECT (SELECT COUNT(*) FROM archived_messages WHERE content_path=?) + (SELECT COUNT(*) FROM unattributed_messages WHERE raw_content_path=?) + (SELECT COUNT(*) FROM archive_eviction_intents WHERE content_path=?)`, relative, relative, relative).Scan(&references); err != nil {
		return err
	}
	if references > 0 {
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM archive_file_gc_intents WHERE content_path=? AND content_version=?`, relative, version); err != nil {
			return err
		}
		return tx.Commit()
	}
	path, ok := s.safeArchivePath(relative)
	if !ok {
		return fmt.Errorf("unsafe orphan archive content path")
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove orphan archive: %w", err)
	}
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM archive_file_gc_intents WHERE content_path=? AND content_version=?`, relative, version); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) reconcileArchiveFileGCIntents(ctx context.Context) error {
	if s.mailArchiveDir == "" {
		return nil
	}
	previous := ""
	for {
		rows, err := s.queryContext(ctx, `SELECT content_path FROM archive_file_gc_intents WHERE content_path>? ORDER BY content_path LIMIT 500`, previous)
		if err != nil {
			return err
		}
		var paths []string
		for rows.Next() {
			var path string
			if err := rows.Scan(&path); err != nil {
				_ = rows.Close()
				return err
			}
			paths = append(paths, path)
		}
		readErr := rows.Err()
		_ = rows.Close()
		if readErr != nil {
			return readErr
		}
		if len(paths) == 0 {
			return nil
		}
		for _, path := range paths {
			if err := s.finishArchiveFileGCIntent(ctx, path); err != nil {
				return err
			}
		}
		previous = paths[len(paths)-1]
	}
}
