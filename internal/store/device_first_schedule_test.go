package store

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestAccountLeaseBatchBindings(t *testing.T) {
	now := time.Unix(1800000000, 123456789)
	until := now.Add(time.Minute).UnixMilli()
	calls := 0
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		for _, fragment := range []string{"WITH locked AS", "ANY($6::bigint[])", "ORDER BY l.account_id FOR UPDATE OF l", "lease_until=$1", "updated_at=$2", "jsonb_to_recordset($3::jsonb)", "l.owner_id=$4", "d.cert_not_after>$5", "l.owner_epoch=b.epoch", "COALESCE(c.revision,0)=b.login_revision"} {
			if !strings.Contains(q, fragment) {
				t.Fatal(fragment)
			}
		}
		ids, ok := args[5].Value.([]int64)
		if len(args) != 6 || args[0].Value != until || args[1].Value != now.UnixMilli() || args[3].Value != "worker" || args[4].Value != now.UnixNano() || !ok || len(ids) != 2 || ids[0] != 1 || ids[1] != 2 {
			t.Fatalf("bad arguments %v", args)
		}
		var batch []AccountLeaseRenewal
		if err := json.Unmarshal([]byte(args[2].Value.(string)), &batch); err != nil || len(batch) != 2 || batch[1].Epoch != 5 {
			t.Fatal(batch, err)
		}
		return &stubRows{cols: []string{"account_id", "lease_until"}, data: [][]driver.Value{{int64(1), until}}}, nil
	}}, now)
	defer s.db.Close()
	got, err := s.RenewAccountLeasesBatch(t.Context(), "worker", []AccountLeaseRenewal{{ID: 1, Epoch: 4}, {ID: 2, Epoch: 5}}, time.Minute)
	if err != nil || calls != 1 || len(got) != 1 || got[1].UnixMilli() != until {
		t.Fatal(got, calls, err)
	}
}

func TestAccountJobNextAndDisabledAPS(t *testing.T) {
	now := time.Unix(1800000000, 0)
	conn := &sliceStubConn{}
	conn.queryFn = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "j.job_type='aps_heartbeat'") || !strings.Contains(q, "ns.status='authenticated'") || !strings.Contains(q, "d.cert_not_after>$3") || len(args) != 3 || args[2].Value != now.UnixNano() {
			t.Fatal(q, args)
		}
		if strings.Contains(q, "GREATEST(j.next_run_at,j.locked_until)") {
			return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{now.UnixMilli()}}}, nil
		}
		return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(7)}}}, nil
	}
	s := newSliceStubStore(conn, now)
	defer s.db.Close()
	if next, err := s.NextAccountJobAt(context.Background(), []int64{7}); err != nil || !next.Equal(now) {
		t.Fatal(next, err)
	}
	if ids, err := s.DueAccountJobIDs(t.Context(), []int64{7}); err != nil || len(ids) != 1 || ids[0] != 7 {
		t.Fatal(ids, err)
	}
	q := s.rebind(s.accountJobClaimQuery())
	if !strings.Contains(q, "job_type='aps_heartbeat'") || !strings.Contains(q, "d.cert_not_after>$3") || !strings.Contains(q, "owner_epoch IN (0,$4)") {
		t.Fatal(q)
	}
}

