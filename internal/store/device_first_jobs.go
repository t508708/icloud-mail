package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const accountJobColumns = `id,account_id,job_type,status,dedupe_key,priority,egress_group,owner_epoch,locked_by,locked_until,attempts,max_attempts,payload_json,result_json,last_error_code,last_error_message,next_run_at,created_at,updated_at`

func scopedAccountJobDedupeKey(accountID int64, jobType, rawKey string) string {
	if rawKey == "" || strings.HasPrefix(rawKey, "runtime-restore:") || strings.HasPrefix(rawKey, "runtime:") {
		return rawKey
	}
	// Base64 components preserve arbitrary bytes without separator ambiguity.
	prefix := "account-job:v1:" + strconv.FormatInt(accountID, 10) + ":" +
		base64.RawURLEncoding.EncodeToString([]byte(jobType)) + ":"
	if strings.HasPrefix(rawKey, prefix) {
		return rawKey
	}
	return prefix + base64.RawURLEncoding.EncodeToString([]byte(rawKey))
}

func scanAccountJob(row deviceFirstScanner) (AccountJob, error) {
	var j AccountJob
	var next, created, updated int64
	var lock sql.NullInt64
	err := row.Scan(&j.ID, &j.AccountID, &j.JobType, &j.Status, &j.DedupeKey, &j.Priority, &j.EgressGroup, &j.OwnerEpoch, &j.LockOwner, &lock, &j.Attempts, &j.MaxAttempts, &j.PayloadJSON, &j.ResultJSON, &j.LastErrorCode, &j.LastErrorMessage, &next, &created, &updated)
	j.LockUntil, j.NextRunAt, j.CreatedAt, j.UpdatedAt = deviceFirstNullTime(lock), deviceFirstTime(next), deviceFirstTime(created), deviceFirstTime(updated)
	j.LockedBy, j.LockedUntil = j.LockOwner, j.LockUntil
	return j, err
}

// Claims update updated_at and handover replaces last_error_code. Keep the
// original failure time and credential revision independent of both events.
type StoreMaintenanceFailure struct {
	Code     string    `json:"code"`
	Revision int64     `json:"revision"`
	Failures int       `json:"failures"`
	FailedAt time.Time `json:"failed_at"`
}

func (s *Store) GetStoreMaintenanceJob(ctx context.Context, accountID int64) (AccountJob, error) {
	key := "runtime:" + strconv.FormatInt(accountID, 10) + ":commerce_maintenance"
	return scanAccountJob(s.queryRowContext(ctx, `SELECT `+accountJobColumns+` FROM account_jobs
		WHERE account_id=? AND job_type='commerce_maintenance' AND dedupe_key=?
		ORDER BY CASE WHEN status IN ('pending','running') THEN 0 ELSE 1 END,created_at,id LIMIT 1`, accountID, key))
}

