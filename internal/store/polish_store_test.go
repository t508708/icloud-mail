package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"icloud-api/internal/domain"
)

func TestMailboxCacheRejectsInvalidatedQuery(t *testing.T) {
	for _, global := range []bool{false, true} {
		t.Run(fmt.Sprintf("global=%v", global), func(t *testing.T) {
			hub := &mailboxNotifyHub{}
			hub.ready.Store(true)
			shared := &sharedMailboxEpoch{}
			shared.hub.Store(hub)
			shared.epoch.Store(10)
			s := &Store{mailboxCache: mailboxHotCache{shared: shared}}
			key := mailboxCacheKey{kind: mailboxOTPKey, aliasID: 1}
			sibling := mailboxCacheKey{kind: mailboxOTPKey, aliasID: 2}
			_, siblingToken := s.cachedMailbox(sibling)
			s.mailboxCache.put(sibling, siblingToken, "sibling")
			_, staleToken := s.cachedMailbox(key)
			if global {
				s.invalidateAllMailboxCache()
			} else {
				s.invalidateAliasCache(key.aliasID)
				if shared.epoch.Load() != staleToken.epoch {
					t.Fatal("alias invalidation advanced the global generation")
				}
				if got, _ := s.cachedMailbox(sibling); got != "sibling" {
					t.Fatalf("sibling entry lost: %v", got)
				}
			}
			s.mailboxCache.put(key, staleToken, "stale query result")
			got, freshToken := s.cachedMailbox(key)
			if got != nil {
				t.Fatalf("invalidated result was cached: %v", got)
			}
			s.mailboxCache.put(key, freshToken, "fresh query result")
			if got, _ := s.cachedMailbox(key); got != "fresh query result" {
				t.Fatalf("fresh result missing: %v", got)
			}
		})
	}
}

type archiveHashTestInfo struct {
	os.FileInfo
	size  int64
	mtime time.Time
	inode uint64
}

func (i archiveHashTestInfo) Size() int64        { return i.size }
func (i archiveHashTestInfo) ModTime() time.Time { return i.mtime }
func (i archiveHashTestInfo) Sys() any           { return &syscall.Stat_t{Ino: i.inode} }

func TestArchiveHashCacheMetadataAndFIFO(t *testing.T) {
	s := &Store{}
	info := archiveHashTestInfo{size: 42, mtime: time.Unix(1, 2), inode: 7}
	s.cacheArchivedContentHash("first", info, "original")
	if got, ok := s.archivedContentHashCached("first", info); !ok || got != "original" {
		t.Fatalf("cache hit: %q %v", got, ok)
	}
	for _, changed := range []archiveHashTestInfo{
		{size: 43, mtime: info.mtime, inode: info.inode},
		{size: info.size, mtime: info.mtime.Add(time.Nanosecond), inode: info.inode},
		{size: info.size, mtime: info.mtime, inode: 8},
	} {
		if _, ok := s.archivedContentHashCached("first", changed); ok {
			t.Fatalf("changed file reused digest: %+v", changed)
		}
	}
	for i := 1; i < 2048; i++ {
		s.cacheArchivedContentHash(fmt.Sprint(i), info, "digest")
	}
	s.cacheArchivedContentHash("first", info, "updated")
	if len(s.archiveHashOrder) != 2048 {
		t.Fatalf("updating an entry changed FIFO length: %d", len(s.archiveHashOrder))
	}
	s.cacheArchivedContentHash("last", info, "last digest")
	if _, ok := s.archivedContentHashCached("first", info); ok {
		t.Fatal("oldest entry survived FIFO eviction")
	}
	if _, ok := s.archivedContentHashCached("1", info); !ok {
		t.Fatal("eviction removed a newer entry")
	}
	if len(s.archiveHashCache) != 2048 || len(s.archiveHashOrder) != 2048 {
		t.Fatalf("cache/order sizes: %d/%d", len(s.archiveHashCache), len(s.archiveHashOrder))
	}
	path := filepath.Join(t.TempDir(), "content.eml")
	if err := os.WriteFile(path, []byte("content"), 0600); err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := archiveHashFileInfo(fileInfo); got.inode != fileInfo.Sys().(*syscall.Stat_t).Ino || got.inode == 0 {
		t.Fatalf("file inode not retained: %+v", got)
	}
}

