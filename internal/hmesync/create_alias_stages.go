package hmesync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

// preparedCreationIntent bundles the one-time API key credential and reconciled
// durable creation intent shared by both native and Web HME creation paths.
type preparedCreationIntent struct {
	label            string
	note             string
	apiKeyHash       []byte
	apiKeyPrefix     string
	apiKeyCiphertext string
	recovery         creationRecovery
}

// prepareCreationIntent generates a fresh one-time API key and creation
// metadata, encrypts the key, and reconciles against any durable in-flight
// creation intent. Shared across native_hme.go and Web alias creation.
func (s *Service) prepareCreationIntent(
	ctx context.Context,
	account domain.Account,
	channel string,
	existingAliases []apple.Alias,
	listedAt time.Time,
) (preparedCreationIntent, error) {
	label, note, err := newAliasCreationMetadata()
	if err != nil {
		return preparedCreationIntent{}, wrapCryptoError(err)
	}
	rawKey, hash, prefix, err := secure.NewAPIKey()
	if err != nil {
		return preparedCreationIntent{}, wrapCryptoError(fmt.Errorf("generate automatic alias API key: %w", err))
	}
	ciphertext, err := s.encryptHMEIntentAPIKey(account.ID, rawKey)
	rawKey = ""
	if err != nil {
		return preparedCreationIntent{}, wrapCryptoError(fmt.Errorf("encrypt automatic alias API key: %w", err))
	}
	recovery, err := s.reconcileCreationIntent(ctx, account, store.HMECreationIntent{
		AccountID:        account.ID,
		Channel:          channel,
		Label:            label,
		Note:             note,
		APIKeyHash:       hash,
		APIKeyPrefix:     prefix,
		APIKeyCiphertext: ciphertext,
	}, existingAliases, listedAt)
	if err != nil {
		return preparedCreationIntent{}, err
	}
	out := preparedCreationIntent{
		label:            label,
		note:             note,
		apiKeyHash:       hash,
		apiKeyPrefix:     prefix,
		apiKeyCiphertext: ciphertext,
		recovery:         recovery,
	}
	if intent := recovery.intent; intent != nil {
		out.label = intent.Label
		out.note = intent.Note
		out.apiKeyHash = intent.APIKeyHash
		out.apiKeyPrefix = intent.APIKeyPrefix
		out.apiKeyCiphertext = intent.APIKeyCiphertext
	}
	return out, nil
}

