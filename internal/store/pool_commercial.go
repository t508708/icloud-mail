package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	ErrPoolQuotaExceeded = errors.New("pool client quota exceeded")
	ErrPoolClientExpired = errors.New("pool client key has expired")
	fallbackOTPPattern   = regexp.MustCompile(`\b(\d{6})\b`)
)

const (
	poolHistoryRetention    = 7 * 24 * time.Hour
	maxPendingWebhookPerKey = 500
)

type PoolClientPolicyInput struct {
	ExpiresAt               *time.Time
	RequestRate             int
	DailyClaimLimit         int
	ActiveLeaseLimit        int
	DailyDeliveryLimit      int
	WebhookEnabled          bool
	WebhookURL              string
	WebhookSecretCiphertext *string
}

type PoolWebhookDelivery struct {
	ID                      int64      `json:"id"`
	EventID                 string     `json:"event_id"`
	ClientID                string     `json:"client_id"`
	Project                 string     `json:"project,omitempty"`
	AliasID                 int64      `json:"alias_id"`
	MessageID               int64      `json:"message_id"`
	EventType               string     `json:"event_type"`
	Status                  string     `json:"status"`
	Attempts                int        `json:"attempts"`
	ClaimToken              string     `json:"-"`
	PolicyVersion           int64      `json:"-"`
	HTTPStatus              int        `json:"http_status"`
	LastError               string     `json:"last_error"`
	WebhookURL              string     `json:"-"`
	WebhookSecretCiphertext string     `json:"-"`
	CreatedAt               time.Time  `json:"created_at"`
	NextRetryAt             time.Time  `json:"next_retry_at"`
	DeliveredAt             *time.Time `json:"delivered_at"`
}

type PoolWebhookPayloadSource struct {
	Delivery  PoolWebhookDelivery
	Email     string
	OTP       string
	Subject   string
	EventTime time.Time
}

type PoolDailyUsageItem struct {
	Day           string `json:"day"`
	ClientID      string `json:"client_id"`
	Project       string `json:"project"`
	Claims        int    `json:"claims"`
	ActiveLeases  int    `json:"active_leases"`
	UsedAliases   int    `json:"used_aliases"`
	SharedAliases int    `json:"shared_aliases"`
	WebhookSent   int    `json:"webhook_delivered"`
	WebhookFailed int    `json:"webhook_failed"`
}

// PoolProjectOverview summarizes live inventory availability, project-scoped
// occupancy, all-time consumption, and rolling window activity for one project.
type PoolProjectOverview struct {
	ClientID                 string     `json:"client_id"`
	Project                  string     `json:"project"`
	Mode                     string     `json:"mode"`
	Enabled                  bool       `json:"enabled"`
	Expired                  bool       `json:"expired"`
	WebhookEnabled           bool       `json:"webhook_enabled"`
	PoolAvailable            int        `json:"pool_available"`
	ClaimableNow             int        `json:"claimable_now"`
	ClaimableLimitReason     string     `json:"claimable_limit_reason"`
	UsedActive               int        `json:"used_active"`
	UsedSuspended            int        `json:"used_suspended"`
	LeasingNow               int        `json:"leasing_now"`
	SharedAliases            int        `json:"shared_aliases"`
	QuotaOccupied            int        `json:"quota_occupied"`
	TotalUsedAllTime         int        `json:"total_used_all_time"`
	TotalClaimsAllTime       int        `json:"total_claims_all_time"`
	ClaimsToday              int        `json:"claims_today"`
	Claims24h                int        `json:"claims_24h"`
	ClaimsInWindow           int        `json:"claims_in_window"`
	WebhookDeliveredInWindow int        `json:"webhook_delivered_in_window"`
	WebhookFailedInWindow    int        `json:"webhook_failed_in_window"`
	LastClaimAt              *time.Time `json:"last_claim_at,omitempty"`
}

type PoolUsageSummaryPayload struct {
	Days          int                   `json:"days"`
	PoolAvailable int                   `json:"pool_available"`
	Projects      []PoolProjectOverview `json:"projects"`
	Items         []PoolDailyUsageItem  `json:"items"`
}

