package hmesync

import (
	"context"
	"errors"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) EnsureHMEConnection(ctx context.Context, id int64, intent domain.HMEConnectionIntent) error {
	if !domain.ValidHMEConnectionIntent(intent) {
		return ErrHMEConnectionIntentInvalid
	}
	return s.ensureHMEOperation(ctx, id, intent, "")
}

// Operation callers enter here before acquiring Apple-operation or account
// locks, allowing the existing login worker to publish both checkpoints.
func (s *Service) ensureHMEOperation(ctx context.Context, id int64, intent, channel string) (resultErr error) {
	var nativeErr error
	defer func() {
		if resultErr != nil && nativeErr != nil && resultErr != nativeErr {
			resultErr = errors.Join(nativeErr, resultErr)
		}
	}()
	requiredChannel := ""
	switch intent {
	case domain.HMEIntentCreate:
		switch {
		case channel == domain.AutoLoginChannelICloudWeb || domain.WebOnlyCreation(ctx) || channel == "auto" && domain.ScheduledCreationChannel(ctx) == domain.AutoLoginChannelICloudWeb:
			requiredChannel = domain.AutoLoginChannelICloudWeb
		case channel == domain.AutoLoginChannelAppleAccount:
			requiredChannel = domain.AutoLoginChannelAppleAccount
		}
	case domain.HMEIntentManage:
		if channel == domain.AutoLoginChannelICloudWeb {
			requiredChannel = domain.AutoLoginChannelICloudWeb
		}
	}
	if requiredChannel == "" && intent != domain.HMEIntentWebmail {
		if !s.nativeHMEBypassed(ctx, id) {
			if native, err := s.nativeHMEDirectReady(ctx, id); err != nil {
				nativeErr = err
				if !s.rememberNativeHMEUnavailable(ctx, id, err) {
					return err
				}
			} else if native {
				return nil
			} else if s.nativeHME != nil && s.hasAuthenticatedNativeSession(ctx, id) {
				return nil
			}
		}
		if pause, ok := s.nativeHMEUnavailable.Load(id); ok {
			if pause, ok := pause.(nativeHMEPause); ok && pause.cause != nil && !pause.authBypass {
				nativeErr = pause.cause
			}
		}
	}
	if nativeErr != nil {
		x, err := s.readHMEConnection(ctx, id)
		if err != nil {
			return err
		}
		if s.hmeConnectionSatisfies(x.info, intent, requiredChannel) {
			return nil
		}
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return nativeErr
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nativeErr
	}
	if err != nil {
		return err
	}
	if domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return nativeErr
	}
	if !config.Enabled && config.CredentialsCiphertext == "" {
		return nativeErr
	}
	x, err := s.readHMEConnection(ctx, id)
	if err != nil {
		return err
	}
	if s.hmeConnectionSatisfies(x.info, intent, requiredChannel) {
		return nil
	}
	channels := s.hmeRequiredChannels(x, intent, requiredChannel, hmeOperationDemand)
	canPromotePending := !x.configured && config.CredentialsCiphertext != "" && x.info.LocalDeviceReady
	if !x.info.AutoConnectCapable && !canPromotePending {
		if err := s.hmePendingOperationError(x, intent, channels); err != nil {
			return err
		}
		return nativeErr
	}
	// Fix the selected channel while waiting; another channel's failure does
	// not change the durable request that was just queued.
	requestChannel := requiredChannel
	if requestChannel == "" && len(channels) == 1 && (intent == domain.HMEIntentSync || intent == domain.HMEIntentCreate) {
		requestChannel = channels[0]
	}
	info, err := s.requestHMEConnection(ctx, 0, id, intent, requestChannel, hmeOperationDemand)
	if err != nil {
		return hmeOperationConnectionError(info, err)
	}
	if s.hmeConnectionSatisfies(info, intent, requiredChannel) {
		return nil
	}
	expectedRevision := config.Revision
	if currentConfig, cfgErr := repo.GetAccountAutoLoginConfig(ctx, id); cfgErr == nil && currentConfig.Enabled {
		expectedRevision = currentConfig.Revision
	}
	waitCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-ticker.C:
			x, err = s.readHMEConnection(waitCtx, id)
			if err != nil {
				return err
			}
			if s.hmeConnectionSatisfies(x.info, intent, requiredChannel) {
				return nil
			}
			if x.config.Revision != expectedRevision || !x.config.Enabled {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			if err := s.hmePendingOperationError(x, intent, channels); err != nil {
				return err
			}
		}
	}
}

