package domain

import (
	"strings"
	"time"
	"unicode/utf8"
)

const SystemSettingKeyAntiBanPolicy = "antiban_policy"

const (
	RiskStateHealthy                 = "healthy"
	RiskStateCooldown                = "cooldown"
	RiskStateFrozenLocked            = "frozen_locked"
	RiskStateFrozenRestricted        = "frozen_restricted"
	RiskStateFrozenUnsupportedDevice = "frozen_unsupported_device"
)

const (
	AntiBanEventKindReprovision          = "reprovision"
	AntiBanEventKindSensitiveOp          = "sensitive_op"
	AntiBanEventKindFamilyContagion      = "family_contagion"
	AntiBanEventKindFamilyObserve        = "family_observe"
	AntiBanEventKindFamilyObserveCleared = "family_observe_cleared"
	AntiBanEventKindGiftCardRedeem       = "giftcard_redeem"
	AntiBanEventKindICloudPlusSub        = "icloud_plus_subscribe"
	AntiBanEventKindFamilyChange         = "family_member_change"
	AntiBanEventKindTrustedPhoneSeen     = "trusted_phone_seen"
)

const (
	ProxyIPTypeResidential = "residential"
	ProxyIPTypeISP         = "isp"
	ProxyIPTypeDatacenter  = "datacenter"
	ProxyIPTypeUnknown     = "unknown"
)

const (
	GeoMatchStatusMatched        = "matched"
	GeoMatchStatusRegionMismatch = "region_mismatch"
	GeoMatchStatusDatacenterRisk = "datacenter_risk"
	GeoMatchStatusUnknown        = "unknown"
)

const (
	WarmupStageColdStart = 0
	WarmupStageRamping   = 1
	WarmupStageSteady    = 2

	WarmupStageLabelColdStart = "cold_start"
	WarmupStageLabelRamping   = "ramping"
	WarmupStageLabelSteady    = "steady"
	WarmupStageLabelExempt    = "exempt"
)

const (
	RiskSeverityOK       = "ok"
	RiskSeverityWarn     = "warn"
	RiskSeverityCritical = "critical"
)

const (
	defaultEgressCascadeThreshold      = 2
	minEgressCascadeThreshold          = 1
	maxEgressCascadeThreshold          = 10
	defaultEgressCascadeWindowSec      = 1800
	defaultEgressCooldownSec           = 1800
	minEgressDurationSec               = 300
	maxEgressDurationSec               = 86400
	defaultSensitiveOpMinSpacingMs     = 1000
	minSensitiveOpMinSpacingMs         = 500
	maxSensitiveOpMinSpacingMs         = 15000
	defaultEgressCrossAccountSpacingMs = 4000
	minEgressCrossAccountSpacingMs     = 500
	maxEgressCrossAccountSpacingMs     = 30000
	defaultWarmupStage0Hours           = 24
	minWarmupStage0Hours               = 1
	maxWarmupStage0Hours               = 168
	defaultWarmupStage0HourlyLimit     = 4
	defaultWarmupStage1Hours           = 72
	minWarmupStage1Hours               = 24
	maxWarmupStage1Hours               = 336
	defaultWarmupStage1HourlyLimit     = 12
	minWarmupHourlyLimit               = 1
	maxWarmupHourlyLimit               = 23
	defaultReprovisionDailyLimit       = 2
	minReprovisionDailyLimit           = 1
	maxReprovisionDailyLimit           = 10
	maxPanicStopReasonLen              = 512
)

