package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	PoolAliasRetirementObservationInterval = 5 * time.Minute
	PoolAliasRetirementExecutorStaleAfter  = 2*time.Hour + 5*time.Minute
	PoolAliasRetirementCandidateLimit      = 50
	PoolAliasRetirementCandidateTimeout    = 2500 * time.Millisecond
	PoolAliasRetirementPassTimeout         = 30 * time.Second
)

type PoolAliasRetirementRecoveryResult struct {
	Candidates int `json:"candidates"`
	Recovered  int `json:"recovered"`
	Skipped    int `json:"skipped"`
}

// ListPoolAliasRetirementObservations bounds each background pass and spaces
// repeated directory reads. A fresh executor belongs to its current process.
func (s *Store) ListPoolAliasRetirementObservations(ctx context.Context, limit int) ([]PoolAliasRetirementJob, error) {
	if limit < 1 || limit > PoolAliasRetirementCandidateLimit {
		return nil, ErrPoolInput
	}
	ctx, cancel := context.WithTimeout(ctx, PoolAliasRetirementPassTimeout)
	defer cancel()
	now := s.now()
	// Observe a disabled owner once to persist the reason. Freeze only while
	// every unresolved item still has that reason and its owner is disabled.
	rows, err := s.queryContext(ctx, `SELECT j.operation_id,j.client_id FROM pool_alias_retirement_jobs j
		JOIN pool_clients c ON c.id=j.client_id WHERE c.enabled=TRUE
		AND (j.status='interrupted' OR (j.status='review' AND j.updated_at<=?)
		OR (j.status IN ('queued','running') AND j.updated_at<=?))
		AND EXISTS(SELECT 1 FROM pool_alias_retirement_job_items i
			LEFT JOIN accounts a ON a.id=i.account_id
			WHERE i.operation_id=j.operation_id AND i.state IN ('retiring','review','used')
			AND (COALESCE(i.result_code,'')<>'ACCOUNT_DISABLED' OR a.enabled IS NOT FALSE))
		ORDER BY j.updated_at,j.operation_id LIMIT ?`, timestamp(now.Add(-PoolAliasRetirementObservationInterval)), timestamp(now.Add(-PoolAliasRetirementExecutorStaleAfter)), limit)
	if err != nil {
		return nil, err
	}
	type candidate struct{ operationID, clientID string }
	var candidates []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.operationID, &item.clientID); err != nil {
			rows.Close()
			return nil, err
		}
		candidates = append(candidates, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	jobs := make([]PoolAliasRetirementJob, 0, len(candidates))
	for _, item := range candidates {
		itemCtx, cancel := context.WithTimeout(ctx, PoolAliasRetirementCandidateTimeout)
		job, err := s.GetPoolAliasRetirementJob(itemCtx, item.operationID, item.clientID)
		cancel()
		if err != nil {
			if ctx.Err() == nil && (errors.Is(err, ErrNotFound) || errors.Is(err, context.DeadlineExceeded)) {
				continue
			}
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

// Use the original owner, even if the local alias has since been removed.
func (s *Store) PoolAliasRetirementDisabledOwners(ctx context.Context, job PoolAliasRetirementJob) (map[int64]bool, error) {
	rows, err := s.queryContext(ctx, `SELECT DISTINCT i.account_id
		FROM pool_alias_retirement_jobs j JOIN pool_alias_retirement_job_items i ON i.operation_id=j.operation_id
		JOIN accounts a ON a.id=i.account_id
		WHERE j.operation_id=? AND j.client_id=? AND i.state IN ('retiring','review','used') AND a.enabled=FALSE`,
		job.OperationID, job.ClientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	disabled := make(map[int64]bool)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		disabled[id] = true
	}
	return disabled, rows.Err()
}

// InterruptStalePoolAliasRetirementJobs leaves another process's fresh work
// running. Old work remains closed until a complete directory read finishes.
func (s *Store) InterruptStalePoolAliasRetirementJobs(ctx context.Context) error {
	_, err := s.InterruptStalePoolAliasRetirementJobsResult(ctx)
	return err
}

// Read candidates before taking the shared writer lock. Each transaction
// rechecks the original timestamp so a heartbeat wins over an old snapshot.
func (s *Store) InterruptStalePoolAliasRetirementJobsResult(parent context.Context) (PoolAliasRetirementRecoveryResult, error) {
	ctx, cancel := context.WithTimeout(parent, PoolAliasRetirementPassTimeout)
	defer cancel()
	result := PoolAliasRetirementRecoveryResult{}
	cutoff := timestamp(s.now().Add(-PoolAliasRetirementExecutorStaleAfter))
	rows, err := s.queryContext(ctx, `SELECT operation_id,updated_at FROM pool_alias_retirement_jobs
		WHERE status IN ('queued','running') AND updated_at<=? ORDER BY updated_at,operation_id LIMIT ?`, cutoff, PoolAliasRetirementCandidateLimit)
	if err != nil {
		return result, err
	}
	type candidate struct {
		operationID string
		updatedAt   int64
	}
	var candidates []candidate
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.operationID, &item.updatedAt); err != nil {
			rows.Close()
			return result, err
		}
		candidates = append(candidates, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	result.Candidates = len(candidates)
	for index, item := range candidates {
		if ctx.Err() != nil {
			result.Skipped += len(candidates) - index
			return result, ctx.Err()
		}
		itemCtx, stop := context.WithTimeout(ctx, PoolAliasRetirementCandidateTimeout)
		changed, err := s.interruptPoolAliasRetirementCandidate(itemCtx, item.operationID, item.updatedAt, cutoff)
		stop()
		if err != nil {
			result.Skipped++
			if ctx.Err() != nil {
				result.Skipped += len(candidates) - index - 1
				return result, ctx.Err()
			}
			// Busy writers are retried in a later pass, without blocking startup.
			if errors.Is(err, context.DeadlineExceeded) || isPoolRetirementBusy(err) {
				continue
			}
			return result, err
		}
		if changed {
			result.Recovered++
		} else {
			result.Skipped++
		}
	}
	if result.Recovered > 0 {
		s.PublishOperationalEvent("audit", "warn", 0, s.now())
	}
	return result, nil
}

func isPoolRetirementBusy(err error) bool {
	var state interface{ SQLState() string }
	if errors.As(err, &state) && (state.SQLState() == "55P03" || state.SQLState() == "57014") {
		return true
	}
	var code interface{ Code() int }
	return errors.As(err, &code) && (code.Code()&255 == 5 || code.Code()&255 == 6)
}

func (s *Store) interruptPoolAliasRetirementCandidate(ctx context.Context, operationID string, updatedAt, cutoff int64) (bool, error) {
	tx, err := s.poolTx(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var current int64
	err = s.txQueryRowContext(ctx, tx, `SELECT updated_at FROM pool_alias_retirement_jobs
		WHERE operation_id=? AND status IN ('queued','running') AND updated_at=? AND updated_at<=?`, operationID, updatedAt, cutoff).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	now := timestamp(s.now())
	if _, err := s.txExecContext(ctx, tx, `UPDATE pool_alias_retirement_job_items
		SET state='review',result_code='JOB_INTERRUPTED',result_message='原删除执行已超时，等待 Apple 目录确认',updated_at=?
		WHERE operation_id=? AND state='retiring'`, now, operationID); err != nil {
		return false, err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE pool_alias_retirement_jobs SET status='interrupted',updated_at=?
		WHERE operation_id=? AND status IN ('queued','running') AND updated_at=?`, now, operationID, current); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
