package store

import (
	"context"
	"time"
)

// AccountHealthSignals is internal input for the authorized HTTP projection.
// Ciphertexts never form part of the public account DTO.
type AccountHealthSignals struct {
	RiskState, RiskReasonCode, RiskReasonDetail         string
	AccountID                                           int64
	WebCiphertext, AccountCiphertext                    string
	WebState, AccountState, NativeStatus, SelfHealState string
	PendingChallenge, Cooldown, AutoLoginNeedsAction    bool
	CapabilityAbnormal                                  bool
	// CoreCapabilityAbnormal is restricted to capabilities on the
	// account's current receive path; an abnormal Store/iCloud+ (or a
	// superseded legacy web) capability must not condemn the whole
	// account (Muse wave13 item 0-3).
	CoreCapabilityAbnormal bool
	// CoreNonAccountWebCapabilityAbnormal excludes account_web from core
	// capability failure checks so idle on-demand web-only accounts are not
	// marked auth_invalid when apple_account naturally expires while silenced.
	CoreNonAccountWebCapabilityAbnormal bool
	AutoLoginEnabled                    bool
	AutoLoginCodeSource                 string
	AutoLoginCredentialsCiphertext      string
	AutoLoginAccountDemandedAt          *time.Time
	AliasCreationScheduleEnabled        bool
	LocalDeviceReady                    bool
	// LastArchivedAt is the newest archived_messages row for the
	// account; health uses it to detect silent archive stalls.
	LastArchivedAt  *time.Time
	APSCertNotAfter *time.Time
}

// ListAccountHealthSignals reads persisted signals without a page-size cap or
// mutating challenge/session state. Both timestamp units follow their tables.
func (s *Store) ListAccountHealthSignals(ctx context.Context, now time.Time) (map[int64]AccountHealthSignals, error) {
	return s.listAccountHealthSignals(ctx, now, nil, false)
}

// ListAccountHealthSignalsByIDs reads persisted health signals scoped to the
// requested account IDs. Empty or non-positive ID sets return an empty map
// without hitting the database.
func (s *Store) ListAccountHealthSignalsByIDs(ctx context.Context, now time.Time, accountIDs []int64) (map[int64]AccountHealthSignals, error) {
	if len(accountIDs) == 0 {
		return map[int64]AccountHealthSignals{}, nil
	}
	seen := make(map[int64]struct{}, len(accountIDs))
	ids := make([]int64, 0, len(accountIDs))
	for _, id := range accountIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return map[int64]AccountHealthSignals{}, nil
	}
	return s.listAccountHealthSignals(ctx, now, ids, true)
}

const accountHealthSignalsSelectPrefix = `SELECT a.id,
	 COALESCE(w.session_ciphertext,''),COALESCE(m.session_ciphertext,''),
	 COALESCE(w.refresh_state,''),COALESCE(m.refresh_state,''),
	 COALESCE(n.status,''),COALESCE(h.state,''),
	 EXISTS(SELECT 1 FROM auth_challenges c WHERE c.account_id=a.id AND c.status='pending' AND c.expires_at>?),
	 (EXISTS(SELECT 1 FROM apple_creation_cooldowns c WHERE c.account_id=a.id AND c.until_at>?) OR
	 EXISTS(SELECT 1 FROM apple_creation_channel_cooldowns c WHERE c.account_id=a.id AND c.until_at>?)),
	 EXISTS(SELECT 1 FROM account_auto_login_states als
	        WHERE als.account_id=a.id AND als.status='needs_action'
	          AND COALESCE(al.enabled, FALSE) AND als.config_revision=al.revision
	          AND (COALESCE(n.status,'')<>'authenticated'
	               OR (als.channel='icloud_web' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))='webmail'))),
	 CASE WHEN p.enabled=TRUE THEN p.cert_not_after ELSE 0 END,
 EXISTS(SELECT 1 FROM capability_sessions cs WHERE cs.account_id=a.id AND cs.status IN ('action_required','error','revoked','broken')),
 EXISTS(SELECT 1 FROM capability_sessions cs WHERE cs.account_id=a.id AND cs.status IN ('action_required','error','revoked','broken')
        AND (cs.capability IN ('gsa_native','native','device_aps')
             OR (cs.capability='mail_receiver' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))<>'none')
             OR (cs.capability='icloud_web' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))='webmail')
             OR (cs.capability='account_web' AND COALESCE(n.status,'')<>'authenticated'))),
 EXISTS(SELECT 1 FROM capability_sessions cs WHERE cs.account_id=a.id AND cs.status IN ('action_required','error','revoked','broken')
        AND (cs.capability IN ('gsa_native','native','device_aps')
             OR (cs.capability='mail_receiver' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))<>'none')
             OR (cs.capability='icloud_web' AND LOWER(BTRIM(COALESCE(a.receive_mode,'')))='webmail'))),
 am.max_created_at,
 COALESCE(al.enabled, FALSE),
 COALESCE(al.code_source, ''),
 COALESCE(al.credentials_ciphertext, ''),
 (SELECT als.demanded_at FROM account_auto_login_states als
  WHERE als.account_id=a.id AND als.channel='apple_account' AND als.config_revision=al.revision),
 EXISTS(SELECT 1 FROM alias_creation_schedules acs WHERE acs.account_id=a.id AND acs.enabled=TRUE),
 (COALESCE(p.enabled, FALSE) AND COALESCE(p.device_registered, FALSE) AND COALESCE(p.cert_not_after, 0)>? AND COALESCE(p.encrypted_payload,'')<>'')
 , COALESCE(rs.state,''), COALESCE(rs.reason_code,''), COALESCE(rs.reason_detail,'')
 FROM accounts a
 LEFT JOIN account_risk_states rs ON rs.account_id=a.id
	 LEFT JOIN apple_web_sessions w ON w.account_id=a.id
	 LEFT JOIN apple_account_sessions m ON m.account_id=a.id
	 LEFT JOIN apple_native_sessions n ON n.account_id=a.id
	 LEFT JOIN account_self_heal h ON h.account_id=a.id
	 LEFT JOIN apple_aps_devices p ON p.account_id=a.id
	 LEFT JOIN account_auto_login_configs al ON al.account_id=a.id`

