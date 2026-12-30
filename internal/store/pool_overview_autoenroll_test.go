package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestSetPoolAccountAndEnrollResetsWatermarkAndEnrollsEligible(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var upsertSQL, enrollSQL string
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT updated_at FROM accounts") {
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
			}
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(q, "INSERT INTO pool_accounts"):
				upsertSQL = q
				return driver.RowsAffected(1), nil
			case strings.Contains(q, "INSERT INTO pool_members"):
				enrollSQL = q
				return driver.RowsAffected(17), nil
			default:
				return driver.RowsAffected(1), nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	enrolled, err := s.SetPoolAccountAndEnroll(context.Background(), 37, true, 100, true)
	if err != nil {
		t.Fatalf("SetPoolAccountAndEnroll failed: %v", err)
	}
	if enrolled != 17 {
		t.Fatalf("enrolled = %d, want 17", enrolled)
	}
	if !strings.Contains(upsertSQL, "WHEN excluded.auto_enroll=TRUE THEN 0") {
		t.Fatalf("expected enroll_after reset to 0 on auto_enroll=TRUE, got: %s", upsertSQL)
	}
	if !strings.Contains(enrollSQL, "al.auto_enroll_eligible=TRUE") || !strings.Contains(enrollSQL, "pool_consumed_addresses") || !strings.Contains(enrollSQL, "pool_project_aliases") {
		t.Fatalf("expected safe candidate filter in enroll SQL, got: %s", enrollSQL)
	}

	enrollSQL = ""
	enrolled, err = s.SetPoolAccountAndEnroll(context.Background(), 37, true, 100, false)
	if err != nil {
		t.Fatalf("SetPoolAccountAndEnroll(enrollExisting=false) failed: %v", err)
	}
	if enrolled != 0 || enrollSQL != "" {
		t.Fatalf("expected no immediate enroll when enrollExisting=false, got enrolled=%d sql=%q", enrolled, enrollSQL)
	}
}

func TestEnsurePoolAccountAutoEnrollRespectsExplicitOptOut(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name           string
		insertAffected int64
		wantEnabled    bool
		wantEnrolled   int
		wantEnrollCall bool
	}{
		{name: "new_config_enables_and_enrolls", insertAffected: 1, wantEnabled: true, wantEnrolled: 9, wantEnrollCall: true},
		{name: "existing_opt_out_preserved", insertAffected: 0, wantEnabled: false, wantEnrolled: 0, wantEnrollCall: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			enrollCalled := false
			conn := &stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
					case strings.Contains(q, "COALESCE(ms.mailbox_type"):
						return &stubRows{cols: []string{"mailbox_type"}, data: [][]driver.Value{{"icloud"}}}, nil
					default:
						t.Fatalf("unexpected query: %s", q)
						return nil, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					switch {
					case strings.Contains(q, "INSERT INTO pool_accounts"):
						if !strings.Contains(q, "ON CONFLICT(account_id) DO NOTHING") {
							t.Fatalf("expected DO NOTHING conflict guard, got: %s", q)
						}
						return driver.RowsAffected(tc.insertAffected), nil
					case strings.Contains(q, "INSERT INTO pool_members"):
						enrollCalled = true
						return driver.RowsAffected(9), nil
					default:
						return driver.RowsAffected(1), nil
					}
				},
			}
			s := newStubStore(conn, now)
			defer s.db.Close()

			enabled, enrolled, err := s.EnsurePoolAccountAutoEnroll(context.Background(), 39)
			if err != nil {
				t.Fatalf("EnsurePoolAccountAutoEnroll failed: %v", err)
			}
			if enabled != tc.wantEnabled || enrolled != tc.wantEnrolled || enrollCalled != tc.wantEnrollCall {
				t.Fatalf("got enabled=%v enrolled=%d enrollCalled=%v, want %v %d %v",
					enabled, enrolled, enrollCalled, tc.wantEnabled, tc.wantEnrolled, tc.wantEnrollCall)
			}
		})
	}
}

func TestEnableAllPoolAccountsAutoEnrollEnablesAndEnrolls(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	accountCalls := 0
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM accounts a") && strings.Contains(q, "FOR UPDATE OF a") {
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(24)}, {int64(37)}, {int64(39)}}}, nil
			}
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(q, "INSERT INTO pool_accounts"):
				accountCalls++
				if accountCalls == 1 {
					return driver.RowsAffected(0), nil // already auto_enroll=true
				}
				return driver.RowsAffected(1), nil
			case strings.Contains(q, "INSERT INTO pool_members"):
				return driver.RowsAffected(5), nil
			default:
				return driver.RowsAffected(1), nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	updated, enrolled, err := s.EnableAllPoolAccountsAutoEnroll(context.Background())
	if err != nil {
		t.Fatalf("EnableAllPoolAccountsAutoEnroll failed: %v", err)
	}
	if updated != 2 || enrolled != 15 {
		t.Fatalf("got updated=%d enrolled=%d, want updated=2 enrolled=15", updated, enrolled)
	}
}

