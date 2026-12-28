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

type selfHealTestHarness struct {
	store            *Store
	now              time.Time
	accountEnabled   bool
	accountLocked    bool
	lastEnabledQuery string
	receiveMode      string
	hasRow           bool
	row              AccountSelfHeal
	transitions      []SelfHealTransition
	lastDueQuery     string
	syncErrorCleared int
	lastSyncStatus   string
	lastSyncError    string
	migrationQueries []string
}

func newSelfHealTestHarness(now time.Time) *selfHealTestHarness {
	h := &selfHealTestHarness{
		now:            now,
		accountEnabled: true,
		receiveMode:    domain.ReceiveModeNative,
		lastSyncStatus: "error",
		lastSyncError:  "authentication failed",
	}
	conn := &stubConn{}
	conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "to_regclass") && len(args) == 1 && args[0].Value == "app_metadata":
			return &stubRows{cols: []string{"exists"}, data: [][]driver.Value{{true}}}, nil
		case strings.Contains(query, "SELECT value FROM app_metadata WHERE name"):
			return &stubRows{cols: []string{"value"}}, nil
		case strings.Contains(query, "SELECT updated_at FROM accounts"):
			return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(h.now)}}}, nil
		case strings.Contains(query, "SELECT enabled") && strings.Contains(query, "FROM accounts"):
			h.lastEnabledQuery = query
			effective := h.accountEnabled
			if strings.Contains(query, "frozen_locked") && h.accountLocked {
				effective = false
			}
			return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{effective}}}, nil
		case strings.Contains(query, "SELECT receive_mode FROM accounts"):
			return &stubRows{cols: []string{"receive_mode"}, data: [][]driver.Value{{h.receiveMode}}}, nil
		case strings.Contains(query, "SELECT state FROM account_self_heal WHERE account_id"):
			if !h.hasRow {
				return nil, sql.ErrNoRows
			}
			return &stubRows{cols: []string{"state"}, data: [][]driver.Value{{h.row.State}}}, nil
		case strings.Contains(query, "FROM account_self_heal h JOIN accounts a") && strings.Contains(query, "LIMIT 20"):
			h.lastDueQuery = query
			return &stubRows{cols: []string{
				"account_id", "state", "consecutive_errors", "probe_attempts",
				"next_probe_at", "last_probe_at", "last_error_code", "updated_at",
				"probe_token", "probe_started_at", "email", "auth_risk_probe_attempts",
			}}, nil
		case strings.Contains(query, "FROM account_self_heal h JOIN accounts a"):
			if !h.hasRow {
				return nil, sql.ErrNoRows
			}
			return &stubRows{
				cols: []string{
					"account_id", "state", "consecutive_errors", "probe_attempts",
					"next_probe_at", "last_probe_at", "last_error_code", "updated_at",
					"probe_token", "probe_started_at", "email", "auth_risk_probe_attempts",
				},
				data: [][]driver.Value{{
					h.row.AccountID,
					h.row.State,
					int64(h.row.ConsecutiveErrors),
					int64(h.row.ProbeAttempts),
					selfHealTime(h.row.NextProbeAt),
					selfHealTime(h.row.LastProbeAt),
					h.row.LastErrorCode,
					timestamp(h.row.UpdatedAt),
					h.row.ProbeToken,
					selfHealTime(h.row.ProbeStartedAt),
					h.row.AccountEmail,
					int64(h.row.AuthRiskProbeAttempts),
				}},
			}, nil
		case strings.Contains(query, "INSERT INTO audit_logs"):
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(1)}}}, nil
		case strings.Contains(query, "account_mailbox_settings"):
			return &stubRows{
				cols: []string{"enabled", "mailbox_type", "email_suffix", "email", "imap_username"},
				data: [][]driver.Value{{true, "icloud", "", "u@icloud.com", "u@icloud.com"}},
			}, nil
		case strings.Contains(query, "SELECT imap_host,imap_port,receiver_id FROM accounts"):
			return &stubRows{
				cols: []string{"imap_host", "imap_port", "receiver_id"},
				data: [][]driver.Value{{"imap.mail.me.com", int64(993), nil}},
			}, nil
		case strings.Contains(query, "SELECT receiver_id FROM accounts"):
			return &stubRows{
				cols: []string{"receiver_id"},
				data: [][]driver.Value{{nil}},
			}, nil
		case strings.Contains(query, "INSERT INTO mail_receivers"):
			return &stubRows{cols: []string{"id"}, data: [][]driver.Value{{int64(7)}}}, nil
		default:
			return &stubRows{}, nil
		}
	}
	conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
		switch {
		case strings.Contains(query, "INSERT INTO account_self_heal("):
			if !h.hasRow {
				id := args[0].Value.(int64)
				at := timeFromTimestamp(args[1].Value.(int64))
				h.hasRow = true
				h.row = AccountSelfHeal{
					AccountID:    id,
					AccountEmail: "u@icloud.com",
					State:        "healthy",
					UpdatedAt:    at,
				}
			}
		case strings.Contains(query, "UPDATE account_self_heal SET"):
			h.row.State = args[0].Value.(string)
			h.row.ConsecutiveErrors = int(args[1].Value.(int64))
			h.row.ProbeAttempts = int(args[2].Value.(int64))
			h.row.AuthRiskProbeAttempts = int(args[3].Value.(int64))
			h.row.NextProbeAt = batchTime(args[4].Value.(int64))
			h.row.LastProbeAt = batchTime(args[5].Value.(int64))
			h.row.LastErrorCode = args[6].Value.(string)
			h.row.UpdatedAt = timeFromTimestamp(args[7].Value.(int64))
			h.row.ProbeToken = args[8].Value.(string)
			h.row.ProbeStartedAt = batchTime(args[9].Value.(int64))
		case strings.Contains(query, "UPDATE accounts") && strings.Contains(query, "last_sync_status"):
			h.syncErrorCleared++
			h.lastSyncStatus = "pending"
			h.lastSyncError = ""
		case strings.Contains(query, "CREATE TABLE") || strings.Contains(query, "ALTER TABLE"):
			h.migrationQueries = append(h.migrationQueries, query)
		case strings.Contains(query, "INSERT INTO account_self_heal_transitions"):
			h.transitions = append(h.transitions, SelfHealTransition{
				AccountID:  args[0].Value.(int64),
				FromState:  args[1].Value.(string),
				ToState:    args[2].Value.(string),
				ReasonCode: args[3].Value.(string),
				CreatedAt:  timeFromTimestamp(args[4].Value.(int64)),
			})
		}
		return driver.RowsAffected(1), nil
	}
	h.store = newStubStore(conn, now)
	h.store.now = func() time.Time { return h.now }
	return h
}

