package store

import (
	"context"
	"database/sql/driver"
	"fmt"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestMatchIntentSenderAddressHME(t *testing.T) {
	hmeAddr := domain.MailAddress{
		Email: "noreply_at_tm_openai_com_d694x2h5t0bar0_94f83078@icloud.com",
	}
	for _, domains := range [][]string{{"openai.com"}, {"tm.openai.com"}, {"openai.com", "tm.openai.com"}} {
		got, ok := matchIntentSenderAddress([]domain.MailAddress{hmeAddr}, domains)
		if !ok || got != "noreply@tm.openai.com" {
			t.Fatalf("domains=%v: got (%q, %v), want (%q, true)", domains, got, ok, "noreply@tm.openai.com")
		}
	}
	if got, ok := matchIntentSenderAddress([]domain.MailAddress{hmeAddr}, []string{"anthropic.com"}); ok || got != "" {
		t.Fatalf("non-matching domain: got (%q, %v), want (\"\", false)", got, ok)
	}
	withDisplay := domain.MailAddress{
		Email:        "alias_wrapper@icloud.com",
		DisplayEmail: "verify@accounts.google.com",
	}
	if got, ok := matchIntentSenderAddress([]domain.MailAddress{withDisplay}, []string{"google.com"}); !ok || got != "verify@accounts.google.com" {
		t.Fatalf("explicit DisplayEmail: got (%q, %v), want (%q, true)", got, ok, "verify@accounts.google.com")
	}
	plain := domain.MailAddress{Email: "NoReply@Github.com"}
	if got, ok := matchIntentSenderAddress([]domain.MailAddress{plain}, nil); !ok || got != "noreply@github.com" {
		t.Fatalf("empty domains: got (%q, %v), want (%q, true)", got, ok, "noreply@github.com")
	}
}

func TestMatchKnownIntentServiceByProject(t *testing.T) {
	cases := map[string]string{
		"chatgpt":         "chatgpt",
		"OpenAI-Prod":     "chatgpt",
		"claude-worker":   "claude",
		"anthropic":       "claude",
		"github-sync":     "github",
		"Google":          "google",
		"apple-id":        "apple",
		"discord-reg":     "discord",
		"telegram":        "telegram",
		"x":               "x",
		"x-app":           "x",
		"twitter-scraper": "x",
		"stripe":          "stripe",
		"vercel":          "vercel",
		"cursor":          "cursor",
		"notion":          "notion",
		"sandbox":         "",
		"proxy-pool":      "",
		"next-web":        "",
	}
	for project, want := range cases {
		if got := matchKnownIntentServiceByProject(project); got != want {
			t.Fatalf("matchKnownIntentServiceByProject(%q) = %q, want %q", project, got, want)
		}
	}
}

func TestMatchIntentServiceBySenders(t *testing.T) {
	if got := matchIntentServiceBySenders([]domain.MailAddress{{Email: "noreply_at_tm_openai_com_d694x2h5t0bar0_94f83078@icloud.com"}}); got != "chatgpt" {
		t.Fatalf("got %q, want chatgpt", got)
	}
	if got := matchIntentServiceBySenders([]domain.MailAddress{{Email: "hello@unknown-domain.example"}}); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
}

func TestFormatSLAAccountDurationBasis(t *testing.T) {
	zh, en := formatSLAAccountDurationBasis("24h", true, 3, 13, 13, 16, 0)
	if !strings.Contains(zh, "13 个启用主号") || !strings.Contains(zh, "已排除 16 个已停用主号") {
		t.Fatalf("unexpected zh basis: %s", zh)
	}
	if !strings.Contains(en, "13 enabled accounts") || !strings.Contains(en, "16 disabled excluded") {
		t.Fatalf("unexpected en basis: %s", en)
	}
	zhNoDis, enNoDis := formatSLAAccountDurationBasis("7d", false, 0, 10, 10, 0, 0)
	if strings.Contains(zhNoDis, "已排除") || strings.Contains(enNoDis, "excluded") {
		t.Fatalf("unexpected excluded note when disabledCount=0: zh=%q en=%q", zhNoDis, enNoDis)
	}
}

func TestPoolMemberStatusLabelsClaimed(t *testing.T) {
	zh, en := PoolMemberStatusLabels("used", true, true, false)
	if zh != "已领用" || en != "Claimed" {
		t.Fatalf("got (%q, %q), want (已领用, Claimed)", zh, en)
	}
}

func TestListPoolMembersBreakdown(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_suspended_members") && strings.Contains(q, "SELECT"):
				return &stubRows{
					cols: []string{"total", "members", "suspended", "unpooled_eligible"},
					data: [][]driver.Value{{int64(10215), int64(9748), int64(466), int64(0)}},
				}, nil
			case strings.Contains(q, "SELECT COUNT(*) FROM pool_members"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{cols: []string{"id", "acc", "addr", "grp", "state", "en", "aen", "assign", "at"}}, nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	page, err := s.ListPoolMembers(context.Background(), "", "", 20, 0)
	if err != nil {
		t.Fatalf("ListPoolMembers failed: %v", err)
	}
	if page.ExcludedInactiveCount != 467 || page.SuspendedCount != 466 || page.UnpooledEligibleCount != 0 || page.DisabledAliasCount != 1 {
		t.Fatalf("unexpected breakdown: %+v", page)
	}
}

func TestListPoolLeasesFilteredSQL(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var seenQueries []string
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			seenQueries = append(seenQueries, q)
			switch {
			case strings.Contains(q, "FROM pool_leases WHERE") && strings.Contains(q, "state='retiring'"):
				return &stubRows{cols: []string{"total", "active", "used", "rel", "retiring", "retired", "del"}, data: [][]driver.Value{{int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(q, "SELECT COUNT(*) FROM pool_leases"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "created_at", "expires_at", "updated_at"}}, nil
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	if _, err := s.ListPoolLeasesFiltered(context.Background(), "", "", 20, 0, false, false); err != nil {
		t.Fatalf("ListPoolLeasesFiltered failed: %v", err)
	}
	foundFilter := false
	for _, q := range seenQueries {
		if strings.Contains(q, "l.state IN ('leased','used','retiring')") {
			foundFilter = true
			break
		}
	}
	if !foundFilter {
		t.Fatalf("expected active-state filter when includeReleased=false, queries=%v", seenQueries)
	}

	seenQueries = nil
	if _, err := s.ListPoolLeases(context.Background(), "", "", 20, 0); err != nil {
		t.Fatalf("ListPoolLeases failed: %v", err)
	}
	for _, q := range seenQueries {
		if strings.Contains(q, "l.state IN ('leased','used','retiring')") {
			t.Fatalf("default ListPoolLeases should keep released records, got: %s", q)
		}
	}
}

func TestPoolDashboardStatsIncludesSuspendedAndLeaseExclusion(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_members m"):
				if !strings.Contains(q, "active_lease_aliases AS") || !strings.Contains(q, "ca.alias_id IS NULL") {
					t.Fatalf("expected lease exclusion CTE in available count SQL: %s", q)
				}
				return &stubRows{cols: []string{"t", "a", "l", "u", "p"}, data: [][]driver.Value{{int64(100), int64(60), int64(2), int64(20), int64(3)}}}, nil
			case strings.Contains(q, "FROM pool_suspended_members"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(15)}}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE lease_mode='shared'"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(4)}}}, nil
			case strings.Contains(q, "FROM pool_clients"):
				return &stubRows{cols: []string{"t", "e"}, data: [][]driver.Value{{int64(5), int64(3)}}}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	stats, err := s.PoolDashboardStats(context.Background())
	if err != nil {
		t.Fatalf("PoolDashboardStats failed: %v", err)
	}
	if stats.Suspended != 15 || stats.Available != 60 || stats.ExcludedOrUnpooled != 15 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestPublicPoolStatusMetricsAndWebhookExclusion(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "WHERE m.state='available'"):
				return &stubRows{cols: []string{"avail"}, data: [][]driver.Value{{int64(100)}}}, nil
			case strings.Contains(q, "FROM pool_members m") && strings.Contains(q, "m.state='used'"):
				return &stubRows{cols: []string{"enrolled", "used", "leased", "paused"}, data: [][]driver.Value{{int64(130), int64(20), int64(3), int64(7)}}}, nil
			case strings.Contains(q, "FROM pool_suspended_members"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(12)}}}, nil
			case strings.Contains(q, "FROM pool_clients") && strings.Contains(q, "webhook_enabled=TRUE"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(2)}}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE created_at>="):
				return &stubRows{cols: []string{"c24", "c7", "c30"}, data: [][]driver.Value{{int64(5), int64(12), int64(40)}}}, nil
			case strings.Contains(q, "FROM pool_client_daily_stats"):
				return &stubRows{cols: []string{"d7", "d30"}, data: [][]driver.Value{{int64(18), int64(55)}}}, nil
			case strings.Contains(q, "FROM alias_messages am"):
				return &stubRows{cols: []string{"m24", "o24"}, data: [][]driver.Value{{int64(30), int64(9)}}}, nil
			case strings.Contains(q, "FROM aliases al JOIN accounts a"):
				return &stubRows{cols: []string{"total"}, data: [][]driver.Value{{int64(150)}}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE") && strings.Contains(q, "state='retiring'"):
				return &stubRows{cols: []string{"total", "active", "used", "rel", "retiring", "retired", "del"}, data: [][]driver.Value{{int64(50), int64(3), int64(20), int64(0), int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(q, "FROM pool_webhook_deliveries"):
				if !strings.Contains(q, "event_type NOT IN ('webhook.test','webhook.ping')") {
					t.Fatalf("expected webhook test/ping exclusion, got: %s", q)
				}
				return &stubRows{cols: []string{"total", "delivered", "failed"}, data: [][]driver.Value{{int64(5), int64(3), int64(1)}}}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	got, err := s.publicPoolStatus(context.Background(), now)
	if err != nil {
		t.Fatalf("publicPoolStatus failed: %v", err)
	}
	if got.InPoolUsed != 20 || got.InPoolClaimed != 23 || got.SuspendedAliases != 12 || got.WebhookEnabledClients != 2 {
		t.Fatalf("unexpected pool counts: %+v", got)
	}
	if got.Claims24h != 5 || got.Claims7d != 18 || got.Claims30d != 55 || got.Messages24h != 30 || got.OTP24h != 9 {
		t.Fatalf("unexpected activity counts: %+v", got)
	}
	if got.WebhookDeliveries24h != 5 || got.WebhookSuccessRate24h != 75 {
		t.Fatalf("unexpected webhook stats: %+v", got)
	}
}

func TestAccountSelfHealSLAExcludesDisabledAccounts(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	created := now.Add(-48 * time.Hour).UnixNano()
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN account_self_heal"):
				return &stubRows{
					cols: []string{"id", "created_at", "enabled", "receive_mode", "receiver_id", "last_synced_at", "state", "ce", "pa", "np", "lp", "err", "upd", "email", "lse"},
					data: [][]driver.Value{
						{int64(1), created, true, domain.ReceiveModeNative, int64(1), now.UnixNano(), "healthy", int64(0), int64(0), int64(0), int64(0), "", created, "en@example.com", ""},
						{int64(2), created, false, domain.ReceiveModeNative, int64(2), now.UnixNano(), "manual_required", int64(5), int64(3), int64(0), int64(0), "AUTH", created, "dis@example.com", ""},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal_transitions"):
				return &stubRows{cols: []string{"id", "acc", "from", "to", "reason", "at", "email"}}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	report, err := s.accountSelfHealSLA(context.Background(), now, func(int64) bool { return true }, map[string]time.Duration{"24h": 24 * time.Hour}, false, true)
	if err != nil {
		t.Fatalf("accountSelfHealSLA failed: %v", err)
	}
	if report.StateCounts["healthy"] != 1 || report.StateCounts["manual_required"] != 0 {
		t.Fatalf("disabled account leaked into StateCounts: %+v", report.StateCounts)
	}
	w := report.Windows["24h"]
	if w.EvaluatedAccounts != 1 || w.AvailabilityPct == nil || *w.AvailabilityPct != 100 {
		t.Fatalf("unexpected 24h SLA window: %+v", w)
	}
	if !strings.Contains(w.SampleBasisZH, "已排除 1 个已停用主号") {
		t.Fatalf("unexpected SampleBasisZH: %q", w.SampleBasisZH)
	}
}

func TestCommercialPoolUsageActiveIntervalsAndLiveOccupied(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_clients WHERE deleted_at=0"):
				return &stubRows{
					cols: []string{"id", "project", "enabled", "rate", "max", "daily", "wh"},
					data: [][]driver.Value{{"cli_1", "openai", true, int64(60), int64(10), int64(100), false}},
				}, nil
			case strings.Contains(q, "FROM pool_client_daily_stats"):
				return &stubRows{
					cols: []string{"id", "cwin", "c7", "wd", "wf", "w7"},
					data: [][]driver.Value{{"cli_1", int64(25), int64(10), int64(0), int64(0), int64(0)}},
				}, nil
			case strings.Contains(q, "WITH intervals AS"):
				if !strings.Contains(q, "live_occupied AS") || !strings.Contains(q, "state IN ('used','retiring','retired') AND created_at>=") {
					t.Fatalf("expected updated intervals and live_occupied CTE, got: %s", q)
				}
				return &stubRows{
					cols: []string{"id", "peak", "calls", "commits", "live"},
					data: [][]driver.Value{{"cli_1", int64(4), int64(3), int64(20), int64(7)}},
				}, nil
			case strings.Contains(q, "FROM archived_messages WHERE content_state='available'"):
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(q, "FROM pool_leases l") && strings.Contains(q, "COUNT(DISTINCT"):
				return &stubRows{cols: []string{"id", "n"}}, nil
			case strings.Contains(q, "client_aliases"):
				return &stubRows{cols: []string{"id", "m", "b"}}, nil
			case strings.Contains(q, "lease_activity"):
				return &stubRows{cols: []string{"id", "a", "t", "tc", "cw", "rw", "c7", "clw", "cl7"}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE lease_mode='shared'"):
				return &stubRows{cols: []string{"id", "n"}}, nil
			case strings.Contains(q, "FROM pool_webhook_deliveries"):
				return &stubRows{cols: []string{"id", "d24", "f24", "d7", "dw", "fw"}}, nil
			case strings.Contains(q, "FROM pool_leases"):
				return &stubRows{cols: []string{"id", "n"}}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	rows, err := s.CommercialPoolUsage(context.Background(), 30, now)
	if err != nil {
		t.Fatalf("CommercialPoolUsage failed: %v", err)
	}
	if len(rows) != 1 || rows[0].PeakAliasOccupancy != 4 || rows[0].ClaimRequestsInWindow != 25 || rows[0].CurrentOccupiedAliases != 7 {
		t.Fatalf("unexpected CommercialPoolUsage: %+v", rows)
	}
}

func TestPoolIntentOverviewAggregatesHybridServices(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_intents GROUP BY service"):
				return &stubRows{
					cols: []string{"service", "req", "ful", "wait", "exp", "can", "avg"},
					data: [][]driver.Value{{"chatgpt", int64(4), int64(3), int64(1), int64(0), int64(0), float64(1200)}},
				}, nil
			case strings.Contains(q, "WHERE m.state='available'"):
				return &stubRows{cols: []string{"avail"}, data: [][]driver.Value{{int64(80)}}}, nil
			case strings.Contains(q, "FROM pool_members m") && strings.Contains(q, "m.state='used'"):
				return &stubRows{cols: []string{"e", "u", "l", "p"}, data: [][]driver.Value{{int64(100), int64(15), int64(2), int64(3)}}}, nil
			case strings.Contains(q, "FROM pool_suspended_members"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(5)}}}, nil
			case strings.Contains(q, "FROM pool_clients") && strings.Contains(q, "webhook_enabled=TRUE"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE created_at>="):
				return &stubRows{cols: []string{"c24", "c7", "c30"}, data: [][]driver.Value{{int64(2), int64(6), int64(10)}}}, nil
			case strings.Contains(q, "FROM pool_client_daily_stats"):
				return &stubRows{cols: []string{"d7", "d30"}, data: [][]driver.Value{{int64(6), int64(10)}}}, nil
			case strings.Contains(q, "FROM alias_messages am JOIN archived_messages m") && strings.Contains(q, "LIMIT 2000"):
				return &stubRows{
					cols: []string{"otp", "from_json", "created_at"},
					data: [][]driver.Value{
						{"123456", `[{"email":"noreply_at_tm_openai_com_d694x2h5t0bar0_94f83078@icloud.com"}]`, now.Add(-time.Hour).UnixNano()},
						{"654321", `[{"email":"noreply@github.com"}]`, now.Add(-2 * time.Hour).UnixNano()},
					},
				}, nil
			case strings.Contains(q, "FROM alias_messages am JOIN archived_messages m") && strings.Contains(q, "WHERE m.created_at>="):
				return &stubRows{cols: []string{"m24", "o24"}, data: [][]driver.Value{{int64(2), int64(2)}}}, nil
			case strings.Contains(q, "FROM alias_messages am JOIN archived_messages m"):
				return &stubRows{cols: []string{"m24", "m7", "ma", "o24", "o7", "oa"}, data: [][]driver.Value{{int64(2), int64(10), int64(50), int64(2), int64(8), int64(20)}}}, nil
			case strings.Contains(q, "FROM aliases al JOIN accounts a"):
				return &stubRows{cols: []string{"t"}, data: [][]driver.Value{{int64(120)}}}, nil
			case strings.Contains(q, "FROM pool_leases WHERE") && strings.Contains(q, "state='retiring'"):
				return &stubRows{cols: []string{"total", "active", "used", "rel", "retiring", "retired", "del"}, data: [][]driver.Value{{int64(20), int64(2), int64(15), int64(0), int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(q, "FROM pool_webhook_deliveries"):
				return &stubRows{cols: []string{"t", "d", "f"}, data: [][]driver.Value{{int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(q, "SELECT COUNT(*) FROM pool_leases"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(20)}}}, nil
			case strings.Contains(q, "SELECT COUNT(*) FROM pool_clients WHERE deleted_at=0 AND enabled=TRUE"):
				return &stubRows{cols: []string{"cnt"}, data: [][]driver.Value{{int64(3)}}}, nil
			case strings.Contains(q, "FROM pool_clients c LEFT JOIN pool_leases l"):
				return &stubRows{
					cols: []string{"project", "all", "d30"},
					data: [][]driver.Value{{"openai-prod", int64(15), int64(5)}},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	ov, err := s.PoolIntentOverview(context.Background(), now)
	if err != nil {
		t.Fatalf("PoolIntentOverview failed: %v", err)
	}
	if ov.Summary.Window != "all_time" || ov.Summary.IntentTotal != 4 || ov.Summary.IntentFulfilled != 3 || ov.Summary.IntentWaiting != 1 || ov.Summary.IntentHitRate != 0.75 {
		t.Fatalf("unexpected summary: %+v", ov.Summary)
	}
	if len(ov.ObservedServices) != 2 {
		t.Fatalf("expected 2 observed services, got %+v", ov.ObservedServices)
	}
	if ov.ObservedServices[0].Service != "chatgpt" || ov.ObservedServices[0].Source != "hybrid" || ov.ObservedServices[0].StandardClaims != 15 || ov.ObservedServices[0].OTP24h != 1 {
		t.Fatalf("unexpected first observed service: %+v", ov.ObservedServices[0])
	}
	if ov.ObservedServices[1].Service != "github" || ov.ObservedServices[1].Source != "standard_pool" || ov.ObservedServices[1].OTP24h != 1 {
		t.Fatalf("unexpected second observed service: %+v", ov.ObservedServices[1])
	}
}
