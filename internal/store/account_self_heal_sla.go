package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type SelfHealSLAWindow struct {
	EvaluatedAccounts       int      `json:"evaluated_accounts"`
	EvaluationBasis         string   `json:"evaluation_basis"`
	TotalDeliverySamples    int      `json:"total_delivery_samples"`
	OnDemandDelayedSamples  int      `json:"on_demand_delayed_samples"`
	P95SyncDeliveryMS       *float64 `json:"p95_sync_delivery_ms"`
	AvailabilityPct         *float64 `json:"availability_pct"`
	P95DeliveryMS           *float64 `json:"p95_delivery_ms"`
	P95ArchiveLagMS         *float64 `json:"p95_archive_lag_ms,omitempty"`
	BackfillExcludedSamples int      `json:"backfill_excluded_samples"`
	SelfHealSuccessRatePct  *float64 `json:"self_heal_success_rate_pct"`
	DeliverySamples         int      `json:"delivery_samples"`
	CompletedProbes         int      `json:"completed_probes"`
	SampleCount             int      `json:"sample_count"`
	ExcludedSampleCount     int      `json:"excluded_sample_count"`
	SampleBasisZH           string   `json:"sample_basis_zh"`
	SampleBasisEN           string   `json:"sample_basis_en"`
}

type AccountSelfHealSLA struct {
	Windows           map[string]SelfHealSLAWindow `json:"windows"`
	StateCounts       map[string]int               `json:"state_counts"`
	Items             []AccountSelfHeal            `json:"items"`
	RecentTransitions []SelfHealTransition         `json:"recent_transitions"`
	GeneratedAt       time.Time                    `json:"generated_at"`
}

type selfHealSLAAccount struct {
	created     time.Time
	account     domain.Account
	enabled     bool
	transitions []SelfHealTransition
}

func (a *selfHealSLAAccount) healthyDelivery(internal, archived time.Time) bool {
	if !a.enabled || internal.Before(a.created) || archived.Sub(internal) > 30*time.Minute {
		return false
	}
	index := sort.Search(len(a.transitions), func(i int) bool {
		return a.transitions[i].CreatedAt.After(internal)
	})
	if index > 0 && a.transitions[index-1].ToState != "healthy" {
		return false
	}
	for _, tr := range a.transitions[index:] {
		if tr.CreatedAt.After(archived) {
			break
		}
		if tr.ToState != "healthy" {
			return false
		}
	}
	return true
}

// Reads one snapshot; visibility is applied before any samples or totals are accumulated.
func (s *Store) AccountSelfHealSLA(ctx context.Context, now time.Time, visible func(int64) bool, onDemandOnly bool) (AccountSelfHealSLA, error) {
	return s.accountSelfHealSLA(ctx, now, visible, map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}, true, onDemandOnly)
}

// AccountAvailability24h reads account durations without scanning archived mail.
func (s *Store) AccountAvailability24h(ctx context.Context, now time.Time, onDemandOnly bool) (SelfHealSLAWindow, error) {
	report, err := s.accountSelfHealSLA(ctx, now, func(int64) bool { return true }, map[string]time.Duration{"24h": 24 * time.Hour}, false, onDemandOnly)
	return report.Windows["24h"], err
}

