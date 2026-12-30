package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"
	"weak"
)

const (
	governanceSummaryTTL    = 45 * time.Second
	governanceSummaryMaxAge = 2 * time.Minute
	governanceRefreshBudget = 30 * time.Second
)

type governanceSummaryFlight[T any] struct {
	done  chan struct{}
	value T
	err   error
}

type governanceSummaryCache[T any] struct {
	mu         sync.Mutex
	generation uint64
	value      T
	expires    time.Time
	flight     *governanceSummaryFlight[T]
}

func (c *governanceSummaryCache[T]) load(ctx context.Context, fetch func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	c.mu.Lock()
	if time.Now().Before(c.expires) {
		value := c.value
		c.mu.Unlock()
		return value, nil
	}
	stale := !c.expires.IsZero() && time.Now().Before(c.expires.Add(governanceSummaryMaxAge-governanceSummaryTTL))
	value := c.value
	flight := c.flight
	if flight == nil {
		gen := c.generation
		flight = &governanceSummaryFlight[T]{done: make(chan struct{})}
		c.flight = flight
		// A short HTTP deadline must not abort the shared refresh for other readers.
		refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), governanceRefreshBudget)
		go func() {
			defer cancel()
			value, err := fetch(refreshCtx)
			if err == nil {
				err = refreshCtx.Err()
			}
			c.mu.Lock()
			if err == nil && c.generation == gen {
				c.value = value
				c.expires = time.Now().Add(governanceSummaryTTL)
			}
			flight.value, flight.err = value, err
			if c.flight == flight {
				c.flight = nil
			}
			close(flight.done)
			c.mu.Unlock()
		}()
	}
	c.mu.Unlock()
	if stale {
		return value, nil
	}
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		return flight.value, flight.err
	}
}

type resourceGovernanceCache struct {
	archive governanceSummaryCache[ArchiveGovernanceSummary]
	pool    governanceSummaryCache[PublicPoolSLA]
}

func (c *resourceGovernanceCache) invalidateArchive() {
	c.archive.mu.Lock()
	c.archive.generation++
	c.archive.expires = time.Time{}
	c.archive.value = ArchiveGovernanceSummary{}
	c.archive.flight = nil
	c.archive.mu.Unlock()
}

func (s *Store) InvalidateArchiveGovernance() {
	s.resourceGovernanceCache().invalidateArchive()
	s.archiveUsageKnown.Store(false)
}

var resourceGovernanceCaches sync.Map

func (s *Store) resourceGovernanceCache() *resourceGovernanceCache {
	key := weak.Make(s)
	value, found := resourceGovernanceCaches.Load(key)
	if !found {
		value, found = resourceGovernanceCaches.LoadOrStore(key, &resourceGovernanceCache{})
		if !found {
			// The registry must not keep closed or discarded stores alive.
			runtime.AddCleanup(s, func(key weak.Pointer[Store]) {
				resourceGovernanceCaches.Delete(key)
			}, key)
		}
	}
	runtime.KeepAlive(s)
	return value.(*resourceGovernanceCache)
}

