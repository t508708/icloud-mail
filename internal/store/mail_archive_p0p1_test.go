package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

type archiveTestConn struct {
	execFn   func(query string, args []driver.NamedValue) (driver.Result, error)
	queryFn  func(query string, args []driver.NamedValue) (driver.Rows, error)
	commitFn func() error
}

func (c *archiveTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *archiveTestConn) Close() error                        { return nil }
func (c *archiveTestConn) Begin() (driver.Tx, error) {
	return &archiveTestTx{commitFn: c.commitFn}, nil
}
func (c *archiveTestConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &archiveTestTx{commitFn: c.commitFn}, nil
}
func (c *archiveTestConn) CheckNamedValue(nv *driver.NamedValue) error {
	switch nv.Value.(type) {
	case []int64, []string:
		return nil
	}
	var err error
	nv.Value, err = driver.DefaultParameterConverter.ConvertValue(nv.Value)
	return err
}
func (c *archiveTestConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.execFn == nil {
		return driver.RowsAffected(1), nil
	}
	return c.execFn(query, args)
}
func (c *archiveTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.queryFn == nil {
		return &stubRows{}, nil
	}
	return c.queryFn(query, args)
}

type archiveTestTx struct {
	commitFn func() error
}

func (t *archiveTestTx) Commit() error {
	if t.commitFn != nil {
		return t.commitFn()
	}
	return nil
}
func (*archiveTestTx) Rollback() error { return nil }

type archiveTestConnector struct{ conn *archiveTestConn }

func (c archiveTestConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (archiveTestConnector) Driver() driver.Driver                          { return nil }

func newArchiveTestStore(conn *archiveTestConn, now time.Time) *Store {
	return &Store{
		db:                      sql.OpenDB(archiveTestConnector{conn: conn}),
		now:                     func() time.Time { return now },
		mailArchiveAccountLocks: make(map[int64]*archiveAccountLock),
	}
}

type capturedLogRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

type captureLogHandler struct {
	mu      sync.Mutex
	records []capturedLogRecord
}

func (h *captureLogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureLogHandler) Handle(_ context.Context, r slog.Record) error {
	attrs := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, capturedLogRecord{level: r.Level, msg: r.Message, attrs: attrs})
	h.mu.Unlock()
	return nil
}
func (h *captureLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureLogHandler) WithGroup(string) slog.Handler      { return h }

func TestMailArchivePolicyPersistenceAndConcurrentSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var savedJSON string
	var savedBy int64
	var governanceQueries int

	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(query, "FROM system_settings"):
				if savedJSON == "" {
					return nil, sql.ErrNoRows
				}
				return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{savedJSON}}}, nil
			case strings.Contains(query, "SUM(raw_content_bytes)"):
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(query, "FROM archived_messages"):
				governanceQueries++
				if strings.Contains(query, "COALESCE(SUM(CASE WHEN content_state='available' THEN 1 ELSE 0 END),0)") {
					return &stubRows{
						cols: []string{"bytes", "a", "e", "o", "m", "oldest"},
						data: [][]driver.Value{{int64(4096), int64(2), int64(1), int64(0), int64(0), nil}},
					}, nil
				}
				return &stubRows{
					cols: []string{"bytes", "total", "evicted"},
					data: [][]driver.Value{{int64(4096), int64(3), int64(1)}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(query, "INSERT INTO system_settings") {
				if args[0].Value != domain.SystemSettingKeyMailArchivePolicy {
					t.Fatalf("unexpected setting key: %v", args[0].Value)
				}
				savedJSON = args[1].Value.(string)
				savedBy = args[2].Value.(int64)
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(t.TempDir(), 256<<20)
	s.SetMailArchiveRetentionDays(14)

	loaded1, err := s.LoadMailArchivePolicy(context.Background(), s.mailArchiveDefaultSnapshot())
	if err != nil {
		t.Fatalf("LoadMailArchivePolicy fallback failed: %v", err)
	}
	if loaded1.DiskLimitBytes != 256<<20 || loaded1.DiskRetentionDays != 14 {
		t.Fatalf("unexpected fallback policy: %+v", loaded1)
	}
	// Repeating GET with ErrNoRows must keep UpdatedAt stable rather than ticking every call.
	s.now = func() time.Time { return now.Add(time.Minute) }
	loaded2, err := s.GetMailArchivePolicy(context.Background())
	if err != nil {
		t.Fatalf("GetMailArchivePolicy repeat failed: %v", err)
	}
	if !loaded2.UpdatedAt.Equal(loaded1.UpdatedAt) {
		t.Fatalf("expected stable UpdatedAt on ErrNoRows, got %v vs %v", loaded2.UpdatedAt, loaded1.UpdatedAt)
	}

	// Prime 45s ArchiveGovernance cache and archiveUsageKnown before SaveMailArchivePolicy.
	s.archiveUsageKnown.Store(true)
	if _, err := s.ArchiveGovernance(context.Background()); err != nil {
		t.Fatalf("first ArchiveGovernance failed: %v", err)
	}
	mu.Lock()
	queriesBeforeSave := governanceQueries
	mu.Unlock()
	// Second read must hit cache.
	if _, err := s.ArchiveGovernance(context.Background()); err != nil {
		t.Fatalf("cached ArchiveGovernance failed: %v", err)
	}
	mu.Lock()
	if governanceQueries != queriesBeforeSave {
		mu.Unlock()
		t.Fatalf("expected ArchiveGovernance 45s cache hit, queries jumped %d -> %d", queriesBeforeSave, governanceQueries)
	}
	mu.Unlock()

	autoOff := false
	zeroLimit := int64(0)
	metaDays := 60
	saved, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
		AutoCleanupEnabled:    &autoOff,
		DiskLimitBytes:        &zeroLimit,
		MetadataRetentionDays: &metaDays,
	}, 77)
	if err != nil {
		t.Fatalf("SaveMailArchivePolicy failed: %v", err)
	}
	if savedBy != 77 {
		t.Fatalf("expected system_settings.updated_by=77, got %d", savedBy)
	}
	if saved.AutoCleanupEnabled || saved.DiskLimitBytes != 0 || saved.MetadataRetentionDays != 60 || saved.DiskRetentionDays != 14 {
		t.Fatalf("unexpected saved policy: %+v", saved)
	}
	if s.archiveUsageKnown.Load() {
		t.Fatalf("SaveMailArchivePolicy must reset archiveUsageKnown")
	}
	// 45s cache must be invalidated immediately so ArchiveGovernance reflects DiskLimitBytes=0.
	govAfter, err := s.ArchiveGovernance(context.Background())
	if err != nil {
		t.Fatalf("ArchiveGovernance after save failed: %v", err)
	}
	if !govAfter.Configured || govAfter.MaxBytes != 0 {
		t.Fatalf("expected cache invalidated with configured=true max_bytes=0, got %+v", govAfter)
	}
	mu.Lock()
	if governanceQueries <= queriesBeforeSave {
		mu.Unlock()
		t.Fatalf("expected fresh governance query after SaveMailArchivePolicy invalidation")
	}
	mu.Unlock()

	// Partial persisted JSON must fall back to configured baseline defaults rather than zeroing fields.
	mu.Lock()
	savedJSON = `{"metadata_retention_days":90}`
	mu.Unlock()
	reloaded, err := s.GetMailArchivePolicy(context.Background())
	if err != nil {
		t.Fatalf("GetMailArchivePolicy partial JSON failed: %v", err)
	}
	if reloaded.DiskLimitBytes != 256<<20 || reloaded.DiskRetentionDays != 14 || reloaded.MetadataRetentionDays != 90 {
		t.Fatalf("partial persisted JSON should inherit baseline defaults: %+v", reloaded)
	}

	// Verify atomic.Pointer concurrent reads and writes remain race-free and consistent.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if id%2 == 0 {
					p := domain.DefaultMailArchivePolicy(int64(64+j%10)<<20, 10+j%5)
					s.setMailArchivePolicy(p)
				} else {
					snap := s.mailArchivePolicySnapshot()
					if snap.KeepLatestPerAlias < 1 {
						t.Errorf("corrupted policy snapshot: %+v", snap)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestMailArchiveDiskLimitZeroDisablesEvictionAndGovernance(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var queries []string
	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			queries = append(queries, query)
			if strings.Contains(query, "FROM unattributed_messages WHERE raw_content_path<>''") {
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(0)}}}, nil
			}
			if strings.Contains(query, "COALESCE(SUM(CASE WHEN content_state='available' THEN 1 ELSE 0 END),0)") {
				return &stubRows{
					cols: []string{"bytes", "a", "e", "o", "m", "oldest"},
					data: [][]driver.Value{{int64(12345), int64(5), int64(0), int64(0), int64(0), nil}},
				}, nil
			}
			return &stubRows{
				cols: []string{"bytes", "total", "evicted"},
				data: [][]driver.Value{{int64(12345), int64(5), int64(0)}},
			}, nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(t.TempDir(), 0)

	gov, err := s.ArchiveGovernance(context.Background())
	if err != nil {
		t.Fatalf("ArchiveGovernance failed: %v", err)
	}
	if !gov.Configured || gov.MaxBytes != 0 || gov.UsagePct != 0 || gov.UsedBytes != 12345 {
		t.Fatalf("expected configured=true max_bytes=0 usage_pct=0, got %+v", gov)
	}

	queries = nil
	if err := s.EnforceMailArchiveLimit(context.Background()); err != nil {
		t.Fatalf("EnforceMailArchiveLimit with limit=0 failed: %v", err)
	}
	if len(queries) != 0 {
		t.Fatalf("EnforceMailArchiveLimit with limit=0 must not query DB, got %d queries", len(queries))
	}
}