func (s *Store) accountSelfHealSLA(ctx context.Context, now time.Time, visible func(int64) bool, windows map[string]time.Duration, delivery, onDemandOnly bool) (AccountSelfHealSLA, error) {
	result := AccountSelfHealSLA{Windows: map[string]SelfHealSLAWindow{}, StateCounts: map[string]int{"healthy": 0, "quarantined": 0, "probing": 0, "manual_required": 0}, Items: []AccountSelfHeal{}, RecentTransitions: []SelfHealTransition{}, GeneratedAt: now.UTC()}
	options := &sql.TxOptions{ReadOnly: true}
	options.Isolation = sql.LevelRepeatableRead
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	rows, err := s.txQueryContext(ctx, tx, `SELECT a.id,a.created_at,a.enabled,a.receive_mode,a.receiver_id,a.last_synced_at,COALESCE(h.state,'healthy'),COALESCE(h.consecutive_errors,0),COALESCE(h.probe_attempts,0),COALESCE(h.next_probe_at,0),COALESCE(h.last_probe_at,0),COALESCE(h.last_error_code,''),COALESCE(h.updated_at,a.created_at),a.email,COALESCE(a.last_sync_error,'') FROM accounts a LEFT JOIN account_self_heal h ON h.account_id=a.id ORDER BY a.id`)
	if err != nil {
		return result, err
	}
	accounts := map[int64]*selfHealSLAAccount{}
	for rows.Next() {
		var v AccountSelfHeal
		var created, next, last, updated int64
		var enabled bool
		var account domain.Account
		var lastSynced sql.NullInt64
		if err = rows.Scan(&v.AccountID, &created, &enabled, &account.ReceiveMode, &account.ReceiverID, &lastSynced, &v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode, &updated, &v.AccountEmail, &account.LastSyncError); err != nil {
			rows.Close()
			return result, err
		}
		if visible == nil || !visible(v.AccountID) {
			continue
		}
		v.NextProbeAt, v.LastProbeAt = batchTime(next), batchTime(last)
		v.UpdatedAt = timeFromTimestamp(updated)
		account.Enabled, account.CreatedAt, account.LastSyncedAt = enabled, timeFromTimestamp(created), timePtr(lastSynced)
		accounts[v.AccountID] = &selfHealSLAAccount{created: account.CreatedAt, enabled: enabled, account: account}
		result.Items = append(result.Items, v)
		if enabled {
			result.StateCounts[v.State]++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	week := now.Add(-24 * time.Hour)
	for _, duration := range windows {
		if start := now.Add(-duration); start.Before(week) {
			week = start
		}
	}
	// Recent archives can contain much older arrivals, so replay their full span.
	historyStart := week
	var earliest sql.NullInt64
	if delivery {
		if err := s.txQueryRowContext(ctx, tx, `SELECT MIN(m.internal_date) FROM archived_messages m JOIN accounts a ON a.id=m.account_id WHERE m.created_at>=? AND m.created_at<=? AND m.internal_date>0 AND m.internal_date<=m.created_at AND m.internal_date>=a.created_at`, timestamp(week), timestamp(now)).Scan(&earliest); err != nil {
			return result, err
		}
		if earliest.Valid && earliest.Int64 < timestamp(historyStart) {
			historyStart = timeFromTimestamp(earliest.Int64)
		}
	}
	rows, err = s.txQueryContext(ctx, tx, `SELECT t.id,t.account_id,t.from_state,t.to_state,t.reason_code,t.created_at,a.email FROM account_self_heal_transitions t JOIN accounts a ON a.id=t.account_id WHERE t.created_at<=? AND (t.created_at>=? OR t.id IN (SELECT MAX(id) FROM account_self_heal_transitions WHERE created_at<? GROUP BY account_id)) ORDER BY t.created_at,t.id`, timestamp(now), timestamp(historyStart), timestamp(historyStart))
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var v SelfHealTransition
		var at int64
		if err = rows.Scan(&v.ID, &v.AccountID, &v.FromState, &v.ToState, &v.ReasonCode, &at, &v.AccountEmail); err != nil {
			rows.Close()
			return result, err
		}
		if a := accounts[v.AccountID]; a != nil {
			v.CreatedAt = timeFromTimestamp(at)
			a.transitions = append(a.transitions, v)
			if !v.CreatedAt.Before(week) {
				result.RecentTransitions = append(result.RecentTransitions, v)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	delays := map[string][]float64{"24h": {}, "7d": {}}
	archiveLags := map[string][]float64{"24h": {}, "7d": {}}
	excluded := map[string]int{}
	delayed := map[string]int{}
	if delivery {
		rows, err = s.txQueryContext(ctx, tx, `SELECT account_id,internal_date,created_at FROM archived_messages WHERE created_at>=? AND created_at<=? AND internal_date>0 AND internal_date<=created_at`, timestamp(week), timestamp(now))
		if err != nil {
			return result, err
		}
		for rows.Next() {
			var id, internal, created int64
			if err = rows.Scan(&id, &internal, &created); err != nil {
				rows.Close()
				return result, err
			}
			a := accounts[id]
			if a == nil {
				continue
			}
			delay := float64(created-internal) / float64(time.Millisecond)
			live := a.healthyDelivery(timeFromTimestamp(internal), timeFromTimestamp(created))
			for name, duration := range windows {
				if created < timestamp(now.Add(-duration)) {
					continue
				}
				archiveLags[name] = append(archiveLags[name], delay)
				if onDemandOnly && time.Duration(created-internal) > 30*time.Minute {
					delayed[name]++
				}
				if live {
					delays[name] = append(delays[name], delay)
				} else {
					excluded[name]++
				}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return result, err
		}
	}
	for name, duration := range windows {
		var total, ready float64
		evaluated, enabledEvaluated, disabledEvaluated, createdInWindow := 0, 0, 0, 0
		success, completed := 0, 0
		windowStart := now.Add(-duration)
		for _, a := range accounts {
			if !a.enabled {
				disabledEvaluated++
				continue
			}
			start := windowStart
			fromCreation := false
			if a.created.After(start) {
				start = a.created
				fromCreation = true
			}
			if !start.Before(now) {
				continue
			}
			evaluated++
			enabledEvaluated++
			if fromCreation {
				createdInWindow++
			}
			state := "healthy"
			cursor := start
			for _, tr := range a.transitions {
				if !tr.CreatedAt.After(start) {
					state = tr.ToState
					continue
				}
				if state == "healthy" && a.enabled {
					ready += a.availableSeconds(cursor, tr.CreatedAt, onDemandOnly)
				}
				cursor = tr.CreatedAt
				state = tr.ToState
			}
			if state == "healthy" && a.enabled {
				ready += a.availableSeconds(cursor, now, onDemandOnly)
			}
			total += now.Sub(start).Seconds()
			for _, tr := range a.transitions {
				if tr.CreatedAt.Before(start) || tr.FromState != "probing" {
					continue
				}
				completed++
				if tr.ToState == "healthy" {
					success++
				}
			}
		}
		basisZH, basisEN := formatSLAAccountDurationBasis(name, delivery, len(delays[name]), evaluated, enabledEvaluated, disabledEvaluated, createdInWindow)
		w := SelfHealSLAWindow{EvaluatedAccounts: evaluated, EvaluationBasis: "account_online_duration", TotalDeliverySamples: len(archiveLags[name]), OnDemandDelayedSamples: delayed[name], DeliverySamples: len(delays[name]), BackfillExcludedSamples: excluded[name], CompletedProbes: completed, SampleCount: len(delays[name]), ExcludedSampleCount: excluded[name], SampleBasisZH: basisZH, SampleBasisEN: basisEN}
		if total > 0 {
			v := math.Round(10000*ready/total) / 100
			w.AvailabilityPct = &v
		}
		if completed > 0 {
			v := math.Round(10000*float64(success)/float64(completed)) / 100
			w.SelfHealSuccessRatePct = &v
		}
		if len(delays[name]) > 0 {
			sort.Float64s(delays[name])
			v := delays[name][int(math.Ceil(.95*float64(len(delays[name]))))-1]
			w.P95DeliveryMS = &v
			w.P95SyncDeliveryMS = &v
		}
		if len(archiveLags[name]) > 0 {
			sort.Float64s(archiveLags[name])
			v := archiveLags[name][int(math.Ceil(.95*float64(len(archiveLags[name]))))-1]
			w.P95ArchiveLagMS = &v
		}
		result.Windows[name] = w
	}
	if delivery {
		sort.Slice(result.RecentTransitions, func(i, j int) bool {
			a, b := result.RecentTransitions[i], result.RecentTransitions[j]
			if a.CreatedAt.Equal(b.CreatedAt) {
				return a.ID > b.ID
			}
			return a.CreatedAt.After(b.CreatedAt)
		})
		if len(result.RecentTransitions) > 50 {
			result.RecentTransitions = result.RecentTransitions[:50]
		}
	}
	return result, tx.Commit()
}

func formatSLAAccountDurationBasis(windowName string, delivery bool, delaySamples, evaluated, enabledCount, disabledCount, createdInWindow int) (string, string) {
	if evaluated <= 0 {
		return "仅统计观测窗口内完成同步且账号处于启用状态的样本",
			"Only completed sync samples from enabled accounts observed inside the window are counted"
	}
	winLabel := windowName
	if winLabel == "" {
		winLabel = "24h"
	}
	accountScopeZH := fmt.Sprintf("%d 个启用主号", evaluated)
	accountScopeEN := fmt.Sprintf("%d enabled accounts", evaluated)
	if disabledCount > 0 {
		accountScopeZH = fmt.Sprintf("%d 个启用主号（已排除 %d 个已停用主号）", evaluated, disabledCount)
		accountScopeEN = fmt.Sprintf("%d enabled accounts (%d disabled excluded)", evaluated, disabledCount)
	}
	startNoteZH := fmt.Sprintf("自窗口起点（近 %s）连续核计", winLabel)
	startNoteEN := fmt.Sprintf("measured from the %s window start", winLabel)
	if createdInWindow > 0 {
		if createdInWindow == evaluated {
			startNoteZH = "各账号均在窗口内创建，自各自创建时间起计"
			startNoteEN = "all created within window, each measured from its creation time"
		} else {
			startNoteZH = fmt.Sprintf("老账号自近 %s 窗口起点起计，%d 个窗口内新建账号自各自创建时间起计", winLabel, createdInWindow)
			startNoteEN = fmt.Sprintf("existing accounts measured from %s window start; %d newly created accounts measured from creation time", winLabel, createdInWindow)
		}
	}
	if !delivery {
		return fmt.Sprintf("按 %s 在线时长核计（%s）", accountScopeZH, startNoteZH),
			fmt.Sprintf("Evaluated across %s online duration (%s)", accountScopeEN, startNoteEN)
	}
	if delaySamples > 0 {
		return fmt.Sprintf("在线可用率按 %s 在线时长核计（%s）", accountScopeZH, startNoteZH),
			fmt.Sprintf("Availability evaluated across %s online duration (%s)", accountScopeEN, startNoteEN)
	}
	return fmt.Sprintf("窗口内无新入站延迟样本；在线可用率按 %s 在线时长核计（%s）", accountScopeZH, startNoteZH),
		fmt.Sprintf("No new inbound delivery samples in window; availability evaluated across %s online duration (%s)", accountScopeEN, startNoteEN)
}

// 按需收件及原生收件无同步错误时，空闲不扣除在线时长。
func (a *selfHealSLAAccount) availableSeconds(start, end time.Time, onDemandOnly bool) float64 {
	idleHealthy := strings.TrimSpace(a.account.LastSyncError) == "" && (onDemandOnly || a.account.ReceiveMode == domain.ReceiveModeNative)
	if domain.RequiresPeriodicMailboxSync(a.account) && !idleHealthy {
		last := a.created
		if a.account.LastSyncedAt != nil {
			last = *a.account.LastSyncedAt
		}
		until := last.Add(domain.MailboxSyncStaleAfter)
		if until.Before(end) {
			end = until
		}
	}
	return math.Max(0, end.Sub(start).Seconds())
}
