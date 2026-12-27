package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestPoolEnrollDirtyGatingFastBailAndReconcileFallback(t *testing.T) {
	var nowMu sync.Mutex
	currentNow := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return currentNow
	}
	advanceNow := func(d time.Duration) {
		nowMu.Lock()
		currentNow = currentNow.Add(d)
		nowMu.Unlock()
	}

	var (
		hasAutoEnroll     atomic.Bool
		hasPending        atomic.Bool
		failPoolAccount   atomic.Bool
		poolAccountChecks atomic.Int64
		poolMemberScans   atomic.Int64
		poolMemberInserts atomic.Int64
		lastCandidateSQL  atomic.Value
		lastInsertSQL     atomic.Value
	)

	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM pool_accounts p") && !strings.Contains(q, "WITH eligible_accounts"):
				poolAccountChecks.Add(1)
				if failPoolAccount.Load() {
					return nil, errors.New("transient db error")
				}
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{hasAutoEnroll.Load()}}}, nil
			case strings.Contains(q, "WITH eligible_accounts") && strings.Contains(q, "candidate_ids") && strings.Contains(q, "pool_members"):
				poolMemberScans.Add(1)
				lastCandidateSQL.Store(q)
				return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{hasPending.Load()}}}, nil
			case strings.Contains(q, "FROM pool_leases"):
				return &stubRows{cols: []string{"id"}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO pool_members") {
				poolMemberInserts.Add(1)
				lastInsertSQL.Store(q)
			}
			return driver.RowsAffected(1), nil
		},
	}

	s := newStore(sql.OpenDB(stubConnector{conn: conn}))
	s.now = getNow
	defer s.Close()

	if !s.poolEnrollDirty.Load() {
		t.Fatal("newStore must initialize poolEnrollDirty=true")
	}

	// 1. No auto_enroll accounts -> fast bail with 0 pool_members scans.
	hasAutoEnroll.Store(false)
	if _, err := s.RefreshPoolWithStats(context.Background()); err != nil {
		t.Fatalf("first RefreshPoolWithStats failed: %v", err)
	}
	if poolAccountChecks.Load() != 1 || poolMemberScans.Load() != 0 {
		t.Fatalf("expected 1 pool_accounts check and 0 pool_members scans, got checks=%d scans=%d",
			poolAccountChecks.Load(), poolMemberScans.Load())
	}

	// 2. Repeated calls within 10m with no dirty mutations perform 0 DB scans at all.
	for i := 0; i < 5; i++ {
		advanceNow(time.Minute)
		if _, err := s.RefreshPoolWithStats(context.Background()); err != nil {
			t.Fatalf("idle RefreshPoolWithStats #%d failed: %v", i, err)
		}
	}
	if poolAccountChecks.Load() != 1 || poolMemberScans.Load() != 0 {
		t.Fatalf("expected zero additional scans during 5m idle window, got checks=%d scans=%d",
			poolAccountChecks.Load(), poolMemberScans.Load())
	}

	// 3. After >= 10m fallback interval without dirty flag, reconciliation runs automatically.
	hasAutoEnroll.Store(true)
	hasPending.Store(true)
	advanceNow(6 * time.Minute) // total 11m since last full check
	if _, err := s.RefreshPoolWithStats(context.Background()); err != nil {
		t.Fatalf("10m fallback RefreshPoolWithStats failed: %v", err)
	}
	if poolAccountChecks.Load() != 2 || poolMemberScans.Load() != 1 || poolMemberInserts.Load() != 1 {
		t.Fatalf("expected 10m fallback enroll, got checks=%d scans=%d inserts=%d",
			poolAccountChecks.Load(), poolMemberScans.Load(), poolMemberInserts.Load())
	}
	candSQL, _ := lastCandidateSQL.Load().(string)
	insertSQL, _ := lastInsertSQL.Load().(string)
	for _, want := range []string{
		"WITH eligible_accounts AS MATERIALIZED",
		"candidate_ids AS",
		"EXCEPT",
		"COALESCE((SELECT MIN(enroll_after) FROM eligible_accounts), 0)",
		"FROM candidate_ids c",
		"JOIN pool_accounts p ON p.account_id=al.account_id",
		"JOIN accounts a ON a.id=al.account_id",
		"LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id",
		"al.enabled=TRUE",
		"al.auto_enroll_eligible=TRUE",
		"al.credential_mode='v2'",
		"al.credential_version>0",
		"al.id>p.enroll_after",
	} {
		if !strings.Contains(candSQL, want) {
			t.Fatalf("candidate SQL missing predicate %q: %s", want, candSQL)
		}
		if !strings.Contains(insertSQL, want) {
			t.Fatalf("insert SQL missing predicate %q: %s", want, insertSQL)
		}
	}
	if !strings.Contains(insertSQL, "ORDER BY al.id FOR SHARE OF a,p SKIP LOCKED") || !strings.Contains(insertSQL, "ON CONFLICT(alias_id) DO NOTHING") {
		t.Fatalf("insert SQL missing lock/conflict clauses: %s", insertSQL)
	}

	// 4. Error restores dirty flag and does not advance lastFullAt, so retry runs immediately.
	s.markPoolEnrollDirty()
	failPoolAccount.Store(true)
	if _, err := s.RefreshPoolWithStats(context.Background()); err == nil {
		t.Fatal("expected error when pool_accounts query fails")
	}
	if !s.poolEnrollDirty.Load() {
		t.Fatal("failed enroll scan must preserve poolEnrollDirty=true")
	}
	failPoolAccount.Store(false)
	hasPending.Store(false)
	if _, err := s.RefreshPoolWithStats(context.Background()); err != nil {
		t.Fatalf("retry after failure failed: %v", err)
	}
	if poolMemberScans.Load() != 2 {
		t.Fatalf("expected immediate retry scan after failure, got scans=%d", poolMemberScans.Load())
	}
}

