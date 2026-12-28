package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type storeAutoContextKey struct{}

// Foreground requests can also use storeAutoContextKey. Only scheduled
// maintenance carries this separate, account-scoped retry policy.
type storeMaintenanceKey struct{}

const (
	storeLocked        = "STORE_ACCOUNT_LOCKED"
	storeInvalid       = "STORE_INVALID_CREDENTIALS"
	storeRestricted    = "STORE_SIGNIN_RESTRICTED"
	storeRepair        = "STORE_ACCOUNT_REPAIR_REQUIRED"
	storeRiskBlocked   = "STORE_RISK_BLOCKED"
	storeRateLimited   = "STORE_RATE_LIMITED"
	storeTransport     = "STORE_TRANSPORT_FAILED"
	storeRejected      = "STORE_UPSTREAM_REJECTED"
	storeRenewalFailed = "STORE_RENEWAL_FAILED"
)

func storeFailureCode(err error) string {
	switch {
	case errors.Is(err, applenative.ErrAccountLocked):
		return storeLocked
	case errors.Is(err, applenative.ErrInvalidCredentials):
		return storeInvalid
	case errors.Is(err, applenative.ErrRiskBlocked):
		return storeRiskBlocked
	case errors.Is(err, applenative.ErrSignInRestricted):
		return storeRestricted
	case errors.Is(err, applenative.ErrAccountRepairRequired):
		return storeRepair
	case errors.Is(err, applenative.ErrRateLimited):
		return storeRateLimited
	case storeMaintenanceTransient(err):
		return storeTransport
	case errors.Is(err, applenative.ErrStoreRejected):
		return storeRejected
	default:
		return storeRenewalFailed
	}
}

func storeFailureStatus(code string) (string, string) {
	switch code {
	case storeLocked:
		return "action_required", "Apple 账户已锁定，请先解锁"
	case storeInvalid:
		return "action_required", "请更新已保存的 Store 登录凭据"
	case storeRiskBlocked:
		return "action_required", "触发 Apple 风控限制，已暂停自动重登"
	case storeRestricted:
		return "action_required", "Apple 账户登录受限，请检查账户状态"
	case storeRepair:
		return "action_required", "请先完成 Apple 账户修复"
	case storeRateLimited:
		return "backoff", "Apple 请求过于频繁，已进入长退避保护"
	case storeTransport:
		return "backoff", "Store 连接失败，稍后自动重试"
	case storeRejected:
		return "backoff", "Store 上游未接受续期请求，稍后自动重试"
	case storeRenewalFailed:
		return "backoff", "Store 续期失败，稍后自动重试"
	}
	return "", ""
}

type storeMaintenanceError struct {
	store.StoreMaintenanceFailure
	until   time.Time
	skipped bool
	cause   error
}

func (e *storeMaintenanceError) Error() string { return e.Code }
func (e *storeMaintenanceError) Unwrap() error { return e.cause }

func savedStoreFailureAt(job store.AccountJob, now time.Time) *storeMaintenanceError {
	var failure store.StoreMaintenanceFailure
	if json.Unmarshal([]byte(job.ResultJSON), &failure) != nil || failure.Code == "" {
		failure = store.StoreMaintenanceFailure{Code: job.LastErrorCode, FailedAt: job.UpdatedAt, Failures: job.Attempts}
	}
	if status, _ := storeFailureStatus(failure.Code); status == "" || failure.Failures < 0 {
		return nil
	}
	until := job.NextRunAt
	if failure.Code == storeTransport && !now.IsZero() && until.After(now) {
		// Clamp legacy 6h backoffs (or stale >15m failures) so transport recovery converges promptly.
		if until.After(now.Add(time.Hour)) || (!failure.FailedAt.IsZero() && now.Sub(failure.FailedAt) > 15*time.Minute && until.After(now.Add(2*time.Minute))) {
			until = minRuntimeTime(until, now.Add(2*time.Minute))
		}
	}
	return &storeMaintenanceError{StoreMaintenanceFailure: failure, until: until, skipped: true}
}

type storeMaintenanceReader interface {
	GetStoreMaintenanceJob(context.Context, int64) (store.AccountJob, error)
}

type storeAutoAttempt struct {
	done               chan struct{}
	failedUntil        time.Time
	maintenanceUntil   time.Time
	lastError          string
	credentialRevision int64
	failures           int
	completedAt        time.Time
}