func (s *Service) hmePendingOperationError(x hmeConnectionSnapshot, intent domain.HMEConnectionIntent, channels []string) error {
	if !x.account.Enabled || domain.NormalizeMailboxType(x.account.MailboxType) != domain.MailboxTypeICloud {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if intent == domain.HMEIntentWebmail && !webmailReceiveMode(x.account.ReceiveMode) {
		info := x.info
		info.RequiredAction = &domain.HMEConnectionAction{Code: "receive_mode_required"}
		return hmeOperationConnectionError(info, ErrHMEConnectionActionRequired)
	}
	if intent == domain.HMEIntentWebmail && x.info.Channels.ICloudWeb.Status == StatusAuthenticated && !x.info.Operations.Webmail {
		info := x.info
		info.RequiredAction = &domain.HMEConnectionAction{Code: "webmail_unavailable"}
		return hmeOperationConnectionError(info, ErrHMEConnectionActionRequired)
	}
	for _, channel := range channels {
		if channel == domain.AutoLoginChannelAppleAccount && x.info.Channels.AppleAccount.Status == StatusAuthenticated ||
			channel == domain.AutoLoginChannelICloudWeb && x.info.Channels.ICloudWeb.Status == StatusAuthenticated {
			continue
		}
		if action := x.actions[channel]; action != nil {
			info := x.info
			info.RequiredAction = action
			return hmeOperationConnectionError(info, ErrHMEConnectionActionRequired)
		}
		state := x.states[channel]
		if state.NextAttemptAt != nil && state.NextAttemptAt.After(s.now()) && state.Status != "logging_in" && state.Status != "waiting_code" {
			info := x.info
			if info.NextRetryAt == nil || state.NextAttemptAt.Before(*info.NextRetryAt) {
				next := *state.NextAttemptAt
				info.NextRetryAt = &next
			}
			return hmeOperationConnectionError(info, ErrHMEConnectionRetryWait)
		}
	}
	return nil
}

type connectionRetryWaitError struct {
	nextRetryAt *time.Time
}

func (e *connectionRetryWaitError) Error() string {
	return ErrHMEConnectionRetryWait.Error()
}

func (e *connectionRetryWaitError) Unwrap() error {
	return ErrHMEConnectionRetryWait
}

// ConnectionRetryAfter returns the remaining cooldown duration for a wrapped
// ErrHMEConnectionRetryWait error, if known.
func ConnectionRetryAfter(err error, now time.Time) time.Duration {
	var waitErr *connectionRetryWaitError
	if !errors.As(err, &waitErr) || waitErr == nil || waitErr.nextRetryAt == nil {
		return 0
	}
	if d := waitErr.nextRetryAt.Sub(now); d > 0 {
		return d
	}
	return 0
}

func hmeOperationConnectionError(info domain.HMEConnectionInfo, err error) error {
	if errors.Is(err, ErrHMEConnectionRetryWait) {
		var cause error = err
		if info.NextRetryAt != nil {
			next := *info.NextRetryAt
			cause = &connectionRetryWaitError{nextRetryAt: &next}
		}
		return wrapError(CodeConnectionRetryWait, ErrHMEConnectionRetryWait, cause)
	}
	if errors.Is(err, ErrHMEConnectionActionRequired) {
		if info.RequiredAction != nil {
			switch info.RequiredAction.Code {
			case "terms_update", "account_repair":
				return mapAppleError(&apple.Error{Kind: apple.ErrTermsRequired, AccountAction: &apple.AccountActionDiagnostics{Reason: info.RequiredAction.Code}}, false)
			case "credentials_required":
				return wrapError(CodeCredentialsInvalid, ErrCredentialsInvalid, err)
			}
		}
		return wrapError(CodeAccountActionRequired, ErrAccountActionRequired, err)
	}
	return err
}
