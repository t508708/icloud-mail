package domain

import (
	"errors"
	"strings"
)

var ErrIMAPAuthenticationPaused = errors.New("IMAP 认证异常，已暂停自动连接；更新收件凭据或重新启用主号后再试")

// IsIMAPTransientFailure recognizes explicit temporary, rate-limit, quota, or
// server-unavailable IMAP responses that must not pause account authentication.
func IsIMAPTransientFailure(message string) bool {
	lower := strings.ToLower(message)
	for _, marker := range []string{
		"tempfail",
		"try again",
		"overquota",
		"throttl",
		"temporarily unavailable",
		"server unavailable",
		"tryagain",
		"rate limit",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// IsIMAPAuthenticationFailure recognizes explicit IMAP authentication errors,
// not generic transport failures or transient server errors that should continue
// through retry handling.
func IsIMAPAuthenticationFailure(message string) bool {
	if message == ErrIMAPAuthenticationPaused.Error() {
		return true
	}
	lower := strings.ToLower(message)
	for _, marker := range []string{"authenticationfailed", "authorizationfailed"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if IsIMAPTransientFailure(lower) {
		return false
	}
	imapContext := strings.Contains(lower, "imap")
	loginContext := strings.Contains(lower, "login")
	return (imapContext || loginContext) &&
		(strings.Contains(lower, "authentication failed") || strings.Contains(lower, "user disabled"))
}
