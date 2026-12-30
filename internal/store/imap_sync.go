package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

func (s *Store) migrateActiveIMAPWindow(ctx context.Context, tx *sql.Tx) error {
	_, err := s.txExecContext(ctx, tx, `
		CREATE TABLE IF NOT EXISTS imap_active_windows (
			account_id BIGINT PRIMARY KEY REFERENCES imap_sync_states(account_id) ON DELETE CASCADE,
			uid_validity BIGINT NOT NULL,
			since_at BIGINT NOT NULL CHECK(since_at > 0)
		)`)
	if err != nil {
		return fmt.Errorf("migrate active IMAP windows: %w", err)
	}
	return nil
}

// GetIMAPSyncState returns the last atomically committed mailbox cursor for an
// account.
func (s *Store) GetIMAPSyncState(ctx context.Context, accountID int64) (domain.IMAPSyncState, error) {
	if accountID < 1 {
		return domain.IMAPSyncState{}, fmt.Errorf("get IMAP sync state: account ID must be positive")
	}

	var state domain.IMAPSyncState
	var uidValidity, lastUID int64
	var updatedAt, windowSince int64
	err := s.queryRowContext(ctx, `
		SELECT state.account_id, state.uid_validity, state.last_uid, state.updated_at,
		       COALESCE(active_window.since_at, 0)
		FROM imap_sync_states state
		LEFT JOIN imap_active_windows active_window ON active_window.account_id = state.account_id
		    AND active_window.uid_validity = state.uid_validity
		WHERE state.account_id = ?`, accountID,
	).Scan(&state.AccountID, &uidValidity, &lastUID, &updatedAt, &windowSince)
	if err != nil {
		if err == sql.ErrNoRows {
			return domain.IMAPSyncState{}, ErrNotFound
		}
		return domain.IMAPSyncState{}, fmt.Errorf("get IMAP sync state: %w", err)
	}
	if uidValidity < 1 || uidValidity > int64(^uint32(0)) || lastUID < 0 || lastUID > int64(^uint32(0)) {
		return domain.IMAPSyncState{}, fmt.Errorf(
			"get IMAP sync state: invalid mailbox position UIDVALIDITY=%d UID=%d",
			uidValidity, lastUID,
		)
	}
	state.UIDValidity = uint32(uidValidity)
	state.LastUID = uint32(lastUID)
	state.UpdatedAt = timeFromTimestamp(updatedAt)
	if windowSince != 0 {
		state.ActiveWindowSince = timeFromTimestamp(windowSince)
	}
	return state, nil
}

// ListMailboxSnapshotPositions returns the persisted v1 compatibility
// snapshots for every enabled alias. V2 aliases use the archive for IMAPS and
// OTP history, but their API keys and direct links still work with v1 routes.
func (s *Store) ListMailboxSnapshotPositions(
	ctx context.Context,
	accountID int64,
) (map[int64]domain.MailboxSnapshotPosition, error) {
	if accountID < 1 {
		return nil, fmt.Errorf("list mailbox snapshot positions: account ID must be positive")
	}
	rows, err := s.queryContext(ctx, `
		SELECT lm.alias_id, lm.uid_validity, lm.uid
		FROM latest_messages lm
		JOIN aliases a ON a.id = lm.alias_id
		JOIN accounts account ON account.id=a.account_id
		LEFT JOIN mail_receivers receiver ON receiver.id=account.receiver_id
		WHERE a.account_id = ? AND a.enabled = TRUE
		AND (lm.source_receiver_id=0 OR (lm.source_receiver_id=COALESCE(account.receiver_id,0) AND lm.source_version=COALESCE(receiver.source_version,0)))
		ORDER BY lm.alias_id`, accountID)
	if err != nil {
		return nil, fmt.Errorf("list mailbox snapshot positions: %w", err)
	}
	defer rows.Close()

	positions := make(map[int64]domain.MailboxSnapshotPosition)
	for rows.Next() {
		var position domain.MailboxSnapshotPosition
		var uidValidity, uid int64
		if err := rows.Scan(&position.AliasID, &uidValidity, &uid); err != nil {
			return nil, fmt.Errorf("scan mailbox snapshot position: %w", err)
		}
		if position.AliasID < 1 || uidValidity < 1 || uidValidity > int64(^uint32(0)) ||
			uid < 1 || uid > int64(^uint32(0)) {
			return nil, fmt.Errorf(
				"list mailbox snapshot positions: invalid position alias=%d UIDVALIDITY=%d UID=%d",
				position.AliasID, uidValidity, uid,
			)
		}
		position.UIDValidity = uint32(uidValidity)
		position.UID = uint32(uid)
		positions[position.AliasID] = position
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mailbox snapshot positions: %w", err)
	}
	return positions, nil
}

