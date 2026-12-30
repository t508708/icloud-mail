package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestVerifyPoolProjectOTPAccessClientExpiry(t *testing.T) {
	now := time.Unix(1700000000, 123).UTC()
	for _, tc := range []struct {
		name    string
		enabled bool
		expires int64
		allow   bool
	}{
		{"disabled", false, 0, false},
		{"expired", true, timestamp(now) - 1, false},
		{"at expiry", true, timestamp(now), false},
		{"unexpired", true, timestamp(now) + 1, true},
		{"unlimited", true, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkedLink := false
			s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(q, "FROM pool_clients") && strings.Contains(q, "deleted_at=0") {
					return &stubRows{cols: strings.Split(poolClientSelectCols, ","), data: [][]driver.Value{{
						"client", "project", tc.enabled, "", "", tc.expires, int64(0), int64(0), int64(0), int64(0), false, "", "", int64(1),
					}}}, nil
				}
				if !strings.Contains(q, "FROM pool_project_aliases") || len(args) != 5 || args[4].Value != timestamp(now) {
					t.Fatalf("unexpected query: %s %v", q, args)
				}
				checkedLink = true
				return &stubRows{cols: []string{"authorized"}, data: [][]driver.Value{{true}}}, nil
			}}, now)
			defer s.db.Close()
			client, err := s.VerifyPoolProjectOTPAccess(context.Background(), "client", 17)
			if checkedLink != tc.allow || (tc.allow && (err != nil || client.ID != "client")) || (!tc.allow && !errors.Is(err, ErrNotFound)) {
				t.Fatalf("client=%q checkedLink=%v err=%v", client.ID, checkedLink, err)
			}
		})
	}
}

func TestPoolProjectPublicationIdentityExpiresWhileWaiting(t *testing.T) {
	now := time.Unix(1700000000, 123).UTC()
	expires := now.Add(time.Nanosecond)
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "c.id=$2 AND c.enabled=TRUE AND c.deleted_at=0 AND (c.expires_at=0 OR c.expires_at>$3)") ||
			len(args) != 3 || args[0].Value != int64(17) || args[1].Value != "client" || args[2].Value != timestamp(now) {
			t.Fatalf("unexpected identity query: %s %v", q, args)
		}
		rows := &stubRows{cols: []string{"token_hash", "binding_revision"}}
		if now.Before(expires) {
			rows.data = [][]driver.Value{{"key", int64(7)}}
		}
		return rows, nil
	}}, now)
	defer s.db.Close()
	s.now = func() time.Time { return now }
	if key, rev, err := s.PoolProjectPublicationIdentity(context.Background(), "client", 17); err != nil || key != "key" || rev != 7 {
		t.Fatalf("active identity=%q revision=%d err=%v", key, rev, err)
	}
	now = expires
	if key, rev, err := s.PoolProjectPublicationIdentity(context.Background(), "client", 17); !errors.Is(err, sql.ErrNoRows) || !errors.Is(err, ErrNotFound) || key != "" || rev != 0 {
		t.Fatalf("expired identity=%q revision=%d err=%v", key, rev, err)
	}
}