// releaseCreationAttemptDetached returns an unused creation budget slot when
// remote creation never started.
func (s *Service) releaseCreationAttemptDetached(ctx context.Context, accountID int64, claimedAt time.Time) {
	if claimedAt.IsZero() {
		return
	}
	releaser, ok := s.repo.(interface {
		ReleaseAppleCreationAttempt(context.Context, int64, time.Time) error
	})
	if !ok {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	_ = releaser.ReleaseAppleCreationAttempt(releaseCtx, accountID, claimedAt)
}

// pauseCreationOnRateLimit persists the account-level creation cooldown when
// an unscoped rate-limit error occurs on a non-probe creation attempt.
func (s *Service) pauseCreationOnRateLimit(ctx context.Context, budget appleCreationBudgetRepository, accountID int64, resultErr error) error {
	if budget == nil || (!errors.Is(resultErr, ErrRateLimited) && !apple.IsRateLimited(resultErr)) {
		return resultErr
	}
	var scoped interface{ CreationChannelScoped() bool }
	if errors.As(resultErr, &scoped) && scoped.CreationChannelScoped() {
		return resultErr
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	until := s.now().Add(max(domain.AppleCreationRateLimitCooldown, apple.RetryDelay(resultErr)))
	if err := budget.PauseAppleCreation(persistCtx, accountID, until); err != nil {
		return errors.Join(resultErr, wrapPersistenceError(err))
	}
	return resultErr
}

// verifyAliasAccountIdentity checks inside the account lock that the target
// account is still enabled and retains the same login identity.
func (s *Service) verifyAliasAccountIdentity(ctx context.Context, expected domain.Account) error {
	current, err := s.repo.GetAccount(ctx, expected.ID)
	if err != nil {
		return err
	}
	if !current.Enabled {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if !sameIdentity(identityOf(current), identityOf(expected)) {
		return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	return nil
}

type autoCreateRepoOps struct {
	countEnabled   func(context.Context, int64) (int, error)
	getPending     func(context.Context, int64) (domain.PendingAliasAPIKey, error)
	createAlias    func(context.Context, domain.AppleWebSession, domain.Alias, string) (domain.Alias, domain.AppleWebSession, error)
	confirmPending func(context.Context, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error)
}

func (s *Service) resolveAutoCreateOps(ctx context.Context, channel string, probe bool) (autoCreateRepoOps, error) {
	var ops autoCreateRepoOps
	// Accept both the original repository contract and the short-lived richer
	// adapter shape used by early v2 integrations. The former preserves pending
	// key delivery; the latter remains usable for embedders that have not yet
	// added that optional field to their persistence layer.
	if autoRepo, ok := s.repo.(AutoCreateRepository); ok {
		ops.countEnabled = autoRepo.CountEnabledAliasesByAccount
		ops.getPending = autoRepo.GetPendingAutoAliasConfirmation
		ops.createAlias = autoRepo.CreateAliasWithPendingAPIKey
		ops.confirmPending = autoRepo.ConfirmPendingAutoAlias
	} else if modernRepo, ok := s.repo.(ModernAutoCreateRepository); ok {
		ops.countEnabled = modernRepo.CountEnabledAliasesByAccount
		ops.getPending = func(ctx context.Context, accountID int64) (domain.PendingAliasAPIKey, error) {
			alias, err := modernRepo.GetPendingAutoAliasConfirmation(ctx, accountID)
			if err != nil {
				return domain.PendingAliasAPIKey{}, err
			}
			return domain.PendingAliasAPIKey{Alias: alias}, nil
		}
		ops.createAlias = func(ctx context.Context, session domain.AppleWebSession, alias domain.Alias, _ string) (domain.Alias, domain.AppleWebSession, error) {
			return modernRepo.CreateAutoAliasCandidate(ctx, session, alias)
		}
		ops.confirmPending = modernRepo.ConfirmPendingAutoAlias
	} else {
		return autoCreateRepoOps{}, errors.New("automatic alias creation persistence is unavailable")
	}
	if occupancy, ok := s.repo.(interface {
		CountAliasCreationOccupancy(context.Context, int64) (int, error)
	}); ok {
		ops.countEnabled = occupancy.CountAliasCreationOccupancy
	}
	if preferred := domain.ScheduledCreationChannel(ctx); !probe && channel == "auto" && preferred != "" {
		if repo, ok := s.repo.(channelPendingRepository); ok {
			ops.getPending = func(ctx context.Context, id int64) (domain.PendingAliasAPIKey, error) {
				return repo.GetPendingAutoAliasConfirmationForChannel(ctx, id, preferred)
			}
		}
	}
	return ops, nil
}

// tryNativeAliasCreationPath resolves an existing creation intent and, when no
// intent exists and no legacy Web channel was explicitly requested, runs the
// Native-First creation path. Explicit apple_account / icloud_web channel
// requests bypass native dispatch to preserve compatibility.
func (s *Service) tryNativeAliasCreationPath(
	ctx context.Context,
	accountID int64,
	channel string,
	probe bool,
) (created domain.Alias, handled bool, effectiveChannel string, attempt *nativeCreationAttempt, err error) {
	effectiveChannel = channel
	var existingIntent *store.HMECreationIntent
	if repo, ok := s.repo.(creationIntentRepository); ok {
		intent, intentErr := repo.GetHMECreationIntent(ctx, accountID)
		if intentErr == nil {
			existingIntent = &intent
			if intent.Channel == domain.ReceiveModeNative {
				if s.nativeHME == nil {
					return domain.Alias{}, true, effectiveChannel, nil, markPendingConfirmation(wrapError(
						CodeAliasConfirmationPending,
						ErrAliasConfirmationPending,
						errors.New("native creation intent awaits its original directory backend"),
					))
				}
				alias, nativeErr := s.createNativeAlias(ctx, accountID, domain.ReceiveModeNative, probe)
				return alias, true, effectiveChannel, nil, nativeErr
			}
			effectiveChannel = intent.Channel
		} else if !errors.Is(intentErr, store.ErrNotFound) {
			return domain.Alias{}, true, effectiveChannel, nil, intentErr
		}
	}
	attempt = &nativeCreationAttempt{}
	ctx = context.WithValue(ctx, nativeCreationAttemptKey{}, attempt)
	if existingIntent != nil || effectiveChannel != "auto" {
		return domain.Alias{}, false, effectiveChannel, attempt, nil
	}
	if native, nativeErr := s.nativeHMEForOperation(ctx, accountID); nativeErr != nil {
		return domain.Alias{}, true, effectiveChannel, attempt, nativeErr
	} else if native {
		nativeAccount, accErr := s.repo.GetAccount(ctx, accountID)
		if accErr != nil {
			return domain.Alias{}, true, effectiveChannel, attempt, accErr
		}
		if !nativeAccount.Enabled {
			return domain.Alias{}, true, effectiveChannel, attempt, wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
		}
		if guardErr := s.checkAntiBanGuard(ctx, nativeAccount, true); guardErr != nil {
			return domain.Alias{}, true, effectiveChannel, attempt, guardErr
		}
		alias, createErr := s.createNativeAlias(ctx, accountID, effectiveChannel, probe)
		if createErr == nil {
			return alias, true, effectiveChannel, attempt, nil
		}
		var pendingMarker interface{ PendingConfirmation() bool }
		canFallback := !attempt.claimed &&
			!errors.Is(createErr, ErrAliasConfirmationPending) &&
			Code(createErr) != CodeAliasConfirmationPending &&
			!(errors.As(createErr, &pendingMarker) && pendingMarker.PendingConfirmation())
		switch {
		case canFallback && nativeHMECapabilityMissing(createErr) && s.legacyHMERecoverable(ctx, accountID):
			s.rememberMissingNativeHME(ctx, accountID)
		case canFallback && isNativeHMEEndpointAuthRejected(createErr) && s.legacyHMERecoverable(ctx, accountID):
			s.rememberNativeHMEAuthBypass(ctx, accountID, createErr)
		case canFallback && s.allowNativeWebFallback(ctx, accountID) && s.rememberNativeHMEUnavailable(ctx, accountID, createErr):
		default:
			return alias, true, effectiveChannel, attempt, createErr
		}
		if !probe {
			if ensureErr := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentCreate, effectiveChannel); ensureErr != nil {
				return domain.Alias{}, true, effectiveChannel, attempt, ensureErr
			}
		}
	}
	if alias, reconciled, reconcileErr := s.reconcileNativeCandidateLegacy(ctx, accountID, probe); reconciled || reconcileErr != nil {
		return alias, true, effectiveChannel, attempt, reconcileErr
	}
	return domain.Alias{}, false, effectiveChannel, attempt, nil
}

// aliasCreationRun carries per-invocation state across the Web/Account alias
// creation stages after native dispatch has been checked.
type aliasCreationRun struct {
	s       *Service
	ops     autoCreateRepoOps
	client  AutoAliasClient
	account domain.Account

	accountID        int64
	channel          string
	requestedChannel string
	activeChannel    string
	probe            bool

	appleCtx                   context.Context
	accountOnly                bool
	creationIdentity           accountIdentity
	riskRegion                 string
	riskRecorded               bool
	currentPercent             int
	pendingConfirmationTracked bool

	claimedBackgroundBudget appleCreationBudgetRepository
	claimedCreationSlot     bool
	claimedAt               time.Time
	remoteCreationStarted   bool

	pendingConfirmation    domain.PendingAliasAPIKey
	hasPendingConfirmation bool
	hasIntent              bool

	record        domain.AppleWebSession
	validated     apple.Session
	listedSession apple.Session
	trustedDSID   string
	listedAt      time.Time
	settings      apple.ListResult
	forwardTarget string
}

func (r *aliasCreationRun) reportProgress(ctx context.Context, phase domain.AliasCreationPhase, percent, attempt int) {
	if percent < 0 {
		percent = 0
	} else if percent > 100 {
		percent = 100
	}
	r.currentPercent = percent
	domain.ReportAliasCreationProgress(ctx, phase, percent, attempt)
}

func (r *aliasCreationRun) claimCreationSlot(ctx context.Context) error {
	if r.probe || r.claimedCreationSlot {
		return nil
	}
	budget, ok := r.s.repo.(appleCreationBudgetRepository)
	if !ok {
		return nil
	}
	now := r.s.now()
	if err := r.s.claimBackgroundCreationBudget(ctx, budget, r.accountID, now, r.probe); err != nil {
		return err
	}
	r.claimedBackgroundBudget = budget
	r.claimedCreationSlot = true
	r.claimedAt = now
	return nil
}

func (r *aliasCreationRun) demandChannelAutoLogin(ctx context.Context, channel string) {
	if r.probe || (r.requestedChannel != channel && r.requestedChannel != "auto") {
		return
	}
	demandCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	demanded := r.s.markAutomaticChannelDemandedOnExpiry(demandCtx, r.accountID, channel)
	cancel()
	if demanded {
		r.s.NotifyAutomaticLogin(r.accountID)
	}
}

func (r *aliasCreationRun) expireWebAutoSession(ctx context.Context, sessionErr error) error {
	cleanupContext, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancelCleanup()
	deleteErr := r.s.locker.WithAccountLock(cleanupContext, r.accountID, func() error {
		err := r.s.expireWebSessionPreservingTrust(cleanupContext, r.accountID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	})
	r.demandChannelAutoLogin(cleanupContext, domain.AutoLoginChannelICloudWeb)
	if errors.Is(deleteErr, store.ErrNotFound) {
		deleteErr = nil
	}
	if deleteErr == nil {
		return sessionErr
	}
	return wrapError(CodeSessionExpired, ErrSessionExpired, errors.Join(
		sessionErr,
		fmt.Errorf("delete expired Apple session: %w", deleteErr),
	))
}

func (r *aliasCreationRun) expireAutoSession(ctx context.Context, sessionErr error) error {
	if r.accountOnly {
		cleanupContext, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancelCleanup()
		managed, readErr := r.s.readAccountManagementSession(cleanupContext, r.accountID)
		if readErr == nil && managed != nil {
			managed.RefreshRejected, managed.UpdatedAt = true, r.s.now()
			readErr = r.s.persistAccountManagementSession(cleanupContext, r.accountID, r.creationIdentity, *managed)
		}
		r.demandChannelAutoLogin(cleanupContext, domain.AutoLoginChannelAppleAccount)
		return wrapError(CodeAccountSessionExpired, ErrSessionExpired, errors.Join(sessionErr, readErr))
	}
	return r.expireWebAutoSession(ctx, sessionErr)
}

func (r *aliasCreationRun) canTryWebCreation(err error) bool {
	if !r.accountOnly || r.requestedChannel != "auto" || r.probe || r.hasPendingConfirmation || r.hasIntent || !remoteCreationDefinitelyFailed(err) {
		return false
	}
	if explicitWebFailure(err, apple.ErrInvalidSession) || explicitWebFailure(err, ErrLoginRequired) {
		return true
	}
	var upstream *apple.Error
	if !explicitWebFailure(err, apple.ErrCreationNotAllowed) || !errors.As(err, &upstream) {
		return false
	}
	// Explicit entitlement, quota, terms and security decisions apply across channels.
	return upstream.StatusCode == 412 && (upstream.AccountFailure == nil || upstream.AccountFailure.Evidence == "account_creation_rejected")
}

func (r *aliasCreationRun) useWebCreation(fallback aliasCreationContext) {
	r.accountOnly = false
	r.activeChannel = domain.AutoLoginChannelICloudWeb
	r.record, r.listedSession = fallback.Record, fallback.Session
	r.validated, r.trustedDSID = r.listedSession, r.listedSession.DSID
}

func (r *aliasCreationRun) listAliases(ctx context.Context, session apple.Session) (apple.ListResult, apple.Session, error) {
	if !r.accountOnly {
		return r.s.client.ListAliases(ctx, session)
	}
	list, returned, err := r.s.listCreationAccountAliases(ctx, session)
	if !r.probe {
		err = r.s.scopeCreationThrottle(ctx, r.accountID, "apple_account", err)
	}
	return list, returned, err
}

func (r *aliasCreationRun) checkpointSession(opCtx context.Context, session apple.Session) error {
	if r.accountOnly {
		if session.Account == nil || !sameEmail(session.Account.AppleID, r.account.LoginID()) {
			return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		return r.s.persistAccountManagementSession(opCtx, r.accountID, identityOf(r.account), *session.Account)
	}
	_, err := r.s.persistSession(opCtx, r.accountID, identityOf(r.account), session)
	return err
}

func (r *aliasCreationRun) checkpointReturnedSession(opCtx context.Context, returned *apple.Session, fallbackRegion apple.Region) error {
	if strings.TrimSpace(returned.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(returned.AppleID), strings.TrimSpace(r.record.AppleID)) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if identityErr := validateSessionDSID(r.trustedDSID, *returned); !r.accountOnly && identityErr != nil {
		return identityErr
	}
	normalizeSession(returned, r.record.AppleID, fallbackRegion, r.s.now())
	region, err := normalizeRegion(returned.Region)
	if err != nil {
		return err
	}
	returned.Region = region
	return r.checkpointSession(opCtx, *returned)
}

func (r *aliasCreationRun) creationSessionRecord(opCtx context.Context, returned apple.Session) (domain.AppleWebSession, error) {
	if r.accountOnly {
		return r.s.accountCreationSessionRecord(opCtx, r.accountID, r.record.AppleID, returned)
	}
	return r.s.autoCreateSessionRecord(opCtx, r.accountID, r.record.AppleID, r.trustedDSID, r.validated.Region, returned)
}

func (r *aliasCreationRun) publishAlias(
	opCtx context.Context,
	sessionRecord domain.AppleWebSession,
	alias domain.Alias,
	apiKeyCiphertext string,
) (domain.Alias, error) {
	var saved domain.Alias
	publishErr := r.s.locker.WithAccountLock(opCtx, r.accountID, func() error {
		if err := r.s.verifyAliasAccountIdentity(opCtx, r.account); err != nil {
			return err
		}
		var saveErr error
		saved, _, saveErr = r.ops.createAlias(opCtx, sessionRecord, alias, apiKeyCiphertext)
		return saveErr
	})
	if errors.Is(publishErr, store.ErrAliasOwnershipConflict) {
		return domain.Alias{}, wrapError(CodeAliasOwnershipConflict, ErrAliasOwnershipConflict, publishErr)
	}
	if errors.Is(publishErr, store.ErrICloudMailboxRequired) {
		return domain.Alias{}, wrapError(CodeAccountChanged, ErrAccountChanged, publishErr)
	}
	return saved, publishErr
}

func (r *aliasCreationRun) confirmPendingAlias(
	opCtx context.Context,
	pending domain.Alias,
	confirmed apple.Alias,
	returned apple.Session,
	attempt int,
) (domain.Alias, error) {
	r.reportProgress(opCtx, domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, attempt)
	address, err := normalizeAutoAliasAddress(confirmed.HME)
	if err != nil {
		return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, err)
	}
	if address != domain.NormalizeEmail(pending.Address) {
		return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending,
			errors.New("Apple returned a different pending alias address"))
	}
	if !confirmed.IsActive {
		return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending,
			errors.New("Apple returned an inactive pending alias"))
	}
	if !sameEmail(confirmed.ForwardToEmail, r.forwardTarget) {
		return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	sessionRecord, err := r.creationSessionRecord(opCtx, returned)
	if err != nil {
		if Code(err) != "" {
			return domain.Alias{}, err
		}
		return domain.Alias{}, wrapPersistenceError(err)
	}
	r.reportProgress(opCtx, domain.AliasCreationPhaseSavingResult, autoCreateSavingResultPercent, attempt)
	var saved domain.Alias
	confirmErr := r.s.locker.WithAccountLock(opCtx, r.accountID, func() error {
		if err := r.s.verifyAliasAccountIdentity(opCtx, r.account); err != nil {
			return err
		}
		var err error
		saved, _, err = r.ops.confirmPending(opCtx, sessionRecord, pending.ID)
		return err
	})
	if confirmErr != nil {
		if errors.Is(confirmErr, store.ErrICloudMailboxRequired) {
			confirmErr = wrapError(CodeAccountChanged, ErrAccountChanged, confirmErr)
		} else {
			confirmErr = wrapPersistenceError(confirmErr)
		}
	}
	return saved, confirmErr
}

func (r *aliasCreationRun) confirmAccountDetail(ctx context.Context, candidate apple.Alias, session apple.Session) (apple.Alias, apple.Session, error) {
	reader, ok := r.s.client.(accountAliasReader)
	if !ok || session.Account == nil || candidate.AnonymousID == "" {
		return candidate, session, nil
	}
	confirmed, managed, readErr := reader.GetAccountAlias(r.appleCtx, *session.Account, candidate)
	session.Account = &managed
	if !r.probe {
		readErr = r.s.scopeCreationThrottle(ctx, r.accountID, "apple_account", readErr)
	}
	if err := r.checkpointSession(ctx, session); err != nil {
		return candidate, session, errors.Join(wrapPersistenceError(err), readErr)
	}
	if readErr != nil {
		return candidate, session, mapAppleError(readErr, false)
	}
	return confirmed, session, nil
}

func (r *aliasCreationRun) checkAliasCapacity(ctx context.Context) error {
	count, err := r.ops.countEnabled(ctx, r.accountID)
	if err != nil {
		return err
	}
	if count >= domain.MaxEnabledAliasesPerAccount {
		return store.ErrAliasLimit
	}
	return nil
}

// loadAndValidateSession runs Stage 1-2: account/proxy/anti-ban/capacity
// checks, session load + validation, directory list preflight, and checkpoint.
func (r *aliasCreationRun) loadAndValidateSession(ctx context.Context) error {
	r.reportProgress(ctx, domain.AliasCreationPhaseCheckingAccount, autoCreateCheckingAccountPercent, 0)
	account, err := r.s.repo.GetAccount(ctx, r.accountID)
	if err != nil {
		return err
	}
	r.account = account
	r.creationIdentity = identityOf(account)
	r.appleCtx, err = r.s.accountProxyForAccount(ctx, account)
	if err != nil {
		return err
	}
	if !account.Enabled {
		return wrapError(CodeAccountDisabled, ErrAccountDisabled, nil)
	}
	if guardErr := r.s.checkAntiBanGuard(ctx, account, true); guardErr != nil {
		return guardErr
	}
	if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
		return isoErr
	}
	if domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
		return wrapError(CodeMailboxAuthenticationPaused, domain.ErrIMAPAuthenticationPaused, nil)
	}

	r.reportProgress(ctx, domain.AliasCreationPhaseCheckingCapacity, autoCreateCheckingCapacityPercent, 0)
	pendingConfirmation, pendingErr := r.ops.getPending(ctx, r.accountID)
	r.pendingConfirmation = pendingConfirmation
	r.hasPendingConfirmation = pendingErr == nil
	r.pendingConfirmationTracked = r.hasPendingConfirmation
	if pendingErr != nil && !errors.Is(pendingErr, store.ErrNotFound) {
		return pendingErr
	}
	r.hasIntent, err = r.s.hasCreationIntent(ctx, r.accountID)
	if err != nil {
		return err
	}
	if !r.hasPendingConfirmation && !r.hasIntent {
		if err := r.checkAliasCapacity(ctx); err != nil {
			return err
		}
	}

	r.reportProgress(ctx, domain.AliasCreationPhaseLoadingSession, autoCreateLoadingSessionPercent, 0)
	r.activeChannel = r.channel
	prepared, err := r.s.prepareAliasCreation(ctx, account, r.activeChannel)
	if err != nil {
		return err
	}
	if prepared.AccountSessionExpired {
		r.demandChannelAutoLogin(ctx, domain.AutoLoginChannelAppleAccount)
	}
	r.accountOnly = prepared.AccountOnly
	r.record = prepared.Record
	session := prepared.Session
	if r.accountOnly {
		originalCreateAlias, originalConfirmPending := r.ops.createAlias, r.ops.confirmPending
		r.activeChannel = domain.AutoLoginChannelAppleAccount
		repo := r.s.repo.(channelAutoCreateRepository)
		r.ops.createAlias = func(ctx context.Context, record domain.AppleWebSession, alias domain.Alias, key string) (domain.Alias, domain.AppleWebSession, error) {
			if !r.accountOnly {
				return originalCreateAlias(ctx, record, alias, key)
			}
			return repo.CreateAliasWithPendingAPIKeyForChannel(ctx, "apple_account", record, alias, key)
		}
		r.ops.confirmPending = func(ctx context.Context, record domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
			if !r.accountOnly {
				return originalConfirmPending(ctx, record, id)
			}
			return repo.ConfirmPendingAutoAliasForChannel(ctx, "apple_account", record, id)
		}
	} else {
		r.record, session, err = r.s.loadSession(ctx, r.accountID)
	}
	if err != nil {
		if errors.Is(err, ErrSessionExpired) {
			err = r.expireAutoSession(ctx, err)
		}
		return err
	}
	r.trustedDSID = strings.TrimSpace(session.DSID)
	if r.trustedDSID == "" && !r.accountOnly {
		return r.expireAutoSession(ctx, wrapError(CodeSessionExpired, ErrSessionExpired,
			errors.New("stored Apple session omitted the account identifier")))
	}
	// Interactive and unscheduled callers must use the same pending scope as
	// the channel they will actually select. An expired ACC candidate must not
	// block an independent Web attempt; unknown provenance still gates both.
	if repo, ok := r.s.repo.(channelPendingRepository); ok && r.hasPendingConfirmation {
		selected := r.activeChannel
		if selected == "auto" {
			selected = ""
			if !r.probe {
				selected = domain.ScheduledCreationChannel(ctx)
			}
			if selected == "" {
				selected = "icloud_web"
				if accountCreationSessionUsable(session.Account, r.s.now()) && !domain.WebOnlyCreation(ctx) {
					selected = "apple_account"
				}
			}
		}
		r.pendingConfirmation, pendingErr = repo.GetPendingAutoAliasConfirmationForChannel(ctx, r.accountID, selected)
		if pendingErr != nil && !errors.Is(pendingErr, store.ErrNotFound) {
			return pendingErr
		}
		r.hasPendingConfirmation = pendingErr == nil
		r.pendingConfirmationTracked = r.hasPendingConfirmation
		if !r.hasPendingConfirmation && !r.hasIntent {
			if err := r.checkAliasCapacity(ctx); err != nil {
				return err
			}
		}
	}
	// A fresh address consumes a creation slot before any Apple request. A
	// pre-existing candidate follows the reconciliation path below without
	// claiming another slot.
	if !r.hasPendingConfirmation && !r.hasIntent {
		if err := r.claimCreationSlot(ctx); err != nil {
			return err
		}
	}

	r.reportProgress(ctx, domain.AliasCreationPhaseValidatingSession, autoCreateValidatingSessionPercent, 0)
	validated := session
	if !r.accountOnly {
		validated, err = r.s.client.Validate(r.appleCtx, session)
	}
	if err != nil {
		mapped := mapAppleError(err, false)
		if errors.Is(mapped, ErrSessionExpired) {
			mapped = r.expireAutoSession(ctx, mapped)
		}
		if r.hasPendingConfirmation && (errors.Is(mapped, ErrUpstream) || errors.Is(mapped, ErrRateLimited)) {
			return wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, mapped)
		}
		return mapped
	}
	if strings.TrimSpace(validated.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(validated.AppleID), strings.TrimSpace(r.record.AppleID)) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if identityErr := validateSessionDSID(r.trustedDSID, validated); !r.accountOnly && identityErr != nil {
		if errors.Is(identityErr, ErrSessionExpired) {
			identityErr = r.expireAutoSession(ctx, identityErr)
		}
		return identityErr
	}
	normalizeSession(&validated, r.record.AppleID, session.Region, r.s.now())
	r.validated = validated
	if validated.Region != "" {
		r.riskRegion = string(validated.Region)
	}

	if r.hasPendingConfirmation {
		r.reportProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, 1)
	} else {
		r.reportProgress(ctx, domain.AliasCreationPhaseCheckingForwarding, autoCreateCheckingForwardingPercent, 0)
	}
	r.listedAt = r.s.now()
	settings, listedSession, err := r.listAliases(r.appleCtx, validated)
	if r.canTryWebCreation(err) {
		accountSessionInvalid := explicitWebFailure(err, apple.ErrInvalidSession)
		if listedSession.Account != nil {
			if accountSessionInvalid {
				listedSession.Account.RefreshRejected = true
				listedSession.Account.UpdatedAt = r.s.now()
			}
			if saveErr := r.checkpointSession(ctx, listedSession); saveErr != nil {
				return errors.Join(mapAppleError(err, false), wrapPersistenceError(saveErr))
			}
		}
		if accountSessionInvalid {
			r.demandChannelAutoLogin(ctx, domain.AutoLoginChannelAppleAccount)
		}
		fallback, list, fallbackErr := r.s.prepareWebCreationFallback(r.appleCtx, account, "", false)
		if fallbackErr != nil {
			if errors.Is(fallbackErr, ErrSessionExpired) {
				fallbackErr = r.expireWebAutoSession(ctx, fallbackErr)
			}
			return errors.Join(mapAppleError(err, false), fallbackErr)
		}
		r.useWebCreation(fallback)
		validated, listedSession, settings, err = fallback.Session, fallback.Session, list, nil
	}
	if err != nil {
		if r.accountOnly && listedSession.Account != nil {
			if explicitWebFailure(err, apple.ErrInvalidSession) {
				return r.expireAutoSession(ctx, mapAppleError(err, false))
			}
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			persistErr := r.s.persistAccountManagementSession(persistCtx, r.accountID, r.creationIdentity, *listedSession.Account)
			cancel()
			return errors.Join(mapAppleError(err, false), persistErr)
		}
		mapped := mapAppleError(err, false)
		if errors.Is(err, apple.ErrHMEAuthentication) {
			if checkpointErr := r.s.preserveValidatedDirectorySession(ctx, account, r.record, session, validated, false); checkpointErr != nil {
				return errors.Join(wrapPersistenceError(checkpointErr), mapped)
			}
		}
		if errors.Is(mapped, ErrSessionExpired) {
			mapped = r.expireAutoSession(ctx, mapped)
		}
		if r.hasPendingConfirmation && (errors.Is(mapped, ErrUpstream) || errors.Is(mapped, ErrRateLimited)) {
			return wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, mapped)
		}
		return mapped
	}
	if strings.TrimSpace(listedSession.AppleID) != "" &&
		!strings.EqualFold(strings.TrimSpace(listedSession.AppleID), strings.TrimSpace(r.record.AppleID)) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if identityErr := validateSessionDSID(r.trustedDSID, listedSession); !r.accountOnly && identityErr != nil {
		if errors.Is(identityErr, ErrSessionExpired) {
			identityErr = r.expireAutoSession(ctx, identityErr)
		}
		return identityErr
	}
	normalizeSession(&listedSession, r.record.AppleID, validated.Region, r.s.now())
	listedRegion, err := normalizeRegion(listedSession.Region)
	if err != nil {
		return err
	}
	listedSession.Region = listedRegion
	if listedRegion != "" {
		r.riskRegion = string(listedRegion)
	}
	r.settings = settings
	r.listedSession = listedSession
	r.forwardTarget = account.Email
	if selected := domain.NormalizeEmail(settings.SelectedForwardTo); selected != "" &&
		containsForwardingCandidate(settings.ForwardToEmails, selected) {
		r.forwardTarget = selected
	}
	// ListAliases may rotate cookies even when the forwarding preflight rejects
	// the operation. Preserve that valid checkpoint so a corrected setting does
	// not force an otherwise unnecessary Apple login.
	if err := r.checkpointSession(ctx, listedSession); err != nil {
		return wrapPersistenceError(err)
	}
	return nil
}

