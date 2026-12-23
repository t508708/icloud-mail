package apple

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

type (
	FidelityDimension string
	FidelityGrade     string
	FidelitySeverity  string
	ChannelKind       string
	HandshakeStepKind string
)

const (
	DimensionIdentityPersona         FidelityDimension = "identity_persona"
	DimensionHandshakeSequence       FidelityDimension = "handshake_sequence"
	DimensionCadenceNaturalness      FidelityDimension = "cadence_naturalness"
	DimensionDirectoryReconciliation FidelityDimension = "directory_reconciliation"

	WeightIdentityPersona         = 30
	WeightHandshakeSequence       = 25
	WeightCadenceNaturalness      = 25
	WeightDirectoryReconciliation = 20

	GradeAuthentic FidelityGrade = "authentic" // Score >= 85
	GradeDrifting  FidelityGrade = "drifting"  // Score 65..84
	GradeDegraded  FidelityGrade = "degraded"  // Score < 65

	SeverityInfo     FidelitySeverity = "info"
	SeverityWarning  FidelitySeverity = "warning"
	SeverityCritical FidelitySeverity = "critical"

	PacingNormal        = 1.0
	PacingMildSlowdown  = 1.5
	PacingHeavySlowdown = 2.5
	PacingPauseCreation = 0.0

	// Evaluator-only cadence sample bounds for device fidelity scoring.
	// Runtime native session keepalive uses its own 24h validation baseline
	// rather than these fidelity-suite assessment thresholds.
	MinProactiveRenewalWindow        = 6*time.Hour + 30*time.Minute
	MaxProactiveRenewalWindow        = 7 * time.Hour
	DefaultMinSafeHeartbeatInterval  = 45 * time.Second
	DefaultMaxDirectorySnapshotAge   = 30 * time.Minute
	MechanicalHeartbeatCVThreshold   = 0.02
	LowEntropyHeartbeatCVThreshold   = 0.05
	CriticalDirectoryDriftThreshold  = 0.10
	CriticalSymmetricDiffCountCutoff = 3

	ChannelGSA       ChannelKind = "gsa"
	ChannelGrandSlam ChannelKind = "grandslam"
	ChannelWeb       ChannelKind = "web"
	ChannelAnisette  ChannelKind = "anisette"

	StepBootstrap    HandshakeStepKind = "bootstrap"
	StepSRPGSA       HandshakeStepKind = "srp_gsa"
	StepTrusted2FA   HandshakeStepKind = "trusted_2fa"
	StepGrandSlamWeb HandshakeStepKind = "grandslam_web"
	StepJitterRenew  HandshakeStepKind = "jitter_renewal"
	StepBusinessAPI  HandshakeStepKind = "business_api"

	CodeIdentityMissingDeviceID          = "IDENTITY_MISSING_DEVICE_ID"
	CodeIdentityMissingSerial            = "IDENTITY_MISSING_SERIAL"
	CodeIdentityGenerationNotActive      = "IDENTITY_GENERATION_NOT_ACTIVE"
	CodeIdentityUnexpectedDeviceRotation = "IDENTITY_UNEXPECTED_DEVICE_ROTATION"
	CodeIdentityChannelDeviceMismatch    = "IDENTITY_CHANNEL_DEVICE_MISMATCH"
	CodePersonaIncompleteHardwareSpec    = "PERSONA_INCOMPLETE_HARDWARE_SPEC"
	CodePersonaImpossibleModelOSCombo    = "PERSONA_IMPOSSIBLE_MODEL_OS_COMBO"
	CodePersonaOSBuildMismatch           = "PERSONA_OS_BUILD_MISMATCH"
	CodePersonaNoChannelObservations     = "PERSONA_NO_CHANNEL_OBSERVATIONS"
	CodePersonaClientInfoMismatch        = "PERSONA_CLIENT_INFO_MISMATCH"
	CodePersonaNativeUADarwinMismatch    = "PERSONA_NATIVE_UA_DARWIN_MISMATCH"
	CodePersonaWebUAPlatformMismatch     = "PERSONA_WEB_UA_PLATFORM_MISMATCH"
	CodePersonaWebUAOSMismatch           = "PERSONA_WEB_UA_OS_MISMATCH"
	CodePersonaWebFDInfoEmpty            = "PERSONA_WEB_FD_INFO_EMPTY"
	CodePersonaWebFDInfoMismatch         = "PERSONA_WEB_FD_INFO_MISMATCH"
	CodePersonaInvalidTimezone           = "PERSONA_INVALID_TIMEZONE"
	CodePersonaRegionConflict            = "PERSONA_REGION_CONFLICT"
	CodePersonaTimezoneConflict          = "PERSONA_TIMEZONE_CONFLICT"
	CodePersonaLanguageConflict          = "PERSONA_LANGUAGE_CONFLICT"

	CodeHandshakeEmptyTrace               = "HANDSHAKE_EMPTY_TRACE"
	CodeHandshakeTimestampRegression      = "HANDSHAKE_TIMESTAMP_REGRESSION"
	CodeHandshakeOutOfOrder               = "HANDSHAKE_OUT_OF_ORDER"
	CodeHandshakeMissingAnisette          = "HANDSHAKE_MISSING_ANISETTE"
	CodeHandshakeUnverified2FABusiness    = "HANDSHAKE_UNVERIFIED_2FA_BUSINESS_CALL"
	CodeHandshakeProactiveRenewNonLocal2F = "HANDSHAKE_PROACTIVE_RENEW_NON_LOCAL_2FA"
	CodeHandshakeIncompleteEstablishment  = "HANDSHAKE_INCOMPLETE_ESTABLISHMENT"

	CodeCadenceNoRenewalSamples       = "CADENCE_NO_RENEWAL_SAMPLES"
	CodeCadenceRenewalOutsideWindow   = "CADENCE_RENEWAL_OUTSIDE_WINDOW"
	CodeCadenceNoHeartbeatSamples     = "CADENCE_NO_HEARTBEAT_SAMPLES"
	CodeCadenceInvalidInterval        = "CADENCE_INVALID_INTERVAL"
	CodeCadenceMinSpacingViolation    = "CADENCE_MIN_SPACING_VIOLATION"
	CodeCadenceMechanicalInterval     = "CADENCE_MECHANICAL_INTERVAL"
	CodeCadenceLowEntropyJitter       = "CADENCE_LOW_ENTROPY_JITTER"
	CodeCadenceInsufficientHeartbeats = "CADENCE_INSUFFICIENT_HEARTBEAT_SAMPLES"

	CodeDirectorySymmetricDrift     = "DIRECTORY_SYMMETRIC_DRIFT"
	CodeDirectoryStateMismatch      = "DIRECTORY_STATE_MISMATCH"
	CodeDirectorySnapshotMissing    = "DIRECTORY_SNAPSHOT_MISSING"
	CodeDirectorySnapshotFutureSkew = "DIRECTORY_SNAPSHOT_FUTURE_SKEW"
	CodeDirectorySnapshotStale      = "DIRECTORY_SNAPSHOT_STALE"
)

