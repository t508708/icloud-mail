package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestClearUnsupportedDeviceRiskStatesOnly(t *testing.T) {
	now := time.Now().UTC()
	s := newStubStore(&stubConn{execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
		_, predicate, ok := strings.Cut(q, "WHERE")
		if !ok || strings.TrimSpace(predicate) != "state = $3" || !strings.Contains(q, "UPDATE account_risk_states") ||
			len(args) != 3 || args[0].Value != "healthy" || args[1].Value != now || args[2].Value != "frozen_unsupported_device" {
			t.Fatalf("expected only unsupported device rows to change: %s %v", q, args)
		}
		var affected int64
		for _, state := range []string{"frozen_locked", "frozen_unsupported_device", "frozen_restricted"} {
			if state == args[2].Value {
				affected++
			}
		}
		return driver.RowsAffected(affected), nil
	}}, now)
	defer s.db.Close()
	if n, err := s.ClearUnsupportedDeviceRiskStates(context.Background()); err != nil || n != 1 {
		t.Fatalf("updated=%d err=%v", n, err)
	}
}

func TestSchemaRevisionAppendsAccountRiskStates(t *testing.T) {
	if got := ExpectedUnifiedSchemaRevision(); got != 44 {
		t.Fatalf("expected 44 schema revisions, got %d", got)
	}
	if orderedSchemaRevisions[34].Slug != "system_settings" {
		t.Fatalf("expected revision 35 to stay system_settings, got %q", orderedSchemaRevisions[34].Slug)
	}
	if orderedSchemaRevisions[35].Slug != "account_risk_states" {
		t.Fatalf("expected revision 36 to be account_risk_states, got %q", orderedSchemaRevisions[35].Slug)
	}
	if orderedSchemaRevisions[36].Slug != "egress_breaker_states" {
		t.Fatalf("expected revision 37 to be egress_breaker_states, got %q", orderedSchemaRevisions[36].Slug)
	}
	if orderedSchemaRevisions[37].Slug != "account_proxy_egress_profiles" {
		t.Fatalf("expected revision 38 to be account_proxy_egress_profiles, got %q", orderedSchemaRevisions[37].Slug)
	}
	if orderedSchemaRevisions[38].Slug != "account_antiban_events_and_warmup" {
		t.Fatalf("expected revision 39 to be account_antiban_events_and_warmup, got %q", orderedSchemaRevisions[38].Slug)
	}
	if orderedSchemaRevisions[39].Slug != "system_default_proxy_config" {
		t.Fatalf("expected revision 40 to be system_default_proxy_config, got %q", orderedSchemaRevisions[39].Slug)
	}
	if orderedSchemaRevisions[40].Slug != "pool_members_account_id" {
		t.Fatalf("expected revision 41 to be pool_members_account_id, got %q", orderedSchemaRevisions[40].Slug)
	}
	if orderedSchemaRevisions[41].Slug != "pool_members_sync_triggers_schema_safe" {
		t.Fatalf("expected revision 42 to refresh schema-safe pool member triggers, got %q", orderedSchemaRevisions[41].Slug)
	}
	if orderedSchemaRevisions[42].Slug != "shared_pool_redesign" {
		t.Fatalf("expected revision 43 to be shared_pool_redesign, got %q", orderedSchemaRevisions[42].Slug)
	}
	if orderedSchemaRevisions[43].Slug != "schema_runtime_guard_v1" {
		t.Fatalf("expected revision 44 to be schema_runtime_guard_v1, got %q", orderedSchemaRevisions[43].Slug)
	}
}

type stubConn struct {
	execFn  func(query string, args []driver.NamedValue) (driver.Result, error)
	queryFn func(query string, args []driver.NamedValue) (driver.Rows, error)
}

func (c *stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *stubConn) Close() error                        { return nil }
func (c *stubConn) Begin() (driver.Tx, error)           { return &stubTx{}, nil }
func (c *stubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubTx{}, nil
}
func (c *stubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.execFn == nil {
		return driver.RowsAffected(1), nil
	}
	return c.execFn(query, args)
}
func (c *stubConn) CheckNamedValue(nv *driver.NamedValue) error {
	switch nv.Value.(type) {
	case []int64, []string:
		return nil
	default:
		return driver.ErrSkip
	}
}

func (c *stubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.queryFn == nil {
		return &stubRows{}, nil
	}
	return c.queryFn(query, args)
}

type stubTx struct{}

func (stubTx) Commit() error   { return nil }
func (stubTx) Rollback() error { return nil }

type stubConnector struct{ conn *stubConn }