func (a *storeAutoAttempt) retryAt(maintenance bool) time.Time {
	if maintenance && a.maintenanceUntil.After(a.failedUntil) {
		return a.maintenanceUntil
	}
	return a.failedUntil
}

func storeTransportBackoff(failures int) time.Duration {
	delays := [...]time.Duration{
		3 * time.Minute,
		8 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		time.Hour,
	}
	if failures <= 1 {
		return delays[0]
	}
	return delays[min(failures-1, len(delays)-1)]
}

func storeMaintenanceTransient(err error) bool {
	var upstream *applenative.StoreUpstreamError
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, applenative.ErrUpstreamService) ||
		errors.Is(err, applenative.ErrSidecarFailed) ||
		errors.As(err, &network) ||
		(err != nil && strings.Contains(strings.ToLower(err.Error()), "store_transport_failed")) ||
		(errors.As(err, &upstream) && upstream.HTTPStatus >= 500 && upstream.HTTPStatus < 600)
}

func (a *storeAutoAttempt) recordFailure(now time.Time, err error, maintenance bool) {
	a.failures++
	delays := [...]time.Duration{
		2 * time.Minute,
		5 * time.Minute,
		15 * time.Minute,
		30 * time.Minute,
		30 * time.Minute,
		6 * time.Hour,
		12 * time.Hour,
	}
	delay := delays[min(a.failures-1, len(delays)-1)]
	a.lastError = storeFailureCode(err)
	switch a.lastError {
	case storeLocked, storeInvalid, storeRiskBlocked:
		delay = 12 * time.Hour
	case storeRateLimited:
		delay = max(delay, 30*time.Minute)
	case storeRestricted, storeRepair:
		delay = max(delay, 2*time.Hour)
	case storeTransport:
		delay = storeTransportBackoff(a.failures)
	}
	var retry *applenative.RetryError
	if errors.As(err, &retry) && retry.After > delay {
		delay = retry.After
	}
	a.failedUntil = now.Add(delay)
	if maintenance && a.lastError == storeTransport {
		a.maintenanceUntil = now.Add(storeTransportBackoff(a.failures))
	}
}

func (a *storeAutoAttempt) failure(maintenance bool) *storeMaintenanceError {
	return &storeMaintenanceError{
		StoreMaintenanceFailure: store.StoreMaintenanceFailure{Code: a.lastError, Revision: a.credentialRevision,
			Failures: a.failures, FailedAt: a.completedAt},
		until: a.retryAt(maintenance), skipped: true,
	}
}

const (
	storeProactiveRenewalAge = 12 * time.Hour
	storeAutoAttemptLimit    = 2048
)

// MaintainStoreSession renews existing commerce sessions before their tokens age out.
// It runs outside the account lock because renewal acquires the code permit first.
// A skipped retry carries the original failure to the scheduler.
func (s *Service) MaintainStoreSession(ctx context.Context, accountID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 105*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, storeMaintenanceKey{}, accountID)
	row, err := s.repo.GetAppleStoreSession(ctx, accountID)
	if err != nil {
		if readinessMissing(err) {
			return nil
		}
		return err
	}
	if row.Status == "expired" || row.Status == "authenticated" && s.now().Sub(row.UpdatedAt) >= storeProactiveRenewalAge {
		ok, renewErr := s.ensureStoreSessionAutoWithError(ctx, accountID, 0, true)
		if renewErr == nil && ok {
			readyCtx, readyCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			_, _ = s.GetAccountReadiness(readyCtx, accountID)
			readyCancel()
		}
		return renewErr
	}
	return nil
}

// isAutomaticCredentialContext reports whether the current operation is a
// background/system-initiated credential flow (no explicit administrator
// session, or tagged with storeAutoContextKey / storeMaintenanceKey).
// Background flows strictly require account_auto_login_configs.enabled == true.
func isAutomaticCredentialContext(ctx context.Context, adminID int64) bool {
	if adminID < 1 {
		return true
	}
	if ctx == nil {
		return false
	}
	return ctx.Value(storeAutoContextKey{}) != nil || ctx.Value(storeMaintenanceKey{}) != nil
}