func TestClearEvictedSearchBodyOnlyClearsSearchBody(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	before := now.Add(-24 * time.Hour)
	calls := 0
	conn := &archiveTestConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			calls++
			lower := strings.ToLower(query)
			if strings.Contains(lower, "search_text") || strings.Contains(lower, "search_version") {
				t.Fatalf("ClearEvictedSearchBody must never touch search_text/search_version: %s", query)
			}
			for _, must := range []string{"content_state='evicted'", "search_body<>''", "for update skip locked", "set search_body=''"} {
				if !strings.Contains(lower, must) {
					t.Fatalf("expected %q in ClearEvictedSearchBody SQL: %s", must, query)
				}
			}
			if len(args) != 2 || args[0].Value != timestamp(before) || args[1].Value != int64(evictedSearchBodyBatchLimit) {
				t.Fatalf("unexpected args: %+v", args)
			}
			if calls == 1 {
				return driver.RowsAffected(500), nil
			}
			return driver.RowsAffected(0), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()

	if err := s.ClearEvictedSearchBody(context.Background(), before); err != nil {
		t.Fatalf("ClearEvictedSearchBody failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 bounded rounds, got %d", calls)
	}
}

func TestPruneTerminalBatchJobsFourStatesNanosecondsAndActiveItemsGuard(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	wantCutoff := timestamp(now.AddDate(0, 0, -90))
	calls := 0
	conn := &archiveTestConn{
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			calls++
			if !strings.Contains(query, "'completed','partial_failed','dead_letter','cancelled'") {
				t.Fatalf("expected exact 4 terminal batch_jobs states, got: %s", query)
			}
			if strings.Contains(query, "'failed'") {
				t.Fatalf("must not include non-existent 'failed' status: %s", query)
			}
			if !strings.Contains(query, "FOR UPDATE OF j SKIP LOCKED") {
				t.Fatalf("expected FOR UPDATE OF j SKIP LOCKED: %s", query)
			}
			if !strings.Contains(query, "FROM batch_job_items i") || !strings.Contains(query, "'pending','running','retry_wait'") {
				t.Fatalf("expected active child item guard: %s", query)
			}
			if len(args) != 5 || args[0].Value != wantCutoff || args[1].Value != wantCutoff ||
				args[2].Value != int64(batchJobPruneBatchLimit) || args[3].Value != wantCutoff || args[4].Value != wantCutoff {
				t.Fatalf("expected Unix nanosecond cutoff %d and batch limit, got %+v", wantCutoff, args)
			}
			if calls == 1 {
				return driver.RowsAffected(12), nil
			}
			return driver.RowsAffected(0), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()

	if err := s.PruneTerminalBatchJobs(context.Background(), 90); err != nil {
		t.Fatalf("PruneTerminalBatchJobs failed: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 rounds, got %d", calls)
	}
}

func TestPruneUnattributedMessagesOnlyResolvedAndDeleteAfterCommit(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()
	unreferencedRel := "quarantine/receiver-1-source-1/uidv-1/unreferenced.eml"
	referencedRel := "quarantine/receiver-1-source-1/uidv-1/referenced.eml"
	for _, rel := range []string{unreferencedRel, referencedRel} {
		full := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("raw-eml"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	committed := false
	deleteRound := 0
	var refCheckSQL string
	conn := &archiveTestConn{
		commitFn: func() error {
			// Files must NEVER be removed before DB commit succeeds.
			for _, rel := range []string{unreferencedRel, referencedRel} {
				if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel))); err != nil {
					t.Fatalf("file %s disappeared before commit: %v", rel, err)
				}
			}
			committed = true
			return nil
		},
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "pg_try_advisory_xact_lock"):
				return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(query, "DELETE FROM unattributed_messages"):
				deleteRound++
				if !strings.Contains(query, "status IN ('assigned','discarded')") || strings.Contains(query, "'pending'") {
					t.Fatalf("PruneUnattributedMessages must only delete assigned/discarded, never pending: %s", query)
				}
				if !strings.Contains(query, "resolved_at IS NOT NULL") || !strings.Contains(query, "resolved_at > 0") {
					t.Fatalf("expected resolved_at > 0 guard: %s", query)
				}
				if deleteRound == 1 {
					return &stubRows{
						cols: []string{"raw_content_path"},
						data: [][]driver.Value{{unreferencedRel}, {referencedRel}},
					}, nil
				}
				return &stubRows{cols: []string{"raw_content_path"}}, nil
			case strings.Contains(query, "archive_eviction_intents") && strings.Contains(query, "archive_file_gc_intents"):
				if !committed {
					t.Fatalf("file reference check and deletion must run strictly after commit")
				}
				refCheckSQL = query
				return &stubRows{
					cols: []string{"content_path"},
					data: [][]driver.Value{{referencedRel}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(archiveDir, 128<<20)
	s.archiveUsageKnown.Store(true)

	if err := s.PruneUnattributedMessages(context.Background(), 30); err != nil {
		t.Fatalf("PruneUnattributedMessages failed: %v", err)
	}
	for _, table := range []string{"archived_messages", "unattributed_messages", "archive_eviction_intents", "archive_file_gc_intents"} {
		if !strings.Contains(refCheckSQL, table) {
			t.Fatalf("missing table %s in 4-table unreferenced file check: %s", table, refCheckSQL)
		}
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(unreferencedRel))); !os.IsNotExist(err) {
		t.Fatalf("expected unreferenced file to be deleted after commit, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(referencedRel))); err != nil {
		t.Fatalf("expected referenced file to be preserved, err=%v", err)
	}
	if s.archiveUsageKnown.Load() {
		t.Fatalf("expected archiveUsageKnown reset after deleting files")
	}
}

func TestPruneArchivedMetadataDisabledByDefaultAndTripleExclusion(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	queryCount := 0
	var lockedAccounts []int64
	candidateRound := 0
	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			queryCount++
			switch {
			case strings.Contains(query, "SELECT m.account_id, am.alias_id, am.message_id"):
				candidateRound++
				for _, must := range []string{
					"lm.source_receiver_id = m.source_receiver_id",
					"lm.source_version = m.source_version",
					"lm.uid_validity = m.uid_validity",
					"lm.uid = m.upstream_uid",
					"lm.message_id = m.message_id",
					"lm.internal_date = m.internal_date",
					"FROM pool_webhook_deliveries wd",
					"wd.status IN ('pending', 'sending')",
					"ORDER BY am2.created_at DESC, am2.message_id DESC",
				} {
					if !strings.Contains(query, must) {
						t.Fatalf("PruneArchivedMetadata candidate SQL missing %q:\n%s", must, query)
					}
				}
				if strings.Contains(strings.ToUpper(query), "ROW_NUMBER()") {
					t.Fatalf("PruneArchivedMetadata must not use full-table ROW_NUMBER() window: %s", query)
				}
				if candidateRound == 1 {
					// Return out-of-order account IDs (20 then 10) to verify ascending lock order.
					return &stubRows{
						cols: []string{"account_id", "alias_id", "message_id"},
						data: [][]driver.Value{
							{int64(20), int64(201), int64(9001)},
							{int64(10), int64(101), int64(8001)},
						},
					}, nil
				}
				return &stubRows{cols: []string{"account_id", "alias_id", "message_id"}}, nil
			case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
				accID := args[0].Value.(int64)
				lockedAccounts = append(lockedAccounts, accID)
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(query, "DELETE FROM alias_messages am"):
				if !strings.Contains(query, "FOR UPDATE OF am SKIP LOCKED") || !strings.Contains(query, "RETURNING am.alias_id") {
					t.Fatalf("PruneArchivedMetadata delete SQL missing row lock / RETURNING: %s", query)
				}
				accID := args[2].Value.(int64)
				if accID == 10 {
					return &stubRows{cols: []string{"alias_id"}, data: [][]driver.Value{{int64(101)}}}, nil
				}
				return &stubRows{cols: []string{"alias_id"}, data: [][]driver.Value{{int64(201)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.mailboxCache.shared = &sharedMailboxEpoch{}
	s.archiveUsageKnown.Store(true)

	// Default 0 must be a complete no-op.
	if err := s.PruneArchivedMetadata(context.Background(), 0, 5); err != nil {
		t.Fatalf("PruneArchivedMetadata(0) failed: %v", err)
	}
	if queryCount != 0 {
		t.Fatalf("expected 0 DB queries when metadata_retention_days=0, got %d", queryCount)
	}

	epochBefore := s.mailboxCache.shared.epoch.Load()
	if err := s.PruneArchivedMetadata(context.Background(), 30, 5); err != nil {
		t.Fatalf("PruneArchivedMetadata(30, 5) failed: %v", err)
	}
	if len(lockedAccounts) != 2 || lockedAccounts[0] != 10 || lockedAccounts[1] != 20 {
		t.Fatalf("expected ascending account lock order [10 20], got %v", lockedAccounts)
	}
	if s.mailboxCache.shared.epoch.Load() <= epochBefore {
		t.Fatalf("expected alias hot cache invalidation after deleting alias_messages")
	}
	if s.archiveUsageKnown.Load() {
		t.Fatalf("expected InvalidateArchiveGovernance to reset archiveUsageKnown")
	}
}

func TestScanOrphanArchiveFilesRecursiveGuardsAndRecheck(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()
	outsideDir := t.TempDir()
	oldTime := now.Add(-7 * time.Hour)
	freshTime := now.Add(-2 * time.Hour)

	writeAged := func(path string, mt time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("eml-payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	orphanRel := "account-7/receiver-1-source-1/uidv-2/orphan-old.eml"
	freshRel := "account-7/receiver-1-source-1/uidv-2/fresh-2h.eml"
	referencedRel := "account-7/receiver-1-source-1/uidv-2/referenced.eml"
	nonEmlRel := "account-7/receiver-1-source-1/uidv-2/readme.txt"
	tmpRel := ".tmp/old.eml"
	quarantineRel := "quarantine/old.eml"
	leadingZeroRel := "account-01/old.eml"
	plusSignRel := "account-+1/old.eml"

	writeAged(filepath.Join(archiveDir, filepath.FromSlash(orphanRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(freshRel)), freshTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(referencedRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(nonEmlRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(tmpRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(quarantineRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(leadingZeroRel)), oldTime)
	writeAged(filepath.Join(archiveDir, filepath.FromSlash(plusSignRel)), oldTime)

	outsideFile := filepath.Join(outsideDir, "secret.eml")
	outsideSubFile := filepath.Join(outsideDir, "nested", "secret2.eml")
	writeAged(outsideFile, oldTime)
	writeAged(outsideSubFile, oldTime)
	if err := os.Symlink(outsideFile, filepath.Join(archiveDir, "account-7", "link-file.eml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "nested"), filepath.Join(archiveDir, "account-7", "link-dir")); err != nil {
		t.Fatal(err)
	}

	checkedRefs := make(map[string]bool)
	var fourTableSQL string
	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "pg_try_advisory_xact_lock"):
				return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(query, "archive_eviction_intents") && strings.Contains(query, "archive_file_gc_intents"):
				fourTableSQL = query
				rel := args[0].Value.(string)
				checkedRefs[rel] = true
				if rel == referencedRel {
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(1)}}}, nil
				}
				return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(archiveDir, 128<<20)
	s.archiveUsageKnown.Store(true)

	if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
		t.Fatalf("ScanOrphanArchiveFiles failed: %v", err)
	}
	for _, table := range []string{"archived_messages", "unattributed_messages", "archive_eviction_intents", "archive_file_gc_intents"} {
		if !strings.Contains(fourTableSQL, table) {
			t.Fatalf("expected 4-table check to include %s: %s", table, fourTableSQL)
		}
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(orphanRel))); !os.IsNotExist(err) {
		t.Fatalf("expected aged unreferenced orphan .eml to be removed, err=%v", err)
	}
	mustExist := []string{
		filepath.Join(archiveDir, filepath.FromSlash(freshRel)),
		filepath.Join(archiveDir, filepath.FromSlash(referencedRel)),
		filepath.Join(archiveDir, filepath.FromSlash(nonEmlRel)),
		filepath.Join(archiveDir, filepath.FromSlash(tmpRel)),
		filepath.Join(archiveDir, filepath.FromSlash(quarantineRel)),
		filepath.Join(archiveDir, filepath.FromSlash(leadingZeroRel)),
		filepath.Join(archiveDir, filepath.FromSlash(plusSignRel)),
		outsideFile,
		outsideSubFile,
	}
	for _, p := range mustExist {
		if _, err := os.Lstat(p); err != nil {
			t.Fatalf("expected %s to remain untouched, err=%v", p, err)
		}
	}
	if !checkedRefs[orphanRel] || !checkedRefs[referencedRel] || len(checkedRefs) != 2 {
		t.Fatalf("unexpected candidate set sent to 4-table check: %+v", checkedRefs)
	}
	if s.archiveUsageKnown.Load() {
		t.Fatalf("expected archiveUsageKnown reset after deleting orphan file")
	}
}

func TestApplyMailboxSyncUnlocksBeforeEnforceLimit(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	expectedVersion := now.Add(-time.Minute)
	var limitCalled atomic.Bool
	var relockSucceeded atomic.Bool
	limitDone := make(chan struct{}, 1)
	var s *Store

	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
				return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
			case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
			case strings.Contains(query, "SELECT EXISTS(") && strings.Contains(query, "FROM aliases"):
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
			case strings.Contains(query, "FROM aliases") && strings.Contains(query, "enabled = TRUE"):
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(11)}}}, nil
			case strings.Contains(query, "FROM imap_sync_states st"):
				return &stubRows{
					cols: []string{"uid_validity", "last_uid", "updated_at", "has_window"},
					data: [][]driver.Value{{int64(1), int64(5), timestamp(expectedVersion), false}},
				}, nil
			case strings.Contains(query, "nextval('archive_content_revision_seq')"):
				return &stubRows{cols: []string{"nextval"}, data: [][]driver.Value{{int64(256)}}}, nil
			case strings.Contains(query, "FROM pool_clients"):
				return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(query, "INSERT INTO alias_messages"):
				return &stubRows{cols: []string{"alias_id", "inserted", "may_exceed"}, data: [][]driver.Value{{int64(11), true, false}}}, nil
			case strings.Contains(query, "INSERT INTO archived_messages"):
				return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(101)}}}, nil
			case strings.Contains(query, "FROM archived_messages"):
				return &stubRows{}, nil
			case strings.Contains(query, "FROM account_self_heal h"):
				return &stubRows{
					cols: []string{"account_id", "state", "c", "p", "np", "lp", "ec", "u", "pt", "ps", "em"},
					data: [][]driver.Value{{int64(7), "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(now.Add(time.Second)), "", int64(0), "a@icloud.com"}},
				}, nil
			case strings.Contains(query, "FROM archive_file_gc_intents") && !strings.Contains(query, "FROM archived_messages"):
				limitCalled.Store(true)
				// Acquire the same account archive lock inside EnforceMailArchiveLimit.
				// If applyMailboxSync failed to release unlockArchive() first, this would deadlock.
				done := make(chan struct{})
				go func() {
					unlock := s.lockMailArchiveAccount(7)
					unlock()
					close(done)
				}()
				select {
				case <-done:
					relockSucceeded.Store(true)
				case <-time.After(time.Second):
					t.Error("deadlock detected: account archive lock was still held during EnforceMailArchiveLimit")
				}
				select {
				case limitDone <- struct{}{}:
				default:
				}
				return &stubRows{cols: []string{"id"}}, nil
			case strings.Contains(query, "FROM archive_eviction_intents"):
				return &stubRows{cols: []string{"message_id"}}, nil
			case strings.Contains(query, "COALESCE(SUM(content_bytes), 0)"):
				return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(1), nil
		},
	}
	s = newArchiveTestStore(conn, now)
	defer s.Close()
	s.ConfigureMailArchive(t.TempDir(), 64<<20)
	// Force EnforceMailArchiveLimit path by leaving archiveUsageKnown=false.
	s.archiveUsageKnown.Store(false)

	alias := domain.Alias{ID: 11, AccountID: 7, Address: "a@icloud.com", Enabled: true}
	emptyResult := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{
			AccountID:   7,
			UIDValidity: 1,
			LastUID:     6,
			UpdatedAt:   now,
		},
	}
	// Empty sync (addedBytes == 0) must not even wake async archive cleanup.
	if err := s.ApplyMailboxSync(context.Background(), 7, expectedVersion, []domain.Alias{alias}, emptyResult, now); err != nil {
		t.Fatalf("empty ApplyMailboxSync failed: %v", err)
	}
	if limitCalled.Load() {
		t.Fatalf("empty sync with addedBytes==0 must not trigger EnforceMailArchiveLimit")
	}

	// Sync with newly archived content (addedBytes > 0) triggers async cleanup after releasing account archive lock.
	withMailResult := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{
			AccountID:   7,
			UIDValidity: 1,
			LastUID:     7,
			UpdatedAt:   now,
		},
		ArchivedMessages: []domain.ArchivedMessage{{
			AccountID:    7,
			AliasIDs:     []int64{11},
			UIDValidity:  1,
			UID:          7,
			InternalDate: now,
			Subject:      "hello",
			RawMIME:      []byte("From: sender@example.com\r\nSubject: hello\r\n\r\nbody"),
		}},
	}
	if err := s.ApplyMailboxSync(context.Background(), 7, expectedVersion, []domain.Alias{alias}, withMailResult, now); err != nil {
		t.Fatalf("ApplyMailboxSync with archived message failed: %v", err)
	}
	select {
	case <-limitDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected async EnforceMailArchiveLimit to run after committed publish with addedBytes > 0")
	}
	if !limitCalled.Load() {
		t.Fatalf("expected EnforceMailArchiveLimit to run after committed publish")
	}
	if !relockSucceeded.Load() {
		t.Fatalf("expected account archive lock to be released before EnforceMailArchiveLimit")
	}

	// Also verify error path in currentArchiveSource releases account lock for both account and alias sync.
	errConn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			return nil, errors.New("boom source lookup")
		},
	}
	errStore := newArchiveTestStore(errConn, now)
	defer errStore.db.Close()
	msgResult := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{AccountID: 9, UIDValidity: 1, LastUID: 2, UpdatedAt: now},
		ArchivedMessages: []domain.ArchivedMessage{{
			AccountID:    9,
			AliasIDs:     []int64{19},
			UIDValidity:  1,
			UID:          2,
			MessageID:    "m-1",
			InternalDate: now,
		}},
	}
	alias9 := domain.Alias{ID: 19, AccountID: 9, Address: "b@icloud.com", Enabled: true}
	if err := errStore.ApplyMailboxSync(context.Background(), 9, expectedVersion, []domain.Alias{alias9}, msgResult, now); err == nil {
		t.Fatalf("expected error from currentArchiveSource")
	}
	if err := errStore.ApplyAliasMailboxSync(context.Background(), expectedVersion, alias9, msgResult, now); err == nil {
		t.Fatalf("expected error from currentArchiveSource in alias sync")
	}
	done := make(chan struct{})
	go func() {
		u := errStore.lockMailArchiveAccount(9)
		u()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("account archive lock leaked on error path")
	}
}

