package hmesync

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

// NativeHMEBackend owns device credentials and delegate renewal independently
// of browser authentication. Availability reads local material only.
type NativeHMEBackend interface {
	NativeHMEAvailable(context.Context, int64) (bool, error)
	NativeHMEList(context.Context, int64) (apple.ListResult, error)
	NativeHMEGenerate(context.Context, int64) (apple.Alias, error)
	NativeHMEReserve(context.Context, int64, string, string, string) (apple.Alias, error)
	NativeHMEUpdateMetadata(context.Context, int64, string, string, string) error
	NativeHMEDeactivate(context.Context, int64, string) error
	NativeHMEReactivate(context.Context, int64, string) error
	NativeHMEDelete(context.Context, int64, string) error
	NativeHMEUpdateForwardTo(context.Context, int64, string) error
}

var errNativeHMEFallback = errors.New("native HME discovery selected an existing legacy channel")

type nativeCreationAttemptKey struct{}
type nativeCreationAttempt struct{ claimed bool }

const (
	nativeHMEAuthBypassTTL = 6 * time.Hour
	nativeHMEMissingTTL    = 30 * time.Minute
)

type nativeHMEPause struct {
	version    string
	until      time.Time
	cause      error
	authBypass bool
}

func (s *Service) SetNativeHMEBackend(backend NativeHMEBackend) { s.nativeHME = backend }

func (s *Service) nativeHMECacheNow() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Service) HasNativeHME(ctx context.Context, id int64) (bool, error) {
	if s.nativeHME == nil {
		return false, nil
	}
	version, err := s.nativeHMEVersion(ctx, id)
	if err != nil {
		return false, err
	}
	if unavailable, ok := s.nativeHMEUnavailable.Load(id); ok {
		switch value := unavailable.(type) {
		case nativeHMEPause:
			if value.version == version && s.nativeHMECacheNow().Before(value.until) {
				return false, nil
			}
		}
		s.nativeHMEUnavailable.Delete(id)
	}
	ready, err := s.nativeHME.NativeHMEAvailable(ctx, id)
	if s.rememberNativeHMEUnavailable(ctx, id, err) {
		return false, nil
	}
	return ready, mapAppleError(err, false)
}

func isNativeHMEEndpointAuthRejected(err error) bool {
	if err == nil || !errors.Is(err, apple.ErrHMEAuthentication) {
		return false
	}
	if errors.Is(err, applenative.ErrNativeSessionExpired) || errors.Is(err, domain.ErrNativeAuthRequired) {
		return false
	}
	var recoveryErr *applenative.NativeSessionRecoveryError
	if errors.As(err, &recoveryErr) {
		return false
	}
	return true
}

func nativeHMEAuthFailure(err error) bool {
	if _, ok := err.(*applenative.NativeSessionRecoveryError); ok {
		return true
	}
	if err == nil {
		return false
	}
	if err == domain.ErrNativeAuthRequired || err == applenative.ErrNativeSessionExpired || err == ErrSessionExpired {
		return true
	}
	var appleErr *apple.Error
	if errors.As(err, &appleErr) && (appleErr.Kind == apple.ErrHMEAuthentication || appleErr.StatusCode == http.StatusUnauthorized || appleErr.StatusCode == 421) {
		return true
	}
	if coded, ok := err.(*codedError); ok {
		return (coded.kind == ErrSessionExpired || coded.kind == ErrUpstream) && nativeHMEAuthFailure(coded.cause)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		children := wrapped.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !nativeHMEAuthFailure(child) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return nativeHMEAuthFailure(wrapped.Unwrap())
	}
	return false
}

func (s *Service) legacyHMEReady(ctx context.Context, id int64) bool {
	web, err := s.GetSession(ctx, id)
	if err == nil && web.Status == StatusAuthenticated {
		return true
	}
	managed, err := s.GetAccountSession(ctx, id)
	return err == nil && managed.Status == StatusAuthenticated
}

// hasAuthenticatedNativeSession reports whether the account already holds an
// authenticated native device session. Under Native-First, such accounts do
// not automatically probe or silently fall back to legacy Web HME channels.
func (s *Service) hasAuthenticatedNativeSession(ctx context.Context, id int64) bool {
	if id < 1 || s == nil || s.repo == nil {
		return false
	}
	repo, ok := s.repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	})
	if !ok {
		return false
	}
	sess, err := repo.GetNativeSession(ctx, id)
	return err == nil && sess.Status == "authenticated"
}

func (s *Service) allowNativeWebFallback(ctx context.Context, id int64) bool {
	return !s.hasAuthenticatedNativeSession(ctx, id)
}

// Forwarding requires premiumMailSettingsURL even with a valid device login.
// Only a definite capability failure permits switching a native write to Web.
func (s *Service) forwardingWebFallback(ctx context.Context, id int64, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if nativeHMECapabilityMissing(err) {
		s.rememberMissingNativeHME(ctx, id)
		return true
	}
	return s.rememberNativeHMEUnavailable(ctx, id, err)
}