type AntiBanPolicy struct {
	PanicStop                   bool   `json:"panic_stop"`
	PanicStopReason             string `json:"panic_stop_reason"`
	RequireDedicatedProxy       bool   `json:"require_dedicated_proxy"`
	EgressCascadeThreshold      int    `json:"egress_cascade_threshold"`
	EgressCascadeWindowSec      int    `json:"egress_cascade_window_sec"`
	EgressCooldownSec           int    `json:"egress_cooldown_sec"`
	SensitiveOpMinSpacingMs     int    `json:"sensitive_op_min_spacing_ms"`
	EgressCrossAccountSpacingMs int    `json:"egress_cross_account_spacing_ms"`
	BlockCrossRegionSensitive   bool   `json:"block_cross_region_sensitive"`
	BlockDatacenterSensitive    bool   `json:"block_datacenter_sensitive"`
	WarmupEnabled               bool   `json:"warmup_enabled"`
	WarmupStage0Hours           int    `json:"warmup_stage0_hours"`
	WarmupStage0HourlyLimit     int    `json:"warmup_stage0_hourly_limit"`
	WarmupStage1Hours           int    `json:"warmup_stage1_hours"`
	WarmupStage1HourlyLimit     int    `json:"warmup_stage1_hourly_limit"`
	ReprovisionDailyLimit       int    `json:"reprovision_daily_limit"`
}

func DefaultAntiBanPolicy() AntiBanPolicy {
	return AntiBanPolicy{
		PanicStop:                   false,
		PanicStopReason:             "",
		RequireDedicatedProxy:       false,
		EgressCascadeThreshold:      defaultEgressCascadeThreshold,
		EgressCascadeWindowSec:      defaultEgressCascadeWindowSec,
		EgressCooldownSec:           defaultEgressCooldownSec,
		SensitiveOpMinSpacingMs:     defaultSensitiveOpMinSpacingMs,
		EgressCrossAccountSpacingMs: defaultEgressCrossAccountSpacingMs,
		BlockCrossRegionSensitive:   false,
		BlockDatacenterSensitive:    false,
		WarmupEnabled:               true,
		WarmupStage0Hours:           defaultWarmupStage0Hours,
		WarmupStage0HourlyLimit:     defaultWarmupStage0HourlyLimit,
		WarmupStage1Hours:           defaultWarmupStage1Hours,
		WarmupStage1HourlyLimit:     defaultWarmupStage1HourlyLimit,
		ReprovisionDailyLimit:       defaultReprovisionDailyLimit,
	}
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := 0
	for n < len(s) {
		_, size := utf8.DecodeRuneInString(s[n:])
		if size <= 0 || n+size > maxBytes {
			break
		}
		n += size
	}
	return s[:n]
}