func (h *selfHealTestHarness) close() { _ = h.store.db.Close() }

func TestSelfHealAuthAndRiskEscalateAfterThreeAttempts(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		errMsg   string
		wantCode string
	}{
		{name: "auth_required", errMsg: "401 authentication failed", wantCode: "auth_required"},
		{name: "risk_control", errMsg: "risk control account locked", wantCode: "risk_control"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
			h := newSelfHealTestHarness(now)
			defer h.close()

			// 3 consecutive errors enter quarantined with initial 5m backoff.
			for i := 0; i < SelfHealErrorThreshold; i++ {
				now = now.Add(time.Second)
				h.now = now
				if err := h.store.ObserveAccountSelfHeal(ctx, 1, tc.errMsg, now); err != nil {
					t.Fatalf("observe %d: %v", i, err)
				}
			}
			if h.row.State != "quarantined" || h.row.NextProbeAt == nil || !h.row.NextProbeAt.Equal(now.Add(5*time.Minute)) {
				t.Fatalf("expected quarantined +5m, got state=%q next=%v", h.row.State, h.row.NextProbeAt)
			}

			// Probe 1 fails -> quarantined +10m; Probe 2 fails -> quarantined +20m; Probe 3 fails -> manual_required (NextProbeAt=nil).
			wantDelays := []time.Duration{10 * time.Minute, 20 * time.Minute}
			for attempt := 1; attempt <= SelfHealMaxAttempts; attempt++ {
				now = *h.row.NextProbeAt
				h.now = now
				probing, err := h.store.BeginSelfHealProbe(ctx, 1, false, now)
				if err != nil {
					t.Fatalf("attempt %d begin: %v", attempt, err)
				}
				now = now.Add(10 * time.Second)
				h.now = now
				finished, err := h.store.FinishSelfHealProbe(ctx, 1, probing.ProbeToken, tc.errMsg, now)
				if err != nil {
					t.Fatalf("attempt %d finish: %v", attempt, err)
				}
				if finished.LastErrorCode != tc.wantCode {
					t.Fatalf("attempt %d code = %q, want %q", attempt, finished.LastErrorCode, tc.wantCode)
				}
				if attempt < SelfHealMaxAttempts {
					if finished.State != "quarantined" || finished.NextProbeAt == nil || !finished.NextProbeAt.Equal(now.Add(wantDelays[attempt-1])) {
						t.Fatalf("attempt %d expected quarantined +%v, got state=%q next=%v", attempt, wantDelays[attempt-1], finished.State, finished.NextProbeAt)
					}
				} else {
					if finished.State != "manual_required" || finished.NextProbeAt != nil {
						t.Fatalf("attempt %d expected manual_required with nil NextProbeAt, got state=%q next=%v", attempt, finished.State, finished.NextProbeAt)
					}
				}
			}
		})
	}

	// Disabled account during probe escalates immediately to manual_required with NextProbeAt=nil.
	t.Run("disabled_account_immediate_manual_required", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
		h := newSelfHealTestHarness(now)
		defer h.close()
		next := now
		h.hasRow = true
		h.row = AccountSelfHeal{AccountID: 2, AccountEmail: "u@icloud.com", State: "quarantined", NextProbeAt: &next, UpdatedAt: now}
		probing, err := h.store.BeginSelfHealProbe(ctx, 2, false, now)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		h.accountEnabled = false
		now = now.Add(5 * time.Second)
		h.now = now
		finished, err := h.store.FinishSelfHealProbe(ctx, 2, probing.ProbeToken, "", now)
		if err != nil {
			t.Fatalf("finish: %v", err)
		}
		if finished.State != "manual_required" || finished.NextProbeAt != nil {
			t.Fatalf("disabled account must immediately escalate to manual_required with nil NextProbeAt, got state=%q next=%v", finished.State, finished.NextProbeAt)
		}
	})
}

