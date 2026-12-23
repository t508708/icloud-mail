package hmesync

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

const (
	LocalCodePurposeAccountWeb = "account_web"
	LocalCodePurposeICloudWeb  = "icloud_web"
)

// LocalCodeBinding identifies one coordinator-owned challenge generation.
type LocalCodeBinding struct {
	ChallengeID string
	SessionRev  int64
	OwnerEpoch  int64
}

// LocalCodeChallenge contains metadata and in-memory callbacks, never a code.
// Validate and Submit must run outside the coordinator's internal mutex.
type LocalCodeChallenge struct {
	AccountID   int64
	AdminID     int64
	ChallengeID string
	Purpose     string
	Channel     string
	SessionRev  int64
	ExpiresAt   time.Time
	Validate    func(context.Context) error
	Submit      func(context.Context, string) error
}

// LocalCodeCoordinator serializes OTP operations across native and Web login.
// LocalDeviceReady reads device readiness without provisioning or Apple requests.
// WithCodePermit must accept its callback context for nested submissions.
// RegisterChallenge assigns the current owner epoch and returns its binding.
// WaitLocalCode checks that binding and returns a transient six-digit code.
type LocalCodeCoordinator interface {
	LocalDeviceReady(context.Context, int64) (bool, error)
	WithCodePermit(context.Context, int64, func(context.Context) error) error
	RegisterChallenge(context.Context, LocalCodeChallenge) (LocalCodeBinding, error)
	WaitLocalCode(context.Context, int64, string, int64, int64) (string, error)
}

type LocalDeviceStatus struct {
	OnboardingCompleted bool
	ActiveGeneration    int
	LocalCodeEligible   bool
	NativeSessionStatus string
	ReasonCode          string
}

type localDeviceStatusReader interface {
	GetLocalDeviceStatus(context.Context, int64) (LocalDeviceStatus, error)
}

var errLocalDeviceStatusUnsupported = errors.New("structured device status unavailable")

// LocalCodeChallengeResolver optionally records terminal automatic HME outcomes.
// Implementations persist routing status only and must not make Apple requests.
type LocalCodeChallengeResolver interface {
	ResolveChallenge(context.Context, int64, string, string) error
}

// LocalCodeSubmissionRecorder optionally reserves submitted codes for local-code
// freshness. Repeated manual inputs remain eligible for Apple submission.
type LocalCodeSubmissionRecorder interface {
	RecordSubmittedCode(context.Context, int64, string) error
}

type localChallengeVerificationUpdater interface {
	UpdateChallengeVerification(context.Context, string, int64, *WebVerificationInfo) error
}

type localSignInWindowBeginner interface {
	BeginSignInWindow(int64, ...string) func()
}

// LocalCodeCoordinatorAdapter bridges coordinator DTOs without package cycles.
type LocalCodeCoordinatorAdapter struct {
	LocalDeviceStatusFunc           func(context.Context, int64) (LocalDeviceStatus, error)
	LocalDeviceReadyFunc            func(context.Context, int64) (bool, error)
	WithCodePermitFunc              func(context.Context, int64, func(context.Context) error) error
	RegisterChallengeFunc           func(context.Context, LocalCodeChallenge) (LocalCodeBinding, error)
	WaitLocalCodeFunc               func(context.Context, int64, string, int64, int64) (string, error)
	ResolveChallengeFunc            func(context.Context, int64, string, string) error
	RecordSubmittedCodeFunc         func(context.Context, int64, string) error
	UpdateChallengeVerificationFunc func(context.Context, string, int64, *WebVerificationInfo) error
	BeginSignInWindowFunc           func(int64, ...string) func()
}

func (a LocalCodeCoordinatorAdapter) GetLocalDeviceStatus(ctx context.Context, id int64) (LocalDeviceStatus, error) {
	if a.LocalDeviceStatusFunc == nil {
		return LocalDeviceStatus{}, errLocalDeviceStatusUnsupported
	}
	return a.LocalDeviceStatusFunc(ctx, id)
}

func (a LocalCodeCoordinatorAdapter) LocalDeviceReady(ctx context.Context, id int64) (bool, error) {
	if a.LocalDeviceReadyFunc == nil {
		return false, localCodeUnavailable()
	}
	return a.LocalDeviceReadyFunc(ctx, id)
}

