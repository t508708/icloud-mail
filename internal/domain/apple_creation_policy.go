package domain

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Background, manual, and probe creations share the same per-account hourly/daily budget ledger.
const (
	// Only confirmed, enabled aliases count towards the scheduler stop limit.
	AutoCreationAliasLimit = 750

	AppleAccountCreationHourlyLimit  = 19
	ICloudWebCreationHourlyLimit     = 4
	ICloudWebOnlyCreationHourlyLimit = 5
	AppleCreationHourlyLimit         = AppleAccountCreationHourlyLimit + ICloudWebCreationHourlyLimit
	// This is the hourly ceiling over 24 hours, not a lower daily quota.
	AppleCreationDailyLimit  = 24 * AppleCreationHourlyLimit
	AppleCreationMinInterval = 2 * time.Minute

	AppleCreationProbeHourlyLimit  = AppleCreationHourlyLimit
	AppleCreationProbeDailyLimit   = AppleCreationDailyLimit
	AppleCreationRateLimitCooldown = time.Hour

	// Hard anti-ban safety boundaries grounded in three-phase production probes
	// (empirically observed upstream caps: apple_account=27/h, icloud_web=5/h).
	MaxCanaryAccountHourlyLimit   = 27
	MaxCanaryAccountHalfHourLimit = 15
	MaxCanaryWebHourlyLimit       = 5
	MaxCanaryWebHalfHourLimit     = 3
	MaxCanaryTotalHourlyLimit     = 31
	MaxCanaryDailyLimit           = 24 * MaxCanaryTotalHourlyLimit
	MinCanaryGlobalInterval       = 88 * time.Second
	DefaultCanaryChannelMinGap    = 100 * time.Second
	MinCanaryAccountAge           = 72 * time.Hour

	// Production-validated optimal cadence for healthy mature accounts (>=72h,
	// normal risk/self-heal/pacing, no recent throttle): ceiling - 1 per channel.
	DefaultCreationMatureSpec          = "26+4@90s"
	MatureAccountCreationHourlyLimit   = 26
	MatureAccountCreationHalfHourLimit = 14
	MatureICloudWebCreationHourlyLimit = 4
	MatureICloudWebCreationHalfHour    = 2
	MatureCreationMinInterval          = 90 * time.Second
	MatureCreationDailyLimit           = 24 * (MatureAccountCreationHourlyLimit + MatureICloudWebCreationHourlyLimit)
)

// CreationCadencePolicy describes the effective per-account alias creation
// cadence and rolling-window budgets. Non-canary accounts always use
// DefaultCreationCadencePolicy().
type CreationCadencePolicy struct {
	AccountHourly   int
	AccountHalfHour int
	WebHourly       int
	WebHalfHour     int
	WebOnlyHourly   int
	MinInterval     time.Duration
	ChannelMinGap   time.Duration
	DailyLimit      int
	Canary          bool
}

// DefaultCreationCadencePolicy returns the conservative steady-state policy
// (19 apple_account + 4 icloud_web = 23/h, 5/h Web-only, 2m minimum gap).
func DefaultCreationCadencePolicy() CreationCadencePolicy {
	return CreationCadencePolicy{
		AccountHourly: AppleAccountCreationHourlyLimit,
		WebHourly:     ICloudWebCreationHourlyLimit,
		WebOnlyHourly: ICloudWebOnlyCreationHourlyLimit,
		MinInterval:   AppleCreationMinInterval,
		DailyLimit:    AppleCreationDailyLimit,
	}
}

// DefaultMatureCreationCadencePolicy returns the empirical optimal cadence
// (26 apple_account + 4 icloud_web = 30/h, 5/h Web-only, 90s minimum gap,
// 720/24h daily budget) for healthy mature accounts that pass all anti-ban gates.
func DefaultMatureCreationCadencePolicy() CreationCadencePolicy {
	return CreationCadencePolicy{
		AccountHourly:   MatureAccountCreationHourlyLimit,
		AccountHalfHour: MatureAccountCreationHalfHourLimit,
		WebHourly:       MatureICloudWebCreationHourlyLimit,
		WebHalfHour:     MatureICloudWebCreationHalfHour,
		WebOnlyHourly:   ICloudWebOnlyCreationHourlyLimit,
		MinInterval:     MatureCreationMinInterval,
		ChannelMinGap:   DefaultCanaryChannelMinGap,
		DailyLimit:      MatureCreationDailyLimit,
	}
}

