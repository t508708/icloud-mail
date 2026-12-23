package httpserver

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applog"
	"icloud-api/internal/events"
)

const (
	adminAPIDefaultLogLimit   = applog.DefaultListLimit
	adminAPIMaxLogLimit       = applog.MaxListLimit
	adminAPIMaxLogQueryRunes  = 200
	adminAPIMaxSyncRunIDRunes = 128
)

// ApplicationLogSource supplies the bounded in-memory application log history.
// Implementations must return entries newest first and apply BeforeID
// exclusively so clients can use NextBeforeID as the next page cursor.
type ApplicationLogSource interface {
	List(applog.Filter) applog.Page
}

// SetApplicationLogSource exposes application logs to authenticated
// administrators. It should be configured before Router starts serving.
func (s *Server) SetApplicationLogSource(source ApplicationLogSource) {
	s.applicationLogs = source
	if producer, ok := source.(interface{ SetEventBus(*events.Bus) }); ok {
		producer.SetEventBus(s.operationalEvents)
	}
}

type adminAPIApplicationLogDTO struct {
	Category        string            `json:"category"`
	IsSlow          bool              `json:"is_slow"`
	ID              uint64            `json:"id"`
	CreatedAt       string            `json:"created_at"`
	Level           string            `json:"level"`
	Message         string            `json:"message"`
	Source          string            `json:"source"`
	AccountID       *int64            `json:"account_id,omitempty"`
	RequestID       string            `json:"request_id,omitempty"`
	SyncRunID       string            `json:"sync_run_id,omitempty"`
	AutoCreateRunID string            `json:"auto_create_run_id,omitempty"`
	Attributes      map[string]string `json:"attributes"`
	Summary         string            `json:"summary"`
	SummaryEN       string            `json:"summary_en"`
}

func (s *Server) adminAPIListApplicationLogs(c *gin.Context) {
	spec, ok := adminListSort(c, "logs")
	if !ok {
		return
	}
	filter, ok := adminAPIApplicationLogFilter(c)
	if !ok {
		return
	}

	filter.Less = applicationLogLess(spec)
	page := applog.Page{Items: []applog.Entry{}}
	if s.applicationLogs != nil {
		page = s.applicationLogs.List(filter)
	}

	items := make([]adminAPIApplicationLogDTO, 0, len(page.Items))
	for _, entry := range page.Items {
		items = append(items, adminAPIApplicationLogFromEntry(entry))
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"buffer_capacity":     page.BufferCapacity,
		"is_ring_buffer_full": page.IsRingBufferFull,
		"items":               items,
		"has_more":            page.HasMore,
		"next_before_id":      page.NextBeforeID,
		"pagination": gin.H{
			"limit":    filter.Limit,
			"offset":   filter.Offset,
			"total":    page.Total,
			"has_more": page.HasMore,
		},
	})
}

func adminAPIApplicationLogFilter(c *gin.Context) (applog.Filter, bool) {
	category := strings.ToLower(strings.TrimSpace(c.Query("category")))
	switch category {
	case "", "sync", "runtime":
	default:
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "category 参数无效")
		return applog.Filter{}, false
	}
	level := strings.ToLower(strings.TrimSpace(c.Query("level")))
	switch level {
	case "", "debug", "info", "warn", "error":
	default:
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "level 参数无效")
		return applog.Filter{}, false
	}

	query := strings.TrimSpace(c.Query("query"))
	if query == "" {
		query = strings.TrimSpace(c.Query("keyword"))
	}
	if len([]rune(query)) > adminAPIMaxLogQueryRunes {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "query 参数不能超过 200 个字符")
		return applog.Filter{}, false
	}

	accountID, ok := adminAPIOptionalPositiveInt64(c, "account_id")
	if !ok {
		return applog.Filter{}, false
	}
	syncRunID, ok := adminAPIOptionalSyncRunID(c)
	if !ok {
		return applog.Filter{}, false
	}
	autoCreateRunID, ok := adminAPIOptionalRunID(c, "auto_create_run_id")
	if !ok {
		return applog.Filter{}, false
	}
	beforeID, ok := adminAPIOptionalUint64(c, "before_id")
	if !ok {
		return applog.Filter{}, false
	}
	limit, ok := adminAPIQueryInt(c, "limit", adminAPIDefaultLogLimit, 1, adminAPIMaxLogLimit)
	if !ok {
		return applog.Filter{}, false
	}
	offset, ok := adminAPIQueryInt(c, "offset", 0, 0, adminAPIMaxPageOffset)
	if !ok {
		return applog.Filter{}, false
	}
	if offset > 0 && beforeID != 0 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "offset 与 before_id 不能同时使用")
		return applog.Filter{}, false
	}
	includeProbes := strings.EqualFold(strings.TrimSpace(c.Query("include_probes")), "true") || c.Query("include_probes") == "1"

	return applog.Filter{
		Category:        category,
		Level:           level,
		Query:           query,
		AccountID:       accountID,
		SyncRunID:       syncRunID,
		AutoCreateRunID: autoCreateRunID,
		BeforeID:        beforeID,
		Offset:          offset,
		Limit:           limit,
		IncludeProbes:   includeProbes,
	}, true
}

