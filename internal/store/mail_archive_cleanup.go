package store

import (
	"context"
	"errors"
	"os"
	"sort"
	"time"

	"icloud-api/internal/domain"
)

const (
	evictedSearchBodyBatchLimit = 500
	evictedSearchBodyMaxRounds  = 10
	metadataPruneBatchLimit     = 200
	metadataPruneMaxRounds      = 10
	batchJobPruneBatchLimit     = 500
	batchJobPruneMaxRounds      = 10
	unattributedPruneBatchLimit = 200
	unattributedPruneMaxRounds  = 10
)

// ClearEvictedSearchBody removes only the projected search_body column on old
// evicted messages. search_text and search_version remain untouched so inbox
// search never degrades to ErrInboxSearchPending or triggers backfill loops.
func (s *Store) ClearEvictedSearchBody(ctx context.Context, before time.Time) error {
	cutoff := timestamp(before.UTC())
	for round := 0; round < evictedSearchBodyMaxRounds; round++ {
		result, err := s.execContext(ctx, `WITH batch AS (
			SELECT id FROM archived_messages
			WHERE content_state='evicted' AND search_body<>'' AND synced_at<?
			ORDER BY synced_at,id LIMIT ? FOR UPDATE SKIP LOCKED
		) UPDATE archived_messages SET search_body=''
		WHERE id IN (SELECT id FROM batch)`, cutoff, evictedSearchBodyBatchLimit)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
	}
	return nil
}

// PruneArchivedMetadata deletes old alias_messages links in bounded batches
// under each account's archive and DB row locks while strictly preserving:
//  1. the latest keepLatest messages per alias,
//  2. any message matching the alias's latest_messages identity, and
//  3. any (alias_id, message_id) referenced by pending/sending pool webhooks.
func (s *Store) PruneArchivedMetadata(ctx context.Context, days, keepLatest int) error {
	if days <= 0 {
		return nil
	}
	if keepLatest < 1 {
		keepLatest = domain.DefaultMailArchiveKeepLatest
	}
	cutoff := timestamp(s.now().AddDate(0, 0, -days))
	totalDeleted := 0
	for round := 0; round < metadataPruneMaxRounds; round++ {
		rows, err := s.queryContext(ctx, `SELECT m.account_id, am.alias_id, am.message_id
			FROM alias_messages am
			JOIN archived_messages m ON m.id = am.message_id
			WHERE am.created_at < ?
			  AND NOT EXISTS (
				SELECT 1 FROM latest_messages lm
				WHERE lm.alias_id = am.alias_id
				  AND lm.source_receiver_id = m.source_receiver_id
				  AND lm.source_version = m.source_version
				  AND lm.uid_validity = m.uid_validity
				  AND lm.uid = m.upstream_uid
				  AND lm.message_id = m.message_id
				  AND lm.internal_date = m.internal_date
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM pool_webhook_deliveries wd
				WHERE wd.alias_id = am.alias_id
				  AND wd.message_id = am.message_id
				  AND wd.status IN ('pending', 'sending')
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM (
					SELECT am2.message_id
					FROM alias_messages am2
					WHERE am2.alias_id = am.alias_id
					ORDER BY am2.created_at DESC, am2.message_id DESC
					LIMIT ?
				) kept
				WHERE kept.message_id = am.message_id
			  )
			ORDER BY m.account_id, am.alias_id, am.message_id
			LIMIT ?`, cutoff, keepLatest, metadataPruneBatchLimit)
		if err != nil {
			return err
		}
		type accountCandidates struct {
			aliasIDs   []int64
			messageIDs []int64
		}
		byAccount := make(map[int64]*accountCandidates)
		var accountOrder []int64
		for rows.Next() {
			var accountID, aliasID, messageID int64
			if err := rows.Scan(&accountID, &aliasID, &messageID); err != nil {
				_ = rows.Close()
				return err
			}
			group := byAccount[accountID]
			if group == nil {
				group = &accountCandidates{}
				byAccount[accountID] = group
				accountOrder = append(accountOrder, accountID)
			}
			group.aliasIDs = append(group.aliasIDs, aliasID)
			group.messageIDs = append(group.messageIDs, messageID)
		}
		readErr := rows.Err()
		closeErr := rows.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(accountOrder) == 0 {
			break
		}
		sort.Slice(accountOrder, func(i, j int) bool { return accountOrder[i] < accountOrder[j] })
		roundDeleted := 0
		for _, accountID := range accountOrder {
			group := byAccount[accountID]
			deletedAliases, deletedCount, err := s.pruneArchivedMetadataAccount(ctx, accountID, group.aliasIDs, group.messageIDs, cutoff, keepLatest)
			if err != nil {
				return err
			}
			for _, aliasID := range deletedAliases {
				s.invalidateAliasCache(aliasID)
			}
			roundDeleted += deletedCount
		}
		totalDeleted += roundDeleted
		if roundDeleted == 0 {
			break
		}
	}
	if totalDeleted > 0 {
		s.InvalidateArchiveGovernance()
	}
	return nil
}