// AdoptStoreMaintenanceFailure runs before normal seeding resets cancelled jobs.
func (s *Store) AdoptStoreMaintenanceFailure(ctx context.Context, lease AccountRuntimeLease, job AccountJob, code string) error {
	if job.AccountID != lease.AccountID || job.JobType != "commerce_maintenance" || job.OwnerEpoch >= lease.OwnerEpoch {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',owner_epoch=?,last_error_code=?,updated_at=?
		WHERE account_id=? AND id=? AND owner_epoch=? AND job_type='commerce_maintenance'
		AND status='cancelled' AND last_error_code='runtime_handover' AND result_json=?`,
		lease.OwnerEpoch, code, deviceFirstMillis(s.now()), lease.AccountID, job.ID, job.OwnerEpoch, job.ResultJSON)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ConvergeStoreTransportBackoff pulls legacy long STORE_TRANSPORT_FAILED backoffs
// back into a staggered near-term window during startup job seeding.
func (s *Store) ConvergeStoreTransportBackoff(ctx context.Context, lease AccountRuntimeLease, job AccountJob, nextRunAt time.Time) error {
	if job.AccountID != lease.AccountID || job.JobType != "commerce_maintenance" || nextRunAt.IsZero() {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	now := s.now()
	_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=?,updated_at=?
		WHERE account_id=? AND id=? AND owner_epoch=? AND job_type='commerce_maintenance'
		AND status='pending' AND last_error_code='STORE_TRANSPORT_FAILED' AND next_run_at>?`,
		deviceFirstMillis(nextRunAt), deviceFirstMillis(now), lease.AccountID, job.ID, lease.OwnerEpoch, deviceFirstMillis(now.Add(5*time.Minute)))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) accountJobClaimQuery() string {
	query := `SELECT ` + accountJobColumns + ` FROM account_jobs WHERE account_id=? AND next_run_at<=? AND attempts<max_attempts
		AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=account_jobs.account_id AND rs.state='frozen_locked')
		AND EXISTS (SELECT 1 FROM accounts a WHERE a.id=account_jobs.account_id AND (a.enabled=TRUE
		 OR (job_type='aps_heartbeat' AND ` + runtimeAPSAccountSQL + ` AND d.cert_not_after>?))))
		AND owner_epoch IN (0,?) AND (status='pending' OR (status='running' AND COALESCE(locked_until,0)<=?)) ORDER BY priority DESC,next_run_at,created_at,id LIMIT 1`
	query += ` FOR UPDATE SKIP LOCKED`
	return query
}

// Runtime subscriptions live only until their dispatch loops stop.
var accountJobSubscribers sync.Map // chan struct{} -> *Store

func (s *Store) SubscribeAccountJobs(wake chan struct{}) func() {
	accountJobSubscribers.Store(wake, s)
	return func() { accountJobSubscribers.Delete(wake) }
}

const runtimeDueJobsSQL = ` FROM account_jobs j JOIN account_runtime_leases l ON l.account_id=j.account_id
	JOIN accounts a ON a.id=j.account_id
	WHERE j.account_id=ANY($1::bigint[]) AND (j.status IN ('pending','running') OR (j.status='failed' AND j.job_type='device_registration'))
	AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=j.account_id AND rs.state='frozen_locked')
	AND (j.attempts<j.max_attempts OR j.status='running' OR j.dedupe_key LIKE 'runtime:%' OR j.dedupe_key LIKE 'runtime-restore:%')
	AND j.owner_epoch IN (0,l.owner_epoch) AND NOT l.draining AND l.closed_ack_at IS NULL AND l.lease_until>$2
	AND (a.enabled OR (j.job_type='aps_heartbeat' AND ` + runtimeAPSAccountSQL + ` AND d.cert_not_after>$3)))`

func (s *Store) NextAccountJobAt(ctx context.Context, ids []int64) (time.Time, error) {
	if len(ids) == 0 {
		return time.Time{}, nil
	}
	var next sql.NullInt64
	now := s.now()
	err := s.queryRowContext(ctx, `SELECT MIN(CASE WHEN j.status='running' THEN GREATEST(j.next_run_at,j.locked_until) ELSE j.next_run_at END)`+runtimeDueJobsSQL, ids, deviceFirstMillis(now), timestamp(now)).Scan(&next)
	return deviceFirstNullTime(next), err
}

// Restrict transactional claims to accounts with runnable work.
func (s *Store) DueAccountJobIDs(ctx context.Context, ids []int64) ([]int64, error) {
	now := s.now()
	rows, err := s.queryContext(ctx, `SELECT DISTINCT j.account_id`+runtimeDueJobsSQL+`
		AND j.next_run_at<=$2 AND (j.status='pending' OR (j.status='failed' AND j.job_type='device_registration') OR COALESCE(j.locked_until,0)<=$2)`, ids, deviceFirstMillis(now), timestamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var due []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		due = append(due, id)
	}
	return due, rows.Err()
}