func (p AntiBanPolicy) Normalize() AntiBanPolicy {
	p.PanicStopReason = truncateUTF8Bytes(strings.TrimSpace(p.PanicStopReason), maxPanicStopReasonLen)

	switch {
	case p.EgressCascadeThreshold <= 0:
		p.EgressCascadeThreshold = defaultEgressCascadeThreshold
	case p.EgressCascadeThreshold < minEgressCascadeThreshold:
		p.EgressCascadeThreshold = minEgressCascadeThreshold
	case p.EgressCascadeThreshold > maxEgressCascadeThreshold:
		p.EgressCascadeThreshold = maxEgressCascadeThreshold
	}

	switch {
	case p.EgressCascadeWindowSec <= 0:
		p.EgressCascadeWindowSec = defaultEgressCascadeWindowSec
	case p.EgressCascadeWindowSec < minEgressDurationSec:
		p.EgressCascadeWindowSec = minEgressDurationSec
	case p.EgressCascadeWindowSec > maxEgressDurationSec:
		p.EgressCascadeWindowSec = maxEgressDurationSec
	}

	switch {
	case p.EgressCooldownSec <= 0:
		p.EgressCooldownSec = defaultEgressCooldownSec
	case p.EgressCooldownSec < minEgressDurationSec:
		p.EgressCooldownSec = minEgressDurationSec
	case p.EgressCooldownSec > maxEgressDurationSec:
		p.EgressCooldownSec = maxEgressDurationSec
	}

	switch {
	case p.SensitiveOpMinSpacingMs <= 0:
		p.SensitiveOpMinSpacingMs = defaultSensitiveOpMinSpacingMs
	case p.SensitiveOpMinSpacingMs < minSensitiveOpMinSpacingMs:
		p.SensitiveOpMinSpacingMs = minSensitiveOpMinSpacingMs
	case p.SensitiveOpMinSpacingMs > maxSensitiveOpMinSpacingMs:
		p.SensitiveOpMinSpacingMs = maxSensitiveOpMinSpacingMs
	}

	switch {
	case p.EgressCrossAccountSpacingMs <= 0:
		p.EgressCrossAccountSpacingMs = defaultEgressCrossAccountSpacingMs
	case p.EgressCrossAccountSpacingMs < minEgressCrossAccountSpacingMs:
		p.EgressCrossAccountSpacingMs = minEgressCrossAccountSpacingMs
	case p.EgressCrossAccountSpacingMs > maxEgressCrossAccountSpacingMs:
		p.EgressCrossAccountSpacingMs = maxEgressCrossAccountSpacingMs
	}

	switch {
	case p.WarmupStage0Hours <= 0:
		p.WarmupStage0Hours = defaultWarmupStage0Hours
	case p.WarmupStage0Hours < minWarmupStage0Hours:
		p.WarmupStage0Hours = minWarmupStage0Hours
	case p.WarmupStage0Hours > maxWarmupStage0Hours:
		p.WarmupStage0Hours = maxWarmupStage0Hours
	}

	switch {
	case p.WarmupStage0HourlyLimit <= 0:
		p.WarmupStage0HourlyLimit = defaultWarmupStage0HourlyLimit
	case p.WarmupStage0HourlyLimit < minWarmupHourlyLimit:
		p.WarmupStage0HourlyLimit = minWarmupHourlyLimit
	case p.WarmupStage0HourlyLimit > maxWarmupHourlyLimit:
		p.WarmupStage0HourlyLimit = maxWarmupHourlyLimit
	}

	switch {
	case p.WarmupStage1Hours <= 0:
		p.WarmupStage1Hours = defaultWarmupStage1Hours
	case p.WarmupStage1Hours < minWarmupStage1Hours:
		p.WarmupStage1Hours = minWarmupStage1Hours
	case p.WarmupStage1Hours > maxWarmupStage1Hours:
		p.WarmupStage1Hours = maxWarmupStage1Hours
	}
	if p.WarmupStage1Hours <= p.WarmupStage0Hours {
		p.WarmupStage1Hours = p.WarmupStage0Hours + 24
		if p.WarmupStage1Hours > maxWarmupStage1Hours {
			p.WarmupStage1Hours = maxWarmupStage1Hours
		}
	}

	switch {
	case p.WarmupStage1HourlyLimit <= 0:
		p.WarmupStage1HourlyLimit = defaultWarmupStage1HourlyLimit
	case p.WarmupStage1HourlyLimit < minWarmupHourlyLimit:
		p.WarmupStage1HourlyLimit = minWarmupHourlyLimit
	case p.WarmupStage1HourlyLimit > maxWarmupHourlyLimit:
		p.WarmupStage1HourlyLimit = maxWarmupHourlyLimit
	}
	if p.WarmupStage1HourlyLimit < p.WarmupStage0HourlyLimit {
		p.WarmupStage1HourlyLimit = p.WarmupStage0HourlyLimit
	}

	switch {
	case p.ReprovisionDailyLimit <= 0:
		p.ReprovisionDailyLimit = defaultReprovisionDailyLimit
	case p.ReprovisionDailyLimit < minReprovisionDailyLimit:
		p.ReprovisionDailyLimit = minReprovisionDailyLimit
	case p.ReprovisionDailyLimit > maxReprovisionDailyLimit:
		p.ReprovisionDailyLimit = maxReprovisionDailyLimit
	}

	return p
}

