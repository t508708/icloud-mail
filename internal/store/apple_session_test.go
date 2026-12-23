package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestAppleSessionProjectionCandidatesUseCursorAndSourceVersion(t *testing.T) {
	calls := 0
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if !strings.Contains(q, "account_id > $1") || len(args) != 2 || args[0].Value != int64(32) || args[1].Value != int64(32) {
			t.Fatalf("missing candidate cursor: %s %v", q, args)
		}
		if !strings.Contains(q, "projection_source_updated_at != updated_at OR refresh_state = ''") || strings.Contains(q, "next_refresh_at IS NULL") {
			t.Fatalf("completed projection would be selected forever: %s", q)
		}
		return &stubRows{}, nil
	}}, time.Now())
	defer s.db.Close()
	for _, channel := range []string{"account_web", "icloud_web"} {
		if _, err := s.ListAppleSessionProjectionCandidates(context.Background(), channel, 100, 32); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatalf("got %d queries", calls)
	}
}
