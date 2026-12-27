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

type sliceStubConn struct {
	stubConn
}

func (c *sliceStubConn) CheckNamedValue(*driver.NamedValue) error { return nil }

type sliceStubConnector struct{ conn *sliceStubConn }

func (c sliceStubConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (sliceStubConnector) Driver() driver.Driver                          { return nil }

func newSliceStubStore(conn *sliceStubConn, now time.Time) *Store {
	return &Store{
		db:  sql.OpenDB(sliceStubConnector{conn: conn}),
		now: func() time.Time { return now },
	}
}

func TestListFamilyTreeRowsIncludesCheckedAt(t *testing.T) {
	checked := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	var seenQuery string
	conn := &sliceStubConn{
		stubConn: stubConn{
			queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
				seenQuery = query
				return &stubRows{
					cols: []string{
						"id", "email", "enabled", "login_id", "store_front", "currency",
						"plus_json", "snap_account_id", "member", "organizer",
						"members_count", "checked_at", "members_json",
					},
					data: [][]driver.Value{
						{int64(29), "org@example.com", true, "org@example.com", "", "", "", int64(29), true, true, int64(2), checked.UnixNano(), `[]`},
						{int64(35), "zero@example.com", true, "zero@example.com", "", "", "", int64(35), false, false, int64(0), int64(0), `[]`},
					},
				}, nil
			},
		},
	}
	s := newSliceStubStore(conn, checked)
	rows, err := s.ListFamilyTreeRows(context.Background(), []int64{29, 35})
	if err != nil {
		t.Fatalf("ListFamilyTreeRows failed: %v", err)
	}
	if !strings.Contains(seenQuery, "COALESCE(afs.checked_at,0)") {
		t.Fatalf("expected query to select COALESCE(afs.checked_at,0), got %s", seenQuery)
	}
	if len(rows) != 2 || rows[0].Snapshot == nil || rows[1].Snapshot == nil {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	if !rows[0].Snapshot.CheckedAt.Equal(checked) {
		t.Fatalf("expected org checked_at %v, got %v", checked, rows[0].Snapshot.CheckedAt)
	}
	if !rows[1].Snapshot.CheckedAt.IsZero() {
		t.Fatalf("expected zero checked_at to remain zero time, got %v", rows[1].Snapshot.CheckedAt)
	}
}

func TestListFamilyOverviewRosterComparesCheckedAt(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	var seenQuery string
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			seenQuery = query
			return &stubRows{}, nil
		},
	}
	s := newStubStore(conn, now)
	if _, _, err := s.ListFamilyOverview(context.Background(), "", "member", 20, 0); err != nil {
		t.Fatalf("ListFamilyOverview failed: %v", err)
	}
	if !strings.Contains(seenQuery, "MAX(COALESCE(f.checked_at,0)) AS checked_at") {
		t.Fatalf("expected overviewRoster to aggregate MAX checked_at, got %s", seenQuery)
	}
	if !strings.Contains(seenQuery, "r.checked_at > COALESCE(afs.checked_at,0)") {
		t.Fatalf("expected member filter to compare organizer checked_at against target checked_at, got %s", seenQuery)
	}
}

func TestInvalidateFamilyRelatedStatePreservesCheckedAt(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	var execQueries []string
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
		},
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			execQueries = append(execQueries, query)
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	if err := s.InvalidateFamilyRelatedState(context.Background(), 35); err != nil {
		t.Fatalf("InvalidateFamilyRelatedState failed: %v", err)
	}
	var sawPlus, sawCap bool
	for _, q := range execQueries {
		if strings.Contains(q, "apple_family_snapshots") && strings.Contains(q, "checked_at=0") {
			t.Fatalf("InvalidateFamilyRelatedState must not reset checked_at to 0: %s", q)
		}
		if strings.Contains(q, "apple_plus_snapshots") {
			sawPlus = true
		}
		if strings.Contains(q, "capability_sessions") {
			sawCap = true
		}
	}
	if !sawPlus || !sawCap {
		t.Fatalf("expected plus and capability invalidations, got queries: %v", execQueries)
	}
}

