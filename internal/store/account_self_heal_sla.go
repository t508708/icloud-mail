package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"icloud-api/internal/domain"
)

const (
	selfHealHealthyDeliveryMaxDelay = 30 * time.Minute
	selfHealSLACacheTTL             = 30 * time.Second
	selfHealSLACacheMaxEntries      = 32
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
	created             time.Time
	account             domain.Account
	enabled             bool
	nativeAuthenticated bool
	transitions         []SelfHealTransition
}

func (a *selfHealSLAAccount) healthyDelivery(internal, archived time.Time) bool {
	if !a.enabled || internal.Before(a.created) || archived.Sub(internal) > selfHealHealthyDeliveryMaxDelay {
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

type selfHealSLACacheKey struct {
	delivery     bool
	onDemandOnly bool
	windowsKey   string
	scopeSig     string
}

type selfHealSLACacheEntry struct {
	report       AccountSelfHealSLA
	cachedAt     time.Time
	storeNow     time.Time
	hasStoreNow  bool
	knownIDs     []int64
	visibleMask  []bool
	allVisible   bool
	cachedAtNano int64
}

type selfHealSLAFlight struct {
	done     chan struct{}
	cancel   context.CancelFunc
	waiters  int
	canceled bool
	entry    selfHealSLACacheEntry
	err      error
}

type selfHealSLACache struct {
	mu       sync.Mutex
	knownIDs []int64
	entries  map[selfHealSLACacheKey]selfHealSLACacheEntry
	flights  map[selfHealSLACacheKey]*selfHealSLAFlight
}

var selfHealSLACaches sync.Map // map[weak.Pointer[Store]]*selfHealSLACache

func (s *Store) selfHealSLACache() *selfHealSLACache {
	if s == nil {
		return nil
	}
	wp := weak.Make(s)
	if existing, ok := selfHealSLACaches.Load(wp); ok {
		return existing.(*selfHealSLACache)
	}
	created := &selfHealSLACache{
		entries: make(map[selfHealSLACacheKey]selfHealSLACacheEntry),
		flights: make(map[selfHealSLACacheKey]*selfHealSLAFlight),
	}
	actual, loaded := selfHealSLACaches.LoadOrStore(wp, created)
	if !loaded {
		runtime.AddCleanup(s, func(key weak.Pointer[Store]) {
			selfHealSLACaches.Delete(key)
		}, wp)
	}
	return actual.(*selfHealSLACache)
}

func (s *Store) slaStoreClock() (time.Time, bool) {
	if s == nil || s.now == nil {
		return time.Time{}, false
	}
	return s.now().UTC(), true
}

func isSLACacheFresh(entry selfHealSLACacheEntry, reqNow, storeNow time.Time, hasStoreNow bool) bool {
	delta := reqNow.Sub(entry.cachedAt)
	if delta < 0 || delta >= selfHealSLACacheTTL {
		return false
	}
	if entry.hasStoreNow && hasStoreNow {
		storeDelta := storeNow.Sub(entry.storeNow)
		if storeDelta < 0 || storeDelta >= selfHealSLACacheTTL {
			return false
		}
	}
	return true
}

func isSLAFlightReusable(entry selfHealSLACacheEntry, reqNow, storeNow time.Time, hasStoreNow bool) bool {
	// Allow tiny sub-second scheduling skew between concurrent callers in the same
	// singleflight wave while still rejecting deliberate clock rollbacks (>= 1s)
	// or stale windows (>= TTL).
	delta := reqNow.Sub(entry.cachedAt)
	if delta < -time.Second || delta >= selfHealSLACacheTTL {
		return false
	}
	if entry.hasStoreNow && hasStoreNow {
		storeDelta := storeNow.Sub(entry.storeNow)
		if storeDelta < -time.Second || storeDelta >= selfHealSLACacheTTL {
			return false
		}
	}
	return true
}

func formatSLAWindowsKey(windows map[string]time.Duration) string {
	if len(windows) == 0 {
		return ""
	}
	names := make([]string, 0, len(windows))
	for name := range windows {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for i, name := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(name)
		b.WriteByte('=')
		b.WriteString(strconv.FormatInt(int64(windows[name]), 10))
	}
	return b.String()
}

func computeSLAVisibilitySignature(knownIDs []int64, visible func(int64) bool, allVisibleHint bool) (sig string, known bool) {
	if allVisibleHint {
		return "*", true
	}
	if len(knownIDs) == 0 {
		return "cold", false
	}
	if visible == nil {
		return "none", true
	}
	allTrue := true
	anyTrue := false
	h := sha256.New()
	var buf [8]byte
	for _, id := range knownIDs {
		if visible(id) {
			anyTrue = true
			binary.LittleEndian.PutUint64(buf[:], uint64(id))
			_, _ = h.Write(buf[:])
		} else {
			allTrue = false
		}
	}
	if allTrue {
		return "all", true
	}
	if !anyTrue {
		return "none", true
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return "set:" + hex.EncodeToString(sum[:16]), true
}

func computeSLAMaskSignature(knownIDs []int64, mask []bool, allVisibleHint bool) string {
	if allVisibleHint {
		return "*"
	}
	if len(knownIDs) == 0 {
		return "empty"
	}
	allTrue := true
	anyTrue := false
	h := sha256.New()
	var buf [8]byte
	for i, id := range knownIDs {
		if i < len(mask) && mask[i] {
			anyTrue = true
			binary.LittleEndian.PutUint64(buf[:], uint64(id))
			_, _ = h.Write(buf[:])
		} else {
			allTrue = false
		}
	}
	if allTrue {
		return "all"
	}
	if !anyTrue {
		return "none"
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return "set:" + hex.EncodeToString(sum[:16])
}

func slaVisibilityMatches(knownIDs []int64, mask []bool, visible func(int64) bool, allVisibleHint bool) bool {
	if allVisibleHint {
		return true
	}
	for i, id := range knownIDs {
		want := i < len(mask) && mask[i]
		got := visible != nil && visible(id)
		if got != want {
			return false
		}
	}
	return true
}

func cloneFloat64Ptr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

func cloneTimePtr(v *time.Time) *time.Time {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}

func cloneAccountSelfHealSLA(src AccountSelfHealSLA) AccountSelfHealSLA {
	dst := AccountSelfHealSLA{
		Windows:           make(map[string]SelfHealSLAWindow, len(src.Windows)),
		StateCounts:       make(map[string]int, len(src.StateCounts)),
		Items:             make([]AccountSelfHeal, len(src.Items)),
		RecentTransitions: make([]SelfHealTransition, len(src.RecentTransitions)),
		GeneratedAt:       src.GeneratedAt,
	}
	for k, w := range src.Windows {
		w.P95SyncDeliveryMS = cloneFloat64Ptr(w.P95SyncDeliveryMS)
		w.AvailabilityPct = cloneFloat64Ptr(w.AvailabilityPct)
		w.P95DeliveryMS = cloneFloat64Ptr(w.P95DeliveryMS)
		w.P95ArchiveLagMS = cloneFloat64Ptr(w.P95ArchiveLagMS)
		w.SelfHealSuccessRatePct = cloneFloat64Ptr(w.SelfHealSuccessRatePct)
		dst.Windows[k] = w
	}
	for k, v := range src.StateCounts {
		dst.StateCounts[k] = v
	}
	for i, item := range src.Items {
		item.NextProbeAt = cloneTimePtr(item.NextProbeAt)
		item.LastProbeAt = cloneTimePtr(item.LastProbeAt)
		item.ProbeStartedAt = cloneTimePtr(item.ProbeStartedAt)
		dst.Items[i] = item
	}
	copy(dst.RecentTransitions, src.RecentTransitions)
	return dst
}

func (c *selfHealSLACache) storeEntryLocked(key selfHealSLACacheKey, entry selfHealSLACacheEntry, reqNow, storeNow time.Time, hasStoreNow bool) {
	if len(entry.knownIDs) > 0 {
		c.knownIDs = append(c.knownIDs[:0], entry.knownIDs...)
	}
	if len(c.entries) >= selfHealSLACacheMaxEntries {
		for k, existing := range c.entries {
			if !isSLACacheFresh(existing, reqNow, storeNow, hasStoreNow) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= selfHealSLACacheMaxEntries {
			var oldestKey selfHealSLACacheKey
			var oldestNano int64
			first := true
			for k, existing := range c.entries {
				if first || existing.cachedAtNano < oldestNano {
					oldestKey = k
					oldestNano = existing.cachedAtNano
					first = false
				}
			}
			if !first {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = entry
}

// Reads one snapshot; visibility is applied before any samples or totals are accumulated.
func (s *Store) AccountSelfHealSLA(ctx context.Context, now time.Time, visible func(int64) bool, onDemandOnly bool) (AccountSelfHealSLA, error) {
	return s.accountSelfHealSLACached(ctx, now, visible, map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour}, true, onDemandOnly, false)
}

// AccountAvailability24h reads account durations without scanning archived mail.
func (s *Store) AccountAvailability24h(ctx context.Context, now time.Time, onDemandOnly bool) (SelfHealSLAWindow, error) {
	report, err := s.accountSelfHealSLACached(ctx, now, func(int64) bool { return true }, map[string]time.Duration{"24h": 24 * time.Hour}, false, onDemandOnly, true)
	return report.Windows["24h"], err
}

func (s *Store) accountSelfHealSLA(ctx context.Context, now time.Time, visible func(int64) bool, windows map[string]time.Duration, delivery, onDemandOnly bool) (AccountSelfHealSLA, error) {
	return s.accountSelfHealSLACached(ctx, now, visible, windows, delivery, onDemandOnly, false)
}

func (s *Store) accountSelfHealSLACached(ctx context.Context, now time.Time, visible func(int64) bool, windows map[string]time.Duration, delivery, onDemandOnly, allVisibleHint bool) (AccountSelfHealSLA, error) {
	if err := ctx.Err(); err != nil {
		return AccountSelfHealSLA{}, err
	}
	reqNow := now.UTC()
	storeNow, hasStoreNow := s.slaStoreClock()
	cache := s.selfHealSLACache()
	if cache == nil {
		entry, err := s.computeAccountSelfHealSLA(ctx, reqNow, storeNow, hasStoreNow, visible, windows, delivery, onDemandOnly)
		if err != nil {
			return AccountSelfHealSLA{}, err
		}
		return cloneAccountSelfHealSLA(entry.report), nil
	}

	windowsKey := formatSLAWindowsKey(windows)

	cache.mu.Lock()
	knownSnapshot := append([]int64(nil), cache.knownIDs...)
	cache.mu.Unlock()

	scopeSig, knownScope := computeSLAVisibilitySignature(knownSnapshot, visible, allVisibleHint)
	key := selfHealSLACacheKey{
		delivery:     delivery,
		onDemandOnly: onDemandOnly,
		windowsKey:   windowsKey,
		scopeSig:     scopeSig,
	}

	cache.mu.Lock()
	if knownScope {
		if entry, ok := cache.entries[key]; ok &&
			isSLACacheFresh(entry, reqNow, storeNow, hasStoreNow) &&
			slaVisibilityMatches(entry.knownIDs, entry.visibleMask, visible, allVisibleHint) {
			cache.mu.Unlock()
			return cloneAccountSelfHealSLA(entry.report), nil
		}
	}
	if flight, ok := cache.flights[key]; ok && !flight.canceled {
		flight.waiters++
		cache.mu.Unlock()
		select {
		case <-flight.done:
			if flight.err != nil {
				return AccountSelfHealSLA{}, flight.err
			}
			if isSLAFlightReusable(flight.entry, reqNow, storeNow, hasStoreNow) &&
				slaVisibilityMatches(flight.entry.knownIDs, flight.entry.visibleMask, visible, allVisibleHint) {
				return cloneAccountSelfHealSLA(flight.entry.report), nil
			}
			// Scope or clock diverged from the in-flight leader; compute an isolated snapshot.
			entry, err := s.computeAccountSelfHealSLA(ctx, reqNow, storeNow, hasStoreNow, visible, windows, delivery, onDemandOnly)
			if err != nil {
				return AccountSelfHealSLA{}, err
			}
			actualKey := selfHealSLACacheKey{
				delivery:     delivery,
				onDemandOnly: onDemandOnly,
				windowsKey:   windowsKey,
				scopeSig:     computeSLAMaskSignature(entry.knownIDs, entry.visibleMask, allVisibleHint),
			}
			cache.mu.Lock()
			cache.storeEntryLocked(actualKey, entry, reqNow, storeNow, hasStoreNow)
			cache.mu.Unlock()
			return cloneAccountSelfHealSLA(entry.report), nil
		case <-ctx.Done():
			cache.mu.Lock()
			flight.waiters--
			if flight.waiters == 0 && !flight.canceled {
				flight.canceled = true
				if cache.flights[key] == flight {
					delete(cache.flights, key)
				}
				flight.cancel()
			}
			cache.mu.Unlock()
			return AccountSelfHealSLA{}, ctx.Err()
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.WithoutCancel(ctx))
	flight := &selfHealSLAFlight{
		done:    make(chan struct{}),
		cancel:  cancelLeader,
		waiters: 1,
	}
	cache.flights[key] = flight
	cache.mu.Unlock()

	go func() {
		completed := false
		defer func() {
			cancelLeader()
			cache.mu.Lock()
			if cache.flights[key] == flight {
				delete(cache.flights, key)
			}
			if !completed && flight.err == nil {
				flight.err = fmt.Errorf("self-heal sla computation aborted")
			}
			if completed && flight.err == nil && !flight.canceled {
				actualKey := selfHealSLACacheKey{
					delivery:     delivery,
					onDemandOnly: onDemandOnly,
					windowsKey:   windowsKey,
					scopeSig:     computeSLAMaskSignature(flight.entry.knownIDs, flight.entry.visibleMask, allVisibleHint),
				}
				cache.storeEntryLocked(actualKey, flight.entry, reqNow, storeNow, hasStoreNow)
			}
			cache.mu.Unlock()
			close(flight.done)
		}()
		flight.entry, flight.err = s.computeAccountSelfHealSLA(leaderCtx, reqNow, storeNow, hasStoreNow, visible, windows, delivery, onDemandOnly)
		completed = true
	}()

	select {
	case <-flight.done:
		if flight.err != nil {
			return AccountSelfHealSLA{}, flight.err
		}
		return cloneAccountSelfHealSLA(flight.entry.report), nil
	case <-ctx.Done():
		cache.mu.Lock()
		flight.waiters--
		if flight.waiters == 0 && !flight.canceled {
			flight.canceled = true
			if cache.flights[key] == flight {
				delete(cache.flights, key)
			}
			flight.cancel()
		}
		cache.mu.Unlock()
		return AccountSelfHealSLA{}, ctx.Err()
	}
}

type slaDeliveryWindowStats struct {
	total         int
	delayed       int
	live          int
	p95ArchiveLag *float64
	p95Delivery   *float64
}

func (s *Store) computeAccountSelfHealSLA(ctx context.Context, now, storeNow time.Time, hasStoreNow bool, visible func(int64) bool, windows map[string]time.Duration, delivery, onDemandOnly bool) (selfHealSLACacheEntry, error) {
	result := AccountSelfHealSLA{
		Windows:           map[string]SelfHealSLAWindow{},
		StateCounts:       map[string]int{"healthy": 0, "quarantined": 0, "probing": 0, "manual_required": 0},
		Items:             []AccountSelfHeal{},
		RecentTransitions: []SelfHealTransition{},
		GeneratedAt:       now.UTC(),
	}
	options := &sql.TxOptions{ReadOnly: true}
	options.Isolation = sql.LevelRepeatableRead
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return selfHealSLACacheEntry{}, err
	}
	defer tx.Rollback()

	rows, err := s.txQueryContext(ctx, tx, `SELECT a.id,a.created_at,a.enabled,a.receive_mode,a.receiver_id,a.last_synced_at,
		COALESCE(h.state,'healthy'),COALESCE(h.consecutive_errors,0),COALESCE(h.probe_attempts,0),
		COALESCE(h.next_probe_at,0),COALESCE(h.last_probe_at,0),COALESCE(h.last_error_code,''),
		COALESCE(h.updated_at,a.created_at),a.email,COALESCE(a.last_sync_error,''),
		COALESCE(a.last_sync_status,''),COALESCE(n.status,'')
		FROM accounts a
		LEFT JOIN account_self_heal h ON h.account_id=a.id
		LEFT JOIN apple_native_sessions n ON n.account_id=a.id
		ORDER BY a.id`)
	if err != nil {
		return selfHealSLACacheEntry{}, err
	}
	cols, colErr := rows.Columns()
	if colErr != nil {
		rows.Close()
		return selfHealSLACacheEntry{}, colErr
	}
	colCount := len(cols)
	accounts := map[int64]*selfHealSLAAccount{}
	knownIDs := make([]int64, 0, 64)
	visibleMask := make([]bool, 0, 64)
	visibleIDs := make([]int64, 0, 64)
	allVisible := true
	for rows.Next() {
		var v AccountSelfHeal
		var created, next, last, updated int64
		var enabled bool
		var account domain.Account
		var lastSynced sql.NullInt64
		var nativeStatus string
		switch {
		case colCount >= 17:
			err = rows.Scan(&v.AccountID, &created, &enabled, &account.ReceiveMode, &account.ReceiverID, &lastSynced,
				&v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode,
				&updated, &v.AccountEmail, &account.LastSyncError, &account.LastSyncStatus, &nativeStatus)
		case colCount == 16:
			err = rows.Scan(&v.AccountID, &created, &enabled, &account.ReceiveMode, &account.ReceiverID, &lastSynced,
				&v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode,
				&updated, &v.AccountEmail, &account.LastSyncError, &account.LastSyncStatus)
		default:
			err = rows.Scan(&v.AccountID, &created, &enabled, &account.ReceiveMode, &account.ReceiverID, &lastSynced,
				&v.State, &v.ConsecutiveErrors, &v.ProbeAttempts, &next, &last, &v.LastErrorCode,
				&updated, &v.AccountEmail, &account.LastSyncError)
		}
		if err != nil {
			rows.Close()
			return selfHealSLACacheEntry{}, err
		}
		knownIDs = append(knownIDs, v.AccountID)
		isVis := visible != nil && visible(v.AccountID)
		visibleMask = append(visibleMask, isVis)
		if !isVis {
			allVisible = false
			continue
		}
		visibleIDs = append(visibleIDs, v.AccountID)
		v.NextProbeAt, v.LastProbeAt = batchTime(next), batchTime(last)
		v.UpdatedAt = timeFromTimestamp(updated)
		account.ID = v.AccountID
		account.Enabled, account.CreatedAt, account.LastSyncedAt = enabled, timeFromTimestamp(created), timePtr(lastSynced)
		accounts[v.AccountID] = &selfHealSLAAccount{
			created:             account.CreatedAt,
			enabled:             enabled,
			nativeAuthenticated: nativeStatus == "authenticated",
			account:             account,
		}
		result.Items = append(result.Items, v)
		if enabled {
			result.StateCounts[v.State]++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return selfHealSLACacheEntry{}, err
	}

	week := now.Add(-24 * time.Hour)
	for _, duration := range windows {
		if start := now.Add(-duration); start.Before(week) {
			week = start
		}
	}
	// healthyDelivery excludes any archive with (archived - internal) > 30m, so
	// transitions older than (week - 30m) only need the latest state prior to that
	// boundary. This avoids scanning archived_messages for MIN(internal_date).
	historyStart := week
	if delivery {
		historyStart = week.Add(-selfHealHealthyDeliveryMaxDelay)
	}

	rows, err = s.txQueryContext(ctx, tx, `SELECT t.id,t.account_id,t.from_state,t.to_state,t.reason_code,t.created_at,a.email
		FROM account_self_heal_transitions t
		JOIN accounts a ON a.id=t.account_id
		WHERE t.created_at<=?
		  AND (t.created_at>=? OR t.id IN (SELECT MAX(id) FROM account_self_heal_transitions WHERE created_at<? GROUP BY account_id))
		ORDER BY t.created_at,t.id`, timestamp(now), timestamp(historyStart), timestamp(historyStart))
	if err != nil {
		return selfHealSLACacheEntry{}, err
	}
	for rows.Next() {
		var v SelfHealTransition
		var at int64
		if err = rows.Scan(&v.ID, &v.AccountID, &v.FromState, &v.ToState, &v.ReasonCode, &at, &v.AccountEmail); err != nil {
			rows.Close()
			return selfHealSLACacheEntry{}, err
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
		return selfHealSLACacheEntry{}, err
	}

	deliveryStats := make(map[string]slaDeliveryWindowStats, len(windows))
	if delivery && len(accounts) > 0 && len(windows) > 0 {
		unhealthyIDs := make([]int64, 0)
		for _, id := range visibleIDs {
			a := accounts[id]
			if a == nil || !a.enabled {
				continue
			}
			for _, tr := range a.transitions {
				if tr.ToState != "healthy" {
					unhealthyIDs = append(unhealthyIDs, id)
					break
				}
			}
		}
		deliveryStats, err = s.querySelfHealSLADeliveryStatsTx(ctx, tx, now, week, historyStart, windows, allVisible, visibleIDs, unhealthyIDs, onDemandOnly)
		if err != nil {
			return selfHealSLACacheEntry{}, err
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
		ds := deliveryStats[name]
		excludedCount := ds.total - ds.live
		if excludedCount < 0 {
			excludedCount = 0
		}
		basisZH, basisEN := formatSLAAccountDurationBasis(name, delivery, ds.live, evaluated, enabledEvaluated, disabledEvaluated, createdInWindow)
		w := SelfHealSLAWindow{
			EvaluatedAccounts:       evaluated,
			EvaluationBasis:         "account_online_duration",
			TotalDeliverySamples:    ds.total,
			OnDemandDelayedSamples:  ds.delayed,
			DeliverySamples:         ds.live,
			BackfillExcludedSamples: excludedCount,
			CompletedProbes:         completed,
			SampleCount:             ds.live,
			ExcludedSampleCount:     excludedCount,
			SampleBasisZH:           basisZH,
			SampleBasisEN:           basisEN,
		}
		if total > 0 {
			v := math.Round(10000*ready/total) / 100
			w.AvailabilityPct = &v
		}
		if completed > 0 {
			v := math.Round(10000*float64(success)/float64(completed)) / 100
			w.SelfHealSuccessRatePct = &v
		}
		if ds.p95Delivery != nil {
			v := *ds.p95Delivery
			w.P95DeliveryMS = &v
			vSync := *ds.p95Delivery
			w.P95SyncDeliveryMS = &vSync
		}
		if ds.p95ArchiveLag != nil {
			v := *ds.p95ArchiveLag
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
	if err := tx.Commit(); err != nil {
		return selfHealSLACacheEntry{}, err
	}
	return selfHealSLACacheEntry{
		report:       result,
		cachedAt:     now,
		storeNow:     storeNow,
		hasStoreNow:  hasStoreNow,
		knownIDs:     knownIDs,
		visibleMask:  visibleMask,
		allVisible:   allVisible,
		cachedAtNano: timestamp(now),
	}, nil
}

const (
	slaDeliveryAggregateSuffix = `
	windows_def AS (
		SELECT w.name, w.start_at
		FROM UNNEST(?::text[], ?::bigint[]) AS w(name, start_at)
	)
	SELECT
		w.name,
		COUNT(s.created_at),
		COUNT(s.created_at) FILTER (WHERE s.is_delayed),
		COUNT(s.created_at) FILTER (WHERE s.is_live),
		percentile_disc(0.95) WITHIN GROUP (ORDER BY s.delay_ms),
		percentile_disc(0.95) WITHIN GROUP (ORDER BY s.delay_ms) FILTER (WHERE s.is_live)
	FROM windows_def w
	LEFT JOIN samples s ON s.created_at >= w.start_at
	GROUP BY w.name`

	// Keep archived_messages references strictly within (created_at, account_id,
	// internal_date) so PostgreSQL satisfies all four SLA delivery queries with an
	// Index-Only Scan on archived_messages_created_at_sla_idx (zero heap fetches).
	slaDeliveryAllFastQuery = `WITH samples AS (
		SELECT
			m.created_at,
			(m.created_at - m.internal_date)::double precision / 1000000.0 AS delay_ms,
			(m.created_at - m.internal_date) > ? AS is_delayed,
			(a.enabled = TRUE AND m.internal_date >= a.created_at AND (m.created_at - m.internal_date) <= ?) AS is_live
		FROM archived_messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.created_at >= ? AND m.created_at <= ?
		  AND m.internal_date > 0 AND m.internal_date <= m.created_at
	),` + slaDeliveryAggregateSuffix

	slaDeliveryScopedFastQuery = `WITH samples AS (
		SELECT
			m.created_at,
			(m.created_at - m.internal_date)::double precision / 1000000.0 AS delay_ms,
			(m.created_at - m.internal_date) > ? AS is_delayed,
			(a.enabled = TRUE AND m.internal_date >= a.created_at AND (m.created_at - m.internal_date) <= ?) AS is_live
		FROM archived_messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.account_id = ANY(?::bigint[])
		  AND m.created_at >= ? AND m.created_at <= ?
		  AND m.internal_date > 0 AND m.internal_date <= m.created_at
	),` + slaDeliveryAggregateSuffix

	// Materialize the small per-account transition set once so correlated checks
	// per archived message never re-scan account_self_heal_transitions.
	slaDeliveryTransitionsCTE = `WITH scoped_transitions AS MATERIALIZED (
		SELECT t.account_id, t.created_at, t.id, t.to_state
		FROM account_self_heal_transitions t
		WHERE t.account_id = ANY(?::bigint[])
		  AND t.created_at <= ?
		  AND (t.created_at >= ? OR t.id IN (
		      SELECT MAX(id) FROM account_self_heal_transitions
		      WHERE account_id = ANY(?::bigint[]) AND created_at < ?
		      GROUP BY account_id
		  ))
	),
	`

	slaDeliveryLiveWithTransitionsExpr = `(
		a.enabled = TRUE
		AND m.internal_date >= a.created_at
		AND (m.created_at - m.internal_date) <= ?
		AND (
			NOT (m.account_id = ANY(?::bigint[]))
			OR (
				COALESCE((
					SELECT st.to_state
					FROM scoped_transitions st
					WHERE st.account_id = m.account_id AND st.created_at <= m.internal_date
					ORDER BY st.created_at DESC, st.id DESC
					LIMIT 1
				), 'healthy') = 'healthy'
				AND NOT EXISTS (
					SELECT 1
					FROM scoped_transitions st
					WHERE st.account_id = m.account_id
					  AND st.created_at > m.internal_date
					  AND st.created_at <= m.created_at
					  AND st.to_state <> 'healthy'
				)
			)
		)
	) AS is_live`

	slaDeliveryAllWithTransitionsQuery = slaDeliveryTransitionsCTE + `samples AS (
		SELECT
			m.created_at,
			(m.created_at - m.internal_date)::double precision / 1000000.0 AS delay_ms,
			(m.created_at - m.internal_date) > ? AS is_delayed,
			` + slaDeliveryLiveWithTransitionsExpr + `
		FROM archived_messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.created_at >= ? AND m.created_at <= ?
		  AND m.internal_date > 0 AND m.internal_date <= m.created_at
	),` + slaDeliveryAggregateSuffix

	slaDeliveryScopedWithTransitionsQuery = slaDeliveryTransitionsCTE + `samples AS (
		SELECT
			m.created_at,
			(m.created_at - m.internal_date)::double precision / 1000000.0 AS delay_ms,
			(m.created_at - m.internal_date) > ? AS is_delayed,
			` + slaDeliveryLiveWithTransitionsExpr + `
		FROM archived_messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.account_id = ANY(?::bigint[])
		  AND m.created_at >= ? AND m.created_at <= ?
		  AND m.internal_date > 0 AND m.internal_date <= m.created_at
	),` + slaDeliveryAggregateSuffix
)

func (s *Store) querySelfHealSLADeliveryStatsTx(
	ctx context.Context,
	tx *sql.Tx,
	now, week, historyStart time.Time,
	windows map[string]time.Duration,
	allVisible bool,
	visibleIDs, unhealthyIDs []int64,
	onDemandOnly bool,
) (map[string]slaDeliveryWindowStats, error) {
	windowNames := make([]string, 0, len(windows))
	for name := range windows {
		windowNames = append(windowNames, name)
	}
	sort.Strings(windowNames)
	windowStarts := make([]int64, len(windowNames))
	for i, name := range windowNames {
		windowStarts[i] = timestamp(now.Add(-windows[name]))
	}

	maxDelayNS := int64(selfHealHealthyDeliveryMaxDelay)
	weekNS := timestamp(week)
	nowNS := timestamp(now)
	historyStartNS := timestamp(historyStart)

	var (
		query string
		args  []any
	)
	switch {
	case len(unhealthyIDs) == 0 && allVisible:
		query = slaDeliveryAllFastQuery
		args = []any{maxDelayNS, maxDelayNS, weekNS, nowNS, windowNames, windowStarts}
	case len(unhealthyIDs) == 0 && !allVisible:
		query = slaDeliveryScopedFastQuery
		args = []any{maxDelayNS, maxDelayNS, visibleIDs, weekNS, nowNS, windowNames, windowStarts}
	case len(unhealthyIDs) > 0 && allVisible:
		query = slaDeliveryAllWithTransitionsQuery
		args = []any{unhealthyIDs, nowNS, historyStartNS, unhealthyIDs, historyStartNS, maxDelayNS, maxDelayNS, unhealthyIDs, weekNS, nowNS, windowNames, windowStarts}
	default:
		query = slaDeliveryScopedWithTransitionsQuery
		args = []any{unhealthyIDs, nowNS, historyStartNS, unhealthyIDs, historyStartNS, maxDelayNS, maxDelayNS, unhealthyIDs, visibleIDs, weekNS, nowNS, windowNames, windowStarts}
	}

	rows, err := s.txQueryContext(ctx, tx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	stats := make(map[string]slaDeliveryWindowStats, len(windowNames))
	for rows.Next() {
		var (
			name       string
			total      int
			delayed    int
			live       int
			p95Lag     sql.NullFloat64
			p95Deliver sql.NullFloat64
		)
		if err := rows.Scan(&name, &total, &delayed, &live, &p95Lag, &p95Deliver); err != nil {
			return nil, err
		}
		item := slaDeliveryWindowStats{
			total: total,
			live:  live,
		}
		if onDemandOnly {
			item.delayed = delayed
		}
		if p95Lag.Valid {
			v := p95Lag.Float64
			item.p95ArchiveLag = &v
		}
		if p95Deliver.Valid {
			v := p95Deliver.Float64
			item.p95Delivery = &v
		}
		stats[name] = item
	}
	return stats, rows.Err()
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

// 按需收件、原生收件已就绪或同步状态已恢复时，空闲及历史残留错误不扣除在线时长。
func (a *selfHealSLAAccount) availableSeconds(start, end time.Time, onDemandOnly bool) float64 {
	acct := a.account
	acct.ReceiveMode = domain.NormalizeReceiveMode(acct.ReceiveMode)
	if !domain.RequiresPeriodicMailboxSync(acct) {
		return math.Max(0, end.Sub(start).Seconds())
	}
	syncStatus := strings.ToLower(strings.TrimSpace(acct.LastSyncStatus))
	nativeReady := acct.ReceiveMode == domain.ReceiveModeNative && a.nativeAuthenticated
	hasActiveSyncError := false
	if !nativeReady && syncStatus != domain.SyncStatusOK {
		hasActiveSyncError = syncStatus == domain.SyncStatusError || strings.TrimSpace(acct.LastSyncError) != ""
	}
	idleHealthy := nativeReady || (!hasActiveSyncError && (onDemandOnly || acct.ReceiveMode == domain.ReceiveModeNative))
	if !idleHealthy {
		last := a.created
		if acct.LastSyncedAt != nil {
			last = *acct.LastSyncedAt
		}
		until := last.Add(domain.MailboxSyncStaleAfter)
		if until.Before(end) {
			end = until
		}
	}
	return math.Max(0, end.Sub(start).Seconds())
}
