package hmesync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"time"

	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

const (
	standbyWebRefreshInterval            = 48 * time.Hour
	standbyICloudWebKeepAliveInterval    = 36 * time.Hour
	activeLegacyICloudWebKeepAliveBase   = 6 * time.Hour
	activeLegacyICloudWebKeepAliveJitter = 1 * time.Hour
	explicitManageDemandWindow           = 30 * time.Minute

	// Native-First Phase 2.1: when an account already holds a healthy native
	// Apple device session, stretch background Web keepalive/standby baselines
	// and apply per-cycle deterministic jitter to reduce dual-stack exposure.
	nativeFirstAccountWebRenewalBase  = 72 * time.Hour
	nativeFirstICloudWebKeepAliveBase = 72 * time.Hour
	nativeFirstStandbyRefreshBase     = 96 * time.Hour
	nativeFirstWebJitterSpread        = 24 * time.Hour
	webmailKeepAliveJitterSpread      = 6 * time.Hour
)

var nativeFirstJitterSalt = func() [16]byte {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return b
}()

// nativeFirstWebJitter derives a stable per-cycle jitter offset in [0, spread)
// from (accountID, channel, anchor). Staying stable for the same anchor avoids
// 30-second ticker loops re-rolling toward the lower bound while keeping
// schedules staggered across accounts and randomized after each refresh.
func nativeFirstWebJitter(accountID int64, channel string, anchor *time.Time, spread time.Duration) time.Duration {
	if spread <= 0 {
		return 0
	}
	h := sha256.New()
	_, _ = h.Write(nativeFirstJitterSalt[:])
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], uint64(accountID))
	if anchor != nil && !anchor.IsZero() {
		binary.BigEndian.PutUint64(buf[8:16], uint64(anchor.UTC().Unix()))
	}
	_, _ = h.Write(buf[:])
	_, _ = h.Write([]byte(channel))
	sum := h.Sum(nil)
	return time.Duration(binary.BigEndian.Uint64(sum[:8]) % uint64(spread))
}

func effectiveNativeFirstAccountWebRenewalInterval(accountID int64, lastConfirmed *time.Time) time.Duration {
	return nativeFirstAccountWebRenewalBase + nativeFirstWebJitter(accountID, domain.AutoLoginChannelAppleAccount, lastConfirmed, nativeFirstWebJitterSpread)
}

// activeLegacyCreationWorkRequired reports whether accountID currently relies
// on legacy Web/Account channels to run enabled automatic alias creation
// (enabled iCloud account, not risk-frozen, schedule enabled, below capacity,
// and native HME explicitly unavailable without a native-auth failure).
func (s *Service) activeLegacyCreationWorkRequired(ctx context.Context, accountID int64) (bool, error) {
	if s == nil || accountID < 1 {
		return false, nil
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false, nil
	}
	if s.isAccountRiskFrozen(ctx, accountID) {
		return false, nil
	}
	schedRepo, ok := s.repo.(interface {
		GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error)
	})
	if !ok {
		return false, nil
	}
	schedule, err := schedRepo.GetAliasCreationSchedule(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !schedule.Enabled {
		return false, nil
	}
	if occRepo, ok := s.repo.(interface {
		CountAliasCreationOccupancy(context.Context, int64) (int, error)
	}); ok {
		count, err := occRepo.CountAliasCreationOccupancy(ctx, accountID)
		if err != nil {
			return false, err
		}
		if count >= domain.MaxEnabledAliasesPerAccount {
			return false, nil
		}
	}
	if s.nativeHME == nil || s.nativeHMEBypassed(ctx, accountID) {
		return true, nil
	}
	direct, err := s.nativeHMEDirectReady(ctx, accountID)
	if err != nil {
		return false, nil
	}
	return !direct, nil
}