func TestListPoolAccountsReturnsDistributionAndUnenrolled(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "unenrolled_eligible_cnt") || !strings.Contains(q, "suspended_cnt") || !strings.Contains(q, "APPLE_ALIAS_CONFIRMATION_PENDING") || !strings.Contains(q, "pool_leases") {
				t.Fatalf("expected updated PoolAccounts aggregation SQL, got: %s", q)
			}
			return &stubRows{
				cols: []string{"id", "email", "enabled", "auto_enroll", "target", "available", "used", "leased", "paused", "suspended", "in_pool", "total_aliases", "unenrolled"},
				data: [][]driver.Value{
					{int64(37), "u37@example.com", true, false, int64(0), int64(500), int64(200), int64(1), int64(2), int64(12), int64(703), int64(750), int64(47)},
				},
			}, nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	rows, err := s.ListPoolAccounts(context.Background())
	if err != nil {
		t.Fatalf("ListPoolAccounts failed: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1", len(rows))
	}
	got := rows[0]
	if !got.Enabled || got.AutoEnroll || got.Available != 500 || got.Used != 200 || got.Leased != 1 || got.Paused != 2 || got.Suspended != 12 || got.InPoolTotal != 703 || got.TotalAliases != 750 || got.UnenrolledEligible != 47 {
		t.Fatalf("unexpected PoolAccount: %+v", got)
	}
}

