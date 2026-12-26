package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// SeedRuntimeJob keeps one scheduled row through owner changes and restarts.
func (s *Store) SeedRuntimeJob(ctx context.Context, lease AccountRuntimeLease, job AccountJob) (AccountJob, error) {
	jobs, err := s.SeedRuntimeJobs(ctx, lease, []AccountJob{job})
	if err != nil {
		return AccountJob{}, err
	}
	return jobs[0], nil
}

// SeedRuntimeJobs publishes an account plan in one transaction.
func (s *Store) SeedRuntimeJobs(ctx context.Context, lease AccountRuntimeLease, jobs []AccountJob) ([]AccountJob, error) {
	for _, job := range jobs {
		if err := validateRuntimeSeed(lease, job); err != nil {
			return nil, err
		}
	}
	if len(jobs) == 0 {
		return []AccountJob{}, nil
	}
	tx, err := s.beginDeviceFirstTx(ctx, lease.AccountID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := s.fenceAccountLeaseTx(ctx, tx, lease); err != nil {
		return nil, err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='cancelled',last_error_code='',last_error_message='',result_json='{}',updated_at=?
		WHERE account_id=? AND status='pending' AND job_type IN ('commerce_maintenance','plus_snapshot')`, deviceFirstMillis(s.now()), lease.AccountID); err != nil {
		return nil, err
	}
	result := make([]AccountJob, 0, len(jobs))
	for _, job := range jobs {
		saved, err := s.seedRuntimeJobTx(ctx, tx, lease, job)
		if err != nil {
			return nil, err
		}
		result = append(result, saved)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func validateRuntimeSeed(lease AccountRuntimeLease, job AccountJob) error {
	if job.AccountID != lease.AccountID || job.OwnerEpoch != lease.OwnerEpoch {
		return ErrAccountLeaseLost
	}
	switch job.JobType {
	case "aps_heartbeat", "device_registration", "session_restore", "business_snapshot", "aps_certificate_rotation", "native_session_renewal":
	default:
		return ErrDeviceFirstInput
	}
	bootstrap := fmt.Sprintf("runtime-restore:%d", job.AccountID)
	periodic := fmt.Sprintf("runtime:%d:%s", job.AccountID, job.JobType)
	if job.DedupeKey != periodic && !(job.JobType == "session_restore" && job.DedupeKey == bootstrap) {
		return ErrDeviceFirstInput
	}
	if job.MaxAttempts <= 0 || job.NextRunAt.IsZero() {
		return ErrDeviceFirstInput
	}
	return nil
}

func (s *Store) seedRuntimeJobTx(ctx context.Context, tx *sql.Tx, lease AccountRuntimeLease, job AccountJob) (AccountJob, error) {
	bootstrap := fmt.Sprintf("runtime-restore:%d", job.AccountID)
	query := `SELECT ` + accountJobColumns + ` FROM account_jobs WHERE account_id=? AND job_type=? AND dedupe_key=?`
	args := []any{job.AccountID, job.JobType, job.DedupeKey}
	if job.DedupeKey == bootstrap {
		query = `SELECT ` + accountJobColumns + ` FROM account_jobs WHERE account_id=? AND job_type=? AND (dedupe_key=? OR dedupe_key LIKE ?)`
		args = append(args, bootstrap+":%")
	}
	// Prefer an active row when adopting a database from the older scheduler.
	query += ` ORDER BY CASE WHEN dedupe_key=? THEN 0 ELSE 1 END,CASE WHEN status IN ('pending','running') THEN 0 ELSE 1 END,created_at,id LIMIT 1`
	args = append(args, job.DedupeKey)
	existing, err := scanAccountJob(s.txQueryRowContext(ctx, tx, query, args...))
	now := deviceFirstMillis(s.now())
	if err == nil && job.DedupeKey == bootstrap {
		_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='cancelled',locked_by='',locked_until=NULL,last_error_code='runtime_handover',updated_at=?
			WHERE account_id=? AND job_type='session_restore' AND id<>? AND (dedupe_key=? OR dedupe_key LIKE ?) AND status IN ('pending','running')`,
			now, job.AccountID, existing.ID, bootstrap, bootstrap+":%")
	}
	if errors.Is(err, ErrNotFound) {
		job.ID, err = deviceFirstID()
		if err != nil {
			return AccountJob{}, err
		}
		_, err = s.txExecContext(ctx, tx, `INSERT INTO account_jobs (`+accountJobColumns+`) VALUES(?,?,?,'pending',?,?,?,?,'',NULL,0,?,'{}','{}','','',?,?,?)`,
			job.ID, job.AccountID, job.JobType, job.DedupeKey, job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, deviceFirstMillis(job.NextRunAt), now, now)
	} else if err == nil {
		job.ID = existing.ID
		if existing.Status == "pending" && existing.DedupeKey == job.DedupeKey &&
			!strings.HasPrefix(job.DedupeKey, "runtime-restore:") && existing.NextRunAt.After(s.now()) {
			nextRunAt := existing.NextRunAt
			if job.JobType == "native_session_renewal" &&
				existing.Attempts == 0 &&
				existing.LastErrorCode == "" &&
				existing.ResultJSON == "{}" &&
				!job.NextRunAt.IsZero() &&
				deviceFirstMillis(job.NextRunAt) < deviceFirstMillis(existing.NextRunAt) {
				nextRunAt = job.NextRunAt
			}
			metaChanged := existing.OwnerEpoch != lease.OwnerEpoch ||
				existing.Priority != job.Priority ||
				existing.EgressGroup != job.EgressGroup ||
				existing.MaxAttempts != job.MaxAttempts ||
				existing.LockedBy != "" ||
				!existing.LockedUntil.IsZero()
			if metaChanged {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET priority=?,egress_group=?,owner_epoch=?,max_attempts=?,locked_by='',locked_until=NULL,next_run_at=?,updated_at=? WHERE id=? AND account_id=?`,
					job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, deviceFirstMillis(nextRunAt), now, existing.ID, job.AccountID)
			} else if deviceFirstMillis(nextRunAt) != deviceFirstMillis(existing.NextRunAt) {
				nextRunAtMs := deviceFirstMillis(nextRunAt)
				_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),updated_at=?
					WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at>?`,
					nextRunAtMs, now, existing.ID, job.AccountID, lease.OwnerEpoch, nextRunAtMs)
			}
		} else if existing.OwnerEpoch != lease.OwnerEpoch || existing.DedupeKey != job.DedupeKey || existing.Status != "pending" && existing.Status != "running" {
			nextRunAt := job.NextRunAt
			resultJSON := "{}"
			if job.JobType == "native_session_renewal" &&
				existing.ResultJSON == RuntimeJobNativeRenewalCooldownResult &&
				existing.NextRunAt.After(s.now()) &&
				existing.NextRunAt.After(nextRunAt) {
				nextRunAt = existing.NextRunAt
				resultJSON = RuntimeJobNativeRenewalCooldownResult
			}
			_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',dedupe_key=?,priority=?,egress_group=?,owner_epoch=?,locked_by='',locked_until=NULL,
				attempts=0,max_attempts=?,payload_json='{}',result_json=?,last_error_code='',last_error_message='',next_run_at=?,updated_at=? WHERE id=? AND account_id=?`,
				job.DedupeKey, job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, resultJSON, deviceFirstMillis(nextRunAt), now, existing.ID, job.AccountID)
		} else if job.JobType == "native_session_renewal" &&
			existing.Status == "pending" &&
			existing.Attempts == 0 &&
			existing.LastErrorCode == "" &&
			existing.ResultJSON == "{}" &&
			!job.NextRunAt.IsZero() &&
			deviceFirstMillis(job.NextRunAt) < deviceFirstMillis(existing.NextRunAt) {
			nextRunAt := deviceFirstMillis(job.NextRunAt)
			_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),updated_at=?
				WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at>?`,
				nextRunAt, now, existing.ID, job.AccountID, lease.OwnerEpoch, nextRunAt)
		}
	}
	if err != nil {
		return AccountJob{}, err
	}
	job, err = scanAccountJob(s.txQueryRowContext(ctx, tx, `SELECT `+accountJobColumns+` FROM account_jobs WHERE id=?`, job.ID))
	if err != nil {
		return AccountJob{}, err
	}
	return job, nil
}