func (s *Service) decryptSavedPasswordForAccount(account domain.Account, ciphertext string) ([]byte, bool) {
	if s == nil || s.cipher == nil || !account.Enabled {
		return nil, false
	}
	ciphertext = strings.TrimSpace(ciphertext)
	if ciphertext == "" {
		return nil, false
	}
	loginID := accountAppleLoginID(account)
	credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, loginID, ciphertext)
	if err != nil {
		credentials, err = s.cipher.DecryptAccountAutoLogin(loginID, ciphertext)
		if err != nil {
			return nil, false
		}
	}
	pw := credentials.Password
	credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
	if pw == "" {
		return nil, false
	}
	return []byte(pw), true
}

// hasInteractiveSavedPassword checks whether an enabled account has a stored,
// decryptable Apple password usable for explicit administrator-triggered flows
// (family add, manual Store/Native login, iCloud Mail setup) even when
// background auto-login renewal (config.Enabled) is turned off.
// If ctx carries automatic/maintenance markers, config.Enabled == true is still
// strictly enforced.
func (s *Service) hasInteractiveSavedPassword(ctx context.Context, account domain.Account) bool {
	if !account.Enabled {
		return false
	}
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok || s.cipher == nil {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, account.ID)
	if err != nil || config.Revision < 1 || strings.TrimSpace(config.CredentialsCiphertext) == "" {
		return false
	}
	if isAutomaticCredentialContext(ctx, 1) && !config.Enabled {
		return false
	}
	pw, ok := s.decryptSavedPasswordForAccount(account, config.CredentialsCiphertext)
	clear(pw)
	return ok
}

