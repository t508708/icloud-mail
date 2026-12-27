package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const (
	defaultAuditLogLimit = 20
	maxAuditLogLimit     = 1000
	maxAuditLogOffset    = 10000
)

type AuditLogFilter struct {
	ExcludePoolAPI bool
	ExcludeRoutine bool
	Username       string
	AdminID        *int64
	Action         string
	ResourceType   string
	Result         string
	Since          *time.Time
	Until          *time.Time
	Limit          int
	Offset         int
}

type AuditLogPage struct {
	Items              []domain.AuditLog
	Total              int
	RoutineHiddenCount int
}

// Retain the most recent trusted-device success for each account regardless of age.
func (s *Store) PruneAuditLogs(ctx context.Context, retention time.Duration) error {
	if retention <= 0 {
		retention = 90 * 24 * time.Hour
	}
	trusted := `(resource_type='account' AND ((action='apple_device_code' AND result='success') OR (action='apple_aps_respond' AND result IN ('allow','approve','success')) OR (action='trusted_2fa' AND result='success')))`
	return s.deleteHistoryBatches(ctx, `WITH batch AS (
		SELECT a.id FROM audit_logs a WHERE a.created_at<? AND (
		NOT `+trusted+` OR EXISTS(SELECT 1 FROM audit_logs newer WHERE newer.resource_type='account' AND newer.resource_id=a.resource_id
		AND ((newer.action='apple_device_code' AND newer.result='success') OR (newer.action='apple_aps_respond' AND newer.result IN ('allow','approve','success')) OR (newer.action='trusted_2fa' AND newer.result='success'))
		AND (newer.created_at>a.created_at OR (newer.created_at=a.created_at AND newer.id>a.id))))
		ORDER BY a.created_at ASC, a.id ASC LIMIT 500) DELETE FROM audit_logs WHERE id IN (SELECT id FROM batch)`, timestamp(s.now().Add(-retention)))
}

func (s *Store) CreateAuditLog(ctx context.Context, log domain.AuditLog) (domain.AuditLog, error) {
	saved, err := s.insertAuditLog(ctx, s.db, log)
	if err == nil {
		s.publishAuditEvent(saved)
	}
	return saved, err
}

type auditLogQueryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *Store) createAuditLogTx(
	ctx context.Context,
	tx *sql.Tx,
	log domain.AuditLog,
) (domain.AuditLog, error) {
	return s.insertAuditLog(ctx, tx, log)
}

func (s *Store) insertAuditLog(
	ctx context.Context,
	queryRower auditLogQueryRower,
	log domain.AuditLog,
) (domain.AuditLog, error) {
	log.Username = truncate(log.Username, 128)
	log.Action = truncate(log.Action, 64)
	log.ResourceType = truncate(log.ResourceType, 64)
	log.ResourceID = truncate(log.ResourceID, 128)
	log.Result = truncate(log.Result, 32)
	log.IP = truncate(log.IP, 64)
	log.RequestID = truncate(log.RequestID, 128)
	log.Detail = truncate(log.Detail, 1024)
	if log.CreatedAt.IsZero() {
		log.CreatedAt = s.now()
	}
	var id int64
	err := queryRower.QueryRowContext(ctx, s.rebind(`
		INSERT INTO audit_logs(
			admin_id, username, action, resource_type, resource_id,
			result, ip, request_id, detail, created_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`),
		log.AdminID, log.Username, log.Action, log.ResourceType, log.ResourceID,
		log.Result, log.IP, log.RequestID, log.Detail, timestamp(log.CreatedAt),
	).Scan(&id)
	if err != nil {
		return domain.AuditLog{}, fmt.Errorf("create audit log: %w", err)
	}
	log.ID = id
	return log, nil
}

func truncate(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	value = sanitizePostgresText(value)
	runes := []rune(value)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

func (s *Store) AppendAuditLog(ctx context.Context, log domain.AuditLog) error {
	_, err := s.CreateAuditLog(ctx, log)
	return err
}

func (s *Store) ListAuditLogs(ctx context.Context, limit, offset int) ([]domain.AuditLog, error) {
	return s.ListAuditLogsFiltered(ctx, AuditLogFilter{Limit: limit, Offset: offset})
}

// ListAuditLogsPage returns one page and counts capped at 10001 matching rows.
// Offsets above 10000 return an empty page to bound history traversal.
func (s *Store) ListAuditLogsPage(ctx context.Context, filter AuditLogFilter) (AuditLogPage, error) {
	filter = normalizeAuditLogFilter(filter)
	where, filterArgs := auditLogWhere(filter)

	var total int
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM audit_logs`+where+` LIMIT 10001) bounded`, filterArgs...).Scan(&total); err != nil {
		return AuditLogPage{}, fmt.Errorf("count audit logs: %w", err)
	}
	baseFilter := filter
	baseFilter.ExcludeRoutine = false
	baseWhere, baseArgs := auditLogWhere(baseFilter)
	routineWhere := baseWhere
	if routineWhere == "" {
		routineWhere = " WHERE (" + auditRoutinePredicate + ")"
	} else {
		routineWhere += " AND (" + auditRoutinePredicate + ")"
	}
	var routineHidden int
	if err := s.queryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM audit_logs`+routineWhere+` LIMIT 10001) bounded`, baseArgs...).Scan(&routineHidden); err != nil {
		return AuditLogPage{}, fmt.Errorf("count routine audit logs: %w", err)
	}
	if filter.Offset > maxAuditLogOffset {
		return AuditLogPage{Items: []domain.AuditLog{}, Total: total, RoutineHiddenCount: routineHidden}, nil
	}

	query := `SELECT
		id, admin_id, username, action, resource_type, resource_id,
		result, ip, request_id, detail, created_at
		FROM audit_logs` + where + ` ORDER BY ` + listOrderBy(ctx, "audit", "created_at DESC, id DESC") + ` LIMIT ? OFFSET ?`
	args := append(append([]any{}, filterArgs...), filter.Limit, filter.Offset)
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return AuditLogPage{}, fmt.Errorf("list audit logs page: %w", err)
	}
	defer rows.Close()

	logs, err := scanAuditLogRows(rows, "iterate audit logs page")
	if err != nil {
		return AuditLogPage{}, err
	}
	return AuditLogPage{Items: logs, Total: total, RoutineHiddenCount: routineHidden}, nil
}

