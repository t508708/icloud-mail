package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

var (
	ErrAutoLoginConfigChanged = errors.New("auto login configuration changed")
	ErrInvalidAutoLoginConfig = errors.New("invalid auto login configuration")
	ErrInvalidAutoLoginState  = errors.New("invalid auto login state")
	ErrAutoLoginStateChanged  = errors.New("auto login state changed")
)

const autoLoginConfigColumns = `account_id, enabled, region, code_source, credentials_ciphertext, revision, created_at, updated_at`

func scanAutoLoginConfig(row interface{ Scan(...any) error }) (domain.AccountAutoLoginConfig, error) {
	var config domain.AccountAutoLoginConfig
	var created, updated int64
	err := row.Scan(&config.AccountID, &config.Enabled, &config.Region, &config.CodeSource, &config.CredentialsCiphertext, &config.Revision, &created, &updated)
	if err != nil {
		return domain.AccountAutoLoginConfig{}, err
	}
	config.CreatedAt, config.UpdatedAt = timeFromTimestamp(created), timeFromTimestamp(updated)
	return config, nil
}

func (s *Store) GetAccountAutoLoginConfig(ctx context.Context, accountID int64) (domain.AccountAutoLoginConfig, error) {
	return scanAutoLoginConfig(s.queryRowContext(ctx, `SELECT `+autoLoginConfigColumns+` FROM account_auto_login_configs WHERE account_id = ?`, accountID))
}

// ListAccountAutoLoginConfigsByIDs fetches auto-login configs for a batch of
// accounts in chunked IN queries to avoid N+1 lookups on candidate/list views.
func (s *Store) ListAccountAutoLoginConfigsByIDs(ctx context.Context, accountIDs []int64) (map[int64]domain.AccountAutoLoginConfig, error) {
	result := make(map[int64]domain.AccountAutoLoginConfig, len(accountIDs))
	if len(accountIDs) == 0 {
		return result, nil
	}
	seen := make(map[int64]struct{}, len(accountIDs))
	unique := make([]int64, 0, len(accountIDs))
	for _, id := range accountIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return result, nil
	}
	const chunkSize = 400
	for start := 0; start < len(unique); start += chunkSize {
		end := min(start+chunkSize, len(unique))
		chunk := unique[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			args[i] = id
		}
		rows, err := s.queryContext(ctx, `SELECT `+autoLoginConfigColumns+` FROM account_auto_login_configs WHERE account_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			cfg, scanErr := scanAutoLoginConfig(rows)
			if scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			result[cfg.AccountID] = cfg
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return result, nil
}

// UpdateAccountAutoLoginConfig changes only automatic login settings, preserving
// mailbox cursors, sessions and account revisions. Revision prevents stale edits.
func (s *Store) UpdateAccountAutoLoginConfig(ctx context.Context, config domain.AccountAutoLoginConfig) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, config.AccountID); err != nil {
		return err
	}
	var mailboxType string
	if err := s.txQueryRowContext(ctx, tx, `SELECT COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id = a.id), 'icloud') FROM accounts a WHERE a.id = ?`, config.AccountID).Scan(&mailboxType); err != nil {
		return err
	}
	if err := s.saveAccountAutoLoginConfigTx(ctx, tx, config.AccountID, config, mailboxType); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListEnabledAccountAutoLoginConfigs(ctx context.Context) ([]domain.AccountAutoLoginConfig, error) {
	rows, err := s.queryContext(ctx, `SELECT c.account_id, c.enabled, c.region, c.code_source, c.credentials_ciphertext, c.revision, c.created_at, c.updated_at
		FROM account_auto_login_configs c JOIN accounts a ON a.id = c.account_id
		WHERE c.enabled = TRUE AND a.enabled = TRUE
		AND COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id = a.id), 'icloud') = 'icloud'
		ORDER BY c.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	configs := make([]domain.AccountAutoLoginConfig, 0)
	for rows.Next() {
		config, err := scanAutoLoginConfig(rows)
		if err != nil {
			return nil, err
		}
		configs = append(configs, config)
	}
	return configs, rows.Err()
}

