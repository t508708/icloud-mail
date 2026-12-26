package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestApplyForwardDrainSharedReceiverAllowsNonOwnerAndIsolatesCursor(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	drainUntil := now.Add(time.Hour)
	ownerID := int64(10)
	memberID := int64(20)
	receiverID := int64(55)

	makeConn := func(shared bool, wroteSharedCursor *bool, wroteLegacyCursor *bool) *archiveTestConn {
		return &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM accounts WHERE id"):
					if strings.Contains(query, "SELECT enabled") {
						return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{true}}}, nil
					}
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{memberID}}}, nil
				case strings.Contains(query, "FROM forward_routes WHERE account_id"):
					return &stubRows{
						cols: []string{"id", "account_id", "target_email", "state", "previous_target_email", "receiver_id", "verified_at", "activated_at", "drain_until", "last_error_message", "created_at", "updated_at"},
						data: [][]driver.Value{{
							int64(99), memberID, "shared@example.net", ForwardRouteDraining, "", receiverID,
							nil, nil, timestamp(drainUntil), "", timestamp(now.Add(-time.Hour)), timestamp(now.Add(-time.Minute)),
						}},
					}, nil
				case strings.Contains(query, "FROM mail_receivers WHERE id"):
					return &stubRows{
						cols: []string{"id", "name", "email", "receiver_type", "source_version", "owner_account_id", "health_status", "last_error_message", "shared", "bound_count", "imap_host", "imap_port", "imap_username", "password_ciphertext", "enabled", "created_at", "updated_at"},
						data: [][]driver.Value{{
							receiverID, "Shared", "shared@example.net", domain.ReceiveModeIMAP, int64(1), ownerID,
							"idle", "", shared, int64(2), "imap.example.net", int64(993), "shared@example.net", "enc", true,
							timestamp(now.Add(-time.Hour)), timestamp(now.Add(-time.Minute)),
						}},
					}, nil
				case strings.Contains(query, "FROM forward_drain_sync_states"),
					strings.Contains(query, "FROM receiver_imap_sync_states"),
					strings.Contains(query, "FROM aliases WHERE account_id"):
					return &stubRows{}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(query, "INSERT INTO forward_drain_sync_states") {
					*wroteSharedCursor = true
				}
				if strings.Contains(query, "INSERT INTO receiver_imap_sync_states") {
					*wroteLegacyCursor = true
				}
				return driver.RowsAffected(1), nil
			},
		}
	}

	route := domain.ForwardRoute{
		ID:          99,
		AccountID:   memberID,
		TargetEmail: "shared@example.net",
		State:       ForwardRouteDraining,
		ReceiverID:  &receiverID,
		DrainUntil:  &drainUntil,
	}
	receiver := domain.MailReceiver{
		ID:             receiverID,
		Enabled:        true,
		Shared:         true,
		ReceiverType:   domain.ReceiveModeIMAP,
		OwnerAccountID: &ownerID,
		SourceVersion:  1,
	}
	result := domain.MailboxSyncResult{
		State: domain.IMAPSyncState{
			AccountID:   memberID,
			UIDValidity: 7,
			LastUID:     42,
			UpdatedAt:   now,
		},
		Reset: true,
	}

	t.Run("shared_non_owner_commits_to_isolated_forward_drain_sync_states", func(t *testing.T) {
		var wroteShared, wroteLegacy bool
		s := newArchiveTestStore(makeConn(true, &wroteShared, &wroteLegacy), now)
		defer s.db.Close()
		if err := s.ApplyForwardDrain(context.Background(), route, receiver, nil, nil, result, now); err != nil {
			t.Fatalf("expected shared receiver non-owner drain commit to succeed, got %v", err)
		}
		if !wroteShared || wroteLegacy {
			t.Fatalf("expected shared drain cursor written to forward_drain_sync_states only, got shared=%v legacy=%v", wroteShared, wroteLegacy)
		}
	})

	t.Run("non_shared_non_owner_still_rejected_as_stale", func(t *testing.T) {
		var wroteShared, wroteLegacy bool
		nonSharedReceiver := receiver
		nonSharedReceiver.Shared = false
		s := newArchiveTestStore(makeConn(false, &wroteShared, &wroteLegacy), now)
		defer s.db.Close()
		err := s.ApplyForwardDrain(context.Background(), route, nonSharedReceiver, nil, nil, result, now)
		if !errors.Is(err, ErrForwardDrainStale) {
			t.Fatalf("expected ErrForwardDrainStale for non-shared non-owner drain, got %v", err)
		}
		if wroteShared || wroteLegacy {
			t.Fatalf("stale non-shared drain must not write any cursor, got shared=%v legacy=%v", wroteShared, wroteLegacy)
		}
	})
}