func (a LocalCodeCoordinatorAdapter) WithCodePermit(ctx context.Context, id int64, run func(context.Context) error) error {
	if a.WithCodePermitFunc == nil {
		return localCodeUnavailable()
	}
	return a.WithCodePermitFunc(ctx, id, run)
}

func (a LocalCodeCoordinatorAdapter) RegisterChallenge(ctx context.Context, challenge LocalCodeChallenge) (LocalCodeBinding, error) {
	if a.RegisterChallengeFunc == nil {
		return LocalCodeBinding{}, localCodeUnavailable()
	}
	return a.RegisterChallengeFunc(ctx, challenge)
}

func (a LocalCodeCoordinatorAdapter) WaitLocalCode(ctx context.Context, id int64, challengeID string, rev, epoch int64) (string, error) {
	if a.WaitLocalCodeFunc == nil {
		return "", localCodeUnavailable()
	}
	return a.WaitLocalCodeFunc(ctx, id, challengeID, rev, epoch)
}

func (a LocalCodeCoordinatorAdapter) ResolveChallenge(ctx context.Context, id int64, challengeID, status string) error {
	if a.ResolveChallengeFunc == nil {
		return nil
	}
	return a.ResolveChallengeFunc(ctx, id, challengeID, status)
}

func (a LocalCodeCoordinatorAdapter) RecordSubmittedCode(ctx context.Context, id int64, code string) error {
	if a.RecordSubmittedCodeFunc == nil {
		return nil
	}
	return a.RecordSubmittedCodeFunc(ctx, id, code)
}

func (a LocalCodeCoordinatorAdapter) UpdateChallengeVerification(ctx context.Context, id string, adminID int64, info *WebVerificationInfo) error {
	if a.UpdateChallengeVerificationFunc == nil {
		return nil
	}
	return a.UpdateChallengeVerificationFunc(ctx, id, adminID, info)
}

func (a LocalCodeCoordinatorAdapter) BeginSignInWindow(id int64, challengeID ...string) func() {
	if a.BeginSignInWindowFunc == nil {
		return func() {}
	}
	return a.BeginSignInWindowFunc(id, challengeID...)
}

func (s *Service) beginLocalSignInWindow(id int64, enabled bool, challengeID ...string) func() {
	if !enabled || s.localCodeCoordinator == nil {
		return func() {}
	}
	beginner, ok := s.localCodeCoordinator.(localSignInWindowBeginner)
	if !ok {
		return func() {}
	}
	return beginner.BeginSignInWindow(id, challengeID...)
}

func (s *Service) updateLocalChallengeVerification(ctx context.Context, id string, adminID int64, info *WebVerificationInfo) error {
	if info == nil {
		return nil
	}
	updater, ok := s.localCodeCoordinator.(localChallengeVerificationUpdater)
	if !ok {
		return nil
	}
	return updater.UpdateChallengeVerification(ctx, id, adminID, info)
}

func (s *Service) recordSubmittedCode(ctx context.Context, id int64, code string) error {
	if recorder, ok := s.localCodeCoordinator.(LocalCodeSubmissionRecorder); ok {
		if err := recorder.RecordSubmittedCode(ctx, id, code); err != nil {
			return localCodeError(ctx, err)
		}
	}
	return nil
}

func (s *Service) resolveLocalChallenge(ctx context.Context, id int64, challengeID, status string) {
	if resolver, ok := s.localCodeCoordinator.(LocalCodeChallengeResolver); ok {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		_ = resolver.ResolveChallenge(persistCtx, id, challengeID, status)
	}
}

func WithLocalCodeCoordinator(coordinator LocalCodeCoordinator) Option {
	return func(s *Service) { s.localCodeCoordinator = coordinator }
}

// SetLocalCodeCoordinator connects services during startup, before requests or
// background workers start. Use WithLocalCodeCoordinator when available at New.
func (s *Service) SetLocalCodeCoordinator(coordinator LocalCodeCoordinator) {
	s.localCodeCoordinator = coordinator
}

// WithTrustedDeviceCodeContext installs Apple's device-only SignIn context.
// The Apple adapter must suppress automatic SMS selection and dispatch.
func WithTrustedDeviceCodeContext(force func(context.Context) context.Context) Option {
	return func(s *Service) { s.trustedDeviceCodeContext = force }
}

func localCodeUnavailable() error {
	return wrapError(codeAutoLoginCodeService, ErrUpstream, nil)
}

func localCodeError(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return wrapError(codeAutoLoginCodeTimeout, ErrUpstream, nil)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Provider error text may contain transient credentials.
	return localCodeUnavailable()
}

