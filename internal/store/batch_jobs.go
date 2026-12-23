package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var ErrBatchIdempotencyConflict = errors.New("batch idempotency conflict")
var ErrBatchJobState = errors.New("invalid batch job state")
var ErrPoolAliasLeased = errors.New("pool alias has an active lease")

const batchItemLease = 15 * time.Minute

type BatchJob struct {
	ID                 int64      `json:"id"`
	Kind               string     `json:"kind"`
	Status             string     `json:"status"`
	CanControl         bool       `json:"can_control"`
	CreatedByAdminID   int64      `json:"created_by_admin_id"`
	CreatedByUsername  string     `json:"created_by_username"`
	IdempotencyKey     string     `json:"idempotency_key"`
	PayloadFingerprint string     `json:"-"`
	OptionsJSON        string     `json:"-"`
	ShardSize          int        `json:"shard_size"`
	ShardCursor        int        `json:"shard_cursor"`
	TotalItems         int        `json:"total_items"`
	CompletedItems     int        `json:"completed_items"`
	SucceededItems     int        `json:"succeeded_items"`
	FailedItems        int        `json:"failed_items"`
	DeadLetterItems    int        `json:"dead_letter_items"`
	SkippedItems       int        `json:"skipped_items"`
	ProgressPct        float64    `json:"progress_pct"`
	MaxAttempts        int        `json:"max_attempts"`
	LastError          string     `json:"last_error"`
	CreatedAt          time.Time  `json:"created_at"`
	StartedAt          *time.Time `json:"started_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	FinishedAt         *time.Time `json:"finished_at"`
}
type BatchJobItem struct {
	ID            int64      `json:"id"`
	JobID         int64      `json:"job_id"`
	Seq           int        `json:"seq"`
	AccountID     int64      `json:"account_id"`
	TargetID      int64      `json:"target_id"`
	TargetLabel   string     `json:"target_label"`
	PayloadJSON   string     `json:"-"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	MaxAttempts   int        `json:"max_attempts"`
	NextRetryAt   *time.Time `json:"next_retry_at"`
	ResultSummary string     `json:"result_summary"`
	ErrorCode     string     `json:"error_code"`
	ErrorMessage  string     `json:"error_message"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

const batchJobColumns = `id,kind,status,created_by_admin_id,created_by_username,idempotency_key,payload_fingerprint,options_json,shard_size,shard_cursor,total_items,completed_items,succeeded_items,failed_items,dead_letter_items,skipped_items,max_attempts,last_error,created_at,started_at,updated_at,finished_at`
const batchItemColumns = `id,job_id,seq,account_id,target_id,target_label,payload_json,status,attempts,max_attempts,next_retry_at,result_summary,error_code,error_message,updated_at`

func batchTime(ns int64) *time.Time {
	if ns == 0 {
		return nil
	}
	t := time.Unix(0, ns).UTC()
	return &t
}
func scanBatchJob(row rowScanner) (j BatchJob, err error) {
	var created, started, updated, finished int64
	err = row.Scan(&j.ID, &j.Kind, &j.Status, &j.CreatedByAdminID, &j.CreatedByUsername, &j.IdempotencyKey, &j.PayloadFingerprint, &j.OptionsJSON, &j.ShardSize, &j.ShardCursor, &j.TotalItems, &j.CompletedItems, &j.SucceededItems, &j.FailedItems, &j.DeadLetterItems, &j.SkippedItems, &j.MaxAttempts, &j.LastError, &created, &started, &updated, &finished)
	if err == sql.ErrNoRows {
		err = ErrNotFound
	}
	j.CreatedAt, j.UpdatedAt = time.Unix(0, created).UTC(), time.Unix(0, updated).UTC()
	j.StartedAt, j.FinishedAt = batchTime(started), batchTime(finished)
	if j.TotalItems > 0 {
		j.ProgressPct = 100 * float64(j.CompletedItems) / float64(j.TotalItems)
	}
	return
}
func scanBatchItem(row rowScanner) (i BatchJobItem, err error) {
	var next, updated int64
	err = row.Scan(&i.ID, &i.JobID, &i.Seq, &i.AccountID, &i.TargetID, &i.TargetLabel, &i.PayloadJSON, &i.Status, &i.Attempts, &i.MaxAttempts, &next, &i.ResultSummary, &i.ErrorCode, &i.ErrorMessage, &updated)
	i.NextRetryAt, i.UpdatedAt = batchTime(next), time.Unix(0, updated).UTC()
	return
}
func collectBatchRows[T any](rows *sql.Rows, scan func(rowScanner) (T, error)) ([]T, error) {
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// Lock the parent job before its items so control and progress updates agree.
func (s *Store) batchTx(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, nil)
}

func (s *Store) CreateBatchJob(ctx context.Context, j BatchJob, items []BatchJobItem) (BatchJob, bool, error) {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return j, false, err
	}
	defer tx.Rollback()
	if j.IdempotencyKey != "" {
		if _, err := s.txExecContext(ctx, tx, `SELECT pg_advisory_xact_lock(703, hashtext($1::text || ':' || $2::text))`,
			fmt.Sprint(j.CreatedByAdminID), j.IdempotencyKey); err != nil {
			return j, false, err
		}
		old, e := scanBatchJob(s.txQueryRowContext(ctx, tx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE created_by_admin_id=? AND idempotency_key=?`, j.CreatedByAdminID, j.IdempotencyKey))
		if e == nil {
			if old.PayloadFingerprint != j.PayloadFingerprint {
				return j, false, ErrBatchIdempotencyConflict
			}
			return old, true, tx.Commit()
		}
		if e != ErrNotFound {
			return j, false, e
		}
	}
	if len(items) == 0 || j.PayloadFingerprint == "" || j.ShardSize < 1 || j.ShardSize > 50 || j.MaxAttempts < 1 || j.MaxAttempts > 5 {
		return j, false, ErrBatchJobState
	}
	switch j.Kind {
	case "alias_create", "alias_delete", "account_sync", "account_doctor":
	default:
		return j, false, ErrBatchJobState
	}
	if j.OptionsJSON == "" {
		j.OptionsJSON = "{}"
	}
	now := timestamp(s.now())
	err = s.txQueryRowContext(ctx, tx, `INSERT INTO batch_jobs(kind,status,created_by_admin_id,created_by_username,idempotency_key,payload_fingerprint,options_json,shard_size,total_items,max_attempts,created_at,updated_at) VALUES(?,'queued',?,?,?,?,?,?,?,?,?,?) RETURNING id`, j.Kind, j.CreatedByAdminID, j.CreatedByUsername, j.IdempotencyKey, j.PayloadFingerprint, j.OptionsJSON, j.ShardSize, len(items), j.MaxAttempts, now, now).Scan(&j.ID)
	if err != nil {
		return j, false, err
	}
	accounts, targets := make([]int64, len(items)), make([]int64, len(items))
	labels, payloads := make([]string, len(items)), make([]string, len(items))
	for seq, i := range items {
		if i.AccountID <= 0 {
			return j, false, ErrBatchJobState
		}
		if i.PayloadJSON == "" {
			i.PayloadJSON = "{}"
		}
		accounts[seq], targets[seq] = i.AccountID, i.TargetID
		labels[seq], payloads[seq] = sanitizePostgresText(i.TargetLabel), sanitizePostgresText(i.PayloadJSON)
	}
	_, err = s.txExecContext(ctx, tx, `INSERT INTO batch_job_items(job_id,seq,account_id,target_id,target_label,payload_json,status,max_attempts,updated_at)
		SELECT $1,ord-1,account_id,target_id,label,payload,'pending',$6,$7
		FROM unnest($2::bigint[],$3::bigint[],$4::text[],$5::text[]) WITH ORDINALITY AS t(account_id,target_id,label,payload,ord)`,
		j.ID, accounts, targets, labels, payloads, j.MaxAttempts, now)
	if err != nil {
		return j, false, err
	}
	j, err = scanBatchJob(s.txQueryRowContext(ctx, tx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE id=?`, j.ID))
	if err != nil {
		return j, false, err
	}
	return j, false, tx.Commit()
}
func (s *Store) GetBatchJob(ctx context.Context, id int64) (BatchJob, []BatchJobItem, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return BatchJob{}, nil, err
	}
	defer tx.Rollback()
	j, err := scanBatchJob(s.txQueryRowContext(ctx, tx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE id=?`, id))
	if err != nil {
		return j, nil, err
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT `+batchItemColumns+` FROM batch_job_items WHERE job_id=? ORDER BY seq`, id)
	if err != nil {
		return j, nil, err
	}
	items, err := collectBatchRows(rows, scanBatchItem)
	if err != nil {
		return j, nil, err
	}
	return j, items, tx.Commit()
}
func (s *Store) ListBatchJobs(ctx context.Context) ([]BatchJob, error) {
	rows, err := s.queryContext(ctx, `SELECT `+batchJobColumns+` FROM batch_jobs ORDER BY `+listOrderBy(ctx, "batch-jobs", "id DESC"))
	if err != nil {
		return nil, err
	}
	return collectBatchRows(rows, scanBatchJob)
}
func (s *Store) refreshBatchJob(ctx context.Context, tx *sql.Tx, id int64) error {
	var total, success, dead, cancelled, active int
	err := s.txQueryRowContext(ctx, tx, `SELECT COUNT(*),COALESCE(SUM(CASE WHEN status='succeeded' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN status='dead_letter' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN status='cancelled' THEN 1 ELSE 0 END),0),COALESCE(SUM(CASE WHEN status IN ('pending','running','retry_wait') THEN 1 ELSE 0 END),0) FROM batch_job_items WHERE job_id=?`, id).Scan(&total, &success, &dead, &cancelled, &active)
	if err != nil {
		return err
	}
	status := "running"
	finished := int64(0)
	if active == 0 {
		finished = timestamp(s.now())
		status = "completed"
		if dead > 0 {
			status = "dead_letter"
			if success > 0 {
				status = "partial_failed"
			}
		}
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE batch_jobs SET total_items=?,completed_items=?,succeeded_items=?,failed_items=?,dead_letter_items=?,skipped_items=?,status=CASE WHEN status='cancelled' OR (status IN ('paused','queued') AND CAST(? AS BIGINT)>0) THEN status ELSE ? END,last_error=COALESCE((SELECT error_message FROM batch_job_items WHERE job_id=? AND error_code<>'' ORDER BY updated_at DESC,id DESC LIMIT 1),''),finished_at=?,updated_at=? WHERE id=?`, total, success+dead+cancelled, success, dead, dead, cancelled, active, status, id, finished, timestamp(s.now()), id)
	return err
}
func (s *Store) ControlBatchJob(ctx context.Context, id int64, action string) (BatchJob, error) {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return BatchJob{}, err
	}
	defer tx.Rollback()
	j, err := scanBatchJob(s.txQueryRowContext(ctx, tx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE id=? FOR UPDATE`, id))
	if err != nil {
		return j, err
	}
	next := ""
	now := timestamp(s.now())
	switch action {
	case "pause":
		if j.Status == "queued" || j.Status == "running" {
			next = "paused"
		}
	case "resume":
		if j.Status == "paused" {
			next = "queued"
		}
	case "cancel":
		if j.Status == "queued" || j.Status == "running" || j.Status == "paused" {
			next = "cancelled"
			_, err = s.txExecContext(ctx, tx, `UPDATE batch_job_items SET status='cancelled',locked_until=NULL,updated_at=? WHERE job_id=? AND status IN ('pending','running','retry_wait')`, now, id)
		}
	case "retry-dead-letter":
		if j.DeadLetterItems > 0 && j.Status != "queued" && j.Status != "running" {
			next = "queued"
			_, err = s.txExecContext(ctx, tx, `UPDATE batch_job_items SET status='pending',attempts=0,next_retry_at=0,locked_until=NULL,error_code='',error_message='',updated_at=? WHERE job_id=? AND status='dead_letter'`, now, id)
		}
	}
	if err != nil {
		return j, err
	}
	if next == "" {
		return j, ErrBatchJobState
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE batch_jobs SET status=?,finished_at=0,updated_at=? WHERE id=?`, next, now, id)
	if err != nil {
		return j, err
	}
	if err = s.refreshBatchJob(ctx, tx, id); err != nil {
		return j, err
	}
	j, err = scanBatchJob(s.txQueryRowContext(ctx, tx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE id=?`, id))
	if err != nil {
		return j, err
	}
	return j, tx.Commit()
}
func (s *Store) ClaimBatchJobItems(ctx context.Context) ([]BatchJobItem, error) {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := timestamp(s.now())
	var id, accountID int64
	err = s.txQueryRowContext(ctx, tx, `SELECT i.id,i.account_id FROM batch_job_items i JOIN batch_jobs j ON j.id=i.job_id
		WHERE j.status IN ('queued','running') AND (i.status='pending' OR (i.status='retry_wait' AND i.next_retry_at<=$1))
		AND NOT EXISTS (SELECT 1 FROM batch_job_items r WHERE r.account_id=i.account_id AND r.status='running')
		ORDER BY j.id,i.seq LIMIT 1 FOR UPDATE OF j,i SKIP LOCKED`, now).Scan(&id, &accountID)
	if err == sql.ErrNoRows {
		return []BatchJobItem{}, nil
	}
	if err != nil {
		return nil, err
	}
	// Different jobs may target the same account. Recheck running items
	// after acquiring its lock so concurrent workers never both start.
	var locked bool
	if err := s.txQueryRowContext(ctx, tx, `SELECT pg_try_advisory_xact_lock(704,hashint8($1::bigint))`, accountID).Scan(&locked); err != nil {
		return nil, err
	}
	if !locked {
		return []BatchJobItem{}, nil
	}
	i, err := scanBatchItem(s.txQueryRowContext(ctx, tx, `UPDATE batch_job_items SET status='running',
		attempts=attempts+1,next_retry_at=0,updated_at=$1,locked_until=$4 WHERE id=$2
		AND NOT EXISTS (SELECT 1 FROM batch_job_items WHERE account_id=$3 AND status='running') RETURNING `+batchItemColumns, now, id, accountID, s.now().UTC().Add(batchItemLease)))
	if err == sql.ErrNoRows {
		return []BatchJobItem{}, nil
	}
	if err != nil {
		return nil, err
	}
	_, err = s.txExecContext(ctx, tx, `UPDATE batch_jobs SET status='running',shard_cursor=CASE WHEN shard_cursor<? THEN ? ELSE shard_cursor END,started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END,updated_at=? WHERE id=?`, i.Seq+1, i.Seq+1, now, now, i.JobID)
	if err != nil {
		return nil, err
	}
	return []BatchJobItem{i}, tx.Commit()
}
func (s *Store) FinishBatchJobItem(ctx context.Context, item BatchJobItem, summary, code, message string) error {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.txExecContext(ctx, tx, `SELECT id FROM batch_jobs WHERE id=$1 FOR UPDATE`, item.JobID); err != nil {
		return err
	}
	i, err := scanBatchItem(s.txQueryRowContext(ctx, tx, `SELECT `+batchItemColumns+` FROM batch_job_items WHERE id=? AND job_id=?`, item.ID, item.JobID))
	if err != nil {
		return err
	}
	if i.Status == "cancelled" {
		return nil
	}
	if i.Status != "running" || i.Attempts != item.Attempts {
		return ErrBatchJobState
	}
	status := "succeeded"
	next := int64(0)
	now := s.now()
	if code != "" {
		status = "dead_letter"
		if i.Attempts < i.MaxAttempts {
			status = "retry_wait"
			next = timestamp(now.Add(time.Second * time.Duration(1<<uint(i.Attempts-1))))
		}
	}
	err = s.txQueryRowContext(ctx, tx, `UPDATE batch_job_items SET status=?,next_retry_at=?,result_summary=?,error_code=?,error_message=?,locked_until=NULL,updated_at=? WHERE id=? AND job_id=? AND status='running' AND attempts=? RETURNING id`, status, next, summary, code, message, timestamp(now), i.ID, i.JobID, item.Attempts).Scan(&i.ID)
	if err == sql.ErrNoRows {
		return ErrBatchJobState
	}
	if err != nil {
		return err
	}
	if err = s.refreshBatchJob(ctx, tx, i.JobID); err != nil {
		return err
	}
	return tx.Commit()
}

// ReleaseBatchJobItem is only for a claim whose remote operation has not begun.
func (s *Store) ReleaseBatchJobItem(ctx context.Context, item BatchJobItem) error {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := s.txExecContext(ctx, tx, `SELECT id FROM batch_jobs WHERE id=? FOR UPDATE`, item.JobID); err != nil {
		return err
	}
	err = s.txQueryRowContext(ctx, tx, `UPDATE batch_job_items SET status='pending',attempts=attempts-1,locked_until=NULL,updated_at=? WHERE id=? AND job_id=? AND status='running' AND attempts=? RETURNING id`, timestamp(s.now()), item.ID, item.JobID, item.Attempts).Scan(&item.ID)
	if err == sql.ErrNoRows {
		return ErrBatchJobState
	}
	if err != nil {
		return err
	}
	if err := s.refreshBatchJob(ctx, tx, item.JobID); err != nil {
		return err
	}
	return tx.Commit()
}

// RecoverStaleBatchJobItems fences abandoned attempts before refreshing their
// parent counters. Call with process start time once, then an age cutoff.
func (s *Store) RecoverStaleBatchJobItems(ctx context.Context, cutoff time.Time) (int64, error) {
	tx, err := s.batchTx(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := s.now().UTC()
	if cutoff.IsZero() {
		cutoff = now.Add(-batchItemLease)
	}
	rows, err := s.txQueryContext(ctx, tx, `SELECT j.id FROM batch_jobs j
		WHERE EXISTS (SELECT 1 FROM batch_job_items i WHERE i.job_id=j.id AND i.status='running'
		AND (i.updated_at < ? OR i.locked_until <= ?))
		ORDER BY j.id LIMIT 100 FOR UPDATE OF j SKIP LOCKED`, timestamp(cutoff), now)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return 0, err
	}
	var recovered int64
	for _, id := range ids {
		res, err := s.txExecContext(ctx, tx, `UPDATE batch_job_items
			SET status=CASE WHEN attempts < max_attempts THEN 'retry_wait' ELSE 'dead_letter' END,
			next_retry_at=CASE WHEN attempts < max_attempts THEN ? ELSE 0 END,
			locked_until=NULL,error_code='BATCH_ITEM_INTERRUPTED',error_message='Batch item execution interrupted',updated_at=?
			WHERE job_id=? AND status='running' AND (updated_at < ? OR locked_until <= ?)`,
			timestamp(now.Add(5*time.Second)), timestamp(now), id, timestamp(cutoff), now)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		recovered += n
		if err := s.refreshBatchJob(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return recovered, nil
}
func (s *Store) CheckBatchAliasDeletion(ctx context.Context, id int64) error {
	var count int
	err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_leases WHERE alias_id=? AND (state IN ('used','retiring') OR (state='leased' AND expires_at>?))`, id, timestamp(s.now())).Scan(&count)
	if err != nil {
		return err
	}
	if count > 0 {
		return ErrPoolAliasLeased
	}
	return nil
}
func (s *Store) GetBatchJobByIdempotency(ctx context.Context, adminID int64, key string) (BatchJob, error) {
	if key == "" {
		return BatchJob{}, ErrNotFound
	}
	return scanBatchJob(s.queryRowContext(ctx, `SELECT `+batchJobColumns+` FROM batch_jobs WHERE created_by_admin_id=? AND idempotency_key=?`, adminID, key))
}