func nativeHMECapabilityMissing(err error) bool {
	return (errors.Is(err, apple.ErrHMEUnavailable) || errors.Is(err, ErrHMEUnavailable)) && nativeUnavailableOnly(err)
}

func (s *Service) nativeHMEForOperation(ctx context.Context, id int64) (bool, error) {
	ready, err := s.HasNativeHME(ctx, id)
	if nativeHMEAuthFailure(err) && s.allowNativeWebFallback(ctx, id) && s.legacyHMERecoverable(ctx, id) {
		return false, nil
	}
	return ready, err
}

func (s *Service) nativeHMEVersion(ctx context.Context, id int64) (string, error) {
	if backend, ok := s.nativeHME.(interface {
		NativeHMESessionVersion(context.Context, int64) (string, error)
	}); ok {
		return backend.NativeHMESessionVersion(ctx, id)
	}
	return "", nil
}

func (s *Service) nativeHMEDirectReady(ctx context.Context, id int64) (bool, error) {
	ready, err := s.HasNativeHME(ctx, id)
	if err != nil || !ready {
		return false, err
	}
	if backend, ok := s.nativeHME.(interface {
		NativeHMEDirectReady(context.Context, int64) (bool, error)
	}); ok {
		ready, err := backend.NativeHMEDirectReady(ctx, id)
		return ready, mapAppleError(err, false)
	}
	return ready, nil
}

func (s *Service) discoverNativeHMEOnDemand(ctx context.Context, id int64) error {
	direct, err := s.nativeHMEDirectReady(ctx, id)
	if err != nil || direct {
		return err
	}
	if s.nativeHMEHasAuthBypass(ctx, id) {
		_, listErr := s.nativeHME.NativeHMEList(ctx, id)
		if listErr == nil {
			s.InvalidateNativeHMEAvailability(id)
			return nil
		}
		if isNativeHMEEndpointAuthRejected(listErr) {
			s.storeNativeHMEAuthBypass(ctx, id, listErr)
			return nil
		}
		return listErr
	}
	if refresher, ok := s.nativeHME.(interface {
		RefreshNativeHMEOnDemand(context.Context, int64) (bool, error)
	}); ok {
		s.InvalidateNativeHMEAvailability(id)
		ready, err := refresher.RefreshNativeHMEOnDemand(ctx, id)
		if errors.Is(err, apple.ErrTermsRequired) {
			return err
		}
		if err == nil && !ready {
			if s.nativeHMEOmitted(ctx, id) {
				_ = s.rememberNativeHMEUnavailable(ctx, id, applenative.ErrNativeHMEUnavailable)
			}
			return nil
		}
		if err != nil {
			_ = s.rememberNativeHMEUnavailable(ctx, id, err)
		}
		return err
	}
	discoverer, ok := s.nativeHME.(interface {
		DiscoverNativeHME(context.Context, int64) (bool, error)
	})
	if !ok {
		return nil
	}
	avail, err := s.HasNativeHME(ctx, id)
	if err != nil || !avail {
		return err
	}
	ready, err := discoverer.DiscoverNativeHME(ctx, id)
	if err == nil && !ready {
		_ = s.rememberNativeHMEUnavailable(ctx, id, applenative.ErrNativeHMEUnavailable)
		return nil
	}
	if err != nil {
		_ = s.rememberNativeHMEUnavailable(ctx, id, err)
	}
	return err
}

func (s *Service) nativeHMEHasAuthBypass(ctx context.Context, id int64) bool {
	if s == nil || s.nativeHME == nil {
		return false
	}
	unavailable, ok := s.nativeHMEUnavailable.Load(id)
	if !ok {
		return false
	}
	value, ok := unavailable.(nativeHMEPause)
	if !ok || !value.authBypass || !s.nativeHMECacheNow().Before(value.until) {
		return false
	}
	version, err := s.nativeHMEVersion(ctx, id)
	return err == nil && value.version == version
}

func (s *Service) nativeHMEBypassed(ctx context.Context, id int64) bool {
	if s == nil || s.nativeHME == nil {
		return false
	}
	if s.nativeHMEOmitted(ctx, id) {
		return true
	}
	if unavailable, ok := s.nativeHMEUnavailable.Load(id); ok {
		if value, ok := unavailable.(nativeHMEPause); ok && (value.cause == nil || value.authBypass) && s.nativeHMECacheNow().Before(value.until) {
			if version, err := s.nativeHMEVersion(ctx, id); err == nil && value.version == version {
				return true
			}
		}
	}
	return false
}

func (s *Service) nativeHMEOmitted(ctx context.Context, id int64) bool {
	if s.nativeHME == nil {
		return false
	}
	if unavailable, ok := s.nativeHMEUnavailable.Load(id); ok {
		if value, ok := unavailable.(nativeHMEPause); ok && value.cause == nil && s.nativeHMECacheNow().Before(value.until) {
			if version, err := s.nativeHMEVersion(ctx, id); err == nil && value.version == version {
				return true
			}
		}
	}
	if backend, ok := s.nativeHME.(interface {
		NativeHMEOmitted(context.Context, int64) (bool, error)
	}); ok {
		omitted, err := backend.NativeHMEOmitted(ctx, id)
		return err == nil && omitted
	}
	return false
}

