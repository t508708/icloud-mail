package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestAntiBanExtendedMigrations(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	var executed []string
	conn := &stubConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, query)
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	defer tx.Rollback()

	if err := s.migrateEgressBreakerStates(context.Background(), tx); err != nil {
		t.Fatalf("migrateEgressBreakerStates: %v", err)
	}
	if err := s.migrateAccountProxyEgressProfiles(context.Background(), tx); err != nil {
		t.Fatalf("migrateAccountProxyEgressProfiles: %v", err)
	}
	if err := s.migrateAccountAntiBanEventsAndWarmup(context.Background(), tx); err != nil {
		t.Fatalf("migrateAccountAntiBanEventsAndWarmup: %v", err)
	}

	joined := strings.Join(executed, "\n")
	for _, want := range []string{
		"CREATE TABLE IF NOT EXISTS egress_breaker_states",
		"CREATE TABLE IF NOT EXISTS account_proxy_egress_profiles",
		"CREATE TABLE IF NOT EXISTS account_antiban_events",
		"CREATE INDEX IF NOT EXISTS idx_account_antiban_events_account_kind_created",
		"CREATE INDEX IF NOT EXISTS idx_account_antiban_events_kind_created",
		"CREATE TABLE IF NOT EXISTS account_warmup_exemptions",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected migration SQL containing %q, got:\n%s", want, joined)
		}
	}
}

func TestEgressBreakerStateStoreCRUD(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	openUntil := now.Add(30 * time.Minute)
	var (
		savedQuery   string
		savedArgs    []driver.NamedValue
		deletedKey   string
		listExecuted bool
	)
	conn := &stubConn{}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		switch {
		case strings.Contains(query, "INSERT INTO egress_breaker_states"):
			savedQuery = query
			savedArgs = append([]driver.NamedValue(nil), args...)
		case strings.Contains(query, "DELETE FROM egress_breaker_states"):
			deletedKey = args[0].Value.(string)
		}
		return driver.RowsAffected(1), nil
	}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "FROM egress_breaker_states") {
			listExecuted = true
			return &stubRows{
				cols: []string{"egress_key", "state_json", "open_until", "tripped_by_risk", "affected_account_count", "updated_at"},
				data: [][]driver.Value{
					{"proxy:1.2.3.4", `{"failures":2}`, openUntil, true, int64(3), now},
					{"direct", `{"failures":1}`, nil, false, int64(1), now.Add(-time.Minute)},
				},
			}, nil
		}
		return &stubRows{}, nil
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.SaveEgressBreakerState(context.Background(), domain.EgressBreakerPersistedState{}); err == nil {
		t.Fatalf("expected error for empty egress_key")
	}

	err := s.SaveEgressBreakerState(context.Background(), domain.EgressBreakerPersistedState{
		EgressKey:            " proxy:1.2.3.4 ",
		StateJSON:            "",
		OpenUntil:            &openUntil,
		TrippedByRisk:        true,
		AffectedAccountCount: 3,
	})
	if err != nil {
		t.Fatalf("SaveEgressBreakerState failed: %v", err)
	}
	if !strings.Contains(savedQuery, "$1") || !strings.Contains(savedQuery, "$6") {
		t.Fatalf("expected rebound postgres placeholders, got %q", savedQuery)
	}
	if len(savedArgs) != 6 || savedArgs[0].Value != "proxy:1.2.3.4" || savedArgs[1].Value != "{}" {
		t.Fatalf("unexpected saved args: %+v", savedArgs)
	}

	items, err := s.ListEgressBreakerStates(context.Background())
	if err != nil {
		t.Fatalf("ListEgressBreakerStates failed: %v", err)
	}
	if !listExecuted || len(items) != 2 {
		t.Fatalf("unexpected breaker states: %+v", items)
	}
	if items[0].OpenUntil == nil || !items[0].OpenUntil.Equal(openUntil) || !items[0].TrippedByRisk || items[0].AffectedAccountCount != 3 {
		t.Fatalf("unexpected first item: %+v", items[0])
	}
	if items[1].OpenUntil != nil || items[1].EgressKey != "direct" {
		t.Fatalf("unexpected second item: %+v", items[1])
	}

	if err := s.DeleteEgressBreakerState(context.Background(), " proxy:1.2.3.4 "); err != nil {
		t.Fatalf("DeleteEgressBreakerState failed: %v", err)
	}
	if deletedKey != "proxy:1.2.3.4" {
		t.Fatalf("expected trimmed deleted key, got %q", deletedKey)
	}
}

