package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestClaimAccountJobsSelectsEachEnabledAccountOnce(t *testing.T) {
	calls := 0
	s := newStubStore(&stubConn{queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		calls++
		if !strings.Contains(q, "JOIN accounts a ON a.id=l.account_id AND a.enabled=TRUE") || !strings.Contains(q, "EXISTS (SELECT 1 FROM account_jobs j WHERE j.account_id=l.account_id") || strings.Contains(q, "FROM account_jobs j JOIN") {
			t.Fatalf("job fanout or disabled accounts can consume the claim page: %s", q)
		}
		return &stubRows{}, nil
	}}, time.Now())
	defer s.db.Close()
	jobs, err := s.ClaimAccountJobs(context.Background(), "worker", 10, time.Minute)
	if err != nil || len(jobs) != 0 || calls != 1 {
		t.Fatalf("jobs=%v calls=%d err=%v", jobs, calls, err)
	}
	if !strings.Contains(s.accountJobClaimQuery(), "a.enabled=TRUE") {
		t.Fatal("direct claims can race account disable")
	}
}
