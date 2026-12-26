package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const maxPendingTestWebhooksPerKey = 3

func (s *Store) EnqueueWebhookTestEvent(ctx context.Context, clientID string) (PoolWebhookDelivery, error) {
	return s.enqueueWebhookPing(ctx, clientID, false)
}

func (s *Store) enqueueWebhookPing(ctx context.Context, clientID string, sandbox bool) (PoolWebhookDelivery, error) {
	clientID = strings.TrimSpace(clientID)
	var tx *sql.Tx
	var err error
	tx, err = s.db.BeginTx(ctx, nil)
	if err != nil {
		return PoolWebhookDelivery{}, err
	}
	defer func() { _ = tx.Rollback() }()

	lockSQL := `
		SELECT project, enabled, expires_at, webhook_url, webhook_policy_version, webhook_enabled, webhook_secret_ciphertext
		FROM pool_clients WHERE id = ?`
	lockSQL += ` FOR UPDATE`
	var proj, whURL string
	var enabled bool
	var webhookEnabled bool
	var secret string
	var expiresTS, policyVer int64
	err = s.txQueryRowContext(ctx, tx, lockSQL, clientID).Scan(&proj, &enabled, &expiresTS, &whURL, &policyVer, &webhookEnabled, &secret)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return PoolWebhookDelivery{}, ErrNotFound
		}
		return PoolWebhookDelivery{}, err
	}
	now := s.now().UTC()
	nowTS := timestamp(now)
	if !enabled {
		return PoolWebhookDelivery{}, ErrPoolClosed
	}
	if expiresTS > 0 && expiresTS <= nowTS {
		return PoolWebhookDelivery{}, ErrPoolClientExpired
	}
	if strings.TrimSpace(whURL) == "" {
		return PoolWebhookDelivery{}, ErrPoolInput
	}
	if sandbox && (!webhookEnabled || strings.TrimSpace(secret) == "") {
		return PoolWebhookDelivery{}, ErrPoolInput
	}
	var totalPending, testPending int
	if err := s.txQueryRowContext(ctx, tx, `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN event_type = 'webhook.test' THEN 1 ELSE 0 END), 0)
		FROM pool_webhook_deliveries
		WHERE client_id = ? AND status IN ('pending','sending')`, clientID,
	).Scan(&totalPending, &testPending); err != nil {
		return PoolWebhookDelivery{}, err
	}
	if totalPending >= maxPendingWebhookPerKey || testPending >= maxPendingTestWebhooksPerKey {
		return PoolWebhookDelivery{}, ErrPoolQuotaExceeded
	}
	randID, err := poolID()
	if err != nil {
		return PoolWebhookDelivery{}, err
	}
	eventID := "evt_test_" + randID[:24]
	if _, err := s.txExecContext(ctx, tx, `
		INSERT INTO pool_webhook_deliveries(
			event_id, client_id, alias_id, message_id, event_type, status, attempts, policy_version, created_at, next_retry_at
		) VALUES(?, ?, 0, 0, 'webhook.test', 'pending', 0, ?, ?, ?)`,
		eventID, clientID, policyVer, nowTS, nowTS,
	); err != nil {
		return PoolWebhookDelivery{}, err
	}
	payload, event := "{}", "webhook.ping"
	if sandbox {
		event = "mail.otp.extracted"
		body, _ := json.Marshal(map[string]any{"event_id": eventID, "event_type": event, "project": proj, "timestamp": now.Format(time.RFC3339), "sandbox": true, "email": "sbx_demo@example.invalid", "otp": "849201"})
		payload = string(body)
	}
	if err := s.journalWebhookTx(ctx, tx, eventID, whURL, payload, event); err != nil {
		return PoolWebhookDelivery{}, err
	}
	var id int64
	if err := s.txQueryRowContext(ctx, tx, `SELECT id FROM pool_webhook_deliveries WHERE event_id=?`, eventID).Scan(&id); err != nil {
		return PoolWebhookDelivery{}, err
	}
	if err := tx.Commit(); err != nil {
		return PoolWebhookDelivery{}, err
	}
	s.NotifyWebhookDeliveries()
	return PoolWebhookDelivery{
		ID:            id,
		EventID:       eventID,
		ClientID:      clientID,
		Project:       proj,
		EventType:     "webhook.test",
		Status:        "pending",
		PolicyVersion: policyVer,
		CreatedAt:     now,
		NextRetryAt:   now,
	}, nil
}

