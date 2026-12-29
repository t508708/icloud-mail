package autocreate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

// aliasCreationFlow is intentionally process-local. The persisted schedule is
// the source of truth for retries; this snapshot only correlates the log
// records emitted while one claimed slot is being handled.
type aliasCreationFlow struct {
	runID     string
	startedAt time.Time
	state     *aliasCreationFlowState
}

type aliasCreationFlowState struct {
	mu                       sync.Mutex
	stage                    domain.AliasCreationPhase
	percent                  int
	lastEvent                string
	remoteSideEffectPossible bool
	terminal                 bool
}

func (m *Manager) newAliasCreationFlow(startedAt time.Time) aliasCreationFlow {
	startedAt = startedAt.UTC()
	if startedAt.IsZero() {
		startedAt = m.now()
	}
	sequence := m.runSeq.Add(1)
	return aliasCreationFlow{
		runID:     fmt.Sprintf("auto-create-%016x-%08x", uint64(startedAt.UnixNano()), sequence),
		startedAt: startedAt,
		state: &aliasCreationFlowState{
			stage:   domain.AliasCreationPhasePreparing,
			percent: 5,
		},
	}
}

func (flow aliasCreationFlow) currentStage() domain.AliasCreationPhase {
	if flow.state == nil {
		return domain.AliasCreationPhasePreparing
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	return flow.state.stage
}

func (flow aliasCreationFlow) hasRemoteSideEffectPossible(stage domain.AliasCreationPhase) bool {
	if aliasCreationRemoteSideEffectPossible(stage) {
		return true
	}
	if flow.state == nil {
		return false
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	return flow.state.remoteSideEffectPossible
}

func (flow aliasCreationFlow) hasRecordedRemoteSideEffect() bool {
	if flow.state == nil {
		return false
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	return flow.state.remoteSideEffectPossible
}

func (flow aliasCreationFlow) hasRemoteSideEffectPossibleForError(stage domain.AliasCreationPhase, err error) bool {
	if stage == domain.AliasCreationPhaseReserving &&
		(explicitRateLimitRejection(err) || isLocalCreationBudgetWaitError(err)) {
		// A known HME throttle in a definitive HTTP response or a pure local
		// creation budget rejection never mutates Apple's alias directory.
		// Preserve an earlier forwarding mutation marker, but do not infer an
		// alias mutation from the reserve stage alone.
		return flow.hasRecordedRemoteSideEffect()
	}
	return flow.hasRemoteSideEffectPossible(stage)
}

func explicitRemoteSideEffect(err error) bool {
	if err == nil {
		return false
	}
	var remote remoteSideEffectProvider
	if errors.As(err, &remote) && remote.RemoteSideEffectPossible() {
		return true
	}
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil {
			return false
		}
		if provider, ok := current.(remoteSideEffectProvider); ok && provider.RemoteSideEffectPossible() {
			return true
		}
		switch unwrapped := current.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range unwrapped.Unwrap() {
				if visit(child) {
					return true
				}
			}
		case interface{ Unwrap() error }:
			return visit(unwrapped.Unwrap())
		}
		return false
	}
	return visit(err)
}

func isLocalCreationBudgetWaitError(err error) bool {
	return err != nil &&
		!explicitRemoteSideEffect(err) &&
		diagnoseAliasCreationError(err).code == "APPLE_CREATION_BUDGET_WAIT"
}

func explicitRateLimitRejection(err error) bool {
	if err == nil || !aliasCreationRequiresRateLimitCooldown(err) {
		return false
	}
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil {
			return false
		}
		if upstream, ok := current.(*apple.Error); ok && upstream != nil {
			if apple.IsRateLimited(upstream) &&
				(upstream.StatusCode == http.StatusTooManyRequests ||
					upstream.StatusCode >= http.StatusOK && upstream.StatusCode < http.StatusMultipleChoices) {
				return true
			}
		}
		switch unwrapped := current.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range unwrapped.Unwrap() {
				if visit(child) {
					return true
				}
			}
		case interface{ Unwrap() error }:
			return visit(unwrapped.Unwrap())
		}
		return false
	}
	return visit(err)
}

// IsRateLimitStatus recognizes only the canonical persisted status.
func IsRateLimitStatus(message string) bool {
	value := strings.TrimSpace(message)
	return value == "APPLE_RATE_LIMITED" || value == aliasCreationErrorReason("APPLE_RATE_LIMITED") ||
		value == "Apple 请求被限流，当前周期剩余计划槽已跳过，冷却后会继续执行" ||
		value == "APPLE_CREATION_BUDGET_WAIT" || value == aliasCreationErrorReason("APPLE_CREATION_BUDGET_WAIT")
}

