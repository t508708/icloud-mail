package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type poolClaimStubConn struct {
	queryFn func(query string, args []driver.NamedValue) (driver.Rows, error)
	execFn  func(query string, args []driver.NamedValue) (driver.Result, error)
}

func (c *poolClaimStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *poolClaimStubConn) Close() error                        { return nil }
func (c *poolClaimStubConn) Begin() (driver.Tx, error)           { return &stubTx{}, nil }
func (c *poolClaimStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubTx{}, nil
}
func (c *poolClaimStubConn) CheckNamedValue(*driver.NamedValue) error { return nil }
func (c *poolClaimStubConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.execFn == nil {
		return driver.RowsAffected(1), nil
	}
	return c.execFn(query, args)
}
func (c *poolClaimStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.queryFn == nil {
		return &stubRows{}, nil
	}
	return c.queryFn(query, args)
}

type poolClaimStubConnector struct {
	newConn func() *poolClaimStubConn
}

func (c poolClaimStubConnector) Connect(context.Context) (driver.Conn, error) {
	return c.newConn(), nil
}
func (poolClaimStubConnector) Driver() driver.Driver { return nil }

func newPoolClaimStubStore(now time.Time, queryFn func(string, []driver.NamedValue) (driver.Rows, error)) *Store {
	s := &Store{
		db: sql.OpenDB(poolClaimStubConnector{
			newConn: func() *poolClaimStubConn {
				return &poolClaimStubConn{queryFn: queryFn}
			},
		}),
		now: func() time.Time { return now },
	}
	s.credentialFactory = func(aliasID, version int64) (domain.AliasCredentialMaterial, error) {
		hash := make([]byte, 32)
		for i := range hash {
			hash[i] = byte(i + 1)
		}
		return domain.AliasCredentialMaterial{
			Version:          version,
			Ciphertext:       fmt.Sprintf("enc-%d-%d", aliasID, version),
			APIKeyHash:       hash,
			APIKeyPrefix:     "icm_12345678",
			IMAPPasswordHash: hash,
			OAuthClientID:    fmt.Sprintf("cid-%d-%d", aliasID, version),
			RefreshTokenHash: hash,
		}, nil
	}
	return s
}

