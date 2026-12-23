package domain

import (
	"math"
	"time"
)

type PacingWindow struct {
	SuccessCount     int     `json:"success_count"`
	ThrottleCount    int     `json:"throttle_count"`
	ChallengeCount   int     `json:"challenge_count"`
	SyncSuccessCount int     `json:"sync_success_count"`
	SyncFailureCount int     `json:"sync_failure_count"`
	SyncSuccessRate  float64 `json:"sync_success_rate"`
}

type AccountPacing struct {
	AccountID                  int64        `json:"account_id"`
	AccountEmail               string       `json:"account_email"`
	Scope                      string       `json:"scope"`
	Mode                       string       `json:"mode"`
	HealthScore                int          `json:"health_score"`
	PacingTier                 string       `json:"pacing_tier"`
	IntervalMultiplier         float64      `json:"interval_multiplier"`
	RecommendedIntervalSeconds int          `json:"recommended_interval_seconds"`
	Reason                     string       `json:"reason"`
	ReasonCode                 string       `json:"reason_code"`
	ReasonLabel                string       `json:"reason_label"`
	PacingFactorNote           string       `json:"pacing_factor_note"`
	PacingFactorNoteEN         string       `json:"pacing_factor_note_en"`
	Last24h                    PacingWindow `json:"last_24h"`
	Last7d                     PacingWindow `json:"last_7d"`
	CooldownUntil              *time.Time   `json:"cooldown_until"`
	WindowStartedAt            *time.Time   `json:"window_started_at"`
}

// EvaluatePacing has an explicit clock. Sparse histories never qualify for
// acceleration, and a pinned mode never shortens a real cooldown.
func EvaluatePacing(p AccountPacing, now time.Time) AccountPacing {
	p.Scope = "hme_auto_creation"
	for _, w := range []*PacingWindow{&p.Last24h, &p.Last7d} {
		if total := w.SyncSuccessCount + w.SyncFailureCount; total > 0 {
			w.SyncSuccessRate = float64(w.SyncSuccessCount) / float64(total)
		}
	}
	if p.Mode == "" {
		p.Mode = "auto"
	}
	day, week := p.Last24h, p.Last7d
	syncBonus := min(10, week.SyncSuccessCount)
	if week.SyncSuccessCount+week.SyncFailureCount == 0 && week.SuccessCount >= 20 && week.ThrottleCount == 0 && week.ChallengeCount == 0 {
		// Native-mail accounts do not generate IMAP sync_success observations;
		// grant equivalent stability credit from sustained alias creations.
		syncBonus = min(10, week.SuccessCount/5)
	}
	p.HealthScore = 80 + min(10, week.SuccessCount/5) + syncBonus
	p.HealthScore -= min(40, day.ThrottleCount*15+max(0, week.ThrottleCount-day.ThrottleCount)*3)
	// Challenges outside the current day remain visible without slowing idle accounts.
	p.HealthScore -= min(30, day.ChallengeCount*10)
	if week.SyncSuccessCount+week.SyncFailureCount > 0 {
		p.HealthScore -= int(math.Round(30 * (1 - week.SyncSuccessRate)))
	}
	if day.SyncSuccessCount+day.SyncFailureCount > 0 {
		p.HealthScore -= int(math.Round(20 * (1 - day.SyncSuccessRate)))
	}
	p.HealthScore = max(0, min(100, p.HealthScore))
	p.PacingFactorNote = "健康分用于保护降速评估，标准档封顶 1.0x 不超频加速"
	p.PacingFactorNoteEN = "Health scores govern protective slowdown; standard pacing is capped at 1.0x with no acceleration"
	p.PacingTier, p.IntervalMultiplier, p.Reason = "standard", 1, "历史样本平稳或有限，维持标准创建节律。"
	p.ReasonCode, p.ReasonLabel = "standard", "标准配速"
	switch {
	case p.CooldownUntil != nil && p.CooldownUntil.After(now):
		p.PacingTier, p.IntervalMultiplier, p.Reason = "cooldown", 2.5, "Apple 创建冷却窗口尚未结束，将在截止时间后恢复创建。"
		p.ReasonCode, p.ReasonLabel = "cooldown_active", "创建冷却尚未结束"
		if day.ThrottleCount == 0 {
			p.Reason = "创建冷却尚未结束，等待截止时间；近24h无429。"
		}
	case day.ThrottleCount >= 2 || p.HealthScore < 40:
		p.PacingTier, p.IntervalMultiplier = "cooldown", 2.5
		p.ReasonCode, p.ReasonLabel, p.Reason = pacingProtectionReason(day, week)
	case p.Mode == "pinned_cautious":
		p.PacingTier, p.IntervalMultiplier, p.Reason = "cautious", 1.5, "管理员已手动将该账号锁定为谨慎配速档位。"
		p.ReasonCode, p.ReasonLabel = "pinned_cautious", "人工固定谨慎配速"
	case day.ThrottleCount > 0 || day.ChallengeCount > 0 || p.HealthScore < 70:
		p.PacingTier, p.IntervalMultiplier = "cautious", 1.5
		p.ReasonCode, p.ReasonLabel, p.Reason = pacingProtectionReason(day, week)
	}
	base := time.Hour / time.Duration(AppleCreationHourlyLimit)
	p.RecommendedIntervalSeconds = int(math.Ceil(max(float64(AppleCreationMinInterval), float64(base)*EffectivePacingMultiplier(p)) / float64(time.Second)))
	return p
}

// EffectivePacingMultiplier caps the pacing multiplier at 1.0x minimum so
// healthy accounts keep the standard cadence without overclocking.
func EffectivePacingMultiplier(p AccountPacing) float64 {
	if p.IntervalMultiplier < 1 {
		return 1
	}
	return p.IntervalMultiplier
}

func pacingProtectionReason(day, week PacingWindow) (code, label, reason string) {
	switch {
	case day.ThrottleCount > 0:
		// The stored throttle counter includes both 429 and unavailable responses.
		return "apple_throttle", "Apple限流或服务退避", "近24h记录到Apple限流或服务暂不可用，降低配速；该计数包含429及503等响应。"
	case day.ChallengeCount > 0:
		return "verification_challenge", "验证挑战保护降速", "近24h无429；近期验证挑战触发保护降速。"
	case day.SyncFailureCount > 0 || week.SyncFailureCount > 0:
		return "sync_health_protection", "收件或通道异常保护降速", "近24h无429；收件或通道同步异常降低账号健康评分，已触发保护降速。"
	default:
		return "history_protection", "历史健康记录保护降速", "近24h无429；更早的限流或验证挑战记录降低账号健康评分，已触发保护降速。"
	}
}

func PacingInterval(base time.Duration, multiplier float64) time.Duration {
	return max(time.Second, time.Duration(math.Ceil(float64(base)*multiplier)))
}
