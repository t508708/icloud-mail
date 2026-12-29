package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

type stubStoreFrameworkCipher struct {
	RowCipher
	prefix string
}

func (c stubStoreFrameworkCipher) EncryptAutoLoginCredentialsV2(_ int64, _ string, plaintext []byte) (string, error) {
	return c.prefix + string(plaintext), nil
}

func (c stubStoreFrameworkCipher) DecryptAutoLoginCredentialsV2(_ int64, _ string, ciphertext string) ([]byte, error) {
	if !strings.HasPrefix(ciphertext, c.prefix) {
		return nil, errors.New("unexpected ciphertext")
	}
	return []byte(strings.TrimPrefix(ciphertext, c.prefix)), nil
}

func (c stubStoreFrameworkCipher) EncryptAppleSessionForAccount(_ int64, _, _, plaintext string) (string, error) {
	return c.prefix + plaintext, nil
}

func (c stubStoreFrameworkCipher) DecryptAppleSessionForAccount(_ int64, _, _, ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, c.prefix) {
		return "", errors.New("unexpected ciphertext")
	}
	return strings.TrimPrefix(ciphertext, c.prefix), nil
}

func TestMigrateFastPathSkipsAllDDLWhenGuardRevisionCurrent(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	expected := ExpectedUnifiedSchemaRevision()
	latest := revisionInfo(expected - 1)
	if latest.Slug != schemaRuntimeGuardSlug {
		t.Fatalf("latest revision slug = %q, want %q", latest.Slug, schemaRuntimeGuardSlug)
	}

	var execCount int
	var sawLock bool
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "pg_try_advisory_lock"):
				sawLock = true
				return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "schema_migrations") && strings.Contains(q, "to_regclass"):
				return &stubRows{cols: []string{"a", "b"}, data: [][]driver.Value{{true, true}}}, nil
			case strings.Contains(q, "SELECT version FROM schema_migrations"):
				return &stubRows{cols: []string{"version"}, data: [][]driver.Value{{int64(schemaVersion)}}}, nil
			case strings.Contains(q, "FROM schema_migration_revisions"):
				if len(args) != 2 || args[0].Value != int64(latest.Revision) || args[1].Value != latest.Slug {
					t.Fatalf("unexpected guard query args: %+v", args)
				}
				return &stubRows{
					cols: []string{"min", "max", "cnt", "has_qi", "checksum"},
					data: [][]driver.Value{{int64(1), int64(expected), int64(expected), true, latest.Checksum}},
				}, nil
			default:
				t.Fatalf("unexpected query during fast path: %s", q)
				return nil, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			execCount++
			t.Fatalf("unexpected exec during fast path: %s", q)
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate fast path failed: %v", err)
	}
	if execCount != 0 || sawLock {
		t.Fatalf("expected zero execs and zero advisory locks, got execCount=%d sawLock=%v", execCount, sawLock)
	}
}

func TestMigrateFastPathRejectsStaleGuardState(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	expected := ExpectedUnifiedSchemaRevision()
	latest := revisionInfo(expected - 1)

	cases := []struct {
		name     string
		first    int64
		last     int64
		count    int64
		hasQI    bool
		checksum string
	}{
		{"missing_guard_rev", 1, int64(expected - 1), int64(expected - 1), true, ""},
		{"stale_checksum", 1, int64(expected), int64(expected), true, "deadbeef00000000"},
		{"missing_query_indexes", 1, int64(expected), int64(expected), false, latest.Checksum},
		{"incomplete_count", 1, int64(expected), int64(expected - 1), true, latest.Checksum},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn := &stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass('schema_migrations')"):
						return &stubRows{cols: []string{"a", "b"}, data: [][]driver.Value{{true, true}}}, nil
					case strings.Contains(q, "SELECT version FROM schema_migrations"):
						return &stubRows{cols: []string{"version"}, data: [][]driver.Value{{int64(schemaVersion)}}}, nil
					case strings.Contains(q, "FROM schema_migration_revisions"):
						return &stubRows{
							cols: []string{"min", "max", "cnt", "has_qi", "checksum"},
							data: [][]driver.Value{{tc.first, tc.last, tc.count, tc.hasQI, tc.checksum}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
			}
			s := newStubStore(conn, now)
			defer s.db.Close()

			ready, err := s.isSchemaRuntimeGuardCurrent(context.Background())
			if err != nil {
				t.Fatalf("isSchemaRuntimeGuardCurrent: %v", err)
			}
			if ready {
				t.Fatalf("expected fast path false for %s", tc.name)
			}
		})
	}
}