// The caller holds the account row lock (or is creating the account) so state
// writers and configuration changes use one lock order on both databases.
func (s *Store) saveAccountAutoLoginConfigTx(ctx context.Context, tx *sql.Tx, accountID int64, config domain.AccountAutoLoginConfig, mailboxType string) error {
	config.CodeSource = domain.NormalizeAutoLoginCodeSource(config.CodeSource)
	if config.CodeSource == "" {
		return ErrInvalidAutoLoginConfig
	}
	if config.AccountID != 0 && config.AccountID != accountID {
		return ErrInvalidAutoLoginConfig
	}
	if config.Region != "cn" && config.Region != "global" || config.Revision < 0 ||
		config.Enabled && (strings.TrimSpace(config.CredentialsCiphertext) == "" || mailboxType != domain.MailboxTypeICloud) {
		return ErrInvalidAutoLoginConfig
	}
	var currentRevision int64
	err := s.txQueryRowContext(ctx, tx, `SELECT revision FROM account_auto_login_configs WHERE account_id = ?`, accountID).Scan(&currentRevision)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if config.Revision != currentRevision || currentRevision == math.MaxInt64 {
		return ErrAutoLoginConfigChanged
	}
	if config.CredentialsCiphertext != "" && s.rowCipher != nil {
		var acc domain.Account
		var loginID sql.NullString
		if err := s.txQueryRowContext(ctx, tx, `SELECT email, apple_login_id FROM accounts WHERE id = ?`, accountID).Scan(&acc.Email, &loginID); err != nil {
			return fmt.Errorf("read account identity for auto login config: %w", err)
		}
		if loginID.Valid {
			acc.AppleLoginID = loginID.String
		}
		upgradedCT, _, upgradeErr := s.upgradeAutoLoginV1(accountID, acc.LoginID(), config.CredentialsCiphertext)
		if upgradeErr != nil {
			return upgradeErr
		}
		config.CredentialsCiphertext = upgradedCT
	}
	if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, config.CredentialsCiphertext); err != nil {
		return err
	}
	now := timestamp(s.now())
	if currentRevision == 0 {
		_, err = s.txExecContext(ctx, tx, `INSERT INTO account_auto_login_configs
			(account_id, enabled, region, code_source, credentials_ciphertext, revision, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, 1, ?, ?)`, accountID, config.Enabled, config.Region, config.CodeSource, config.CredentialsCiphertext, now, now)
	} else {
		var result sql.Result
		result, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_configs
			SET enabled = ?, region = ?, code_source = ?, credentials_ciphertext = ?, revision = ?, updated_at = ?
			WHERE account_id = ? AND revision = ?`, config.Enabled, config.Region, config.CodeSource, config.CredentialsCiphertext, currentRevision+1, now, accountID, currentRevision)
		if err == nil {
			var affected int64
			affected, err = result.RowsAffected()
			if err == nil && affected != 1 {
				return ErrAutoLoginConfigChanged
			}
		}
	}
	if err != nil {
		return fmt.Errorf("save account auto login config: %w", err)
	}
	return s.resetAutoLoginCredentialsTx(ctx, tx, accountID)
}

func (s *Store) invalidateAccountAutoLoginIdentityTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	var revision int64
	err := s.txQueryRowContext(ctx, tx, `SELECT revision FROM account_auto_login_configs WHERE account_id = ?`, accountID).Scan(&revision)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if revision == math.MaxInt64 {
		return ErrAutoLoginConfigChanged
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_auto_login_configs SET enabled = FALSE,
		credentials_ciphertext = '', revision = ?, updated_at = ? WHERE account_id = ?`, revision+1, timestamp(s.now()), accountID); err != nil {
		return err
	}
	return s.resetAutoLoginCredentialsTx(ctx, tx, accountID)
}

func (s *Store) resetAutoLoginCredentialsTx(ctx context.Context, tx *sql.Tx, accountID int64) error {
	if _, err := s.txExecContext(ctx, tx, `DELETE FROM account_auto_login_states WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	// The scheduler also reads the saved failure from result_json after a restart.
	now := deviceFirstMillis(s.now())
	_, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at, ?),
		attempts=0, last_error_code='', last_error_message='', result_json='{}', updated_at=?
		WHERE account_id=? AND job_type='commerce_maintenance' AND status='pending'`, now, now, accountID)
	return err
}

func validAutoLoginChannel(channel string) bool {
	return channel == domain.AutoLoginChannelAppleAccount || channel == domain.AutoLoginChannelICloudWeb
}