// ApplyMailboxSync publishes archived messages, advances the account cursor,
// and updates enabled aliases to pending or healthy in one transaction.
func (s *Store) ApplyMailboxSync(
	ctx context.Context,
	accountID int64,
	expectedAccountVersion time.Time,
	enabledAliases []domain.Alias,
	result domain.MailboxSyncResult,
	syncedAt time.Time,
) error {
	return s.applyMailboxSync(ctx, accountID, expectedAccountVersion, nil, enabledAliases, result, syncedAt, false)
}

// ApplyObservedMailboxSync permits unrelated alias changes during network I/O.
// Source configuration and each observed recipient are rechecked under the account row lock.
func (s *Store) ApplyObservedMailboxSync(ctx context.Context, account domain.Account, aliases []domain.Alias, result domain.MailboxSyncResult, syncedAt time.Time) error {
	return s.applyMailboxSync(ctx, account.ID, account.UpdatedAt, &account, aliases, result, syncedAt, false)
}

// ApplyAccountWebMailboxSync publishes an account observation and its health
// without changing the independent IMAP cursors, including accounts with no aliases.
func (s *Store) ApplyAccountWebMailboxSync(ctx context.Context, account domain.Account, aliases []domain.Alias, result domain.MailboxSyncResult, syncedAt time.Time) error {
	return s.applyMailboxSync(ctx, account.ID, account.UpdatedAt, &account, aliases, result, syncedAt, true)
}

func (s *Store) applyMailboxSync(ctx context.Context, accountID int64, expectedAccountVersion time.Time, observed *domain.Account, enabledAliases []domain.Alias, result domain.MailboxSyncResult, syncedAt time.Time, webmail bool) error {
	defer s.cleanupArchiveInputs(result.ArchivedMessages)
	if expectedAccountVersion.IsZero() {
		return fmt.Errorf("apply mailbox sync: expected account version is required")
	}
	if err := validateMailboxSync(accountID, enabledAliases, result); err != nil {
		return err
	}
	var (
		addedBytes int64
		published  bool
		applyErr   error
	)
	func() {
		unlockArchive := s.lockMailArchiveAccount(accountID)
		defer unlockArchive()
		var sourceErr error
		result.ArchivedMessages, sourceErr = s.currentArchiveSource(ctx, accountID, result.ArchivedMessages)
		if sourceErr != nil {
			applyErr = sourceErr
			return
		}
		sourceArchivedMessages := append([]domain.ArchivedMessage(nil), result.ArchivedMessages...)
		for attempt := 0; attempt < 2; attempt++ {
			added, committed, err := s.applyMailboxSyncOnce(ctx, accountID, expectedAccountVersion, observed, enabledAliases, result, sourceArchivedMessages, syncedAt, webmail)
			if attempt == 0 && errors.Is(err, errStaleReusedArchiveContent) {
				continue
			}
			addedBytes, published, applyErr = added, committed, err
			return
		}
		applyErr = ErrAliasMailboxSyncStale
	}()
	if applyErr != nil {
		return applyErr
	}
	if published && addedBytes > 0 {
		s.triggerArchiveCleanupAsync(addedBytes)
	}
	return nil
}

