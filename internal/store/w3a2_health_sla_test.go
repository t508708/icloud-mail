package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type w3a2StubConn struct {
	queryFn func(query string, args []driver.NamedValue) (driver.Rows, error)
}

func (c *w3a2StubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *w3a2StubConn) Close() error                        { return nil }
func (c *w3a2StubConn) Begin() (driver.Tx, error)           { return &stubTx{}, nil }
func (c *w3a2StubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubTx{}, nil
}
func (c *w3a2StubConn) CheckNamedValue(*driver.NamedValue) error { return nil }
func (c *w3a2StubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.queryFn == nil {
		return &stubRows{}, nil
	}
	return c.queryFn(query, args)
}

type w3a2StubConnector struct{ conn *w3a2StubConn }

func (c w3a2StubConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c w3a2StubConnector) Driver() driver.Driver                        { return nil }

func newW3A2StubStore(conn *w3a2StubConn, nowFn func() time.Time) *Store {
	return &Store{
		db:  sql.OpenDB(w3a2StubConnector{conn: conn}),
		now: nowFn,
	}
}

func TestW3A2ListAccountHealthSignalsByIDsAndNoCorrelatedSubquery(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	certExpiry := now.Add(45 * 24 * time.Hour)
	lastArchived := now.Add(-15 * time.Minute)
	demandedAt := now.Add(-5 * time.Minute)

	var (
		mu         sync.Mutex
		queries    []string
		capturedID []int64
	)

	conn := &w3a2StubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			queries = append(queries, q)
			mu.Unlock()
			if strings.Contains(q, "WHERE a.id=ANY(") {
				if len(args) != 5 {
					t.Fatalf("expected 5 args for ByIDs query, got %d", len(args))
				}
				ids1, ok1 := args[4].Value.([]int64)
				if !ok1 {
					t.Fatalf("expected []int64 arg at $5, got %#v", args[4].Value)
				}
				mu.Lock()
				capturedID = append([]int64(nil), ids1...)
				mu.Unlock()
			} else if len(args) != 4 {
				t.Fatalf("expected 4 args for full query, got %d", len(args))
			}

			return &stubRows{
				cols: []string{
					"id", "wct", "mct", "ws", "ms", "ns", "hs",
					"pc", "cd", "alna", "exp", "ca", "cca", "cnawca",
					"amax", "ale", "alcs", "alct", "dem", "acs", "ldr",
					"risk_state", "risk_code", "risk_detail",
				},
				data: [][]driver.Value{{
					int64(42), "web-ct", "acct-ct", "expired", "auth_required", "authenticated", "healthy",
					false, false, false, timestamp(certExpiry), true, false, false,
					timestamp(lastArchived), true, "url", "al-ct", timestamp(demandedAt), false, true,
					"frozen_locked", "APPLE_ACCOUNT_LOCKED", "locked",
				}},
			}, nil
		},
	}

	s := newW3A2StubStore(conn, func() time.Time { return now })
	defer s.db.Close()

	// 1. Empty / non-positive IDs must short-circuit with zero DB queries.
	empty, err := s.ListAccountHealthSignalsByIDs(context.Background(), now, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("nil IDs returned (%v, %v), want empty map", empty, err)
	}
	empty, err = s.ListAccountHealthSignalsByIDs(context.Background(), now, []int64{0, -3})
	if err != nil || len(empty) != 0 {
		t.Fatalf("non-positive IDs returned (%v, %v), want empty map", empty, err)
	}
	if len(queries) != 0 {
		t.Fatalf("expected 0 DB queries for empty IDs, got %d", len(queries))
	}

	// 2. ByIDs deduplicates positive IDs, uses LEFT JOIN aggregation with ANY($5::bigint[]) and WHERE a.id=ANY($6::bigint[]).
	got, err := s.ListAccountHealthSignalsByIDs(context.Background(), now, []int64{42, 42, -1, 7})
	if err != nil {
		t.Fatalf("ListAccountHealthSignalsByIDs failed: %v", err)
	}
	if !reflect.DeepEqual(capturedID, []int64{42, 7}) {
		t.Fatalf("captured IDs = %v, want [42 7]", capturedID)
	}
	sig := got[42]
	if sig.RiskState != "frozen_locked" || sig.RiskReasonCode != "APPLE_ACCOUNT_LOCKED" || sig.RiskReasonDetail != "locked" {
		t.Fatalf("risk signals missing: %+v", sig)
	}
	if sig.AccountID != 42 || sig.NativeStatus != "authenticated" || !sig.CapabilityAbnormal || sig.CoreCapabilityAbnormal || sig.CoreNonAccountWebCapabilityAbnormal {
		t.Fatalf("unexpected scanned signal: %+v", sig)
	}
	if sig.APSCertNotAfter == nil || !sig.APSCertNotAfter.Equal(certExpiry) {
		t.Fatalf("APSCertNotAfter = %v, want %v", sig.APSCertNotAfter, certExpiry)
	}
	if sig.LastArchivedAt == nil || !sig.LastArchivedAt.Equal(lastArchived) {
		t.Fatalf("LastArchivedAt = %v, want %v", sig.LastArchivedAt, lastArchived)
	}
	if sig.AutoLoginAccountDemandedAt == nil || !sig.AutoLoginAccountDemandedAt.Equal(demandedAt) {
		t.Fatalf("AutoLoginAccountDemandedAt = %v, want %v", sig.AutoLoginAccountDemandedAt, demandedAt)
	}

	// 3. Full query also eliminates correlated archived_messages subquery.
	if _, err := s.ListAccountHealthSignals(context.Background(), now); err != nil {
		t.Fatalf("ListAccountHealthSignals failed: %v", err)
	}
	if len(queries) != 2 {
		t.Fatalf("expected 2 DB queries, got %d", len(queries))
	}
	for i, q := range queries {
		if !strings.Contains(q, "LEFT JOIN LATERAL (SELECT created_at AS max_created_at FROM archived_messages") ||
			!strings.Contains(q, "ORDER BY created_at DESC LIMIT 1) am ON TRUE") {
			t.Fatalf("query[%d] missing LATERAL top-1 archived_messages lookup: %s", i, q)
		}
		if strings.Contains(q, "GROUP BY account_id") {
			t.Fatalf("query[%d] should use LATERAL top-1 instead of full archived_messages GROUP BY: %s", i, q)
		}
		if strings.Contains(q, "OR als.demanded_at IS NOT NULL") {
			t.Fatalf("query[%d] must not condemn authenticated native accounts via secondary demanded_at needs_action: %s", i, q)
		}
		if !strings.Contains(q, "COALESCE(al.enabled, FALSE) AND als.config_revision=al.revision") {
			t.Fatalf("query[%d] missing enabled/revision guard on auto_login_states: %s", i, q)
		}
		if !strings.Contains(q, "cs.capability='mail_receiver' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))<>'none'") {
			t.Fatalf("query[%d] missing normalized receive_mode guard for mail_receiver: %s", i, q)
		}
	}
	if !strings.Contains(queries[0], "WHERE a.id=ANY($5::bigint[])") {
		t.Fatalf("ByIDs query missing rebound ANY($5::bigint[]) predicate: %s", queries[0])
	}
}

