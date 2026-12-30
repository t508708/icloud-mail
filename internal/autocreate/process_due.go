// Package autocreate schedules bounded, rate-limited Hide My Email creation
// attempts for individual iCloud accounts.
package autocreate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

const (
	creationGuardDeferDelay      = 5 * time.Minute
	creationGuardErrorDeferDelay = 10 * time.Minute
)

func isCreationGuardError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrSelfHealIsolated) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "ANTIBAN_PANIC_STOP") ||
		strings.Contains(msg, "ACCOUNT_RISK_FROZEN") ||
		strings.Contains(msg, "EGRESS_CIRCUIT_OPEN") ||
		strings.Contains(msg, "DEDICATED_PROXY_REQUIRED") ||
		strings.Contains(msg, "APPLE_RISK_BLOCKED") ||
		strings.Contains(msg, "ACCOUNT_SELF_HEAL_ISOLATED")
}

func isCreationRiskError(err error) bool {
	var paused interface{ AccountRiskResumeAt() time.Time }
	if errors.As(err, &paused) || errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, apple.ErrSignInRestricted) || applenative.AccountRiskEvidence(err) != nil {
		return true
	}
	switch diagnoseAliasCreationError(err).code {
	case "ACCOUNT_RISK_FROZEN", "APPLE_ACCOUNT_LOCKED", "APPLE_SIGNIN_RESTRICTED", "APPLE_RISK_BLOCKED":
		return true
	}
	return false
}

func creationRiskResumeAt(err error) time.Time {
	var paused interface{ AccountRiskResumeAt() time.Time }
	if errors.As(err, &paused) {
		return paused.AccountRiskResumeAt()
	}
	return time.Time{}
}

