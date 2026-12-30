package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type rowQueryFunc func(ctx context.Context, query string, args ...any) *sql.Row

// SetCreationCanaryPolicies replaces the in-memory per-account canary creation
// policy whitelist with a deep copy, leaving the mature policy unchanged.
func (s *Store) SetCreationCanaryPolicies(policies map[int64]domain.CreationCadencePolicy) {
	s.creationCanaryMu.Lock()
	defer s.creationCanaryMu.Unlock()
	if len(policies) == 0 {
		s.creationCanaryPolicies = nil
		return
	}
	copied := make(map[int64]domain.CreationCadencePolicy, len(policies))
	for accountID, policy := range policies {
		copied[accountID] = policy
	}
	s.creationCanaryPolicies = copied
}

func (s *Store) SetDefaultMatureCreationPolicy(policy *domain.CreationCadencePolicy) {
	s.creationCanaryMu.Lock()
	defer s.creationCanaryMu.Unlock()
	if policy == nil {
		s.defaultMatureCreationPolicy = nil
		return
	}
	copy := *policy
	s.defaultMatureCreationPolicy = &copy
}

// CreationPolicyResolution describes the effective alias-creation cadence
// policy together with a machine-readable reason explaining why the mature/canary
// tier is active or currently held back to the conservative tier.
type CreationPolicyResolution struct {
	Policy    domain.CreationCadencePolicy
	Reason    string
	RecoverAt *time.Time
}

const (
	CreationPolicyReasonMatureOptimal    = "mature_optimal"
	CreationPolicyReasonCanaryOverride   = "canary_override"
	CreationPolicyReasonConservative     = "conservative"
	CreationPolicyReasonAccountDisabled  = "account_disabled"
	CreationPolicyReasonYoungAccount     = "young_account"
	CreationPolicyReasonRiskBlocked      = "risk_blocked"
	CreationPolicyReasonSelfHealIsolated = "self_heal_isolated"
	CreationPolicyReasonRecentCooldown   = "recent_cooldown"
	CreationPolicyReasonPacingCautious   = "pacing_cautious"
)

func (s *Store) configuredCandidatePolicyWithReason(accountID int64) (domain.CreationCadencePolicy, string, bool) {
	if accountID < 1 {
		return domain.DefaultCreationCadencePolicy(), CreationPolicyReasonConservative, false
	}
	s.creationCanaryMu.RLock()
	policy, ok := s.creationCanaryPolicies[accountID]
	reason := CreationPolicyReasonCanaryOverride
	if !ok && s.defaultMatureCreationPolicy != nil {
		policy, ok = *s.defaultMatureCreationPolicy, true
		reason = CreationPolicyReasonMatureOptimal
	}
	s.creationCanaryMu.RUnlock()
	if !ok || policy.Validate() != nil {
		return domain.DefaultCreationCadencePolicy(), CreationPolicyReasonConservative, false
	}
	return policy, reason, true
}

func (s *Store) configuredCandidatePolicy(accountID int64) (domain.CreationCadencePolicy, bool) {
	policy, _, ok := s.configuredCandidatePolicyWithReason(accountID)
	return policy, ok
}

