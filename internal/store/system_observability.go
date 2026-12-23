package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type DatabaseHealth struct {
	SchemaVersion    int    `json:"schema_version"`
	Dialect          string `json:"dialect"`
	UnifiedRevision  int    `json:"unified_revision"`
	ExpectedRevision int    `json:"expected_revision"`
	AppliedSteps     int    `json:"applied_steps"`
}

func (s *Store) DatabaseHealth(ctx context.Context) (DatabaseHealth, error) {
	var result DatabaseHealth
	if err := s.db.PingContext(ctx); err != nil {
		return result, err
	}
	q := `SELECT version FROM schema_migrations WHERE id=1`
	result.Dialect = "postgres"
	err := s.queryRowContext(ctx, q).Scan(&result.SchemaVersion)
	if err != nil {
		return result, err
	}
	result.ExpectedRevision = ExpectedUnifiedSchemaRevision()
	found, err := s.hasSchemaRevisionTable(ctx)
	if err == nil && found {
		err = s.queryRowContext(ctx, `SELECT COALESCE(MAX(revision),0),COUNT(*) FROM schema_migration_revisions`).Scan(&result.UnifiedRevision, &result.AppliedSteps)
	}
	return result, err
}

type SystemObservability struct {
	Capabilities          map[string]map[string]int64 `json:"capabilities"`
	Challenges            map[string]map[string]int64 `json:"challenges"`
	ChallengesPending     map[string]int64            `json:"challenges_pending"`
	Jobs                  map[string]map[string]int64 `json:"jobs"`
	QueuedDue             int64                       `json:"queued_due"`
	ScheduledPeriodic     int64                       `json:"scheduled_periodic"`
	APSConnections        map[string]int64            `json:"aps_connections"`
	APSCertExpiring30Days int64                       `json:"aps_cert_expiring_30d"`
	PurchasesUnknown      int64                       `json:"purchases_unknown"`
	UnattributedPending   *int64                      `json:"unattributed_pending"`
	CapabilityRecent      map[string]CapabilityRecent `json:"apple_capabilities_recent"`
}

type CapabilityRecent struct {
	Total         int64      `json:"total"`
	Ready         int64      `json:"ready"`
	ReadyRate     float64    `json:"ready_rate"`
	LastSuccessAt *time.Time `json:"last_success_at"`
}

type RuntimeObservability struct {
	OwnedAccounts   int `json:"owned_accounts"`
	UnhealthyLeases int `json:"unhealthy_leases"`
	RecentJobs      int `json:"recent_jobs"`
	OverdueJobs     int `json:"overdue_jobs"`
}

func (s *Store) RuntimeObservability(ctx context.Context) (RuntimeObservability, error) {
	var r RuntimeObservability
	now := deviceFirstMillis(s.now())
	recent := deviceFirstMillis(s.now().Add(-5 * time.Minute))
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM account_runtime_leases l JOIN accounts a ON a.id=l.account_id WHERE l.owner_id<>'' AND l.lease_until>? AND l.draining=FALSE AND l.closed_ack_at IS NULL`, now).Scan(&r.OwnedAccounts); err != nil {
		return r, err
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM account_runtime_leases l WHERE l.owner_id<>'' AND l.closed_ack_at IS NULL AND (l.lease_until<=? OR l.draining=TRUE)`, now).Scan(&r.UnhealthyLeases); err != nil {
		return r, err
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM account_jobs j JOIN accounts a ON a.id=j.account_id WHERE j.status IN ('running','completed') AND j.updated_at>=?`, recent).Scan(&r.RecentJobs); err != nil {
		return r, err
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM account_jobs j JOIN accounts a ON a.id=j.account_id WHERE ((j.status='pending' AND j.next_run_at<?) OR (j.status='running' AND COALESCE(j.locked_until,0)<?))`, recent, recent).Scan(&r.OverdueJobs); err != nil {
		return r, err
	}
	return r, nil
}

func observabilityScope(column string, ids []int64) (string, []any, error) {
	if ids == nil {
		return "", nil, nil
	}
	if len(ids) == 0 {
		return " AND 1=0", nil, nil
	}
	args := make([]any, 0, len(ids))
	marks := make([]string, 0, len(ids))
	for _, id := range ids {
		if id < 1 {
			return "", nil, fmt.Errorf("invalid account scope")
		}
		args = append(args, id)
		marks = append(marks, "?")
	}
	return " AND " + column + " IN (" + strings.Join(marks, ",") + ")", args, nil
}