func TestSelfHealTransientErrorsStretchBackoffAndEscalateAtSix(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		errMsg   string
		wantCode string
	}{
		{name: "rate_limited", errMsg: "429 rate limited", wantCode: "rate_limited"},
		{name: "probe_timeout", errMsg: "context deadline exceeded", wantCode: "probe_timeout"},
		{name: "probe_failed_fallback", errMsg: "upstream dial tcp reset", wantCode: "probe_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
			h := newSelfHealTestHarness(now)
			defer h.close()
			next := now
			h.hasRow = true
			h.row = AccountSelfHeal{AccountID: 3, AccountEmail: "u@icloud.com", State: "quarantined", NextProbeAt: &next, UpdatedAt: now}

			wantDelays := []time.Duration{
				10 * time.Minute,
				20 * time.Minute,
				40 * time.Minute,
				80 * time.Minute,
				2 * time.Hour,
			}
			for attempt := 1; attempt <= SelfHealTransientMaxAttempts; attempt++ {
				now = *h.row.NextProbeAt
				h.now = now
				probing, err := h.store.BeginSelfHealProbe(ctx, 3, false, now)
				if err != nil {
					t.Fatalf("attempt %d begin: %v", attempt, err)
				}
				now = now.Add(5 * time.Second)
				h.now = now
				finished, err := h.store.FinishSelfHealProbe(ctx, 3, probing.ProbeToken, tc.errMsg, now)
				if err != nil {
					t.Fatalf("attempt %d finish: %v", attempt, err)
				}
				if finished.LastErrorCode != tc.wantCode {
					t.Fatalf("attempt %d code = %q, want %q", attempt, finished.LastErrorCode, tc.wantCode)
				}
				if attempt < SelfHealTransientMaxAttempts {
					if finished.State != "quarantined" || finished.NextProbeAt == nil || !finished.NextProbeAt.Equal(now.Add(wantDelays[attempt-1])) {
						t.Fatalf("attempt %d expected quarantined +%v, got state=%q next=%v", attempt, wantDelays[attempt-1], finished.State, finished.NextProbeAt)
					}
				} else {
					if finished.State != "manual_required" || finished.NextProbeAt != nil {
						t.Fatalf("attempt %d expected manual_required with nil NextProbeAt, got state=%q next=%v", attempt, finished.State, finished.NextProbeAt)
					}
				}
			}
		})
	}
}

