package store

import (
	"context"
	"fmt"

	"icloud-api/internal/domain"
)

// ListReceiverSeenSources includes current and former sources with pending
// work. A source remains usable after its forwarding drain has ended.
func (s *Store) ListReceiverSeenSources(ctx context.Context, accountID int64) ([]domain.MailReceiver, error) {
	if accountID < 1 {
		return nil, fmt.Errorf("invalid receiver Seen account")
	}
	rows, err := s.queryContext(ctx, `SELECT `+receiverColumns+` FROM mail_receivers
		WHERE ((shared=FALSE AND owner_account_id=?) OR (shared=TRUE AND EXISTS(SELECT 1 FROM accounts a WHERE a.id=? AND a.receiver_id=mail_receivers.id AND a.enabled=TRUE))) AND enabled=TRUE AND receiver_type='imap'
		AND EXISTS(SELECT 1 FROM receiver_seen_tasks t WHERE t.account_id=? AND t.receiver_id=mail_receivers.id AND t.source_version=mail_receivers.source_version)
		ORDER BY id`, accountID, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]domain.MailReceiver, 0)
	for rows.Next() {
		r, err := scanMailReceiver(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func (s *Store) ListReceiverSeenTaskAccountIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.queryContext(ctx, `SELECT t.account_id FROM receiver_seen_tasks t
		JOIN mail_receivers r ON r.id=t.receiver_id AND r.source_version=t.source_version
		AND ((r.shared=FALSE AND r.owner_account_id=t.account_id) OR (r.shared=TRUE AND EXISTS(SELECT 1 FROM accounts a WHERE a.id=t.account_id AND a.receiver_id=r.id AND a.enabled=TRUE)))
		WHERE r.enabled=TRUE AND r.receiver_type='imap' GROUP BY t.account_id ORDER BY MIN(t.created_at),t.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		items = append(items, id)
	}
	return items, rows.Err()
}

func (s *Store) ListReceiverSeenTasks(ctx context.Context, accountID, receiverID, sourceVersion int64, limit int) ([]domain.SeenTask, error) {
	if accountID < 1 || receiverID < 1 || sourceVersion < 1 || limit < 1 {
		return nil, fmt.Errorf("invalid receiver Seen request")
	}
	rows, err := s.queryContext(ctx, `SELECT t.account_id,t.uid_validity,t.uid,t.created_at FROM receiver_seen_tasks t
		JOIN mail_receivers r ON r.id=t.receiver_id AND r.source_version=t.source_version
		AND ((r.shared=FALSE AND r.owner_account_id=t.account_id) OR (r.shared=TRUE AND EXISTS(SELECT 1 FROM accounts a WHERE a.id=t.account_id AND a.receiver_id=r.id AND a.enabled=TRUE)))
		WHERE t.account_id=? AND t.receiver_id=? AND t.source_version=? AND r.enabled=TRUE AND r.receiver_type='imap'
		ORDER BY t.created_at,t.uid_validity,t.uid LIMIT ?`, accountID, receiverID, sourceVersion, limit)
	if err != nil {
		return nil, err
	}
	return scanSeenTasks(rows, "receiver")
}