var (
	reMMEClientInfo = regexp.MustCompile(`(?i)<([^>]+)>\s*<(?:mac os x|macos);([^;>]+);([^>]+)>`)
	reWebMacOS      = regexp.MustCompile(`(?:Mac )?OS X (\d+(?:[._]\d+)?)`)
	reDarwinMajor   = regexp.MustCompile(`Darwin/(\d+)`)
	reBuildMajor    = regexp.MustCompile(`^(\d+)`)
	reVerMajMin     = regexp.MustCompile(`^([1-9]\d*)(?:[._](\d+))?`)
	reBadWebUA      = regexp.MustCompile(`(?i)windows|iphone|android|go-http-client|python|curl/`)
)

type (
	HardwareSpec struct {
		PresetID        string `json:"preset_id,omitempty"`
		ModelIdentifier string `json:"model_identifier"`
		BoardID         string `json:"board_id,omitempty"`
		OSVersion       string `json:"os_version"`
		OSBuild         string `json:"os_build"`
	}
	DeviceIdentitySpec struct {
		UDID                       string       `json:"udid"`
		DeviceID                   string       `json:"device_id"`
		PreviousDeviceID           string       `json:"previous_device_id,omitempty"`
		ExplicitGenerationRotation bool         `json:"explicit_generation_rotation,omitempty"`
		GenerationStatus           string       `json:"generation_status,omitempty"`
		SerialNumber               string       `json:"serial_number"`
		ExpectedRegion             Region       `json:"expected_region"`
		ExpectedTimezone           string       `json:"expected_timezone"`
		ExpectedLanguage           string       `json:"expected_language"`
		Hardware                   HardwareSpec `json:"hardware"`
	}
	ChannelPersonaObservation struct {
		Channel      ChannelKind `json:"channel"`
		UDID         string      `json:"udid,omitempty"`
		DeviceID     string      `json:"device_id,omitempty"`
		SerialNumber string      `json:"serial_number,omitempty"`
		ClientInfo   string      `json:"client_info,omitempty"`
		UserAgent    string      `json:"user_agent,omitempty"`
		Region       string      `json:"region,omitempty"`
		Timezone     string      `json:"timezone,omitempty"`
		Language     string      `json:"language,omitempty"`
		Locale       string      `json:"locale,omitempty"`
		Partition    string      `json:"partition,omitempty"`
	}
	HandshakeEvent struct {
		Step              HandshakeStepKind `json:"step"`
		At                time.Time         `json:"at,omitempty"`
		Channel           ChannelKind       `json:"channel,omitempty"`
		AnisettePresent   bool              `json:"anisette_present"`
		TwoFactorRequired bool              `json:"two_factor_required,omitempty"`
		ReuseGSATrust     bool              `json:"reuse_gsa_trust,omitempty"`
		Succeeded         bool              `json:"succeeded"`
	}
	HandshakeTraceInput struct {
		Events     []HandshakeEvent `json:"events"`
		CodeSource string           `json:"code_source,omitempty"`
	}
	CadenceInput struct {
		NativeRenewalAges   []time.Duration `json:"native_renewal_ages,omitempty"`
		HeartbeatIntervals  []time.Duration `json:"heartbeat_intervals,omitempty"`
		HeartbeatTimestamps []time.Time     `json:"heartbeat_timestamps,omitempty"`
		MinSafeInterval     time.Duration   `json:"min_safe_interval,omitempty"`
	}
	DirectoryReconciliationInput struct {
		NativeAliases    []Alias       `json:"native_aliases"`
		WebAliases       []Alias       `json:"web_aliases"`
		SnapshotSyncedAt time.Time     `json:"snapshot_synced_at"`
		MaxSnapshotAge   time.Duration `json:"max_snapshot_age,omitempty"`
	}
	DeviceFidelityInput struct {
		AccountID   int64                        `json:"account_id"`
		EvaluatedAt time.Time                    `json:"evaluated_at,omitempty"`
		Identity    DeviceIdentitySpec           `json:"identity"`
		Channels    []ChannelPersonaObservation  `json:"channels"`
		Handshake   HandshakeTraceInput          `json:"handshake"`
		Cadence     CadenceInput                 `json:"cadence"`
		Directory   DirectoryReconciliationInput `json:"directory"`
	}
	FidelityFinding struct {
		Dimension FidelityDimension `json:"dimension"`
		Code      string            `json:"code"`
		Severity  FidelitySeverity  `json:"severity"`
		Penalty   int               `json:"penalty"`
		Detail    string            `json:"detail"`
	}
	CadenceMetrics struct {
		RenewalSampleCount   int           `json:"renewal_sample_count"`
		RenewalInWindowCount int           `json:"renewal_in_window_count"`
		RenewalInWindowRatio float64       `json:"renewal_in_window_ratio"`
		HeartbeatSampleCount int           `json:"heartbeat_sample_count"`
		HeartbeatMean        time.Duration `json:"heartbeat_mean"`
		HeartbeatStdDev      time.Duration `json:"heartbeat_std_dev"`
		HeartbeatCV          float64       `json:"heartbeat_cv"`
		MinHeartbeatInterval time.Duration `json:"min_heartbeat_interval"`
	}
	DirectoryMetrics struct {
		NativeCount           int           `json:"native_count"`
		WebCount              int           `json:"web_count"`
		UnionCount            int           `json:"union_count"`
		IntersectionCount     int           `json:"intersection_count"`
		SymmetricDiffCount    int           `json:"symmetric_diff_count"`
		NativeOnlyAddresses   []string      `json:"native_only_addresses,omitempty"`
		WebOnlyAddresses      []string      `json:"web_only_addresses,omitempty"`
		MetadataMismatchCount int           `json:"metadata_mismatch_count"`
		DriftRate             float64       `json:"drift_rate"`
		SnapshotAge           time.Duration `json:"snapshot_age"`
	}
	DeviceFidelityReport struct {
		AccountID                   int64             `json:"account_id"`
		DeviceID                    string            `json:"device_id"`
		EvaluatedAt                 time.Time         `json:"evaluated_at"`
		Score                       int               `json:"score"`
		Grade                       FidelityGrade     `json:"grade"`
		IdentityScore               int               `json:"identity_score"`
		HandshakeScore              int               `json:"handshake_score"`
		CadenceScore                int               `json:"cadence_score"`
		DirectoryScore              int               `json:"directory_score"`
		RecommendedPacingMultiplier float64           `json:"recommended_pacing_multiplier"`
		AlertRequired               bool              `json:"alert_required"`
		Findings                    []FidelityFinding `json:"findings"`
		CadenceMetrics              CadenceMetrics    `json:"cadence_metrics"`
		DirectoryMetrics            DirectoryMetrics  `json:"directory_metrics"`
	}
	FleetFidelitySummary struct {
		TotalDevices                     int            `json:"total_devices"`
		AverageScore                     float64        `json:"average_score"`
		MinScore                         int            `json:"min_score"`
		MaxScore                         int            `json:"max_score"`
		AuthenticCount                   int            `json:"authentic_count"`
		DriftingCount                    int            `json:"drifting_count"`
		DegradedCount                    int            `json:"degraded_count"`
		AlertCount                       int            `json:"alert_count"`
		PausedCreationCount              int            `json:"paused_creation_count"`
		ThrottledCount                   int            `json:"throttled_count"`
		RecommendedFleetPacingMultiplier float64        `json:"recommended_fleet_pacing_multiplier"`
		FindingCounts                    map[string]int `json:"finding_counts"`
	}
)