// InspectEffectiveCreationPolicy evaluates the same five anti-ban gates as
// ResolveEffectiveCreationPolicy and additionally returns the blocking reason
// and expected automatic recovery timestamp when held back to conservative mode.
func (s *Store) InspectEffectiveCreationPolicy(ctx context.Context, accountID int64, now time.Time) (CreationPolicyResolution, error) {
	def := domain.DefaultCreationCadencePolicy()
	policy, candidateReason, ok := s.configuredCandidatePolicyWithReason(accountID)
	if !ok {
		return CreationPolicyResolution{Policy: def, Reason: CreationPolicyReasonConservative}, nil
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}

	allowed, reason, recoverAt, err := s.inspectCreationMaturity(ctx, s.queryRowContext, accountID, now)
	if err != nil {
		return CreationPolicyResolution{Policy: def, Reason: CreationPolicyReasonConservative}, err
	}
	if !allowed {
		return CreationPolicyResolution{Policy: def, Reason: reason, RecoverAt: recoverAt}, nil
	}

	clear, err := s.checkCreationCanaryCooldownClear(ctx, s.queryRowContext, accountID, now)
	if err != nil {
		return CreationPolicyResolution{Policy: def, Reason: CreationPolicyReasonConservative}, err
	}
	if !clear {
		cooldownRecoverAt := s.recentCreationCooldownRecoverAt(ctx, accountID, now)
		return CreationPolicyResolution{
			Policy:    def,
			Reason:    CreationPolicyReasonRecentCooldown,
			RecoverAt: cooldownRecoverAt,
		}, nil
	}

	pacing, err := s.GetAccountPacing(ctx, accountID, now)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
			return CreationPolicyResolution{Policy: def, Reason: CreationPolicyReasonAccountDisabled}, nil
		}
		return CreationPolicyResolution{Policy: def, Reason: CreationPolicyReasonConservative}, fmt.Errorf("read account pacing for creation policy: %w", err)
	}
	if !isNormalCreationPacing(pacing) {
		var pacingRecoverAt *time.Time
		if pacing.CooldownUntil != nil && pacing.CooldownUntil.After(now) {
			t := pacing.CooldownUntil.UTC()
			pacingRecoverAt = &t
		}
		return CreationPolicyResolution{
			Policy:    def,
			Reason:    CreationPolicyReasonPacingCautious,
			RecoverAt: pacingRecoverAt,
		}, nil
	}
	return CreationPolicyResolution{Policy: policy, Reason: candidateReason}, nil
}

// ResolveEffectiveCreationPolicy returns the effective alias-creation cadence
// policy for accountID at time now. Both candidate types must pass all five gates.
func (s *Store) ResolveEffectiveCreationPolicy(ctx context.Context, accountID int64, now time.Time) (domain.CreationCadencePolicy, error) {
	def := domain.DefaultCreationCadencePolicy()
	policy, ok := s.configuredCandidatePolicy(accountID)
	if !ok {
		return def, nil
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}

	// Gate 1, 3, 4, 5 via lightweight point queries before evaluating pacing.
	allowed, err := s.checkCreationCanaryGuards(ctx, s.queryRowContext, accountID, now)
	if err != nil {
		return def, err
	}
	if !allowed {
		return def, nil
	}

	// Gate 2: pacing evaluation must remain in normal standard mode (not cautious/cooldown).
	pacing, err := s.GetAccountPacing(ctx, accountID, now)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
			return def, nil
		}
		return def, fmt.Errorf("read account pacing for creation policy: %w", err)
	}
	if !isNormalCreationPacing(pacing) {
		return def, nil
	}
	return policy, nil
}

// resolveEffectiveCreationPolicyTx performs the same five anti-ban gates inside
// an existing transaction without opening any secondary DB connection.
func (s *Store) resolveEffectiveCreationPolicyTx(ctx context.Context, tx *sql.Tx, accountID int64, now time.Time) (domain.CreationCadencePolicy, error) {
	def := domain.DefaultCreationCadencePolicy()
	policy, ok := s.configuredCandidatePolicy(accountID)
	if !ok {
		return def, nil
	}
	if now.IsZero() {
		now = s.now().UTC()
	} else {
		now = now.UTC()
	}

	txQueryRow := func(ctx context.Context, query string, args ...any) *sql.Row {
		return s.txQueryRowContext(ctx, tx, query, args...)
	}
	allowed, err := s.checkCreationCanaryGuards(ctx, txQueryRow, accountID, now)
	if err != nil {
		return def, err
	}
	if !allowed {
		return def, nil
	}

	pacing, ok, err := s.getAccountPacingTx(ctx, tx, accountID, now)
	if err != nil {
		return def, fmt.Errorf("read account pacing in tx for creation policy: %w", err)
	}
	if !ok || !isNormalCreationPacing(pacing) {
		return def, nil
	}
	return policy, nil
}

