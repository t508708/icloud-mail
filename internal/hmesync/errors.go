package hmesync

import (
	"context"
	"errors"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

const (
	CodeLoginRequired                 = "APPLE_LOGIN_REQUIRED"
	CodeSessionExpired                = "APPLE_SESSION_EXPIRED"
	CodeHMEUnavailable                = "APPLE_HME_UNAVAILABLE"
	CodeHMEAuthentication             = "APPLE_HME_AUTH_FAILED"
	CodeCredentialsInvalid            = "APPLE_CREDENTIALS_INVALID"
	CodeAccountLocked                 = "APPLE_ACCOUNT_LOCKED"
	CodeSignInRestricted              = "APPLE_SIGNIN_RESTRICTED"
	CodeVerificationInvalid           = "APPLE_VERIFICATION_INVALID"
	CodeFlowExpired                   = "APPLE_FLOW_EXPIRED"
	CodePhoneSelectionRequired        = "APPLE_PHONE_SELECTION_REQUIRED"
	CodeVerificationMethodUnavailable = "APPLE_VERIFICATION_METHOD_UNAVAILABLE"
	CodeAccountActionRequired         = "APPLE_ACCOUNT_ACTION_REQUIRED"
	CodeAccountRepairRequired         = "APPLE_ACCOUNT_REPAIR_REQUIRED"
	CodeRateLimited                   = "APPLE_RATE_LIMITED"
	CodeConnectionRetryWait           = "HME_CONNECTION_RETRY_WAIT"
	CodeAliasCapacity                 = "APPLE_ALIAS_CAPACITY_REACHED"
	CodeCreationNotAllowed            = "APPLE_CREATION_NOT_ALLOWED"
	CodeUpstreamError                 = "APPLE_UPSTREAM_ERROR"
	CodeForwardingTargetMissing       = "APPLE_FORWARDING_TARGET_MISSING"
	CodeAliasConfirmationPending      = domain.AppleAliasConfirmationPending
	CodeAccountMismatch               = "APPLE_ACCOUNT_MISMATCH"
	CodeAccountChanged                = "ACCOUNT_CHANGED"
	CodeAliasOwnershipConflict        = "ALIAS_OWNERSHIP_CONFLICT"
	CodeAccountDisabled               = "ACCOUNT_DISABLED"
	CodePersistenceError              = "AUTO_CREATION_PERSISTENCE_ERROR"
	CodeCryptoError                   = "AUTO_CREATION_CRYPTO_ERROR"
	CodeMailboxAuthenticationPaused   = "IMAP_AUTHENTICATION_PAUSED"
	CodeEgressCircuitOpen             = "EGRESS_CIRCUIT_OPEN"
)

var (
	ErrLoginRequired            = errors.New("Apple login required")
	ErrSessionExpired           = errors.New("Apple session expired")
	ErrHMEUnavailable           = errors.New("Hide My Email service unavailable")
	ErrCredentialsInvalid       = errors.New("Apple credentials invalid")
	ErrVerificationInvalid      = errors.New("Apple verification code invalid")
	ErrFlowExpired              = errors.New("Apple verification flow expired")
	ErrAccountActionRequired    = errors.New("Apple account action required")
	ErrRateLimited              = errors.New("Apple request rate limited")
	ErrAliasCapacity            = errors.New("Apple alias capacity reached")
	ErrCreationNotAllowed       = errors.New("Apple alias creation precondition not met")
	ErrUpstream                 = errors.New("Apple upstream request failed")
	ErrForwardingTargetMissing  = errors.New("Apple forwarding target is missing")
	ErrAliasConfirmationPending = errors.New("Apple alias confirmation pending")
	ErrAccountMismatch          = errors.New("Apple account does not own this mailbox")
	ErrAccountChanged           = errors.New("account identity changed during Apple operation")
	ErrAliasOwnershipConflict   = errors.New("alias belongs to another account")
	ErrAccountDisabled          = errors.New("account is disabled")
	ErrPersistence              = errors.New("automatic alias creation persistence failed")
	ErrCrypto                   = errors.New("automatic alias creation cryptographic operation failed")
	ErrEgressCircuitOpen        = errors.New("EGRESS_CIRCUIT_OPEN")
	ErrDedicatedProxyRequired   = errors.New("DEDICATED_PROXY_REQUIRED")
)

const CodeDedicatedProxyRequired = "DEDICATED_PROXY_REQUIRED"

type wrappedError struct {
	cause error
}

func (e *wrappedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func (e *wrappedError) causeErrorOr(fallback string) string {
	if e == nil || e.cause == nil {
		return fallback
	}
	return e.cause.Error()
}

type codedError struct {
	wrappedError
	code string
	kind error
}

func (e *codedError) Error() string { return e.code }

// DiagnosticCode exposes the stable, non-sensitive code to infrastructure
// such as the automatic-creation scheduler.  It deliberately does not expose
// the wrapped cause, which may contain request data or an upstream response.
func (e *codedError) DiagnosticCode() string {
	if e == nil {
		return ""
	}
	return e.code
}

func (e *codedError) Is(target error) bool {
	// errors.Is traverses Unwrap (including joined errors) after consulting
	// this method. Recursing into the cause here would visit the same chain a
	// second time and can multiply work for nested errors.
	return e != nil && target == e.kind
}

func wrapError(code string, kind, cause error) error {
	return &codedError{wrappedError: wrappedError{cause: cause}, code: code, kind: kind}
}

// wrapPersistenceError gives local confirmation writes a stable diagnostic
// code while preserving typed causes such as store.ErrAliasLimit. Explicit
// coded errors already carry the most useful classification and must remain
// the outer error.
func wrapPersistenceError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if Code(err) != "" {
		return err
	}
	return wrapError(CodePersistenceError, ErrPersistence, err)
}

func wrapCryptoError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if Code(err) != "" {
		return err
	}
	return wrapError(CodeCryptoError, ErrCrypto, err)
}

