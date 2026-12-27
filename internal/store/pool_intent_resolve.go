package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

// ResolvePoolIntent closes the lease and records service use in one transaction.
// Fulfilled rows survive alias deletion and lease cleanup, preserving deduplication.
func (s *Store) ResolvePoolIntent(ctx context.Context, clientID, id string) (PoolIntent, error) {
	// Most polls have nothing to publish. Use one read-only snapshot and
	// only re-evaluate under row locks when a transition is possible.
	v, transition, err := s.peekPoolIntent(ctx, clientID, id)
	if err != nil || !transition {
		return v, err
	}
	var actRes poolLeaseActResult
	defer func() {
		if actRes.unlockLocalPublish != nil {
			actRes.unlockLocalPublish()
		}
	}()
	scopedCtx := WithScopedMailboxInvalidation(ctx)
	tx, err := s.poolTx(scopedCtx)
	if err != nil {
		return PoolIntent{}, err
	}
	defer tx.Rollback()
	lease, err := s.lockPoolLeaseTx(scopedCtx, tx, v.LeaseID, clientID, false)
	missing := errors.Is(err, ErrNotFound)
	if err != nil && !missing {
		return v, err
	}
	v, err = scanPoolIntent(s.txQueryRowContext(scopedCtx, tx, poolIntentSelect+` WHERE id=? AND client_id=? FOR UPDATE`, id, clientID))
	if err != nil {
		return v, err
	}
	var enabled bool
	var expires int64
	if err := s.txQueryRowContext(scopedCtx, tx, `SELECT enabled,expires_at FROM pool_clients WHERE id=? FOR SHARE`, clientID).Scan(&enabled, &expires); err != nil {
		return v, err
	}
	now := s.now().UTC()
	if !enabled {
		return v, ErrNotFound
	}
	if expires > 0 && expires <= timestamp(now) {
		return v, ErrPoolClientExpired
	}
	if v.Status != "waiting" {
		return v, nil
	}
	if missing || lease.State != "leased" {
		v.Status = "cancelled"
		if lease.State == "expired" || !now.Before(v.ExpiresAt) {
			v.Status = "expired"
		}
	} else if lease.AliasID == 0 {
		if actRes, err = s.actPoolLeaseTx(scopedCtx, tx, lease.ID, clientID, "release", 0); err != nil {
			return v, err
		}
		v.Status = "cancelled"
	} else if !now.Before(v.ExpiresAt) || !now.Before(lease.ExpiresAt) {
		action := "release"
		if !now.Before(lease.ExpiresAt) {
			action = "expire"
		}
		if actRes, err = s.actPoolLeaseTx(scopedCtx, tx, lease.ID, clientID, action, 0); err != nil {
			return v, err
		}
		v.Status = "expired"
	} else {
		var usable bool
		if err := s.txQueryRowContext(scopedCtx, tx, `SELECT EXISTS(SELECT 1 FROM aliases al JOIN accounts a ON a.id=al.account_id
		 WHERE al.id=? AND al.enabled=TRUE AND a.enabled=TRUE)`, lease.AliasID).Scan(&usable); err != nil {
			return v, err
		}
		if !usable {
			if actRes, err = s.actPoolLeaseTx(scopedCtx, tx, lease.ID, clientID, "release", 0); err != nil {
				return v, err
			}
			v.Status = "cancelled"
		} else {
			code, summary, err := s.matchPoolIntentTx(scopedCtx, tx, v, lease.AliasID, now)
			if err != nil {
				return v, err
			}
			if code == "" {
				return v, nil
			}
			if v.Options.AutoReleaseOnCode {
				if actRes, err = s.actPoolLeaseTx(scopedCtx, tx, lease.ID, clientID, "release", 0); err != nil {
					return v, err
				}
				v.AutoReleased = true
			}
			v.Status, v.OTPCode, v.MessageSummary = "fulfilled", code, summary
		}
	}
	var summaryJSON string
	var fulfilledAt int64
	if v.MessageSummary != nil {
		data, err := json.Marshal(v.MessageSummary)
		if err != nil {
			return v, err
		}
		summaryJSON, fulfilledAt = string(data), timestamp(now)
	}
	_, err = s.txExecContext(scopedCtx, tx, `UPDATE pool_intents SET status=?,otp_code=?,message_summary=?,auto_released=?,fulfilled_at=? WHERE id=?`,
		v.Status, v.OTPCode, summaryJSON, v.AutoReleased, fulfilledAt, v.ID)
	if err != nil {
		return v, err
	}
	invalidateScope := func() {
		if actRes.rotated && actRes.lease.AliasID > 0 {
			s.InvalidateRotatedAliases(
				[]int64{actRes.lease.AliasID},
				[]int64{actRes.accountID},
				[][]byte{actRes.oldKeyHash},
				[][]byte{actRes.newKeyHash},
			)
		}
		if actRes.lease.ID != "" || actRes.lease.AliasID > 0 {
			s.InvalidatePoolLeaseScope(actRes.lease.ID, actRes.lease.AliasID)
		} else if lease.ID != "" || lease.AliasID > 0 {
			s.InvalidatePoolLeaseScope(lease.ID, lease.AliasID)
		}
	}
	invalidateScope()
	if err := tx.Commit(); err != nil {
		return v, err
	}
	invalidateScope()
	return v, nil
}

