package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"
)

const capabilityStatuses = `'not_configured','ready','refreshing','backoff','action_required','revoked','standby'`

func (s *Store) migrateCapabilityStandby(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.conname, pg_get_constraintdef(c.oid) FROM pg_constraint c
		JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attname='status'
		WHERE c.conrelid='capability_sessions'::regclass AND c.contype='c'
		AND c.conkey=ARRAY[a.attnum]::smallint[]`)
	if err != nil {
		return err
	}
	var names []string
	found := false
	enum := regexp.MustCompile(`(?i)^\s*CHECK\s*\(\s*\(*\s*"?status\b"?.*(?:\bIN\s*\(|=\s*ANY\s*\()`)
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			rows.Close()
			return err
		}
		if !enum.MatchString(definition) {
			continue
		}
		found = true
		if !strings.Contains(definition, "'standby'") {
			names = append(names, name)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if !found {
		names = append(names, "capability_sessions_standby_status_check")
	}
	for _, name := range names {
		quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		for _, statement := range []string{
			`ALTER TABLE capability_sessions DROP CONSTRAINT IF EXISTS ` + quoted,
			`ALTER TABLE capability_sessions ADD CONSTRAINT ` + quoted + ` CHECK(status IN (` + capabilityStatuses + `))`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("extend capability statuses: %w", err)
			}
		}
	}
	return nil
}