func TestSelfHealManualRequiredNeverAutoReprobes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 13, 0, 0, 0, time.UTC)
	h := newSelfHealTestHarness(now)
	defer h.close()

	past := now.Add(-2 * time.Hour)
	h.hasRow = true
	h.row = AccountSelfHeal{
		AccountID:     4,
		AccountEmail:  "u@icloud.com",
		State:         "manual_required",
		ProbeAttempts: 3,
		NextProbeAt:   &past,
		LastProbeAt:   &past,
		UpdatedAt:     past,
	}

	// 1. Automatic probe refuses manual_required even long after 40m.
	if _, err := h.store.BeginSelfHealProbe(ctx, 4, false, now); !errors.Is(err, ErrSelfHealCooldown) {
		t.Fatalf("automatic BeginSelfHealProbe on manual_required must return ErrSelfHealCooldown, got %v", err)
	}

	// 2. DueAccountSelfHeal query must not select manual_required rows.
	if _, err := h.store.DueAccountSelfHeal(ctx, now); err != nil {
		t.Fatalf("DueAccountSelfHeal: %v", err)
	}
	if strings.Contains(h.lastDueQuery, "manual_required") {
		t.Fatalf("DueAccountSelfHeal SQL must not auto-reprobe manual_required: %s", h.lastDueQuery)
	}

	// 3. Manual probe still unlocks and restores healthy on success.
	probing, err := h.store.BeginSelfHealProbe(ctx, 4, true, now)
	if err != nil {
		t.Fatalf("manual BeginSelfHealProbe failed: %v", err)
	}
	finished, err := h.store.FinishSelfHealProbe(ctx, 4, probing.ProbeToken, "", now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("FinishSelfHealProbe success failed: %v", err)
	}
	if finished.State != "healthy" || finished.ProbeAttempts != 0 || finished.ConsecutiveErrors != 0 {
		t.Fatalf("manual probe success must restore healthy, got %+v", finished)
	}
}

func TestGetAccountSelfHealStateAndResetSelfHeal(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	h := newSelfHealTestHarness(now)
	defer h.close()

	// No row defaults to "healthy".
	state, err := h.store.GetAccountSelfHealState(ctx, 5)
	if err != nil || state != "healthy" {
		t.Fatalf("missing row must return healthy, got (%q, %v)", state, err)
	}

	h.hasRow = true
	h.row = AccountSelfHeal{
		AccountID:         5,
		AccountEmail:      "u@icloud.com",
		State:             "manual_required",
		ConsecutiveErrors: 3,
		ProbeAttempts:     3,
		LastErrorCode:     "auth_required",
		UpdatedAt:         now.Add(-time.Minute),
	}
	state, err = h.store.GetAccountSelfHealState(ctx, 5)
	if err != nil || state != "manual_required" {
		t.Fatalf("expected manual_required, got (%q, %v)", state, err)
	}

	if err := h.store.ResetAccountSelfHeal(ctx, 5, "web_session_authenticated", now); err != nil {
		t.Fatalf("ResetAccountSelfHeal: %v", err)
	}
	if h.row.State != "healthy" || h.row.ConsecutiveErrors != 0 || h.row.ProbeAttempts != 0 || h.row.LastErrorCode != "" {
		t.Fatalf("ResetAccountSelfHeal must clear state back to healthy, got %+v", h.row)
	}
}

