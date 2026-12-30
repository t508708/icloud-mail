package store

import (
	"context"
	"database/sql/driver"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestConsumeLatestMessageRejectsAccountError(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	claimed := false
	s := newPoolClaimStubStoreWithExec(now, func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT account_id FROM aliases"):
			return issueRow(int64(7)), nil
		case strings.Contains(q, "SELECT updated_at FROM accounts"):
			return issueRow(timestamp(now)), nil
		case strings.Contains(q, "SELECT lm.source_receiver_id"):
			return issueRow(int64(0), int64(0), int64(0), int64(0)), nil
		case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM receiver_consumed_messages"):
			return issueRow(false), nil
		default:
			t.Errorf("unexpected query: %s", q)
			return &stubRows{}, nil
		}
	}, func(q string, args []driver.NamedValue) (driver.Result, error) {
		q = strings.Join(strings.Fields(q), " ")
		if !strings.HasPrefix(q, "INSERT INTO receiver_consumed_messages") ||
			!strings.Contains(q, "AND al.last_sync_status <> $7 AND account.last_sync_status <> $8 AND (") ||
			len(args) < 9 || args[6].Value != domain.SyncStatusError || args[7].Value != domain.SyncStatusError || args[8].Value != domain.SyncStatusOK {
			t.Errorf("missing sync status guards or unexpected write: %s, args=%v", q, args)
		}
		claimed = true
		return driver.RowsAffected(0), nil
	})
	defer s.db.Close()
	ok, err := s.ConsumeLatestMessage(context.Background(), 11, []byte("key"), now, now, 1, 2, now)
	if err != nil || ok || !claimed {
		t.Fatalf("claim attempted=%v consumed=%v err=%v", claimed, ok, err)
	}
}

func TestPoolLeaseAccountShareLock(t *testing.T) {
	ctx := context.Background()
	for _, nowait := range []bool{false, true} {
		want := "FOR SHARE OF a"
		if nowait {
			want += " NOWAIT"
		}
		accountLocked := false
		s := newPoolClaimStubStoreWithExec(time.Now(), func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if !accountLocked || !strings.HasSuffix(strings.TrimSpace(q), "FOR UPDATE OF l") {
				t.Errorf("expected lease update lock after account share lock: %s", q)
			}
			return issueRow("lease", int64(11), "a@example.com", "client", "project", "req", "leased", "exclusive", int64(1), int64(2), int64(1)), nil
		}, func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if !strings.HasSuffix(strings.TrimSpace(q), want) || strings.Contains(q, "FOR UPDATE OF a") {
				t.Errorf("expected %s, got %s", want, q)
			}
			accountLocked = true
			return driver.RowsAffected(1), nil
		})
		defer s.db.Close()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		lease, err := s.lockPoolLeaseTx(ctx, tx, "lease", "client", nowait)
		_ = tx.Rollback()
		if err != nil || lease.ID != "lease" {
			t.Fatalf("nowait=%v: lease=%q err=%v", nowait, lease.ID, err)
		}
	}
}

func TestPoolDashboardStatsMailboxFilter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var members string
	s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM pool_members"):
			members = strings.Join(strings.Fields(q), " ")
			if len(args) != 1 || args[0].Value != timestamp(now) {
				t.Errorf("unexpected lease cutoff: %v", args)
			}
			return issueRow(int64(20), int64(3), int64(2), int64(1), int64(4)), nil
		case strings.Contains(q, "FROM pool_clients"):
			return issueRow(int64(1), int64(1)), nil
		default:
			return issueRow(int64(0)), nil
		}
	})
	defer s.db.Close()
	stats, err := s.PoolDashboardStats(context.Background())
	if err != nil || stats.PoolTotalAliases != 20 || stats.ExcludedOrUnpooled != 10 {
		t.Fatalf("stats=%+v err=%v", stats, err)
	}
	if !strings.HasSuffix(members, "WHERE (ms.mailbox_type IS NULL OR ms.mailbox_type = 'icloud')") ||
		strings.Contains(members, "FROM pool_members GROUP BY state") || strings.Contains(members, "COALESCE(ms.mailbox_type") {
		t.Fatalf("expected a shared iCloud filter for all pool states: %s", members)
	}
	for _, fragment := range []string{
		"(SELECT COUNT(*) FROM aliases al WHERE COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING')",
		"SELECT DISTINCT lower(trim(address)) AS address FROM pool_leases WHERE lease_mode='exclusive' AND state IN ('used','retiring','retired') )",
		"m.state = 'available'", "m.state = 'leased'", "m.state = 'used'", "m.state = 'paused'",
	} {
		if !strings.Contains(members, fragment) {
			t.Errorf("pool stats missing %q", fragment)
		}
	}
}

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
