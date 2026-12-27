package store

import (
	"context"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

func issueRow(values ...driver.Value) driver.Rows {
	return &stubRows{cols: make([]string, len(values)), data: [][]driver.Value{values}}
}

func TestRetirementGateCoversRotationColumns(t *testing.T) {
	if len(ciphertextInventoryTargets) != 23 || len(encryptedRotationTables) != 23 {
		t.Fatalf("inventory=%d rotation=%d", len(ciphertextInventoryTargets), len(encryptedRotationTables))
	}
	ctx := context.Background()
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "to_regclass") && args[0].Value == "app_metadata":
			return issueRow(true), nil
		case strings.Contains(q, "FROM app_metadata") && args[0].Value == masterKeyBoundKIDName:
			return issueRow([]byte("k2")), nil
		default:
			return &stubRows{cols: []string{"value"}}, nil
		}
	}}, time.Now())
	defer s.db.Close()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	seen := map[string]bool{}
	payload := base64.RawURLEncoding.EncodeToString(make([]byte, 28))
	for _, target := range ciphertextInventoryTargets {
		col := target.table + "." + target.column
		spec, ok := encryptedRotationTables[target.name]
		if !ok || seen[col] || spec.table != target.table || spec.cipherColumn != target.column || spec.modernVersion != target.versionHint {
			t.Fatalf("unexpected or duplicate target: %+v", target)
		}
		seen[col] = true
		prefix := target.versionHint + "."
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, prefix+"k2."+payload); err != nil {
			t.Fatalf("%s keyed: %v", col, err)
		}
		for _, kid := range []string{"", secure.PrimaryKeyID + "."} {
			if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, prefix+kid+payload); !errors.Is(err, ErrPrimaryKeyRetirementBlocked) {
				t.Fatalf("%s retired key %q: %v", col, kid, err)
			}
		}
	}
}

func TestRebindPostgresEscapeLiteral(t *testing.T) {
	const query = `SELECT '?' WHERE name LIKE ? ESCAPE '\' AND note=E'it\'s ?' LIMIT ? OFFSET ?`
	const want = `SELECT '?' WHERE name LIKE $1 ESCAPE '\' AND note=E'it\'s ?' LIMIT $2 OFFSET $3`
	if got := rebindPostgres(query); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestAuditRoutineAlternativesRespectAdmin(t *testing.T) {
	adminID := int64(8)
	var counted bool
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, auditRoutinePredicate) {
			counted = true
			if !strings.Contains(q, "admin_id = $1") || args[0].Value != adminID || !strings.Contains(q, " AND ("+auditRoutinePredicate+")") {
				t.Errorf("routine count escaped admin filter: %s", q)
			}
		}
		return issueRow(int64(0)), nil
	}}, time.Now())
	defer s.db.Close()
	_, err := s.ListAuditLogsPage(context.Background(), AuditLogFilter{AdminID: &adminID, Offset: maxAuditLogOffset + 1})
	if err != nil || !counted {
		t.Fatalf("routine count=%v: %v", counted, err)
	}
}

func TestListPoolMembersSanitizesSearchInCountAndPage(t *testing.T) {
	calls := 0
	s := newStubStore(&stubConn{queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		if len(args) == 0 {
			return issueRow(int64(0), int64(0), int64(0), int64(0)), nil
		}
		calls++
		if len(args) < 2 || args[0].Value != "%a\ufffdb!%!_!!%" || args[1].Value != "%a\ufffdb!%!_!!%" ||
			!strings.Contains(q, "LIKE $1 ESCAPE '!'") || !strings.Contains(q, "LIKE $2 ESCAPE '!'") {
			t.Errorf("bad search: %s %v", q, args)
		}
		if len(args) == 2 {
			return issueRow(int64(0)), nil
		}
		if !strings.Contains(q, "LIMIT $3 OFFSET $4") {
			t.Errorf("pagination: %s", q)
		}
		return &stubRows{}, nil
	}}, time.Now())
	defer s.db.Close()
	if _, err := s.ListPoolMembers(context.Background(), "", "A\x00B%_!", 10, 0); err != nil || calls != 2 {
		t.Fatalf("search queries=%d err=%v", calls, err)
	}
}

func TestReconcileAppleDirectoryEmptyDoesNotOpenTransaction(t *testing.T) {
	for _, addresses := range [][]string{nil, {}} {
		n, err := (&Store{}).ReconcileAppleDirectory(context.Background(), domain.Account{ID: 1}, time.Now(), addresses)
		if err != nil || n != 0 {
			t.Fatalf("empty directory removed %d: %v", n, err)
		}
	}
}

func TestUpsertAccountRiskStateAllowsLongerFreeze(t *testing.T) {
	now := time.Now().UTC()
	until := now.Add(24 * time.Hour)
	var saved bool
	s := newStubStore(&stubConn{execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
		saved = true
		sql := strings.Join(strings.Fields(q), " ")
		if !strings.Contains(sql, "account_risk_states.frozen_until > excluded.frozen_until THEN account_risk_states.frozen_until ELSE excluded.frozen_until END") || strings.Contains(sql, "OR excluded.frozen_until IS NULL") ||
			!strings.Contains(sql, "excluded.risk_score >= account_risk_states.risk_score") || args[7].Value != until {
			t.Errorf("freeze escalation: %s, %v", sql, args)
		}
		return driver.RowsAffected(1), nil
	}}, now)
	defer s.db.Close()
	err := s.UpsertAccountRiskState(context.Background(), domain.AccountRiskState{
		AccountID: 1, State: domain.RiskStateFrozenRestricted, FrozenUntil: &until, RiskScore: 90,
	})
	if err != nil || !saved {
		t.Fatalf("saved=%v err=%v", saved, err)
	}
}