func (s *Service) coalesceNativeHMEOmittedError(ctx context.Context, id int64, fallbackTriggered bool, err error) error {
	if err == nil || (!fallbackTriggered && !s.nativeHMEOmitted(ctx, id)) {
		return err
	}
	if errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired) {
		return wrapError(CodeHMEUnavailable, ErrHMEUnavailable, applenative.ErrNativeHMEUnavailable)
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusMisdirectedRequest &&
		!apple.IsRateLimited(err) && ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return wrapError(CodeHMEUnavailable, ErrHMEUnavailable, applenative.ErrNativeHMEUnavailable)
	}
	return err
}

func (s *Service) rememberNativeHMEUnavailable(ctx context.Context, id int64, err error) bool {
	if !s.allowNativeWebFallback(ctx, id) {
		return false
	}
	if nativeHMEAuthFailure(err) && s.legacyHMERecoverable(ctx, id) {
		version, versionErr := s.nativeHMEVersion(ctx, id)
		if versionErr == nil {
			s.cacheNativeHMEUnavailable(id, nativeHMEPause{version: version, until: s.nativeHMECacheNow().Add(time.Minute), cause: mapAppleError(err, false)})
		}
		return true
	}
	if !nativeHMECapabilityMissing(err) {
		return false
	}
	s.rememberMissingNativeHME(ctx, id)
	return true
}

func (s *Service) storeNativeHMEAuthBypass(ctx context.Context, id int64, err error) {
	version, versionErr := s.nativeHMEVersion(ctx, id)
	if versionErr == nil {
		s.cacheNativeHMEUnavailable(id, nativeHMEPause{
			version:    version,
			until:      s.nativeHMECacheNow().Add(nativeHMEAuthBypassTTL),
			cause:      mapAppleError(err, false),
			authBypass: true,
		})
	}
}

func (s *Service) rememberNativeHMEAuthBypass(ctx context.Context, id int64, err error) bool {
	if !isNativeHMEEndpointAuthRejected(err) || !s.legacyHMERecoverable(ctx, id) {
		return false
	}
	s.storeNativeHMEAuthBypass(ctx, id, err)
	return true
}

func (s *Service) rememberMissingNativeHME(ctx context.Context, id int64) {
	version, versionErr := s.nativeHMEVersion(ctx, id)
	if versionErr == nil {
		s.cacheNativeHMEUnavailable(id, nativeHMEPause{version: version, until: s.nativeHMECacheNow().Add(nativeHMEMissingTTL)})
	}
}

// Local reads only: directory callers may hold the Apple operation lock.
// The caller reconnects after releasing it; ambiguous writes never enter here.
func (s *Service) legacyHMERecoverable(ctx context.Context, id int64) bool {
	if s.legacyHMEReady(ctx, id) {
		return true
	}
	repo, ok := s.repo.(automaticLoginRepository)
	_, demands := s.repo.(hmeConnectionDemandRepository)
	if !ok || !demands || !s.hasAutomaticLoginCipher() || s.requireLocalDeviceReady(ctx, id) != nil {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil || !config.Enabled || domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return false
	}
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false
	}
	credentials, err := s.decryptAccountAutoLogin(account, config.CredentialsCiphertext)
	ready := err == nil && strings.TrimSpace(credentials.Password) != "" && !credentials.DeviceOnboardPending
	credentials = secure.AccountAutoLoginCredentials{}
	if !ready {
		return false
	}
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		if s.requireAutomaticFirstLoginReady(ctx, id, channel) == nil {
			state, err := repo.GetAccountAutoLoginState(ctx, id, channel)
			if errors.Is(err, store.ErrNotFound) || err == nil && state.ConfigRevision == config.Revision && state.Status != "needs_action" {
				return true
			}
		}
	}
	return false
}

// InvalidateNativeHMEAvailability refreshes discovery after subscription or
// family membership changes, even when the native session stays unchanged.
func (s *Service) InvalidateNativeHMEAvailability(id int64) {
	if id <= 0 {
		s.nativeHMEUnavailable.Clear()
		return
	}
	s.nativeHMEUnavailable.Delete(id)
}

func (s *Service) cacheNativeHMEUnavailable(id int64, value any) {
	s.operationMu.Lock()
	defer s.operationMu.Unlock()
	count := 0
	var oldest any
	s.nativeHMEUnavailable.Range(func(key, _ any) bool {
		if oldest == nil {
			oldest = key
		}
		count++
		return count < 4096
	})
	if count >= 4096 {
		s.nativeHMEUnavailable.Delete(oldest)
	}
	s.nativeHMEUnavailable.Store(id, value)
}