// EvaluateDeviceFidelity runs the 4-dimension (30/25/25/20) consistency and naturalness suite.
func EvaluateDeviceFidelity(in DeviceFidelityInput) DeviceFidelityReport {
	now := pick(!in.EvaluatedAt.IsZero(), in.EvaluatedAt, time.Now().UTC())
	idScore, idFindings := evaluateIdentityPersona(in.Identity, in.Channels, now)
	hsScore, hsFindings := evaluateHandshakeSequence(in.Handshake)
	cadScore, cadMetrics, cadFindings := evaluateCadenceNaturalness(in.Cadence)
	dirScore, dirMetrics, dirFindings := evaluateDirectoryReconciliation(in.Directory, now)

	findings := make([]FidelityFinding, 0, len(idFindings)+len(hsFindings)+len(cadFindings)+len(dirFindings))
	findings = append(append(append(append(findings, idFindings...), hsFindings...), cadFindings...), dirFindings...)

	total := max(0, min(100, idScore+hsScore+cadScore+dirScore))
	grade := pick(total >= 85, GradeAuthentic, pick(total >= 65, GradeDrifting, GradeDegraded))
	pacing, alert := decidePacingAndAlert(total, grade, findings)
	devID := pick(strings.TrimSpace(in.Identity.DeviceID) != "", strings.TrimSpace(in.Identity.DeviceID), strings.TrimSpace(in.Identity.UDID))

	return DeviceFidelityReport{
		AccountID: in.AccountID, DeviceID: devID, EvaluatedAt: now, Score: total, Grade: grade,
		IdentityScore: idScore, HandshakeScore: hsScore, CadenceScore: cadScore, DirectoryScore: dirScore,
		RecommendedPacingMultiplier: pacing, AlertRequired: alert, Findings: findings,
		CadenceMetrics: cadMetrics, DirectoryMetrics: dirMetrics,
	}
}