func assertHealthyPriorityClaimSQL(t *testing.T, candidateSQL string) {
	t.Helper()

	healthyIdx := strings.Index(candidateSQL, ", healthy_candidates AS MATERIALIZED")
	fallbackIdx := strings.Index(candidateSQL, ", fallback_candidates AS MATERIALIZED")
	candidatesIdx := strings.Index(candidateSQL, ", candidates AS MATERIALIZED")
	lockedIdx := strings.Index(candidateSQL, ", locked AS MATERIALIZED")
	if healthyIdx < 0 || fallbackIdx < 0 || candidatesIdx < 0 || lockedIdx < 0 {
		t.Fatalf("missing expected CTEs in claim SQL:\n%s", candidateSQL)
	}
	if !(healthyIdx < fallbackIdx && fallbackIdx < candidatesIdx && candidatesIdx < lockedIdx) {
		t.Fatalf("unexpected CTE ordering in claim SQL:\n%s", candidateSQL)
	}

	healthyBlock := candidateSQL[healthyIdx:fallbackIdx]
	fallbackBlock := candidateSQL[fallbackIdx:candidatesIdx]
	candidatesBlock := candidateSQL[candidatesIdx:lockedIdx]
	lockedBlock := candidateSQL[lockedIdx:]

	for _, want := range []string{
		"CROSS JOIN LATERAL (",
		"NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')",
		"AND a.last_sync_status='ok'",
		"AND EXISTS (SELECT 1 FROM accounts ha WHERE ha.enabled=TRUE AND ha.last_sync_status='ok' AND ($6::bigint=0 OR ha.id=$6))",
		"ORDER BY m.alias_id LIMIT $3",
		"FOR SHARE OF a SKIP LOCKED",
		"FOR UPDATE OF m SKIP LOCKED",
	} {
		if !strings.Contains(healthyBlock, want) {
			t.Errorf("healthy_candidates missing %q:\n%s", want, healthyBlock)
		}
	}
	if strings.Contains(healthyBlock, "COALESCE(ms.mailbox_type") {
		t.Errorf("healthy_candidates must avoid COALESCE(ms.mailbox_type,...) selectivity collapse:\n%s", healthyBlock)
	}
	if strings.Contains(healthyBlock, "ORDER BY a.last_sync_status") || strings.Contains(healthyBlock, "ORDER BY (a.last_sync_status") {
		t.Errorf("healthy_candidates must keep index-ordered ORDER BY m.alias_id without sorting on last_sync_status:\n%s", healthyBlock)
	}

	for _, want := range []string{
		"CROSS JOIN LATERAL (",
		"NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')",
		"AND (SELECT count(*) < $3 FROM healthy_candidates)",
		"AND (a.last_sync_status IS NULL OR a.last_sync_status<>'ok')",
		"AND EXISTS (SELECT 1 FROM accounts fa WHERE fa.enabled=TRUE AND (fa.last_sync_status IS NULL OR fa.last_sync_status<>'ok') AND ($6::bigint=0 OR fa.id=$6))",
		"ORDER BY m.alias_id LIMIT GREATEST(0, $3 - (SELECT count(*)::int FROM healthy_candidates))",
		"FOR SHARE OF a SKIP LOCKED",
		"FOR UPDATE OF m SKIP LOCKED",
	} {
		if !strings.Contains(fallbackBlock, want) {
			t.Errorf("fallback_candidates missing %q:\n%s", want, fallbackBlock)
		}
	}
	if strings.Contains(fallbackBlock, "COALESCE(ms.mailbox_type") {
		t.Errorf("fallback_candidates must avoid COALESCE(ms.mailbox_type,...) selectivity collapse:\n%s", fallbackBlock)
	}
	if strings.Contains(fallbackBlock, "ORDER BY a.last_sync_status") || strings.Contains(fallbackBlock, "ORDER BY (a.last_sync_status") {
		t.Errorf("fallback_candidates must keep index-ordered ORDER BY m.alias_id:\n%s", fallbackBlock)
	}

	for _, want := range []string{
		"0 AS prio FROM healthy_candidates",
		"UNION ALL",
		"1 AS prio FROM fallback_candidates",
		"ORDER BY prio, alias_id LIMIT $3",
	} {
		if !strings.Contains(candidatesBlock, want) {
			t.Errorf("candidates merge block missing %q:\n%s", want, candidatesBlock)
		}
	}

	if !strings.Contains(lockedBlock, "SELECT *, pg_advisory_xact_lock(-alias_id) FROM candidates ORDER BY alias_id DESC") {
		t.Errorf("locked CTE lock ordering changed:\n%s", lockedBlock)
	}
}

func TestClaimPoolHealthPrioritizesSyncedAccountsSQLStructure(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(10 * time.Minute))

	var mu sync.Mutex
	var candidateSQL string
	s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
			return &stubRows{
				cols: []string{"enabled", "expires_at", "project"},
				data: [][]driver.Value{{true, int64(0), "proj-alpha"}},
			}, nil
		case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
			mu.Lock()
			candidateSQL = q
			mu.Unlock()
			return &stubRows{
				cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version"},
				data: [][]driver.Value{
					{nil, false, int64(201), int64(3)},
					{nil, false, int64(105), int64(1)},
				},
			}, nil
		case strings.Contains(q, "INSERT INTO pool_leases"):
			ids, ok := args[0].Value.([]int64)
			if !ok || len(ids) != 2 {
				t.Fatalf("unexpected batch ids arg: %#v", args[0].Value)
			}
			leaseIDs, ok := args[9].Value.([]string)
			if !ok || len(leaseIDs) != 2 {
				t.Fatalf("unexpected leaseIDs arg: %#v", args[9].Value)
			}
			return &stubRows{
				cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "created_at", "expires_at", "updated_at"},
				data: [][]driver.Value{
					{leaseIDs[0], ids[0], "healthy-1@icloud.com", "client-1", "proj-alpha", "req-health-001", "leased", nowTS, expTS, nowTS},
					{leaseIDs[1], ids[1], "healthy-2@icloud.com", "client-1", "proj-alpha", "req-health-001", "leased", nowTS, expTS, nowTS},
				},
			}, nil
		default:
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		}
	})
	defer s.db.Close()

	leases, err := s.ClaimPool(context.Background(), "client-1", PoolClaim{
		RequestID:  "req-health-001",
		Count:      2,
		TTLSeconds: 600,
	})
	if err != nil {
		t.Fatalf("ClaimPool failed: %v", err)
	}
	if len(leases) != 2 {
		t.Fatalf("len(leases) = %d, want 2", len(leases))
	}
	if leases[0].AliasID != 201 || leases[1].AliasID != 105 {
		t.Fatalf("unexpected claimed aliases: %+v", leases)
	}
	if leases[0].State != "leased" || leases[0].Project != "proj-alpha" {
		t.Fatalf("unexpected lease fields: %+v", leases[0])
	}

	mu.Lock()
	sqlText := candidateSQL
	mu.Unlock()
	assertHealthyPriorityClaimSQL(t, sqlText)
}

