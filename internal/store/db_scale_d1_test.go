package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestDBScaleD1AliasQueriesAvoidCorrelatedSubqueriesAndUseGIN(t *testing.T) {
	var queries []string
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		queries = append(queries, q)
		if strings.HasPrefix(strings.TrimSpace(q), "SELECT COUNT(*)") {
			return issueRow(int64(42), int64(30)), nil
		}
		return &stubRows{}, nil
	}}, time.Unix(1_800_000_000, 0))
	defer s.db.Close()

	// 1. Default sort ListAliasesPage: summary + page_ids defer latest_mail to page rows only;
	//    filter.Query must combine GIN expression with AND (never OR) to keep GIN active without false positives.
	if _, err := s.ListAliasesPage(context.Background(), AliasListFilter{
		Query: "acme",
		Limit: 20,
	}); err != nil {
		t.Fatalf("ListAliasesPage: %v", err)
	}
	if len(queries) != 2 {
		t.Fatalf("expected 2 queries (summary + page), got %d", len(queries))
	}
	summaryQ, pageQ := queries[0], queries[1]
	wantGINAnd := "(" + inboxAliasSearchExpression("al.") + " LIKE $1 ESCAPE '!' AND (LOWER(al.address) LIKE $2 ESCAPE '!' OR LOWER(al.label) LIKE $3 ESCAPE '!'))"
	for name, q := range map[string]string{"summary": summaryQ, "page": pageQ} {
		if !strings.Contains(q, wantGINAnd) {
			t.Fatalf("%s missing GIN AND predicate:\nwant: %s\ngot:  %s", name, wantGINAnd, q)
		}
		if !strings.Contains(q, "COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'") {
			t.Fatalf("%s missing partial-index matching COALESCE predicate: %s", name, q)
		}
	}
	if strings.Contains(pageQ, "(SELECT MAX(m.internal_date)") {
		t.Fatalf("ListAliasesPage must not use correlated MAX(internal_date) subquery: %s", pageQ)
	}
	if !strings.Contains(pageQ, "WITH page_ids AS") || !strings.Contains(pageQ, "WHERE am.alias_id IN (SELECT id FROM page_ids)") {
		t.Fatalf("ListAliasesPage missing deferred page_ids latest_mail CTE: %s", pageQ)
	}

	// 2. Sorting by latest_received_at must still avoid correlated subqueries by lifting latest_mail CTE.
	queries = nil
	sortedCtx := WithListSort(context.Background(), "aliases", SortSpec{Key: "latest_received_at", Order: "desc"})
	if _, err := s.ListAliasesPage(sortedCtx, AliasListFilter{Limit: 20}); err != nil {
		t.Fatalf("ListAliasesPage latest_received_at sort: %v", err)
	}
	if len(queries) != 2 {
		t.Fatalf("expected 2 queries for sorted page, got %d", len(queries))
	}
	if strings.Contains(queries[1], "(SELECT MAX(m.internal_date)") {
		t.Fatalf("ListAliasesPage sorted by latest_received_at must not run correlated subquery: %s", queries[1])
	}
	if !strings.Contains(queries[1], "COALESCE(lm.latest_received_at,0) DESC") {
		t.Fatalf("ListAliasesPage sorted by latest_received_at missing CTE sort key: %s", queries[1])
	}

	// 3. ListAliases / ListEnabledAliasesByAccount must skip latest-mail scan completely.
	queries = nil
	if _, err := s.ListEnabledAliasesByAccount(context.Background(), 7); err != nil {
		t.Fatalf("ListEnabledAliasesByAccount: %v", err)
	}
	if len(queries) != 1 || strings.Contains(queries[0], "archived_messages") || strings.Contains(queries[0], "alias_messages") {
		t.Fatalf("ListEnabledAliasesByAccount should not touch mail tables: %v", queries)
	}

	// 4. SuggestInboxAliases must use GIN AND pre-filter and CTE instead of correlated EXISTS/MAX.
	queries = nil
	if _, err := s.SuggestInboxAliases(context.Background(), "acme", 10, nil); err != nil {
		t.Fatalf("SuggestInboxAliases: %v", err)
	}
	if len(queries) != 1 {
		t.Fatalf("expected 1 query for SuggestInboxAliases, got %d", len(queries))
	}
	if strings.Contains(queries[0], "EXISTS (SELECT 1") || strings.Contains(queries[0], "(SELECT MAX(m.internal_date)") {
		t.Fatalf("SuggestInboxAliases must not run correlated subqueries: %s", queries[0])
	}
	if !strings.Contains(queries[0], wantGINAnd) || !strings.Contains(queries[0], "WITH biz_aliases AS") {
		t.Fatalf("SuggestInboxAliases missing GIN AND predicate or biz_aliases CTE: %s", queries[0])
	}
}

