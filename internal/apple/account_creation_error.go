package apple

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// AccountFailureDiagnostics contains fixed categories and presence flags only.
// Upstream messages, arbitrary reason strings and credentials must stay private.
type AccountFailureDiagnostics struct {
	UpstreamStatus         int    `json:"upstream_status"`
	ErrorCode              string `json:"error_code,omitempty"`
	Hint                   string `json:"hint"`
	Category               string `json:"category"`
	Evidence               string `json:"evidence"`
	ReasonPresent          bool   `json:"reason_present"`
	ReasonFingerprint      string `json:"reason_fingerprint,omitempty"`
	MessagePresent         bool   `json:"message_present"`
	ServiceCodePresent     bool   `json:"service_code_present"`
	ServiceCodeFingerprint string `json:"service_code_fingerprint,omitempty"`
	ServiceErrorCount      int    `json:"service_error_count"`
}

type accountCreationErrorEnvelope struct {
	ErrorCode       json.RawMessage `json:"errorCode"`
	Code            json.RawMessage `json:"code"`
	ErrorMessage    string          `json:"errorMessage"`
	Message         string          `json:"message"`
	ServerErrorCode json.RawMessage `json:"serverErrorCode"`
	Error           struct {
		Code      json.RawMessage `json:"code"`
		ErrorCode json.RawMessage `json:"errorCode"`
		Message   string          `json:"message"`
	} `json:"error"`
	IneligibilityReason string `json:"ineligibilityReason"`
	ServiceErrors       []struct {
		Code    json.RawMessage `json:"code"`
		Message string          `json:"message"`
	} `json:"serviceErrors"`
}

func (body accountCreationErrorEnvelope) codes() []json.RawMessage {
	codes := []json.RawMessage{body.ErrorCode, body.Code, body.ServerErrorCode, body.Error.Code, body.Error.ErrorCode}
	for _, item := range body.ServiceErrors {
		codes = append(codes, item.Code)
	}
	return codes
}

func (d *AccountFailureDiagnostics) LogValue() slog.Value {
	if d == nil {
		return slog.Value{}
	}
	return slog.GroupValue(
		slog.Int("upstream_status", d.UpstreamStatus),
		slog.String("error_code", d.ErrorCode),
		slog.String("hint", d.Hint),
		slog.String("category", d.Category),
		slog.String("evidence", d.Evidence),
		slog.Bool("reason_present", d.ReasonPresent),
		slog.String("reason_fingerprint", d.ReasonFingerprint),
		slog.Bool("message_present", d.MessagePresent),
		slog.Bool("service_code_present", d.ServiceCodePresent),
		slog.String("service_code_fingerprint", d.ServiceCodeFingerprint),
		slog.Int("service_error_count", d.ServiceErrorCount),
	)
}