func (s *Service) effectiveICloudWebKeepAliveInterval(ctx context.Context, account domain.Account, lastValidated *time.Time) time.Duration {
	if active, err := s.activeLegacyCreationWorkRequired(ctx, account.ID); err == nil && active {
		return activeLegacyICloudWebKeepAliveBase + nativeFirstWebJitter(account.ID, domain.AutoLoginChannelICloudWeb, lastValidated, activeLegacyICloudWebKeepAliveJitter)
	}
	nativeHealthy, err := s.hasHealthyNativeSession(ctx, account.ID)
	if err != nil || !nativeHealthy {
		return standbyICloudWebKeepAliveInterval
	}
	if domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail {
		return standbyICloudWebKeepAliveInterval + nativeFirstWebJitter(account.ID, domain.AutoLoginChannelICloudWeb, lastValidated, webmailKeepAliveJitterSpread)
	}
	return nativeFirstICloudWebKeepAliveBase + nativeFirstWebJitter(account.ID, domain.AutoLoginChannelICloudWeb, lastValidated, nativeFirstWebJitterSpread)
}

func (s *Service) effectiveStandbyWebRefreshInterval(ctx context.Context, accountID int64, channel string, lastConfirmed *time.Time) time.Duration {
	nativeHealthy, err := s.hasHealthyNativeSession(ctx, accountID)
	if err != nil || !nativeHealthy {
		return standbyWebRefreshInterval
	}
	return nativeFirstStandbyRefreshBase + nativeFirstWebJitter(accountID, channel, lastConfirmed, nativeFirstWebJitterSpread)
}

func (s *Service) nativeAccountSupersedesWebSession(ctx context.Context, accountID int64) (bool, error) {
	native, err := s.nativeHMEForOperation(ctx, accountID)
	if err != nil || native {
		return native, err
	}
	if repo, ok := s.repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	}); ok {
		sess, sessErr := repo.GetNativeSession(ctx, accountID)
		if sessErr == nil && sess.Status == "authenticated" {
			return true, nil
		}
		if sessErr != nil && !errors.Is(sessErr, store.ErrNotFound) {
			return false, sessErr
		}
	}
	account, accErr := s.repo.GetAccount(ctx, accountID)
	if accErr != nil {
		if errors.Is(accErr, store.ErrNotFound) {
			return false, nil
		}
		return false, accErr
	}
	return domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNative, nil
}

// Device onboarding grants renewal, not permission to establish unused Web
// channels. Legacy automatic-login configurations retain their original policy
// only when native device HME/mail capabilities are not taking over.
func (s *Service) nativeDeviceAssistedWebKeepalive(ctx context.Context, accountID int64, channel string) (bool, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false, nil
	}
	config, cfgErr := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if cfgErr != nil {
		if errors.Is(cfgErr, store.ErrNotFound) {
			return false, nil
		}
		return false, cfgErr
	}
	if !config.Enabled || domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return false, nil
	}
	if s.requireLocalDeviceReady(ctx, accountID) != nil {
		return false, nil
	}
	if channel == domain.AutoLoginChannelAppleAccount {
		_, err := s.readAccountManagementSession(ctx, accountID)
		if err == nil || Code(err) == CodeAccountSessionExpired {
			return true, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		return s.automaticChannelHasLoginHistory(ctx, accountID, channel)
	}
	if repo, ok := s.repo.(interface {
		GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error)
	}); ok {
		_, err := repo.GetAppleWebSession(ctx, accountID)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
	}
	return s.automaticChannelHasLoginHistory(ctx, accountID, channel)
}

func (s *Service) hasHealthyNativeSession(ctx context.Context, accountID int64) (bool, error) {
	if native, err := s.nativeHMEForOperation(ctx, accountID); err != nil {
		return false, err
	} else if native {
		return true, nil
	}
	if repo, ok := s.repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	}); ok {
		sess, sessErr := repo.GetNativeSession(ctx, accountID)
		if sessErr == nil && sess.Status == "authenticated" {
			return true, nil
		}
		if sessErr != nil && !errors.Is(sessErr, store.ErrNotFound) {
			return false, sessErr
		}
	}
	return false, nil
}