func (flow aliasCreationFlow) markStarted() {
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	flow.state.lastEvent = "run_started"
	flow.state.mu.Unlock()
}

func (m *Manager) logAliasCreationFlow(
	ctx context.Context,
	level slog.Level,
	message string,
	accountID int64,
	flow aliasCreationFlow,
	event string,
	extra ...slog.Attr,
) {
	if m == nil || m.logger == nil || flow.runID == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	m.logAliasCreationFlowLocked(ctx, level, message, accountID, flow, flow.state.stage, flow.state.percent, event, extra...)
}

func (m *Manager) logAliasCreationFlowLocked(
	ctx context.Context,
	level slog.Level,
	message string,
	accountID int64,
	flow aliasCreationFlow,
	stage domain.AliasCreationPhase,
	percent int,
	event string,
	extra ...slog.Attr,
) {
	now := m.now()
	attrs := make([]slog.Attr, 0, 7+len(extra))
	if accountID > 0 {
		attrs = append(attrs, slog.Int64("account_id", accountID))
	}
	attrs = append(attrs,
		slog.String("auto_create_run_id", flow.runID),
		slog.String("auto_create_stage", safeAliasCreationStage(stage)),
		slog.Int("auto_create_percent", normalizedAliasCreationPercent(percent)),
		slog.String("auto_create_event", safeAliasCreationEvent(event)),
		slog.Int64("elapsed_ms", elapsedAliasCreationMilliseconds(flow.startedAt, now)),
	)
	attrs = append(attrs, extra...)
	m.logger.LogAttrs(ctx, level, message, attrs...)
}

func (m *Manager) logAliasCreationProgress(
	ctx context.Context,
	accountID int64,
	flow *aliasCreationFlow,
	update domain.AliasCreationProgressUpdate,
) {
	if flow == nil {
		return
	}
	// The manager owns terminal records because it also knows whether schedule
	// state was persisted and whether another slot remains. Keep the last
	// service stage here so a failure points to the operation that actually ran.
	switch update.Phase {
	case domain.AliasCreationPhaseCompleted,
		domain.AliasCreationPhaseFailed,
		domain.AliasCreationPhaseCancelled,
		domain.AliasCreationPhaseCooldown:
		return
	}
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	if flow.state.terminal {
		return
	}
	stage := update.Phase
	if stage == "" {
		stage = flow.state.stage
	}
	// Reaching reserve is conservatively treated as an ambiguous remote
	// operation, but merely entering that stage is not itself evidence that a
	// side effect occurred. Keep the recorded marker for mutations that happened
	// before reserve separate so an explicit Apple rejection can be reported as
	// non-mutating without weakening transport-failure diagnostics.
	if stage != domain.AliasCreationPhaseReserving && aliasCreationRemoteSideEffectPossible(stage) {
		flow.state.remoteSideEffectPossible = true
	}
	percent := normalizedAliasCreationPercent(update.Percent)
	if percent == 0 && flow.state.percent > 0 {
		percent = flow.state.percent
	}
	// A producer may report the same stage more than once while refreshing a
	// session. Keep the ring useful by retaining only actual transitions.
	if stage == flow.state.stage && percent == flow.state.percent && update.Attempt == 0 &&
		(flow.state.lastEvent == "run_started" || flow.state.lastEvent == "stage_started") {
		return
	}
	flow.state.stage = stage
	flow.state.percent = percent
	flow.state.lastEvent = "stage_started"
	extra := []slog.Attr{}
	if update.Attempt > 0 {
		extra = append(extra, slog.Int("confirmation_attempt", update.Attempt))
	}
	m.logAliasCreationFlowLocked(ctx, slog.LevelDebug, aliasCreationStageMessage(stage), accountID, *flow, stage, percent, "stage_started", extra...)
}

func (m *Manager) logAliasCreationFailure(
	ctx context.Context,
	accountID int64,
	flow aliasCreationFlow,
	failedStage domain.AliasCreationPhase,
	err error,
	scheduledFor, attemptedAt time.Time,
	nextRunAt *time.Time,
	failureRecorded, creationDisabled bool,
) {
	m.logAliasCreationFailureWithOperation(ctx, accountID, flow, failedStage, aliasCreationOperation(failedStage), err, scheduledFor, attemptedAt, nextRunAt, failureRecorded, creationDisabled)
}