func TestPoolEnrollDirtyWritePathsTriggerDirtyAndWake(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	drainWake := func(ch <-chan struct{}) bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	resetDirty := func(s *Store, wake <-chan struct{}) {
		s.poolEnrollDirty.Store(false)
		for drainWake(wake) {
		}
	}
	assertDirtyAndWoken := func(t *testing.T, name string, s *Store, wake <-chan struct{}) {
		t.Helper()
		if !s.poolEnrollDirty.Load() {
			t.Fatalf("%s: expected poolEnrollDirty=true after commit", name)
		}
		if !drainWake(wake) {
			t.Fatalf("%s: expected PoolMaintenanceWake to be signaled after commit", name)
		}
	}

	t.Run("pool_config_writes", func(t *testing.T) {
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(q, "SELECT a.id FROM accounts a"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "COALESCE(ms.mailbox_type"):
					return &stubRows{cols: []string{"mailbox_type"}, data: [][]driver.Value{{"icloud"}}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()
		wake := s.PoolMaintenanceWake()

		resetDirty(s, wake)
		if _, err := s.SetPoolAccountAndEnroll(context.Background(), 7, true, 50, false); err != nil {
			t.Fatalf("SetPoolAccountAndEnroll: %v", err)
		}
		assertDirtyAndWoken(t, "SetPoolAccountAndEnroll", s, wake)

		resetDirty(s, wake)
		if enabled, _, err := s.EnsurePoolAccountAutoEnroll(context.Background(), 7); err != nil || !enabled {
			t.Fatalf("EnsurePoolAccountAutoEnroll: enabled=%v err=%v", enabled, err)
		}
		assertDirtyAndWoken(t, "EnsurePoolAccountAutoEnroll", s, wake)

		resetDirty(s, wake)
		if updated, _, err := s.EnableAllPoolAccountsAutoEnroll(context.Background()); err != nil || updated != 1 {
			t.Fatalf("EnableAllPoolAccountsAutoEnroll: updated=%v err=%v", updated, err)
		}
		assertDirtyAndWoken(t, "EnableAllPoolAccountsAutoEnroll", s, wake)
	})

	t.Run("account_create_alias_reenable_old_alias_confirm_and_v2_rotation", func(t *testing.T) {
		accountRow := []driver.Value{
			int64(7), int64(0), false, "acct", "acct@icloud.com", "primary", "", "imap", "imap.mail.me.com", int64(993),
			"acct@icloud.com", "enc-pw", true, "ok", "", timestamp(now), timestamp(now), timestamp(now),
			int64(1), int64(0), "icloud", "", int64(1), int64(1),
			false, "", "", int64(0), "", false, int64(0), "", "[]",
		}
		// 29 columns matching aliasColumns.
		aliasRow := []driver.Value{
			int64(42), int64(7), "acct@icloud.com", "old-alias@icloud.com", "lbl",
			nil, "", []byte("hash-v2"),
			"pref", "v2", "enc-cred", []byte("imap-hash"),
			"oauth-id", []byte("refresh-hash"), int64(2),
			int64(1), int64(1),
			true, "ok", "",
			timestamp(now), nil, timestamp(now), timestamp(now),
			nil, false,
			int64(0),
			"imap", int64(0),
		}
		// 11 columns matching appleSessionProjectionColumns.
		sessionRow := []driver.Value{
			int64(7), "sess-ct", "acct@icloud.com", "global", true,
			timestamp(now), timestamp(now), timestamp(now),
			nil, "healthy", timestamp(now),
		}
		conn := &stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "to_regclass"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT account_id") && strings.Contains(q, "FROM aliases WHERE id ="):
					return &stubRows{cols: []string{"account_id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "SELECT enabled, last_sync_error FROM aliases"):
					return &stubRows{cols: []string{"enabled", "last_sync_error"}, data: [][]driver.Value{{false, ""}}}, nil
				case strings.Contains(q, "SELECT credential_version, credential_mode, enabled, last_sync_error"):
					return &stubRows{cols: []string{"credential_version", "credential_mode", "enabled", "last_sync_error"},
						data: [][]driver.Value{{int64(1), "v2", true, ""}}}, nil
				case strings.Contains(q, "SELECT al.enabled, al.last_sync_error, c.channel"):
					return &stubRows{cols: []string{"enabled", "last_sync_error", "channel"},
						data: [][]driver.Value{{false, domain.AppleAliasConfirmationPending, "web"}}}, nil
				case strings.Contains(q, "SELECT email, apple_login_id FROM accounts"):
					return &stubRows{cols: []string{"email", "apple_login_id"},
						data: [][]driver.Value{{"acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "SELECT a.enabled") && strings.Contains(q, "a.imap_username"):
					return &stubRows{cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
						data: [][]driver.Value{{true, "icloud", "", "acct@icloud.com", "acct@icloud.com"}}}, nil
				case strings.Contains(q, "FROM aliases al") && strings.Contains(q, "JOIN accounts ac"):
					return &stubRows{cols: make([]string, len(aliasRow)), data: [][]driver.Value{aliasRow}}, nil
				case strings.Contains(q, "FROM accounts a") && strings.Contains(q, "account_role"):
					return &stubRows{cols: make([]string, len(accountRow)), data: [][]driver.Value{accountRow}}, nil
				case strings.Contains(q, "SELECT COUNT(*) FROM aliases"):
					return &stubRows{cols: []string{"count"}, data: [][]driver.Value{{int64(1)}}}, nil
				case strings.Contains(q, "INSERT INTO accounts("):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
				case strings.Contains(q, "SELECT EXISTS(") && strings.Contains(q, "FROM aliases"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{false}}}, nil
				case strings.Contains(q, "FROM apple_web_sessions"):
					return &stubRows{cols: make([]string, len(sessionRow)), data: [][]driver.Value{sessionRow}}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				return driver.RowsAffected(1), nil
			},
		}
		s := newStubStore(conn, now)
		defer s.Close()
		s.ConfigureAliasCredentialFactory(func(aliasID, version int64) (domain.AliasCredentialMaterial, error) {
			hash32 := func(b byte) []byte {
				out := make([]byte, 32)
				for i := range out {
					out[i] = b
				}
				return out
			}
			return domain.AliasCredentialMaterial{
				Ciphertext:       "cipher-v2",
				APIKeyHash:       hash32(0x11),
				APIKeyPrefix:     "icm_12345678",
				IMAPPasswordHash: hash32(0x22),
				OAuthClientID:    "client-v2",
				RefreshTokenHash: hash32(0x33),
				Version:          version,
			}, nil
		})
		wake := s.PoolMaintenanceWake()

		// Account creation via CreateAccount.
		resetDirty(s, wake)
		if _, err := s.CreateAccount(context.Background(), domain.Account{
			Name:        "acct",
			Email:       "acct@icloud.com",
			AccountRole: domain.AccountRolePrimary,
			ReceiveMode: domain.ReceiveModeNone,
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
		}); err != nil {
			t.Fatalf("CreateAccount: %v", err)
		}
		assertDirtyAndWoken(t, "CreateAccount", s, wake)

		// Alias re-enable via UpdateAliasAdminState -> updateAliasState.
		resetDirty(s, wake)
		enabledTrue := true
		if _, err := s.UpdateAliasAdminState(context.Background(), 42, AliasAdminStateUpdate{Enabled: &enabledTrue}); err != nil {
			t.Fatalf("UpdateAliasAdminState: %v", err)
		}
		assertDirtyAndWoken(t, "UpdateAliasAdminState(reenable)", s, wake)

		// v2 credential rotation via RotateAliasCredentials.
		resetDirty(s, wake)
		if _, err := s.RotateAliasCredentials(context.Background(), 42); err != nil {
			t.Fatalf("RotateAliasCredentials: %v", err)
		}
		assertDirtyAndWoken(t, "RotateAliasCredentials(v2)", s, wake)

		// Old alias confirmation via ConfirmPendingAutoAlias.
		resetDirty(s, wake)
		if _, _, err := s.ConfirmPendingAutoAlias(context.Background(), domain.AppleWebSession{
			AccountID:     7,
			AppleID:       "acct@icloud.com",
			Ciphertext:    "sess-ct",
			Region:        "global",
			Authenticated: true,
		}, 42); err != nil {
			t.Fatalf("ConfirmPendingAutoAlias: %v", err)
		}
		assertDirtyAndWoken(t, "ConfirmPendingAutoAlias", s, wake)
	})
}

func TestPoolNextLeaseExpiry(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	want := now.Add(25 * time.Second)
	var returnNull atomic.Bool
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if !strings.Contains(q, "MIN(expires_at)") || !strings.Contains(q, "FROM pool_leases") {
				t.Fatalf("unexpected query: %s", q)
			}
			if returnNull.Load() {
				return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{nil}}}, nil
			}
			return &stubRows{cols: []string{"min"}, data: [][]driver.Value{{timestamp(want)}}}, nil
		},
	}
	s := newStubStore(conn, now)
	defer s.Close()

	got, ok, err := s.NextPoolLeaseExpiry(context.Background())
	if err != nil || !ok || !got.Equal(want) {
		t.Fatalf("got (%v, %v, %v), want (%v, true, nil)", got, ok, err, want)
	}

	returnNull.Store(true)
	got, ok, err = s.NextPoolLeaseExpiry(context.Background())
	if err != nil || ok || !got.IsZero() {
		t.Fatalf("empty leases got (%v, %v, %v), want (zero, false, nil)", got, ok, err)
	}
}

