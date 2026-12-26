package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestListStaleCapabilityAccountIDsAggregatedNoPeriodicBlindScan(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	older := now.Add(-2 * time.Hour)
	newer := now.Add(-10 * time.Second)
	future := now.Add(24 * time.Hour)

	var capturedSQL atomic.Value
	rowsData := [][]driver.Value{
		// Account 1: up-to-date 8 capabilities, older sources, future cert -> must NOT be flagged even after >2h.
		{
			int64(1), "icloud", timestamp(older),
			timestamp(older), timestamp(older), timestamp(future),
			int64(0), int64(0), int64(0),
			timestamp(older), timestamp(older), timestamp(older),
			timestamp(older), timestamp(future), timestamp(older),
			deviceFirstMillis(older.Add(time.Minute)), int64(8),
		},
		// Account 2: source updated after maxCapUpdatedMs -> must be flagged.
		{
			int64(2), "icloud", timestamp(older),
			int64(0), int64(0), int64(0),
			int64(0), int64(0), int64(0),
			timestamp(newer), timestamp(older), int64(0),
			timestamp(older), timestamp(future), int64(0),
			deviceFirstMillis(older.Add(time.Minute)), int64(8),
		},
		// Account 3: missing capabilities (capCount < 8) -> must be flagged.
		{
			int64(3), "icloud", timestamp(older),
			int64(0), int64(0), int64(0),
			int64(0), int64(0), int64(0),
			timestamp(older), timestamp(older), int64(0),
			timestamp(older), timestamp(future), int64(0),
			deviceFirstMillis(older.Add(time.Minute)), int64(5),
		},
		// Account 4: APS cert deadline crossed after maxCapUpdatedMs -> must be flagged.
		{
			int64(4), "icloud", timestamp(older),
			int64(0), int64(0), int64(0),
			int64(0), int64(0), int64(0),
			timestamp(older), timestamp(older), int64(0),
			timestamp(older), timestamp(now.Add(-5 * time.Minute)), int64(0),
			deviceFirstMillis(older.Add(time.Minute)), int64(8),
		},
	}

	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			capturedSQL.Store(q)
			return &stubRows{
				cols: []string{
					"id", "mtype", "a_upd",
					"w_upd", "w_val", "w_nr",
					"m_upd", "m_val", "m_nr",
					"n_upd", "d_upd", "st_upd",
					"p_upd", "p_cna", "f_upd",
					"max_cap", "cap_cnt",
				},
				data: rowsData,
			}, nil
		},
	}

	s := newStubStore(conn, now)
	defer s.Close()

	candidates, err := s.ListStaleCapabilityAccountIDs(context.Background(), now)
	if err != nil {
		t.Fatalf("ListStaleCapabilityAccountIDs failed: %v", err)
	}
	sqlText, _ := capturedSQL.Load().(string)
	if !strings.Contains(sqlText, "GROUP BY account_id") {
		t.Fatalf("expected single aggregated capability_sessions LEFT JOIN, got SQL: %s", sqlText)
	}
	if strings.Count(sqlText, "FROM capability_sessions") != 1 {
		t.Fatalf("expected exactly 1 capability_sessions scan in query, got %d: %s",
			strings.Count(sqlText, "FROM capability_sessions"), sqlText)
	}

	if len(candidates) != 3 {
		t.Fatalf("expected 3 stale candidates (accounts 2,3,4), got %+v", candidates)
	}
	wantIDs := []int64{2, 3, 4}
	for i, want := range wantIDs {
		if candidates[i].AccountID != want {
			t.Fatalf("candidate[%d].AccountID = %d, want %d (all=%+v)", i, candidates[i].AccountID, want, candidates)
		}
	}
}