// SummarizeFleetFidelity computes fleet-wide posture metrics from individual device reports.
func SummarizeFleetFidelity(reports []DeviceFidelityReport) FleetFidelitySummary {
	s := FleetFidelitySummary{FindingCounts: make(map[string]int), RecommendedFleetPacingMultiplier: PacingNormal}
	if len(reports) == 0 {
		return s
	}
	s.TotalDevices, s.MinScore, s.MaxScore = len(reports), reports[0].Score, reports[0].Score
	sumScore, maxSlow := 0, PacingNormal
	for _, r := range reports {
		sumScore += r.Score
		s.MinScore, s.MaxScore = min(s.MinScore, r.Score), max(s.MaxScore, r.Score)
		switch r.Grade {
		case GradeAuthentic:
			s.AuthenticCount++
		case GradeDrifting:
			s.DriftingCount++
		default:
			s.DegradedCount++
		}
		if r.AlertRequired {
			s.AlertCount++
		}
		if r.RecommendedPacingMultiplier == PacingPauseCreation {
			s.PausedCreationCount++
		} else if r.RecommendedPacingMultiplier > PacingNormal {
			s.ThrottledCount++
			maxSlow = max(maxSlow, r.RecommendedPacingMultiplier)
		}
		for _, f := range r.Findings {
			s.FindingCounts[f.Code]++
		}
	}
	s.AverageScore = math.Round((float64(sumScore)/float64(len(reports)))*100) / 100
	switch {
	case s.PausedCreationCount*2 >= len(reports) || s.AverageScore < 50:
		s.RecommendedFleetPacingMultiplier = PacingPauseCreation
	case s.DegradedCount > 0 || s.PausedCreationCount > 0:
		s.RecommendedFleetPacingMultiplier = PacingHeavySlowdown
	case s.DriftingCount > 0 || maxSlow > PacingNormal:
		s.RecommendedFleetPacingMultiplier = max(PacingMildSlowdown, maxSlow)
	}
	return s
}

func decidePacingAndAlert(score int, grade FidelityGrade, findings []FidelityFinding) (float64, bool) {
	criticals, pauseBlocker, needsSlow := 0, score < 50, false
	for _, f := range findings {
		if f.Severity == SeverityCritical {
			criticals++
		}
		switch f.Code {
		case CodeHandshakeUnverified2FABusiness, CodeIdentityUnexpectedDeviceRotation, CodeIdentityMissingDeviceID:
			pauseBlocker = true
		case CodeCadenceMechanicalInterval, CodeCadenceLowEntropyJitter, CodeCadenceMinSpacingViolation, CodeDirectorySymmetricDrift:
			needsSlow = true
		}
	}
	switch {
	case pauseBlocker:
		return PacingPauseCreation, true
	case score < 75 || criticals >= 2:
		return PacingHeavySlowdown, true
	case grade == GradeDrifting || needsSlow:
		return PacingMildSlowdown, criticals > 0 || grade == GradeDegraded
	default:
		return PacingNormal, criticals > 0
	}
}