func (c stubConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (stubConnector) Driver() driver.Driver                          { return nil }

type stubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func newStubStore(conn *stubConn, now time.Time) *Store {
	return &Store{
		db:  sql.OpenDB(stubConnector{conn: conn}),
		now: func() time.Time { return now },
	}
}

func TestAntiBanPolicyStoreRoundTrip(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	var savedJSON string
	var savedBy int64
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if savedJSON == "" {
			return nil, sql.ErrNoRows
		}
		return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{savedJSON}}}, nil
	}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if len(args) != 4 {
			t.Fatalf("expected 4 args, got %d", len(args))
		}
		if args[0].Value != domain.SystemSettingKeyAntiBanPolicy {
			t.Fatalf("unexpected setting key: %v", args[0].Value)
		}
		savedJSON = args[1].Value.(string)
		savedBy = args[2].Value.(int64)
		return driver.RowsAffected(1), nil
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	def, err := s.GetAntiBanPolicy(context.Background())
	if err != nil {
		t.Fatalf("GetAntiBanPolicy default failed: %v", err)
	}
	if def != domain.DefaultAntiBanPolicy() {
		t.Fatalf("unexpected default policy: %+v", def)
	}

	input := domain.AntiBanPolicy{
		PanicStop:               true,
		PanicStopReason:         "manual pause",
		RequireDedicatedProxy:   false,
		EgressCascadeThreshold:  99,
		EgressCascadeWindowSec:  10,
		EgressCooldownSec:       999999,
		SensitiveOpMinSpacingMs: 20000,
	}
	if err := s.SaveAntiBanPolicy(context.Background(), input, "admin-text"); err != nil {
		t.Fatalf("SaveAntiBanPolicy failed: %v", err)
	}
	if savedBy != 0 {
		t.Fatalf("non-numeric actor should map to 0, got %d", savedBy)
	}
	if err := s.SaveAntiBanPolicy(context.Background(), input, "42"); err != nil {
		t.Fatalf("SaveAntiBanPolicy numeric actor failed: %v", err)
	}
	if savedBy != 42 {
		t.Fatalf("numeric actor should map to 42, got %d", savedBy)
	}
	var decoded domain.AntiBanPolicy
	if err := json.Unmarshal([]byte(savedJSON), &decoded); err != nil {
		t.Fatalf("decode saved policy: %v", err)
	}
	if decoded.EgressCascadeThreshold != 10 || decoded.EgressCascadeWindowSec != 300 || decoded.EgressCooldownSec != 86400 || decoded.SensitiveOpMinSpacingMs != 15000 {
		t.Fatalf("expected normalized saved policy, got %+v", decoded)
	}

	got, err := s.GetAntiBanPolicy(context.Background())
	if err != nil {
		t.Fatalf("GetAntiBanPolicy failed: %v", err)
	}
	if got != input.Normalize() {
		t.Fatalf("got %+v want %+v", got, input.Normalize())
	}
}