type pendingConfirmationError struct {
	wrappedError
}

func (e *pendingConfirmationError) Error() string {
	return e.causeErrorOr(CodeAliasConfirmationPending)
}

func (e *pendingConfirmationError) PendingConfirmation() bool { return e != nil }

func markPendingConfirmation(err error) error {
	if err == nil {
		return nil
	}
	var marked interface{ PendingConfirmation() bool }
	if errors.As(err, &marked) && marked.PendingConfirmation() {
		return err
	}
	return &pendingConfirmationError{wrappedError: wrappedError{cause: err}}
}

// remoteSideEffectError marks a failure that happened after Apple returned a
// reserved address but before a durable local candidate was stored. Callers
// can use the marker to pause automatic creation and avoid issuing another
// reserve for the same account.
type remoteSideEffectError struct {
	wrappedError
}

func (e *remoteSideEffectError) Error() string {
	return e.causeErrorOr("remote alias side effect may be untracked")
}

func (e *remoteSideEffectError) RemoteSideEffectPossible() bool { return e != nil }

func markRemoteSideEffectPossible(err error) error {
	if err == nil {
		return nil
	}
	var marked interface{ RemoteSideEffectPossible() bool }
	if errors.As(err, &marked) && marked.RemoteSideEffectPossible() {
		return err
	}
	return &remoteSideEffectError{wrappedError: wrappedError{cause: err}}
}

func contextOnlyError(err error) bool {
	if err == nil {
		return false
	}
	if coded, ok := err.(*codedError); ok {
		return coded.code == "CONTEXT_CANCELED" || coded.code == "CONTEXT_DEADLINE_EXCEEDED"
	}
	switch unwrapped := err.(type) {
	case interface{ Unwrap() []error }:
		children := unwrapped.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !contextOnlyError(child) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if child := unwrapped.Unwrap(); child != nil {
			return contextOnlyError(child)
		}
	}
	return err == context.Canceled || err == context.DeadlineExceeded
}

// Code returns the stable API error code for a typed synchronization error.
func Code(err error) string {
	var coded *codedError
	if errors.As(err, &coded) {
		return coded.code
	}
	return ""
}

func mapAppleError(err error, duringVerification bool) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, domain.ErrNativeAuthRequired), errors.Is(err, applenative.ErrNativeSessionExpired):
		return wrapError(CodeSessionExpired, ErrSessionExpired, err)
	case isSignInRestricted(err):
		return wrapError(CodeSignInRestricted, ErrUpstream, err)
	case errors.Is(err, apple.ErrSecurityQuestionsPaused):
		return wrapError(apple.ErrSecurityQuestionsPaused.Error(), ErrAccountActionRequired, err)
	case errors.Is(err, apple.ErrAccountLocked), errors.Is(err, applenative.ErrAccountLocked):
		return wrapError(CodeAccountLocked, ErrAccountActionRequired, err)
	case errors.Is(err, applenative.ErrGSALoginReview):
		return wrapError(applenative.ErrGSALoginReview.Error(), ErrAccountActionRequired, err)
	case applenative.AccountRiskEvidence(err) == applenative.ErrRiskBlocked:
		return wrapError(applenative.ErrRiskBlocked.Error(), ErrUpstream, err)
	case errors.Is(err, applenative.ErrInvalidCredentials):
		return wrapError(CodeCredentialsInvalid, ErrCredentialsInvalid, err)
	case errors.Is(err, applenative.ErrRateLimited):
		return wrapError(CodeRateLimited, ErrRateLimited, err)
	case errors.Is(err, apple.ErrAliasCapacity):
		return wrapError(CodeAliasCapacity, ErrAliasCapacity, err)
	case errors.Is(err, apple.ErrCreationNotAllowed):
		return wrapError(CodeCreationNotAllowed, ErrCreationNotAllowed, err)
	case errors.Is(err, apple.ErrHMEUnavailable):
		return wrapError(CodeHMEUnavailable, ErrHMEUnavailable, err)
	case errors.Is(err, apple.ErrHMEAuthentication):
		return wrapError(CodeHMEAuthentication, ErrAccountActionRequired, err)
	case errors.Is(err, apple.ErrInvalidSession):
		return wrapError(CodeSessionExpired, ErrSessionExpired, err)
	case errors.Is(err, apple.ErrAuthentication) && duringVerification:
		return wrapError(CodeVerificationInvalid, ErrVerificationInvalid, err)
	case errors.Is(err, apple.ErrAuthentication):
		return wrapError(CodeCredentialsInvalid, ErrCredentialsInvalid, err)
	case errors.Is(err, apple.ErrTwoFactorCode):
		return wrapError(CodeVerificationInvalid, ErrVerificationInvalid, err)
	case errors.Is(err, applenative.ErrAccountRepairRequired):
		return wrapError(CodeAccountRepairRequired, ErrAccountActionRequired, err)
	case errors.Is(err, applenative.ErrNativeTermsMismatch):
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, err)
	case errors.Is(err, apple.ErrTermsRequired), errors.Is(err, applenative.ErrICloudTermsStillPending):
		return wrapError(CodeAccountActionRequired, ErrAccountActionRequired, err)
	}
	if apple.IsRateLimited(err) {
		return wrapError(CodeRateLimited, ErrRateLimited, err)
	}
	return wrapError(CodeUpstreamError, ErrUpstream, err)
}
