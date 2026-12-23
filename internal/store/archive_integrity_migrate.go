package store

import (
	"context"
	"database/sql"
	"fmt"
)

// These optional columns keep the existing schema version and older readers.
func (s *Store) migrateArchiveIntegrity(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []struct {
		name string
		cols []struct{ name, definition string }
	}{
		{"unattributed_messages", []struct{ name, definition string }{
			{"raw_content_path", "TEXT NOT NULL DEFAULT ''"},
			{"raw_content_bytes", "BIGINT NOT NULL DEFAULT 0"},
			{"raw_content_sha256", "TEXT NOT NULL DEFAULT ''"},
		}},
		{"archived_messages", []struct{ name, definition string }{
			{"parse_error", "TEXT NOT NULL DEFAULT ''"},
			{"content_version", "BIGINT NOT NULL DEFAULT 1"},
		}},
	} {
		for _, col := range table.cols {
			optional := "IF NOT EXISTS "
			if _, err := s.txExecContext(ctx, tx, `ALTER TABLE `+table.name+` ADD COLUMN `+optional+col.name+` `+col.definition); err != nil {
				return fmt.Errorf("extend %s.%s: %w", table.name, col.name, err)
			}
		}
	}
	for _, query := range []string{
		`CREATE TABLE IF NOT EXISTS archive_content_versions (id INTEGER PRIMARY KEY, revision BIGINT NOT NULL)`,
		`INSERT INTO archive_content_versions(id,revision) VALUES(1,0) ON CONFLICT(id) DO NOTHING`,
		// Reserve an entire block in one atomic nextval. Reopening the store
		// must not rewind a sequence with outstanding blocks in other sessions.
		`CREATE SEQUENCE IF NOT EXISTS archive_content_revision_seq INCREMENT BY 256 CACHE 64`,
		`SELECT setval('archive_content_revision_seq', GREATEST(
			(SELECT COALESCE(MAX(revision), 0) FROM archive_content_versions),
			(SELECT COALESCE(MAX(content_version), 0) FROM archived_messages), 1), true)
			FROM archive_content_revision_seq WHERE NOT is_called`,
		`CREATE TABLE IF NOT EXISTS archive_eviction_intents (
			message_id BIGINT PRIMARY KEY,content_version BIGINT NOT NULL,content_path TEXT NOT NULL,
			content_bytes BIGINT NOT NULL,content_sha256 TEXT NOT NULL,created_at BIGINT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS archive_file_gc_intents (
			content_path TEXT PRIMARY KEY,account_id BIGINT NOT NULL,content_version BIGINT NOT NULL,
			content_bytes BIGINT NOT NULL,content_sha256 TEXT NOT NULL,created_at BIGINT NOT NULL)`,
	} {
		if _, err := s.txExecContext(ctx, tx, query); err != nil {
			return fmt.Errorf("extend archive publication data: %w", err)
		}
	}
	return nil
}
