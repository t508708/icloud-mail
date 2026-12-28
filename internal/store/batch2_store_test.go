package store

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestBatch2StoreA1AcquireAccountLeaseHandoverSQL(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	oldLeaseUntil := now.Add(-10 * time.Minute)
	leaseCols := strings.Split(accountLeaseColumns, ", ")

	var handoverSQL string
	var handoverArgs []driver.NamedValue
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts"):
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
			case strings.Contains(q, "FROM account_runtime_leases"):
				return &stubRows{
					cols: leaseCols,
					data: [][]driver.Value{{
						int64(7), "old-worker", int64(3),
						oldLeaseUntil.UnixMilli(), true, oldLeaseUntil.UnixMilli(),
						oldLeaseUntil.UnixMilli(), oldLeaseUntil.UnixMilli(),
					}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE account_jobs SET status='cancelled'") {
				handoverSQL = q
				handoverArgs = append([]driver.NamedValue(nil), args...)
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.Close()

	if _, err := s.AcquireAccountLease(context.Background(), 7, "new-worker", time.Minute); err != nil {
		t.Fatalf("AcquireAccountLease failed: %v", err)
	}
	if handoverSQL == "" {
		t.Fatal("expected runtime handover UPDATE account_jobs to execute")
	}

	for _, want := range []string{
		"((job_type='aps_heartbeat' AND dedupe_key=$4)",
		"OR (job_type='device_registration' AND dedupe_key=$5)",
		"OR (job_type='session_restore' AND (dedupe_key=$6 OR dedupe_key=$7 OR dedupe_key LIKE $8))",
		"OR (job_type='business_snapshot' AND dedupe_key=$9)",
		"OR (job_type='aps_certificate_rotation' AND dedupe_key=$10)",
		"OR (job_type='native_session_renewal' AND dedupe_key=$11)",
		"OR (job_type='commerce_maintenance' AND dedupe_key=$12)",
		"OR (job_type='plus_snapshot' AND dedupe_key=$13))",
		"AND (status='running'",
		"OR dedupe_key=$14 OR dedupe_key LIKE $15",
		"OR job_type IN ('commerce_maintenance','plus_snapshot')",
		"OR next_run_at<=$16",
		"OR (job_type='aps_heartbeat' AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=account_jobs.account_id AND a.enabled=FALSE)))",
	} {
		if !strings.Contains(handoverSQL, want) {
			t.Fatalf("handover SQL missing %q:\n%s", want, handoverSQL)
		}
	}

	wantArgs := []any{
		now.UnixMilli(),
		int64(7),
		int64(3),
		"runtime:7:aps_heartbeat",
		"runtime:7:device_registration",
		"runtime:7:session_restore",
		"runtime-restore:7",
		"runtime-restore:7:%",
		"runtime:7:business_snapshot",
		"runtime:7:aps_certificate_rotation",
		"runtime:7:native_session_renewal",
		"runtime:7:commerce_maintenance",
		"runtime:7:plus_snapshot",
		"runtime-restore:7",
		"runtime-restore:7:%",
		now.UnixMilli(),
	}
	if len(handoverArgs) != len(wantArgs) {
		t.Fatalf("handover arg count = %d, want %d: %+v", len(handoverArgs), len(wantArgs), handoverArgs)
	}
	for i, want := range wantArgs {
		if handoverArgs[i].Value != want {
			t.Fatalf("handover arg[%d] = %#v, want %#v", i, handoverArgs[i].Value, want)
		}
	}
}

func TestBatch2StoreA1SeedRuntimeJobPreservesFuturePendingAndAvoidsNoOpWrite(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	leaseCols := strings.Split(accountLeaseColumns, ", ")
	jobCols := strings.Split(accountJobColumns, ",")

	cases := []struct {
		name               string
		existingEpoch      int64
		existingPriority   int64
		existingEgress     string
		existingMaxAttempt int64
		existingLockedBy   string
		existingAttempts   int64
		existingErrCode    string
		existingResultJSON string
		existingNext       time.Time
		jobType            string
		dedupeKey          string
		newEpoch           int64
		newPriority        int
		newEgress          string
		newMaxAttempt      int
		newNext            time.Time
		wantUpdateKind     string // "none", "meta", "least", "reset"
		wantNextRunMs      int64
	}{
		{
			name:               "same_epoch_unchanged_future_pending_is_noop",
			existingEpoch:      3,
			existingPriority:   50,
			existingEgress:     "egress-1",
			existingMaxAttempt: 5,
			existingResultJSON: "{}",
			existingNext:       now.Add(20 * time.Minute),
			jobType:            "business_snapshot",
			dedupeKey:          "runtime:7:business_snapshot",
			newEpoch:           3,
			newPriority:        50,
			newEgress:          "egress-1",
			newMaxAttempt:      5,
			newNext:            now.Add(30 * time.Second),
			wantUpdateKind:     "none",
		},
		{
			name:               "epoch_handover_preserves_future_pending_and_state",
			existingEpoch:      2,
			existingPriority:   50,
			existingEgress:     "egress-old",
			existingMaxAttempt: 5,
			existingAttempts:   2,
			existingErrCode:    "TEMP_ERR",
			existingResultJSON: `{"keep":true}`,
			existingNext:       now.Add(25 * time.Minute),
			jobType:            "business_snapshot",
			dedupeKey:          "runtime:7:business_snapshot",
			newEpoch:           3,
			newPriority:        60,
			newEgress:          "egress-new",
			newMaxAttempt:      8,
			newNext:            now.Add(30 * time.Second),
			wantUpdateKind:     "meta",
			wantNextRunMs:      now.Add(25 * time.Minute).UnixMilli(),
		},
		{
			name:               "epoch_handover_advances_clean_native_renewal_earlier",
			existingEpoch:      2,
			existingPriority:   40,
			existingEgress:     "egress-1",
			existingMaxAttempt: 8,
			existingResultJSON: "{}",
			existingNext:       now.Add(6 * time.Hour),
			jobType:            "native_session_renewal",
			dedupeKey:          "runtime:7:native_session_renewal",
			newEpoch:           3,
			newPriority:        40,
			newEgress:          "egress-1",
			newMaxAttempt:      8,
			newNext:            now.Add(15 * time.Minute),
			wantUpdateKind:     "meta",
			wantNextRunMs:      now.Add(15 * time.Minute).UnixMilli(),
		},
		{
			name:               "epoch_handover_keeps_native_renewal_cooldown_or_backoff",
			existingEpoch:      2,
			existingPriority:   40,
			existingEgress:     "egress-1",
			existingMaxAttempt: 8,
			existingResultJSON: RuntimeJobNativeRenewalCooldownResult,
			existingNext:       now.Add(45 * time.Minute),
			jobType:            "native_session_renewal",
			dedupeKey:          "runtime:7:native_session_renewal",
			newEpoch:           3,
			newPriority:        40,
			newEgress:          "egress-1",
			newMaxAttempt:      8,
			newNext:            now.Add(5 * time.Minute),
			wantUpdateKind:     "meta",
			wantNextRunMs:      now.Add(45 * time.Minute).UnixMilli(),
		},
		{
			name:               "same_epoch_clean_native_renewal_uses_least_update",
			existingEpoch:      3,
			existingPriority:   40,
			existingEgress:     "egress-1",
			existingMaxAttempt: 8,
			existingResultJSON: "{}",
			existingNext:       now.Add(6 * time.Hour),
			jobType:            "native_session_renewal",
			dedupeKey:          "runtime:7:native_session_renewal",
			newEpoch:           3,
			newPriority:        40,
			newEgress:          "egress-1",
			newMaxAttempt:      8,
			newNext:            now.Add(10 * time.Minute),
			wantUpdateKind:     "least",
			wantNextRunMs:      now.Add(10 * time.Minute).UnixMilli(),
		},
		{
			name:               "bootstrap_restore_never_uses_future_preserve_branch",
			existingEpoch:      2,
			existingPriority:   80,
			existingEgress:     "egress-1",
			existingMaxAttempt: 5,
			existingResultJSON: "{}",
			existingNext:       now.Add(10 * time.Minute),
			jobType:            "session_restore",
			dedupeKey:          "runtime-restore:7",
			newEpoch:           3,
			newPriority:        80,
			newEgress:          "egress-1",
			newMaxAttempt:      5,
			newNext:            now.Add(5 * time.Second),
			wantUpdateKind:     "reset",
			wantNextRunMs:      now.Add(5 * time.Second).UnixMilli(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lease := AccountRuntimeLease{
				AccountID:  7,
				OwnerID:    "worker-1",
				OwnerEpoch: tc.newEpoch,
				LeaseUntil: now.Add(time.Hour),
			}
			var seedUpdates []string
			var seedArgs [][]driver.NamedValue
			conn := &stubConn{
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "UPDATE account_jobs") &&
						!strings.Contains(q, "commerce_maintenance") &&
						!strings.Contains(q, "last_error_code='runtime_handover'") {
						seedUpdates = append(seedUpdates, q)
						seedArgs = append(seedArgs, append([]driver.NamedValue(nil), args...))
					}
					return driver.RowsAffected(1), nil
				},
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "FROM accounts"):
						return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
					case strings.Contains(q, "FROM account_runtime_leases"):
						return &stubRows{
							cols: leaseCols,
							data: [][]driver.Value{{
								lease.AccountID, lease.OwnerID, lease.OwnerEpoch,
								lease.LeaseUntil.UnixMilli(), false, nil,
								now.UnixMilli(), now.UnixMilli(),
							}},
						}, nil
					case strings.Contains(q, "FROM account_jobs"):
						return &stubRows{
							cols: jobCols,
							data: [][]driver.Value{{
								"job-1", int64(7), tc.jobType, "pending",
								tc.dedupeKey, tc.existingPriority, tc.existingEgress,
								tc.existingEpoch, tc.existingLockedBy, nil, tc.existingAttempts, tc.existingMaxAttempt,
								"{}", tc.existingResultJSON, tc.existingErrCode, "",
								tc.existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
							}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
			}
			s := newStubStore(conn, now)
			defer s.Close()

			_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
				AccountID:   7,
				JobType:     tc.jobType,
				DedupeKey:   tc.dedupeKey,
				Priority:    tc.newPriority,
				EgressGroup: tc.newEgress,
				OwnerEpoch:  tc.newEpoch,
				MaxAttempts: tc.newMaxAttempt,
				NextRunAt:   tc.newNext,
			})
			if err != nil {
				t.Fatalf("SeedRuntimeJob failed: %v", err)
			}

			switch tc.wantUpdateKind {
			case "none":
				if len(seedUpdates) != 0 {
					t.Fatalf("expected 0 seed updates, got %d: %v", len(seedUpdates), seedUpdates)
				}
			case "meta":
				if len(seedUpdates) != 1 {
					t.Fatalf("expected 1 meta update, got %d: %v", len(seedUpdates), seedUpdates)
				}
				q := seedUpdates[0]
				if !strings.Contains(q, "SET priority=$1,egress_group=$2,owner_epoch=$3,max_attempts=$4,locked_by='',locked_until=NULL,next_run_at=$5,updated_at=$6") {
					t.Fatalf("unexpected meta update SQL: %s", q)
				}
				if strings.Contains(q, "attempts=0") || strings.Contains(q, "last_error_code=''") || strings.Contains(q, "result_json=") {
					t.Fatalf("meta update must preserve attempts/error/result_json: %s", q)
				}
				if got := seedArgs[0][4].Value; got != tc.wantNextRunMs {
					t.Fatalf("meta update next_run_at = %v, want %d", got, tc.wantNextRunMs)
				}
			case "least":
				if len(seedUpdates) != 1 || !strings.Contains(seedUpdates[0], "LEAST(next_run_at,$1)") {
					t.Fatalf("expected 1 LEAST update, got: %v", seedUpdates)
				}
				if got := seedArgs[0][0].Value; got != tc.wantNextRunMs {
					t.Fatalf("LEAST update next_run_at = %v, want %d", got, tc.wantNextRunMs)
				}
			case "reset":
				if len(seedUpdates) != 1 || !strings.Contains(seedUpdates[0], "SET status='pending',dedupe_key=$1") {
					t.Fatalf("expected 1 reset update, got: %v", seedUpdates)
				}
				if got := seedArgs[0][6].Value; got != tc.wantNextRunMs {
					t.Fatalf("reset update next_run_at = %v, want %d", got, tc.wantNextRunMs)
				}
			}
		})
	}
}

