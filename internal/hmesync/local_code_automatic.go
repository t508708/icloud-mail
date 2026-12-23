package hmesync

import (
	"context"
	"time"

	"icloud-api/internal/domain"
)

func automaticLocalCodeSource(configSource, credentialSource string) (bool, error) {
	normalize := domain.NormalizeAutoLoginCodeSource
	source := normalize(configSource)
	if configSource == "" && credentialSource != "" {
		source = normalize(credentialSource)
	}
	if credentialSource != "" && normalize(credentialSource) != source {
		return false, wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
	}
	switch source {
	case domain.AutoLoginCodeSourceURL:
		return false, nil
	case domain.AutoLoginCodeSourceTrustedDeviceLocal:
		return true, nil
	default:
		return false, wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
	}
}

func (s *Service) requireLocalDeviceReady(ctx context.Context, accountID int64) error {
	if err := ctx.Err(); err != nil {
		return localCodeError(ctx, err)
	}
	if s.localCodeCoordinator == nil || s.trustedDeviceCodeContext == nil {
		return localCodeUnavailable()
	}
	status, err := s.localDeviceStatus(ctx, accountID)
	if err != nil {
		return localCodeError(ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return localCodeError(ctx, err)
	}
	if !status.LocalCodeEligible {
		return localCodeUnavailable()
	}
	return nil
}

func (s *Service) runLocalAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt) error {
	if s.localCodeCoordinator == nil || s.trustedDeviceCodeContext == nil {
		return localCodeUnavailable()
	}
	var result error
	called := false
	err := s.localCodeCoordinator.WithCodePermit(ctx, attempt.account.ID, func(permitCtx context.Context) error {
		called = true
		result = s.runPermittedLocalAutomaticLogin(permitCtx, attempt)
		return result
	})
	if err != nil {
		if !called || result == nil {
			return localCodeError(ctx, err)
		}
		return result
	}
	return result
}

func (s *Service) runPermittedLocalAutomaticLogin(ctx context.Context, attempt *automaticLoginAttempt) (result error) {
	appleCtx, err := s.accountProxyForAccount(ctx, attempt.account)
	if err != nil {
		return err
	}
	attempt.appleCtx, err = s.deviceCodeContext(appleCtx)
	if err != nil {
		return err
	}
	// APS can arrive before SignIn returns and the challenge is registered.
	id, err := newChallengeID()
	if err != nil {
		return localCodeUnavailable()
	}
	endWindow := s.beginLocalSignInWindow(attempt.account.ID, true, id)
	attempt.signInWindowActive = true
	registered := false
	defer func() {
		attempt.signInWindowActive = false
		endWindow()
		if registered {
			status := "failed"
			if result == nil {
				status = "consumed"
			}
			s.resolveLocalChallenge(ctx, attempt.account.ID, id, status)
		}
	}()
	err = s.WithAutoLoginSettingsLock(ctx, attempt.account.ID, func() error {
		if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
			return err
		}
		return s.startAutomaticLogin(ctx, attempt)
	})
	attempt.credentials.Password = ""
	if err != nil || !attempt.verify {
		return err
	}
	if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
		return err
	}
	purpose := LocalCodePurposeICloudWeb
	if attempt.channel == domain.AutoLoginChannelAppleAccount {
		purpose = LocalCodePurposeAccountWeb
	}
	expires := s.now().Add(s.challengeTTL)
	binding, err := s.localCodeCoordinator.RegisterChallenge(ctx, LocalCodeChallenge{
		AccountID: attempt.account.ID, ChallengeID: id, Purpose: purpose, Channel: "device",
		SessionRev: attempt.account.MailboxConfigVersion, ExpiresAt: expires,
		Validate: func(ctx context.Context) error { return s.automaticAttemptCurrent(ctx, attempt) },
	})
	if err != nil {
		return localCodeError(ctx, err)
	}
	if binding.ChallengeID != id || binding.SessionRev < 1 || binding.OwnerEpoch < 1 {
		s.resolveLocalChallenge(ctx, attempt.account.ID, id, "failed")
		return wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	registered = true
	if !attempt.manual {
		attempt.state.Status = "waiting_code"
		if err := s.repo.(automaticLoginRepository).SaveAccountAutoLoginState(ctx, attempt.state); err != nil {
			return err
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, min(s.challengeTTL, 90*time.Second))
	defer cancel()
	code, err := s.localCodeCoordinator.WaitLocalCode(waitCtx, attempt.account.ID, binding.ChallengeID, binding.SessionRev, binding.OwnerEpoch)
	defer func() { code = "" }()
	if err != nil {
		return localCodeError(waitCtx, err)
	}
	if waitCtx.Err() != nil {
		return localCodeError(ctx, waitCtx.Err())
	}
	if !automaticCodeFreshLocal(code) {
		return localCodeUnavailable()
	}
	if !s.now().Before(expires) {
		return wrapError(CodeFlowExpired, ErrFlowExpired, nil)
	}
	return s.WithAutoLoginSettingsLock(ctx, attempt.account.ID, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.automaticAttemptCurrent(ctx, attempt); err != nil {
			return err
		}
		return s.verifyAutomaticLogin(ctx, attempt, code)
	})
}

func automaticCodeFreshLocal(code string) bool {
	if len(code) != 6 {
		return false
	}
	for _, digit := range code {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
