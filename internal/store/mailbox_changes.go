package store

import (
	"context"
	"database/sql"
	"time"

	"icloud-api/internal/domain"
)

// PublicMailboxStatusSummary is the small STATUS response for a public
// mailbox. TotalBytes is the sum of stored message content bytes.
type PublicMailboxStatusSummary struct {
	TotalCount  int
	UnseenCount int
	UIDValidity uint32
	UIDNext     uint32
	TotalBytes  int64
}

// ListPublicMailboxMessages reads the message list and consumption flags in
// one snapshot. The local mailbox UID is not the UID of the source receiver.
func (s *Store) ListPublicMailboxMessages(ctx context.Context, aliasID int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, error) {
	messages, seen, _, _, err := s.ListPublicMailboxMessagesSnapshot(ctx, aliasID, limit)
	return messages, seen, err
}

// ListPublicMailboxMessagesSnapshot reads messages, consumption flags,
// UIDVALIDITY, and UIDNEXT from one repeatable-read snapshot for a consistent
// IMAP response.
func (s *Store) ListPublicMailboxMessagesSnapshot(ctx context.Context, aliasID int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, uint32, uint32, error) {
	if aliasID < 1 || limit < 1 {
		return nil, nil, 0, 0, ErrPoolInput
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, nil, 0, 0, err
	}
	defer tx.Rollback()
	rows, err := s.txQueryContext(ctx, tx, `
		SELECT EXISTS (
			SELECT 1 FROM receiver_consumed_messages c
			WHERE c.alias_id = am.alias_id AND c.receiver_id = m.source_receiver_id
			  AND c.source_version = m.source_version AND c.uid_validity = m.uid_validity
			  AND c.uid = m.upstream_uid
		), `+archivedMailboxColumns+`
		FROM alias_messages am
		JOIN aliases al ON al.id = am.alias_id
		JOIN archived_messages m ON m.id = am.message_id
		WHERE am.alias_id = ? ORDER BY am.mailbox_uid LIMIT ?`, aliasID, limit)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	defer rows.Close()
	var messages []domain.ArchivedMailboxMessage
	seen := make(map[uint32]bool)
	for rows.Next() {
		var consumed bool
		msg, err := scanArchivedMailboxMessage(mailboxRow{rows, []any{&consumed}})
		if err != nil {
			return nil, nil, 0, 0, err
		}
		messages = append(messages, msg)
		if consumed {
			seen[msg.MailboxUID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, 0, 0, err
	}
	var uidValidity, uidNext int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT mailbox_uid_validity, mailbox_uid_next FROM aliases WHERE id=?`, aliasID).Scan(&uidValidity, &uidNext); err != nil {
		return nil, nil, 0, 0, err
	}
	if uidValidity < 1 || uidValidity > 4294967295 || uidNext < 1 || uidNext > 4294967295 {
		return nil, nil, 0, 0, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, 0, 0, err
	}
	return messages, seen, uint32(uidValidity), uint32(uidNext), nil
}

// GetPublicMailboxStatusSummary aggregates STATUS fields without loading
// message headers, addresses, or bodies.
func (s *Store) GetPublicMailboxStatusSummary(ctx context.Context, aliasID int64) (PublicMailboxStatusSummary, error) {
	if aliasID < 1 {
		return PublicMailboxStatusSummary{}, ErrPoolInput
	}
	var summary PublicMailboxStatusSummary
	var uidValidity, uidNext int64
	err := s.queryRowContext(ctx, `
		SELECT COUNT(am.message_id),
			COALESCE(SUM(CASE WHEN am.message_id IS NOT NULL AND NOT EXISTS (
				SELECT 1 FROM receiver_consumed_messages c
				WHERE c.alias_id=am.alias_id AND c.receiver_id=m.source_receiver_id
				  AND c.source_version=m.source_version AND c.uid_validity=m.uid_validity
				  AND c.uid=m.upstream_uid
			) THEN 1 ELSE 0 END), 0),
			al.mailbox_uid_validity,
			al.mailbox_uid_next,
			COALESCE(SUM(m.content_bytes), 0)
		FROM aliases al
		LEFT JOIN alias_messages am ON am.alias_id=al.id
		LEFT JOIN archived_messages m ON m.id=am.message_id
		WHERE al.id=?
		GROUP BY al.mailbox_uid_validity, al.mailbox_uid_next`, aliasID).
		Scan(&summary.TotalCount, &summary.UnseenCount, &uidValidity, &uidNext, &summary.TotalBytes)
	if err != nil {
		return PublicMailboxStatusSummary{}, err
	}
	if uidValidity < 1 || uidValidity > 4294967295 || uidNext < 1 || uidNext > 4294967295 {
		return PublicMailboxStatusSummary{}, ErrNotFound
	}
	summary.UIDValidity = uint32(uidValidity)
	summary.UIDNext = uint32(uidNext)
	return summary, nil
}

func (s *Store) GetPublicMailboxStatusCounts(ctx context.Context, aliasID int64) (int, int, uint32, uint32, int64, error) {
	summary, err := s.GetPublicMailboxStatusSummary(ctx, aliasID)
	return summary.TotalCount, summary.UnseenCount, summary.UIDValidity, summary.UIDNext, summary.TotalBytes, err
}

// MailboxChanges subscribes to the next committed archive publication for an
// account. All current subscribers share a channel; publishing never waits for them.
func (s *Store) MailboxChanges(accountID int64) (<-chan struct{}, time.Duration) {
	if s == nil || accountID < 1 {
		return nil, 0
	}
	s.mailboxChangesMu.Lock()
	defer s.mailboxChangesMu.Unlock()
	if s.mailboxChanges == nil {
		s.mailboxChanges = make(map[int64]chan struct{})
	}
	changed := s.mailboxChanges[accountID]
	if changed == nil {
		changed = make(chan struct{})
		s.mailboxChanges[accountID] = changed
	}
	return changed, 3 * time.Second
}

func (s *Store) notifyMailboxChanges(accountID int64) {
	s.PublishOperationalEvent("mail_sync", "info", accountID, s.now())
	s.mailboxChangesMu.Lock()
	defer s.mailboxChangesMu.Unlock()
	if changed := s.mailboxChanges[accountID]; changed != nil {
		delete(s.mailboxChanges, accountID)
		close(changed)
	}
}
