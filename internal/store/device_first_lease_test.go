package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCleanupStaleAccountLeasesExpiresChallengesWithoutUpdatedColumn(t *testing.T) {
	for _, failChallenges := range []bool{false, true} {
		wantErr := errors.New("challenge write failed")
		challengeWrites, jobWrites := 0, 0
		s := newStubStore(&stubConn{execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE auth_challenges") {
				challengeWrites++
				if strings.Contains(q, "updated_at") || len(args) != 1 {
					t.Fatalf("challenge schema mismatch: %s %v", q, args)
				}
				if failChallenges {
					return nil, wantErr
				}
			}
			if strings.Contains(q, "UPDATE account_jobs") {
				jobWrites++
			}
			return driver.RowsAffected(1), nil
		}}, time.Now())
		err := s.CleanupStaleAccountLeases(context.Background(), "worker")
		_ = s.db.Close()
		if challengeWrites != 1 || failChallenges && (!errors.Is(err, wantErr) || jobWrites != 0) || !failChallenges && (err != nil || jobWrites != 1) {
			t.Fatalf("fail=%v challenges=%d jobs=%d err=%v", failChallenges, challengeWrites, jobWrites, err)
		}
	}
}