func TestIMAPSyncEmptyFinalSkipsOKAliasesAndHasMoreKeepsPending(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	expectedVersion := now.Add(-time.Minute)
	alias := domain.Alias{ID: 11, AccountID: 7, Address: "a@icloud.com", Enabled: true}

	runCase := func(t *testing.T, needsAliasUpdate bool, result domain.MailboxSyncResult) (aliasUpdateSQLs []string, accountUpdateStatus string) {
		t.Helper()
		conn := &archiveTestConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "FROM accounts a LEFT JOIN mail_receivers r"):
					return &stubRows{cols: []string{"receiver_id", "source_version"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
				case strings.Contains(q, "SELECT updated_at FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
				case strings.Contains(q, "SELECT EXISTS(") && strings.Contains(q, "FROM aliases"):
					return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{needsAliasUpdate}}}, nil
				case strings.Contains(q, "FROM aliases") && strings.Contains(q, "enabled = TRUE"):
					return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(11)}}}, nil
				case strings.Contains(q, "FROM imap_sync_states st"):
					return &stubRows{
						cols: []string{"uid_validity", "last_uid", "updated_at", "has_window"},
						data: [][]driver.Value{{int64(1), int64(5), timestamp(expectedVersion), false}},
					}, nil
				case strings.Contains(q, "FROM account_self_heal h"):
					return &stubRows{
						cols: []string{"account_id", "state", "c", "p", "np", "lp", "ec", "u", "pt", "ps", "em"},
						data: [][]driver.Value{{int64(7), "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(now), "", int64(0), "a@icloud.com"}},
					}, nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE aliases") {
					aliasUpdateSQLs = append(aliasUpdateSQLs, q)
				}
				if strings.Contains(q, "UPDATE accounts") && strings.Contains(q, "last_sync_status") && len(args) > 0 {
					accountUpdateStatus, _ = args[0].Value.(string)
				}
				return driver.RowsAffected(1), nil
			},
		}
		s := newArchiveTestStore(conn, now)
		defer s.Close()
		if err := s.ApplyMailboxSync(context.Background(), 7, expectedVersion, []domain.Alias{alias}, result, now); err != nil {
			t.Fatalf("ApplyMailboxSync failed: %v", err)
		}
		return aliasUpdateSQLs, accountUpdateStatus
	}

	t.Run("empty_final_sync_all_aliases_ok_skips_alias_update_and_advances_account", func(t *testing.T) {
		aliasSQLs, acctStatus := runCase(t, false, domain.MailboxSyncResult{
			State:   domain.IMAPSyncState{AccountID: 7, UIDValidity: 1, LastUID: 6, UpdatedAt: now},
			HasMore: false,
		})
		if len(aliasSQLs) != 0 {
			t.Fatalf("expected 0 UPDATE aliases statements on clean empty sync, got %d: %v", len(aliasSQLs), aliasSQLs)
		}
		if acctStatus != domain.SyncStatusOK {
			t.Fatalf("account last_sync_status = %q, want %q", acctStatus, domain.SyncStatusOK)
		}
	})

	t.Run("empty_final_sync_repairs_only_stale_or_errored_aliases_conditionally", func(t *testing.T) {
		aliasSQLs, acctStatus := runCase(t, true, domain.MailboxSyncResult{
			State:   domain.IMAPSyncState{AccountID: 7, UIDValidity: 1, LastUID: 6, UpdatedAt: now},
			HasMore: false,
		})
		if len(aliasSQLs) != 1 {
			t.Fatalf("expected 1 conditional UPDATE aliases, got %d", len(aliasSQLs))
		}
		if !strings.Contains(aliasSQLs[0], "last_sync_status <> $1 OR COALESCE(last_sync_error, '') <> '' OR last_synced_at IS NULL") {
			t.Fatalf("expected selective WHERE guard on UPDATE aliases, got: %s", aliasSQLs[0])
		}
		if acctStatus != domain.SyncStatusOK {
			t.Fatalf("account last_sync_status = %q, want %q", acctStatus, domain.SyncStatusOK)
		}
	})

	t.Run("paginated_has_more_true_keeps_pending_and_does_not_promote_ok", func(t *testing.T) {
		aliasSQLs, acctStatus := runCase(t, false, domain.MailboxSyncResult{
			State:   domain.IMAPSyncState{AccountID: 7, UIDValidity: 1, LastUID: 6, UpdatedAt: now},
			HasMore: true,
		})
		if len(aliasSQLs) != 1 {
			t.Fatalf("expected UPDATE aliases when HasMore=true, got %d", len(aliasSQLs))
		}
		if acctStatus != domain.SyncStatusPending {
			t.Fatalf("account last_sync_status = %q, want %q when HasMore=true", acctStatus, domain.SyncStatusPending)
		}
	})

	t.Run("repeated_failure_skips_alias_rewrite_when_unchanged", func(t *testing.T) {
		for _, needsErrUpdate := range []bool{false, true} {
			var aliasUpdates []string
			var acctErrStatus string
			conn := &stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "SELECT updated_at FROM accounts WHERE id ="):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(expectedVersion)}}}, nil
					case strings.Contains(q, "SELECT EXISTS(") && strings.Contains(q, "FROM aliases"):
						return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{needsErrUpdate}}}, nil
					case strings.Contains(q, "FROM account_self_heal h"):
						return &stubRows{
							cols: []string{"account_id", "state", "c", "p", "np", "lp", "ec", "u", "pt", "ps", "em"},
							data: [][]driver.Value{{int64(7), "healthy", int64(0), int64(0), int64(0), int64(0), "", timestamp(now), "", int64(0), "a@icloud.com"}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "UPDATE aliases") {
						aliasUpdates = append(aliasUpdates, q)
					}
					if strings.Contains(q, "UPDATE accounts") && len(args) > 0 {
						acctErrStatus, _ = args[0].Value.(string)
					}
					return driver.RowsAffected(1), nil
				},
			}
			s := newStubStore(conn, now)
			if err := s.RecordMailboxSyncFailure(context.Background(), 7, expectedVersion, "imap timeout", now); err != nil {
				t.Fatalf("RecordMailboxSyncFailure(needs=%v): %v", needsErrUpdate, err)
			}
			s.Close()
			if needsErrUpdate && len(aliasUpdates) != 1 {
				t.Fatalf("expected 1 conditional alias error update, got %d", len(aliasUpdates))
			}
			if !needsErrUpdate && len(aliasUpdates) != 0 {
				t.Fatalf("expected 0 alias rewrites for unchanged failure, got %d", len(aliasUpdates))
			}
			if acctErrStatus != domain.SyncStatusError {
				t.Fatalf("account status = %q, want %q", acctErrStatus, domain.SyncStatusError)
			}
		}
	})
}

