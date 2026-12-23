package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

const authChallengeColumns = `challenge_id,account_id,purpose,channel,status,session_revision,device_generation,owner_epoch,initiator_admin_id,resolver_admin_id,summary_json,expires_at,created_at,resolved_at`

const (
	retainedAuthChallengeHistory = 256
	retainedAuthChallengeAge     = 8 * 24 * time.Hour
)

const pruneAccountAuthChallengesSQL = `DELETE FROM auth_challenges WHERE account_id=? AND status<>'pending'
	AND COALESCE(resolved_at,created_at)<?
	AND challenge_id NOT IN (SELECT challenge_id FROM auth_challenges WHERE account_id=? AND status<>'pending'
	ORDER BY COALESCE(resolved_at,created_at) DESC,created_at DESC,challenge_id DESC LIMIT ?)`

func (s *Store) cleanupAccountAuthChallengesTx(ctx context.Context, tx *sql.Tx, accountID int64) (int64, error) {
	nowTime := s.now()
	now := deviceFirstMillis(nowTime)
	res, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET status='expired',resolved_at=? WHERE account_id=? AND status='pending' AND expires_at<=?`, now, accountID, now)
	if err != nil {
		return 0, err
	}
	expiredCount, _ := res.RowsAffected()
	cutoff := deviceFirstMillis(nowTime.Add(-retainedAuthChallengeAge))
	_, err = s.txExecContext(ctx, tx, pruneAccountAuthChallengesSQL, accountID, cutoff, accountID, retainedAuthChallengeHistory)
	return expiredCount, err
}

func scanAuthChallenge(row deviceFirstScanner) (AuthChallenge, error) {
	var c AuthChallenge
	var expires, created int64
	var resolved, resolver sql.NullInt64
	err := row.Scan(&c.ChallengeID, &c.AccountID, &c.Purpose, &c.Channel, &c.Status, &c.SessionRevision, &c.DeviceGeneration, &c.OwnerEpoch, &c.InitiatorAdminID, &resolver, &c.SummaryJSON, &expires, &created, &resolved)
	c.ResolverAdminID = resolver.Int64
	c.ExpiresAt, c.CreatedAt, c.ResolvedAt = deviceFirstTime(expires), deviceFirstTime(created), deviceFirstNullTime(resolved)
	return c, err
}

func (s *Store) GetAuthChallenge(ctx context.Context, id string) (AuthChallenge, error) {
	return scanAuthChallenge(s.queryRowContext(ctx, `SELECT `+authChallengeColumns+` FROM auth_challenges WHERE challenge_id=?`, id))
}

func (s *Store) UpdateAuthChallengeVerification(ctx context.Context, source AuthChallenge, summary, channel string) error {
	if !json.Valid([]byte(summary)) || (channel != "trusted_device" && channel != "sms" && channel != "device" && channel != "unselected") {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, source.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.challengeCurrentTx(ctx, tx, source); err != nil {
		return err
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET summary_json=?,channel=? WHERE challenge_id=? AND account_id=? AND initiator_admin_id=? AND purpose=? AND status='pending' AND expires_at>? AND session_revision=? AND device_generation=? AND owner_epoch=? AND summary_json=?`, summary, channel,
		source.ChallengeID, source.AccountID, source.InitiatorAdminID, source.Purpose, deviceFirstMillis(s.now()), source.SessionRevision, source.DeviceGeneration, source.OwnerEpoch, source.SummaryJSON)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ListAuthChallenges(ctx context.Context, status string, accountID int64, purpose string, limit int) ([]AuthChallenge, error) {
	return s.ListAuthChallengesScoped(ctx, status, accountID, purpose, limit, nil, true)
}