func latestTimePtr(values ...*time.Time) *time.Time {
	var latest *time.Time
	for _, value := range values {
		if value == nil || value.IsZero() {
			continue
		}
		if latest == nil || value.After(*latest) {
			latest = value
		}
	}
	return latest
}

func isTerminalAutoLoginAction(state domain.AccountAutoLoginState) bool {
	return state.Status == "needs_action" &&
		state.LastErrorCode != codeAutoLoginNoProvider &&
		!store.IsReconnectableAutoLoginAction(state)
}

func (s *Service) standbyWebAutoHealEligible(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig) bool {
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false
	}
	if !config.Enabled || strings.TrimSpace(config.CredentialsCiphertext) == "" ||
		domain.NormalizeAutoLoginCodeSource(config.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return false
	}
	return s.requireLocalDeviceReady(ctx, account.ID) == nil
}

func (s *Service) standbyWebChannelNeedsHeal(ctx context.Context, accountID int64, channel string, staleThreshold time.Duration) (unauthenticated bool, stale bool, lastConfirmed *time.Time, err error) {
	if channel == domain.AutoLoginChannelAppleAccount {
		info, infoErr := s.GetAccountSession(ctx, accountID)
		if Code(infoErr) == CodeAccountSessionExpired {
			return true, false, nil, nil
		}
		if infoErr != nil {
			return false, false, nil, infoErr
		}
		if info.Status != StatusAuthenticated {
			return true, false, nil, nil
		}
		var rowValidated *time.Time
		if repo, ok := s.repo.(accountSessionRepository); ok {
			if rec, recErr := repo.GetAppleAccountSession(ctx, accountID); recErr == nil && rec.Authenticated {
				rowValidated = rec.LastValidatedAt
			}
		}
		lastConfirmed = latestTimePtr(rowValidated, info.LastRefreshedAt, info.AuthenticatedAt)
		if lastConfirmed == nil || !s.now().Before(lastConfirmed.Add(staleThreshold)) {
			return false, true, lastConfirmed, nil
		}
		return false, false, lastConfirmed, nil
	}
	info, infoErr := s.GetSession(ctx, accountID)
	if infoErr != nil {
		return false, false, nil, infoErr
	}
	row, rowErr := s.repo.GetAppleWebSession(ctx, accountID)
	if errors.Is(rowErr, store.ErrNotFound) || info.Status != StatusAuthenticated || (rowErr == nil && !row.Authenticated) {
		return true, false, nil, nil
	}
	if rowErr != nil {
		return false, false, nil, rowErr
	}
	lastConfirmed = latestTimePtr(row.LastValidatedAt, info.AuthenticatedAt)
	if lastConfirmed == nil || !s.now().Before(lastConfirmed.Add(staleThreshold)) {
		return false, true, lastConfirmed, nil
	}
	return false, false, lastConfirmed, nil
}

func (s *Service) standbyWebAutoHealAllowed(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig, channel string) (bool, error) {
	if !s.standbyWebAutoHealEligible(ctx, account, config) {
		return false, nil
	}
	if repo, ok := s.repo.(automaticLoginRepository); ok {
		state, err := repo.GetAccountAutoLoginState(ctx, account.ID, channel)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		if err == nil && state.ConfigRevision == config.Revision && isTerminalAutoLoginAction(state) {
			return false, nil
		}
	}
	nativeHealthy, err := s.hasHealthyNativeSession(ctx, account.ID)
	if err != nil {
		return false, err
	}
	if nativeHealthy && domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
		// Native-First: healthy native accounts do not proactively spin up or
		// periodically refresh standby Web sessions in the background unless
		// explicitly demanded (handled before standby auto-heal).
		return false, nil
	}
	unauthenticated, stale, _, err := s.standbyWebChannelNeedsHeal(ctx, account.ID, channel, standbyWebRefreshInterval)
	if err != nil {
		return false, err
	}
	return unauthenticated || stale, nil
}

type selfHealResetRepository interface {
	ResetAccountSelfHeal(context.Context, int64, string, time.Time) error
}