func (s *Store) applyMailboxSyncOnce(
	ctx context.Context,
	accountID int64,
	expectedAccountVersion time.Time,
	observed *domain.Account,
	enabledAliases []domain.Alias,
	result domain.MailboxSyncResult,
	sourceArchivedMessages []domain.ArchivedMessage,
	syncedAt time.Time,
	webmail bool,
) (int64, bool, error) {
	result.ArchivedMessages = append([]domain.ArchivedMessage(nil), sourceArchivedMessages...)
	if webmail {
		messages, err := s.preserveExistingWebmailArchive(ctx, result.ArchivedMessages)
		if err != nil {
			return 0, false, err
		}
		result.ArchivedMessages = messages
		result.Reset = false
	}
	stagedArchive, err := s.stageArchiveMessages(ctx, result.ArchivedMessages, !webmail)
	if err != nil {
		return 0, false, fmt.Errorf("stage mailbox archive: %w", err)
	}
	var discardedArchive map[string]stagedArchiveContent
	defer func() { s.cleanupPublishedArchive(discardedArchive) }()
	archiveCommitted := false
	defer func() {
		if !archiveCommitted {
			s.cleanupPublishedArchive(stagedArchive)
		}
	}()
	if syncedAt.IsZero() {
		syncedAt = s.now()
	}
	syncedAt = syncedAt.UTC()
	observedAt := result.State.UpdatedAt
	if !observedAt.IsZero() {
		observedAt = observedAt.UTC()
	}

	scopedCtx := WithScopedMailboxInvalidation(ctx)
	publication, err := s.beginArchivePublication(scopedCtx, false)
	if err != nil {
		return 0, false, fmt.Errorf("begin mailbox sync: %w", err)
	}
	defer publication.Rollback()
	tx := publication.Tx

	accountVersion, err := s.lockAccountVersionForUpdate(scopedCtx, tx, accountID)
	if err != nil {
		return 0, false, fmt.Errorf("lock account for mailbox sync: %w", err)
	}
	if locked, lockErr := s.isAccountLockedTx(scopedCtx, tx, accountID); lockErr != nil {
		return 0, false, fmt.Errorf("check account lock for mailbox sync: %w", lockErr)
	} else if locked {
		s.logMailboxSyncSkip(accountID, "account_locked", false)
		return 0, false, nil
	}
	if observed != nil {
		if err := s.checkMailboxObservationTx(scopedCtx, tx, *observed); err != nil {
			return 0, false, err
		}
		enabledAliases, result, err = s.filterMailboxRecipientsTx(scopedCtx, tx, accountID, enabledAliases, result)
		if err != nil {
			return 0, false, err
		}
		kept := make(map[string]bool, len(result.ArchivedMessages))
		for _, message := range result.ArchivedMessages {
			kept[archiveMessageKey(message)] = true
		}
		discardedArchive = make(map[string]stagedArchiveContent)
		for key, content := range stagedArchive {
			if !kept[key] {
				discardedArchive[key] = content
				delete(stagedArchive, key)
			}
		}
	} else {
		if accountVersion != timestamp(expectedAccountVersion) {
			s.logMailboxSyncSkip(accountID, "account_version_changed", false)
			return 0, false, nil
		}
		aliasesMatch, err := s.enabledAliasSetMatchesTx(scopedCtx, tx, accountID, enabledAliases)
		if err != nil {
			return 0, false, fmt.Errorf("recheck enabled aliases before mailbox publish: %w", err)
		}
		if !aliasesMatch {
			s.logMailboxSyncSkip(accountID, "enabled_aliases_changed", false)
			return 0, false, nil
		}
	}

	var currentUIDValidity, currentLastUID, currentUpdatedAt int64
	var currentStateExists, hasActiveWindow bool
	if !webmail {
		err = s.txQueryRowContext(scopedCtx, tx, `
		SELECT st.uid_validity, st.last_uid, st.updated_at,
		       EXISTS(SELECT 1 FROM imap_active_windows w WHERE w.account_id=st.account_id)
		FROM imap_sync_states st
		WHERE st.account_id = ?`, accountID,
		).Scan(&currentUIDValidity, &currentLastUID, &currentUpdatedAt, &hasActiveWindow)
		switch {
		case err == nil:
			currentStateExists = true
			currentObservedAt := timeFromTimestamp(currentUpdatedAt)
			sameGeneration := currentUIDValidity == int64(result.State.UIDValidity)
			if sameGeneration && currentLastUID > int64(result.State.LastUID) {
				s.logMailboxSyncSkip(accountID, "cursor_behind", false)
				return 0, false, nil
			}
			if !sameGeneration && !result.Reset {
				s.logMailboxSyncSkip(accountID, "uidvalidity_mismatch_without_reset", true)
				return 0, false, nil
			}
			if sameGeneration && (observedAt.IsZero() || observedAt.Before(currentObservedAt)) {
				// Wall clocks can move backwards. UID is the monotonic position within
				// one generation, so keep the later observation timestamp without
				// suppressing cursor progress or a same-position health refresh.
				observedAt = currentObservedAt
			}
			if !sameGeneration && observedAt.IsZero() {
				observedAt = syncedAt
			}
		case err == sql.ErrNoRows:
			// Only an authoritative no-backfill baseline may establish a missing cursor.
			// This also prevents an in-flight incremental result from recreating a
			// cursor that an account or alias mutation deliberately invalidated.
			if !result.Reset {
				s.logMailboxSyncSkip(accountID, "missing_sync_state_without_reset", true)
				return 0, false, nil
			}
			if observedAt.IsZero() {
				observedAt = syncedAt
			}
		case err != nil:
			return 0, false, fmt.Errorf("read IMAP sync state before publish: %w", err)
		}
	}

	if err := s.persistArchivedMessagesTx(scopedCtx, tx, result.ArchivedMessages, stagedArchive, syncedAt); err != nil {
		return 0, false, fmt.Errorf("persist mailbox archive: %w", err)
	}
	// Keep the v1 one-row snapshot in sync while the archive API uses the new
	// normalized tables. This is intentionally a dual write: legacy aliases
	// retain their old routes and consumption state, while v2 aliases can read
	// the archive without depending on this compatibility table.
	resetAllLegacySnapshots := result.Reset && currentStateExists &&
		currentUIDValidity != int64(result.State.UIDValidity)
	if err := s.persistLegacyLatestMessagesTx(
		scopedCtx, tx, accountID, result, syncedAt, resetAllLegacySnapshots,
	); err != nil {
		return 0, false, fmt.Errorf("persist legacy mailbox snapshot: %w", err)
	}

	if !webmail {
		if _, err := s.txExecContext(scopedCtx, tx, `
		INSERT INTO imap_sync_states(account_id, uid_validity, last_uid, updated_at)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			uid_validity = excluded.uid_validity,
			last_uid = excluded.last_uid,
			updated_at = excluded.updated_at`,
			accountID, int64(result.State.UIDValidity), int64(result.State.LastUID), timestamp(observedAt),
		); err != nil {
			return 0, false, fmt.Errorf("upsert IMAP sync state: %w", err)
		}
		if result.HasMore && !result.State.ActiveWindowSince.IsZero() {
			if _, err := s.txExecContext(scopedCtx, tx, `
			INSERT INTO imap_active_windows(account_id, uid_validity, since_at)
			VALUES(?, ?, ?)
			ON CONFLICT(account_id) DO UPDATE SET
				uid_validity = excluded.uid_validity, since_at = excluded.since_at`,
				accountID, int64(result.State.UIDValidity), timestamp(result.State.ActiveWindowSince),
			); err != nil {
				return 0, false, fmt.Errorf("upsert active IMAP window: %w", err)
			}
		} else if hasActiveWindow || result.HasMore {
			if _, err := s.txExecContext(scopedCtx, tx, `DELETE FROM imap_active_windows WHERE account_id = ?`, accountID); err != nil {
				return 0, false, fmt.Errorf("clear active IMAP window: %w", err)
			}
		}
	}

	touchedAliasSet := make(map[int64]struct{}, len(result.ArchivedMessages)+len(result.LegacySnapshotUpdates))
	for _, msg := range result.ArchivedMessages {
		for _, aid := range msg.AliasIDs {
			if aid > 0 {
				touchedAliasSet[aid] = struct{}{}
			}
		}
	}
	for aid := range result.LegacySnapshotUpdates {
		if aid > 0 {
			touchedAliasSet[aid] = struct{}{}
		}
	}
	if resetAllLegacySnapshots {
		for _, alias := range enabledAliases {
			if alias.ID > 0 {
				touchedAliasSet[alias.ID] = struct{}{}
			}
		}
	}
	touchedAliasIDs := make([]int64, 0, len(touchedAliasSet))
	for aid := range touchedAliasSet {
		touchedAliasIDs = append(touchedAliasIDs, aid)
	}

	syncStatus := domain.SyncStatusOK
	if result.HasMore {
		syncStatus = domain.SyncStatusPending
	}
	if len(enabledAliases) > 0 {
		ids := make([]int64, len(enabledAliases))
		for i, alias := range enabledAliases {
			ids[i] = alias.ID
		}
		isEmptyFinalSync := len(result.ArchivedMessages) == 0 && len(result.LegacySnapshotUpdates) == 0 && !result.HasMore
		if isEmptyFinalSync {
			var needsAliasUpdate bool
			if err := s.txQueryRowContext(scopedCtx, tx, `
				SELECT EXISTS(
					SELECT 1 FROM aliases
					WHERE account_id = $1 AND enabled = TRUE AND id = ANY($2::bigint[])
					  AND (last_sync_status <> $3 OR COALESCE(last_sync_error, '') <> '' OR last_synced_at IS NULL)
				)`, accountID, ids, syncStatus,
			).Scan(&needsAliasUpdate); err != nil {
				return 0, false, fmt.Errorf("check mailbox aliases sync status: %w", err)
			}
			if needsAliasUpdate {
				if _, err := s.txExecContext(scopedCtx, tx, `
				UPDATE aliases
				SET last_sync_status = $1, last_sync_error = '', last_synced_at = $2, updated_at = $3
				WHERE account_id = $4 AND enabled = TRUE AND id = ANY($5::bigint[])
				  AND (last_sync_status <> $1 OR COALESCE(last_sync_error, '') <> '' OR last_synced_at IS NULL)`,
					syncStatus, timestamp(syncedAt), timestamp(syncedAt), accountID, ids); err != nil {
					return 0, false, fmt.Errorf("mark mailbox aliases synced: %w", err)
				}
			}
		} else {
			if _, err := s.txExecContext(scopedCtx, tx, `
			UPDATE aliases
			SET last_sync_status = $1, last_sync_error = '', last_synced_at = $2, updated_at = $3
			WHERE account_id = $4 AND enabled = TRUE AND id = ANY($5::bigint[])
			  AND (id = ANY($6::bigint[]) OR last_sync_status <> $1 OR COALESCE(last_sync_error, '') <> '' OR last_synced_at IS NULL)`,
				syncStatus, timestamp(syncedAt), timestamp(syncedAt), accountID, ids, touchedAliasIDs); err != nil {
				return 0, false, fmt.Errorf("mark mailbox aliases synced: %w", err)
			}
		}
	}
	nextAccountVersion, err := s.nextAccountVersion(accountVersion)
	if err != nil {
		return 0, false, fmt.Errorf("advance account version after mailbox sync: %w", err)
	}
	accountResult, err := s.txExecContext(scopedCtx, tx, `
		UPDATE accounts
		SET last_sync_status = ?, last_sync_error = '', last_synced_at = ?, updated_at = ?
		WHERE id = ? AND updated_at = ?`,
		syncStatus, timestamp(syncedAt), nextAccountVersion, accountID, accountVersion,
	)
	if err != nil {
		return 0, false, fmt.Errorf("mark mailbox account synced: %w", err)
	}
	if err := requireAffected(accountResult, "account"); err != nil {
		return 0, false, err
	}

	if err := s.observeSelfHealTx(scopedCtx, tx, accountID, "", syncedAt); err != nil {
		return 0, false, fmt.Errorf("record account health: %w", err)
	}
	if !result.HasMore {
		if err := s.recordPacingEventTx(scopedCtx, tx, accountID, "sync_success", syncedAt); err != nil {
			return 0, false, err
		}
	}
	s.InvalidateAccountScope(accountID)
	for _, aid := range touchedAliasIDs {
		s.invalidateAliasCache(aid)
	}
	if err := publication.Commit(); err != nil {
		return 0, false, fmt.Errorf("commit mailbox sync: %w", err)
	}
	s.InvalidateAccountScope(accountID)
	for _, aid := range touchedAliasIDs {
		s.invalidateAliasCache(aid)
	}
	archiveCommitted = true
	s.recordArchivedMailJourneys(result.ArchivedMessages)
	s.notifyMailboxChanges(accountID)
	s.cleanupSupersededArchive(ctx, stagedArchive)
	return publication.addedBytes, true, nil
}