func TestNextScheduleAndWebhookQueriesAndWakeSignals(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	futureSchedule := now.Add(4 * time.Minute)
	futureWebhook := now.Add(90 * time.Second)

	var returnEmpty atomic.Bool
	var capturedScheduleSQL atomic.Value
	var capturedWebhookSQL atomic.Value
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "MIN(s.next_run_at)"):
				capturedScheduleSQL.Store(q)
				if returnEmpty.Load() {
					return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{nil}}}, nil
				}
				return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{timestamp(futureSchedule)}}}, nil
			case strings.Contains(q, "MIN(d.next_retry_at)"):
				capturedWebhookSQL.Store(q)
				if returnEmpty.Load() {
					return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{nil}}}, nil
				}
				return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{timestamp(futureWebhook)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(_ string, _ []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		},
	}

	s := newStore(sql.OpenDB(stubConnector{conn: conn}))
	s.now = func() time.Time { return now }
	defer s.Close()

	// Empty table returns hasNext=false.
	returnEmpty.Store(true)
	if _, ok, err := s.NextAliasCreationScheduleAt(context.Background(), time.Time{}); err != nil || ok {
		t.Fatalf("empty NextAliasCreationScheduleAt = (%v, %v), want (false, nil)", ok, err)
	}
	if _, ok, err := s.NextDueWebhookDeliveryAt(context.Background()); err != nil || ok {
		t.Fatalf("empty NextDueWebhookDeliveryAt = (%v, %v), want (false, nil)", ok, err)
	}

	// Non-empty table returns exact next timestamp for both zero and strict after filters.
	returnEmpty.Store(false)
	if got, ok, err := s.NextAliasCreationScheduleAt(context.Background(), time.Time{}); err != nil || !ok || !got.Equal(futureSchedule) {
		t.Fatalf("NextAliasCreationScheduleAt(zero) = (%v, %v, %v), want (%v, true, nil)", got, ok, err, futureSchedule)
	}
	if got, ok, err := s.NextAliasCreationScheduleAt(context.Background(), now); err != nil || !ok || !got.Equal(futureSchedule) {
		t.Fatalf("NextAliasCreationScheduleAt(now) = (%v, %v, %v), want (%v, true, nil)", got, ok, err, futureSchedule)
	}
	if schedSQL, _ := capturedScheduleSQL.Load().(string); !strings.Contains(schedSQL, "s.next_run_at >") {
		t.Fatalf("NextAliasCreationScheduleAt(after) must filter s.next_run_at >, got: %s", schedSQL)
	}
	if got, ok, err := s.NextDueWebhookDeliveryAt(context.Background()); err != nil || !ok || !got.Equal(futureWebhook) {
		t.Fatalf("NextDueWebhookDeliveryAt = (%v, %v, %v), want (%v, true, nil)", got, ok, err, futureWebhook)
	}
	if whSQL, _ := capturedWebhookSQL.Load().(string); !strings.Contains(whSQL, "JOIN pool_clients") {
		t.Fatalf("NextDueWebhookDeliveryAt must JOIN pool_clients to ignore orphaned rows, got: %s", whSQL)
	}

	// Wake channels coalesce signals and wake promptly on mutation writes.
	schedWake := s.AliasCreationScheduleWake()
	whWake := s.WebhookDeliveryWake()
	if changed, err := s.RescheduleAliasCreation(context.Background(), 7, now, []time.Time{futureSchedule}, now); err != nil || !changed {
		t.Fatalf("RescheduleAliasCreation = (%v, %v), want (true, nil)", changed, err)
	}
	select {
	case <-schedWake:
	default:
		t.Fatal("expected AliasCreationScheduleWake signal after RescheduleAliasCreation")
	}

	if err := s.ReleaseWebhookDeliveryClaim(context.Background(), 9, "tok"); err != nil {
		t.Fatalf("ReleaseWebhookDeliveryClaim failed: %v", err)
	}
	select {
	case <-whWake:
	default:
		t.Fatal("expected WebhookDeliveryWake signal after ReleaseWebhookDeliveryClaim")
	}
}
