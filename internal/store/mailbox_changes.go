package store

import (
	"context"
	"time"

	"icloud-api/internal/domain"
)

// ListPublicMailboxMessages reads the message list and consumption flags in
// one snapshot. The local mailbox UID is not the UID of the source receiver.
func (s *Store) ListPublicMailboxMessages(ctx context.Context, aliasID int64, limit int) ([]domain.ArchivedMailboxMessage, map[uint32]bool, error) {
	if aliasID < 1 || limit < 1 {
		return nil, nil, ErrPoolInput
	}
	rows, err := s.queryContext(ctx, `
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
		return nil, nil, err
	}
	defer rows.Close()
	var messages []domain.ArchivedMailboxMessage
	seen := make(map[uint32]bool)
	for rows.Next() {
		var consumed bool
		msg, err := scanArchivedMailboxMessage(mailboxRow{rows, []any{&consumed}})
		if err != nil {
			return nil, nil, err
		}
		messages = append(messages, msg)
		if consumed {
			seen[msg.MailboxUID] = true
		}
	}
	return messages, seen, rows.Err()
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
