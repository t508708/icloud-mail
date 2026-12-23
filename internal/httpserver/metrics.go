package httpserver

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/secure"
)

// metrics is intentionally separate from the administrator metrics handler:
// this endpoint exposes only fixed, aggregate service health dimensions.
func (s *Server) metrics(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	configured := strings.TrimSpace(s.cfg.MetricsBearerToken)
	if configured == "" {
		c.Status(http.StatusNotFound)
		return
	}
	token, ok := strictBearerToken(c.Request)
	if !ok || !secure.HashEqual(secure.HashToken(configured), secure.HashToken(token)) {
		s.writeAPIError(c, http.StatusUnauthorized, "INVALID_METRICS_TOKEN", "指标访问令牌无效")
		return
	}
	snapshot := s.publicStatusSnapshot(c.Request.Context())
	keepalive, _ := s.store.WebKeepaliveSummary(c.Request.Context(), time.Now().UTC())
	values := map[string]int64{
		"icloud_http_up":                     1,
		"icloud_database_up":                 componentMetric(snapshot, "database"),
		"icloud_mail_archive_up":             componentMetric(snapshot, "mail_archive"),
		"icloud_public_imaps_up":             componentMetric(snapshot, "public_imaps"),
		"icloud_crypto_keyring_up":           componentMetric(snapshot, "crypto_keyring"),
		"icloud_pool_available_aliases":      snapshot.PoolSLA.AvailableAliases,
		"icloud_pool_active_leases":          snapshot.PoolSLA.ActiveLeases,
		"icloud_pool_webhook_deliveries_24h": snapshot.PoolSLA.WebhookDeliveries24h,
		"icloud_web_keepalive_active_count":  keepalive.ActiveCount,
		"icloud_web_keepalive_total_count":   keepalive.TotalCount,
	}
	var b strings.Builder
	for _, name := range []string{
		"icloud_http_up", "icloud_database_up", "icloud_mail_archive_up", "icloud_public_imaps_up", "icloud_crypto_keyring_up",
		"icloud_pool_available_aliases", "icloud_pool_active_leases", "icloud_pool_webhook_deliveries_24h",
		"icloud_web_keepalive_active_count", "icloud_web_keepalive_total_count",
	} {
		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(strconv.FormatInt(values[name], 10))
		b.WriteByte('\n')
	}
	b.WriteString("icloud_pool_webhook_success_rate_24h ")
	b.WriteString(strconv.FormatFloat(snapshot.PoolSLA.WebhookSuccessRate24h, 'f', -1, 64))
	b.WriteByte('\n')
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(b.String()))
}

func componentMetric(snapshot publicServiceStatus, name string) int64 {
	for _, component := range snapshot.Components {
		if component.Name == name {
			if component.Status == "healthy" {
				return 1
			}
			return 0
		}
	}
	return 0
}