func TestMailboxSyncSkipBranchesRedactedLogging(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	expectedVersion := now.Add(-time.Minute)
	secretAlias := "sensitive-user@icloud.com"

	cases := []struct {
		name      string
		wantEvent string
		wantLevel slog.Level
		queryFn   func(query string, args []driver.NamedValue) (driver.Rows, error)
		result    domain.MailboxSyncResult
	}{
		{
			name:      "account_version_changed",
			wantEvent: "account_version_changed",
			wantLevel: slog.LevelDebug,
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			result: domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: 42, UIDValidity: 1, LastUID: 10, UpdatedAt: now}},
		},
		{
			name:      "enabled_aliases_changed",
			wantEvent: "enabled_aliases_changed",
			wantLevel: slog.LevelDebug,
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
				case strings.Contains(query, "FROM aliases"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(999)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			result: domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: 42, UIDValidity: 1, LastUID: 10, UpdatedAt: now}},
		},
		{
			name:      "cursor_behind",
			wantEvent: "cursor_behind",
			wantLevel: slog.LevelDebug,
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
				case strings.Contains(query, "FROM aliases"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "FROM imap_sync_states st"):
					return &stubRows{cols: []string{"uid_validity", "last_uid", "updated_at", "has_window"}, data: [][]driver.Value{{int64(1), int64(20), timestamp(expectedVersion), false}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			result: domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: 42, UIDValidity: 1, LastUID: 10, UpdatedAt: now}},
		},
		{
			name:      "uidvalidity_mismatch_without_reset",
			wantEvent: "uidvalidity_mismatch_without_reset",
			wantLevel: slog.LevelWarn,
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
				case strings.Contains(query, "FROM aliases"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "FROM imap_sync_states st"):
					return &stubRows{cols: []string{"uid_validity", "last_uid", "updated_at", "has_window"}, data: [][]driver.Value{{int64(2), int64(5), timestamp(expectedVersion), false}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			result: domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: 42, UIDValidity: 1, LastUID: 10, UpdatedAt: now}},
		},
		{
			name:      "missing_sync_state_without_reset",
			wantEvent: "missing_sync_state_without_reset",
			wantLevel: slog.LevelWarn,
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
				case strings.Contains(query, "FROM aliases"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(query, "FROM imap_sync_states st"):
					return nil, sql.ErrNoRows
				default:
					return &stubRows{}, nil
				}
			},
			result: domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: 42, UIDValidity: 1, LastUID: 10, UpdatedAt: now}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var enforceLimitHit bool
			conn := &archiveTestConn{
				queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
					if strings.Contains(query, "archive_file_gc_intents") {
						enforceLimitHit = true
					}
					return tc.queryFn(query, args)
				},
			}
			s := newArchiveTestStore(conn, now)
			defer s.db.Close()
			s.ConfigureMailArchive(t.TempDir(), 64<<20)
			handler := &captureLogHandler{}
			s.SetSlowQueryLogger(1000, slog.New(handler))

			alias := domain.Alias{ID: 1, AccountID: 42, Address: secretAlias, Enabled: true}
			if err := s.ApplyMailboxSync(context.Background(), 42, expectedVersion, []domain.Alias{alias}, tc.result, now); err != nil {
				t.Fatalf("expected nil on skip branch %s, got %v", tc.name, err)
			}
			if enforceLimitHit {
				t.Fatalf("skip branch %s must not trigger EnforceMailArchiveLimit", tc.name)
			}
			if len(handler.records) != 1 {
				t.Fatalf("expected 1 redacted skip log record for %s, got %d", tc.name, len(handler.records))
			}
			rec := handler.records[0]
			if rec.level != tc.wantLevel {
				t.Fatalf("skip branch %s level=%v, want %v", tc.name, rec.level, tc.wantLevel)
			}
			if rec.attrs["event"] != tc.wantEvent || rec.attrs["account_id"] != int64(42) || rec.attrs["operation"] != "apply_mailbox_sync" {
				t.Fatalf("unexpected log attrs for %s: %+v", tc.name, rec.attrs)
			}
			encoded, _ := json.Marshal(rec.attrs)
			if strings.Contains(rec.msg, secretAlias) || strings.Contains(string(encoded), secretAlias) {
				t.Fatalf("skip log leaked sensitive address: msg=%q attrs=%s", rec.msg, string(encoded))
			}
		})
	}
}

