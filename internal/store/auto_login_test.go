package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestRecoverStaleAutoLoginStatesPreservesRetryHistory(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cutoff := now.Add(-time.Minute)
	called := false
	s := newStubStore(&stubConn{execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
		called = true
		set := strings.Split(strings.Split(q, "SET ")[1], "WHERE")[0]
		for _, field := range []string{"failures", "demanded_at", "last_error_code", "last_attempt_at"} {
			if strings.Contains(set, field) {
				t.Fatalf("recovery overwrote %s: %s", field, q)
			}
		}
		if !strings.Contains(set, "status = 'retry_wait'") || !strings.Contains(set, "ELSE next_attempt_at END") || !strings.Contains(q, "last_attempt_at <") {
			t.Fatalf("missing retry preservation or strict startup cutoff: %s", q)
		}
		if len(args) != 3 || args[0].Value != timestamp(now) || args[1].Value != timestamp(now.Add(5*time.Minute)) || args[2].Value != timestamp(cutoff) {
			t.Fatalf("unexpected recovery times: %v", args)
		}
		return driver.RowsAffected(2), nil
	}}, now)
	defer s.db.Close()
	if n, err := s.RecoverStaleAutoLoginStates(context.Background(), cutoff); err != nil || n != 2 || !called {
		t.Fatalf("recovery returned %d, %v", n, err)
	}
}

type regionNativeCipher struct {
	RowCipher
	opens int
}

func (c *regionNativeCipher) DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error) {
	c.opens++
	return domain.NativeSessionSecrets{ServiceDataURLs: map[string]string{"mme": "https://setup.icloud.com.cn"}}, nil
}

func (c *regionNativeCipher) DecryptNativeCheckpoint(int64, string, ...string) (domain.NativeSessionSecrets, error) {
	panic("unexpected checkpoint decryption")
}

func regionFixRows(nativeStatus string) *stubRows {
	return &stubRows{
		cols: strings.Split("id,revision,config,email,login,account,web,web_auth,snapshot,native_cipher,native_status", ","),
		data: [][]driver.Value{{int64(7), int64(2), "cn", "a@example.com", "", "global", "cn", true, `{"country_code":"CHN"}`, "native", nativeStatus}},
	}
}

func TestReconcileAutoLoginRegionsDropsWrongAccountEnvelope(t *testing.T) {
	var deleted bool
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			if strings.Contains(q, "SELECT updated_at FROM accounts") {
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{int64(1)}}}, nil
			}
			return regionFixRows("expired"), nil
		},
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE apple_account_sessions") {
				t.Fatalf("metadata-only update would corrupt the envelope: %s", q)
			}
			deleted = strings.Contains(q, "DELETE FROM apple_account_sessions")
			return driver.RowsAffected(1), nil
		},
	}, time.Now())
	defer s.db.Close()
	cipher := &regionNativeCipher{}
	n, err := s.ReconcileAutoLoginRegions(context.Background(), cipher)
	if err != nil || n != 1 || !deleted || cipher.opens != 0 {
		t.Fatalf("account-only correction: n=%d deleted=%v opens=%d err=%v", n, deleted, cipher.opens, err)
	}
}

func TestRegionEvidenceDecryptsOnlyAuthenticatedNativeSessions(t *testing.T) {
	for _, status := range []string{"", "expired", "authenticated"} {
		t.Run(status, func(t *testing.T) {
			cipher := &regionNativeCipher{}
			s := newStubStore(&stubConn{queryFn: func(string, []driver.NamedValue) (driver.Rows, error) {
				return regionFixRows(status), nil
			}}, time.Now())
			defer s.db.Close()
			_, err := scanAutoLoginRegionFix(s.queryRowContext(context.Background(), "SELECT evidence"), cipher)
			want := 0
			if status == "authenticated" {
				want = 1
			}
			if err != nil || cipher.opens != want {
				t.Fatalf("opens=%d want=%d err=%v", cipher.opens, want, err)
			}
		})
	}
}

