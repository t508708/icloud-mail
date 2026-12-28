package store

import (
	"context"
	"time"

	"icloud-api/internal/domain"
)

// IntermediateStateSweepReport counts rows closed by one sweep round.
type IntermediateStateSweepReport struct {
	ChallengesExpired      int64
	PendingKeysDeleted     int64
	AliasesTimedOut        int64
	CreationIntentsDeleted int64
	MailSetupReset         int64
	AutoLoginUnfrozen      int64
}

// Sweep thresholds for intermediate states. Anything older than these
// limits is definitionally abandoned: the flows that own these states
// complete in minutes, and before this sweep existed rows sat in
// intermediate states for 50+ days (Muse wave13 item 0-4).
const (
	pendingAliasKeyMaxAge       = 30 * 24 * time.Hour
	aliasConfirmationTimeout    = 30 * time.Minute
	hmeCreationIntentOrphanAge  = 10 * time.Minute
	hmeCreationIntentRemoteTTL  = 6 * time.Hour
	mailSetupProgressStaleAge   = 30 * time.Minute
	autoLoginWebExchangeMaxFail = 4
)

// SweepIntermediateStates closes abandoned intermediate states across
// the auth challenge, pending alias key, alias confirmation, orphan creation
// intent, stale mail setup progress, and transiently frozen auto-login flows.
// Retiring pool leases are deliberately excluded: the retirement flow owns
// their invariants. Every statement is bounded and idempotent, so the sweep is
// safe to run on a timer and safe to re-run after a partial failure.
func (s *Store) SweepIntermediateStates(ctx context.Context, now time.Time) (IntermediateStateSweepReport, error) {
	var report IntermediateStateSweepReport

	// Challenges still 'pending' or 'approved' after their expiry are
	// swept to 'expired' globally; the pre-existing sweep only covered
	// 'pending' rows of accounts whose challenges were touched again.
	nowMillis := now.UnixMilli()
	expiredAccounts, err := s.collectDistinctChallengeAccounts(ctx,
		` WHERE status IN ('pending','approved') AND expires_at<=?`, nowMillis)
	if err != nil {
		return report, err
	}
	result, err := s.execContext(ctx, `UPDATE auth_challenges SET status='expired', resolved_at=?
		WHERE status IN ('pending','approved') AND expires_at<=?`, nowMillis, nowMillis)
	if err != nil {
		return report, err
	}
	report.ChallengesExpired, _ = result.RowsAffected()
	if report.ChallengesExpired > 0 {
		for _, accID := range expiredAccounts {
			s.PublishOperationalEvent("auth_challenge", "info", accID, now)
		}
		if len(expiredAccounts) == 0 {
			s.PublishOperationalEvent("auth_challenge", "info", 0, now)
		}
	}

	// Aliases waiting on Apple confirmation for over half an hour are timed
	// out into an explicit error state so the UI surfaces them instead
	// of an eternal 'pending' that also skews alias totals.
	result, err = s.execContext(ctx, `UPDATE aliases
		SET last_sync_status='error', last_sync_error=?, updated_at=?
		WHERE enabled=FALSE AND last_sync_error=? AND updated_at<?
		AND NOT EXISTS (SELECT 1 FROM apple_alias_candidate_reviews r WHERE r.alias_id=aliases.id)`,
		domain.AppleAliasConfirmationTimeout, timestamp(now), domain.AppleAliasConfirmationPending, timestamp(now.Add(-aliasConfirmationTimeout)))
	if err != nil {
		return report, err
	}
	report.AliasesTimedOut, _ = result.RowsAffected()

	// Pending alias API keys become claimable exactly when the alias
	// leaves the confirmation-pending state, and stay claimable until
	// an admin picks them up, so they may only be deleted once they
	// exceed the retention age (Codex review of wave13 0-4).
	result, err = s.execContext(ctx, `DELETE FROM pending_alias_api_keys
		WHERE created_at<?`,
		timestamp(now.Add(-pendingAliasKeyMaxAge)))
	if err != nil {
		return report, err
	}
	report.PendingKeysDeleted, _ = result.RowsAffected()

	// Keep known remote addresses and IDs for reconciliation. An unknown outcome
	// may expire only after six hours without a lease or a live runtime owner;
	// the next creation flow reads the remote directory before creating again.
	result, err = s.execContext(ctx, `DELETE FROM hme_creation_intents
		WHERE address='' AND remote_id='' AND (
			(NOT remote_started AND lease_until<?)
			OR (remote_started=TRUE AND lease_until<? AND created_at<?
				AND NOT EXISTS (SELECT 1 FROM runtime_instances r
				WHERE r.instance_id=hme_creation_intents.owner_id AND r.stopped_at IS NULL
				AND r.heartbeat_at>=?)))`,
		timestamp(now.Add(-hmeCreationIntentOrphanAge)), timestamp(now.Add(-hmeCreationIntentRemoteTTL)),
		timestamp(now.Add(-hmeCreationIntentRemoteTTL)), now.Add(-time.Minute))
	if err != nil {
		return report, err
	}
	report.CreationIntentsDeleted, _ = result.RowsAffected()

	// Stale mail setup rows stuck in submitted past 30 minutes transition to
	// unconfirmed while preserving original updated_at so an authoritative remote
	// readback can confirm absence and release the stale slot back to missing.
	result, err = s.execContext(ctx, `UPDATE mail_setup_progress
		SET state='unconfirmed'
		WHERE state='submitted' AND updated_at<?`,
		timestamp(now.Add(-mailSetupProgressStaleAge)))
	if err != nil {
		return report, err
	}
	report.MailSetupReset, _ = result.RowsAffected()

	// Unfreeze auto-login rows that were previously forced into needs_action
	// after transient web exchange errors with fewer than 4 consecutive failures.
	result, err = s.execContext(ctx, `UPDATE account_auto_login_states
		SET status='retry_wait', next_attempt_at=CASE WHEN next_attempt_at IS NULL OR next_attempt_at<? THEN ? ELSE next_attempt_at END
		WHERE status='needs_action' AND last_error_code='AUTO_LOGIN_WEB_EXCHANGE_UNAVAILABLE' AND failures<?
		AND EXISTS (SELECT 1 FROM account_auto_login_configs c JOIN accounts a ON a.id=c.account_id AND a.enabled=TRUE
			WHERE c.account_id=account_auto_login_states.account_id AND c.enabled=TRUE
			AND c.revision=account_auto_login_states.config_revision)`,
		timestamp(now), timestamp(now), autoLoginWebExchangeMaxFail)
	if err != nil {
		return report, err
	}
	report.AutoLoginUnfrozen, _ = result.RowsAffected()

	return report, nil
}
