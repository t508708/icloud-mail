package hmesync

import (
	"context"
	"errors"

	"icloud-api/internal/apple"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

const codeAutoLoginNoProvider = "AUTO_LOGIN_NO_VERIFICATION_PROVIDER"

func (s *Service) localDeviceStatus(ctx context.Context, id int64) (LocalDeviceStatus, error) {
	if err := ctx.Err(); err != nil {
		return LocalDeviceStatus{}, localCodeError(ctx, err)
	}
	if s.localCodeCoordinator == nil {
		return LocalDeviceStatus{}, localCodeUnavailable()
	}
	if reader, ok := s.localCodeCoordinator.(localDeviceStatusReader); ok {
		status, err := reader.GetLocalDeviceStatus(ctx, id)
		if !errors.Is(err, errLocalDeviceStatusUnsupported) {
			if err != nil {
				return LocalDeviceStatus{}, localCodeError(ctx, err)
			}
			return status, nil
		}
	}
	ready, err := s.localCodeCoordinator.LocalDeviceReady(ctx, id)
	if err != nil {
		return LocalDeviceStatus{}, localCodeError(ctx, err)
	}
	return LocalDeviceStatus{OnboardingCompleted: ready, LocalCodeEligible: ready}, nil
}

// Provider selection happens before reserving an attempt or contacting Apple.
func (s *Service) chooseAutomaticCodeProvider(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig, channel string, credentials secure.AccountAutoLoginCredentials) (bool, error) {
	local, err := automaticLocalCodeSource(config.CodeSource, credentials.CodeSource)
	if err != nil {
		return false, err
	}
	if !local && (s.localCodeCoordinator == nil || s.trustedDeviceCodeContext == nil) {
		return false, nil
	}
	status, err := s.localDeviceStatus(ctx, account.ID)
	if err != nil {
		if !local && ctx.Err() == nil {
			return false, nil
		}
		return false, err
	}
	if status.LocalCodeEligible {
		if s.trustedDeviceCodeContext == nil {
			return false, localCodeUnavailable()
		}
		return true, nil
	}
	if !local {
		return false, nil
	}
	if credentials.FallbackCodeURL == "" {
		return false, wrapError(codeAutoLoginNoProvider, ErrAccountActionRequired, nil)
	}
	if autologincode.ValidateURL(credentials.FallbackCodeURL) != nil {
		return false, wrapError(codeAutoLoginCodeURL, ErrAccountActionRequired, nil)
	}
	if !status.OnboardingCompleted {
		succeeded, err := s.automaticChannelHasLoginHistory(ctx, account.ID, channel)
		if err != nil {
			return false, localCodeError(ctx, err)
		}
		if !succeeded {
			return false, localCodeUnavailable()
		}
	}
	return false, nil
}

func (s *Service) pauseAutomaticLoginForProvider(ctx context.Context, config domain.AccountAutoLoginConfig, channel string) error {
	repo := s.repo.(automaticLoginRepository)
	current, err := repo.GetAccountAutoLoginConfig(ctx, config.AccountID)
	if err != nil || !current.Enabled || current.Revision != config.Revision {
		return wrapError(codeAutoLoginChanged, ErrAccountChanged, nil)
	}
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	state.AccountID, state.Channel, state.ConfigRevision = config.AccountID, channel, config.Revision
	state.Status, state.LastErrorCode, state.NextAttemptAt = "needs_action", codeAutoLoginNoProvider, nil
	return repo.SaveAccountAutoLoginState(ctx, state)
}

func (a *automaticLoginAttempt) deviceVerificationOnly() bool {
	return a.localCode || a.fallbackCode && a.credentials.FallbackMethod == "trusted_device"
}

func (s *Service) refreshAutomaticCodeProvider(ctx context.Context, attempt *automaticLoginAttempt) error {
	local, err := s.chooseAutomaticCodeProvider(ctx, attempt.account, attempt.config, attempt.channel, attempt.credentials)
	if err != nil {
		return err
	}
	if attempt.proactive && !local {
		return wrapError(codeAutoLoginSuperseded, ErrAccountChanged, nil)
	}
	attempt.localCode = local
	attempt.fallbackCode = !local && domain.NormalizeAutoLoginCodeSource(attempt.config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal
	if attempt.fallbackCode {
		attempt.credentials.CodeURL = attempt.credentials.FallbackCodeURL
	}
	return nil
}

func (s *Service) recheckAutomaticFallback(ctx context.Context, attempt *automaticLoginAttempt) error {
	local, err := s.chooseAutomaticCodeProvider(ctx, attempt.account, attempt.config, attempt.channel, attempt.credentials)
	if err != nil {
		return err
	}
	if local {
		return wrapError(codeAutoLoginSuperseded, ErrAccountChanged, nil)
	}
	return nil
}

func (s *Service) recheckAutomaticLocal(ctx context.Context, attempt *automaticLoginAttempt) error {
	local, err := s.chooseAutomaticCodeProvider(ctx, attempt.account, attempt.config, attempt.channel, attempt.credentials)
	if err != nil {
		return err
	}
	if !local {
		// A provider change requires a fresh external-code snapshot before SRP.
		return wrapError(codeAutoLoginSuperseded, ErrAccountChanged, nil)
	}
	return nil
}

func (s *Service) prepareFallbackContext(attempt *automaticLoginAttempt) error {
	if !attempt.fallbackCode {
		return nil
	}
	switch attempt.credentials.FallbackMethod {
	case "", "auto":
		return nil
	case "trusted_device":
		var err error
		attempt.appleCtx, err = s.deviceCodeContext(attempt.appleCtx)
		return err
	case "sms":
		attempt.appleCtx = apple.WithSMSVerification(attempt.appleCtx)
		return nil
	default:
		return wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
	}
}

// SMS fallback can select a single phone, but never guesses among several.
func (s *Service) selectFallbackSMS(attempt *automaticLoginAttempt) error {
	if !attempt.fallbackCode || attempt.credentials.FallbackMethod != "sms" || !attempt.verify {
		return nil
	}
	v := attempt.web.WebVerification
	if attempt.channel == domain.AutoLoginChannelAppleAccount {
		v = attempt.managed.Verification
	}
	if v == nil || len(v.Phones) == 0 {
		return wrapError(CodeVerificationMethodUnavailable, ErrAccountActionRequired, nil)
	}
	phone := v.PhoneID
	if !v.SelectedPhonePresent {
		if len(v.Phones) != 1 {
			return wrapError(CodePhoneSelectionRequired, ErrAccountActionRequired, nil)
		}
		phone = v.Phones[0].ID
	}
	selected, err := selectVerification(v, "sms", phone)
	if err != nil {
		return err
	}
	if v.Method == "sms" && (v.Sent || v.SelectedPhonePresent || !v.RequestAfter.IsZero()) {
		if attempt.channel == domain.AutoLoginChannelAppleAccount {
			attempt.managed.Verification = selected
		} else {
			attempt.web.WebVerification = selected
		}
		return nil
	}
	if attempt.channel == domain.AutoLoginChannelAppleAccount {
		client, ok := s.client.(interface {
			RequestAccountVerification(context.Context, apple.AccountSession, string, int64) (apple.AccountSession, error)
		})
		if !ok {
			return wrapError(CodeVerificationMethodUnavailable, ErrAccountActionRequired, nil)
		}
		attempt.managed, err = client.RequestAccountVerification(attempt.appleCtx, attempt.managed, "sms", phone)
	} else {
		client, ok := s.client.(interface {
			RequestWebVerification(context.Context, apple.Session, string, int64) (apple.Session, error)
		})
		if !ok {
			return wrapError(CodeVerificationMethodUnavailable, ErrAccountActionRequired, nil)
		}
		attempt.web, err = client.RequestWebVerification(attempt.appleCtx, attempt.web, "sms", phone)
	}
	return mapAppleError(err, false)
}