func TestAccountRiskStateStoreCRUD(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	until := now.Add(12 * time.Hour)
	var upserted bool
	var cleared bool
	var capturedQuery string
	conn := &stubConn{}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		capturedQuery = query
		if strings.Contains(query, "INSERT INTO account_risk_states") {
			upserted = true
			if len(args) != 10 {
				t.Fatalf("expected 10 upsert args, got %d", len(args))
			}
		} else if strings.Contains(query, "UPDATE account_risk_states") {
			cleared = true
			if len(args) != 4 || args[0].Value != domain.RiskStateHealthy || args[3].Value != int64(7) || !strings.Contains(query, "INTERVAL '1 microsecond'") {
				t.Fatalf("unexpected clear args/query: %+v query=%s", args, query)
			}
		}
		return driver.RowsAffected(1), nil
	}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "WHERE account_id ="):
			if args[0].Value == int64(99) {
				return nil, sql.ErrNoRows
			}
			return &stubRows{
				cols: []string{"account_id", "state", "reason_code", "reason_detail", "egress_fingerprint", "region", "risk_score", "frozen_until", "auto_disabled", "updated_at"},
				data: [][]driver.Value{{int64(7), domain.RiskStateFrozenRestricted, "APPLE_RISK_BLOCKED", "gsa_init:-22421:risk_blocked", "direct", "us", int64(80), until, true, now}},
			}, nil
		case strings.Contains(query, "ORDER BY updated_at DESC"):
			return &stubRows{
				cols: []string{"account_id", "state", "reason_code", "reason_detail", "egress_fingerprint", "region", "risk_score", "frozen_until", "auto_disabled", "updated_at"},
				data: [][]driver.Value{{int64(7), domain.RiskStateFrozenRestricted, "APPLE_RISK_BLOCKED", "detail", "direct", "us", int64(80), nil, true, now}},
			}, nil
		case strings.Contains(query, "SELECT COUNT(*)"):
			if !strings.Contains(query, "account_mailbox_settings") || !strings.Contains(query, "account_proxy_configs") {
				t.Fatalf("unexpected direct count query: %s", query)
			}
			return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(5)}}}, nil
		default:
			return &stubRows{}, nil
		}
	}

	s := newStubStore(conn, now)
	defer s.db.Close()

	missing, err := s.GetAccountRiskState(context.Background(), 99)
	if err != nil {
		t.Fatalf("GetAccountRiskState missing failed: %v", err)
	}
	if missing.State != domain.RiskStateHealthy || missing.AccountID != 99 {
		t.Fatalf("unexpected missing state: %+v", missing)
	}

	state := domain.AccountRiskState{
		AccountID:         7,
		State:             domain.RiskStateFrozenRestricted,
		ReasonCode:        "APPLE_RISK_BLOCKED",
		ReasonDetail:      "gsa_init:-22421:risk_blocked",
		EgressFingerprint: "direct",
		Region:            "us",
		RiskScore:         80,
		FrozenUntil:       &until,
		AutoDisabled:      true,
	}
	if err := s.UpsertAccountRiskState(context.Background(), state); err != nil {
		t.Fatalf("UpsertAccountRiskState failed: %v", err)
	}
	if !upserted || !strings.Contains(capturedQuery, "$1") {
		t.Fatalf("expected rebound postgres upsert, got %q", capturedQuery)
	}
	for _, clause := range []string{"account_risk_states.frozen_until > excluded.frozen_until", "THEN account_risk_states.frozen_until", "excluded.risk_score >= account_risk_states.risk_score", "excluded.risk_score > account_risk_states.risk_score"} {
		if !strings.Contains(capturedQuery, clause) {
			t.Fatalf("missing risk update condition %q", clause)
		}
	}

	loaded, err := s.GetAccountRiskState(context.Background(), 7)
	if err != nil {
		t.Fatalf("GetAccountRiskState failed: %v", err)
	}
	if loaded.State != domain.RiskStateFrozenRestricted || loaded.FrozenUntil == nil || !loaded.FrozenUntil.Equal(until) {
		t.Fatalf("unexpected loaded state: %+v", loaded)
	}

	frozen, err := s.ListFrozenAccountRiskStates(context.Background(), now)
	if err != nil {
		t.Fatalf("ListFrozenAccountRiskStates failed: %v", err)
	}
	if len(frozen) != 1 || frozen[0].AccountID != 7 || frozen[0].FrozenUntil != nil {
		t.Fatalf("unexpected frozen list: %+v", frozen)
	}

	if err := s.ClearAccountRiskState(context.Background(), 7); err != nil {
		t.Fatalf("ClearAccountRiskState failed: %v", err)
	}
	if !cleared {
		t.Fatalf("expected clear update to run")
	}

	direct, err := s.CountDirectSharedAccounts(context.Background())
	if err != nil || direct != 5 {
		t.Fatalf("CountDirectSharedAccounts got (%d, %v)", direct, err)
	}

	// Ensure migration SQL runs without error on stub tx.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := s.migrateAccountRiskStates(context.Background(), tx); err != nil {
		t.Fatalf("migrateAccountRiskStates failed: %v", err)
	}
	_ = tx.Rollback()
}

func TestUnfreezeAccountAndResumeParkedWork(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	until := now.Add(72 * time.Hour)
	plan, err := encodePlannedAliasCreationTimes([]time.Time{until, until.Add(3 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	var lockedAccount, risk, jobs, aliases bool
	conn := &stubConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT updated_at FROM accounts"):
				lockedAccount = true
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(query, "SELECT state, frozen_until"):
				if !lockedAccount {
					t.Fatal("account row must be locked before account_risk_states")
				}
				return &stubRows{cols: []string{"state", "frozen_until"}, data: [][]driver.Value{{domain.RiskStateFrozenRestricted, until}}}, nil
			case strings.Contains(query, "SELECT planned_at_json"):
				if args[1].Value != timestamp(until) {
					t.Fatalf("wrong parked deadline: %v", args)
				}
				return &stubRows{cols: []string{"planned_at_json"}, data: [][]driver.Value{{plan}}}, nil
			default:
				t.Fatalf("unexpected query: %s", query)
				return nil, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(query, "UPDATE account_risk_states"):
				risk = args[0].Value == domain.RiskStateHealthy
			case strings.Contains(query, "UPDATE account_jobs"):
				jobs = strings.Contains(query, "last_error_code = 'ACCOUNT_RISK_FROZEN'") && args[0].Value == deviceFirstMillis(now)
			case strings.Contains(query, "UPDATE alias_creation_schedules"):
				shifted, err := decodePlannedAliasCreationTimes(args[0].Value.(string))
				aliases = err == nil && len(shifted) == 2 && shifted[0].Equal(now) && shifted[1].Equal(now.Add(3*time.Minute)) && args[4].Value == timestamp(until)
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()
	if err := s.UnfreezeAccountAndResume(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if !risk || !jobs || !aliases {
		t.Fatalf("risk=%v jobs=%v aliases=%v", risk, jobs, aliases)
	}
}
