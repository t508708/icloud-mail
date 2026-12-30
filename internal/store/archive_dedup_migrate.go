package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"

	"icloud-api/internal/domain"
)

type archiveDedupEntry struct {
	id, accountID, uid, receivedAt               int64
	rawMessageID, messageID, subject, state, otp string
}

type archiveDedupGroup struct {
	entries          []archiveDedupEntry
	adoptedMessageID string
}

func (e archiveDedupEntry) matches(other archiveDedupEntry) bool {
	if e.accountID != other.accountID {
		return false
	}
	if e.id == other.id {
		return true
	}
	m1, m2 := domain.NormalizeMessageID(e.messageID), domain.NormalizeMessageID(other.messageID)
	if m1 != "" && m2 != "" {
		return m1 == m2
	}
	return e.otp != "" && e.otp == other.otp && e.subject == other.subject &&
		e.receivedAt >= other.receivedAt-int64(90*time.Second) && e.receivedAt <= other.receivedAt+int64(90*time.Second)
}

func (e archiveDedupEntry) quality() int {
	if e.state == archiveContentAvailable {
		return 2
	}
	return 1
}

func compareArchiveEntries(a, b archiveDedupEntry) int {
	if d := b.quality() - a.quality(); d != 0 {
		return d
	}
	if d := cmp.Compare(a.receivedAt, b.receivedAt); d != 0 {
		return d
	}
	return cmp.Compare(a.id, b.id)
}

// Only the keeper supplies the OTP window. A keeper without a Message-ID
// adopts the first matching ID so it cannot bridge distinct resends.
func archiveDedupGroups(entries []archiveDedupEntry) [][]archiveDedupEntry {
	grouped := archiveDedupGroupsWithAdopted(entries)
	out := make([][]archiveDedupEntry, len(grouped))
	for i := range grouped {
		out[i] = grouped[i].entries
	}
	return out
}

func archiveDedupGroupsWithAdopted(entries []archiveDedupEntry) []archiveDedupGroup {
	if !slices.IsSortedFunc(entries, compareArchiveEntries) {
		slices.SortFunc(entries, compareArchiveEntries)
	}
	groups := make([]archiveDedupGroup, 0, len(entries))
	type messageKey struct {
		accountID int64
		messageID string
	}
	type otpKey struct {
		accountID    int64
		otp, subject string
		bucket       int64
	}
	var messageCount, otpCount int
	for i := range entries {
		if entries[i].messageID != "" {
			messageCount++
		}
		if entries[i].otp != "" {
			otpCount++
		}
	}
	byMessage := make(map[messageKey]int, messageCount)
	byOTP := make(map[otpKey]int, otpCount)
	for i, entry := range entries {
		group := -1
		normID := domain.NormalizeMessageID(entry.messageID)
		key := messageKey{entry.accountID, normID}
		if normID != "" {
			if idx, ok := byMessage[key]; ok {
				group = idx
			}
		}
		var bucket int64
		if group < 0 && entry.otp != "" {
			bucket = entry.receivedAt / int64(90*time.Second)
			if entry.receivedAt < 0 && entry.receivedAt%int64(90*time.Second) != 0 {
				bucket--
			}
			for b := bucket - 1; b <= bucket+1; b++ {
				idx, ok := byOTP[otpKey{entry.accountID, entry.otp, entry.subject, b}]
				if !ok || (group >= 0 && idx >= group) {
					continue
				}
				if (normID == "" || groups[idx].adoptedMessageID == "" || groups[idx].adoptedMessageID == normID) && groups[idx].entries[0].matches(entry) {
					group = idx
				}
			}
		}
		if group >= 0 {
			groups[group].entries = append(groups[group].entries, entry)
			if normID != "" && groups[group].adoptedMessageID == "" {
				groups[group].adoptedMessageID = normID
				byMessage[key] = group
			}
			continue
		}
		group = len(groups)
		// Cap at one so appending a duplicate cannot overwrite the next entry.
		groups = append(groups, archiveDedupGroup{
			entries:          entries[i : i+1 : i+1],
			adoptedMessageID: normID,
		})
		if normID != "" {
			byMessage[key] = group
		}
		if entry.otp != "" {
			byOTP[otpKey{entry.accountID, entry.otp, entry.subject, bucket}] = group
		}
	}
	return groups
}