func TestDBScaleD1AccountAndDashboardQueriesAvoidReadAmplification(t *testing.T) {
	var queries []string
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		queries = append(queries, q)
		switch {
		case strings.HasPrefix(strings.TrimSpace(q), "SELECT EXISTS"):
			return issueRow(false), nil
		case strings.Contains(q, "FROM pool_members m") && !strings.Contains(q, "claimable_counts"):
			return issueRow(int64(100), int64(40), int64(10), int64(25), int64(5)), nil
		case strings.Contains(q, "FROM pool_clients WHERE deleted_at=0"):
			return issueRow(int64(3), int64(2)), nil
		case strings.Contains(q, "FROM apple_alias_creation_events"):
			return issueRow(int64(4), int64(12)), nil
		case strings.Contains(q, "WITH biz_mail AS"):
			return issueRow(int64(100), int64(90), int64(20), int64(5)), nil
		case strings.HasPrefix(strings.TrimSpace(q), "SELECT COUNT(*)"):
			return issueRow(int64(0)), nil
		case strings.Contains(q, "FROM archived_messages") && !strings.Contains(q, "FROM alias_messages"):
			return issueRow(int64(0), int64(0), int64(0)), nil
		case strings.Contains(q, "FROM unattributed_messages"):
			return issueRow(int64(0)), nil
		default:
			return &stubRows{}, nil
		}
	}}, time.Unix(1_800_000_000, 0))
	defer s.db.Close()

	// 1. GetAccount and ListAccountsPage use single-pass LATERAL matching the partial covering index.
	if _, err := s.ListAccountsPage(context.Background(), AccountListFilter{Limit: 20}); err != nil {
		t.Fatalf("ListAccountsPage: %v", err)
	}
	if len(queries) != 2 || !strings.Contains(queries[1], "WITH page_ids AS") || !strings.Contains(queries[1], "LEFT JOIN LATERAL") {
		t.Fatalf("ListAccountsPage must paginate before LATERAL alias count: %v", queries)
	}
	if !strings.Contains(queries[1], "COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'") {
		t.Fatalf("ListAccountsPage LATERAL missing partial-index matching COALESCE predicate: %s", queries[1])
	}

	// 2. ListEnabledAccounts (syncer hot loop) must not scan aliases at all.
	queries = nil
	if _, err := s.ListEnabledAccounts(context.Background()); err != nil {
		t.Fatalf("ListEnabledAccounts: %v", err)
	}
	if len(queries) != 1 || strings.Contains(queries[0], "FROM aliases") {
		t.Fatalf("ListEnabledAccounts must skip aliases aggregation for syncer hot loop: %v", queries)
	}

	// 3. PoolDashboardStats must eliminate correlated NOT EXISTS while preserving disabled-account leased/used/paused rows.
	queries = nil
	stats, err := s.PoolDashboardStats(context.Background())
	if err != nil {
		t.Fatalf("PoolDashboardStats: %v", err)
	}
	if stats.Available != 40 || stats.Leased != 10 || stats.Used != 25 || stats.Paused != 5 {
		t.Fatalf("unexpected pool stats: %+v", stats)
	}
	poolQ := queries[0]
	if strings.Contains(poolQ, "NOT EXISTS") {
		t.Fatalf("PoolDashboardStats must not use correlated NOT EXISTS: %s", poolQ)
	}
	if !strings.Contains(poolQ, "SELECT DISTINCT account_id FROM account_self_heal WHERE state <> 'healthy'") {
		t.Fatalf("PoolDashboardStats must lift account_self_heal into unhealthy_accounts CTE: %s", poolQ)
	}
	if strings.Contains(poolQ, "WHERE a.enabled=FALSE") || strings.Contains(poolQ, "WHERE ua.id IS NULL") {
		t.Fatalf("PoolDashboardStats must not filter out disabled accounts before counting leased/used/paused: %s", poolQ)
	}

	// 4. GetDashboardSummary merges creation event counts into one query with FILTER.
	queries = nil
	now := time.Unix(1_800_000_000, 0).UTC()
	summary, err := s.GetDashboardSummary(context.Background(), now, now.Add(-12*time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("GetDashboardSummary: %v", err)
	}
	if summary.Aliases.CreatedLastHour != 4 || summary.Aliases.CreatedToday != 12 {
		t.Fatalf("unexpected creation counts: %+v", summary.Aliases)
	}
	creationCalls := 0
	for _, q := range queries {
		if strings.Contains(q, "apple_alias_creation_events") {
			creationCalls++
			if !strings.Contains(q, "FILTER (WHERE created_at >=") {
				t.Fatalf("expected FILTER aggregation on apple_alias_creation_events: %s", q)
			}
		}
	}
	if creationCalls != 1 {
		t.Fatalf("expected 1 merged query on apple_alias_creation_events, got %d", creationCalls)
	}

	// 5. ListInboxMessages search must isolate GIN predicates via IN subqueries.
	queries = nil
	if _, _, err := s.ListInboxMessages(context.Background(), InboxSearchFilter{Tokens: []string{"verify"}, Limit: 20}); err != nil {
		t.Fatalf("ListInboxMessages: %v", err)
	}
	var inboxSelects []string
	for _, q := range queries {
		if !strings.HasPrefix(strings.TrimSpace(q), "SELECT EXISTS") {
			inboxSelects = append(inboxSelects, q)
		}
	}
	if len(inboxSelects) != 2 ||
		!strings.Contains(inboxSelects[1], "m.id IN (SELECT id FROM archived_messages WHERE ") ||
		!strings.Contains(inboxSelects[1], "am.alias_id IN (SELECT id FROM aliases WHERE ") {
		t.Fatalf("ListInboxMessages missing isolated GIN IN subqueries: %v", inboxSelects)
	}

	// 6. ListPoolClaimableAccounts must eliminate correlated NOT EXISTS.
	queries = nil
	if _, err := s.ListPoolClaimableAccounts(context.Background()); err != nil {
		t.Fatalf("ListPoolClaimableAccounts: %v", err)
	}
	if len(queries) != 1 || strings.Contains(queries[0], "NOT EXISTS") || !strings.Contains(queries[0], "WITH unhealthy_accounts AS") {
		t.Fatalf("ListPoolClaimableAccounts must use anti-join CTE: %v", queries)
	}
}