func TestSeedRuntimeJobAdvancesPendingNativeRenewalEarlierOnly(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	lease := AccountRuntimeLease{
		AccountID:  7,
		OwnerID:    "worker-1",
		OwnerEpoch: 3,
		LeaseUntil: now.Add(time.Hour),
	}
	jobCols := strings.Split(accountJobColumns, ",")
	leaseCols := strings.Split(accountLeaseColumns, ", ")

	cases := []struct {
		name          string
		attempts      int64
		lastErrorCode string
		resultJSON    string
		existingNext  time.Time
		newNext       time.Time
		wantUpdate    bool
	}{
		{
			name:         "advances_clean_pending_renewal_earlier",
			attempts:     0,
			resultJSON:   "{}",
			existingNext: now.Add(6 * time.Hour),
			newNext:      now.Add(10 * time.Minute),
			wantUpdate:   true,
		},
		{
			name:         "preserves_cooldown_when_unchanged_near_expiry_marked",
			attempts:     0,
			resultJSON:   RuntimeJobNativeRenewalCooldownResult,
			existingNext: now.Add(30 * time.Minute),
			newNext:      now,
			wantUpdate:   false,
		},
		{
			name:          "preserves_backoff_when_last_error_present",
			attempts:      0,
			lastErrorCode: "RATE_LIMITED",
			resultJSON:    "{}",
			existingNext:  now.Add(6 * time.Hour),
			newNext:       now.Add(10 * time.Minute),
			wantUpdate:    false,
		},
		{
			name:         "preserves_backoff_when_attempts_nonzero",
			attempts:     1,
			resultJSON:   "{}",
			existingNext: now.Add(6 * time.Hour),
			newNext:      now.Add(10 * time.Minute),
			wantUpdate:   false,
		},
		{
			name:         "skips_update_when_new_next_not_earlier",
			attempts:     0,
			resultJSON:   "{}",
			existingNext: now.Add(10 * time.Minute),
			newNext:      now.Add(6 * time.Hour),
			wantUpdate:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var renewalUpdates int
			conn := &stubConn{
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "LEAST(next_run_at") {
						renewalUpdates++
						if !strings.Contains(q, "status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at>") {
							t.Fatalf("missing safety predicate in update: %s", q)
						}
						if len(args) != 6 || args[0].Value != tc.newNext.UnixMilli() || args[5].Value != tc.newNext.UnixMilli() {
							t.Fatalf("unexpected update args: %+v", args)
						}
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
								"job-1", int64(7), "native_session_renewal", "pending",
								"runtime:7:native_session_renewal", int64(40), "egress-1",
								int64(3), "", nil, tc.attempts, int64(8),
								"{}", tc.resultJSON, tc.lastErrorCode, "",
								tc.existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
							}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
			}
			s := newStubStore(conn, now)
			defer s.db.Close()

			_, err := s.SeedRuntimeJob(t.Context(), lease, AccountJob{
				AccountID:   7,
				JobType:     "native_session_renewal",
				DedupeKey:   "runtime:7:native_session_renewal",
				Priority:    40,
				EgressGroup: "egress-1",
				OwnerEpoch:  3,
				MaxAttempts: 8,
				NextRunAt:   tc.newNext,
			})
			if err != nil {
				t.Fatalf("SeedRuntimeJob: %v", err)
			}
			if tc.wantUpdate && renewalUpdates != 1 {
				t.Fatalf("expected 1 renewal update, got %d", renewalUpdates)
			}
			if !tc.wantUpdate && renewalUpdates != 0 {
				t.Fatalf("expected 0 renewal updates, got %d", renewalUpdates)
			}
		})
	}
}

func TestSeedRuntimeJobPreservesRenewalCooldownAcrossEpochHandover(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	lease := AccountRuntimeLease{
		AccountID:  7,
		OwnerID:    "worker-2",
		OwnerEpoch: 4,
		LeaseUntil: now.Add(time.Hour),
	}
	existingNext := now.Add(20 * time.Minute)
	jobCols := strings.Split(accountJobColumns, ",")
	leaseCols := strings.Split(accountLeaseColumns, ", ")

	var takeoverUpdates int
	conn := &stubConn{
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "SET status='pending',dedupe_key=") {
				takeoverUpdates++
				// args: dedupe_key, priority, egress_group, owner_epoch, max_attempts, result_json, next_run_at, updated_at, id, account_id
				if len(args) != 10 {
					t.Fatalf("unexpected takeover arg count: %d (%+v)", len(args), args)
				}
				if args[5].Value != RuntimeJobNativeRenewalCooldownResult {
					t.Fatalf("expected cooldown result_json preserved across handover, got %v", args[5].Value)
				}
				if args[6].Value != existingNext.UnixMilli() {
					t.Fatalf("expected existing cooldown next_run_at=%d preserved, got %v", existingNext.UnixMilli(), args[6].Value)
				}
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
						"job-1", int64(7), "native_session_renewal", "cancelled",
						"runtime:7:native_session_renewal", int64(40), "egress-1",
						int64(3), "", nil, int64(0), int64(8),
						"{}", RuntimeJobNativeRenewalCooldownResult, "runtime_handover", "",
						existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	_, err := s.SeedRuntimeJob(t.Context(), lease, AccountJob{
		AccountID:   7,
		JobType:     "native_session_renewal",
		DedupeKey:   "runtime:7:native_session_renewal",
		Priority:    40,
		EgressGroup: "egress-1",
		OwnerEpoch:  4,
		MaxAttempts: 8,
		NextRunAt:   now,
	})
	if err != nil {
		t.Fatalf("SeedRuntimeJob handover: %v", err)
	}
	if takeoverUpdates != 1 {
		t.Fatalf("expected 1 takeover update, got %d", takeoverUpdates)
	}
}