func TestMailboxObservationTxSkipsCountsAndExtraJoins(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	observed := domain.Account{
		ID:                   9,
		Enabled:              true,
		Email:                "owner@icloud.com",
		IMAPHost:             "imap.mail.me.com",
		IMAPPort:             993,
		IMAPUsername:         "owner@icloud.com",
		PasswordCiphertext:   "pw-cipher",
		MailboxType:          domain.MailboxTypeICloud,
		EmailSuffix:          "",
		MailboxConfigVersion: 1234,
		MailTransportVersion: 5678,
	}

	var capturedSQL string
	currentRow := []driver.Value{
		true, "owner@icloud.com", "imap.mail.me.com", int64(993),
		"owner@icloud.com", "pw-cipher", "icloud", "", int64(1234), int64(5678),
	}
	var returnNoRows bool
	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			capturedSQL = q
			if returnNoRows {
				return nil, sql.ErrNoRows
			}
			return &stubRows{
				cols: []string{"enabled", "email", "imap_host", "imap_port", "imap_username", "password_ciphertext", "mailbox_type", "email_suffix", "mc_ver", "mt_ver"},
				data: [][]driver.Value{currentRow},
			}, nil
		},
	}
	s := newStubStore(conn, now)
	defer s.Close()

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	if err := s.checkMailboxObservationTx(context.Background(), tx, observed); err != nil {
		t.Fatalf("matching observation failed: %v", err)
	}
	upper := strings.ToUpper(capturedSQL)
	for _, forbidden := range []string{"COUNT(", "ALIASES", "ACCOUNT_PROXY_CONFIGS", "HME_FORWARDING_SNAPSHOTS"} {
		if strings.Contains(upper, forbidden) {
			t.Fatalf("checkMailboxObservationTx must not include %q under FOR UPDATE lock: %s", forbidden, capturedSQL)
		}
	}

	// Drift detection: disabled account -> ErrAliasMailboxSyncStale.
	currentRow[0] = false
	if err := s.checkMailboxObservationTx(context.Background(), tx, observed); !errors.Is(err, ErrAliasMailboxSyncStale) {
		t.Fatalf("disabled account err = %v, want ErrAliasMailboxSyncStale", err)
	}
	currentRow[0] = true

	// Drift detection: MailTransportVersion mismatch -> ErrAliasMailboxSyncStale.
	currentRow[9] = int64(9999)
	if err := s.checkMailboxObservationTx(context.Background(), tx, observed); !errors.Is(err, ErrAliasMailboxSyncStale) {
		t.Fatalf("transport drift err = %v, want ErrAliasMailboxSyncStale", err)
	}
	currentRow[9] = int64(5678)

	// Missing account -> ErrNotFound.
	returnNoRows = true
	if err := s.checkMailboxObservationTx(context.Background(), tx, observed); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing account err = %v, want ErrNotFound", err)
	}
}