func (p CreationCadencePolicy) ProfileName() string {
	if p.Canary {
		return "canary"
	}
	if p.IsDefault() {
		return "conservative"
	}
	return "mature_optimal"
}

func (p CreationCadencePolicy) HourlyLimit() int {
	total := p.AccountHourly + p.WebHourly
	if total <= 0 {
		return AppleCreationHourlyLimit
	}
	return total
}

func (p CreationCadencePolicy) EffectiveDailyLimit() int {
	if p.DailyLimit > 0 {
		return p.DailyLimit
	}
	return 24 * p.HourlyLimit()
}

func (p CreationCadencePolicy) EffectiveMinInterval() time.Duration {
	if p.MinInterval <= 0 {
		return AppleCreationMinInterval
	}
	return p.MinInterval
}

func (p CreationCadencePolicy) EffectiveWebOnlyHourlyLimit() int {
	if p.WebOnlyHourly <= 0 {
		return ICloudWebOnlyCreationHourlyLimit
	}
	return p.WebOnlyHourly
}

func (p CreationCadencePolicy) IsDefault() bool {
	def := DefaultCreationCadencePolicy()
	return !p.Canary &&
		p.AccountHourly == def.AccountHourly &&
		p.AccountHalfHour == def.AccountHalfHour &&
		p.WebHourly == def.WebHourly &&
		p.WebHalfHour == def.WebHalfHour &&
		p.WebOnlyHourly == def.WebOnlyHourly &&
		p.MinInterval == def.MinInterval &&
		p.ChannelMinGap == def.ChannelMinGap &&
		p.DailyLimit == def.DailyLimit
}

// Validate enforces hard anti-ban bounds and guarantees that an hourly plan can
// fit all slots with at least MinInterval spacing plus natural jitter headroom.
func (p CreationCadencePolicy) Validate() error {
	if p.AccountHourly < 1 || p.AccountHourly > MaxCanaryAccountHourlyLimit {
		return fmt.Errorf("apple_account hourly limit %d out of bounds [1,%d]", p.AccountHourly, MaxCanaryAccountHourlyLimit)
	}
	if p.WebHourly < 1 || p.WebHourly > MaxCanaryWebHourlyLimit {
		return fmt.Errorf("icloud_web hourly limit %d out of bounds [1,%d]", p.WebHourly, MaxCanaryWebHourlyLimit)
	}
	total := p.AccountHourly + p.WebHourly
	if total > MaxCanaryTotalHourlyLimit {
		return fmt.Errorf("total hourly limit %d exceeds hard cap %d", total, MaxCanaryTotalHourlyLimit)
	}
	if p.AccountHalfHour < 0 || p.AccountHalfHour > MaxCanaryAccountHalfHourLimit {
		return fmt.Errorf("apple_account half-hour limit %d out of bounds [0,%d]", p.AccountHalfHour, MaxCanaryAccountHalfHourLimit)
	}
	if p.WebHalfHour < 0 || p.WebHalfHour > MaxCanaryWebHalfHourLimit {
		return fmt.Errorf("icloud_web half-hour limit %d out of bounds [0,%d]", p.WebHalfHour, MaxCanaryWebHalfHourLimit)
	}
	if p.WebOnlyHourly < 1 || p.WebOnlyHourly > MaxCanaryWebHourlyLimit {
		return fmt.Errorf("web-only hourly limit %d out of bounds [1,%d]", p.WebOnlyHourly, MaxCanaryWebHourlyLimit)
	}
	if p.MinInterval < 0 || (p.Canary && p.MinInterval < MinCanaryGlobalInterval) {
		return fmt.Errorf("min interval %v below hard floor %v", p.MinInterval, MinCanaryGlobalInterval)
	}
	minGap := p.EffectiveMinInterval()
	if minGap < MinCanaryGlobalInterval {
		return fmt.Errorf("min interval %v below hard floor %v", minGap, MinCanaryGlobalInterval)
	}
	if p.ChannelMinGap < 0 {
		return fmt.Errorf("channel min gap %v cannot be negative", p.ChannelMinGap)
	}
	if minGap > time.Hour/time.Duration(total)-2*time.Second {
		return fmt.Errorf("hourly cycle cannot fit %d slots at min interval %v", total, minGap)
	}
	daily := p.EffectiveDailyLimit()
	maxDaily := min(MaxCanaryDailyLimit, 24*total)
	if daily < total || daily > maxDaily {
		return fmt.Errorf("daily limit %d out of bounds [%d,%d]", daily, total, maxDaily)
	}
	return nil
}

