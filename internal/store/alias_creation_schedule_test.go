package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestClaimAliasCreationFiltersSelfHealIsolationWhileRescheduleDoesNot(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	expected := now.Add(-time.Minute)
	planned := []time.Time{now.Add(3 * time.Minute), now.Add(6 * time.Minute)}
	const isolationClause = `AND NOT EXISTS (SELECT 1 FROM account_self_heal h WHERE h.account_id = alias_creation_schedules.account_id AND h.state IN ('quarantined','probing','manual_required'))`

	var capturedQueries []string
	s := newStubStore(&stubConn{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			capturedQueries = append(capturedQueries, q)
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()

	claimed, err := s.ClaimAliasCreation(context.Background(), 42, expected, planned, now)
	if err != nil || !claimed {
		t.Fatalf("ClaimAliasCreation(expected): claimed=%v err=%v", claimed, err)
	}
	claimedZero, err := s.ClaimAliasCreation(context.Background(), 42, time.Time{}, planned, now)
	if err != nil || !claimedZero {
		t.Fatalf("ClaimAliasCreation(zero): claimed=%v err=%v", claimedZero, err)
	}
	rescheduled, err := s.RescheduleAliasCreation(context.Background(), 42, expected, planned, now)
	if err != nil || !rescheduled {
		t.Fatalf("RescheduleAliasCreation: rescheduled=%v err=%v", rescheduled, err)
	}

	if len(capturedQueries) != 3 {
		t.Fatalf("expected 3 CAS queries, got %d", len(capturedQueries))
	}
	for i := 0; i < 2; i++ {
		if !strings.Contains(capturedQueries[i], isolationClause) {
			t.Fatalf("ClaimAliasCreation query #%d missing atomic self-heal isolation filter: %s", i+1, capturedQueries[i])
		}
		if !strings.Contains(capturedQueries[i], "last_attempted_at =") {
			t.Fatalf("ClaimAliasCreation query #%d missing last_attempted_at update: %s", i+1, capturedQueries[i])
		}
	}
	if strings.Contains(capturedQueries[2], "account_self_heal") {
		t.Fatalf("RescheduleAliasCreation must NOT filter out isolated accounts: %s", capturedQueries[2])
	}
	if strings.Contains(capturedQueries[2], "last_attempted_at") {
		t.Fatalf("RescheduleAliasCreation must not touch last_attempted_at: %s", capturedQueries[2])
	}
}
