package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestDBScaleD2ListPoolAccountsAntiJoinCTE(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var seenSQL string
	var seenArgs []driver.NamedValue
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			seenSQL = q
			seenArgs = append([]driver.NamedValue(nil), args...)
			return &stubRows{
				cols: []string{
					"id", "email", "enabled", "auto_enroll", "target",
					"available", "used", "leased", "paused", "suspended",
					"in_pool", "total_aliases", "unenrolled",
				},
				data: [][]driver.Value{
					{int64(7), "a7@icloud.com", true, true, int64(50), int64(10), int64(3), int64(2), int64(1), int64(4), int64(16), int64(25), int64(5)},
				},
			}, nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	accounts, err := s.ListPoolAccounts(context.Background())
	if err != nil {
		t.Fatalf("ListPoolAccounts failed: %v", err)
	}
	if len(accounts) != 1 {
		t.Fatalf("len(accounts) = %d, want 1", len(accounts))
	}
	got := accounts[0]
	if got.AccountID != 7 || got.Available != 10 || got.Used != 3 || got.Leased != 2 ||
		got.Paused != 1 || got.Suspended != 4 || got.InPoolTotal != 16 ||
		got.TotalAliases != 25 || got.UnenrolledEligible != 5 {
		t.Fatalf("unexpected PoolAccount: %+v", got)
	}

	upper := strings.ToUpper(seenSQL)
	if strings.Contains(upper, "LATERAL") {
		t.Fatalf("ListPoolAccounts must not use LATERAL: %s", seenSQL)
	}
	if strings.Contains(upper, "NOT EXISTS") {
		t.Fatalf("ListPoolAccounts must not use correlated NOT EXISTS: %s", seenSQL)
	}
	for _, want := range []string{
		"WITH unhealthy_accounts AS",
		"consumed_addrs AS",
		"active_lease_aliases AS",
		"shared_aliases AS",
		"stats AS",
		"GROUP BY al.account_id",
		"LEFT JOIN stats ON stats.account_id=a.id",
		"COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'",
	} {
		if !strings.Contains(seenSQL, want) {
			t.Fatalf("ListPoolAccounts SQL missing %q: %s", want, seenSQL)
		}
	}
	if len(seenArgs) != 1 || seenArgs[0].Value != timestamp(now) {
		t.Fatalf("unexpected ListPoolAccounts args: %+v", seenArgs)
	}
}