func evaluateIdentityPersona(spec DeviceIdentitySpec, channels []ChannelPersonaObservation, now time.Time) (int, []FidelityFinding) {
	c := newCollector(DimensionIdentityPersona, WeightIdentityPersona)
	udid, devID := strings.TrimSpace(spec.UDID), strings.TrimSpace(spec.DeviceID)
	prevID, serial, st := strings.TrimSpace(spec.PreviousDeviceID), strings.TrimSpace(spec.SerialNumber), strings.TrimSpace(spec.GenerationStatus)

	c.addIf(udid == "" && devID == "", CodeIdentityMissingDeviceID, SeverityCritical, 12, "persisted virtual device lacks both UDID and DeviceID")
	c.addIf(serial == "", CodeIdentityMissingSerial, SeverityWarning, 4, "persisted virtual device lacks SerialNumber")
	c.addIf(st != "" && !strings.EqualFold(st, "active"), CodeIdentityGenerationNotActive, SeverityCritical, 10, fmt.Sprintf("device generation status is %q instead of active", st))
	c.addIf(prevID != "" && devID != "" && !strings.EqualFold(prevID, devID) && !spec.ExplicitGenerationRotation,
		CodeIdentityUnexpectedDeviceRotation, SeverityCritical, 15, fmt.Sprintf("DeviceID mutated from %q to %q without explicit generation rotation", prevID, devID))

	model, osVer, osBuild := strings.TrimSpace(spec.Hardware.ModelIdentifier), strings.TrimSpace(spec.Hardware.OSVersion), strings.TrimSpace(spec.Hardware.OSBuild)
	osMajor, osMinor, hasOS := parseVersionMajorMinor(osVer)
	if model == "" || osVer == "" {
		c.add(CodePersonaIncompleteHardwareSpec, SeverityWarning, 6, "hardware profile is missing ModelIdentifier or OSVersion")
	} else if hasOS {
		minMaj := minMacOSMajorForModel(model)
		c.addIf(osMajor < minMaj, CodePersonaImpossibleModelOSCombo, SeverityCritical, 10, fmt.Sprintf("model %s requires macOS >= %d, got %s", model, minMaj, osVer))
		c.addIf(osBuild != "" && !osBuildMatchesVersion(osMajor, osMinor, osBuild), CodePersonaOSBuildMismatch, SeverityWarning, 6, fmt.Sprintf("OSBuild %s does not match macOS %s", osBuild, osVer))
	}
	if len(channels) == 0 {
		c.add(CodePersonaNoChannelObservations, SeverityWarning, 8, "no GSA/GrandSlam/Web/Anisette channel persona observations supplied")
		return c.score(), c.findings
	}

	expRegion, expLang := normalizePersonaRegion(string(spec.ExpectedRegion)), normalizePrimaryLang(spec.ExpectedLanguage)
	expTZ, expTZValid := normalizeTimezoneName(spec.ExpectedTimezone)
	c.addIf(strings.TrimSpace(spec.ExpectedTimezone) != "" && !expTZValid, CodePersonaInvalidTimezone, SeverityWarning, 6, fmt.Sprintf("invalid expected timezone %q", spec.ExpectedTimezone))
	seenReg, seenTZ, seenLang := map[Region]bool{}, map[string]bool{}, map[string]bool{}
	regConflict, tzConflict, langConflict := false, false, false

	for _, ch := range channels {
		devMismatch := (devID != "" && ch.DeviceID != "" && !strings.EqualFold(devID, strings.TrimSpace(ch.DeviceID))) ||
			(udid != "" && ch.UDID != "" && !strings.EqualFold(udid, strings.TrimSpace(ch.UDID))) ||
			(serial != "" && ch.SerialNumber != "" && !strings.EqualFold(serial, strings.TrimSpace(ch.SerialNumber)))
		c.addOnceIf(devMismatch, CodeIdentityChannelDeviceMismatch, SeverityCritical, 12, fmt.Sprintf("channel %s reported device identifier/serial inconsistent with frozen generation", ch.Channel))

		if r := normalizePersonaRegion(ch.Region); r != "" {
			p := strings.TrimSpace(ch.Partition)
			regConflict = regConflict || (expRegion != "" && r != expRegion) || (len(seenReg) > 0 && !seenReg[r]) ||
				(p != "" && ((r == RegionChina && p != "1") || (r == RegionGlobal && p != "0")))
			seenReg[r] = true
		}
		if rawTZ := strings.TrimSpace(ch.Timezone); rawTZ != "" {
			if tz, ok := normalizeTimezoneName(rawTZ); !ok {
				c.add(CodePersonaInvalidTimezone, SeverityWarning, 6, fmt.Sprintf("channel %s reported invalid timezone %q", ch.Channel, rawTZ))
			} else {
				tzConflict = tzConflict || (expTZ != "" && tz != expTZ) || (len(seenTZ) > 0 && !seenTZ[tz])
				seenTZ[tz] = true
			}
		}
		if lt := pick(strings.TrimSpace(ch.Language) != "", normalizePrimaryLang(ch.Language), normalizePrimaryLang(ch.Locale)); lt != "" {
			langConflict = langConflict || (expLang != "" && !sameLanguageFamily(expLang, lt))
			for prevL := range seenLang {
				langConflict = langConflict || !sameLanguageFamily(prevL, lt)
			}
			seenLang[lt] = true
		}
		evaluateChannelUAFingerprint(c, ch, model, osVer, osBuild, osMajor, osMinor, hasOS, expTZ, now)
	}
	c.addIf(regConflict, CodePersonaRegionConflict, SeverityCritical, 10, "region or partition conflicts across GSA/GrandSlam/Web/Anisette channels")
	c.addIf(tzConflict, CodePersonaTimezoneConflict, SeverityCritical, 10, "timezone conflicts across GSA/GrandSlam/Web/Anisette channels")
	c.addIf(langConflict, CodePersonaLanguageConflict, SeverityWarning, 8, "Accept-Language / locale conflicts across GSA/GrandSlam/Web/Anisette channels")
	return c.score(), c.findings
}

