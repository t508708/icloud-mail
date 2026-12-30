package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestClaimPoolProjectAliasesValidation(t *testing.T) {
	s := newStubStore(&stubConn{}, time.Now())
	defer s.db.Close()

	for _, tc := range []struct {
		name      string
		clientID  string
		accountID int64
		count     int
	}{
		{"empty_client", "", 0, 10},
		{"negative_account", "proj-1", -1, 10},
		{"negative_count", "proj-1", 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.ClaimPoolProjectAliases(context.Background(), tc.clientID, tc.accountID, tc.count); !errors.Is(err, ErrPoolInput) {
				t.Fatalf("got err=%v, want ErrPoolInput", err)
			}
		})
	}
}

func TestClaimPoolProjectAliasesCrossAccountBalancedSelection(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 30, 0, 0, time.UTC)
	var (
		selectSQL        string
		selectArgs       []driver.Value
		flippedUnclaimed bool
		pausedMembers    bool
		insertLeaseSQL   string
		insertLeaseArgs  []driver.Value
	)
	s := newPoolClaimStubStoreWithExec(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "SELECT project,mode,enabled FROM pool_clients"):
			return &stubRows{cols: []string{"project", "mode", "enabled"}, data: [][]driver.Value{{"chatgpt", "shared", true}}}, nil
		case strings.Contains(q, "WITH account_project_loads AS"):
			selectSQL = q
			for _, arg := range args {
				selectArgs = append(selectArgs, arg.Value)
			}
			return &stubRows{
				cols: []string{"id", "account_id", "account_email", "address", "api_key_hash", "pool_track"},
				data: [][]driver.Value{
					{int64(11), int64(6), "acc6@icloud.com", "a11@icloud.com", []byte("h11"), "unclaimed"},
					{int64(2), int64(3), "acc3@icloud.com", "a2@icloud.com", []byte("h2"), "shared"},
					{int64(12), int64(6), "acc6@icloud.com", "a12@icloud.com", []byte("h12"), "unclaimed"},
				},
			}, nil
		case strings.Contains(q, "UPDATE aliases SET pool_track = 'shared'"):
			flippedUnclaimed = true
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(11)}, {int64(12)}}}, nil
		case strings.Contains(q, "SELECT id FROM aliases") && strings.Contains(q, "pool_track = 'shared'"):
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(2)}}}, nil
		case strings.Contains(q, "SELECT COUNT(*)") && strings.Contains(q, "al.pool_track IN ('unclaimed', 'shared')"):
			return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(5)}}}, nil
		case strings.Contains(q, "SELECT COUNT(DISTINCT l.alias_id)"):
			return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(13)}}}, nil
		default:
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		}
	}, func(q string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(q, "UPDATE pool_members") && strings.Contains(q, "paused_reason = 'shared_lease'") {
			pausedMembers = true
		}
		if strings.Contains(q, "INSERT INTO pool_leases") {
			insertLeaseSQL = q
			for _, arg := range args {
				insertLeaseArgs = append(insertLeaseArgs, arg.Value)
			}
			return driver.RowsAffected(3), nil
		}
		return driver.RowsAffected(1), nil
	})
	defer s.db.Close()

	res, err := s.ClaimPoolProjectAliases(context.Background(), "proj-chatgpt", 0, 3)
	if err != nil {
		t.Fatalf("ClaimPoolProjectAliases failed: %v", err)
	}
	if !flippedUnclaimed || !pausedMembers {
		t.Fatalf("expected unclaimed aliases to flip to shared and pause exclusive members: flipped=%v paused=%v", flippedUnclaimed, pausedMembers)
	}
	if res.Requested != 3 || res.Added != 3 || res.Linked != 13 || res.Available != 5 {
		t.Fatalf("unexpected claim summary: %+v", res)
	}
	if len(res.Items) != 3 {
		t.Fatalf("got %d items, want 3", len(res.Items))
	}
	if res.Items[0].AccountEmail != "acc6@icloud.com" || res.Items[0].Source != "shared" || res.Items[0].LeaseID == "" {
		t.Fatalf("unexpected first claimed item: %+v", res.Items[0])
	}
	if !strings.Contains(selectSQL, "ROW_NUMBER() OVER") || !strings.Contains(selectSQL, "LIMIT") {
		t.Fatalf("expected round-robin window ordering + LIMIT, got SQL: %s", selectSQL)
	}
	if !strings.Contains(selectSQL, "track_prio ASC, active_shared_cnt DESC") {
		t.Fatalf("expected shared-most-claimed-first ordering before unclaimed, got SQL: %s", selectSQL)
	}
	if !strings.Contains(selectSQL, "ORDER BY al.created_at ASC, al.id ASC") {
		t.Fatalf("expected oldest created_at tie-breaker per account/tier, got SQL: %s", selectSQL)
	}
	if len(selectArgs) == 0 || (selectArgs[len(selectArgs)-1] != 3 && selectArgs[len(selectArgs)-1] != int64(3)) {
		t.Fatalf("expected LIMIT 3 in select args, got %#v", selectArgs)
	}
	if !strings.Contains(insertLeaseSQL, "'used', 'shared'") || len(insertLeaseArgs) != 21 {
		t.Fatalf("unexpected shared lease insert sql=%q args=%d", insertLeaseSQL, len(insertLeaseArgs))
	}
}