// EnforceMailArchiveRetention uses durable eviction intents and bounded keyset
// batches. A concurrent publication changes the content version and wins the CAS.
func (s *Store) EnforceMailArchiveRetention(ctx context.Context, days int, now time.Time) (count, freed int64, err error) {
	if days < 0 || days > 3650 {
		return 0, 0, fmt.Errorf("retention days must be between 0 and 3650")
	}
	if days == 0 || s.mailArchiveDir == "" {
		return 0, 0, nil
	}
	if err = s.reconcileArchiveEvictionIntents(ctx); err != nil {
		return
	}
	cutoff, cursor := timestamp(now.AddDate(0, 0, -days)), int64(0)
	for {
		rows, e := s.queryContext(ctx, `SELECT id,account_id,content_version,content_path,content_sha256,synced_at,content_bytes,
		 (SELECT COUNT(*) FROM alias_messages am WHERE am.message_id=m.id)
		 FROM archived_messages m WHERE content_state='available' AND internal_date<? AND id>? ORDER BY id LIMIT 128`, cutoff, cursor)
		if e != nil {
			return count, freed, e
		}
		type candidate struct {
			id, account, version, synced, size, links int64
			path, digest                              string
		}
		var batch []candidate
		for rows.Next() {
			var c candidate
			if e = rows.Scan(&c.id, &c.account, &c.version, &c.path, &c.digest, &c.synced, &c.size, &c.links); e != nil {
				break
			}
			batch = append(batch, c)
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			return count, freed, e
		}
		if len(batch) == 0 {
			return
		}
		for _, c := range batch {
			cursor = c.id
			staged, e := s.stageArchiveEvictionIntent(ctx, c.id, c.account, c.version, c.path, c.digest, c.synced, c.links)
			if e != nil {
				return count, freed, e
			}
			if !staged {
				continue
			}
			changed, e := s.finishArchiveEvictionIntent(ctx, c.id)
			if e != nil {
				return count, freed, e
			}
			if changed {
				count++
				freed += c.size
			}
		}
	}
}

type ArchiveGovernanceSummary struct {
	Configured        bool       `json:"configured"`
	MaxBytes          int64      `json:"max_bytes"`
	UsedBytes         int64      `json:"used_bytes"`
	UsagePct          float64    `json:"usage_pct"`
	RetentionDays     int        `json:"retention_days"`
	AvailableMessages int64      `json:"available_messages"`
	EvictedMessages   int64      `json:"evicted_messages"`
	OversizedMessages int64      `json:"oversized_messages"`
	MissingMessages   int64      `json:"missing_messages"`
	OldestAvailableAt *time.Time `json:"oldest_available_at"`
}

func (s *Store) ArchiveGovernance(ctx context.Context) (ArchiveGovernanceSummary, error) {
	r, err := s.resourceGovernanceCache().archive.load(ctx, s.archiveGovernance)
	if r.OldestAvailableAt != nil {
		at := *r.OldestAvailableAt
		r.OldestAvailableAt = &at
	}
	return r, err
}

func (s *Store) archiveGovernance(ctx context.Context) (ArchiveGovernanceSummary, error) {
	policy := s.mailArchivePolicySnapshot()
	r := ArchiveGovernanceSummary{Configured: s.mailArchiveDir != "", MaxBytes: policy.DiskLimitBytes, RetentionDays: policy.DiskRetentionDays}
	var availableBytes int64
	var oldest sql.NullInt64
	if err := s.queryRowContext(ctx, `SELECT
	 COALESCE(SUM(CASE WHEN content_state='available' THEN content_bytes ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN content_state='available' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN content_state='evicted' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN content_state='oversized' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN content_state='missing' THEN 1 ELSE 0 END),0),
	 MIN(CASE WHEN content_state='available' THEN internal_date ELSE NULL END) FROM archived_messages`).Scan(
		&availableBytes, &r.AvailableMessages, &r.EvictedMessages, &r.OversizedMessages, &r.MissingMessages, &oldest,
	); err != nil {
		return r, err
	}
	var quarantineBytes int64
	if err := s.queryRowContext(ctx, `SELECT COALESCE(SUM(raw_content_bytes),0) FROM unattributed_messages WHERE raw_content_path<>''`).Scan(&quarantineBytes); err != nil {
		return r, fmt.Errorf("read quarantined archive usage: %w", err)
	}
	r.UsedBytes = availableBytes + quarantineBytes
	if r.MaxBytes > 0 {
		r.UsagePct = math.Round(float64(r.UsedBytes)/float64(r.MaxBytes)*10000) / 100
	}
	if oldest.Valid {
		at := time.Unix(0, oldest.Int64).UTC()
		r.OldestAvailableAt = &at
	}
	return r, nil
}

