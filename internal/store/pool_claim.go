package store

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// ErrPoolBusy indicates enough pool addresses exist in principle, but concurrent
// SKIP LOCKED contention prevented assembling the requested batch after retries.
var ErrPoolBusy = errors.New("pool busy")

var poolBusyRetryWindows = [3][2]time.Duration{
	{5 * time.Millisecond, 15 * time.Millisecond},
	{15 * time.Millisecond, 35 * time.Millisecond},
	{35 * time.Millisecond, 70 * time.Millisecond},
}

func poolBusyBackoff(attempt int) time.Duration {
	if attempt < 0 || attempt >= len(poolBusyRetryWindows) {
		return 0
	}
	minWait, maxWait := poolBusyRetryWindows[attempt][0], poolBusyRetryWindows[attempt][1]
	if maxWait <= minWait {
		return minWait
	}
	return minWait + time.Duration(rand.Int64N(int64(maxWait-minWait)+1))
}

func (s *Store) ClaimPool(ctx context.Context, clientID string, input PoolClaim) ([]PoolLease, error) {
	return s.claimPool(ctx, clientID, input, nil)
}

var errPoolSwitchToShared = errors.New("switch to shared pool claim")

func (s *Store) claimPool(ctx context.Context, clientID string, input PoolClaim, intent *PoolIntentRequest) ([]PoolLease, error) {
	if len(input.RequestID) < 8 || len(input.RequestID) > 128 || input.Count < 1 || input.Count > 50 ||
		input.TTLSeconds < 0 || (input.TTLSeconds > 0 && (input.TTLSeconds < 60 || input.TTLSeconds > 86400)) ||
		input.AccountID < 0 || input.GroupID < 0 {
		return nil, ErrPoolInput
	}
	if input.Mode == PoolClientModeExclusive && input.TTLSeconds == 0 {
		return nil, ErrPoolInput
	}
	for _, r := range input.RequestID {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return nil, ErrPoolInput
		}
	}
	fingerprint, _ := json.Marshal(input)
	if intent != nil {
		fingerprint, _ = json.Marshal(intent)
	}
	picker := s.poolPicker()
	var excludedAccounts map[int64]struct{}

	for attempt := 0; attempt <= len(poolBusyRetryWindows); attempt++ {
		if input.Mode == PoolClientModeShared {
			leases, contended, err := s.claimSharedPoolAttempt(ctx, clientID, input, intent, fingerprint)
			if err == nil {
				return leases, nil
			}
			if !contended {
				return nil, err
			}
			if attempt == len(poolBusyRetryWindows) {
				return nil, ErrPoolBusy
			}
			wait := poolBusyBackoff(attempt)
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil, ctx.Err()
				case <-timer.C:
				}
			}
			continue
		}
		leases, contended, triedPreferred, err := s.claimPoolAttempt(ctx, picker, clientID, input, intent, fingerprint, excludedAccounts)
		if errors.Is(err, errPoolSwitchToShared) {
			input.Mode = PoolClientModeShared
			leases, contended, err = s.claimSharedPoolAttempt(ctx, clientID, input, intent, fingerprint)
			if err == nil {
				return leases, nil
			}
			if !contended {
				return nil, err
			}
			if attempt == len(poolBusyRetryWindows) {
				return nil, ErrPoolBusy
			}
			continue
		}
		if err == nil {
			return leases, nil
		}
		if !contended {
			return nil, err
		}
		if attempt == len(poolBusyRetryWindows) {
			return nil, ErrPoolBusy
		}
		if len(triedPreferred) > 0 {
			if excludedAccounts == nil {
				excludedAccounts = make(map[int64]struct{}, len(triedPreferred)*2)
			}
			for _, id := range triedPreferred {
				excludedAccounts[id] = struct{}{}
			}
		}
		wait := poolBusyBackoff(attempt)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
	}
	return nil, ErrPoolBusy
}