// ParseCreationPolicySpec parses a single cadence specification in the form
// "<account>+<web>[@<minInterval>]" (for example "26+4@90s") and validates it
// against the hard anti-ban safety boundaries.
func ParseCreationPolicySpec(specPart string, canary bool) (CreationCadencePolicy, error) {
	ratePart := strings.TrimSpace(specPart)
	if ratePart == "" {
		return CreationCadencePolicy{}, fmt.Errorf("empty creation policy spec")
	}
	minGap := time.Duration(0)
	hasExplicitGap := false
	if before, after, hasAt := strings.Cut(ratePart, "@"); hasAt {
		hasExplicitGap = true
		ratePart = strings.TrimSpace(before)
		parsedGap, parseErr := time.ParseDuration(strings.TrimSpace(after))
		if parseErr != nil {
			return CreationCadencePolicy{}, fmt.Errorf("invalid min interval in %q: %w", specPart, parseErr)
		}
		if parsedGap <= 0 {
			return CreationCadencePolicy{}, fmt.Errorf("invalid min interval %v in %q: must be positive", parsedGap, specPart)
		}
		minGap = parsedGap
	}
	acctPart, webPart, hasPlus := strings.Cut(ratePart, "+")
	if !hasPlus {
		return CreationCadencePolicy{}, fmt.Errorf("invalid creation rate in %q: expected <account>+<web>", specPart)
	}
	acctHourly, err := strconv.Atoi(strings.TrimSpace(acctPart))
	if err != nil {
		return CreationCadencePolicy{}, fmt.Errorf("invalid account hourly limit in %q: %w", specPart, err)
	}
	webHourly, err := strconv.Atoi(strings.TrimSpace(webPart))
	if err != nil {
		return CreationCadencePolicy{}, fmt.Errorf("invalid web hourly limit in %q: %w", specPart, err)
	}
	total := acctHourly + webHourly
	if !hasExplicitGap {
		avg := time.Hour / time.Duration(max(1, total))
		minGap = max(MinCanaryGlobalInterval, avg-20*time.Second)
	}
	acctHalf := min(MaxCanaryAccountHalfHourLimit, (acctHourly+1)/2+1)
	webHalf := min(MaxCanaryWebHalfHourLimit, (webHourly+1)/2)
	policy := CreationCadencePolicy{
		AccountHourly:   acctHourly,
		AccountHalfHour: acctHalf,
		WebHourly:       webHourly,
		WebHalfHour:     webHalf,
		WebOnlyHourly:   min(MaxCanaryWebHourlyLimit, max(ICloudWebOnlyCreationHourlyLimit, webHourly)),
		MinInterval:     minGap,
		ChannelMinGap:   DefaultCanaryChannelMinGap,
		DailyLimit:      24 * total,
		Canary:          canary,
	}
	if err := policy.Validate(); err != nil {
		return CreationCadencePolicy{}, err
	}
	return policy, nil
}