func TestListAdminOperatorsBatchesAndPreservesFields(t *testing.T) {
	for _, count := range []int{0, 4, 64} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
			updated := now.Add(time.Minute)
			calls := 0
			s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				calls++
				switch calls {
				case 1:
					for _, part := range []string{"GROUP BY admin_id, password_version", "sessions.password_version=a.password_version", "a.disabled=FALSE", "ORDER BY a.username, a.id"} {
						if !strings.Contains(q, part) {
							t.Fatalf("session aggregation missing %q: %s", part, q)
						}
					}
					if len(args) != 1 || args[0].Value != timestamp(now) {
						t.Fatalf("session expiration argument: %v", args)
					}
					rows := &stubRows{cols: make([]string, 10)}
					for i := 0; i < count; i++ {
						rows.data = append(rows.data, []driver.Value{int64(i + 1), fmt.Sprintf("operator%02d", i), "custom", i == 1, "client", " mail@example.com ", timestamp(now), nil, nil, int64(0)})
					}
					if count > 0 {
						rows.data[0][7], rows.data[0][8], rows.data[0][9] = timestamp(now), timestamp(updated), int64(3)
					}
					return rows, nil
				case 2:
					if !strings.Contains(q, "FROM account_grants ORDER BY admin_id, account_id") || len(args) != 0 {
						t.Fatalf("grants query: %s %v", q, args)
					}
					return &stubRows{cols: make([]string, 6), data: [][]driver.Value{
						{int64(9), int64(3), `["view"]`, int64(1), deviceFirstMillis(now), deviceFirstMillis(updated)},
						{int64(0), int64(4), `{"manage_keys":true,"view":true}`, int64(1), deviceFirstMillis(now), deviceFirstMillis(now)},
						{int64(2), int64(4), `[]`, int64(1), deviceFirstMillis(now), deviceFirstMillis(now)},
					}}, nil
				case 3:
					if !strings.Contains(q, "SELECT id, account_grants_configured FROM admins") || len(args) != 0 {
						t.Fatalf("grant flags query: %s %v", q, args)
					}
					rows := &stubRows{cols: make([]string, 2)}
					for i := 0; i < count; i++ {
						rows.data = append(rows.data, []driver.Value{int64(i + 1), i == 1 || i == 3})
					}
					return rows, nil
				default:
					return nil, fmt.Errorf("unexpected query %d: %s", calls, q)
				}
			}}, now)
			s.db.SetMaxOpenConns(1)
			defer s.db.Close()
			items, err := s.ListAdminOperators(context.Background())
			wantCalls := 3
			if count == 0 {
				wantCalls = 1
			}
			if err != nil || calls != wantCalls || len(items) != count || items == nil {
				t.Fatalf("items=%+v calls=%d err=%v", items, calls, err)
			}
			if count == 0 {
				return
			}
			if !reflect.DeepEqual(items[0].GlobalPermissions, OperatorRoleTemplates["super_admin"]) || items[0].GrantsConfigured || items[0].ScopedGrants == nil {
				t.Fatalf("legacy default permissions: %+v", items[0])
			}
			if !items[1].GrantsConfigured || len(items[1].GlobalPermissions) != 0 || items[1].GlobalPermissions == nil || !items[1].Disabled {
				t.Fatalf("configured empty permissions: %+v", items[1])
			}
			if len(items[2].GlobalPermissions) != 0 || len(items[2].ScopedGrants) != 1 || items[2].ScopedGrants[0].AccountID != 9 || !items[2].UpdatedAt.Equal(updated) {
				t.Fatalf("scoped permissions: %+v", items[2])
			}
			if !reflect.DeepEqual(items[3].GlobalPermissions, []string{"view", "manage_keys"}) || len(items[3].ScopedGrants) != 1 || items[3].ScopedGrants[0].Permissions == nil {
				t.Fatalf("global and empty scoped permissions: %+v", items[3])
			}
			for i, item := range items {
				if item.ID != int64(i+1) || item.Username != fmt.Sprintf("operator%02d", i) || item.RoleTemplate != "custom" || item.PoolClientID != "client" || item.Email != " mail@example.com " || !item.EmailConfigured || !item.CreatedAt.Equal(now) {
					t.Fatalf("operator metadata/order: %+v", item)
				}
			}
			first := items[0]
			if first.ActiveSessionCount != 3 || first.ActiveSessions != 3 || first.LastLoginAt == nil || !first.LastLoginAt.Equal(now) || first.PasswordUpdatedAt == nil || !first.PasswordUpdatedAt.Equal(updated) || first.PasswordChangedAt != first.PasswordUpdatedAt || items[1].LastLoginAt != nil || items[1].PasswordUpdatedAt != nil {
				t.Fatalf("session and timestamp fields: %+v", items[:2])
			}
		})
	}
}