func TestArchiveCleanupAsyncCoalesceSkipAndGracefulClose(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)
	var runs atomic.Int64
	block := make(chan struct{})
	firstEntered := make(chan struct{}, 1)
	secondDone := make(chan struct{}, 1)

	conn := &stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "FROM archive_file_gc_intents") {
				n := runs.Add(1)
				if n == 1 {
					select {
					case firstEntered <- struct{}{}:
					default:
					}
					<-block
				} else {
					select {
					case secondDone <- struct{}{}:
					default:
					}
				}
				return &stubRows{cols: []string{"id"}}, nil
			}
			if strings.Contains(q, "FROM archive_eviction_intents") {
				return &stubRows{cols: []string{"message_id"}}, nil
			}
			if strings.Contains(q, "COALESCE(SUM(content_bytes), 0)") {
				return &stubRows{cols: []string{"used"}, data: [][]driver.Value{{int64(0)}}}, nil
			}
			return &stubRows{}, nil
		},
	}
	s := newStubStore(conn, now)
	s.ConfigureMailArchive(t.TempDir(), 64<<20)
	s.archiveUsageKnown.Store(false)

	// 1. Non-positive addedBytes does not spawn worker or enqueue work.
	s.triggerArchiveCleanupAsync(0)
	s.triggerArchiveCleanupAsync(-10)
	s.archiveCleanupMu.Lock()
	workerSpawned := s.archiveCleanupWake != nil
	s.archiveCleanupMu.Unlock()
	if workerSpawned {
		t.Fatal("addedBytes <= 0 must not start archive cleanup worker")
	}

	// 2. Concurrent bursts coalesce into bounded channel without blocking caller.
	// Exceeding the 64MiB fast-path budget forces a second full EnforceMailArchiveLimit run.
	s.triggerArchiveCleanupAsync(512)
	select {
	case <-firstEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("first async archive cleanup did not start")
	}
	for i := 0; i < 20; i++ {
		s.triggerArchiveCleanupAsync(4 << 20)
	}
	close(block)
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("coalesced second async archive cleanup did not run")
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("expected 2 coalesced cleanup runs (1 initial + 1 coalesced burst), got %d", got)
	}

	// 3. Close exits worker cleanly and is idempotent; subsequent triggers are no-ops.
	if err := s.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	s.archiveCleanupMu.Lock()
	doneCh := s.archiveCleanupDone
	s.archiveCleanupMu.Unlock()
	select {
	case <-doneCh:
	default:
		t.Fatal("archive cleanup worker goroutine did not exit before Store.Close returned")
	}
	// Idempotent close & post-close trigger safety.
	s.closeArchiveCleanupWorker()
	s.triggerArchiveCleanupAsync(1024)
}

