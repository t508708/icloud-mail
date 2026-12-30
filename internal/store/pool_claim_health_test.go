package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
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

func (c *poolClaimStubConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unsupported")
}
func (c *poolClaimStubConn) Close() error              { return nil }
func (c *poolClaimStubConn) Begin() (driver.Tx, error) { return &stubTx{}, nil }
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
	return newPoolClaimStubStoreWithExec(now, queryFn, nil)
}

func newPoolClaimStubStoreWithExec(
	now time.Time,
	queryFn func(string, []driver.NamedValue) (driver.Rows, error),
	execFn func(string, []driver.NamedValue) (driver.Result, error),
) *Store {
	s := &Store{
		db: sql.OpenDB(poolClaimStubConnector{
			newConn: func() *poolClaimStubConn {
				return &poolClaimStubConn{queryFn: queryFn, execFn: execFn}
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

	spreadIdx := strings.Index(candidateSQL, ", spread_candidates AS MATERIALIZED")
	healthyIdx := strings.Index(candidateSQL, ", healthy_candidates AS MATERIALIZED")
	fallbackIdx := strings.Index(candidateSQL, ", fallback_candidates AS MATERIALIZED")
	candidatesIdx := strings.Index(candidateSQL, ", candidates AS MATERIALIZED")
	lockedIdx := strings.Index(candidateSQL, ", locked AS MATERIALIZED")
	if spreadIdx < 0 || healthyIdx < 0 || fallbackIdx < 0 || candidatesIdx < 0 || lockedIdx < 0 {
		t.Fatalf("missing expected CTEs in claim SQL:\n%s", candidateSQL)
	}
	if !(spreadIdx < healthyIdx && healthyIdx < fallbackIdx && fallbackIdx < candidatesIdx && candidatesIdx < lockedIdx) {
		t.Fatalf("unexpected CTE ordering in claim SQL:\n%s", candidateSQL)
	}
	if strings.Contains(candidateSQL, "FOR KEY SHARE") {
		t.Fatalf("claim SQL must keep FOR SHARE OF a SKIP LOCKED and never weaken to FOR KEY SHARE:\n%s", candidateSQL)
	}

	spreadBlock := candidateSQL[spreadIdx:healthyIdx]
	healthyBlock := candidateSQL[healthyIdx:fallbackIdx]
	fallbackBlock := candidateSQL[fallbackIdx:candidatesIdx]
	candidatesBlock := candidateSQL[candidatesIdx:lockedIdx]
	lockedBlock := candidateSQL[lockedIdx:]

	for _, want := range []string{
		"unnest($10::bigint[], $11::int[])",
		"COALESCE(cardinality($10::bigint[]), 0) > 0",
		"CROSS JOIN LATERAL (",
		"NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')",
		"AND a.last_sync_status='ok'",
		"AND m.account_id=shard.account_id",
		"ORDER BY m.alias_id LIMIT shard.quota",
		"FOR SHARE OF a SKIP LOCKED",
		"FOR UPDATE OF m SKIP LOCKED",
	} {
		if !strings.Contains(spreadBlock, want) {
			t.Errorf("spread_candidates missing %q:\n%s", want, spreadBlock)
		}
	}

	for _, want := range []string{
		"CROSS JOIN LATERAL (",
		"NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')",
		"AND a.last_sync_status='ok'",
		"AND (SELECT count(*) < $3 FROM spread_candidates)",
		"AND ($6::bigint=0 OR m.account_id=$6)",
		"AND EXISTS (SELECT 1 FROM accounts ha WHERE ha.enabled=TRUE AND ha.last_sync_status='ok' AND ($6::bigint=0 OR ha.id=$6))",
		"AND NOT EXISTS (SELECT 1 FROM spread_candidates sc WHERE sc.alias_id = m.alias_id)",
		"ORDER BY m.alias_id LIMIT GREATEST(0, $3 - (SELECT count(*)::int FROM spread_candidates))",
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
		"AND (SELECT (SELECT count(*) FROM spread_candidates) + (SELECT count(*) FROM healthy_candidates) < $3)",
		"AND ($6::bigint=0 OR m.account_id=$6)",
		"AND (a.last_sync_status IS NULL OR a.last_sync_status<>'ok')",
		"AND EXISTS (SELECT 1 FROM accounts fa WHERE fa.enabled=TRUE AND (fa.last_sync_status IS NULL OR fa.last_sync_status<>'ok') AND ($6::bigint=0 OR fa.id=$6))",
		"ORDER BY m.alias_id LIMIT GREATEST(0, $3 - (SELECT count(*)::int FROM spread_candidates) - (SELECT count(*)::int FROM healthy_candidates))",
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
		"0 AS prio FROM spread_candidates",
		"1 AS prio FROM healthy_candidates",
		"2 AS prio FROM fallback_candidates",
		"UNION ALL",
		"ORDER BY prio, alias_id LIMIT $3",
	} {
		if !strings.Contains(candidatesBlock, want) {
			t.Errorf("candidates merge block missing %q:\n%s", want, candidatesBlock)
		}
	}

	if !strings.Contains(lockedBlock, "SELECT *, pg_advisory_xact_lock(-alias_id) FROM candidates ORDER BY alias_id DESC") {
		t.Errorf("locked CTE lock ordering changed:\n%s", lockedBlock)
	}
	if !strings.Contains(lockedBlock, "COALESCE(account_id,0),api_key_hash") {
		t.Errorf("locked projection must return account_id and api_key_hash for scoped invalidation:\n%s", lockedBlock)
	}
}

func TestClaimPoolHealthPrioritizesSyncedAccountsSQLStructure(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(10 * time.Minute))

	var mu sync.Mutex
	var candidateSQL string
	var gotPrefIDs []int64
	var gotPrefQuotas []int32
	s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "GROUP BY m.account_id"):
			return &stubRows{
				cols: []string{"account_id", "avail"},
				data: [][]driver.Value{
					{int64(11), int64(50)},
					{int64(12), int64(50)},
				},
			}, nil
		case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
			return &stubRows{
				cols: []string{"enabled", "expires_at", "project", "mode"},
				data: [][]driver.Value{{true, int64(0), "proj-alpha", "exclusive"}},
			}, nil
		case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
			mu.Lock()
			candidateSQL = q
			if len(args) >= 11 {
				if ids, ok := args[9].Value.([]int64); ok {
					gotPrefIDs = append([]int64(nil), ids...)
				}
				if qs, ok := args[10].Value.([]int32); ok {
					gotPrefQuotas = append([]int32(nil), qs...)
				}
			}
			mu.Unlock()
			oldHash1 := []byte("old-hash-201-0000000000000000000")
			oldHash2 := []byte("old-hash-105-0000000000000000000")
			return &stubRows{
				cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
				data: [][]driver.Value{
					{nil, false, int64(201), int64(3), int64(11), oldHash1},
					{nil, false, int64(105), int64(1), int64(12), oldHash2},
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
				cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
				data: [][]driver.Value{
					{leaseIDs[0], ids[0], "healthy-1@icloud.com", "client-1", "proj-alpha", "req-health-001", "leased", "exclusive", nowTS, expTS, nowTS},
					{leaseIDs[1], ids[1], "healthy-2@icloud.com", "client-1", "proj-alpha", "req-health-001", "leased", "exclusive", nowTS, expTS, nowTS},
				},
			}, nil
		default:
			t.Fatalf("unexpected query: %s", q)
			return nil, nil
		}
	})
	defer s.db.Close()

	listenMailboxTestStore(s)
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
	if g, a, owner, _ := s.MailboxScopeVersion(201, 11); g != 0 || owner != 0 || a != 2 {
		t.Fatalf("rotation affected unrelated aliases: global=%d alias=%d account=%d", g, a, owner)
	}
	if leases[0].AliasID != 201 || leases[1].AliasID != 105 {
		t.Fatalf("unexpected claimed aliases: %+v", leases)
	}
	if leases[0].State != "leased" || leases[0].Project != "proj-alpha" {
		t.Fatalf("unexpected lease fields: %+v", leases[0])
	}

	mu.Lock()
	sqlText := candidateSQL
	prefIDs := gotPrefIDs
	prefQuotas := gotPrefQuotas
	mu.Unlock()
	assertHealthyPriorityClaimSQL(t, sqlText)
	if len(prefIDs) != 2 || len(prefQuotas) != 2 || prefQuotas[0] != 1 || prefQuotas[1] != 1 {
		t.Fatalf("unexpected spread shard args: ids=%v quotas=%v", prefIDs, prefQuotas)
	}
}