func (s *Store) logMailboxSyncSkip(accountID int64, event string, warn bool) {
	logger := s.slowQueryLogger.Load()
	if logger == nil {
		return
	}
	attrs := []any{"event", event, "account_id", accountID, "operation", "apply_mailbox_sync"}
	if warn {
		logger.Warn("mailbox sync observation skipped", attrs...)
	} else {
		logger.Debug("mailbox sync observation skipped", attrs...)
	}
}

func (s *Store) persistLegacyLatestMessagesTx(
	ctx context.Context,
	tx *sql.Tx,
	accountID int64,
	result domain.MailboxSyncResult,
	syncedAt time.Time,
	resetAllSnapshots bool,
) error {
	if result.Reset {
		query := `DELETE FROM latest_messages WHERE alias_id IN (SELECT id FROM aliases WHERE account_id = ?)`
		args := []any{accountID}
		if !resetAllSnapshots && result.State.UIDValidity != 0 {
			query += ` AND uid_validity <> ?`
			args = append(args, int64(result.State.UIDValidity))
		}
		if _, err := s.txExecContext(ctx, tx, query, args...); err != nil {
			return err
		}
	}
	emptyAliasIDs := make([]int64, 0)
	for aliasID, update := range result.LegacySnapshotUpdates {
		if update.SnapshotState != domain.SnapshotEmpty {
			continue
		}
		emptyAliasIDs = append(emptyAliasIDs, aliasID)
	}
	if len(emptyAliasIDs) > 0 {
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM latest_messages
			WHERE alias_id=ANY($1::bigint[]) AND alias_id IN
			(SELECT id FROM aliases WHERE account_id=$2 AND enabled=TRUE)`, emptyAliasIDs, accountID); err != nil {
			return err
		}
	}
	latest, err := legacyLatestMessages(result.ArchivedMessages)
	if err != nil {
		return err
	}
	aliasIDs := make([]int64, 0, len(latest))
	for aliasID := range latest {
		aliasIDs = append(aliasIDs, aliasID)
	}
	sort.Slice(aliasIDs, func(i, j int) bool { return aliasIDs[i] < aliasIDs[j] })
	const batchSize = 128
	for start := 0; start < len(aliasIDs); start += batchSize {
		end := start + batchSize
		if end > len(aliasIDs) {
			end = len(aliasIDs)
		}
		batch := make([]legacyLatestMessageRow, 0, end-start)
		for _, aliasID := range aliasIDs[start:end] {
			archived := latest[aliasID]
			messageSyncedAt := archived.SyncedAt
			if messageSyncedAt.IsZero() {
				messageSyncedAt = syncedAt
			}
			fromJSON, err := marshalJSONList(archived.From)
			if err != nil {
				return err
			}
			toJSON, err := marshalJSONList(archived.To)
			if err != nil {
				return err
			}
			ccJSON, err := marshalJSONList(archived.CC)
			if err != nil {
				return err
			}
			attachmentsJSON, err := marshalJSONList(archived.Attachments)
			if err != nil {
				return err
			}
			var headerDate *int64
			if archived.HeaderDate != nil {
				value := timestamp(*archived.HeaderDate)
				headerDate = &value
			}
			batch = append(batch, legacyLatestMessageRow{
				AliasID: aliasID, UIDValidity: int64(archived.UIDValidity), UID: int64(archived.UID),
				MessageID: domain.NormalizeMessageID(sanitizePostgresText(archived.MessageID)), InternalDate: timestamp(archived.InternalDate), HeaderDate: headerDate,
				FromJSON: fromJSON, ToJSON: toJSON, CCJSON: ccJSON,
				Subject: sanitizePostgresText(archived.Subject), TextBody: sanitizePostgresText(archived.TextBody), HTMLBody: sanitizePostgresText(archived.HTMLBody),
				AttachmentsJSON: attachmentsJSON, BodyTruncated: archived.BodyTruncated, SyncedAt: timestamp(messageSyncedAt),
				ReceiverID: archived.ReceiverID, SourceVersion: archived.SourceVersion,
			})
		}
		payload, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		const records = `jsonb_to_recordset($1::jsonb) AS batch(
			alias_id bigint,uid_validity bigint,uid bigint,message_id text,internal_date bigint,header_date bigint,
			from_json text,to_json text,cc_json text,subject text,text_body text,html_body text,
			attachments_json text,body_truncated boolean,synced_at bigint,source_receiver_id bigint,source_version bigint)`
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM consumed_messages consumed USING latest_messages latest, `+records+`
			WHERE consumed.alias_id=batch.alias_id AND latest.alias_id=batch.alias_id
			AND (latest.source_receiver_id<>batch.source_receiver_id OR latest.source_version<>batch.source_version)`, string(payload)); err != nil {
			return err
		}
		if _, err := s.txExecContext(ctx, tx, `
				INSERT INTO latest_messages(
					alias_id, uid_validity, uid, message_id, internal_date, header_date,
					from_json, to_json, cc_json, subject, text_body, html_body,
					attachments_json, body_truncated, synced_at,source_receiver_id,source_version
				) SELECT batch.* FROM `+records+`
				WHERE EXISTS (SELECT 1 FROM aliases WHERE id = batch.alias_id AND account_id = $2)
				ON CONFLICT(alias_id) DO UPDATE SET
					uid_validity = excluded.uid_validity, uid = excluded.uid,
					message_id = excluded.message_id, internal_date = excluded.internal_date,
					header_date = excluded.header_date, from_json = excluded.from_json,
					to_json = excluded.to_json, cc_json = excluded.cc_json,
					subject = excluded.subject, text_body = excluded.text_body,
					html_body = excluded.html_body, attachments_json = excluded.attachments_json,
					body_truncated = excluded.body_truncated, synced_at = excluded.synced_at,
					source_receiver_id=excluded.source_receiver_id,source_version=excluded.source_version
				WHERE `+latestMessageUpsertChanged, string(payload), accountID); err != nil {
			return err
		}
	}
	return nil
}

