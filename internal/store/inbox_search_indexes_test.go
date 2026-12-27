package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestInboxSearchEscapesLiteralTokens(t *testing.T) {
	for _, tc := range []struct{ token, pattern string }{
		{"  50%  ", "%50!%%"}, {"user_name", "%user!_name%"},
		{"Alert!", "%alert!!%"}, {"%_!", "%!%!_!!%"},
		{"a\\b", "%a\\b%"},
	} {
		t.Run(tc.token, func(t *testing.T) {
			queries := 0
			s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.HasPrefix(q, "SELECT EXISTS") {
					return issueRow(false), nil
				}
				queries++
				for _, expression := range []string{
					"m.id IN (SELECT id FROM archived_messages WHERE " + inboxMessageSearchExpression("") + " LIKE $",
					"am.alias_id IN (SELECT id FROM aliases WHERE " + inboxAliasSearchExpression("") + " LIKE $",
					"LOWER(am.otp) LIKE $",
				} {
					if !strings.Contains(q, expression) {
						t.Fatalf("missing searchable expression %s: %s", expression, q)
					}
				}
				if strings.Count(q, "ESCAPE '!'") != 3 || len(args) < 3 {
					t.Fatalf("literal matching: %s %v", q, args)
				}
				for _, arg := range args[:3] {
					if arg.Value != tc.pattern {
						t.Fatalf("pattern=%q want=%q", arg.Value, tc.pattern)
					}
				}
				if strings.HasPrefix(q, "SELECT COUNT(*)") {
					return issueRow(int64(0)), nil
				}
				return &stubRows{}, nil
			}}, time.Now())
			defer s.db.Close()
			items, count, err := s.ListInboxMessages(context.Background(), InboxSearchFilter{Tokens: []string{tc.token}, Limit: 10})
			if err != nil || count != 0 || len(items) != 0 || queries != 2 {
				t.Fatalf("items=%v count=%d queries=%d err=%v", items, count, queries, err)
			}
		})
	}
}

func TestInboxSearchOptionalTrigramIndexes(t *testing.T) {
	var executed []string
	s := newStubStore(&stubConn{
		queryFn: func(string, []driver.NamedValue) (driver.Rows, error) { return issueRow(true), nil },
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, q)
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.db.Close()
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := s.migratePostgresQueryIndexes(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	allSQL := strings.Join(executed, "\n")
	for _, fragment := range []string{
		"CREATE EXTENSION IF NOT EXISTS pg_trgm;",
		"ON archived_messages USING gin ((LOWER(subject || chr(10) || from_json || chr(10) || to_json || chr(10) || cc_json || chr(10) || search_text || chr(10) || search_body)) gin_trgm_ops)",
		"ON aliases USING gin ((LOWER(address || chr(10) || label)) gin_trgm_ops)",
		"EXCEPTION WHEN insufficient_privilege OR undefined_file OR feature_not_supported OR undefined_object THEN NULL;",
		"DROP INDEX CONCURRENTLY IF EXISTS account_runtime_leases_until_idx",
		"DROP INDEX CONCURRENTLY IF EXISTS idx_alias_messages_alias_created_msg",
		"DROP INDEX CONCURRENTLY IF EXISTS account_jobs_ready_idx",
		"DROP INDEX CONCURRENTLY IF EXISTS idx_account_jobs_due_pending",
		"DROP INDEX CONCURRENTLY IF EXISTS apple_family_snapshots_checked_idx",
	} {
		if !strings.Contains(allSQL, fragment) {
			t.Fatalf("missing optional migration fragment %q: %s", fragment, allSQL)
		}
	}
}