func TestMailboxBindingQueriesIncludeArrAndAcntJoins(t *testing.T) {
	var queries []string
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		queries = append(queries, q)
		return &stubRows{}, nil
	}}, time.Unix(1_800_000_000, 0))
	defer s.db.Close()

	_, _ = s.GetMailboxBindingByAPIKeyHash(context.Background(), []byte("hash-1"))
	_, _ = s.GetMailboxBindingByAddress(context.Background(), "alias@icloud.com")
	_, _ = s.GetMailboxBindingByAliasID(context.Background(), 42)

	if len(queries) != 3 {
		t.Fatalf("expected 3 binding queries, got %d", len(queries))
	}
	names := []string{"GetMailboxBindingByAPIKeyHash", "GetMailboxBindingByAddress", "GetMailboxBindingByAliasID"}
	for i, q := range queries {
		for _, mustHave := range []string{
			"COALESCE(arr.revision, 0)",
			"COALESCE(acnt.alias_count, 0)",
			"COALESCE(acnt.disabled_alias_count, 0)",
			"LEFT JOIN alias_receive_revisions arr ON arr.alias_id = al.id",
			"LEFT JOIN LATERAL (",
			") acnt ON TRUE",
		} {
			if !strings.Contains(q, mustHave) {
				t.Fatalf("%s SQL missing %q:\n%s", names[i], mustHave, q)
			}
		}
		if strings.Contains(q, "ac.") {
			t.Fatalf("%s SQL contains unbound ac. alias:\n%s", names[i], q)
		}
	}
}