func TestRequestAccountAutoLoginDemandAdvancesDemandedAtAfterAuthentication(t *testing.T) {
	oldDemand := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	confirmedAt := time.Date(2026, 12, 22, 8, 5, 0, 0, time.UTC)
	newDemand := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	nextAttempt := newDemand.Add(time.Hour)

	cases := []struct {
		name            string
		status          string
		resetBackoff    bool
		bypassBackoff   bool
		wantBypass      bool
		wantSQLSubstr   string
		forbidSQLSubstr string
		wantArgCount    int
		wantSecondArg   bool
	}{
		{name: "bypass_retry", status: "retry_wait", bypassBackoff: true, wantBypass: true, wantArgCount: 5, wantSecondArg: true},
		{name: "bypass_idle", status: "idle", bypassBackoff: true, wantBypass: true, wantArgCount: 5, wantSecondArg: true},
		{name: "bypass_authenticated", status: "authenticated", bypassBackoff: true, wantBypass: true, wantArgCount: 5, wantSecondArg: true},
		{name: "bypass_preserves_action", status: "needs_action", bypassBackoff: true, wantSQLSubstr: "SET demanded_at = CASE", wantArgCount: 5, wantSecondArg: true},
		{name: "bypass_preserves_login", status: "logging_in", bypassBackoff: true, wantSQLSubstr: "SET demanded_at = COALESCE", wantArgCount: 4},
		{name: "bypass_preserves_code", status: "waiting_code", bypassBackoff: true, wantSQLSubstr: "SET demanded_at = COALESCE", wantArgCount: 4},
		{name: "reset_takes_precedence", status: "retry_wait", bypassBackoff: true, resetBackoff: true, wantSQLSubstr: "last_error_code = '', failures = 0", wantArgCount: 4},
		{
			name:            "explicit_reconnect_overwrites_stale_demanded_at",
			status:          "authenticated",
			resetBackoff:    true,
			wantSQLSubstr:   "demanded_at = $1",
			forbidSQLSubstr: "COALESCE(demanded_at",
			wantArgCount:    4,
		},
		{
			name:            "explicit_reconnect_while_logging_in_overwrites_demanded_at",
			status:          "logging_in",
			resetBackoff:    true,
			wantSQLSubstr:   "demanded_at = $1",
			forbidSQLSubstr: "COALESCE(demanded_at",
			wantArgCount:    4,
		},
		{
			name:            "on_demand_reconnect_after_auth_advances_stale_demanded_at",
			status:          "authenticated",
			resetBackoff:    false,
			wantSQLSubstr:   "CASE WHEN demanded_at IS NULL OR demanded_at < $1 THEN $2 ELSE demanded_at END",
			forbidSQLSubstr: "COALESCE(demanded_at",
			wantArgCount:    5,
			wantSecondArg:   true,
		},
		{
			name:          "non_explicit_demand_while_logging_in_preserves_coalesce",
			status:        "logging_in",
			resetBackoff:  false,
			wantSQLSubstr: "COALESCE(demanded_at, $1)",
			wantArgCount:  4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var capturedSQL string
			var capturedArgs []driver.NamedValue
			s := newStubStore(&stubConn{
				queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
					switch {
					case strings.Contains(q, "SELECT updated_at FROM accounts"):
						return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(confirmedAt)}}}, nil
					case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_auto_login_configs"):
						return &stubRows{cols: []string{"eligible"}, data: [][]driver.Value{{true}}}, nil
					case strings.Contains(q, "FROM account_auto_login_states"):
						return &stubRows{
							cols: []string{
								"account_id", "channel", "config_revision", "status", "failures",
								"last_error_code", "last_attempt_at", "last_success_at", "next_attempt_at", "demanded_at",
							},
							data: [][]driver.Value{{
								int64(7), domain.AutoLoginChannelAppleAccount, int64(1), tc.status, int64(3),
								"UPSTREAM_ERROR", nil, timestamp(confirmedAt), timestamp(nextAttempt), timestamp(oldDemand),
							}},
						}, nil
					default:
						return &stubRows{}, nil
					}
				},
				execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
					if strings.Contains(q, "UPDATE account_auto_login_states") {
						capturedSQL = q
						capturedArgs = append([]driver.NamedValue(nil), args...)
					}
					return driver.RowsAffected(1), nil
				},
			}, newDemand)
			defer s.db.Close()

			req := AccountAutoLoginDemand{
				Expected: domain.AccountAutoLoginState{
					AccountID:      7,
					Channel:        domain.AutoLoginChannelAppleAccount,
					ConfigRevision: 1,
					Status:         tc.status,
					Failures:       3,
					LastErrorCode:  "UPSTREAM_ERROR",
					NextAttemptAt:  &nextAttempt,
					LastSuccessAt:  &confirmedAt,
					DemandedAt:     &oldDemand,
				},
				ResetBackoff:  tc.resetBackoff,
				BypassBackoff: tc.bypassBackoff,
			}
			if err := s.RequestAccountAutoLoginDemand(context.Background(), 7, 1, []AccountAutoLoginDemand{req}, newDemand); err != nil {
				t.Fatalf("RequestAccountAutoLoginDemand: %v", err)
			}
			if tc.bypassBackoff && !tc.resetBackoff {
				if strings.Contains(capturedSQL, "failures") || strings.Contains(capturedSQL, "last_error_code") {
					t.Fatalf("bypass discarded failure history: %s", capturedSQL)
				}
				if tc.wantBypass {
					if !strings.Contains(capturedSQL, "status = CASE WHEN status = 'retry_wait' THEN 'idle' ELSE status END") ||
						!strings.Contains(capturedSQL, "next_attempt_at = NULL") ||
						!strings.Contains(capturedSQL, "CASE WHEN demanded_at IS NULL OR demanded_at < $1 THEN $2 ELSE demanded_at END") {
						t.Fatalf("incorrect bypass: %s", capturedSQL)
					}
				} else if strings.Contains(capturedSQL, "status") || strings.Contains(capturedSQL, "next_attempt_at") {
					t.Fatalf("bypass changed protected state: %s", capturedSQL)
				}
			}
			if !strings.Contains(capturedSQL, tc.wantSQLSubstr) {
				t.Fatalf("expected SQL containing %q, got: %s", tc.wantSQLSubstr, capturedSQL)
			}
			if tc.forbidSQLSubstr != "" && strings.Contains(capturedSQL, tc.forbidSQLSubstr) {
				t.Fatalf("forbidden SQL fragment %q present in: %s", tc.forbidSQLSubstr, capturedSQL)
			}
			if len(capturedArgs) != tc.wantArgCount {
				t.Fatalf("arg count = %d, want %d (args=%v)", len(capturedArgs), tc.wantArgCount, capturedArgs)
			}
			if capturedArgs[0].Value != timestamp(newDemand) {
				t.Fatalf("demanded_at arg = %v, want %d", capturedArgs[0].Value, timestamp(newDemand))
			}
			if tc.wantSecondArg && capturedArgs[1].Value != timestamp(newDemand) {
				t.Fatalf("second demanded_at arg = %v, want %d", capturedArgs[1].Value, timestamp(newDemand))
			}
		})
	}
}