func TestSaveAppleStoreFrameworkStateDoesNotTouchUpdatedAt(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	var updateQuery string
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT updated_at FROM accounts"):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
			case strings.Contains(query, "SELECT a.email,a.apple_login_id"):
				return &stubRows{
					cols: []string{"email", "apple_login_id", "mailbox_type", "revision"},
					data: [][]driver.Value{{"user@icloud.com", "user@icloud.com", "icloud", int64(1)}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "UPDATE apple_store_sessions") {
				updateQuery = query
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	if err := s.SaveAppleStoreFrameworkState(context.Background(), 7, "user@icloud.com", "user@icloud.com", "", 1); err != nil {
		t.Fatalf("SaveAppleStoreFrameworkState failed: %v", err)
	}
	if updateQuery == "" {
		t.Fatal("expected UPDATE apple_store_sessions query")
	}
	if strings.Contains(updateQuery, "updated_at") {
		t.Fatalf("SaveAppleStoreFrameworkState must not modify updated_at: %s", updateQuery)
	}
}

func TestSaveAppleStoreFrameworkStateIfMatchEnforcesCASAndDoesNotTouchUpdatedAt(t *testing.T) {
	now := time.Date(2026, 12, 27, 19, 30, 0, 0, time.UTC)
	var updateQuery string
	var affected int64 = 1
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "SELECT updated_at FROM accounts"):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
			case strings.Contains(query, "SELECT a.email,a.apple_login_id"):
				return &stubRows{
					cols: []string{"email", "apple_login_id", "mailbox_type", "revision"},
					data: [][]driver.Value{{"user@icloud.com", "user@icloud.com", "icloud", int64(1)}},
				}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "UPDATE apple_store_sessions") {
				updateQuery = query
			}
			return driver.RowsAffected(affected), nil
		},
	}
	s := newStubStore(conn, now)
	if err := s.SaveAppleStoreFrameworkStateIfMatch(context.Background(), 7, "user@icloud.com", "user@icloud.com", "001122334455", "enc-payload-1", "", 1); err != nil {
		t.Fatalf("SaveAppleStoreFrameworkStateIfMatch failed: %v", err)
	}
	for _, needle := range []string{"status='authenticated'", "guid=", "encrypted_payload="} {
		if !strings.Contains(updateQuery, needle) {
			t.Fatalf("SaveAppleStoreFrameworkStateIfMatch missing CAS predicate %q in query: %s", needle, updateQuery)
		}
	}
	if strings.Contains(updateQuery, "updated_at") {
		t.Fatalf("SaveAppleStoreFrameworkStateIfMatch must not modify updated_at: %s", updateQuery)
	}
	affected = 0
	if err := s.SaveAppleStoreFrameworkStateIfMatch(context.Background(), 7, "user@icloud.com", "user@icloud.com", "001122334455", "stale-payload", "", 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on CAS miss, got %v", err)
	}
}