type AccountRiskState struct {
	AccountID         int64      `json:"account_id"`
	State             string     `json:"state"`
	ReasonCode        string     `json:"reason_code"`
	ReasonDetail      string     `json:"reason_detail"`
	EgressFingerprint string     `json:"egress_fingerprint"`
	Region            string     `json:"region"`
	RiskScore         int        `json:"risk_score"`
	FrozenUntil       *time.Time `json:"frozen_until"`
	AutoDisabled      bool       `json:"auto_disabled"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

func (s AccountRiskState) IsFrozen(now time.Time) bool {
	if s.State == "" || s.State == RiskStateHealthy {
		return false
	}
	if s.FrozenUntil == nil {
		return true
	}
	return now.Before(*s.FrozenUntil)
}

type ProxyEgressProfile struct {
	AccountID        int64     `json:"account_id,omitempty"`
	RouteFingerprint string    `json:"route_fingerprint,omitempty"`
	ExitIP           string    `json:"exit_ip"`
	ExitSubnet24     string    `json:"exit_subnet24"`
	CountryCode      string    `json:"country_code"`
	RegionName       string    `json:"region_name"`
	City             string    `json:"city"`
	Timezone         string    `json:"timezone"`
	ASN              string    `json:"asn"`
	ASOrg            string    `json:"as_org"`
	IPType           string    `json:"ip_type"`
	MatchStatus      string    `json:"match_status"`
	MatchDetail      string    `json:"match_detail"`
	ProbedAt         time.Time `json:"probed_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// ProxyEgressProfileGuard 描述条件落库代理出口画像时必须保持未变的账号代理配置快照。
type ProxyEgressProfileGuard struct {
	RequireAccountEnabled bool
	ProxyEnabled          bool
	ProxyRevision         int64
	EndpointCiphertext    string
	UpstreamCiphertext    string
}

type AccountWarmupStatus struct {
	AccountID    int64      `json:"account_id"`
	Stage        int        `json:"stage"`
	StageLabel   string     `json:"stage_label"`
	TrustedSince *time.Time `json:"trusted_since"`
	AgeHours     float64    `json:"age_hours"`
	HourlyLimit  int        `json:"hourly_limit"`
	Exempt       bool       `json:"exempt"`
	ExemptReason string     `json:"exempt_reason"`
}

type AccountWarmupExemption struct {
	AccountID int64     `json:"account_id"`
	Exempt    bool      `json:"exempt"`
	Reason    string    `json:"reason"`
	UpdatedBy string    `json:"updated_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

type EgressBreakerPersistedState struct {
	EgressKey            string     `json:"egress_key"`
	StateJSON            string     `json:"state_json"`
	OpenUntil            *time.Time `json:"open_until"`
	TrippedByRisk        bool       `json:"tripped_by_risk"`
	AffectedAccountCount int        `json:"affected_account_count"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

type AccountAntiBanEvent struct {
	ID        int64     `json:"id"`
	AccountID int64     `json:"account_id"`
	Kind      string    `json:"kind"`
	Reason    string    `json:"reason"`
	Detail    string    `json:"detail"`
	EgressKey string    `json:"egress_key"`
	CreatedAt time.Time `json:"created_at"`
}

type TrustedPhoneObservation struct {
	Fingerprint      string `json:"fingerprint"`
	DialCode         string `json:"dial_code"`
	LastDigits       string `json:"last_digits"`
	MaskedSample     string `json:"masked_sample"`
	MaskedNormalized string `json:"masked_normalized"`
}

type TrustedPhoneSnapshot struct {
	AccountID       int64                     `json:"account_id"`
	AccountIdentity string                    `json:"account_identity"`
	Source          string                    `json:"source"`
	Phones          []TrustedPhoneObservation `json:"phones"`
	ObservedAt      time.Time                 `json:"observed_at"`
}

type TrustedPhoneCluster struct {
	Fingerprint   string    `json:"fingerprint"`
	DialCode      string    `json:"dial_code"`
	LastDigits    string    `json:"last_digits"`
	MaskedSample  string    `json:"masked_sample"`
	AccountIDs    []int64   `json:"account_ids"`
	AccountEmails []string  `json:"account_emails"`
	Sources       []string  `json:"sources"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	Severity      string    `json:"severity"`
	IsCandidate   bool      `json:"is_candidate"`
}

type EgressClusterRisk struct {
	EgressKey     string   `json:"egress_key"`
	ExitIP        string   `json:"exit_ip"`
	Subnet24      string   `json:"subnet24"`
	CountryCode   string   `json:"country_code"`
	IPType        string   `json:"ip_type"`
	IsDirect      bool     `json:"is_direct"`
	AccountCount  int      `json:"account_count"`
	AccountIDs    []int64  `json:"account_ids"`
	AccountEmails []string `json:"account_emails"`
	Severity      string   `json:"severity"`
}

type GeoMismatchRisk struct {
	AccountID      int64  `json:"account_id"`
	Email          string `json:"email"`
	AccountRegion  string `json:"account_region"`
	AccountCountry string `json:"account_country"`
	ExitIP         string `json:"exit_ip"`
	ExitCountry    string `json:"exit_country"`
	ExitTimezone   string `json:"exit_timezone"`
	IPType         string `json:"ip_type"`
	ASOrg          string `json:"as_org"`
	MatchStatus    string `json:"match_status"`
	MatchDetail    string `json:"match_detail"`
}

type ReprovisionAlert struct {
	AccountID  int64     `json:"account_id"`
	Email      string    `json:"email"`
	Count7d    int       `json:"count_7d"`
	Count24h   int       `json:"count_24h"`
	LastReason string    `json:"last_reason"`
	LastAt     time.Time `json:"last_at"`
	Severity   string    `json:"severity"`
}

type FamilyContagionRisk struct {
	OrganizerID         int64      `json:"organizer_id"`
	OrganizerEmail      string     `json:"organizer_email"`
	FrozenMemberIDs     []int64    `json:"frozen_member_ids"`
	FrozenMemberEmails  []string   `json:"frozen_member_emails"`
	BlastRadiusCount    int        `json:"blast_radius_count"`
	Severity            string     `json:"severity"`
	ObserveUntil        *time.Time `json:"observe_until,omitempty"`
	ObservingAccountIDs []int64    `json:"observing_account_ids,omitempty"`
	ObserveReason       string     `json:"observe_reason,omitempty"`
}

type HardwareClusterRisk struct {
	HardwareKey   string   `json:"hardware_key"`
	Kind          string   `json:"kind"`
	AccountCount  int      `json:"account_count"`
	AccountIDs    []int64  `json:"account_ids"`
	AccountEmails []string `json:"account_emails"`
	Severity      string   `json:"severity"`
}

type SensitiveVelocityAlert struct {
	AccountID int64     `json:"account_id"`
	Email     string    `json:"email"`
	OpKind    string    `json:"op_kind"`
	Count24h  int       `json:"count_24h"`
	LastAt    time.Time `json:"last_at"`
	Severity  string    `json:"severity"`
}

type WarmupSummary struct {
	Stage0Count int `json:"stage0_count"`
	Stage1Count int `json:"stage1_count"`
	Stage2Count int `json:"stage2_count"`
	ExemptCount int `json:"exempt_count"`
}

type AntiBanRiskGraph struct {
	GeneratedAt          time.Time                `json:"generated_at"`
	EgressClusters       []EgressClusterRisk      `json:"egress_clusters"`
	SubnetClusters       []EgressClusterRisk      `json:"subnet_clusters"`
	GeoMismatches        []GeoMismatchRisk        `json:"geo_mismatches"`
	ReprovisionAlerts    []ReprovisionAlert       `json:"reprovision_alerts"`
	FamilyContagion      []FamilyContagionRisk    `json:"family_contagion"`
	HardwareClusters     []HardwareClusterRisk    `json:"hardware_clusters"`
	VelocityAlerts       []SensitiveVelocityAlert `json:"velocity_alerts"`
	TrustedPhoneClusters []TrustedPhoneCluster    `json:"trusted_phone_clusters"`
	WarmupSummary        WarmupSummary            `json:"warmup_summary"`
}