func (s *Service) resetSelfHealOnWebAuth(ctx context.Context, account domain.Account, channel, reason string) {
	if s == nil || account.ID < 1 || channel != domain.AutoLoginChannelICloudWeb {
		return
	}
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeWebmail {
		return
	}
	resetter, ok := s.repo.(selfHealResetRepository)
	if !ok {
		return
	}
	_ = resetter.ResetAccountSelfHeal(ctx, account.ID, reason, s.now().UTC())
}

// MarkExplicitManagementDemand records a lightweight 30-minute explicit
// management demand window (forwarding targets, app passwords, manual refresh)
// so idle on-demand web-only accounts temporarily resume normal apple_account
// keepalive/scheduling until the management activity settles.
func (s *Service) MarkExplicitManagementDemand(accountID int64) {
	if s == nil || accountID < 1 {
		return
	}
	now := s.now().UTC()
	until := now.Add(explicitManageDemandWindow)
	s.explicitManageDemandMu.Lock()
	if s.explicitManageDemandUntil == nil {
		s.explicitManageDemandUntil = make(map[int64]time.Time)
	}
	if len(s.explicitManageDemandUntil) >= 256 {
		for id, exp := range s.explicitManageDemandUntil {
			if !now.Before(exp) {
				delete(s.explicitManageDemandUntil, id)
			}
		}
	}
	s.explicitManageDemandUntil[accountID] = until
	s.explicitManageDemandMu.Unlock()
	s.NotifyAutomaticLogin(accountID)
}

// HasExplicitManagementDemand reports whether accountID is currently inside
// the 30-minute explicit management demand window.
func (s *Service) HasExplicitManagementDemand(accountID int64) bool {
	if s == nil || accountID < 1 {
		return false
	}
	now := s.now().UTC()
	s.explicitManageDemandMu.Lock()
	defer s.explicitManageDemandMu.Unlock()
	until, ok := s.explicitManageDemandUntil[accountID]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(s.explicitManageDemandUntil, accountID)
		return false
	}
	return true
}

func (s *Service) isSilentOnDemandWebOnlyAccountByID(ctx context.Context, accountID int64) bool {
	if s == nil || accountID < 1 {
		return false
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if err != nil {
		return false
	}
	return s.isSilentOnDemandWebOnlyAccount(ctx, account, config)
}

// isSilentOnDemandWebOnlyAccount identifies idle web-only iCloud accounts that
// can safely skip high-frequency 4-6m apple_account background refreshes:
//  1. No healthy native session (web-only account).
//  2. WebChannelPolicy == on_demand.
//  3. Usable silent AutoLogin configured (enabled, password + valid code source,
//     and not stuck in a terminal needs_action state).
//  4. AliasCreationSchedule is disabled (preserves active HME throughput).
//  5. No unsatisfied explicit demand and outside the 30m explicit management window.
func (s *Service) isSilentOnDemandWebOnlyAccount(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig) bool {
	if s == nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false
	}
	if !config.Enabled || strings.TrimSpace(config.CredentialsCiphertext) == "" {
		return false
	}
	if s.HasExplicitManagementDemand(account.ID) {
		return false
	}
	nativeHealthy, err := s.hasHealthyNativeSession(ctx, account.ID)
	if err != nil || nativeHealthy {
		return false
	}
	if schedRepo, ok := s.repo.(interface {
		GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error)
	}); ok {
		schedule, schedErr := schedRepo.GetAliasCreationSchedule(ctx, account.ID)
		if schedErr != nil && !errors.Is(schedErr, store.ErrNotFound) {
			return false
		}
		if schedErr == nil && schedule.Enabled {
			return false
		}
	}
	credentials, err := s.decryptAccountAutoLogin(account, config.CredentialsCiphertext)
	if err != nil {
		return false
	}
	defer func() { credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", "" }()
	if credentials.WebChannelPolicy != domain.AutoLoginWebChannelPolicyOnDemand {
		return false
	}
	if strings.TrimSpace(credentials.Password) == "" {
		return false
	}
	local, provErr := s.chooseAutomaticCodeProvider(ctx, account, config, domain.AutoLoginChannelAppleAccount, credentials)
	if provErr != nil {
		return false
	}
	if !local && domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceURL {
		if autologincode.ValidateURL(credentials.CodeURL) != nil {
			return false
		}
	}
	if repo, ok := s.repo.(automaticLoginRepository); ok {
		state, stateErr := repo.GetAccountAutoLoginState(ctx, account.ID, domain.AutoLoginChannelAppleAccount)
		if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
			return false
		}
		if stateErr == nil && state.ConfigRevision == config.Revision {
			if isTerminalAutoLoginAction(state) {
				return false
			}
			if s.channelDemandPending(ctx, config, domain.AutoLoginChannelAppleAccount, state, nil) {
				return false
			}
		}
	}
	return true
}

