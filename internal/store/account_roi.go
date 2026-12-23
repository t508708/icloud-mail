package store

import (
	"context"
	"math"
	"time"
)

type AccountROI struct {
	AccountID                 int64      `json:"account_id"`
	Name                      string     `json:"name"`
	Email                     string     `json:"email"`
	MailboxType               string     `json:"mailbox_type"`
	AccountRole               string     `json:"account_role"`
	Enabled                   bool       `json:"enabled"`
	CreatedAt                 time.Time  `json:"created_at"`
	AgeDays                   float64    `json:"age_days"`
	TotalAliases              int        `json:"total_aliases"`
	ActiveAliases             int        `json:"active_aliases"`
	LifetimeCreatedCount      int        `json:"lifetime_created_count"`
	PoolAvailableCount        int        `json:"pool_available_count"`
	PoolLeasedCount           int        `json:"pool_leased_count"`
	PoolConsumedCount         int        `json:"pool_consumed_count"`
	TotalMessagesReceived     int        `json:"total_messages_received"`
	VerificationMessagesCount int        `json:"verification_messages_count"`
	MessagesLast7d            int        `json:"messages_last_7d"`
	LatestMessageAt           *time.Time `json:"latest_message_at"`
	CapabilitiesTotal         int        `json:"capabilities_total"`
	CapabilitiesReady         int        `json:"capabilities_ready"`
	AvailabilityPct           float64    `json:"availability_pct"`
	LastSyncStatus            string     `json:"last_sync_status"`
	CooldownActive            bool       `json:"cooldown_active"`
	CooldownUntil             *time.Time `json:"cooldown_until"`
	ThrottleCount             int64      `json:"throttle_count"`
	LastThrottledAt           *time.Time `json:"last_throttled_at"`
	ROIScore                  int        `json:"roi_score"`
	Disposition               string     `json:"disposition"`
	DispositionReason         string     `json:"disposition_reason"`
}