func (m *Manager) logAliasCreationFailureWithOperation(
	ctx context.Context,
	accountID int64,
	flow aliasCreationFlow,
	failedStage domain.AliasCreationPhase,
	failedOperation string,
	err error,
	scheduledFor, attemptedAt time.Time,
	nextRunAt *time.Time,
	failureRecorded, creationDisabled bool,
) {
	info := diagnoseAliasCreationError(err)
	if info.code == "ALIAS_LIMIT_REACHED" && !creationDisabled {
		info.reason = "主号已达到隐私邮箱容量上限，但关闭自动创建计划失败，请检查数据库状态"
	}
	if aliasCreationUntrackedRemoteSideEffect(err) {
		if creationDisabled {
			info.reason = "Apple 可能已创建地址但本地候选未保存，自动创建已暂停；请先对账 Apple 目录再重新开启"
		} else {
			info.reason = "Apple 可能已创建地址但本地候选未保存，且自动创建暂停失败；请立即检查数据库和 Apple 目录"
		}
	}
	if failedOperation == "" {
		failedOperation = aliasCreationOperation(failedStage)
	}
	attributes := aliasCreationAttemptErrorAttrs(
		flow, failedStage, failedOperation, err,
		info.code, info.class, aliasCreationCauseCategory(err, info), info.reason,
		creationDisabled, scheduledFor, attemptedAt, nextRunAt,
		slog.Bool("failure_state_recorded", failureRecorded),
		slog.Bool("auto_creation_disabled", creationDisabled),
	)
	if info.upstream != nil {
		attributes = append(attributes,
			slog.Any("account_failure_diagnostics", info.upstream.AccountFailure),
			slog.String("operation", safeAppleOperation(info.upstream.Op)),
			slog.Bool("retryable", info.retryable),
			slog.Bool("upstream_retryable", info.retryable),
		)
		if info.upstream.StatusCode > 0 {
			attributes = append(attributes, slog.Int("http_status", info.upstream.StatusCode))
		}
		if fingerprint, ok := appleServiceCodeFingerprint(info.upstream.ServiceCode); ok {
			attributes = append(attributes,
				slog.Bool("service_code_present", true),
				slog.String("service_code_fingerprint", fingerprint),
			)
		}
	}
	remoteSideEffectPossible := flow.hasRemoteSideEffectPossibleForError(failedStage, err)
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	if flow.state.terminal {
		return
	}
	var wait interface{ ConfirmationAfter() time.Time }
	if (errors.As(err, &wait) || info.code == domain.AppleAliasConfirmationPending) && failureRecorded && !creationDisabled {
		flow.state.stage = domain.AliasCreationPhaseReconciling
		flow.state.terminal = true
		m.logAliasCreationFlowLocked(ctx, slog.LevelInfo, "创建意图等待下一次目录确认", accountID, flow, flow.state.stage, flow.state.percent, "run_confirmation_wait", attributes...)
		return
	}
	if (info.code == "APPLE_RATE_LIMITED" || info.code == "APPLE_CREATION_BUDGET_WAIT") && failureRecorded {
		flow.state.stage = domain.AliasCreationPhaseCooldown
		flow.state.terminal = true
		m.logAliasCreationFlowLocked(ctx, slog.LevelInfo, "自动创建隐私邮箱进入请求预算冷却", accountID, flow, flow.state.stage, flow.state.percent, "run_rate_limited", attributes...)
		return
	}
	flow.state.stage = domain.AliasCreationPhaseFailed
	flow.state.terminal = true
	level := slog.LevelError
	if failedStage == domain.AliasCreationPhaseValidatingSession &&
		info.retryable &&
		!remoteSideEffectPossible &&
		!creationDisabled {
		level = slog.LevelWarn
	}
	m.logAliasCreationFlowLocked(ctx, level, "自动创建隐私邮箱失败", accountID, flow, flow.state.stage, flow.state.percent, "run_failed", attributes...)
}

func (m *Manager) logAliasCreationCancellationWithError(
	ctx context.Context,
	accountID int64,
	flow aliasCreationFlow,
	previousStage domain.AliasCreationPhase,
	cause error,
	scheduledFor, attemptedAt time.Time,
	nextRunAt *time.Time,
) {
	code := "CONTEXT_CANCELED"
	message := "自动创建隐私邮箱已取消"
	if errors.Is(cause, context.DeadlineExceeded) {
		code = "CONTEXT_DEADLINE_EXCEEDED"
		message = "自动创建隐私邮箱超时"
	}
	attributes := aliasCreationAttemptErrorAttrs(
		flow, previousStage, aliasCreationOperation(previousStage), cause,
		code, "context", "context", aliasCreationErrorReason(code),
		false, scheduledFor, attemptedAt, nextRunAt,
	)
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	if flow.state.terminal {
		return
	}
	flow.state.stage = domain.AliasCreationPhaseCancelled
	flow.state.terminal = true
	m.logAliasCreationFlowLocked(ctx, slog.LevelWarn, message, accountID, flow, flow.state.stage, flow.state.percent, "run_cancelled", attributes...)
}