func TestAccountProxyEgressProfileStoreCRUD(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	var upsertedArgs []driver.NamedValue
	conn := &stubConn{}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "INSERT INTO account_proxy_egress_profiles") {
			if !strings.Contains(query, "$15") {
				t.Fatalf("expected 15 rebound args in upsert query, got %q", query)
			}
			upsertedArgs = append([]driver.NamedValue(nil), args...)
		}
		return driver.RowsAffected(1), nil
	}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		cols := []string{
			"account_id", "route_fingerprint", "exit_ip", "exit_subnet24", "country_code", "region_name",
			"city", "timezone", "asn", "as_org", "ip_type", "match_status", "match_detail", "probed_at", "updated_at",
		}
		switch {
		case strings.Contains(query, "WHERE account_id ="):
			if args[0].Value == int64(404) {
				return nil, sql.ErrNoRows
			}
			return &stubRows{
				cols: cols,
				data: [][]driver.Value{{
					int64(7), "fp-7", "1.2.3.4", "1.2.3.0/24", "US", "California",
					"San Jose", "America/Los_Angeles", "AS7922", "Comcast", "residential", "matched", "ok", now, now,
				}},
			}, nil
		case strings.Contains(query, "FROM account_proxy_egress_profiles"):
			return &stubRows{
				cols: cols,
				data: [][]driver.Value{{
					int64(7), "fp-7", "1.2.3.4", "1.2.3.0/24", "US", "California",
					"San Jose", "America/Los_Angeles", "AS7922", "Comcast", "", "", "", now, now,
				}},
			}, nil
		default:
			return &stubRows{}, nil
		}
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.UpsertAccountProxyEgressProfile(context.Background(), domain.ProxyEgressProfile{}); err == nil {
		t.Fatalf("expected error for non-positive account_id")
	}

	err := s.UpsertAccountProxyEgressProfile(context.Background(), domain.ProxyEgressProfile{
		AccountID:        7,
		RouteFingerprint: "fp-7",
		ExitIP:           "1.2.3.4",
		ExitSubnet24:     "1.2.3.0/24",
		CountryCode:      "US",
	})
	if err != nil {
		t.Fatalf("UpsertAccountProxyEgressProfile failed: %v", err)
	}
	if len(upsertedArgs) != 15 || upsertedArgs[10].Value != domain.ProxyIPTypeUnknown || upsertedArgs[11].Value != domain.GeoMatchStatusUnknown {
		t.Fatalf("expected default unknown ip_type/match_status, got %+v", upsertedArgs)
	}

	if _, err := s.GetAccountProxyEgressProfile(context.Background(), 404); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing profile, got %v", err)
	}

	got, err := s.GetAccountProxyEgressProfile(context.Background(), 7)
	if err != nil {
		t.Fatalf("GetAccountProxyEgressProfile failed: %v", err)
	}
	if got.AccountID != 7 || got.ExitIP != "1.2.3.4" || got.Timezone != "America/Los_Angeles" || got.IPType != domain.ProxyIPTypeResidential {
		t.Fatalf("unexpected loaded profile: %+v", got)
	}

	list, err := s.ListAccountProxyEgressProfiles(context.Background())
	if err != nil {
		t.Fatalf("ListAccountProxyEgressProfiles failed: %v", err)
	}
	if len(list) != 1 || list[0].IPType != domain.ProxyIPTypeUnknown || list[0].MatchStatus != domain.GeoMatchStatusUnknown {
		t.Fatalf("unexpected listed profiles: %+v", list)
	}
}

