package applefamily

import (
	"context"
	"math"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

const warmupSteadyHourlyLimit = 23

type accountEffectiveCreationPolicyRepository interface {
	ResolveEffectiveCreationPolicy(ctx context.Context, accountID int64, now time.Time) (domain.CreationCadencePolicy, error)
}

type accountWarmupExemptionRepository interface {
	SetAccountWarmupExemption(ctx context.Context, exemption domain.AccountWarmupExemption) error
	GetAccountWarmupExemption(ctx context.Context, accountID int64) (domain.AccountWarmupExemption, error)
	ListAccountWarmupExemptions(ctx context.Context) (map[int64]domain.AccountWarmupExemption, error)
}

type accountTrustedSinceRepository interface {
	GetAccountTrustedSince(ctx context.Context, accountID int64) (*time.Time, error)
	ListAccountTrustedSinceMap(ctx context.Context) (map[int64]time.Time, error)
}

func evaluateAccountWarmup(
	accountID int64,
	policy domain.AntiBanPolicy,
	trustedSince *time.Time,
	exemption domain.AccountWarmupExemption,
	now time.Time,
) domain.AccountWarmupStatus {
	return evaluateAccountWarmupWithSteadyLimit(accountID, policy, trustedSince, exemption, now, warmupSteadyHourlyLimit)
}

func evaluateAccountWarmupWithSteadyLimit(
	accountID int64,
	policy domain.AntiBanPolicy,
	trustedSince *time.Time,
	exemption domain.AccountWarmupExemption,
	now time.Time,
	steadyHourlyLimit int,
) domain.AccountWarmupStatus {
	policy = policy.Normalize()
	if steadyHourlyLimit <= 0 {
		steadyHourlyLimit = warmupSteadyHourlyLimit
	}
	status := domain.AccountWarmupStatus{
		AccountID:    accountID,
		Stage:        domain.WarmupStageSteady,
		StageLabel:   domain.WarmupStageLabelSteady,
		HourlyLimit:  steadyHourlyLimit,
		Exempt:       exemption.Exempt,
		ExemptReason: strings.TrimSpace(exemption.Reason),
	}

	var ageHours float64
	if trustedSince != nil && !trustedSince.IsZero() {
		ts := trustedSince.UTC()
		status.TrustedSince = &ts
		diff := now.UTC().Sub(ts).Hours()
		if diff > 0 {
			ageHours = math.Round(diff*100) / 100
		}
		status.AgeHours = ageHours
	}

	if exemption.Exempt {
		status.Stage = domain.WarmupStageSteady
		status.StageLabel = domain.WarmupStageLabelExempt
		status.HourlyLimit = steadyHourlyLimit
		return status
	}

	if !policy.WarmupEnabled {
		status.Stage = domain.WarmupStageSteady
		status.StageLabel = domain.WarmupStageLabelSteady
		status.HourlyLimit = steadyHourlyLimit
		return status
	}

	if status.TrustedSince == nil || ageHours < float64(policy.WarmupStage0Hours) {
		status.Stage = domain.WarmupStageColdStart
		status.StageLabel = domain.WarmupStageLabelColdStart
		status.HourlyLimit = min(policy.WarmupStage0HourlyLimit, steadyHourlyLimit)
		return status
	}

	if ageHours < float64(policy.WarmupStage1Hours) {
		status.Stage = domain.WarmupStageRamping
		status.StageLabel = domain.WarmupStageLabelRamping
		status.HourlyLimit = min(policy.WarmupStage1HourlyLimit, steadyHourlyLimit)
		return status
	}

	status.Stage = domain.WarmupStageSteady
	status.StageLabel = domain.WarmupStageLabelSteady
	status.HourlyLimit = steadyHourlyLimit
	return status
}

// AccountWarmupStatus 计算账号当前的新号冷启动预热阶段与每小时自动创建上限。
func (s *Service) AccountWarmupStatus(ctx context.Context, accountID int64) (domain.AccountWarmupStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	policy := s.AntiBanPolicy(ctx)
	now := s.clock()
	if s == nil || accountID <= 0 {
		return evaluateAccountWarmup(accountID, policy, nil, domain.AccountWarmupExemption{AccountID: accountID}, now), nil
	}

	var (
		trustedSince *time.Time
		exemption    domain.AccountWarmupExemption
	)
	if repo, ok := s.repo.(accountTrustedSinceRepository); ok {
		ts, err := repo.GetAccountTrustedSince(ctx, accountID)
		if err != nil {
			return domain.AccountWarmupStatus{}, err
		}
		trustedSince = ts
	}
	if repo, ok := s.repo.(accountWarmupExemptionRepository); ok {
		ex, err := repo.GetAccountWarmupExemption(ctx, accountID)
		if err != nil {
			return domain.AccountWarmupStatus{}, err
		}
		exemption = ex
	}
	steadyLimit := warmupSteadyHourlyLimit
	if repo, ok := s.repo.(accountEffectiveCreationPolicyRepository); ok {
		if eff, err := repo.ResolveEffectiveCreationPolicy(ctx, accountID, now); err == nil && eff.HourlyLimit() > 0 {
			steadyLimit = eff.HourlyLimit()
		}
	}
	return evaluateAccountWarmupWithSteadyLimit(accountID, policy, trustedSince, exemption, now, steadyLimit), nil
}

// SetAccountWarmupExemption 持久化设置或取消指定账号的预热豁免状态，并返回最新评估结果。
func (s *Service) SetAccountWarmupExemption(ctx context.Context, accountID int64, exempt bool, reason, actor string) (domain.AccountWarmupStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil || accountID <= 0 {
		return domain.AccountWarmupStatus{}, ErrAccountUnavailable
	}
	exemption := domain.AccountWarmupExemption{
		AccountID: accountID,
		Exempt:    exempt,
		Reason:    strings.TrimSpace(reason),
		UpdatedBy: strings.TrimSpace(actor),
		UpdatedAt: s.clock(),
	}
	if repo, ok := s.repo.(accountWarmupExemptionRepository); ok {
		if err := repo.SetAccountWarmupExemption(ctx, exemption); err != nil {
			return domain.AccountWarmupStatus{}, err
		}
	}
	s.invalidateAntiBanReads()
	return s.AccountWarmupStatus(ctx, accountID)
}