func (m *Manager) logAliasCreationCompleted(
	ctx context.Context,
	accountID int64,
	flow aliasCreationFlow,
	aliasID int64,
	scheduledFor, attemptedAt time.Time,
	nextRunAt *time.Time,
	resultRecorded, stopped bool,
) {
	attributes := append([]slog.Attr{
		slog.Int64("alias_id", aliasID),
		slog.Bool("result_state_recorded", resultRecorded),
		slog.String("schedule_action", aliasCreationScheduleAction(stopped, nextRunAt)),
	}, aliasCreationTimingAttrs(scheduledFor, attemptedAt, nextRunAt)...)
	level, message, event := slog.LevelInfo, "自动创建隐私邮箱完成", "run_completed"
	if !resultRecorded {
		level, message, event = slog.LevelWarn, "自动创建隐私邮箱完成，但计划状态记录失败", "run_completed_with_warning"
	}
	if flow.state == nil {
		return
	}
	flow.state.mu.Lock()
	defer flow.state.mu.Unlock()
	if flow.state.terminal {
		return
	}
	flow.state.stage = domain.AliasCreationPhaseCompleted
	flow.state.percent = 100
	flow.state.terminal = true
	m.logAliasCreationFlowLocked(ctx, level, message, accountID, flow, flow.state.stage, flow.state.percent, event, attributes...)
}

func (m *Manager) logAliasCreationStateError(
	ctx context.Context,
	message string,
	accountID int64,
	flow aliasCreationFlow,
	operation string,
	_ error,
) {
	reason := aliasCreationPersistenceReason(operation)
	m.logAliasCreationFlow(
		ctx, slog.LevelError, message, accountID, flow, "state_persist_failed",
		aliasCreationDiagnosticAttrs(operation, "AUTO_CREATION_PERSISTENCE_ERROR", "persistence", "persistence", reason)...,
	)
}

func aliasCreationDiagnosticAttrs(operation, code, class, category, reason string) []slog.Attr {
	return []slog.Attr{
		slog.String("failed_operation", operation),
		slog.String("error_code", code),
		slog.String("error_class", class),
		slog.String("cause_category", category),
		slog.String("error_context", reason),
		slog.String("error", reason),
	}
}

func aliasCreationAttemptErrorAttrs(
	flow aliasCreationFlow,
	stage domain.AliasCreationPhase,
	operation string,
	err error,
	code, class, category, reason string,
	disabled bool,
	scheduledFor, attemptedAt time.Time,
	nextRunAt *time.Time,
	extra ...slog.Attr,
) []slog.Attr {
	attrs := make([]slog.Attr, 0, 14+len(extra))
	attrs = append(attrs, slog.String("failed_stage", safeAliasCreationStage(stage)))
	attrs = append(attrs, aliasCreationDiagnosticAttrs(operation, code, class, category, reason)...)
	attrs = append(attrs, extra...)
	attrs = append(attrs,
		slog.String("schedule_action", aliasCreationScheduleAction(disabled, nextRunAt)),
		slog.Bool("remote_side_effect_possible", flow.hasRemoteSideEffectPossibleForError(stage, err)),
		slog.Bool("pending_confirmation", aliasCreationPendingConfirmation(err, code)),
	)
	return append(attrs, aliasCreationTimingAttrs(scheduledFor, attemptedAt, nextRunAt)...)
}

var aliasCreationPersistenceReasons = map[string]string{
	"record_creation_failure":                  "自动创建失败原因已确定，但失败状态写入数据库失败",
	"record_creation_success":                  "隐私邮箱已创建，但成功结果写入数据库失败",
	"disable_creation_schedule":                "已达到隐私邮箱容量上限，但关闭自动创建计划失败",
	"pause_after_untracked_remote_side_effect": "Apple 可能已创建地址但本地候选未保存，暂停自动创建计划失败",
	"reschedule_rate_limit_cooldown":           "Apple 已触发创建限流，但推迟后续自动创建计划失败",
	"record_plan_correction_failure":           "认领计划后修正失败状态写入数据库失败",
}

func aliasCreationPersistenceReason(operation string) string {
	if reason, ok := aliasCreationPersistenceReasons[operation]; ok {
		return reason
	}
	return "自动创建结果已确定，但计划状态写入数据库失败"
}

func aliasCreationTimingAttrs(scheduledFor, attemptedAt time.Time, nextRunAt *time.Time) []slog.Attr {
	attributes := make([]slog.Attr, 0, 3)
	if !scheduledFor.IsZero() {
		attributes = append(attributes, slog.Time("scheduled_for", scheduledFor.UTC()))
	}
	if !attemptedAt.IsZero() {
		attributes = append(attributes, slog.Time("attempted_at", attemptedAt.UTC()))
	}
	if nextRunAt != nil && !nextRunAt.IsZero() {
		attributes = append(attributes, slog.Time("next_run_at", nextRunAt.UTC()))
	}
	return attributes
}

