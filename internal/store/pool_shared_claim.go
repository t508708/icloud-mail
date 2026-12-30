package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

type sharedClaimCandidate struct {
	aliasID      int64
	accountID    int64
	accountEmail string
	address      string
	apiKeyHash   []byte
	poolTrack    string
}

func (s *Store) claimSharedPoolAttempt(
	ctx context.Context,
	clientID string,
	input PoolClaim,
	intent *PoolIntentRequest,
	fingerprint []byte,
) ([]PoolLease, bool, error) {
	if input.TTLSeconds < 0 || (input.TTLSeconds > 0 && (input.TTLSeconds < 60 || input.TTLSeconds > 86400)) {
		return nil, false, ErrPoolInput
	}
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.db.BeginTx(scopedCtx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	var (
		enabled          bool
		expires          int64
		project          string
		mode             string
		dbTokenHash      string
		dailyClaimLimit  int
		activeLeaseLimit int
	)
	err = s.txQueryRowContext(scopedCtx, tx, `WITH client AS MATERIALIZED (
		SELECT enabled,expires_at,project,mode,token_hash,daily_claim_limit,active_lease_limit
		FROM pool_clients WHERE id=$1 AND deleted_at=0 FOR SHARE
	), locks AS MATERIALIZED (
		SELECT *, pg_advisory_xact_lock(701,hashtext($1::text || ':' || $2::text)),
			CASE WHEN daily_claim_limit>0 OR active_lease_limit>0
				THEN pg_advisory_xact_lock(702,hashtext($1::text)) END,
			pg_advisory_xact_lock_shared($3::bigint) AS history_gate,
			pg_advisory_xact_lock_shared($4::bigint) AS publication_gate
		FROM client
	)
	SELECT enabled,expires_at,project,mode,token_hash,daily_claim_limit,active_lease_limit FROM locks`,
		clientID, input.RequestID, poolHistoryGate, credPublishGlobalKey).
		Scan(&enabled, &expires, &project, &mode, &dbTokenHash, &dailyClaimLimit, &activeLeaseLimit)
	if err != nil {
		return nil, false, err
	}
	if input.TokenHash != "" && subtle.ConstantTimeCompare([]byte(dbTokenHash), []byte(input.TokenHash)) != 1 {
		s.InvalidatePoolClientScope(clientID, input.TokenHash, dbTokenHash)
		return nil, false, ErrPoolClientUnauthorized
	}
	now := s.now().UTC()
	nowTS := timestamp(now)
	if !enabled {
		return nil, false, ErrPoolClosed
	}
	if expires > 0 && expires <= nowTS {
		return nil, false, ErrPoolClientExpired
	}
	if mode != PoolClientModeShared {
		return nil, false, ErrPoolConflict
	}

	var prevFingerprint sql.NullString
	if err := s.txQueryRowContext(scopedCtx, tx, `SELECT fingerprint FROM pool_requests WHERE client_id=? AND request_id=?`, clientID, input.RequestID).Scan(&prevFingerprint); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if prevFingerprint.Valid {
		if prevFingerprint.String != string(fingerprint) {
			return nil, false, ErrPoolRequestConflict
		}
		leases, err := s.poolRequestLeasesTx(scopedCtx, tx, clientID, input.RequestID)
		return leases, false, err
	}

	if activeLeaseLimit > 0 {
		var activeCount int
		if err := s.txQueryRowContext(scopedCtx, tx, `SELECT COUNT(*) FROM pool_leases
			WHERE client_id=? AND (state='used' OR (lease_mode='exclusive' AND state='leased' AND expires_at>?))`, clientID, nowTS).Scan(&activeCount); err != nil {
			return nil, false, err
		}
		if activeCount+input.Count > activeLeaseLimit {
			return nil, false, ErrPoolQuotaExceeded
		}
	}
	if dailyClaimLimit > 0 {
		var dailyCount int
		if err := s.txQueryRowContext(scopedCtx, tx, `SELECT COUNT(*) FROM pool_leases WHERE client_id=? AND created_at>=?`,
			clientID, s.utcDayStartTimestamp(now)).Scan(&dailyCount); err != nil {
			return nil, false, err
		}
		if dailyCount+input.Count > dailyClaimLimit {
			return nil, false, ErrPoolQuotaExceeded
		}
	}

	service := ""
	if intent != nil {
		service = intent.Service
	}
	candidates, err := s.selectSharedClaimCandidatesTx(scopedCtx, tx, clientID, input.AccountID, input.GroupID, service, input.Count)
	if err != nil {
		return nil, false, err
	}
	if len(candidates) < input.Count {
		return nil, false, ErrPoolEmpty
	}

	claimed, contended, err := s.lockAndTransitionSharedCandidatesTx(scopedCtx, tx, candidates, nowTS)
	if err != nil {
		return nil, false, err
	}
	if contended || len(claimed) < input.Count {
		return nil, true, ErrPoolBusy
	}
	claimed = claimed[:input.Count]

	leases, err := s.insertSharedPoolLeasesTx(scopedCtx, tx, clientID, project, input.RequestID, string(fingerprint), claimed, now)
	if err != nil {
		return nil, false, err
	}
	if intent != nil {
		if err := s.insertPoolIntentTx(scopedCtx, tx, *intent, leases[0]); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	s.NotifyPoolMaintenance()
	return leases, false, nil
}

func (s *Store) selectSharedClaimCandidatesTx(
	ctx context.Context,
	tx *sql.Tx,
	clientID string,
	accountID, groupID int64,
	service string,
	count int,
) ([]sharedClaimCandidate, error) {
	selectSQL := `WITH account_project_loads AS (
		SELECT al0.account_id, COUNT(*) AS linked_cnt
		FROM pool_leases pl0
		JOIN aliases al0 ON al0.id = pl0.alias_id
		WHERE pl0.client_id = ? AND pl0.lease_mode = 'shared'
		GROUP BY al0.account_id
	),
	candidates AS (
		SELECT al.id, al.account_id, a.email AS account_email, al.address, al.api_key_hash, al.pool_track,
			CASE WHEN al.pool_track = 'shared' THEN 0 ELSE 1 END AS track_prio,
			(SELECT COUNT(*) FROM pool_leases pl2
			 WHERE pl2.alias_id = al.id AND pl2.lease_mode = 'shared' AND pl2.state = 'used') AS active_shared_cnt,
			COALESCE(apl.linked_cnt, 0) AS account_linked_cnt,
			ROW_NUMBER() OVER (
				PARTITION BY al.account_id,
					CASE WHEN al.pool_track = 'shared' THEN 0 ELSE 1 END,
					(SELECT COUNT(*) FROM pool_leases pl2
					 WHERE pl2.alias_id = al.id AND pl2.lease_mode = 'shared' AND pl2.state = 'used')
				ORDER BY al.created_at ASC, al.id ASC
			) AS slot_in_account
		FROM aliases al
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		LEFT JOIN account_project_loads apl ON apl.account_id = al.account_id
		WHERE a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND al.pool_track IN ('unclaimed', 'shared')
		  AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id = a.id AND sh.state <> 'healthy')
		  AND (CAST(? AS BIGINT) = 0 OR al.account_id = ?)
		  AND (CAST(? AS BIGINT) = 0 OR al.group_id = ?)
		  AND (CAST(? AS TEXT) = '' OR NOT EXISTS (
			  SELECT 1 FROM pool_intents pi
			  WHERE pi.service = ? AND pi.status = 'fulfilled' AND lower(trim(pi.address)) = lower(trim(al.address))
		  ))
		  AND ` + poolUnconsumedAliasSQL + `
		  AND NOT EXISTS (SELECT 1 FROM pool_leases ret WHERE ret.alias_id = al.id AND ret.state = 'retiring')
		  AND NOT EXISTS (SELECT 1 FROM pool_leases own WHERE own.client_id = ? AND own.alias_id = al.id AND own.lease_mode = 'shared')
	)
	SELECT id, account_id, account_email, address, api_key_hash, pool_track
	FROM candidates
	ORDER BY track_prio ASC, active_shared_cnt DESC, (account_linked_cnt + slot_in_account) ASC, slot_in_account ASC, account_id ASC, id ASC`
	args := []any{clientID, accountID, accountID, groupID, groupID, service, service, clientID}
	if count > 0 {
		selectSQL += ` LIMIT ?`
		args = append(args, count)
	}
	rows, err := s.txQueryContext(ctx, tx, selectSQL, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]sharedClaimCandidate, 0, max(0, count))
	for rows.Next() {
		var c sharedClaimCandidate
		if err := rows.Scan(&c.aliasID, &c.accountID, &c.accountEmail, &c.address, &c.apiKeyHash, &c.poolTrack); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) lockAndTransitionSharedCandidatesTx(
	ctx context.Context,
	tx *sql.Tx,
	candidates []sharedClaimCandidate,
	nowTS int64,
) ([]sharedClaimCandidate, bool, error) {
	if len(candidates) == 0 {
		return nil, false, nil
	}
	acctSet := make(map[int64]struct{}, len(candidates))
	acctIDs := make([]int64, 0, len(candidates))
	unclaimedIDs := make([]int64, 0, len(candidates))
	sharedIDs := make([]int64, 0, len(candidates))
	for _, c := range candidates {
		if _, ok := acctSet[c.accountID]; !ok {
			acctSet[c.accountID] = struct{}{}
			acctIDs = append(acctIDs, c.accountID)
		}
		if c.poolTrack == "unclaimed" {
			unclaimedIDs = append(unclaimedIDs, c.aliasID)
		} else {
			sharedIDs = append(sharedIDs, c.aliasID)
		}
	}
	slices.Sort(acctIDs)
	slices.Sort(unclaimedIDs)
	slices.Sort(sharedIDs)

	// Consistent lock ordering: accounts -> aliases -> pool_members -> pool_leases.
	if _, err := s.txExecContext(ctx, tx, `SELECT id FROM accounts WHERE id = ANY($1::bigint[]) AND enabled = TRUE ORDER BY id FOR SHARE`, acctIDs); err != nil {
		return nil, false, err
	}

	confirmed := make(map[int64]struct{}, len(candidates))
	if len(unclaimedIDs) > 0 {
		rows, err := s.txQueryContext(ctx, tx, `UPDATE aliases SET pool_track = 'shared'
			WHERE id = ANY($1::bigint[]) AND enabled = TRUE AND pool_track IN ('unclaimed', 'shared')
			RETURNING id`, unclaimedIDs)
		if err != nil {
			return nil, false, err
		}
		var newlyShared []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, false, err
			}
			confirmed[id] = struct{}{}
			newlyShared = append(newlyShared, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, false, err
		}
		rows.Close()
		if len(newlyShared) > 0 {
			for _, tbl := range []string{"pool_members", "pool_suspended_members"} {
				if _, err := s.txExecContext(ctx, tx, `UPDATE `+tbl+`
					SET state = 'paused', updated_at = $2, paused_reason = 'shared_lease', paused_reason_updated_at = $2
					WHERE alias_id = ANY($1::bigint[]) AND state = 'available'`, newlyShared, nowTS); err != nil {
					return nil, false, err
				}
			}
		}
	}
	if len(sharedIDs) > 0 {
		rows, err := s.txQueryContext(ctx, tx, `SELECT id FROM aliases
			WHERE id = ANY($1::bigint[]) AND enabled = TRUE AND pool_track = 'shared'
			ORDER BY id FOR SHARE`, sharedIDs)
		if err != nil {
			return nil, false, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, false, err
			}
			confirmed[id] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, false, err
		}
		rows.Close()
	}

	out := make([]sharedClaimCandidate, 0, len(candidates))
	for _, c := range candidates {
		if _, ok := confirmed[c.aliasID]; ok {
			out = append(out, c)
		}
	}
	contended := len(out) < len(candidates)
	return out, contended, nil
}