func adminAPIOptionalSyncRunID(c *gin.Context) (string, bool) {
	return adminAPIOptionalRunID(c, "sync_run_id")
}

func adminAPIOptionalRunID(c *gin.Context, name string) (string, bool) {
	raw, present := c.GetQuery(name)
	if !present {
		return "", true
	}
	value := strings.TrimSpace(raw)
	if value == "" || len([]rune(value)) > adminAPIMaxSyncRunIDRunes {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", name+" 参数无效")
		return "", false
	}
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' || char == '.' || char == ':' {
			continue
		}
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", name+" 参数无效")
		return "", false
	}
	return value, true
}

func adminAPIOptionalPositiveInt64(c *gin.Context, name string) (*int64, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return nil, true
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", name+" 参数无效")
		return nil, false
	}
	return &value, true
}

func adminAPIOptionalUint64(c *gin.Context, name string) (uint64, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return 0, true
	}
	value, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || value < 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", name+" 参数无效")
		return 0, false
	}
	return value, true
}

func adminAPIApplicationLogFromEntry(entry applog.Entry) adminAPIApplicationLogDTO {
	attributes := make(map[string]string, len(entry.Fields))
	for key, value := range entry.Fields {
		clean := applog.RedactLocalPaths(value)
		// Raw JSON diagnostic payloads frequently contain implementation field
		// names and protocol codes.  The curated bilingual summary remains the
		// user-facing detail while this marker keeps the list readable.
		if strings.HasPrefix(strings.TrimSpace(clean), "{") || strings.HasPrefix(strings.TrimSpace(clean), "[") {
			clean = "已整理到操作摘要"
		}
		attributes[key] = clean
	}
	var accountID *int64
	if value, err := strconv.ParseInt(strings.TrimSpace(adminAPIApplicationLogAttribute(entry.Fields, "account_id")), 10, 64); err == nil && value > 0 {
		accountID = &value
	}
	createdAt := ""
	if !entry.Time.IsZero() {
		createdAt = entry.Time.UTC().Format(time.RFC3339Nano)
	}
	summary, summaryEN := applog.EntrySummary(entry)
	return adminAPIApplicationLogDTO{
		Category:        applog.EntryCategory(entry),
		IsSlow:          applicationLogIsSlow(entry.Fields),
		ID:              entry.ID,
		CreatedAt:       createdAt,
		Level:           strings.ToLower(entry.Level.String()),
		Message:         applog.RedactLocalPaths(entry.Message),
		Source:          adminAPIApplicationLogSource(entry.Source),
		AccountID:       accountID,
		RequestID:       adminAPIApplicationLogAttribute(entry.Fields, "request_id"),
		SyncRunID:       adminAPIApplicationLogAttribute(entry.Fields, "sync_run_id"),
		AutoCreateRunID: adminAPIApplicationLogAttribute(entry.Fields, "auto_create_run_id"),
		Attributes:      attributes, Summary: summary, SummaryEN: summaryEN,
	}
}

func adminAPIApplicationLogAttribute(fields map[string]string, name string) string {
	if value, ok := fields[name]; ok {
		return value
	}
	matchedKey := ""
	for key := range fields {
		if applog.FieldKeyHasSuffix(key, name) && key != name && (matchedKey == "" || key < matchedKey) {
			matchedKey = key
		}
	}
	if matchedKey == "" {
		return ""
	}
	return fields[matchedKey]
}