func (s *Store) ListPoolWebhookDeliveries(ctx context.Context, clientID string, limit int) ([]PoolWebhookDelivery, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := s.queryContext(ctx, `
		SELECT d.id, d.event_id, d.client_id, c.project, d.alias_id, d.message_id, d.event_type,
		       d.status, d.attempts, d.http_status, d.last_error, d.created_at, d.next_retry_at, d.delivered_at
		FROM pool_webhook_deliveries d
		JOIN pool_clients c ON c.id = d.client_id
		WHERE d.client_id = ?
		ORDER BY d.id DESC LIMIT ?`, strings.TrimSpace(clientID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PoolWebhookDelivery, 0, limit)
	for rows.Next() {
		var item PoolWebhookDelivery
		var createdTS, retryTS, deliveredTS int64
		if err := rows.Scan(
			&item.ID, &item.EventID, &item.ClientID, &item.Project, &item.AliasID, &item.MessageID, &item.EventType,
			&item.Status, &item.Attempts, &item.HTTPStatus, &item.LastError, &createdTS, &retryTS, &deliveredTS,
		); err != nil {
			return nil, err
		}
		item.CreatedAt = time.Unix(0, createdTS).UTC()
		item.NextRetryAt = time.Unix(0, retryTS).UTC()
		if deliveredTS > 0 {
			t := time.Unix(0, deliveredTS).UTC()
			item.DeliveredAt = &t
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) clientStillAuthorizedForDeliveryTx(
	ctx context.Context,
	tx *sql.Tx,
	clientID, eventType string,
	aliasID, deliveryPolicyVer, nowTS int64,
) (bool, string, error) {
	var enabled, whEnabled bool
	var expiresTS, curPolicyVer int64
	var whURL string
	err := s.txQueryRowContext(ctx, tx, `
		SELECT enabled, webhook_enabled, expires_at, webhook_url, webhook_policy_version
		FROM pool_clients WHERE id = ?`, clientID,
	).Scan(&enabled, &whEnabled, &expiresTS, &whURL, &curPolicyVer)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "client_deleted", nil
	}
	if err != nil {
		return false, "", err
	}
	if !enabled {
		return false, "client_disabled", nil
	}
	if expiresTS > 0 && expiresTS <= nowTS {
		return false, "client_expired", nil
	}
	if strings.TrimSpace(whURL) == "" || (eventType != "webhook.test" && !whEnabled) {
		return false, "webhook_disabled", nil
	}
	if deliveryPolicyVer > 0 && curPolicyVer != deliveryPolicyVer {
		return false, "policy_version_superseded", nil
	}
	if eventType != "webhook.test" && aliasID > 0 {
		var hasAccess int
		err := s.txQueryRowContext(ctx, tx, `
			SELECT 1 WHERE
				EXISTS (SELECT 1 FROM pool_project_aliases ppa WHERE ppa.client_id = ? AND ppa.alias_id = ?)
				OR EXISTS (
					SELECT 1 FROM pool_leases pl
					WHERE pl.client_id = ? AND pl.alias_id = ?
					  AND (pl.state = 'used' OR (pl.state = 'leased' AND pl.expires_at > ?))
				)`,
			clientID, aliasID, clientID, aliasID, nowTS,
		).Scan(&hasAccess)
		if errors.Is(err, sql.ErrNoRows) {
			return false, "mailbox_access_revoked", nil
		}
		if err != nil {
			return false, "", err
		}
	}
	return true, "", nil
}

// VerifyWebhookStillAuthorized re-verifies client status, expiration, policy version, and mailbox
// entitlement immediately before outbound HTTP transmission.
func (s *Store) VerifyWebhookStillAuthorized(ctx context.Context, del PoolWebhookDelivery) (bool, string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, "", err
	}
	defer func() { _ = tx.Rollback() }()
	return s.clientStillAuthorizedForDeliveryTx(ctx, tx, del.ClientID, del.EventType, del.AliasID, del.PolicyVersion, timestamp(s.now().UTC()))
}

// NextDueWebhookDeliveryAt returns the earliest retry/lease timestamp among
// pending or in-flight webhook deliveries for existing clients using pool_webhook_due_idx.
func (s *Store) NextDueWebhookDeliveryAt(ctx context.Context) (time.Time, bool, error) {
	var next sql.NullInt64
	if err := s.queryRowContext(ctx, `
		SELECT MIN(d.next_retry_at)
		FROM pool_webhook_deliveries d
		JOIN pool_clients c ON c.id = d.client_id
		WHERE d.status IN ('pending', 'sending')`,
	).Scan(&next); err != nil {
		return time.Time{}, false, err
	}
	if !next.Valid || next.Int64 <= 0 {
		return time.Time{}, false, nil
	}
	return timeFromTimestamp(next.Int64), true, nil
}

// ClaimDueWebhookDeliveries claims a bounded batch of pending webhook events and resolves
// their delivery metadata without exposing plaintext OTPs in logs or persistent columns.
func (s *Store) ClaimDueWebhookDeliveries(ctx context.Context, batchSize int) ([]PoolWebhookPayloadSource, error) {
	if batchSize < 1 || batchSize > 32 {
		batchSize = 8
	}
	now := s.now().UTC()
	nowTS := timestamp(now)
	leaseUntilTS := timestamp(now.Add(45 * time.Second))

	var due int
	err := s.queryRowContext(ctx, `
		SELECT 1 FROM pool_webhook_deliveries
		WHERE status IN ('pending', 'sending') AND next_retry_at <= ? LIMIT 1`, nowTS).Scan(&due)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	// Recover only a bounded set, leaving rows locked by another worker alone.
	recoverIDs := `SELECT id FROM pool_webhook_deliveries
		WHERE status = 'sending' AND next_retry_at <= ? ORDER BY next_retry_at, id LIMIT ?`
	recoverIDs += ` FOR UPDATE SKIP LOCKED`
	if _, err := s.txExecContext(ctx, tx, `
		UPDATE pool_webhook_deliveries SET status = 'pending', claim_token = ''
		WHERE id IN (`+recoverIDs+`)`, nowTS, batchSize); err != nil {
		return nil, fmt.Errorf("recover webhook deliveries: %w", err)
	}

	// Read one aggregate per client rather than filling a candidate buffer from one backlog.
	rows, err := s.txQueryContext(ctx, tx, `
		SELECT d.client_id, c.webhook_url,
		       MIN(CASE WHEN d.status = 'pending' THEN d.next_retry_at END),
		       MIN(CASE WHEN d.status = 'pending' THEN d.id END),
		       SUM(CASE WHEN d.status = 'sending' THEN 1 ELSE 0 END)
		FROM pool_webhook_deliveries d JOIN pool_clients c ON c.id = d.client_id
		WHERE (d.status = 'pending' AND d.next_retry_at <= ?)
		   OR (d.status = 'sending' AND d.next_retry_at > ?)
		GROUP BY d.client_id, c.webhook_url`, nowTS, nowTS)
	if err != nil {
		return nil, err
	}
	type dueClient struct {
		id, host     string
		due, firstID int64
		active       int
	}
	var clients []dueClient
	hostActive := make(map[string]int)
	for rows.Next() {
		var c dueClient
		var target string
		var dueTS, firstID sql.NullInt64
		if err := rows.Scan(&c.id, &target, &dueTS, &firstID, &c.active); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if parsed, err := url.Parse(target); err == nil {
			c.host = strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
		}
		hostActive[c.host] += c.active
		if firstID.Valid {
			c.due, c.firstID = dueTS.Int64, firstID.Int64
			clients = append(clients, c)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	selectQuery := `SELECT id FROM pool_webhook_deliveries
		WHERE client_id = ? AND status = 'pending' AND next_retry_at <= ?
		ORDER BY next_retry_at, id LIMIT 1`
	selectQuery += ` FOR UPDATE SKIP LOCKED`
	claimed := make([]PoolWebhookPayloadSource, 0, batchSize)
	for selected := 0; selected < batchSize && len(clients) > 0; {
		// Fewer active sends wins, first by hostname and then by client.
		sort.Slice(clients, func(i, j int) bool {
			a, b := clients[i], clients[j]
			if hostActive[a.host] != hostActive[b.host] {
				return hostActive[a.host] < hostActive[b.host]
			}
			if a.active != b.active {
				return a.active < b.active
			}
			if a.due != b.due {
				return a.due < b.due
			}
			return a.firstID < b.firstID
		})
		c := &clients[0]
		var id int64
		if err := s.txQueryRowContext(ctx, tx, selectQuery, c.id, nowTS).Scan(&id); errors.Is(err, sql.ErrNoRows) {
			clients = clients[1:]
			continue
		} else if err != nil {
			return nil, err
		}
		selected++
		c.active++
		hostActive[c.host]++
		claimTok, tokErr := poolID()
		if tokErr != nil {
			return nil, tokErr
		}
		res, err := s.txExecContext(ctx, tx, `
			UPDATE pool_webhook_deliveries
			SET status = 'sending', attempts = attempts + 1, claim_token = ?, next_retry_at = ?
			WHERE id = ? AND status = 'pending'`, claimTok, leaseUntilTS, id)
		if err != nil {
			return nil, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if n != 1 {
			continue
		}
		var src PoolWebhookPayloadSource
		var createdTS int64
		err = s.txQueryRowContext(ctx, tx, `
			SELECT d.id, d.event_id, d.client_id, c.project, d.alias_id, d.message_id, d.event_type,
			       d.attempts, d.claim_token, d.policy_version, c.webhook_url, c.webhook_secret_ciphertext, d.created_at
			FROM pool_webhook_deliveries d
			JOIN pool_clients c ON c.id = d.client_id
			WHERE d.id = ?`, id,
		).Scan(
			&src.Delivery.ID, &src.Delivery.EventID, &src.Delivery.ClientID, &src.Delivery.Project,
			&src.Delivery.AliasID, &src.Delivery.MessageID, &src.Delivery.EventType,
			&src.Delivery.Attempts, &src.Delivery.ClaimToken, &src.Delivery.PolicyVersion,
			&src.Delivery.WebhookURL, &src.Delivery.WebhookSecretCiphertext, &createdTS,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				_, _ = s.txExecContext(ctx, tx, `UPDATE pool_webhook_deliveries SET status='canceled', last_error='client_deleted' WHERE id=?`, id)
				continue
			}
			return nil, err
		}

		authorized, revokeReason, authErr := s.clientStillAuthorizedForDeliveryTx(
			ctx, tx, src.Delivery.ClientID, src.Delivery.EventType, src.Delivery.AliasID, src.Delivery.PolicyVersion, nowTS,
		)
		if authErr != nil {
			return nil, authErr
		}
		if !authorized {
			_, _ = s.txExecContext(ctx, tx, `
				UPDATE pool_webhook_deliveries
				SET status = 'canceled', claim_token = '', last_error = ?
				WHERE id = ?`, revokeReason, id)
			continue
		}

		src.Delivery.CreatedAt = time.Unix(0, createdTS).UTC()
		src.EventTime = src.Delivery.CreatedAt
		if src.Delivery.AliasID > 0 && src.Delivery.MessageID > 0 {
			var msgTS int64
			msgErr := s.txQueryRowContext(ctx, tx, `
				SELECT COALESCE(al.address, ''), COALESCE(am.otp, ''), COALESCE(m.subject, ''), COALESCE(am.created_at, ?)
				FROM alias_messages am
				JOIN aliases al ON al.id = am.alias_id
				JOIN archived_messages m ON m.id = am.message_id
				WHERE am.alias_id = ? AND am.message_id = ?`,
				createdTS, src.Delivery.AliasID, src.Delivery.MessageID,
			).Scan(&src.Email, &src.OTP, &src.Subject, &msgTS)
			if errors.Is(msgErr, sql.ErrNoRows) {
				_, _ = s.txExecContext(ctx, tx, `
					UPDATE pool_webhook_deliveries
					SET status = 'canceled', claim_token = '', last_error = 'source_message_deleted'
					WHERE id = ?`, id)
				continue
			}
			if msgErr != nil {
				return nil, msgErr
			}
			if msgTS > 0 {
				src.EventTime = time.Unix(0, msgTS).UTC()
			}
			if src.Delivery.EventType == "otp.extracted" && strings.TrimSpace(src.OTP) == "" {
				if match := fallbackOTPPattern.FindStringSubmatch(src.Subject); len(match) == 2 {
					src.OTP = match[1]
				}
			}
			if src.Delivery.EventType == "otp.extracted" && strings.TrimSpace(src.OTP) == "" {
				_, _ = s.txExecContext(ctx, tx, `
					UPDATE pool_webhook_deliveries
					SET status = 'canceled', claim_token = '', last_error = 'otp_cleared_by_retention'
					WHERE id = ?`, id)
				continue
			}
		}
		claimed = append(claimed, src)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return claimed, nil
}

// ReleaseWebhookDeliveryClaim returns an unsent event without spending an attempt.
func (s *Store) ReleaseWebhookDeliveryClaim(ctx context.Context, id int64, claimToken string) error {
	res, err := s.execContext(ctx, `
		UPDATE pool_webhook_deliveries
		SET status = 'pending', claim_token = '', next_retry_at = ?,
		    attempts = CASE WHEN attempts > 0 THEN attempts - 1 ELSE 0 END
		WHERE id = ? AND status = 'sending' AND claim_token = ?`, timestamp(s.now().UTC()), id, claimToken)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		s.NotifyWebhookDeliveries()
	}
	return nil
}

func (s *Store) CancelWebhookDelivery(ctx context.Context, id int64, claimToken, reason string) error {
	reason = strings.TrimSpace(sanitizePostgresText(reason))
	if len(reason) > 240 {
		reason = truncateUTF8(reason, 240)
	}
	query := `
		UPDATE pool_webhook_deliveries
		SET status = 'canceled', claim_token = '', last_error = ?
		WHERE id = ? AND status = 'sending'`
	args := []any{reason, id}
	if claimToken != "" {
		query += ` AND claim_token = ?`
		args = append(args, claimToken)
	}
	_, err := s.execContext(ctx, query, args...)
	return err
}

func (s *Store) CompleteWebhookDelivery(ctx context.Context, id int64, claimToken string, delivered bool, httpStatus int, lastErr string, retryDelay time.Duration, maxAttempts int) error {
	now := s.now().UTC()
	nowTS := timestamp(now)
	dayUTC := now.Format("2006-01-02")
	lastErr = strings.TrimSpace(sanitizePostgresText(lastErr))
	if len(lastErr) > 240 {
		lastErr = truncateUTF8(lastErr, 240)
	}
	if maxAttempts < 1 {
		maxAttempts = 4
	}

	var clientID string
	if err := s.queryRowContext(ctx, `SELECT client_id FROM pool_webhook_deliveries WHERE id=?`, id).Scan(&clientID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	tx, err := s.webhookWriteTx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var lockedClient string
	if err = s.txQueryRowContext(ctx, tx, `SELECT id FROM pool_clients WHERE id=? FOR UPDATE`, clientID).Scan(&lockedClient); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	var eventType string
	var attempts int
	query := `
		SELECT client_id, event_type, attempts
		FROM pool_webhook_deliveries
		WHERE id = ? AND status = 'sending' AND (? = '' OR claim_token = ?)`
	query += ` FOR UPDATE`
	err = s.txQueryRowContext(ctx, tx, query,
		id, claimToken, claimToken,
	).Scan(&clientID, &eventType, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		// Stale worker whose lease already expired and was superseded; ignore cleanly.
		return nil
	}
	if err != nil {
		return err
	}

	// Both records change in the same transaction; a superseded worker has no effect.
	journalStatus := "failed"
	var deliveredTS int64
	if delivered {
		journalStatus = "delivered"
		deliveredTS = nowTS
	} else if attempts >= maxAttempts {
		journalStatus = "dead_letter"
	}
	if _, err = s.txExecContext(ctx, tx, `UPDATE webhook_deliveries SET status=?,http_status=?,error_summary=?,delivered_at=?,attempt_count=CASE WHEN attempt_count<? THEN ? ELSE attempt_count END WHERE id=? AND EXISTS (SELECT 1 FROM pool_webhook_deliveries d WHERE d.id=? AND d.status='sending' AND (?='' OR d.claim_token=?))`, journalStatus, httpStatus, lastErr, deliveredTS, attempts, attempts, id, id, claimToken, claimToken); err != nil {
		return err
	}

	if delivered {
		res, err := s.txExecContext(ctx, tx, `
			UPDATE pool_webhook_deliveries
			SET status = 'delivered', claim_token = '', http_status = ?, last_error = '', delivered_at = ?
			WHERE id = ? AND status = 'sending' AND (? = '' OR claim_token = ?)`,
			httpStatus, nowTS, id, claimToken, claimToken,
		)
		if err != nil {
			return err
		}
		if affected, _ := res.RowsAffected(); affected == 1 && eventType != "webhook.test" {
			if _, err := s.txExecContext(ctx, tx, `
				INSERT INTO pool_client_daily_stats(client_id, day_utc, stripe, webhook_delivered)
				VALUES(?, ?, (hashtext(?::text) & 31)::smallint, 1)
				ON CONFLICT(client_id, day_utc, stripe) DO UPDATE
				SET webhook_delivered = pool_client_daily_stats.webhook_delivered + 1`,
				clientID, dayUTC, strconv.FormatInt(id, 10),
			); err != nil {
				return err
			}
		}
		return tx.Commit()
	}

	terminalFail := attempts >= maxAttempts
	newStatus := "pending"
	if terminalFail {
		newStatus = "failed"
	}
	nextTS := timestamp(now.Add(retryDelay))
	res, err := s.txExecContext(ctx, tx, `
		UPDATE pool_webhook_deliveries
		SET status = ?, claim_token = '', http_status = ?, last_error = ?, next_retry_at = ?
		WHERE id = ? AND status = 'sending' AND (? = '' OR claim_token = ?)`,
		newStatus, httpStatus, lastErr, nextTS, id, claimToken, claimToken,
	)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 1 && terminalFail && eventType != "webhook.test" {
		if _, err := s.txExecContext(ctx, tx, `
			INSERT INTO pool_client_daily_stats(client_id, day_utc, stripe, webhook_failed)
			VALUES(?, ?, (hashtext(?::text) & 31)::smallint, 1)
			ON CONFLICT(client_id, day_utc, stripe) DO UPDATE
			SET webhook_failed = pool_client_daily_stats.webhook_failed + 1`,
			clientID, dayUTC, strconv.FormatInt(id, 10),
		); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !terminalFail {
		s.NotifyWebhookDeliveries()
	}
	return nil
}
