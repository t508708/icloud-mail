package store

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const (
	SelfHealErrorThreshold       = 3
	SelfHealMaxAttempts          = 3
	SelfHealTransientMaxAttempts = 6
	SelfHealTransientMaxBackoff  = 2 * time.Hour
	SelfHealProbeTimeout         = 2 * time.Minute
	SelfHealProbeLease           = 3 * time.Minute
)

var (
	ErrSelfHealBusy     = errors.New("account probe already running")
	ErrSelfHealCooldown = errors.New("account probe cooldown active")
	ErrSelfHealStale    = errors.New("account probe generation changed")
	ErrSelfHealIsolated = errors.New("account self-heal isolated")
)

type AccountSelfHeal struct {
	AccountID             int64      `json:"account_id"`
	AccountEmail          string     `json:"account_email"`
	State                 string     `json:"state"`
	ConsecutiveErrors     int        `json:"consecutive_errors"`
	ProbeAttempts         int        `json:"probe_attempts"`
	AuthRiskProbeAttempts int        `json:"auth_risk_probe_attempts,omitempty"`
	NextProbeAt           *time.Time `json:"next_probe_at"`
	LastProbeAt           *time.Time `json:"last_probe_at"`
	LastErrorCode         string     `json:"last_error_code"`
	UpdatedAt             time.Time  `json:"updated_at"`
	ProbeToken            string     `json:"-"`
	ProbeStartedAt        *time.Time `json:"-"`
}

type SelfHealTransition struct {
	ID           int64     `json:"id"`
	AccountID    int64     `json:"account_id"`
	AccountEmail string    `json:"account_email"`
	FromState    string    `json:"from_state"`
	ToState      string    `json:"to_state"`
	ReasonCode   string    `json:"reason_code"`
	CreatedAt    time.Time `json:"created_at"`
}