func TestArchiveMaintenanceThrottleAndManualPruneSerialization(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()
	orphanRel := "account-3/sub/orphan.eml"
	orphanFull := filepath.Join(archiveDir, filepath.FromSlash(orphanRel))
	if err := os.MkdirAll(filepath.Dir(orphanFull), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanFull, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-8 * time.Hour)
	if err := os.Chtimes(orphanFull, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "pg_try_advisory_xact_lock"):
				return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(query, "archive_eviction_intents") && strings.Contains(query, "archive_file_gc_intents"):
				return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(query, "COALESCE(SUM(CASE WHEN content_state = 'available' THEN content_bytes ELSE 0 END), 0)"):
				return &stubRows{cols: []string{"bytes", "total", "evicted"}, data: [][]driver.Value{{int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(query, "SUM(raw_content_bytes)"):
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(0)}}}, nil
			case strings.Contains(query, "COALESCE(SUM(content_bytes), 0)"):
				return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			return driver.RowsAffected(0), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	s.ConfigureMailArchive(archiveDir, 64<<20)

	// Rounds 1..5 must NOT run orphan scan; round 6 must remove the aged orphan file.
	for round := 1; round <= 5; round++ {
		_, _, _, ran, err := s.TryRunArchiveMaintenance(context.Background())
		if err != nil || !ran {
			t.Fatalf("round %d failed: ran=%v err=%v", round, ran, err)
		}
		if _, err := os.Stat(orphanFull); err != nil {
			t.Fatalf("orphan file was scanned too early on round %d: %v", round, err)
		}
	}
	_, _, _, ran, err := s.TryRunArchiveMaintenance(context.Background())
	if err != nil || !ran {
		t.Fatalf("round 6 failed: ran=%v err=%v", ran, err)
	}
	if _, err := os.Stat(orphanFull); !os.IsNotExist(err) {
		t.Fatalf("expected round 6 to trigger orphan scan and remove file, err=%v", err)
	}

	// Hold the maintenance gate and verify TryRun skips while RunManualArchivePrune honors ctx cancellation.
	if err := s.acquireArchiveMaintenanceLock(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _, _, ranWhileBusy, err := s.TryRunArchiveMaintenance(context.Background())
	if err != nil || ranWhileBusy {
		t.Fatalf("expected TryRunArchiveMaintenance to skip when busy, got ran=%v err=%v", ranWhileBusy, err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.RunManualArchivePrune(cancelCtx, 30, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected RunManualArchivePrune to honor canceled ctx while waiting, got %v", err)
	}
	s.releaseArchiveMaintenanceLock()

	// Once released, RunManualArchivePrune succeeds and resets archiveUsageKnown.
	s.archiveUsageKnown.Store(true)
	if _, _, err := s.RunManualArchivePrune(context.Background(), 30, now); err != nil {
		t.Fatalf("RunManualArchivePrune failed: %v", err)
	}
	if s.archiveUsageKnown.Load() {
		t.Fatalf("expected RunManualArchivePrune to invalidate governance cache and reset archiveUsageKnown")
	}
}

func TestArchiveMaintenanceUnattributedToggleRetentionAndSkipPending(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()
	pendingRel := "quarantine/receiver-1-source-1/uidv-1/pending.eml"
	resolvedRel := "quarantine/receiver-1-source-1/uidv-1/resolved-orphan.eml"
	oldTime := now.Add(-2 * time.Hour)
	for _, rel := range []string{pendingRel, resolvedRel} {
		full := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("quarantine-body"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	var (
		mu                   sync.Mutex
		cleanBodySQLs        []string
		cleanBodyCutoffs     []int64
		pruneUnattributedHit bool
	)
	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(query, "pg_try_advisory_xact_lock"):
				return &stubRows{cols: []string{"locked"}, data: [][]driver.Value{{true}}}, nil
			case strings.Contains(query, "DELETE FROM unattributed_messages"):
				pruneUnattributedHit = true
				return &stubRows{cols: []string{"raw_content_path"}}, nil
			case strings.Contains(query, "SELECT raw_content_path FROM unattributed_messages"):
				return &stubRows{cols: []string{"path"}, data: [][]driver.Value{{pendingRel}}}, nil
			case strings.Contains(query, "COALESCE(SUM(CASE WHEN content_state = 'available' THEN content_bytes ELSE 0 END), 0)"):
				return &stubRows{cols: []string{"bytes", "total", "evicted"}, data: [][]driver.Value{{int64(0), int64(0), int64(0)}}}, nil
			case strings.Contains(query, "SUM(raw_content_bytes)"):
				return &stubRows{cols: []string{"bytes"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			if strings.Contains(query, "UPDATE unattributed_messages SET raw_content_path=''") {
				cleanBodySQLs = append(cleanBodySQLs, query)
				if len(args) > 0 {
					if cutoff, ok := args[0].Value.(int64); ok {
						cleanBodyCutoffs = append(cleanBodyCutoffs, cutoff)
					}
				}
			}
			return driver.RowsAffected(0), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	if err := s.ConfigureMailArchive(archiveDir, 0); err != nil {
		t.Fatal(err)
	}

	// 1. AutoCleanupEnabled=false must skip both unattributed row pruning and body cleanup.
	policyOff := domain.DefaultMailArchivePolicy(0, 0)
	policyOff.AutoCleanupEnabled = false
	policyOff.UnattributedRetentionDays = 14
	policyOff.OrphanFileGCEnabled = false
	policyOff.ClearEvictedSearchBody = false
	s.setMailArchivePolicy(policyOff)

	if _, _, _, err := s.RunArchiveMaintenance(context.Background()); err != nil {
		t.Fatalf("RunArchiveMaintenance(auto_cleanup=false) failed: %v", err)
	}
	mu.Lock()
	if pruneUnattributedHit || len(cleanBodySQLs) != 0 {
		mu.Unlock()
		t.Fatalf("expected unattributed cleanup skipped when auto_cleanup_enabled=false, prune=%v sqls=%d", pruneUnattributedHit, len(cleanBodySQLs))
	}
	mu.Unlock()
	for _, rel := range []string{pendingRel, resolvedRel} {
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected quarantine file %s preserved when auto_cleanup_enabled=false, err=%v", rel, err)
		}
	}

	// 2. AutoCleanupEnabled=true must honor policy.UnattributedRetentionDays (14d) and exclude pending rows.
	policyOn := policyOff
	policyOn.AutoCleanupEnabled = true
	s.setMailArchivePolicy(policyOn)

	if _, _, _, err := s.RunArchiveMaintenance(context.Background()); err != nil {
		t.Fatalf("RunArchiveMaintenance(auto_cleanup=true) failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !pruneUnattributedHit {
		t.Fatalf("expected PruneUnattributedMessages to run when auto_cleanup_enabled=true")
	}
	if len(cleanBodySQLs) != 1 || len(cleanBodyCutoffs) != 1 {
		t.Fatalf("expected 1 cleanUnattributedArchive SQL execution, got sqls=%d cutoffs=%d", len(cleanBodySQLs), len(cleanBodyCutoffs))
	}
	if !strings.Contains(cleanBodySQLs[0], "status<>'pending'") {
		t.Fatalf("cleanUnattributedArchive SQL must exclude pending rows: %s", cleanBodySQLs[0])
	}
	wantCutoff := timestamp(now.Add(-14 * 24 * time.Hour))
	if cleanBodyCutoffs[0] != wantCutoff {
		t.Fatalf("expected cleanUnattributedArchive cutoff %d (14d), got %d", wantCutoff, cleanBodyCutoffs[0])
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(pendingRel))); err != nil {
		t.Fatalf("expected referenced pending quarantine body to be preserved, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(resolvedRel))); !os.IsNotExist(err) {
		t.Fatalf("expected unreferenced quarantine body to be deleted when enabled, err=%v", err)
	}
}

func TestMailArchivePolicyConcurrentSaveNotOverwrittenByStaleRead(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	savedJSON := `{"disk_retention_days":14}`

	blockNextRead := atomic.Bool{}
	readBlockedCh := make(chan struct{})
	releaseReadCh := make(chan struct{})
	var readBlockedOnce sync.Once

	blockNextWrite := atomic.Bool{}
	writeBlockedCh := make(chan struct{})
	releaseWriteCh := make(chan struct{})
	var writeBlockedOnce sync.Once

	var saveExecCount atomic.Int32
	var readQueryCount atomic.Int32

	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "FROM system_settings") {
				readQueryCount.Add(1)
				if blockNextRead.CompareAndSwap(true, false) {
					readBlockedOnce.Do(func() { close(readBlockedCh) })
					<-releaseReadCh
				}
				mu.Lock()
				raw := savedJSON
				mu.Unlock()
				return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{raw}}}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO system_settings") {
				if blockNextWrite.CompareAndSwap(true, false) {
					writeBlockedOnce.Do(func() { close(writeBlockedCh) })
					<-releaseWriteCh
				}
				mu.Lock()
				savedJSON = args[1].Value.(string)
				mu.Unlock()
				saveExecCount.Add(1)
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	if err := s.ConfigureMailArchive(t.TempDir(), 256<<20); err != nil {
		t.Fatal(err)
	}
	s.SetMailArchiveRetentionDays(14)

	// Scenario 1: A slow concurrent GetMailArchivePolicy holds the mutex while SaveMailArchivePolicy waits,
	// so the read finishes with 14 BEFORE Save runs and cannot overwrite the saved value 60 afterward.
	blockNextRead.Store(true)
	readDone := make(chan error, 1)
	go func() {
		_, err := s.GetMailArchivePolicy(context.Background())
		readDone <- err
	}()
	<-readBlockedCh

	saveDone := make(chan error, 1)
	days60 := 60
	go func() {
		_, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
			DiskRetentionDays: &days60,
		}, 101)
		saveDone <- err
	}()
	time.Sleep(30 * time.Millisecond)
	if saveExecCount.Load() != 0 {
		t.Fatalf("SaveMailArchivePolicy must serialize behind in-flight policy read")
	}
	close(releaseReadCh)
	if err := <-readDone; err != nil {
		t.Fatalf("concurrent GetMailArchivePolicy failed: %v", err)
	}
	if err := <-saveDone; err != nil {
		t.Fatalf("concurrent SaveMailArchivePolicy failed: %v", err)
	}
	if got := s.mailArchivePolicySnapshot().DiskRetentionDays; got != 60 {
		t.Fatalf("expected snapshot DiskRetentionDays=60 after serialized save, got %d", got)
	}

	// Scenario 2: A concurrent GetMailArchivePolicy arriving during SaveMailArchivePolicy waits until
	// the DB write and pointer update complete, observing 90 rather than re-applying stale 60.
	blockNextWrite.Store(true)
	save2Done := make(chan error, 1)
	days90 := 90
	go func() {
		_, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
			DiskRetentionDays: &days90,
		}, 102)
		save2Done <- err
	}()
	<-writeBlockedCh

	readsBefore := readQueryCount.Load()
	read2Res := make(chan domain.MailArchivePolicy, 1)
	read2Err := make(chan error, 1)
	go func() {
		p, err := s.GetMailArchivePolicy(context.Background())
		read2Res <- p
		read2Err <- err
	}()
	time.Sleep(30 * time.Millisecond)
	if readQueryCount.Load() != readsBefore {
		t.Fatalf("GetMailArchivePolicy must wait while SaveMailArchivePolicy holds lock")
	}
	close(releaseWriteCh)
	if err := <-save2Done; err != nil {
		t.Fatalf("second SaveMailArchivePolicy failed: %v", err)
	}
	if err := <-read2Err; err != nil {
		t.Fatalf("second GetMailArchivePolicy failed: %v", err)
	}
	gotRead := <-read2Res
	if gotRead.DiskRetentionDays != 90 || s.mailArchivePolicySnapshot().DiskRetentionDays != 90 {
		t.Fatalf("expected concurrent read and snapshot to observe DiskRetentionDays=90, got read=%d snap=%d",
			gotRead.DiskRetentionDays, s.mailArchivePolicySnapshot().DiskRetentionDays)
	}
}

func TestScanOrphanArchiveFilesCursorAdvancesAndWraps(t *testing.T) {
	prevMaxScan := orphanArchiveMaxScan
	orphanArchiveMaxScan = 2
	defer func() { orphanArchiveMaxScan = prevMaxScan }()

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	archiveDir := t.TempDir()
	oldTime := now.Add(-8 * time.Hour)

	writeAged := func(rel string) {
		t.Helper()
		full := filepath.Join(archiveDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("eml"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}

	rel1 := "account-7/sub/01-ref.eml"
	rel2 := "account-7/sub/02-ref.eml"
	rel3 := "account-7/sub/03-orphan.eml"
	rel4 := "account-8/sub/04-orphan.eml"
	for _, rel := range []string{rel1, rel2, rel3, rel4} {
		writeAged(rel)
	}

	var mu sync.Mutex
	referenced := map[string]bool{
		rel1: true,
		rel2: true,
	}
	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(query, "archive_eviction_intents") && strings.Contains(query, "archive_file_gc_intents"):
				rel := args[0].Value.(string)
				mu.Lock()
				isRef := referenced[rel]
				mu.Unlock()
				if isRef {
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(1)}}}, nil
				}
				return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
	}
	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	if err := s.ConfigureMailArchive(archiveDir, 64<<20); err != nil {
		t.Fatal(err)
	}

	// Round 1: hits orphanArchiveMaxScan=2 after rel1 and rel2, saving cursor at rel2.
	if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
		t.Fatalf("round 1 ScanOrphanArchiveFiles failed: %v", err)
	}
	if s.orphanArchiveCursor != rel2 {
		t.Fatalf("expected cursor after round 1 to be %q, got %q", rel2, s.orphanArchiveCursor)
	}
	for _, rel := range []string{rel1, rel2, rel3, rel4} {
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected %s to still exist after round 1, err=%v", rel, err)
		}
	}

	// Round 2: skips <= rel2 without skipping parent dirs, removes rel3 (same dir) and rel4 (next account dir),
	// reaches end of walk, and wraps cursor back to "".
	if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
		t.Fatalf("round 2 ScanOrphanArchiveFiles failed: %v", err)
	}
	if s.orphanArchiveCursor != "" {
		t.Fatalf("expected cursor to wrap to empty string after reaching end, got %q", s.orphanArchiveCursor)
	}
	for _, rel := range []string{rel3, rel4} {
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("expected orphan %s to be deleted in round 2, err=%v", rel, err)
		}
	}
	for _, rel := range []string{rel1, rel2} {
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected referenced %s to remain after round 2, err=%v", rel, err)
		}
	}

	// Round 3: after wraparound, an early file that became unreferenced is visited and removed again.
	mu.Lock()
	delete(referenced, rel1)
	mu.Unlock()
	if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
		t.Fatalf("round 3 ScanOrphanArchiveFiles failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel1))); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be scanned and deleted after cursor wraparound, err=%v", rel1, err)
	}
	if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel2))); err != nil {
		t.Fatalf("expected %s to remain referenced in round 3, err=%v", rel2, err)
	}
	if s.orphanArchiveCursor != "" {
		t.Fatalf("expected cursor to stay empty after full wraparound scan, got %q", s.orphanArchiveCursor)
	}
}