func TestDBScaleD2ListPoolMembersAntiJoinDynamicWhereAndGIN(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	runCase := func(state, search string) (summarySQL, countSQL, pageSQL string, countArgs, pageArgs []driver.NamedValue) {
		t.Helper()
		var queries []string
		var allArgs [][]driver.NamedValue
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				idx := len(queries)
				queries = append(queries, q)
				allArgs = append(allArgs, append([]driver.NamedValue(nil), args...))
				switch idx {
				case 0:
					return &stubRows{cols: []string{"t", "m", "s", "u"}, data: [][]driver.Value{{int64(100), int64(80), int64(5), int64(10)}}}, nil
				case 1:
					return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(1)}}}, nil
				default:
					return &stubRows{
						cols: []string{"id", "acc", "addr", "grp", "state", "en", "aen", "assign", "at"},
						data: [][]driver.Value{{int64(11), int64(7), "foo@icloud.com", "g1", "available", true, true, true, timestamp(now)}},
					}, nil
				}
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		page, err := s.ListPoolMembers(context.Background(), state, search, 25, 50)
		if err != nil {
			t.Fatalf("ListPoolMembers(state=%q, search=%q) failed: %v", state, search, err)
		}
		if len(queries) != 3 {
			t.Fatalf("expected 3 queries, got %d", len(queries))
		}
		if page.Total != 1 || len(page.Items) != 1 || !page.Items[0].PoolAssignable {
			t.Fatalf("unexpected page: %+v", page)
		}
		return queries[0], queries[1], queries[2], allArgs[1], allArgs[2]
	}

	// Case 1: no state, no search
	summarySQL, countSQL, pageSQL, countArgs, pageArgs := runCase("", "")
	for name, q := range map[string]string{"summary": summarySQL, "count": countSQL, "page": pageSQL} {
		if strings.Contains(strings.ToUpper(q), "NOT EXISTS") {
			t.Fatalf("%s query must not contain NOT EXISTS: %s", name, q)
		}
		if strings.Contains(q, "='' OR m.state=") {
			t.Fatalf("%s query must not contain static (?='' OR m.state=?): %s", name, q)
		}
	}
	if !strings.Contains(summarySQL, "COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'") {
		t.Fatalf("summary query missing partial-index matching COALESCE predicate: %s", summarySQL)
	}
	if !strings.Contains(summarySQL, "consumed_addrs") || !strings.Contains(summarySQL, "shared_aliases") {
		t.Fatalf("summary query missing anti-join CTEs: %s", summarySQL)
	}
	if strings.Contains(countSQL, "m.state=") || len(countArgs) != 0 {
		t.Fatalf("unfiltered count should omit state predicate, sql=%s args=%v", countSQL, countArgs)
	}
	if len(pageArgs) != 2 || !strings.Contains(pageSQL, "LIMIT $1 OFFSET $2") {
		t.Fatalf("unfiltered page pagination mismatch, sql=%s args=%v", pageSQL, pageArgs)
	}

	// Case 2: state="available", no search
	_, countSQL, pageSQL, countArgs, pageArgs = runCase("available", "")
	if !strings.Contains(countSQL, "AND m.state=$1") || len(countArgs) != 1 || countArgs[0].Value != "available" {
		t.Fatalf("state filter mismatch in count: sql=%s args=%v", countSQL, countArgs)
	}
	if !strings.Contains(pageSQL, "AND m.state=$1") || !strings.Contains(pageSQL, "LIMIT $2 OFFSET $3") || len(pageArgs) != 3 {
		t.Fatalf("state filter mismatch in page: sql=%s args=%v", pageSQL, pageArgs)
	}

	// Case 3: state="", search="A\x00B%_!"
	_, countSQL, pageSQL, countArgs, pageArgs = runCase("", "A\x00B%_!")
	wantPattern := "%a\ufffdb!%!_!!%"
	wantGIN := inboxAliasSearchExpression("al.") + " LIKE $1 ESCAPE '!' AND LOWER(al.address) LIKE $2 ESCAPE '!'"
	if !strings.Contains(countSQL, wantGIN) || len(countArgs) != 2 || countArgs[0].Value != wantPattern || countArgs[1].Value != wantPattern {
		t.Fatalf("search GIN prefilter mismatch in count: sql=%s args=%v", countSQL, countArgs)
	}
	if !strings.Contains(pageSQL, wantGIN) || !strings.Contains(pageSQL, "LIMIT $3 OFFSET $4") || len(pageArgs) != 4 {
		t.Fatalf("search GIN prefilter mismatch in page: sql=%s args=%v", pageSQL, pageArgs)
	}

	// Case 4: state="available", search="Foo"
	_, countSQL, pageSQL, countArgs, pageArgs = runCase("available", "Foo")
	wantBoth := "AND m.state=$1 AND " + inboxAliasSearchExpression("al.") + " LIKE $2 ESCAPE '!' AND LOWER(al.address) LIKE $3 ESCAPE '!'"
	if !strings.Contains(countSQL, wantBoth) || len(countArgs) != 3 {
		t.Fatalf("combined filter mismatch in count: sql=%s args=%v", countSQL, countArgs)
	}
	if !strings.Contains(pageSQL, "LIMIT $4 OFFSET $5") || len(pageArgs) != 5 {
		t.Fatalf("combined filter mismatch in page: sql=%s args=%v", pageSQL, pageArgs)
	}
}

