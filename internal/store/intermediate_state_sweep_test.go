package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestSweepIntermediateStatesKeepsLiveIntentsAndDisabledLoginPauses(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	intents, login := false, false
	s := newStubStore(&stubConn{
		queryFn: func(string, []driver.NamedValue) (driver.Rows, error) { return &stubRows{}, nil },
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "DELETE FROM hme_creation_intents") {
				intents = true
				for _, clause := range []string{"address='' AND remote_id=''", "remote_started=TRUE AND lease_until<", "created_at<", "r.stopped_at IS NULL", "r.heartbeat_at>="} {
					if !strings.Contains(q, clause) {
						t.Fatalf("missing intent safeguard %q: %s", clause, q)
					}
				}
				if len(args) != 4 || args[1].Value != timestamp(now.Add(-6*time.Hour)) || args[2].Value != timestamp(now.Add(-6*time.Hour)) {
					t.Fatalf("unexpected intent retention: %v", args)
				}
			}
			if strings.Contains(q, "UPDATE account_auto_login_states") {
				login = true
				for _, clause := range []string{"a.enabled=TRUE", "c.enabled=TRUE", "c.revision=account_auto_login_states.config_revision", "ELSE next_attempt_at END"} {
					if !strings.Contains(q, clause) {
						t.Fatalf("missing login eligibility %q: %s", clause, q)
					}
				}
			}
			return driver.RowsAffected(0), nil
		},
	}, now)
	defer s.db.Close()
	if _, err := s.SweepIntermediateStates(context.Background(), now); err != nil || !intents || !login {
		t.Fatalf("intents=%v login=%v err=%v", intents, login, err)
	}
}
