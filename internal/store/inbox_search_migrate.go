package store

import (
	"context"
	"database/sql"
	"encoding/json"

	"icloud-api/internal/domain"
)

func decodeInboxSearchAddresses(message *domain.ArchivedMessage, from, to, cc string) error {
	for _, item := range []struct {
		raw    string
		target *[]domain.MailAddress
	}{{from, &message.From}, {to, &message.To}, {cc, &message.CC}} {
		if item.raw != "" {
			if err := json.Unmarshal([]byte(item.raw), item.target); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) migrateInboxSearch(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct{ name, definition string }{
		{"search_text", "TEXT NOT NULL DEFAULT ''"},
		{"search_body", "TEXT NOT NULL DEFAULT ''"},
		{"search_has_attachment", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"search_version", "INTEGER NOT NULL DEFAULT 0"},
	} {
		present, err := s.hasSourceColumnTx(ctx, tx, "archived_messages", column.name)
		if err != nil {
			return err
		}
		if !present {
			if _, err := s.txExecContext(ctx, tx, "ALTER TABLE archived_messages ADD COLUMN "+column.name+" "+column.definition); err != nil {
				return err
			}
		}
	}
	// Only bounded integer keys are indexed; MIME text can exceed PostgreSQL B-tree limits.
	_, err := s.txExecContext(ctx, tx, `CREATE INDEX IF NOT EXISTS archived_messages_search_pending_idx ON archived_messages(id) WHERE search_version = 0`)
	return err
}