func (s *Store) peekPoolIntent(ctx context.Context, clientID, id string) (PoolIntent, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PoolIntent{}, false, err
	}
	defer tx.Rollback()
	v, err := scanPoolIntent(s.txQueryRowContext(ctx, tx, poolIntentSelect+` WHERE id=$1 AND client_id=$2`, id, clientID))
	if err != nil {
		return v, false, err
	}
	now := s.now().UTC()
	var enabled bool
	var expires, aliasID int64
	err = s.txQueryRowContext(ctx, tx, `SELECT c.enabled,c.expires_at,CASE WHEN a.id IS NULL THEN 0 ELSE al.id END
		FROM pool_clients c LEFT JOIN pool_leases l ON l.client_id=c.id AND l.id=$1 AND l.state='leased' AND l.expires_at>$2
		LEFT JOIN aliases al ON al.id=l.alias_id AND al.enabled
		LEFT JOIN accounts a ON a.id=al.account_id AND a.enabled
		WHERE c.id=$3`, v.LeaseID, timestamp(now), clientID).Scan(&enabled, &expires, &aliasID)
	if err != nil {
		return v, false, err
	}
	if !enabled {
		return v, false, ErrNotFound
	}
	if expires > 0 && expires <= timestamp(now) {
		return v, false, ErrPoolClientExpired
	}
	if v.Status != "waiting" {
		return v, false, nil
	}
	if aliasID == 0 || !now.Before(v.ExpiresAt) {
		return v, true, nil
	}
	code, _, err := s.matchPoolIntentTx(ctx, tx, v, aliasID, now)
	return v, code != "", err
}

func (s *Store) matchPoolIntentTx(ctx context.Context, tx *sql.Tx, v PoolIntent, aliasID int64, now time.Time) (string, *PoolIntentMessage, error) {
	var projectSender, projectSubject string
	if err := s.txQueryRowContext(ctx, tx, `SELECT sender_filter,subject_filter FROM pool_clients WHERE id=?`, v.ClientID).Scan(&projectSender, &projectSubject); err != nil {
		return "", nil, err
	}
	// An intent may only consume mail published during its own lease window.
	// FreshOnly controls the API option, not the lower bound: allowing a zero
	// bound lets a new tenant reuse historical OTPs from the shared pool.
	after := timestamp(v.CreatedAt)
	rows, err := s.txQueryContext(ctx, tx, `SELECT am.otp,m.from_json,m.subject,m.internal_date
	 FROM alias_messages am JOIN archived_messages m ON m.id=am.message_id
	 WHERE am.alias_id=? AND am.otp<>'' AND m.internal_date>? AND m.internal_date<=?
	 ORDER BY m.internal_date DESC,m.id DESC`, aliasID, after, timestamp(now))
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var code, fromJSON, subject string
		var received int64
		if err := rows.Scan(&code, &fromJSON, &subject, &received); err != nil {
			return "", nil, err
		}
		if !domain.IsSixDigitOTP(code) || !strings.Contains(strings.ToLower(subject), v.Options.SubjectKeyword) ||
			!messageMatchesOTPFilter(v.Address, fromJSON, "[]", "[]", subject, splitFilterTokens(projectSender), splitFilterTokens(projectSubject), "") {
			continue
		}
		var senders []domain.MailAddress
		if err := json.Unmarshal([]byte(fromJSON), &senders); err != nil {
			return "", nil, err
		}
		domains := poolIntentDomains[v.Service]
		if v.Options.SenderDomain != "" {
			domains = []string{v.Options.SenderDomain}
		}
		if matchedFrom, ok := matchIntentSenderAddress(senders, domains); ok {
			runes := []rune(subject)
			return code, &PoolIntentMessage{From: matchedFrom, Subject: string(runes[:min(len(runes), 512)]), ReceivedAt: timeFromTimestamp(received)}, nil
		}
	}
	return "", nil, rows.Err()
}

func matchIntentSenderAddress(senders []domain.MailAddress, domains []string) (string, bool) {
	for _, sender := range senders {
		display := strings.ToLower(strings.TrimSpace(sender.SenderDisplayEmail()))
		raw := strings.ToLower(strings.TrimSpace(sender.Email))
		candidates := make([]string, 0, 2)
		if display != "" {
			candidates = append(candidates, display)
		}
		if raw != "" && raw != display {
			candidates = append(candidates, raw)
		}
		returnAddr := display
		if returnAddr == "" {
			returnAddr = raw
		}
		for _, candidate := range candidates {
			at := strings.LastIndexByte(candidate, '@')
			if at <= 0 {
				continue
			}
			host := candidate[at+1:]
			if len(domains) == 0 {
				return returnAddr, true
			}
			for _, rawDomain := range domains {
				d := strings.ToLower(strings.TrimSpace(rawDomain))
				if d == "" {
					continue
				}
				if host == d || strings.HasSuffix(host, "."+d) {
					return returnAddr, true
				}
			}
		}
	}
	return "", false
}