func (s *Store) migratePoolCommercial(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS expires_at BIGINT NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS request_rate INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS daily_claim_limit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS active_lease_limit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS daily_delivery_limit INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS webhook_enabled BOOLEAN NOT NULL DEFAULT FALSE`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS webhook_url TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS webhook_secret_ciphertext TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE pool_clients ADD COLUMN IF NOT EXISTS webhook_policy_version BIGINT NOT NULL DEFAULT 1`,
	} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate postgres pool commercial columns: %w", err)
		}
	}

	idCol := "BIGSERIAL PRIMARY KEY"
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS pool_webhook_deliveries (
			id ` + idCol + `,
			event_id TEXT NOT NULL UNIQUE,
			client_id TEXT NOT NULL REFERENCES pool_clients(id) ON DELETE CASCADE,
			alias_id BIGINT NOT NULL DEFAULT 0,
			message_id BIGINT NOT NULL DEFAULT 0,
			event_type TEXT NOT NULL,
			status TEXT NOT NULL CHECK(status IN ('pending','sending','delivered','failed','canceled')),
			attempts INTEGER NOT NULL DEFAULT 0,
			claim_token TEXT NOT NULL DEFAULT '',
			policy_version BIGINT NOT NULL DEFAULT 1,
			http_status INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			next_retry_at BIGINT NOT NULL,
			delivered_at BIGINT NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS pool_webhook_due_idx ON pool_webhook_deliveries(status, next_retry_at, id)`,
		`CREATE INDEX IF NOT EXISTS pool_webhook_client_created_idx ON pool_webhook_deliveries(client_id, created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS pool_client_daily_stats (
			client_id TEXT NOT NULL REFERENCES pool_clients(id) ON DELETE CASCADE,
			day_utc TEXT NOT NULL,
			stripe SMALLINT NOT NULL DEFAULT 0,
			claims_count BIGINT NOT NULL DEFAULT 0,
			webhook_enqueued BIGINT NOT NULL DEFAULT 0,
			webhook_delivered BIGINT NOT NULL DEFAULT 0,
			webhook_failed BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (client_id, day_utc, stripe)
		)`,
	} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("migrate pool webhook outbox: %w", err)
		}
	}

	for _, stmt := range []string{
		`ALTER TABLE pool_webhook_deliveries ADD COLUMN IF NOT EXISTS claim_token TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE pool_webhook_deliveries ADD COLUMN IF NOT EXISTS policy_version BIGINT NOT NULL DEFAULT 1`,
		`ALTER TABLE pool_webhook_deliveries DROP CONSTRAINT IF EXISTS pool_webhook_deliveries_status_check`,
		`ALTER TABLE pool_webhook_deliveries ADD CONSTRAINT pool_webhook_deliveries_status_check CHECK(status IN ('pending','sending','delivered','failed','canceled'))`,
	} {
		if _, err := s.txExecContext(ctx, tx, stmt); err != nil {
			return fmt.Errorf("upgrade postgres pool webhook schema: %w", err)
		}
	}
	return s.migratePoolDailyStatsStripes(ctx, tx)
}

const poolClientSelectCols = `id, project, mode, enabled, sender_filter, subject_filter,
	expires_at, request_rate, daily_claim_limit, active_lease_limit, daily_delivery_limit,
	webhook_enabled, webhook_url, webhook_secret_ciphertext, created_at`

func scanPoolClientRow(row rowScanner) (PoolClient, error) {
	var v PoolClient
	var expiresTS, createdTS int64
	var secretCipher string
	err := row.Scan(
		&v.ID, &v.Project, &v.Mode, &v.Enabled, &v.SenderFilter, &v.SubjectFilter,
		&expiresTS, &v.RequestRate, &v.DailyClaimLimit, &v.ActiveLeaseLimit, &v.DailyDeliveryLimit,
		&v.WebhookEnabled, &v.WebhookURL, &secretCipher, &createdTS,
	)
	if err != nil {
		return PoolClient{}, err
	}
	if v.Mode == "" {
		v.Mode = PoolClientModeExclusive
	}
	v.CreatedAt = time.Unix(0, createdTS).UTC()
	if expiresTS > 0 {
		t := time.Unix(0, expiresTS).UTC()
		v.ExpiresAt = &t
	}
	v.WebhookSecretConfigured = strings.TrimSpace(secretCipher) != ""
	return v, nil
}

func (s *Store) utcDayStartTimestamp(now time.Time) int64 {
	u := now.UTC()
	dayStart := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	return timestamp(dayStart)
}

func (s *Store) UpdatePoolClientPolicy(ctx context.Context, clientID string, in PoolClientPolicyInput) (PoolClient, error) {
	clientID = strings.TrimSpace(clientID)
	if clientID == "" || in.RequestRate < 0 || in.RequestRate > 60000 ||
		in.DailyClaimLimit < 0 || in.DailyClaimLimit > 1000000 ||
		in.ActiveLeaseLimit < 0 || in.ActiveLeaseLimit > 1000000 ||
		in.DailyDeliveryLimit < 0 || in.DailyDeliveryLimit > 1000000 {
		return PoolClient{}, ErrPoolInput
	}
	webhookURL := strings.TrimSpace(sanitizePostgresText(in.WebhookURL))
	if len(webhookURL) > 1024 {
		return PoolClient{}, ErrPoolInput
	}
	if in.WebhookEnabled && webhookURL == "" {
		return PoolClient{}, ErrPoolInput
	}
	expiresTS := int64(0)
	if in.ExpiresAt != nil && !in.ExpiresAt.IsZero() {
		expiresTS = timestamp(in.ExpiresAt.UTC())
	}

	var tx *sql.Tx
	var err error
	tx, err = s.db.BeginTx(ctx, nil)
	if err != nil {
		return PoolClient{}, err
	}
	defer func() { _ = tx.Rollback() }()

	lockSQL := `SELECT webhook_enabled, webhook_url, webhook_policy_version FROM pool_clients WHERE id = ? AND deleted_at=0`
	lockSQL += ` FOR UPDATE`
	var prevEnabled bool
	var prevURL string
	var prevPolicyVer int64
	if err := s.txQueryRowContext(ctx, tx, lockSQL, clientID).Scan(&prevEnabled, &prevURL, &prevPolicyVer); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PoolClient{}, ErrNotFound
		}
		return PoolClient{}, err
	}

	bumpPolicy := (prevEnabled && !in.WebhookEnabled) ||
		(prevURL != "" && prevURL != webhookURL) ||
		in.WebhookSecretCiphertext != nil ||
		(expiresTS > 0 && expiresTS <= timestamp(s.now().UTC()))
	nextPolicyVer := prevPolicyVer
	if bumpPolicy {
		nextPolicyVer = prevPolicyVer + 1
	}

	var res sql.Result
	if in.WebhookSecretCiphertext != nil {
		secretCT := *in.WebhookSecretCiphertext
		if secretCT != "" {
			upgradedSecret, _, upgradeErr := s.upgradeWebhookSecretV1(clientID, secretCT)
			if upgradeErr != nil {
				return PoolClient{}, upgradeErr
			}
			secretCT = upgradedSecret
		}
		if err := s.ensureCiphertextKeyAllowedTx(ctx, tx, secretCT); err != nil {
			return PoolClient{}, err
		}
		res, err = s.txExecContext(ctx, tx, `
			UPDATE pool_clients SET
				expires_at = ?, request_rate = ?, daily_claim_limit = ?,
				active_lease_limit = ?, daily_delivery_limit = ?,
				webhook_enabled = ?, webhook_url = ?, webhook_secret_ciphertext = ?,
				webhook_policy_version = ?
			WHERE id = ?`,
			expiresTS, in.RequestRate, in.DailyClaimLimit,
			in.ActiveLeaseLimit, in.DailyDeliveryLimit,
			in.WebhookEnabled, webhookURL, secretCT,
			nextPolicyVer, clientID,
		)
	} else {
		// Field-level update preserves any concurrently rotated secret when no new secret was submitted.
		res, err = s.txExecContext(ctx, tx, `
			UPDATE pool_clients SET
				expires_at = ?, request_rate = ?, daily_claim_limit = ?,
				active_lease_limit = ?, daily_delivery_limit = ?,
				webhook_enabled = ?, webhook_url = ?,
				webhook_policy_version = ?
			WHERE id = ?`,
			expiresTS, in.RequestRate, in.DailyClaimLimit,
			in.ActiveLeaseLimit, in.DailyDeliveryLimit,
			in.WebhookEnabled, webhookURL,
			nextPolicyVer, clientID,
		)
	}
	if err != nil {
		return PoolClient{}, err
	}
	if err := requireAffected(res, "pool client policy"); err != nil {
		return PoolClient{}, err
	}
	if bumpPolicy {
		_, _ = s.txExecContext(ctx, tx, `
			UPDATE pool_webhook_deliveries
			SET status = 'canceled', last_error = 'policy_revoked_or_rotated'
			WHERE client_id = ? AND status = 'pending' AND policy_version < ?`,
			clientID, nextPolicyVer,
		)
	}
	updated, err := scanPoolClientRow(s.txQueryRowContext(ctx, tx, `SELECT `+poolClientSelectCols+` FROM pool_clients WHERE id = ?`, clientID))
	if err != nil {
		return PoolClient{}, err
	}
	if err := tx.Commit(); err != nil {
		return PoolClient{}, err
	}
	s.webhookActivity.Store(nil)
	return updated, nil
}

// Keep the count only for the current archive batch. A new transaction must
// observe policy changes committed on other connections or by other servers.
type webhookActivity struct {
	tx    *sql.Tx
	count int64
}

func (s *Store) hasAliasWebhooksTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	if last := s.webhookActivity.Load(); last != nil && last.tx == tx {
		return last.count != 0, nil
	}
	current := &webhookActivity{tx: tx}
	if err := s.txQueryRowContext(ctx, tx, `SELECT count(*) FROM pool_clients
		WHERE enabled AND webhook_enabled AND webhook_url <> ''`).Scan(&current.count); err != nil {
		return false, err
	}
	s.webhookActivity.Store(current)
	return current.count != 0, nil
}

// enqueueAliasWebhookEventsTx runs inside ArchiveMessages' transaction so message
// archiving and outbox insertion commit or roll back together. Plaintext OTPs are
// never duplicated into pool_webhook_deliveries.
func (s *Store) enqueueAliasWebhookEventsTx(
	ctx context.Context,
	tx *sql.Tx,
	aliasID, messageID int64,
	hasOTP bool,
	fromJSON, toJSON, ccJSON, subject string,
	now time.Time,
) error {
	active, err := s.hasAliasWebhooksTx(ctx, tx)
	if err != nil || !active {
		return err
	}
	nowUTC := now.UTC()
	nowTS := timestamp(nowUTC)
	dayUTC := nowUTC.Format("2006-01-02")

	rows, err := s.txQueryContext(ctx, tx, `
		SELECT DISTINCT c.id
		FROM pool_clients c
		WHERE c.enabled = TRUE AND c.webhook_enabled = TRUE AND c.webhook_url <> ''
		  AND (
			EXISTS (SELECT 1 FROM pool_project_aliases ppa WHERE ppa.client_id = c.id AND ppa.alias_id = ?)
			OR EXISTS (
				SELECT 1 FROM pool_leases pl
				WHERE pl.client_id = c.id AND pl.alias_id = ?
				  AND (pl.state = 'used' OR (pl.state = 'leased' AND pl.expires_at > ?))
			)
		  )`, aliasID, aliasID, nowTS)
	if err != nil {
		return fmt.Errorf("query webhook subscribers for alias %d: %w", aliasID, err)
	}
	var clientIDs []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			_ = rows.Close()
			return err
		}
		clientIDs = append(clientIDs, cid)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(clientIDs) == 0 {
		return nil
	}
	sort.Strings(clientIDs)

	eventType := "mail.received"
	eventPrefix := "evt_mail"
	if hasOTP {
		eventType = "otp.extracted"
		eventPrefix = "evt_otp"
	}

	for _, cid := range clientIDs {
		lockSQL := `
			SELECT enabled, webhook_enabled, webhook_url, sender_filter, subject_filter,
			       expires_at, daily_delivery_limit, webhook_policy_version
			FROM pool_clients WHERE id = ?`
		lockSQL += ` FOR UPDATE`
		var enabled, whEnabled bool
		var whURL, senderFilter, subjectFilter string
		var expiresAt, policyVer int64
		var dailyDeliveryLimit int
		if err := s.txQueryRowContext(ctx, tx, lockSQL, cid).Scan(
			&enabled, &whEnabled, &whURL, &senderFilter, &subjectFilter,
			&expiresAt, &dailyDeliveryLimit, &policyVer,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		if !enabled || !whEnabled || strings.TrimSpace(whURL) == "" {
			continue
		}
		if expiresAt > 0 && expiresAt <= nowTS {
			continue
		}
		if !messageMatchesOTPFilter("", fromJSON, toJSON, ccJSON, subject, splitFilterTokens(senderFilter), splitFilterTokens(subjectFilter), "") {
			continue
		}
		if dailyDeliveryLimit > 0 {
			var usedToday int64
			if err := s.txQueryRowContext(ctx, tx, `
				SELECT COALESCE(SUM(webhook_enqueued), 0) FROM pool_client_daily_stats
				WHERE client_id = ? AND day_utc = ?`, cid, dayUTC,
			).Scan(&usedToday); err != nil {
				return err
			}
			if usedToday >= int64(dailyDeliveryLimit) {
				continue
			}
		}
		var pendingCount int
		if err := s.txQueryRowContext(ctx, tx, `
			SELECT COUNT(*) FROM pool_webhook_deliveries
			WHERE client_id = ? AND status IN ('pending','sending')`, cid,
		).Scan(&pendingCount); err != nil {
			return err
		}
		if pendingCount >= maxPendingWebhookPerKey {
			continue
		}
		eventID := fmt.Sprintf("%s_%s_%d_%d", eventPrefix, cid, aliasID, messageID)
		res, err := s.txExecContext(ctx, tx, `
			INSERT INTO pool_webhook_deliveries(
				event_id, client_id, alias_id, message_id, event_type, status, attempts, policy_version, created_at, next_retry_at
			) VALUES(?, ?, ?, ?, ?, 'pending', 0, ?, ?, ?)
			ON CONFLICT(event_id) DO NOTHING`,
			eventID, cid, aliasID, messageID, eventType, policyVer, nowTS, nowTS,
		)
		if err != nil {
			return fmt.Errorf("insert webhook outbox event: %w", err)
		}
		if err := s.journalWebhookTx(ctx, tx, eventID, whURL, "{}", eventType); err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 1 {
			if active, ok := activeArchivePublications.Load(tx); ok {
				active.(*archivePublicationTx).webhooksEnqueued = true
			}
			if _, err := s.txExecContext(ctx, tx, `
				INSERT INTO pool_client_daily_stats(client_id, day_utc, stripe, webhook_enqueued)
				VALUES(?, ?, (hashtext(?::text) & 31)::smallint, 1)
				ON CONFLICT(client_id, day_utc, stripe) DO UPDATE
				SET webhook_enqueued = pool_client_daily_stats.webhook_enqueued + 1`,
				cid, dayUTC, eventID,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) GetPoolUsageSummary(ctx context.Context, clientID string, days int) ([]PoolDailyUsageItem, error) {
	if days < 1 || days > 90 {
		days = 7
	}
	clientID = strings.TrimSpace(clientID)
	clientQuery := `SELECT id, project FROM pool_clients WHERE deleted_at=0`
	var clientArgs []any
	if clientID != "" {
		clientQuery += ` AND id = ?`
		clientArgs = append(clientArgs, clientID)
	}
	clientRows, err := s.queryContext(ctx, clientQuery+` ORDER BY created_at DESC`, clientArgs...)
	if err != nil {
		return nil, err
	}
	var clients []PoolClient
	for clientRows.Next() {
		var c PoolClient
		if err := clientRows.Scan(&c.ID, &c.Project); err != nil {
			_ = clientRows.Close()
			return nil, err
		}
		clients = append(clients, c)
	}
	if err := clientRows.Err(); err != nil {
		_ = clientRows.Close()
		return nil, err
	}
	if err := clientRows.Close(); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	items := make([]PoolDailyUsageItem, 0, len(clients)*min(days, 7))
	if len(clients) == 0 {
		return items, nil
	}
	cutoffStart := todayStart.AddDate(0, 0, -(days - 1))
	tomorrow := todayStart.AddDate(0, 0, 1)
	filter := ""
	if clientID != "" {
		filter = ` AND client_id = ?`
	}
	withFilter := func(args ...any) []any {
		if clientID != "" {
			args = append(args, clientID)
		}
		return args
	}
	activeByClient := make(map[string]int)
	if err := s.scanPoolUsageRows(ctx, "pool usage active leases", func(rows rowScanner) error {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		activeByClient[id] = count
		return nil
	}, `
		SELECT client_id, COUNT(*) FROM pool_leases
		WHERE (state = 'leased' AND expires_at > ?)`+filter+`
		GROUP BY client_id`, withFilter(timestamp(now))...); err != nil {
		return nil, err
	}
	usedFilter := ""
	if clientID != "" {
		usedFilter = ` AND l.client_id = ?`
	}
	usedByClient := make(map[string]int)
	if err := s.scanPoolUsageRows(ctx, "pool usage active used leases", func(rows rowScanner) error {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		usedByClient[id] = count
		return nil
	}, `
		SELECT l.client_id, COUNT(*) FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		WHERE l.state = 'used' AND al.enabled = TRUE AND a.enabled = TRUE`+usedFilter+`
		GROUP BY l.client_id`, withFilter()...); err != nil {
		return nil, err
	}
	sharedByClient := make(map[string]int)
	if err := s.scanPoolUsageRows(ctx, "pool usage shared aliases", func(rows rowScanner) error {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return err
		}
		sharedByClient[id] = count
		return nil
	}, `
		SELECT l.client_id, COUNT(DISTINCT l.alias_id) FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		WHERE l.lease_mode = 'shared' AND l.state = 'used' AND al.enabled = TRUE AND a.enabled = TRUE`+usedFilter+`
		GROUP BY l.client_id`, withFilter()...); err != nil {
		return nil, err
	}
	type usageKey struct {
		client, day string
	}
	stats := make(map[usageKey][3]int)
	if err := s.scanPoolUsageRows(ctx, "pool usage daily stats", func(rows rowScanner) error {
		var key usageKey
		var agg [3]int
		if err := rows.Scan(&key.client, &key.day, &agg[0], &agg[1], &agg[2]); err != nil {
			return err
		}
		stats[key] = agg
		return nil
	}, `
		SELECT client_id, day_utc, SUM(claims_count), SUM(webhook_delivered), SUM(webhook_failed)
		FROM pool_client_daily_stats WHERE day_utc >= ? AND day_utc < ?`+filter+`
		GROUP BY client_id, day_utc`, withFilter(cutoffStart.Format("2006-01-02"), tomorrow.Format("2006-01-02"))...); err != nil {
		return nil, err
	}
	type leaseKey struct {
		client string
		bucket int
	}
	leaseCounts := make(map[leaseKey]int)
	// Both dialects divide integer nanoseconds into UTC days, preserving midnight precision.
	if err := s.scanPoolUsageRows(ctx, "pool usage daily lease count", func(rows rowScanner) error {
		var key leaseKey
		var count int
		if err := rows.Scan(&key.client, &key.bucket, &count); err != nil {
			return err
		}
		leaseCounts[key] = count
		return nil
	}, `
		SELECT client_id, (created_at - ?) / 86400000000000 AS day_bucket, COUNT(*)
		FROM pool_leases WHERE created_at >= ? AND created_at < ?`+filter+`
		GROUP BY client_id, day_bucket`, withFilter(timestamp(cutoffStart), timestamp(cutoffStart), timestamp(tomorrow))...); err != nil {
		return nil, err
	}
	webhookCounts := make(map[leaseKey][2]int)
	if err := s.scanPoolUsageRows(ctx, "pool usage daily webhook count", func(rows rowScanner) error {
		var key leaseKey
		var agg [2]int
		if err := rows.Scan(&key.client, &key.bucket, &agg[0], &agg[1]); err != nil {
			return err
		}
		webhookCounts[key] = agg
		return nil
	}, `
		SELECT client_id, (created_at - ?) / 86400000000000 AS day_bucket,
		       COUNT(*) FILTER (WHERE status = 'delivered'),
		       COUNT(*) FILTER (WHERE status = 'failed')
		FROM pool_webhook_deliveries
		WHERE event_type <> 'webhook.test' AND created_at >= ? AND created_at < ?`+filter+`
		GROUP BY client_id, day_bucket`, withFilter(timestamp(cutoffStart), timestamp(cutoffStart), timestamp(tomorrow))...); err != nil {
		return nil, err
	}

	for _, c := range clients {
		for d := 0; d < days; d++ {
			start := todayStart.AddDate(0, 0, -d)
			dayStr := start.Format("2006-01-02")
			agg := stats[usageKey{c.ID, dayStr}]
			bucket := days - 1 - d
			leaseRowsCount := leaseCounts[leaseKey{c.ID, bucket}]
			whRows := webhookCounts[leaseKey{c.ID, bucket}]
			counts := mergePoolUsageCounts(agg, [3]int{leaseRowsCount, whRows[0], whRows[1]})
			claims, whDelivered, whFailed := counts[0], counts[1], counts[2]

			if d == 0 || claims > 0 || whDelivered > 0 || whFailed > 0 {
				items = append(items, PoolDailyUsageItem{
					Day:           dayStr,
					ClientID:      c.ID,
					Project:       c.Project,
					Claims:        claims,
					ActiveLeases:  activeByClient[c.ID],
					UsedAliases:   usedByClient[c.ID],
					SharedAliases: sharedByClient[c.ID],
					WebhookSent:   whDelivered,
					WebhookFailed: whFailed,
				})
			}
		}
	}
	return items, nil
}

// GetPoolUsageSummaryWithProjects returns the daily usage rows together with
// per-project live claimable inventory, occupied usage, and rolling window metrics.
func (s *Store) GetPoolUsageSummaryWithProjects(ctx context.Context, clientID string, days int) (PoolUsageSummaryPayload, error) {
	if days < 1 || days > 90 {
		days = 7
	}
	items, err := s.GetPoolUsageSummary(ctx, clientID, days)
	if err != nil {
		return PoolUsageSummaryPayload{}, err
	}
	poolAvailable, projects, err := s.GetPoolProjectOverviews(ctx, clientID, days)
	if err != nil {
		return PoolUsageSummaryPayload{}, err
	}
	return PoolUsageSummaryPayload{
		Days:          days,
		PoolAvailable: poolAvailable,
		Projects:      projects,
		Items:         items,
	}, nil
}

// GetPoolProjectOverviews computes live shared-pool claimable count and each
// project's real occupancy, claimable budget, and rolling window activity.
func (s *Store) GetPoolProjectOverviews(ctx context.Context, clientID string, days int) (int, []PoolProjectOverview, error) {
	if days < 1 || days > 90 {
		days = 7
	}
	clientID = strings.TrimSpace(clientID)
	now := s.now().UTC()
	nowTS := timestamp(now)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	windowStart := todayStart.AddDate(0, 0, -(days - 1))
	tomorrow := todayStart.AddDate(0, 0, 1)
	since24h := now.Add(-24 * time.Hour)

	var poolAvailable int
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*) FROM pool_members m
		JOIN aliases al ON al.id = m.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE m.state = 'available'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND `+poolClaimableAliasSQL).Scan(&poolAvailable); err != nil {
		return 0, nil, fmt.Errorf("pool project overview available count: %w", err)
	}

	clientQuery := `SELECT ` + poolClientSelectCols + ` FROM pool_clients WHERE deleted_at=0`
	var clientArgs []any
	if clientID != "" {
		clientQuery += ` AND id = ?`
		clientArgs = append(clientArgs, clientID)
	}
	clientRows, err := s.queryContext(ctx, clientQuery+` ORDER BY created_at DESC`, clientArgs...)
	if err != nil {
		return 0, nil, err
	}
	clients := make([]PoolClient, 0)
	for clientRows.Next() {
		c, scanErr := scanPoolClientRow(clientRows)
		if scanErr != nil {
			_ = clientRows.Close()
			return 0, nil, scanErr
		}
		clients = append(clients, c)
	}
	if err := clientRows.Err(); err != nil {
		_ = clientRows.Close()
		return 0, nil, err
	}
	if err := clientRows.Close(); err != nil {
		return 0, nil, err
	}
	if len(clients) == 0 {
		return poolAvailable, []PoolProjectOverview{}, nil
	}

	filter := ""
	withFilter := func(args ...any) []any {
		if clientID != "" {
			args = append(args, clientID)
		}
		return args
	}
	if clientID != "" {
		filter = ` AND l.client_id = ?`
	}

	type leaseAgg struct {
		usedActive     int
		usedSuspended  int
		leasingNow     int
		quotaOccupied  int
		totalUsed      int
		totalClaims    int
		claimsToday    int
		claims24h      int
		claimsInWindow int
		lastClaimTS    int64
	}
	leaseByClient := make(map[string]leaseAgg, len(clients))
	if err := s.scanPoolUsageRows(ctx, "pool project overview leases", func(rows rowScanner) error {
		var id string
		var a leaseAgg
		if err := rows.Scan(
			&id, &a.usedActive, &a.usedSuspended, &a.leasingNow, &a.quotaOccupied,
			&a.totalUsed, &a.totalClaims, &a.claimsToday, &a.claims24h, &a.claimsInWindow, &a.lastClaimTS,
		); err != nil {
			return err
		}
		leaseByClient[id] = a
		return nil
	}, `
		SELECT l.client_id,
			COUNT(*) FILTER (WHERE l.state = 'used' AND al.id IS NOT NULL AND al.enabled = TRUE AND a.enabled = TRUE),
			COUNT(*) FILTER (WHERE l.state = 'used' AND al.id IS NOT NULL AND (NOT al.enabled OR NOT a.enabled)),
			COUNT(*) FILTER (WHERE l.state = 'leased' AND l.expires_at > ?),
			COUNT(*) FILTER (WHERE l.state = 'used' OR (l.state = 'leased' AND l.expires_at > ?)),
			COUNT(*) FILTER (WHERE l.state IN ('used','retiring','retired')),
			COUNT(*),
			COUNT(*) FILTER (WHERE l.created_at >= ?),
			COUNT(*) FILTER (WHERE l.created_at >= ?),
			COUNT(*) FILTER (WHERE l.created_at >= ?),
			COALESCE(MAX(l.created_at), 0)
		FROM pool_leases l
		LEFT JOIN aliases al ON al.id = l.alias_id
		LEFT JOIN accounts a ON a.id = al.account_id
		WHERE 1=1`+filter+`
		GROUP BY l.client_id`,
		withFilter(nowTS, nowTS, timestamp(todayStart), timestamp(since24h), timestamp(windowStart))...); err != nil {
		return 0, nil, err
	}

	plainFilter := ""
	if clientID != "" {
		plainFilter = ` AND client_id = ?`
	}
	var sharedPoolAvailable int
	if err := s.queryRowContext(ctx, `
		SELECT COUNT(*) FROM aliases al
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND al.pool_track IN ('unclaimed', 'shared')
		  AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id = a.id AND sh.state <> 'healthy')
		  AND `+poolUnconsumedAliasSQL+`
		  AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id = al.id AND retiring.state = 'retiring')`).Scan(&sharedPoolAvailable); err != nil {
		return 0, nil, fmt.Errorf("pool project overview shared available count: %w", err)
	}

	sharedClaimedByClient := make(map[string]int, len(clients))
	if err := s.scanPoolUsageRows(ctx, "pool project overview shared claimed aliases", func(rows rowScanner) error {
		var id string
		var cnt int
		if err := rows.Scan(&id, &cnt); err != nil {
			return err
		}
		sharedClaimedByClient[id] = cnt
		return nil
	}, `
		SELECT l.client_id, COUNT(DISTINCT l.alias_id)
		FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE l.lease_mode = 'shared'
		  AND a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND al.pool_track IN ('unclaimed', 'shared')
		  AND NOT EXISTS (SELECT 1 FROM account_self_heal sh WHERE sh.account_id = a.id AND sh.state <> 'healthy')
		  AND `+poolUnconsumedAliasSQL+`
		  AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id = al.id AND retiring.state = 'retiring')`+filter+`
		GROUP BY l.client_id`, withFilter()...); err != nil {
		return 0, nil, err
	}

	sharedByClient := make(map[string]int, len(clients))
	if err := s.scanPoolUsageRows(ctx, "pool project overview shared aliases", func(rows rowScanner) error {
		var id string
		var cnt int
		if err := rows.Scan(&id, &cnt); err != nil {
			return err
		}
		sharedByClient[id] = cnt
		return nil
	}, `
		SELECT l.client_id, COUNT(DISTINCT l.alias_id)
		FROM pool_leases l
		JOIN aliases al ON al.id = l.alias_id
		JOIN accounts a ON a.id = al.account_id
		LEFT JOIN account_mailbox_settings ms ON ms.account_id = a.id
		WHERE l.lease_mode = 'shared' AND l.state = 'used'
		  AND a.enabled = TRUE AND al.enabled = TRUE
		  AND al.credential_mode = 'v2' AND al.credential_version > 0 AND al.credential_ciphertext <> ''
		  AND COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'
		  AND COALESCE(ms.mailbox_type, 'icloud') = 'icloud'
		  AND NOT EXISTS (SELECT 1 FROM pool_leases retiring WHERE retiring.alias_id = al.id AND retiring.state = 'retiring')`+filter+`
		GROUP BY l.client_id`, withFilter()...); err != nil {
		return 0, nil, err
	}

	type statAgg struct {
		claimsToday  int
		claimsWindow int
		whDelivered  int
		whFailed     int
	}
	dailyStatsByClient := make(map[string]statAgg, len(clients))
	if err := s.scanPoolUsageRows(ctx, "pool project overview daily stats", func(rows rowScanner) error {
		var id string
		var st statAgg
		if err := rows.Scan(&id, &st.claimsToday, &st.claimsWindow, &st.whDelivered, &st.whFailed); err != nil {
			return err
		}
		dailyStatsByClient[id] = st
		return nil
	}, `
		SELECT client_id,
			COALESCE(SUM(CASE WHEN day_utc = ? THEN claims_count ELSE 0 END), 0),
			COALESCE(SUM(claims_count), 0),
			COALESCE(SUM(webhook_delivered), 0),
			COALESCE(SUM(webhook_failed), 0)
		FROM pool_client_daily_stats
		WHERE day_utc >= ? AND day_utc < ?`+plainFilter+`
		GROUP BY client_id`,
		withFilter(todayStart.Format("2006-01-02"), windowStart.Format("2006-01-02"), tomorrow.Format("2006-01-02"))...); err != nil {
		return 0, nil, err
	}

	whOutboxByClient := make(map[string][2]int, len(clients))
	if err := s.scanPoolUsageRows(ctx, "pool project overview webhook outbox", func(rows rowScanner) error {
		var id string
		var agg [2]int
		if err := rows.Scan(&id, &agg[0], &agg[1]); err != nil {
			return err
		}
		whOutboxByClient[id] = agg
		return nil
	}, `
		SELECT client_id,
			COUNT(*) FILTER (WHERE status = 'delivered'),
			COUNT(*) FILTER (WHERE status = 'failed')
		FROM pool_webhook_deliveries
		WHERE event_type <> 'webhook.test' AND created_at >= ? AND created_at < ?`+plainFilter+`
		GROUP BY client_id`,
		withFilter(timestamp(windowStart), timestamp(tomorrow))...); err != nil {
		return 0, nil, err
	}

	overviews := make([]PoolProjectOverview, 0, len(clients))
	for _, c := range clients {
		la := leaseByClient[c.ID]
		st := dailyStatsByClient[c.ID]
		wh := whOutboxByClient[c.ID]
		claimsToday := max(la.claimsToday, st.claimsToday)
		counts := mergePoolUsageCounts([3]int{st.claimsWindow, st.whDelivered, st.whFailed}, [3]int{la.claimsInWindow, wh[0], wh[1]})
		claimsWindow, whDelivered, whFailed := counts[0], counts[1], counts[2]
		expired := c.ExpiresAt != nil && !now.Before(*c.ExpiresAt)

		projPoolAvailable := poolAvailable
		claimable := poolAvailable
		if c.Mode == PoolClientModeShared {
			projPoolAvailable = sharedPoolAvailable
			claimable = max(0, sharedPoolAvailable-sharedClaimedByClient[c.ID])
		}
		limitReason := ""
		if !c.Enabled {
			claimable = 0
			limitReason = "disabled"
		} else if expired {
			claimable = 0
			limitReason = "expired"
		} else {
			if c.DailyClaimLimit > 0 {
				remDaily := max(0, c.DailyClaimLimit-claimsToday)
				if remDaily < claimable {
					claimable = remDaily
					limitReason = "daily_limit"
				}
			}
			if c.ActiveLeaseLimit > 0 {
				remActive := max(0, c.ActiveLeaseLimit-la.quotaOccupied)
				if remActive < claimable {
					claimable = remActive
					limitReason = "active_limit"
				}
			}
			if claimable == 0 && limitReason == "" {
				limitReason = "pool_empty"
			}
		}

		var lastClaimAt *time.Time
		if la.lastClaimTS > 0 {
			t := time.Unix(0, la.lastClaimTS).UTC()
			lastClaimAt = &t
		}
		overviews = append(overviews, PoolProjectOverview{
			ClientID:                 c.ID,
			Project:                  c.Project,
			Mode:                     c.Mode,
			Enabled:                  c.Enabled,
			Expired:                  expired,
			WebhookEnabled:           c.WebhookEnabled,
			PoolAvailable:            projPoolAvailable,
			ClaimableNow:             claimable,
			ClaimableLimitReason:     limitReason,
			UsedActive:               la.usedActive,
			UsedSuspended:            la.usedSuspended,
			LeasingNow:               la.leasingNow,
			SharedAliases:            sharedByClient[c.ID],
			QuotaOccupied:            la.quotaOccupied,
			TotalUsedAllTime:         la.totalUsed,
			TotalClaimsAllTime:       la.totalClaims,
			ClaimsToday:              claimsToday,
			Claims24h:                la.claims24h,
			ClaimsInWindow:           claimsWindow,
			WebhookDeliveredInWindow: whDelivered,
			WebhookFailedInWindow:    whFailed,
			LastClaimAt:              lastClaimAt,
		})
	}
	return poolAvailable, overviews, nil
}

