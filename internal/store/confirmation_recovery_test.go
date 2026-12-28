package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

type trackingStubConn struct {
	stubConn
	beginTxCount atomic.Int64
	commitCount  atomic.Int64
	rollbackCnt  atomic.Int64
}

type trackingStubTx struct {
	conn *trackingStubConn
}

func (t *trackingStubTx) Commit() error {
	t.conn.commitCount.Add(1)
	return nil
}

func (t *trackingStubTx) Rollback() error {
	t.conn.rollbackCnt.Add(1)
	return nil
}

func (c *trackingStubConn) Begin() (driver.Tx, error) {
	c.beginTxCount.Add(1)
	return &trackingStubTx{conn: c}, nil
}

func (c *trackingStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	c.beginTxCount.Add(1)
	return &trackingStubTx{conn: c}, nil
}

type trackingStubConnector struct{ conn *trackingStubConn }

func (c trackingStubConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (trackingStubConnector) Driver() driver.Driver                          { return nil }

func newTrackingStubStore(conn *trackingStubConn, now time.Time) *Store {
	return &Store{
		db:                sql.OpenDB(trackingStubConnector{conn: conn}),
		now:               func() time.Time { return now },
		runtimeInstanceID: "node-local",
	}
}

func testRecoveryAccountRow(now time.Time, id int64, email string) []driver.Value {
	return []driver.Value{
		id, int64(0), false, "acct", email, "primary", "", "imap", "imap.mail.me.com", int64(993),
		email, "enc-pw", true, "ok", "", timestamp(now), timestamp(now), timestamp(now),
		int64(1), int64(0), "icloud", "", int64(1), int64(1),
		false, "", "", int64(0), "", false, int64(0), "", "[]",
	}
}

func testRecoveryAliasRow(now time.Time, id, accountID int64, address, label string, enabled bool, syncStatus, syncError, credMode, credCipher string) []driver.Value {
	return []driver.Value{
		id, accountID, "acct@icloud.com", address, label,
		nil, "", secure.HashToken("icm_test_key"),
		"icm_test", credMode, credCipher, []byte("imap-hash"),
		"oauth-id", []byte("refresh-hash"), int64(1),
		int64(1), int64(1),
		enabled, syncStatus, syncError,
		timestamp(now), nil, timestamp(now), timestamp(now),
		nil, false,
		int64(0),
		"imap", int64(0),
	}
}

func testRecoverySessionRow(now time.Time, accountID int64) []driver.Value {
	return []driver.Value{
		accountID, "sess-ct", "acct@icloud.com", "global", true,
		timestamp(now), timestamp(now), timestamp(now),
		nil, "healthy", timestamp(now),
	}
}

type fakeHMEIntentCipher struct {
	RowCipher
	decryptFn func(accountID int64, ct string) (string, error)
}

func (f fakeHMEIntentCipher) DecryptHMEIntentAPIKey(accountID int64, ct string) (string, error) {
	return f.decryptFn(accountID, ct)
}

func TestConfirmationRecovery_ListAndConfirmPendingAliasFromDirectory(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	t.Run("list_orders_pending_before_timeout_and_allows_v2_without_pending_key", func(t *testing.T) {
		var listSQL string
		var listArgs []driver.NamedValue
		row1 := append(testRecoveryAliasRow(now, 101, 7, "pend@icloud.com", "p", false, "pending", domain.AppleAliasConfirmationPending, "v2", "cred-1"), "ak2.pending", timestamp(now.Add(-5*time.Minute)), "web", "rem-101")
		row2 := append(testRecoveryAliasRow(now, 102, 7, "tout@icloud.com", "t", false, "error", domain.AppleAliasConfirmationTimeout, "v2", "cred-2"), "", timestamp(now.Add(-40*time.Minute)), "apple_account", "rem-102")

		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "LEFT JOIN pending_alias_api_keys p ON p.alias_id = al.id"):
					listSQL = q
					listArgs = append([]driver.NamedValue(nil), args...)
					return &stubRows{cols: make([]string, len(row1)), data: [][]driver.Value{row1, row2}}, nil
				case strings.Contains(q, "FROM apple_alias_creation_candidates"):
					t.Fatalf("ListDirectoryConfirmablePendingAliases must not issue per-row provenance query:\n%s", q)
					return nil, nil
				default:
					return &stubRows{}, nil
				}
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()

		got, err := s.ListDirectoryConfirmablePendingAliases(context.Background(), 7)
		if err != nil {
			t.Fatalf("ListDirectoryConfirmablePendingAliases: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2", len(got))
		}
		if got[0].ID != 101 || got[0].CreationChannel != "web" || got[0].CreationRemoteID != "rem-101" || got[0].APIKeyCiphertext != "ak2.pending" {
			t.Fatalf("unexpected first item: %+v", got[0])
		}
		if got[1].ID != 102 || got[1].CreationChannel != "apple_account" || got[1].CreationRemoteID != "rem-102" || got[1].APIKeyCiphertext != "" {
			t.Fatalf("unexpected second item: %+v", got[1])
		}
		for _, want := range []string{
			"COALESCE(p.api_key_ciphertext, '')",
			"COALESCE(p.created_at, al.created_at)",
			"COALESCE(c.channel, ''), COALESCE(c.remote_id, '')",
			"LEFT JOIN pending_alias_api_keys p ON p.alias_id = al.id",
			"LEFT JOIN apple_alias_creation_candidates c ON c.alias_id = al.id",
			"al.last_sync_error IN ($2, $3)",
			"p.alias_id IS NOT NULL OR (al.credential_mode = $4 AND COALESCE(al.credential_ciphertext, '') <> '')",
			"ORDER BY CASE WHEN al.last_sync_error = $5 THEN 0 ELSE 1 END, COALESCE(p.created_at, al.created_at), al.id",
		} {
			if !strings.Contains(listSQL, want) {
				t.Fatalf("list SQL missing %q:\n%s", want, listSQL)
			}
		}
		if len(listArgs) != 5 ||
			listArgs[0].Value != int64(7) ||
			listArgs[1].Value != domain.AppleAliasConfirmationPending ||
			listArgs[2].Value != domain.AppleAliasConfirmationTimeout ||
			listArgs[3].Value != domain.AliasCredentialModeV2 ||
			listArgs[4].Value != domain.AppleAliasConfirmationPending {
			t.Fatalf("unexpected list args: %v", listArgs)
		}
	})

	runConfirm := func(t *testing.T, marker string, occupancy int64) (domain.Alias, error, bool, string, []string) {
		t.Helper()
		var selectSQL string
		var execSQLs []string
		aliasRow := testRecoveryAliasRow(now, 101, 7, "cand@icloud.com", "lbl", true, "pending", "", "v2", "cred-1")
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT a.enabled") && strings.Contains(q, "a.imap_username"):
					return &stubRows{cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
						data: [][]driver.Value{{true, "icloud", "", "acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "SELECT al.id, al.last_sync_error"):
					selectSQL = q
					return &stubRows{cols: []string{"id", "last_sync_error"}, data: [][]driver.Value{{int64(101), marker}}}, nil
				case strings.Contains(q, "SELECT COUNT(*) FROM aliases"):
					return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{occupancy}}}, nil
				case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
					return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				execSQLs = append(execSQLs, q)
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()
		s.poolEnrollDirty.Store(false)
		got, err := s.ConfirmPendingAliasFromDirectory(context.Background(), 7, "CAND@icloud.com")
		return got, err, s.poolEnrollDirty.Load(), selectSQL, execSQLs
	}

	t.Run("confirm_pending_uses_pending_capacity_allows_exact_max_and_marks_dirty", func(t *testing.T) {
		got, err, dirty, selectSQL, execSQLs := runConfirm(t, domain.AppleAliasConfirmationPending, int64(domain.MaxEnabledAliasesPerAccount))
		if err != nil {
			t.Fatalf("ConfirmPendingAliasFromDirectory(PENDING): %v", err)
		}
		if got.ID != 101 || !got.Enabled {
			t.Fatalf("unexpected confirmed alias: %+v", got)
		}
		if !dirty {
			t.Fatal("expected markPoolEnrollDirty() to be set after commit")
		}
		if !strings.Contains(selectSQL, "FOR UPDATE OF al") || !strings.Contains(selectSQL, "hme_creation_intents") {
			t.Fatalf("expected FOR UPDATE OF al and hme_creation_intents guard in LEFT JOIN lock query:\n%s", selectSQL)
		}
		joined := strings.Join(execSQLs, "\n")
		for _, want := range []string{"UPDATE aliases SET enabled = TRUE", "DELETE FROM apple_alias_candidate_reviews", "UPDATE accounts SET updated_at ="} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing expected write %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("confirm_timeout_strictly_rejects_at_max_and_allows_below_max", func(t *testing.T) {
		if _, err, dirty, _, _ := runConfirm(t, domain.AppleAliasConfirmationTimeout, int64(domain.MaxEnabledAliasesPerAccount)); !errors.Is(err, ErrAliasLimit) {
			t.Fatalf("TIMEOUT at max err = %v, want ErrAliasLimit", err)
		} else if dirty {
			t.Fatal("poolEnrollDirty must remain false on rejected TIMEOUT confirm")
		}
		got, err, dirty, _, _ := runConfirm(t, domain.AppleAliasConfirmationTimeout, int64(domain.MaxEnabledAliasesPerAccount-1))
		if err != nil {
			t.Fatalf("TIMEOUT below max err = %v", err)
		}
		if got.ID != 101 || !dirty {
			t.Fatalf("got=%+v dirty=%v", got, dirty)
		}
	})

	t.Run("confirm_reviewed_alias_marks_pool_enroll_dirty", func(t *testing.T) {
		aliasRow := testRecoveryAliasRow(now, 109, 7, "rev@icloud.com", "lbl", true, "pending", "", "v2", "cred-1")
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT a.enabled") && strings.Contains(q, "a.imap_username"):
					return &stubRows{cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
						data: [][]driver.Value{{true, "icloud", "", "acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "FROM apple_alias_candidate_reviews") || strings.Contains(q, "JOIN apple_alias_candidate_reviews"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(109)}}}, nil
				case strings.Contains(q, "SELECT COUNT(*) FROM aliases"):
					return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
					return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(string, []driver.NamedValue) (driver.Result, error) {
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()
		s.poolEnrollDirty.Store(false)

		if _, err := s.ConfirmReviewedAliasFromDirectory(context.Background(), 7, "rev@icloud.com"); err != nil {
			t.Fatalf("ConfirmReviewedAliasFromDirectory: %v", err)
		}
		if !s.poolEnrollDirty.Load() {
			t.Fatal("ConfirmReviewedAliasFromDirectory must call markPoolEnrollDirty after commit")
		}
	})
}

func TestConfirmationRecovery_ConfirmPendingAutoAliasConcurrentIdempotent(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	aliasRow := testRecoveryAliasRow(now, 42, 7, "raced@icloud.com", "lbl", true, "pending", "", "v2", "enc-cred")
	sessionRow := testRecoverySessionRow(now, 7)

	run := func(t *testing.T, enabled bool, marker string, hasPending bool, credMode, credCipher string) (domain.Alias, domain.AppleWebSession, error, []string, bool) {
		t.Helper()
		var execSQLs []string
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT email, apple_login_id FROM accounts"):
					return &stubRows{cols: []string{"email", "apple_login_id"}, data: [][]driver.Value{{"acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "SELECT a.enabled") && strings.Contains(q, "a.imap_username"):
					return &stubRows{cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
						data: [][]driver.Value{{true, "icloud", "", "acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "SELECT al.enabled, al.last_sync_error, c.channel"):
					return &stubRows{
						cols: []string{"enabled", "last_sync_error", "channel", "has_pending_key", "credential_mode", "credential_ciphertext"},
						data: [][]driver.Value{{enabled, marker, "web", hasPending, credMode, credCipher}},
					}, nil
				case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
					return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
				case strings.Contains(q, "FROM apple_web_sessions"):
					return &stubRows{cols: make([]string, len(sessionRow)), data: [][]driver.Value{sessionRow}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				execSQLs = append(execSQLs, q)
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()
		s.poolEnrollDirty.Store(false)
		alias, sess, err := s.ConfirmPendingAutoAlias(context.Background(), domain.AppleWebSession{
			AccountID:     7,
			AppleID:       "acct@icloud.com",
			Ciphertext:    "sess-ct",
			Region:        "global",
			Authenticated: true,
		}, 42)
		return alias, sess, err, execSQLs, s.poolEnrollDirty.Load()
	}

	for _, tc := range []struct {
		name       string
		hasPending bool
		credMode   string
		credCipher string
	}{
		{name: "enabled_with_pending_key", hasPending: true, credMode: "legacy", credCipher: ""},
		{name: "enabled_with_v2_material_without_pending_key", hasPending: false, credMode: "v2", credCipher: "enc-cred"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alias, sess, err, execSQLs, dirty := run(t, true, "", tc.hasPending, tc.credMode, tc.credCipher)
			if err != nil {
				t.Fatalf("expected idempotent success, got err: %v", err)
			}
			if alias.ID != 42 || sess.AccountID != 7 {
				t.Fatalf("unexpected result alias=%+v sess=%+v", alias, sess)
			}
			if dirty {
				t.Fatal("idempotent concurrent confirmation must not re-mark poolEnrollDirty")
			}
			joined := strings.Join(execSQLs, "\n")
			if !strings.Contains(joined, "INSERT INTO apple_web_sessions") {
				t.Fatalf("expected rotated session save, got:\n%s", joined)
			}
			for _, forbidden := range []string{"UPDATE aliases", "UPDATE accounts", "pool_members", "alias_creation_events"} {
				if strings.Contains(joined, forbidden) {
					t.Fatalf("idempotent path must not execute %q, got:\n%s", forbidden, joined)
				}
			}
		})
	}

	t.Run("disabled_without_pending_key_still_rejected", func(t *testing.T) {
		if _, _, err, _, _ := run(t, false, domain.AppleAliasConfirmationPending, false, "v2", "enc-cred"); err == nil {
			t.Fatal("expected error when disabled draft lacks pending_alias_api_keys row")
		}
	})

	t.Run("enabled_with_non_empty_marker_rejected", func(t *testing.T) {
		if _, _, err, _, _ := run(t, true, "SOME_ERR", true, "v2", "enc-cred"); err == nil {
			t.Fatal("expected error when enabled alias still carries last_sync_error")
		}
	})
}

func TestConfirmationRecovery_CheckpointHMECreationIntentIdempotent(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	hash := secure.HashToken("icm_intent_secret")
	intent := HMECreationIntent{
		ID:         "intent-1",
		AccountID:  7,
		LeaseToken: "tok-1",
		APIKeyHash: hash,
	}

	for _, tc := range []struct {
		name      string
		queryRows [][]driver.Value
		wantErr   error
	}{
		{
			name:      "already_confirmed_with_matching_hash_returns_nil",
			queryRows: [][]driver.Value{{true, hash}},
			wantErr:   nil,
		},
		{
			name:      "hash_mismatch_returns_pending",
			queryRows: [][]driver.Value{{true, secure.HashToken("icm_other_secret")}},
			wantErr:   ErrAliasConfirmationPending,
		},
		{
			name:      "disabled_alias_returns_pending",
			queryRows: [][]driver.Value{{false, hash}},
			wantErr:   ErrAliasConfirmationPending,
		},
		{
			name:      "missing_alias_returns_pending",
			queryRows: nil,
			wantErr:   ErrAliasConfirmationPending,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var execSQL string
			var execArgs []driver.NamedValue
			var lockedAccount bool
			conn := &trackingStubConn{
				stubConn: stubConn{
					execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
						execSQL = q
						execArgs = append([]driver.NamedValue(nil), args...)
						return driver.RowsAffected(0), nil
					},
					queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
						if strings.Contains(q, "SELECT updated_at FROM accounts") {
							lockedAccount = true
							return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
						}
						if !strings.Contains(q, "SELECT enabled, api_key_hash FROM aliases") {
							t.Fatalf("unexpected query: %s", q)
						}
						if len(args) != 2 || args[0].Value != int64(7) || args[1].Value != "done@icloud.com" {
							t.Fatalf("unexpected args: %v", args)
						}
						return &stubRows{cols: []string{"enabled", "api_key_hash"}, data: tc.queryRows}, nil
					},
				},
			}
			s := newTrackingStubStore(conn, now)
			defer s.Close()

			err := s.CheckpointHMECreationIntent(context.Background(), intent, "DONE@icloud.com", "rem-1", true)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v", err, tc.wantErr)
			}
			if !lockedAccount {
				t.Fatalf("checkpoint with non-empty address must lock account row inside tx")
			}
			for _, want := range []string{
				"AND NOT EXISTS (",
				"SELECT 1 FROM aliases al",
				"al.account_id = hme_creation_intents.account_id",
				"al.address = $9",
				"al.api_key_hash <> hme_creation_intents.api_key_hash",
			} {
				if !strings.Contains(execSQL, want) {
					t.Fatalf("checkpoint with address missing %q:\n%s", want, execSQL)
				}
			}
			if len(execArgs) != 9 || execArgs[8].Value != "done@icloud.com" {
				t.Fatalf("unexpected checkpoint args: %v", execArgs)
			}
		})
	}

	t.Run("address_checkpoint_commits_under_account_lock", func(t *testing.T) {
		var lockedAccount bool
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					if strings.Contains(q, "SELECT updated_at FROM accounts") {
						lockedAccount = true
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					}
					return &stubRows{}, nil
				},
				execFn: func(string, []driver.NamedValue) (driver.Result, error) {
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		if err := s.CheckpointHMECreationIntent(context.Background(), intent, "NEW@icloud.com", "rem-2", true); err != nil {
			t.Fatalf("checkpoint err = %v", err)
		}
		if !lockedAccount || conn.commitCount.Load() != 1 {
			t.Fatalf("locked=%v commits=%d, want true, 1", lockedAccount, conn.commitCount.Load())
		}
	})

	t.Run("empty_address_skips_alias_conflict_subquery", func(t *testing.T) {
		var execSQL string
		var execArgs []driver.NamedValue
		conn := &stubConn{
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				execSQL = q
				execArgs = append([]driver.NamedValue(nil), args...)
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()

		if err := s.CheckpointHMECreationIntent(context.Background(), intent, "", "", true); err != nil {
			t.Fatalf("empty address checkpoint err = %v", err)
		}
		if strings.Contains(execSQL, "NOT EXISTS") || len(execArgs) != 8 {
			t.Fatalf("empty address checkpoint should not attach NOT EXISTS guard: args=%d sql=\n%s", len(execArgs), execSQL)
		}
	})
}

func TestConfirmationRecovery_ConfirmHMECreationIntentFromDirectory(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:           7,
		Email:        "acct@icloud.com",
		IMAPUsername: "acct@icloud.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	intentPlain := "icm_intent_plain_key"
	intentHash := secure.HashToken(intentPlain)
	identityKey := hmeIntentIdentity(account)

	buildIntentRow := func(ownerID, addr, remoteID, label, channel string, leaseUntil, createdAt time.Time) []driver.Value {
		return []driver.Value{
			"intent-1", int64(7), channel, addr, remoteID, label, "note",
			intentHash, "icm_12345678", "ak2i.cipher", true, "lease-tok",
			timestamp(leaseUntil), timestamp(createdAt), ownerID, identityKey,
		}
	}

	t.Run("local_active_lease_inserts_new_alias_with_v2_and_marks_dirty", func(t *testing.T) {
		var execSQLs []string
		var insertedLabel string
		var occupancySQL string
		aliasRow := testRecoveryAliasRow(now, 201, 7, "fresh@icloud.com", "fresh", true, "pending", "", "v2", "v2-cipher")
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "fresh@icloud.com", "rem-201", "", icloudWebCreationChannel, now.Add(4*time.Minute), now.Add(-time.Minute))
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
						return &stubRows{cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE account_id=") && strings.Contains(q, "id<>"):
						occupancySQL = q
						return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(domain.MaxEnabledAliasesPerAccount - 1)}}}, nil
					case strings.Contains(q, "INSERT INTO aliases("):
						insertedLabel, _ = args[2].Value.(string)
						return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(201)}}}, nil
					case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
						return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					execSQLs = append(execSQLs, q)
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()
		s.poolEnrollDirty.Store(false)
		s.ConfigureAliasCredentialReuseFactory(func(aliasID, version int64, pendingCiphertext string) (domain.AliasCredentialMaterial, error) {
			return domain.AliasCredentialMaterial{
				Ciphertext:       "v2-cipher",
				APIKeyHash:       intentHash,
				APIKeyPrefix:     "icm_12345678",
				IMAPPasswordHash: secure.HashToken("imap"),
				OAuthClientID:    "oauth-201",
				RefreshTokenHash: secure.HashToken("ref"),
				Version:          version,
			}, nil
		})

		got, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "FRESH@icloud.com", "  ")
		if err != nil {
			t.Fatalf("ConfirmHMECreationIntentFromDirectory(branch 5): %v", err)
		}
		if got.ID != 201 || insertedLabel != "fresh" {
			t.Fatalf("got=%+v insertedLabel=%q want label='fresh'", got, insertedLabel)
		}
		if !s.poolEnrollDirty.Load() || conn.commitCount.Load() != 1 {
			t.Fatalf("expected commit and dirty flag, dirty=%v commits=%d", s.poolEnrollDirty.Load(), conn.commitCount.Load())
		}
		if !strings.Contains(occupancySQL, "hme_creation_intents WHERE account_id=$3 AND id<>$4") {
			t.Fatalf("branch 5 occupancy query must exclude intent id:\n%s", occupancySQL)
		}
		joined := strings.Join(execSQLs, "\n")
		for _, want := range []string{
			"INSERT INTO apple_alias_creation_candidates",
			"UPDATE aliases SET credential_ciphertext =",
			"INSERT INTO pending_alias_api_keys",
			"DELETE FROM hme_creation_intents",
			"UPDATE accounts SET updated_at =",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("branch 5 missing %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("foreign_live_lease_rejected_without_deleting_intent", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			remoteStarted bool
			addr          string
			remoteID      string
			stopped       bool
			stale         bool
			wantRejected  bool
		}{
			{name: "active_owner_rejected", remoteStarted: true, addr: "fresh@icloud.com", remoteID: "rem-1", stopped: false, stale: false, wantRejected: true},
			{name: "started_intent_with_stale_heartbeat_still_rejected", remoteStarted: true, addr: "fresh@icloud.com", remoteID: "rem-1", stopped: false, stale: true, wantRejected: true},
			{name: "unstarted_intent_with_stale_heartbeat_allowed", remoteStarted: false, addr: "", remoteID: "", stopped: false, stale: true, wantRejected: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var execCount int
				aliasRow := testRecoveryAliasRow(now, 211, 7, "fresh@icloud.com", "lbl", true, "pending", "", "v2", "v2-cipher")
				conn := &trackingStubConn{
					stubConn: stubConn{
						queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
							switch {
							case strings.Contains(q, "to_regclass"):
								return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
							case strings.Contains(q, "SELECT updated_at FROM accounts"):
								return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
							case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
								row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
								return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
							case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
								row := []driver.Value{
									"intent-1", int64(7), "web", tc.addr, tc.remoteID, "lbl", "note",
									intentHash, "icm_12345678", "ak2i.cipher", tc.remoteStarted, "lease-tok",
									timestamp(now.Add(4 * time.Minute)), timestamp(now.Add(-60 * time.Second)), "node-other", identityKey,
								}
								return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
							case strings.Contains(q, "FROM runtime_instances"):
								return &stubRows{cols: []string{"stopped", "stale"}, data: [][]driver.Value{{tc.stopped, tc.stale}}}, nil
							case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
								return &stubRows{cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"}}, nil
							case strings.Contains(q, "FROM hme_creation_intents WHERE account_id=") && strings.Contains(q, "id<>"):
								return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
							case strings.Contains(q, "INSERT INTO aliases("):
								return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(211)}}}, nil
							case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
								return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
							default:
								return &stubRows{}, nil
							}
						},
						execFn: func(string, []driver.NamedValue) (driver.Result, error) {
							execCount++
							return driver.RowsAffected(1), nil
						},
					},
				}
				s := newTrackingStubStore(conn, now)
				defer s.Close()

				got, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "fresh@icloud.com", "lbl")
				if tc.wantRejected {
					if !errors.Is(err, ErrAliasConfirmationPending) {
						t.Fatalf("got err=%v, want ErrAliasConfirmationPending", err)
					}
					if execCount != 0 || conn.commitCount.Load() != 0 {
						t.Fatalf("foreign live lease must not write or commit: exec=%d commits=%d", execCount, conn.commitCount.Load())
					}
				} else {
					if err != nil || got.ID != 211 || conn.commitCount.Load() != 1 {
						t.Fatalf("unstarted stale foreign intent should confirm, got=%+v err=%v commits=%d", got, err, conn.commitCount.Load())
					}
				}
			})
		}
	})

	t.Run("intent_address_mismatch_returns_pending", func(t *testing.T) {
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "expected@icloud.com", "rem-1", "lbl", "web", now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					default:
						return &stubRows{}, nil
					}
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		if _, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "different@icloud.com", "lbl"); !errors.Is(err, ErrAliasConfirmationPending) {
			t.Fatalf("address mismatch err = %v, want ErrAliasConfirmationPending", err)
		}
	})

	t.Run("branch2_existing_enabled_idempotent_and_guards_old_label_collision", func(t *testing.T) {
		runBranch2 := func(t *testing.T, intentAddr, intentRemoteID string, existingHash []byte, existingCreatedAt time.Time) (domain.Alias, error, []string, bool) {
			t.Helper()
			var execSQLs []string
			aliasRow := testRecoveryAliasRow(now, 301, 7, "exist@icloud.com", "lbl", true, "ok", "", "v2", "cred")
			conn := &trackingStubConn{
				stubConn: stubConn{
					queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
						switch {
						case strings.Contains(q, "to_regclass"):
							return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
						case strings.Contains(q, "SELECT updated_at FROM accounts"):
							return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
						case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
							row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
							return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
						case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
							row := buildIntentRow("node-local", intentAddr, intentRemoteID, "lbl", "web", now.Add(4*time.Minute), now)
							return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
						case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
							return &stubRows{
								cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"},
								data: [][]driver.Value{{int64(301), int64(7), true, "", existingHash}},
							}, nil
						case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
							return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
						default:
							return &stubRows{}, nil
						}
					},
					execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
						if !strings.Contains(q, "pg_advisory_xact_lock_shared") {
							execSQLs = append(execSQLs, q)
						}
						return driver.RowsAffected(1), nil
					},
				},
			}
			s := newTrackingStubStore(conn, now)
			defer s.Close()
			s.poolEnrollDirty.Store(false)
			alias, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "exist@icloud.com", "lbl")
			return alias, err, execSQLs, s.poolEnrollDirty.Load()
		}

		// Old, recent, or even address-bound intent must reject mismatched credentials without deleting intent.
		for _, tc := range []struct {
			name     string
			addr     string
			remoteID string
			age      time.Duration
		}{
			{name: "unanchored_old", addr: "", remoteID: "", age: -10 * time.Minute},
			{name: "unanchored_recent", addr: "", remoteID: "", age: -10 * time.Second},
			{name: "anchored_addr_remote_mismatch", addr: "exist@icloud.com", remoteID: "rem-301", age: -10 * time.Second},
		} {
			if _, err, execSQLs, _ := runBranch2(t, tc.addr, tc.remoteID, secure.HashToken("old-alias-key"), now.Add(tc.age)); !errors.Is(err, ErrAliasConfirmationPending) {
				t.Fatalf("credential mismatch (%s) err = %v, want ErrAliasConfirmationPending", tc.name, err)
			} else if len(execSQLs) != 0 {
				t.Fatalf("credential mismatch (%s) must not execute writes: %v", tc.name, execSQLs)
			}
		}

		// Matching enabled alias -> deletes intent only, no bump/enroll/event/dirty.
		alias, err, execSQLs, dirty := runBranch2(t, "exist@icloud.com", "", intentHash, now.Add(-10*time.Minute))
		if err != nil {
			t.Fatalf("branch 2 idempotent err = %v", err)
		}
		if alias.ID != 301 || dirty {
			t.Fatalf("alias=%+v dirty=%v", alias, dirty)
		}
		if len(execSQLs) != 1 || !strings.Contains(execSQLs[0], "DELETE FROM hme_creation_intents") {
			t.Fatalf("branch 2 must only delete intent, got execs: %v", execSQLs)
		}
	})

	t.Run("branch3_anchored_hash_mismatch_rejected", func(t *testing.T) {
		var execSQLs []string
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "draft@icloud.com", "rem-401", "lbl", "web", now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
						return &stubRows{
							cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"},
							data: [][]driver.Value{{int64(401), int64(7), false, domain.AppleAliasConfirmationPending, secure.HashToken("other-draft-key")}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					if !strings.Contains(q, "pg_advisory_xact_lock_shared") {
						execSQLs = append(execSQLs, q)
					}
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		if _, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "draft@icloud.com", "lbl"); !errors.Is(err, ErrAliasConfirmationPending) {
			t.Fatalf("branch 3 hash mismatch err = %v, want ErrAliasConfirmationPending", err)
		}
		if len(execSQLs) != 0 || conn.commitCount.Load() != 0 {
			t.Fatalf("branch 3 hash mismatch must not write or commit: execs=%v commits=%d", execSQLs, conn.commitCount.Load())
		}
	})

	t.Run("branch3_existing_pending_no_double_count_capacity", func(t *testing.T) {
		var occupancySQL string
		var execSQLs []string
		aliasRow := testRecoveryAliasRow(now, 401, 7, "draft@icloud.com", "lbl", true, "pending", "", "v2", "cred")
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "draft@icloud.com", "rem-401", "lbl", "web", now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
						return &stubRows{
							cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"},
							data: [][]driver.Value{{int64(401), int64(7), false, domain.AppleAliasConfirmationPending, intentHash}},
						}, nil
					case strings.Contains(q, "FROM aliases WHERE account_id=") && strings.Contains(q, "id<>"):
						occupancySQL = q
						return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(domain.MaxEnabledAliasesPerAccount - 1)}}}, nil
					case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
						return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					execSQLs = append(execSQLs, q)
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()
		s.poolEnrollDirty.Store(false)

		got, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "draft@icloud.com", "lbl")
		if err != nil {
			t.Fatalf("branch 3 err = %v", err)
		}
		if got.ID != 401 || !s.poolEnrollDirty.Load() {
			t.Fatalf("got=%+v dirty=%v", got, s.poolEnrollDirty.Load())
		}
		if !strings.Contains(occupancySQL, "aliases WHERE account_id=$1 AND id<>$2") ||
			!strings.Contains(occupancySQL, "hme_creation_intents WHERE account_id=$4 AND id<>$5") {
			t.Fatalf("branch 3 occupancy query must exclude both aliasID and intentID:\n%s", occupancySQL)
		}
		joined := strings.Join(execSQLs, "\n")
		for _, want := range []string{"UPDATE aliases SET enabled = TRUE", "DELETE FROM apple_alias_candidate_reviews", "DELETE FROM hme_creation_intents", "UPDATE accounts SET updated_at ="} {
			if !strings.Contains(joined, want) {
				t.Fatalf("branch 3 missing %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("branch4_manually_disabled_alias_never_reenabled_or_drops_intent", func(t *testing.T) {
		var writeCount int
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "disabled@icloud.com", "", "lbl", icloudWebCreationChannel, now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
						return &stubRows{
							cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"},
							data: [][]driver.Value{{int64(501), int64(7), false, "", intentHash}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					if !strings.Contains(q, "pg_advisory_xact_lock_shared") {
						writeCount++
					}
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		_, err := s.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "disabled@icloud.com", "lbl")
		if !errors.Is(err, ErrAliasConfirmationPending) {
			t.Fatalf("branch 4 err = %v, want ErrAliasConfirmationPending", err)
		}
		if writeCount != 0 || conn.commitCount.Load() != 0 {
			t.Fatalf("branch 4 must not write or commit, writeCount=%d commits=%d", writeCount, conn.commitCount.Load())
		}
	})

	t.Run("branch1_other_account_ownership_conflict_and_cipher_verification", func(t *testing.T) {
		// Wrong decrypted key hash must be rejected before touching aliases.
		connBadCipher := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "x@icloud.com", "", "lbl", "web", now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					default:
						return &stubRows{}, nil
					}
				},
			},
		}
		sBad := newTrackingStubStore(connBadCipher, now)
		defer sBad.Close()
		sBad.ConfigureRowCipher(fakeHMEIntentCipher{
			decryptFn: func(int64, string) (string, error) { return "wrong_plain", nil },
		})
		if _, err := sBad.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "x@icloud.com", "lbl"); !errors.Is(err, ErrAliasConfirmationPending) {
			t.Fatalf("cipher hash mismatch err = %v, want ErrAliasConfirmationPending", err)
		}

		// Other account owns address -> ErrAliasOwnershipConflict.
		connOtherOwner := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "to_regclass"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "FROM hme_creation_intents WHERE id ="):
						row := buildIntentRow("node-local", "taken@icloud.com", "", "lbl", "web", now.Add(4*time.Minute), now)
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id, account_id, enabled, last_sync_error, api_key_hash FROM aliases"):
						return &stubRows{
							cols: []string{"id", "account_id", "enabled", "last_sync_error", "api_key_hash"},
							data: [][]driver.Value{{int64(601), int64(99), true, "", intentHash}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
			},
		}
		sOther := newTrackingStubStore(connOtherOwner, now)
		defer sOther.Close()
		if _, err := sOther.ConfirmHMECreationIntentFromDirectory(context.Background(), account, "intent-1", "taken@icloud.com", "lbl"); !errors.Is(err, ErrAliasOwnershipConflict) {
			t.Fatalf("branch 1 err = %v, want ErrAliasOwnershipConflict", err)
		}
	})
}