func TestPoolAndArchiveWave1PerformanceIndexes(t *testing.T) {
	want := map[string]string{
		"idx_aliases_pool_enroll_candidates":          "ON aliases (account_id, id) WHERE enabled = TRUE AND auto_enroll_eligible = TRUE AND credential_mode = 'v2' AND credential_version > 0",
		"idx_account_pacing_events_account_observed":  "ON account_pacing_events (account_id, observed_at)",
		"idx_archived_messages_account_created_bytes": "ON archived_messages (account_id, created_at DESC) INCLUDE (content_bytes)",
	}
	wantObsolete := map[string]bool{
		"account_runtime_leases_until_idx":     true,
		"idx_alias_messages_alias_created_msg": true,
		"account_jobs_ready_idx":               true,
		"idx_account_jobs_due_pending":         true,
		"apple_family_snapshots_checked_idx":   true,
	}
	seen := make(map[string]int, len(additiveQueryIndexes))
	found := make(map[string]string, len(want))
	for _, idx := range additiveQueryIndexes {
		seen[idx.name]++
		if seen[idx.name] > 1 {
			t.Fatalf("duplicate additive query index name: %s", idx.name)
		}
		if wantObsolete[idx.name] {
			t.Fatalf("obsolete index %s must not remain in additiveQueryIndexes", idx.name)
		}
		if _, ok := want[idx.name]; ok {
			found[idx.name] = idx.definition
		}
	}
	for name, def := range want {
		if got, ok := found[name]; !ok || got != def {
			t.Fatalf("index %s = %q (present=%v), want %q", name, got, ok, def)
		}
	}
	seenObsolete := make(map[string]int, len(obsoleteQueryIndexes))
	for _, name := range obsoleteQueryIndexes {
		seenObsolete[name]++
		if seenObsolete[name] > 1 {
			t.Fatalf("duplicate obsolete query index name: %s", name)
		}
	}
	for name := range wantObsolete {
		if seenObsolete[name] != 1 {
			t.Fatalf("missing obsolete query index %s in obsoleteQueryIndexes", name)
		}
	}

	// Verify idempotent CONCURRENTLY creation followed by obsolete index drops.
	var created []string
	var dropped []string
	var sawDrop bool
	s := newStubStore(&stubConn{
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT indisvalid FROM pg_index") && len(args) == 1 {
				name, _ := args[0].Value.(string)
				if _, ok := want[name]; ok {
					return nil, sql.ErrNoRows
				}
				return &stubRows{cols: []string{"indisvalid"}, data: [][]driver.Value{{true}}}, nil
			}
			return &stubRows{}, nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.HasPrefix(q, "CREATE INDEX CONCURRENTLY IF NOT EXISTS ") {
				if sawDrop {
					t.Fatalf("additive index creation happened after obsolete index drop: %s", q)
				}
				created = append(created, q)
			}
			if strings.HasPrefix(q, "DROP INDEX CONCURRENTLY IF EXISTS ") {
				sawDrop = true
				dropped = append(dropped, strings.TrimPrefix(q, "DROP INDEX CONCURRENTLY IF EXISTS "))
			}
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.Close()
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := s.migratePostgresQueryIndexes(context.Background(), conn); err != nil {
		t.Fatalf("migratePostgresQueryIndexes failed: %v", err)
	}
	if len(created) != len(want) {
		t.Fatalf("created %d wave1 indexes, want %d: %v", len(created), len(want), created)
	}
	if len(dropped) != len(obsoleteQueryIndexes) {
		t.Fatalf("dropped %d obsolete indexes, want %d: %v", len(dropped), len(obsoleteQueryIndexes), dropped)
	}
	droppedSet := make(map[string]bool, len(dropped))
	for _, name := range dropped {
		if seenObsolete[name] != 1 {
			t.Fatalf("unexpected dropped obsolete index: %s", name)
		}
		droppedSet[name] = true
	}
	for name := range wantObsolete {
		if !droppedSet[name] {
			t.Fatalf("baseline obsolete index was not dropped: %s", name)
		}
	}
}