func aliasCreationScheduleAction(disabled bool, nextRunAt *time.Time) string {
	if disabled {
		return "disabled"
	}
	if nextRunAt != nil && !nextRunAt.IsZero() {
		return "continue"
	}
	return "none"
}

type phaseMeta struct {
	message          string
	operation        string
	remoteSideEffect bool
}

var aliasCreationPhases = map[domain.AliasCreationPhase]phaseMeta{
	domain.AliasCreationPhasePreparing:              {message: "正在准备自动创建隐私邮箱"},
	domain.AliasCreationPhaseCheckingAccount:        {message: "正在读取主号状态", operation: "load_account"},
	domain.AliasCreationPhaseCheckingCapacity:       {message: "正在检查隐私邮箱容量和待确认任务", operation: "check_capacity"},
	domain.AliasCreationPhaseLoadingSession:         {message: "正在读取 Apple 登录会话", operation: "load_apple_session"},
	domain.AliasCreationPhaseValidatingSession:      {message: "正在验证 Apple 登录会话", operation: "validate_apple_session"},
	domain.AliasCreationPhaseCheckingForwarding:     {message: "正在核对隐私邮箱转发目标", operation: "list_aliases_and_check_forwarding"},
	domain.AliasCreationPhaseInitializingForwarding: {message: "正在初始化隐私邮箱转发目标", operation: "initialize_forwarding_target", remoteSideEffect: true},
	domain.AliasCreationPhasePreparingKey:           {message: "正在准备本地 API Key", operation: "prepare_api_key"},
	domain.AliasCreationPhaseReserving:              {message: "正在向 Apple 请求创建隐私邮箱", operation: "reserve_alias", remoteSideEffect: true},
	domain.AliasCreationPhaseSavingCandidate:        {message: "正在保存待确认的隐私邮箱", operation: "persist_pending_alias", remoteSideEffect: true},
	domain.AliasCreationPhaseConfirming:             {message: "正在确认隐私邮箱目录记录", operation: "confirm_alias", remoteSideEffect: true},
	domain.AliasCreationPhaseReconciling:            {message: "正在等待并核对 Apple 隐私邮箱目录", operation: "reconcile_alias_directory", remoteSideEffect: true},
	domain.AliasCreationPhaseSavingResult:           {message: "正在保存自动创建结果", operation: "save_creation_result", remoteSideEffect: true},
	domain.AliasCreationPhaseCompleted:              {message: "自动创建隐私邮箱完成"},
	domain.AliasCreationPhaseFailed:                 {message: "自动创建隐私邮箱失败"},
	domain.AliasCreationPhaseCancelled:              {message: "自动创建隐私邮箱已取消"},
	domain.AliasCreationPhaseCooldown:               {},
}

func aliasCreationStageMessage(stage domain.AliasCreationPhase) string {
	if meta, ok := aliasCreationPhases[stage]; ok && meta.message != "" {
		return meta.message
	}
	return "自动创建隐私邮箱阶段已更新"
}

func safeAliasCreationStage(value domain.AliasCreationPhase) string {
	value = domain.AliasCreationPhase(strings.TrimSpace(string(value)))
	if !isKnownAliasCreationPhase(value) {
		return "unknown"
	}
	return string(value)
}

func isKnownAliasCreationPhase(value domain.AliasCreationPhase) bool {
	_, ok := aliasCreationPhases[value]
	return ok
}

func aliasCreationOperation(stage domain.AliasCreationPhase) string {
	if meta, ok := aliasCreationPhases[stage]; ok && meta.operation != "" {
		return meta.operation
	}
	return "create_alias"
}

func aliasCreationRemoteSideEffectPossible(stage domain.AliasCreationPhase) bool {
	return aliasCreationPhases[stage].remoteSideEffect
}

func safeAliasCreationEvent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !isSafeDiagnosticToken(value) {
		return "stage_started"
	}
	return value
}

func normalizedAliasCreationPercent(value int) int {
	if value < 0 {
		return 0
	}
	if value > 100 {
		return 100
	}
	return value
}

func elapsedAliasCreationMilliseconds(start, end time.Time) int64 {
	if start.IsZero() || !end.After(start) {
		return 0
	}
	return end.Sub(start).Milliseconds()
}

type diagnosticCodeProvider interface {
	DiagnosticCode() string
}

type pendingConfirmationProvider interface {
	PendingConfirmation() bool
}

type remoteSideEffectProvider interface {
	RemoteSideEffectPossible() bool
}

type aliasCreationErrorInfo struct {
	code      string
	class     string
	reason    string
	upstream  *apple.Error
	retryable bool
}