func TestDBScaleD2ListPoolLeasesDynamicWhereAndOrphanCheck(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	runCase := func(clientID, state string, includeReleased, includeOrphaned bool) (countSQL, pageSQL string, countArgs, pageArgs []driver.NamedValue) {
		t.Helper()
		var queries []string
		var allArgs [][]driver.NamedValue
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				idx := len(queries)
				queries = append(queries, q)
				allArgs = append(allArgs, append([]driver.NamedValue(nil), args...))
				switch idx {
				case 0:
					return &stubRows{cols: []string{"t", "a", "u", "r", "rt", "rd", "cd"}, data: [][]driver.Value{{int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0)}}}, nil
				case 1:
					return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(0)}}}, nil
				default:
					return &stubRows{cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "created_at", "expires_at", "updated_at"}}, nil
				}
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		if _, err := s.ListPoolLeasesFiltered(context.Background(), clientID, state, 20, 40, includeReleased, includeOrphaned); err != nil {
			t.Fatalf("ListPoolLeasesFiltered failed: %v", err)
		}
		if len(queries) != 3 {
			t.Fatalf("expected 3 queries, got %d", len(queries))
		}
		return queries[1], queries[2], allArgs[1], allArgs[2]
	}

	// Unfiltered + includeOrphaned=true: zero WHERE clause, hits (created_at DESC, id) index directly.
	countSQL, pageSQL, countArgs, pageArgs := runCase("", "", true, true)
	if strings.Contains(countSQL, "WHERE") || len(countArgs) != 0 {
		t.Fatalf("unfiltered leases count should omit WHERE: sql=%s args=%v", countSQL, countArgs)
	}
	if strings.Contains(pageSQL, "WHERE") || !strings.Contains(pageSQL, "LIMIT $1 OFFSET $2") || len(pageArgs) != 2 {
		t.Fatalf("unfiltered leases page should omit WHERE: sql=%s args=%v", pageSQL, pageArgs)
	}

	// Default includeOrphaned=false: uses l.alias_id IS NULL instead of correlated NOT EXISTS.
	countSQL, pageSQL, countArgs, _ = runCase("", "", true, false)
	if strings.Contains(strings.ToUpper(countSQL), "NOT EXISTS") {
		t.Fatalf("listPoolLeases must not use NOT EXISTS against aliases: %s", countSQL)
	}
	if !strings.Contains(countSQL, "NOT (l.state IN ('retired','released','expired') AND l.alias_id IS NULL)") || len(countArgs) != 0 {
		t.Fatalf("expected FK-backed alias_id IS NULL check: sql=%s args=%v", countSQL, countArgs)
	}
	if strings.Contains(pageSQL, "='' OR l.client_id=") || strings.Contains(pageSQL, "='' OR l.state=") {
		t.Fatalf("listPoolLeases must use dynamic WHERE: %s", pageSQL)
	}

	// Client + state filtered
	countSQL, pageSQL, countArgs, pageArgs = runCase("cli-1", "used", false, false)
	if !strings.Contains(countSQL, "WHERE l.client_id=$1 AND l.state=$2 AND NOT (l.state IN ('retired','released','expired') AND l.alias_id IS NULL)") {
		t.Fatalf("unexpected client+state count SQL: %s", countSQL)
	}
	if len(countArgs) != 2 || countArgs[0].Value != "cli-1" || countArgs[1].Value != "used" {
		t.Fatalf("unexpected client+state count args: %v", countArgs)
	}
	if !strings.Contains(pageSQL, "LIMIT $3 OFFSET $4") || len(pageArgs) != 4 {
		t.Fatalf("unexpected client+state page args: sql=%s args=%v", pageSQL, pageArgs)
	}
}