type ClientResourceShare struct {
	OccupiedAliases     int64   `json:"occupied_aliases"`
	ArchivedMessages    int64   `json:"archived_messages"`
	ArchivedBytes       int64   `json:"archived_bytes"`
	StorageSharePct     float64 `json:"storage_share_pct"`
	ClientID            string  `json:"client_id"`
	ClientName          string  `json:"client_name"`
	Enabled             bool    `json:"enabled"`
	ActiveLeases        int64   `json:"active_leases"`
	SharedAliases       int64   `json:"shared_aliases"`
	ClaimedToday        int64   `json:"claimed_today"`
	Claims7d            int64   `json:"claims_7d"`
	Commits7d           int64   `json:"commits_7d"`
	WebhookDeliveries7d int64   `json:"webhook_deliveries_7d"`
	ActivityUnits7d     int64   `json:"activity_units_7d"`
	CostSharePct        float64 `json:"cost_share_pct"`
}

type PoolUsageSnapshot struct {
	ClientResourceShare
	RatePerMinute            int   `json:"rate_per_minute"`
	MaxConcurrentLeases      int   `json:"max_concurrent_leases"`
	DailyClaimQuota          int   `json:"daily_claim_quota"`
	TotalCommitted           int64 `json:"total_committed"`
	WebhookConfigured        bool  `json:"webhook_configured"`
	ClaimsInWindow           int64 `json:"claims_in_window"`
	CommitsInWindow          int64 `json:"commits_in_window"`
	ReleasesInWindow         int64 `json:"releases_in_window"`
	WebhookDeliveredInWindow int64 `json:"webhook_delivered_in_window"`
	WebhookFailedInWindow    int64 `json:"webhook_failed_in_window"`
	WebhookDeliveries24h     int64 `json:"webhook_deliveries_24h"`
	WebhookFailed24h         int64 `json:"webhook_failed_24h"`
	// QuotaOccupiedLeases counts leases the way the claim path
	// enforces the concurrent-lease limit: state='used' plus
	// unexpired 'leased'. ActiveLeases (display) counts only the
	// latter; the two must not be conflated.
	QuotaOccupiedLeases int64 `json:"quota_occupied_leases"`
}