// reconcilePendingCandidate runs Stage 3: reconciles an existing pending alias
// candidate via directory match, Account detail/completion, or stale discard.
func (r *aliasCreationRun) reconcilePendingCandidate(ctx context.Context) (domain.Alias, bool, error) {
	if !r.hasPendingConfirmation {
		return domain.Alias{}, false, nil
	}
	persistManaged := func(opCtx context.Context, managed apple.AccountSession) error {
		return r.s.persistAccountManagementSession(opCtx, r.accountID, identityOf(r.account), managed)
	}
	reviewed, positive, returned, reviewErr := r.s.reviewOldAccountCandidate(r.appleCtx, r.account, r.pendingConfirmation, r.settings, r.listedSession, persistManaged)
	if reviewErr != nil {
		return domain.Alias{}, true, reviewErr
	}
	r.listedSession = returned
	if positive != nil {
		saved, err := r.confirmPendingAlias(ctx, r.pendingConfirmation.Alias, *positive, r.listedSession, 1)
		return saved, true, err
	}
	if reviewed {
		r.hasPendingConfirmation, r.pendingConfirmationTracked = false, false
		if err := r.checkAliasCapacity(ctx); err != nil {
			return domain.Alias{}, true, err
		}
		return domain.Alias{}, false, nil
	}

	if confirmed, found := findAppleAlias(r.settings.Aliases, r.pendingConfirmation.Alias.Address); found {
		saved, err := r.confirmPendingAlias(ctx, r.pendingConfirmation.Alias, confirmed, r.listedSession, 1)
		return saved, true, err
	}
	_, hasCompleter := r.s.client.(accountAliasCompleter)
	canResumeAccountAlias := hasCompleter &&
		r.pendingConfirmation.CreationChannel == "apple_account" &&
		r.pendingConfirmation.CreationRemoteID == "" &&
		r.listedSession.Account != nil &&
		r.listedSession.Account.APIKey != "" &&
		!r.listedSession.Account.RefreshRejected &&
		sameEmail(r.listedSession.Account.AppleID, r.record.AppleID)
	if r.accountOnly && r.pendingConfirmation.CreationChannel == "apple_account" && r.pendingConfirmation.CreationRemoteID == "" && !canResumeAccountAlias {
		return domain.Alias{}, true, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
	}

	pendingCreatedAt := r.pendingConfirmation.CreatedAt
	if pendingCreatedAt.IsZero() {
		pendingCreatedAt = r.pendingConfirmation.Alias.CreatedAt
	}
	staleBefore := r.s.now().Add(-stalePendingAliasConfirmationAge)
	if r.pendingConfirmation.CreationChannel == "apple_account" && r.pendingConfirmation.CreationRemoteID != "" {
		if !r.probe {
			until, err := r.s.creationChannelPausedUntil(ctx, r.accountID, "apple_account")
			if err != nil {
				return domain.Alias{}, true, wrapPersistenceError(err)
			}
			if until.After(r.s.now()) {
				return domain.Alias{}, true, creationCooldownError(until, r.s.now())
			}
		}
		candidate := apple.Alias{HME: r.pendingConfirmation.Address, AnonymousID: r.pendingConfirmation.CreationRemoteID}
		confirmed, returned, detailErr := r.confirmAccountDetail(ctx, candidate, r.listedSession)
		if detailErr == nil && confirmed.ForwardToEmail != "" {
			saved, err := r.confirmPendingAlias(ctx, r.pendingConfirmation.Alias, confirmed, returned, 2)
			return saved, true, err
		}
		return domain.Alias{}, true, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, detailErr)
	}

	var resumeCause error
	completionAcknowledged := false
	if completer, ok := r.s.client.(accountAliasCompleter); ok && r.pendingConfirmation.CreationChannel != "icloud_web" && r.listedSession.Account != nil &&
		r.listedSession.Account.APIKey != "" && !r.listedSession.Account.RefreshRejected && sameEmail(r.listedSession.Account.AppleID, r.record.AppleID) {
		if !r.probe {
			until, err := r.s.creationChannelPausedUntil(ctx, r.accountID, "apple_account")
			if err != nil {
				return domain.Alias{}, true, wrapPersistenceError(err)
			}
			if until.After(r.s.now()) {
				return domain.Alias{}, true, creationCooldownError(until, r.s.now())
			}
		}
		if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
			r.pendingConfirmationTracked = false
			return domain.Alias{}, true, isoErr
		}
		resumed, managed, resumeErr := completer.CompleteAccountAlias(
			r.appleCtx, *r.listedSession.Account, r.pendingConfirmation.Alias.Address, r.pendingConfirmation.Alias.Label, "",
		)
		r.listedSession.Account = &managed
		if !r.probe {
			resumeErr = r.s.scopeCreationThrottle(ctx, r.accountID, "apple_account", resumeErr)
		}
		if err := r.checkpointSession(ctx, r.listedSession); err != nil {
			return domain.Alias{}, true, errors.Join(wrapPersistenceError(err), resumeErr)
		}
		completionAcknowledged = resumeErr == nil && resumed.AnonymousID != ""
		if completionAcknowledged {
			if !sameEmail(resumed.HME, r.pendingConfirmation.Address) {
				return domain.Alias{}, true, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, errors.New("completed candidate address mismatch"))
			}
			if repo, ok := r.s.repo.(candidateDetailRepository); ok {
				persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
				err := repo.SaveAliasCreationCandidateDetail(persistCtx, r.accountID, r.pendingConfirmation.ID, "apple_account", resumed.AnonymousID)
				cancel()
				if err != nil {
					return domain.Alias{}, true, wrapPersistenceError(err)
				}
			}
			var detailErr error
			resumed, r.listedSession, detailErr = r.confirmAccountDetail(ctx, resumed, r.listedSession)
			if detailErr == nil && resumed.ForwardToEmail != "" {
				saved, err := r.confirmPendingAlias(ctx, r.pendingConfirmation.Alias, resumed, r.listedSession, 2)
				return saved, true, err
			}
			resumeErr = detailErr
		}
		resumeCause = resumeErr
		if strings.TrimSpace(resumed.HME) != "" {
			resumedSettings, resumedSession, listErr := r.listAliases(r.appleCtx, r.listedSession)
			if hasAppleSessionState(resumedSession) {
				r.listedSession = resumedSession
			}
			if err := r.checkpointSession(ctx, r.listedSession); err != nil {
				return domain.Alias{}, true, wrapPersistenceError(err)
			}
			if listErr == nil {
				if confirmed, found := findAppleAlias(resumedSettings.Aliases, r.pendingConfirmation.Alias.Address); found {
					saved, err := r.confirmPendingAlias(ctx, r.pendingConfirmation.Alias, confirmed, r.listedSession, 2)
					return saved, true, err
				}
			}
		}
		if resumeErr != nil && (errors.Is(resumeErr, apple.ErrInvalidSession) ||
			apple.IsRateLimited(resumeErr) ||
			errors.Is(resumeErr, apple.ErrCreationNotAllowed) ||
			errors.Is(resumeErr, apple.ErrTermsRequired)) {
			return domain.Alias{}, true, mapAppleError(resumeErr, false)
		}
	}
	if resumeCause != nil || completionAcknowledged || r.pendingConfirmation.CreationChannel != "" || pendingCreatedAt.IsZero() || pendingCreatedAt.After(staleBefore) {
		return domain.Alias{}, true, wrapError(
			CodeAliasConfirmationPending,
			ErrAliasConfirmationPending,
			errors.Join(errors.New("Apple list omitted the pending reserved alias"), resumeCause),
		)
	}
	discarder, ok := r.s.repo.(StalePendingAutoAliasRepository)
	if !ok {
		return domain.Alias{}, true, wrapError(
			CodeAliasConfirmationPending,
			ErrAliasConfirmationPending,
			errors.New("Apple list omitted a stale pending reserved alias"),
		)
	}
	if err := discarder.DiscardStalePendingAutoAlias(ctx, r.accountID, r.pendingConfirmation.Alias.ID, staleBefore); err != nil {
		if errors.Is(err, store.ErrAliasConfirmationPending) || errors.Is(err, store.ErrNotFound) {
			return domain.Alias{}, true, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				errors.New("pending reserved alias changed before stale recovery"),
			)
		}
		return domain.Alias{}, true, wrapPersistenceError(err)
	}
	r.hasPendingConfirmation = false
	r.pendingConfirmationTracked = false
	if err := r.checkAliasCapacity(ctx); err != nil {
		return domain.Alias{}, true, err
	}
	return domain.Alias{}, false, nil
}