func TestDBScaleD2WebhookJournalBoundedDeleteAndDynamicList(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// 1. Bounded delete in journalWebhookTx
	var execQueries []string
	conn := &stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			execQueries = append(execQueries, q)
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.journalWebhookTx(context.Background(), tx, "evt-d2", "https://hook.example/cb?tok=1", `{"otp":"123456"}`, "otp.extracted"); err != nil {
		t.Fatalf("journalWebhookTx failed: %v", err)
	}
	_ = tx.Commit()
	_ = s.db.Close()
	if len(execQueries) != 2 {
		t.Fatalf("expected 2 exec statements, got %d", len(execQueries))
	}
	for _, want := range []string{
		"WITH stale AS",
		"ORDER BY created_at ASC, id ASC LIMIT 50",
		"DELETE FROM webhook_deliveries WHERE id IN (SELECT id FROM stale)",
		"p.status IN ('pending','sending')",
	} {
		if !strings.Contains(execQueries[0], want) {
			t.Fatalf("journalWebhookTx cleanup missing %q: %s", want, execQueries[0])
		}
	}

	// 2. Dynamic WHERE in ListWebhookDeliveries (count, page, summary)
	cases := []struct {
		clientID     string
		status       string
		wantFilter   string
		wantSummary  string
		wantCountArg int
		wantSumArg   int
	}{
		{"", "", "FROM webhook_deliveries", "FROM webhook_deliveries GROUP BY status", 0, 0},
		{"c1", "", "FROM webhook_deliveries WHERE client_id=$1", "FROM webhook_deliveries WHERE client_id=$1 GROUP BY status", 1, 1},
		{"", "delivered", "FROM webhook_deliveries WHERE status=$1", "FROM webhook_deliveries GROUP BY status", 1, 0},
		{"c1", "failed", "FROM webhook_deliveries WHERE client_id=$1 AND status=$2", "FROM webhook_deliveries WHERE client_id=$1 GROUP BY status", 2, 1},
	}
	for _, tc := range cases {
		var qs []string
		var argsList [][]driver.NamedValue
		c := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				idx := len(qs)
				qs = append(qs, q)
				argsList = append(argsList, append([]driver.NamedValue(nil), args...))
				switch idx {
				case 0:
					return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(0)}}}, nil
				case 1:
					return &stubRows{cols: []string{"id", "event_id", "event_type", "client_id", "target_url", "payload_json", "status", "http_status", "duration_ms", "attempt_count", "error_summary", "created_at", "delivered_at"}}, nil
				default:
					return &stubRows{cols: []string{"status", "cnt"}, data: [][]driver.Value{{"delivered", int64(3)}}}, nil
				}
			},
		}
		st := newStubStore(c, now)
		page, err := st.ListWebhookDeliveries(context.Background(), tc.clientID, tc.status, 20, 0)
		_ = st.db.Close()
		if err != nil {
			t.Fatalf("ListWebhookDeliveries(%q, %q) failed: %v", tc.clientID, tc.status, err)
		}
		if page.Summary["delivered"] != 3 {
			t.Fatalf("unexpected summary: %+v", page.Summary)
		}
		for _, q := range qs {
			if strings.Contains(q, "='' OR ") {
				t.Fatalf("ListWebhookDeliveries must not contain static OR filter: %s", q)
			}
		}
		if !strings.Contains(qs[0], tc.wantFilter) || len(argsList[0]) != tc.wantCountArg {
			t.Fatalf("count SQL mismatch: got %q args=%v wantFilter=%q", qs[0], argsList[0], tc.wantFilter)
		}
		if !strings.Contains(qs[1], tc.wantFilter) || len(argsList[1]) != tc.wantCountArg+2 {
			t.Fatalf("page SQL mismatch: got %q args=%v", qs[1], argsList[1])
		}
		if !strings.Contains(qs[2], tc.wantSummary) || len(argsList[2]) != tc.wantSumArg {
			t.Fatalf("summary SQL mismatch: got %q args=%v wantSummary=%q", qs[2], argsList[2], tc.wantSummary)
		}
	}
}

type d2SliceStubConn struct {
	*stubConn
}

func (*d2SliceStubConn) CheckNamedValue(*driver.NamedValue) error { return nil }

type d2SliceStubConnector struct {
	conn *d2SliceStubConn
}

func (c d2SliceStubConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (d2SliceStubConnector) Driver() driver.Driver                          { return nil }

func newD2SliceStubStore(conn *stubConn, now time.Time) *Store {
	return &Store{
		db:  sql.OpenDB(d2SliceStubConnector{conn: &d2SliceStubConn{stubConn: conn}}),
		now: func() time.Time { return now },
	}
}

func TestDBScaleD2PublishDrainSplitScope(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// BeginPublicationDrain wildcard vs scoped
	for _, tc := range []struct {
		scope    string
		wantSQL  string
		wantArgs int
	}{
		{"*", "SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>$1)", 1},
		{"alias:42", "SELECT EXISTS(SELECT 1 FROM credential_publish_drains WHERE expires_at>$1 AND scope IN ('*', $2))", 2},
	} {
		var overlapSQL string
		var overlapArgs []driver.NamedValue
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM credential_publish_drains") {
					overlapSQL = q
					overlapArgs = append([]driver.NamedValue(nil), args...)
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				}
				return &stubRows{}, nil
			},
			execFn: func(string, []driver.NamedValue) (driver.Result, error) {
				return driver.RowsAffected(1), nil
			},
		}
		s := newD2SliceStubStore(conn, now)
		if _, err := s.BeginPublicationDrain(context.Background(), tc.scope, time.Now().Add(time.Minute)); err != nil {
			_ = s.db.Close()
			t.Fatalf("BeginPublicationDrain(%q) failed: %v", tc.scope, err)
		}
		_ = s.db.Close()
		if overlapSQL != tc.wantSQL || len(overlapArgs) != tc.wantArgs {
			t.Fatalf("BeginPublicationDrain(%q): got sql=%q args=%v, want sql=%q argc=%d", tc.scope, overlapSQL, overlapArgs, tc.wantSQL, tc.wantArgs)
		}
		if tc.scope != "*" && overlapArgs[1].Value != tc.scope {
			t.Fatalf("BeginPublicationDrain(%q): arg[1]=%v", tc.scope, overlapArgs[1].Value)
		}
	}

	// WaitPublicationDrain wildcard vs scoped
	for _, tc := range []struct {
		scope    string
		wantSQL  string
		wantArgs int
	}{
		{"*", "SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>$1)", 1},
		{"client:c1", "SELECT EXISTS(SELECT 1 FROM credential_publish_leases WHERE expires_at>$1 AND scope IN ('*', $2))", 2},
	} {
		var waitSQL string
		var waitArgs []driver.NamedValue
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				waitSQL = q
				waitArgs = append([]driver.NamedValue(nil), args...)
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			},
		}
		s := newStubStore(conn, now)
		if err := s.WaitPublicationDrain(context.Background(), tc.scope); err != nil {
			_ = s.db.Close()
			t.Fatalf("WaitPublicationDrain(%q) failed: %v", tc.scope, err)
		}
		_ = s.db.Close()
		if waitSQL != tc.wantSQL || len(waitArgs) != tc.wantArgs {
			t.Fatalf("WaitPublicationDrain(%q): got sql=%q args=%v, want sql=%q argc=%d", tc.scope, waitSQL, waitArgs, tc.wantSQL, tc.wantArgs)
		}
		if tc.scope != "*" && waitArgs[1].Value != tc.scope {
			t.Fatalf("WaitPublicationDrain(%q): arg[1]=%v", tc.scope, waitArgs[1].Value)
		}
	}
}