func TestClaimPoolHealthConcurrentClaimsAndBusyCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(5 * time.Minute))

	var nextAlias atomic.Int64
	nextAlias.Store(1000)

	s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
			return &stubRows{
				cols: []string{"enabled", "expires_at", "project"},
				data: [][]driver.Value{{true, int64(0), "proj-conc"}},
			}, nil
		case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
			reqID, _ := args[1].Value.(string)
			if reqID == "req-busy-0001" {
				return &stubRows{
					cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version"},
					data: [][]driver.Value{{nil, false, int64(0), int64(0)}},
				}, nil
			}
			if reqID == "req-empty-001" {
				return &stubRows{
					cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version"},
					data: [][]driver.Value{{nil, false, int64(0), int64(0)}},
				}, nil
			}
			id := nextAlias.Add(1)
			return &stubRows{
				cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version"},
				data: [][]driver.Value{{nil, false, id, int64(1)}},
			}, nil
		case strings.Contains(q, "AND EXISTS (SELECT 1 FROM credential_publish_leases"):
			// Distinguish busy vs empty fallback check.
			if args[0].Value.(int64) == 99 {
				return &stubRows{cols: []string{"alias_id"}, data: [][]driver.Value{{int64(777)}}}, nil
			}
			return &stubRows{cols: []string{"alias_id"}, data: nil}, nil
		case strings.Contains(q, "INSERT INTO pool_leases"):
			ids := args[0].Value.([]int64)
			leaseIDs := args[9].Value.([]string)
			reqID := args[11].Value.(string)
			return &stubRows{
				cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "created_at", "expires_at", "updated_at"},
				data: [][]driver.Value{
					{leaseIDs[0], ids[0], fmt.Sprintf("a%d@icloud.com", ids[0]), "client-conc", "proj-conc", reqID, "leased", nowTS, expTS, nowTS},
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected query: %s", q)
		}
	})
	defer s.db.Close()

	// Concurrent normal claims must be race-free and return distinct leases.
	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	aliasSet := make(map[int64]struct{}, workers)
	var setMu sync.Mutex
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			leases, err := s.ClaimPool(context.Background(), "client-conc", PoolClaim{
				RequestID:  fmt.Sprintf("req-conc-%04d", idx),
				Count:      1,
				TTLSeconds: 300,
			})
			if err != nil {
				errCh <- fmt.Errorf("worker %d: %w", idx, err)
				return
			}
			if len(leases) != 1 || leases[0].AliasID == 0 || leases[0].ID == "" {
				errCh <- fmt.Errorf("worker %d invalid lease: %+v", idx, leases)
				return
			}
			setMu.Lock()
			aliasSet[leases[0].AliasID] = struct{}{}
			setMu.Unlock()
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if len(aliasSet) != workers {
		t.Fatalf("distinct claimed aliases = %d, want %d", len(aliasSet), workers)
	}

	// Verify insufficient-count busy recheck compatibility.
	_, err := s.ClaimPool(context.Background(), "client-conc", PoolClaim{
		RequestID:  "req-busy-0001",
		AccountID:  99,
		Count:      1,
		TTLSeconds: 300,
	})
	var busyErr *PoolAliasPublishBusyError
	if !errors.As(err, &busyErr) || busyErr.AliasID != 777 {
		t.Fatalf("busy recheck err = %v, want PoolAliasPublishBusyError{AliasID:777}", err)
	}

	// Verify insufficient-count empty fallback compatibility.
	_, err = s.ClaimPool(context.Background(), "client-conc", PoolClaim{
		RequestID:  "req-empty-001",
		AccountID:  100,
		Count:      1,
		TTLSeconds: 300,
	})
	if !errors.Is(err, ErrPoolEmpty) {
		t.Fatalf("empty recheck err = %v, want ErrPoolEmpty", err)
	}
}