// LastTrusted2FASuccessAt returns the most recent timestamp when this account actually
// completed a local 6-digit trusted device code generation or APS sign-in approval,
// excluding generic session keep-alive or existing-session checks.
func (s *Store) LastTrusted2FASuccessAt(ctx context.Context, accountID int64) (*time.Time, error) {
	var auditTS int64
	err := s.queryRowContext(ctx, `
		SELECT COALESCE(MAX(created_at), 0) FROM audit_logs
		WHERE resource_type = 'account' AND resource_id = ?
		  AND (
			(action = 'apple_device_code' AND result = 'success')
			OR (action = 'apple_aps_respond' AND result IN ('allow', 'approve', 'success'))
			OR (action = 'challenge_approve' AND result = 'approved')
		  )`, fmt.Sprintf("%d", accountID),
	).Scan(&auditTS)
	if err != nil {
		return nil, err
	}
	var resolvedMS int64
	_ = s.queryRowContext(ctx, `
		SELECT COALESCE(MAX(resolved_at), 0) FROM auth_challenges
		WHERE account_id = ? AND purpose IN ('aps_approval', 'circle_pairing') AND status = 'approved'`,
		accountID,
	).Scan(&resolvedMS)
	var latest time.Time
	if auditTS > 0 {
		latest = time.Unix(0, auditTS).UTC()
	}
	if resolvedMS > 0 {
		if resolvedTime := deviceFirstTime(resolvedMS); resolvedTime.After(latest) {
			latest = resolvedTime
		}
	}
	if latest.IsZero() {
		return nil, nil
	}
	return &latest, nil
}