func TestListAdminOperatorsPropagatesBatchErrors(t *testing.T) {
	for failAt := 1; failAt <= 3; failAt++ {
		calls := 0
		wantErr := errors.New("batch query failed")
		s := newStubStore(&stubConn{queryFn: func(string, []driver.NamedValue) (driver.Rows, error) {
			calls++
			if calls == failAt {
				return nil, wantErr
			}
			if calls == 1 {
				return issueRow(int64(1), "operator", "custom", false, "", "", int64(0), nil, nil, int64(0)), nil
			}
			return &stubRows{}, nil
		}}, time.Now())
		_, err := s.ListAdminOperators(context.Background())
		_ = s.db.Close()
		if !errors.Is(err, wantErr) || calls != failAt {
			t.Fatalf("batch %d: calls=%d err=%v", failAt, calls, err)
		}
	}
}

func TestReadInboxSearchProjectionDegradesMalformedMIMEButPropagatesIOErrors(t *testing.T) {
	archiveDir := t.TempDir()
	s := &Store{mailArchiveDir: archiveDir}
	msg := domain.ArchivedMessage{
		Subject: "Malformed Notice",
		From:    []domain.MailAddress{{Email: "alerts@example.com"}},
	}

	// 1. Permanently malformed MIME (broken multipart without boundary) must degrade to metadata-only without error.
	badRel := "2026/malformed.eml"
	badAbs := filepath.Join(archiveDir, badRel)
	if err := os.MkdirAll(filepath.Dir(badAbs), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(badAbs, []byte("Content-Type: multipart/mixed\r\n\r\n--broken-no-boundary"), 0o600); err != nil {
		t.Fatalf("write malformed eml: %v", err)
	}
	meta, _, _, err := s.readInboxSearchProjection(msg, badRel)
	if err != nil {
		t.Fatalf("malformed MIME must degrade to metadata-only, got err=%v", err)
	}
	if !strings.Contains(meta, "malformed notice") || !strings.Contains(meta, "alerts@example.com") {
		t.Fatalf("expected metadata projection, got %q", meta)
	}

	// 2. Missing file returns os.ErrNotExist so BackfillInboxSearch marks missing.
	if _, _, _, err := s.readInboxSearchProjection(msg, "2026/does-not-exist.eml"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for absent file, got %v", err)
	}

	// 3. Non-regular archive entry (e.g. directory) is permanently invalid and degrades to metadata-only
	// so BackfillInboxSearch never stalls permanently on EISDIR.
	dirRel := "2026/is-a-dir"
	if err := os.MkdirAll(filepath.Join(archiveDir, dirRel), 0o700); err != nil {
		t.Fatalf("mkdir dirRel: %v", err)
	}
	metaDir, _, _, err := s.readInboxSearchProjection(msg, dirRel)
	if err != nil {
		t.Fatalf("directory archive path must degrade to metadata-only, got err=%v", err)
	}
	if !strings.Contains(metaDir, "malformed notice") {
		t.Fatalf("expected metadata projection for directory path, got %q", metaDir)
	}

	// 4. Transient regular-file I/O error propagates through ioErrTrackingReader without marking missing.
	ioErr := errors.New("simulated transient disk EIO")
	tracker := &ioErrTrackingReader{r: failingReader{err: ioErr}}
	if _, _, _, err := projectInboxSearchFromReader(msg, tracker, 128, tracker); !errors.Is(err, ioErr) {
		t.Fatalf("expected transient I/O error %v to propagate, got %v", ioErr, err)
	}
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestMailboxWriteTracerCleansPendingOnFailedTxEnd(t *testing.T) {
	shared := &sharedMailboxEpoch{}
	tracer := newMailboxWriteTracer(shared)
	var fakeConn pgx.Conn

	tracer.state.mu.Lock()
	tracer.state.pending[&fakeConn] = true
	tracer.state.mu.Unlock()

	for _, stmt := range []string{"COMMIT", "rollback;"} {
		tracer.state.mu.Lock()
		tracer.state.pending[&fakeConn] = true
		tracer.state.mu.Unlock()

		ctx := tracer.TraceQueryStart(context.Background(), &fakeConn, pgx.TraceQueryStartData{SQL: stmt})
		tracer.TraceQueryEnd(ctx, &fakeConn, pgx.TraceQueryEndData{Err: errors.New("connection reset by peer")})

		tracer.state.mu.Lock()
		_, stillPending := tracer.state.pending[&fakeConn]
		tracer.state.mu.Unlock()
		if stillPending {
			t.Fatalf("statement %q error must evict pending entry to prevent conn leak", stmt)
		}
	}
}