func TestSetDeviceAppPasswordIMAPTxResetsSelfHealOnlyOnBind(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	h := newSelfHealTestHarness(now)
	defer h.close()

	h.hasRow = true
	h.row = AccountSelfHeal{
		AccountID:         6,
		AccountEmail:      "u@icloud.com",
		State:             "manual_required",
		ConsecutiveErrors: 3,
		ProbeAttempts:     3,
		LastErrorCode:     "auth_required",
		UpdatedAt:         now.Add(-time.Minute),
	}

	// Unbinding (empty ciphertext) must NOT unlock manual_required.
	tx, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.setDeviceAppPasswordIMAPTx(ctx, tx, 6, timestamp(now.Add(-time.Second)), ""); err != nil {
		t.Fatalf("unbind setDeviceAppPasswordIMAPTx: %v", err)
	}
	_ = tx.Commit()
	if h.row.State != "manual_required" {
		t.Fatalf("empty ciphertext unbind must not reset self-heal, got %q", h.row.State)
	}

	// Binding a non-empty app password unlocks manual_required -> healthy in the same tx.
	tx2, err := h.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.setDeviceAppPasswordIMAPTx(ctx, tx2, 6, timestamp(now.Add(-time.Second)), "enc-app-password"); err != nil {
		t.Fatalf("bind setDeviceAppPasswordIMAPTx: %v", err)
	}
	_ = tx2.Commit()
	if h.row.State != "healthy" || h.row.ProbeAttempts != 0 || h.row.ConsecutiveErrors != 0 {
		t.Fatalf("non-empty app password bind must reset self-heal to healthy, got %+v", h.row)
	}
	if len(h.transitions) == 0 || h.transitions[len(h.transitions)-1].ReasonCode != "app_password_bound" {
		t.Fatalf("expected transition reason app_password_bound, got %+v", h.transitions)
	}
}

func TestResetAccountSelfHealOnNativeAuthScopedToNativeReceiveMode(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)

	t.Run("apple_native_unlocks_and_clears_sync_error", func(t *testing.T) {
		h := newSelfHealTestHarness(now)
		defer h.close()
		h.receiveMode = domain.ReceiveModeNative
		h.hasRow = true
		h.row = AccountSelfHeal{
			AccountID:             10,
			AccountEmail:          "native@icloud.com",
			State:                 "manual_required",
			ConsecutiveErrors:     3,
			ProbeAttempts:         3,
			AuthRiskProbeAttempts: 3,
			LastErrorCode:         "auth_required",
			UpdatedAt:             now.Add(-time.Minute),
		}
		if err := h.store.ResetAccountSelfHealOnNativeAuth(ctx, 10, now); err != nil {
			t.Fatalf("ResetAccountSelfHealOnNativeAuth: %v", err)
		}
		if h.row.State != "healthy" || h.row.ProbeAttempts != 0 || h.row.AuthRiskProbeAttempts != 0 || h.row.ConsecutiveErrors != 0 {
			t.Fatalf("expected apple_native account unlocked to healthy, got %+v", h.row)
		}
		if h.syncErrorCleared != 1 || h.lastSyncStatus != "pending" || h.lastSyncError != "" {
			t.Fatalf("expected sync error cleared once, got cleared=%d status=%q err=%q", h.syncErrorCleared, h.lastSyncStatus, h.lastSyncError)
		}
		if len(h.transitions) != 1 || h.transitions[0].ReasonCode != "native_authenticated" {
			t.Fatalf("expected native_authenticated transition, got %+v", h.transitions)
		}
	})

	for _, mode := range []string{domain.ReceiveModeIMAP, domain.ReceiveModeWebmail} {
		t.Run("non_native_"+mode+"_keeps_quarantine_and_sync_error", func(t *testing.T) {
			h := newSelfHealTestHarness(now)
			defer h.close()
			h.receiveMode = mode
			h.lastSyncStatus = "error"
			h.lastSyncError = "imap app-specific password invalid"
			h.hasRow = true
			h.row = AccountSelfHeal{
				AccountID:             11,
				AccountEmail:          mode + "@icloud.com",
				State:                 "manual_required",
				ConsecutiveErrors:     3,
				ProbeAttempts:         3,
				AuthRiskProbeAttempts: 3,
				LastErrorCode:         "auth_required",
				UpdatedAt:             now.Add(-time.Minute),
			}
			if err := h.store.ResetAccountSelfHealOnNativeAuth(ctx, 11, now); err != nil {
				t.Fatalf("ResetAccountSelfHealOnNativeAuth(%s): %v", mode, err)
			}
			if h.row.State != "manual_required" || h.row.AuthRiskProbeAttempts != 3 {
				t.Fatalf("receive_mode=%s must retain manual_required, got %+v", mode, h.row)
			}
			if h.syncErrorCleared != 0 || h.lastSyncStatus != "error" || h.lastSyncError == "" {
				t.Fatalf("receive_mode=%s must not clear sync error, got cleared=%d status=%q err=%q", mode, h.syncErrorCleared, h.lastSyncStatus, h.lastSyncError)
			}
			if len(h.transitions) != 0 {
				t.Fatalf("receive_mode=%s must not emit transition, got %+v", mode, h.transitions)
			}
		})
	}
}