// A readback reporting unavailable must not hide an independent write failure.
func nativeUnavailableOnly(err error) bool {
	if err == nil {
		return true
	}
	if err == apple.ErrHMEUnavailable || err == ErrHMEUnavailable {
		return true
	}
	if coded, ok := err.(*codedError); ok {
		if coded.kind != ErrHMEUnavailable && coded.kind != ErrAliasConfirmationPending && coded.kind != ErrUpstream {
			return false
		}
		return nativeUnavailableOnly(coded.cause)
	}
	if upstream, ok := err.(*apple.Error); ok {
		return upstream.Kind == apple.ErrHMEUnavailable && nativeUnavailableOnly(upstream.Err)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		for _, child := range wrapped.Unwrap() {
			if !nativeUnavailableOnly(child) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return wrapped.Unwrap() != nil && nativeUnavailableOnly(wrapped.Unwrap())
	}
	return false
}

func webmailReceiveMode(mode string) bool {
	mode = domain.NormalizeReceiveMode(mode)
	return mode == domain.ReceiveModeWebmail || mode == domain.ReceiveModeNative
}

// A native reservation may already have succeeded. Reuse its address and key;
// an absent legacy observation keeps it pending rather than generating again.
func (s *Service) reconcileNativeCandidateLegacy(ctx context.Context, id int64, probe bool) (created domain.Alias, handled bool, resultErr error) {
	repo, ok := s.repo.(nativeCandidateRepository)
	if !ok {
		return domain.Alias{}, false, nil
	}
	pending, err := repo.GetPendingAutoAliasConfirmationForChannel(ctx, id, domain.ReceiveModeNative)
	if errors.Is(err, store.ErrNotFound) {
		return domain.Alias{}, false, nil
	}
	if err != nil {
		return domain.Alias{}, false, err
	}
	// Historical candidates without native provenance retain the existing flow.
	if pending.CreationChannel != domain.ReceiveModeNative {
		return domain.Alias{}, false, nil
	}
	if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
		return domain.Alias{}, true, isoErr
	}
	if err := s.ensureHMEOperation(ctx, id, domain.HMEIntentSync, ""); err != nil {
		return domain.Alias{}, true, markPendingConfirmation(err)
	}
	err = s.withNativeHMEOperation(ctx, id, func(ctx context.Context, account domain.Account) error {
		if err := s.checkAntiBanGuard(ctx, account, false); err != nil {
			return err
		}
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
			return isoErr
		}
		directory, err := s.readSyncDirectory(ctx, account)
		if err != nil {
			return markPendingConfirmation(err)
		}
		aliases, _, err := directory.filterAliases(account.Email)
		if err != nil {
			return markPendingConfirmation(err)
		}
		remote, found := findAppleAlias(aliases, pending.Address)
		forward := domain.NormalizeEmail(directory.list.SelectedForwardTo)
		if !found || !remote.IsActive || forward == "" || !sameEmail(remote.ForwardToEmail, forward) {
			return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil))
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		return s.locker.WithAccountLock(persistCtx, id, func() error {
			if err := s.nativeAccountUnchanged(persistCtx, account); err != nil {
				return err
			}
			if !directory.fromAccount && !directory.fromNative {
				if _, err := s.saveSession(persistCtx, id, directory.web); err != nil {
					return wrapPersistenceError(err)
				}
			}
			var err error
			created, err = repo.ConfirmNativeAliasCandidate(persistCtx, account, pending.ID)
			return err
		})
	})
	return created, true, err
}