func (s *Store) GetAccountAutoLoginState(ctx context.Context, accountID int64, channel string) (domain.AccountAutoLoginState, error) {
	if !validAutoLoginChannel(channel) {
		return domain.AccountAutoLoginState{}, ErrInvalidAutoLoginState
	}
	return scanAutoLoginState(s.queryRowContext(ctx, `SELECT `+autoLoginStateColumns+` FROM account_auto_login_states WHERE account_id = ? AND channel = ?`, accountID, channel))
}

const autoLoginStateColumns = `account_id, channel, config_revision, status, failures, last_error_code,
	last_attempt_at, last_success_at, next_attempt_at, demanded_at`

func scanAutoLoginState(row rowScanner) (domain.AccountAutoLoginState, error) {
	var state domain.AccountAutoLoginState
	var attempt, success, next, demanded sql.NullInt64
	err := row.Scan(&state.AccountID, &state.Channel, &state.ConfigRevision, &state.Status, &state.Failures, &state.LastErrorCode, &attempt, &success, &next, &demanded)
	if err != nil {
		return domain.AccountAutoLoginState{}, err
	}
	state.LastAttemptAt, state.LastSuccessAt, state.NextAttemptAt = timePtr(attempt), timePtr(success), timePtr(next)
	state.DemandedAt = timePtr(demanded)
	return state, nil
}

// AccountAutoLoginDemand compares the observed state before publishing demand.
// ConfigRevision zero denotes a channel with no stored state.
// Only explicit reconnects may clear a pause or reset transient backoff.
type AccountAutoLoginDemand struct {
	Expected      domain.AccountAutoLoginState
	ResetAction   bool
	ResetBackoff  bool
	BypassBackoff bool
}

// IsReconnectableAutoLoginAction identifies pauses an explicit request may retry.
func IsReconnectableAutoLoginAction(state domain.AccountAutoLoginState) bool {
	if state.Status != "needs_action" {
		return false
	}
	switch state.LastErrorCode {
	case "AUTO_LOGIN_WEB_EXCHANGE_UNAVAILABLE",
		"APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED",
		"APPLE_ACCOUNT_REPAIR_REQUIRED",
		"APPLE_UPSTREAM_ERROR",
		"AUTO_LOGIN_TRANSIENT_FAILURE",
		"APPLE_RATE_LIMITED",
		"AUTO_LOGIN_CODE_SERVICE_UNAVAILABLE",
		"AUTO_LOGIN_CODE_TIMEOUT":
		return true
	}
	return false
}