func (s *Store) pruneArchivedMetadataAccount(
	ctx context.Context,
	accountID int64,
	aliasIDs, messageIDs []int64,
	cutoff int64,
	keepLatest int,
) ([]int64, int, error) {
	unlock := s.lockMailArchiveAccount(accountID)
	defer unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	if err := s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	rows, err := s.txQueryContext(ctx, tx, `WITH candidates(alias_id, message_id) AS (
			SELECT * FROM unnest($1::bigint[], $2::bigint[])
		),
		batch AS (
			SELECT am.alias_id, am.message_id
			FROM alias_messages am
			JOIN candidates c ON c.alias_id = am.alias_id AND c.message_id = am.message_id
			JOIN archived_messages m ON m.id = am.message_id AND m.account_id = $3
			WHERE am.created_at < $4
			  AND NOT EXISTS (
				SELECT 1 FROM latest_messages lm
				WHERE lm.alias_id = am.alias_id
				  AND lm.source_receiver_id = m.source_receiver_id
				  AND lm.source_version = m.source_version
				  AND lm.uid_validity = m.uid_validity
				  AND lm.uid = m.upstream_uid
				  AND lm.message_id = m.message_id
				  AND lm.internal_date = m.internal_date
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM pool_webhook_deliveries wd
				WHERE wd.alias_id = am.alias_id
				  AND wd.message_id = am.message_id
				  AND wd.status IN ('pending', 'sending')
			  )
			  AND NOT EXISTS (
				SELECT 1 FROM (
					SELECT am2.message_id
					FROM alias_messages am2
					WHERE am2.alias_id = am.alias_id
					ORDER BY am2.created_at DESC, am2.message_id DESC
					LIMIT $5
				) kept
				WHERE kept.message_id = am.message_id
			  )
			ORDER BY am.alias_id, am.message_id
			FOR UPDATE OF am SKIP LOCKED
		)
		DELETE FROM alias_messages am
		USING batch b
		WHERE am.alias_id = b.alias_id AND am.message_id = b.message_id
		RETURNING am.alias_id`, aliasIDs, messageIDs, accountID, cutoff, keepLatest)
	if err != nil {
		return nil, 0, err
	}
	seen := make(map[int64]struct{})
	var invalidated []int64
	deletedCount := 0
	for rows.Next() {
		var aliasID int64
		if err := rows.Scan(&aliasID); err != nil {
			_ = rows.Close()
			return nil, 0, err
		}
		deletedCount++
		if _, ok := seen[aliasID]; !ok {
			seen[aliasID] = struct{}{}
			invalidated = append(invalidated, aliasID)
		}
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return nil, 0, readErr
	}
	if closeErr != nil {
		return nil, 0, closeErr
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return invalidated, deletedCount, nil
}

// PruneTerminalBatchJobs removes aged terminal batch_jobs rows (cascading to
// batch_job_items) using Unix nanosecond timestamps and protecting any job
// that still owns active child items.
func (s *Store) PruneTerminalBatchJobs(ctx context.Context, days int) error {
	if days <= 0 {
		return nil
	}
	cutoff := timestamp(s.now().AddDate(0, 0, -days))
	for round := 0; round < batchJobPruneMaxRounds; round++ {
		result, err := s.execContext(ctx, `WITH batch AS (
			SELECT j.id FROM batch_jobs j
			WHERE j.status IN ('completed','partial_failed','dead_letter','cancelled')
			  AND COALESCE(NULLIF(j.finished_at,0),j.updated_at) < ?
			  AND j.updated_at < ?
			  AND NOT EXISTS (
				SELECT 1 FROM batch_job_items i
				WHERE i.job_id = j.id AND i.status IN ('pending','running','retry_wait')
			  )
			ORDER BY j.id LIMIT ? FOR UPDATE OF j SKIP LOCKED
		) DELETE FROM batch_jobs j
		USING batch b
		WHERE j.id = b.id
		  AND j.status IN ('completed','partial_failed','dead_letter','cancelled')
		  AND COALESCE(NULLIF(j.finished_at,0),j.updated_at) < ?
		  AND j.updated_at < ?
		  AND NOT EXISTS (
			SELECT 1 FROM batch_job_items i
			WHERE i.job_id = j.id AND i.status IN ('pending','running','retry_wait')
		  )`, cutoff, cutoff, batchJobPruneBatchLimit, cutoff, cutoff)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
	}
	return nil
}

// PruneUnattributedMessages deletes resolved (assigned/discarded) rows older
// than days while never touching pending rows. Associated archive files are
// deleted only after DB commit and after rechecking all four reference tables.
func (s *Store) PruneUnattributedMessages(ctx context.Context, days int) error {
	if days <= 0 {
		return nil
	}
	cutoff := timestamp(s.now().AddDate(0, 0, -days))
	for round := 0; round < unattributedPruneMaxRounds; round++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		rows, err := s.txQueryContext(ctx, tx, `WITH batch AS (
			SELECT id FROM unattributed_messages
			WHERE status IN ('assigned','discarded')
			  AND resolved_at IS NOT NULL
			  AND resolved_at > 0
			  AND resolved_at < ?
			ORDER BY id LIMIT ? FOR UPDATE SKIP LOCKED
		) DELETE FROM unattributed_messages u
		USING batch b
		WHERE u.id = b.id
		  AND u.status IN ('assigned','discarded')
		  AND u.resolved_at IS NOT NULL
		  AND u.resolved_at > 0
		  AND u.resolved_at < ?
		RETURNING u.raw_content_path`, cutoff, unattributedPruneBatchLimit, cutoff)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		deleted := 0
		seenPaths := make(map[string]struct{})
		var paths []string
		for rows.Next() {
			var rawPath string
			if err := rows.Scan(&rawPath); err != nil {
				_ = rows.Close()
				_ = tx.Rollback()
				return err
			}
			deleted++
			if rawPath != "" {
				if _, ok := seenPaths[rawPath]; !ok {
					seenPaths[rawPath] = struct{}{}
					paths = append(paths, rawPath)
				}
			}
		}
		readErr := rows.Err()
		closeErr := rows.Close()
		if readErr != nil {
			_ = tx.Rollback()
			return readErr
		}
		if closeErr != nil {
			_ = tx.Rollback()
			return closeErr
		}
		if deleted == 0 {
			_ = tx.Rollback()
			return nil
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if len(paths) > 0 {
			s.archiveUsageKnown.Store(false)
			if err := s.removeUnreferencedUnattributedFiles(ctx, paths); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) removeUnreferencedUnattributedFiles(ctx context.Context, paths []string) error {
	if len(paths) == 0 || s.mailArchiveDir == "" {
		return nil
	}
	s.unattributedArchiveMu.Lock()
	defer s.unattributedArchiveMu.Unlock()
	rows, err := s.queryContext(ctx, `
		SELECT content_path FROM archived_messages WHERE content_path = ANY($1::text[])
		UNION ALL
		SELECT raw_content_path FROM unattributed_messages
		WHERE raw_content_path <> '' AND raw_content_path = ANY($1::text[])
		UNION ALL
		SELECT content_path FROM archive_eviction_intents WHERE content_path = ANY($1::text[])
		UNION ALL
		SELECT content_path FROM archive_file_gc_intents WHERE content_path = ANY($1::text[])`, paths)
	if err != nil {
		return err
	}
	referenced := make(map[string]bool, len(paths))
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			_ = rows.Close()
			return err
		}
		referenced[p] = true
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	for _, relative := range paths {
		if referenced[relative] {
			continue
		}
		if path, ok := s.safeArchivePath(relative); ok {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