func (s *Service) nativeAccountUnchanged(ctx context.Context, expected domain.Account) error {
	current, err := s.repo.GetAccount(ctx, expected.ID)
	if err != nil {
		return err
	}
	if !current.Enabled {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if !sameIdentity(identityOf(current), identityOf(expected)) || !sameAccountProxy(current.Proxy, expected.Proxy) {
		return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	return nil
}

func (s *Service) withNativeHMEOperation(ctx context.Context, id int64, operation func(context.Context, domain.Account) error) error {
	ctx, finish, err := s.beginRuntimeFlow(ctx, id)
	if err != nil {
		return err
	}
	defer finish()
	release, err := s.acquireOperation(ctx, id)
	if err != nil {
		return err
	}
	defer release()
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	account.Proxy = cloneAccountProxy(account.Proxy)
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	return operation(ctx, account)
}

type nativeCandidateRepository interface {
	GetPendingAutoAliasConfirmationForChannel(context.Context, int64, string) (domain.PendingAliasAPIKey, error)
	CountAliasCreationOccupancy(context.Context, int64) (int, error)
	CreateNativeAliasCandidate(context.Context, domain.Account, domain.Alias, string) (domain.Alias, error)
	ConfirmNativeAliasCandidate(context.Context, domain.Account, int64) (domain.Alias, error)
	SaveAliasCreationCandidateDetail(context.Context, int64, int64, string, string) error
}

func (s *Service) createNativeAlias(ctx context.Context, id int64, channel string, probe bool) (created domain.Alias, resultErr error) {
	if channel != "auto" && channel != "apple_account" && channel != "icloud_web" && channel != "apple_native" {
		return domain.Alias{}, errors.New("invalid alias creation channel")
	}
	repo, ok := s.repo.(nativeCandidateRepository)
	if !ok {
		return domain.Alias{}, errors.New("native alias candidate persistence is unavailable")
	}
	if !s.hasPendingAPIKeyCipher() {
		return domain.Alias{}, errors.New("automatic alias key encryption is unavailable")
	}
	domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhasePreparing, autoCreatePreparingPercent, 0)
	defer func() {
		resultErr = s.observePacing503(ctx, id, resultErr, probe)
		if !probe {
			budget, _ := s.repo.(appleCreationBudgetRepository)
			resultErr = s.pauseCreationOnRateLimit(ctx, budget, id, resultErr)
		}
		if resultErr == nil {
			domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseCompleted, 100, 0)
		} else if Code(resultErr) == CodeAliasConfirmationPending {
			domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 0)
		} else {
			domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseFailed, autoCreateConfirmingPercent, 0)
		}
	}()
	err := s.withNativeHMEOperation(ctx, id, func(ctx context.Context, account domain.Account) error {
		if err := s.checkAntiBanGuard(ctx, account, true); err != nil {
			return err
		}
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
			return isoErr
		}
		pending, pendingErr := repo.GetPendingAutoAliasConfirmationForChannel(ctx, id, "apple_native")
		if pendingErr != nil && !errors.Is(pendingErr, store.ErrNotFound) {
			return pendingErr
		}
		listedAt := s.now()
		list, err := s.nativeHME.NativeHMEList(ctx, id)
		if err != nil {
			return mapAppleError(err, false)
		}
		if _, _, err := filterNativeAliases(list, account.Email); err != nil {
			return err
		}
		forward := domain.NormalizeEmail(list.SelectedForwardTo)
		if forward == "" {
			if len(list.Aliases) == 0 {
				if initTarget := s.selectInitialForwardingTarget(ctx, account, list.ForwardToEmails); initTarget != "" {
					if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
						return isoErr
					}
					domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseInitializingForwarding, autoCreateInitializingForwardingPercent, 0)
					updateErr := mapAppleError(s.nativeHME.NativeHMEUpdateForwardTo(ctx, id, initTarget), false)
					if forwardingWriteRejected(updateErr) {
						return updateErr
					}
					verifyCtx, cancelVerify := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
					verified, verifyErr := s.nativeHME.NativeHMEList(verifyCtx, id)
					cancelVerify()
					if verifyErr != nil {
						return errors.Join(updateErr, mapAppleError(verifyErr, false))
					}
					if _, _, err := filterNativeAliases(verified, account.Email); err != nil {
						return errors.Join(updateErr, err)
					}
					list = verified
					if updateErr == nil && len(list.Aliases) == 0 && domain.NormalizeEmail(list.SelectedForwardTo) == "" {
						list.SelectedForwardTo = initTarget
					}
					forward = domain.NormalizeEmail(list.SelectedForwardTo)
					if forward != "" && !sameEmail(forward, initTarget) {
						return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
					}
					if forward == "" && updateErr != nil {
						return errors.Join(wrapError(CodeForwardingTargetMissing, ErrForwardingTargetMissing, nil), updateErr)
					}
				}
			}
			if forward == "" {
				return wrapError(CodeForwardingTargetMissing, ErrForwardingTargetMissing, nil)
			}
		}
		confirm := func(pending domain.PendingAliasAPIKey, remote apple.Alias) error {
			if !sameEmail(remote.HME, pending.Address) || !remote.IsActive || !sameEmail(remote.ForwardToEmail, forward) {
				return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil))
			}
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			defer cancel()
			return s.locker.WithAccountLock(persistCtx, id, func() error {
				if err := s.nativeAccountUnchanged(persistCtx, account); err != nil {
					return err
				}
				var err error
				created, err = repo.ConfirmNativeAliasCandidate(persistCtx, account, pending.ID)
				return err
			})
		}
		if pendingErr == nil {
			if remote, found := findAppleAlias(list.Aliases, pending.Address); found {
				return confirm(pending, remote)
			}
			if pending.CreationChannel != "apple_native" || pending.CreationRemoteID != "" {
				return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil))
			}
			if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
				return isoErr
			}
			// Resume only this exact generated address; a second generation would
			// lose the persisted credential after an interrupted reservation.
			reserved, reserveErr := s.nativeHME.NativeHMEReserve(ctx, id, pending.Address, pending.Label, "")
			if errors.Is(reserveErr, apple.ErrCreationNotAllowed) || errors.Is(reserveErr, apple.ErrTermsRequired) {
				return markPendingConfirmation(mapAppleError(reserveErr, false))
			}
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
			defer cancel()
			if reserved.HME != "" && !sameEmail(reserved.HME, pending.Address) {
				return markPendingConfirmation(wrapError(CodeAccountMismatch, ErrAccountMismatch, nil))
			}
			if reserved.AnonymousID != "" && reserveErr == nil {
				if err := repo.SaveAliasCreationCandidateDetail(readCtx, id, pending.ID, "apple_native", reserved.AnonymousID); err != nil {
					return markPendingConfirmation(wrapPersistenceError(err))
				}
			}
			confirmed, readErr := s.nativeHME.NativeHMEList(readCtx, id)
			if readErr == nil {
				if _, _, err := filterNativeAliases(confirmed, account.Email); err != nil {
					return markPendingConfirmation(err)
				}
				if remote, found := findAppleAlias(confirmed.Aliases, pending.Address); found {
					return confirm(pending, remote)
				}
			}
			return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, errors.Join(mapAppleError(reserveErr, false), mapAppleError(readErr, false))))
		}
		hasIntent, err := s.hasCreationIntent(ctx, id)
		if err != nil {
			return err
		}
		if !hasIntent {
			count, err := repo.CountAliasCreationOccupancy(ctx, id)
			if err != nil {
				return err
			}
			if count >= domain.MaxEnabledAliasesPerAccount {
				return store.ErrAliasLimit
			}
		}
		var nativeClaimedAt time.Time
		nativeBudgetClaimed := false
		nativeRemoteStarted := false
		defer func() {
			if !nativeRemoteStarted {
				s.releaseCreationAttemptDetached(ctx, id, nativeClaimedAt)
			}
		}()
		claimNativeBudget := func() error {
			if probe || nativeBudgetClaimed {
				return nil
			}
			budget, ok := s.repo.(appleCreationBudgetRepository)
			if !ok {
				return nil
			}
			now := s.now()
			if err := s.claimBackgroundCreationBudget(ctx, budget, id, now, probe); err != nil {
				return err
			}
			nativeClaimedAt = now
			nativeBudgetClaimed = true
			if attempt, ok := ctx.Value(nativeCreationAttemptKey{}).(*nativeCreationAttempt); ok {
				attempt.claimed = true
			}
			return nil
		}
		if !hasIntent {
			if err := claimNativeBudget(); err != nil {
				return err
			}
		}
		preparedIntent, err := s.prepareCreationIntent(ctx, account, domain.ReceiveModeNative, list.Aliases, listedAt)
		if err != nil {
			return err
		}
		label, note := preparedIntent.label, preparedIntent.note
		digest, prefix, key := preparedIntent.apiKeyHash, preparedIntent.apiKeyPrefix, preparedIntent.apiKeyCiphertext
		recovery := preparedIntent.recovery
		intent := recovery.intent
		if intent != nil {
			ctx = creationIntentContext(ctx, intent)
		}
		generated := recovery.alias
		if !recovery.resumed {
			domain.ReportAliasCreationProgress(ctx, domain.AliasCreationPhaseReserving, autoCreateReservingPercent, 0)
			if err := claimNativeBudget(); err != nil {
				_ = s.releaseCreationIntent(ctx, intent)
				return err
			}
			if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
				if attempt, ok := ctx.Value(nativeCreationAttemptKey{}).(*nativeCreationAttempt); ok && nativeBudgetClaimed {
					attempt.claimed = false
				}
				_ = s.releaseCreationIntent(ctx, intent)
				return isoErr
			}
			if err := s.checkpointCreationIntent(ctx, intent, "", "", true); err != nil {
				return markPendingConfirmation(wrapPersistenceError(err))
			}
			nativeRemoteStarted = true
			remoteCtx, cancelRemote := creationIntentRemoteContext(ctx, intent)
			generated, err = s.nativeHME.NativeHMEGenerate(remoteCtx, id)
			cancelRemote()
			if err != nil {
				mapped := mapAppleError(err, false)
				definitelyFailed := remoteCreationDefinitelyFailed(err)
				unavailableOnly := nativeUnavailableOnly(err)
				authFail := nativeHMEAuthFailure(err)
				httpStatus := 0
				serviceCode := ""
				upstreamOp := ""
				var upstream *apple.Error
				if errors.As(err, &upstream) && upstream != nil {
					httpStatus = upstream.StatusCode
					serviceCode = upstream.ServiceCode
					upstreamOp = upstream.Op
				}
				slog.Warn("native_hme_generate_failed",
					"account_id", id,
					"code", Code(mapped),
					"http_status", httpStatus,
					"service_code", serviceCode,
					"upstream_op", upstreamOp,
					"native_auth_fail", authFail,
					"native_unavailable_only", unavailableOnly,
					"definitely_failed", definitelyFailed,
				)
				if definitelyFailed || unavailableOnly || authFail {
					// Confirm remote generation never succeeded so defer releases the
					// claimed attempt instead of burning a slot, and reset attempt.claimed
					// so a legacy fallback still records its own budget attempt.
					nativeRemoteStarted = false
					if attempt, ok := ctx.Value(nativeCreationAttemptKey{}).(*nativeCreationAttempt); ok && nativeBudgetClaimed {
						attempt.claimed = false
					}
					if releaseErr := s.releaseCreationIntent(ctx, intent); releaseErr != nil {
						return markPendingConfirmation(errors.Join(mapped, wrapPersistenceError(releaseErr)))
					}
					return mapped
				}
				return markPendingConfirmation(mapped)
			}
		}
		address, err := normalizeAutoAliasAddress(generated.HME)
		if err != nil {
			return markPendingConfirmation(err)
		}
		if err := s.checkpointCreationIntent(ctx, intent, address, generated.AnonymousID, false); err != nil {
			return markPendingConfirmation(wrapPersistenceError(err))
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		var candidate domain.Alias
		err = s.locker.WithAccountLock(persistCtx, id, func() error {
			if err := s.nativeAccountUnchanged(persistCtx, account); err != nil {
				return err
			}
			var err error
			candidate, err = repo.CreateNativeAliasCandidate(persistCtx, account, domain.Alias{AccountID: id, Address: address,
				Label: label, CreationRemoteID: generated.AnonymousID, APIKeyHash: digest, APIKeyPrefix: prefix}, key)
			return err
		})
		cancel()
		if errors.Is(err, store.ErrAliasOwnershipConflict) {
			return wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, err)
		}
		if err != nil {
			return wrapPersistenceError(err)
		}
		if candidate.Enabled {
			created = candidate
			return nil
		}
		if candidate.LastSyncError != domain.AppleAliasConfirmationPending {
			return wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
		}
		if recovery.resumed {
			if recovery.missing || !generated.IsActive {
				return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil))
			}
			return confirm(domain.PendingAliasAPIKey{Alias: candidate}, generated)
		}
		nativeRemoteStarted = true
		if isoErr := s.checkScheduledSelfHealIsolation(ctx, id, probe); isoErr != nil {
			return isoErr
		}
		reserved, reserveErr := s.nativeHME.NativeHMEReserve(ctx, id, address, label, note)
		if errors.Is(reserveErr, apple.ErrCreationNotAllowed) || errors.Is(reserveErr, apple.ErrTermsRequired) {
			return markPendingConfirmation(mapAppleError(reserveErr, false))
		}
		if reserved.HME != "" && !sameEmail(reserved.HME, address) {
			return markPendingConfirmation(wrapError(CodeAccountMismatch, ErrAccountMismatch, nil))
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
		defer cancel()
		if reserved.AnonymousID != "" && reserveErr == nil {
			if err := repo.SaveAliasCreationCandidateDetail(readCtx, id, candidate.ID, "apple_native", reserved.AnonymousID); err != nil {
				return markPendingConfirmation(wrapPersistenceError(err))
			}
		}
		confirmed, readErr := s.nativeHME.NativeHMEList(readCtx, id)
		if readErr == nil {
			if _, _, err := filterNativeAliases(confirmed, account.Email); err != nil {
				return markPendingConfirmation(err)
			}
			if remote, found := findAppleAlias(confirmed.Aliases, address); found {
				return confirm(domain.PendingAliasAPIKey{Alias: candidate}, remote)
			}
		}
		return markPendingConfirmation(wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, errors.Join(mapAppleError(reserveErr, false), mapAppleError(readErr, false))))
	})
	return created, err
}