func TestBatch2StoreA3CleanupStaleAccountLeasesSQL(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	var jobCancelSQL string
	s := newStubStore(&stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE account_jobs") {
				jobCancelSQL = q
			}
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.Close()

	if err := s.CleanupStaleAccountLeases(context.Background(), "worker-1"); err != nil {
		t.Fatalf("CleanupStaleAccountLeases failed: %v", err)
	}
	for _, want := range []string{
		"locked_by='', locked_until=NULL",
		"job_type<>'aps_heartbeat' AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=account_jobs.account_id AND a.enabled=FALSE)",
	} {
		if !strings.Contains(jobCancelSQL, want) {
			t.Fatalf("cleanup SQL missing %q:\n%s", want, jobCancelSQL)
		}
	}
	if strings.Contains(jobCancelSQL, "job_type='business_snapshot'") {
		t.Fatalf("cleanup SQL still contains redundant business_snapshot predicate:\n%s", jobCancelSQL)
	}
}

func TestBatch2StoreA4ObsoleteIndexesCleanAndDroppedAfterAdditive(t *testing.T) {
	obsolete := []string{
		"account_runtime_leases_until_idx",
		"idx_alias_messages_alias_created_msg",
		"account_jobs_ready_idx",
		"idx_account_jobs_due_pending",
		"apple_family_snapshots_checked_idx",
	}
	obsoleteSet := make(map[string]bool, len(obsolete))
	for _, name := range obsolete {
		obsoleteSet[name] = true
	}

	checkStatements := func(label string, stmts []string) {
		for _, stmt := range stmts {
			for _, name := range obsolete {
				if strings.Contains(stmt, name) {
					t.Fatalf("%s still defines obsolete index %s: %s", label, name, stmt)
				}
			}
		}
	}
	checkStatements("deviceFirstSchema", deviceFirstSchema)
	checkStatements("postgresSchemaV8WithMailGroups", postgresSchemaV8WithMailGroups)
	checkStatements("postgresSchemaConvergence", postgresSchemaConvergence)

	for _, idx := range additiveQueryIndexes {
		if obsoleteSet[idx.name] {
			t.Fatalf("additiveQueryIndexes still contains obsolete index %s", idx.name)
		}
	}

	// Verify migrateAppleNative does not recreate apple_family_snapshots_checked_idx.
	var appleNativeDDL []string
	s := newStubStore(&stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			appleNativeDDL = append(appleNativeDDL, q)
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.Close()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.migrateAppleNative(context.Background(), tx); err != nil {
		t.Fatalf("migrateAppleNative failed: %v", err)
	}
	_ = tx.Rollback()
	checkStatements("migrateAppleNative", appleNativeDDL)

	// Verify obsoleteQueryIndexes contains all baseline obsolete names with no duplicates
	// and never overlaps with additiveQueryIndexes.
	seen := make(map[string]bool, len(obsoleteQueryIndexes))
	for _, name := range obsoleteQueryIndexes {
		if seen[name] {
			t.Fatalf("duplicate obsolete index entry: %s", name)
		}
		seen[name] = true
	}
	for _, name := range obsolete {
		if !seen[name] {
			t.Fatalf("missing baseline obsolete index entry: %s", name)
		}
	}
	for _, idx := range additiveQueryIndexes {
		if seen[idx.name] {
			t.Fatalf("additiveQueryIndexes overlaps with obsoleteQueryIndexes on %s", idx.name)
		}
	}
}

func TestBatch2StoreA5EnrollNewPoolCandidatesCTEAndEvalPlanQual(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	var existsSQL, insertSQL string
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_accounts p") && !strings.Contains(q, "WITH eligible_accounts"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "WITH eligible_accounts"):
				existsSQL = q
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO pool_members") {
				insertSQL = q
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.Close()
	s.poolEnrollDirty.Store(true)

	if err := s.enrollNewPoolCandidates(context.Background()); err != nil {
		t.Fatalf("enrollNewPoolCandidates failed: %v", err)
	}
	if existsSQL == "" || insertSQL == "" {
		t.Fatalf("expected both exists and insert SQL, got exists=%q insert=%q", existsSQL, insertSQL)
	}
	for _, want := range []string{
		"WITH eligible_accounts AS MATERIALIZED",
		"SELECT p.account_id, p.enroll_after",
		"candidate_ids AS",
		"EXCEPT",
		"FROM pool_members existing",
		"WHERE existing.alias_id > COALESCE((SELECT MIN(enroll_after) FROM eligible_accounts), 0)",
		"FROM candidate_ids c",
		"JOIN aliases al ON al.id=c.id",
		"JOIN pool_accounts p ON p.account_id=al.account_id",
		"JOIN accounts a ON a.id=al.account_id",
		"LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id",
		"p.auto_enroll=TRUE",
		"a.enabled=TRUE",
		"al.enabled=TRUE AND al.auto_enroll_eligible=TRUE AND al.credential_mode='v2' AND al.credential_version>0",
		"al.id>p.enroll_after",
		"COALESCE(ms.mailbox_type,'icloud')='icloud'",
		"COALESCE(al.last_sync_error,'')<>'APPLE_ALIAS_CONFIRMATION_PENDING'",
		poolUnconsumedAliasSQL,
		poolUnsharedAliasSQL,
	} {
		if !strings.Contains(existsSQL, want) {
			t.Fatalf("exists SQL missing %q:\n%s", want, existsSQL)
		}
		if !strings.Contains(insertSQL, want) {
			t.Fatalf("insert SQL missing %q:\n%s", want, insertSQL)
		}
	}
	if !strings.Contains(insertSQL, "SELECT al.id,'available',$1") {
		t.Fatalf("insert SQL missing rebound timestamp placeholder:\n%s", insertSQL)
	}
	if !strings.Contains(insertSQL, "ORDER BY al.id FOR SHARE OF a,p SKIP LOCKED") ||
		!strings.Contains(insertSQL, "ON CONFLICT(alias_id) DO NOTHING") {
		t.Fatalf("insert SQL missing locking/conflict clause:\n%s", insertSQL)
	}
}

func TestBatch2StoreA6StartupAnalyzeTables(t *testing.T) {
	required := []string{
		"accounts",
		"aliases",
		"pool_members",
		"pool_leases",
		"pool_webhook_deliveries",
		"audit_logs",
		"pool_requests",
		"pool_consumed_addresses",
		"account_runtime_leases",
		"account_jobs",
		"archived_messages",
		"alias_messages",
		"apple_alias_creation_events",
		"apple_alias_creation_candidates",
		"pending_alias_api_keys",
		"alias_receive_revisions",
		"apple_creation_attempts",
		"pool_alias_retirement_jobs",
		"pool_alias_retirement_job_items",
	}
	seen := make(map[string]int, len(startupAnalyzeTables))
	for _, tbl := range startupAnalyzeTables {
		if strings.TrimSpace(tbl) == "" {
			t.Fatal("startupAnalyzeTables contains empty table name")
		}
		seen[tbl]++
		if seen[tbl] > 1 {
			t.Fatalf("duplicate table in startupAnalyzeTables: %s", tbl)
		}
	}
	for _, tbl := range required {
		if seen[tbl] != 1 {
			t.Fatalf("startupAnalyzeTables missing required table %s", tbl)
		}
	}
}

func TestBatch2StoreA7RecordSlowQueryCaller(t *testing.T) {
	t.Setenv("ICLOUD_DB_SLOW_QUERY_MS", "1")
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			time.Sleep(3 * time.Millisecond)
			return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{nil}}}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			time.Sleep(3 * time.Millisecond)
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, time.Now())
	defer s.Close()
	s.SetSlowQueryLogger(1, logger)

	if _, _, err := s.NextPoolLeaseExpiry(context.Background()); err != nil {
		t.Fatalf("NextPoolLeaseExpiry failed: %v", err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.txExecContext(context.Background(), tx, `UPDATE accounts SET email=? WHERE id=?`, "secret@example.com", 1); err != nil {
		t.Fatalf("txExecContext failed: %v", err)
	}
	_ = tx.Rollback()

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 slow query log entries, got %d: %s", len(lines), buf.String())
	}

	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal first log: %v (%s)", err, lines[0])
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal second log: %v (%s)", err, lines[1])
	}
	if got := first["caller"]; got != "store.(*Store).NextPoolLeaseExpiry" {
		t.Fatalf("first slow query caller = %v, want store.(*Store).NextPoolLeaseExpiry", got)
	}
	if got := second["caller"]; got != "store.TestBatch2StoreA7RecordSlowQueryCaller" {
		t.Fatalf("second slow query caller = %v, want store.TestBatch2StoreA7RecordSlowQueryCaller", got)
	}
	if strings.Contains(buf.String(), "secret@example.com") || strings.Contains(buf.String(), "UPDATE accounts") {
		t.Fatalf("slow query log must not leak SQL or args: %s", buf.String())
	}

	// Verify helper edge cases directly.
	if got := trimSlowQueryCaller("icloud-api/internal/store.(*Store).enrollNewPoolCandidates"); got != "store.(*Store).enrollNewPoolCandidates" {
		t.Fatalf("trimSlowQueryCaller = %q", got)
	}
	for _, internal := range []string{
		"store.slowQueryCaller",
		"store.(*Store).recordSlowQuery",
		"store.(*Store).queryContext",
		"store.(*Store).queryRowContext",
		"store.(*Store).execContext",
		"store.(*Store).txQueryContext",
		"store.(*Store).txQueryRowContext",
		"store.(*Store).txExecContext",
		"store.(*Store).queryRowContext.deferwrap1",
	} {
		if !isSlowQueryInternalFrame(internal) {
			t.Fatalf("expected %q to be treated as internal slow-query wrapper", internal)
		}
	}
	if isSlowQueryInternalFrame("store.(*Store).enrollNewPoolCandidates") {
		t.Fatal("business caller must not be treated as internal wrapper")
	}
}

