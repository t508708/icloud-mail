package applenative

import "strings"

// Only protocol identifiers are retained; free-form upstream messages stay private.
func storeFailureType(value any) string {
	code := strings.TrimSpace(storeValue(value))
	if len(code) == 0 || len(code) > 32 {
		return ""
	}
	for i, c := range code {
		if c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c == '-' && i == 0 {
			continue
		}
		return ""
	}
	return code
}

func isStoreAMDAuthenticateChallenge(message string) bool {
	return message == "AMD-Action::SP" || strings.HasPrefix(message, "AMD-Action:authenticate:")
}

func storeMessageKind(doc map[string]any) string {
	message := plusText(doc["customerMessage"])
	switch {
	case message == "MZFinance.BadLogin.Configurator_message":
		return "configurator_msg"
	case strings.HasPrefix(message, "MZFinance.BadLogin."):
		return "badlogin_key"
	case isStoreAMDAuthenticateChallenge(message):
		return "amd_action_auth"
	case strings.HasPrefix(message, "AMD-Action:"):
		return "amd_action"
	case message != "":
		return "localized_text"
	case storeTwoFactorDialog(doc):
		return "two_factor_dialog"
	default:
		return ""
	}
}

func storeTwoFactorDialog(doc map[string]any) bool {
	message := plusText(doc["customerMessage"])
	// Non-authentication AMD actions (e.g. buyProduct) never open a 2FA challenge,
	// even when other fields carry challenge-like metadata or dialog text.
	if strings.HasPrefix(message, "AMD-Action:") && !isStoreAMDAuthenticateChallenge(message) {
		return false
	}
	// Match explicit challenge metadata, not arbitrary terms/payment dialogs.
	if doc["twoFactorRequired"] == true || doc["authType"] == "twoFactor" {
		return true
	}
	if message == "MZFinance.BadLogin.Configurator_message" || message == "MZFinance.BadLogin.MacAppStore_message" || isStoreAMDAuthenticateChallenge(message) {
		return true
	}
	dialog, _ := doc["dialog"].(map[string]any)
	for _, value := range []any{message, dialog["kind"], dialog["type"], dialog["message"], dialog["explanation"]} {
		text := strings.ToLower(plusText(value))
		if strings.Contains(text, "verification code") || strings.Contains(text, "two-factor") ||
			strings.Contains(text, "twofactor") || strings.Contains(text, "验证码") || strings.Contains(text, "双重认证") {
			return true
		}
	}
	return false
}

func storeAuthStatus(doc map[string]any, verifying bool) error {
	// Classify the original identifier, never a sanitized/truncated substitute.
	code := strings.TrimSpace(storeValue(doc["failureType"]))
	if code == "" && doc["failureType"] != nil && doc["failureType"] != "" {
		return ErrStoreRejected
	}
	switch code {
	case "-20209", "-20210":
		return ErrAccountLocked
	case "-20283":
		return ErrSignInRestricted
	case "-22421", "-22410":
		return ErrRiskBlocked
	case "-5000", "5000", "-20101", "-22406", "-20970":
		if verifying {
			return ErrVerificationCode
		}
		return ErrInvalidCredentials
	case "-21669":
		if verifying {
			return ErrVerificationCode
		}
		return ErrStoreTwoFactor
	case "":
		if storeTwoFactorDialog(doc) {
			if verifying {
				return ErrVerificationCode
			}
			return ErrStoreTwoFactor
		}
		if plusText(doc["customerMessage"]) != "" {
			return ErrStoreRejected
		}
		return nil
	default:
		return ErrStoreRejected
	}
}