func TestDBScaleD2PruneAuditLogsAndAntiBanBoundedDelete(t *testing.T) {
	// Align unix timestamp to multiple of 64 so opportunistic antiban cleanup runs.
	now := time.Unix(1766750400-(1766750400%64), 0).UTC()

	var auditSQL string
	auditConn := &stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			auditSQL = q
			return driver.RowsAffected(0), nil
		},
	}
	auditStore := newStubStore(auditConn, now)
	if err := auditStore.PruneAuditLogs(context.Background(), 30*24*time.Hour); err != nil {
		_ = auditStore.db.Close()
		t.Fatalf("PruneAuditLogs failed: %v", err)
	}
	_ = auditStore.db.Close()
	if !strings.Contains(auditSQL, "ORDER BY a.created_at ASC, a.id ASC LIMIT 500") {
		t.Fatalf("PruneAuditLogs must order by (created_at ASC, id ASC) to match audit_logs_created_at_idx: %s", auditSQL)
	}

	var antiBanExecs []string
	antiBanConn := &stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			antiBanExecs = append(antiBanExecs, q)
			return driver.RowsAffected(1), nil
		},
	}
	antiBanStore := newStubStore(antiBanConn, now)
	if err := antiBanStore.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{
		AccountID: 7,
		Kind:      domain.AntiBanEventKindReprovision,
		CreatedAt: now,
	}); err != nil {
		_ = antiBanStore.db.Close()
		t.Fatalf("RecordAccountAntiBanEvent failed: %v", err)
	}
	_ = antiBanStore.db.Close()
	if len(antiBanExecs) != 2 {
		t.Fatalf("expected insert + bounded prune execs, got %d", len(antiBanExecs))
	}
	for _, want := range []string{
		"WITH batch AS",
		"ORDER BY created_at ASC, id ASC LIMIT 500",
		"DELETE FROM account_antiban_events WHERE id IN (SELECT id FROM batch)",
	} {
		if !strings.Contains(antiBanExecs[1], want) {
			t.Fatalf("RecordAccountAntiBanEvent cleanup missing %q: %s", want, antiBanExecs[1])
		}
	}
}