func TestMigrateCatalogPrechecksSkipSatisfiedDDL(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	var executedDDL []string
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "pg_get_constraintdef"):
				name := args[1].Value.(string)
				switch name {
				case "accounts_receive_mode_check":
					return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CHECK ((receive_mode = ANY (ARRAY['none'::text, 'imap'::text, 'webmail'::text, 'apple_native'::text])))"}}}, nil
				case "account_mail_transports_transport_check":
					return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CHECK ((transport = ANY (ARRAY['imap'::text, 'webmail'::text, 'apple_native'::text])))"}}}, nil
				case "apple_alias_creation_candidates_channel_check":
					return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CHECK ((channel = ANY (ARRAY['apple_account'::text, 'icloud_web'::text, 'apple_native'::text])))"}}}, nil
				case "apple_purchase_attempts_action_check":
					return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CHECK ((action = ANY (ARRAY['subscribe'::text, 'cancel_auto_renew'::text, 'resume_auto_renew'::text])))"}}}, nil
				case "apple_purchase_attempts_state_check":
					return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CHECK ((state = ANY (ARRAY['pending'::text, 'completed'::text, 'verification_pending'::text, 'unknown'::text, 'failed'::text])))"}}}, nil
				}
			case strings.Contains(q, "SELECT indexdef"):
				return &stubRows{cols: []string{"def"}, data: [][]driver.Value{{"CREATE UNIQUE INDEX apple_purchase_unresolved_idx ON apple_purchase_attempts USING btree (account_id, apple_id) WHERE (state = ANY (ARRAY['pending'::text, 'verification_pending'::text, 'unknown'::text]))"}}}, nil
			case strings.Contains(q, "SELECT column_default"):
				return &stubRows{cols: []string{"column_default"}, data: [][]driver.Value{{"'sidecar_adi'::text"}}}, nil
			case strings.Contains(q, "FROM pg_constraint"):
				// Legacy mail_groups_name_key constraint no longer exists.
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM information_schema.columns"),
				strings.Contains(q, "FROM information_schema.tables"),
				strings.Contains(q, "FROM pg_indexes"),
				strings.Contains(q, "FROM pg_trigger"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "FROM mail_groups ORDER BY id"):
				return &stubRows{cols: []string{"id", "name", "name_key"}}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executedDDL = append(executedDDL, q)
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.migrateNativeReceiveChecks(context.Background(), tx); err != nil {
		t.Fatalf("migrateNativeReceiveChecks: %v", err)
	}
	if err := s.ensureApplePurchaseResume(context.Background(), tx); err != nil {
		t.Fatalf("ensureApplePurchaseResume: %v", err)
	}
	if err := s.ensureApplePurchaseResolution(context.Background(), tx); err != nil {
		t.Fatalf("ensureApplePurchaseResolution: %v", err)
	}
	if err := s.ensureAppleStoreFrameworkStateColumn(context.Background(), tx); err != nil {
		t.Fatalf("ensureAppleStoreFrameworkStateColumn: %v", err)
	}
	if err := s.ensureAppleAPSRegistrationColumns(context.Background(), tx); err != nil {
		t.Fatalf("ensureAppleAPSRegistrationColumns: %v", err)
	}
	if err := s.convergePostgresAliasCredentialMode(context.Background(), tx); err != nil {
		t.Fatalf("convergePostgresAliasCredentialMode: %v", err)
	}
	if err := s.convergePostgresMailGroupSchema(context.Background(), tx); err != nil {
		t.Fatalf("convergePostgresMailGroupSchema: %v", err)
	}
	if err := s.convergePostgresSchema(context.Background(), tx); err != nil {
		t.Fatalf("convergePostgresSchema: %v", err)
	}
	if err := s.migrateSchemaRuntimeGuardV1(context.Background(), tx); err != nil {
		t.Fatalf("migrateSchemaRuntimeGuardV1: %v", err)
	}
	if len(executedDDL) != 0 {
		t.Fatalf("expected zero DDL when catalog already satisfied, got %d: %v", len(executedDDL), executedDDL)
	}
}

func TestMigrateSchemaRuntimeGuardV1RepairsMissingRotationColumn(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	var executed []string
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM information_schema.tables") {
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			}
			if strings.Contains(q, "FROM information_schema.columns") {
				missing := len(args) >= 2 && args[0].Value == "apple_aps_devices" && args[1].Value == "rotation_reregister_pending"
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{!missing}}}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, q)
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.migrateSchemaRuntimeGuardV1(context.Background(), tx); err != nil {
		t.Fatalf("migrateSchemaRuntimeGuardV1: %v", err)
	}
	if len(executed) != 1 || !strings.Contains(executed[0], "rotation_reregister_pending") {
		t.Fatalf("expected exactly one repair DDL for rotation_reregister_pending, got %v", executed)
	}
}

func TestMigrateSchemaRuntimeGuardV1RepairsCooldownLastObservedAtColumns(t *testing.T) {
	now := time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC)
	var executed []string
	conn := &stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM information_schema.tables") {
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			}
			if strings.Contains(q, "FROM information_schema.columns") {
				missing := len(args) >= 2 &&
					(args[0].Value == "apple_creation_cooldowns" || args[0].Value == "apple_creation_channel_cooldowns") &&
					args[1].Value == "last_observed_at"
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{!missing}}}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, q)
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.migrateSchemaRuntimeGuardV1(context.Background(), tx); err != nil {
		t.Fatalf("migrateSchemaRuntimeGuardV1: %v", err)
	}
	if len(executed) != 2 ||
		!strings.Contains(executed[0], "apple_creation_cooldowns") ||
		!strings.Contains(executed[0], "last_observed_at") ||
		!strings.Contains(executed[1], "apple_creation_channel_cooldowns") ||
		!strings.Contains(executed[1], "last_observed_at") {
		t.Fatalf("expected two repair DDLs for cooldown last_observed_at columns, got %v", executed)
	}
}

