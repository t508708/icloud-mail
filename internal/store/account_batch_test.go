package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBatchAccountLookups(t *testing.T) {
	queries := 0
	s := newSliceStubStore(&sliceStubConn{stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		queries++
		if strings.Contains(q, "GROUP BY account_id") {
			if !slices.Equal(args[0].Value.([]int64), []int64{3, 5}) {
				t.Fatal(args)
			}
			return &stubRows{cols: []string{"id", "count"}, data: [][]driver.Value{{int64(3), int64(7)}}}, nil
		}
		if !strings.Contains(q, "FROM aliases") || !strings.Contains(q, "FROM accounts") ||
			!slices.Equal(args[0].Value.([]string), []string{"a@example.com", "b@example.com"}) {
			t.Fatalf("%s %v", q, args)
		}
		return &stubRows{cols: []string{"email", "kind"}, data: [][]driver.Value{
			{"a@example.com", "account"}, {"a@example.com", "alias"}, {"b@example.com", "alias"},
		}}, nil
	}}}, time.Now())
	defer s.db.Close()
	ctx := context.Background()
	if empty, err := s.FindExistingAccountAndAliasEmails(ctx, nil); err != nil || empty == nil || len(empty) != 0 {
		t.Fatal(empty, err)
	}
	found, err := s.FindExistingAccountAndAliasEmails(ctx, []string{" A@example.com ", "a@example.com", "", "b@example.com"})
	if err != nil || found["a@example.com"] != "account" || found["b@example.com"] != "alias" {
		t.Fatal(found, err)
	}
	counts, err := s.CountAliasesByAccountIDs(ctx, []int64{0, 3, -1, 3, 5})
	if err != nil || counts[3] != 7 || counts[5] != 0 || len(counts) != 2 || queries != 2 {
		t.Fatal(counts, err, queries)
	}
}

func TestDeleteAccountBatchCleanup(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"completed", nil}, {"missing", ErrNotFound}, {"conflict", ErrPoolRetirementConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			s := newStubStore(&stubConn{
				queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
					rows := &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}
					switch {
					case strings.Contains(q, "FROM accounts WHERE") && strings.Contains(q, "FOR UPDATE"):
						calls = append(calls, "account")
						if tc.want == ErrNotFound {
							rows.data = nil
						}
					case strings.Contains(q, "FROM aliases WHERE") && strings.Contains(q, "ORDER BY id"):
						calls = append(calls, "aliases")
					case strings.Contains(q, "FROM pool_alias_retirement_job_items"):
						calls = append(calls, "conflicts")
						if tc.want == nil {
							rows.data[0][0] = int64(0)
						}
					case strings.Contains(q, "SELECT DISTINCT job_id") && strings.Contains(q, "ORDER BY job_id"):
						rows.data = [][]driver.Value{{int64(3)}, {int64(6)}}
					case strings.Contains(q, "FROM batch_jobs WHERE") && strings.Contains(q, "FOR UPDATE"):
						calls = append(calls, "parent")
						rows.data[0][0] = args[0].Value
					case strings.Contains(q, "FROM batch_job_items"):
						rows.cols = []string{"total", "success", "dead", "cancelled", "active"}
						rows.data = [][]driver.Value{{int64(1), int64(0), int64(0), int64(1), int64(0)}}
					default:
						t.Fatal(q)
					}
					return rows, nil
				},
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "UPDATE batch_job_items") && (!strings.Contains(q, "ACCOUNT_DELETED") || !strings.Contains(q, "'pending','retry_wait'") || !strings.Contains(q, "locked_until=NULL")) {
						t.Fatal(q)
					}
					calls = append(calls, strings.Fields(q)[1])
					return driver.RowsAffected(1), nil
				},
			}, time.Now())
			defer s.db.Close()
			s.mailArchiveDir = t.TempDir()
			dir := filepath.Join(s.mailArchiveDir, "account-1")
			for _, path := range []string{s.MailArchiveTempDir(), dir} {
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DeleteAccount(context.Background(), 1); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			_, err := os.Stat(dir)
			if tc.want != nil {
				if err != nil || len(calls) > 4 {
					t.Fatal(err, calls)
				}
				return
			}
			want := "pg_advisory_xact_lock_shared($1::bigint) account aliases conflicts pool_leases INTO pool_alias_retirement_job_items pool_alias_retirement_jobs parent batch_job_items batch_jobs parent batch_job_items batch_jobs FROM FROM"
			if !errors.Is(err, os.ErrNotExist) || strings.Join(calls, " ") != want {
				t.Fatal(err, calls)
			}
		})
	}
}