func (s *Store) HasActiveBatchJobs(ctx context.Context) (bool, error) {
	var active bool
	err := s.queryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM batch_jobs WHERE status IN ('queued','running'))`).Scan(&active)
	return active, err
}

func (s *Store) EnqueueAccountJob(ctx context.Context, j AccountJob) (AccountJob, error) {
	if strings.TrimSpace(j.JobType) == "" {
		return AccountJob{}, ErrDeviceFirstInput
	}
	if j.PayloadJSON == "" {
		j.PayloadJSON = "{}"
	}
	if !json.Valid([]byte(j.PayloadJSON)) {
		return AccountJob{}, ErrDeviceFirstInput
	}
	if j.MaxAttempts == 0 {
		j.MaxAttempts = 3
	}
	if j.MaxAttempts < 1 {
		return AccountJob{}, ErrDeviceFirstInput
	}
	if j.Status != "" && j.Status != "pending" {
		return AccountJob{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, j.AccountID)
	if err != nil {
		return AccountJob{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if locked, lockErr := s.isAccountLockedTx(ctx, tx, j.AccountID); lockErr != nil {
		return AccountJob{}, lockErr
	} else if locked {
		return AccountJob{}, ErrNativeAccountChanged
	}
	if j.OwnerEpoch > 0 {
		lease, e := s.accountLeaseTx(ctx, tx, j.AccountID)
		if e != nil {
			return AccountJob{}, e
		}
		if lease.OwnerEpoch != j.OwnerEpoch {
			return AccountJob{}, ErrAccountLeaseLost
		}
		if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
			return AccountJob{}, err
		}
	}
	rawKey := j.DedupeKey
	j.DedupeKey = scopedAccountJobDedupeKey(j.AccountID, j.JobType, rawKey)
	if rawKey != "" {
		// Legacy text keys cannot contain NUL or malformed UTF-8.
		if strings.IndexByte(rawKey, 0) >= 0 || !utf8.ValidString(rawKey) {
			rawKey = j.DedupeKey
		}
		existing, err := scanAccountJob(s.txQueryRowContext(ctx, tx, `SELECT `+accountJobColumns+` FROM account_jobs
			WHERE account_id=? AND job_type=? AND dedupe_key IN (?,?) AND status IN ('pending','running')
			ORDER BY created_at,id LIMIT 1`, j.AccountID, j.JobType, rawKey, j.DedupeKey))
		if err == nil {
			if err := tx.Commit(); err != nil {
				return AccountJob{}, err
			}
			return existing, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return AccountJob{}, err
		}
	}
	if j.ID == "" {
		j.ID, err = deviceFirstID()
		if err != nil {
			return AccountJob{}, err
		}
	}
	now := deviceFirstMillis(s.now())
	if j.NextRunAt.IsZero() {
		j.NextRunAt = deviceFirstTime(now)
	}
	result, err := s.txExecContext(ctx, tx, `INSERT INTO account_jobs (`+accountJobColumns+`) VALUES(?,?,?,'pending',?,?,?,?,'',NULL,0,?,?,'{}','','',?,?,?) ON CONFLICT DO NOTHING`,
		j.ID, j.AccountID, j.JobType, j.DedupeKey, j.Priority, j.EgressGroup, j.OwnerEpoch, j.MaxAttempts, j.PayloadJSON, deviceFirstMillis(j.NextRunAt), now, now)
	if err != nil {
		return AccountJob{}, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return AccountJob{}, err
	}
	if n == 0 {
		if j.DedupeKey == "" {
			return AccountJob{}, ErrDeviceFirstConflict
		}
		j, err = scanAccountJob(s.txQueryRowContext(ctx, tx, `SELECT `+accountJobColumns+` FROM account_jobs WHERE account_id=? AND job_type=? AND dedupe_key=? AND status IN ('pending','running')`, j.AccountID, j.JobType, j.DedupeKey))
		if errors.Is(err, ErrNotFound) {
			return AccountJob{}, ErrDeviceFirstConflict
		}
	} else {
		j, err = scanAccountJob(s.txQueryRowContext(ctx, tx, `SELECT `+accountJobColumns+` FROM account_jobs WHERE id=?`, j.ID))
	}
	if err != nil {
		return AccountJob{}, err
	}
	if err := tx.Commit(); err != nil {
		return AccountJob{}, err
	}
	s.notifyAccountJobs()
	return j, nil
}

func (s *Store) notifyAccountJobs() {
	accountJobSubscribers.Range(func(key, value any) bool {
		if value == s {
			select {
			case key.(chan struct{}) <- struct{}{}:
			default:
			}
		}
		return true
	})
}

func (s *Store) ClaimAccountJob(ctx context.Context, lease AccountRuntimeLease, lockOwner string, ttl time.Duration) (AccountJob, error) {
	if strings.TrimSpace(lockOwner) == "" || ttl < time.Millisecond {
		return AccountJob{}, ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return AccountJob{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return AccountJob{}, err
	}
	if locked, lockErr := s.isAccountLockedTx(ctx, tx, lease.AccountID); lockErr != nil {
		return AccountJob{}, lockErr
	} else if locked {
		return AccountJob{}, ErrNativeAccountChanged
	}
	now := s.now()
	nowMs := deviceFirstMillis(now)
	// Revive cooled-down device_registration jobs immediately when their cooldown elapses
	// (covering both terminal failures with attempts < max_attempts and exhausted retries).
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',attempts=0,locked_by='',locked_until=NULL,
		next_run_at=?,updated_at=? WHERE account_id=? AND job_type='device_registration'
		AND (dedupe_key LIKE 'runtime:%' OR dedupe_key LIKE 'runtime-restore:%')
		AND status='failed' AND next_run_at<=?`,
		nowMs, nowMs, lease.AccountID, nowMs); err != nil {
		return AccountJob{}, err
	}
	// A crashed periodic job receives a new retry budget after cooling down.
	// Strictly exclude failed jobs whose cooldown (next_run_at > now) has not expired.
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',attempts=0,locked_by='',locked_until=NULL,
		last_error_code='attempts_exhausted',next_run_at=?,updated_at=? WHERE account_id=?
		AND (dedupe_key LIKE 'runtime:%' OR dedupe_key LIKE 'runtime-restore:%')
		AND attempts>=max_attempts AND ((status='failed' AND next_run_at<=?) OR (status IN ('pending','running') AND COALESCE(locked_until,0)<=?))`,
		deviceFirstMillis(now.Add(15*time.Minute)), nowMs, lease.AccountID, nowMs, nowMs); err != nil {
		return AccountJob{}, err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='failed',locked_by='',locked_until=NULL,last_error_code='attempts_exhausted',updated_at=?
		WHERE account_id=? AND status='running' AND COALESCE(locked_until,0)<=? AND attempts>=max_attempts`, nowMs, lease.AccountID, nowMs); err != nil {
		return AccountJob{}, err
	}
	j, err := scanAccountJob(s.txQueryRowContext(ctx, tx, s.accountJobClaimQuery(), lease.AccountID, nowMs, timestamp(now), lease.OwnerEpoch, nowMs))
	if errors.Is(err, ErrNotFound) {
		if err := tx.Commit(); err != nil {
			return AccountJob{}, err
		}
		return AccountJob{}, ErrNotFound
	}
	if err != nil {
		return AccountJob{}, err
	}
	current, err := s.accountLeaseTx(ctx, tx, lease.AccountID)
	if err != nil {
		return AccountJob{}, err
	}
	until := now.Add(ttl)
	// Long-running upstream/crypto jobs keep their full independent claim TTL
	// rather than being truncated to the 60s account lease; loss of lease still
	// cancels execution via account ctx and persistence enforces owner_epoch fencing.
	switch j.JobType {
	case "aps_certificate_rotation", "device_registration", "native_session_renewal":
	default:
		if until.After(current.LeaseUntil) {
			until = current.LeaseUntil
		}
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='running',owner_epoch=?,locked_by=?,locked_until=?,attempts=attempts+1,updated_at=?
		WHERE id=? AND account_id=? AND attempts=? AND (status='pending' OR (status='running' AND COALESCE(locked_until,0)<=?))`, lease.OwnerEpoch, lockOwner, deviceFirstMillis(until), deviceFirstMillis(now), j.ID, lease.AccountID, j.Attempts, deviceFirstMillis(now))
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return AccountJob{}, err
	}
	j, err = scanAccountJob(s.txQueryRowContext(ctx, tx, `SELECT `+accountJobColumns+` FROM account_jobs WHERE id=?`, j.ID))
	if err != nil {
		return AccountJob{}, err
	}
	if err := tx.Commit(); err != nil {
		return AccountJob{}, err
	}
	return j, nil
}

func (s *Store) FinishAccountJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob, status, resultJSON string) error {
	switch status {
	case "completed", "failed", "cancelled":
	default:
		return ErrDeviceFirstInput
	}
	if resultJSON == "" {
		resultJSON = "{}"
	}
	if !json.Valid([]byte(resultJSON)) {
		return ErrDeviceFirstInput
	}
	return s.changeAccountJob(ctx, lease, j, status, resultJSON, time.Time{}, j.LastErrorCode, j.LastErrorMessage)
}

func (s *Store) RetryAccountJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob, nextRunAt time.Time, code, message string) error {
	if nextRunAt.IsZero() {
		return ErrDeviceFirstInput
	}
	if strings.HasPrefix(j.DedupeKey, "runtime:") || strings.HasPrefix(j.DedupeKey, "runtime-restore:") {
		return s.RescheduleRuntimeJob(ctx, lease, j, nextRunAt, code, message)
	}
	return s.changeAccountJob(ctx, lease, j, "pending", "{}", nextRunAt, code, message)
}

func (s *Store) changeAccountJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob, status, resultJSON string, nextRunAt time.Time, code, message string) error {
	if j.LockOwner == "" {
		j.LockOwner = j.LockedBy
	}
	if j.LockUntil.IsZero() {
		j.LockUntil = j.LockedUntil
	}
	if j.AccountID != lease.AccountID || j.OwnerEpoch != lease.OwnerEpoch || j.LockOwner == "" || j.ID == "" {
		return ErrAccountLeaseLost
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	wakePeriodicRestore := false
	if status == "pending" {
		if locked, lockErr := s.isAccountLockedTx(ctx, tx, lease.AccountID); lockErr != nil {
			return lockErr
		} else if locked {
			status = "cancelled"
			code = "APPLE_ACCOUNT_LOCKED"
		}
	} else if status == "cancelled" && code == "APPLE_ACCOUNT_LOCKED" && j.JobType == "session_restore" && strings.HasPrefix(j.DedupeKey, "runtime-restore:") {
		if locked, lockErr := s.isAccountLockedTx(ctx, tx, lease.AccountID); lockErr != nil {
			return lockErr
		} else if !locked {
			wakePeriodicRestore = true
		}
	}
	if status == "pending" && j.Attempts >= j.MaxAttempts {
		status = "failed"
	}
	if nextRunAt.IsZero() {
		nextRunAt = j.NextRunAt
	}
	now := deviceFirstMillis(s.now())
	result, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status=?,result_json=?,last_error_code=?,last_error_message=?,next_run_at=?,locked_by='',locked_until=NULL,updated_at=?
		WHERE id=? AND account_id=? AND status='running' AND owner_epoch=? AND locked_by=? AND attempts=? AND locked_until=? AND locked_until>?`,
		status, resultJSON, code, message, deviceFirstMillis(nextRunAt), now, j.ID, lease.AccountID, lease.OwnerEpoch, j.LockOwner, j.Attempts, deviceFirstMillis(j.LockUntil), now)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	if wakePeriodicRestore {
		periodicKey := "runtime:" + strconv.FormatInt(lease.AccountID, 10) + ":session_restore"
		if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=?,updated_at=?
			WHERE account_id=? AND job_type='session_restore' AND dedupe_key=? AND status='pending' AND next_run_at>?
			AND EXISTS (SELECT 1 FROM accounts WHERE id=? AND enabled=TRUE)`,
			now, now, lease.AccountID, periodicKey, now, lease.AccountID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if wakePeriodicRestore {
		s.notifyAccountJobs()
	}
	return nil
}

func (s *Store) ClaimAccountJobs(ctx context.Context, ownerID string, limit int, ttl time.Duration) ([]AccountJob, error) {
	if strings.TrimSpace(ownerID) == "" || ttl < time.Millisecond {
		return nil, ErrDeviceFirstInput
	}
	if limit <= 0 {
		return []AccountJob{}, nil
	}
	if limit > 100 {
		limit = 100
	}
	now := deviceFirstMillis(s.now())
	rows, err := s.queryContext(ctx, `SELECT l.account_id,l.owner_id,l.owner_epoch,l.lease_until,l.draining,l.closed_ack_at,l.created_at,l.updated_at
		FROM account_runtime_leases l JOIN accounts a ON a.id=l.account_id AND a.enabled=TRUE
		WHERE l.owner_id=? AND l.lease_until>? AND l.draining=FALSE AND l.closed_ack_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM account_risk_states rs WHERE rs.account_id=l.account_id AND rs.state='frozen_locked')
		AND EXISTS (SELECT 1 FROM account_jobs j WHERE j.account_id=l.account_id
		AND j.owner_epoch IN (0,l.owner_epoch) AND j.next_run_at<=? AND j.attempts<j.max_attempts
		AND (j.status='pending' OR (j.status='running' AND COALESCE(j.locked_until,0)<=?)))
		ORDER BY l.account_id LIMIT ?`, ownerID, now, now, now, limit)
	if err != nil {
		return nil, err
	}
	leases := []AccountRuntimeLease{}
	for rows.Next() {
		lease, e := scanAccountLease(rows)
		if e != nil {
			_ = rows.Close()
			return nil, e
		}
		leases = append(leases, lease)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	jobs := []AccountJob{}
	for _, lease := range leases {
		job, e := s.ClaimAccountJob(ctx, lease, ownerID, ttl)
		if errors.Is(e, ErrNotFound) || errors.Is(e, ErrAccountLeaseLost) || errors.Is(e, ErrNativeAccountChanged) {
			continue
		}
		if e != nil {
			return jobs, e
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (s *Store) rescheduleRecurringAccountJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob) error {
	return s.RescheduleRuntimeJob(ctx, lease, j, j.NextRunAt, j.LastErrorCode, j.LastErrorMessage)
}

// RuntimeJobNativeRenewalCooldownResult marks a pending native_session_renewal
// job that was rescheduled into cooldown after an unchanged near-expiry token,
// preventing concurrent plan re-seeds from advancing it back to immediate run.
const RuntimeJobNativeRenewalCooldownResult = `{"cooldown":"near_expiry_unchanged"}`

// RescheduleRuntimeJob retains a recurring job and resets its retry budget after success.
func (s *Store) RescheduleRuntimeJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob, next time.Time, code, message string) error {
	resultJSON := "{}"
	if code == "" && j.JobType == "native_session_renewal" && j.ResultJSON == RuntimeJobNativeRenewalCooldownResult {
		resultJSON = RuntimeJobNativeRenewalCooldownResult
	}
	return s.rescheduleRuntimeJob(ctx, lease, j, next, code, message, resultJSON, false)
}

func (s *Store) rescheduleRuntimeJob(ctx context.Context, lease AccountRuntimeLease, j AccountJob, next time.Time, code, message, resultJSON string, skipped bool) error {
	if j.LockOwner == "" {
		j.LockOwner = j.LockedBy
	}
	if j.LockUntil.IsZero() {
		j.LockUntil = j.LockedUntil
	}
	if j.AccountID != lease.AccountID || j.OwnerEpoch != lease.OwnerEpoch || j.LockOwner == "" || j.ID == "" {
		return ErrAccountLeaseLost
	}
	if next.IsZero() {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, j.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	nowTime := s.now()
	now := deviceFirstMillis(nowTime)
	if locked, lockErr := s.isAccountLockedTx(ctx, tx, j.AccountID); lockErr != nil {
		return lockErr
	} else if locked {
		result, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='cancelled',last_error_code='APPLE_ACCOUNT_LOCKED',last_error_message=?,
			result_json='{}',locked_by='',locked_until=NULL,updated_at=?
			WHERE id=? AND account_id=? AND status='running' AND owner_epoch=? AND locked_by=? AND attempts=? AND locked_until=? AND locked_until>?`,
			message, now, j.ID, j.AccountID, j.OwnerEpoch, j.LockOwner, j.Attempts, deviceFirstMillis(j.LockUntil), now)
		if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
			return err
		}
		return tx.Commit()
	}
	if !skipped && code != "" && j.Attempts >= j.MaxAttempts && next.Before(nowTime.Add(15*time.Minute)) {
		next = nowTime.Add(15 * time.Minute)
	}
	result, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',next_run_at=?,last_error_code=?,last_error_message=?,
		attempts=CASE WHEN ? AND attempts>0 THEN attempts-1 WHEN ?='' OR attempts>=max_attempts THEN 0 ELSE attempts END,result_json=?,locked_by='',locked_until=NULL,updated_at=?
		WHERE id=? AND account_id=? AND status='running' AND owner_epoch=? AND locked_by=? AND attempts=? AND locked_until=? AND locked_until>?`,
		deviceFirstMillis(next), code, message, skipped, code, resultJSON, now, j.ID, j.AccountID, j.OwnerEpoch, j.LockOwner, j.Attempts, deviceFirstMillis(j.LockUntil), now)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	return tx.Commit()
}

// FailRuntimeJobCooldown persists a failed runtime job with an explicit cooldown
// next_run_at under lease fencing, preventing immediate resurrection.
func (s *Store) FailRuntimeJobCooldown(ctx context.Context, lease AccountRuntimeLease, job AccountJob, nextRunAt time.Time, errCode, errMsg string) error {
	if job.LockOwner == "" {
		job.LockOwner = job.LockedBy
	}
	if job.LockUntil.IsZero() {
		job.LockUntil = job.LockedUntil
	}
	if job.AccountID != lease.AccountID || job.OwnerEpoch != lease.OwnerEpoch || job.ID == "" {
		return ErrAccountLeaseLost
	}
	if nextRunAt.IsZero() {
		return ErrDeviceFirstInput
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return err
	}
	now := deviceFirstMillis(s.now())
	locked, lockErr := s.isAccountLockedTx(ctx, tx, lease.AccountID)
	if lockErr != nil {
		return lockErr
	}
	query := `UPDATE account_jobs SET status='failed',locked_by='',locked_until=NULL,next_run_at=?,last_error_code=?,last_error_message=?,updated_at=?
		WHERE id=? AND account_id=? AND owner_epoch=? AND status='running'`
	args := []any{deviceFirstMillis(nextRunAt), errCode, errMsg, now, job.ID, lease.AccountID, lease.OwnerEpoch}
	if locked {
		query = `UPDATE account_jobs SET status='cancelled',locked_by='',locked_until=NULL,result_json='{}',last_error_code='APPLE_ACCOUNT_LOCKED',last_error_message=?,updated_at=?
			WHERE id=? AND account_id=? AND owner_epoch=? AND status='running'`
		args = []any{errMsg, now, job.ID, lease.AccountID, lease.OwnerEpoch}
	}
	if job.LockOwner != "" {
		query += ` AND locked_by=?`
		args = append(args, job.LockOwner)
	}
	if !job.LockUntil.IsZero() {
		query += ` AND locked_until=?`
		args = append(args, deviceFirstMillis(job.LockUntil))
	}
	if job.Attempts > 0 {
		query += ` AND attempts=?`
		args = append(args, job.Attempts)
	}
	result, err := s.txExecContext(ctx, tx, query, args...)
	if err := deviceFirstAffected(result, err, ErrNotFound); err != nil {
		return err
	}
	return tx.Commit()
}