// SystemObservability accepts authorized account IDs; nil explicitly selects all.
// A nil unattributed count means that the queue schema has not been installed.
func (s *Store) SystemObservability(ctx context.Context, accountIDs []int64) (SystemObservability, error) {
	m := SystemObservability{Capabilities: map[string]map[string]int64{}, Challenges: map[string]map[string]int64{}, ChallengesPending: map[string]int64{}, Jobs: map[string]map[string]int64{}, APSConnections: map[string]int64{}}
	filter, args, err := observabilityScope("account_id", accountIDs)
	if err != nil {
		return m, err
	}
	scopedFilter := strings.Replace(filter, "account_id", "t.account_id", 1)
	for _, g := range []struct {
		table, key, baseWhere string
		target                map[string]map[string]int64
	}{
		{"capability_sessions", "capability", "a.enabled=TRUE", m.Capabilities},
		{"auth_challenges", "purpose", "(a.enabled=TRUE OR " + disabledNativeLoggedInSQL + ")", m.Challenges},
		{"account_jobs", "job_type", "(a.enabled=TRUE OR " + disabledNativeLoggedInSQL + ")", m.Jobs},
	} {
		query := `SELECT t.` + g.key + `,t.status,COUNT(*) FROM ` + g.table + ` t JOIN accounts a ON a.id=t.account_id WHERE ` + g.baseWhere + scopedFilter + ` GROUP BY t.` + g.key + `,t.status`
		rows, err := s.queryContext(ctx, query, args...)
		if err != nil {
			return m, err
		}
		for rows.Next() {
			var key, status string
			var count int64
			if err = rows.Scan(&key, &status, &count); err != nil {
				rows.Close()
				return m, err
			}
			if g.target[key] == nil {
				g.target[key] = map[string]int64{}
			}
			g.target[key][status] = count
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return m, err
		}
	}
	for purpose, statuses := range m.Challenges {
		m.ChallengesPending[purpose] = statuses["pending"]
	}
	jobNow := deviceFirstMillis(s.now())
	jobArgs := append([]any{jobNow, jobNow}, args...)
	if err := s.queryRowContext(ctx, `SELECT COUNT(CASE WHEN t.next_run_at<=? THEN 1 END),COUNT(CASE WHEN t.next_run_at>? THEN 1 END)
		FROM account_jobs t JOIN accounts a ON a.id=t.account_id WHERE t.status='pending' AND (a.enabled=TRUE OR `+disabledNativeLoggedInSQL+`)`+scopedFilter, jobArgs...).Scan(&m.QueuedDue, &m.ScheduledPeriodic); err != nil {
		return m, err
	}
	m.CapabilityRecent = map[string]CapabilityRecent{}
	recentRows, recentErr := s.queryContext(ctx, `SELECT cs.capability,COUNT(*),SUM(CASE WHEN cs.status='ready' THEN 1 ELSE 0 END),MAX(cs.last_success_at) FROM capability_sessions cs JOIN accounts a ON a.id=cs.account_id WHERE a.enabled=TRUE`+strings.Replace(filter, "account_id", "cs.account_id", 1)+` GROUP BY cs.capability`, args...)
	if recentErr != nil {
		return m, recentErr
	}
	for recentRows.Next() {
		var key string
		var r CapabilityRecent
		var last sql.NullInt64
		if err = recentRows.Scan(&key, &r.Total, &r.Ready, &last); err != nil {
			recentRows.Close()
			return m, err
		}
		if r.Total > 0 {
			r.ReadyRate = float64(r.Ready) / float64(r.Total)
		}
		if last.Valid && last.Int64 > 0 {
			t := deviceFirstTime(last.Int64)
			r.LastSuccessAt = &t
		}
		m.CapabilityRecent[key] = r
	}
	err = recentRows.Err()
	recentRows.Close()
	if err != nil {
		return m, err
	}
	rows, err := s.queryContext(ctx, `SELECT t.connection_state,COUNT(*) FROM apple_aps_devices t JOIN accounts a ON a.id=t.account_id WHERE (a.enabled=TRUE OR (t.enabled=TRUE AND `+disabledNativeLoggedInSQL+`))`+scopedFilter+` GROUP BY t.connection_state`, args...)
	if err != nil {
		return m, err
	}
	for rows.Next() {
		var state string
		var count int64
		if err = rows.Scan(&state, &count); err != nil {
			rows.Close()
			return m, err
		}
		m.APSConnections[state] = count
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return m, err
	}
	certArgs := append([]any{timestamp(s.now().Add(30 * 24 * time.Hour))}, args...)
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM apple_aps_devices t JOIN accounts a ON a.id=t.account_id WHERE (a.enabled=TRUE OR (t.enabled=TRUE AND `+disabledNativeLoggedInSQL+`)) AND t.cert_not_after<=?`+scopedFilter, certArgs...).Scan(&m.APSCertExpiring30Days); err != nil {
		return m, err
	}
	if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM apple_purchase_attempts t JOIN accounts a ON a.id=t.account_id WHERE a.enabled=TRUE AND t.state='unknown'`+scopedFilter, args...).Scan(&m.PurchasesUnknown); err != nil {
		return m, err
	}
	var exists bool
	err = s.queryRowContext(ctx, `SELECT to_regclass('unattributed_messages') IS NOT NULL`).Scan(&exists)
	if err != nil {
		return m, err
	}
	if exists {
		var count int64
		queueFilter := ""
		queueArgs := []any(nil)
		if accountIDs != nil {
			accountFilter, scopedArgs, scopeErr := observabilityScope("a.id", accountIDs)
			if scopeErr != nil {
				return m, scopeErr
			}
			queueFilter = ` AND EXISTS(SELECT 1 FROM accounts a WHERE a.receiver_id=u.receiver_id` + accountFilter + `)`
			queueArgs = scopedArgs
		}
		if err = s.queryRowContext(ctx, `SELECT COUNT(*) FROM unattributed_messages u WHERE status='pending'`+queueFilter, queueArgs...).Scan(&count); err != nil {
			return m, err
		}
		m.UnattributedPending = &count
	}
	return m, nil
}