func diagnoseAliasCreationError(err error) aliasCreationErrorInfo {
	info := aliasCreationErrorInfo{
		class:  "internal",
		reason: "自动创建在本地处理阶段失败，请结合失败步骤和部署日志排查",
	}
	if err == nil {
		return info
	}
	if errors.Is(err, ErrCapacityReached) {
		info.code = "ALIAS_LIMIT_REACHED"
	} else {
		var coded diagnosticCodeProvider
		if errors.As(err, &coded) {
			info.code = strings.TrimSpace(coded.DiagnosticCode())
		}
		if !isAllowedAliasCreationErrorCode(info.code) {
			info.code = ""
		}
	}
	if info.code == "" {
		switch {
		case aliasCreationContextOnlyError(err) && errors.Is(err, context.Canceled):
			info.code = "CONTEXT_CANCELED"
		case aliasCreationContextOnlyError(err) && errors.Is(err, context.DeadlineExceeded):
			info.code = "CONTEXT_DEADLINE_EXCEEDED"
		case errors.Is(err, errAliasCreationPlanCorrection), errors.Is(err, errAliasCreationPlanConflict):
			info.code = "AUTO_CREATE_PLAN_CORRECTION_FAILED"
		case errors.Is(err, errEmptyAliasAddress):
			info.code = "APPLE_INVALID_ALIAS_RESPONSE"
		case errors.Is(err, apple.ErrInvalidSession):
			info.code = "APPLE_SESSION_EXPIRED"
		case errors.Is(err, apple.ErrAuthentication):
			info.code = "APPLE_CREDENTIALS_INVALID"
		case errors.Is(err, apple.ErrTermsRequired):
			info.code = "APPLE_ACCOUNT_ACTION_REQUIRED"
		case errors.Is(err, apple.ErrAliasCapacity):
			info.code = "APPLE_ALIAS_CAPACITY_REACHED"
		case errors.Is(err, apple.ErrCreationNotAllowed):
			info.code = "APPLE_CREATION_NOT_ALLOWED"
		case errors.Is(err, apple.ErrHMEUnavailable):
			info.code = "APPLE_HME_UNAVAILABLE"
		}
	}
	if info.code == "" {
		switch strings.TrimSpace(err.Error()) {
		case "主号已停用":
			info.code = "ACCOUNT_DISABLED"
		case "automatic alias creation persistence is unavailable",
			"automatic alias creation client is unavailable",
			"automatic alias key encryption is unavailable":
			info.code = "AUTO_CREATION_UNAVAILABLE"
		}
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && upstream != nil {
		info.upstream = upstream
		info.retryable = upstream.Retryable
		if info.code == "" || info.code == "AUTO_CREATE_FAILED" || info.code == "APPLE_UPSTREAM_ERROR" {
			switch {
			case apple.IsRateLimited(err):
				info.code = "APPLE_RATE_LIMITED"
			case errors.Is(upstream, apple.ErrAliasCapacity):
				info.code = "APPLE_ALIAS_CAPACITY_REACHED"
			case errors.Is(upstream, apple.ErrCreationNotAllowed):
				info.code = "APPLE_CREATION_NOT_ALLOWED"
			case errors.Is(upstream, apple.ErrInvalidSession):
				info.code = "APPLE_SESSION_EXPIRED"
			case errors.Is(upstream, apple.ErrAuthentication):
				info.code = "APPLE_CREDENTIALS_INVALID"
			case errors.Is(upstream, apple.ErrTermsRequired):
				info.code = "APPLE_ACCOUNT_ACTION_REQUIRED"
			case errors.Is(upstream, apple.ErrHMEUnavailable):
				info.code = "APPLE_HME_UNAVAILABLE"
			default:
				info.code = "APPLE_UPSTREAM_ERROR"
			}
		}
	}
	if info.code == "" || !isAllowedAliasCreationErrorCode(info.code) {
		info.code = "AUTO_CREATE_FAILED"
	}
	info.class = aliasCreationErrorClass(info.code)
	info.reason = aliasCreationErrorReason(info.code)
	if info.code == "APPLE_UPSTREAM_ERROR" && info.upstream != nil &&
		info.upstream.Op == "validate Apple session" && info.retryable &&
		!aliasCreationPendingConfirmation(err, info.code) && !aliasCreationUntrackedRemoteSideEffect(err) {
		if info.upstream.StatusCode == 0 {
			info.reason = "验证Apple会话时连接暂时异常，本次尚未发起创建；系统会按下一次计划自动重试，无需重新登录"
		} else if info.upstream.StatusCode >= http.StatusInternalServerError {
			info.reason = fmt.Sprintf("验证Apple会话时服务暂时异常（HTTP %d），本次尚未发起创建；系统会按下一次计划自动重试", info.upstream.StatusCode)
		}
	}
	return info
}

type errorCodeMeta struct {
	class  string
	reason string
}

const defaultAliasCreationErrorReason = "自动创建在本地处理阶段失败，请结合失败步骤和部署日志排查"

var aliasCreationErrorCodes = map[string]errorCodeMeta{
	"AUTO_CREATE_FAILED":                  {"internal", defaultAliasCreationErrorReason},
	"ALIAS_LIMIT_REACHED":                 {"capacity", "主号已达到隐私邮箱容量上限"},
	"CONTEXT_CANCELED":                    {"context", "自动创建任务被服务停止或请求取消"},
	"CONTEXT_DEADLINE_EXCEEDED":           {"context", "自动创建操作超时，后续计划会继续执行"},
	"APPLE_INVALID_ALIAS_RESPONSE":        {"apple_upstream", "Apple 返回的隐私邮箱地址无效"},
	"APPLE_LOGIN_REQUIRED":                {"session", "Apple 账户尚未登录，请先同步隐私邮箱并完成登录"},
	"APPLE_SESSION_EXPIRED":               {"session", "Apple 登录会话已过期，请重新登录后再执行自动创建"},
	"APPLE_ACCOUNT_LOGIN_REQUIRED":        {"session", "Apple Account 新通道尚未登录，请先完成该通道登录"},
	"APPLE_ACCOUNT_SESSION_EXPIRED":       {"session", "Apple Account 管理会话已过期，请重新登录新通道"},
	"APPLE_CREDENTIALS_INVALID":           {"session", "Apple 登录凭据无效，请重新登录 Apple 账户"},
	"APPLE_VERIFICATION_INVALID":          {"session", "Apple 双重认证状态无效，请重新登录 Apple 账户"},
	"APPLE_FLOW_EXPIRED":                  {"session", "Apple 登录验证流程已过期，请重新登录 Apple 账户"},
	"APPLE_ACCOUNT_ACTION_REQUIRED":       {"account_state", "Apple 账户需要完成条款确认或其他账户操作"},
	"ACCOUNT_RISK_FROZEN":                 {"account_state", "主号处于风控静默期，已保留自动创建计划"},
	"APPLE_ACCOUNT_LOCKED":                {"account_state", "Apple 已锁定该主号，已保留自动创建计划"},
	"APPLE_SIGNIN_RESTRICTED":             {"account_state", "Apple 已限制该主号登录，已保留自动创建计划"},
	"APPLE_RISK_BLOCKED":                  {"account_state", "Apple 已拒绝该主号操作，已保留自动创建计划"},
	"APPLE_ACCOUNT_TERMS_UPDATE_REQUIRED": {"account_state", "Apple 账户需要确认更新后的条款"},
	"APPLE_HME_UNAVAILABLE":               {"account_state", "当前账号未开通隐藏邮箱服务或原生通道未返回隐藏邮箱入口，系统将按可用网页通道或待能力就绪后继续"},
	"APPLE_HME_AUTH_FAILED":               {"account_state", "Apple 账户已通过验证，但隐藏邮箱目录未接受此会话；登录状态已保留，自动创建已暂停，请检查 iCloud 网页的隐藏邮箱服务"},
	"HME_CONNECTION_RETRY_WAIT":           {"session", "Apple 自动连接正处于冷却重试等待期，冷却结束后自动恢复"},
	"APPLE_RATE_LIMITED":                  {"apple_upstream", "Apple 请求被限流，受影响通道冷却后继续执行；公共前置请求限流时暂停主号计划"},
	"APPLE_ALIAS_CAPACITY_REACHED":        {"capacity", "Apple 已明确返回隐藏邮箱数量达到上限，请先在 Apple 端整理不再使用的地址；重新登录不会增加容量"},
	"APPLE_CREATION_NOT_ALLOWED":          {"apple_upstream", "Apple 暂未允许创建隐藏邮箱（HTTP 412），返回信息未明确说明原因；这不代表需要处理账户条款，原因记录见操作日志"},
	"APPLE_CREATION_BUDGET_WAIT":          {"apple_upstream", "本地主号创建预算已用尽，冷却后将自动继续"},
	"APPLE_UPSTREAM_ERROR":                {"apple_upstream", "Apple 服务返回异常，请结合 HTTP 状态和服务码指纹排查"},
	"APPLE_ALIAS_CONFIRMATION_PENDING":    {"schedule", "创建结果等待目录确认，确认前不会重复创建"},
	"APPLE_ACCOUNT_MISMATCH":              {"account_state", "Apple 登录账户或默认转发目标与当前主号不匹配"},
	"APPLE_FORWARDING_TARGET_MISSING":     {"account_state", "Apple 未能确认隐私邮箱的默认转发目标，本次未发起创建；请确认当前主号可作为转发邮箱，或先在 iCloud 手动创建一个隐私邮箱"},
	"ACCOUNT_CHANGED":                     {"account_state", "主号信息在创建过程中发生变化，本次操作未发布结果"},
	"ALIAS_OWNERSHIP_CONFLICT":            {"account_state", "Apple 创建的隐私邮箱归属于其他主号"},
	"ACCOUNT_DISABLED":                    {"account_state", "当前主号已停用，请先启用主号"},
	"IMAP_AUTHENTICATION_PAUSED":          {"account_state", "IMAP 认证异常，自动连接已暂停；更新收件凭据或重新启用主号后再试"},
	"AUTO_CREATION_UNAVAILABLE":           {"internal", "自动创建服务未正确初始化"},
	"AUTO_CREATE_PLAN_CORRECTION_FAILED":  {"persistence", "认领计划后无法保存下一次执行时间，本次远端创建未开始，请检查数据库状态"},
	"AUTO_CREATE_SCHEDULE_ERROR":          {"schedule", "自动创建计划处理失败，请结合失败操作检查计划计算或数据库状态"},
	"AUTO_CREATION_PERSISTENCE_ERROR":     {"persistence", "隐私邮箱已处理，但本地结果或计划状态未能保存，请检查数据库状态"},
	"AUTO_CREATION_CRYPTO_ERROR":          {"crypto", "自动创建所需的本地密钥处理失败，请检查密钥配置"},
}

func isAllowedAliasCreationErrorCode(code string) bool {
	_, ok := aliasCreationErrorCodes[code]
	return ok
}

func aliasCreationErrorClass(code string) string {
	if meta, ok := aliasCreationErrorCodes[code]; ok {
		return meta.class
	}
	switch {
	case strings.HasPrefix(code, "APPLE_SESSION") || strings.HasPrefix(code, "APPLE_LOGIN"):
		return "session"
	case strings.HasPrefix(code, "APPLE_"):
		return "apple_upstream"
	case strings.Contains(code, "KEY") || strings.Contains(code, "CRYPTO") || strings.Contains(code, "ENCRYPT"):
		return "crypto"
	case strings.Contains(code, "ACCOUNT"):
		return "account_state"
	default:
		return "internal"
	}
}

func aliasCreationCauseCategory(err error, info aliasCreationErrorInfo) string {
	switch {
	case errors.Is(err, errAliasCreationPlanConflict):
		return "plan_conflict"
	case errors.Is(err, errAliasCreationPlanCorrection):
		return "persistence"
	}
	switch info.class {
	case "capacity", "context", "session", "account_state", "apple_upstream", "crypto", "persistence", "schedule":
		return info.class
	default:
		return "internal"
	}
}

func aliasCreationPendingConfirmation(err error, code string) bool {
	if code == "APPLE_ALIAS_CONFIRMATION_PENDING" {
		return true
	}
	var provider pendingConfirmationProvider
	return errors.As(err, &provider) && provider.PendingConfirmation()
}

func aliasCreationUntrackedRemoteSideEffect(err error) bool {
	var remote remoteSideEffectProvider
	if !errors.As(err, &remote) || !remote.RemoteSideEffectPossible() {
		return false
	}
	var pending pendingConfirmationProvider
	return !errors.As(err, &pending) || !pending.PendingConfirmation()
}

func aliasCreationContextOnlyError(err error) bool {
	if err == nil {
		return false
	}
	if coded, ok := err.(diagnosticCodeProvider); ok {
		code := strings.TrimSpace(coded.DiagnosticCode())
		if code != "" {
			return code == "CONTEXT_CANCELED" || code == "CONTEXT_DEADLINE_EXCEEDED"
		}
	}
	if _, ok := err.(*apple.Error); ok {
		return false
	}
	switch unwrapped := err.(type) {
	case interface{ Unwrap() []error }:
		children := unwrapped.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !aliasCreationContextOnlyError(child) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if child := unwrapped.Unwrap(); child != nil {
			return aliasCreationContextOnlyError(child)
		}
	}
	return err == context.Canceled || err == context.DeadlineExceeded
}

func aliasCreationErrorReason(code string) string {
	if meta, ok := aliasCreationErrorCodes[code]; ok && meta.reason != "" {
		return meta.reason
	}
	return defaultAliasCreationErrorReason
}

func isSafeDiagnosticToken(value string) bool {
	if value == "" || len([]rune(value)) > 96 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' ||
			character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' ||
			character == '_' || character == '-' || character == '.' {
			continue
		}
		return false
	}
	return true
}