func (s *Store) migrateAccountSelfHeal(ctx context.Context, tx *sql.Tx) error {
	id := "BIGSERIAL PRIMARY KEY"
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS account_self_heal (
		 account_id BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
		 state TEXT NOT NULL DEFAULT 'healthy' CHECK(state IN ('healthy','quarantined','probing','manual_required')),
		 consecutive_errors INTEGER NOT NULL DEFAULT 0, probe_attempts INTEGER NOT NULL DEFAULT 0,
		 auth_risk_probe_attempts INTEGER NOT NULL DEFAULT 0,
		 next_probe_at BIGINT NOT NULL DEFAULT 0, last_probe_at BIGINT NOT NULL DEFAULT 0,
		 probe_token TEXT NOT NULL DEFAULT '', probe_started_at BIGINT NOT NULL DEFAULT 0,
		 last_error_code TEXT NOT NULL DEFAULT '', updated_at BIGINT NOT NULL)`,
		`ALTER TABLE account_self_heal ADD COLUMN IF NOT EXISTS auth_risk_probe_attempts INTEGER NOT NULL DEFAULT 0`,
		`CREATE TABLE IF NOT EXISTS account_self_heal_transitions (id ` + id + `,
		 account_id BIGINT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		 from_state TEXT NOT NULL, to_state TEXT NOT NULL, reason_code TEXT NOT NULL, created_at BIGINT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS account_self_heal_due ON account_self_heal(state,next_probe_at)`,
		`CREATE INDEX IF NOT EXISTS account_self_heal_history ON account_self_heal_transitions(account_id,created_at,id)`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return err
		}
	}
	return nil
}

const selfHealColumns = `h.account_id,h.state,h.consecutive_errors,h.probe_attempts,h.next_probe_at,h.last_probe_at,h.last_error_code,h.updated_at,h.probe_token,h.probe_started_at,a.email,h.auth_risk_probe_attempts`

func scanSelfHeal(row rowScanner) (v AccountSelfHeal, err error) {
	var next, last, updated, started int64
	err = row.Scan(&v.AccountID, &v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode, &updated, &v.ProbeToken, &started, &v.AccountEmail, &v.AuthRiskProbeAttempts)
	v.NextProbeAt, v.LastProbeAt, v.ProbeStartedAt = batchTime(next), batchTime(last), batchTime(started)
	v.UpdatedAt = timeFromTimestamp(updated)
	return
}

func scanSelfHealRows(rows *sql.Rows) (v AccountSelfHeal, err error) {
	cols, colErr := rows.Columns()
	if colErr == nil && len(cols) == 11 {
		var next, last, updated, started int64
		err = rows.Scan(&v.AccountID, &v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode, &updated, &v.ProbeToken, &started, &v.AccountEmail)
		v.NextProbeAt, v.LastProbeAt, v.ProbeStartedAt = batchTime(next), batchTime(last), batchTime(started)
		v.UpdatedAt = timeFromTimestamp(updated)
		return
	}
	return scanSelfHeal(rows)
}

func scanSingleSelfHeal(rows *sql.Rows, err error) (AccountSelfHeal, error) {
	if err != nil {
		return AccountSelfHeal{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		if rowErr := rows.Err(); rowErr != nil {
			return AccountSelfHeal{}, rowErr
		}
		return AccountSelfHeal{}, sql.ErrNoRows
	}
	return scanSelfHealRows(rows)
}

func (s *Store) GetAccountSelfHeal(ctx context.Context, id int64) (AccountSelfHeal, error) {
	v, err := scanSingleSelfHeal(s.queryContext(ctx, `SELECT `+selfHealColumns+` FROM account_self_heal h JOIN accounts a ON a.id=h.account_id WHERE h.account_id=?`, id))
	if errors.Is(err, ErrNotFound) {
		var created int64
		var email string
		err = s.queryRowContext(ctx, `SELECT created_at,email FROM accounts WHERE id=?`, id).Scan(&created, &email)
		v = AccountSelfHeal{AccountID: id, AccountEmail: email, State: "healthy", UpdatedAt: timeFromTimestamp(created)}
	}
	return v, err
}

// GetAccountSelfHealState returns the current self-heal state for an account,
// defaulting to "healthy" when no account_self_heal row exists.
func (s *Store) GetAccountSelfHealState(ctx context.Context, accountID int64) (string, error) {
	var state string
	err := s.queryRowContext(ctx, `SELECT state FROM account_self_heal WHERE account_id=?`, accountID).Scan(&state)
	if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
		return "healthy", nil
	}
	if err != nil {
		return "", err
	}
	if state == "" {
		return "healthy", nil
	}
	return state, nil
}

// Classification retains no upstream text, mailbox identity or credential.
func SelfHealErrorCode(message string) string {
	m := strings.ToLower(message)
	for _, rule := range []struct {
		code  string
		terms []string
	}{
		{"rate_limited", []string{"429", "rate limit", "throttl", "限流"}},
		{"risk_control", []string{"risk control", "risk_control", "account locked", "风控"}},
		{"auth_required", []string{"authentication", "authenticate", "auth failed", "invalid credentials", "session expired", "session_expired", "auth_required", "401", "403", "认证"}},
		{"network_timeout", []string{"i/o timeout", "context deadline exceeded", "deadline exceeded", "connection timed out", "operation timed out"}},
		{"network_error", []string{"unexpected eof", "connection reset by peer", "broken pipe", "imap: connection closed", "connection refused"}},
	} {
		for _, term := range rule.terms {
			if strings.Contains(m, term) {
				return rule.code
			}
		}
	}
	if isSelfHealEOFMessage(m) {
		return "network_error"
	}
	return ""
}

func isSelfHealEOFMessage(lowerMessage string) bool {
	trimmed := strings.TrimSpace(lowerMessage)
	if trimmed == "eof" {
		return true
	}
	for _, sep := range []string{": eof", " eof"} {
		if strings.HasSuffix(trimmed, sep) ||
			strings.Contains(trimmed, sep+":") ||
			strings.Contains(trimmed, sep+" ") ||
			strings.Contains(trimmed, sep+")") {
			return true
		}
	}
	return false
}

func (s *Store) lockSelfHeal(ctx context.Context, tx *sql.Tx, id int64, at time.Time) (AccountSelfHeal, error) {
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
		return AccountSelfHeal{}, err
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO account_self_heal(account_id,updated_at) VALUES(?,?) ON CONFLICT(account_id) DO NOTHING`, id, timestamp(at)); err != nil {
		return AccountSelfHeal{}, err
	}
	return scanSingleSelfHeal(s.txQueryContext(ctx, tx, `SELECT `+selfHealColumns+` FROM account_self_heal h JOIN accounts a ON a.id=h.account_id WHERE h.account_id=?`, id))
}

func selfHealTime(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return timestamp(*t)
}

func (s *Store) saveSelfHeal(ctx context.Context, tx *sql.Tx, v AccountSelfHeal, from, reason string, at time.Time) error {
	_, err := s.txExecContext(ctx, tx, `UPDATE account_self_heal SET state=?,consecutive_errors=?,probe_attempts=?,auth_risk_probe_attempts=?,next_probe_at=?,last_probe_at=?,last_error_code=?,updated_at=?,probe_token=?,probe_started_at=? WHERE account_id=?`, v.State, v.ConsecutiveErrors, v.ProbeAttempts, v.AuthRiskProbeAttempts, selfHealTime(v.NextProbeAt), selfHealTime(v.LastProbeAt), v.LastErrorCode, timestamp(at), v.ProbeToken, selfHealTime(v.ProbeStartedAt), v.AccountID)
	if err != nil || from == v.State {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `INSERT INTO account_self_heal_transitions(account_id,from_state,to_state,reason_code,created_at) VALUES(?,?,?,?,?)`, v.AccountID, from, v.State, reason, timestamp(at)); err != nil {
		return err
	}
	_, err = s.createAuditLogTx(ctx, tx, domain.AuditLog{Action: "account.self_heal.transition", ResourceType: "account", ResourceID: strconv.FormatInt(v.AccountID, 10), Result: v.State, Detail: from + "->" + v.State + " reason=" + reason, CreatedAt: at})
	return err
}

