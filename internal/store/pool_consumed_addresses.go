package store

import (
	"context"
	"database/sql"
	"strings"
)

func (s *Store) recordPoolConsumedAddressTx(ctx context.Context, tx *sql.Tx, address, leaseID string, consumedAt int64) error {
	if strings.TrimSpace(address) == "" {
		return nil
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO pool_consumed_addresses(address_normalized,first_lease_id,consumed_at)
		VALUES(lower(trim(?)),?,?) ON CONFLICT(address_normalized) DO NOTHING`, address, leaseID, consumedAt)
	return err
}

func (s *Store) recordRetiredPoolAliasAddressTx(ctx context.Context, tx *sql.Tx, aliasID int64, consumedAt int64) error {
	_, err := s.txExecContext(ctx, tx, `INSERT INTO pool_consumed_addresses(address_normalized,first_lease_id,consumed_at)
		SELECT address_normalized,id,? FROM (
			SELECT lower(trim(address)) AS address_normalized,id,
			ROW_NUMBER() OVER (PARTITION BY lower(trim(address)) ORDER BY COALESCE(NULLIF(updated_at,0),created_at),id) AS rn
			FROM pool_leases WHERE alias_id=? AND state='retired' AND trim(address)<>''
		) retired_history WHERE rn=1 ON CONFLICT(address_normalized) DO NOTHING`, consumedAt, aliasID)
	return err
}