// Only alias creation uses this classifier. Login repair and directory handling
// retain their own protocol semantics; HTTP 412 alone is not proof of terms.
func classifyAccountCreationFailure(r responseData, e *Error) {
	d := &AccountFailureDiagnostics{UpstreamStatus: r.status, Category: "upstream_error", Evidence: "unclassified_response"}
	e.AccountFailure = d
	e.ServiceCode = safeAccountServiceCode(e.ServiceCode)
	var body accountCreationErrorEnvelope
	if json.Unmarshal(r.body, &body) != nil {
		body = accountCreationErrorEnvelope{}
	}
	reason := strings.ToLower(strings.TrimSpace(body.IneligibilityReason))
	d.ReasonPresent = reason != ""
	if d.ReasonPresent {
		digest := sha256.Sum256([]byte(reason))
		d.ReasonFingerprint = hex.EncodeToString(digest[:8])
	}
	d.ServiceErrorCount = len(body.ServiceErrors)
	messages := []string{strings.ToLower(body.ErrorMessage), strings.ToLower(body.Message), strings.ToLower(body.Error.Message)}
	for _, item := range body.ServiceErrors {
		messages = append(messages, strings.ToLower(item.Message))
	}
	termsCode, rateCode, quota, plus, region, restricted := false, false, false, false, false, false
	classifyCode := func(value string) {
		switch accountCreationCodeCategory(value) {
		case "account_action":
			termsCode = true
		case "rate_limited":
			rateCode = true
		case "capacity":
			quota = true
		case "entitlement":
			plus = true
		case "region_restricted":
			region = true
		case "account_restricted":
			restricted = true
		}
	}
	classifyCode(reason)
	classifyCode(e.ServiceCode)
	for _, raw := range body.codes() {
		value := serviceCodeValue(raw)
		if value == "" || value == "0" {
			continue
		}
		if !d.ServiceCodePresent {
			digest := sha256.Sum256([]byte(value))
			d.ServiceCodeFingerprint = hex.EncodeToString(digest[:8])
			d.ServiceCodePresent = true
		}
		if e.ServiceCode == "" || e.ServiceCode == "0" {
			e.ServiceCode = safeAccountServiceCode(value)
		}
		classifyCode(value)
	}
	d.ErrorCode = e.ServiceCode
	if d.ErrorCode == "" && accountCreationCodeCategory(reason) != "" {
		d.ErrorCode = safeAccountServiceCode(reason)
	}
	capacityMessage, rateMessage, ambiguousLimit := false, false, false
	for _, message := range messages {
		d.MessagePresent = d.MessagePresent || strings.TrimSpace(message) != ""
		termsCode = termsCode || strings.Contains(message, "accept the terms") || strings.Contains(message, "terms and conditions")
		plus = plus || strings.Contains(message, "icloud+ subscription") || strings.Contains(message, "requires icloud+") || strings.Contains(message, "upgrade to icloud+")
		region = region || strings.Contains(message, "not available in your region") || strings.Contains(message, "not available in your country")
		restricted = restricted || strings.Contains(message, "account is restricted") || strings.Contains(message, "account is not eligible")
		quota = quota || strings.Contains(message, "quota exceeded") || strings.Contains(message, "address limit reached")
		for _, phrase := range []string{"maximum number of addresses", "maximum number of email addresses", "maximum number of private email addresses", "maximum number of hide my email addresses"} {
			capacityMessage = capacityMessage || strings.Contains(message, phrase)
		}
		ambiguousLimit = ambiguousLimit || strings.Contains(message, "limit of addresses")
		rateMessage = rateMessage || strings.Contains(message, "too many requests") || strings.Contains(message, "too many attempts") || strings.Contains(message, "rate limit exceeded")
		if capacityMessage && (strings.Contains(message, "per hour") || strings.Contains(message, "per day") || strings.Contains(message, "in the last hour") || strings.Contains(message, "within 24 hours")) {
			rateMessage = true
		}
	}
	switch {
	case e.Kind == ErrAccountLocked || e.Kind == ErrSignInRestricted:
		d.Category, d.Evidence = "account_restricted", "account_security"
	case e.Kind == ErrInvalidSession:
		d.Category, d.Evidence = "session", "http_authentication"
	case r.status == http.StatusTooManyRequests:
		e.Kind = ErrRateLimited
		d.Category, d.Evidence = "rate_limited", "http_429"
	case r.status == 0 || r.status >= http.StatusInternalServerError:
		d.Evidence = "nondefinitive_http_response"
	case e.Kind == ErrRateLimited || rateCode || rateMessage:
		e.Kind = ErrRateLimited
		d.Category = "rate_limited"
		switch {
		case reason == "rate_limit_exceeded":
			d.Evidence = "rate_limit_reason"
		case rateCode:
			d.Evidence = "rate_limit_service_code"
		default:
			d.Evidence = "request_frequency_message"
		}
	case capacityMessage || quota:
		e.Kind = ErrAliasCapacity
		d.Category, d.Evidence = "capacity", "address_capacity_message"
		if quota {
			d.Evidence = "address_quota"
		}
	case termsCode:
		e.Kind = ErrTermsRequired
		d.Category, d.Evidence = "account_action", "explicit_account_action"
	case restricted:
		e.Kind = ErrCreationNotAllowed
		d.Category, d.Evidence = "account_restricted", "account_eligibility"
	case region:
		e.Kind = ErrCreationNotAllowed
		d.Category, d.Evidence = "region_restricted", "region_eligibility"
	case plus:
		e.Kind = ErrCreationNotAllowed
		d.Category, d.Evidence = "entitlement", "icloud_plus_required"
	case r.status == http.StatusPreconditionFailed || r.status == http.StatusBadRequest:
		if _, repair := loginRepairLocation(r, accountWidget); repair {
			e.Kind = ErrTermsRequired
			d.Category, d.Evidence = "account_action", "account_repair_challenge"
		} else {
			e.Kind = ErrCreationNotAllowed
			d.Category, d.Evidence = "creation_not_allowed", "account_creation_rejected"
			if ambiguousLimit {
				d.Evidence = "address_limit_unspecified"
			}
		}
	}
	d.Hint = map[string]string{
		"account_restricted": "Check account eligibility and security status.",
		"region_restricted":  "Check Hide My Email availability in this region.",
		"entitlement":        "Check the iCloud+ subscription or family sharing entitlement.",
		"account_action":     "Review pending Apple account terms.",
		"capacity":           "Check the Hide My Email address quota.",
		"rate_limited":       "Wait for the request limit to reset.",
		"session":            "Check the Apple Account session.",
	}[d.Category]
	if d.Hint == "" {
		d.Hint = "Check Apple account status and Hide My Email availability."
	}
}