func TestSpreadClusteredRuntimeJobs(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)

	t.Run("no_cluster_returns_zero_without_updates", func(t *testing.T) {
		var updates int
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if len(args) != 2 || args[0].Value != "native_session_renewal" || args[1].Value != now.Add(30*time.Minute).UnixMilli() {
					t.Fatalf("unexpected query args: %+v", args)
				}
				return &stubRows{
					cols: []string{"id", "account_id", "next_run_at"},
					data: [][]driver.Value{
						{"j1", int64(1), now.Add(1 * time.Hour).UnixMilli()},
						{"j2", int64(2), now.Add(3 * time.Hour).UnixMilli()},
						{"j3", int64(3), now.Add(5 * time.Hour).UnixMilli()},
					},
				}, nil
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				updates++
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		n, err := s.SpreadClusteredRuntimeJobs(context.Background(), "native_session_renewal", 15*time.Minute, 3, 5*time.Minute)
		if err != nil || n != 0 || updates != 0 {
			t.Fatalf("n=%d updates=%d err=%v", n, updates, err)
		}
	})

	t.Run("clustered_jobs_spread_deterministically_with_cas_leaving_post_cluster_untouched", func(t *testing.T) {
		clusterStart := now.Add(4 * time.Hour)
		postClusterAt := now.Add(12 * time.Hour)
		type updateRec struct {
			id      string
			acctID  int64
			nextMs  int64
			origMs  int64
			resJSON string
		}
		var recs []updateRec
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				for _, needle := range []string{"status='pending'", "attempts=0", "last_error_code=''", "result_json='{}'", "next_run_at>"} {
					if !strings.Contains(q, needle) {
						t.Fatalf("missing safety predicate %q in select: %s", needle, q)
					}
				}
				return &stubRows{
					cols: []string{"id", "account_id", "next_run_at"},
					data: [][]driver.Value{
						{"j-early", int64(10), now.Add(1 * time.Hour).UnixMilli()},
						{"j-c1", int64(101), clusterStart.UnixMilli()},
						{"j-c2", int64(102), clusterStart.Add(2 * time.Minute).UnixMilli()},
						{"j-c3", int64(103), clusterStart.Add(4 * time.Minute).UnixMilli()},
						{"j-c4", int64(104), clusterStart.Add(6 * time.Minute).UnixMilli()},
						{"j-late", int64(200), postClusterAt.UnixMilli()},
					},
				}, nil
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				for _, needle := range []string{"status='pending'", "attempts=0", "result_json='{}'", "AND next_run_at=$6"} {
					if !strings.Contains(q, needle) {
						t.Fatalf("missing CAS predicate %q in update: %s", needle, q)
					}
				}
				recs = append(recs, updateRec{
					id:      args[3].Value.(string),
					acctID:  args[4].Value.(int64),
					nextMs:  args[0].Value.(int64),
					origMs:  args[5].Value.(int64),
					resJSON: args[1].Value.(string),
				})
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		n, err := s.SpreadClusteredRuntimeJobs(context.Background(), "native_session_renewal", 15*time.Minute, 3, 10*time.Minute)
		if err != nil {
			t.Fatalf("SpreadClusteredRuntimeJobs: %v", err)
		}
		if n != 4 || len(recs) != 4 {
			t.Fatalf("expected 4 spread updates, got n=%d len=%d", n, len(recs))
		}
		for i, rec := range recs {
			if rec.id == "j-early" || rec.id == "j-late" {
				t.Fatalf("non-clustered job %q must not be touched", rec.id)
			}
			if rec.resJSON != RuntimeJobNativeRenewalSpreadResult {
				t.Fatalf("expected spread result_json, got %q", rec.resJSON)
			}
			if rec.origMs < clusterStart.UnixMilli() {
				t.Fatalf("original next_run_at CAS arg invalid: %d", rec.origMs)
			}
			// Forward-only spread capped at clusterStart: 4 jobs * 10m -> [clusterStart-30m .. clusterStart].
			wantNext := clusterStart.Add(-30*time.Minute + time.Duration(i)*10*time.Minute).UnixMilli()
			if rec.nextMs != wantNext {
				t.Fatalf("rec[%d] next_run_at=%d want %d", i, rec.nextMs, wantNext)
			}
		}
	})

	t.Run("short_horizon_cluster_stays_within_expiry_budget", func(t *testing.T) {
		clusterStart := now.Add(60 * time.Minute)
		var scheduled []time.Time
		data := make([][]driver.Value, 0, 20)
		for i := 1; i <= 20; i++ {
			data = append(data, []driver.Value{
				"j-short-" + string(rune('a'+i)), int64(i), clusterStart.Add(time.Duration(i-1) * 10 * time.Second).UnixMilli(),
			})
		}
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				return &stubRows{cols: []string{"id", "account_id", "next_run_at"}, data: data}, nil
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				scheduled = append(scheduled, time.UnixMilli(args[0].Value.(int64)).UTC())
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		n, err := s.SpreadClusteredRuntimeJobs(context.Background(), "native_session_renewal", 10*time.Minute, 3, 8*time.Minute)
		if err != nil || n != 20 {
			t.Fatalf("short horizon spread n=%d err=%v", n, err)
		}
		for idx, at := range scheduled {
			if at.Before(now.Add(10*time.Minute)) || at.After(clusterStart) {
				t.Fatalf("short-horizon job[%d] scheduled at %v outside [now+10m, clusterStart=%v]", idx, at.Sub(now), clusterStart.Sub(now))
			}
		}
	})

	t.Run("two_hour_cluster_never_pushed_past_original_and_disjoint_clusters_stay_separate", func(t *testing.T) {
		// 1) 20 jobs clustered at +2h (e.g. JWT expires at +2h30m): every job must stay <= +2h.
		twoHourStart := now.Add(2 * time.Hour)
		data2h := make([][]driver.Value, 0, 20)
		for i := 1; i <= 20; i++ {
			data2h = append(data2h, []driver.Value{
				"j-2h-" + string(rune('a'+i)), int64(i), twoHourStart.Add(time.Duration(i-1) * 5 * time.Second).UnixMilli(),
			})
		}
		var sched2h []time.Time
		conn2h := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				return &stubRows{cols: []string{"id", "account_id", "next_run_at"}, data: data2h}, nil
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				sched2h = append(sched2h, time.UnixMilli(args[0].Value.(int64)).UTC())
				return driver.RowsAffected(1), nil
			},
		}
		s2h := newStubStore(conn2h, now)
		defer s2h.db.Close()
		n, err := s2h.SpreadClusteredRuntimeJobs(context.Background(), "native_session_renewal", 10*time.Minute, 3, 8*time.Minute)
		if err != nil || n != 20 {
			t.Fatalf("2h spread n=%d err=%v", n, err)
		}
		for idx, at := range sched2h {
			if at.Before(now.Add(10*time.Minute)) || at.After(twoHourStart) {
				t.Fatalf("2h cluster job[%d] at +%v pushed past original schedule +2h", idx, at.Sub(now))
			}
		}

		// 2) Two adjacent-in-index but disjoint-in-time clusters (+60m x3 and +6h x3) MUST NOT merge.
		c1 := now.Add(60 * time.Minute)
		c2 := now.Add(6 * time.Hour)
		byID := map[string]time.Time{}
		connSep := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				return &stubRows{
					cols: []string{"id", "account_id", "next_run_at"},
					data: [][]driver.Value{
						{"a1", int64(1), c1.UnixMilli()},
						{"a2", int64(2), c1.Add(time.Minute).UnixMilli()},
						{"a3", int64(3), c1.Add(2 * time.Minute).UnixMilli()},
						{"b1", int64(4), c2.UnixMilli()},
						{"b2", int64(5), c2.Add(time.Minute).UnixMilli()},
						{"b3", int64(6), c2.Add(2 * time.Minute).UnixMilli()},
					},
				}, nil
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				byID[args[3].Value.(string)] = time.UnixMilli(args[0].Value.(int64)).UTC()
				return driver.RowsAffected(1), nil
			},
		}
		sSep := newStubStore(connSep, now)
		defer sSep.db.Close()
		n, err = sSep.SpreadClusteredRuntimeJobs(context.Background(), "native_session_renewal", 15*time.Minute, 3, 10*time.Minute)
		if err != nil || n != 6 {
			t.Fatalf("disjoint clusters spread n=%d err=%v", n, err)
		}
		for _, id := range []string{"a1", "a2", "a3"} {
			if at := byID[id]; at.Before(now.Add(10*time.Minute)) || at.After(c1) {
				t.Fatalf("cluster 1 job %s at +%v outside [10m, 60m]", id, at.Sub(now))
			}
		}
		for _, id := range []string{"b1", "b2", "b3"} {
			if at := byID[id]; at.Before(c2.Add(-30*time.Minute)) || at.After(c2) {
				t.Fatalf("cluster 2 job %s pulled abnormally early to +%v (merged with cluster 1?)", id, at.Sub(now))
			}
		}
	})
}