func (s *Store) observeSelfHealTx(ctx context.Context, tx *sql.Tx, id int64, message string, at time.Time) error {
	v, err := s.lockSelfHeal(ctx, tx, id, at)
	if err != nil {
		return err
	}
	if v.State != "healthy" {
		return nil
	}
	if at.Before(v.UpdatedAt) {
		return nil
	}
	code := SelfHealErrorCode(message)
	v.LastErrorCode = code
	if code == "" {
		v.ConsecutiveErrors = 0
	} else {
		v.ConsecutiveErrors++
		v.LastErrorCode = code
	}
	from := v.State
	if v.ConsecutiveErrors >= SelfHealErrorThreshold {
		v.State = "quarantined"
		v.ProbeAttempts = 0
		v.AuthRiskProbeAttempts = 0
		next := at.Add(5 * time.Minute)
		v.NextProbeAt = &next
	}
	return s.saveSelfHeal(ctx, tx, v, from, code, at)
}

func (s *Store) ObserveAccountSelfHeal(ctx context.Context, id int64, message string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := at.UTC()
	if err = s.observeSelfHealTx(ctx, tx, id, message, now); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if strings.TrimSpace(message) != "" {
		s.PublishOperationalEvent("self_heal", "warn", id, now)
	}
	return nil
}

func (s *Store) BeginSelfHealProbe(ctx context.Context, id int64, manual bool, at time.Time) (AccountSelfHeal, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AccountSelfHeal{}, err
	}
	defer tx.Rollback()
	v, err := s.lockSelfHeal(ctx, tx, id, at)
	if err != nil {
		return v, err
	}
	if at.Before(v.UpdatedAt) {
		return v, ErrSelfHealCooldown
	}
	var enabled bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT enabled AND NOT EXISTS(SELECT 1 FROM account_risk_states rs WHERE rs.account_id=accounts.id AND rs.state='frozen_locked') FROM accounts WHERE id=?`, id).Scan(&enabled); err != nil {
		return v, err
	}
	if !enabled {
		return v, ErrAccountDisabled
	}
	if v.State == "probing" {
		return v, ErrSelfHealBusy
	}
	if manual {
		if v.LastProbeAt != nil && at.Before(v.LastProbeAt.Add(time.Minute)) {
			return v, ErrSelfHealCooldown
		}
	} else if !(v.State == "quarantined" && v.NextProbeAt != nil && !at.Before(*v.NextProbeAt)) {
		return v, ErrSelfHealCooldown
	}
	from := v.State
	v.State = "probing"
	v.ProbeAttempts++
	v.LastProbeAt = &at
	v.ProbeStartedAt = &at
	v.NextProbeAt = nil
	v.ProbeToken, err = poolID()
	if err != nil {
		return v, err
	}
	reason := "automatic_probe"
	if manual {
		reason = "manual_probe"
	}
	if err = s.saveSelfHeal(ctx, tx, v, from, reason, at); err != nil {
		return v, err
	}
	v.UpdatedAt = at
	return v, tx.Commit()
}

func selfHealProbeErrorCode(message string) string {
	m := strings.ToLower(strings.TrimSpace(message))
	if m == "probe_timeout" || strings.Contains(m, "deadline exceeded") {
		return "probe_timeout"
	}
	if code := SelfHealErrorCode(message); code != "" {
		return code
	}
	return "probe_failed"
}

func selfHealBackoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := min(attempts, 5)
	delay := time.Duration(1<<shift) * 5 * time.Minute
	if delay > SelfHealTransientMaxBackoff {
		return SelfHealTransientMaxBackoff
	}
	return delay
}

func (s *Store) FinishSelfHealProbe(ctx context.Context, id int64, token, message string, at time.Time) (AccountSelfHeal, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AccountSelfHeal{}, err
	}
	defer tx.Rollback()
	v, err := s.lockSelfHeal(ctx, tx, id, at)
	if err != nil {
		return v, err
	}
	if v.State != "probing" || token == "" || v.ProbeToken != token {
		return v, ErrSelfHealStale
	}
	if v.ProbeStartedAt == nil || at.Before(*v.ProbeStartedAt) {
		return v, ErrSelfHealStale
	}
	if at.Sub(*v.ProbeStartedAt) >= SelfHealProbeLease {
		message = "probe_timeout"
	}
	var enabled bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id=?`, id).Scan(&enabled); err != nil {
		return v, err
	}
	if !enabled {
		message = "account_disabled"
	}
	reason := "probe_succeeded"
	if message == "" {
		v.State = "healthy"
		v.ConsecutiveErrors = 0
		v.ProbeAttempts = 0
		v.AuthRiskProbeAttempts = 0
		v.LastErrorCode = ""
		v.NextProbeAt = nil
	} else {
		v.LastErrorCode = selfHealProbeErrorCode(message)
		reason = v.LastErrorCode
		isAuthOrRisk := v.LastErrorCode == "auth_required" || v.LastErrorCode == "risk_control"
		if enabled && isAuthOrRisk {
			v.AuthRiskProbeAttempts++
		}
		switch {
		case !enabled:
			v.State = "manual_required"
			v.NextProbeAt = nil
		case v.AuthRiskProbeAttempts >= SelfHealMaxAttempts || v.ProbeAttempts >= SelfHealTransientMaxAttempts:
			v.State = "manual_required"
			v.NextProbeAt = nil
		default:
			v.State = "quarantined"
			next := at.Add(selfHealBackoff(v.ProbeAttempts))
			v.NextProbeAt = &next
		}
	}
	v.ProbeToken = ""
	v.ProbeStartedAt = nil
	v.UpdatedAt = at
	if err = s.saveSelfHeal(ctx, tx, v, "probing", reason, at); err != nil {
		return v, err
	}
	if err = tx.Commit(); err != nil {
		return v, err
	}
	sev := "info"
	if v.State != "healthy" {
		sev = "warn"
	}
	s.PublishOperationalEvent("self_heal", sev, id, at)
	return v, nil
}