func TestBatch2StoreP1ClaimAccountJobRotationKeepsFullTTL(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	leaseUntil := now.Add(time.Minute)
	ttl := 3 * time.Minute
	leaseCols := strings.Split(accountLeaseColumns, ", ")
	jobCols := strings.Split(accountJobColumns, ",")

	cases := []struct {
		name        string
		jobType     string
		wantUntilMs int64
	}{
		{
			name:        "aps_certificate_rotation_keeps_independent_3m_ttl",
			jobType:     "aps_certificate_rotation",
			wantUntilMs: now.Add(ttl).UnixMilli(),
		},
		{
			name:        "device_registration_keeps_independent_3m_ttl",
			jobType:     "device_registration",
			wantUntilMs: now.Add(ttl).UnixMilli(),
		},
		{
			name:        "native_session_renewal_keeps_independent_3m_ttl",
			jobType:     "native_session_renewal",
			wantUntilMs: now.Add(ttl).UnixMilli(),
		},
		{
			name:        "regular_job_truncates_to_lease_until",
			jobType:     "aps_heartbeat",
			wantUntilMs: leaseUntil.UnixMilli(),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var claimUpdateArgs []driver.NamedValue
			conn := &stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "FROM account_jobs"):
						return &stubRows{
							cols: jobCols,
							data: [][]driver.Value{{
								"job-rot-1", int64(7), tc.jobType, "pending",
								"runtime:7:" + tc.jobType, int64(50), "egress-1",
								int64(3), "", nil, int64(0), int64(8),
								"{}", "{}", "", "",
								now.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
							}},
						}, nil
					case strings.Contains(q, "FROM account_runtime_leases"):
						return &stubRows{
							cols: leaseCols,
							data: [][]driver.Value{{
								int64(7), "worker-1", int64(3),
								leaseUntil.UnixMilli(), false, nil,
								now.UnixMilli(), now.UnixMilli(),
							}},
						}, nil
					case strings.Contains(q, "FROM accounts"):
						return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "UPDATE account_jobs SET status='running'") {
						claimUpdateArgs = append([]driver.NamedValue(nil), args...)
					}
					return driver.RowsAffected(1), nil
				},
			}
			s := newStubStore(conn, now)
			defer s.Close()

			lease := AccountRuntimeLease{
				AccountID:  7,
				OwnerID:    "worker-1",
				OwnerEpoch: 3,
				LeaseUntil: leaseUntil,
			}
			if _, err := s.ClaimAccountJob(context.Background(), lease, "worker-1", ttl); err != nil {
				t.Fatalf("ClaimAccountJob(%s) failed: %v", tc.jobType, err)
			}
			if len(claimUpdateArgs) < 3 {
				t.Fatalf("missing claim update args: %+v", claimUpdateArgs)
			}
			if got := claimUpdateArgs[2].Value; got != tc.wantUntilMs {
				t.Fatalf("locked_until = %v, want %d", got, tc.wantUntilMs)
			}
		})
	}
}

