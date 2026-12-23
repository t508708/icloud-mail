package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPrunePoolHistorySkipsBusyGate(t *testing.T) {
	conn := &stubConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(query, "pg_try_advisory_xact_lock") || len(args) != 1 || args[0].Value != int64(poolHistoryGate) {
				t.Fatalf("unexpected gate query: %s %v", query, args)
			}
			return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{false}}}, nil
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			t.Fatalf("busy gate started history deletion: %s", query)
			return nil, nil
		},
	}
	s := newStubStore(conn, time.Now())
	defer s.db.Close()
	if err := s.prunePoolRequestHistory(context.Background(), 1, 2, 3); err != nil {
		t.Fatal(err)
	}
}

func TestPrunePoolHistoryReleasesGateBetweenBatches(t *testing.T) {
	locks, batches := 0, 0
	conn := &stubConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			locks++
			return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			batches++
			if !strings.Contains(query, "SKIP LOCKED") || len(args) != 7 {
				t.Fatalf("unexpected history batch: %s %v", query, args)
			}
			if batches == 1 {
				return driver.RowsAffected(poolRequestArchiveBatchSize), nil
			}
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, time.Now())
	defer s.db.Close()
	if err := s.prunePoolRequestHistory(context.Background(), 1, 2, 3); err != nil {
		t.Fatal(err)
	}
	if locks != 2 || batches != 2 {
		t.Fatalf("got %d lock attempts and %d batches", locks, batches)
	}
}

func TestPruneMailJourneyEventsUsesOccurredAtRetention(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	batches := 0
	wantCutoff := timestamp(now.Add(-90 * 24 * time.Hour))
	conn := &stubConn{execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
		batches++
		if !strings.Contains(query, "WHERE occurred_at <") || !strings.Contains(query, "LIMIT 500 FOR UPDATE SKIP LOCKED") || len(args) != 1 || args[0].Value != wantCutoff {
			t.Fatalf("unexpected event batch: %s %v", query, args)
		}
		if batches == 1 {
			return driver.RowsAffected(500), nil
		}
		return driver.RowsAffected(0), nil
	}}
	s := newStubStore(conn, now)
	defer s.db.Close()
	if err := s.PruneMailJourneyEvents(context.Background(), 90*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if batches != 2 {
		t.Fatalf("got %d batches", batches)
	}
	if err := s.PruneMailJourneyEvents(context.Background(), 0); err == nil || batches != 2 {
		t.Fatalf("invalid retention performed deletion: err=%v batches=%d", err, batches)
	}
}

func TestPruneMailJourneyEventsReturnsDeleteError(t *testing.T) {
	wantErr := errors.New("delete failed")
	s := newStubStore(&stubConn{execFn: func(string, []driver.NamedValue) (driver.Result, error) {
		return nil, wantErr
	}}, time.Now())
	defer s.db.Close()
	if err := s.PruneMailJourneyEvents(context.Background(), time.Hour); !errors.Is(err, wantErr) {
		t.Fatalf("got %v, want %v", err, wantErr)
	}
}