func (s *Service) automaticWebChannelEnabled(ctx context.Context, account domain.Account, config domain.AccountAutoLoginConfig, channel string) (bool, error) {
	localDeviceSource := domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal
	receiveMode := domain.NormalizeReceiveMode(account.ReceiveMode)
	// Accounts running on apple_native with a healthy native session keep
	// standby Web channels quiet while fresh (<48h), while allowing explicit
	// demand and controlled local-device standby self-healing / 48h keepalive.
	if receiveMode == domain.ReceiveModeNative {
		nativeHealthy, err := s.hasHealthyNativeSession(ctx, account.ID)
		if err != nil {
			return false, err
		}
		if nativeHealthy {
			demanded, err := s.automaticChannelDemanded(ctx, config, channel)
			if err != nil || demanded {
				return demanded, err
			}
			if active, err := s.activeLegacyCreationWorkRequired(ctx, account.ID); err != nil {
				return false, err
			} else if active {
				return true, nil
			}
			return s.standbyWebAutoHealAllowed(ctx, account, config, channel)
		}
	}
	if native, err := s.nativeHMEForOperation(ctx, account.ID); err != nil {
		return false, err
	} else if native && (channel != domain.AutoLoginChannelICloudWeb || receiveMode != domain.ReceiveModeWebmail) {
		demanded, err := s.automaticChannelDemanded(ctx, config, channel)
		if err != nil || demanded {
			return demanded, err
		}
		return s.standbyWebAutoHealAllowed(ctx, account, config, channel)
	}
	if superseded, err := s.nativeAccountSupersedesWebSession(ctx, account.ID); err != nil {
		return false, err
	} else if superseded && !webmailReceiveChannel(account, channel) {
		demanded, err := s.automaticChannelDemanded(ctx, config, channel)
		if err != nil || demanded {
			return demanded, err
		}
		if active, err := s.activeLegacyCreationWorkRequired(ctx, account.ID); err != nil {
			return false, err
		} else if active {
			return true, nil
		}
		nativeHealthy, err := s.hasHealthyNativeSession(ctx, account.ID)
		if err != nil {
			return false, err
		}
		if nativeHealthy {
			return s.standbyWebAutoHealAllowed(ctx, account, config, channel)
		}
		if localDeviceSource {
			if assisted, err := s.nativeDeviceAssistedWebKeepalive(ctx, account.ID, channel); err != nil || assisted {
				return assisted, err
			}
		}
		if channel == domain.AutoLoginChannelICloudWeb && receiveMode == domain.ReceiveModeNative {
			return s.automaticChannelHasLoginHistory(ctx, account.ID, channel)
		}
		return false, nil
	}
	credentials, err := s.decryptAccountAutoLogin(account, config.CredentialsCiphertext)
	if err != nil {
		return false, wrapError(codeAutoLoginCredentials, ErrCredentialsInvalid, nil)
	}
	defer func() { credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", "" }()
	onDemand := credentials.WebChannelPolicy == domain.AutoLoginWebChannelPolicyOnDemand
	// Recognize device-only accounts created before the explicit policy existed.
	if !onDemand && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeNone &&
		domain.NormalizeAutoLoginCodeSource(config.CodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal {
		if repo, ok := s.repo.(interface {
			GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
		}); ok {
			generation, err := repo.GetActiveDeviceGeneration(ctx, account.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, err
			}
			onDemand = err == nil && generation.Status == "active" && !generation.ActivatedAt.IsZero()
		}
	}
	if !onDemand {
		return true, nil
	}
	if channel == domain.AutoLoginChannelAppleAccount && s.HasExplicitManagementDemand(account.ID) {
		return true, nil
	}
	if demanded, err := s.automaticChannelDemanded(ctx, config, channel); err != nil || demanded {
		return demanded, err
	}
	if !webmailReceiveChannel(account, channel) && s.isSilentOnDemandWebOnlyAccount(ctx, account, config) {
		return false, nil
	}
	if succeeded, err := s.automaticChannelHasLoginHistory(ctx, account.ID, channel); err != nil || succeeded {
		return succeeded, err
	}
	if channel == domain.AutoLoginChannelICloudWeb && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail {
		return true, nil
	}
	if repo, ok := s.repo.(interface {
		GetAliasCreationSchedule(context.Context, int64) (domain.AliasCreationSchedule, error)
	}); ok {
		schedule, err := repo.GetAliasCreationSchedule(ctx, account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		return err == nil && schedule.Enabled, nil
	}
	return false, nil
}

func webmailReceiveChannel(account domain.Account, channel string) bool {
	return channel == domain.AutoLoginChannelICloudWeb && domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail
}

const channelDemandTTL = 10 * time.Minute

func hasUnsatisfiedChannelDemand(state domain.AccountAutoLoginState, configRevision int64, lastConfirmed *time.Time) bool {
	return state.ConfigRevision == configRevision && state.DemandedAt != nil &&
		(state.LastSuccessAt == nil || state.DemandedAt.After(*state.LastSuccessAt)) &&
		(lastConfirmed == nil || state.DemandedAt.After(*lastConfirmed))
}

// Manual sign-ins and session refreshes can satisfy demand without updating the auto-login state.
func (s *Service) channelDemandPending(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, state domain.AccountAutoLoginState, info *SessionInfo) bool {
	now := time.Now().UTC()
	if s.now != nil {
		now = s.now()
	}
	if state.DemandedAt == nil || state.DemandedAt.After(now) || !now.Before(state.DemandedAt.Add(channelDemandTTL)) {
		return false
	}
	if !hasUnsatisfiedChannelDemand(state, config.Revision, nil) {
		return false
	}
	if info == nil {
		current, _ := s.automaticChannelSession(ctx, config.AccountID, channel)
		info = &current
	}
	var validated *time.Time
	var infoConfirmed *time.Time
	if info != nil && info.Status == StatusAuthenticated {
		infoConfirmed = latestTimePtr(info.AuthenticatedAt, info.LastRefreshedAt)
		if channel == domain.AutoLoginChannelAppleAccount {
			validated = s.lastAppleAccountConfirmation(ctx, config.AccountID)
			if repo, ok := s.repo.(accountSessionRepository); ok {
				if row, err := repo.GetAppleAccountSession(ctx, config.AccountID); err == nil && row.Authenticated {
					validated = latestTimePtr(validated, row.LastValidatedAt)
				}
			}
		} else if row, err := s.repo.GetAppleWebSession(ctx, config.AccountID); err == nil && row.Authenticated {
			validated = row.LastValidatedAt
		}
	}
	return hasUnsatisfiedChannelDemand(state, config.Revision, latestTimePtr(validated, infoConfirmed))
}

func (s *Service) automaticChannelDemanded(ctx context.Context, config domain.AccountAutoLoginConfig, channel string) (bool, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok || !config.Enabled {
		return false, nil
	}
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && s.channelDemandPending(ctx, config, channel, state, nil), err
}

func (s *Service) accountChannelDemanded(ctx context.Context, accountID int64) (bool, error) {
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false, nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	state, err := repo.GetAccountAutoLoginState(ctx, accountID, domain.AutoLoginChannelAppleAccount)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && state.ConfigRevision == config.Revision && state.DemandedAt != nil, err
}

// The caller holds the account operation lock, including during alias creation.
func (s *Service) markAutomaticChannelDemandedOnExpiry(ctx context.Context, id int64, channel string) bool {
	if s.isAccountPermanentlyLocked(ctx, id) {
		return false
	}
	repo, ok := s.repo.(automaticLoginRepository)
	if !ok {
		return false
	}
	if pausedUntil, err := s.creationChannelPausedUntil(ctx, id, channel); err != nil || s.now().Before(pausedUntil) {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, id)
	if err != nil || !config.Enabled {
		return false
	}
	if state, stateErr := repo.GetAccountAutoLoginState(ctx, id, channel); stateErr == nil &&
		state.ConfigRevision == config.Revision && isTerminalAutoLoginAction(state) {
		return false
	} else if stateErr != nil && !errors.Is(stateErr, store.ErrNotFound) {
		return false
	}
	return s.saveAutomaticChannelDemand(ctx, config, channel, false)
}

func (s *Service) saveAutomaticChannelDemand(ctx context.Context, config domain.AccountAutoLoginConfig, channel string, manualForce bool) bool {
	repo := s.repo.(automaticLoginRepository)
	state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
	if errors.Is(err, store.ErrNotFound) {
		state = domain.AccountAutoLoginState{AccountID: config.AccountID, Channel: channel, Status: "idle"}
	} else if err != nil {
		return false
	}
	if s.channelDemandPending(ctx, config, channel, state, nil) &&
		(!manualForce || state.Status == "logging_in" || state.Status == "waiting_code" || state.Status == "needs_action") {
		return false
	}
	now := s.now()
	state.ConfigRevision, state.DemandedAt = config.Revision, &now
	if state.Status == "idle" || manualForce && state.Status != "logging_in" && state.Status != "waiting_code" && state.Status != "needs_action" {
		state.NextAttemptAt = nil
		if state.Status == "retry_wait" {
			state.Status = "idle"
		}
	}
	return repo.SaveAccountAutoLoginState(ctx, state) == nil
}

func (s *Service) idleUnusedAutomaticChannel(ctx context.Context, config domain.AccountAutoLoginConfig, channel string) error {
	return s.WithAutoLoginSettingsLock(ctx, config.AccountID, func() error {
		repo := s.repo.(automaticLoginRepository)
		current, err := repo.GetAccountAutoLoginConfig(ctx, config.AccountID)
		if err != nil || !current.Enabled || current.Revision != config.Revision {
			return err
		}
		state, err := repo.GetAccountAutoLoginState(ctx, config.AccountID, channel)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		staleInactiveError := (state.Status == "needs_action" || state.Status == "retry_wait") && !s.channelDemandPending(ctx, current, channel, state, nil)
		if state.ConfigRevision != current.Revision || (state.LastSuccessAt != nil && state.Status != "idle" && !staleInactiveError) ||
			state.Status == "idle" && state.NextAttemptAt == nil && state.LastErrorCode == "" && state.Failures == 0 {
			return nil
		}
		// Preserve terminal dead-letter needs_action states so standby self-heal
		// never clears permanent failures (e.g. invalid credentials / locked account)
		// back into an infinite retry loop.
		if isTerminalAutoLoginAction(state) {
			return nil
		}
		// A manual login may have completed while waiting for the settings lock.
		account, err := s.repo.GetAccount(ctx, config.AccountID)
		if err != nil {
			return err
		}
		if enabled, err := s.automaticWebChannelEnabled(ctx, account, current, channel); err != nil || enabled {
			return err
		}
		state.Status, state.NextAttemptAt, state.LastErrorCode = "idle", nil, ""
		state.Failures = 0
		return repo.SaveAccountAutoLoginState(ctx, state)
	})
}