// checkCreationCanaryGuards evaluates anti-ban gates 1, 3, 4, and 5 using the
// provided row query helper (either standalone or bound to an active tx).
func (s *Store) checkCreationCanaryGuards(ctx context.Context, queryRow rowQueryFunc, accountID int64, now time.Time) (bool, error) {
	allowed, err := s.checkCreationMaturity(ctx, queryRow, accountID, now)
	if err != nil || !allowed {
		return false, err
	}
	return s.checkCreationCanaryCooldownClear(ctx, queryRow, accountID, now)
}

func (s *Store) checkCreationMaturity(ctx context.Context, queryRow rowQueryFunc, accountID int64, now time.Time) (bool, error) {
	allowed, _, _, err := s.inspectCreationMaturity(ctx, queryRow, accountID, now)
	return allowed, err
}

func (s *Store) inspectCreationMaturity(ctx context.Context, queryRow rowQueryFunc, accountID int64, now time.Time) (bool, string, *time.Time, error) {
	// Gate 1: account exists, is enabled, and age >= MinCanaryAccountAge (72h)
	// unless explicitly exempted from warmup (still gated by Gates 2-5).
	var enabled bool
	var createdAtNS int64
	err := queryRow(ctx, `SELECT enabled, created_at FROM accounts WHERE id = ?`, accountID).Scan(&enabled, &createdAtNS)
	if errors.Is(err, sql.ErrNoRows) {
		return false, CreationPolicyReasonAccountDisabled, nil, nil
	}
	if err != nil {
		return false, "", nil, fmt.Errorf("read account for creation policy: %w", err)
	}
	if !enabled {
		return false, CreationPolicyReasonAccountDisabled, nil, nil
	}
	if createdAtNS <= 0 {
		return false, CreationPolicyReasonYoungAccount, nil, nil
	}
	createdAt := timeFromTimestamp(createdAtNS)
	if now.Sub(createdAt) < domain.MinCanaryAccountAge {
		var warmupExempt bool
		exErr := queryRow(ctx, `SELECT exempt FROM account_warmup_exemptions WHERE account_id = ?`, accountID).Scan(&warmupExempt)
		if exErr != nil && !errors.Is(exErr, sql.ErrNoRows) {
			return false, "", nil, fmt.Errorf("read warmup exemption for creation policy: %w", exErr)
		}
		if exErr != nil || !warmupExempt {
			unlockAt := createdAt.Add(domain.MinCanaryAccountAge).UTC()
			return false, CreationPolicyReasonYoungAccount, &unlockAt, nil
		}
	}

	// Gate 3: account_risk_states missing, or healthy/normal with no active freeze and auto_disabled=false.
	var riskState string
	var frozenUntil sql.NullTime
	var autoDisabled bool
	err = queryRow(ctx,
		`SELECT state, frozen_until, auto_disabled FROM account_risk_states WHERE account_id = ?`,
		accountID,
	).Scan(&riskState, &frozenUntil, &autoDisabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", nil, fmt.Errorf("read account risk state for creation policy: %w", err)
	}
	if err == nil {
		state := strings.TrimSpace(riskState)
		if state != domain.RiskStateHealthy && state != "normal" {
			return false, CreationPolicyReasonRiskBlocked, nil, nil
		}
		if autoDisabled {
			return false, CreationPolicyReasonRiskBlocked, nil, nil
		}
		if frozenUntil.Valid && frozenUntil.Time.UTC().After(now) {
			t := frozenUntil.Time.UTC()
			return false, CreationPolicyReasonRiskBlocked, &t, nil
		}
	}

	// Gate 4: account_self_heal missing, or state == "healthy".
	var selfHealState string
	err = queryRow(ctx,
		`SELECT state FROM account_self_heal WHERE account_id = ?`,
		accountID,
	).Scan(&selfHealState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", nil, fmt.Errorf("read account self-heal state for creation policy: %w", err)
	}
	if err == nil && strings.TrimSpace(selfHealState) != "healthy" {
		return false, CreationPolicyReasonSelfHealIsolated, nil, nil
	}
	return true, "", nil, nil
}