// ensureInitialForwarding runs Stage 4: validates selectedForwardTo and
// initializes it automatically on a zero-alias Web account when possible.
func (r *aliasCreationRun) ensureInitialForwarding(ctx context.Context) error {
	forwardingErr := validateAutoCreateForwardingTarget(r.settings, r.forwardTarget)
	if !errors.Is(forwardingErr, ErrForwardingTargetMissing) {
		return forwardingErr
	}
	if r.accountOnly {
		return forwardingErr
	}
	updater, canUpdate := r.s.client.(ForwardingTargetUpdater)
	initTarget := ""
	if canUpdate && len(r.settings.Aliases) == 0 {
		initTarget = r.s.selectInitialForwardingTarget(ctx, r.account, r.settings.ForwardToEmails)
	}
	if initTarget == "" {
		return forwardingErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
		return isoErr
	}
	r.forwardTarget = initTarget
	r.reportProgress(ctx, domain.AliasCreationPhaseInitializingForwarding, autoCreateInitializingForwardingPercent, 0)
	updatedForwardingSession, updateErr := updater.UpdateForwardTo(r.appleCtx, r.listedSession, initTarget)
	if !hasAppleSessionState(updatedForwardingSession) {
		updatedForwardingSession = r.listedSession
	}
	var mappedUpdateErr error
	if updateErr != nil {
		mappedUpdateErr = mapAppleError(updateErr, false)
		if errors.Is(mappedUpdateErr, ErrSessionExpired) {
			return r.expireAutoSession(ctx, mappedUpdateErr)
		}
	}
	checkpointContext, cancelCheckpoint := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	checkpointErr := r.checkpointReturnedSession(checkpointContext, &updatedForwardingSession, r.listedSession.Region)
	cancelCheckpoint()
	if checkpointErr != nil {
		checkpointErr = wrapPersistenceError(checkpointErr)
		if mappedUpdateErr != nil {
			return errors.Join(checkpointErr, mappedUpdateErr)
		}
		return checkpointErr
	}
	if mappedUpdateErr != nil && !errors.Is(mappedUpdateErr, ErrUpstream) &&
		!errors.Is(mappedUpdateErr, context.Canceled) &&
		!errors.Is(mappedUpdateErr, context.DeadlineExceeded) {
		return mappedUpdateErr
	}

	verifyContext, cancelVerify := context.WithTimeout(context.WithoutCancel(r.appleCtx), autoCreateRecoveryTimeout)
	verifiedSettings, verifiedSession, verifyErr := r.s.client.ListAliases(verifyContext, updatedForwardingSession)
	cancelVerify()
	if !hasAppleSessionState(verifiedSession) {
		verifiedSession = updatedForwardingSession
	}
	var mappedVerifyErr error
	if verifyErr != nil {
		mappedVerifyErr = mapAppleError(verifyErr, false)
		if errors.Is(mappedVerifyErr, ErrSessionExpired) {
			mappedVerifyErr = r.expireAutoSession(ctx, mappedVerifyErr)
			if mappedUpdateErr != nil {
				return errors.Join(mappedVerifyErr, mappedUpdateErr)
			}
			return mappedVerifyErr
		}
	}
	verifyCheckpointContext, cancelVerifyCheckpoint := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	checkpointErr = r.checkpointReturnedSession(verifyCheckpointContext, &verifiedSession, updatedForwardingSession.Region)
	cancelVerifyCheckpoint()
	if checkpointErr != nil {
		checkpointErr = wrapPersistenceError(checkpointErr)
		if mappedVerifyErr != nil {
			checkpointErr = errors.Join(checkpointErr, mappedVerifyErr)
		}
		if mappedUpdateErr != nil {
			checkpointErr = errors.Join(checkpointErr, mappedUpdateErr)
		}
		return checkpointErr
	}
	if mappedVerifyErr != nil {
		if callerErr := ctx.Err(); callerErr != nil {
			return callerErr
		}
		if mappedUpdateErr != nil {
			return errors.Join(mappedVerifyErr, mappedUpdateErr)
		}
		return mappedVerifyErr
	}
	r.settings = verifiedSettings
	r.listedSession = verifiedSession
	if mappedUpdateErr == nil && len(r.settings.Aliases) == 0 && domain.NormalizeEmail(r.settings.SelectedForwardTo) == "" {
		r.settings.SelectedForwardTo = initTarget
	}
	forwardingErr = validateAutoCreateForwardingTarget(r.settings, r.forwardTarget)
	if callerErr := ctx.Err(); callerErr != nil {
		return callerErr
	}
	if forwardingErr != nil && mappedUpdateErr != nil {
		return errors.Join(forwardingErr, mappedUpdateErr)
	}
	return forwardingErr
}