// RequestAccountAutoLoginDemand publishes every selected channel in one
// transaction. Account locking also serializes worker and configuration writes.
func (s *Store) RequestAccountAutoLoginDemand(ctx context.Context, accountID, revision int64, requests []AccountAutoLoginDemand, demandedAt time.Time) error {
	if accountID <= 0 || revision <= 0 || demandedAt.IsZero() || len(requests) == 0 || len(requests) > 2 {
		return ErrInvalidAutoLoginState
	}
	seen := make(map[string]bool, len(requests))
	for _, request := range requests {
		state := request.Expected
		if state.AccountID != accountID || !validAutoLoginChannel(state.Channel) || seen[state.Channel] ||
			state.ConfigRevision != 0 && state.ConfigRevision != revision ||
			request.ResetAction && (!request.ResetBackoff || !(IsReconnectableAutoLoginAction(state) || state.Status == "needs_action" && state.LastErrorCode == "AUTO_LOGIN_NO_VERIFICATION_PROVIDER")) {
			return ErrInvalidAutoLoginState
		}
		seen[state.Channel] = true
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAutoLoginConfigChanged
		}
		return err
	}
	var eligible bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM account_auto_login_configs c
		JOIN accounts a ON a.id = c.account_id WHERE c.account_id = ? AND c.revision = ?
		AND c.enabled = TRUE AND a.enabled = TRUE
  AND NOT EXISTS(SELECT 1 FROM account_risk_states rs WHERE rs.account_id=a.id AND rs.state='frozen_locked')
		AND COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id = a.id), 'icloud') = 'icloud')`, accountID, revision).Scan(&eligible); err != nil {
		return err
	}
	if !eligible {
		return ErrAutoLoginConfigChanged
	}
	for _, request := range requests {
		current, err := scanAutoLoginState(s.txQueryRowContext(ctx, tx, `SELECT `+autoLoginStateColumns+` FROM account_auto_login_states WHERE account_id = ? AND channel = ?`, accountID, request.Expected.Channel))
		if errors.Is(err, sql.ErrNoRows) && request.Expected.ConfigRevision == 0 {
			continue
		}
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrAutoLoginStateChanged
			}
			return err
		}
		if !sameAccountAutoLoginState(current, request.Expected) {
			return ErrAutoLoginStateChanged
		}
	}
	for _, request := range requests {
		state := request.Expected
		if state.ConfigRevision == 0 {
			_, err = s.txExecContext(ctx, tx, `INSERT INTO account_auto_login_states
				(account_id, channel, config_revision, status, failures, last_error_code, demanded_at)
				VALUES (?, ?, ?, 'idle', 0, '', ?)`, accountID, state.Channel, revision, timestamp(demandedAt))
		} else {
			if request.ResetAction {
				state.Status, state.LastErrorCode = "idle", ""
			}
			if request.ResetBackoff && (state.Status == "idle" || state.Status == "retry_wait" ||
				state.Status == "authenticated" || IsReconnectableAutoLoginAction(state)) {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
					SET status = 'idle', last_error_code = '', failures = 0, next_attempt_at = NULL, demanded_at = ?
					WHERE account_id = ? AND channel = ? AND config_revision = ?`,
					timestamp(demandedAt), accountID, state.Channel, revision)
			} else if request.ResetBackoff {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
					SET demanded_at = ?
					WHERE account_id = ? AND channel = ? AND config_revision = ?`,
					timestamp(demandedAt), accountID, state.Channel, revision)
			} else if request.BypassBackoff && (state.Status == "idle" || state.Status == "retry_wait" || state.Status == "authenticated") {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
					SET status = CASE WHEN status = 'retry_wait' THEN 'idle' ELSE status END, next_attempt_at = NULL,
						demanded_at = CASE WHEN demanded_at IS NULL OR demanded_at < ? THEN ? ELSE demanded_at END
					WHERE account_id = ? AND channel = ? AND config_revision = ?`,
					timestamp(demandedAt), timestamp(demandedAt), accountID, state.Channel, revision)
			} else if state.Status != "logging_in" && state.Status != "waiting_code" {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
					SET demanded_at = CASE WHEN demanded_at IS NULL OR demanded_at < ? THEN ? ELSE demanded_at END
					WHERE account_id = ? AND channel = ? AND config_revision = ?`,
					timestamp(demandedAt), timestamp(demandedAt), accountID, state.Channel, revision)
			} else {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
					SET demanded_at = COALESCE(demanded_at, ?)
					WHERE account_id = ? AND channel = ? AND config_revision = ?`,
					timestamp(demandedAt), accountID, state.Channel, revision)
			}
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func sameAccountAutoLoginState(a, b domain.AccountAutoLoginState) bool {
	return a.AccountID == b.AccountID && a.Channel == b.Channel && a.ConfigRevision == b.ConfigRevision &&
		a.Status == b.Status && a.Failures == b.Failures && a.LastErrorCode == b.LastErrorCode &&
		autoLoginTimesEqual(a.LastAttemptAt, b.LastAttemptAt) && autoLoginTimesEqual(a.LastSuccessAt, b.LastSuccessAt) &&
		autoLoginTimesEqual(a.NextAttemptAt, b.NextAttemptAt) && autoLoginTimesEqual(a.DemandedAt, b.DemandedAt)
}

func autoLoginTimesEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func (s *Store) SaveAccountAutoLoginState(ctx context.Context, state domain.AccountAutoLoginState) error {
	if !validAutoLoginChannel(state.Channel) || state.ConfigRevision <= 0 || state.Failures < 0 ||
		strings.TrimSpace(state.Status) == "" || strings.ContainsRune(state.Status, 0) || strings.ContainsRune(state.LastErrorCode, 0) {
		return ErrInvalidAutoLoginState
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, state.AccountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAutoLoginConfigChanged
		}
		return err
	}
	var eligible bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM account_auto_login_configs c
		JOIN accounts a ON a.id = c.account_id WHERE c.account_id = ? AND c.revision = ?
		AND c.enabled = TRUE AND a.enabled = TRUE
  AND (EXISTS(SELECT 1 FROM account_risk_states rs WHERE rs.account_id=a.id AND rs.state='frozen_locked')) = ?
		AND COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id = a.id), 'icloud') = 'icloud')`,
		state.AccountID, state.ConfigRevision, state.LastErrorCode == "APPLE_ACCOUNT_LOCKED").Scan(&eligible); err != nil {
		return err
	}
	if !eligible {
		return ErrAutoLoginConfigChanged
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO account_auto_login_states
		(account_id, channel, config_revision, status, failures, last_error_code, last_attempt_at, last_success_at, next_attempt_at, demanded_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, channel) DO UPDATE SET config_revision = excluded.config_revision,
		status = excluded.status, failures = excluded.failures, last_error_code = excluded.last_error_code,
		last_attempt_at = excluded.last_attempt_at, last_success_at = excluded.last_success_at, next_attempt_at = excluded.next_attempt_at,
		demanded_at = CASE
   WHEN excluded.last_error_code='APPLE_ACCOUNT_LOCKED' THEN NULL
			WHEN excluded.demanded_at IS NOT NULL AND (account_auto_login_states.demanded_at IS NULL OR account_auto_login_states.demanded_at < excluded.demanded_at)
			THEN excluded.demanded_at
			WHEN excluded.demanded_at IS NULL AND excluded.status = 'authenticated'
				AND excluded.last_success_at IS NOT NULL
				AND (account_auto_login_states.demanded_at IS NULL OR account_auto_login_states.demanded_at <= excluded.last_success_at)
			THEN NULL
			WHEN excluded.demanded_at IS NULL AND excluded.status = 'idle' AND excluded.last_error_code = '' AND account_auto_login_states.status = 'needs_action'
			THEN NULL
			ELSE account_auto_login_states.demanded_at
		END`,
		state.AccountID, state.Channel, state.ConfigRevision, state.Status, state.Failures, state.LastErrorCode,
		nullableTimestamp(state.LastAttemptAt), nullableTimestamp(state.LastSuccessAt), nullableTimestamp(state.NextAttemptAt), nullableTimestamp(state.DemandedAt))
	if err != nil {
		return err
	}
	return tx.Commit()
}