func TestBatch2StoreP1RotationReregisterPendingLifecycle(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	var execSQLs []string
	var scanPending bool
	conn := &stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			execSQLs = append(execSQLs, q)
			return driver.RowsAffected(1), nil
		},
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "to_regclass"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(q, "FROM accounts a LEFT JOIN"):
				return &stubRows{
					cols: []string{"email", "apple_login_id", "mailbox_type", "revision"},
					data: [][]driver.Value{{"u@icloud.com", "u@icloud.com", "icloud", int64(1)}},
				}, nil
			case strings.Contains(q, "FROM accounts WHERE id="):
				return &stubRows{
					cols: []string{"email", "apple_login_id", "proxy_revision"},
					data: [][]driver.Value{{"u@icloud.com", "u@icloud.com", int64(1)}},
				}, nil
			case strings.Contains(q, "FROM apple_aps_devices WHERE account_id="):
				if strings.Contains(q, "rotation_reregister_pending") {
					return &stubRows{
						cols: []string{
							"account_id", "enabled", "cert_subject", "cert_not_after", "push_token_fingerprint",
							"encrypted_payload", "connection_state", "last_connected_at", "last_error_message",
							"device_name", "device_registered", "last_registered_at", "rotation_reregister_pending",
						},
						data: [][]driver.Value{{
							int64(7), true, "CN=test", now.Add(90 * 24 * time.Hour).Unix(), "fp1",
							"aap2.new", "disconnected", nil, "", "MacBook", false, nil, scanPending,
						}},
					}, nil
				}
				return &stubRows{cols: []string{"encrypted_payload"}, data: [][]driver.Value{{"aap2.old"}}}, nil
			case strings.Contains(q, "FROM apple_native_devices WHERE account_id="):
				return &stubRows{cols: []string{"device_ciphertext"}, data: [][]driver.Value{{"an2.old"}}}, nil
			case strings.Contains(q, "FROM account_runtime_leases"):
				return &stubRows{
					cols: strings.Split(accountLeaseColumns, ", "),
					data: [][]driver.Value{{
						int64(7), "owner-1", int64(3),
						now.Add(time.Hour).UnixMilli(), false, nil,
						now.UnixMilli(), now.UnixMilli(),
					}},
				}, nil
			case strings.Contains(q, "FROM information_schema.columns"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "SELECT EXISTS"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.Close()
	ctx := context.Background()

	// 1) Migration adds rotation_reregister_pending column.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureAppleAPSRegistrationColumns(ctx, tx); err != nil {
		t.Fatalf("ensureAppleAPSRegistrationColumns: %v", err)
	}
	_ = tx.Rollback()
	foundMigrateCol := false
	for _, q := range execSQLs {
		if strings.Contains(q, "ALTER TABLE apple_aps_devices ADD COLUMN IF NOT EXISTS rotation_reregister_pending BOOLEAN NOT NULL DEFAULT FALSE") {
			foundMigrateCol = true
		}
	}
	if !foundMigrateCol {
		t.Fatalf("expected rotation_reregister_pending migration DDL, got %v", execSQLs)
	}

	// 2) GetAppleAPSDevice scans RotationReregisterPending.
	scanPending = true
	dev, err := s.GetAppleAPSDevice(ctx, 7)
	if err != nil || !dev.RotationReregisterPending {
		t.Fatalf("GetAppleAPSDevice = (%+v, %v), want RotationReregisterPending=true", dev, err)
	}

	// 3) CommitAPSCertificateRotation preserves prior registration intent atomically with device_registered=FALSE.
	execSQLs = nil
	if err := s.CommitAPSCertificateRotation(ctx, APSCertificateRotation{
		Lease:                    AccountRuntimeLease{AccountID: 7, OwnerID: "owner-1", OwnerEpoch: 3, LeaseUntil: now.Add(time.Hour)},
		LoginID:                  "u@icloud.com",
		ProxyRevision:            1,
		PreviousGeneration:       DeviceGeneration{ID: "g1", AccountID: 7, GenerationNo: 1, ProfileRevision: 1, Status: "active", DeviceIDHash: "h7", EncryptedBundle: "dg2.old"},
		Candidate:                DeviceGeneration{ID: "g2", AccountID: 7, GenerationNo: 2, ProfileRevision: 1, Provider: "sidecar_adi", DeviceIDHash: "h7", KeyID: "k1", ProfileSHA256: "sha", EncryptedBundle: "dg2.new"},
		PreviousAPSCiphertext:    "aap2.old",
		PreviousNativeCiphertext: "an2.old",
		APS:                      AppleAPSDevice{AccountID: 7, Enabled: true, CertSubject: "CN=new", CertNotAfter: now.Add(90 * 24 * time.Hour), Fingerprint: "fp2", Ciphertext: "aap2.new"},
		Native:                   domain.NativeDevice{AccountID: 7, Provider: "sidecar_adi", DeviceIDHash: "h7", Provisioned: true, HasAPSCredential: true, DeviceCiphertext: "an2.new"},
	}); err != nil {
		t.Fatalf("CommitAPSCertificateRotation: %v", err)
	}
	foundInheritIntent := false
	for _, q := range execSQLs {
		if strings.Contains(q, "UPDATE apple_aps_devices") &&
			strings.Contains(q, "device_registered=FALSE") &&
			strings.Contains(q, "rotation_reregister_pending=(device_registered OR rotation_reregister_pending)") {
			foundInheritIntent = true
		}
	}
	if !foundInheritIntent {
		t.Fatalf("CommitAPSCertificateRotation must set rotation_reregister_pending=(device_registered OR rotation_reregister_pending), got %v", execSQLs)
	}

	// 4) UpdateAppleAPSRegistration CAS preconditions (ciphertext binding, enabled=TRUE, intent guard, RowsAffected=0).
	execSQLs = nil
	if err := s.UpdateAppleAPSRegistration(ctx, 7, "MacBook", now, "   ", true, "u@icloud.com", 1); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("empty expectedCiphertext must return ErrNativeAccountChanged, got %v", err)
	}
	if len(execSQLs) != 0 {
		t.Fatalf("empty expectedCiphertext must not execute SQL, got %v", execSQLs)
	}

	execSQLs = nil
	if err := s.UpdateAppleAPSRegistration(ctx, 7, "MacBook", now, "aap2.new", true, "u@icloud.com", 1); err != nil {
		t.Fatalf("UpdateAppleAPSRegistration(requireIntent=true) failed: %v", err)
	}
	foundStrictIntent := false
	for _, q := range execSQLs {
		if strings.Contains(q, "UPDATE apple_aps_devices") &&
			strings.Contains(q, "rotation_reregister_pending=FALSE") &&
			strings.Contains(q, "WHERE account_id=$4 AND enabled=TRUE AND encrypted_payload=$5 AND (device_registered=TRUE OR rotation_reregister_pending=TRUE)") {
			foundStrictIntent = true
		}
	}
	if !foundStrictIntent {
		t.Fatalf("UpdateAppleAPSRegistration(requireIntent=true) missing CAS/intent guard, got %v", execSQLs)
	}

	execSQLs = nil
	if err := s.UpdateAppleAPSRegistration(ctx, 7, "MacBook", now, "aap2.new", false, "u@icloud.com", 1); err != nil {
		t.Fatalf("UpdateAppleAPSRegistration(requireIntent=false) failed: %v", err)
	}
	foundNoIntent := false
	for _, q := range execSQLs {
		if strings.Contains(q, "UPDATE apple_aps_devices") &&
			strings.Contains(q, "WHERE account_id=$4 AND enabled=TRUE AND encrypted_payload=$5") &&
			!strings.Contains(q, "device_registered=TRUE OR rotation_reregister_pending=TRUE") {
			foundNoIntent = true
		}
	}
	if !foundNoIntent {
		t.Fatalf("UpdateAppleAPSRegistration(requireIntent=false) unexpected SQL, got %v", execSQLs)
	}

	// RowsAffected=0 (stale ciphertext or concurrently unregistered) must fail with ErrNativeAccountChanged.
	origExec := conn.execFn
	conn.execFn = func(q string, args []driver.NamedValue) (driver.Result, error) {
		execSQLs = append(execSQLs, q)
		if strings.Contains(q, "UPDATE apple_aps_devices") {
			return driver.RowsAffected(0), nil
		}
		return driver.RowsAffected(1), nil
	}
	if err := s.UpdateAppleAPSRegistration(ctx, 7, "MacBook", now, "aap2.stale", true, "u@icloud.com", 1); !errors.Is(err, ErrNativeAccountChanged) {
		t.Fatalf("UpdateAppleAPSRegistration with RowsAffected=0 must return ErrNativeAccountChanged, got %v", err)
	}
	conn.execFn = origExec

	// 5) UpdateAppleAPSRegistration, ClearAppleAPSRegistration, SaveAppleAPSDevice, and CompareAndSwapNativeDeviceAndAPSForAccount clear rotation_reregister_pending=FALSE.
	checks := []struct {
		name string
		fn   func() error
	}{
		{"UpdateAppleAPSRegistration", func() error {
			return s.UpdateAppleAPSRegistration(ctx, 7, "MacBook", now, "aap2.old", true, "u@icloud.com", 1)
		}},
		{"ClearAppleAPSRegistration", func() error {
			return s.ClearAppleAPSRegistration(ctx, 7, "u@icloud.com", 1)
		}},
		{"SaveAppleAPSDevice", func() error {
			return s.SaveAppleAPSDevice(ctx, AppleAPSDevice{AccountID: 7, Enabled: true, CertNotAfter: now.Add(24 * time.Hour), Ciphertext: "aap2.saved"}, "u@icloud.com", 1)
		}},
		{"CompareAndSwapNativeDeviceAndAPSForAccount", func() error {
			return s.CompareAndSwapNativeDeviceAndAPSForAccount(ctx, "an2.old", "aap2.old",
				domain.NativeDevice{AccountID: 7, Provider: "sidecar_adi", DeviceIDHash: "h7", DeviceCiphertext: "an2.cas"},
				AppleAPSDevice{AccountID: 7, Enabled: true, CertNotAfter: now.Add(24 * time.Hour), Ciphertext: "aap2.cas"},
				"u@icloud.com", 1)
		}},
	}
	for _, tc := range checks {
		execSQLs = nil
		if err := tc.fn(); err != nil {
			t.Fatalf("%s failed: %v", tc.name, err)
		}
		foundClear := false
		for _, q := range execSQLs {
			if strings.Contains(q, "apple_aps_devices") && strings.Contains(q, "rotation_reregister_pending=FALSE") {
				foundClear = true
			}
		}
		if !foundClear {
			t.Fatalf("%s must clear rotation_reregister_pending=FALSE, got %v", tc.name, execSQLs)
		}
		if tc.name == "ClearAppleAPSRegistration" {
			foundClearErr := false
			for _, q := range execSQLs {
				if strings.Contains(q, "last_error_message=CASE WHEN last_error_message IN ($1,$2) THEN '' ELSE last_error_message END") {
					foundClearErr = true
				}
			}
			if !foundClearErr {
				t.Fatalf("ClearAppleAPSRegistration must conditionally clear registration failure last_error_message, got %v", execSQLs)
			}
		}
	}
}