// PrunePoolHistory bounds unreferenced idempotency keys, completed webhook rows,
// and daily stats older than the 90-day reporting window (retaining today + 90 past days).
func (s *Store) PrunePoolHistory(ctx context.Context) error {
	nowUTC := s.now().UTC()
	cutoff := timestamp(nowUTC.Add(-poolHistoryRetention))
	if err := s.deleteHistoryBatches(ctx, `WITH batch AS (SELECT id FROM pool_webhook_deliveries WHERE status IN ('delivered','failed','canceled') AND created_at<? ORDER BY id LIMIT 500)
		DELETE FROM pool_webhook_deliveries WHERE id IN (SELECT id FROM batch)`, cutoff); err != nil {
		return err
	}
	todayStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	oldestKeptDay := todayStart.AddDate(0, 0, -90).Format("2006-01-02")
	if err := s.deleteHistoryBatches(ctx, `WITH batch AS (
			SELECT client_id, day_utc, stripe FROM pool_client_daily_stats
			WHERE day_utc < ? ORDER BY day_utc, client_id, stripe LIMIT 500
		)
		DELETE FROM pool_client_daily_stats WHERE (client_id, day_utc, stripe) IN
			(SELECT client_id, day_utc, stripe FROM batch)`, oldestKeptDay); err != nil {
		return err
	}
	return s.pruneCompletePoolRequests(ctx, cutoff)
}

func (s *Store) scanPoolUsageRows(ctx context.Context, operation string, aggregate func(rowScanner) error, query string, args ...any) error {
	rows, err := s.queryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	return consumeStoreRows(rows, aggregate)
}

// Stored daily totals and surviving detail rows describe the same events.
func mergePoolUsageCounts(stored, detail [3]int) [3]int {
	return [3]int{max(stored[0], detail[0]), max(stored[1], detail[1]), max(stored[2], detail[2])}
}