func (s *Store) ListAuditLogsFiltered(ctx context.Context, filter AuditLogFilter) ([]domain.AuditLog, error) {
	filter = normalizeAuditLogFilter(filter)
	if filter.Offset > maxAuditLogOffset {
		return []domain.AuditLog{}, nil
	}
	where, filterArgs := auditLogWhere(filter)
	query := `SELECT
		id, admin_id, username, action, resource_type, resource_id,
		result, ip, request_id, detail, created_at
		FROM audit_logs` + where + ` ORDER BY ` + listOrderBy(ctx, "audit", "created_at DESC, id DESC") + ` LIMIT ? OFFSET ?`
	args := append(append([]any{}, filterArgs...), filter.Limit, filter.Offset)

	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list audit logs: %w", err)
	}
	defer rows.Close()

	return scanAuditLogRows(rows, "iterate audit logs")
}

func normalizeAuditLogFilter(filter AuditLogFilter) AuditLogFilter {
	filter.Username = sanitizePostgresText(filter.Username)
	filter.Action = sanitizePostgresText(filter.Action)
	filter.ResourceType = sanitizePostgresText(filter.ResourceType)
	filter.Result = sanitizePostgresText(filter.Result)
	if filter.Limit <= 0 {
		filter.Limit = defaultAuditLogLimit
	}
	if filter.Limit > maxAuditLogLimit {
		filter.Limit = maxAuditLogLimit
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}
	return filter
}

func auditLogWhere(filter AuditLogFilter) (string, []any) {
	var conditions []string
	var args []any
	if filter.Username != "" {
		conditions = append(conditions, "username = ?")
		args = append(args, filter.Username)
	}
	if filter.AdminID != nil {
		conditions = append(conditions, "admin_id = ?")
		args = append(args, *filter.AdminID)
	}
	if filter.Action != "" {
		conditions = append(conditions, "action = ?")
		args = append(args, filter.Action)
	} else {
		conditions = append(conditions, auditDefaultHiddenActionsPredicate)
	}
	if filter.ExcludePoolAPI {
		conditions = append(conditions, auditPoolAPIHiddenActionsPredicate)
	}
	if filter.ExcludeRoutine {
		conditions = append(conditions, "NOT ("+auditRoutinePredicate+")")
	}
	if filter.ResourceType != "" {
		conditions = append(conditions, "resource_type = ?")
		args = append(args, filter.ResourceType)
	}
	if filter.Result != "" {
		conditions = append(conditions, "result = ?")
		args = append(args, filter.Result)
	}
	if filter.Since != nil {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, timestamp(*filter.Since))
	}
	if filter.Until != nil {
		conditions = append(conditions, "created_at < ?")
		args = append(args, timestamp(*filter.Until))
	}
	if len(conditions) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conditions, " AND "), args
}

const (
	auditDefaultHiddenActionsPredicate = `action NOT IN ('key_rotation_status', 'key_rotation_inventory')`
	auditPoolAPIHiddenActionsPredicate = `action NOT IN ('pool_claim', 'pool_commit')`
)

const auditRoutinePredicate = `LOWER(action) IN ('login','admin.login','auth.login','admin_login','logout','admin.logout','auth.logout','admin_logout')
	OR LOWER(action) LIKE 'session.%' OR LOWER(action) LIKE 'probe.%'
	OR LOWER(action) LIKE '%healthcheck%' OR LOWER(action) LIKE '%health_check%'
	OR LOWER(username) LIKE 'probe_%' OR LOWER(detail) LIKE '%probe_recovery_user%'`

func scanAuditLogRows(rows *sql.Rows, iterateLabel string) ([]domain.AuditLog, error) {
	var logs []domain.AuditLog
	for rows.Next() {
		var log domain.AuditLog
		var adminID sql.NullInt64
		var createdAt int64
		if err := rows.Scan(
			&log.ID, &adminID, &log.Username, &log.Action, &log.ResourceType,
			&log.ResourceID, &log.Result, &log.IP, &log.RequestID, &log.Detail, &createdAt,
		); err != nil {
			return nil, fmt.Errorf("scan audit log: %w", err)
		}
		if adminID.Valid {
			value := adminID.Int64
			log.AdminID = &value
		}
		log.CreatedAt = timeFromTimestamp(createdAt)
		logs = append(logs, log)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", iterateLabel, err)
	}
	return logs, nil
}
