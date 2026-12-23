package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/domain"
)

// Nil AccountIDs selects every account; a non-nil empty slice selects none.
type InboxSearchFilter struct {
	Tokens        []string
	HasAttachment *bool
	AccountIDs    []int64
	AliasID       int64
	Sort          string
	Order         string
	Limit         int
	Offset        int
	// Scan uses a stable identity cursor instead of the presentation order.
	Scan           bool
	AfterMessageID int64
	AfterAliasID   int64
}

var ErrInboxSearchPending = errors.New("inbox search projection pending")

// Match upstream identity, not the alias-local UID exposed by archive lists.
const inboxSearchLatestIdentity = `m.source_receiver_id = latest_messages.source_receiver_id
	AND m.source_version = latest_messages.source_version
	AND m.uid_validity = latest_messages.uid_validity AND m.upstream_uid = latest_messages.uid
	AND m.message_id = latest_messages.message_id AND m.internal_date = latest_messages.internal_date`

func (s *Store) GetInboxSearchLatestMessage(ctx context.Context, messageID, aliasID int64) (domain.LatestMessage, error) {
	return scanLatestMessage(s.queryRowContext(ctx, `SELECT `+latestMessageColumns+` FROM latest_messages
		WHERE alias_id = ? AND EXISTS (SELECT 1 FROM archived_messages m
		JOIN alias_messages am ON am.message_id=m.id
		WHERE m.id=? AND am.alias_id=latest_messages.alias_id AND `+inboxSearchLatestIdentity+`)`, aliasID, messageID))
}

type InboxSearchMessage struct {
	domain.ArchivedMailboxMessage
	AliasAddress string
	AliasLabel   string
	AccountID    int64
	AccountEmail string
}

func inboxAccountCondition(ids []int64) (string, []any) {
	if ids == nil {
		return "", nil
	}
	if len(ids) == 0 {
		return " AND 1 = 0", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return " AND al.account_id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")", args
}

// ListInboxMessages sorts metadata in SQL, leaving MIME parsing to the caller.
func (s *Store) ListInboxMessages(ctx context.Context, filter InboxSearchFilter) ([]InboxSearchMessage, int, error) {
	column := "m.internal_date"
	switch filter.Sort {
	case "", "received_at":
	case "size_bytes":
		column = "m.content_bytes"
	case "subject":
		column = "LOWER(m.subject)"
	default:
		return nil, 0, ErrPoolInput
	}
	direction := "DESC"
	switch filter.Order {
	case "", "desc":
	case "asc":
		direction = "ASC"
	default:
		return nil, 0, ErrPoolInput
	}
	if filter.Limit < 1 || filter.Limit > 600 || filter.Offset < 0 || filter.AliasID < 0 {
		return nil, 0, ErrPoolInput
	}
	for _, id := range filter.AccountIDs {
		if id < 1 {
			return nil, 0, ErrPoolInput
		}
	}
	if filter.AccountIDs != nil && len(filter.AccountIDs) == 0 {
		return []InboxSearchMessage{}, 0, nil
	}
	from := ` FROM alias_messages am JOIN aliases al ON al.id = am.alias_id
		JOIN accounts ac ON ac.id = al.account_id JOIN archived_messages m ON m.id = am.message_id
		WHERE COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'`
	condition, args := inboxAccountCondition(filter.AccountIDs)
	from += condition
	if filter.AliasID > 0 {
		from += " AND al.id = ?"
		args = append(args, filter.AliasID)
	}
	if len(filter.Tokens) > 0 || filter.HasAttachment != nil {
		var pending int
		if err := s.queryRowContext(ctx, "SELECT COUNT(*)"+from+` AND (m.search_version = 0 OR m.search_text = '' OR
		(m.content_state <> 'available' AND EXISTS (SELECT 1 FROM latest_messages
		WHERE latest_messages.alias_id=al.id AND `+inboxSearchLatestIdentity+`)))`, args...).Scan(&pending); err != nil {
			return nil, 0, err
		}
		if pending > 0 {
			return nil, 0, ErrInboxSearchPending
		}
	}
	if filter.HasAttachment != nil {
		from += " AND m.search_has_attachment = ?"
		args = append(args, *filter.HasAttachment)
	}
	contains, newline := "strpos", "chr(10)"
	for _, token := range filter.Tokens {
		token = strings.ToLower(strings.TrimSpace(token))
		if token == "" {
			continue
		}
		from += " AND (" + contains + "(LOWER(m.subject || " + newline + " || m.from_json || " + newline + " || m.to_json || " + newline + " || m.cc_json || " + newline + " || m.search_text || " + newline + " || m.search_body || " + newline + " || am.otp), ?) > 0 OR " + contains + "(LOWER(al.address || " + newline + " || al.label), ?) > 0)"
		args = append(args, token, token)
	}
	var total int
	if !filter.Scan {
		if err := s.queryRowContext(ctx, "SELECT COUNT(*)"+from, args...).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count inbox messages: %w", err)
		}
	} else {
		if filter.Offset != 0 || filter.AfterMessageID < 0 || filter.AfterAliasID < 0 {
			return nil, 0, ErrPoolInput
		}
		from += " AND (m.id > ? OR (m.id = ? AND al.id > ?))"
		args = append(args, filter.AfterMessageID, filter.AfterMessageID, filter.AfterAliasID)
		column, direction = "m.id", "ASC"
	}
	args = append(args, filter.Limit, filter.Offset)
	rows, err := s.queryContext(ctx, "SELECT al.address, al.label, ac.id, ac.email, "+archivedMailboxColumns+from+
		" ORDER BY "+column+" "+direction+", m.id "+direction+", al.id "+direction+" LIMIT ? OFFSET ?", args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list inbox messages: %w", err)
	}
	defer rows.Close()
	items := make([]InboxSearchMessage, 0)
	for rows.Next() {
		var item InboxSearchMessage
		item.ArchivedMailboxMessage, err = scanArchivedMailboxMessage(inboxSearchScanner{row: rows, item: &item})
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}

type inboxSearchScanner struct {
	row  rowScanner
	item *InboxSearchMessage
}

func (scanner inboxSearchScanner) Scan(dest ...any) error {
	i := scanner.item
	return scanner.row.Scan(append([]any{&i.AliasAddress, &i.AliasLabel, &i.AccountID, &i.AccountEmail}, dest...)...)
}