type legacyLatestMessageRow struct {
	AliasID         int64  `json:"alias_id"`
	UIDValidity     int64  `json:"uid_validity"`
	UID             int64  `json:"uid"`
	MessageID       string `json:"message_id"`
	InternalDate    int64  `json:"internal_date"`
	HeaderDate      *int64 `json:"header_date"`
	FromJSON        string `json:"from_json"`
	ToJSON          string `json:"to_json"`
	CCJSON          string `json:"cc_json"`
	Subject         string `json:"subject"`
	TextBody        string `json:"text_body"`
	HTMLBody        string `json:"html_body"`
	AttachmentsJSON string `json:"attachments_json"`
	BodyTruncated   bool   `json:"body_truncated"`
	SyncedAt        int64  `json:"synced_at"`
	ReceiverID      int64  `json:"source_receiver_id"`
	SourceVersion   int64  `json:"source_version"`
}

func legacyLatestMessages(messages []domain.ArchivedMessage) (map[int64]domain.ArchivedMessage, error) {
	latest := make(map[int64]domain.ArchivedMessage)
	for _, message := range messages {
		// The legacy view only includes messages discovered as unread upstream.
		if message.UpstreamSeen {
			continue
		}
		for _, aliasID := range message.AliasIDs {
			if aliasID < 1 {
				return nil, fmt.Errorf("invalid legacy snapshot alias ID %d", aliasID)
			}
			previous, exists := latest[aliasID]
			if !exists || previous.ReceiverID != message.ReceiverID || previous.SourceVersion != message.SourceVersion || previous.UIDValidity != message.UIDValidity || message.UID >= previous.UID {
				latest[aliasID] = message
			}
		}
	}
	return latest, nil
}