func TestSelfHealSeparatesAuthRiskCountFromTransientProbeAttempts(t *testing.T) {
	ctx := context.Background()

	t.Run("migration_adds_auth_risk_probe_attempts_idempotently", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 16, 30, 0, 0, time.UTC)
		h := newSelfHealTestHarness(now)
		defer h.close()
		tx, err := h.store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.store.migrateAccountSelfHeal(ctx, tx); err != nil {
			t.Fatalf("migrateAccountSelfHeal: %v", err)
		}
		_ = tx.Commit()
		foundAlter := false
		for _, q := range h.migrationQueries {
			if strings.Contains(q, "ALTER TABLE account_self_heal ADD COLUMN IF NOT EXISTS auth_risk_probe_attempts") {
				foundAlter = true
			}
		}
		if !foundAlter {
			t.Fatalf("expected idempotent ALTER TABLE migration for auth_risk_probe_attempts, got %v", h.migrationQueries)
		}
	})

	t.Run("two_timeouts_then_auth_required_stays_quarantined_until_three_auth_risk", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
		h := newSelfHealTestHarness(now)
		defer h.close()
		next := now
		h.hasRow = true
		h.row = AccountSelfHeal{AccountID: 20, AccountEmail: "mix@icloud.com", State: "quarantined", NextProbeAt: &next, UpdatedAt: now}

		steps := []struct {
			errMsg       string
			wantState    string
			wantTotal    int
			wantAuthRisk int
		}{
			{"context deadline exceeded", "quarantined", 1, 0},
			{"context deadline exceeded", "quarantined", 2, 0},
			{"401 authentication failed", "quarantined", 3, 1},
			{"risk control account locked", "quarantined", 4, 2},
			{"401 authentication failed", "manual_required", 5, 3},
		}
		for i, step := range steps {
			now = *h.row.NextProbeAt
			h.now = now
			probing, err := h.store.BeginSelfHealProbe(ctx, 20, false, now)
			if err != nil {
				t.Fatalf("step %d begin: %v", i+1, err)
			}
			now = now.Add(5 * time.Second)
			h.now = now
			finished, err := h.store.FinishSelfHealProbe(ctx, 20, probing.ProbeToken, step.errMsg, now)
			if err != nil {
				t.Fatalf("step %d finish: %v", i+1, err)
			}
			if finished.State != step.wantState || finished.ProbeAttempts != step.wantTotal || finished.AuthRiskProbeAttempts != step.wantAuthRisk {
				t.Fatalf("step %d got state=%q total=%d authRisk=%d, want state=%q total=%d authRisk=%d",
					i+1, finished.State, finished.ProbeAttempts, finished.AuthRiskProbeAttempts,
					step.wantState, step.wantTotal, step.wantAuthRisk)
			}
			if step.wantState == "manual_required" && finished.NextProbeAt != nil {
				t.Fatalf("step %d manual_required must clear NextProbeAt, got %v", i+1, finished.NextProbeAt)
			}
		}
	})

	t.Run("mixed_transient_and_auth_escalates_at_six_total_attempts", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
		h := newSelfHealTestHarness(now)
		defer h.close()
		next := now
		h.hasRow = true
		h.row = AccountSelfHeal{AccountID: 21, AccountEmail: "mix6@icloud.com", State: "quarantined", NextProbeAt: &next, UpdatedAt: now}

		errs := []string{
			"context deadline exceeded",
			"context deadline exceeded",
			"401 authentication failed",
			"429 rate limited",
			"upstream dial tcp reset",
			"401 authentication failed",
		}
		for i, msg := range errs {
			now = *h.row.NextProbeAt
			h.now = now
			probing, err := h.store.BeginSelfHealProbe(ctx, 21, false, now)
			if err != nil {
				t.Fatalf("attempt %d begin: %v", i+1, err)
			}
			now = now.Add(5 * time.Second)
			h.now = now
			finished, err := h.store.FinishSelfHealProbe(ctx, 21, probing.ProbeToken, msg, now)
			if err != nil {
				t.Fatalf("attempt %d finish: %v", i+1, err)
			}
			if i < len(errs)-1 {
				if finished.State != "quarantined" {
					t.Fatalf("attempt %d expected quarantined, got %+v", i+1, finished)
				}
			} else {
				if finished.State != "manual_required" || finished.ProbeAttempts != SelfHealTransientMaxAttempts || finished.AuthRiskProbeAttempts != 2 || finished.NextProbeAt != nil {
					t.Fatalf("attempt 6 expected manual_required at total=6 authRisk=2, got %+v", finished)
				}
			}
		}
	})

	t.Run("manual_probe_timeout_from_manual_required_stays_manual_required", func(t *testing.T) {
		now := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)
		h := newSelfHealTestHarness(now)
		defer h.close()
		h.hasRow = true
		h.row = AccountSelfHeal{
			AccountID:             22,
			AccountEmail:          "manual@icloud.com",
			State:                 "manual_required",
			ProbeAttempts:         3,
			AuthRiskProbeAttempts: SelfHealMaxAttempts,
			UpdatedAt:             now,
		}
		probing, err := h.store.BeginSelfHealProbe(ctx, 22, true, now.Add(2*time.Minute))
		if err != nil {
			t.Fatalf("manual BeginSelfHealProbe: %v", err)
		}
		finished, err := h.store.FinishSelfHealProbe(ctx, 22, probing.ProbeToken, "context deadline exceeded", now.Add(2*time.Minute+5*time.Second))
		if err != nil {
			t.Fatalf("manual FinishSelfHealProbe: %v", err)
		}
		if finished.State != "manual_required" || finished.NextProbeAt != nil {
			t.Fatalf("manual probe timeout from manual_required must stay manual_required (not downgrade to quarantined), got %+v", finished)
		}
		if finished.AuthRiskProbeAttempts != SelfHealMaxAttempts || finished.ProbeAttempts != 4 {
			t.Fatalf("unexpected counters after manual timeout: %+v", finished)
		}
	})
}