// ParseCreationCanarySpecs parses ICLOUD_API_CREATION_CANARY_SPECS in the form
// "81:26+4@90s,79:27+4@88s". Any syntax error or out-of-bounds value returns an
// error so callers fail closed to the conservative 23/h policy.
func ParseCreationCanarySpecs(raw string) (map[int64]CreationCadencePolicy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	result := make(map[int64]CreationCadencePolicy)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("empty entry in creation canary specs %q", raw)
		}
		idPart, specPart, ok := strings.Cut(entry, ":")
		if !ok {
			return nil, fmt.Errorf("invalid canary entry %q: missing ':'", entry)
		}
		accountID, err := strconv.ParseInt(strings.TrimSpace(idPart), 10, 64)
		if err != nil || accountID < 1 {
			return nil, fmt.Errorf("invalid canary account ID in %q", entry)
		}
		if _, dup := result[accountID]; dup {
			return nil, fmt.Errorf("duplicate canary account ID %d", accountID)
		}
		policy, err := ParseCreationPolicySpec(specPart, true)
		if err != nil {
			return nil, fmt.Errorf("canary policy for account %d rejected: %w", accountID, err)
		}
		result[accountID] = policy
	}
	return result, nil
}

type scheduledCreationChannelKey struct{}
type webOnlyCreationKey struct{}
type effectiveCreationPolicyKey struct{}

type CreationChannelAvailability struct {
	AppleNative  bool
	AppleAccount bool
	ICloudWeb    bool
}

func WithEffectiveCreationPolicy(ctx context.Context, policy CreationCadencePolicy) context.Context {
	return context.WithValue(ctx, effectiveCreationPolicyKey{}, policy)
}

func EffectiveCreationPolicyFromContext(ctx context.Context) (CreationCadencePolicy, bool) {
	policy, ok := ctx.Value(effectiveCreationPolicyKey{}).(CreationCadencePolicy)
	return policy, ok
}

// Keep the durable 23-slot plan while selecting five spread-out Web-only slots.
func WebOnlyCreationSlot(slot int) bool {
	return WebOnlyCreationSlotPolicy(slot, DefaultCreationCadencePolicy())
}

func WebOnlyCreationSlotPolicy(slot int, policy CreationCadencePolicy) bool {
	total := policy.HourlyLimit()
	webOnly := min(total, policy.EffectiveWebOnlyHourlyLimit())
	return slot >= 0 && slot < total &&
		(slot+1)*webOnly/total > slot*webOnly/total
}

func WithWebOnlyCreation(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, scheduledCreationChannelKey{}, "icloud_web")
	return context.WithValue(ctx, webOnlyCreationKey{}, true)
}

func WithNativeCreation(ctx context.Context) context.Context {
	if ScheduledCreationChannel(ctx) != "" {
		return ctx
	}
	return context.WithValue(ctx, scheduledCreationChannelKey{}, ReceiveModeNative)
}

func WebOnlyCreation(ctx context.Context) bool {
	value, _ := ctx.Value(webOnlyCreationKey{}).(bool)
	return value
}

// Slot order is derived from the persisted plan, so restart does not reset the
// distribution. Four Web slots are spread among the 23 hourly deadlines.
func WithScheduledCreationSlot(ctx context.Context, slot int) context.Context {
	return WithScheduledCreationSlotPolicy(ctx, slot, DefaultCreationCadencePolicy())
}

func WithScheduledCreationSlotPolicy(ctx context.Context, slot int, policy CreationCadencePolicy) context.Context {
	total := policy.HourlyLimit()
	webLimit := policy.WebHourly
	if webLimit < 0 {
		webLimit = 0
	}
	if webLimit > total {
		webLimit = total
	}
	channel := "apple_account"
	if slot >= 0 && slot < total &&
		(slot+1)*webLimit/total > slot*webLimit/total {
		channel = "icloud_web"
	}
	return context.WithValue(ctx, scheduledCreationChannelKey{}, channel)
}

func ScheduledCreationChannel(ctx context.Context) string {
	channel, _ := ctx.Value(scheduledCreationChannelKey{}).(string)
	return channel
}
