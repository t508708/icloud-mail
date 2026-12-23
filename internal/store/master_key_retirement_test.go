package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/secure"
)

type masterKeyInspectionConn struct {
	*stubConn
	options []driver.TxOptions
}

func (c *masterKeyInspectionConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.options = append(c.options, opts)
	return stubTx{}, nil
}

type masterKeyInspectionConnector struct{ conn *masterKeyInspectionConn }

func (c masterKeyInspectionConnector) Connect(context.Context) (driver.Conn, error) {
	return c.conn, nil
}
func (masterKeyInspectionConnector) Driver() driver.Driver { return nil }

func TestMasterKeyInspectionSnapshotBeforeLifecycleLock(t *testing.T) {
	var operations []string
	conn := &masterKeyInspectionConn{stubConn: &stubConn{
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			operations = append(operations, strings.TrimSpace(query))
			return driver.RowsAffected(1), nil
		},
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			operations = append(operations, strings.TrimSpace(query))
			return &stubRows{cols: []string{"snapshot"}, data: [][]driver.Value{{"100:100:"}}}, nil
		},
	}}
	db := sql.OpenDB(masterKeyInspectionConnector{conn})
	defer db.Close()
	s := &Store{db: db}
	inspection, snapshot, err := s.beginMasterKeyInspectionTx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := inspection.Commit(); err != nil {
		t.Fatal(err)
	}
	lifecycle, err := s.beginInspectedMasterKeyLifecycleTx(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	_ = lifecycle.Rollback()
	want := []string{
		"SELECT pg_current_snapshot()::text",
		"SET LOCAL lock_timeout = '2s'",
		"SELECT pg_advisory_xact_lock($1)",
		"SELECT pg_current_snapshot()::text",
	}
	if !reflect.DeepEqual(operations, want) {
		t.Fatalf("operations = %v; want %v", operations, want)
	}
	if len(conn.options) != 2 || !conn.options[0].ReadOnly ||
		conn.options[0].Isolation != driver.IsolationLevel(sql.LevelRepeatableRead) ||
		conn.options[1].ReadOnly || conn.options[1].Isolation != driver.IsolationLevel(sql.LevelReadCommitted) {
		t.Fatalf("unexpected transaction options: %+v", conn.options)
	}
}

func TestMasterKeyLifecycleRejectsConcurrentDatabaseChange(t *testing.T) {
	conn := &masterKeyInspectionConn{stubConn: &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			if query != "SELECT pg_current_snapshot()::text" {
				t.Fatalf("unexpected query: %s", query)
			}
			return &stubRows{cols: []string{"snapshot"}, data: [][]driver.Value{{"101:101:"}}}, nil
		},
	}}
	db := sql.OpenDB(masterKeyInspectionConnector{conn})
	defer db.Close()
	s := &Store{db: db}
	tx, err := s.beginInspectedMasterKeyLifecycleTx(context.Background(), "100:100:")
	if tx != nil || !errors.Is(err, ErrPrimaryKeyRetirementBlocked) || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("transaction = %v, error = %v", tx, err)
	}
	if db.Stats().InUse != 0 {
		t.Fatal("lifecycle transaction was not rolled back")
	}
}

func TestMasterKeyLifecycleLockFailureReleasesTransaction(t *testing.T) {
	lockErr := errors.New("lock timeout")
	conn := &masterKeyInspectionConn{stubConn: &stubConn{
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "pg_advisory_xact_lock") {
				return nil, lockErr
			}
			return driver.RowsAffected(1), nil
		},
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			t.Fatalf("query after failed lifecycle lock: %s", query)
			return nil, errors.New("unexpected query")
		},
	}}
	db := sql.OpenDB(masterKeyInspectionConnector{conn})
	defer db.Close()
	s := &Store{db: db}
	tx, err := s.beginInspectedMasterKeyLifecycleTx(context.Background(), "100:100:")
	if tx != nil || !errors.Is(err, lockErr) {
		t.Fatalf("transaction = %v, error = %v", tx, err)
	}
	if db.Stats().InUse != 0 {
		t.Fatal("failed lifecycle lock retained a transaction")
	}
}

func TestMasterKeyInspectionFailureReturnsWithoutPanic(t *testing.T) {
	for _, method := range []string{"bind", "retire"} {
		for _, failure := range []string{"changed", "lock"} {
			t.Run(method+"/"+failure, func(t *testing.T) {
				snapshots := 0
				lockErr := errors.New("lock timeout")
				conn := &masterKeyInspectionConn{stubConn: &stubConn{
					execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
						if failure == "lock" && strings.Contains(query, "pg_advisory_xact_lock") {
							return nil, lockErr
						}
						return driver.RowsAffected(1), nil
					},
					queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
						if strings.Contains(query, "pg_current_snapshot") {
							snapshots++
							snapshot := "100:100:"
							if snapshots > 1 {
								snapshot = "101:101:"
							}
							return &stubRows{cols: []string{"snapshot"}, data: [][]driver.Value{{snapshot}}}, nil
						}
						if strings.Contains(query, "to_regclass") {
							return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
						}
						return &stubRows{cols: []string{"value"}}, nil
					},
				}}
				db := sql.OpenDB(masterKeyInspectionConnector{conn})
				defer db.Close()
				s := &Store{db: db, now: time.Now}
				var err error
				if method == "bind" {
					err = s.VerifyStartupWithKeyRing(context.Background(), make([]byte, 32), nil)
				} else {
					cipher, cipherErr := secure.NewKeyRingCipher(map[string][]byte{"rotated": make([]byte, 32)}, "rotated")
					if cipherErr != nil {
						t.Fatal(cipherErr)
					}
					cipher.SetRejectUnkeyedTokens(true)
					_, err = s.RetirePrimaryMasterKey(context.Background(), cipher)
				}
				want := ErrPrimaryKeyRetirementBlocked
				if failure == "lock" {
					want = lockErr
				}
				if !errors.Is(err, want) || db.Stats().InUse != 0 {
					t.Fatalf("got err=%v, in-use=%d; want %v and no retained connection", err, db.Stats().InUse, want)
				}
			})
		}
	}
}