// loadInteractiveSavedPassword loads a stored Apple password for the given
// account and caller context. Background/automatic callers (adminID < 1 or
// storeAutoContextKey/storeMaintenanceKey) strictly require config.Enabled == true;
// explicit administrator-triggered interactions allow saved credentials as long
// as the account is enabled and config.Revision >= 1 with decryptable password.
func (s *Service) loadInteractiveSavedPassword(ctx context.Context, accountID, adminID int64) ([]byte, int64, error) {
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok || s.cipher == nil {
		return nil, 0, ErrSavedPasswordUnavailable
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	if !account.Enabled {
		return nil, 0, ErrSavedPasswordUnavailable
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if readinessMissing(err) {
		return nil, 0, ErrSavedPasswordUnavailable
	}
	if err != nil {
		return nil, 0, err
	}
	requireEnabled := isAutomaticCredentialContext(ctx, adminID)
	if (requireEnabled && !config.Enabled) || config.Revision < 1 || strings.TrimSpace(config.CredentialsCiphertext) == "" {
		return nil, 0, ErrSavedPasswordUnavailable
	}
	pw, valid := s.decryptSavedPasswordForAccount(account, config.CredentialsCiphertext)
	if !valid {
		clear(pw)
		return nil, 0, ErrSavedPasswordUnavailable
	}
	return pw, config.Revision, nil
}

func (s *Service) hasSavedStorePassword(ctx context.Context, account domain.Account) bool {
	if !account.Enabled {
		return false
	}
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok || s.cipher == nil {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, account.ID)
	if err != nil || !config.Enabled || config.Revision < 1 {
		return false
	}
	credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
	available := err == nil && credentials.Password != ""
	credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
	return available
}

func (s *Service) hasSavedAccountPassword(ctx context.Context, account domain.Account) bool {
	if !account.Enabled {
		return false
	}
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok || s.cipher == nil {
		return false
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, account.ID)
	if err != nil || !config.Enabled || config.Revision < 1 || strings.TrimSpace(config.CredentialsCiphertext) == "" {
		return false
	}
	credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
	available := err == nil && credentials.Password != ""
	credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
	return available
}

func (s *Service) loadSavedAccountPassword(ctx context.Context, accountID int64) ([]byte, error) {
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok || s.cipher == nil {
		return nil, ErrSavedPasswordUnavailable
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !account.Enabled {
		return nil, ErrSavedPasswordUnavailable
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
	if readinessMissing(err) || (err == nil && (!config.Enabled || config.Revision < 1 || strings.TrimSpace(config.CredentialsCiphertext) == "")) {
		return nil, ErrSavedPasswordUnavailable
	}
	if err != nil {
		return nil, err
	}
	credentials, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, accountAppleLoginID(account), config.CredentialsCiphertext)
	if err != nil || credentials.Password == "" {
		credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
		return nil, ErrSavedPasswordUnavailable
	}
	out := []byte(credentials.Password)
	credentials.Password, credentials.CodeURL, credentials.FallbackCodeURL = "", "", ""
	return out, nil
}

// Call before acquiring the account lock: Store login acquires the code permit
// first and then the account lock, including its local-code continuation.
func (s *Service) ensureStoreSessionAuto(ctx context.Context, accountID, adminID int64, force bool) bool {
	ok, _ := s.ensureStoreSessionAutoWithError(ctx, accountID, adminID, force)
	return ok
}

func (s *Service) ensureStoreSessionAutoWithError(ctx context.Context, accountID, adminID int64, force bool) (bool, error) {
	maintenance := ctx.Value(storeMaintenanceKey{}) == accountID
	observed, readErr := s.repo.GetAppleStoreSession(ctx, accountID)
	if readErr != nil && !readinessMissing(readErr) {
		return false, readErr
	}
	failure, err := s.storeAutoFailure(ctx, accountID, observed, maintenance)
	if err != nil {
		return false, err
	}
	skip := func() (bool, error) {
		if maintenance && failure != nil {
			return false, failure
		}
		return false, nil
	}
	if failure.blocks(s.now()) {
		return skip()
	}
	var revision int64
	if repo, ok := s.repo.(storeCredentialsRepository); ok {
		config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if maintenance && err != nil {
			return skip()
		}
		revision = config.Revision
	}
	for {
		s.storeAutoMu.Lock()
		if s.storeAuto == nil {
			s.storeAuto = make(map[int64]*storeAutoAttempt)
		}
		previous := s.storeAuto[accountID]
		if previous != nil && previous.done != nil {
			done := previous.done
			s.storeAutoMu.Unlock()
			if maintenance {
				return skip()
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-done:
			}
			current, err := s.repo.GetAppleStoreSession(ctx, accountID)
			if err == nil && current.Status == "authenticated" && current.Ciphertext != observed.Ciphertext {
				return true, nil
			}
			continue
		}
		if previous != nil && previous.credentialRevision == revision && previous.failure(maintenance).blocks(s.now()) {
			failure = previous.failure(maintenance)
			s.storeAutoMu.Unlock()
			return skip()
		}
		if previous == nil && len(s.storeAuto) >= storeAutoAttemptLimit {
			now := s.now()
			for id, old := range s.storeAuto {
				if old.done == nil && !old.failure(false).blocks(now) && !old.failure(true).blocks(now) {
					delete(s.storeAuto, id)
				}
			}
			// 严禁驱逐仍在长退避期的活跃条目，防止把长退避压回 2m。
			if len(s.storeAuto) >= storeAutoAttemptLimit {
				s.storeAutoMu.Unlock()
				return skip()
			}
		}
		attempt := &storeAutoAttempt{done: make(chan struct{}), credentialRevision: revision}
		if failure != nil && failure.Revision == revision {
			attempt.failures = failure.Failures
		}
		if previous != nil && previous.credentialRevision == revision {
			attempt.failures = max(attempt.failures, previous.failures)
			attempt.maintenanceUntil = previous.maintenanceUntil
			attempt.completedAt, attempt.lastError, attempt.failedUntil = previous.completedAt, previous.lastError, previous.failedUntil
		}
		s.storeAuto[accountID] = attempt
		s.storeAutoMu.Unlock()
		return func() (success bool, attemptErr error) {
			var tried bool
			defer func() {
				s.storeAutoMu.Lock()
				defer s.storeAutoMu.Unlock()
				if tried && !success {
					attempt.completedAt = s.now()
					attempt.recordFailure(attempt.completedAt, attemptErr, maintenance)
					if maintenance {
						outcome := attempt.failure(true)
						outcome.skipped, outcome.cause = false, attemptErr
						attemptErr = outcome
					}
				}
				close(attempt.done)
				attempt.done = nil
				if success || attempt.lastError == "" {
					delete(s.storeAuto, accountID)
				}
			}()
			success, tried, attemptErr = s.tryStoreSessionAuto(ctx, accountID, adminID, force)
			if success {
				return true, nil
			}
			if !tried {
				return skip()
			}
			return false, attemptErr
		}()
	}
}

func (s *Service) storeAutoFailure(ctx context.Context, accountID int64, row store.AppleStoreSession, maintenance bool) (*storeMaintenanceError, error) {
	var failure *storeMaintenanceError
	if repo, ok := s.repo.(storeMaintenanceReader); ok {
		job, err := repo.GetStoreMaintenanceJob(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return nil, err
		}
		if err == nil && (job.Status == "pending" || job.Status == "running" || job.LastErrorCode == "runtime_handover") {
			failure = savedStoreFailureAt(job, s.now())
			// Foreground requests retain their shorter network retry policy.
			if !maintenance && failure != nil && failure.Code == storeTransport {
				failure = nil
			}
		}
	}
	s.storeAutoMu.Lock()
	if a := s.storeAuto[accountID]; a != nil && a.lastError != "" && (failure == nil || !a.completedAt.Before(failure.FailedAt)) {
		failure = a.failure(maintenance)
	}
	s.storeAutoMu.Unlock()
	if failure == nil || row.Status == "authenticated" && row.UpdatedAt.After(failure.FailedAt) {
		return nil, nil
	}
	if repo, ok := s.repo.(storeCredentialsRepository); ok && (failure.Revision > 0 || failure.requiresCredentialChange()) {
		config, err := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return nil, err
		}
		if failure.Revision > 0 && config.Revision != failure.Revision || failure.Revision == 0 && config.UpdatedAt.After(failure.FailedAt) {
			return nil, nil
		}
	}
	return failure, nil
}

func (e *storeMaintenanceError) requiresCredentialChange() bool {
	return e.Code == storeInvalid || e.Code == storeLocked
}

func (e *storeMaintenanceError) blocks(now time.Time) bool {
	return e != nil && (e.requiresCredentialChange() || now.Before(e.until))
}

func (s *Service) storeAutoCircuitOpen(ctx context.Context, accountID int64) bool {
	row, err := s.repo.GetAppleStoreSession(ctx, accountID)
	if err != nil && !readinessMissing(err) {
		return true
	}
	failure, err := s.storeAutoFailure(ctx, accountID, row, ctx.Value(storeMaintenanceKey{}) == accountID)
	return err != nil || failure.blocks(s.now())
}

func (s *Service) tryStoreSessionAuto(ctx context.Context, accountID, adminID int64, force bool) (bool, bool, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil || !account.Enabled || !sameNativeAccount(account, account) {
		return false, false, nil
	}
	if s.IsPanicStopActive(ctx) || s.IsAccountRiskFrozen(ctx, accountID) {
		return false, false, nil
	}
	row, err := s.repo.GetAppleStoreSession(ctx, accountID)
	if err == nil && row.Status == "authenticated" && strings.EqualFold(row.AppleID, accountAppleLoginID(account)) && !force {
		return true, false, nil
	}
	if !s.hasSavedStorePassword(ctx, account) {
		return false, false, nil
	}
	device, err := s.GetLocalDeviceStatus(ctx, accountID)
	if err != nil || !device.LocalCodeEligible || device.NativeSessionStatus != "authenticated" {
		return false, false, nil
	}
	ctx = context.WithValue(ctx, storeAutoContextKey{}, accountID)
	// Saved credentials and the enrolled device belong to the system-managed
	// renewal flow. The triggering administrator is recorded separately below.
	session, challenge, err := s.StartStoreSessionWithOptions(ctx, accountID, 0, nil,
		StoreLoginOptions{UseSavedCredentials: true, UseLocalDeviceCode: true})
	if challenge != nil {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		cleanupErr := s.WithCodePermit(cleanup, accountID, func(cleanup context.Context) error {
			return s.withAccountLock(cleanup, accountID, func() error {
				s.removeStoreChallenge(accountID, challenge.ID)
				return s.ResolveSystemChallenge(cleanup, accountID, challenge.ID, "failed")
			})
		})
		if cleanupErr != nil {
			slog.Error("STORE_AUTO_CHALLENGE_CLEANUP_FAILED", "account_id", accountID)
		}
	}
	success := err == nil && challenge == nil && session.Status == "authenticated"
	logArgs := []any{"account_id", accountID, "initiator_admin_id", max(adminID, 0), "success", success, "challenge_required", challenge != nil}
	if !success {
		if err == nil {
			err = applenative.ErrStoreTwoFactor
		} else {
			s.RecordAccountRiskOutcome(ctx, account, "", err)
		}
		logArgs = append(logArgs, "error_code", storeFailureCode(err))
		slog.Warn("STORE_AUTO_RENEWAL", logArgs...)
	} else {
		slog.Info("STORE_AUTO_RENEWAL", logArgs...)
	}
	return success, true, err
}