func TestW3A2SelfHealSLAPGDeliveryPushdownAndAvailableSeconds(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	created := now.Add(-10 * 24 * time.Hour)
	staleSync := now.Add(-7 * 24 * time.Hour)

	var (
		mu             sync.Mutex
		deliveryQuery  string
		deliveryArgs   []driver.NamedValue
		minQueryCalled bool
		rawScanCalled  bool
	)

	conn := &w3a2StubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "MIN(m.internal_date)"):
				mu.Lock()
				minQueryCalled = true
				mu.Unlock()
				return nil, fmt.Errorf("unexpected MIN(internal_date) scan: %s", q)
			case strings.Contains(q, "SELECT account_id,internal_date,created_at FROM archived_messages"):
				mu.Lock()
				rawScanCalled = true
				mu.Unlock()
				return nil, fmt.Errorf("unexpected raw archived_messages memory scan: %s", q)
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN account_self_heal"):
				return &stubRows{
					cols: []string{
						"id", "created_at", "enabled", "receive_mode", "receiver_id", "last_synced_at",
						"state", "ce", "pa", "np", "lp", "err", "upd", "email", "lse", "lss", "native_status",
					},
					data: [][]driver.Value{
						// Account 1: native mode + authenticated + stale historical IMAP error -> must stay 100% available!
						{int64(1), timestamp(created), true, domain.ReceiveModeNative, nil, timestamp(staleSync),
							"healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created),
							"native@icloud.com", "imap authentication failed", domain.SyncStatusError, "authenticated"},
						// Account 2: IMAP mode + LastSyncStatus=ok + residual historical LastSyncError + onDemandOnly -> 100% available!
						{int64(2), timestamp(created), true, domain.ReceiveModeIMAP, int64(9), timestamp(staleSync),
							"healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created),
							"imap-ok@icloud.com", "old stale imap timeout", domain.SyncStatusOK, ""},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal_transitions"):
				return &stubRows{cols: []string{"id", "acc", "from", "to", "reason", "at", "email"}}, nil
			case strings.Contains(q, "percentile_disc(0.95)"):
				mu.Lock()
				deliveryQuery = q
				deliveryArgs = append([]driver.NamedValue(nil), args...)
				mu.Unlock()
				return &stubRows{
					cols: []string{"name", "total", "delayed", "live", "p95_lag", "p95_live"},
					data: [][]driver.Value{
						{"24h", int64(120), int64(3), int64(115), float64(4200.5), float64(1850.0)},
						{"7d", int64(900), int64(12), int64(880), float64(9100.0), float64(2400.25)},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}

	s := newW3A2StubStore(conn, func() time.Time { return now })
	defer s.db.Close()

	report, err := s.AccountSelfHealSLA(context.Background(), now, func(int64) bool { return true }, true)
	if err != nil {
		t.Fatalf("AccountSelfHealSLA failed: %v", err)
	}
	if minQueryCalled || rawScanCalled {
		t.Fatal("legacy full-scan queries must not execute")
	}
	if strings.Contains(deliveryQuery, "scoped_transitions") {
		t.Fatalf("expected fast SQL path without scoped_transitions when all accounts are healthy: %s", deliveryQuery)
	}
	if len(deliveryArgs) != 6 {
		t.Fatalf("expected 6 args for all-visible fast delivery query, got %d", len(deliveryArgs))
	}

	w24 := report.Windows["24h"]
	if w24.AvailabilityPct == nil || *w24.AvailabilityPct != 100 {
		t.Fatalf("24h AvailabilityPct = %v, want 100 (residual errors must not penalize)", w24.AvailabilityPct)
	}
	if w24.TotalDeliverySamples != 120 || w24.OnDemandDelayedSamples != 3 || w24.DeliverySamples != 115 || w24.BackfillExcludedSamples != 5 {
		t.Fatalf("unexpected 24h sample counts: %+v", w24)
	}
	if w24.P95DeliveryMS == nil || *w24.P95DeliveryMS != 1850.0 || w24.P95SyncDeliveryMS == nil || *w24.P95SyncDeliveryMS != 1850.0 {
		t.Fatalf("unexpected 24h P95 delivery: %+v", w24)
	}
	if w24.P95ArchiveLagMS == nil || *w24.P95ArchiveLagMS != 4200.5 {
		t.Fatalf("unexpected 24h P95 archive lag: %+v", w24)
	}

	w7d := report.Windows["7d"]
	if w7d.AvailabilityPct == nil || *w7d.AvailabilityPct != 100 {
		t.Fatalf("7d AvailabilityPct = %v, want 100", w7d.AvailabilityPct)
	}
	if w7d.TotalDeliverySamples != 900 || w7d.OnDemandDelayedSamples != 12 || w7d.DeliverySamples != 880 || w7d.BackfillExcludedSamples != 20 {
		t.Fatalf("unexpected 7d sample counts: %+v", w7d)
	}

	// Verify onDemandOnly=false zeroes OnDemandDelayedSamples and uses a separate cache entry.
	reportPoll, err := s.AccountSelfHealSLA(context.Background(), now, func(int64) bool { return true }, false)
	if err != nil {
		t.Fatalf("AccountSelfHealSLA(onDemandOnly=false) failed: %v", err)
	}
	if reportPoll.Windows["24h"].OnDemandDelayedSamples != 0 {
		t.Fatalf("expected OnDemandDelayedSamples=0 when onDemandOnly=false, got %d", reportPoll.Windows["24h"].OnDemandDelayedSamples)
	}
}

func TestW3A2SelfHealSLATransitionsScopedQuery(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	created := now.Add(-10 * 24 * time.Hour)
	trAt := now.Add(-2 * time.Hour)

	var (
		deliveryQuery string
		deliveryArgs  []driver.NamedValue
	)
	conn := &w3a2StubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN account_self_heal"):
				return &stubRows{
					cols: []string{
						"id", "created_at", "enabled", "receive_mode", "receiver_id", "last_synced_at",
						"state", "ce", "pa", "np", "lp", "err", "upd", "email", "lse", "lss", "native_status",
					},
					data: [][]driver.Value{
						{int64(1), timestamp(created), true, domain.ReceiveModeNative, nil, nil, "quarantined", int64(1), int64(0), int64(0), int64(0), "AUTH", timestamp(trAt), "a1@icloud.com", "", domain.SyncStatusOK, "authenticated"},
						{int64(2), timestamp(created), true, domain.ReceiveModeNative, nil, nil, "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created), "a2@icloud.com", "", domain.SyncStatusOK, "authenticated"},
					},
				}, nil
			case strings.Contains(q, "percentile_disc(0.95)"):
				deliveryQuery = q
				deliveryArgs = append([]driver.NamedValue(nil), args...)
				return &stubRows{
					cols: []string{"name", "total", "delayed", "live", "p95_lag", "p95_live"},
					data: [][]driver.Value{
						{"24h", int64(5), int64(0), int64(3), float64(500.0), float64(300.0)},
						{"7d", int64(5), int64(0), int64(3), float64(500.0), float64(300.0)},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal_transitions"):
				return &stubRows{
					cols: []string{"id", "acc", "from", "to", "reason", "at", "email"},
					data: [][]driver.Value{
						{int64(10), int64(1), "healthy", "quarantined", "AUTH", timestamp(trAt), "a1@icloud.com"},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}

	s := newW3A2StubStore(conn, func() time.Time { return now })
	defer s.db.Close()

	// Restricted visibility: only account 1 visible (which has an unhealthy transition).
	report, err := s.AccountSelfHealSLA(context.Background(), now, func(id int64) bool { return id == 1 }, true)
	if err != nil {
		t.Fatalf("AccountSelfHealSLA failed: %v", err)
	}
	if !strings.Contains(deliveryQuery, "scoped_transitions AS") {
		t.Fatalf("expected scoped_transitions CTE when unhealthy transition exists: %s", deliveryQuery)
	}
	if len(deliveryArgs) != 13 {
		t.Fatalf("expected 13 args for scoped+transitions delivery query, got %d", len(deliveryArgs))
	}
	if !reflect.DeepEqual(deliveryArgs[0].Value, []int64{1}) || !reflect.DeepEqual(deliveryArgs[8].Value, []int64{1}) {
		t.Fatalf("unexpected unhealthy/visible ID args: $1=%#v $9=%#v", deliveryArgs[0].Value, deliveryArgs[8].Value)
	}
	if report.Windows["24h"].EvaluatedAccounts != 1 || report.Windows["24h"].DeliverySamples != 3 || report.Windows["24h"].BackfillExcludedSamples != 2 {
		t.Fatalf("unexpected scoped SLA report: %+v", report.Windows["24h"])
	}
}

func TestW3A2SelfHealSLACacheSingleflightClockAndVisibilityIsolation(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(next time.Time) {
		clockMu.Lock()
		now = next
		clockMu.Unlock()
	}

	created := now.Add(-48 * time.Hour)
	var (
		accountQueries atomic.Int64
		gateOpen       = make(chan struct{})
		enteredFirst   = make(chan struct{})
		enterOnce      sync.Once
	)

	conn := &w3a2StubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN account_self_heal"):
				n := accountQueries.Add(1)
				if n == 1 {
					enterOnce.Do(func() { close(enteredFirst) })
					<-gateOpen
				}
				return &stubRows{
					cols: []string{
						"id", "created_at", "enabled", "receive_mode", "receiver_id", "last_synced_at",
						"state", "ce", "pa", "np", "lp", "err", "upd", "email", "lse", "lss", "native_status",
					},
					data: [][]driver.Value{
						{int64(1), timestamp(created), true, domain.ReceiveModeNative, nil, nil, "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created), "a1@icloud.com", "", domain.SyncStatusOK, "authenticated"},
						{int64(2), timestamp(created), true, domain.ReceiveModeNative, nil, nil, "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created), "a2@icloud.com", "", domain.SyncStatusOK, "authenticated"},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal_transitions"):
				return &stubRows{cols: []string{"id", "acc", "from", "to", "reason", "at", "email"}}, nil
			case strings.Contains(q, "percentile_disc(0.95)"):
				return &stubRows{
					cols: []string{"name", "total", "delayed", "live", "p95_lag", "p95_live"},
					data: [][]driver.Value{
						{"24h", int64(10), int64(0), int64(10), float64(200.0), float64(200.0)},
						{"7d", int64(10), int64(0), int64(10), float64(200.0), float64(200.0)},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}

	s := newW3A2StubStore(conn, getNow)
	defer s.db.Close()

	// 1. Cold-start concurrency: 12 all-visible callers coalesce via singleflight into 1 DB query.
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	results := make([]AccountSelfHealSLA, workers)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		idx := i
		go func() {
			defer wg.Done()
			res, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(int64) bool { return true }, true)
			if err != nil {
				errs <- err
				return
			}
			results[idx] = res
		}()
	}
	<-enteredFirst
	time.Sleep(15 * time.Millisecond)
	close(gateOpen)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent AccountSelfHealSLA failed: %v", err)
	}
	if got := accountQueries.Load(); got != 1 {
		t.Fatalf("expected 1 DB query via singleflight, got %d", got)
	}

	// Mutating a returned copy must not corrupt cached snapshot.
	results[0].StateCounts["healthy"] = 999
	results[0].Items = nil

	// 2. Hit cache within 30s (at +20s): 0 extra DB queries and clean copy.
	setNow(now.Add(20 * time.Second))
	cached, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(int64) bool { return true }, true)
	if err != nil {
		t.Fatalf("cached call failed: %v", err)
	}
	if accountQueries.Load() != 1 {
		t.Fatalf("expected cache hit with still 1 DB query, got %d", accountQueries.Load())
	}
	if cached.StateCounts["healthy"] != 2 || len(cached.Items) != 2 {
		t.Fatalf("cache was mutated or incomplete: counts=%+v items=%d", cached.StateCounts, len(cached.Items))
	}

	// 3. Restricted visibility must never reuse super-admin cached entry.
	restricted, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(id int64) bool { return id == 1 }, true)
	if err != nil {
		t.Fatalf("restricted visibility call failed: %v", err)
	}
	if accountQueries.Load() != 2 {
		t.Fatalf("expected separate DB query for restricted visibility, got %d", accountQueries.Load())
	}
	if len(restricted.Items) != 1 || restricted.Items[0].AccountID != 1 {
		t.Fatalf("restricted visibility leaked accounts: %+v", restricted.Items)
	}
	// Repeating restricted call within 30s hits its own cache entry.
	if _, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(id int64) bool { return id == 1 }, true); err != nil {
		t.Fatalf("second restricted call failed: %v", err)
	}
	if accountQueries.Load() != 2 {
		t.Fatalf("expected restricted cache hit, got %d queries", accountQueries.Load())
	}

	// 4. Advancing >= 30s invalidates cache and recomputes.
	setNow(now.Add(15 * time.Second)) // +35s from initial
	if _, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(int64) bool { return true }, true); err != nil {
		t.Fatalf("expired cache reload failed: %v", err)
	}
	if accountQueries.Load() != 3 {
		t.Fatalf("expected recompute after 30s TTL, got %d queries", accountQueries.Load())
	}

	// 5. Clock rollback (< 0 delta) must also invalidate cache and recompute.
	setNow(now.Add(-5 * time.Second))
	if _, err := s.AccountSelfHealSLA(context.Background(), getNow(), func(int64) bool { return true }, true); err != nil {
		t.Fatalf("rollback reload failed: %v", err)
	}
	if accountQueries.Load() != 4 {
		t.Fatalf("expected recompute on clock rollback, got %d queries", accountQueries.Load())
	}

	// 6. AccountAvailability24h (delivery=false) has isolated cache key from delivery=true.
	if _, err := s.AccountAvailability24h(context.Background(), getNow(), true); err != nil {
		t.Fatalf("AccountAvailability24h failed: %v", err)
	}
	if accountQueries.Load() != 5 {
		t.Fatalf("expected distinct cache key for AccountAvailability24h, got %d queries", accountQueries.Load())
	}
	if _, err := s.AccountAvailability24h(context.Background(), getNow(), true); err != nil {
		t.Fatalf("second AccountAvailability24h failed: %v", err)
	}
	if accountQueries.Load() != 5 {
		t.Fatalf("expected cache hit on second AccountAvailability24h, got %d queries", accountQueries.Load())
	}

	// 7. Distinct Store instance must have independent cache.
	s2 := newW3A2StubStore(conn, getNow)
	defer s2.db.Close()
	if _, err := s2.AccountAvailability24h(context.Background(), getNow(), true); err != nil {
		t.Fatalf("s2 AccountAvailability24h failed: %v", err)
	}
	if accountQueries.Load() != 6 {
		t.Fatalf("expected independent cache for second Store instance, got %d queries", accountQueries.Load())
	}
}

func TestW3A2AvailableSecondsResidualSyncErrorMatrix(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	start := now.Add(-24 * time.Hour)
	created := now.Add(-10 * 24 * time.Hour)
	staleSync := now.Add(-5 * 24 * time.Hour)
	recentSync := now.Add(-2 * time.Hour)
	receiverID := int64(7)
	fullDay := 24 * time.Hour.Seconds()

	cases := []struct {
		name         string
		acct         selfHealSLAAccount
		onDemandOnly bool
		want         float64
	}{
		{
			name: "native_authenticated_ignores_legacy_imap_error_even_in_polling_mode",
			acct: selfHealSLAAccount{
				created:             created,
				enabled:             true,
				nativeAuthenticated: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeNative,
					LastSyncedAt:   &staleSync,
					LastSyncStatus: domain.SyncStatusError,
					LastSyncError:  "imap auth failed before switching to native",
				},
			},
			onDemandOnly: false,
			want:         fullDay,
		},
		{
			name: "sync_status_ok_ignores_residual_last_sync_error_in_on_demand_mode",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeIMAP,
					ReceiverID:     &receiverID,
					LastSyncedAt:   &staleSync,
					LastSyncStatus: domain.SyncStatusOK,
					LastSyncError:  "historical timeout",
				},
			},
			onDemandOnly: true,
			want:         fullDay,
		},
		{
			name: "receive_mode_none_never_penalized_even_with_stale_sync_and_error",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeNone,
					ReceiverID:     &receiverID,
					LastSyncedAt:   &staleSync,
					LastSyncStatus: domain.SyncStatusError,
					LastSyncError:  "old error",
				},
			},
			onDemandOnly: false,
			want:         fullDay,
		},
		{
			name: "non_periodic_webmail_without_receiver_or_sync_never_penalized",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeWebmail,
					LastSyncStatus: domain.SyncStatusError,
					LastSyncError:  "old error",
				},
			},
			onDemandOnly: false,
			want:         fullDay,
		},
		{
			name: "active_imap_error_with_stale_sync_still_truncates_in_on_demand_mode",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeIMAP,
					ReceiverID:     &receiverID,
					LastSyncedAt:   &staleSync,
					LastSyncStatus: domain.SyncStatusError,
					LastSyncError:  "connection refused",
				},
			},
			onDemandOnly: true,
			want:         0,
		},
		{
			name: "periodic_imap_stale_sync_without_on_demand_still_truncates",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeIMAP,
					ReceiverID:     &receiverID,
					LastSyncedAt:   &staleSync,
					LastSyncStatus: domain.SyncStatusOK,
					LastSyncError:  "",
				},
			},
			onDemandOnly: false,
			want:         0,
		},
		{
			name: "periodic_imap_fresh_sync_keeps_full_availability",
			acct: selfHealSLAAccount{
				created: created,
				enabled: true,
				account: domain.Account{
					ReceiveMode:    domain.ReceiveModeIMAP,
					ReceiverID:     &receiverID,
					LastSyncedAt:   &recentSync,
					LastSyncStatus: domain.SyncStatusOK,
				},
			},
			onDemandOnly: false,
			want:         fullDay,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.acct.availableSeconds(start, now, tc.onDemandOnly)
			if math.Abs(got-tc.want) > 1e-6 {
				t.Fatalf("availableSeconds = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestW3A2SelfHealSLACancelledFlightDoesNotPoisonNextCaller(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	created := now.Add(-48 * time.Hour)

	var (
		callCount        atomic.Int64
		firstEntered     = make(chan struct{})
		releaseFirstExit = make(chan struct{})
	)
	conn := &w3a2StubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "LEFT JOIN account_self_heal"):
				n := callCount.Add(1)
				if n == 1 {
					close(firstEntered)
					<-releaseFirstExit
					return nil, context.Canceled
				}
				return &stubRows{
					cols: []string{
						"id", "created_at", "enabled", "receive_mode", "receiver_id", "last_synced_at",
						"state", "ce", "pa", "np", "lp", "err", "upd", "email", "lse", "lss", "native_status",
					},
					data: [][]driver.Value{
						{int64(1), timestamp(created), true, domain.ReceiveModeNative, nil, nil, "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(created), "a1@icloud.com", "", domain.SyncStatusOK, "authenticated"},
					},
				}, nil
			case strings.Contains(q, "FROM account_self_heal_transitions"):
				return &stubRows{cols: []string{"id", "acc", "from", "to", "reason", "at", "email"}}, nil
			case strings.Contains(q, "percentile_disc(0.95)"):
				return &stubRows{
					cols: []string{"name", "total", "delayed", "live", "p95_lag", "p95_live"},
					data: [][]driver.Value{
						{"24h", int64(1), int64(0), int64(1), float64(100.0), float64(100.0)},
						{"7d", int64(1), int64(0), int64(1), float64(100.0), float64(100.0)},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		},
	}

	s := newW3A2StubStore(conn, func() time.Time { return now })
	defer s.db.Close()

	ctxA, cancelA := context.WithCancel(context.Background())
	errChA := make(chan error, 1)
	go func() {
		_, err := s.AccountSelfHealSLA(ctxA, now, func(int64) bool { return true }, true)
		errChA <- err
	}()
	<-firstEntered
	cancelA()
	if err := <-errChA; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller A err = %v, want context.Canceled", err)
	}

	// First leader goroutine is still blocked inside stubConn (has not run defer yet).
	// Healthy Caller B must start a fresh flight and succeed immediately without getting context.Canceled.
	resB, errB := s.AccountSelfHealSLA(context.Background(), now, func(int64) bool { return true }, true)
	close(releaseFirstExit)
	if errB != nil {
		t.Fatalf("caller B poisoned by canceled flight: %v", errB)
	}
	if resB.StateCounts["healthy"] != 1 {
		t.Fatalf("unexpected caller B report: %+v", resB.StateCounts)
	}
	if callCount.Load() != 2 {
		t.Fatalf("expected 2 DB queries (canceled + fresh), got %d", callCount.Load())
	}
}
