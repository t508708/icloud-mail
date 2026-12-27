package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

var ErrWebhookReplayConflict = errors.New("webhook delivery is not replayable")

type WebhookDelivery struct {
	ID           int64      `json:"id"`
	EventID      string     `json:"event_id"`
	EventType    string     `json:"event_type"`
	ClientID     string     `json:"client_id"`
	TargetURL    string     `json:"target_url"`
	PayloadJSON  string     `json:"payload_json"`
	Status       string     `json:"status"`
	HTTPStatus   int        `json:"http_status"`
	DurationMS   int64      `json:"duration_ms"`
	AttemptCount int        `json:"attempt_count"`
	ErrorSummary string     `json:"error_summary"`
	CreatedAt    time.Time  `json:"created_at"`
	DeliveredAt  *time.Time `json:"delivered_at"`
}

type WebhookDeliveryPage struct {
	Items   []WebhookDelivery `json:"items"`
	Total   int64             `json:"total"`
	Summary map[string]int64  `json:"summary"`
}

func NormalizedWebhookEvent(event string) string {
	switch event {
	case "otp.extracted":
		return "mail.otp.extracted"
	case "webhook.test":
		return "webhook.ping"
	default:
		return event
	}
}

// Only the current project configuration is used for outbound requests.
func redactWebhookURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.Fragment = nil, ""
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

func redactWebhookPayload(raw string) string {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return "{}"
	}
	var redact func(any)
	redact = func(v any) {
		switch item := v.(type) {
		case map[string]any:
			for key, child := range item {
				if strings.Contains(strings.ToLower(key), "otp") {
					item[key] = "[REDACTED]"
				} else {
					redact(child)
				}
			}
		case []any:
			for _, child := range item {
				redact(child)
			}
		}
	}
	redact(value)
	encoded, err := json.Marshal(value)
	if err != nil {
		return "{}"
	}
	return string(encoded)
}