// reserveAndConfirmAlias runs Stage 5: prepares intent/API key, reserves via
// Account/Web channel, publishes the provisional candidate, and confirms it
// immediately or through bounded read-only directory polling.
func (r *aliasCreationRun) reserveAndConfirmAlias(ctx context.Context) (domain.Alias, error) {
	if !r.hasIntent {
		if err := r.claimCreationSlot(ctx); err != nil {
			return domain.Alias{}, err
		}
	}

	r.reportProgress(ctx, domain.AliasCreationPhasePreparingKey, autoCreatePreparingKeyPercent, 0)
	if err := ctx.Err(); err != nil {
		return domain.Alias{}, err
	}
	preparedIntent, err := r.s.prepareCreationIntent(ctx, r.account, r.activeChannel, r.settings.Aliases, r.listedAt)
	if err != nil {
		return domain.Alias{}, err
	}
	hash := preparedIntent.apiKeyHash
	prefix := preparedIntent.apiKeyPrefix
	apiKeyCiphertext := preparedIntent.apiKeyCiphertext
	recovery := preparedIntent.recovery
	intent := recovery.intent
	if intent != nil {
		ctx = creationIntentContext(ctx, intent)
		r.appleCtx = creationIntentContext(r.appleCtx, intent)
	}

	created, updated := recovery.alias, r.listedSession
	var createErr error
	if recovery.resumed {
		r.pendingConfirmationTracked = true
		if r.accountOnly || intent.Channel == "apple_account" {
			created.Origin = "APPLE_ACCOUNT"
		}
	} else {
		r.reportProgress(ctx, domain.AliasCreationPhaseReserving, autoCreateReservingPercent, 0)
		if err := r.claimCreationSlot(ctx); err != nil {
			_ = r.s.releaseCreationIntent(ctx, intent)
			return domain.Alias{}, err
		}
		if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
			_ = r.s.releaseCreationIntent(ctx, intent)
			return domain.Alias{}, isoErr
		}
		if err := r.s.checkpointCreationIntent(ctx, intent, "", "", true); err != nil {
			return domain.Alias{}, markPendingConfirmation(wrapPersistenceError(err))
		}
		r.pendingConfirmationTracked = intent != nil
		remoteCtx, cancelRemote := creationIntentRemoteContext(r.appleCtx, intent)
		created, updated, createErr = r.s.createRemoteAliasWithModeContext(ctx, remoteCtx, r.accountID, r.listedSession, r.client, r.activeChannel, r.probe)
		cancelRemote()
		var notStarted *remoteCreationNotStartedError
		if createErr == nil || !errors.As(createErr, &notStarted) {
			r.remoteCreationStarted = true
		}
	}

	var webCleanupErr error
	if created.HME == "" && created.AnonymousID == "" && r.canTryWebCreation(createErr) {
		if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
			createErr = isoErr
		} else if fallback, list, fallbackErr := r.s.prepareWebCreationFallback(r.appleCtx, r.account, r.forwardTarget, false); fallbackErr == nil {
			if updated.Account != nil {
				if err := r.checkpointSession(ctx, updated); err != nil {
					return domain.Alias{}, errors.Join(wrapPersistenceError(err), createErr)
				}
			}
			r.useWebCreation(fallback)
			r.settings = list
			if err := r.checkpointSession(ctx, r.listedSession); err != nil {
				return domain.Alias{}, wrapPersistenceError(err)
			}
			if isoErr := r.s.checkScheduledSelfHealIsolation(ctx, r.accountID, r.probe); isoErr != nil {
				updated = apple.Session{}
				createErr = isoErr
			} else {
				remoteCtx, cancelRemote := creationIntentRemoteContext(r.appleCtx, intent)
				created, updated, createErr = r.s.createRemoteAliasWithModeContext(ctx, remoteCtx, r.accountID, r.listedSession, r.client, r.activeChannel, false)
				cancelRemote()
				var notStarted *remoteCreationNotStartedError
				if createErr == nil || !errors.As(createErr, &notStarted) {
					r.remoteCreationStarted = true
				}
			}
		} else if errors.Is(fallbackErr, ErrSessionExpired) {
			// Clean up the expired Web session and wake icloud_web relogin without
			// polluting createErr: if the original apple_account failure was a non-auth
			// 412 rejection, joining ErrSessionExpired into createErr would make the
			// error path below falsely mark the valid apple_account session as
			// RefreshRejected. Preserve only real Web cleanup persistence failures and
			// join them after original-channel error handling finishes.
			if expireErr := r.expireWebAutoSession(ctx, fallbackErr); expireErr != nil && expireErr != fallbackErr {
				webCleanupErr = expireErr
			}
		}
	}

	var mappedCreateErr error
	if createErr != nil {
		if normalized, matched := classifyAutoLoginRiskError(createErr); matched {
			regionForRisk := string(r.listedSession.Region)
			if regionForRisk == "" {
				regionForRisk = r.riskRegion
			}
			r.s.recordAntiBanRisk(ctx, r.account, regionForRisk, normalized)
			r.riskRecorded = true
		}
		mappedCreateErr = createErr
		var localBudget *store.AppleCreationBudgetError
		if Code(createErr) == "" && !errors.As(createErr, &localBudget) {
			mappedCreateErr = mapAppleError(createErr, false)
		}
	}

	if strings.TrimSpace(created.HME) == "" {
		if remoteCreationDefinitelyFailed(createErr) {
			if releaseErr := r.s.releaseCreationIntent(ctx, intent); releaseErr != nil {
				return domain.Alias{}, errors.Join(markPendingConfirmation(wrapPersistenceError(releaseErr)), mappedCreateErr, webCleanupErr)
			}
			r.pendingConfirmationTracked = false
		}
		if mappedCreateErr != nil {
			if !errors.Is(mappedCreateErr, context.Canceled) &&
				!errors.Is(mappedCreateErr, context.DeadlineExceeded) &&
				hasAppleSessionState(updated) {
				if checkpointErr := r.checkpointReturnedSession(ctx, &updated, r.listedSession.Region); checkpointErr != nil {
					return domain.Alias{}, errors.Join(wrapPersistenceError(checkpointErr), mappedCreateErr, webCleanupErr)
				}
			}
			if errors.Is(mappedCreateErr, ErrSessionExpired) {
				mappedCreateErr = r.expireAutoSession(ctx, mappedCreateErr)
			}
			if webCleanupErr != nil {
				return domain.Alias{}, errors.Join(mappedCreateErr, webCleanupErr)
			}
			return domain.Alias{}, mappedCreateErr
		}
		return domain.Alias{}, wrapError(CodeUpstreamError, ErrUpstream,
			errors.New("Apple reserve response omitted the generated alias address"))
	}

	if strings.TrimSpace(created.AnonymousID) == "" &&
		(errors.Is(createErr, apple.ErrCreationNotAllowed) || errors.Is(mappedCreateErr, ErrCreationNotAllowed)) {
		if releaseErr := r.s.releaseCreationIntent(ctx, intent); releaseErr != nil {
			return domain.Alias{}, errors.Join(markPendingConfirmation(wrapPersistenceError(releaseErr)), mappedCreateErr)
		}
		r.pendingConfirmationTracked = false
		if !errors.Is(mappedCreateErr, context.Canceled) &&
			!errors.Is(mappedCreateErr, context.DeadlineExceeded) &&
			hasAppleSessionState(updated) {
			if checkpointErr := r.checkpointReturnedSession(ctx, &updated, r.listedSession.Region); checkpointErr != nil {
				return domain.Alias{}, errors.Join(wrapPersistenceError(checkpointErr), mappedCreateErr)
			}
		}
		return domain.Alias{}, mappedCreateErr
	}

	address, addressErr := normalizeAutoAliasAddress(created.HME)
	if addressErr != nil {
		addressErr = markRemoteSideEffectPossible(addressErr)
		if mappedCreateErr != nil {
			return domain.Alias{}, errors.Join(mappedCreateErr, addressErr)
		}
		return domain.Alias{}, addressErr
	}
	if err := r.s.checkpointCreationIntent(ctx, intent, address, created.AnonymousID, true); err != nil {
		return domain.Alias{}, markPendingConfirmation(wrapPersistenceError(err))
	}
	label := strings.TrimSpace(created.Label)
	if label == "" {
		label = strings.TrimSpace(address)
		if at := strings.LastIndexByte(label, '@'); at >= 0 {
			label = label[:at]
		}
	}
	sessionForConfirmation := updated
	if !hasAppleSessionState(sessionForConfirmation) {
		sessionForConfirmation = r.listedSession
	}
	sessionRecord, sessionRecordErr := r.creationSessionRecord(ctx, sessionForConfirmation)
	if sessionRecordErr != nil {
		sessionRecord = r.record
	}
	r.reportProgress(ctx, domain.AliasCreationPhaseSavingCandidate, autoCreateSavingCandidatePercent, 0)
	persistContext, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	creationChannel := "icloud_web"
	if created.Origin == "APPLE_ACCOUNT" {
		creationChannel = "apple_account"
	}
	provisional, persistErr := r.publishAlias(persistContext, sessionRecord, domain.Alias{
		CreationChannel:  creationChannel,
		CreationRemoteID: created.AnonymousID,
		AccountID:        r.accountID,
		AccountEmail:     r.account.Email,
		Address:          address,
		Label:            label,
		APIKeyHash:       hash,
		APIKeyPrefix:     prefix,
		Enabled:          false,
		LastSyncStatus:   domain.SyncStatusPending,
		LastSyncError:    domain.AppleAliasConfirmationPending,
	}, apiKeyCiphertext)
	cancelPersist()
	if persistErr != nil {
		persistErr = markRemoteSideEffectPossible(wrapPersistenceError(persistErr))
		if sessionRecordErr != nil {
			persistErr = errors.Join(persistErr, wrapPersistenceError(sessionRecordErr))
		}
		if mappedCreateErr != nil {
			return domain.Alias{}, errors.Join(persistErr, mappedCreateErr)
		}
		return domain.Alias{}, persistErr
	}
	r.pendingConfirmationTracked = true
	if sessionRecordErr != nil {
		sessionPersistenceErr := sessionRecordErr
		if Code(sessionPersistenceErr) == "" {
			sessionPersistenceErr = wrapPersistenceError(sessionPersistenceErr)
		}
		if mappedCreateErr != nil &&
			!errors.Is(mappedCreateErr, context.Canceled) &&
			!errors.Is(mappedCreateErr, context.DeadlineExceeded) {
			return domain.Alias{}, errors.Join(sessionPersistenceErr, mappedCreateErr)
		}
		return domain.Alias{}, sessionPersistenceErr
	}
	if provisional.Enabled {
		return provisional, nil
	}
	if recovery.missing || provisional.LastSyncError != domain.AppleAliasConfirmationPending {
		return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, nil)
	}
	if mappedCreateErr != nil && (errors.Is(mappedCreateErr, context.Canceled) ||
		errors.Is(mappedCreateErr, context.DeadlineExceeded)) {
		return domain.Alias{}, mappedCreateErr
	}
	if mappedCreateErr != nil && errors.Is(mappedCreateErr, ErrSessionExpired) {
		return domain.Alias{}, r.expireAutoSession(ctx, mappedCreateErr)
	}
	if mappedCreateErr == nil && created.Origin == "APPLE_ACCOUNT" && created.ForwardToEmail == "" {
		created, sessionForConfirmation, mappedCreateErr = r.confirmAccountDetail(ctx, created, sessionForConfirmation)
	}

	if mappedCreateErr == nil && strings.TrimSpace(created.ForwardToEmail) != "" {
		if !created.IsActive {
			r.reportProgress(ctx, domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, 1)
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				errors.New("Apple returned an inactive reserved alias"),
			)
		}
		if !sameEmail(created.ForwardToEmail, r.forwardTarget) {
			r.reportProgress(ctx, domain.AliasCreationPhaseConfirming, autoCreateConfirmingPercent, 1)
			return domain.Alias{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
		}
		confirmContext, cancelConfirm := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		saved, confirmErr := r.confirmPendingAlias(confirmContext, provisional, created, sessionForConfirmation, 1)
		cancelConfirm()
		return saved, confirmErr
	}

	return r.pollAliasConfirmation(ctx, provisional, address, sessionForConfirmation, mappedCreateErr)
}