func TestConfirmationRecovery_ReconcileTimedOutAndDirectoryGuard(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	startedAt := now.Add(-15 * time.Second)
	account := domain.Account{
		ID:                   7,
		Email:                "acct@icloud.com",
		IMAPUsername:         "acct@icloud.com",
		MailboxType:          domain.MailboxTypeICloud,
		MailboxConfigVersion: 1,
		Enabled:              true,
	}

	t.Run("timed_out_zero_candidates_skips_transaction", func(t *testing.T) {
		var countSQL string
		var countArgs []driver.NamedValue
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
					countSQL = q
					countArgs = append([]driver.NamedValue(nil), args...)
					return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		removed, err := s.ReconcileTimedOutPendingAliases(context.Background(), account, startedAt)
		if err != nil || removed != 0 {
			t.Fatalf("removed=%d err=%v, want 0, nil", removed, err)
		}
		if conn.beginTxCount.Load() != 0 {
			t.Fatalf("expected 0 transactions on fast path, got %d", conn.beginTxCount.Load())
		}
		for _, want := range []string{"enabled=FALSE", "last_sync_error=$2", "created_at<=$3", "updated_at<=$4"} {
			if !strings.Contains(countSQL, want) {
				t.Fatalf("fast-path count SQL missing %q:\n%s", want, countSQL)
			}
		}
		if len(countArgs) != 4 || countArgs[1].Value != domain.AppleAliasConfirmationTimeout ||
			countArgs[2].Value != timestamp(startedAt) || countArgs[3].Value != timestamp(startedAt) {
			t.Fatalf("unexpected fast-path count args: %v", countArgs)
		}
	})

	t.Run("timed_out_reconcile_filters_protected_rows_and_deletes_stale_drafts", func(t *testing.T) {
		var selectSQL string
		var selectArgs []driver.NamedValue
		var execSQLs []string
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "SELECT COUNT(*) FROM aliases"):
						return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT al.id, al.address FROM aliases al"):
						selectSQL = q
						selectArgs = append([]driver.NamedValue(nil), args...)
						return &stubRows{
							cols: []string{"id", "address"},
							data: [][]driver.Value{{int64(801), "stale-timeout@icloud.com"}},
						}, nil
					case strings.Contains(q, "SELECT COUNT(*) FROM pool_leases"),
						strings.Contains(q, "SELECT COUNT(*) FROM pool_alias_retirement_job_items"):
						return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
					execSQLs = append(execSQLs, q)
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		removed, err := s.ReconcileTimedOutPendingAliases(context.Background(), account, startedAt)
		if err != nil || removed != 1 {
			t.Fatalf("removed=%d err=%v, want 1, nil", removed, err)
		}
		if conn.beginTxCount.Load() != 1 || conn.commitCount.Load() != 1 {
			t.Fatalf("expected 1 tx commit, begin=%d commit=%d", conn.beginTxCount.Load(), conn.commitCount.Load())
		}
		for _, want := range []string{
			"al.enabled=FALSE AND al.last_sync_error=$2",
			"al.created_at<=$3 AND al.updated_at<=$4",
			"NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id=al.id)",
			"NOT EXISTS (SELECT 1 FROM pool_leases l WHERE l.alias_id=al.id)",
			"NOT EXISTS (",
			"FROM hme_creation_intents i",
			"btrim(i.address)<>''",
			"btrim(i.address)='' AND btrim(i.label)<>'' AND btrim(i.label)=btrim(al.label)",
			"FOR UPDATE OF al",
		} {
			if !strings.Contains(selectSQL, want) {
				t.Fatalf("timed-out reconcile SQL missing %q:\n%s", want, selectSQL)
			}
		}
		if len(selectArgs) != 4 || selectArgs[1].Value != domain.AppleAliasConfirmationTimeout ||
			selectArgs[2].Value != timestamp(startedAt) || selectArgs[3].Value != timestamp(startedAt) {
			t.Fatalf("unexpected timed-out select args: %v", selectArgs)
		}
		joined := strings.Join(execSQLs, "\n")
		for _, want := range []string{"pg_advisory_xact_lock_shared", "DELETE FROM aliases WHERE id=", "UPDATE accounts SET updated_at ="} {
			if !strings.Contains(joined, want) {
				t.Fatalf("timed-out reconcile missing %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("reconcile_apple_directory_guards_recently_updated_and_locks_rows", func(t *testing.T) {
		var dirSQL string
		var dirArgs []driver.NamedValue
		conn := &trackingStubConn{
			stubConn: stubConn{
				queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
					case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
						row := testRecoveryAccountRow(now, 7, "acct@icloud.com")
						return &stubRows{cols: make([]string, len(row)), data: [][]driver.Value{row}}, nil
					case strings.Contains(q, "SELECT id,address FROM aliases"):
						dirSQL = q
						dirArgs = append([]driver.NamedValue(nil), args...)
						return &stubRows{cols: []string{"id", "address"}, data: [][]driver.Value{{int64(901), "keep@icloud.com"}}}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(string, []driver.NamedValue) (driver.Result, error) {
					return driver.RowsAffected(1), nil
				},
			},
		}
		s := newTrackingStubStore(conn, now)
		defer s.Close()

		removed, err := s.ReconcileAppleDirectory(context.Background(), account, startedAt, []string{"keep@icloud.com"})
		if err != nil || removed != 0 {
			t.Fatalf("removed=%d err=%v, want 0, nil", removed, err)
		}
		for _, want := range []string{
			"WHERE account_id=$1 AND created_at<=$2 AND updated_at<=$3",
			"AND NOT (enabled=FALSE AND last_sync_error=$4 AND created_at>$5)",
			"AND NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id=aliases.id)",
			"ORDER BY id FOR UPDATE",
		} {
			if !strings.Contains(dirSQL, want) {
				t.Fatalf("ReconcileAppleDirectory missing %q:\n%s", want, dirSQL)
			}
		}
		if len(dirArgs) != 5 ||
			dirArgs[1].Value != timestamp(startedAt) ||
			dirArgs[2].Value != timestamp(startedAt) ||
			dirArgs[3].Value != domain.AppleAliasConfirmationPending ||
			dirArgs[4].Value != timestamp(startedAt.Add(-24*time.Hour)) {
			t.Fatalf("unexpected ReconcileAppleDirectory args: %v", dirArgs)
		}
	})

	t.Run("parameterized_timeout_constant_and_import_empty_intent_guard", func(t *testing.T) {
		var sweepTimeoutArgs []driver.NamedValue
		var pendingQueries [][]driver.NamedValue
		var pendingDeleteArgs []driver.NamedValue
		conn := &stubConn{
			queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "pending_alias_api_keys"):
					if strings.Contains(q, "APPLE_ALIAS_CONFIRMATION_TIMEOUT") {
						t.Fatalf("pending_alias query must parameterize timeout constant: %s", q)
					}
					pendingQueries = append(pendingQueries, append([]driver.NamedValue(nil), args...))
					if strings.Contains(q, "SELECT COUNT(*)") {
						return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
					}
					return &stubRows{}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE aliases") && strings.Contains(q, "last_sync_status='error'") {
					if strings.Contains(q, "APPLE_ALIAS_CONFIRMATION_TIMEOUT") {
						t.Fatalf("sweep query must parameterize timeout constant: %s", q)
					}
					sweepTimeoutArgs = append([]driver.NamedValue(nil), args...)
				}
				if strings.Contains(q, "DELETE FROM pending_alias_api_keys") && strings.Contains(q, "SELECT id FROM aliases") {
					if strings.Contains(q, "APPLE_ALIAS_CONFIRMATION_TIMEOUT") {
						t.Fatalf("delete pending key query must parameterize timeout constant: %s", q)
					}
					pendingDeleteArgs = append([]driver.NamedValue(nil), args...)
				}
				return driver.RowsAffected(0), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()

		if _, err := s.SweepIntermediateStates(context.Background(), now); err != nil {
			t.Fatalf("SweepIntermediateStates: %v", err)
		}
		if len(sweepTimeoutArgs) != 4 || sweepTimeoutArgs[0].Value != domain.AppleAliasConfirmationTimeout {
			t.Fatalf("unexpected sweep timeout args: %v", sweepTimeoutArgs)
		}
		if _, err := s.ListPendingAliasAPIKeysByAccount(context.Background(), 7); err != nil {
			t.Fatalf("ListPendingAliasAPIKeysByAccount: %v", err)
		}
		if _, err := s.CountPendingAliasAPIKeysByAccount(context.Background(), 7); err != nil {
			t.Fatalf("CountPendingAliasAPIKeysByAccount: %v", err)
		}
		if err := s.DeletePendingAliasAPIKeys(context.Background(), 7, []int64{11}); err != nil {
			t.Fatalf("DeletePendingAliasAPIKeys: %v", err)
		}
		if len(pendingQueries) != 2 || pendingQueries[0][2].Value != domain.AppleAliasConfirmationTimeout || pendingQueries[1][2].Value != domain.AppleAliasConfirmationTimeout {
			t.Fatalf("unexpected pending query args: %v", pendingQueries)
		}
		if len(pendingDeleteArgs) != 4 || pendingDeleteArgs[3].Value != domain.AppleAliasConfirmationTimeout {
			t.Fatalf("unexpected pending delete args: %v", pendingDeleteArgs)
		}

		// ImportAliases: empty intent.Address and empty intent.Label must not skip a candidate with empty label.
		aliasRow := testRecoveryAliasRow(now, 701, 7, "new-empty-lbl@icloud.com", "", true, "pending", "", "legacy", "")
		importConn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT a.enabled") && strings.Contains(q, "a.imap_username"):
					return &stubRows{cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
						data: [][]driver.Value{{true, "icloud", "", "acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "SELECT COUNT(*) FROM aliases"):
					return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(0)}}}, nil
				case strings.Contains(q, "FROM hme_creation_intents"):
					return &stubRows{
						cols: make([]string, 15),
						data: [][]driver.Value{{"intent-empty", int64(7), "web", "", "", "", "", []byte("h"), "p", "c", false, "t", timestamp(now.Add(time.Minute)), timestamp(now), ""}},
					}, nil
				case strings.Contains(q, "WHERE al.address ="):
					return &stubRows{cols: make([]string, len(aliasRow))}, nil
				case strings.Contains(q, "INSERT INTO aliases("):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(701)}}}, nil
				case strings.Contains(q, "WHERE al.id ="):
					return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(string, []driver.NamedValue) (driver.Result, error) {
				return driver.RowsAffected(1), nil
			},
		}
		sImport := newStubStore(importConn, now)
		defer sImport.Close()
		res, err := sImport.ImportAliases(context.Background(), 7, []domain.AliasImportCandidate{{
			Address:      "new-empty-lbl@icloud.com",
			Label:        "",
			APIKeyHash:   secure.HashToken("icm_import_key"),
			APIKeyPrefix: "icm_imp",
			Active:       true,
		}})
		if err != nil {
			t.Fatalf("ImportAliases: %v", err)
		}
		if len(res.Created) != 1 || res.Created[0].ID != 701 {
			t.Fatalf("expected empty-label candidate to be imported despite empty-address/empty-label intent, got %+v", res)
		}
	})
}