func TestClaimPoolHealthConcurrentClaimsAndBusyCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(5 * time.Minute))

	var nextAlias atomic.Int64
	nextAlias.Store(1000)

	s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "GROUP BY m.account_id"):
			return &stubRows{
				cols: []string{"account_id", "avail"},
				data: [][]driver.Value{
					{int64(1), int64(40)},
					{int64(2), int64(40)},
					{int64(3), int64(40)},
					{int64(4), int64(40)},
				},
			}, nil
		case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
			return &stubRows{
				cols: []string{"enabled", "expires_at", "project", "mode"},
				data: [][]driver.Value{{true, int64(0), "proj-conc", "exclusive"}},
			}, nil
		case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
			reqID, _ := args[1].Value.(string)
			if reqID == "req-busy-0001" || reqID == "req-empty-001" {
				// AccountID > 0 must short-circuit spread_candidates with empty arrays.
				if ids, ok := args[9].Value.([]int64); !ok || len(ids) != 0 {
					return nil, fmt.Errorf("expected empty preferredIDs for explicit account_id, got %#v", args[9].Value)
				}
				return &stubRows{
					cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
					data: [][]driver.Value{{nil, false, int64(0), int64(0), int64(0), nil}},
				}, nil
			}
			id := nextAlias.Add(1)
			acctID := int64(1)
			if ids, ok := args[9].Value.([]int64); ok && len(ids) > 0 {
				acctID = ids[0]
			}
			return &stubRows{
				cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
				data: [][]driver.Value{{nil, false, id, int64(1), acctID, []byte("old-key-hash-bytes")}},
			}, nil
		case strings.Contains(q, "AND EXISTS (SELECT 1 FROM credential_publish_leases"):
			// Distinguish busy vs empty fallback check.
			if args[0].Value.(int64) == 99 {
				return &stubRows{cols: []string{"alias_id"}, data: [][]driver.Value{{int64(777)}}}, nil
			}
			return &stubRows{cols: []string{"alias_id"}, data: nil}, nil
		case strings.Contains(q, "SELECT count(*) FROM ("):
			// Real exhaustion: lock-free probe sees 0 available addresses.
			return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
		case strings.Contains(q, "INSERT INTO pool_leases"):
			ids := args[0].Value.([]int64)
			leaseIDs := args[9].Value.([]string)
			reqID := args[11].Value.(string)
			return &stubRows{
				cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
				data: [][]driver.Value{
					{leaseIDs[0], ids[0], fmt.Sprintf("a%d@icloud.com", ids[0]), "client-conc", "proj-conc", reqID, "leased", "exclusive", nowTS, expTS, nowTS},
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

func TestPoolClaimAccountPickerP2CAndBatchQuota(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	picker := newPoolAccountPicker()

	const numAccounts = 25
	counts := make([]poolAccountCount, numAccounts)
	for i := 0; i < numAccounts; i++ {
		counts[i] = poolAccountCount{accountID: int64(i + 1), avail: 500}
	}
	picker.replaceSnapshot(counts)

	// Single-claim P2C: must always pick 1 account (zero extra locks) and spread evenly.
	hits := make(map[int64]int, numAccounts)
	const totalClaims = 250
	for i := 0; i < totalClaims; i++ {
		ids, quotas := picker.pickForClaimAt(1, nil, now)
		if len(ids) != 1 || len(quotas) != 1 || quotas[0] != 1 {
			t.Fatalf("single claim pick got ids=%v quotas=%v, want 1 account with quota 1", ids, quotas)
		}
		hits[ids[0]]++
		picker.recordClaimedAt(ids, now)
	}
	if len(hits) != numAccounts {
		t.Fatalf("covered accounts = %d, want all %d", len(hits), numAccounts)
	}
	mean := float64(totalClaims) / float64(numAccounts)
	var sumSq float64
	for id := int64(1); id <= numAccounts; id++ {
		diff := float64(hits[id]) - mean
		sumSq += diff * diff
	}
	cv := math.Sqrt(sumSq/float64(numAccounts)) / mean
	if cv >= 0.25 {
		t.Fatalf("P2C distribution CV = %.3f (>= 0.25), hits=%v", cv, hits)
	}

	// Batch claim: count=10 across 25 accounts -> k=8 distinct accounts with quotas [2,2,1,1,1,1,1,1].
	batchIDs, batchQuotas := picker.pickForClaimAt(10, nil, now)
	if len(batchIDs) != 8 || len(batchQuotas) != 8 {
		t.Fatalf("batch claim shard count = (%d,%d), want (8,8)", len(batchIDs), len(batchQuotas))
	}
	seen := make(map[int64]struct{}, 8)
	var sumQuota int32
	for i, id := range batchIDs {
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate account %d in batch pick: %v", id, batchIDs)
		}
		seen[id] = struct{}{}
		sumQuota += batchQuotas[i]
		wantQ := int32(1)
		if i < 2 {
			wantQ = 2
		}
		if batchQuotas[i] != wantQ {
			t.Fatalf("batchQuotas[%d] = %d, want %d (all=%v)", i, batchQuotas[i], wantQ, batchQuotas)
		}
	}
	if sumQuota != 10 {
		t.Fatalf("sumQuota = %d, want 10", sumQuota)
	}

	// Cold account avoidance and expiry recovery.
	smallPicker := newPoolAccountPicker()
	smallPicker.replaceSnapshot([]poolAccountCount{
		{accountID: 101, avail: 20},
		{accountID: 102, avail: 20},
	})
	smallPicker.markAccountColdAt(101, 5*time.Second, now)
	for i := 0; i < 10; i++ {
		ids, _ := smallPicker.pickForClaimAt(1, nil, now.Add(time.Second))
		if len(ids) != 1 || ids[0] != 102 {
			t.Fatalf("expected cold account 101 to be avoided, got %v", ids)
		}
	}
	// After 5s cold window expires, 101 becomes eligible again.
	batchIDs, _ = smallPicker.pickForClaimAt(2, nil, now.Add(6*time.Second))
	if len(batchIDs) != 2 {
		t.Fatalf("expected both accounts eligible after cold expiry, got %v", batchIDs)
	}
}

func TestClaimPoolSkipLockedContentionRetryAndBusy(t *testing.T) {
	origWindows := poolBusyRetryWindows
	poolBusyRetryWindows = [3][2]time.Duration{
		{1 * time.Millisecond, 2 * time.Millisecond},
		{1 * time.Millisecond, 2 * time.Millisecond},
		{1 * time.Millisecond, 2 * time.Millisecond},
	}
	t.Cleanup(func() { poolBusyRetryWindows = origWindows })

	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(10 * time.Minute))

	t.Run("recovers_on_retry_with_different_preferred_account", func(t *testing.T) {
		var attempts atomic.Int32
		var refreshCount atomic.Int32
		var triedMu sync.Mutex
		var triedAccounts []int64

		s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "GROUP BY m.account_id"):
				refreshCount.Add(1)
				return &stubRows{
					cols: []string{"account_id", "avail"},
					data: [][]driver.Value{
						{int64(11), int64(10)},
						{int64(22), int64(10)},
					},
				}, nil
			case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
				return &stubRows{
					cols: []string{"enabled", "expires_at", "project", "mode"},
					data: [][]driver.Value{{true, int64(0), "proj-retry", "exclusive"}},
				}, nil
			case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
				n := attempts.Add(1)
				prefIDs, _ := args[9].Value.([]int64)
				triedMu.Lock()
				if len(prefIDs) > 0 {
					triedAccounts = append(triedAccounts, prefIDs[0])
				}
				triedMu.Unlock()
				if n == 1 {
					// Simulate SKIP LOCKED returning 0 rows on first attempt.
					return &stubRows{
						cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
						data: [][]driver.Value{{nil, false, int64(0), int64(0), int64(0), nil}},
					}, nil
				}
				chosenAcct := int64(22)
				if len(prefIDs) > 0 {
					chosenAcct = prefIDs[0]
				}
				return &stubRows{
					cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
					data: [][]driver.Value{{nil, false, int64(501), int64(2), chosenAcct, []byte("old-501")}},
				}, nil
			case strings.Contains(q, "AND EXISTS (SELECT 1 FROM credential_publish_leases"):
				return &stubRows{cols: []string{"alias_id"}, data: nil}, nil
			case strings.Contains(q, "SELECT count(*) FROM ("):
				// Lock-free probe must have NO FOR SHARE / FOR UPDATE locks.
				if strings.Contains(q, "FOR SHARE") || strings.Contains(q, "FOR UPDATE") {
					t.Fatalf("lock-free probe must not take row locks:\n%s", q)
				}
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(q, "INSERT INTO pool_leases"):
				ids := args[0].Value.([]int64)
				leaseIDs := args[9].Value.([]string)
				return &stubRows{
					cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
					data: [][]driver.Value{
						{leaseIDs[0], ids[0], "recovered@icloud.com", "client-r", "proj-retry", "req-retry-001", "leased", "exclusive", nowTS, expTS, nowTS},
					},
				}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		})
		defer s.db.Close()

		leases, err := s.ClaimPool(context.Background(), "client-r", PoolClaim{
			RequestID:  "req-retry-001",
			Count:      1,
			TTLSeconds: 600,
		})
		if err != nil {
			t.Fatalf("ClaimPool retry should recover, got err=%v", err)
		}
		if len(leases) != 1 || leases[0].AliasID != 501 {
			t.Fatalf("unexpected leases after retry: %+v", leases)
		}
		if got := attempts.Load(); got != 2 {
			t.Fatalf("attempts = %d, want 2", got)
		}
		if got := refreshCount.Load(); got != 1 {
			t.Fatalf("picker refreshCount = %d, want 1 (cached across retries)", got)
		}
		triedMu.Lock()
		defer triedMu.Unlock()
		if len(triedAccounts) != 2 || triedAccounts[0] == triedAccounts[1] {
			t.Fatalf("retry must pick a different preferred account, tried=%v", triedAccounts)
		}
	})

	t.Run("returns_ErrPoolBusy_after_3_retries_when_pool_stays_contended", func(t *testing.T) {
		var attempts atomic.Int32
		s := newPoolClaimStubStore(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "GROUP BY m.account_id"):
				return &stubRows{
					cols: []string{"account_id", "avail"},
					data: [][]driver.Value{
						{int64(1), int64(5)},
						{int64(2), int64(5)},
						{int64(3), int64(5)},
						{int64(4), int64(5)},
					},
				}, nil
			case strings.Contains(q, "FROM pool_clients WHERE id=$1 FOR SHARE"):
				return &stubRows{
					cols: []string{"enabled", "expires_at", "project", "mode"},
					data: [][]driver.Value{{true, int64(0), "proj-busy", "exclusive"}},
				}, nil
			case strings.Contains(q, "healthy_candidates AS MATERIALIZED"):
				attempts.Add(1)
				return &stubRows{
					cols: []string{"fingerprint", "over_limit", "alias_id", "credential_version", "account_id", "api_key_hash"},
					data: [][]driver.Value{{nil, false, int64(0), int64(0), int64(0), nil}},
				}, nil
			case strings.Contains(q, "AND EXISTS (SELECT 1 FROM credential_publish_leases"):
				return &stubRows{cols: []string{"alias_id"}, data: nil}, nil
			case strings.Contains(q, "SELECT count(*) FROM ("):
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(2)}}}, nil
			default:
				return nil, fmt.Errorf("unexpected query: %s", q)
			}
		})
		defer s.db.Close()

		_, err := s.ClaimPool(context.Background(), "client-b", PoolClaim{
			RequestID:  "req-busy-retry",
			Count:      2,
			TTLSeconds: 600,
		})
		if !errors.Is(err, ErrPoolBusy) {
			t.Fatalf("contended claim err = %v, want ErrPoolBusy (never false ErrPoolEmpty)", err)
		}
		if got := attempts.Load(); got != 4 {
			t.Fatalf("attempts = %d, want 4 (1 initial + 3 retries)", got)
		}
	})
}