func (s *Store) DueAccountSelfHeal(ctx context.Context, at time.Time) ([]AccountSelfHeal, error) {
	rows, err := s.queryContext(ctx, `SELECT `+selfHealColumns+` FROM account_self_heal h JOIN accounts a ON a.id=h.account_id WHERE (h.state='quarantined' AND h.next_probe_at<=? AND a.enabled=TRUE) OR (h.state='probing' AND h.probe_started_at<=?) ORDER BY h.updated_at,h.account_id LIMIT 20`, timestamp(at), timestamp(at.Add(-SelfHealProbeLease)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AccountSelfHeal{}
	for rows.Next() {
		v, err := scanSelfHealRows(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	return items, rows.Err()
}

func (s *Store) resetSelfHealTx(ctx context.Context, tx *sql.Tx, id int64, reason string, at time.Time) error {
	v, err := s.lockSelfHeal(ctx, tx, id, at)
	if err != nil {
		return err
	}
	if v.State == "probing" || v.LastErrorCode == "APPLE_ACCOUNT_LOCKED" {
		return nil
	}
	if v.State == "healthy" && v.ConsecutiveErrors == 0 && v.ProbeAttempts == 0 && v.AuthRiskProbeAttempts == 0 && v.LastErrorCode == "" && v.NextProbeAt == nil {
		return nil
	}
	from := v.State
	v.State = "healthy"
	v.ConsecutiveErrors = 0
	v.ProbeAttempts = 0
	v.AuthRiskProbeAttempts = 0
	v.NextProbeAt = nil
	v.LastErrorCode = ""
	v.ProbeToken = ""
	v.ProbeStartedAt = nil
	v.UpdatedAt = at
	return s.saveSelfHeal(ctx, tx, v, from, reason, at)
}

func (s *Store) ResetAccountSelfHeal(ctx context.Context, id int64, reason string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := at.UTC()
	if err = s.resetSelfHealTx(ctx, tx, id, reason, now); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.PublishOperationalEvent("self_heal", "info", id, now)
	return nil
}

func (s *Store) ResetAccountSelfHealOnNativeAuth(ctx context.Context, id int64, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := at.UTC()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, id); err != nil {
		return err
	}
	var receiveMode string
	if err := s.txQueryRowContext(ctx, tx, `SELECT receive_mode FROM accounts WHERE id = ?`, id).Scan(&receiveMode); err != nil {
		return err
	}
	if domain.NormalizeReceiveMode(receiveMode) != domain.ReceiveModeNative {
		return nil
	}
	if err = s.resetSelfHealTx(ctx, tx, id, "native_authenticated", now); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `
		UPDATE accounts
		SET last_sync_status = CASE WHEN last_sync_status = 'error' THEN 'pending' ELSE last_sync_status END,
		    last_sync_error = ''
		WHERE id = ? AND (last_sync_status = 'error' OR last_sync_error <> '')`,
		id,
	); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.PublishOperationalEvent("self_heal", "info", id, now)
	return nil
}