// HealAccountAutoLoginStateIfMatched atomically updates a channel state only
// when the account/config remains eligible and the stored row still matches
// expected, preventing stale self-heal writes from clobbering concurrent state
// transitions or fresh demands.
func (s *Store) HealAccountAutoLoginStateIfMatched(ctx context.Context, expected, next domain.AccountAutoLoginState) (bool, error) {
	if !validAutoLoginChannel(expected.Channel) || expected.Channel != next.Channel ||
		expected.AccountID <= 0 || expected.AccountID != next.AccountID ||
		expected.ConfigRevision <= 0 || expected.ConfigRevision != next.ConfigRevision ||
		next.Failures < 0 || strings.TrimSpace(next.Status) == "" ||
		strings.ContainsRune(next.Status, 0) || strings.ContainsRune(next.LastErrorCode, 0) {
		return false, ErrInvalidAutoLoginState
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := s.lockAccountVersionForUpdate(ctx, tx, expected.AccountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	var eligible bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM account_auto_login_configs c
		JOIN accounts a ON a.id = c.account_id WHERE c.account_id = ? AND c.revision = ?
		AND c.enabled = TRUE AND a.enabled = TRUE
		AND NOT EXISTS(SELECT 1 FROM account_risk_states rs WHERE rs.account_id = a.id AND rs.state = 'frozen_locked')
		AND COALESCE((SELECT mailbox_type FROM account_mailbox_settings WHERE account_id = a.id), 'icloud') = 'icloud')`,
		expected.AccountID, expected.ConfigRevision).Scan(&eligible); err != nil {
		return false, err
	}
	if !eligible {
		return false, nil
	}
	current, err := scanAutoLoginState(s.txQueryRowContext(ctx, tx, `SELECT `+autoLoginStateColumns+` FROM account_auto_login_states WHERE account_id = ? AND channel = ?`,
		expected.AccountID, expected.Channel))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sameAccountAutoLoginState(current, expected) {
		return false, nil
	}
	res, err := s.txExecContext(ctx, tx, `UPDATE account_auto_login_states
		SET status = ?, failures = ?, last_error_code = ?, last_attempt_at = ?, last_success_at = ?, next_attempt_at = ?, demanded_at = ?
		WHERE account_id = ? AND channel = ? AND config_revision = ?`,
		next.Status, next.Failures, next.LastErrorCode,
		nullableTimestamp(next.LastAttemptAt), nullableTimestamp(next.LastSuccessAt),
		nullableTimestamp(next.NextAttemptAt), nullableTimestamp(next.DemandedAt),
		expected.AccountID, expected.Channel, expected.ConfigRevision)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

const autoLoginRegionQuery = `SELECT c.account_id, c.revision, c.region, a.email, COALESCE(a.apple_login_id,''),
	COALESCE(m.region,''), w.region, COALESCE(w.authenticated,FALSE),
	COALESCE(ps.snapshot_json,''), COALESCE(ans.session_ciphertext,''), COALESCE(ans.status,'')
	FROM account_auto_login_configs c
	JOIN accounts a ON a.id=c.account_id
	LEFT JOIN apple_native_sessions ans ON ans.account_id=a.id
		AND lower(ans.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),a.email))
	LEFT JOIN apple_plus_snapshots ps ON ps.account_id=a.id
		AND lower(ps.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),a.email))
	LEFT JOIN apple_account_sessions m ON m.account_id=a.id AND m.authenticated=TRUE
		AND lower(m.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),a.email))
	LEFT JOIN apple_web_sessions w ON w.account_id=a.id
		AND lower(w.apple_id)=lower(COALESCE(NULLIF(a.apple_login_id,''),a.email))`

type autoLoginRegionFix struct {
	accountID, revision int64
	target, loginID     string
	config, web         bool
	account             bool
}

// Unlike the overview parser, accept both alpha-2 and alpha-3 country codes.
func autoLoginPlusCountry(raw string) string {
	var snapshot struct {
		Country string `json:"country_code"`
		Plans   struct {
			Country string `json:"country_code"`
		} `json:"plans"`
	}
	if json.Unmarshal([]byte(raw), &snapshot) != nil {
		return ""
	}
	if domain.RegionForCountry(snapshot.Plans.Country) != "" {
		return snapshot.Plans.Country
	}
	if domain.RegionForCountry(snapshot.Country) != "" {
		return snapshot.Country
	}
	return ""
}

func scanAutoLoginRegionFix(row rowScanner, cipher RowCipher) (autoLoginRegionFix, error) {
	var fix autoLoginRegionFix
	var identity domain.Account
	var cfg, account, native, authenticatedWeb, snapshot, nativeCipher, nativeStatus string
	var web sql.NullString
	var webAuth bool
	if err := row.Scan(&fix.accountID, &fix.revision, &cfg, &identity.Email, &identity.AppleLoginID,
		&account, &web, &webAuth, &snapshot, &nativeCipher, &nativeStatus); err != nil {
		return fix, err
	}
	fix.loginID = identity.LoginID()
	// Always inspect an authenticated native session for its verified iCloud
	// service host (.icloud.com vs .icloud.com.cn) before falling back to
	// Plus/Store country codes: CHN-country accounts can live on global icloud.com.
	country := autoLoginPlusCountry(snapshot)
	if nativeStatus == "authenticated" && nativeCipher != "" {
		if c, ok := cipher.(nativeSessionCipherValidator); ok {
			secrets, err := c.DecryptNativeSession(fix.accountID, nativeCipher, fix.loginID)
			if err == nil {
				native = secrets.AuthoritativeRegion()
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
			}
		}
	}
	if webAuth {
		authenticatedWeb = web.String
	}
	fix.target = domain.ResolveAuthoritativeRegion(country, native, account, authenticatedWeb)
	if fix.target != "" {
		fix.config = domain.NormalizeAuthoritativeRegion(cfg) != fix.target
		fix.web = web.Valid && domain.NormalizeAuthoritativeRegion(web.String) != fix.target
		fix.account = strings.TrimSpace(account) != "" && domain.NormalizeAuthoritativeRegion(account) != fix.target
	}
	return fix, nil
}

// A login notification may arrive after another login. Only persisted evidence
// read under the same account lock as session upserts can authorize a change.
func (s *Store) SyncAccountAutoLoginRegion(ctx context.Context, accountID int64, region string) error {
	if accountID <= 0 || domain.NormalizeAuthoritativeRegion(region) == "" {
		return nil
	}
	_, err := s.reconcileAutoLoginRegion(ctx, accountID, 0, s.rowCipher)
	return err
}

func (s *Store) reconcileAutoLoginRegion(ctx context.Context, accountID, revision int64, cipher RowCipher) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.lockAccountForUpdate(ctx, tx, accountID); err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	fix, err := scanAutoLoginRegionFix(s.txQueryRowContext(ctx, tx, autoLoginRegionQuery+` WHERE c.account_id=?`, accountID), cipher)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if (revision != 0 && revision != fix.revision) || (!fix.config && !fix.web && !fix.account) {
		return false, nil
	}
	now := timestamp(s.now())
	if fix.config {
		res, err := s.txExecContext(ctx, tx, `UPDATE account_auto_login_configs SET region=?, updated_at=?
			WHERE account_id=? AND revision=?`, fix.target, now, accountID, fix.revision)
		if err != nil {
			return false, err
		}
		if err := requireAffected(res, "auto login region"); err != nil {
			return false, err
		}
	}
	if fix.web {
		if err := s.resetWrongRegionWebSession(ctx, tx, fix, cipher); err != nil {
			return false, err
		}
	}
	if fix.account {
		// Management sessions are bound to their original service partition.
		// Drop the whole checkpoint so the next login creates a consistent envelope.
		if _, err := s.txExecContext(ctx, tx, `DELETE FROM apple_account_sessions
			WHERE account_id=?`, accountID); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// RecoverStaleAutoLoginStates clears zombie logging_in / waiting_code rows left
// behind by process restarts or interrupted attempts so automatic and manual
// logins are never wedged permanently.
func (s *Store) RecoverStaleAutoLoginStates(ctx context.Context, staleBefore time.Time) (int64, error) {
	if staleBefore.IsZero() {
		staleBefore = s.now()
	}
	now := s.now().UTC()
	res, err := s.execContext(ctx, `UPDATE account_auto_login_states
		SET status = 'retry_wait', next_attempt_at = CASE
			WHEN next_attempt_at IS NULL OR next_attempt_at <= ? THEN ? ELSE next_attempt_at END
		WHERE status IN ('logging_in', 'waiting_code')
		  AND (last_attempt_at IS NULL OR last_attempt_at < ?)`, timestamp(now), timestamp(now.Add(5*time.Minute)), timestamp(staleBefore.UTC()))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Keep sign-in trust and the original management checkpoint without Web cookies.
func (s *Store) resetWrongRegionWebSession(ctx context.Context, tx *sql.Tx, fix autoLoginRegionFix, cipher RowCipher) error {
	c, ok := cipher.(appleStoreFrameworkRowCipher)
	if !ok {
		return errors.New("web region correction requires an account-bound session cipher")
	}
	var previous string
	if err := s.txQueryRowContext(ctx, tx, `SELECT session_ciphertext FROM apple_web_sessions
		WHERE account_id=? FOR UPDATE`, fix.accountID).Scan(&previous); err != nil {
		return err
	}
	payload, err := c.DecryptAppleSessionForAccount(fix.accountID, fix.loginID, "icloud_web", previous)
	if err != nil {
		return fmt.Errorf("open web session for region correction: %w", err)
	}
	var envelope struct {
		AppleID     string          `json:"apple_id"`
		Region      string          `json:"region"`
		CountryCode string          `json:"country_code,omitempty"`
		TrustToken  string          `json:"trust_token,omitempty"`
		Account     json.RawMessage `json:"account_session,omitempty"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return fmt.Errorf("decode web session for region correction: %w", err)
	}
	envelope.AppleID, envelope.Region = fix.loginID, fix.target
	body, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	defer clear(body)
	current, err := c.EncryptAppleSessionForAccount(fix.accountID, fix.loginID, "icloud_web", string(body))
	if err != nil {
		return fmt.Errorf("seal web session for region correction: %w", err)
	}
	// Refresh fields describe the embedded management session, not Web auth.
	res, err := s.txExecContext(ctx, tx, `UPDATE apple_web_sessions
		SET region=?, authenticated=FALSE, last_validated_at=NULL, session_ciphertext=?
		WHERE account_id=? AND session_ciphertext=?`, fix.target, current, fix.accountID, previous)
	if err != nil {
		return err
	}
	return requireAffected(res, "web session region")
}