func TestAccountAntiBanEventsStoreCRUD(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	var recordedArgs []driver.NamedValue
	var sawAllKindQuery bool
	var sawFilteredKindQuery bool
	conn := &stubConn{}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "INSERT INTO account_antiban_events") {
			recordedArgs = append([]driver.NamedValue(nil), args...)
		}
		return driver.RowsAffected(1), nil
	}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT COUNT(*)"):
			if len(args) != 3 || args[0].Value != int64(7) || args[1].Value != domain.AntiBanEventKindReprovision {
				t.Fatalf("unexpected count args: %+v", args)
			}
			return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(2)}}}, nil
		case strings.Contains(query, "WHERE kind = $1 AND created_at >= $2"):
			sawFilteredKindQuery = true
			return &stubRows{
				cols: []string{"id", "account_id", "kind", "reason", "detail", "egress_key", "created_at"},
				data: [][]driver.Value{{int64(101), int64(7), domain.AntiBanEventKindReprovision, "unprovisioned", "-45061", "proxy:1.2.3.4", now}},
			}, nil
		case strings.Contains(query, "WHERE created_at >= $1"):
			sawAllKindQuery = true
			return &stubRows{
				cols: []string{"id", "account_id", "kind", "reason", "detail", "egress_key", "created_at"},
				data: [][]driver.Value{
					{int64(101), int64(7), domain.AntiBanEventKindReprovision, "unprovisioned", "-45061", "proxy:1.2.3.4", now},
					{int64(102), int64(8), domain.AntiBanEventKindSensitiveOp, "family_invite", "ok", "direct", now},
				},
			}, nil
		default:
			return &stubRows{}, nil
		}
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{AccountID: 0, Kind: "reprovision"}); err == nil {
		t.Fatalf("expected error for invalid account_id")
	}
	if err := s.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{AccountID: 7, Kind: "  "}); err == nil {
		t.Fatalf("expected error for empty kind")
	}

	err := s.RecordAccountAntiBanEvent(context.Background(), domain.AccountAntiBanEvent{
		AccountID: 7,
		Kind:      domain.AntiBanEventKindReprovision,
		Reason:    "unprovisioned",
		Detail:    "-45061",
		EgressKey: "proxy:1.2.3.4",
	})
	if err != nil {
		t.Fatalf("RecordAccountAntiBanEvent failed: %v", err)
	}
	if len(recordedArgs) != 6 || recordedArgs[0].Value != int64(7) || recordedArgs[1].Value != domain.AntiBanEventKindReprovision {
		t.Fatalf("unexpected recorded args: %+v", recordedArgs)
	}

	cnt, err := s.CountAccountAntiBanEventsSince(context.Background(), 7, domain.AntiBanEventKindReprovision, since)
	if err != nil || cnt != 2 {
		t.Fatalf("CountAccountAntiBanEventsSince got (%d, %v)", cnt, err)
	}

	filtered, err := s.ListAccountAntiBanEventsSince(context.Background(), domain.AntiBanEventKindReprovision, since)
	if err != nil || !sawFilteredKindQuery || len(filtered) != 1 || filtered[0].ID != 101 {
		t.Fatalf("ListAccountAntiBanEventsSince(filtered) got (%+v, %v)", filtered, err)
	}

	all, err := s.ListAccountAntiBanEventsSince(context.Background(), "", since)
	if err != nil || !sawAllKindQuery || len(all) != 2 {
		t.Fatalf("ListAccountAntiBanEventsSince(all) got (%+v, %v)", all, err)
	}
}