func (s *Service) withCodePermit(ctx context.Context, id int64, run func(context.Context) error) error {
	ctx, finish, err := s.beginRuntimeFlow(ctx, id)
	if err != nil {
		return err
	}
	defer finish()
	if s.localCodeCoordinator == nil {
		return run(ctx)
	}
	return s.localCodeCoordinator.WithCodePermit(ctx, id, run)
}

func (s *Service) deviceCodeContext(ctx context.Context) (context.Context, error) {
	if s.trustedDeviceCodeContext == nil {
		return nil, localCodeUnavailable()
	}
	forced := s.trustedDeviceCodeContext(ctx)
	if forced == nil {
		return nil, localCodeUnavailable()
	}
	return forced, nil
}

func deviceVerification(v *apple.WebVerification) *apple.WebVerification {
	copy := apple.WebVerification{}
	if v != nil {
		copy = *v
	}
	copy.Method, copy.PhoneID = "device", 0
	copy.VerificationOwner = "local_virtual_device"
	copy.LocalCodeEligible = true
	return &copy
}

func normalizeWebCodeMethod(method string) string {
	if method == "trusted_device" {
		return "device"
	}
	return method
}

func (s *Service) webChallengeVerificationContext(ctx context.Context, localCode bool, method string, verification *apple.WebVerification) (context.Context, string, error) {
	if !localCode {
		return ctx, method, nil
	}
	selected := method
	if selected == "" && verification != nil {
		selected = verification.Method
	}
	if selected == "sms" || (selected != "" && selected != "device") {
		return ctx, method, nil
	}
	forced, err := s.deviceCodeContext(ctx)
	if err != nil {
		return nil, method, err
	}
	return forced, "device", nil
}

func (s *Service) interactiveAppleContextWithOptions(ctx context.Context, account domain.Account, useLocalCode bool) (context.Context, bool, error) {
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return appleCtx, false, err
	}
	if !useLocalCode || s.localCodeCoordinator == nil {
		return appleCtx, false, nil
	}
	ready, readyErr := s.localCodeCoordinator.LocalDeviceReady(ctx, account.ID)
	if readyErr != nil || !ready {
		return appleCtx, false, nil
	}
	deviceCtx, ctxErr := s.deviceCodeContext(appleCtx)
	if ctxErr != nil {
		return appleCtx, false, nil
	}
	return deviceCtx, true, nil
}