func TestSaveAccountAutoLoginStateClearsSatisfiedDemandSQL(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	var capturedSQL string
	var capturedArgs []driver.NamedValue
	s := newStubStore(&stubConn{
		queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "SELECT updated_at FROM accounts"):
				return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
			case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_auto_login_configs"):
				return &stubRows{cols: []string{"eligible"}, data: [][]driver.Value{{true}}}, nil
			default:
				return &stubRows{}, nil
			}
		},
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO account_auto_login_states") {
				capturedSQL = q
				capturedArgs = append([]driver.NamedValue(nil), args...)
			}
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()

	err := s.SaveAccountAutoLoginState(context.Background(), domain.AccountAutoLoginState{
		AccountID:      80,
		Channel:        domain.AutoLoginChannelAppleAccount,
		ConfigRevision: 1,
		Status:         "authenticated",
		LastSuccessAt:  &now,
		DemandedAt:     nil,
	})
	if err != nil {
		t.Fatalf("SaveAccountAutoLoginState: %v", err)
	}
	for _, want := range []string{
		"WHEN excluded.demanded_at IS NULL AND excluded.status = 'authenticated'",
		"AND excluded.last_success_at IS NOT NULL",
		"account_auto_login_states.demanded_at <= excluded.last_success_at",
		"THEN NULL",
	} {
		if !strings.Contains(capturedSQL, want) {
			t.Fatalf("expected atomic demand clear clause %q in SQL:\n%s", want, capturedSQL)
		}
	}
	if len(capturedArgs) != 10 {
		t.Fatalf("capturedArgs len = %d, want 10", len(capturedArgs))
	}
	if capturedArgs[9].Value != nil {
		t.Fatalf("demanded_at arg = %v, want nil", capturedArgs[9].Value)
	}
}
