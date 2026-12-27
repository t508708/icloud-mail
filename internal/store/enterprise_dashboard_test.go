package store

import (
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCleanStaleArchiveTempFiles(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := &Store{now: func() time.Time { return now }}
	if err := s.ConfigureMailArchive(t.TempDir(), 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.mailArchiveDir, "account-7"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{
		"source-reset-account-7-old":    3 * time.Hour,
		"source-reset-account-7-recent": 2 * time.Hour,
		"source-reset-account-x-old":    3 * time.Hour,
		"unrelated":                     3 * time.Hour,
	} {
		root := filepath.Join(s.MailArchiveTempDir(), name)
		if err := os.MkdirAll(filepath.Join(root, "archive", "sub"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(root, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	unlock := s.lockMailArchiveAccount(7)
	active := s.cleanStaleArchiveTempFiles(30 * time.Minute)
	unlock()
	if active != 0 {
		t.Fatalf("removed %d active or unrelated entries", active)
	}
	if cleaned := s.cleanStaleArchiveTempFiles(30 * time.Minute); cleaned != 1 {
		t.Fatalf("removed %d entries, want 1", cleaned)
	}
	if _, err := os.Stat(filepath.Join(s.MailArchiveTempDir(), "source-reset-account-7-old")); !os.IsNotExist(err) {
		t.Fatalf("old reset directory remained: %v", err)
	}
}

func TestAuditLogPartialIndexesMatchLiteralPredicates(t *testing.T) {
	want := map[string]string{
		"audit_logs_routine_created_idx":     "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE (" + auditRoutinePredicate + ")",
		"audit_logs_non_routine_created_idx": "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate + " AND NOT (" + auditRoutinePredicate + ")",
		"audit_logs_visible_created_idx":     "ON audit_logs(created_at DESC, id DESC) INCLUDE (action) WHERE " + auditDefaultHiddenActionsPredicate,
	}
	found := make(map[string]string, len(want))
	for _, idx := range additiveQueryIndexes {
		if _, ok := want[idx.name]; ok {
			found[idx.name] = idx.definition
		}
	}
	for name, def := range want {
		if got, ok := found[name]; !ok || got != def {
			t.Fatalf("index %s = %q (present=%v), want %q", name, got, ok, def)
		}
	}

	where, args := auditLogWhere(AuditLogFilter{ExcludeRoutine: true, ExcludePoolAPI: true})
	if len(args) != 0 {
		t.Fatalf("expected literal predicates without bind args, got args=%v where=%s", args, where)
	}
	if !strings.Contains(where, auditDefaultHiddenActionsPredicate) || !strings.Contains(where, auditPoolAPIHiddenActionsPredicate) || !strings.Contains(where, "NOT ("+auditRoutinePredicate+")") {
		t.Fatalf("auditLogWhere missing partial-index predicates: %s", where)
	}
}

func TestDashboardAliasStatsAndAccountListAvoidCorrelatedSubqueries(t *testing.T) {
	var sawBizMailCTE bool
	var sawAccountListJoin bool
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "WITH biz_mail AS") {
			sawBizMailCTE = true
			if strings.Contains(q, "EXISTS (SELECT 1") {
				t.Errorf("dashboard alias stats should not use correlated EXISTS: %s", q)
			}
			return issueRow(int64(10), int64(8), int64(3), int64(1)), nil
		}
		if strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN (") && strings.Contains(q, "GROUP BY account_id") {
			sawAccountListJoin = true
			if strings.Contains(q, "(SELECT COUNT(*) FROM aliases al") {
				t.Errorf("listAccounts should not use correlated alias COUNT subqueries: %s", q)
			}
			return &stubRows{}, nil
		}
		if strings.Contains(q, "FROM pool_members m") {
			return issueRow(int64(0), int64(0), int64(0), int64(0), int64(0)), nil
		}
		if strings.Contains(q, "FROM pool_clients WHERE deleted_at=0") {
			return issueRow(int64(0), int64(0)), nil
		}
		if strings.Contains(q, "FROM apple_alias_creation_events") {
			return issueRow(int64(0), int64(0)), nil
		}
		if strings.Contains(q, "FROM archived_messages") {
			return issueRow(int64(0), int64(0), int64(0)), nil
		}
		if strings.Contains(q, "FROM unattributed_messages") {
			return issueRow(int64(0)), nil
		}
		if strings.Contains(q, "SELECT COUNT(*)") {
			return issueRow(int64(0)), nil
		}
		return &stubRows{}, nil
	}}, time.Unix(1_800_000_000, 0))
	defer s.db.Close()

	if _, err := s.ListAccounts(context.Background()); err != nil {
		t.Fatalf("ListAccounts: %v", err)
	}
	if !sawAccountListJoin {
		t.Fatal("ListAccounts did not execute aggregated LEFT JOIN query")
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	summary, err := s.GetDashboardSummary(context.Background(), now, now.Add(-12*time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("GetDashboardSummary: %v", err)
	}
	if !sawBizMailCTE {
		t.Fatal("DashboardSummary did not execute biz_mail CTE query")
	}
	if summary.Aliases.Total != 10 || summary.Aliases.Enabled != 8 || summary.Aliases.WithMail != 3 || summary.Aliases.WithMail24h != 1 {
		t.Fatalf("unexpected alias summary: %+v", summary.Aliases)
	}
}