const (
	accountHealthSignalsAllQuery = accountHealthSignalsSelectPrefix + `
	 LEFT JOIN LATERAL (SELECT created_at AS max_created_at FROM archived_messages
	                    WHERE account_id=a.id ORDER BY created_at DESC LIMIT 1) am ON TRUE`

	accountHealthSignalsByIDsQuery = accountHealthSignalsSelectPrefix + `
	 LEFT JOIN LATERAL (SELECT created_at AS max_created_at FROM archived_messages
	                    WHERE account_id=a.id ORDER BY created_at DESC LIMIT 1) am ON TRUE
	 WHERE a.id=ANY(?::bigint[])`
)

func (s *Store) listAccountHealthSignals(ctx context.Context, now time.Time, ids []int64, filterByIDs bool) (map[int64]AccountHealthSignals, error) {
	nowMS := now.UnixMilli()
	nowNS := timestamp(now)
	var (
		query string
		args  []any
	)
	if filterByIDs {
		query = accountHealthSignalsByIDsQuery
		args = []any{nowMS, nowNS, nowNS, nowNS, ids}
	} else {
		query = accountHealthSignalsAllQuery
		args = []any{nowMS, nowNS, nowNS, nowNS}
	}
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make(map[int64]AccountHealthSignals, len(ids))
	for rows.Next() {
		var item AccountHealthSignals
		var expiry, archivedMax, demandedAt *int64
		if err := rows.Scan(&item.AccountID, &item.WebCiphertext, &item.AccountCiphertext,
			&item.WebState, &item.AccountState, &item.NativeStatus, &item.SelfHealState,
			&item.PendingChallenge, &item.Cooldown, &item.AutoLoginNeedsAction, &expiry, &item.CapabilityAbnormal,
			&item.CoreCapabilityAbnormal, &item.CoreNonAccountWebCapabilityAbnormal, &archivedMax,
			&item.AutoLoginEnabled, &item.AutoLoginCodeSource, &item.AutoLoginCredentialsCiphertext,
			&demandedAt, &item.AliasCreationScheduleEnabled, &item.LocalDeviceReady, &item.RiskState, &item.RiskReasonCode, &item.RiskReasonDetail); err != nil {
			return nil, err
		}
		if expiry != nil && *expiry > 0 {
			value := timeFromTimestamp(*expiry)
			item.APSCertNotAfter = &value
		}
		if archivedMax != nil && *archivedMax > 0 {
			value := timeFromTimestamp(*archivedMax)
			item.LastArchivedAt = &value
		}
		if demandedAt != nil && *demandedAt > 0 {
			value := timeFromTimestamp(*demandedAt)
			item.AutoLoginAccountDemandedAt = &value
		}
		items[item.AccountID] = item
	}
	return items, rows.Err()
}
