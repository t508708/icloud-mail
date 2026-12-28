package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RuntimeJobNativeRenewalSpreadResult marks a pending native_session_renewal job
// whose schedule has been deterministically spread to avoid thundering herds.
const RuntimeJobNativeRenewalSpreadResult = `{"spread":true}`

const nativeRenewalAdvanceHorizon = 45 * time.Minute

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
	if locked, lockErr := s.isAccountLockedTx(ctx, tx, lease.AccountID); lockErr != nil {
		return nil, lockErr
	} else if locked {
		return nil, ErrNativeAccountChanged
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
	// Lock the selected row to serialize against concurrent SpreadClusteredRuntimeJobs updates.
	query += ` ORDER BY CASE WHEN dedupe_key=? THEN 0 ELSE 1 END,CASE WHEN status IN ('pending','running') THEN 0 ELSE 1 END,created_at,id LIMIT 1 FOR UPDATE`
	args = append(args, job.DedupeKey)
	existing, err := scanAccountJob(s.txQueryRowContext(ctx, tx, query, args...))
	nowTime := s.now()
	now := deviceFirstMillis(nowTime)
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
		canAdvancePendingNativeRenewal := job.JobType == "native_session_renewal" &&
			existing.Attempts == 0 &&
			existing.LastErrorCode == "" &&
			(existing.ResultJSON == "{}" || existing.ResultJSON == RuntimeJobNativeRenewalSpreadResult) &&
			!job.NextRunAt.IsZero() &&
			job.NextRunAt.Before(nowTime.Add(nativeRenewalAdvanceHorizon)) &&
			deviceFirstMillis(job.NextRunAt) < deviceFirstMillis(existing.NextRunAt)
		deviceRegInCooldown := existing.JobType == "device_registration" &&
			(existing.Status == "failed" || (existing.Status == "cancelled" && existing.LastErrorCode != "" && existing.LastErrorCode != "runtime_handover" && existing.LastErrorCode != "APPLE_ACCOUNT_LOCKED")) &&
			existing.NextRunAt.After(nowTime)
		bootstrapSupersededByDuePeriodic := false
		if job.JobType == "session_restore" && job.DedupeKey == bootstrap &&
			existing.Status == "cancelled" && existing.LastErrorCode == "APPLE_ACCOUNT_LOCKED" {
			periodicKey := fmt.Sprintf("runtime:%d:session_restore", job.AccountID)
			var due int
			dueErr := s.txQueryRowContext(ctx, tx, `SELECT 1 FROM account_jobs
				WHERE account_id=? AND job_type='session_restore' AND dedupe_key=? AND owner_epoch=?
				  AND (status='running' OR (status='pending' AND next_run_at<=?)) LIMIT 1`,
				job.AccountID, periodicKey, lease.OwnerEpoch, now).Scan(&due)
			if dueErr == nil {
				bootstrapSupersededByDuePeriodic = true
			} else if !errors.Is(dueErr, sql.ErrNoRows) {
				return AccountJob{}, dueErr
			}
		}
		if deviceRegInCooldown {
			if existing.OwnerEpoch != lease.OwnerEpoch || existing.EgressGroup != job.EgressGroup || existing.Priority != job.Priority {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET owner_epoch=?,egress_group=?,priority=?,updated_at=? WHERE id=? AND account_id=?`,
					lease.OwnerEpoch, job.EgressGroup, job.Priority, now, existing.ID, job.AccountID)
			}
		} else if bootstrapSupersededByDuePeriodic {
			return existing, nil
		} else if existing.Status == "pending" && existing.DedupeKey == job.DedupeKey &&
			!strings.HasPrefix(job.DedupeKey, "runtime-restore:") && existing.NextRunAt.After(nowTime) {
			nextRunAt := existing.NextRunAt
			resetSpread := false
			if canAdvancePendingNativeRenewal {
				nextRunAt = job.NextRunAt
				resetSpread = existing.ResultJSON == RuntimeJobNativeRenewalSpreadResult
			}
			metaChanged := existing.OwnerEpoch != lease.OwnerEpoch ||
				existing.Priority != job.Priority ||
				existing.EgressGroup != job.EgressGroup ||
				existing.MaxAttempts != job.MaxAttempts ||
				existing.LockedBy != "" ||
				!existing.LockedUntil.IsZero()
			if metaChanged {
				if resetSpread {
					_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET priority=?,egress_group=?,owner_epoch=?,max_attempts=?,locked_by='',locked_until=NULL,result_json='{}',next_run_at=?,updated_at=? WHERE id=? AND account_id=?`,
						job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, deviceFirstMillis(nextRunAt), now, existing.ID, job.AccountID)
				} else {
					_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET priority=?,egress_group=?,owner_epoch=?,max_attempts=?,locked_by='',locked_until=NULL,next_run_at=?,updated_at=? WHERE id=? AND account_id=?`,
						job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, deviceFirstMillis(nextRunAt), now, existing.ID, job.AccountID)
				}
			} else if deviceFirstMillis(nextRunAt) != deviceFirstMillis(existing.NextRunAt) {
				nextRunAtMs := deviceFirstMillis(nextRunAt)
				if resetSpread {
					_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),result_json='{}',updated_at=?
						WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json=? AND next_run_at>?`,
						nextRunAtMs, now, existing.ID, job.AccountID, lease.OwnerEpoch, RuntimeJobNativeRenewalSpreadResult, nextRunAtMs)
				} else {
					_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),updated_at=?
						WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at>?`,
						nextRunAtMs, now, existing.ID, job.AccountID, lease.OwnerEpoch, nextRunAtMs)
				}
			}
		} else if existing.OwnerEpoch != lease.OwnerEpoch || existing.DedupeKey != job.DedupeKey || existing.Status != "pending" && existing.Status != "running" {
			nextRunAt := job.NextRunAt
			resultJSON := "{}"
			if job.JobType == "native_session_renewal" &&
				(existing.ResultJSON == RuntimeJobNativeRenewalCooldownResult || existing.ResultJSON == RuntimeJobNativeRenewalSpreadResult) &&
				existing.NextRunAt.After(nowTime) &&
				existing.NextRunAt.After(nextRunAt) &&
				!(existing.ResultJSON == RuntimeJobNativeRenewalSpreadResult && job.NextRunAt.Before(nowTime.Add(nativeRenewalAdvanceHorizon))) {
				nextRunAt = existing.NextRunAt
				resultJSON = existing.ResultJSON
			}
			_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET status='pending',dedupe_key=?,priority=?,egress_group=?,owner_epoch=?,locked_by='',locked_until=NULL,
				attempts=0,max_attempts=?,payload_json='{}',result_json=?,last_error_code='',last_error_message='',next_run_at=?,updated_at=? WHERE id=? AND account_id=?`,
				job.DedupeKey, job.Priority, job.EgressGroup, lease.OwnerEpoch, job.MaxAttempts, resultJSON, deviceFirstMillis(nextRunAt), now, existing.ID, job.AccountID)
		} else if existing.Status == "pending" && canAdvancePendingNativeRenewal {
			nextRunAt := deviceFirstMillis(job.NextRunAt)
			if existing.ResultJSON == RuntimeJobNativeRenewalSpreadResult {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),result_json='{}',updated_at=?
					WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json=? AND next_run_at>?`,
					nextRunAt, now, existing.ID, job.AccountID, lease.OwnerEpoch, RuntimeJobNativeRenewalSpreadResult, nextRunAt)
			} else {
				_, err = s.txExecContext(ctx, tx, `UPDATE account_jobs SET next_run_at=LEAST(next_run_at,?),updated_at=?
					WHERE id=? AND account_id=? AND owner_epoch=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at>?`,
					nextRunAt, now, existing.ID, job.AccountID, lease.OwnerEpoch, nextRunAt)
			}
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

func spreadDeterministicRank(accountID int64) uint64 {
	x := uint64(accountID) + 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// SpreadClusteredRuntimeJobs detects thundering-herd clusters among normal
// periodic pending jobs and deterministically spreads their next_run_at values.
func (s *Store) SpreadClusteredRuntimeJobs(ctx context.Context, jobType string, window time.Duration, threshold int, minSpacing time.Duration) (int, error) {
	jobType = strings.TrimSpace(jobType)
	if jobType == "" || window <= 0 || threshold < 2 {
		return 0, nil
	}
	if minSpacing <= 0 {
		minSpacing = time.Minute
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	nowTime := s.now()
	cutoffMs := deviceFirstMillis(nowTime.Add(30 * time.Minute))
	rows, err := s.txQueryContext(ctx, tx, `SELECT id, account_id, next_run_at
		FROM account_jobs
		WHERE status='pending'
		  AND job_type=?
		  AND attempts=0
		  AND last_error_code=''
		  AND result_json='{}'
		  AND next_run_at>?
		ORDER BY next_run_at ASC, account_id ASC`, jobType, cutoffMs)
	if err != nil {
		return 0, err
	}
	type spreadCandidate struct {
		id        string
		accountID int64
		nextRunAt time.Time
	}
	var candidates []spreadCandidate
	for rows.Next() {
		var (
			id        string
			accountID int64
			nextRunMs int64
		)
		if err := rows.Scan(&id, &accountID, &nextRunMs); err != nil {
			_ = rows.Close()
			return 0, err
		}
		candidates = append(candidates, spreadCandidate{
			id:        id,
			accountID: accountID,
			nextRunAt: deviceFirstTime(nextRunMs),
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if len(candidates) < threshold {
		return 0, nil
	}

	type clusterSpan struct {
		start int
		end   int
	}
	var spans []clusterSpan
	for left, right := 0, 0; right < len(candidates); right++ {
		for left < right && candidates[right].nextRunAt.Sub(candidates[left].nextRunAt) > window {
			left++
		}
		if right-left+1 >= threshold {
			if len(spans) > 0 && left <= spans[len(spans)-1].end {
				if right > spans[len(spans)-1].end {
					spans[len(spans)-1].end = right
				}
			} else {
				spans = append(spans, clusterSpan{start: left, end: right})
			}
		}
	}
	if len(spans) == 0 {
		return 0, nil
	}

	nowMs := deviceFirstMillis(nowTime)
	updated := 0
	for _, span := range spans {
		seg := append([]spreadCandidate(nil), candidates[span.start:span.end+1]...)
		segEarliest := candidates[span.start].nextRunAt

		slices.SortFunc(seg, func(a, b spreadCandidate) int {
			if c := cmp.Compare(spreadDeterministicRank(a.accountID), spreadDeterministicRank(b.accountID)); c != 0 {
				return c
			}
			if c := cmp.Compare(a.accountID, b.accountID); c != 0 {
				return c
			}
			return cmp.Compare(a.id, b.id)
		})

		// 仅向前打散，严格以 segEarliest（聚簇内最早原排期）为上界，
		// 确保任何任务的最终排期均不晚于其原定安全续期时刻（绝不推迟至 JWT 过期之后）。
		floor := nowTime.Add(10 * time.Minute)
		if segEarliest.Before(floor) {
			floor = nowTime.Add(2 * time.Minute)
		}
		if segEarliest.Before(floor) {
			floor = nowTime
		}
		availLead := segEarliest.Sub(floor)
		if availLead <= 0 {
			continue
		}
		desiredSpan := min(availLead, 5*time.Hour)
		var spacing time.Duration
		if len(seg) > 1 {
			maxSpacing := desiredSpan / time.Duration(len(seg)-1)
			spacing = min(minSpacing, maxSpacing)
		}
		actualSpan := spacing * time.Duration(len(seg)-1)
		base := segEarliest.Add(-actualSpan)

		for idx, target := range seg {
			scheduledAt := base.Add(time.Duration(idx) * spacing)
			res, err := s.txExecContext(ctx, tx, `UPDATE account_jobs
				SET next_run_at=?, result_json=?, updated_at=?
				WHERE id=? AND account_id=? AND status='pending' AND attempts=0 AND last_error_code='' AND result_json='{}' AND next_run_at=?`,
				deviceFirstMillis(scheduledAt), RuntimeJobNativeRenewalSpreadResult, nowMs, target.id, target.accountID, deviceFirstMillis(target.nextRunAt))
			if err != nil {
				return 0, err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return 0, err
			}
			updated += int(n)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return updated, nil
}