func (s *Store) migrateWebhookDeliveries(ctx context.Context, tx *sql.Tx) error {
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS webhook_deliveries (
		id BIGINT PRIMARY KEY REFERENCES pool_webhook_deliveries(id) ON DELETE CASCADE,
		event_id TEXT NOT NULL UNIQUE, event_type TEXT NOT NULL, client_id TEXT NOT NULL,
		target_url TEXT NOT NULL DEFAULT '', payload_json TEXT NOT NULL DEFAULT '{}',
		status TEXT NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','delivered','failed','dead_letter')),
		http_status INTEGER NOT NULL DEFAULT 0, duration_ms BIGINT NOT NULL DEFAULT 0,
		attempt_count INTEGER NOT NULL DEFAULT 0, error_summary TEXT NOT NULL DEFAULT '',
		created_at BIGINT NOT NULL, delivered_at BIGINT NOT NULL DEFAULT 0,
		claim_token TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX IF NOT EXISTS webhook_deliveries_client_status ON webhook_deliveries(client_id,status,id)`,
		`INSERT INTO webhook_deliveries(id,event_id,event_type,client_id,status,http_status,attempt_count,error_summary,created_at,delivered_at)
		SELECT id,event_id,CASE event_type WHEN 'otp.extracted' THEN 'mail.otp.extracted' WHEN 'webhook.test' THEN 'webhook.ping' ELSE event_type END,client_id,
		CASE status WHEN 'delivered' THEN 'delivered' WHEN 'failed' THEN 'dead_letter' WHEN 'canceled' THEN 'dead_letter' ELSE 'pending' END,
		http_status,attempts,'',created_at,delivered_at FROM pool_webhook_deliveries WHERE TRUE ON CONFLICT(id) DO NOTHING`,
	} {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return err
		}
	}
	// Existing policy/retention cancellation paths update the outbox directly.
	// Mirror those changes atomically without adding writes to read handlers.
	statements := []string{
		`CREATE OR REPLACE FUNCTION sync_webhook_delivery_cancellation() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
	UPDATE webhook_deliveries SET status='dead_letter',error_summary=NEW.last_error WHERE id=NEW.id; RETURN NEW; END $$`,
		`DROP TRIGGER IF EXISTS webhook_delivery_cancelled ON pool_webhook_deliveries`,
		`CREATE TRIGGER webhook_delivery_cancelled AFTER UPDATE OF status ON pool_webhook_deliveries FOR EACH ROW WHEN (NEW.status='canceled') EXECUTE FUNCTION sync_webhook_delivery_cancellation()`,
	}
	for _, q := range statements {
		if _, err := s.txExecContext(ctx, tx, q); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) journalWebhookTx(ctx context.Context, tx *sql.Tx, eventID, target, payload, event string) error {
	if _, err := s.txExecContext(ctx, tx, `WITH stale AS (
		SELECT id FROM webhook_deliveries
		WHERE status='pending' AND created_at<?
			AND NOT EXISTS (SELECT 1 FROM pool_webhook_deliveries p WHERE p.id=webhook_deliveries.id AND p.status IN ('pending','sending'))
		ORDER BY created_at ASC, id ASC LIMIT 50
	) DELETE FROM webhook_deliveries WHERE id IN (SELECT id FROM stale)`, timestamp(s.now().Add(-24*time.Hour))); err != nil {
		return err
	}
	_, err := s.txExecContext(ctx, tx, `INSERT INTO webhook_deliveries(id,event_id,event_type,client_id,target_url,payload_json,created_at)
	SELECT id,event_id,?,client_id,?,?,created_at FROM pool_webhook_deliveries WHERE event_id=?
	ON CONFLICT(id) DO NOTHING`, NormalizedWebhookEvent(event), redactWebhookURL(target), payload, eventID)
	return err
}

// PrepareWebhookDelivery freezes the first payload for byte-identical retries.
// The claim token prevents an expired worker from changing a newer attempt.
func (s *Store) PrepareWebhookDelivery(ctx context.Context, d PoolWebhookDelivery, body []byte) ([]byte, error) {
	tx, err := s.webhookWriteTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	lock := `SELECT id FROM pool_webhook_deliveries WHERE id=? AND status='sending' AND claim_token=?`
	lock += ` FOR UPDATE`
	var lockedID int64
	if err = s.txQueryRowContext(ctx, tx, lock, d.ID, d.ClaimToken).Scan(&lockedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrWebhookReplayConflict
		}
		return nil, err
	}
	res, err := s.txExecContext(ctx, tx, `UPDATE webhook_deliveries SET target_url=?,
	payload_json=CASE WHEN payload_json='{}' THEN ? ELSE payload_json END,
	attempt_count=attempt_count+1,claim_token=?,status='pending',duration_ms=0
	WHERE id=? AND EXISTS (SELECT 1 FROM pool_webhook_deliveries d WHERE d.id=? AND d.status='sending' AND d.claim_token=?)`,
		redactWebhookURL(d.WebhookURL), string(body), d.ClaimToken, d.ID, d.ID, d.ClaimToken)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, ErrWebhookReplayConflict
	}
	var payload string
	if err = s.txQueryRowContext(ctx, tx, `SELECT payload_json FROM webhook_deliveries WHERE id=?`, d.ID).Scan(&payload); err != nil {
		return nil, err
	}
	if !json.Valid([]byte(payload)) {
		return nil, ErrPoolInput
	}
	return []byte(payload), tx.Commit()
}

func (s *Store) RecordWebhookDuration(ctx context.Context, d PoolWebhookDelivery, duration time.Duration) error {
	_, err := s.execContext(ctx, `UPDATE webhook_deliveries SET duration_ms=? WHERE id=? AND claim_token=?`, duration.Milliseconds(), d.ID, d.ClaimToken)
	return err
}

func (s *Store) ListWebhookDeliveries(ctx context.Context, clientID, status string, limit, offset int) (WebhookDeliveryPage, error) {
	page := WebhookDeliveryPage{Items: []WebhookDelivery{}, Summary: map[string]int64{"pending": 0, "delivered": 0, "failed": 0, "dead_letter": 0}}
	if limit < 1 || limit > 200 || offset < 0 || (status != "" && status != "pending" && status != "delivered" && status != "failed" && status != "dead_letter") {
		return page, ErrPoolInput
	}
	var conds []string
	var args []any
	if clientID != "" {
		conds = append(conds, `client_id=?`)
		args = append(args, clientID)
	}
	if status != "" {
		conds = append(conds, `status=?`)
		args = append(args, status)
	}
	filter := ` FROM webhook_deliveries`
	if len(conds) > 0 {
		filter += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	if err := s.queryRowContext(ctx, `SELECT COUNT(*)`+filter, args...).Scan(&page.Total); err != nil {
		return page, err
	}
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.queryContext(ctx, `SELECT id,event_id,event_type,client_id,target_url,payload_json,status,http_status,duration_ms,attempt_count,error_summary,created_at,delivered_at`+filter+` ORDER BY id DESC LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return page, err
	}
	for rows.Next() {
		var d WebhookDelivery
		var created, delivered int64
		if err = rows.Scan(&d.ID, &d.EventID, &d.EventType, &d.ClientID, &d.TargetURL, &d.PayloadJSON, &d.Status, &d.HTTPStatus, &d.DurationMS, &d.AttemptCount, &d.ErrorSummary, &created, &delivered); err != nil {
			rows.Close()
			return page, err
		}
		d.CreatedAt = time.Unix(0, created).UTC()
		d.PayloadJSON = redactWebhookPayload(d.PayloadJSON)
		if delivered > 0 {
			v := time.Unix(0, delivered).UTC()
			d.DeliveredAt = &v
		}
		page.Items = append(page.Items, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return page, err
	}
	summaryQuery := `SELECT status,COUNT(*) FROM webhook_deliveries`
	var summaryArgs []any
	if clientID != "" {
		summaryQuery += ` WHERE client_id=?`
		summaryArgs = append(summaryArgs, clientID)
	}
	summaryQuery += ` GROUP BY status`
	rows, err = s.queryContext(ctx, summaryQuery, summaryArgs...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var status string
		var n int64
		if err = rows.Scan(&status, &n); err != nil {
			return page, err
		}
		page.Summary[status] = n
	}
	return page, rows.Err()
}

func (s *Store) ReplayWebhookDelivery(ctx context.Context, id int64) error {
	// Lock the client before the outbox, as policy changes and completion do.
	var clientID string
	if err := s.queryRowContext(ctx, `SELECT client_id FROM webhook_deliveries WHERE id=?`, id).Scan(&clientID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	tx, err := s.poolTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	lock := `SELECT webhook_policy_version FROM pool_clients WHERE id=?`
	lock += ` FOR UPDATE`
	var policy int64
	if err = s.txQueryRowContext(ctx, tx, lock, clientID).Scan(&policy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	var event, status string
	var aliasID int64
	lock = `SELECT event_type,status,alias_id FROM pool_webhook_deliveries WHERE id=?`
	lock += ` FOR UPDATE`
	if err = s.txQueryRowContext(ctx, tx, lock, id).Scan(&event, &status, &aliasID); err != nil {
		return err
	}
	if status != "failed" && status != "canceled" {
		return ErrWebhookReplayConflict
	}
	ok, _, err := s.clientStillAuthorizedForDeliveryTx(ctx, tx, clientID, event, aliasID, policy, timestamp(s.now()))
	if err != nil {
		return err
	}
	if !ok {
		return ErrPoolClosed
	}
	// Sandbox events share the unbilled ping queue but still require a signed,
	// enabled project webhook when manually replayed after a policy change.
	var payload string
	if err = s.txQueryRowContext(ctx, tx, `SELECT payload_json FROM webhook_deliveries WHERE id=?`, id).Scan(&payload); err != nil {
		return err
	}
	var envelope struct {
		Sandbox bool `json:"sandbox"`
	}
	if err = json.Unmarshal([]byte(payload), &envelope); err != nil {
		return err
	}
	if envelope.Sandbox {
		var enabled bool
		var secret string
		if err = s.txQueryRowContext(ctx, tx, `SELECT webhook_enabled,webhook_secret_ciphertext FROM pool_clients WHERE id=?`, clientID).Scan(&enabled, &secret); err != nil {
			return err
		}
		if !enabled || strings.TrimSpace(secret) == "" {
			return ErrPoolClosed
		}
	}
	var pending int
	if err = s.txQueryRowContext(ctx, tx, `SELECT COUNT(*) FROM pool_webhook_deliveries WHERE client_id=? AND status IN ('pending','sending')`, clientID).Scan(&pending); err != nil {
		return err
	}
	if pending >= maxPendingWebhookPerKey {
		return ErrPoolQuotaExceeded
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE pool_webhook_deliveries SET status='pending',attempts=0,claim_token='',policy_version=?,http_status=0,last_error='',delivered_at=0,next_retry_at=? WHERE id=?`, policy, timestamp(s.now()), id); err != nil {
		return err
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE webhook_deliveries SET status='pending',http_status=0,error_summary='',delivered_at=0,claim_token='' WHERE id=?`, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.NotifyWebhookDeliveries()
	return nil
}

func (s *Store) EnqueueSandboxWebhook(ctx context.Context, clientID string) (PoolWebhookDelivery, error) {
	return s.enqueueWebhookPing(ctx, strings.TrimSpace(clientID), true)
}

func (s *Store) webhookWriteTx(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, nil)
}