func TestConsumeFamilyInvitationKeepsPendingStatus(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	var queries []string
	var listQuery string
	var acceptQuery string
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			queries = append(queries, query)
			switch {
			case strings.Contains(query, "SELECT organizer_account_id FROM apple_family_invitations"):
				return &stubRows{cols: []string{"organizer_account_id"}, data: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(query, "SELECT updated_at FROM accounts"):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
			case strings.Contains(query, "SET consumed_at="):
				return &stubRows{
					cols: []string{"organizer_account_id", "encrypted_invite_code", "created_at", "expires_at"},
					data: [][]driver.Value{{int64(1), "cipher-abc", now.UnixNano(), now.Add(time.Hour).UnixNano()}},
				}, nil
			case strings.Contains(query, "FROM apple_family_invitations i"):
				listQuery = query
				return &stubRows{}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(query string, _ []driver.NamedValue) (driver.Result, error) {
			queries = append(queries, query)
			if strings.Contains(query, "status='accepted'") {
				acceptQuery = query
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	inv, ct, err := s.ConsumeFamilyInvitation(context.Background(), "inv-1", 2, 10, "hash", now)
	if err != nil {
		t.Fatalf("ConsumeFamilyInvitation failed: %v", err)
	}
	if inv.OrganizerAccountID != 1 || ct != "cipher-abc" {
		t.Fatalf("unexpected consume result: inv=%+v ct=%q", inv, ct)
	}
	var sawClearCipher, sawConsumedNullGuard bool
	for _, q := range queries {
		if strings.Contains(q, "status='failed'") {
			t.Fatalf("ConsumeFamilyInvitation must not mark invitation failed prematurely: %s", q)
		}
		if strings.Contains(q, "encrypted_invite_code=''") {
			sawClearCipher = true
		}
		if strings.Contains(q, "status='pending' AND consumed_at IS NULL") {
			sawConsumedNullGuard = true
		}
	}
	if sawClearCipher || !sawConsumedNullGuard {
		t.Fatalf("claim must preserve ciphertext and require consumed_at IS NULL, queries=%v", queries)
	}
	if _, err := s.ListPendingFamilyInvitations(context.Background(), 2, 10, now); err != nil {
		t.Fatalf("ListPendingFamilyInvitations failed: %v", err)
	}
	if !strings.Contains(listQuery, "i.consumed_at IS NULL") {
		t.Fatalf("expected ListPendingFamilyInvitations to exclude consumed rows: %s", listQuery)
	}
	if err := s.ReleaseFamilyInvitationClaim(context.Background(), "inv-1"); err != nil {
		t.Fatal(err)
	}
	release := queries[len(queries)-1]
	if !strings.Contains(release, "SET consumed_at=NULL WHERE id=$1 AND status='pending' AND consumed_at IS NOT NULL AND expires_at>$2") ||
		strings.Contains(release, "encrypted_invite_code") {
		t.Fatalf("unexpected claim release: %s", release)
	}
	if _, retry, err := s.ConsumeFamilyInvitation(context.Background(), "inv-1", 2, 10, "hash", now); err != nil || retry != ct {
		t.Fatalf("retry after release: %v", err)
	}
	if err := s.MarkFamilyInvitationAccepted(context.Background(), "inv-1"); err != nil {
		t.Fatalf("MarkFamilyInvitationAccepted failed: %v", err)
	}
	if !strings.Contains(acceptQuery, "status IN ('pending','failed')") || !strings.Contains(acceptQuery, "encrypted_invite_code=''") {
		t.Fatalf("expected MarkFamilyInvitationAccepted to accept pending/failed rows: %s", acceptQuery)
	}
}

func TestUpdateAccountRoleIfChanged(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC)
	currentRole := "member"
	var execCount int
	var updatedRole string
	conn := &stubConn{
		queryFn: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "SELECT account_role FROM accounts") {
				return &stubRows{cols: []string{"account_role"}, data: [][]driver.Value{{currentRole}}}, nil
			}
			return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{now.UnixNano()}}}, nil
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "UPDATE accounts SET account_role") {
				execCount++
				updatedRole = args[0].Value.(string)
				currentRole = updatedRole
			}
			return driver.RowsAffected(1), nil
		},
	}
	s := newStubStore(conn, now)
	changed, err := s.UpdateAccountRoleIfChanged(context.Background(), 35, "member")
	if err != nil || changed || execCount != 0 {
		t.Fatalf("expected no-op for same role, changed=%v err=%v execCount=%d", changed, err, execCount)
	}
	changed, err = s.UpdateAccountRoleIfChanged(context.Background(), 35, "primary")
	if err != nil || !changed || execCount != 1 || updatedRole != "primary" {
		t.Fatalf("expected role update to primary, changed=%v err=%v execCount=%d role=%q", changed, err, execCount, updatedRole)
	}
}