func TestGetForwardDrainStatePrefersIsolatedTableWithLegacyFallback(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	t.Run("isolated_table_hit_short_circuits_legacy", func(t *testing.T) {
		legacyQueried := false
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(query, "FROM forward_drain_sync_states") {
					return &stubRows{
						cols: []string{"account_id", "uid_validity", "last_uid", "updated_at", "active_window_since"},
						data: [][]driver.Value{{int64(20), int64(9), int64(88), timestamp(now), int64(0)}},
					}, nil
				}
				if strings.Contains(query, "FROM receiver_imap_sync_states") {
					legacyQueried = true
				}
				return &stubRows{}, nil
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		st, err := s.GetForwardDrainState(context.Background(), 20, 55, 1)
		if err != nil || st == nil || st.LastUID != 88 || st.UIDValidity != 9 {
			t.Fatalf("unexpected state (%+v, %v)", st, err)
		}
		if legacyQueried {
			t.Fatal("expected isolated table hit not to query legacy table")
		}
	})

	t.Run("isolated_table_miss_falls_back_to_legacy", func(t *testing.T) {
		conn := &archiveTestConn{
			queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
				if strings.Contains(query, "FROM receiver_imap_sync_states") {
					return &stubRows{
						cols: []string{"account_id", "uid_validity", "last_uid", "updated_at", "active_window_since"},
						data: [][]driver.Value{{int64(10), int64(5), int64(33), timestamp(now), int64(0)}},
					}, nil
				}
				return &stubRows{}, nil
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.db.Close()
		st, err := s.GetForwardDrainState(context.Background(), 10, 55, 1)
		if err != nil || st == nil || st.LastUID != 33 || st.UIDValidity != 5 {
			t.Fatalf("unexpected fallback state (%+v, %v)", st, err)
		}
	})
}

func TestPrepareForwardReceiverSwitchTxSnapshotsSharedCursor(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	accountID := int64(20)
	oldReceiverID := int64(55)
	newReceiverID := int64(66)

	var legacyInsertGuarded bool
	var sharedSnapshotExecuted bool
	var snapshotAccountArg int64
	var snapshotReceiverArg int64

	conn := &archiveTestConn{
		queryFn: func(query string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(query, "SELECT receiver_id FROM accounts WHERE id") {
				return &stubRows{
					cols: []string{"receiver_id"},
					data: [][]driver.Value{{oldReceiverID}},
				}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO receiver_imap_sync_states") && strings.Contains(query, "r.shared=FALSE") {
				legacyInsertGuarded = true
			}
			if strings.Contains(query, "INSERT INTO forward_drain_sync_states") &&
				strings.Contains(query, "FROM mail_receivers r JOIN shared_receiver_sync_states s") &&
				strings.Contains(query, "r.shared=TRUE") &&
				strings.Contains(query, "ON CONFLICT(account_id,receiver_id,source_version) DO UPDATE SET") {
				sharedSnapshotExecuted = true
				if len(args) >= 2 {
					if v, ok := args[0].Value.(int64); ok {
						snapshotAccountArg = v
					}
					if v, ok := args[1].Value.(int64); ok {
						snapshotReceiverArg = v
					}
				}
			}
			return driver.RowsAffected(1), nil
		},
	}

	s := newArchiveTestStore(conn, now)
	defer s.db.Close()
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.prepareForwardReceiverSwitchTx(context.Background(), tx, accountID, newReceiverID); err != nil {
		t.Fatalf("prepareForwardReceiverSwitchTx failed: %v", err)
	}
	if !legacyInsertGuarded {
		t.Fatal("expected receiver_imap_sync_states insert to guard r.shared=FALSE")
	}
	if !sharedSnapshotExecuted {
		t.Fatal("expected prepareForwardReceiverSwitchTx to snapshot shared_receiver_sync_states into forward_drain_sync_states")
	}
	if snapshotAccountArg != accountID || snapshotReceiverArg != oldReceiverID {
		t.Fatalf("unexpected snapshot args: account=%d receiver=%d (want %d, %d)", snapshotAccountArg, snapshotReceiverArg, accountID, oldReceiverID)
	}
}
