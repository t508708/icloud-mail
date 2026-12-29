package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
)

func TestHealAccountAutoLoginStateIfMatched(t *testing.T) {
	now := time.Date(2026, 12, 29, 15, 0, 0, 0, time.UTC)
	lastAttempt := now.Add(-10 * time.Minute)
	oldDemand := now.Add(-5 * time.Minute)
	newDemand := now.Add(-1 * time.Minute)

	expected := domain.AccountAutoLoginState{
		AccountID:      78,
		Channel:        domain.AutoLoginChannelICloudWeb,
		ConfigRevision: 2,
		Status:         "needs_action",
		Failures:       2,
		LastErrorCode:  "APPLE_CREDENTIALS_INVALID",
		LastAttemptAt:  &lastAttempt,
		DemandedAt:     &oldDemand,
	}
	next := expected
	next.Status = "idle"
	next.Failures = 0
	next.LastErrorCode = ""
	next.NextAttemptAt = nil
	next.DemandedAt = nil

	makeStateRows := func(st domain.AccountAutoLoginState) *stubRows {
		return &stubRows{
			cols: []string{
				"account_id", "channel", "config_revision", "status", "failures",
				"last_error_code", "last_attempt_at", "last_success_at", "next_attempt_at", "demanded_at",
			},
			data: [][]driver.Value{{
				st.AccountID, st.Channel, st.ConfigRevision, st.Status, int64(st.Failures),
				st.LastErrorCode, nullableTimestamp(st.LastAttemptAt), nullableTimestamp(st.LastSuccessAt),
				nullableTimestamp(st.NextAttemptAt), nullableTimestamp(st.DemandedAt),
			}},
		}
	}

	t.Run("matched_update_clears_demanded_at_to_null", func(t *testing.T) {
		var capturedSQL string
		var capturedArgs []driver.NamedValue
		s := newStubStore(&stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_auto_login_configs"):
					if !strings.Contains(q, "frozen_locked") {
						t.Fatalf("eligibility query missing frozen_locked guard: %s", q)
					}
					return &stubRows{cols: []string{"eligible"}, data: [][]driver.Value{{true}}}, nil
				case strings.Contains(q, "FROM account_auto_login_states"):
					return makeStateRows(expected), nil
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
		}, now)
		defer s.db.Close()

		updated, err := s.HealAccountAutoLoginStateIfMatched(context.Background(), expected, next)
		if err != nil || !updated {
			t.Fatalf("HealAccountAutoLoginStateIfMatched = (%v, %v), want (true, nil)", updated, err)
		}
		for _, want := range []string{
			"UPDATE account_auto_login_states",
			"status = $1",
			"failures = $2",
			"last_error_code = $3",
			"demanded_at = $7",
			"WHERE account_id = $8 AND channel = $9 AND config_revision = $10",
		} {
			if !strings.Contains(capturedSQL, want) {
				t.Fatalf("expected SQL containing %q, got:\n%s", want, capturedSQL)
			}
		}
		if len(capturedArgs) != 10 {
			t.Fatalf("arg count = %d, want 10", len(capturedArgs))
		}
		if capturedArgs[0].Value != "idle" || capturedArgs[1].Value != int64(0) || capturedArgs[2].Value != "" {
			t.Fatalf("unexpected healed status/failures/code args: %v, %v, %v", capturedArgs[0].Value, capturedArgs[1].Value, capturedArgs[2].Value)
		}
		if capturedArgs[6].Value != nil {
			t.Fatalf("demanded_at arg = %v, want nil (SQL NULL)", capturedArgs[6].Value)
		}
	})

	t.Run("concurrent_new_demand_rejects_write", func(t *testing.T) {
		current := expected
		current.DemandedAt = &newDemand
		updateCalled := false
		s := newStubStore(&stubConn{
			queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(q, "SELECT updated_at FROM accounts"):
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_auto_login_configs"):
					return &stubRows{cols: []string{"eligible"}, data: [][]driver.Value{{true}}}, nil
				case strings.Contains(q, "FROM account_auto_login_states"):
					return makeStateRows(current), nil
				default:
					return &stubRows{}, nil
				}
			},
			execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(q, "UPDATE account_auto_login_states") {
					updateCalled = true
				}
				return driver.RowsAffected(1), nil
			},
		}, now)
		defer s.db.Close()

		updated, err := s.HealAccountAutoLoginStateIfMatched(context.Background(), expected, next)
		if err != nil || updated {
			t.Fatalf("concurrent new demand must reject write: got (%v, %v), want (false, nil)", updated, err)
		}
		if updateCalled {
			t.Fatalf("UPDATE must not execute when current state differs from expected")
		}
	})

	t.Run("concurrent_status_change_or_missing_row_rejects_write", func(t *testing.T) {
		for _, name := range []string{"status_changed", "missing_row", "ineligible"} {
			t.Run(name, func(t *testing.T) {
				updateCalled := false
				s := newStubStore(&stubConn{
					queryFn: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
						switch {
						case strings.Contains(q, "SELECT updated_at FROM accounts"):
							return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
						case strings.Contains(q, "SELECT EXISTS(SELECT 1 FROM account_auto_login_configs"):
							return &stubRows{cols: []string{"eligible"}, data: [][]driver.Value{{name != "ineligible"}}}, nil
						case strings.Contains(q, "FROM account_auto_login_states"):
							if name == "missing_row" {
								return nil, sql.ErrNoRows
							}
							changed := expected
							changed.Status = "logging_in"
							return makeStateRows(changed), nil
						default:
							return &stubRows{}, nil
						}
					},
					execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
						if strings.Contains(q, "UPDATE account_auto_login_states") {
							updateCalled = true
						}
						return driver.RowsAffected(1), nil
					},
				}, now)
				defer s.db.Close()

				updated, err := s.HealAccountAutoLoginStateIfMatched(context.Background(), expected, next)
				if err != nil || updated {
					t.Fatalf("case %s: got (%v, %v), want (false, nil)", name, updated, err)
				}
				if updateCalled {
					t.Fatalf("case %s: UPDATE must not execute", name)
				}
			})
		}
	})

	t.Run("invalid_arguments_return_err_invalid_auto_login_state", func(t *testing.T) {
		s := newStubStore(&stubConn{}, now)
		defer s.db.Close()

		badCases := []struct {
			name string
			exp  domain.AccountAutoLoginState
			nxt  domain.AccountAutoLoginState
		}{
			{
				name: "bad_channel",
				exp:  domain.AccountAutoLoginState{AccountID: 1, Channel: "invalid", ConfigRevision: 1},
				nxt:  domain.AccountAutoLoginState{AccountID: 1, Channel: "invalid", ConfigRevision: 1, Status: "idle"},
			},
			{
				name: "channel_mismatch",
				exp:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1},
				nxt:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelAppleAccount, ConfigRevision: 1, Status: "idle"},
			},
			{
				name: "zero_account",
				exp:  domain.AccountAutoLoginState{AccountID: 0, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1},
				nxt:  domain.AccountAutoLoginState{AccountID: 0, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1, Status: "idle"},
			},
			{
				name: "revision_mismatch",
				exp:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1},
				nxt:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 2, Status: "idle"},
			},
			{
				name: "empty_status",
				exp:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1},
				nxt:  domain.AccountAutoLoginState{AccountID: 1, Channel: domain.AutoLoginChannelICloudWeb, ConfigRevision: 1, Status: "   "},
			},
		}
		for _, tc := range badCases {
			updated, err := s.HealAccountAutoLoginStateIfMatched(context.Background(), tc.exp, tc.nxt)
			if updated || !errors.Is(err, ErrInvalidAutoLoginState) {
				t.Fatalf("case %s: got (%v, %v), want (false, ErrInvalidAutoLoginState)", tc.name, updated, err)
			}
		}
	})
}

func TestHealAccountAutoLoginSaveStateClearsIdleFromNeedsActionSQL(t *testing.T) {
	now := time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)
	var capturedSQL string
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
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO account_auto_login_states") {
				capturedSQL = q
			}
			return driver.RowsAffected(1), nil
		},
	}, now)
	defer s.db.Close()

	err := s.SaveAccountAutoLoginState(context.Background(), domain.AccountAutoLoginState{
		AccountID:      78,
		Channel:        domain.AutoLoginChannelICloudWeb,
		ConfigRevision: 1,
		Status:         "idle",
		LastErrorCode:  "",
		DemandedAt:     nil,
	})
	if err != nil {
		t.Fatalf("SaveAccountAutoLoginState: %v", err)
	}
	wantClause := "WHEN excluded.demanded_at IS NULL AND excluded.status = 'idle' AND excluded.last_error_code = '' AND account_auto_login_states.status = 'needs_action'"
	if !strings.Contains(capturedSQL, wantClause) {
		t.Fatalf("expected SQL containing %q, got:\n%s", wantClause, capturedSQL)
	}
}