// Callers hold the account write lock before reading links. incomingID == 0
// reconciles history; otherwise an unlinked incoming publication participates
// without allocating a mailbox UID or creating a second webhook event.
func (s *Store) deduplicateAliasArchiveTx(ctx context.Context, tx *sql.Tx, aliasID, incomingID int64, incomingOTP string) (bool, error) {
	query := `
		SELECT m.id,m.account_id,m.message_id,
		       CASE WHEN m.message_id<>'' THEN m.message_id ELSE COALESCE(am.dedup_message_id,'') END,
		       m.subject,m.internal_date,m.content_state,
		       COALESCE(am.mailbox_uid,0),COALESCE(am.otp,'')
		FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id
		WHERE am.alias_id=?`
	args := []any{aliasID}
	if incomingID > 0 {
		// Each branch starts from an indexed identity; never scan the alias's
		// complete history during publication. UNION also removes repeated IDs.
		query = `
			SELECT m.id,m.account_id,m.message_id,
			       CASE WHEN m.message_id<>'' THEN m.message_id ELSE COALESCE(am.dedup_message_id,'') END,
			       m.subject,m.internal_date,m.content_state,
			       COALESCE(am.mailbox_uid,0),COALESCE(am.otp,'')
			FROM archived_messages m
			LEFT JOIN alias_messages am ON am.message_id=m.id AND am.alias_id=?
			WHERE m.id IN (
				SELECT ?
				UNION
				SELECT existing.id FROM archived_messages incoming
				JOIN archived_messages existing ON existing.account_id=incoming.account_id AND existing.message_id=incoming.message_id
				JOIN alias_messages linked ON linked.message_id=existing.id AND linked.alias_id=?
				WHERE incoming.id=? AND incoming.message_id<>''
				UNION
				SELECT existing.id FROM archived_messages incoming
				JOIN alias_messages linked ON linked.alias_id=? AND linked.dedup_message_id=incoming.message_id
				JOIN archived_messages existing ON existing.id=linked.message_id
				WHERE incoming.id=? AND incoming.message_id<>'' AND existing.account_id=incoming.account_id`
		args = []any{aliasID, incomingID, aliasID, incomingID, aliasID, incomingID}
		if incomingOTP != "" {
			query += `
				UNION
				SELECT existing.id FROM alias_messages linked
				JOIN archived_messages existing ON existing.id=linked.message_id
				JOIN archived_messages incoming ON incoming.id=?
				WHERE linked.alias_id=? AND linked.otp=? AND linked.otp<>''
				  AND existing.account_id=incoming.account_id AND existing.subject=incoming.subject
				  AND (
				    incoming.message_id=''
				    OR COALESCE(NULLIF(existing.message_id,''), linked.dedup_message_id)=''
				    OR LOWER(incoming.message_id)=LOWER(COALESCE(NULLIF(existing.message_id,''), linked.dedup_message_id))
				  )
				  AND existing.internal_date BETWEEN incoming.internal_date-? AND incoming.internal_date+?`
			args = append(args, incomingID, aliasID, incomingOTP, int64(90*time.Second), int64(90*time.Second))
		}
		query += ")"
	}
	rows, err := s.txQueryContext(ctx, tx, query, args...)
	if err != nil {
		return false, err
	}
	var entries []archiveDedupEntry
	for rows.Next() {
		var e archiveDedupEntry
		if err := rows.Scan(&e.id, &e.accountID, &e.rawMessageID, &e.messageID, &e.subject, &e.receivedAt, &e.state, &e.uid, &e.otp); err != nil {
			_ = rows.Close()
			return false, err
		}
		if e.id == incomingID && !domain.IsSixDigitOTP(e.otp) {
			e.otp = incomingOTP
		}
		entries = append(entries, e)
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return false, readErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if len(entries) == 1 {
		return entries[0].id == incomingID && entries[0].uid > 0, nil
	}
	handled := false
	var deleted, links, keepers, oldSources, newSources []int64
	var otps, dedupMessageIDs []string
	for _, grouped := range archiveDedupGroupsWithAdopted(entries) {
		group := grouped.entries
		keeper := group[0]
		var link archiveDedupEntry
		otp := ""
		containsIncoming := false
		for _, e := range group {
			containsIncoming = containsIncoming || e.id == incomingID
			if e.uid > 0 && (link.uid == 0 || e.uid < link.uid) {
				link = e
			}
			if otp == "" && domain.IsSixDigitOTP(e.otp) {
				otp = e.otp
			}
		}
		if link.uid == 0 {
			continue
		}
		handled = handled || containsIncoming
		if len(group) == 1 {
			continue
		}
		for _, e := range group {
			if e.uid == 0 || e.id == link.id {
				continue
			}
			deleted = append(deleted, e.id)
		}
		dedupMessageID := ""
		if domain.NormalizeMessageID(keeper.rawMessageID) == "" {
			dedupMessageID = grouped.adoptedMessageID
		}
		links = append(links, link.id)
		keepers = append(keepers, keeper.id)
		otps = append(otps, otp)
		dedupMessageIDs = append(dedupMessageIDs, dedupMessageID)
		// Pending deliveries read through alias_messages; retain their event IDs,
		// claims and frozen payloads while moving the source reference.
		for _, e := range group {
			if e.id == keeper.id {
				continue
			}
			oldSources = append(oldSources, e.id)
			newSources = append(newSources, keeper.id)
		}
	}
	if len(keepers) == 0 {
		return handled, nil
	}
	// Free conflicting links before moving each group's oldest mailbox UID.
	if len(deleted) > 0 {
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM alias_messages WHERE alias_id=$1 AND message_id=ANY($2::bigint[])`, aliasID, deleted); err != nil {
			return false, err
		}
	}
	if _, err := s.txExecContext(ctx, tx, `
		UPDATE alias_messages am SET message_id=d.keeper, otp=d.code, dedup_message_id=d.dedup_message_id
		FROM unnest($2::bigint[], $3::bigint[], $4::text[], $5::text[]) AS d(link,keeper,code,dedup_message_id)
		WHERE am.alias_id=$1 AND am.message_id=d.link`, aliasID, links, keepers, otps, dedupMessageIDs); err != nil {
		return false, err
	}
	if _, err := s.txExecContext(ctx, tx, `
		UPDATE pool_webhook_deliveries p SET message_id=d.keeper
		FROM unnest($2::bigint[], $3::bigint[]) AS d(source_id,keeper)
		WHERE p.alias_id=$1 AND p.message_id=d.source_id`, aliasID, oldSources, newSources); err != nil {
		return false, err
	}
	// Preserve delivery history and frozen payloads, but retire redundant
	// outstanding events. A delivered event wins, then an active claim.
	if _, err := s.txExecContext(ctx, tx, `
			UPDATE pool_webhook_deliveries SET status='canceled',last_error='duplicate archived message'
			WHERE alias_id=$1 AND message_id=ANY($2::bigint[]) AND status IN ('pending','sending')
			AND EXISTS (
				SELECT 1 FROM pool_webhook_deliveries other
				WHERE other.alias_id=pool_webhook_deliveries.alias_id
				  AND other.message_id=pool_webhook_deliveries.message_id
				  AND other.client_id=pool_webhook_deliveries.client_id
				  AND other.event_type=pool_webhook_deliveries.event_type
				  AND (other.status='delivered'
				    OR other.status='sending' AND pool_webhook_deliveries.status='pending'
				    OR other.status=pool_webhook_deliveries.status AND other.id<pool_webhook_deliveries.id)
			)`, aliasID, keepers); err != nil {
		return false, err
	}
	return handled, nil
}

func (s *Store) migrateArchiveAliasDedup(ctx context.Context, tx *sql.Tx) error {
	exists, err := s.pgColumnExists(ctx, tx, "alias_messages", "dedup_message_id")
	if err != nil {
		return err
	}
	if !exists {
		if _, err := s.txExecContext(ctx, tx, `ALTER TABLE alias_messages ADD COLUMN IF NOT EXISTS dedup_message_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS alias_messages_message_alias_idx
		ON alias_messages(message_id,alias_id)`); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS unattributed_messages_raw_content_path_idx
		ON unattributed_messages(raw_content_path) WHERE raw_content_path <> ''`); err != nil {
		return err
	}
	var applied bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM schema_migration_revisions WHERE slug='archive_alias_dedup')`).Scan(&applied); err != nil || applied {
		return err
	}
	for _, query := range []string{
		`CREATE INDEX IF NOT EXISTS archived_messages_account_message_id ON archived_messages(account_id,message_id)`,
		`CREATE INDEX IF NOT EXISTS pool_webhook_alias_message ON pool_webhook_deliveries(alias_id,message_id,client_id,event_type)`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return err
		}
	}
	// Lock every account in the same order as archive publication. Read aliases
	// only after these locks so a concurrent first publication is included.
	rows, err := s.txQueryContext(ctx, tx, `SELECT id FROM accounts ORDER BY id`)
	if err != nil {
		return err
	}
	var accountIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		accountIDs = append(accountIDs, id)
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	for _, id := range accountIDs {
		if err := s.lockAccountForUpdate(ctx, tx, id); err != nil {
			return err
		}
	}
	rows, err = s.txQueryContext(ctx, tx, `SELECT DISTINCT alias_id FROM alias_messages ORDER BY alias_id`)
	if err != nil {
		return err
	}
	var aliasIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		aliasIDs = append(aliasIDs, id)
	}
	readErr = rows.Err()
	closeErr = rows.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	for _, id := range aliasIDs {
		if _, err := s.deduplicateAliasArchiveTx(ctx, tx, id, 0, ""); err != nil {
			return err
		}
	}
	return nil
}