func TestScanOrphanArchiveFilesSegmentOrderAndResilientCursor(t *testing.T) {
	prevMaxScan := orphanArchiveMaxScan
	prevMaxDelete := orphanArchiveMaxDelete
	defer func() {
		orphanArchiveMaxScan = prevMaxScan
		orphanArchiveMaxDelete = prevMaxDelete
	}()

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	oldTime := now.Add(-8 * time.Hour)

	// Part 1: Segment-wise cursor comparison must NOT skip sibling "sub-1" after stopping inside "sub"
	// even though '-' (45) < '/' (47) in flat string ordering.
	t.Run("segment_order_does_not_skip_hyphenated_sibling_dir", func(t *testing.T) {
		orphanArchiveMaxScan = 2
		orphanArchiveMaxDelete = 200
		archiveDir := t.TempDir()
		writeAged := func(rel string) {
			t.Helper()
			full := filepath.Join(archiveDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("eml"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(full, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
		rel1 := "account-7/sub/01-ref.eml"
		rel2 := "account-7/sub/02-ref.eml"
		relSibling := "account-7/sub-1/01-orphan.eml"
		for _, rel := range []string{rel1, rel2, relSibling} {
			writeAged(rel)
		}
		referenced := map[string]bool{rel1: true, rel2: true}
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(query, "archive_eviction_intents"):
					if referenced[args[0].Value.(string)] {
						return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(1)}}}, nil
					}
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		if err := s.ConfigureMailArchive(archiveDir, 64<<20); err != nil {
			t.Fatal(err)
		}

		if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
			t.Fatalf("round 1 failed: %v", err)
		}
		if s.orphanArchiveCursor != rel2 {
			t.Fatalf("expected cursor=%q after round 1, got %q", rel2, s.orphanArchiveCursor)
		}
		if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
			t.Fatalf("round 2 failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(relSibling))); !os.IsNotExist(err) {
			t.Fatalf("expected sibling orphan %s to be deleted in round 2 (not skipped by '-'<'/'), err=%v", relSibling, err)
		}
	})

	// Part 2: A single candidate DB error must not stall subsequent candidates, and hitting
	// orphanArchiveMaxDelete early must anchor cursor at processedLast (not lastScanned/empty).
	t.Run("single_failure_does_not_stall_and_max_delete_anchors_cursor", func(t *testing.T) {
		orphanArchiveMaxScan = 10
		orphanArchiveMaxDelete = 1
		archiveDir := t.TempDir()
		writeAged := func(rel string) {
			t.Helper()
			full := filepath.Join(archiveDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte("eml"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(full, oldTime, oldTime); err != nil {
				t.Fatal(err)
			}
		}
		relFail := "account-7/sub/01-fail.eml"
		relDel1 := "account-7/sub/02-ok.eml"
		relDel2 := "account-7/sub/03-next.eml"
		for _, rel := range []string{relFail, relDel1, relDel2} {
			writeAged(rel)
		}
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(query, "archive_eviction_intents"):
					rel := args[0].Value.(string)
					if rel == relFail {
						return nil, errors.New("simulated candidate db failure")
					}
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		if err := s.ConfigureMailArchive(archiveDir, 64<<20); err != nil {
			t.Fatal(err)
		}

		// Round 1: relFail fails (recorded), loop continues and deletes relDel1, hits maxDelete=1 before relDel2,
		// and anchors cursor at relDel1 so relDel2 is processed next without repeating relFail.
		err := s.ScanOrphanArchiveFiles(context.Background())
		if err == nil || !strings.Contains(err.Error(), "simulated candidate db failure") {
			t.Fatalf("expected recorded candidate failure, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(relDel1))); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s to be deleted despite earlier candidate failure, err=%v", relDel1, statErr)
		}
		if _, statErr := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(relDel2))); statErr != nil {
			t.Fatalf("expected %s to remain for next round due to maxDelete=1, err=%v", relDel2, statErr)
		}
		if s.orphanArchiveCursor != relDel1 {
			t.Fatalf("expected cursor anchored at processedLast=%q on early maxDelete stop, got %q", relDel1, s.orphanArchiveCursor)
		}

		// Round 2: resumes past relDel1, deletes relDel2 without hitting relFail, and wraps cursor to "".
		if err := s.ScanOrphanArchiveFiles(context.Background()); err != nil {
			t.Fatalf("round 2 failed: %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(relDel2))); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s to be deleted in round 2, err=%v", relDel2, statErr)
		}
		if s.orphanArchiveCursor != "" {
			t.Fatalf("expected cursor to wrap to empty after round 2, got %q", s.orphanArchiveCursor)
		}
	})
}