func TestClaimPoolProjectAliasesZeroCountOmitsLimitAndHandlesEmpty(t *testing.T) {
	now := time.Date(2026, 12, 29, 8, 30, 0, 0, time.UTC)
	insertCalled := false
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT project,mode,enabled FROM pool_clients"):
				return &stubRows{cols: []string{"project", "mode", "enabled"}, data: [][]driver.Value{{"chatgpt", "shared", true}}}, nil
			case strings.Contains(q, "SELECT COUNT(*)") && strings.Contains(q, "al.pool_track IN ('unclaimed', 'shared')"):
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(q, "SELECT COUNT(DISTINCT l.alias_id)"):
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(4)}}}, nil
			default:
				t.Fatalf("unexpected query: %s", q)
				return nil, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO pool_leases") {
				insertCalled = true
			}
			return driver.RowsAffected(0), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	res, err := s.ClaimPoolProjectAliases(context.Background(), "proj-chatgpt", 0, 0)
	if err != nil {
		t.Fatalf("ClaimPoolProjectAliases(all) failed: %v", err)
	}
	if insertCalled || len(res.Items) != 0 || res.Added != 0 || res.Linked != 4 || res.Available != 0 {
		t.Fatalf("unexpected empty claim result: %+v insertCalled=%v", res, insertCalled)
	}
}

func TestSharedLeaseLifecycleNeverExpiresAndReleaseBlocksReclaim(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	var updatedReleaseSQL string

	s := newPoolClaimStubStoreWithExec(now, func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM pool_leases l"):
			return &stubRows{
				cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
				data: [][]driver.Value{
					{"shl-001", int64(301), "a301@icloud.com", "client-shared", "proj-shared", "req-001", "used", "shared", nowTS, int64(0), nowTS},
				},
			}, nil
		default:
			return nil, errors.New("unexpected query: " + q)
		}
	}, func(q string, _ []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(q, "UPDATE pool_leases SET state='released'") {
			updatedReleaseSQL = q
		}
		if strings.Contains(q, "UPDATE aliases") || strings.Contains(q, "pool_members") {
			t.Fatalf("shared release must never rotate alias credentials or modify exclusive pool_members: %s", q)
		}
		return driver.RowsAffected(1), nil
	})
	defer s.db.Close()

	// Expire is rejected for shared leases.
	if _, err := s.ActPoolLease(context.Background(), "shl-001", "client-shared", "expire", 0); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("expire on shared lease err=%v, want ErrPoolClosed", err)
	}
	// Commit & renew are idempotent no-ops for active shared leases.
	if lease, err := s.ActPoolLease(context.Background(), "shl-001", "client-shared", "commit", 0); err != nil || lease.State != "used" {
		t.Fatalf("commit on shared lease failed: lease=%+v err=%v", lease, err)
	}
	if lease, err := s.ActPoolLease(context.Background(), "shl-001", "client-shared", "renew", 600); err != nil || lease.State != "used" {
		t.Fatalf("renew on shared lease failed: lease=%+v err=%v", lease, err)
	}
	// Release transitions shared lease to 'released' while keeping alias_id intact.
	lease, err := s.ActPoolLease(context.Background(), "shl-001", "client-shared", "release", 0)
	if err != nil {
		t.Fatalf("ActPoolLease release failed: %v", err)
	}
	if lease.State != "released" || lease.AliasID != 301 || updatedReleaseSQL == "" {
		t.Fatalf("unexpected released shared lease: %+v sql=%q", lease, updatedReleaseSQL)
	}
}