// RecordMailboxSyncFailure marks the account failed. Alias rows are repaired
// lazily by the next mailbox publication, avoiding a fan-out write here.
func (s *Store) RecordMailboxSyncFailure(
	ctx context.Context,
	accountID int64,
	expectedAccountVersion time.Time,
	message string,
	at time.Time,
) error {
	return s.recordMailboxSyncFailure(ctx, accountID, expectedAccountVersion, nil, message, at)
}

func (s *Store) RecordObservedMailboxSyncFailure(ctx context.Context, account domain.Account, message string, at time.Time) error {
	return s.recordMailboxSyncFailure(ctx, account.ID, account.UpdatedAt, &account, message, at)
}

func (s *Store) recordMailboxSyncFailure(ctx context.Context, accountID int64, expectedAccountVersion time.Time, observed *domain.Account, message string, at time.Time) error {
	if accountID < 1 {
		return fmt.Errorf("record mailbox sync failure: account ID must be positive")
	}
	if expectedAccountVersion.IsZero() {
		return fmt.Errorf("record mailbox sync failure: expected account version is required")
	}
	if at.IsZero() {
		at = s.now()
	}
	at = at.UTC()
	message = strings.TrimSpace(sanitizePostgresText(message))

	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.db.BeginTx(scopedCtx, &sql.TxOptions{})
	if err != nil {
		return fmt.Errorf("begin mailbox sync failure: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Keep the same account lock and freshness decision as successful publication.
	accountVersion, err := s.lockAccountVersionForUpdate(scopedCtx, tx, accountID)
	if err != nil {
		return fmt.Errorf("lock account for mailbox sync failure: %w", err)
	}
	if locked, lockErr := s.isAccountLockedTx(scopedCtx, tx, accountID); lockErr != nil {
		return fmt.Errorf("check account lock for mailbox sync failure: %w", lockErr)
	} else if locked {
		return nil
	}
	if observed != nil {
		if err := s.checkMailboxObservationTx(scopedCtx, tx, *observed); err != nil {
			if err == ErrAliasMailboxSyncStale {
				return nil
			}
			return err
		}
	} else if accountVersion != timestamp(expectedAccountVersion) {
		return nil
	}

	atTimestamp := timestamp(at)
	nextAccountVersion, err := s.nextAccountVersion(accountVersion)
	if err != nil {
		return fmt.Errorf("advance account version after mailbox sync failure: %w", err)
	}
	accountResult, err := s.txExecContext(scopedCtx, tx, `
		UPDATE accounts
		SET last_sync_status = ?, last_sync_error = ?, last_synced_at = ?, updated_at = ?
		WHERE id = ? AND updated_at = ?`,
		domain.SyncStatusError, message, atTimestamp, nextAccountVersion, accountID, accountVersion,
	)
	if err != nil {
		return fmt.Errorf("mark mailbox account failed: %w", err)
	}
	if err := requireAffected(accountResult, "account"); err != nil {
		return err
	}
	if err := s.observeSelfHealTx(scopedCtx, tx, accountID, message, at); err != nil {
		return fmt.Errorf("record account health: %w", err)
	}
	if err := s.recordPacingEventTx(scopedCtx, tx, accountID, "sync_failure", at); err != nil {
		return err
	}
	s.InvalidateAccountScope(accountID)
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mailbox sync failure: %w", err)
	}
	s.InvalidateAccountScope(accountID)
	return nil
}

func (s *Store) enabledAliasSetMatchesTx(
	ctx context.Context,
	tx *sql.Tx,
	accountID int64,
	enabledAliases []domain.Alias,
) (bool, error) {
	expectedIDs := make([]int64, len(enabledAliases))
	for index, alias := range enabledAliases {
		expectedIDs[index] = alias.ID
	}
	sort.Slice(expectedIDs, func(left, right int) bool { return expectedIDs[left] < expectedIDs[right] })

	rows, err := s.txQueryContext(ctx, tx, `
		SELECT id
		FROM aliases
		WHERE account_id = ? AND enabled = TRUE
		ORDER BY id`, accountID)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	index := 0
	for rows.Next() {
		var aliasID int64
		if err := rows.Scan(&aliasID); err != nil {
			return false, err
		}
		if index >= len(expectedIDs) || expectedIDs[index] != aliasID {
			return false, nil
		}
		index++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return index == len(expectedIDs), nil
}

func validateMailboxSync(
	accountID int64,
	enabledAliases []domain.Alias,
	result domain.MailboxSyncResult,
) error {
	if accountID < 1 {
		return fmt.Errorf("apply mailbox sync: account ID must be positive")
	}
	if result.State.AccountID != accountID {
		return fmt.Errorf(
			"apply mailbox sync: state account ID %d does not match account %d",
			result.State.AccountID, accountID,
		)
	}
	if result.State.UIDValidity == 0 {
		return fmt.Errorf("apply mailbox sync: state UIDVALIDITY must be positive")
	}
	enabled := make(map[int64]domain.Alias, len(enabledAliases))
	for _, alias := range enabledAliases {
		if alias.ID < 1 {
			return fmt.Errorf("apply mailbox sync: enabled alias ID must be positive")
		}
		if alias.AccountID != accountID {
			return fmt.Errorf(
				"apply mailbox sync: alias %d belongs to account %d, not account %d",
				alias.ID, alias.AccountID, accountID,
			)
		}
		if !alias.Enabled {
			return fmt.Errorf("apply mailbox sync: alias %d is not enabled", alias.ID)
		}
		if _, duplicate := enabled[alias.ID]; duplicate {
			return fmt.Errorf("apply mailbox sync: duplicate enabled alias %d", alias.ID)
		}
		enabled[alias.ID] = alias
	}
	for aliasID, update := range result.LegacySnapshotUpdates {
		_, ok := enabled[aliasID]
		if !ok {
			return fmt.Errorf("apply mailbox sync: legacy snapshot alias %d is not enabled", aliasID)
		}
		if update.AliasID != aliasID {
			return fmt.Errorf(
				"apply mailbox sync: legacy snapshot alias ID %d does not match map key %d",
				update.AliasID, aliasID,
			)
		}
		if update.SnapshotState != domain.SnapshotEmpty ||
			update.UIDValidity != result.State.UIDValidity || update.UID != 0 {
			return fmt.Errorf("apply mailbox sync: legacy snapshot alias %d has invalid empty state", aliasID)
		}
	}
	upstreamUIDs := make(map[uint32]struct{}, len(result.ArchivedMessages))
	for index, message := range result.ArchivedMessages {
		if message.AccountID != accountID || message.UIDValidity != result.State.UIDValidity ||
			message.UID == 0 || message.UID > result.State.LastUID || message.InternalDate.IsZero() {
			return fmt.Errorf("apply mailbox sync: archived message %d has invalid identity", index)
		}
		if _, duplicate := upstreamUIDs[message.UID]; duplicate {
			return fmt.Errorf("apply mailbox sync: archived message UID %d is duplicated", message.UID)
		}
		upstreamUIDs[message.UID] = struct{}{}
		if len(message.AliasIDs) == 0 {
			return fmt.Errorf("apply mailbox sync: archived message %d has no alias recipients", index)
		}
		messageAliases := make(map[int64]struct{}, len(message.AliasIDs))
		for _, aliasID := range message.AliasIDs {
			if _, ok := enabled[aliasID]; !ok {
				return fmt.Errorf("apply mailbox sync: archived message alias %d is not enabled", aliasID)
			}
			if _, duplicate := messageAliases[aliasID]; duplicate {
				return fmt.Errorf("apply mailbox sync: archived message alias %d is duplicated", aliasID)
			}
			messageAliases[aliasID] = struct{}{}
		}
	}
	return nil
}