// Only resume the explicit intent that was waiting before creation began.
func (s *Service) pendingFirstAliasForwarding(ctx context.Context, id int64) func(domain.Alias) {
	reconciler, ok := s.nativeHME.(interface {
		ReconcileFirstAliasForwarding(context.Context, domain.Account) error
	})
	if !ok || id < 1 {
		return nil
	}
	repo, ok := s.repo.(interface {
		GetMailSetupProgress(context.Context, domain.Account) (store.MailSetupProgress, error)
	})
	if !ok {
		return nil
	}
	owner, err := s.repo.GetAccount(ctx, id)
	if err != nil || owner.ID != id || !owner.Enabled || owner.LoginID() == "" {
		return nil
	}
	intent, err := repo.GetMailSetupProgress(ctx, owner)
	if err != nil || intent.ForwardStatus != "pending_first_alias" ||
		strings.TrimSpace(intent.ForwardID) == "" || domain.NormalizeEmail(intent.TargetEmail) == "" {
		return nil
	}
	return func(created domain.Alias) {
		if created.ID < 1 || !created.Enabled || created.AccountID != id {
			return
		}
		key := struct {
			accountID int64
			forwardID string
		}{id, intent.ForwardID}
		if _, busy := s.forwardingInFlight.LoadOrStore(key, struct{}{}); busy {
			return
		}
		defer s.forwardingInFlight.Delete(key)
		retryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
		defer cancel()
		current, err := s.repo.GetAccount(retryCtx, id)
		if err != nil || current.ID != id || !current.Enabled || !sameIdentity(identityOf(current), identityOf(owner)) {
			return
		}
		latest, err := repo.GetMailSetupProgress(retryCtx, current)
		if err != nil || latest.ForwardStatus != intent.ForwardStatus ||
			latest.ForwardID != intent.ForwardID || latest.TargetEmail != intent.TargetEmail {
			return
		}
		_ = reconciler.ReconcileFirstAliasForwarding(retryCtx, current)
	}
}