func (s *Store) insertSharedPoolLeasesTx(
	ctx context.Context,
	tx *sql.Tx,
	clientID, project, requestID, fingerprint string,
	claimed []sharedClaimCandidate,
	now time.Time,
) ([]PoolLease, error) {
	nowTS := timestamp(now)
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_requests(client_id,request_id,fingerprint,created_at)
		VALUES(?,?,?,?) ON CONFLICT(client_id,request_id) DO NOTHING`,
		clientID, requestID, fingerprint, nowTS); err != nil {
		return nil, err
	}
	if len(claimed) == 0 {
		return []PoolLease{}, nil
	}
	leaseIDs := make([]string, len(claimed))
	for i := range claimed {
		id, err := poolID()
		if err != nil {
			return nil, err
		}
		leaseIDs[i] = id
	}
	const chunkSize = 500
	leases := make([]PoolLease, 0, len(claimed))
	for start := 0; start < len(claimed); start += chunkSize {
		end := min(start+chunkSize, len(claimed))
		chunk := claimed[start:end]
		placeholders := make([]string, 0, len(chunk))
		args := make([]any, 0, len(chunk)*8)
		for i, c := range chunk {
			lid := leaseIDs[start+i]
			placeholders = append(placeholders, "(?, ?, ?, ?, ?, 'used', 'shared', ?, 0, ?)")
			args = append(args, lid, c.aliasID, c.address, clientID, requestID, nowTS, nowTS)
			leases = append(leases, PoolLease{
				ID:           lid,
				AliasID:      c.aliasID,
				Address:      c.address,
				ClientID:     clientID,
				Project:      project,
				RequestID:    requestID,
				State:        "used",
				LeaseMode:    PoolClientModeShared,
				CreatedAt:    now,
				ExpiresAt:    time.Unix(0, 0).UTC(),
				UpdatedAt:    now,
				GroupLabel:   "公共默认池",
				GroupLabelEN: "Default Shared Pool",
			})
		}
		if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_leases(id,alias_id,address,client_id,request_id,state,lease_mode,created_at,expires_at,updated_at) VALUES `+
			strings.Join(placeholders, ","), args...); err != nil {
			return nil, err
		}
	}
	if _, err := s.txExecContext(ctx, tx, `INSERT INTO pool_client_daily_stats(client_id,day_utc,stripe,claims_count)
		VALUES(?, ?, (hashtext(?::text) & 31)::smallint, ?)
		ON CONFLICT(client_id,day_utc,stripe) DO UPDATE
		SET claims_count = pool_client_daily_stats.claims_count + excluded.claims_count`,
		clientID, now.Format("2006-01-02"), requestID, len(claimed)); err != nil {
		return nil, err
	}
	return leases, nil
}