func (s *Service) registerInteractiveChallenge(ctx context.Context, account domain.Account, owner int64, id, purpose string, expiry time.Time) (LocalCodeBinding, error) {
	if s.localCodeCoordinator == nil {
		return LocalCodeBinding{}, nil
	}
	expected := identityOf(account)
	validate := func(ctx context.Context) error {
		current, err := s.repo.GetAccount(ctx, account.ID)
		if err != nil {
			return err
		}
		if !current.Enabled || !sameIdentity(identityOf(current), expected) ||
			current.MailboxConfigVersion != account.MailboxConfigVersion || !sameAccountProxy(current.Proxy, account.Proxy) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		if purpose == LocalCodePurposeICloudWeb {
			if _, ok := s.readChallenge(id, owner, account.ID); !ok {
				return wrapError(CodeFlowExpired, ErrFlowExpired, nil)
			}
		} else {
			s.challengeMu.Lock()
			flow, ok := s.accountAuthChallenges[account.ID]
			s.challengeMu.Unlock()
			if !ok || flow.id != id || flow.owner != owner || !s.now().Before(flow.expires) || flow.attempts >= s.maxAttempts {
				return wrapError(CodeFlowExpired, ErrFlowExpired, nil)
			}
		}
		return nil
	}
	submit := func(ctx context.Context, code string) error {
		defer func() { code = "" }()
		if err := validate(ctx); err != nil {
			return err
		}
		if purpose == LocalCodePurposeICloudWeb {
			_, err := s.VerifyAuthWithMethod(ctx, owner, account.ID, id, code, "device", 0)
			return err
		}
		_, err := s.VerifyAccountAuthWithMethod(ctx, owner, account.ID, id, code, "device", 0)
		return err
	}
	channel := "device"
	s.challengeMu.Lock()
	if purpose == LocalCodePurposeICloudWeb {
		if flow, ok := s.challenges[id]; ok && flow.session.WebVerification != nil {
			channel = flow.session.WebVerification.Method
		}
	} else if flow, ok := s.accountAuthChallenges[account.ID]; ok && flow.session.Verification != nil {
		channel = flow.session.Verification.Method
	}
	s.challengeMu.Unlock()
	if channel == "" {
		channel = "device"
	}
	binding, err := s.localCodeCoordinator.RegisterChallenge(ctx, LocalCodeChallenge{
		AccountID: account.ID, AdminID: owner, ChallengeID: id, Purpose: purpose, Channel: channel,
		SessionRev: account.MailboxConfigVersion, ExpiresAt: expiry, Validate: validate, Submit: submit,
	})
	if err != nil {
		return LocalCodeBinding{}, localCodeError(ctx, err)
	}
	// Manual submission remains available before a runtime owner is assigned.
	if binding.ChallengeID != id || binding.SessionRev < 1 || binding.OwnerEpoch < 0 {
		return LocalCodeBinding{}, wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	var verification *WebVerificationInfo
	s.challengeMu.Lock()
	if purpose == LocalCodePurposeICloudWeb {
		if flow, ok := s.challenges[id]; ok {
			verification = webVerificationInfo(flow.session)
		}
	} else if flow, ok := s.accountAuthChallenges[account.ID]; ok {
		verification = verificationInfo(flow.session.Verification)
	}
	s.challengeMu.Unlock()
	if err := s.updateLocalChallengeVerification(ctx, id, owner, verification); err != nil {
		return LocalCodeBinding{}, err
	}
	return binding, nil
}

// tryCompleteInteractiveLocalCode attempts synchronous local-device 2FA verification
// under an already-held code permit. If local code generation or submission fails,
func (s *Service) hasInteractiveChallenge(purpose string, accountID int64, challengeID string) bool {
	if challengeID == "" {
		return false
	}
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if purpose == LocalCodePurposeICloudWeb {
		flow, ok := s.challenges[challengeID]
		return ok && flow.accountID == accountID && s.now().Before(flow.expiresAt)
	}
	flow, ok := s.accountAuthChallenges[accountID]
	return ok && flow.id == challengeID && s.now().Before(flow.expires)
}

// tryCompleteInteractiveLocalCode attempts to finish an interactive 2FA challenge
// automatically via the local virtual trusted device. If waiting or verification fails
// while the challenge is still alive in memory, it preserves the live challenge so
// the caller can fall back to manual 6-digit input; if the challenge was destroyed
// by a terminal error, it propagates the error instead of returning a dead challenge ID.
func (s *Service) tryCompleteInteractiveLocalCode(ctx context.Context, owner, accountID int64, purpose string, started AuthResult, binding LocalCodeBinding) (AuthResult, error) {
	if s.localCodeCoordinator == nil || started.Status != StatusVerificationRequired || binding.ChallengeID == "" || binding.ChallengeID != started.ChallengeID {
		return started, nil
	}
	if started.Verification != nil && started.Verification.Method != "" && started.Verification.Method != "device" {
		return started, nil
	}
	waitTimeout := 45 * time.Second
	if started.Session.ExpiresAt != nil {
		if rem := started.Session.ExpiresAt.Sub(s.now()); rem > 0 && rem < waitTimeout {
			waitTimeout = rem
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, waitTimeout)
	defer cancel()
	code, err := s.localCodeCoordinator.WaitLocalCode(waitCtx, accountID, binding.ChallengeID, binding.SessionRev, binding.OwnerEpoch)
	defer func() { code = "" }()
	if err != nil || !automaticCodeFreshLocal(code) || ctx.Err() != nil {
		if s.hasInteractiveChallenge(purpose, accountID, started.ChallengeID) {
			return started, nil
		}
		if err != nil {
			return AuthResult{}, err
		}
		return AuthResult{}, ctx.Err()
	}
	var verified AuthResult
	if purpose == LocalCodePurposeICloudWeb {
		verified, err = s.VerifyAuthWithMethod(ctx, owner, accountID, started.ChallengeID, code, "device", 0)
	} else {
		verified, err = s.VerifyAccountAuthWithMethod(ctx, owner, accountID, started.ChallengeID, code, "device", 0)
	}
	if err != nil {
		// Only fall back to manual input when the challenge genuinely remains alive.
		if s.hasInteractiveChallenge(purpose, accountID, started.ChallengeID) {
			return started, nil
		}
		return AuthResult{}, err
	}
	return verified, nil
}