// ListAuthChallengesScoped applies account access before ordering and limiting.
// With exclude=true the IDs are excluded; otherwise only these IDs are visible.
func (s *Store) ListAuthChallengesScoped(ctx context.Context, status string, accountID int64, purpose string, limit int, ids []int64, exclude bool) ([]AuthChallenge, error) {
	if len(ids) == 0 && !exclude {
		return []AuthChallenge{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	now := s.now()
	query := `SELECT ` + authChallengeColumns + ` FROM auth_challenges WHERE 1=1`
	args := []any{}
	if len(ids) > 0 {
		query += ` AND account_id `
		if exclude {
			query += `NOT `
		}
		query += `IN (` + strings.TrimRight(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	if status == "expired" {
		query += ` AND (status='expired' OR (status='pending' AND expires_at<=?))`
		args = append(args, deviceFirstMillis(now))
	} else if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	if accountID > 0 {
		query += ` AND account_id=?`
		args = append(args, accountID)
	}
	if purpose != "" {
		query += ` AND purpose=?`
		args = append(args, purpose)
	}
	// Pending queries omit overdue rows, so retire them before applying the limit.
	expiryWhere := ` WHERE status='pending' AND expires_at<=?`
	expiryFilterArgs := []any{deviceFirstMillis(now)}
	if purpose != "" {
		expiryWhere += " AND purpose=?"
		expiryFilterArgs = append(expiryFilterArgs, purpose)
	}
	if accountID > 0 {
		expiryWhere += ` AND account_id=?`
		expiryFilterArgs = append(expiryFilterArgs, accountID)
	}
	if len(ids) > 0 {
		expiryWhere += ` AND account_id `
		if exclude {
			expiryWhere += `NOT `
		}
		expiryWhere += `IN (` + strings.TrimRight(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			expiryFilterArgs = append(expiryFilterArgs, id)
		}
	}
	expiredAccounts, err := s.collectDistinctChallengeAccounts(ctx, expiryWhere, expiryFilterArgs...)
	if err != nil {
		return nil, err
	}
	if len(expiredAccounts) > 0 {
		expiryArgs := append([]any{deviceFirstMillis(now)}, expiryFilterArgs...)
		res, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired',resolved_at=?`+expiryWhere, expiryArgs...)
		if err != nil {
			return nil, err
		}
		if affected, _ := res.RowsAffected(); affected > 0 {
			for _, accID := range expiredAccounts {
				s.PublishOperationalEvent("auth_challenge", "info", accID, now)
			}
		}
	}
	if status == "pending" {
		query += ` AND expires_at>?`
		args = append(args, deviceFirstMillis(now))
	}
	ordering := listOrderBy(ctx, "challenges", "created_at DESC,challenge_id")
	if strings.Contains(ordering, "?") {
		args = append(args, deviceFirstMillis(now))
	}
	query += ` ORDER BY ` + ordering + ` LIMIT ?`
	args = append(args, limit)
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := []AuthChallenge{}
	for rows.Next() {
		c, err := scanAuthChallenge(rows)
		if err != nil {
			return nil, err
		}
		if c.Status == "pending" && !c.ExpiresAt.After(now) {
			c.Status = "expired"
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

func (s *Store) collectDistinctChallengeAccounts(ctx context.Context, whereClause string, args ...any) ([]int64, error) {
	const batchSize = 256
	var accounts []int64
	var lastID int64
	for {
		batchArgs := make([]any, 0, len(args)+2)
		batchArgs = append(batchArgs, args...)
		batchArgs = append(batchArgs, lastID, batchSize)
		rows, err := s.queryContext(ctx, `SELECT DISTINCT account_id FROM auth_challenges`+whereClause+` AND account_id>? ORDER BY account_id ASC LIMIT ?`, batchArgs...)
		if err != nil {
			return nil, err
		}
		batchCount := 0
		for rows.Next() {
			var accID int64
			if scanErr := rows.Scan(&accID); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			accounts = append(accounts, accID)
			lastID = accID
			batchCount++
		}
		rowsErr := rows.Err()
		_ = rows.Close()
		if rowsErr != nil {
			return nil, rowsErr
		}
		if batchCount < batchSize {
			break
		}
	}
	return accounts, nil
}

// CountPendingAuthChallengesScoped counts non-expired pending auth challenges
// visible under the same account-scope semantics as ListAuthChallengesScoped.
// When exclude is false and ids is empty (empty allowlist), it returns 0.
func (s *Store) CountPendingAuthChallengesScoped(ctx context.Context, accountID int64, purpose string, ids []int64, exclude bool) (int, error) {
	if len(ids) == 0 && !exclude {
		return 0, nil
	}
	now := s.now()
	query := `SELECT COUNT(*) FROM auth_challenges c JOIN accounts a ON a.id=c.account_id WHERE c.status='pending' AND c.expires_at>?`
	args := []any{deviceFirstMillis(now)}
	if accountID > 0 {
		query += ` AND c.account_id=?`
		args = append(args, accountID)
	}
	if purpose != "" {
		query += ` AND c.purpose=?`
		args = append(args, purpose)
	}
	if len(ids) > 0 {
		query += ` AND c.account_id `
		if exclude {
			query += `NOT `
		}
		query += `IN (` + strings.TrimRight(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	var count int
	if err := s.queryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// Identity and fencing fields are immutable once a challenge is published.
func (s *Store) SaveAuthChallenge(ctx context.Context, c AuthChallenge) error {
	tx, err := s.beginDeviceFirstTx(ctx, c.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.saveAuthChallengeTx(ctx, tx, c); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.PublishOperationalEvent("auth_challenge", "warn", c.AccountID, s.now())
	return nil
}

func (s *Store) InsertAuthChallenge(ctx context.Context, lease AccountRuntimeLease, c AuthChallenge) (AuthChallenge, error) {
	if c.AccountID != lease.AccountID {
		return AuthChallenge{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, c.AccountID)
	if err != nil {
		return AuthChallenge{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return AuthChallenge{}, err
	}
	c.OwnerEpoch = lease.OwnerEpoch
	if err := s.saveAuthChallengeTx(ctx, tx, c); err != nil {
		return AuthChallenge{}, err
	}
	if err := tx.Commit(); err != nil {
		return AuthChallenge{}, err
	}
	s.PublishOperationalEvent("auth_challenge", "warn", c.AccountID, s.now())
	return s.GetAuthChallenge(ctx, c.ChallengeID)
}

func (s *Store) challengeCurrentTx(ctx context.Context, tx *sql.Tx, c AuthChallenge) error {
	if c.OwnerEpoch > 0 {
		lease, err := s.accountLeaseTx(ctx, tx, c.AccountID)
		if err != nil {
			return err
		}
		if lease.OwnerID == "" || lease.OwnerEpoch != c.OwnerEpoch || lease.Draining || !lease.ClosedAckAt.IsZero() || !lease.LeaseUntil.After(s.now()) {
			return ErrNotFound
		}
	}
	if c.DeviceGeneration > 0 {
		var valid bool
		if err := s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM device_generations WHERE account_id=? AND generation_no=? AND status IN ('candidate','active'))`, c.AccountID, c.DeviceGeneration).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return ErrNotFound
		}
	}
	// Challenge revisions identify their own flow, independent of capabilities.
	return nil
}

func (s *Store) saveAuthChallengeTx(ctx context.Context, tx *sql.Tx, c AuthChallenge) error {
	if c.ChallengeID == "" || strings.TrimSpace(c.Purpose) == "" || strings.TrimSpace(c.Channel) == "" || c.InitiatorAdminID < 0 || c.OwnerEpoch < 0 || c.SessionRevision < 0 || c.DeviceGeneration < 0 {
		return ErrDeviceFirstInput
	}
	if c.Status == "" {
		c.Status = "pending"
	}
	if c.Status != "pending" || !c.ExpiresAt.After(s.now()) || c.ResolverAdminID != 0 || !c.ResolvedAt.IsZero() {
		return ErrDeviceFirstInput
	}
	if c.SummaryJSON == "" {
		c.SummaryJSON = "{}"
	}
	if !json.Valid([]byte(c.SummaryJSON)) {
		return ErrDeviceFirstInput
	}
	if err := s.challengeCurrentTx(ctx, tx, c); err != nil {
		return err
	}
	if _, err := s.cleanupAccountAuthChallengesTx(ctx, tx, c.AccountID); err != nil {
		return err
	}
	publishedAt := s.now()
	result, err := s.txExecContext(ctx, tx, `INSERT INTO auth_challenges (`+authChallengeColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,NULL) ON CONFLICT(challenge_id) DO NOTHING`,
		c.ChallengeID, c.AccountID, c.Purpose, c.Channel, c.Status, c.SessionRevision, c.DeviceGeneration, c.OwnerEpoch, c.InitiatorAdminID, nil, c.SummaryJSON, deviceFirstMillis(c.ExpiresAt), deviceFirstMillis(publishedAt))
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	if !shouldRecordChallengePacingEvent(c) {
		return nil
	}
	return s.recordPacingEventTx(ctx, tx, c.AccountID, "challenge", publishedAt)
}

func shouldRecordChallengePacingEvent(c AuthChallenge) bool {
	if c.InitiatorAdminID != 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(c.Channel), "aps") {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(c.Purpose)) {
	case "aps_approval", "family_member_add", "device_onboard", "store_login":
		return false
	default:
		return true
	}
}

func (s *Store) ResolveAuthChallenge(ctx context.Context, id string, resolverAdminID int64, status string) error {
	if resolverAdminID < 0 {
		return ErrDeviceFirstInput
	}
	switch status {
	case "consumed", "approved", "denied", "expired", "failed":
	default:
		return ErrDeviceFirstInput
	}
	c, err := s.GetAuthChallenge(ctx, id)
	if err != nil {
		return err
	}
	if resolverAdminID == 0 && (c.InitiatorAdminID != 0 || (status != "consumed" && status != "failed" && status != "expired")) {
		return ErrNotFound
	}
	tx, err := s.beginDeviceFirstTx(ctx, c.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.challengeCurrentTx(ctx, tx, c); err != nil {
		return err
	}
	now := deviceFirstMillis(s.now())
	result, err := s.txExecContext(ctx, tx, `UPDATE auth_challenges SET status=?,resolver_admin_id=?,resolved_at=?
		WHERE challenge_id=? AND account_id=? AND status='pending'
		AND ((?='expired' AND expires_at<=?) OR (?<>'expired' AND expires_at>?))
		AND (CAST(? AS BIGINT)<>0 OR initiator_admin_id=0) AND session_revision=? AND device_generation=? AND owner_epoch=?`,
		status, resolverAdminID, now, id, c.AccountID, status, now, status, now, resolverAdminID, c.SessionRevision, c.DeviceGeneration, c.OwnerEpoch)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	if _, err := s.cleanupAccountAuthChallengesTx(ctx, tx, c.AccountID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	severity := "info"
	if status == "failed" || status == "denied" {
		severity = "error"
	}
	s.PublishOperationalEvent("auth_challenge", severity, c.AccountID, s.now())
	return nil
}

// ExpireStaleChallenge retires the observed binding even if its lease or device
// no longer exists. A concurrent decision always wins over late cleanup.
func (s *Store) ExpireStaleChallenge(ctx context.Context, c AuthChallenge) error {
	now := s.now()
	result, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired',resolved_at=?
		WHERE challenge_id=? AND account_id=? AND status='pending' AND purpose=?
		AND purpose IN ('native_login','device_onboard','store_login','family_member_add','account_web','icloud_web')
		AND initiator_admin_id=? AND session_revision=? AND device_generation=? AND owner_epoch=?`,
		deviceFirstMillis(now), c.ChallengeID, c.AccountID, c.Purpose, c.InitiatorAdminID,
		c.SessionRevision, c.DeviceGeneration, c.OwnerEpoch)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", c.AccountID, now)
	}
	return nil
}

// ExpireAuthApproval closes a withdrawn approval even before its TTL or after
// its device/lease has changed. Completed decisions remain immutable.
func (s *Store) ExpireAuthApproval(ctx context.Context, id string, accountID int64) (bool, error) {
	now := s.now()
	result, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired',resolved_at=?
		WHERE challenge_id=? AND account_id=? AND channel='aps'
		AND purpose IN ('aps_approval','circle_pairing') AND status='pending'`,
		deviceFirstMillis(now), id, accountID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if count > 0 {
		s.PublishOperationalEvent("auth_challenge", "info", accountID, now)
		return true, nil
	}
	return false, nil
}