func TestDBScaleD2ReconcileMailArchiveCursorBatches(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()

	// Create one valid archived file and one size-mismatched file.
	validRel := filepath.Join("account-1", "valid.eml")
	wrongSizeRel := filepath.Join("account-1", "wrong.eml")
	if err := os.MkdirAll(filepath.Join(archiveDir, "account-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveDir, validRel), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archiveDir, wrongSizeRel), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}

	var events []string
	var cursorArgs []int64
	var updatedIDs []int64
	var batchQueries []string
	batchCall := 0

	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM archived_messages") && strings.Contains(q, "content_state = 'available'") {
				batchCall++
				batchQueries = append(batchQueries, q)
				if len(args) != 1 {
					t.Fatalf("expected 1 cursor arg, got %v", args)
				}
				cursor := args[0].Value.(int64)
				cursorArgs = append(cursorArgs, cursor)
				events = append(events, fmt.Sprintf("query:%d", cursor))

				if batchCall == 1 {
					// Return full 1000 rows: ID 1 valid, ID 2 missing, IDs 3..1000 valid.
					rows := make([][]driver.Value, 0, 1000)
					for id := int64(1); id <= 1000; id++ {
						if id == 2 {
							rows = append(rows, []driver.Value{id, filepath.Join("account-1", "gone.eml"), int64(12)})
						} else {
							rows = append(rows, []driver.Value{id, validRel, int64(5)})
						}
					}
					return &stubRows{cols: []string{"id", "content_path", "content_bytes"}, data: rows}, nil
				}
				// Second batch (<1000 rows) terminates loop: ID 1001 wrong size, ID 1002 valid.
				return &stubRows{
					cols: []string{"id", "content_path", "content_bytes"},
					data: [][]driver.Value{
						{int64(1001), wrongSizeRel, int64(999)},
						{int64(1002), validRel, int64(5)},
					},
				}, nil
			}
			// Other startup reconcile sub-queries (GC intents, eviction intents, unattributed).
			return &stubRows{}, nil
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE archived_messages SET content_path = '', content_state = 'missing'") {
				id := args[0].Value.(int64)
				updatedIDs = append(updatedIDs, id)
				events = append(events, fmt.Sprintf("update:%d", id))
			}
			return driver.RowsAffected(1), nil
		},
	}

	s := newStubStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(archiveDir, 1<<20)

	if err := s.ReconcileMailArchive(context.Background()); err != nil {
		t.Fatalf("ReconcileMailArchive failed: %v", err)
	}
	if batchCall != 2 {
		t.Fatalf("expected 2 cursor batches, got %d", batchCall)
	}
	if len(cursorArgs) != 2 || cursorArgs[0] != 0 || cursorArgs[1] != 1000 {
		t.Fatalf("unexpected cursor progression: %v", cursorArgs)
	}
	for _, q := range batchQueries {
		if !strings.Contains(q, "WHERE content_state = 'available' AND id > $1") || !strings.Contains(q, "ORDER BY id ASC LIMIT 1000") {
			t.Fatalf("unexpected cursor batch SQL: %s", q)
		}
	}
	if len(updatedIDs) != 2 || updatedIDs[0] != 2 || updatedIDs[1] != 1001 {
		t.Fatalf("unexpected missing updates: %v", updatedIDs)
	}
	// Verify batch 1 missing rows are updated before batch 2 query starts (bounded memory per batch).
	wantOrder := []string{"query:0", "update:2", "query:1000", "update:1001"}
	if strings.Join(events, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("batch order mismatch: got %v, want %v", events, wantOrder)
	}
}

func TestDBScaleD2ArchiveGovernanceSingleArchivedScan(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	oldestAt := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	archivedScans := 0
	unattributedScans := 0
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM archived_messages"):
				archivedScans++
				if !strings.Contains(q, "THEN content_bytes ELSE 0 END") ||
					!strings.Contains(q, "MIN(CASE WHEN content_state='available' THEN internal_date ELSE NULL END)") {
					t.Fatalf("merged archiveGovernance query missing expected aggregates: %s", q)
				}
				return &stubRows{
					cols: []string{"available_bytes", "available", "evicted", "oversized", "missing", "oldest"},
					data: [][]driver.Value{{int64(8000), int64(12), int64(3), int64(1), int64(2), timestamp(oldestAt)}},
				}, nil
			case strings.Contains(q, "FROM unattributed_messages WHERE raw_content_path<>''"):
				unattributedScans++
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(2000)}}}, nil
			default:
				t.Fatalf("unexpected query in archiveGovernance: %s", q)
				return nil, nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(t.TempDir(), 40000)
	s.SetMailArchiveRetentionDays(30)

	got, err := s.archiveGovernance(context.Background())
	if err != nil {
		t.Fatalf("archiveGovernance failed: %v", err)
	}
	if archivedScans != 1 || unattributedScans != 1 {
		t.Fatalf("expected 1 archived_messages scan + 1 unattributed scan, got archived=%d unattributed=%d", archivedScans, unattributedScans)
	}
	if !got.Configured || got.MaxBytes != 40000 || got.UsedBytes != 10000 || got.UsagePct != 25 ||
		got.RetentionDays != 30 || got.AvailableMessages != 12 || got.EvictedMessages != 3 ||
		got.OversizedMessages != 1 || got.MissingMessages != 2 ||
		got.OldestAvailableAt == nil || !got.OldestAvailableAt.Equal(oldestAt) {
		t.Fatalf("unexpected ArchiveGovernanceSummary: %+v", got)
	}
}