func TestAntiBanFullGapsStoreQueries(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "FROM apple_family_snapshots"):
			if len(args) != 1 || !strings.Contains(query, "SELECT members_json FROM apple_family_snapshots") ||
				!strings.Contains(query, "account_id = $1 AND (member = TRUE OR organizer = TRUE)") || strings.Contains(query, "family_group_key") {
				t.Fatalf("family query: %s, args %v", query, args)
			}
			rows := &stubRows{cols: []string{"members_json"}}
			switch args[0].Value {
			case int64(7):
				rows.data = [][]driver.Value{{`[{"apple_id":" A@example.org "},{"apple_id":"b@example.org"},{"apple_id":"a@example.org"},{"apple_id":"c@example.org","local_account_id":99}]`}}
			case int64(4):
				rows.data = [][]driver.Value{{`[{"apple_id":"c@example.org"},{"apple_id":"B@example.org"},{"apple_id":"a@example.org"}]`}}
			case int64(9):
				rows.data = [][]driver.Value{{"{"}}
			case int64(10):
				rows.data = [][]driver.Value{{""}}
			case int64(11):
				rows.data = [][]driver.Value{{strings.Repeat(" ", 4096) + `[{"apple_id":"a@example.org"}]`}}
			case int64(12):
				rows.data = [][]driver.Value{{"[]"}}
			}
			return rows, nil
		case strings.Contains(query, "FROM accounts a"):
			if !strings.Contains(query, "COALESCE(ams.mailbox_type,'icloud')='icloud'") || len(args) < 3 {
				t.Fatalf("family identity query: %s %v", query, args)
			}
			return &stubRows{cols: []string{"id", "login", "account_role"}, data: [][]driver.Value{
				{int64(7), "a@example.org", ""}, {int64(4), "b@example.org", ""},
				{int64(15), "c@example.org", ""}, {int64(16), "c@example.org", ""},
			}}, nil
		case strings.Contains(query, "FROM apple_native_devices"):
			if !strings.Contains(query, "ORDER BY account_id") || len(args) != 0 {
				t.Fatalf("device query: %s, args %v", query, args)
			}
			return &stubRows{cols: []string{"account_id", "device_ciphertext"}, data: [][]driver.Value{{int64(7), "box"}}}, nil
		case strings.Contains(query, "AS event_count"):
			if len(args) != 5 || args[1].Value != domain.AntiBanEventKindGiftCardRedeem || args[4].Value != now ||
				!strings.Contains(query, "PARTITION BY account_id, kind ORDER BY created_at DESC, id DESC") {
				t.Fatalf("velocity query: %s, args %v", query, args)
			}
			return &stubRows{cols: []string{"account_id", "kind", "reason", "created_at", "event_count"},
				data: [][]driver.Value{{int64(7), domain.AntiBanEventKindGiftCardRedeem, "redeem", now, int64(6)}}}, nil
		case strings.Contains(query, "FROM account_antiban_events"):
			if len(args) != 3 || args[0].Value != domain.AntiBanEventKindFamilyObserve || args[1].Value != domain.AntiBanEventKindFamilyObserveCleared ||
				args[2].Value != now || !strings.Contains(query, "ORDER BY created_at DESC, id DESC") || strings.Contains(query, "LIMIT") {
				t.Fatalf("family event query: %s, args %v", query, args)
			}
			return &stubRows{cols: []string{"id", "account_id", "kind", "reason", "egress_key", "created_at"},
				data: [][]driver.Value{{int64(9), int64(7), domain.AntiBanEventKindFamilyObserveCleared, "", "", now}}}, nil
		default:
			t.Fatalf("unexpected query: %s", query)
			return nil, nil
		}
	}
	ctx := context.Background()
	s := newStubStore(conn, now)
	defer s.db.Close()
	family, members, err := s.ListFamilyGroupAccountIDs(ctx, 7)
	if err != nil || !regexp.MustCompile("^family:[0-9a-f]{16}$").MatchString(family) || !slices.Equal(members, []int64{4, 7}) {
		t.Fatalf("family: %q, %v, %v", family, members, err)
	}
	if other, ids, err := s.ListFamilyGroupAccountIDs(ctx, 4); err != nil || other != family || !slices.Equal(ids, members) {
		t.Fatalf("reordered family: %q, %v, %v", other, ids, err)
	}
	for _, id := range []int64{8, 9, 10, 11, 12} {
		if key, ids, err := s.ListFamilyGroupAccountIDs(ctx, id); err != nil || key != "" || ids == nil || len(ids) != 0 {
			t.Fatalf("invalid snapshot %d: %q, %v, %v", id, key, ids, err)
		}
	}
	if devices, err := s.ListNativeDeviceCiphertexts(ctx); err != nil || len(devices) != 1 || devices[0].AccountID != 7 || devices[0].DeviceCiphertext != "box" {
		t.Fatalf("devices: %+v, %v", devices, err)
	}
	if events, err := s.ListLatestFamilyObservationEvents(ctx, now); err != nil || len(events) != 1 || events[0].Kind != domain.AntiBanEventKindFamilyObserveCleared {
		t.Fatalf("family events: %+v, %v", events, err)
	}
	if counts, err := s.ListSensitiveVelocityCounts(ctx, now); err != nil || len(counts) != 1 || counts[0].Count24h != 6 || counts[0].LastReason != "redeem" {
		t.Fatalf("velocity counts: %+v, %v", counts, err)
	}
}