func TestGetPoolProjectOverviewsCalculatesAvailabilityLimitsAndActivity(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	lastClaim := now.Add(-4 * time.Hour)
	expiredAt := now.Add(-1 * time.Hour)
	clientCols := []string{
		"id", "project", "mode", "enabled", "sender_filter", "subject_filter",
		"expires_at", "request_rate", "daily_claim_limit", "active_lease_limit", "daily_delivery_limit",
		"webhook_enabled", "webhook_url", "webhook_secret_ciphertext", "created_at",
	}

	makeStore := func(poolAvail int64) *Store {
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM pool_members m") && strings.Contains(q, "m.state = 'available'"):
					return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{poolAvail}}}, nil
				case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "al.pool_track IN ('unclaimed', 'shared')"):
					return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{poolAvail}}}, nil
				case strings.Contains(q, "FROM pool_clients WHERE deleted_at=0"):
					return &stubRows{
						cols: clientCols,
						data: [][]driver.Value{
							{"cli_chat", "chatgpt", "exclusive", true, "", "", int64(0), int64(0), int64(0), int64(0), int64(0), true, "https://hook.example/chat", "enc", now.Add(-72 * time.Hour).UnixNano()},
							{"cli_daily", "daily-capped", "exclusive", true, "", "", int64(0), int64(0), int64(20), int64(0), int64(0), false, "", "", now.Add(-48 * time.Hour).UnixNano()},
							{"cli_active", "active-capped", "exclusive", true, "", "", int64(0), int64(0), int64(0), int64(50), int64(0), false, "", "", now.Add(-36 * time.Hour).UnixNano()},
							{"cli_off", "disabled-proj", "exclusive", false, "", "", int64(0), int64(0), int64(0), int64(0), int64(0), false, "", "", now.Add(-24 * time.Hour).UnixNano()},
							{"cli_exp", "expired-proj", "exclusive", true, "", "", expiredAt.UnixNano(), int64(0), int64(0), int64(0), int64(0), false, "", "", now.Add(-12 * time.Hour).UnixNano()},
						},
					}, nil
				case strings.Contains(q, "WHERE l.lease_mode = 'shared'") && strings.Contains(q, "COUNT(DISTINCT l.alias_id)"):
					if strings.Contains(q, "AND l.state = 'used'") {
						return &stubRows{
							cols: []string{"client_id", "cnt"},
							data: [][]driver.Value{{"cli_chat", int64(12)}},
						}, nil
					}
					return &stubRows{
						cols: []string{"client_id", "cnt"},
						data: [][]driver.Value{},
					}, nil
				case strings.Contains(q, "FROM pool_leases l"):
					return &stubRows{
						cols: []string{"client_id", "used_active", "used_suspended", "leasing", "quota_occ", "total_used", "total_claims", "claims_today", "claims_24h", "claims_win", "last_ts"},
						data: [][]driver.Value{
							{"cli_chat", int64(2793), int64(463), int64(2), int64(3258), int64(10052), int64(10052), int64(4), int64(14), int64(14), lastClaim.UnixNano()},
							{"cli_daily", int64(10), int64(0), int64(0), int64(10), int64(10), int64(15), int64(15), int64(15), int64(15), lastClaim.UnixNano()},
							{"cli_active", int64(48), int64(0), int64(2), int64(50), int64(48), int64(50), int64(1), int64(1), int64(1), lastClaim.UnixNano()},
						},
					}, nil
				case strings.Contains(q, "FROM pool_client_daily_stats"):
					return &stubRows{
						cols: []string{"client_id", "today", "win", "wh_ok", "wh_fail"},
						data: [][]driver.Value{{"cli_chat", int64(6), int64(16), int64(3), int64(1)}},
					}, nil
				case strings.Contains(q, "FROM pool_webhook_deliveries"):
					return &stubRows{
						cols: []string{"client_id", "delivered", "failed"},
						data: [][]driver.Value{{"cli_chat", int64(5), int64(0)}},
					}, nil
				default:
					t.Fatalf("unexpected query: %s", q)
					return nil, nil
				}
			},
		}
		return newStubStore(conn, now)
	}

	s := makeStore(6955)
	defer s.db.Close()
	avail, projects, err := s.GetPoolProjectOverviews(context.Background(), "", 7)
	if err != nil {
		t.Fatalf("GetPoolProjectOverviews failed: %v", err)
	}
	if avail != 6955 || len(projects) != 5 {
		t.Fatalf("got avail=%d len=%d, want 6955 and 5", avail, len(projects))
	}

	byID := make(map[string]PoolProjectOverview, len(projects))
	for _, p := range projects {
		byID[p.ClientID] = p
	}
	chat := byID["cli_chat"]
	if chat.ClaimableNow != 6955 || chat.ClaimableLimitReason != "" {
		t.Fatalf("chatgpt claimable mismatch: %+v", chat)
	}
	if chat.UsedActive != 2793 || chat.UsedSuspended != 463 || chat.LeasingNow != 2 || chat.SharedAliases != 12 || chat.TotalUsedAllTime != 10052 {
		t.Fatalf("chatgpt occupancy mismatch: %+v", chat)
	}
	if chat.ClaimsToday != 6 || chat.Claims24h != 14 || chat.ClaimsInWindow != 16 || chat.WebhookDeliveredInWindow != 5 || chat.WebhookFailedInWindow != 1 {
		t.Fatalf("chatgpt activity/webhook max-merge mismatch: %+v", chat)
	}
	if chat.LastClaimAt == nil || !chat.LastClaimAt.Equal(lastClaim) {
		t.Fatalf("chatgpt last_claim_at = %v, want %v", chat.LastClaimAt, lastClaim)
	}

	daily := byID["cli_daily"]
	if daily.ClaimableNow != 5 || daily.ClaimableLimitReason != "daily_limit" {
		t.Fatalf("daily-capped mismatch: %+v", daily)
	}
	active := byID["cli_active"]
	if active.ClaimableNow != 0 || active.ClaimableLimitReason != "active_limit" {
		t.Fatalf("active-capped mismatch: %+v", active)
	}
	off := byID["cli_off"]
	if off.ClaimableNow != 0 || off.ClaimableLimitReason != "disabled" {
		t.Fatalf("disabled-proj mismatch: %+v", off)
	}
	exp := byID["cli_exp"]
	if !exp.Expired || exp.ClaimableNow != 0 || exp.ClaimableLimitReason != "expired" {
		t.Fatalf("expired-proj mismatch: %+v", exp)
	}

	// Empty pool should flag pool_empty for enabled, non-expired projects.
	sEmpty := makeStore(0)
	defer sEmpty.db.Close()
	availZero, projectsZero, err := sEmpty.GetPoolProjectOverviews(context.Background(), "", 7)
	if err != nil {
		t.Fatalf("GetPoolProjectOverviews(empty) failed: %v", err)
	}
	if availZero != 0 || projectsZero[0].ClaimableNow != 0 || projectsZero[0].ClaimableLimitReason != "pool_empty" {
		t.Fatalf("empty pool overview mismatch: avail=%d first=%+v", availZero, projectsZero[0])
	}
}