// ListAccountROI uses one statement; each joined aggregate has one row per owner.
func (s *Store) ListAccountROI(ctx context.Context, now time.Time) ([]AccountROI, error) {
	rows, err := s.queryContext(ctx, `WITH
 consumed AS (SELECT address_normalized address FROM pool_consumed_addresses),
 leases AS (SELECT lower(trim(address)) address, MAX(CASE WHEN state IN ('used','retiring','retired') THEN 1 ELSE 0 END) used, MAX(CASE WHEN state='leased' AND expires_at>? THEN 1 ELSE 0 END) leased FROM pool_leases GROUP BY lower(trim(address))),
 al AS (SELECT a.account_id, COUNT(*) total, SUM(CASE WHEN a.enabled AND COALESCE(a.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING' THEN 1 ELSE 0 END) active,
 SUM(CASE WHEN p.state='available' AND a.enabled AND COALESCE(a.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING' AND c.address IS NULL AND COALESCE(l.used,0)=0 AND COALESCE(l.leased,0)=0 THEN 1 ELSE 0 END) available,
 SUM(CASE WHEN l.leased=1 AND l.used=0 AND c.address IS NULL THEN 1 ELSE 0 END) leased,
 SUM(CASE WHEN c.address IS NOT NULL OR l.used=1 THEN 1 ELSE 0 END) consumed FROM aliases a LEFT JOIN pool_members p ON p.alias_id=a.id LEFT JOIN consumed c ON c.address=lower(trim(a.address))
 LEFT JOIN leases l ON l.address=lower(trim(a.address)) GROUP BY a.account_id),
 ev AS (SELECT account_id, COUNT(*) n FROM apple_alias_creation_events GROUP BY account_id),
 otp AS (SELECT message_id, MAX(CASE WHEN otp<>'' THEN 1 ELSE 0 END) hit FROM alias_messages GROUP BY message_id),
 mail AS (SELECT m.account_id,m.source_receiver_id,m.source_version,m.uid_validity,m.upstream_uid,m.internal_date at_ns, COALESCE(o.hit,0) hit FROM archived_messages m LEFT JOIN otp o ON o.message_id=m.id
 UNION ALL SELECT a.account_id,m.source_receiver_id,m.source_version,m.uid_validity,m.uid,m.internal_date,0 FROM latest_messages m JOIN aliases a ON a.id=m.alias_id),
 dedup AS (SELECT account_id,source_receiver_id,source_version,uid_validity,upstream_uid, MAX(at_ns) at_ns,MAX(hit) hit FROM mail GROUP BY account_id,source_receiver_id,source_version,uid_validity,upstream_uid),
 msg AS (SELECT account_id,COUNT(*) n,SUM(hit) hits,MAX(at_ns) latest,SUM(CASE WHEN at_ns>=? THEN 1 ELSE 0 END) recent FROM dedup GROUP BY account_id),
 cap AS (SELECT account_id,COUNT(*) n,SUM(CASE WHEN status IN ('ready','authenticated','online') THEN 1 ELSE 0 END) ready FROM capability_sessions GROUP BY account_id),
 pauses AS (SELECT account_id,until_at,throttle_count,last_throttled_at FROM apple_creation_cooldowns UNION ALL SELECT account_id,until_at,throttle_count,last_throttled_at FROM apple_creation_channel_cooldowns),
 cool AS (SELECT account_id,MAX(until_at) until_at,SUM(throttle_count) n,MAX(last_throttled_at) last_at FROM pauses GROUP BY account_id)
 SELECT a.id,a.name,a.email,COALESCE(ms.mailbox_type,'icloud'),a.account_role,a.enabled,a.created_at,a.last_sync_status,
 COALESCE(al.total,0),COALESCE(al.active,0),COALESCE(ev.n,0),COALESCE(al.available,0),COALESCE(al.leased,0),COALESCE(al.consumed,0),COALESCE(msg.n,0),COALESCE(msg.hits,0),COALESCE(msg.recent,0),COALESCE(msg.latest,0),COALESCE(cap.n,0),COALESCE(cap.ready,0),COALESCE(cool.until_at,0),COALESCE(cool.n,0),COALESCE(cool.last_at,0)
 FROM accounts a LEFT JOIN account_mailbox_settings ms ON ms.account_id=a.id LEFT JOIN al ON al.account_id=a.id LEFT JOIN ev ON ev.account_id=a.id LEFT JOIN msg ON msg.account_id=a.id
 LEFT JOIN cap ON cap.account_id=a.id LEFT JOIN cool ON cool.account_id=a.id ORDER BY CASE WHEN a.account_role='primary' THEN 0 ELSE 1 END,a.id`, now.UnixNano(), now.Add(-7*24*time.Hour).UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AccountROI, 0)
	for rows.Next() {
		var r AccountROI
		var created, latest, until, last int64
		if err := rows.Scan(&r.AccountID, &r.Name, &r.Email, &r.MailboxType, &r.AccountRole, &r.Enabled, &created, &r.LastSyncStatus,
			&r.TotalAliases, &r.ActiveAliases, &r.LifetimeCreatedCount, &r.PoolAvailableCount, &r.PoolLeasedCount, &r.PoolConsumedCount,
			&r.TotalMessagesReceived, &r.VerificationMessagesCount, &r.MessagesLast7d, &latest, &r.CapabilitiesTotal, &r.CapabilitiesReady,
			&until, &r.ThrottleCount, &last); err != nil {
			return nil, err
		}
		r.CreatedAt = timeFromTimestamp(created)
		r.AgeDays = math.Round(math.Max(0, now.Sub(r.CreatedAt).Hours()/24)*10) / 10
		r.LifetimeCreatedCount = max(r.TotalAliases, r.LifetimeCreatedCount)
		r.LatestMessageAt, r.LastThrottledAt, r.CooldownUntil = batchTime(latest), batchTime(last), batchTime(until)
		r.CooldownActive = until > now.UnixNano()
		if r.CapabilitiesTotal > 0 {
			r.AvailabilityPct = 100 * float64(r.CapabilitiesReady) / float64(r.CapabilitiesTotal)
		} else if r.Enabled {
			switch r.LastSyncStatus {
			case "ok":
				r.AvailabilityPct = 100
			case "":
				r.AvailabilityPct = 80
			}
		}
		failed := r.LastSyncStatus == "failed" || r.LastSyncStatus == "error"
		stability := r.AvailabilityPct * .3
		if r.CooldownActive {
			stability -= 10
		}
		if failed {
			stability -= 20
		}
		r.ROIScore = max(0, min(100, int(math.Round(float64(min(35, r.ActiveAliases+r.PoolAvailableCount+3*r.PoolConsumedCount+r.PoolLeasedCount))+float64(min(35, r.TotalMessagesReceived/5+2*r.MessagesLast7d+3*r.VerificationMessagesCount))+math.Max(0, stability)))))
		switch {
		case !r.Enabled || failed || (r.CapabilitiesTotal > 0 && r.CapabilitiesReady == 0):
			r.Disposition, r.DispositionReason = "action_required", accountROIRoleLabel(r.AccountRole)+"停用、同步失败或设备通道离线，建议执行设备体检"
		case r.CooldownActive:
			r.Disposition, r.DispositionReason = "throttled", "处于 Apple 创建冷却窗口，建议暂停高频建号"
		case now.Sub(r.CreatedAt) >= 72*time.Hour && r.MessagesLast7d == 0 && r.PoolLeasedCount == 0 && r.TotalMessagesReceived == 0:
			r.Disposition, r.DispositionReason = "idle", "账龄满 3 天且零收信零租用，建议补充入池或降频休眠"
		case r.ROIScore < 45:
			r.Disposition, r.DispositionReason = "low_yield", "综合产出与收信命中偏低，建议核实路由与号池配额"
		default:
			r.Disposition, r.DispositionReason = "healthy_core", "产出与收信健康稳定"
		}
		items = append(items, r)
	}
	return items, rows.Err()
}

func accountROIRoleLabel(role string) string {
	if role == "member" {
		return "子号"
	}
	return "主号"
}