func evaluateHandshakeSequence(trace HandshakeTraceInput) (int, []FidelityFinding) {
	c := newCollector(DimensionHandshakeSequence, WeightHandshakeSequence)
	if len(trace.Events) == 0 {
		c.add(CodeHandshakeEmptyTrace, SeverityWarning, 10, "no session establishment or renewal handshake events recorded")
		return c.score(), c.findings
	}
	var lastAt time.Time
	bootstrapped, srpAuth, twoFactorPending, established := false, false, false, false
	codeSource := strings.ToLower(strings.TrimSpace(trace.CodeSource))

	for idx, ev := range trace.Events {
		if !ev.At.IsZero() {
			c.addOnceIf(!lastAt.IsZero() && ev.At.Before(lastAt), CodeHandshakeTimestampRegression, SeverityWarning, 5,
				fmt.Sprintf("handshake step[%d] %s timestamp regressed before prior step", idx, ev.Step))
			lastAt = ev.At
		}
		needsAnisette := ev.Step == StepSRPGSA || ev.Step == StepTrusted2FA ||
			(ev.Step == StepJitterRenew && ev.Channel != ChannelWeb) ||
			ev.Channel == ChannelGSA || ev.Channel == ChannelGrandSlam || ev.Channel == ChannelAnisette
		c.addOnceIf(needsAnisette && !ev.AnisettePresent, CodeHandshakeMissingAnisette, SeverityCritical, 10,
			fmt.Sprintf("step[%d] %s executed without Anisette machine headers", idx, ev.Step))

		switch ev.Step {
		case StepBootstrap:
			bootstrapped, srpAuth, twoFactorPending, established = ev.Succeeded, false, false, false
		case StepSRPGSA:
			established = false
			c.addOnceIf(!bootstrapped, CodeHandshakeOutOfOrder, SeverityCritical, 12, fmt.Sprintf("step[%d] srp_gsa executed before bootstrap", idx))
			srpAuth = bootstrapped && ev.Succeeded
			twoFactorPending = srpAuth && ev.TwoFactorRequired && !ev.ReuseGSATrust
		case StepTrusted2FA:
			established = false
			c.addOnceIf(!srpAuth, CodeHandshakeOutOfOrder, SeverityCritical, 12, fmt.Sprintf("step[%d] trusted_2fa executed before successful srp_gsa", idx))
			twoFactorPending = twoFactorPending && !ev.Succeeded
		case StepGrandSlamWeb:
			established = false
			if twoFactorPending {
				c.addOnceIf(true, CodeHandshakeUnverified2FABusiness, SeverityCritical, 15, fmt.Sprintf("step[%d] grandslam_web invoked while 2FA challenge is still unverified", idx))
			} else if !bootstrapped || !srpAuth {
				c.addOnceIf(true, CodeHandshakeOutOfOrder, SeverityCritical, 12, fmt.Sprintf("step[%d] grandslam_web executed before bootstrap -> srp_gsa", idx))
			} else if ev.Succeeded {
				established = true
			}
		case StepJitterRenew, StepBusinessAPI:
			if twoFactorPending {
				c.addOnceIf(true, CodeHandshakeUnverified2FABusiness, SeverityCritical, 15, fmt.Sprintf("step[%d] %s invoked before completing required 2FA", idx, ev.Step))
			} else {
				c.addOnceIf(!established, CodeHandshakeOutOfOrder, SeverityCritical, 12, fmt.Sprintf("step[%d] %s executed before initial session establishment", idx, ev.Step))
			}
			nonLocal := ev.Step == StepJitterRenew && codeSource != "" && codeSource != "trusted_device_local" && codeSource != "gsa_cookies"
			c.addOnceIf(nonLocal, CodeHandshakeProactiveRenewNonLocal2F, SeverityWarning, 8, fmt.Sprintf("proactive jitter_renewal triggered with non-silent code_source=%q", trace.CodeSource))
			if ev.Step == StepJitterRenew && !ev.Succeeded {
				established = false
			}
		default:
			c.addOnceIf(true, CodeHandshakeOutOfOrder, SeverityWarning, 6, fmt.Sprintf("step[%d] unknown handshake step %q", idx, ev.Step))
		}
	}
	c.addIf(!established && !c.seen[CodeHandshakeOutOfOrder] && !c.seen[CodeHandshakeUnverified2FABusiness],
		CodeHandshakeIncompleteEstablishment, SeverityWarning, 6, "handshake trace did not reach an established session state")
	return c.score(), c.findings
}

