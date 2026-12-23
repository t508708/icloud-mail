package store

import (
	"context"
	"sort"
	"time"
)

// StandbyCapabilitySummary names only accounts contributing to a degraded state.
type StandbyCapabilitySummary struct {
	Status     string  `json:"status"`
	AccountIDs []int64 `json:"account_ids,omitempty"`
	ReasonCode string  `json:"reason_code,omitempty"`
}

func (s *Store) StandbyCapabilityStates(ctx context.Context, now time.Time) (map[string]string, error) {
	summaries, err := s.StandbyCapabilitySummaries(ctx, now)
	if err != nil {
		return nil, err
	}
	states := make(map[string]string, len(summaries))
	for key, summary := range summaries {
		states[key] = summary.Status
	}
	return states, nil
}

// StandbyCapabilitySummaries groups optional channels from one consistent read.
// Required and optional instances of a capability can coexist across accounts.
func (s *Store) StandbyCapabilitySummaries(ctx context.Context, now time.Time) (map[string]StandbyCapabilitySummary, error) {
	cutoff := deviceFirstMillis(now.Add(-72 * time.Hour))
	rows, err := s.queryContext(ctx, `SELECT cs.capability, cs.account_id, cs.status,
		CASE WHEN cs.status='ready' THEN COALESCE(NULLIF(cs.last_success_at, 0), cs.updated_at)
		ELSE cs.last_success_at END
		FROM capability_sessions cs JOIN accounts a ON a.id=cs.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id
		LEFT JOIN mail_receivers mr ON mr.id=a.receiver_id
		WHERE a.enabled=TRUE AND COALESCE(ms.mailbox_type,'icloud')='icloud'
		AND (a.receiver_id IS NULL OR (mr.owner_account_id=a.id AND mr.enabled=TRUE))
		AND cs.capability NOT IN ('store','icloud_plus')
		AND NOT (a.account_role='member' AND cs.capability IN ('account_web','icloud_web'))
		AND NOT ((cs.capability IN ('device_aps','gsa_native') AND a.receive_mode='apple_native')
		 OR (cs.capability='icloud_web' AND a.receive_mode='webmail')
		 OR (cs.capability='mail_receiver' AND a.receive_mode<>'none'))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type counts struct {
		fresh, ready, dormant  int
		last                   int64
		failed, stale, missing []int64
	}
	groups := make(map[string]*counts)
	for rows.Next() {
		var key, status string
		var id int64
		var last *int64
		if err := rows.Scan(&key, &id, &status, &last); err != nil {
			return nil, err
		}
		g := groups[key]
		if g == nil {
			g = &counts{}
			groups[key] = g
		}
		confirmed := int64(0)
		if last != nil {
			confirmed = *last
		}
		if status == "ready" {
			g.ready++
			g.last = max(g.last, confirmed)
			if confirmed >= cutoff {
				g.fresh++
			}
		}
		if status == "standby" {
			g.dormant++
		}
		switch status {
		case "action_required", "revoked", "backoff":
			g.failed = append(g.failed, id)
		case "ready":
			if confirmed > 0 && confirmed < cutoff {
				g.stale = append(g.stale, id)
			} else if confirmed <= 0 {
				g.missing = append(g.missing, id)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	result := make(map[string]StandbyCapabilitySummary, len(groups))
	for key, g := range groups {
		summary := StandbyCapabilitySummary{Status: "standby_unconfigured"}
		stale := len(g.stale) > 0 || (g.fresh == 0 && len(g.missing) > 0)
		switch {
		case len(g.failed) > 0 || stale:
			summary.Status = "standby_degraded"
			add := func(ids []int64, reason string) {
				if len(ids) == 0 {
					return
				}
				summary.AccountIDs = append(summary.AccountIDs, ids...)
				if summary.ReasonCode == "" {
					summary.ReasonCode = reason
				} else {
					summary.ReasonCode = "standby_multiple"
				}
			}
			add(g.failed, "standby_session_failed")
			if stale {
				add(g.stale, "standby_stale")
				add(g.missing, "standby_missing_timestamp")
			}
			sort.Slice(summary.AccountIDs, func(i, j int) bool { return summary.AccountIDs[i] < summary.AccountIDs[j] })
		case g.fresh > 0:
			summary.Status = "standby_ready"
		case g.dormant > 0:
			summary.Status = "standby"
		}
		result[key] = summary
	}
	return result, nil
}