func (r *aliasCreationRun) pollAliasConfirmation(
	ctx context.Context,
	provisional domain.Alias,
	address string,
	confirmationSession apple.Session,
	confirmationCause error,
) (domain.Alias, error) {
	for attemptIndex := 0; ; attemptIndex++ {
		attempt := attemptIndex + 1
		r.reportProgress(ctx, domain.AliasCreationPhaseReconciling, autoCreateReconcilingPercent, attempt)
		confirmed, returnedSession, listErr := r.listAliases(r.appleCtx, confirmationSession)
		var confirmationErr error
		requiresAccountAction := false
		if listErr != nil {
			confirmationErr = mapAppleError(listErr, false)
			if apple.IsRateLimited(listErr) {
				return domain.Alias{}, wrapError(CodeAliasConfirmationPending, ErrAliasConfirmationPending, confirmationErr)
			}
			if errors.Is(confirmationErr, ErrSessionExpired) {
				expiredErr := r.expireAutoSession(ctx, confirmationErr)
				if confirmationCause != nil {
					return domain.Alias{}, errors.Join(expiredErr, confirmationCause)
				}
				return domain.Alias{}, expiredErr
			}
			if errors.Is(confirmationErr, context.Canceled) ||
				errors.Is(confirmationErr, context.DeadlineExceeded) {
				return domain.Alias{}, confirmationErr
			}
			if errors.Is(confirmationErr, ErrAccountActionRequired) ||
				errors.Is(confirmationErr, ErrAccountMismatch) ||
				errors.Is(confirmationErr, ErrCredentialsInvalid) ||
				errors.Is(confirmationErr, ErrLoginRequired) {
				requiresAccountAction = true
			}
		}
		if hasAppleSessionState(returnedSession) {
			if err := r.checkpointReturnedSession(ctx, &returnedSession, confirmationSession.Region); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					return domain.Alias{}, errors.Join(
						wrapPersistenceError(err),
						confirmationErr,
						confirmationCause,
					)
				}
				return domain.Alias{}, err
			}
			confirmationSession = returnedSession
		}
		if requiresAccountAction {
			return domain.Alias{}, errors.Join(confirmationErr, confirmationCause)
		}

		if listErr == nil {
			if confirmedAlias, found := findAppleAlias(confirmed.Aliases, address); found {
				saved, confirmErr := r.confirmPendingAlias(ctx, provisional, confirmedAlias, confirmationSession, attempt)
				if confirmErr != nil && confirmationCause != nil &&
					!errors.Is(confirmErr, context.Canceled) &&
					!errors.Is(confirmErr, context.DeadlineExceeded) {
					return domain.Alias{}, errors.Join(confirmErr, confirmationCause)
				}
				return saved, confirmErr
			}
			confirmationErr = wrapError(CodeUpstreamError, ErrUpstream,
				errors.New("Apple list omitted the newly reserved alias"))
		}

		combinedErr := errors.Join(confirmationErr, confirmationCause)
		if !shouldRetryAutoCreateConfirmation(confirmationErr) ||
			attemptIndex >= len(r.s.autoCreateConfirmationDelays) {
			if errors.Is(confirmationCause, ErrCreationNotAllowed) || errors.Is(confirmationCause, apple.ErrCreationNotAllowed) {
				return domain.Alias{}, confirmationCause
			}
			return domain.Alias{}, wrapError(
				CodeAliasConfirmationPending,
				ErrAliasConfirmationPending,
				combinedErr,
			)
		}
		if err := waitForAutoCreateConfirmation(ctx, r.s.autoCreateConfirmationDelays[attemptIndex]); err != nil {
			return domain.Alias{}, err
		}
	}
}