func (s *Service) nativeRemoteAlias(ctx context.Context, account domain.Account, address string) (apple.Alias, bool, error) {
	list, err := s.nativeHME.NativeHMEList(ctx, account.ID)
	if err != nil {
		return apple.Alias{}, false, mapAppleError(err, false)
	}
	aliases, _, err := filterNativeAliases(list, account.Email)
	if err != nil {
		return apple.Alias{}, false, err
	}
	remote, found := findAppleAlias(aliases, address)
	return remote, found, nil
}

// Device credentials bind the native directory to its account. Forwarding may
// use any verified target in that directory without changing alias ownership.
func filterNativeAliases(list apple.ListResult, accountEmail string) ([]apple.Alias, int, error) {
	aliases, err := normalizeDirectoryAliases(list.Aliases)
	if err != nil {
		return nil, 0, err
	}
	known := map[string]bool{domain.NormalizeEmail(accountEmail): true}
	validTarget := func(value string) bool {
		parsed, err := mail.ParseAddress(value)
		return err == nil && value != "" && domain.NormalizeEmail(parsed.Address) == value
	}
	for _, target := range list.ForwardToEmails {
		target = domain.NormalizeEmail(target)
		if !validTarget(target) {
			return nil, 0, wrapError(CodeUpstreamError, ErrUpstream, errors.New("Apple directory has an invalid forwarding target"))
		}
		known[target] = true
	}
	selected := domain.NormalizeEmail(list.SelectedForwardTo)
	if selected != "" {
		if !validTarget(selected) || len(list.ForwardToEmails) > 0 && !known[selected] {
			return nil, 0, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		known[selected] = true
	}
	inactive := 0
	for i := range aliases {
		forward := domain.NormalizeEmail(aliases[i].ForwardToEmail)
		if forward == "" || !known[forward] {
			return nil, 0, wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, nil)
		}
		aliases[i].ForwardToEmail = forward
		if !aliases[i].IsActive {
			inactive++
		}
	}
	return aliases, inactive, nil
}