func TestMigrateSchemaRevisionsSkipsAppliedHistoricalSteps(t *testing.T) {
	now := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	expected := ExpectedUnifiedSchemaRevision()
	appliedRows := make([][]driver.Value, 0, expected-1)
	for i := 0; i < expected-1; i++ {
		info := revisionInfo(i)
		appliedRows = append(appliedRows, []driver.Value{int64(info.Revision), info.Slug, info.Checksum})
	}
	var executed []string
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT revision, slug, checksum FROM schema_migration_revisions"):
				return &stubRows{cols: []string{"revision", "slug", "checksum"}, data: appliedRows}, nil
			case strings.Contains(q, "FROM information_schema.tables"),
				strings.Contains(q, "FROM information_schema.columns"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, q)
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.migrateSchemaRevisions(context.Background(), tx); err != nil {
		t.Fatalf("migrateSchemaRevisions: %v", err)
	}
	for _, stmt := range executed {
		if strings.Contains(stmt, "pool_clients") || strings.Contains(stmt, "pool_leases") {
			t.Fatalf("historical migration DDL must be skipped on Rev 42->43 upgrade, got: %s", stmt)
		}
	}
}

func TestDeviceRegistrationCooldownWakeAndImmediateRevive(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	leaseCols := strings.Split(accountLeaseColumns, ", ")
	jobCols := strings.Split(accountJobColumns, ",")

	// Verify runtimeDueJobsSQL includes cooled-down failed device_registration rows.
	if !strings.Contains(runtimeDueJobsSQL, "j.status='failed' AND j.job_type='device_registration'") {
		t.Fatalf("runtimeDueJobsSQL must wake cooled-down failed device_registration jobs: %s", runtimeDueJobsSQL)
	}

	var sawReviveSQL bool
	var reviveNextMs int64
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM account_jobs"):
				return &stubRows{cols: jobCols, data: [][]driver.Value{{
					"job-reg-1", int64(7), "device_registration", "pending",
					"runtime:7:device_registration", int64(20), "egress-1",
					int64(3), "", nil, int64(0), int64(8),
					"{}", "{}", "", "",
					now.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
				}}}, nil
			case strings.Contains(q, "FROM accounts"):
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
			case strings.Contains(q, "FROM account_runtime_leases"):
				return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w1", int64(3), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "job_type='device_registration'") && strings.Contains(q, "status='failed'") {
				sawReviveSQL = true
				reviveNextMs = args[0].Value.(int64)
				if strings.Contains(q, "attempts>=max_attempts") {
					t.Fatalf("device_registration revive must also wake terminal failures with attempts < max_attempts: %s", q)
				}
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w1", OwnerEpoch: 3, LeaseUntil: now.Add(time.Hour)}
	claimed, err := s.ClaimAccountJob(context.Background(), lease, "w1", 2*time.Minute)
	if err != nil {
		t.Fatalf("ClaimAccountJob: %v", err)
	}
	if !sawReviveSQL || reviveNextMs != now.UnixMilli() {
		t.Fatalf("expected immediate device_registration cooldown revive at %d, got saw=%v next=%d", now.UnixMilli(), sawReviveSQL, reviveNextMs)
	}
	if claimed.JobType != "device_registration" {
		t.Fatalf("claimed job = %+v, want device_registration", claimed)
	}
}

