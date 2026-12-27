package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	scaleIndexIdentPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	scaleIndexOnPattern    = regexp.MustCompile(`^ON\s+([a-z][a-z0-9_]*)\s*\(`)
	scaleSLAArchiveColRe   = regexp.MustCompile(`\bm\.([a-z_][a-z0-9_]*)\b`)
)

func balancedParentheses(expr string) bool {
	depth := 0
	inQuote := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			if inQuote && i+1 < len(expr) && expr[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
			continue
		}
		if inQuote {
			continue
		}
		switch ch {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return !inQuote && depth == 0
}

func TestPerfIndexesScaleRegistryAndNoCreateDropCycle(t *testing.T) {
	additiveByName := make(map[string]string, len(additiveQueryIndexes))
	for _, idx := range additiveQueryIndexes {
		if !scaleIndexIdentPattern.MatchString(idx.name) {
			t.Fatalf("invalid additive index name %q", idx.name)
		}
		if _, dup := additiveByName[idx.name]; dup {
			t.Fatalf("duplicate additive query index name %q", idx.name)
		}
		def := strings.TrimSpace(idx.definition)
		if !scaleIndexOnPattern.MatchString(def) {
			t.Fatalf("index %s definition must start with ON <table>(: %q", idx.name, def)
		}
		if !balancedParentheses(def) {
			t.Fatalf("index %s definition has unbalanced parentheses or quotes: %q", idx.name, def)
		}
		additiveByName[idx.name] = def
	}

	obsoleteSet := make(map[string]bool, len(obsoleteQueryIndexes))
	for _, name := range obsoleteQueryIndexes {
		if !scaleIndexIdentPattern.MatchString(name) {
			t.Fatalf("invalid obsolete index name %q", name)
		}
		if obsoleteSet[name] {
			t.Fatalf("duplicate obsolete query index name %q", name)
		}
		if _, conflict := additiveByName[name]; conflict {
			t.Fatalf("create/drop cycle detected: index %q exists in both additiveQueryIndexes and obsoleteQueryIndexes", name)
		}
		obsoleteSet[name] = true
	}

	// Verify all 18 new 10x-50x scale indexes are registered with expected definitions.
	wantNew := map[string][]string{
		"aliases_account_enabled_confirmed_idx":       {"ON aliases(account_id, enabled)", "COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'"},
		"apple_alias_creation_events_created_at_idx":  {"ON apple_alias_creation_events(created_at DESC)"},
		"archived_messages_internal_date_id_desc_idx": {"ON archived_messages(internal_date DESC, id DESC)"},
		"archived_messages_created_at_sla_idx":        {"ON archived_messages(created_at DESC)", "INCLUDE (account_id, internal_date)"},
		"archived_messages_available_bytes_idx":       {"ON archived_messages(internal_date, id)", "INCLUDE (content_bytes)", "WHERE content_state = 'available'"},
		"alias_messages_created_at_idx":               {"ON alias_messages(created_at, alias_id, message_id)"},
		"account_jobs_terminal_updated_idx":           {"ON account_jobs(updated_at, id)", "WHERE status IN ('completed', 'failed', 'cancelled')"},
		"account_jobs_recent_obs_idx":                 {"ON account_jobs(updated_at, account_id)", "WHERE status IN ('running', 'completed')"},
		"account_jobs_active_account_due_idx":         {"ON account_jobs(account_id, next_run_at)", "WHERE status IN ('pending', 'running')"},
		"webhook_deliveries_pending_created_idx":      {"ON webhook_deliveries(created_at, id)", "WHERE status = 'pending'"},
		"pool_leases_created_at_id_desc_idx":          {"ON pool_leases(created_at DESC, id)"},
		"idx_account_antiban_events_created_at":       {"ON account_antiban_events(created_at DESC, id DESC)"},
		"account_pacing_events_observed_at_idx":       {"ON account_pacing_events(observed_at)"},
		"auth_challenges_created_desc_idx":            {"ON auth_challenges(created_at DESC, challenge_id)"},
		"batch_jobs_status_updated_idx":               {"ON batch_jobs(status, updated_at)"},
		"unattributed_messages_resolved_prune_idx":    {"ON unattributed_messages(resolved_at, id)", "WHERE status IN ('assigned', 'discarded') AND resolved_at > 0"},
		"audit_logs_trusted_account_idx":              {"ON audit_logs(resource_id, created_at DESC, id DESC)", "resource_type = 'account'", "apple_device_code", "apple_aps_respond", "trusted_2fa", "challenge_approve"},
		"audit_logs_admin_created_idx":                {"ON audit_logs(admin_id, created_at DESC, id DESC)", "WHERE admin_id IS NOT NULL"},
	}
	for name, snippets := range wantNew {
		def, ok := additiveByName[name]
		if !ok {
			t.Fatalf("missing required 10x-50x index %q in additiveQueryIndexes", name)
		}
		for _, snippet := range snippets {
			if !strings.Contains(def, snippet) {
				t.Fatalf("index %s definition %q missing expected clause %q", name, def, snippet)
			}
		}
	}

	// pool_leases_client_created_desc_idx serves ClaimPoolAliases & client-scoped lease queries
	// without state predicates and must NOT be dropped.
	if _, ok := additiveByName["pool_leases_client_created_desc_idx"]; !ok {
		t.Fatal("pool_leases_client_created_desc_idx must remain in additiveQueryIndexes")
	}
	if obsoleteSet["pool_leases_client_created_desc_idx"] {
		t.Fatal("pool_leases_client_created_desc_idx must not be listed in obsoleteQueryIndexes")
	}

	// Verify newly retired indexes are registered for CONCURRENTLY drop and absent from schema builders.
	wantRetired := []string{
		"aliases_auto_enroll_account_id_idx",
		"aliases_account_id_idx",
		"alias_messages_alias_uid_idx",
		"alias_messages_alias_otp",
		"pool_webhook_deliveries_done_created_idx",
		"account_jobs_status_updated_at_idx",
		"account_jobs_due_active_idx",
		"audit_logs_resource_action_result_created_idx",
		"archived_messages_created_at_idx",
	}
	if obsoleteSet["pool_members_state_alias_idx"] {
		t.Fatal("pool_members_state_alias_idx serves paused/leased/used pool member filters and must not be dropped")
	}
	for _, name := range wantRetired {
		if !obsoleteSet[name] {
			t.Fatalf("retired index %q missing from obsoleteQueryIndexes", name)
		}
	}

	checkSchemaNoObsolete := func(label string, stmts []string) {
		for _, stmt := range stmts {
			for name := range obsoleteSet {
				re := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
				if re.MatchString(stmt) {
					t.Fatalf("%s recreates obsolete index %q: %s", label, name, stmt)
				}
			}
		}
	}
	checkSchemaNoObsolete("postgresSchemaV8WithMailGroups", postgresSchemaV8WithMailGroups)
	checkSchemaNoObsolete("postgresSchemaConvergence", postgresSchemaConvergence)
	checkSchemaNoObsolete("deviceFirstSchema", deviceFirstSchema)

	// Verify migrateEnterpriseExtensions retains pool_members_state_alias_idx and does not recreate obsolete indexes.
	var enterpriseDDL []string
	s := newStubStore(&stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			enterpriseDDL = append(enterpriseDDL, q)
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.Close()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.migrateEnterpriseExtensions(context.Background(), tx); err != nil {
		t.Fatalf("migrateEnterpriseExtensions failed: %v", err)
	}
	_ = tx.Rollback()
	checkSchemaNoObsolete("migrateEnterpriseExtensions", enterpriseDDL)
	hasPoolMembersStateIdx := false
	for _, stmt := range enterpriseDDL {
		if strings.Contains(stmt, "pool_members_state_alias_idx") && strings.Contains(stmt, "ON pool_members(state, alias_id)") {
			hasPoolMembersStateIdx = true
			break
		}
	}
	if !hasPoolMembersStateIdx {
		t.Fatal("migrateEnterpriseExtensions must preserve pool_members_state_alias_idx ON pool_members(state, alias_id)")
	}
}

func TestQueryIndexHotTableFillfactorWhitelistAndIdempotency(t *testing.T) {
	wantTargets := map[string]int{
		"account_runtime_leases": 70,
		"account_jobs":           75,
		"pool_leases":            80,
		"pool_members":           80,
	}
	if len(hotTableFillfactors) != len(wantTargets) {
		t.Fatalf("hotTableFillfactors len = %d, want %d", len(hotTableFillfactors), len(wantTargets))
	}
	seen := make(map[string]bool, len(hotTableFillfactors))
	for _, target := range hotTableFillfactors {
		if !scaleIndexIdentPattern.MatchString(target.table) {
			t.Fatalf("invalid hot table name %q", target.table)
		}
		if seen[target.table] {
			t.Fatalf("duplicate hot table fillfactor entry %q", target.table)
		}
		seen[target.table] = true
		if target.fillfactor < 50 || target.fillfactor > 95 {
			t.Fatalf("fillfactor for %s = %d out of safe range [50, 95]", target.table, target.fillfactor)
		}
		if want, ok := wantTargets[target.table]; !ok || target.fillfactor != want {
			t.Fatalf("hot table %s fillfactor = %d, want %d", target.table, target.fillfactor, want)
		}
	}

	// Simulate two tables needing fillfactor convergence and two already configured.
	alreadySet := map[string]bool{
		"account_runtime_leases": true,
		"pool_members":           true,
	}
	var checkedReloptions []string
	var alterStmts []string
	s := newStubStore(&stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT indisvalid FROM pg_index"):
				return &stubRows{cols: []string{"indisvalid"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "pg_class") && strings.Contains(q, "reloptions"):
				if len(args) != 2 {
					return nil, fmt.Errorf("expected 2 args for reloptions check, got %d", len(args))
				}
				table, _ := args[0].Value.(string)
				opt, _ := args[1].Value.(string)
				checkedReloptions = append(checkedReloptions, table+":"+opt)
				return &stubRows{
					cols: []string{"already_configured"},
					data: [][]driver.Value{{alreadySet[table]}},
				}, nil
			default:
				return nil, sql.ErrNoRows
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.HasPrefix(q, "ALTER TABLE ") {
				alterStmts = append(alterStmts, q)
			}
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.Close()

	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := s.migratePostgresQueryIndexes(context.Background(), conn); err != nil {
		t.Fatalf("migratePostgresQueryIndexes failed: %v", err)
	}

	if len(checkedReloptions) != len(hotTableFillfactors) {
		t.Fatalf("checked reloptions %d times, want %d: %v", len(checkedReloptions), len(hotTableFillfactors), checkedReloptions)
	}
	wantAlters := []string{
		"ALTER TABLE account_jobs SET (fillfactor = 75)",
		"ALTER TABLE pool_leases SET (fillfactor = 80)",
	}
	if len(alterStmts) != len(wantAlters) {
		t.Fatalf("executed %d ALTER TABLE statements, want %d: %v", len(alterStmts), len(wantAlters), alterStmts)
	}
	for i, want := range wantAlters {
		if alterStmts[i] != want {
			t.Fatalf("alterStmts[%d] = %q, want %q", i, alterStmts[i], want)
		}
	}

	// Second pass with all tables already configured must issue zero ALTER TABLE statements.
	alreadySet["account_jobs"] = true
	alreadySet["pool_leases"] = true
	alterStmts = nil
	if err := s.migratePostgresQueryIndexes(context.Background(), conn); err != nil {
		t.Fatalf("second migratePostgresQueryIndexes failed: %v", err)
	}
	if len(alterStmts) != 0 {
		t.Fatalf("expected zero ALTER TABLE statements on idempotent re-run, got %v", alterStmts)
	}
}

func TestSelfHealSLADeliveryQueriesCoveredBySLAIndex(t *testing.T) {
	coveredCols := map[string]bool{
		"created_at":    true,
		"account_id":    true,
		"internal_date": true,
	}
	queries := map[string]string{
		"allFast":               slaDeliveryAllFastQuery,
		"scopedFast":            slaDeliveryScopedFastQuery,
		"allWithTransitions":    slaDeliveryAllWithTransitionsQuery,
		"scopedWithTransitions": slaDeliveryScopedWithTransitionsQuery,
	}
	for name, q := range queries {
		matches := scaleSLAArchiveColRe.FindAllStringSubmatch(q, -1)
		if len(matches) == 0 {
			t.Fatalf("%s did not reference any archived_messages alias m.* columns", name)
		}
		for _, m := range matches {
			col := m[1]
			if !coveredCols[col] {
				t.Fatalf("%s references archived_messages.%s which is not covered by archived_messages_created_at_sla_idx", name, col)
			}
		}
	}
	if !strings.Contains(slaDeliveryTransitionsCTE, "WITH scoped_transitions AS MATERIALIZED (") {
		t.Fatalf("expected materialized scoped_transitions CTE to avoid repeated scans, got: %s", slaDeliveryTransitionsCTE)
	}
}