func TestPoolClaimRevision41MigrationAndPartialIndex(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var executed []string
	conn := &stubConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			executed = append(executed, query)
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	defer s.db.Close()

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := s.migratePoolMembersAccountID(context.Background(), tx); err != nil {
		t.Fatalf("migratePoolMembersAccountID failed: %v", err)
	}
	_ = tx.Rollback()

	joined := strings.Join(executed, "\n")
	for _, want := range []string{
		"ALTER TABLE pool_members ADD COLUMN IF NOT EXISTS account_id BIGINT",
		"UPDATE pool_members m",
		"ALTER TABLE pool_members ALTER COLUMN account_id SET NOT NULL",
		"BEFORE INSERT OR UPDATE OF alias_id, account_id ON pool_members",
		"AFTER UPDATE OF account_id ON aliases",
		"WHEN (OLD.account_id IS DISTINCT FROM NEW.account_id)",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Revision 41 migration missing %q", want)
		}
	}
	if strings.Contains(strings.ToUpper(joined), "CREATE INDEX CONCURRENTLY") {
		t.Fatal("Revision 41 transactional migration must NEVER run CREATE INDEX CONCURRENTLY")
	}

	foundIdx := false
	for _, idx := range additiveQueryIndexes {
		if idx.name == "pool_members_available_acct_alias_idx" {
			foundIdx = true
			if idx.definition != "ON pool_members(account_id, alias_id) WHERE state = 'available'" {
				t.Fatalf("unexpected index definition: %q", idx.definition)
			}
		}
	}
	if !foundIdx {
		t.Fatal("additiveQueryIndexes missing pool_members_available_acct_alias_idx")
	}
}