func (m *Manager) processDue(ctx context.Context, schedule domain.AliasCreationSchedule) {
	if !schedule.Enabled || schedule.AccountID < 1 || schedule.NextRunAt == nil {
		return
	}
	expected := schedule.NextRunAt.UTC()
	now := m.now()
	if now.Before(expected) {
		return
	}
	if stopped, err := m.repo.StopAliasCreationIfFull(ctx, schedule.AccountID, now); err != nil {
		if ctx.Err() == nil {
			m.recordPrecheckBackoff(schedule.AccountID, m.now())
		}
		m.logAutomaticScheduleError(ctx, schedule.AccountID, "stop_full_schedule", domain.AliasCreationPhaseCheckingCapacity, expected, err)
		return
	} else if stopped {
		m.clearPrecheckBackoff(schedule.AccountID)
		return
	}
	policy := m.effectivePolicy(ctx, schedule.AccountID, now)
	guardErr := error(nil)
	if m.creationGuard != nil {
		guardErr = m.creationGuard(ctx, schedule.AccountID)
	}
	if guardErr == nil {
		if reader, ok := m.repo.(interface {
			GetAccountSelfHealState(context.Context, int64) (string, error)
		}); ok {
			if state, stateErr := reader.GetAccountSelfHealState(ctx, schedule.AccountID); stateErr == nil {
				switch state {
				case "quarantined", "probing", "manual_required":
					guardErr = ErrSelfHealIsolated
				}
			}
		}
	}
	if guardErr != nil {
		resume := creationRiskResumeAt(guardErr)
		if resume.IsZero() {
			resume = now.Add(creationGuardDeferDelay)
		}
		planned, planErr := m.deferCurrentSlotToFor(schedule, expected, resume, policy)
		if planErr == nil {
			_, planErr = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, now)
		}
		if planErr != nil {
			if ctx.Err() != nil {
				m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, now)
			} else {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "reschedule_guarded_schedule", domain.AliasCreationPhasePreparing, expected, planErr)
			}
		} else {
			m.clearPrecheckBackoff(schedule.AccountID)
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "creation_guard_blocked", domain.AliasCreationPhasePreparing, expected, guardErr)
		}
		return
	}
	if deferred, err := m.deferForPacingForPolicy(ctx, schedule, now, policy); deferred {
		if err != nil {
			if ctx.Err() == nil {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
			}
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "read_account_pacing", domain.AliasCreationPhasePreparing, expected, err)
		} else {
			m.clearPrecheckBackoff(schedule.AccountID)
		}
		return
	}
	if deferred, err := m.deferForWarmupForPolicy(ctx, schedule, now, policy); deferred {
		if err != nil {
			if ctx.Err() != nil {
				m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, now)
			} else {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "reschedule_warmup_schedule", domain.AliasCreationPhasePreparing, expected, err)
			}
		} else {
			m.clearPrecheckBackoff(schedule.AccountID)
		}
		return
	}
	if now.Sub(expected) > m.overdueGrace {
		planned, err := m.newPlanFor(now, policy)
		if err != nil {
			if ctx.Err() == nil {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
			}
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "build_overdue_schedule", domain.AliasCreationPhasePreparing, expected, err)
			return
		}
		if _, err := m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, now); err != nil {
			if ctx.Err() != nil {
				m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, now)
			} else {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "reschedule_overdue_schedule", domain.AliasCreationPhasePreparing, expected, err)
			}
		} else {
			m.clearPrecheckBackoff(schedule.AccountID)
		}
		return
	}

	if schedule.LastAttemptedAt != nil {
		earliest := schedule.LastAttemptedAt.UTC().Add(policy.EffectiveMinInterval())
		if now.Before(earliest) {
			planned, err := m.shiftCurrentPlanFor(schedule, expected, earliest, policy)
			if err != nil {
				if ctx.Err() == nil {
					m.recordPrecheckBackoff(schedule.AccountID, m.now())
				}
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "build_minimum_interval_schedule", domain.AliasCreationPhasePreparing, expected, err)
				return
			}
			if _, err := m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, now); err != nil {
				if ctx.Err() != nil {
					m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, now)
				} else {
					m.recordPrecheckBackoff(schedule.AccountID, m.now())
					m.logAutomaticScheduleError(ctx, schedule.AccountID, "reschedule_minimum_interval", domain.AliasCreationPhasePreparing, expected, err)
				}
			} else {
				m.clearPrecheckBackoff(schedule.AccountID)
			}
			return
		}
	}

	if gate, ok := m.repo.(interface {
		PoolCreationAllowed(context.Context, int64) (bool, error)
	}); ok {
		allowed, err := gate.PoolCreationAllowed(ctx, schedule.AccountID)
		if err != nil {
			if ctx.Err() == nil {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
			}
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "check_pool_inventory", domain.AliasCreationPhasePreparing, expected, err)
			return
		}
		if !allowed {
			planned, err := m.planAfterClaimFor(ctx, schedule, expected, now, policy)
			if err == nil {
				_, err = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, now)
			}
			if err != nil {
				if ctx.Err() == nil {
					m.recordPrecheckBackoff(schedule.AccountID, m.now())
				}
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "reschedule_pool_inventory", domain.AliasCreationPhasePreparing, expected, err)
			} else {
				m.clearPrecheckBackoff(schedule.AccountID)
			}
			return
		}
	}
	channels := domain.CreationChannelAvailability{AppleAccount: true, ICloudWeb: true}
	if m.channelAvailability != nil {
		var err error
		channels, err = m.channelAvailability(ctx, schedule.AccountID)
		if err != nil {
			if ctx.Err() == nil {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
			}
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "read_creation_channels", domain.AliasCreationPhasePreparing, expected, err)
			return
		}
	}
	hourlyLimit := policy.HourlyLimit()
	slot := hourlyLimit - len(futurePlanIncludingCurrent(schedule.PlannedAt, expected))
	if slot < 0 {
		slot = 0
	} else if slot >= hourlyLimit {
		slot = hourlyLimit - 1
	}
	// Select once so the claim and the creator use the same channel. Account
	// slots can create and confirm through the Account directory without Web.
	var creatorContext context.Context
	var skipped bool
	switch {
	case channels.AppleNative:
		// Preserve slot-level channel selection so a legacy fallback after native
		// HME fails still balances across apple_account and icloud_web per policy.
		creatorContext = domain.WithNativeCreation(domain.WithScheduledCreationSlotPolicy(ctx, slot, policy))
	case channels.AppleAccount:
		creatorContext = domain.WithScheduledCreationSlotPolicy(ctx, slot, policy)
		skipped = !channels.ICloudWeb && domain.ScheduledCreationChannel(creatorContext) == domain.AutoLoginChannelICloudWeb
	default:
		creatorContext = domain.WithWebOnlyCreation(ctx)
		skipped = !channels.ICloudWeb || !domain.WebOnlyCreationSlotPolicy(slot, policy)
	}
	creatorContext = domain.WithEffectiveCreationPolicy(creatorContext, policy)
	// Lock-free local budget precheck avoids claiming slots, sending Apple API
	// requests, and polluting schedule.LastError with APPLE_CREATION_BUDGET_WAIT
	// when rolling hourly/half-hour/per-channel windows only need a brief wait.
	if !skipped {
		if budgetReader, ok := m.repo.(interface {
			NextAppleCreationBudgetReadyAt(context.Context, int64, domain.CreationChannelAvailability, string, bool, time.Time) (time.Time, error)
		}); ok {
			readyAt, budgetErr := budgetReader.NextAppleCreationBudgetReadyAt(
				ctx,
				schedule.AccountID,
				channels,
				domain.ScheduledCreationChannel(creatorContext),
				domain.WebOnlyCreation(creatorContext),
				now,
			)
			if budgetErr != nil {
				if ctx.Err() == nil {
					m.recordPrecheckBackoff(schedule.AccountID, m.now())
				}
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "read_creation_budget", domain.AliasCreationPhasePreparing, expected, budgetErr)
				return
			}
			if readyAt.After(now) {
				resume := readyAt.Add(time.Second)
				delayed, delayErr := m.deferCurrentSlotToFor(schedule, expected, resume, policy)
				if delayErr == nil {
					_, delayErr = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, delayed, now)
				}
				if delayErr != nil {
					if ctx.Err() != nil {
						m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, now)
					} else {
						m.recordPrecheckBackoff(schedule.AccountID, m.now())
						m.logAutomaticScheduleError(ctx, schedule.AccountID, "defer_creation_budget", domain.AliasCreationPhasePreparing, expected, delayErr)
					}
				} else {
					m.clearPrecheckBackoff(schedule.AccountID)
					if m.logger != nil {
						m.logger.Debug("自动创建隐私邮箱等待本地预算窗口就绪",
							"account_id", schedule.AccountID,
							"expected_at", expected.UTC().Format(time.RFC3339),
							"ready_at", readyAt.UTC().Format(time.RFC3339),
							"resume_at", resume.UTC().Format(time.RFC3339),
							"channel", domain.ScheduledCreationChannel(creatorContext),
						)
					}
				}
				return
			}
		}
	}
	if !skipped && m.egressRoute != nil {
		key, routeErr := m.egressRoute(ctx, schedule.AccountID)
		if routeErr != nil {
			if ctx.Err() == nil {
				m.recordPrecheckBackoff(schedule.AccountID, m.now())
			}
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "resolve_creation_egress", domain.AliasCreationPhasePreparing, expected, routeErr)
			return
		}
		spacing := time.Duration(rand.Int64N(int64(2*time.Second) + 1))
		if release, wait := netproxy.BackgroundEgress.TryStart(ctx, key, time.Now(), spacing, false); release == nil {
			resume := m.now().Add(min(wait, 2*time.Second))
			delayed, delayErr := m.deferCurrentSlotToFor(schedule, expected, resume, policy)
			if delayErr == nil {
				_, delayErr = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, delayed, m.now())
			}
			if delayErr != nil {
				if ctx.Err() == nil {
					m.recordPrecheckBackoff(schedule.AccountID, m.now())
				}
				m.logAutomaticScheduleError(ctx, schedule.AccountID, "defer_creation_egress", domain.AliasCreationPhasePreparing, expected, delayErr)
			} else {
				m.clearPrecheckBackoff(schedule.AccountID)
			}
			return
		}
	}
	claimAt := now
	planned, err := m.planAfterClaimFor(ctx, schedule, expected, claimAt, policy)
	if err != nil {
		if ctx.Err() == nil {
			m.recordPrecheckBackoff(schedule.AccountID, m.now())
		}
		m.logAutomaticScheduleError(ctx, schedule.AccountID, "build_next_schedule", domain.AliasCreationPhasePreparing, expected, err)
		return
	}
	var claimed bool
	if skipped {
		claimed, err = m.repo.RescheduleAliasCreation(ctx, schedule.AccountID, expected, planned, claimAt)
	} else {
		claimed, err = m.repo.ClaimAliasCreation(ctx, schedule.AccountID, expected, planned, claimAt)
	}
	if err != nil {
		if ctx.Err() == nil {
			m.recordPrecheckBackoff(schedule.AccountID, m.now())
			m.logAutomaticScheduleError(ctx, schedule.AccountID, "claim_schedule_slot", domain.AliasCreationPhasePreparing, expected, err)
		} else {
			m.logAutomaticScheduleCancellation(ctx, schedule.AccountID, expected, claimAt)
		}
		return
	}
	if !claimed {
		return
	}
	m.clearPrecheckBackoff(schedule.AccountID)
	// Consume deadlines lacking a usable creation and confirmation channel,
	// keeping operator opt-in and slot order. When native HME is unavailable
	// and a fallback channel is missing/expired, wake background auto-login so
	// skipped slots cannot deadlock permanently.
	if skipped {
		if m.channelRecovery != nil && !channels.AppleNative && (!channels.AppleAccount || !channels.ICloudWeb) {
			recoveryCtx, cancelRecovery := context.WithTimeout(ctx, terminalStatePersistTimeout)
			m.channelRecovery(recoveryCtx, schedule.AccountID, channels)
			cancelRecovery()
		}
		return
	}
	// Claim time is persisted before the remote side effect. Re-read the clock
	// after the CAS so database latency cannot leave the next deadline inside
	// MinimumInterval of the post-claim start boundary.
	attemptedAt := claimAt
	actualAt := m.now()
	flow := m.newAliasCreationFlow(actualAt)
	var nextRunAt *time.Time
	if len(planned) > 0 {
		next := planned[0].UTC()
		nextRunAt = &next
	}
	flow.markStarted()
	startAttributes := aliasCreationTimingAttrs(expected, attemptedAt, nextRunAt)
	startAttributes = append(startAttributes, slog.String("schedule_action", aliasCreationScheduleAction(false, nextRunAt)))
	m.logAliasCreationFlow(
		context.WithoutCancel(ctx),
		slog.LevelDebug,
		"自动创建隐私邮箱开始",
		schedule.AccountID,
		flow,
		"run_started",
		startAttributes...,
	)
	if ctx.Err() != nil {
		m.logAliasCreationCancellationWithError(
			context.WithoutCancel(ctx),
			schedule.AccountID,
			flow,
			flow.currentStage(),
			ctx.Err(),
			expected,
			attemptedAt,
			nextRunAt,
		)
		return
	}
	if actualAt.After(attemptedAt) {
		corrected, correctedPlan, correctionErr := m.correctPlanAfterClaimFor(ctx, schedule.AccountID, planned, actualAt, policy)
		if correctionErr != nil || !corrected {
			if ctx.Err() != nil {
				m.logAliasCreationCancellationWithError(
					context.WithoutCancel(ctx),
					schedule.AccountID,
					flow,
					flow.currentStage(),
					ctx.Err(),
					expected,
					attemptedAt,
					nextRunAt,
				)
				return
			}
			correctionCause := error(errAliasCreationPlanConflict)
			if correctionErr != nil {
				correctionCause = fmt.Errorf("%w: %w", errAliasCreationPlanCorrection, correctionErr)
			}
			failureRecorded := true
			if recordErr := m.repo.RecordAliasCreationFailure(ctx, schedule.AccountID, actualAt, aliasCreationErrorReason("AUTO_CREATE_PLAN_CORRECTION_FAILED")); recordErr != nil {
				failureRecorded = false
				m.logAliasCreationStateError(
					ctx,
					"记录自动创建间隔修正失败状态失败",
					schedule.AccountID,
					flow,
					"record_plan_correction_failure",
					recordErr,
				)
			}
			m.logAliasCreationFailureWithOperation(
				context.WithoutCancel(ctx),
				schedule.AccountID,
				flow,
				domain.AliasCreationPhasePreparing,
				"correct_schedule_after_claim",
				correctionCause,
				expected,
				attemptedAt,
				nextRunAt,
				failureRecorded,
				false,
			)
			return
		}
		planned = correctedPlan
		attemptedAt = actualAt
	}

	nextRunAt = nil
	if len(planned) > 0 {
		next := planned[0].UTC()
		nextRunAt = &next
	}
	flow.startedAt = attemptedAt
	creatorContext = domain.WithAliasCreationProgressReporter(creatorContext, func(update domain.AliasCreationProgressUpdate) {
		m.logAliasCreationProgress(ctx, schedule.AccountID, &flow, update)
	})
	alias, createErr := m.creator(creatorContext, schedule.AccountID)
	address := strings.TrimSpace(alias.Address)
	if createErr == nil && address == "" {
		createErr = errEmptyAliasAddress
	}
	if createErr != nil {
		m.observePacing503(ctx, schedule.AccountID, createErr)
		failedStage := flow.currentStage()
		if ctx.Err() != nil {
			info := diagnoseAliasCreationError(createErr)
			if info.code == "CONTEXT_CANCELED" || info.code == "CONTEXT_DEADLINE_EXCEEDED" {
				m.logAliasCreationCancellationWithError(
					context.WithoutCancel(ctx),
					schedule.AccountID,
					flow,
					failedStage,
					createErr,
					expected,
					attemptedAt,
					nextRunAt,
				)
				return
			}
		}
		logContext := context.WithoutCancel(ctx)
		failureStateContext, cancelFailureStateContext := context.WithTimeout(logContext, terminalStatePersistTimeout)
		failureRecorded := true
		var wait interface{ ConfirmationAfter() time.Time }
		waitingForIntent := errors.As(createErr, &wait)
		var recordErr error
		if !waitingForIntent {
			recordErr = m.repo.RecordAliasCreationFailure(failureStateContext, schedule.AccountID, attemptedAt, failureMessage(createErr))
		}
		if recordErr != nil {
			failureRecorded = false
			m.logAliasCreationStateError(
				logContext,
				"记录自动创建失败状态失败",
				schedule.AccountID,
				flow,
				"record_creation_failure",
				recordErr,
			)
		}
		cancelFailureStateContext()
		diagCode := diagnoseAliasCreationError(createErr).code
		isBudgetWait := diagCode == "APPLE_CREATION_BUDGET_WAIT"
		isRiskWait := isCreationRiskError(createErr)
		isGuardWait := isCreationGuardError(createErr) || isRiskWait
		// When channel auto-recovery is wired, HME directory auth rejections keep
		// the schedule enabled instead of shutting it off, while gently deferring
		// the slot so a retained web cookie does not hammer Apple every 2 minutes.
		isSessionDeferWait := m.channelAvailability != nil && diagCode == "APPLE_HME_AUTH_FAILED"
		if isBudgetWait || waitingForIntent || isGuardWait {
			if restorer, ok := m.repo.(interface {
				RestoreAliasCreationAttemptedAt(context.Context, int64, time.Time, *time.Time, time.Time) (bool, error)
			}); ok {
				restoreCtx, cancelRestore := context.WithTimeout(logContext, terminalStatePersistTimeout)
				// A pending-confirmation wait skips RecordAliasCreationFailure, so the
				// row still carries the original claim time; other waits recorded
				// attemptedAt. Fall back to the other value if the row changed.
				restoreFrom, restoreAlt := attemptedAt, claimAt
				if waitingForIntent {
					restoreFrom, restoreAlt = claimAt, attemptedAt
				}
				restored, restoreErr := restorer.RestoreAliasCreationAttemptedAt(restoreCtx, schedule.AccountID, restoreFrom, schedule.LastAttemptedAt, m.now())
				if restoreErr == nil && !restored && !restoreAlt.Equal(restoreFrom) {
					_, restoreErr = restorer.RestoreAliasCreationAttemptedAt(restoreCtx, schedule.AccountID, restoreAlt, schedule.LastAttemptedAt, m.now())
				}
				if restoreErr != nil {
					m.logAliasCreationStateError(
						logContext,
						"本地额度等待后恢复自动创建尝试时间失败",
						schedule.AccountID,
						flow,
						"restore_attempted_at_after_budget_wait",
						restoreErr,
					)
				}
				cancelRestore()
			}
		}
		if (waitingForIntent || isGuardWait || isSessionDeferWait || aliasCreationRequiresRateLimitCooldown(createErr)) && nextRunAt != nil {
			// Start the cooldown at the observed failure time. The claim timestamp
			// can precede Apple's response by several seconds, which would otherwise
			// shorten the provider's rolling window.
			delay := appleRateLimitCooldown
			resume := time.Time{}
			if isRiskWait {
				resume = creationRiskResumeAt(createErr)
				if resume.IsZero() && m.creationGuard != nil {
					riskCtx, cancel := context.WithTimeout(logContext, terminalStatePersistTimeout)
					resume = creationRiskResumeAt(m.creationGuard(riskCtx, schedule.AccountID))
					cancel()
				}
			}
			if waitingForIntent {
				delay = max(time.Second, wait.ConfirmationAfter().Sub(m.now()))
			} else if isSessionDeferWait {
				delay = max(creationGuardErrorDeferDelay, apple.RetryDelay(createErr))
			} else if isGuardWait {
				delay = creationGuardErrorDeferDelay
			} else if isBudgetWait {
				delay = max(time.Second, localCreationBudgetRetryDelay(createErr))
			} else if retryDelay := apple.RetryDelay(createErr); retryDelay > delay {
				delay = retryDelay
			}
			var cooldownPlan []time.Time
			var cooldownPlanErr error
			if isBudgetWait || waitingForIntent || isGuardWait || isSessionDeferWait {
				// Preserve the current cycle's remaining slots and anchor by moving
				// only the current slot to earliest (pushing later slots only if
				// needed to keep policy.EffectiveMinInterval()), avoiding cumulative hourly drift.
				if resume.IsZero() {
					resume = m.now().Add(delay)
				}
				cooldownPlan, cooldownPlanErr = m.deferCurrentSlotToFor(schedule, expected, resume, policy)
			} else {
				cooldownPlan, cooldownPlanErr = m.newPlanStartingAtFor(m.now().Add(delay), policy)
			}
			if cooldownPlanErr == nil {
				expectedNext := nextRunAt.UTC()
				cooldownContext, cancelCooldownContext := context.WithTimeout(logContext, terminalStatePersistTimeout)
				var changed bool
				changed, cooldownPlanErr = m.repo.RescheduleAliasCreation(
					cooldownContext,
					schedule.AccountID,
					expectedNext,
					cooldownPlan,
					m.now(),
				)
				cancelCooldownContext()
				if cooldownPlanErr == nil && !changed {
					cooldownPlanErr = errAliasCreationPlanConflict
				}
			}
			if cooldownPlanErr != nil {
				failureRecorded = false
				m.logAliasCreationStateError(
					logContext,
					"推迟自动创建计划失败",
					schedule.AccountID,
					flow,
					"reschedule_rate_limit_cooldown",
					cooldownPlanErr,
				)
			} else {
				next := cooldownPlan[0].UTC()
				nextRunAt = &next
			}
		}
		creationDisabled := false
		disableOperation := ""
		disableMessage := ""
		switch {
		case errors.Is(createErr, ErrCapacityReached), errors.Is(createErr, apple.ErrAliasCapacity):
			disableOperation = "disable_creation_schedule"
			disableMessage = "达到容量上限后关闭自动创建失败"
		case isRiskWait:
		case disableAliasCreationAfterError(createErr) && !(m.channelAvailability != nil && creationSessionError(createErr)):
			disableOperation = "disable_creation_schedule_after_account_error"
			disableMessage = "账户或会话异常后关闭自动创建失败"
		case aliasCreationUntrackedRemoteSideEffect(createErr):
			disableOperation = "pause_after_untracked_remote_side_effect"
			disableMessage = "远端地址可能已创建但本地候选未保存，暂停自动创建失败"
		}
		if disableOperation != "" {
			disableContext, cancelDisableContext := context.WithTimeout(logContext, terminalStatePersistTimeout)
			disableErr := m.repo.DisableAliasCreation(disableContext, schedule.AccountID, m.now())
			cancelDisableContext()
			if disableErr != nil {
				m.logAliasCreationStateError(
					logContext,
					disableMessage,
					schedule.AccountID,
					flow,
					disableOperation,
					disableErr,
				)
			} else {
				creationDisabled = true
				nextRunAt = nil
			}
		}
		m.logAliasCreationFailure(
			logContext,
			schedule.AccountID,
			flow,
			failedStage,
			createErr,
			expected,
			attemptedAt,
			nextRunAt,
			failureRecorded,
			creationDisabled,
		)
		m.triggerPostSlotChannelRecovery(ctx, schedule.AccountID, creationDisabled)
		return
	}
	m.recordWarmupCreation(schedule.AccountID, attemptedAt)
	logContext := context.WithoutCancel(ctx)
	stateContext, cancelStateContext := context.WithTimeout(logContext, terminalStatePersistTimeout)
	defer cancelStateContext()
	resultRecorded := true
	if recordErr := m.repo.RecordAliasCreationSuccess(stateContext, schedule.AccountID, attemptedAt, address); recordErr != nil {
		resultRecorded = false
		m.logAliasCreationStateError(
			logContext,
			"记录自动创建成功状态失败",
			schedule.AccountID,
			flow,
			"record_creation_success",
			recordErr,
		)
	}
	stopped, stopErr := m.repo.StopAliasCreationIfFull(stateContext, schedule.AccountID, m.now())
	if stopErr != nil {
		m.logAliasCreationStateError(logContext, "检查自动创建上限失败", schedule.AccountID, flow, "stop_full_schedule", stopErr)
	}
	if stopped {
		nextRunAt = nil
	}
	m.logAliasCreationCompleted(
		logContext,
		schedule.AccountID,
		flow,
		alias.ID,
		expected,
		attemptedAt,
		nextRunAt,
		resultRecorded,
		stopped,
	)
	m.triggerPostSlotChannelRecovery(ctx, schedule.AccountID, stopped)
}

func (m *Manager) triggerPostSlotChannelRecovery(ctx context.Context, accountID int64, creationDisabled bool) {
	if creationDisabled || ctx.Err() != nil || m.channelRecovery == nil || m.channelAvailability == nil {
		return
	}
	postCtx, cancel := context.WithTimeout(ctx, terminalStatePersistTimeout)
	defer cancel()
	postChannels, err := m.channelAvailability(postCtx, accountID)
	if err != nil || postChannels.AppleNative || (postChannels.AppleAccount && postChannels.ICloudWeb) {
		return
	}
	m.channelRecovery(postCtx, accountID, postChannels)
}
