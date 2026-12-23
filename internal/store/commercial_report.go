package store

import (
	"context"
	"time"
)

type CommercialPoolUsage struct {
	PoolUsageSnapshot
	ClaimRequestsInWindow  int64 `json:"claim_requests_in_window"`
	PeakAliasOccupancy     int64 `json:"peak_alias_occupancy"`
	CurrentOccupiedAliases int64 `json:"current_occupied_aliases"`
}

// CommercialPoolUsage returns successful claim requests and the peak number of
// simultaneous lease intervals, in addition to the retained daily counters.
// UTC calendar windows include today; month callers pass the current day number.
func (s *Store) CommercialPoolUsage(ctx context.Context, days int, now time.Time) ([]CommercialPoolUsage, error) {
	items, err := s.PoolResourceUsage(ctx, "", days, now)
	if err != nil {
		return nil, err
	}
	result := make([]CommercialPoolUsage, len(items))
	positions := make(map[string]int, len(items))
	for i, item := range items {
		result[i].PoolUsageSnapshot = item
		positions[item.ClientID] = i
	}
	end := timestamp(now.UTC())
	start := timestamp(time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1-days))
	rows, err := s.queryContext(ctx, `WITH intervals AS (
	 SELECT client_id,created_at,
	 CASE WHEN state IN ('leased','expired') THEN expires_at
	      WHEN state IN ('released','retired') THEN updated_at ELSE ? END AS ended_at
	 FROM pool_leases
	 WHERE created_at<=?
	   AND (
	     state IN ('leased','expired','released')
	     OR (state IN ('used','retiring','retired') AND created_at>=?)
	   )
	), events AS (
	 SELECT client_id,CASE WHEN created_at<? THEN ? ELSE created_at END AS at,1 AS delta
	 FROM intervals WHERE ended_at>? AND ended_at>created_at
	 UNION ALL
	 SELECT client_id,ended_at AS at,-1 AS delta FROM intervals
	 WHERE ended_at>? AND ended_at<=? AND ended_at>created_at
	), grouped_events AS (
	 SELECT client_id,at,SUM(delta) AS delta FROM events GROUP BY client_id,at
	), occupancy AS (
	 SELECT client_id,SUM(delta) OVER (PARTITION BY client_id ORDER BY at ROWS UNBOUNDED PRECEDING) AS occupied
	 FROM grouped_events
	), peaks AS (SELECT client_id,MAX(occupied) AS peak FROM occupancy GROUP BY client_id),
	 calls AS (SELECT client_id,COUNT(*) AS n FROM pool_requests WHERE created_at>=? AND created_at<=? GROUP BY client_id),
	 commits AS (SELECT l.client_id,COUNT(*) AS n FROM pool_consumed_addresses a
	 JOIN pool_leases l ON l.id=a.first_lease_id WHERE a.consumed_at>=? AND a.consumed_at<=? GROUP BY l.client_id),
	 live_occupied AS (
	 SELECT l.client_id, COUNT(DISTINCT l.alias_id) AS n
	 FROM pool_leases l
	 JOIN aliases al ON al.id=l.alias_id
	 JOIN accounts a ON a.id=al.account_id
	 WHERE a.enabled=TRUE AND al.enabled=TRUE
	   AND (l.state='used' OR (l.state='leased' AND l.expires_at>?))
	 GROUP BY l.client_id
	)
	 SELECT c.id,COALESCE(p.peak,0),COALESCE(r.n,0),COALESCE(m.n,0),COALESCE(lo.n,0)
	 FROM pool_clients c LEFT JOIN peaks p ON p.client_id=c.id
	 LEFT JOIN calls r ON r.client_id=c.id LEFT JOIN commits m ON m.client_id=c.id
	 LEFT JOIN live_occupied lo ON lo.client_id=c.id ORDER BY c.id`, end+1, end, start, start, start, start, start, end, start, end, start, end, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var peak, calls, commits, liveOccupied int64
		if err := rows.Scan(&id, &peak, &calls, &commits, &liveOccupied); err != nil {
			return nil, err
		}
		if i, ok := positions[id]; ok {
			result[i].PeakAliasOccupancy = peak
			result[i].ClaimRequestsInWindow = max(calls, result[i].ClaimsInWindow)
			// Consumption time is immutable; later retirement must not move billing.
			result[i].CommitsInWindow = commits
			result[i].CurrentOccupiedAliases = liveOccupied
		}
	}
	return result, rows.Err()
}