func TestPoolClaimActPoolLeaseReleaseAndCommitScopedInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	nowTS := timestamp(now)
	expTS := timestamp(now.Add(10 * time.Minute))

	newLeaseStore := func() *Store {
		return newPoolClaimStubStoreWithExec(now, func(q string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_leases l"):
				return &stubRows{
					cols: []string{"id", "alias_id", "address", "client_id", "project", "request_id", "state", "lease_mode", "created_at", "expires_at", "updated_at"},
					data: [][]driver.Value{
						{"lease-001", int64(301), "a301@icloud.com", "client-1", "proj-1", "req-001", "leased", "exclusive", nowTS, expTS, nowTS},
					},
				}, nil
			case strings.Contains(q, "SELECT account_id FROM aliases WHERE id="):
				return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(7)}}}, nil
			case strings.Contains(q, "SELECT enabled FROM accounts WHERE id="):
				return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(q, "FROM aliases al"):
				return &stubRows{
					cols: []string{
						"id", "account_id", "email", "address", "label",
						"group_id", "group_name", "api_key_hash",
						"api_key_prefix", "credential_mode", "credential_ciphertext", "imap_password_hash",
						"oauth_client_id", "refresh_token_hash", "credential_version",
						"mailbox_uid_validity", "mailbox_uid_next",
						"enabled", "last_sync_status", "last_sync_error",
						"last_synced_at", "last_accessed_at", "created_at", "updated_at",
						"latest_received_at", "account_disabled", "receive_revision",
						"receive_mode", "receiver_id",
					},
					data: [][]driver.Value{{
						int64(301), int64(7), "acct7@icloud.com", "a301@icloud.com", "lbl",
						nil, "", []byte("old-api-key-hash-32-bytes-000000"),
						"icm_old12345", domain.AliasCredentialModeV2, "enc-old", []byte("imap"),
						"cid-old", []byte("ref"), int64(2),
						int64(1), int64(1),
						true, domain.SyncStatusOK, "",
						nowTS, nowTS, nowTS, nowTS,
						nil, false, int64(1),
						domain.ReceiveModeIMAP, nil,
					}},
				}, nil
			case strings.Contains(q, "FROM pool_project_aliases"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM credential_publish_leases"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "to_regclass"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(q, "FROM pool_consumed_addresses"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			default:
				return nil, fmt.Errorf("unexpected query in ActPoolLease test: %s", q)
			}
		}, func(q string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		})
	}

	s := newLeaseStore()
	defer s.db.Close()

	lease, err := s.ActPoolLease(context.Background(), "lease-001", "client-1", "release", 0)
	if err != nil {
		t.Fatalf("ActPoolLease release failed: %v", err)
	}
	if lease.State != "released" || lease.AliasID != 301 {
		t.Fatalf("unexpected released lease: %+v", lease)
	}

	committed, err := s.ActPoolLease(context.Background(), "lease-001", "client-1", "commit", 0)
	if err != nil {
		t.Fatalf("ActPoolLease commit failed: %v", err)
	}
	if committed.State != "used" || committed.AliasID != 301 {
		t.Fatalf("unexpected committed lease: %+v", committed)
	}
}