func evaluateCadenceNaturalness(in CadenceInput) (int, CadenceMetrics, []FidelityFinding) {
	c := newCollector(DimensionCadenceNaturalness, WeightCadenceNaturalness)
	var m CadenceMetrics
	m.RenewalSampleCount = len(in.NativeRenewalAges)
	if m.RenewalSampleCount == 0 {
		c.add(CodeCadenceNoRenewalSamples, SeverityWarning, 4, "no native proactive renewal age samples supplied")
	} else {
		for _, age := range in.NativeRenewalAges {
			if age >= MinProactiveRenewalWindow && age <= MaxProactiveRenewalWindow {
				m.RenewalInWindowCount++
			}
		}
		m.RenewalInWindowRatio = float64(m.RenewalInWindowCount) / float64(m.RenewalSampleCount)
		if out := m.RenewalSampleCount - m.RenewalInWindowCount; out > 0 {
			c.addTier(CodeCadenceRenewalOutsideWindow, m.RenewalInWindowRatio < 0.5, 12, 6,
				fmt.Sprintf("%d/%d native renewals fell outside the 6h30m~7h00m jitter window", out, m.RenewalSampleCount))
		}
	}

	intervals := append([]time.Duration(nil), in.HeartbeatIntervals...)
	if len(intervals) == 0 && len(in.HeartbeatTimestamps) >= 2 {
		for i := 1; i < len(in.HeartbeatTimestamps); i++ {
			intervals = append(intervals, in.HeartbeatTimestamps[i].Sub(in.HeartbeatTimestamps[i-1]))
		}
	}
	m.HeartbeatSampleCount = len(intervals)
	if len(intervals) == 0 {
		c.add(CodeCadenceNoHeartbeatSamples, SeverityWarning, 6, "no heartbeat or sync interval samples supplied")
		return c.score(), m, c.findings
	}

	minSafe := pick(in.MinSafeInterval > 0, in.MinSafeInterval, DefaultMinSafeHeartbeatInterval)
	valid := make([]float64, 0, len(intervals))
	var minPos time.Duration
	for _, iv := range intervals {
		if iv <= 0 {
			c.addOnceIf(true, CodeCadenceInvalidInterval, SeverityCritical, 10, "heartbeat intervals contain zero or negative durations")
			continue
		}
		if minPos == 0 || iv < minPos {
			minPos = iv
		}
		valid = append(valid, float64(iv))
	}
	if len(valid) == 0 {
		return c.score(), m, c.findings
	}
	m.MinHeartbeatInterval = minPos
	if minPos < minSafe {
		c.addTier(CodeCadenceMinSpacingViolation, minPos < minSafe/3, 12, 7, fmt.Sprintf("minimum heartbeat spacing %s is below safe floor %s", minPos, minSafe))
	}

	var sum, sqDiff float64
	for _, v := range valid {
		sum += v
	}
	mean := sum / float64(len(valid))
	for _, v := range valid {
		d := v - mean
		sqDiff += d * d
	}
	stdDev := math.Sqrt(sqDiff / float64(len(valid)))
	cv := pick(mean > 0, stdDev/mean, 0.0)
	m.HeartbeatMean, m.HeartbeatStdDev = time.Duration(math.Round(mean)), time.Duration(math.Round(stdDev))
	m.HeartbeatCV = math.Round(cv*10000) / 10000

	switch {
	case len(valid) < 3:
		c.add(CodeCadenceInsufficientHeartbeats, SeverityInfo, 3, fmt.Sprintf("only %d heartbeat intervals available; >= 3 required for full CV entropy verification", len(valid)))
	case cv < MechanicalHeartbeatCVThreshold:
		c.add(CodeCadenceMechanicalInterval, SeverityCritical, 18, fmt.Sprintf("heartbeat CV=%.4f (< %.2f) indicates mechanical fixed-interval cron scripting", m.HeartbeatCV, MechanicalHeartbeatCVThreshold))
	case cv < LowEntropyHeartbeatCVThreshold:
		c.add(CodeCadenceLowEntropyJitter, SeverityWarning, 12, fmt.Sprintf("heartbeat CV=%.4f (< %.2f) indicates low-entropy synthetic timing", m.HeartbeatCV, LowEntropyHeartbeatCVThreshold))
	}
	return c.score(), m, c.findings
}