func TestClaimScheduledAppleCreationAttemptBlocksIsolatedAndAllowsManual(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		state      string
		wantErr    error
		wantInsert bool
	}{
		{state: "quarantined", wantErr: ErrSelfHealIsolated, wantInsert: false},
		{state: "probing", wantErr: ErrSelfHealIsolated, wantInsert: false},
		{state: "manual_required", wantErr: ErrSelfHealIsolated, wantInsert: false},
		{state: "healthy", wantErr: nil, wantInsert: true},
		{state: "", wantErr: nil, wantInsert: true},
	} {
		t.Run("scheduled_"+tc.state, func(t *testing.T) {
			inserts := 0
			lockedAccount := false
			conn := &stubConn{}
			conn.queryFn = func(query string, args []driver.NamedValue) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "SELECT updated_at FROM accounts WHERE id ="):
					lockedAccount = true
					return &stubRows{cols: []string{"updated_at"}, data: [][]driver.Value{{timestamp(now)}}}, nil
				case strings.Contains(query, "SELECT enabled FROM accounts WHERE id ="):
					return &stubRows{cols: []string{"enabled"}, data: [][]driver.Value{{true}}}, nil
				case strings.Contains(query, "SELECT state FROM account_self_heal WHERE account_id ="):
					if tc.state == "" {
						return &stubRows{cols: []string{"state"}}, nil
					}
					return &stubRows{cols: []string{"state"}, data: [][]driver.Value{{tc.state}}}, nil
				case strings.Contains(query, "SELECT until_at FROM apple_creation_cooldowns"):
					return &stubRows{cols: []string{"until_at"}}, nil
				case strings.Contains(query, "SELECT COUNT(*), MIN(attempted_at), MAX(attempted_at)"):
					return &stubRows{cols: []string{"c", "min", "max"}, data: [][]driver.Value{{int64(0), nil, nil}}}, nil
				case strings.Contains(query, "SELECT COUNT(*), MIN(attempted_at)"):
					return &stubRows{cols: []string{"c", "min"}, data: [][]driver.Value{{int64(0), nil}}}, nil
				default:
					return &stubRows{}, nil
				}
			}
			conn.execFn = func(query string, args []driver.NamedValue) (driver.Result, error) {
				if strings.Contains(query, "INSERT INTO apple_creation_attempts") {
					inserts++
				}
				return driver.RowsAffected(1), nil
			}
			s := newStubStore(conn, now)
			defer s.db.Close()

			err := s.ClaimScheduledAppleCreationAttempt(ctx, 99, now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("ClaimScheduledAppleCreationAttempt(state=%q) err=%v, want %v", tc.state, err, tc.wantErr)
			}
			if !lockedAccount {
				t.Fatalf("expected account row FOR UPDATE lock before self-heal check")
			}
			if tc.wantInsert && inserts != 1 {
				t.Fatalf("expected 1 budget insert for healthy state, got %d", inserts)
			}
			if !tc.wantInsert && inserts != 0 {
				t.Fatalf("isolated state must not consume budget slot, got %d inserts", inserts)
			}

			// Non-scheduled ClaimAppleCreationAttempt must NOT be blocked by self-heal isolation.
			if err := s.ClaimAppleCreationAttempt(ctx, 99, now.Add(time.Minute)); err != nil {
				t.Fatalf("non-scheduled ClaimAppleCreationAttempt(state=%q) must not be blocked, got %v", tc.state, err)
			}
		})
	}
}