// PoolResourceUsage performs a fixed number of grouped queries for all projects.
// A client filter also bounds the public quota query to the authenticated project.
func (s *Store) PoolResourceUsage(ctx context.Context, clientID string, days int, now time.Time) ([]PoolUsageSnapshot, error) {
	if days < 1 || days > 90 {
		return nil, ErrPoolInput
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	window := today.AddDate(0, 0, 1-days)
	week := today.AddDate(0, 0, -6)
	earliest := window
	if week.Before(earliest) {
		earliest = week
	}
	rows, err := s.queryContext(ctx, `SELECT id,project,enabled,request_rate,active_lease_limit,daily_claim_limit,
	 webhook_enabled AND webhook_url<>'' AND webhook_secret_ciphertext<>'' FROM pool_clients WHERE deleted_at=0 AND (?='' OR id=?) ORDER BY id`, clientID, clientID)
	if err != nil {
		return nil, err
	}
	items := make([]PoolUsageSnapshot, 0)
	positions := map[string]int{}
	for rows.Next() {
		var r PoolUsageSnapshot
		if err = rows.Scan(&r.ClientID, &r.ClientName, &r.Enabled, &r.RatePerMinute, &r.MaxConcurrentLeases, &r.DailyClaimQuota, &r.WebhookConfigured); err != nil {
			break
		}
		positions[r.ClientID] = len(items)
		items = append(items, r)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, err
	}
	type aggregate struct {
		query string
		args  []any
		apply func(*PoolUsageSnapshot, []int64)
	}
	queries := []aggregate{
		{`SELECT l.client_id,COUNT(DISTINCT l.alias_id) FROM pool_leases l
 JOIN aliases al ON al.id=l.alias_id
 WHERE l.state IN ('used','leased') AND (?='' OR l.client_id=?) GROUP BY l.client_id`,
			[]any{clientID, clientID}, func(r *PoolUsageSnapshot, v []int64) { r.OccupiedAliases = v[0] }},
		{`WITH client_aliases AS (
 SELECT client_id,alias_id FROM pool_project_aliases WHERE (?='' OR client_id=?)
 UNION
 SELECT client_id,alias_id FROM pool_leases WHERE state IN ('used','leased') AND (?='' OR client_id=?)
 ), client_messages AS (
 SELECT DISTINCT ca.client_id,am.message_id FROM client_aliases ca
 JOIN alias_messages am ON am.alias_id=ca.alias_id
 ) SELECT cm.client_id,COUNT(*),
 COALESCE(SUM(CASE WHEN m.content_state='available' THEN m.content_bytes ELSE 0 END),0)
 FROM client_messages cm JOIN archived_messages m ON m.id=cm.message_id GROUP BY cm.client_id`,
			[]any{clientID, clientID, clientID, clientID}, func(r *PoolUsageSnapshot, v []int64) {
				r.ArchivedMessages, r.ArchivedBytes = v[0], v[1]
			}},
		{`WITH consumption AS (
 SELECT first_lease_id,MIN(consumed_at) committed_at FROM pool_consumed_addresses GROUP BY first_lease_id
 ), lease_activity AS (
 SELECT l.*,COALESCE(c.committed_at,l.updated_at) committed_at
 FROM pool_leases l LEFT JOIN consumption c ON c.first_lease_id=l.id)
 SELECT client_id,
		 SUM(CASE WHEN state='leased' AND expires_at>? THEN 1 ELSE 0 END),
		 SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),
		 SUM(CASE WHEN state IN ('used','retiring','retired') THEN 1 ELSE 0 END),
		 SUM(CASE WHEN state IN ('used','retiring','retired') AND committed_at>=? AND committed_at<=? THEN 1 ELSE 0 END),
		 SUM(CASE WHEN state='released' AND updated_at>=? THEN 1 ELSE 0 END),
		 SUM(CASE WHEN state IN ('used','retiring','retired') AND committed_at>=? AND committed_at<=? THEN 1 ELSE 0 END),
 SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),
 SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END)
		 FROM lease_activity WHERE created_at<=? AND (?='' OR client_id=?) GROUP BY client_id`,
			[]any{timestamp(now), timestamp(today), timestamp(window), timestamp(now), timestamp(window), timestamp(week), timestamp(now), timestamp(window), timestamp(week), timestamp(now), clientID, clientID},
			func(r *PoolUsageSnapshot, v []int64) {
				r.ActiveLeases = v[0]
				r.ClaimedToday = v[1]
				r.TotalCommitted = v[2]
				r.CommitsInWindow = v[3]
				r.ReleasesInWindow = v[4]
				r.Commits7d = v[5]
				r.ClaimsInWindow = v[6]
				r.Claims7d = v[7]
			}},
		{`SELECT client_id,COUNT(*) FROM pool_leases WHERE lease_mode='shared' AND state='used' AND (?='' OR client_id=?) GROUP BY client_id`, []any{clientID, clientID}, func(r *PoolUsageSnapshot, v []int64) { r.SharedAliases = v[0] }},
		{`SELECT client_id,
		 SUM(CASE WHEN day_utc>=? THEN claims_count ELSE 0 END),
		 SUM(CASE WHEN day_utc>=? THEN claims_count ELSE 0 END),
		 SUM(CASE WHEN day_utc>=? THEN webhook_delivered ELSE 0 END),
		 SUM(CASE WHEN day_utc>=? THEN webhook_failed ELSE 0 END),
		 SUM(CASE WHEN day_utc>=? THEN webhook_delivered + webhook_failed ELSE 0 END)
		 FROM pool_client_daily_stats WHERE day_utc>=? AND day_utc<=? AND (?='' OR client_id=?) GROUP BY client_id`,
			[]any{window.Format("2006-01-02"), week.Format("2006-01-02"), window.Format("2006-01-02"), window.Format("2006-01-02"), week.Format("2006-01-02"), earliest.Format("2006-01-02"), today.Format("2006-01-02"), clientID, clientID},
			func(r *PoolUsageSnapshot, v []int64) {
				r.ClaimsInWindow = max(r.ClaimsInWindow, v[0])
				r.Claims7d = max(r.Claims7d, v[1])
				r.WebhookDeliveredInWindow = max(r.WebhookDeliveredInWindow, v[2])
				r.WebhookFailedInWindow = max(r.WebhookFailedInWindow, v[3])
				r.WebhookDeliveries7d = max(r.WebhookDeliveries7d, v[4])
			}},
		{`SELECT client_id,
		 SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),
		 SUM(CASE WHEN created_at>=? AND status='failed' THEN 1 ELSE 0 END),
 SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),
 SUM(CASE WHEN created_at>=? AND status='delivered' THEN 1 ELSE 0 END),
 SUM(CASE WHEN created_at>=? AND status='failed' THEN 1 ELSE 0 END)
		 FROM pool_webhook_deliveries WHERE created_at>=? AND created_at<=? AND event_type NOT IN ('webhook.test','webhook.ping') AND (?='' OR client_id=?) GROUP BY client_id`, []any{timestamp(now.Add(-24 * time.Hour)), timestamp(now.Add(-24 * time.Hour)), timestamp(week), timestamp(window), timestamp(window), timestamp(earliest), timestamp(now), clientID, clientID}, func(r *PoolUsageSnapshot, v []int64) {
			r.WebhookDeliveries24h = v[0]
			r.WebhookFailed24h = v[1]
			r.WebhookDeliveries7d = max(r.WebhookDeliveries7d, v[2])
			r.WebhookDeliveredInWindow = max(r.WebhookDeliveredInWindow, v[3])
			r.WebhookFailedInWindow = max(r.WebhookFailedInWindow, v[4])
		}},
	}
	for _, q := range queries {
		rows, err = s.queryContext(ctx, q.query, q.args...)
		if err != nil {
			return nil, err
		}
		columns, e := rows.Columns()
		if e != nil {
			rows.Close()
			return nil, e
		}
		for rows.Next() {
			var id string
			v := make([]int64, len(columns)-1)
			dest := []any{&id}
			for i := range v {
				dest = append(dest, &v[i])
			}
			if err = rows.Scan(dest...); err != nil {
				break
			}
			if i, ok := positions[id]; ok {
				q.apply(&items[i], v)
			}
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	quotaRows, quotaErr := s.queryContext(ctx, `SELECT client_id, COUNT(*) FROM pool_leases
	 WHERE (state='used' OR (state='leased' AND expires_at>?)) AND (?='' OR client_id=?) GROUP BY client_id`, timestamp(now), clientID, clientID)
	if quotaErr != nil {
		return nil, quotaErr
	}
	quotaByClient := make(map[string]int64)
	for quotaRows.Next() {
		var id string
		var n int64
		if err := quotaRows.Scan(&id, &n); err != nil {
			_ = quotaRows.Close()
			return nil, err
		}
		quotaByClient[id] = n
	}
	if err := quotaRows.Err(); err != nil {
		_ = quotaRows.Close()
		return nil, err
	}
	if err := quotaRows.Close(); err != nil {
		return nil, err
	}
	for i := range items {
		items[i].QuotaOccupiedLeases = quotaByClient[items[i].ClientID]
	}
	var archiveBytes int64
	if err := s.queryRowContext(ctx, `SELECT COALESCE(SUM(content_bytes),0) FROM archived_messages WHERE content_state='available'`).Scan(&archiveBytes); err != nil {
		return nil, err
	}
	// Each project's share uses the complete archive, including filtered requests.
	if archiveBytes > 0 {
		for i := range items {
			items[i].StorageSharePct = math.Round(float64(items[i].ArchivedBytes)/float64(archiveBytes)*10000) / 100
		}
	}
	var total int64
	for i := range items {
		r := &items[i]
		// Activity units are a 7-day flow: exactly the three activities
		// the governance header names. The old formula added all-time
		// stocks (active-occupied x10, shared x2), which produced
		// 92,130 units for a project whose 7-day claims, commits and
		// webhook deliveries were all zero.
		r.ActivityUnits7d = r.Claims7d + r.Commits7d + r.WebhookDeliveries7d
		total += r.ActivityUnits7d
	}
	if total > 0 {
		for i := range items {
			items[i].CostSharePct = math.Round(float64(items[i].ActivityUnits7d)/float64(total)*10000) / 100
		}
	}
	return items, nil
}

type PublicPoolSLA struct {
	LeasingCount          int64   `json:"leasing_count"`
	UsedCount             int64   `json:"used_count"`
	TotalLeaseRecords     int64   `json:"total_lease_records"`
	AvailableAliases      int64   `json:"available_aliases"`
	ActiveLeases          int64   `json:"active_leases"`
	EnrolledAliases       int64   `json:"enrolled_aliases"`
	InPoolClaimed         int64   `json:"in_pool_claimed"`
	InPoolUsed            int64   `json:"in_pool_used"`
	PausedAliases         int64   `json:"paused_aliases"`
	SuspendedAliases      int64   `json:"suspended_aliases"`
	Claims24h             int64   `json:"claims_24h"`
	Claims7d              int64   `json:"claims_7d"`
	Claims30d             int64   `json:"claims_30d"`
	Messages24h           int64   `json:"messages_24h"`
	OTP24h                int64   `json:"otp_24h"`
	WebhookEnabledClients int64   `json:"webhook_enabled_clients"`
	WebhookDeliveries24h  int64   `json:"webhook_deliveries_24h"`
	WebhookSuccessRate24h float64 `json:"webhook_success_rate_24h"`
	PoolTotalAliases      int64   `json:"pool_total_aliases"`
	PoolUsedAliases       int64   `json:"pool_used_aliases"`
	PoolAvailableAliases  int64   `json:"pool_available_aliases"`
	PoolUtilizationPct    float64 `json:"pool_utilization_pct"`
}

func (s *Store) PublicPoolStatus(ctx context.Context, now time.Time) (PublicPoolSLA, error) {
	return s.resourceGovernanceCache().pool.load(ctx, func(refreshCtx context.Context) (PublicPoolSLA, error) {
		return s.publicPoolStatus(refreshCtx, now)
	})
}

func (s *Store) publicPoolStatus(ctx context.Context, now time.Time) (r PublicPoolSLA, err error) {
	now = now.UTC()
	err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_members m JOIN aliases al ON al.id=m.alias_id JOIN accounts a ON a.id=al.account_id
	 WHERE m.state='available' AND `+poolClaimableAliasSQL+` AND NOT EXISTS(SELECT 1 FROM pool_leases l WHERE l.alias_id=m.alias_id AND (l.state='used' OR (l.state='leased' AND l.expires_at>?)))`, timestamp(now)).Scan(&r.AvailableAliases)
	if err != nil {
		return
	}
	r.PoolAvailableAliases = r.AvailableAliases
	var inPoolLeased int64
	if err = s.queryRowContext(ctx, `SELECT COUNT(*),
	 COALESCE(SUM(CASE WHEN m.state='used' THEN 1 ELSE 0 END), 0),
	 COALESCE(SUM(CASE WHEN m.state='leased' THEN 1 ELSE 0 END), 0),
	 COALESCE(SUM(CASE WHEN (`+poolSnapshotMemberStateSQL+`)='paused' OR m.state='disabled' OR NOT (al.enabled AND a.enabled) THEN 1 ELSE 0 END), 0)
	 FROM pool_members m JOIN aliases al ON al.id=m.alias_id JOIN accounts a ON a.id=al.account_id
	 WHERE (m.state<>'available' OR (`+poolClaimableAliasSQL+`))`).Scan(&r.EnrolledAliases, &r.InPoolUsed, &inPoolLeased, &r.PausedAliases); err != nil {
		return
	}
	r.InPoolClaimed = max(r.InPoolUsed+inPoolLeased, max(0, r.EnrolledAliases-r.AvailableAliases-r.PausedAliases))
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_suspended_members`).Scan(&r.SuspendedAliases); err != nil {
		return
	}
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM pool_clients WHERE deleted_at=0 AND enabled=TRUE AND webhook_enabled=TRUE`).Scan(&r.WebhookEnabledClients); err != nil {
		return
	}
	ts24h := timestamp(now.Add(-24 * time.Hour))
	ts7d := timestamp(now.Add(-7 * 24 * time.Hour))
	ts30d := timestamp(now.Add(-30 * 24 * time.Hour))
	if err = s.queryRowContext(ctx, `SELECT
	 COALESCE(SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN created_at>=? THEN 1 ELSE 0 END),0)
	 FROM pool_leases WHERE created_at>=?`, ts24h, ts7d, ts30d, ts30d).Scan(&r.Claims24h, &r.Claims7d, &r.Claims30d); err != nil {
		return
	}
	day7 := now.AddDate(0, 0, -6).Format("2006-01-02")
	day30 := now.AddDate(0, 0, -29).Format("2006-01-02")
	dayToday := now.Format("2006-01-02")
	var daily7d, daily30d int64
	if err = s.queryRowContext(ctx, `SELECT
	 COALESCE(SUM(CASE WHEN day_utc>=? THEN claims_count ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN day_utc>=? THEN claims_count ELSE 0 END),0)
	 FROM pool_client_daily_stats WHERE day_utc>=? AND day_utc<=?`, day7, day30, day30, dayToday).Scan(&daily7d, &daily30d); err != nil {
		return
	}
	r.Claims7d = max(r.Claims7d, daily7d)
	r.Claims30d = max(r.Claims30d, daily30d)
	if err = s.queryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN am.otp<>'' THEN 1 ELSE 0 END),0)
	 FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id WHERE m.created_at>=?`, ts24h).Scan(&r.Messages24h, &r.OTP24h); err != nil {
		return
	}
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM aliases al JOIN accounts a ON a.id=al.account_id WHERE a.enabled=TRUE AND al.enabled=TRUE AND al.credential_mode='v2'`).Scan(&r.PoolTotalAliases); err != nil {
		return
	}
	r.PoolUsedAliases = max(0, r.PoolTotalAliases-r.PoolAvailableAliases)
	if r.PoolTotalAliases > 0 {
		r.PoolUtilizationPct = math.Round(float64(r.PoolUsedAliases)/float64(r.PoolTotalAliases)*1000) / 10
	}
	leases, leaseErr := s.PoolLeaseSummary(ctx, "", now)
	err = leaseErr
	// ActiveLeases means leases active right now (state='leased',
	// unexpired). The historical consumed count travels separately as
	// UsedCount; folding it into "active" made the pool page show
	// 9,213 "active leases" while zero mailboxes were rented out.
	r.ActiveLeases, r.LeasingCount, r.UsedCount, r.TotalLeaseRecords = leases.ActiveLeasing, leases.ActiveLeasing, leases.ConsumedUsed, leases.TotalAll
	if err != nil {
		return
	}
	var delivered, failed int64
	err = s.queryRowContext(ctx, `SELECT COUNT(*),
	 COALESCE(SUM(CASE WHEN status='delivered' THEN 1 ELSE 0 END),0),
	 COALESCE(SUM(CASE WHEN status='failed' THEN 1 ELSE 0 END),0)
	 FROM pool_webhook_deliveries
	 WHERE created_at>=? AND event_type NOT IN ('webhook.test','webhook.ping')`, ts24h).Scan(&r.WebhookDeliveries24h, &delivered, &failed)
	if total := delivered + failed; total > 0 {
		r.WebhookSuccessRate24h = math.Round(float64(delivered)/float64(total)*10000) / 100
	}
	return
}