// recentCreationCooldownPredicateSQL matches any active cooldown, any real
// throttle within 24h, any observed manual throttle within 24h, or a legacy
// observe-only row (both timestamps zero) whose cooldown ended within 24h.
const recentCreationCooldownPredicateSQL = `(until_at > ? OR last_throttled_at > ? OR last_observed_at > ? OR (last_throttled_at = 0 AND last_observed_at = 0 AND until_at > ?))`

func (s *Store) checkCreationCanaryCooldownClear(ctx context.Context, queryRow rowQueryFunc, accountID int64, now time.Time) (bool, error) {
	nowNS := timestamp(now)
	dayAgoNS := timestamp(now.Add(-appleCreationDayWindow))

	var hit int
	err := queryRow(ctx,
		`SELECT 1 FROM apple_creation_cooldowns WHERE account_id = ? AND `+recentCreationCooldownPredicateSQL+` LIMIT 1`,
		accountID, nowNS, dayAgoNS, dayAgoNS, dayAgoNS,
	).Scan(&hit)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read account cooldown for creation policy: %w", err)
	}

	err = queryRow(ctx,
		`SELECT 1 FROM apple_creation_channel_cooldowns WHERE account_id = ? AND `+recentCreationCooldownPredicateSQL+` LIMIT 1`,
		accountID, nowNS, dayAgoNS, dayAgoNS, dayAgoNS,
	).Scan(&hit)
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("read channel cooldown for creation policy: %w", err)
	}
	return true, nil
}

func (s *Store) recentCreationCooldownRecoverAt(ctx context.Context, accountID int64, now time.Time) *time.Time {
	nowNS := timestamp(now)
	dayAgoNS := timestamp(now.Add(-appleCreationDayWindow))
	dayWindowNS := int64(appleCreationDayWindow)
	var latestUnlockNS int64
	consider := func(untilAt, lastThrottled, lastObserved int64) {
		if untilAt > nowNS && untilAt > latestUnlockNS {
			latestUnlockNS = untilAt
		}
		if lastThrottled > dayAgoNS {
			if unlock := lastThrottled + dayWindowNS; unlock > latestUnlockNS {
				latestUnlockNS = unlock
			}
		}
		if lastObserved > dayAgoNS {
			if unlock := lastObserved + dayWindowNS; unlock > latestUnlockNS {
				latestUnlockNS = unlock
			}
		}
		if lastThrottled == 0 && lastObserved == 0 && untilAt > dayAgoNS {
			if unlock := untilAt + dayWindowNS; unlock > latestUnlockNS {
				latestUnlockNS = unlock
			}
		}
	}
	for _, table := range []string{"apple_creation_cooldowns", "apple_creation_channel_cooldowns"} {
		rows, err := s.queryContext(ctx,
			`SELECT until_at, last_throttled_at, last_observed_at FROM `+table+` WHERE account_id = ? AND `+recentCreationCooldownPredicateSQL,
			accountID, nowNS, dayAgoNS, dayAgoNS, dayAgoNS,
		)
		if err != nil {
			continue
		}
		for rows.Next() {
			var untilAt, lastThrottled, lastObserved int64
			if scanErr := rows.Scan(&untilAt, &lastThrottled, &lastObserved); scanErr == nil {
				consider(untilAt, lastThrottled, lastObserved)
			}
		}
		_ = rows.Close()
	}
	if latestUnlockNS <= nowNS {
		return nil
	}
	t := timeFromTimestamp(latestUnlockNS).UTC()
	return &t
}

func isNormalCreationPacing(p domain.AccountPacing) bool {
	if p.Mode != "" && p.Mode != "auto" {
		return false
	}
	if p.PacingTier != "standard" {
		return false
	}
	if p.IntervalMultiplier > 1 {
		return false
	}
	return true
}

func (s *Store) getAccountPacingTx(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (domain.AccountPacing, bool, error) {
	query, args := buildAccountPacingQuery(id, now)
	rows, err := s.txQueryContext(ctx, tx, query, args...)
	if err != nil {
		return domain.AccountPacing{}, false, err
	}
	items, err := scanAccountPacingRows(rows, now)
	if err != nil || len(items) == 0 {
		return domain.AccountPacing{}, false, err
	}
	return items[0], true, nil
}
