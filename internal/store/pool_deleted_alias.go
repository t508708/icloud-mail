package store

import (
	"context"
	"database/sql"
)

// Call after acquiring the pool lock and then the account lock, in the same
// transaction that deletes the alias. Historical bindings survive the cascade.
func (s *Store) closeDeletedAliasPoolLeasesTx(ctx context.Context, tx *sql.Tx, aliasID int64) error {
	now := timestamp(s.now())
	var conflicts int
	if err := s.txQueryRowContext(ctx, tx, `SELECT COUNT(*) FROM pool_alias_retirement_job_items i
		JOIN pool_alias_retirement_jobs j ON j.operation_id=i.operation_id
		JOIN aliases a ON a.id=i.alias_id LEFT JOIN pool_leases l ON l.id=i.lease_id
		WHERE i.alias_id=? AND i.state<>'retired' AND (i.account_id<>a.account_id
		OR lower(trim(i.address))<>lower(trim(a.address)) OR l.id IS NULL
		OR COALESCE(l.alias_id,0)<>i.alias_id OR lower(trim(l.address))<>lower(trim(i.address))
		OR l.client_id<>j.client_id)`, aliasID).Scan(&conflicts); err != nil {
		return err
	}
	if conflicts != 0 {
		return ErrPoolRetirementConflict
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE pool_leases
		SET state=CASE WHEN state='leased' THEN 'expired' ELSE 'retired' END,updated_at=?
		WHERE alias_id=? AND state IN ('leased','used','retiring')`, now, aliasID); err != nil {
		return err
	}
	if err := s.recordRetiredPoolAliasAddressTx(ctx, tx, aliasID, now); err != nil {
		return err
	}
	if _, err := s.txExecContext(ctx, tx, `UPDATE pool_alias_retirement_job_items
		SET state='retired',result_code='ALIAS_DELETED',result_message='关联邮箱已删除，租约已退役归档',updated_at=?
		WHERE alias_id=? AND state<>'retired'`, now, aliasID); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `UPDATE pool_alias_retirement_jobs SET status='completed',updated_at=?
		WHERE operation_id IN (SELECT operation_id FROM pool_alias_retirement_job_items WHERE alias_id=?)
		AND NOT EXISTS (SELECT 1 FROM pool_alias_retirement_job_items i
			WHERE i.operation_id=pool_alias_retirement_jobs.operation_id AND i.state<>'retired')`, now, aliasID)
	return err
}