func TestSeedRuntimeJobProtectsSpreadRenewalAndDeviceRegistrationCooldown(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	jobCols := strings.Split(accountJobColumns, ",")
	leaseCols := strings.Split(accountLeaseColumns, ", ")

	t.Run("spread_native_renewal_not_pulled_back_for_non_urgent_reseed", func(t *testing.T) {
		existingNext := now.Add(6 * time.Hour)
		var metaNextMs int64
		var touchedResultJSON bool
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w2", int64(4), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{cols: jobCols, data: [][]driver.Value{{
						"job-spread", int64(7), "native_session_renewal", "pending",
						"runtime:7:native_session_renewal", int64(40), "egress-1",
						int64(3), "", nil, int64(0), int64(8),
						"{}", RuntimeJobNativeRenewalSpreadResult, "", "",
						existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "SET priority=") {
					metaNextMs = args[4].Value.(int64)
					if strings.Contains(q, "result_json=") {
						touchedResultJSON = true
					}
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w2", OwnerEpoch: 4, LeaseUntil: now.Add(time.Hour)}
		_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
			AccountID: 7, JobType: "native_session_renewal", DedupeKey: "runtime:7:native_session_renewal",
			Priority: 40, EgressGroup: "egress-1", OwnerEpoch: 4, MaxAttempts: 8,
			NextRunAt: now.Add(5 * time.Hour),
		})
		if err != nil {
			t.Fatalf("SeedRuntimeJob: %v", err)
		}
		if metaNextMs != existingNext.UnixMilli() {
			t.Fatalf("spread job next_run_at pulled back for non-urgent seed: got %d want %d", metaNextMs, existingNext.UnixMilli())
		}
		if touchedResultJSON {
			t.Fatalf("meta update must preserve spread result_json")
		}
	})

	t.Run("spread_native_renewal_can_advance_for_urgent_expiring_token", func(t *testing.T) {
		existingNext := now.Add(6 * time.Hour)
		urgentNext := now.Add(20 * time.Minute)
		var updatedNextMs int64
		var updatedResultJSON string
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w1", int64(3), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{cols: jobCols, data: [][]driver.Value{{
						"job-spread", int64(7), "native_session_renewal", "pending",
						"runtime:7:native_session_renewal", int64(40), "egress-1",
						int64(3), "", nil, int64(0), int64(8),
						"{}", RuntimeJobNativeRenewalSpreadResult, "", "",
						existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "LEAST(next_run_at") {
					updatedNextMs = args[0].Value.(int64)
					if strings.Contains(q, "result_json='{}'") {
						updatedResultJSON = "{}"
					}
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w1", OwnerEpoch: 3, LeaseUntil: now.Add(time.Hour)}
		_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
			AccountID: 7, JobType: "native_session_renewal", DedupeKey: "runtime:7:native_session_renewal",
			Priority: 40, EgressGroup: "egress-1", OwnerEpoch: 3, MaxAttempts: 8,
			NextRunAt: urgentNext,
		})
		if err != nil {
			t.Fatalf("SeedRuntimeJob: %v", err)
		}
		if updatedNextMs != urgentNext.UnixMilli() || updatedResultJSON != "{}" {
			t.Fatalf("urgent (<45m) token must advance spread schedule and reset marker, got next=%d res=%q", updatedNextMs, updatedResultJSON)
		}
	})

	t.Run("non_urgent_native_renewal_not_pulled_back", func(t *testing.T) {
		existingNext := now.Add(6 * time.Hour)
		var renewalUpdateCount int
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w1", int64(3), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{cols: jobCols, data: [][]driver.Value{{
						"job-1", int64(7), "native_session_renewal", "pending",
						"runtime:7:native_session_renewal", int64(40), "egress-1",
						int64(3), "", nil, int64(0), int64(8),
						"{}", "{}", "", "",
						existingNext.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "LEAST(next_run_at") {
					renewalUpdateCount++
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w1", OwnerEpoch: 3, LeaseUntil: now.Add(time.Hour)}
		_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
			AccountID: 7, JobType: "native_session_renewal", DedupeKey: "runtime:7:native_session_renewal",
			Priority: 40, EgressGroup: "egress-1", OwnerEpoch: 3, MaxAttempts: 8,
			NextRunAt: now.Add(2 * time.Hour),
		})
		if err != nil {
			t.Fatalf("SeedRuntimeJob: %v", err)
		}
		if renewalUpdateCount != 0 {
			t.Fatalf("non-urgent (>=45m) seed must not pull back next_run_at, got %d updates", renewalUpdateCount)
		}
	})

	t.Run("device_registration_failed_cooldown_never_resurrected_before_expiry", func(t *testing.T) {
		cooldownUntil := now.Add(6 * time.Hour)
		var sawMetaOnlyUpdate bool
		var sawResurrect bool
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w2", int64(4), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{cols: jobCols, data: [][]driver.Value{{
						"job-reg", int64(7), "device_registration", "failed",
						"runtime:7:device_registration", int64(50), "egress-old",
						int64(3), "", nil, int64(3), int64(8),
						"{}", "{}", "DEVICE_REG_FAILED", "cooldown",
						cooldownUntil.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "SET owner_epoch=") && !strings.Contains(q, "status='pending'") {
					sawMetaOnlyUpdate = true
				}
				if strings.Contains(q, "SET status='pending'") {
					sawResurrect = true
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w2", OwnerEpoch: 4, LeaseUntil: now.Add(time.Hour)}
		_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
			AccountID: 7, JobType: "device_registration", DedupeKey: "runtime:7:device_registration",
			Priority: 60, EgressGroup: "egress-new", OwnerEpoch: 4, MaxAttempts: 8,
			NextRunAt: now.Add(time.Minute),
		})
		if err != nil {
			t.Fatalf("SeedRuntimeJob: %v", err)
		}
		if sawResurrect || !sawMetaOnlyUpdate {
			t.Fatalf("expected meta-only update without resurrection, sawMetaOnlyUpdate=%v sawResurrect=%v", sawMetaOnlyUpdate, sawResurrect)
		}
	})

	t.Run("device_registration_cooldown_expired_allows_reset", func(t *testing.T) {
		expiredAt := now.Add(-time.Minute)
		var sawReset bool
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w2", int64(4), now.Add(time.Hour).UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{cols: jobCols, data: [][]driver.Value{{
						"job-reg", int64(7), "device_registration", "failed",
						"runtime:7:device_registration", int64(50), "egress-1",
						int64(4), "", nil, int64(3), int64(8),
						"{}", "{}", "DEVICE_REG_FAILED", "cooldown",
						expiredAt.UnixMilli(), now.UnixMilli(), now.UnixMilli(),
					}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "SET status='pending'") {
					sawReset = true
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w2", OwnerEpoch: 4, LeaseUntil: now.Add(time.Hour)}
		_, err := s.SeedRuntimeJob(context.Background(), lease, AccountJob{
			AccountID: 7, JobType: "device_registration", DedupeKey: "runtime:7:device_registration",
			Priority: 50, EgressGroup: "egress-1", OwnerEpoch: 4, MaxAttempts: 8,
			NextRunAt: now.Add(time.Minute),
		})
		if err != nil {
			t.Fatalf("SeedRuntimeJob: %v", err)
		}
		if !sawReset {
			t.Fatalf("expected expired cooldown device_registration to reset to pending")
		}
	})
}

