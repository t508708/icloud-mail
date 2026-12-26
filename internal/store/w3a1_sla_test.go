package store

import (
	"context"
	"database/sql/driver"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestW3A1ListSchedules(t *testing.T) {
	calls := 0
	conn := &sliceStubConn{}
	conn.queryFn = func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if !strings.Contains(q, "ANY($1::bigint[])") || len(args) != 1 || !slices.Equal(args[0].Value.([]int64), []int64{4, 7}) {
			t.Fatalf("%s %v", q, args)
		}
		return &stubRows{cols: make([]string, 10), data: [][]driver.Value{{int64(4), true, "[]", int64(123), nil, nil, "", "", int64(1), int64(2)}}}, nil
	}
	s := newSliceStubStore(conn, time.Now())
	defer s.db.Close()
	ctx := context.Background()
	if empty, err := s.ListAliasCreationSchedulesByAccountIDs(ctx, nil); err != nil || empty == nil || len(empty) != 0 || calls != 0 {
		t.Fatal(empty, err)
	}
	got, err := s.ListAliasCreationSchedulesByAccountIDs(ctx, []int64{4, 0, 4, 7, -1})
	if err != nil || calls != 1 || len(got) != 1 || !got[4].Enabled || got[4].NextRunAt == nil {
		t.Fatal(got, calls, err)
	}
}