func TestAccountWarmupExemptionStoreCRUD(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	var setArgs []driver.NamedValue
	conn := &stubConn{}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "INSERT INTO account_warmup_exemptions") {
			setArgs = append([]driver.NamedValue(nil), args...)
		}
		return driver.RowsAffected(1), nil
	}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		cols := []string{"account_id", "exempt", "reason", "updated_by", "updated_at"}
		switch {
		case strings.Contains(query, "WHERE account_id ="):
			if args[0].Value == int64(99) {
				return nil, sql.ErrNoRows
			}
			return &stubRows{
				cols: cols,
				data: [][]driver.Value{{int64(7), true, "aged account", "admin-1", now}},
			}, nil
		case strings.Contains(query, "FROM account_warmup_exemptions"):
			return &stubRows{
				cols: cols,
				data: [][]driver.Value{
					{int64(7), true, "aged account", "admin-1", now},
					{int64(8), false, "reset", "admin-1", now},
				},
			}, nil
		default:
			return &stubRows{}, nil
		}
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	if err := s.SetAccountWarmupExemption(context.Background(), domain.AccountWarmupExemption{}); err == nil {
		t.Fatalf("expected error for non-positive account_id")
	}

	if err := s.SetAccountWarmupExemption(context.Background(), domain.AccountWarmupExemption{
		AccountID: 7,
		Exempt:    true,
		Reason:    " aged account ",
		UpdatedBy: " admin-1 ",
	}); err != nil {
		t.Fatalf("SetAccountWarmupExemption failed: %v", err)
	}
	if len(setArgs) != 5 || setArgs[0].Value != int64(7) || setArgs[1].Value != true || setArgs[2].Value != "aged account" || setArgs[3].Value != "admin-1" {
		t.Fatalf("unexpected exemption args: %+v", setArgs)
	}

	missing, err := s.GetAccountWarmupExemption(context.Background(), 99)
	if err != nil {
		t.Fatalf("GetAccountWarmupExemption missing failed: %v", err)
	}
	if missing.AccountID != 99 || missing.Exempt {
		t.Fatalf("unexpected missing exemption: %+v", missing)
	}

	got, err := s.GetAccountWarmupExemption(context.Background(), 7)
	if err != nil {
		t.Fatalf("GetAccountWarmupExemption failed: %v", err)
	}
	if !got.Exempt || got.Reason != "aged account" || got.UpdatedBy != "admin-1" {
		t.Fatalf("unexpected exemption: %+v", got)
	}

	m, err := s.ListAccountWarmupExemptions(context.Background())
	if err != nil {
		t.Fatalf("ListAccountWarmupExemptions failed: %v", err)
	}
	if len(m) != 2 || !m[7].Exempt || m[8].Exempt {
		t.Fatalf("unexpected exemptions map: %+v", m)
	}
}