func evaluateDirectoryReconciliation(in DirectoryReconciliationInput, now time.Time) (int, DirectoryMetrics, []FidelityFinding) {
	c := newCollector(DimensionDirectoryReconciliation, WeightDirectoryReconciliation)
	var m DirectoryMetrics
	nativeMap, webMap := indexReconcilableAliases(in.NativeAliases), indexReconcilableAliases(in.WebAliases)
	m.NativeCount, m.WebCount = len(nativeMap), len(webMap)

	for addr, nAlias := range nativeMap {
		wAlias, ok := webMap[addr]
		if !ok {
			m.NativeOnlyAddresses = append(m.NativeOnlyAddresses, addr)
			continue
		}
		m.IntersectionCount++
		nFwd, wFwd := strings.ToLower(strings.TrimSpace(nAlias.ForwardToEmail)), strings.ToLower(strings.TrimSpace(wAlias.ForwardToEmail))
		if nAlias.IsActive != wAlias.IsActive || (nFwd != "" && wFwd != "" && nFwd != wFwd) {
			m.MetadataMismatchCount++
		}
	}
	for addr := range webMap {
		if _, ok := nativeMap[addr]; !ok {
			m.WebOnlyAddresses = append(m.WebOnlyAddresses, addr)
		}
	}
	sort.Strings(m.NativeOnlyAddresses)
	sort.Strings(m.WebOnlyAddresses)

	m.SymmetricDiffCount = len(m.NativeOnlyAddresses) + len(m.WebOnlyAddresses)
	m.UnionCount = m.IntersectionCount + m.SymmetricDiffCount
	if m.UnionCount > 0 {
		m.DriftRate = math.Round((float64(m.SymmetricDiffCount+m.MetadataMismatchCount)/float64(m.UnionCount))*10000) / 10000
	}
	if m.SymmetricDiffCount > 0 {
		crit := m.DriftRate >= CriticalDirectoryDriftThreshold || m.SymmetricDiffCount >= CriticalSymmetricDiffCountCutoff
		c.addTier(CodeDirectorySymmetricDrift, crit, 14, 7, fmt.Sprintf("dual-channel HME symmetric diff=%d (native_only=%d, web_only=%d, drift_rate=%.2f%%)",
			m.SymmetricDiffCount, len(m.NativeOnlyAddresses), len(m.WebOnlyAddresses), m.DriftRate*100))
	}
	if m.MetadataMismatchCount > 0 {
		c.addTier(CodeDirectoryStateMismatch, m.MetadataMismatchCount >= 2, 8, 4,
			fmt.Sprintf("%d shared HME aliases disagree on active state or forwardToEmail", m.MetadataMismatchCount))
	}

	maxAge := pick(in.MaxSnapshotAge > 0, in.MaxSnapshotAge, DefaultMaxDirectorySnapshotAge)
	if in.SnapshotSyncedAt.IsZero() {
		c.add(CodeDirectorySnapshotMissing, SeverityWarning, 8, "local HME directory snapshot timestamp is missing")
	} else {
		m.SnapshotAge = now.Sub(in.SnapshotSyncedAt)
		c.addIf(m.SnapshotAge < -time.Minute, CodeDirectorySnapshotFutureSkew, SeverityWarning, 4, fmt.Sprintf("directory snapshot timestamp is %s ahead of evaluation clock", -m.SnapshotAge))
		if m.SnapshotAge > maxAge {
			c.addTier(CodeDirectorySnapshotStale, m.SnapshotAge > 4*maxAge, 10, 5, fmt.Sprintf("directory snapshot age %s exceeds freshness budget %s", m.SnapshotAge, maxAge))
		}
	}
	return c.score(), m, c.findings
}