func TestSelfHealNetworkTimeoutsAndResetsEnterQuarantine(t *testing.T) {
	for _, tc := range []struct {
		message  string
		wantCode string
	}{
		{"read tcp 10.0.0.1:43210->17.1.2.3:993: i/o timeout", "network_timeout"},
		{"connect IMAP imap.mail.icloud.com.cn:993: context deadline exceeded", "network_timeout"},
		{"connect IMAP imap.mail.icloud.com.cn:993: EOF", "network_error"},
		{"EOF", "network_error"},
		{"read tcp 10.0.0.1:43210->17.1.2.3:993: unexpected EOF", "network_error"},
		{"read tcp 10.0.0.1:43210->17.1.2.3:993: read: connection reset by peer", "network_error"},
		{"write tcp 10.0.0.1:43210->17.1.2.3:993: write: broken pipe", "network_error"},
		{"part thereof failed without network error", ""},
		{"upstream dial tcp reset", ""},
	} {
		if got := SelfHealErrorCode(tc.message); got != tc.wantCode {
			t.Errorf("SelfHealErrorCode(%q) = %q, want %q", tc.message, got, tc.wantCode)
		}
	}

	ctx := context.Background()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	h := newSelfHealTestHarness(now)
	defer h.close()

	for i := 1; i <= SelfHealErrorThreshold; i++ {
		now = now.Add(10 * time.Second)
		h.now = now
		if err := h.store.ObserveAccountSelfHeal(ctx, 42, "read tcp 10.0.0.1:993: i/o timeout", now); err != nil {
			t.Fatalf("observe %d: %v", i, err)
		}
	}
	if h.row.State != "quarantined" {
		t.Fatalf("expected 3 consecutive i/o timeouts to quarantine account, got state=%q errors=%d code=%q", h.row.State, h.row.ConsecutiveErrors, h.row.LastErrorCode)
	}
	if h.row.LastErrorCode != "network_timeout" {
		t.Fatalf("LastErrorCode = %q, want network_timeout", h.row.LastErrorCode)
	}
	if h.row.NextProbeAt == nil || !h.row.NextProbeAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("unexpected NextProbeAt after quarantine: %v", h.row.NextProbeAt)
	}
}

func TestSelfHealLockedAccountBlocksProbe(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	h := newSelfHealTestHarness(now)
	defer h.close()
	h.accountEnabled = true
	h.accountLocked = true
	h.hasRow = true
	h.row = AccountSelfHeal{AccountID: 91, AccountEmail: "locked@icloud.com", State: "manual_required", LastErrorCode: "APPLE_ACCOUNT_LOCKED", UpdatedAt: now}
	if _, err := h.store.BeginSelfHealProbe(ctx, 91, true, now.Add(time.Minute)); !errors.Is(err, ErrAccountDisabled) {
		t.Fatalf("BeginSelfHealProbe locked account err = %v, want %v", err, ErrAccountDisabled)
	}
	if !strings.Contains(h.lastEnabledQuery, "frozen_locked") {
		t.Fatalf("BeginSelfHealProbe query did not check frozen_locked: %q", h.lastEnabledQuery)
	}
}