func (s *Store) claimPoolAttempt(
	ctx context.Context,
	picker *poolAccountPicker,
	clientID string,
	input PoolClaim,
	intent *PoolIntentRequest,
	fingerprint []byte,
	excludedAccounts map[int64]struct{},
) ([]PoolLease, bool, []int64, error) {
	preferredIDs := []int64{}
	preferredQuotas := []int32{}
	if input.AccountID == 0 && picker != nil {
		picker.ensureFresh(ctx, s)
		if ids, quotas := picker.pickForClaimAt(input.Count, excludedAccounts, s.pickerNow()); len(ids) > 0 {
			preferredIDs = ids
			preferredQuotas = quotas
			picker.beginInFlight(preferredIDs, preferredQuotas)
			defer picker.endInFlight(preferredIDs, preferredQuotas)
		}
	}

	scopedCtx := WithScopedMailboxInvalidation(ctx)
	var unlockLocalPub func()
	defer func() {
		if unlockLocalPub != nil {
			unlockLocalPub()
		}
	}()
	tx, err := s.db.BeginTx(scopedCtx, nil)
	if err != nil {
		return nil, false, nil, err
	}
	defer tx.Rollback()

	// Read the request in the statement AFTER taking its lock. A waiter needs
	// a fresh READ COMMITTED snapshot to see the preceding claimant's commit.
	var enabled bool
	var expires int64
	var project, mode, dbTokenHash string
	// Internal claims without a bearer credential need only the policy fields.
	columns := "enabled,expires_at,project,mode"
	dest := []any{&enabled, &expires, &project, &mode}
	if input.TokenHash != "" {
		columns += ",token_hash"
		dest = append(dest, &dbTokenHash)
	}
	err = s.txQueryRowContext(scopedCtx, tx, `WITH client AS MATERIALIZED (
		SELECT enabled,expires_at,project,mode,token_hash,daily_claim_limit,active_lease_limit
		FROM pool_clients WHERE id=$1 FOR SHARE
	), locks AS MATERIALIZED (
		SELECT *, pg_advisory_xact_lock(701,hashtext($1::text || ':' || $2::text)),
			CASE WHEN daily_claim_limit>0 OR active_lease_limit>0
				THEN pg_advisory_xact_lock(702,hashtext($1::text)) END,
			pg_advisory_xact_lock_shared($3::bigint) AS history_gate,
			pg_advisory_xact_lock_shared($4::bigint) AS publication_gate
		FROM client
	)
	SELECT `+columns+` FROM locks`, clientID, input.RequestID, poolHistoryGate, credPublishGlobalKey).Scan(dest...)
	if err != nil {
		return nil, false, nil, err
	}
	if mode == PoolClientModeShared {
		return nil, false, nil, errPoolSwitchToShared
	}
	if input.TTLSeconds < 60 || input.TTLSeconds > 86400 {
		return nil, false, nil, ErrPoolInput
	}
	if input.TokenHash != "" && subtle.ConstantTimeCompare([]byte(dbTokenHash), []byte(input.TokenHash)) != 1 {
		s.InvalidatePoolClientScope(clientID, input.TokenHash, dbTokenHash)
		return nil, false, nil, ErrPoolClientUnauthorized
	}
	now := s.now().UTC()
	nowTS := timestamp(now)
	if !enabled {
		return nil, false, nil, ErrPoolClosed
	}
	if expires > 0 && expires <= nowTS {
		return nil, false, nil, ErrPoolClientExpired
	}
	service := ""
	if intent != nil {
		service = intent.Service
	}
	// Keep LIMIT visible to the planner for three-stage ordered member index scans:
	// Stage 1 (spread_candidates) drives from pool_members_available_acct_alias_idx
	// across P2C-selected healthy accounts; Stage 2 (healthy_candidates) fills any
	// shortfall while excluding spread_candidates; Stage 3 (fallback_candidates)
	// covers non-'ok' accounts only when still short.
	rows, err := s.txQueryContext(scopedCtx, tx, `WITH policy AS MATERIALIZED (
		SELECT r.fingerprint,
			(c.active_lease_limit>0 AND c.active_lease_limit<$3::int+
				(SELECT count(*) FROM pool_leases WHERE client_id=$1 AND (state='used' OR (state='leased' AND expires_at>$4))))
			OR (c.daily_claim_limit>0 AND c.daily_claim_limit<$3::int+
				(SELECT count(*) FROM pool_leases WHERE client_id=$1 AND created_at>=$5)) AS over_limit
		FROM pool_clients c LEFT JOIN pool_requests r ON r.client_id=c.id AND r.request_id=$2 WHERE c.id=$1
	), spread_candidates AS MATERIALIZED (
		SELECT pick.alias_id, pick.credential_version, pick.account_id, pick.api_key_hash
		FROM (
			SELECT u.account_id, u.quota
			FROM unnest($10::bigint[], $11::int[]) AS u(account_id, quota)
			WHERE (SELECT fingerprint IS NULL AND NOT over_limit FROM policy)
			AND COALESCE(cardinality($10::bigint[]), 0) > 0
			AND u.quota > 0
		) shard
		CROSS JOIN LATERAL (
			SELECT m.alias_id, cand.credential_version, m.account_id, cand.api_key_hash
			FROM pool_members m
			CROSS JOIN LATERAL (
				SELECT al.credential_version, al.api_key_hash FROM aliases al
				JOIN accounts a ON a.id=al.account_id
				WHERE al.id=m.alias_id
				AND a.id=shard.account_id
				AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')
				AND `+poolClaimableAliasSQL+`
				AND a.last_sync_status='ok'
				AND ($7::bigint=0 OR al.group_id=$7)
				AND ($8::text='' OR NOT EXISTS (SELECT 1 FROM pool_intents pi WHERE pi.service=$8 AND pi.status='fulfilled'
					AND lower(trim(pi.address))=lower(trim(al.address))))
				AND NOT EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$9
					AND p.scope IN ('*','alias:' || m.alias_id::text))
				FOR SHARE OF a SKIP LOCKED
			) cand
			WHERE m.state='available'
			AND m.account_id=shard.account_id
			ORDER BY m.alias_id LIMIT shard.quota
			FOR UPDATE OF m SKIP LOCKED
		) pick
	), healthy_candidates AS MATERIALIZED (
		SELECT m.alias_id, cand.credential_version, cand.account_id, cand.api_key_hash FROM pool_members m
		CROSS JOIN LATERAL (
			SELECT al.credential_version, al.account_id, al.api_key_hash FROM aliases al
			JOIN accounts a ON a.id=al.account_id
			WHERE al.id=m.alias_id
			AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')
			AND `+poolClaimableAliasSQL+`
			AND a.last_sync_status='ok'
			AND ($6::bigint=0 OR a.id=$6) AND ($7::bigint=0 OR al.group_id=$7)
			AND ($8::text='' OR NOT EXISTS (SELECT 1 FROM pool_intents pi WHERE pi.service=$8 AND pi.status='fulfilled'
				AND lower(trim(pi.address))=lower(trim(al.address))))
			AND NOT EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$9
				AND p.scope IN ('*','alias:' || m.alias_id::text))
			FOR SHARE OF a SKIP LOCKED
		) cand
		WHERE (SELECT fingerprint IS NULL AND NOT over_limit FROM policy)
		AND (SELECT count(*) < $3 FROM spread_candidates)
		AND EXISTS (SELECT 1 FROM accounts ha WHERE ha.enabled=TRUE AND ha.last_sync_status='ok' AND ($6::bigint=0 OR ha.id=$6))
		AND m.state='available'
		AND ($6::bigint=0 OR m.account_id=$6)
		AND NOT EXISTS (SELECT 1 FROM spread_candidates sc WHERE sc.alias_id = m.alias_id)
		ORDER BY m.alias_id LIMIT GREATEST(0, $3 - (SELECT count(*)::int FROM spread_candidates))
		FOR UPDATE OF m SKIP LOCKED
	), fallback_candidates AS MATERIALIZED (
		SELECT m.alias_id, cand.credential_version, cand.account_id, cand.api_key_hash FROM pool_members m
		CROSS JOIN LATERAL (
			SELECT al.credential_version, al.account_id, al.api_key_hash FROM aliases al
			JOIN accounts a ON a.id=al.account_id
			WHERE al.id=m.alias_id
			AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')
			AND `+poolClaimableAliasSQL+`
			AND (a.last_sync_status IS NULL OR a.last_sync_status<>'ok')
			AND ($6::bigint=0 OR a.id=$6) AND ($7::bigint=0 OR al.group_id=$7)
			AND ($8::text='' OR NOT EXISTS (SELECT 1 FROM pool_intents pi WHERE pi.service=$8 AND pi.status='fulfilled'
				AND lower(trim(pi.address))=lower(trim(al.address))))
			AND NOT EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$9
				AND p.scope IN ('*','alias:' || m.alias_id::text))
			FOR SHARE OF a SKIP LOCKED
		) cand
		WHERE (SELECT fingerprint IS NULL AND NOT over_limit FROM policy)
		AND (SELECT (SELECT count(*) FROM spread_candidates) + (SELECT count(*) FROM healthy_candidates) < $3)
		AND EXISTS (SELECT 1 FROM accounts fa WHERE fa.enabled=TRUE AND (fa.last_sync_status IS NULL OR fa.last_sync_status<>'ok') AND ($6::bigint=0 OR fa.id=$6))
		AND m.state='available'
		AND ($6::bigint=0 OR m.account_id=$6)
		AND NOT EXISTS (SELECT 1 FROM spread_candidates sc WHERE sc.alias_id = m.alias_id)
		AND NOT EXISTS (SELECT 1 FROM healthy_candidates hc WHERE hc.alias_id = m.alias_id)
		ORDER BY m.alias_id LIMIT GREATEST(0, $3 - (SELECT count(*)::int FROM spread_candidates) - (SELECT count(*)::int FROM healthy_candidates))
		FOR UPDATE OF m SKIP LOCKED
	), candidates AS MATERIALIZED (
		SELECT alias_id, credential_version, account_id, api_key_hash FROM (
			SELECT alias_id, credential_version, account_id, api_key_hash, 0 AS prio FROM spread_candidates
			UNION ALL
			SELECT alias_id, credential_version, account_id, api_key_hash, 1 AS prio FROM healthy_candidates
			UNION ALL
			SELECT alias_id, credential_version, account_id, api_key_hash, 2 AS prio FROM fallback_candidates
		) combined ORDER BY prio, alias_id LIMIT $3
	), locked AS MATERIALIZED (
		SELECT *, pg_advisory_xact_lock(-alias_id) FROM candidates ORDER BY alias_id DESC
	)
	SELECT fingerprint,over_limit,COALESCE(alias_id,0),COALESCE(credential_version,0),COALESCE(account_id,0),api_key_hash
	FROM policy LEFT JOIN locked ON true`, clientID, input.RequestID, input.Count, nowTS,
		s.utcDayStartTimestamp(now), input.AccountID, input.GroupID, service, time.Now().UnixNano(),
		preferredIDs, preferredQuotas)
	if err != nil {
		return nil, false, nil, err
	}
	var previous sql.NullString
	var overLimit bool
	var batch poolCredentialBatch
	for rows.Next() {
		var id, version, accountID int64
		var oldKeyHash []byte
		if err := rows.Scan(&previous, &overLimit, &id, &version, &accountID, &oldKeyHash); err != nil {
			rows.Close()
			return nil, false, nil, err
		}
		if id != 0 {
			batch.ids = append(batch.ids, id)
			batch.versions = append(batch.versions, version)
			batch.accountIDs = append(batch.accountIDs, accountID)
			var keyCopy []byte
			if len(oldKeyHash) > 0 {
				keyCopy = append([]byte(nil), oldKeyHash...)
			}
			batch.oldKeys = append(batch.oldKeys, keyCopy)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, false, nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, false, nil, err
	}
	if previous.Valid {
		if previous.String != string(fingerprint) {
			return nil, false, nil, ErrPoolRequestConflict
		}
		leases, err := s.poolRequestLeasesTx(scopedCtx, tx, clientID, input.RequestID)
		return leases, false, nil, err
	}
	if overLimit {
		return nil, false, nil, ErrPoolQuotaExceeded
	}
	if len(batch.ids) != input.Count {
		// Mirror candidate eligibility, reversing only the publication filter.
		var busyID int64
		pubNowNano := time.Now().UnixNano()
		err := s.txQueryRowContext(scopedCtx, tx, `SELECT m.alias_id FROM pool_members m
			CROSS JOIN LATERAL (
				SELECT 1 FROM aliases al
				JOIN accounts a ON a.id=al.account_id
				WHERE al.id=m.alias_id
				AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')
				AND `+poolClaimableAliasSQL+`
				AND ($1::bigint=0 OR a.id=$1) AND ($2::bigint=0 OR al.group_id=$2)
				AND ($3::text='' OR NOT EXISTS (SELECT 1 FROM pool_intents pi WHERE pi.service=$3 AND pi.status='fulfilled'
					AND lower(trim(pi.address))=lower(trim(al.address))))
				AND EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$4
					AND p.scope IN ('*','alias:' || m.alias_id::text))
				FOR SHARE OF a SKIP LOCKED
			) cand
			WHERE m.state='available'
			AND ($1::bigint=0 OR m.account_id=$1)
			ORDER BY m.alias_id LIMIT 1
			FOR UPDATE OF m SKIP LOCKED`,
			input.AccountID, input.GroupID, service, pubNowNano).Scan(&busyID)
		if err == nil {
			return nil, false, nil, &PoolAliasPublishBusyError{AliasID: busyID}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil, err
		}

		// Lock-free early-stop probe: distinguish real exhaustion from transient
		// SKIP LOCKED contention caused by concurrent claims or account locks.
		var availableCount int
		err = s.txQueryRowContext(scopedCtx, tx, `SELECT count(*) FROM (
			SELECT 1 FROM pool_members m
			CROSS JOIN LATERAL (
				SELECT 1 FROM aliases al
				JOIN accounts a ON a.id=al.account_id
				WHERE al.id=m.alias_id
				AND NOT EXISTS (SELECT 1 FROM account_mailbox_settings ms WHERE ms.account_id=a.id AND ms.mailbox_type<>'icloud')
				AND `+poolClaimableAliasSQL+`
				AND ($1::bigint=0 OR a.id=$1) AND ($2::bigint=0 OR al.group_id=$2)
				AND ($3::text='' OR NOT EXISTS (SELECT 1 FROM pool_intents pi WHERE pi.service=$3 AND pi.status='fulfilled'
					AND lower(trim(pi.address))=lower(trim(al.address))))
				AND NOT EXISTS (SELECT 1 FROM credential_publish_leases p WHERE p.expires_at>$4
					AND p.scope IN ('*','alias:' || m.alias_id::text))
			) cand
			WHERE m.state='available'
			AND ($1::bigint=0 OR m.account_id=$1)
			LIMIT $5
		) t`, input.AccountID, input.GroupID, service, pubNowNano, input.Count).Scan(&availableCount)
		if err != nil {
			return nil, false, nil, err
		}
		if availableCount >= input.Count {
			_ = tx.Rollback()
			if picker != nil && input.AccountID == 0 && input.GroupID == 0 && service == "" && len(preferredIDs) > 0 {
				markMissedPreferredAccountsCold(picker, preferredIDs, batch.accountIDs, s.pickerNow())
			}
			return nil, true, preferredIDs, ErrPoolBusy
		}
		return nil, false, nil, ErrPoolEmpty
	}
	pubScopes := make([]string, len(batch.ids))
	for i, id := range batch.ids {
		pubScopes[i] = "alias:" + strconv.FormatInt(id, 10)
	}
	unlockLocal, busyScope := s.LockLocalPublishScopesForMutation(pubScopes)
	if busyScope != "" {
		busyID := batch.ids[0]
		if idStr, ok := strings.CutPrefix(busyScope, "alias:"); ok {
			if parsed, parseErr := strconv.ParseInt(idStr, 10, 64); parseErr == nil && parsed > 0 {
				busyID = parsed
			}
		}
		return nil, false, nil, &PoolAliasPublishBusyError{AliasID: busyID}
	}
	unlockLocalPub = unlockLocal
	if foreignBusy, foreignErr := s.checkForeignFastPathLeaseTx(scopedCtx, tx); foreignErr != nil {
		return nil, false, nil, foreignErr
	} else if foreignBusy {
		return nil, false, nil, &PoolAliasPublishBusyError{AliasID: batch.ids[0]}
	}
	if err := batch.issue(s); err != nil {
		return nil, false, nil, err
	}
	leaseIDs := make([]string, input.Count)
	for i := range leaseIDs {
		if leaseIDs[i], err = poolID(); err != nil {
			return nil, false, nil, err
		}
	}
	// Check publication leases in a new snapshot after all scope locks.
	// The RETURNING chain ties every issued lease to a successful rotation.
	args := append(batch.args(nowTS), leaseIDs, clientID, input.RequestID, string(fingerprint),
		timestamp(now.Add(time.Duration(input.TTLSeconds)*time.Second)), now.Format("2006-01-02"), time.Now().UnixNano(), project)
	rows, err = s.txQueryContext(scopedCtx, tx, `WITH busy AS MATERIALIZED (
		SELECT id FROM unnest($1::bigint[]) AS t(id) WHERE EXISTS (
			SELECT 1 FROM credential_publish_leases WHERE expires_at>$16
			AND scope IN ('*','alias:' || id::text)) LIMIT 1
	), request AS (
		INSERT INTO pool_requests(client_id,request_id,fingerprint,created_at)
		SELECT $11,$12,$13,$9 WHERE NOT EXISTS (SELECT 1 FROM busy) RETURNING client_id,request_id
	), eligible AS (
		SELECT al.id FROM aliases al JOIN accounts a ON a.id=al.account_id
		WHERE al.id=ANY($1) AND EXISTS (SELECT 1 FROM request) AND `+poolClaimableAliasSQL+`
	), `+rotatePoolBatchSQL+`, members AS (
		UPDATE pool_members m SET state='leased',updated_at=$9 FROM rotated r
		WHERE m.alias_id=r.id AND m.state='available' RETURNING m.alias_id,r.address
	), issued AS (
		INSERT INTO pool_leases(id,alias_id,address,client_id,request_id,state,lease_mode,created_at,expires_at,updated_at)
		SELECT t.lease_id,m.alias_id,m.address,q.client_id,q.request_id,'leased','exclusive',$9,$14,$9
		FROM members m JOIN unnest($1::bigint[],$10::text[]) AS t(id,lease_id) ON t.id=m.alias_id
		CROSS JOIN request q RETURNING *
	), stats AS (
		INSERT INTO pool_client_daily_stats(client_id,day_utc,stripe,claims_count)
		SELECT client_id,$15,(hashtext($12::text) & 31)::smallint,count(*) FROM issued GROUP BY client_id
		ON CONFLICT(client_id,day_utc,stripe) DO UPDATE
		SET claims_count=pool_client_daily_stats.claims_count+excluded.claims_count
	)
	SELECT id,alias_id,address,client_id,$17::text,request_id,state,lease_mode,created_at,expires_at,updated_at FROM issued
	UNION ALL SELECT '',id,'','','','','','',0,0,0 FROM busy ORDER BY 1`, args...)
	if err != nil {
		return nil, false, nil, err
	}
	result, err := collectBatchRows(rows, scanPoolLease)
	if err != nil {
		return nil, false, nil, err
	}
	if len(result) > 0 && result[0].ID == "" {
		return nil, false, nil, &PoolAliasPublishBusyError{AliasID: result[0].AliasID}
	}
	if len(result) != input.Count {
		return nil, false, nil, ErrPoolConflict
	}
	if intent != nil {
		if err := s.insertPoolIntentTx(scopedCtx, tx, *intent, result[0]); err != nil {
			return nil, false, nil, err
		}
	}
	// Double-Bump Commit Barrier: invalidate rotated aliases before AND after
	// Commit so concurrent cold reads cannot resurrect an old API key.
	if len(batch.ids) > 0 {
		s.InvalidateRotatedAliases(batch.ids, nil, batch.oldKeys, batch.keys)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, nil, err
	}
	if len(batch.ids) > 0 {
		s.InvalidateRotatedAliases(batch.ids, nil, batch.oldKeys, batch.keys)
	}
	if picker != nil {
		commitNow := s.pickerNow()
		picker.recordClaimedAt(batch.accountIDs, commitNow)
		if input.AccountID == 0 && input.GroupID == 0 && service == "" && len(preferredIDs) > 0 {
			markMissedPreferredAccountsCold(picker, preferredIDs, batch.accountIDs, commitNow)
		}
	}
	s.NotifyPoolMaintenance()
	return result, false, nil, nil
}

func markMissedPreferredAccountsCold(picker *poolAccountPicker, preferredIDs []int64, claimedAccountIDs []int64, now time.Time) {
	if picker == nil || len(preferredIDs) == 0 {
		return
	}
	hit := make(map[int64]struct{}, len(claimedAccountIDs))
	for _, id := range claimedAccountIDs {
		if id > 0 {
			hit[id] = struct{}{}
		}
	}
	for _, prefID := range preferredIDs {
		if _, ok := hit[prefID]; !ok {
			picker.markAccountColdAt(prefID, poolAccountPickerColdDuration, now)
		}
	}
}

type poolCredentialBatch struct {
	ids, versions, accountIDs      []int64
	ciphertexts, prefixes, clients []string
	oldKeys                        [][]byte
	keys, passwords, refresh       [][]byte
}

func (b *poolCredentialBatch) issue(s *Store) error {
	if s.credentialFactory == nil {
		return errors.New("pool requires credential issuer")
	}
	for i, id := range b.ids {
		version := b.versions[i] + 1
		m, err := s.credentialFactory(id, version)
		if err == nil {
			err = validateAliasCredentialMaterialVersion(m, version)
		}
		if err != nil {
			return fmt.Errorf("issue alias credentials: %w", err)
		}
		b.ciphertexts = append(b.ciphertexts, m.Ciphertext)
		b.keys = append(b.keys, m.APIKeyHash)
		b.prefixes = append(b.prefixes, m.APIKeyPrefix)
		b.passwords = append(b.passwords, m.IMAPPasswordHash)
		b.clients = append(b.clients, m.OAuthClientID)
		b.refresh = append(b.refresh, m.RefreshTokenHash)
	}
	return nil
}

func (b *poolCredentialBatch) args(now int64) []any {
	return []any{b.ids, b.versions, b.ciphertexts, b.keys, b.prefixes, b.passwords, b.clients, b.refresh, now}
}

const rotatePoolBatchSQL = `rotated AS (
	UPDATE aliases al SET credential_ciphertext=t.ciphertext,api_key_hash=t.key_hash,api_key_prefix=t.prefix,
		imap_password_hash=t.password_hash,oauth_client_id=t.client,refresh_token_hash=t.refresh,
		credential_version=t.version+1,credential_mode='v2',pool_track='exclusive',updated_at=$9
	FROM unnest($1::bigint[],$2::bigint[],$3::text[],$4::bytea[],$5::text[],$6::bytea[],$7::text[],$8::bytea[])
		AS t(id,version,ciphertext,key_hash,prefix,password_hash,client,refresh)
	JOIN eligible e ON e.id=t.id
	WHERE al.id=t.id AND al.credential_version=t.version AND al.pool_track IN ('unclaimed','exclusive') RETURNING al.id,al.address
), cleared AS (
	DELETE FROM pending_alias_api_keys WHERE alias_id IN (SELECT id FROM rotated)
)`

func (s *Store) rotatePoolAliasTx(ctx context.Context, tx *sql.Tx, alias domain.Alias) error {
	_, err := s.rotatePoolAliasMaterialTx(ctx, tx, alias)
	return err
}

func (s *Store) rotatePoolAliasMaterialTx(ctx context.Context, tx *sql.Tx, alias domain.Alias) (domain.AliasCredentialMaterial, error) {
	if s.credentialFactory == nil {
		return domain.AliasCredentialMaterial{}, errors.New("pool requires credential issuer")
	}
	material, err := s.installGeneratedAliasCredentialsTx(ctx, tx, alias.ID, alias.CredentialVersion+1, false)
	if err != nil {
		return domain.AliasCredentialMaterial{}, err
	}
	_, err = s.txExecContext(ctx, tx, `DELETE FROM pending_alias_api_keys WHERE alias_id=?`, alias.ID)
	return material, err
}

type poolLeaseActResult struct {
	lease              PoolLease
	accountID          int64
	oldKeyHash         []byte
	newKeyHash         []byte
	rotated            bool
	unlockLocalPublish func()
}

func (s *Store) ActPoolLease(ctx context.Context, id, clientID, action string, ttl int) (PoolLease, error) {
	if action != "commit" && action != "release" && action != "renew" && action != "expire" {
		return PoolLease{}, ErrPoolInput
	}
	if action == "renew" && (ttl < 60 || ttl > 86400) {
		return PoolLease{}, ErrPoolInput
	}
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	var res poolLeaseActResult
	defer func() {
		if res.unlockLocalPublish != nil {
			res.unlockLocalPublish()
		}
	}()
	tx, err := s.poolTx(scopedCtx)
	if err != nil {
		return PoolLease{}, err
	}
	defer tx.Rollback()
	res, err = s.actPoolLeaseTx(scopedCtx, tx, id, clientID, action, ttl)
	if err != nil {
		return res.lease, err
	}
	invalidateScope := func() {
		if res.rotated && res.lease.AliasID > 0 {
			s.InvalidateRotatedAliases(
				[]int64{res.lease.AliasID},
				[]int64{res.accountID},
				[][]byte{res.oldKeyHash},
				[][]byte{res.newKeyHash},
			)
		}
		if res.lease.ID != "" || res.lease.AliasID > 0 {
			s.InvalidatePoolLeaseScope(res.lease.ID, res.lease.AliasID)
		}
	}
	invalidateScope()
	if err := tx.Commit(); err != nil {
		return res.lease, err
	}
	invalidateScope()
	return res.lease, nil
}

// Account before lease matches batch commit and account deletion. Re-read
// lease state after waiting, including the orphaned and idempotent cases.
func (s *Store) lockPoolLeaseTx(ctx context.Context, tx *sql.Tx, id, clientID string, nowait bool) (PoolLease, error) {
	q := `SELECT a.id FROM accounts a JOIN aliases al ON al.account_id=a.id JOIN pool_leases l ON l.alias_id=al.id
		WHERE l.id=$1 AND ($2::text='' OR l.client_id=$2) FOR SHARE OF a`
	if nowait {
		q += " NOWAIT"
	}
	if _, err := s.txExecContext(ctx, tx, q, id, clientID); err != nil {
		return PoolLease{}, err
	}
	return scanPoolLease(s.txQueryRowContext(ctx, tx, poolLeaseSelect+` WHERE l.id=$1 AND ($2::text='' OR l.client_id=$2) FOR UPDATE OF l`, id, clientID))
}

func (s *Store) actPoolLeaseTx(ctx context.Context, tx *sql.Tx, id, clientID, action string, ttl int) (res poolLeaseActResult, retErr error) {
	defer func() {
		if retErr != nil && res.unlockLocalPublish != nil {
			res.unlockLocalPublish()
			res.unlockLocalPublish = nil
		}
	}()
	v, err := s.lockPoolLeaseTx(ctx, tx, id, clientID, action == "expire")
	if err != nil {
		return poolLeaseActResult{lease: v}, err
	}
	res = poolLeaseActResult{lease: v}
	now := s.now().UTC()
	// Empty client scope is reserved for the administrator action. Archiving
	// an orphan never makes its consumed address available for allocation.
	if action == "release" && clientID == "" && v.AliasID == 0 && (v.State == "used" || v.State == "retired") {
		if err := s.poolAliasRetirementOtherOwnerTx(ctx, tx, "", v.ID); err != nil {
			return res, err
		}
		if err := s.recordPoolConsumedAddressTx(ctx, tx, v.Address, v.ID, timestamp(v.UpdatedAt)); err != nil {
			return res, err
		}
		if v.State == "used" {
			result, err := s.txExecContext(ctx, tx, `UPDATE pool_leases SET state='retired',updated_at=? WHERE id=? AND COALESCE(alias_id,0)=0 AND state='used'`, timestamp(now), v.ID)
			if err != nil {
				return res, err
			}
			if err := requireAffected(result, "orphan pool lease"); err != nil {
				return res, ErrPoolClosed
			}
			v.State, v.UpdatedAt = "retired", now
			res.lease = v
		}
		return res, nil
	}
	if v.LeaseMode == PoolClientModeShared {
		switch action {
		case "commit":
			if v.State == "used" {
				return res, nil
			}
			return res, ErrPoolClosed
		case "renew":
			if v.State == "used" {
				return res, nil
			}
			return res, ErrPoolClosed
		case "expire":
			return res, ErrPoolClosed
		case "release":
			if v.State == "released" {
				return res, nil
			}
			if v.State != "used" && v.State != "leased" {
				return res, ErrPoolClosed
			}
			if _, err := s.txExecContext(ctx, tx, `UPDATE pool_leases SET state='released',updated_at=? WHERE id=?`, timestamp(now), v.ID); err != nil {
				return res, err
			}
			if v.AliasID > 0 {
				if _, err := s.txExecContext(ctx, tx, `DELETE FROM pool_project_aliases WHERE client_id=? AND alias_id=?`, v.ClientID, v.AliasID); err != nil {
					return res, err
				}
			}
			v.State, v.UpdatedAt = "released", now
			res.lease = v
			return res, nil
		}
	}
	if action == "release" && v.State == "released" || action == "commit" && v.State == "used" || action == "expire" && v.State == "expired" {
		if action == "commit" {
			if err := s.recordPoolConsumedAddressTx(ctx, tx, v.Address, v.ID, timestamp(v.UpdatedAt)); err != nil {
				return res, err
			}
		}
		return res, nil
	}
	if action == "expire" {
		if v.State != "leased" || now.Before(v.ExpiresAt) {
			return res, ErrPoolClosed
		}
	} else if v.State != "leased" || !now.Before(v.ExpiresAt) {
		return res, ErrPoolClosed
	}
	if v.AliasID == 0 {
		if action != "expire" && action != "release" {
			return res, ErrPoolClosed
		}
		v.State = "released"
		if action == "expire" {
			v.State = "expired"
		}
		v.UpdatedAt = now
		res.lease = v
		if _, err = s.txExecContext(ctx, tx, `UPDATE pool_leases SET state=?,updated_at=? WHERE id=?`, v.State, timestamp(now), v.ID); err != nil {
			return res, err
		}
		return res, nil
	}
	var accountID int64
	if err = s.txQueryRowContext(ctx, tx, `SELECT account_id FROM aliases WHERE id=?`, v.AliasID).Scan(&accountID); err != nil {
		if errors.Is(err, sql.ErrNoRows) && (action == "expire" || action == "release") {
			v.AliasID = 0
			v.State = "released"
			if action == "expire" {
				v.State = "expired"
			}
			v.UpdatedAt = now
			res.lease = v
			if _, updateErr := s.txExecContext(ctx, tx, `UPDATE pool_leases SET alias_id=NULL,state=?,updated_at=? WHERE id=?`, v.State, timestamp(now), v.ID); updateErr != nil {
				return res, updateErr
			}
			return res, nil
		}
		return res, err
	}
	res.accountID = accountID
	var accountEnabled bool
	if err = s.txQueryRowContext(ctx, tx, `SELECT enabled FROM accounts WHERE id=?`, accountID).Scan(&accountEnabled); err != nil {
		return res, err
	}
	alias, err := s.getAliasByIDTx(ctx, tx, v.AliasID)
	if err != nil {
		return res, err
	}
	memberState := "leased"
	pausedReason := ""
	switch action {
	case "commit":
		v.State = "used"
		memberState = "used"
	case "renew":
		v.ExpiresAt = now.Add(time.Duration(ttl) * time.Second)
	case "release", "expire":
		var shared bool
		if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM pool_project_aliases WHERE alias_id=?) OR EXISTS(SELECT 1 FROM pool_leases WHERE alias_id=? AND lease_mode='shared') OR EXISTS(SELECT 1 FROM aliases WHERE id=? AND pool_track='shared')`, alias.ID, alias.ID, alias.ID).Scan(&shared); err != nil {
			return res, err
		}
		if shared {
			// A shared mailbox must keep its OTP link when a pending lease closes.
			memberState = "paused"
			pausedReason = "shared_lease"
		} else {
			checkClient := ""
			scopes := []string{"alias:" + strconv.FormatInt(alias.ID, 10)}
			if action == "expire" {
				checkClient = v.ClientID
				scopes = append(scopes, "client:"+checkClient)
			}
			if err = s.lockPublishScopesTx(ctx, tx, scopes, true); err != nil {
				return res, err
			}
			unlockLocal, busyScope := s.LockLocalPublishScopesForMutation(scopes)
			if busyScope != "" {
				return res, &PoolAliasPublishBusyError{AliasID: alias.ID}
			}
			res.unlockLocalPublish = unlockLocal
			if activePub, pubErr := s.hasActiveAliasPublicationLeaseTx(ctx, tx, alias.ID, checkClient); pubErr != nil {
				return res, pubErr
			} else if activePub {
				return res, &PoolAliasPublishBusyError{AliasID: alias.ID}
			}
			material, rotErr := s.rotatePoolAliasMaterialTx(ctx, tx, alias)
			if rotErr != nil {
				return res, rotErr
			}
			res.rotated = true
			if len(alias.APIKeyHash) > 0 {
				res.oldKeyHash = append([]byte(nil), alias.APIKeyHash...)
			}
			if len(material.APIKeyHash) > 0 {
				res.newKeyHash = append([]byte(nil), material.APIKeyHash...)
			}
			memberState = "available"
			var consumed bool
			if err = s.txQueryRowContext(ctx, tx, `SELECT EXISTS(SELECT 1 FROM pool_consumed_addresses
				WHERE address_normalized=lower(trim(?))) OR EXISTS(SELECT 1 FROM pool_leases
				WHERE lease_mode='exclusive' AND lower(trim(address))=lower(trim(?)) AND state IN ('used','retiring','retired'))`, alias.Address, alias.Address).Scan(&consumed); err != nil {
				return res, err
			}
			if consumed {
				memberState = "paused"
				pausedReason = "consumed"
			}
		}
		v.State = "released"
		if action == "expire" {
			v.State = "expired"
		}
	}
	v.UpdatedAt = now
	res.lease = v
	if _, err = s.txExecContext(ctx, tx, `UPDATE pool_leases SET state=?,expires_at=?,updated_at=? WHERE id=?`, v.State, timestamp(v.ExpiresAt), timestamp(now), v.ID); err != nil {
		return res, err
	}
	if action == "commit" {
		if err := s.recordPoolConsumedAddressTx(ctx, tx, v.Address, v.ID, timestamp(now)); err != nil {
			return res, err
		}
	}
	memberTable := "pool_members"
	if !accountEnabled {
		memberTable = "pool_suspended_members"
	}
	var reasonAt int64
	if pausedReason != "" {
		reasonAt = timestamp(now)
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE `+memberTable+` SET state=?,updated_at=?,paused_reason=?,paused_reason_updated_at=? WHERE alias_id=?`, memberState, timestamp(now), pausedReason, reasonAt, v.AliasID); err != nil {
		return res, err
	}
	return res, nil
}