func waitForGoroutineBlockedInArchiveUsageLock(t *testing.T, timeout time.Duration) {
	t.Helper()
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		n := runtime.Stack(buf, true)
		for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(stack, "sync.(*Mutex).Lock") &&
				strings.Contains(stack, "(*Store).EnforceMailArchiveLimit") {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for EnforceMailArchiveLimit goroutine to block on archiveUsageMu.Lock")
}

func waitForArchivePolicyWriterQueued(t *testing.T, s *Store, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !s.archiveEvictPolicyMu.TryRLock() {
			return
		}
		s.archiveEvictPolicyMu.RUnlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for SaveMailArchivePolicy writer to queue on archiveEvictPolicyMu")
}

func TestEnforceMailArchiveLimitConcurrentPolicyChange(t *testing.T) {
	now := time.Date(2026, 12, 23, 8, 30, 0, 0, time.UTC)
	const (
		initialLimitBytes int64 = 64 << 20
		raisedLimitBytes  int64 = 256 << 20
		itemSizeBytes     int64 = 80 << 20
		totalUsedBytes    int64 = 160 << 20 // Deleting item 1 leaves 80 MiB > 64 MiB, forcing item 2 check.
	)

	t.Run("rereads_updated_policy_after_acquiring_usage_lock", func(t *testing.T) {
		for _, tc := range []struct {
			name            string
			newLimit        int64
			wantSumQueries  int
			wantCandQueries int
			wantUsageKnown  bool
			wantUsedBytes   int64
		}{
			{name: "disabled_to_zero", newLimit: 0, wantSumQueries: 0, wantCandQueries: 0, wantUsageKnown: false, wantUsedBytes: 0},
			{name: "raised_above_usage", newLimit: raisedLimitBytes, wantSumQueries: 1, wantCandQueries: 0, wantUsageKnown: true, wantUsedBytes: totalUsedBytes},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var savedJSON string
				var sumQueries, candQueries, evictionExecs int
				conn := &archiveTestConn{
					queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
						mu.Lock()
						defer mu.Unlock()
						switch {
						case strings.Contains(query, "FROM system_settings"):
							if savedJSON == "" {
								return nil, sql.ErrNoRows
							}
							return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{savedJSON}}}, nil
						case strings.Contains(query, "SUM(content_bytes)"):
							sumQueries++
							return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{totalUsedBytes}}}, nil
						case strings.Contains(query, "candidates ORDER BY internal_date"):
							candQueries++
							return &stubRows{cols: []string{"id", "account_id", "content_path", "content_bytes", "kind", "content_version", "content_sha256", "synced_at", "alias_links"}}, nil
						default:
							return &stubRows{}, nil
						}
					},
					execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
						mu.Lock()
						defer mu.Unlock()
						switch {
						case strings.Contains(query, "INSERT INTO system_settings"):
							savedJSON = args[1].Value.(string)
						case strings.Contains(query, "archive_eviction_intents") || strings.Contains(query, "UPDATE unattributed_messages"):
							evictionExecs++
						}
						return driver.RowsAffected(1), nil
					},
				}
				s := newArchiveTestStore(conn, now)
				defer s.db.Close()
				if err := s.ConfigureMailArchive(t.TempDir(), initialLimitBytes); err != nil {
					t.Fatal(err)
				}

				// Hold archiveUsageMu and start the public EnforceMailArchiveLimit so it passes
				// the initial non-zero fast-path check and actually blocks on archiveUsageMu.Lock.
				s.archiveUsageMu.Lock()
				queuedDone := make(chan error, 1)
				go func() {
					queuedDone <- s.EnforceMailArchiveLimit(context.Background())
				}()
				waitForGoroutineBlockedInArchiveUsageLock(t, 2*time.Second)
				select {
				case err := <-queuedDone:
					s.archiveUsageMu.Unlock()
					t.Fatalf("queued EnforceMailArchiveLimit returned before archiveUsageMu was released (err=%v)", err)
				default:
				}

				newLimit := tc.newLimit
				if _, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
					DiskLimitBytes: &newLimit,
				}, 7); err != nil {
					s.archiveUsageMu.Unlock()
					t.Fatalf("SaveMailArchivePolicy failed: %v", err)
				}
				s.archiveUsageMu.Unlock()

				if err := <-queuedDone; err != nil {
					t.Fatalf("queued EnforceMailArchiveLimit failed: %v", err)
				}
				mu.Lock()
				gotSum, gotCand, gotEvicts := sumQueries, candQueries, evictionExecs
				mu.Unlock()
				if gotSum != tc.wantSumQueries || gotCand != tc.wantCandQueries || gotEvicts != 0 {
					t.Fatalf("expected sum=%d cand=%d evicts=0 after lock-recheck, got sum=%d cand=%d evicts=%d",
						tc.wantSumQueries, tc.wantCandQueries, gotSum, gotCand, gotEvicts)
				}
				if s.archiveUsageKnown.Load() != tc.wantUsageKnown {
					t.Fatalf("expected archiveUsageKnown=%v, got %v", tc.wantUsageKnown, s.archiveUsageKnown.Load())
				}
				if tc.wantUsageKnown && s.archiveUsedBytes.Load() != tc.wantUsedBytes {
					t.Fatalf("expected archiveUsedBytes=%d, got %d", tc.wantUsedBytes, s.archiveUsedBytes.Load())
				}
			})
		}
	})

	t.Run("mid_eviction_policy_save_waits_and_stops_old_run", func(t *testing.T) {
		zeroLimit := int64(0)
		raisedLimit := raisedLimitBytes
		retentionDays := 14
		for _, tc := range []struct {
			name  string
			input domain.MailArchivePolicyInput
		}{
			{name: "disable_limit_to_zero", input: domain.MailArchivePolicyInput{DiskLimitBytes: &zeroLimit}},
			{name: "raise_limit_above_usage", input: domain.MailArchivePolicyInput{DiskLimitBytes: &raisedLimit}},
			{name: "keep_limit_change_retention_days", input: domain.MailArchivePolicyInput{DiskRetentionDays: &retentionDays}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				archiveDir := t.TempDir()
				rel1 := "account-1/msg-1.eml"
				rel2 := "account-1/msg-2.eml"
				for _, rel := range []string{rel1, rel2} {
					full := filepath.Join(archiveDir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(strings.Repeat("a", 60)), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				item1InEviction := make(chan struct{})
				releaseItem1 := make(chan struct{})
				savePersisted := make(chan struct{})
				var item1Once, saveOnce sync.Once

				var mu sync.Mutex
				var savedJSON string
				var evictedIDs []int64
				usedBytes := totalUsedBytes

				conn := &archiveTestConn{
					queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
						mu.Lock()
						defer mu.Unlock()
						switch {
						case strings.Contains(query, "FROM system_settings"):
							if savedJSON == "" {
								return nil, sql.ErrNoRows
							}
							return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{savedJSON}}}, nil
						case strings.Contains(query, "SUM(content_bytes)"):
							return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{usedBytes}}}, nil
						case strings.Contains(query, "candidates ORDER BY internal_date"):
							return &stubRows{
								cols: []string{"id", "account_id", "content_path", "content_bytes", "kind", "content_version", "content_sha256", "synced_at", "alias_links"},
								data: [][]driver.Value{
									{int64(1), int64(1), rel1, itemSizeBytes, int64(0), int64(1), "sha1", int64(100), int64(1)},
									{int64(2), int64(1), rel2, itemSizeBytes, int64(0), int64(1), "sha2", int64(101), int64(1)},
								},
							}, nil
						case strings.Contains(query, "FROM accounts WHERE id ="):
							return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
						case strings.Contains(query, "SELECT 1 FROM archive_eviction_intents"):
							return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{int64(1)}}}, nil
						case strings.Contains(query, "SELECT content_version,content_path,content_bytes,content_sha256 FROM archive_eviction_intents"):
							id := args[0].Value.(int64)
							if id == 1 {
								return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel1, itemSizeBytes, "sha1"}}}, nil
							}
							return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel2, itemSizeBytes, "sha2"}}}, nil
						case strings.Contains(query, "SELECT account_id,content_version FROM archive_file_gc_intents"):
							return &stubRows{cols: []string{"account_id", "content_version"}, data: [][]driver.Value{{int64(1), int64(1)}}}, nil
						case strings.Contains(query, "SELECT (SELECT COUNT(*) FROM archived_messages WHERE content_path="):
							return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
						case strings.Contains(query, "SELECT account_id FROM archived_messages WHERE id ="):
							return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(1)}}}, nil
						default:
							return &stubRows{}, nil
						}
					},
					execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
						switch {
						case strings.Contains(query, "INSERT INTO system_settings"):
							mu.Lock()
							savedJSON = args[1].Value.(string)
							mu.Unlock()
							saveOnce.Do(func() { close(savePersisted) })
							return driver.RowsAffected(1), nil
						case strings.Contains(query, "INSERT INTO archive_eviction_intents"):
							id := args[1].Value.(int64)
							mu.Lock()
							evictedIDs = append(evictedIDs, id)
							mu.Unlock()
							if id == 1 {
								item1Once.Do(func() { close(item1InEviction) })
								<-releaseItem1
							}
							return driver.RowsAffected(1), nil
						case strings.Contains(query, "UPDATE archived_messages SET content_path='',content_sha256='',content_state='evicted'"):
							mu.Lock()
							usedBytes -= itemSizeBytes
							mu.Unlock()
							return driver.RowsAffected(1), nil
						default:
							return driver.RowsAffected(1), nil
						}
					},
				}
				s := newArchiveTestStore(conn, now)
				defer s.db.Close()
				if err := s.ConfigureMailArchive(archiveDir, initialLimitBytes); err != nil {
					t.Fatal(err)
				}

				genBefore := s.mailArchivePolicyGen.Load()

				evictDone := make(chan error, 1)
				go func() {
					evictDone <- s.EnforceMailArchiveLimit(context.Background())
				}()

				<-item1InEviction

				saveDone := make(chan error, 1)
				input := tc.input
				go func() {
					_, err := s.SaveMailArchivePolicy(context.Background(), input, 11)
					saveDone <- err
				}()

				<-savePersisted
				// Wait until SaveMailArchivePolicy's writer is deterministically queued on
				// archiveEvictPolicyMu.Lock before releasing item 1.
				waitForArchivePolicyWriterQueued(t, s, 2*time.Second)
				select {
				case err := <-saveDone:
					t.Fatalf("SaveMailArchivePolicy returned before in-flight candidate eviction completed (err=%v)", err)
				default:
				}

				close(releaseItem1)

				if err := <-saveDone; err != nil {
					t.Fatalf("SaveMailArchivePolicy failed: %v", err)
				}
				if err := <-evictDone; err != nil {
					t.Fatalf("EnforceMailArchiveLimit failed: %v", err)
				}
				if gotGen := s.mailArchivePolicyGen.Load(); gotGen != genBefore+1 {
					t.Fatalf("expected mailArchivePolicyGen to increment %d -> %d, got %d", genBefore, genBefore+1, gotGen)
				}

				mu.Lock()
				gotEvicted := append([]int64(nil), evictedIDs...)
				mu.Unlock()
				if len(gotEvicted) != 1 || gotEvicted[0] != 1 {
					t.Fatalf("expected old eviction run to stop after item 1 once policy changed, got evicted IDs %v", gotEvicted)
				}
				if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel1))); !os.IsNotExist(err) {
					t.Fatalf("expected item 1 file to be removed before policy save completed, err=%v", err)
				}
				if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel2))); err != nil {
					t.Fatalf("expected item 2 file to remain intact after policy change, err=%v", err)
				}
				if s.archiveUsageKnown.Load() {
					t.Fatalf("aborted eviction run must not mark archiveUsageKnown=true")
				}
			})
		}
	})

	t.Run("mid_eviction_policy_save_stops_unattributed_candidates", func(t *testing.T) {
		archiveDir := t.TempDir()
		rel1 := "quarantine/r1/u1.eml"
		rel2 := "quarantine/r1/u2.eml"
		for _, rel := range []string{rel1, rel2} {
			full := filepath.Join(archiveDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(strings.Repeat("u", 60)), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		item1InEviction := make(chan struct{})
		releaseItem1 := make(chan struct{})
		savePersisted := make(chan struct{})
		var item1Once, saveOnce sync.Once

		var mu sync.Mutex
		var savedJSON string
		var evictedUnattr []int64

		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case strings.Contains(query, "FROM system_settings"):
					if savedJSON == "" {
						return nil, sql.ErrNoRows
					}
					return &stubRows{cols: []string{"value_json"}, data: [][]driver.Value{{savedJSON}}}, nil
				case strings.Contains(query, "SUM(content_bytes)"):
					return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{totalUsedBytes}}}, nil
				case strings.Contains(query, "candidates ORDER BY internal_date"):
					return &stubRows{
						cols: []string{"id", "account_id", "content_path", "content_bytes", "kind", "content_version", "content_sha256", "synced_at", "alias_links"},
						data: [][]driver.Value{
							{int64(10), int64(0), rel1, itemSizeBytes, int64(1), int64(0), "usha1", int64(0), int64(0)},
							{int64(20), int64(0), rel2, itemSizeBytes, int64(1), int64(0), "usha2", int64(0), int64(0)},
						},
					}, nil
				case strings.Contains(query, "SELECT account_id,content_version FROM archive_file_gc_intents"):
					return &stubRows{cols: []string{"account_id", "content_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(query, "SELECT (SELECT COUNT(*) FROM archived_messages WHERE content_path="):
					return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
				switch {
				case strings.Contains(query, "INSERT INTO system_settings"):
					mu.Lock()
					savedJSON = args[1].Value.(string)
					mu.Unlock()
					saveOnce.Do(func() { close(savePersisted) })
					return driver.RowsAffected(1), nil
				case strings.Contains(query, "UPDATE unattributed_messages SET raw_content_path=''"):
					id := args[0].Value.(int64)
					mu.Lock()
					evictedUnattr = append(evictedUnattr, id)
					mu.Unlock()
					if id == 10 {
						item1Once.Do(func() { close(item1InEviction) })
						<-releaseItem1
					}
					return driver.RowsAffected(1), nil
				default:
					return driver.RowsAffected(1), nil
				}
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		if err := s.ConfigureMailArchive(archiveDir, initialLimitBytes); err != nil {
			t.Fatal(err)
		}

		evictDone := make(chan error, 1)
		go func() {
			evictDone <- s.EnforceMailArchiveLimit(context.Background())
		}()
		<-item1InEviction

		saveDone := make(chan error, 1)
		zeroLimit := int64(0)
		go func() {
			_, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
				DiskLimitBytes: &zeroLimit,
			}, 12)
			saveDone <- err
		}()
		<-savePersisted
		waitForArchivePolicyWriterQueued(t, s, 2*time.Second)
		select {
		case err := <-saveDone:
			t.Fatalf("SaveMailArchivePolicy returned before unattributed candidate finished (err=%v)", err)
		default:
		}

		close(releaseItem1)
		if err := <-saveDone; err != nil {
			t.Fatalf("SaveMailArchivePolicy failed: %v", err)
		}
		if err := <-evictDone; err != nil {
			t.Fatalf("EnforceMailArchiveLimit failed: %v", err)
		}

		mu.Lock()
		got := append([]int64(nil), evictedUnattr...)
		mu.Unlock()
		if len(got) != 1 || got[0] != 10 {
			t.Fatalf("expected only unattributed id=10 to be evicted, got %v", got)
		}
		if _, err := os.Stat(filepath.Join(archiveDir, filepath.FromSlash(rel2))); err != nil {
			t.Fatalf("expected unattributed file 2 to remain intact after policy change, err=%v", err)
		}
		if s.archiveUsageKnown.Load() {
			t.Fatalf("aborted unattributed eviction run must not mark archiveUsageKnown=true")
		}
	})

	t.Run("failed_policy_save_does_not_mutate_state_or_interrupt_eviction", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			inputLimit  int64
			failDBWrite bool
			wantErr     error
		}{
			{name: "validation_error", inputLimit: 1024, failDBWrite: false, wantErr: domain.ErrInvalidMailArchivePolicy},
			{name: "db_write_error", inputLimit: 0, failDBWrite: true, wantErr: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				archiveDir := t.TempDir()
				rel1 := "account-1/fail-1.eml"
				rel2 := "account-1/fail-2.eml"
				for _, rel := range []string{rel1, rel2} {
					full := filepath.Join(archiveDir, filepath.FromSlash(rel))
					if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, []byte(strings.Repeat("b", 60)), 0o600); err != nil {
						t.Fatal(err)
					}
				}

				// Part A: standalone failed save must not alter snapshot, generation, or archiveUsageKnown.
				var mu sync.Mutex
				var evictedIDs []int64
				item1InEviction := make(chan struct{})
				releaseItem1 := make(chan struct{})
				var item1Once sync.Once
				simDBErr := errors.New("simulated system_settings write failure")

				conn := &archiveTestConn{
					queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
						mu.Lock()
						defer mu.Unlock()
						switch {
						case strings.Contains(query, "FROM system_settings"):
							return nil, sql.ErrNoRows
						case strings.Contains(query, "SUM(content_bytes)"):
							return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{totalUsedBytes}}}, nil
						case strings.Contains(query, "candidates ORDER BY internal_date"):
							return &stubRows{
								cols: []string{"id", "account_id", "content_path", "content_bytes", "kind", "content_version", "content_sha256", "synced_at", "alias_links"},
								data: [][]driver.Value{
									{int64(1), int64(1), rel1, itemSizeBytes, int64(0), int64(1), "sha1", int64(100), int64(1)},
									{int64(2), int64(1), rel2, itemSizeBytes, int64(0), int64(1), "sha2", int64(101), int64(1)},
								},
							}, nil
						case strings.Contains(query, "FROM accounts WHERE id ="):
							return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
						case strings.Contains(query, "SELECT 1 FROM archive_eviction_intents"):
							return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{int64(1)}}}, nil
						case strings.Contains(query, "SELECT content_version,content_path,content_bytes,content_sha256 FROM archive_eviction_intents"):
							id := args[0].Value.(int64)
							if id == 1 {
								return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel1, itemSizeBytes, "sha1"}}}, nil
							}
							return &stubRows{cols: []string{"v", "p", "b", "s"}, data: [][]driver.Value{{int64(1), rel2, itemSizeBytes, "sha2"}}}, nil
						case strings.Contains(query, "SELECT account_id,content_version FROM archive_file_gc_intents"):
							return &stubRows{cols: []string{"account_id", "content_version"}, data: [][]driver.Value{{int64(1), int64(1)}}}, nil
						case strings.Contains(query, "SELECT (SELECT COUNT(*) FROM archived_messages WHERE content_path="):
							return &stubRows{cols: []string{"refs"}, data: [][]driver.Value{{int64(0)}}}, nil
						case strings.Contains(query, "SELECT account_id FROM archived_messages WHERE id ="):
							return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(1)}}}, nil
						default:
							return &stubRows{}, nil
						}
					},
					execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
						switch {
						case strings.Contains(query, "INSERT INTO system_settings"):
							if tc.failDBWrite {
								return nil, simDBErr
							}
							return driver.RowsAffected(1), nil
						case strings.Contains(query, "INSERT INTO archive_eviction_intents"):
							id := args[1].Value.(int64)
							mu.Lock()
							evictedIDs = append(evictedIDs, id)
							mu.Unlock()
							if id == 1 {
								item1Once.Do(func() { close(item1InEviction) })
								<-releaseItem1
							}
							return driver.RowsAffected(1), nil
						default:
							return driver.RowsAffected(1), nil
						}
					},
				}
				s := newArchiveTestStore(conn, now)
				defer s.db.Close()
				if err := s.ConfigureMailArchive(archiveDir, initialLimitBytes); err != nil {
					t.Fatal(err)
				}
				s.archiveUsageKnown.Store(true)
				genBefore := s.mailArchivePolicyGen.Load()
				snapBefore := s.mailArchivePolicySnapshot()

				badLimit := tc.inputLimit
				_, err := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
					DiskLimitBytes: &badLimit,
				}, 13)
				if err == nil {
					t.Fatalf("expected SaveMailArchivePolicy to fail")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
				if tc.failDBWrite && !errors.Is(err, simDBErr) {
					t.Fatalf("expected DB write error %v, got %v", simDBErr, err)
				}
				if s.mailArchivePolicyGen.Load() != genBefore {
					t.Fatalf("failed SaveMailArchivePolicy must not bump policy generation: %d -> %d", genBefore, s.mailArchivePolicyGen.Load())
				}
				if gotSnap := s.mailArchivePolicySnapshot(); gotSnap != snapBefore {
					t.Fatalf("failed SaveMailArchivePolicy mutated snapshot: %+v -> %+v", snapBefore, gotSnap)
				}
				if !s.archiveUsageKnown.Load() {
					t.Fatalf("failed SaveMailArchivePolicy must not reset archiveUsageKnown")
				}

				// Part B: failed SaveMailArchivePolicy during active eviction must not interrupt item 2.
				evictDone := make(chan error, 1)
				go func() {
					evictDone <- s.EnforceMailArchiveLimit(context.Background())
				}()
				<-item1InEviction

				if _, saveErr := s.SaveMailArchivePolicy(context.Background(), domain.MailArchivePolicyInput{
					DiskLimitBytes: &badLimit,
				}, 13); saveErr == nil {
					close(releaseItem1)
					t.Fatalf("expected concurrent SaveMailArchivePolicy to fail")
				}
				if s.mailArchivePolicyGen.Load() != genBefore {
					close(releaseItem1)
					t.Fatalf("failed concurrent SaveMailArchivePolicy must not bump policy generation")
				}
				close(releaseItem1)

				if evictErr := <-evictDone; evictErr != nil {
					t.Fatalf("EnforceMailArchiveLimit failed: %v", evictErr)
				}
				mu.Lock()
				gotEvicted := append([]int64(nil), evictedIDs...)
				mu.Unlock()
				if len(gotEvicted) != 2 || gotEvicted[0] != 1 || gotEvicted[1] != 2 {
					t.Fatalf("expected eviction to complete both items [1 2] when policy save failed, got %v", gotEvicted)
				}
				if !s.archiveUsageKnown.Load() || s.archiveUsedBytes.Load() != 0 {
					t.Fatalf("expected completed eviction to record usageKnown=true usedBytes=0, got known=%v used=%d",
						s.archiveUsageKnown.Load(), s.archiveUsedBytes.Load())
				}
			})
		}
	})
}