// ClearAccountAutoLoginDemand clears persisted auto-login channel demand for an
// account (all channels when none are specified) and resets pending retry timers.
func (s *Store) ClearAccountAutoLoginDemand(ctx context.Context, accountID int64, channels ...string) error {
	if accountID <= 0 {
		return nil
	}
	if len(channels) == 0 {
		_, err := s.execContext(ctx, `UPDATE account_auto_login_states
			SET demanded_at = NULL,
			    next_attempt_at = CASE WHEN status = 'retry_wait' THEN NULL ELSE next_attempt_at END,
			    status = CASE WHEN status = 'retry_wait' THEN 'idle' ELSE status END
			WHERE account_id = ? AND (demanded_at IS NOT NULL OR status = 'retry_wait')`, accountID)
		return err
	}
	for _, ch := range channels {
		if !validAutoLoginChannel(ch) {
			return ErrInvalidAutoLoginState
		}
		if _, err := s.execContext(ctx, `UPDATE account_auto_login_states
			SET demanded_at = NULL,
			    next_attempt_at = CASE WHEN status = 'retry_wait' THEN NULL ELSE next_attempt_at END,
			    status = CASE WHEN status = 'retry_wait' THEN 'idle' ELSE status END
			WHERE account_id = ? AND channel = ? AND (demanded_at IS NOT NULL OR status = 'retry_wait')`,
			accountID, ch); err != nil {
			return err
		}
	}
	return nil
}