func TestAccountTrustedSinceQueries(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	t1 := now.Add(-100 * time.Hour)
	t2 := now.Add(-12 * time.Hour)
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "WHERE a.id = $1"):
			if !strings.Contains(query, "apple_native_devices") || !strings.Contains(query, "apple_native_sessions") || !strings.Contains(query, "device_generations") {
				t.Fatalf("single trusted_since query missing expected tables: %s", query)
			}
			switch args[0].Value {
			case int64(1):
				return &stubRows{cols: []string{"trusted_since"}, data: [][]driver.Value{{timestamp(t1)}}}, nil
			case int64(2):
				return &stubRows{cols: []string{"trusted_since"}, data: [][]driver.Value{{nil}}}, nil
			default:
				return nil, sql.ErrNoRows
			}
		case strings.Contains(query, "GROUP BY account_id"):
			if !strings.Contains(query, "apple_native_devices") || !strings.Contains(query, "apple_native_sessions") || !strings.Contains(query, "device_generations") {
				t.Fatalf("batch trusted_since query missing expected tables: %s", query)
			}
			return &stubRows{
				cols: []string{"id", "trusted_since"},
				data: [][]driver.Value{
					{int64(1), timestamp(t1)},
					{int64(2), timestamp(t2)},
					{int64(3), nil},
					{int64(4), int64(0)},
				},
			}, nil
		default:
			return &stubRows{}, nil
		}
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	got1, err := s.GetAccountTrustedSince(context.Background(), 1)
	if err != nil || got1 == nil || !got1.Equal(t1) {
		t.Fatalf("GetAccountTrustedSince(1) got (%v, %v), want %v", got1, err, t1)
	}
	got2, err := s.GetAccountTrustedSince(context.Background(), 2)
	if err != nil || got2 != nil {
		t.Fatalf("GetAccountTrustedSince(2) expected (nil, nil), got (%v, %v)", got2, err)
	}
	got3, err := s.GetAccountTrustedSince(context.Background(), 999)
	if err != nil || got3 != nil {
		t.Fatalf("GetAccountTrustedSince(999) expected (nil, nil), got (%v, %v)", got3, err)
	}

	tsMap, err := s.ListAccountTrustedSinceMap(context.Background())
	if err != nil {
		t.Fatalf("ListAccountTrustedSinceMap failed: %v", err)
	}
	if len(tsMap) != 2 || !tsMap[1].Equal(t1) || !tsMap[2].Equal(t2) {
		t.Fatalf("unexpected trusted_since map: %+v", tsMap)
	}
}

func TestUpsertAccountProxyEgressProfileIfProxyUnchanged(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	var (
		lockedForUpdate bool
		upsertCalls     int
		curEnabled      = true
		curProxyEnabled = true
		curRevision     = int64(3)
		curEndpointCT   = "ep-ct-v3"
		curUpstreamCT   = "up-ct-v3"
	)
	conn := &stubConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FOR UPDATE"):
				lockedForUpdate = true
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(100)}}}, nil
			case strings.Contains(query, "FROM accounts a") && strings.Contains(query, "account_proxy_configs"):
				return &stubRows{
					cols: []string{"enabled", "proxy_enabled", "revision", "endpoint_ciphertext", "upstream_ciphertext"},
					data: [][]driver.Value{{curEnabled, curProxyEnabled, curRevision, curEndpointCT, curUpstreamCT}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO account_proxy_egress_profiles") {
				upsertCalls++
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	profile := domain.ProxyEgressProfile{
		AccountID: 11, RouteFingerprint: "egress:v3", ExitIP: "203.0.113.11", CountryCode: "US",
	}
	guard := domain.ProxyEgressProfileGuard{
		RequireAccountEnabled: true, ProxyEnabled: true, ProxyRevision: 3,
		EndpointCiphertext: "ep-ct-v3", UpstreamCiphertext: "up-ct-v3",
	}

	persisted, err := s.UpsertAccountProxyEgressProfileIfProxyUnchanged(context.Background(), profile, guard)
	if err != nil {
		t.Fatalf("matching guard failed: %v", err)
	}
	if !persisted || !lockedForUpdate || upsertCalls != 1 {
		t.Fatalf("expected locked conditional upsert, got persisted=%v locked=%v calls=%d", persisted, lockedForUpdate, upsertCalls)
	}

	// 代理已切至 v4：事务锁内复核应拦截落库，不执行 INSERT
	curRevision = 4
	curEndpointCT = "ep-ct-v4"
	persisted, err = s.UpsertAccountProxyEgressProfileIfProxyUnchanged(context.Background(), profile, guard)
	if err != nil {
		t.Fatalf("changed proxy guard failed: %v", err)
	}
	if persisted || upsertCalls != 1 {
		t.Fatalf("stale probe must not persist after proxy change: persisted=%v calls=%d", persisted, upsertCalls)
	}

	// 后台探针要求账号启用，停用后不得落库
	curRevision = 3
	curEndpointCT = "ep-ct-v3"
	curEnabled = false
	persisted, err = s.UpsertAccountProxyEgressProfileIfProxyUnchanged(context.Background(), profile, guard)
	if err != nil {
		t.Fatalf("disabled account guard failed: %v", err)
	}
	if persisted || upsertCalls != 1 {
		t.Fatalf("background probe must not persist for disabled account: persisted=%v calls=%d", persisted, upsertCalls)
	}
}