func TestClaimAccountJobRecoveryExcludesUnexpiredFailedCooldownAndFailRuntimeJobCooldown(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	leaseCols := strings.Split(accountLeaseColumns, ", ")
	lease := AccountRuntimeLease{AccountID: 7, OwnerID: "w1", OwnerEpoch: 3, LeaseUntil: now.Add(time.Minute)}

	t.Run("claim_recovery_excludes_unexpired_failed_cooldown", func(t *testing.T) {
		var recoveryQuery string
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{}, nil
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w1", int64(3), lease.LeaseUntil.UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "SET status='pending',attempts=0") {
					recoveryQuery = q
				}
				return driver.RowsAffected(0), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		_, err := s.ClaimAccountJob(context.Background(), lease, "w1", 3*time.Minute)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
		if !strings.Contains(recoveryQuery, "(status='failed' AND next_run_at<=") {
			t.Fatalf("recovery query must exclude unexpired failed cooldown rows: %s", recoveryQuery)
		}
	})

	t.Run("fail_runtime_job_cooldown_updates_under_lease_fence", func(t *testing.T) {
		nextRun := now.Add(6 * time.Hour)
		var capturedQuery string
		var capturedArgs []driver.NamedValue
		var affected int64 = 1
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM account_jobs"):
					return &stubRows{}, nil
				case strings.Contains(q, "FROM accounts"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "FROM account_runtime_leases"):
					return &stubRows{cols: leaseCols, data: [][]driver.Value{{int64(7), "w1", int64(3), lease.LeaseUntil.UnixMilli(), false, nil, now.UnixMilli(), now.UnixMilli()}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				capturedQuery = q
				capturedArgs = append([]driver.NamedValue(nil), args...)
				return driver.RowsAffected(affected), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.db.Close()

		job := AccountJob{
			ID:         "job-reg-1",
			AccountID:  7,
			OwnerEpoch: 3,
			LockOwner:  "w1",
			LockUntil:  now.Add(3 * time.Minute),
			Attempts:   2,
		}
		if err := s.FailRuntimeJobCooldown(context.Background(), lease, job, nextRun, "DEVICE_REG_FAILED", "blocked"); err != nil {
			t.Fatalf("FailRuntimeJobCooldown: %v", err)
		}
		for _, needle := range []string{"status='failed'", "locked_by=''", "locked_until=NULL", "next_run_at=$1", "WHERE id=$5 AND account_id=$6 AND owner_epoch=$7 AND status='running'"} {
			if !strings.Contains(capturedQuery, needle) {
				t.Fatalf("missing %q in query: %s", needle, capturedQuery)
			}
		}
		if capturedArgs[0].Value != nextRun.UnixMilli() || capturedArgs[1].Value != "DEVICE_REG_FAILED" || capturedArgs[2].Value != "blocked" {
			t.Fatalf("unexpected args: %+v", capturedArgs)
		}

		affected = 0
		if err := s.FailRuntimeJobCooldown(context.Background(), lease, job, nextRun, "DEVICE_REG_FAILED", "blocked"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound on 0 affected rows, got %v", err)
		}
		if err := s.FailRuntimeJobCooldown(context.Background(), lease, AccountJob{ID: "job-reg-1", AccountID: 7, OwnerEpoch: 99}, nextRun, "ERR", "msg"); !errors.Is(err, ErrAccountLeaseLost) {
			t.Fatalf("expected ErrAccountLeaseLost on epoch mismatch, got %v", err)
		}
		if err := s.FailRuntimeJobCooldown(context.Background(), lease, job, time.Time{}, "ERR", "msg"); !errors.Is(err, ErrDeviceFirstInput) {
			t.Fatalf("expected ErrDeviceFirstInput on zero nextRunAt, got %v", err)
		}
	})
}

func TestDeleteAccountAndOrphanEgressBreakerStates(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	var lastQuery string
	var lastArgs []driver.NamedValue
	var execCalls int
	conn := &stubConn{
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			execCalls++
			lastQuery = q
			lastArgs = append([]driver.NamedValue(nil), args...)
			return driver.RowsAffected(2), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	if n, err := s.DeleteAccountEgressBreakerStates(context.Background(), 0); err != nil || n != 0 || execCalls != 0 {
		t.Fatalf("non-positive accountID should be no-op: n=%d calls=%d err=%v", n, execCalls, err)
	}
	n, err := s.DeleteAccountEgressBreakerStates(context.Background(), 8)
	if err != nil || n != 2 {
		t.Fatalf("DeleteAccountEgressBreakerStates: n=%d err=%v", n, err)
	}
	if !strings.Contains(lastQuery, "RIGHT(egress_key, LENGTH($1)) = $2") || len(lastArgs) != 2 || lastArgs[0].Value != "|acct:8" || lastArgs[1].Value != "|acct:8" {
		t.Fatalf("unexpected account delete query=%q args=%+v", lastQuery, lastArgs)
	}

	n, err = s.DeleteOrphanAccountEgressBreakerStates(context.Background(), now, 0)
	if err != nil || n != 2 {
		t.Fatalf("DeleteOrphanAccountEgressBreakerStates: n=%d err=%v", n, err)
	}
	if strings.Contains(strings.ToLower(lastQuery), "split_part") || strings.Contains(strings.ToUpper(lastQuery), "::BIGINT") {
		t.Fatalf("orphan breaker delete must not use split_part/::BIGINT: %s", lastQuery)
	}
	for _, needle := range []string{
		`egress_key ~ '\|acct:[0-9]{1,18}$'`,
		`a.id::text = substring(egress_key FROM '\|acct:([0-9]{1,18})$')`,
		`open_until IS NOT NULL`,
		`tripped_by_risk = FALSE OR updated_at < $2`,
	} {
		if !strings.Contains(lastQuery, needle) {
			t.Fatalf("missing %q in orphan breaker delete SQL: %s", needle, lastQuery)
		}
	}
	if len(lastArgs) != 2 || lastArgs[0].Value != now || lastArgs[1].Value != now.Add(-7*24*time.Hour) {
		t.Fatalf("unexpected orphan delete args: %+v", lastArgs)
	}
}

func TestSaveAppleStoreFrameworkStateIfUnchangedStrictCAS(t *testing.T) {
	now := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)

	t.Run("raw_ciphertext_and_empty_expected_use_single_cas_update", func(t *testing.T) {
		var updateQuery string
		var updateArgs []driver.NamedValue
		var affected int64 = 1
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
				case strings.Contains(q, "SELECT a.email,a.apple_login_id"):
					return &stubRows{
						cols: []string{"email", "apple_login_id", "mailbox_type", "revision"},
						data: [][]driver.Value{{"user@icloud.com", "user@icloud.com", "icloud", int64(1)}},
					}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE apple_store_sessions") {
					updateQuery = q
					updateArgs = append([]driver.NamedValue(nil), args...)
				}
				return driver.RowsAffected(affected), nil
			},
		}
		s := newStubStore(conn, now)
		s.rowCipher = stubStoreFrameworkCipher{prefix: "as2."}
		defer s.db.Close()

		err := s.SaveAppleStoreFrameworkStateIfUnchanged(
			context.Background(), 7, "user@icloud.com", "user@icloud.com",
			"001122334455", "ast2.payload", "as2.old-state", `{"balance":"$10"}`, 1,
		)
		if err != nil {
			t.Fatalf("SaveAppleStoreFrameworkStateIfUnchanged failed: %v", err)
		}
		if !strings.Contains(updateQuery, "COALESCE(store_framework_state_enc, '') = $6") {
			t.Fatalf("missing framework state CAS predicate: %s", updateQuery)
		}
		if strings.Contains(updateQuery, "updated_at") {
			t.Fatalf("must not touch updated_at: %s", updateQuery)
		}
		if updateArgs[0].Value != `as2.{"balance":"$10"}` || updateArgs[5].Value != "as2.old-state" {
			t.Fatalf("unexpected update args: %+v", updateArgs)
		}

		affected = 0
		err = s.SaveAppleStoreFrameworkStateIfUnchanged(
			context.Background(), 7, "user@icloud.com", "user@icloud.com",
			"001122334455", "ast2.payload", "as2.stale", `{"balance":"$20"}`, 1,
		)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound on CAS miss, got %v", err)
		}
	})

	t.Run("plaintext_expected_verifies_under_for_update_then_cas_updates_ciphertext", func(t *testing.T) {
		storedEnc := `as2.{"balance":"$5"}`
		var updateCount int
		var lastExpectedArg any
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
				case strings.Contains(q, "SELECT a.email,a.apple_login_id"):
					return &stubRows{
						cols: []string{"email", "apple_login_id", "mailbox_type", "revision"},
						data: [][]driver.Value{{"user@icloud.com", "user@icloud.com", "icloud", int64(1)}},
					}, nil
				case strings.Contains(q, "FROM apple_store_sessions"):
					return &stubRows{cols: []string{"enc"}, data: [][]driver.Value{{storedEnc}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE apple_store_sessions") {
					updateCount++
					lastExpectedArg = args[5].Value
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		s.rowCipher = stubStoreFrameworkCipher{prefix: "as2."}
		defer s.db.Close()

		// Mismatched plaintext fails before issuing UPDATE.
		err := s.SaveAppleStoreFrameworkStateIfUnchanged(
			context.Background(), 7, "user@icloud.com", "user@icloud.com",
			"001122334455", "ast2.payload", `{"balance":"$0"}`, `{"balance":"$15"}`, 1,
		)
		if !errors.Is(err, ErrNotFound) || updateCount != 0 {
			t.Fatalf("expected ErrNotFound without update on plaintext mismatch, got err=%v updates=%d", err, updateCount)
		}

		// Matching plaintext issues exact ciphertext CAS UPDATE.
		err = s.SaveAppleStoreFrameworkStateIfUnchanged(
			context.Background(), 7, "user@icloud.com", "user@icloud.com",
			"001122334455", "ast2.payload", `{"balance":"$5"}`, `{"balance":"$15"}`, 1,
		)
		if err != nil {
			t.Fatalf("expected plaintext CAS match to succeed, got %v", err)
		}
		if updateCount != 1 || lastExpectedArg != storedEnc {
			t.Fatalf("expected 1 ciphertext-fenced CAS update with %q, got count=%d arg=%v", storedEnc, updateCount, lastExpectedArg)
		}
	})
}
