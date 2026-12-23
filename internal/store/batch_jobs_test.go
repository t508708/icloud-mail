package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func batchItemRowsForTest(now time.Time, attempts int64) *stubRows {
	return &stubRows{cols: strings.Split(batchItemColumns, ","), data: [][]driver.Value{{
		int64(10), int64(4), int64(0), int64(7), int64(0), "account", "{}", "running", attempts, int64(3), int64(0), "", "", "", timestamp(now),
	}}}
}

func TestClaimBatchJobItemsSetsLease(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var leaseWritten bool
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT i.id,i.account_id"):
			return &stubRows{cols: []string{"id", "account_id"}, data: [][]driver.Value{{int64(10), int64(7)}}}, nil
		case strings.Contains(q, "pg_try_advisory_xact_lock"):
			return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
		case strings.Contains(q, "UPDATE batch_job_items"):
			leaseWritten = strings.Contains(q, "locked_until=$4") && len(args) == 4 && args[3].Value == now.Add(15*time.Minute)
			return batchItemRowsForTest(now, 1), nil
		default:
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		}
	}}, now)
	defer s.db.Close()
	items, err := s.ClaimBatchJobItems(context.Background())
	if err != nil || len(items) != 1 || items[0].Attempts != 1 || !leaseWritten {
		t.Fatalf("items=%v lease=%v err=%v", items, leaseWritten, err)
	}
}

func TestRecoverStaleBatchJobItemsRefreshesParent(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-15 * time.Minute)
	recovered, refreshed := false, false
	s := newStubStore(&stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT j.id") {
				if !strings.Contains(q, "FOR UPDATE OF j SKIP LOCKED") || !strings.Contains(q, "i.locked_until <=") || args[0].Value != timestamp(cutoff) || args[1].Value != now {
					t.Fatalf("unexpected stale selection: %s %v", q, args)
				}
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(4)}}}, nil
			}
			return &stubRows{cols: []string{"total", "success", "dead", "cancelled", "active"}, data: [][]driver.Value{{int64(3), int64(1), int64(1), int64(0), int64(1)}}}, nil
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE batch_job_items") {
				recovered = true
				if !strings.Contains(q, "attempts < max_attempts THEN 'retry_wait' ELSE 'dead_letter'") || !strings.Contains(q, "locked_until=NULL") || strings.Contains(q, "attempts=") || args[0].Value != timestamp(now.Add(5*time.Second)) {
					t.Fatalf("invalid recovery transition: %s %v", q, args)
				}
				return driver.RowsAffected(2), nil
			}
			refreshed = strings.Contains(q, "UPDATE batch_jobs") && args[1].Value == int64(2) && args[2].Value == int64(1)
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()
	n, err := s.RecoverStaleBatchJobItems(context.Background(), cutoff)
	if err != nil || n != 2 || !recovered || !refreshed {
		t.Fatalf("n=%d recovered=%v refreshed=%v err=%v", n, recovered, refreshed, err)
	}
}

func TestFinishBatchJobItemRejectsPreviousAttempt(t *testing.T) {
	now := time.Now()
	s := newStubStore(&stubConn{queryFn: func(string, []driver.NamedValue) (driver.Rows, error) {
		return batchItemRowsForTest(now, 2), nil
	}, execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
		if strings.HasPrefix(strings.TrimSpace(q), "UPDATE ") {
			t.Fatalf("old worker wrote after recovery: %s", q)
		}
		return driver.RowsAffected(1), nil
	}}, now)
	defer s.db.Close()
	if err := s.FinishBatchJobItem(context.Background(), BatchJobItem{ID: 10, JobID: 4, Attempts: 1}, "", "", ""); !errors.Is(err, ErrBatchJobState) {
		t.Fatalf("got %v", err)
	}
}

func TestReleaseBatchJobItemClearsLeaseWithoutSpendingAttempt(t *testing.T) {
	now := time.Now()
	locked, released, refreshed := false, false, false
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "UPDATE batch_job_items") {
				released = locked && strings.Contains(q, "attempts=attempts-1,locked_until=NULL")
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(10)}}}, nil
			}
			return &stubRows{cols: []string{"total", "success", "dead", "cancelled", "active"}, data: [][]driver.Value{{int64(1), int64(0), int64(0), int64(0), int64(1)}}}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "FOR UPDATE") {
				locked = true
			}
			if strings.Contains(q, "UPDATE batch_jobs") {
				refreshed = released
			}
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()
	err := s.ReleaseBatchJobItem(context.Background(), BatchJobItem{ID: 10, JobID: 4, Attempts: 1})
	if err != nil || !released || !refreshed {
		t.Fatalf("released=%v refreshed=%v err=%v", released, refreshed, err)
	}
}