func (s *Service) deleteNativeAlias(ctx context.Context, aliasID int64) error {
	repo := s.repo.(AliasDeletionRepository)
	initial, err := repo.GetAlias(ctx, aliasID)
	if err != nil {
		return err
	}
	return s.withNativeHMEOperation(ctx, initial.AccountID, func(ctx context.Context, account domain.Account) error {
		if err := s.checkAntiBanGuard(ctx, account, true); err != nil {
			return err
		}
		alias, err := repo.GetAlias(ctx, aliasID)
		if err != nil {
			return err
		}
		if alias.AccountID != account.ID || !sameEmail(alias.Address, initial.Address) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		if !alias.Enabled && alias.LastSyncError == domain.AppleAliasConfirmationPending {
			return wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
		}
		remote, found, err := s.nativeRemoteAlias(ctx, account, alias.Address)
		if err != nil {
			if risk, ok := classifyAutoLoginRiskError(err); ok {
				s.recordAntiBanRisk(ctx, account, "", risk)
			}
			return err
		}
		if found && strings.TrimSpace(remote.AnonymousID) == "" {
			return wrapError(CodeUpstreamError, ErrUpstream, errors.New("Apple alias omitted its remote ID"))
		}
		if found && remote.IsActive {
			writeErr := s.nativeHME.NativeHMEDeactivate(ctx, account.ID, remote.AnonymousID)
			if risk, ok := classifyAutoLoginRiskError(writeErr); ok {
				s.recordAntiBanRisk(ctx, account, "", risk)
			}
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
			remote, found, err = s.nativeRemoteAlias(readCtx, account, alias.Address)
			cancel()
			if err != nil || found && remote.IsActive {
				return errors.Join(mapAppleError(writeErr, false), err, wrapError(CodeUpstreamError, ErrUpstream, nil))
			}
		}
		if found {
			writeErr := s.nativeHME.NativeHMEDelete(ctx, account.ID, remote.AnonymousID)
			if risk, ok := classifyAutoLoginRiskError(writeErr); ok {
				s.recordAntiBanRisk(ctx, account, "", risk)
			}
			readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreateRecoveryTimeout)
			_, present, readErr := s.nativeRemoteAlias(readCtx, account, alias.Address)
			cancel()
			if readErr != nil || present {
				return errors.Join(mapAppleError(writeErr, false), readErr, wrapError(CodeUpstreamError, ErrUpstream, nil))
			}
		}
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), aliasDeletePersistTimeout)
		defer cancel()
		return s.locker.WithAccountLock(persistCtx, account.ID, func() error {
			if err := s.nativeAccountUnchanged(persistCtx, account); err != nil {
				return err
			}
			current, err := repo.GetAlias(persistCtx, aliasID)
			if err != nil {
				return err
			}
			if current.AccountID != account.ID || !sameEmail(current.Address, alias.Address) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			return s.deleteLocalAliasAfterApple(persistCtx, repo, aliasID)
		})
	})
}