func TestUpsertAccountRiskStateClearsPermanentFreeze(t *testing.T) {
	now := time.Now().UTC()
	var saved bool
	s := newStubStore(&stubConn{execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
		saved = true
		sql := strings.Join(strings.Fields(q), " ")
		if !strings.Contains(sql, "frozen_until = CASE WHEN excluded.frozen_until IS NULL THEN NULL") || strings.Contains(sql, "OR excluded.frozen_until IS NULL") {
			t.Errorf("permanent freeze clear SQL: %s", sql)
		}
		return driver.RowsAffected(1), nil
	}}, now)
	defer s.db.Close()
	if err := s.UpsertAccountRiskState(context.Background(), domain.AccountRiskState{AccountID: 1, State: domain.RiskStateHealthy}); err != nil || !saved {
		t.Fatalf("saved=%v err=%v", saved, err)
	}
}

func TestTrustedSinceConvertsActiveGenerationMilliseconds(t *testing.T) {
	const ms = int64(1798200000123)
	want := time.UnixMilli(ms)
	s := newStubStore(&stubConn{queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if !strings.Contains(q, "status='active'") {
			t.Errorf("inactive devices included: %s", q)
		}
		if strings.Contains(q, "MIN(g.activated_at * 1000000)") {
			return issueRow(ms * int64(time.Millisecond)), nil
		}
		if !strings.Contains(q, "dg.min_activated_at * 1000000") {
			t.Errorf("missing unit conversion: %s", q)
		}
		return issueRow(int64(1), ms*int64(time.Millisecond)), nil
	}}, want)
	defer s.db.Close()
	ctx := context.Background()
	if got, err := s.GetAccountTrustedSince(ctx, 1); err != nil || got == nil || !got.Equal(want) {
		t.Fatalf("single: %v %v", got, err)
	}
	if all, err := s.ListAccountTrustedSinceMap(ctx); err != nil || !all[1].Equal(want) {
		t.Fatalf("batch: %v %v", all, err)
	}
}

func TestAppleStoreFrameworkStateBoundToAppleID(t *testing.T) {
	ctx := context.Background()
	const login = "new@example.com"
	cipher, err := secure.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	old, err := cipher.EncryptAppleSessionForAccount(1, "old@example.com", storeFrameworkStateChannel, "{}")
	if err != nil {
		t.Fatal(err)
	}
	var saved bool
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM apple_store_sessions"):
				return issueRow(int64(1), login, "123456789012", "", "", "", "authenticated", "ast2.fixture", old, "", "", int64(1)), nil
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return issueRow(int64(1)), nil
			case strings.Contains(q, "SELECT a.email,a.apple_login_id"):
				return issueRow(login, "", "icloud", int64(0)), nil
			default:
				return nil, errors.New("unexpected query: " + q)
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			saved = true
			if args[8].Value != nil || !strings.Contains(q, "CASE WHEN excluded.apple_id<>apple_store_sessions.apple_id THEN excluded.store_framework_state_enc ELSE COALESCE(excluded.store_framework_state_enc,apple_store_sessions.store_framework_state_enc) END") {
				t.Errorf("unexpected framework carry-over: %s", q)
			}
			return driver.RowsAffected(1), nil
		},
	}, time.Now())
	defer s.db.Close()
	s.rowCipher = cipher
	if _, err := s.GetAppleStoreSession(ctx, 1); err == nil || !strings.Contains(err.Error(), "decrypt store framework state") {
		t.Fatalf("wrong identity decryption: %v", err)
	}
	err = s.SaveAppleStoreSession(ctx, AppleStoreSession{
		AccountID: 1, AppleID: login, GUID: "123456789012", Ciphertext: "ast2.fixture", Status: "authenticated",
	}, 0)
	if err != nil || !saved {
		t.Fatalf("save after identity change: %v, saved=%v", err, saved)
	}
}

func TestNativeReceiveMigrationProtectsExplicitNone(t *testing.T) {
	ctx := context.Background()
	var updated bool
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT a.id FROM accounts"):
				if !strings.Contains(q, "a.receiver_migrated=FALSE") || !strings.Contains(q, "a.receive_mode='none'") {
					t.Errorf("migration includes explicit settings: %s", q)
				}
				return issueRow(int64(1)), nil
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return issueRow(int64(1)), nil
			case strings.Contains(q, "SELECT a.enabled AND"):
				return issueRow(true), nil
			default:
				return issueRow("a@example.com", "", int64(1)), nil
			}
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			updated = true
			_, where, _ := strings.Cut(q, "WHERE")
			if !strings.Contains(where, "receiver_migrated=FALSE") || !strings.Contains(where, "receive_mode='none'") {
				t.Errorf("concurrent explicit selection not protected: %s", q)
			}
			return driver.RowsAffected(0), nil
		},
	}, time.Now())
	defer s.db.Close()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := s.migrateNativeReceiveAccounts(ctx, tx); err != nil || !updated {
		t.Fatalf("migration: updated=%v err=%v", updated, err)
	}
}