// ReconcileAutoLoginRegions finds candidates without holding locks across accounts.
// Only the ID and manual configuration revision survive the initial scan.
func (s *Store) ReconcileAutoLoginRegions(ctx context.Context, cipher RowCipher) (int64, error) {
	rows, err := s.queryContext(ctx, autoLoginRegionQuery)
	if err != nil {
		return 0, err
	}
	type candidate struct{ accountID, revision int64 }
	var pending []candidate
	for rows.Next() {
		fix, err := scanAutoLoginRegionFix(rows, cipher)
		if err != nil {
			_ = rows.Close()
			return 0, err
		}
		if fix.config || fix.web || fix.account {
			pending = append(pending, candidate{fix.accountID, fix.revision})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	var fixed int64
	var firstErr error
	for _, c := range pending {
		if ctx.Err() != nil {
			return fixed, errors.Join(firstErr, ctx.Err())
		}
		changed, err := s.reconcileAutoLoginRegion(ctx, c.accountID, c.revision, cipher)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		if changed {
			fixed++
		}
	}
	return fixed, firstErr
}

// ReconcileAuthoritativeAutoLoginState also clears obsolete native-only demand
// and resets failure counts left on idle channels without a pending request.
func (s *Store) ReconcileAuthoritativeAutoLoginState(ctx context.Context) (regionsFixed int64, demandsCleared int64, err error) {
	res, err := s.execContext(ctx, `UPDATE account_auto_login_states
		SET demanded_at = NULL,
		    failures = CASE WHEN status IN ('idle','retry_wait') THEN 0 ELSE failures END,
		    last_error_code = CASE WHEN status IN ('idle','retry_wait') THEN '' ELSE last_error_code END,
		    next_attempt_at = CASE WHEN status IN ('idle','retry_wait') THEN NULL ELSE next_attempt_at END,
		    status = CASE WHEN status = 'retry_wait' THEN 'idle' ELSE status END
		WHERE (status = 'idle' AND demanded_at IS NULL AND (failures > 0 OR last_error_code <> '' OR next_attempt_at IS NOT NULL))
		   OR ((demanded_at IS NOT NULL OR status = 'retry_wait')
		  AND EXISTS (SELECT 1 FROM accounts a WHERE a.id = account_auto_login_states.account_id AND a.receive_mode = 'apple_native' AND a.receiver_id IS NULL)
		  AND NOT EXISTS (SELECT 1 FROM alias_creation_schedules s WHERE s.account_id = account_auto_login_states.account_id AND s.enabled = TRUE))`)
	if err != nil {
		return 0, 0, err
	}
	demandsCleared, err = res.RowsAffected()
	regionsFixed, regionErr := s.ReconcileAutoLoginRegions(ctx, s.rowCipher)
	return regionsFixed, demandsCleared, errors.Join(err, regionErr)
}