func accountCreationCodeCategory(value string) string {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "TERMS_REQUIRED", "ACCOUNT_ACTION_REQUIRED", "TERMS_NOT_ACCEPTED", "TERMS_UPDATE_NEEDED", "TERMS_AND_CONDITIONS_REQUIRED":
		return "account_action"
	case "RATE_LIMIT_EXCEEDED", "TOO_MANY_REQUESTS", "RATE_LIMITED", "TOO_MANY_ATTEMPTS", hmeRateLimitCodeBatch:
		return "rate_limited"
	case "QUOTA_EXCEEDED", "ALIAS_LIMIT_REACHED", "ADDRESS_LIMIT_REACHED", "MAX_ADDRESSES_REACHED", "HME_QUOTA_EXCEEDED", "MAX_ALIASES_REACHED":
		return "capacity"
	case "ICLOUD_PLUS_REQUIRED", "ICLOUD_PLUS_NOT_ACTIVE", "ICLOUD_PLUS_SUBSCRIPTION_REQUIRED", "SUBSCRIPTION_REQUIRED", "NOT_SUBSCRIBED", "MISSING_ENTITLEMENT", "NOT_ENTITLED":
		return "entitlement"
	case "REGION_RESTRICTED", "UNSUPPORTED_REGION", "REGION_NOT_SUPPORTED", "COUNTRY_NOT_SUPPORTED":
		return "region_restricted"
	case "ACCOUNT_RESTRICTED", "ACCOUNT_NOT_ELIGIBLE", "ACCOUNT_DISABLED", "ACCOUNT_NOT_ALLOWED", "-900007", "-22421", "-22410":
		return "account_restricted"
	}
	return ""
}

// Unknown symbolic codes are represented by a digest, never copied to logs.
func safeAccountServiceCode(value string) string {
	value = strings.ToUpper(strings.TrimSpace(value))
	if accountCreationCodeCategory(value) != "" {
		return value
	}
	if n, err := strconv.ParseInt(value, 10, 32); err == nil && n != 0 && len(strings.TrimPrefix(value, "-")) <= 6 {
		return strconv.FormatInt(n, 10)
	}
	return ""
}
