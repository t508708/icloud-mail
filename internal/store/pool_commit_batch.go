package store

import (
	"context"
)

// CommitPoolLeases confirms a bounded set in one transaction. A failed item
// rolls back the whole set; repeating the same used leases is idempotent.
func (s *Store) CommitPoolLeases(ctx context.Context, clientID string, ids []string) ([]PoolLease, error) {
	if clientID == "" || len(ids) < 1 || len(ids) > 50 {
		return nil, ErrPoolInput
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return nil, ErrPoolInput
		}
		seen[id] = true
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Take parent locks in the same order as account maintenance, then
	// lock leases by primary key regardless of the caller's request order.
	if _, err := s.txExecContext(ctx, tx, `SELECT id FROM accounts WHERE id IN (
		SELECT a.account_id FROM pool_leases l JOIN aliases a ON a.id=l.alias_id
		WHERE l.client_id=$1 AND l.id=ANY($2::text[])) ORDER BY id FOR SHARE`, clientID, ids); err != nil {
		return nil, err
	}
	rows, err := s.txQueryContext(ctx, tx, poolLeaseSelect+`
		WHERE l.client_id=$1 AND l.id=ANY($2::text[]) ORDER BY l.id FOR UPDATE OF l`, clientID, ids)
	if err != nil {
		return nil, err
	}
	locked, err := collectBatchRows(rows, scanPoolLease)
	if err != nil {
		return nil, err
	}
	if len(locked) != len(ids) {
		return nil, ErrNotFound
	}
	now := s.now().UTC()
	byID := make(map[string]PoolLease, len(ids))
	exclusiveIDs := make([]string, 0, len(ids))
	for _, v := range locked {
		if v.LeaseMode == PoolClientModeShared {
			if v.State != "used" {
				return nil, ErrPoolClosed
			}
			byID[v.ID] = v
			continue
		}
		if v.State != "used" {
			if v.State != "leased" || !now.Before(v.ExpiresAt) || v.AliasID == 0 {
				return nil, ErrPoolClosed
			}
			v.State, v.UpdatedAt = "used", now
		}
		byID[v.ID] = v
		exclusiveIDs = append(exclusiveIDs, v.ID)
	}
	if len(exclusiveIDs) > 0 {
		_, err = s.txExecContext(ctx, tx, `WITH changed AS (
			UPDATE pool_leases SET state='used',updated_at=$3
			WHERE client_id=$1 AND id=ANY($2::text[]) AND lease_mode='exclusive' AND state='leased' RETURNING alias_id
		), live AS (
			UPDATE pool_members SET state='used',updated_at=$3,paused_reason='',paused_reason_updated_at=0
			WHERE alias_id IN (SELECT alias_id FROM changed)
		), suspended AS (
			UPDATE pool_suspended_members SET state='used',updated_at=$3,paused_reason='',paused_reason_updated_at=0
			WHERE alias_id IN (SELECT alias_id FROM changed)
		)
		INSERT INTO pool_consumed_addresses(address_normalized,first_lease_id,consumed_at)
		SELECT lower(trim(address)),id,CASE WHEN state='used' THEN updated_at ELSE $3 END
		FROM pool_leases WHERE client_id=$1 AND id=ANY($2::text[]) AND lease_mode='exclusive' AND trim(address)<>''
		ORDER BY lower(trim(address)),id ON CONFLICT(address_normalized) DO NOTHING`, clientID, exclusiveIDs, timestamp(now))
		if err != nil {
			return nil, err
		}
	}
	leases := make([]PoolLease, len(ids))
	for i, id := range ids {
		leases[i] = byID[id]
	}
	invalidateScopes := func() {
		for _, v := range leases {
			if v.ID != "" || v.AliasID > 0 {
				s.InvalidatePoolLeaseScope(v.ID, v.AliasID)
			}
		}
	}
	invalidateScopes()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	invalidateScopes()
	return leases, nil
}
