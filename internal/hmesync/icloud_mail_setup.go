package hmesync

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var (
	ErrSavedCredentialsRequired   = errors.New("SAVED_PASSWORD_UNAVAILABLE")
	ErrICloudMailSetupUnsupported = errors.New("ICLOUD_MAIL_SETUP_UNSUPPORTED")
)

type pre2FATermsSetupClient interface {
	AcceptPendingICloudTermsPre2FA(ctx context.Context, appleID, password string, preferredRegion apple.Region, locale string) (bool, error)
}

type inlinePre2FATermsClient interface {
	SupportsInlinePre2FATerms() bool
}

// ICloudMailSetupClient is an optional extension of AppleClient implemented by *apple.Client.
type ICloudMailSetupClient interface {
	GetICloudTerms(context.Context, apple.Session, string) (apple.Session, apple.ICloudTermsInfo, error)
	AcceptICloudTerms(context.Context, apple.Session, string) (apple.Session, error)
	GetEmailSuggestions(context.Context, apple.Session) (apple.Session, []apple.EmailSuggestion, error)
	CheckEmailAvailability(context.Context, apple.Session, string) (apple.Session, apple.EmailAvailabilityResult, error)
	ActivateICloudEmail(context.Context, apple.Session, string, string) (apple.Session, string, error)
}

// ICloudMailBridgeResult carries the Setup/MCCGateway onboarding state across
// hmesync and applefamily without leaking raw web cookies or tokens.
type ICloudMailBridgeResult struct {
	Status                 string
	AutoVerified           bool
	ChallengeID            string
	Verification           *WebVerificationInfo
	Region                 string
	TermsAccepted          bool
	TermsUpdateNeeded      bool
	HasICloudMail          bool
	MailExplicitlyDisabled bool
	ICloudEmail            string
	Suggestions            []apple.EmailSuggestion
	UpdatedAt              time.Time
	TermsUpdatedAt         time.Time
	MailUpdatedAt          time.Time
}

func (r ICloudMailBridgeResult) EffectiveTermsUpdatedAt() time.Time {
	if !r.TermsUpdatedAt.IsZero() {
		return r.TermsUpdatedAt.UTC()
	}
	if !r.UpdatedAt.IsZero() {
		return r.UpdatedAt.UTC()
	}
	return time.Time{}
}

func (r ICloudMailBridgeResult) EffectiveMailUpdatedAt() time.Time {
	if !r.MailUpdatedAt.IsZero() {
		return r.MailUpdatedAt.UTC()
	}
	if !r.UpdatedAt.IsZero() {
		return r.UpdatedAt.UTC()
	}
	return time.Time{}
}

func webSessionAuthoritativeAt(record domain.AppleWebSession, session apple.Session) time.Time {
	best := session.ValidatedAt
	if record.LastValidatedAt != nil && (best.IsZero() || record.LastValidatedAt.After(best)) {
		best = *record.LastValidatedAt
	}
	if best.IsZero() {
		best = record.UpdatedAt
	}
	if best.IsZero() {
		best = session.AuthenticatedAt
	}
	if best.IsZero() {
		return time.Time{}
	}
	return best.UTC()
}

func isICloudEmailAddress(email string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(email))
	return strings.HasSuffix(trimmed, "@icloud.com") ||
		strings.HasSuffix(trimmed, "@me.com") ||
		strings.HasSuffix(trimmed, "@mac.com")
}

func icloudEmailFromWebSession(session apple.Session) string {
	if alias := strings.ToLower(strings.TrimSpace(session.ICloudAppleIDAlias)); isICloudEmailAddress(alias) {
		return alias
	}
	if primary := strings.ToLower(strings.TrimSpace(session.PrimaryEmail)); isICloudEmailAddress(primary) {
		return primary
	}
	if appleID := strings.ToLower(strings.TrimSpace(session.AppleID)); isICloudEmailAddress(appleID) {
		return appleID
	}
	return ""
}

func bridgeResultFromWebSession(session apple.Session, suggestions []apple.EmailSuggestion) ICloudMailBridgeResult {
	candidateEmail := icloudEmailFromWebSession(session)
	hasMail := session.HasICloudMail && candidateEmail != ""
	icloudEmail := ""
	if hasMail {
		icloudEmail = candidateEmail
	}
	termsNeeded := session.TermsUpdateNeeded || session.ShowGCBDPrivacyNotice || session.ShowApplePrivacyNotice
	termsAccepted := !termsNeeded && strings.TrimSpace(session.DSID) != ""
	mailExplicitlyDisabled := !hasMail && (session.MailExplicitlyDisabled || (!termsNeeded && termsAccepted))
	status := "needs_activation"
	switch {
	case termsNeeded:
		status = "needs_terms"
	case hasMail:
		status = "ready"
	case termsAccepted:
		status = "needs_email_creation"
	}
	if suggestions == nil {
		suggestions = []apple.EmailSuggestion{}
	}
	return ICloudMailBridgeResult{
		Status:                 status,
		Region:                 publicRegion(string(session.Region)),
		TermsAccepted:          termsAccepted,
		TermsUpdateNeeded:      termsNeeded,
		HasICloudMail:          hasMail,
		MailExplicitlyDisabled: mailExplicitlyDisabled,
		ICloudEmail:            icloudEmail,
		Suggestions:            suggestions,
	}
}

func (s *Service) icloudMailSetupClient() (ICloudMailSetupClient, error) {
	client, ok := s.client.(ICloudMailSetupClient)
	if !ok || client == nil {
		return nil, ErrICloudMailSetupUnsupported
	}
	return client, nil
}

func isNonRecoverableErrorIgnoringNotFound(err error) bool {
	if err == nil {
		return false
	}
	switch Code(err) {
	case CodeAccountChanged, CodeAccountMismatch, CodeAccountDisabled:
		return true
	}
	return errors.Is(err, ErrAccountChanged) ||
		errors.Is(err, ErrAccountMismatch) ||
		errors.Is(err, ErrAccountDisabled) ||
		errors.Is(err, store.ErrNativeAccountChanged) ||
		errors.Is(err, store.ErrAccountDisabled) ||
		errors.Is(err, store.ErrICloudMailboxRequired) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

// HasAccountNotFoundOutsideLoginRequired reports whether err carries a real
// store.ErrNotFound (missing account row) rather than a missing web-session row
// wrapped inside a CodeLoginRequired codedError.
func HasAccountNotFoundOutsideLoginRequired(err error) bool {
	return hasAccountNotFoundOutsideLoginRequired(err)
}

func hasAccountNotFoundOutsideLoginRequired(err error) bool {
	if err == nil {
		return false
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		for _, sub := range multi.Unwrap() {
			if hasAccountNotFoundOutsideLoginRequired(sub) {
				return true
			}
		}
		return false
	}
	var coded *codedError
	if errors.As(err, &coded) && coded == err {
		if coded.code == CodeLoginRequired {
			// loadSession / loadTermsWebSession wraps missing account_web_sessions rows as
			// wrapError(CodeLoginRequired, ErrLoginRequired, store.ErrNotFound).
			return false
		}
		return hasAccountNotFoundOutsideLoginRequired(coded.cause)
	}
	if u := errors.Unwrap(err); u != nil {
		return hasAccountNotFoundOutsideLoginRequired(u)
	}
	return errors.Is(err, store.ErrNotFound)
}

func isNonRecoverableAccountOrContextError(err error) bool {
	if err == nil {
		return false
	}
	if isNonRecoverableErrorIgnoringNotFound(err) {
		return true
	}
	return hasAccountNotFoundOutsideLoginRequired(err)
}

func isPlainWebLoginOrSessionExpired(err error) bool {
	if err == nil || isNonRecoverableAccountOrContextError(err) {
		return false
	}
	return errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired)
}

// BridgeInspectICloudMailSetup reads or refreshes any existing iCloud Web
// session state for Setup/MCCGateway onboarding without forcing a new sign-in.
func (s *Service) BridgeInspectICloudMailSetup(ctx context.Context, accountID int64, refresh bool) (ICloudMailBridgeResult, bool, error) {
	if accountID < 1 {
		return ICloudMailBridgeResult{}, false, errors.New("account ID must be positive")
	}
	if !refresh {
		if _, acctErr := s.repo.GetAccount(ctx, accountID); acctErr != nil {
			return ICloudMailBridgeResult{}, false, acctErr
		}
		record, session, err := s.loadSession(ctx, accountID)
		if err != nil {
			if isPlainWebLoginOrSessionExpired(err) {
				return ICloudMailBridgeResult{}, false, nil
			}
			return ICloudMailBridgeResult{}, false, err
		}
		res := bridgeResultFromWebSession(session, nil)
		mailTS := webSessionAuthoritativeAt(record, session)
		termsTS := mailTS
		if !session.TermsValidatedAt.IsZero() && (termsTS.IsZero() || session.TermsValidatedAt.After(termsTS)) {
			termsTS = session.TermsValidatedAt.UTC()
		}
		res.UpdatedAt = mailTS
		res.MailUpdatedAt = mailTS
		res.TermsUpdatedAt = termsTS
		return res, true, nil
	}

	var out ICloudMailBridgeResult
	err := s.withForwardingWebSession(ctx, accountID, func(appleCtx context.Context, session *apple.Session) error {
		validated, valErr := s.client.Validate(appleCtx, *session)
		if hasAppleSessionState(validated) {
			*session = validated
		}
		if valErr != nil {
			return mapAppleError(valErr, false)
		}
		confirmedAt := s.now().UTC()
		session.ValidatedAt = confirmedAt
		session.TermsValidatedAt = time.Time{}
		mailConfirmedAt := confirmedAt
		termsConfirmedAt := confirmedAt

		var suggestions []apple.EmailSuggestion
		if !session.TermsUpdateNeeded && (!session.HasICloudMail || icloudEmailFromWebSession(*session) == "") {
			if setupClient, ok := s.client.(ICloudMailSetupClient); ok && setupClient != nil {
				updated, list, sugErr := setupClient.GetEmailSuggestions(appleCtx, *session)
				if hasAppleSessionState(updated) {
					*session = updated
					session.ValidatedAt = mailConfirmedAt
					session.TermsValidatedAt = time.Time{}
				}
				if sugErr == nil {
					suggestions = list
				} else if errors.Is(sugErr, apple.ErrTermsRequired) {
					session.TermsUpdateNeeded = true
					termsConfirmedAt = s.now().UTC()
					session.TermsValidatedAt = termsConfirmedAt
				} else if errors.Is(sugErr, apple.ErrRateLimited) || apple.IsRateLimited(sugErr) {
					return mapAppleError(sugErr, false)
				}
			}
		}
		out = bridgeResultFromWebSession(*session, suggestions)
		out.MailUpdatedAt = mailConfirmedAt
		out.TermsUpdatedAt = termsConfirmedAt
		out.UpdatedAt = mailConfirmedAt
		return nil
	})
	if err != nil {
		if isPlainWebLoginOrSessionExpired(err) {
			return ICloudMailBridgeResult{}, false, nil
		}
		return ICloudMailBridgeResult{}, false, err
	}
	return out, true, nil
}

func (s *Service) loadTermsWebSession(ctx context.Context, accountID int64) (domain.AppleWebSession, apple.Session, error) {
	record, err := s.repo.GetAppleWebSession(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return domain.AppleWebSession{}, apple.Session{}, wrapError(CodeLoginRequired, ErrLoginRequired, err)
	}
	if err != nil {
		return domain.AppleWebSession{}, apple.Session{}, err
	}
	session, decErr := s.decryptSessionForChannel(ctx, record, LocalCodePurposeICloudWeb)
	if !record.Authenticated {
		if decErr != nil || strings.TrimSpace(session.SessionToken) == "" {
			return record, apple.Session{}, wrapError(CodeLoginRequired, ErrLoginRequired, nil)
		}
		return record, session, nil
	}
	if decErr != nil {
		return record, apple.Session{}, wrapError(CodeSessionExpired, ErrSessionExpired, decErr)
	}
	managed, managedErr := s.readAccountManagementSession(ctx, accountID)
	if managedErr != nil && !errors.Is(managedErr, store.ErrNotFound) && Code(managedErr) != CodeAccountSessionExpired {
		return record, apple.Session{}, managedErr
	}
	if managedErr == nil && sameEmail(managed.AppleID, session.AppleID) {
		session.Account = managed
	}
	return record, session, nil
}

func webSessionRequiresTermsAcceptance(authenticated bool, session apple.Session) bool {
	return !authenticated ||
		strings.TrimSpace(session.DSID) == "" ||
		session.TermsUpdateNeeded ||
		session.RepairNeeded ||
		session.ShowGCBDPrivacyNotice ||
		session.ShowApplePrivacyNotice
}

func (s *Service) withTermsWebSession(ctx context.Context, id int64, fn func(context.Context, domain.AppleWebSession, *apple.Session) (bool, error)) error {
	return s.withForwardingOperation(ctx, id, func(ctx, appleCtx context.Context, account domain.Account) error {
		generation := s.automaticAuthGeneration(id)
		record, session, err := s.loadTermsWebSession(ctx, id)
		if err != nil {
			return err
		}
		original := session
		pendingUnauth := !record.Authenticated && strings.TrimSpace(original.SessionToken) != ""
		var (
			operationErr error
			shouldSave   bool
		)
		if !pendingUnauth && strings.TrimSpace(original.DSID) == "" {
			operationErr = wrapError(CodeSessionExpired, ErrSessionExpired, nil)
		} else {
			shouldSave, operationErr = fn(appleCtx, record, &session)
		}
		expired := (!pendingUnauth && strings.TrimSpace(original.DSID) == "") || explicitWebFailure(operationErr, apple.ErrInvalidSession)
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		persistErr := s.locker.WithAccountLock(persistCtx, id, func() error {
			if s.automaticAuthGeneration(id) != generation {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			if err := s.forwardingAccountUnchanged(persistCtx, account); err != nil {
				return err
			}
			current, err := s.repo.GetAppleWebSession(persistCtx, id)
			if err != nil {
				return wrapError(CodeAccountChanged, ErrAccountChanged, err)
			}
			if !sameAppleSessionCheckpoint(current, record) {
				return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
			}
			if expired {
				return s.expireWebSessionPreservingTrust(persistCtx, id)
			}
			if (pendingUnauth && operationErr != nil) || !shouldSave {
				return nil
			}
			if !sameEmail(session.AppleID, original.AppleID) {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			if !pendingUnauth {
				if err := validateSessionDSID(original.DSID, session); err != nil {
					return err
				}
			}
			normalizeSession(&session, record.AppleID, original.Region, s.now())
			if pendingUnauth && session.AuthenticatedAt.IsZero() {
				session.AuthenticatedAt = s.now().UTC()
			}
			_, err = s.saveSession(persistCtx, id, session)
			return err
		})
		return errors.Join(operationErr, persistErr)
	})
}

func (s *Service) runWebTermsFlow(ctx context.Context, accountID int64, locale string, withSuggestions bool) (ICloudMailBridgeResult, error) {
	setupClient, err := s.icloudMailSetupClient()
	if err != nil {
		return ICloudMailBridgeResult{}, err
	}
	var out ICloudMailBridgeResult
	err = s.withTermsWebSession(ctx, accountID, func(appleCtx context.Context, record domain.AppleWebSession, session *apple.Session) (bool, error) {
		// Leave blank locale empty so internal/apple derives it from the session's CountryCode/Region.
		resolvedLocale := strings.TrimSpace(locale)
		mailConfirmedAt := webSessionAuthoritativeAt(record, *session)
		termsConfirmedAt := mailConfirmedAt
		if !session.TermsValidatedAt.IsZero() && (termsConfirmedAt.IsZero() || session.TermsValidatedAt.After(termsConfirmedAt)) {
			termsConfirmedAt = session.TermsValidatedAt.UTC()
		}
		skippedTerms := false
		persist := false
		mustAccept := webSessionRequiresTermsAcceptance(record.Authenticated, *session)
		needsMailLoginCookie := withSuggestions &&
			(!session.HasICloudMail || icloudEmailFromWebSession(*session) == "") &&
			!apple.HasWebMailLoginCookie(session.Cookies)
		if mustAccept || needsMailLoginCookie {
			accepted, acceptErr := setupClient.AcceptICloudTerms(appleCtx, *session, resolvedLocale)
			if acceptErr != nil {
				if mustAccept {
					if hasAppleSessionState(accepted) {
						*session = accepted
					}
					return true, mapAppleError(acceptErr, false)
				}
				skippedTerms = true
			} else {
				persist = true
				if hasAppleSessionState(accepted) {
					if strings.TrimSpace(accepted.DSID) == "" && strings.TrimSpace(session.DSID) != "" {
						accepted.DSID = session.DSID
					}
					*session = accepted
				}
				confirmedAt := s.now().UTC()
				session.ValidatedAt = confirmedAt
				session.TermsValidatedAt = time.Time{}
				mailConfirmedAt = confirmedAt
				termsConfirmedAt = confirmedAt
			}
		} else {
			skippedTerms = true
		}

		var suggestions []apple.EmailSuggestion
		if withSuggestions && (!session.HasICloudMail || icloudEmailFromWebSession(*session) == "") {
			persist = true
			applySuggestionsSession := func(before, updated apple.Session, sugErr error) {
				if hasAppleSessionState(updated) {
					*session = updated
					if !updated.ValidatedAt.IsZero() && !updated.ValidatedAt.Equal(before.ValidatedAt) {
						mailConfirmedAt = updated.ValidatedAt.UTC()
					}
				}
				if !mailConfirmedAt.IsZero() {
					session.ValidatedAt = mailConfirmedAt
				}
				if sugErr == nil {
					termsConfirmedAt = s.now().UTC()
					if termsConfirmedAt.After(mailConfirmedAt) {
						session.TermsValidatedAt = termsConfirmedAt
					} else {
						session.TermsValidatedAt = time.Time{}
					}
				} else if errors.Is(sugErr, apple.ErrTermsRequired) {
					termsConfirmedAt = s.now().UTC()
					session.TermsUpdateNeeded = true
					session.TermsValidatedAt = termsConfirmedAt
				}
			}

			beforeSug := *session
			updated, list, sugErr := setupClient.GetEmailSuggestions(appleCtx, beforeSug)
			applySuggestionsSession(beforeSug, updated, sugErr)
			if errors.Is(sugErr, apple.ErrTermsRequired) && skippedTerms {
				accepted, acceptErr := setupClient.AcceptICloudTerms(appleCtx, *session, resolvedLocale)
				if hasAppleSessionState(accepted) {
					*session = accepted
				}
				if acceptErr != nil {
					session.TermsUpdateNeeded = true
					if !mailConfirmedAt.IsZero() {
						session.ValidatedAt = mailConfirmedAt
					}
					session.TermsValidatedAt = termsConfirmedAt
					return true, mapAppleError(acceptErr, false)
				}
				confirmedAt := s.now().UTC()
				session.ValidatedAt = confirmedAt
				session.TermsValidatedAt = time.Time{}
				mailConfirmedAt = confirmedAt
				termsConfirmedAt = confirmedAt
				if !session.HasICloudMail || icloudEmailFromWebSession(*session) == "" {
					beforeRetry := *session
					updated, list, sugErr = setupClient.GetEmailSuggestions(appleCtx, beforeRetry)
					applySuggestionsSession(beforeRetry, updated, sugErr)
				} else {
					sugErr = nil
					list = nil
				}
			}
			if sugErr != nil {
				return true, mapAppleError(sugErr, false)
			}
			suggestions = list
		}
		out = bridgeResultFromWebSession(*session, suggestions)
		out.MailUpdatedAt = mailConfirmedAt
		out.TermsUpdatedAt = termsConfirmedAt
		out.UpdatedAt = mailConfirmedAt
		if out.TermsUpdateNeeded || !out.TermsAccepted {
			return persist, mapAppleError(apple.ErrTermsRequired, false)
		}
		return persist, nil
	})
	return out, err
}

func (s *Service) runWebTermsAndSuggestions(ctx context.Context, accountID int64, locale string) (ICloudMailBridgeResult, error) {
	return s.runWebTermsFlow(ctx, accountID, locale, true)
}

func (s *Service) runWebTermsOnly(ctx context.Context, accountID int64, locale string) (ICloudMailBridgeResult, error) {
	return s.runWebTermsFlow(ctx, accountID, locale, false)
}

// BridgeAcceptTermsPre2FA accepts pending iCloud/GCBD terms using the pre-2FA
// Setup session token returned on 409 terms responses when supported by client.
func (s *Service) BridgeAcceptTermsPre2FA(ctx context.Context, accountID int64, password, preferredRegion, locale string) (bool, error) {
	preClient, ok := s.client.(pre2FATermsSetupClient)
	if !ok || preClient == nil {
		return false, ErrICloudMailSetupUnsupported
	}
	_, resolvedPassword, appleRegion, err := s.resolveBridgeCredentialsAndRegion(ctx, accountID, password, true, preferredRegion)
	password = ""
	defer func() { resolvedPassword = "" }()
	if err != nil {
		return false, err
	}
	if resolvedPassword == "" {
		return false, ErrSavedCredentialsRequired
	}
	var accepted bool
	// Pre-2FA terms acceptance does not read or mutate saved web sessions; avoid
	// taking acquireOperation so native recovery called under an HME operation
	// cannot self-reenter or AB-BA deadlock with WithCodePermit.
	err = s.withRuntimeAccountProxy(ctx, accountID, func(_ context.Context, appleCtx context.Context, acc domain.Account) error {
		ok, callErr := preClient.AcceptPendingICloudTermsPre2FA(
			appleCtx,
			acc.LoginID(),
			resolvedPassword,
			appleRegion,
			strings.TrimSpace(locale),
		)
		resolvedPassword = ""
		if callErr != nil {
			return mapAppleError(callErr, false)
		}
		accepted = ok
		return nil
	})
	return accepted, err
}

func (s *Service) resolveBridgeCredentialsAndRegion(ctx context.Context, accountID int64, suppliedPassword string, useSaved bool, preferredRegion string) (domain.Account, string, apple.Region, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return domain.Account{}, "", "", err
	}
	regionStr := domain.NormalizeAuthoritativeRegion(preferredRegion)
	password := suppliedPassword

	if repo, ok := s.repo.(automaticLoginRepository); ok {
		cfg, cfgErr := repo.GetAccountAutoLoginConfig(ctx, accountID)
		if cfgErr != nil && !errors.Is(cfgErr, store.ErrNotFound) {
			return domain.Account{}, "", "", cfgErr
		}
		if cfgErr == nil {
			if regionStr == "" {
				regionStr = domain.NormalizeAuthoritativeRegion(cfg.Region)
			}
			if password == "" && useSaved && strings.TrimSpace(cfg.CredentialsCiphertext) != "" && s.hasAutomaticLoginCipher() {
				creds, decErr := s.decryptAccountAutoLogin(account, cfg.CredentialsCiphertext)
				if decErr == nil && creds.Password != "" {
					password = creds.Password
				}
			}
		}
	}

	var appleRegion apple.Region = apple.RegionGlobal
	if strings.EqualFold(regionStr, RegionChina) {
		appleRegion = apple.RegionChina
	}
	return account, password, appleRegion, nil
}

// BridgeAcceptICloudTermsAndSuggestions accepts pending iCloud terms/privacy
// notices and loads @icloud.com email suggestions via Setup/MCCGateway, reusing
// an active web session when available or authenticating automatically with
// saved credentials and local trusted-device 2FA.
func (s *Service) BridgeAcceptICloudTermsAndSuggestions(
	ctx context.Context,
	ownerAdminID, accountID int64,
	password string,
	useSavedCredentials, useLocalDeviceCode bool,
	preferredRegion, locale string,
) (ICloudMailBridgeResult, error) {
	defer s.beginForegroundAuth()()
	if _, err := s.icloudMailSetupClient(); err != nil {
		return ICloudMailBridgeResult{}, err
	}
	// Fast path: reuse an already-authenticated web session when valid.
	if password == "" {
		res, reuseErr := s.runWebTermsAndSuggestions(ctx, accountID, locale)
		if reuseErr == nil {
			return res, nil
		}
		if !isPlainWebLoginOrSessionExpired(reuseErr) {
			return ICloudMailBridgeResult{}, reuseErr
		}
	} else {
		// Explicit password retry after a stale/forbidden cached session must keep
		// any 2FA TrustToken while dropping stale WebAuth/PCS cookies.
		s.expireSession(ctx, accountID)
	}

	account, resolvedPassword, appleRegion, err := s.resolveBridgeCredentialsAndRegion(ctx, accountID, password, useSavedCredentials, preferredRegion)
	password = ""
	if err != nil {
		return ICloudMailBridgeResult{}, err
	}
	if resolvedPassword == "" {
		return ICloudMailBridgeResult{}, ErrSavedCredentialsRequired
	}
	attemptedPre2FA := false
	authCtx := ctx
	if inlineClient, ok := s.client.(inlinePre2FATermsClient); ok && inlineClient.SupportsInlinePre2FATerms() {
		authCtx = apple.WithInlinePre2FATerms(ctx, locale)
	} else if _, ok := s.client.(pre2FATermsSetupClient); ok {
		attemptedPre2FA = true
		_, _ = s.BridgeAcceptTermsPre2FA(ctx, accountID, resolvedPassword, preferredRegion, locale)
	}

	auth, authErr := s.startAuthAfterPre2FA(authCtx, attemptedPre2FA, ownerAdminID, accountID, account.LoginID(), resolvedPassword, appleRegion, useLocalDeviceCode)
	resolvedPassword = ""
	if authErr != nil {
		if !errors.Is(authErr, apple.ErrTermsRequired) {
			return ICloudMailBridgeResult{}, authErr
		}
		if _, ok := s.pendingTermsSessionRegion(ctx, accountID, string(appleRegion)); !ok {
			return ICloudMailBridgeResult{}, authErr
		}
	} else if auth.Status == StatusVerificationRequired {
		return bridgeTwoFactorResult(auth), nil
	}

	res, err := s.runWebTermsAndSuggestions(ctx, accountID, locale)
	if err != nil {
		return ICloudMailBridgeResult{}, err
	}
	res.AutoVerified = useLocalDeviceCode
	return res, nil
}

func bridgeTwoFactorResult(auth AuthResult) ICloudMailBridgeResult {
	return ICloudMailBridgeResult{
		Status:       "two_factor_required",
		ChallengeID:  auth.ChallengeID,
		Verification: auth.Verification,
		Region:       publicRegion(auth.Session.Region),
	}
}

func (s *Service) pendingTermsSessionRegion(ctx context.Context, accountID int64, fallback string) (string, bool) {
	_, sess, err := s.loadTermsWebSession(ctx, accountID)
	if err != nil || strings.TrimSpace(sess.SessionToken) == "" {
		return "", false
	}
	if reg := strings.TrimSpace(string(sess.Region)); reg != "" {
		return reg, true
	}
	return strings.TrimSpace(fallback), true
}

const maxPostPre2FASRPRetryWait = 30 * time.Second

func isTransientPostPre2FAIDMSA503(err error) (time.Duration, bool) {
	if err == nil || errors.Is(err, apple.ErrAccountLocked) || errors.Is(err, apple.ErrSignInRestricted) {
		return 0, false
	}
	var appleErr *apple.Error
	if !errors.As(err, &appleErr) || appleErr == nil {
		return 0, false
	}
	switch appleErr.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0, false
	}
	if errors.Is(appleErr.Kind, apple.ErrAccountLocked) || errors.Is(appleErr.Kind, apple.ErrSignInRestricted) {
		return 0, false
	}
	if appleErr.RetryAfter > maxPostPre2FASRPRetryWait {
		return 0, false
	}
	switch appleErr.Op {
	case "initialize sign in", "federate Apple ID", "initialize SRP", "complete SRP sign in":
		return appleErr.RetryAfter, true
	default:
		return 0, false
	}
}

type accountTransportEvictor interface {
	EvictAccountTransports(accountID int64)
}

func (s *Service) startAuthAfterPre2FA(
	ctx context.Context,
	_ bool,
	ownerAdminID, accountID int64,
	loginID, password string,
	region apple.Region,
	useLocalDeviceCode bool,
) (AuthResult, error) {
	backoffs := [...]time.Duration{4 * time.Second, 9 * time.Second, 16 * time.Second}
	var (
		auth    AuthResult
		authErr error
	)
	for attempt := 0; ; attempt++ {
		auth, authErr = s.StartAuthWithOptions(ctx, ownerAdminID, accountID, loginID, password, region, useLocalDeviceCode)
		if authErr == nil || ctx.Err() != nil || attempt >= len(backoffs) {
			return auth, authErr
		}
		retryAfter, retryable := isTransientPostPre2FAIDMSA503(authErr)
		if !retryable {
			return auth, authErr
		}
		if evictor, ok := s.client.(accountTransportEvictor); ok && evictor != nil {
			evictor.EvictAccountTransports(accountID)
		}
		wait := backoffs[attempt]
		if s.postPre2FASRPRetryWait > 0 {
			wait = s.postPre2FASRPRetryWait
		}
		if retryAfter > wait {
			wait = retryAfter
		}
		if waitErr := s.waitBackgroundSleep(ctx, wait); waitErr != nil {
			return auth, waitErr
		}
	}
}

func isAccountRepairPostAuthExchangeFailure(err error) bool {
	if err == nil {
		return false
	}
	var appleErr *apple.Error
	if !errors.As(err, &appleErr) || appleErr == nil {
		return false
	}
	if appleErr.Op != "exchange Apple session token" {
		return false
	}
	return errors.Is(err, apple.ErrService)
}

func isAccountRepairPostAuthSetupUnavailable(err error) bool {
	if err == nil ||
		isNonRecoverableAccountOrContextError(err) ||
		apple.IsRateLimited(err) ||
		errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, apple.ErrSignInRestricted) {
		return false
	}
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		parts := multi.Unwrap()
		matched := false
		for _, sub := range parts {
			if sub == nil {
				continue
			}
			if !isAccountRepairPostAuthSetupUnavailable(sub) {
				return false
			}
			matched = true
		}
		return matched
	}
	var appleErr *apple.Error
	if !errors.As(err, &appleErr) || appleErr == nil {
		return false
	}
	return appleErr.Op == "get iCloud terms" &&
		appleErr.StatusCode == http.StatusMisdirectedRequest &&
		errors.Is(appleErr.Kind, apple.ErrService)
}

func (s *Service) completeAccountRepairWebTerms(ctx context.Context, accountID int64, locale, region string, autoVerified, freshAuth bool) (ICloudMailBridgeResult, error) {
	_, setupErr := s.icloudMailSetupClient()
	if setupErr != nil {
		return ICloudMailBridgeResult{
			Status:        "web_authenticated_terms_pending",
			TermsAccepted: false,
			AutoVerified:  autoVerified,
			Region:        publicRegion(region),
			UpdatedAt:     s.now().UTC(),
		}, setupErr
	}
	res, termsErr := s.runWebTermsOnly(ctx, accountID, locale)
	if termsErr != nil {
		return ICloudMailBridgeResult{
			Status:        "web_authenticated_terms_pending",
			TermsAccepted: false,
			AutoVerified:  autoVerified,
			Region:        publicRegion(region),
			UpdatedAt:     s.now().UTC(),
		}, termsErr
	}
	res.AutoVerified = autoVerified
	if res.Region == "" {
		res.Region = publicRegion(region)
	}
	return res, nil
}

// BridgeStartAccountRepair initiates the web IDMSA/Setup account repair and
// iCloud terms acceptance flow for accounts gated behind protocol repair.
func (s *Service) BridgeStartAccountRepair(
	ctx context.Context,
	ownerAdminID, accountID int64,
	password string,
	useSavedCredentials, useLocalDeviceCode bool,
	preferredRegion, locale string,
) (ICloudMailBridgeResult, error) {
	defer s.beginForegroundAuth()()
	account, resolvedPassword, appleRegion, err := s.resolveBridgeCredentialsAndRegion(ctx, accountID, password, useSavedCredentials, preferredRegion)
	password = ""
	defer func() { resolvedPassword = "" }()
	if err != nil {
		return ICloudMailBridgeResult{}, err
	}
	if resolvedPassword == "" {
		return ICloudMailBridgeResult{}, ErrSavedCredentialsRequired
	}
	attemptedPre2FA := false
	authCtx := ctx
	if inlineClient, ok := s.client.(inlinePre2FATermsClient); ok && inlineClient.SupportsInlinePre2FATerms() {
		authCtx = apple.WithInlinePre2FATerms(ctx, locale)
	} else if _, ok := s.client.(pre2FATermsSetupClient); ok {
		attemptedPre2FA = true
		_, _ = s.BridgeAcceptTermsPre2FA(ctx, accountID, resolvedPassword, preferredRegion, locale)
	}
	auth, authErr := s.startAuthAfterPre2FA(authCtx, attemptedPre2FA, ownerAdminID, accountID, account.LoginID(), resolvedPassword, appleRegion, useLocalDeviceCode)
	resolvedPassword = ""
	if authErr != nil {
		if errors.Is(authErr, apple.ErrTermsRequired) {
			if reg, ok := s.pendingTermsSessionRegion(ctx, accountID, string(appleRegion)); ok {
				return s.completeAccountRepairWebTerms(ctx, accountID, locale, reg, useLocalDeviceCode, true)
			}
		}
		if isAccountRepairPostAuthExchangeFailure(authErr) {
			return ICloudMailBridgeResult{
				Status:        "web_authenticated_terms_pending",
				TermsAccepted: false,
				AutoVerified:  useLocalDeviceCode,
				Region:        publicRegion(string(appleRegion)),
				UpdatedAt:     s.now().UTC(),
			}, authErr
		}
		return ICloudMailBridgeResult{}, authErr
	}
	if auth.Status == StatusVerificationRequired {
		return bridgeTwoFactorResult(auth), nil
	}
	return s.completeAccountRepairWebTerms(ctx, accountID, locale, auth.Session.Region, useLocalDeviceCode, true)
}

// BridgeVerifyAccountRepair submits or requests a 2FA code for an active web
// account repair challenge and completes Setup terms acceptance when ready.
func (s *Service) BridgeVerifyAccountRepair(
	ctx context.Context,
	ownerAdminID, accountID int64,
	challengeID, action, code, method string,
	phoneID int64,
	locale string,
) (ICloudMailBridgeResult, error) {
	defer s.beginForegroundAuth()()
	if strings.EqualFold(strings.TrimSpace(action), "complete_terms") {
		return s.completeAccountRepairWebTerms(ctx, accountID, locale, "", false, false)
	}
	if strings.EqualFold(strings.TrimSpace(action), "request_code") {
		auth, err := s.RequestAuthCode(ctx, ownerAdminID, accountID, challengeID, method, phoneID)
		if err != nil {
			return ICloudMailBridgeResult{}, err
		}
		return bridgeTwoFactorResult(auth), nil
	}
	auth, err := s.VerifyAuthWithMethod(ctx, ownerAdminID, accountID, challengeID, code, method, phoneID)
	code = ""
	if err != nil {
		if errors.Is(err, apple.ErrTermsRequired) {
			if reg, ok := s.pendingTermsSessionRegion(ctx, accountID, ""); ok {
				return s.completeAccountRepairWebTerms(ctx, accountID, locale, reg, false, true)
			}
		}
		if isAccountRepairPostAuthExchangeFailure(err) {
			return ICloudMailBridgeResult{
				Status:        "web_authenticated_terms_pending",
				TermsAccepted: false,
				UpdatedAt:     s.now().UTC(),
			}, err
		}
		return ICloudMailBridgeResult{}, err
	}
	if auth.Status == StatusVerificationRequired {
		return bridgeTwoFactorResult(auth), nil
	}
	return s.completeAccountRepairWebTerms(ctx, accountID, locale, auth.Session.Region, false, true)
}

// BridgeVerifyICloudActivation either requests a 2FA code on an active
// Setup/MCCGateway challenge (action == "request_code") or submits the 6-digit
// verification code and immediately completes iCloud terms acceptance + email suggestions.
func (s *Service) BridgeVerifyICloudActivation(
	ctx context.Context,
	ownerAdminID, accountID int64,
	challengeID, action, code, method string,
	phoneID int64,
	locale string,
) (ICloudMailBridgeResult, error) {
	if _, err := s.icloudMailSetupClient(); err != nil {
		return ICloudMailBridgeResult{}, err
	}
	if strings.EqualFold(strings.TrimSpace(action), "request_code") {
		auth, err := s.RequestAuthCode(ctx, ownerAdminID, accountID, challengeID, method, phoneID)
		if err != nil {
			return ICloudMailBridgeResult{}, err
		}
		return bridgeTwoFactorResult(auth), nil
	}

	auth, err := s.VerifyAuthWithMethod(ctx, ownerAdminID, accountID, challengeID, code, method, phoneID)
	code = ""
	if err != nil {
		if !errors.Is(err, apple.ErrTermsRequired) {
			return ICloudMailBridgeResult{}, err
		}
		if _, ok := s.pendingTermsSessionRegion(ctx, accountID, ""); !ok {
			return ICloudMailBridgeResult{}, err
		}
	} else if auth.Status == StatusVerificationRequired {
		return bridgeTwoFactorResult(auth), nil
	}
	return s.runWebTermsAndSuggestions(ctx, accountID, locale)
}

// BridgeCheckICloudEmailAvailability queries MCCGateway emailAvailability using
// the account's persisted web session (or triggers automatic local-device login if configured).
func (s *Service) BridgeCheckICloudEmailAvailability(ctx context.Context, accountID int64, email string) (apple.EmailAvailabilityResult, error) {
	defer s.beginForegroundAuth()()
	setupClient, err := s.icloudMailSetupClient()
	if err != nil {
		return apple.EmailAvailabilityResult{}, err
	}
	var out apple.EmailAvailabilityResult
	run := func() error {
		return s.withForwardingWebSession(ctx, accountID, func(appleCtx context.Context, session *apple.Session) error {
			updated, res, checkErr := setupClient.CheckEmailAvailability(appleCtx, *session, email)
			if hasAppleSessionState(updated) {
				*session = updated
			}
			if checkErr != nil {
				return mapAppleError(checkErr, false)
			}
			out = res
			return nil
		})
	}
	err = run()
	if isPlainWebLoginOrSessionExpired(err) {
		if ensureErr := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentWebmail, domain.AutoLoginChannelICloudWeb); ensureErr == nil {
			err = run()
		} else if isNonRecoverableAccountOrContextError(ensureErr) {
			err = ensureErr
		}
	}
	return out, err
}

// BridgeActivateICloudEmail claims and activates the chosen @icloud.com email
// on MCCGateway, persists the updated web session, and returns the exact
// confirmation timestamp stamped onto the web session.
func (s *Service) BridgeActivateICloudEmail(ctx context.Context, accountID int64, email, patternID string) (string, string, time.Time, error) {
	defer s.beginForegroundAuth()()
	setupClient, err := s.icloudMailSetupClient()
	if err != nil {
		return "", "", time.Time{}, err
	}
	var (
		activated            string
		region               string
		validatedAt          time.Time
		postWriteUnconfirmed bool
		reachedActivateCall  bool
		failedBeforeWrite    bool
	)
	run := func() error {
		reachedActivateCall = false
		failedBeforeWrite = false
		callErr := s.withForwardingWebSession(ctx, accountID, func(appleCtx context.Context, session *apple.Session) error {
			reachedActivateCall = true
			updated, claimed, actErr := setupClient.ActivateICloudEmail(appleCtx, *session, email, patternID)
			if hasAppleSessionState(updated) {
				*session = updated
			}
			if actErr != nil {
				mapped := mapAppleError(actErr, false)
				if errors.Is(actErr, apple.ErrMailActivationUnconfirmed) {
					postWriteUnconfirmed = true
					return errors.Join(applenative.ErrICloudMailUnconfirmed, mapped)
				}
				if errors.Is(actErr, apple.ErrMailActivationFailedBeforeWrite) {
					failedBeforeWrite = true
					return errors.Join(applenative.ErrICloudMailFailedBeforeWrite, mapped)
				}
				return mapped
			}
			confirmedAt := s.now().UTC()
			session.ValidatedAt = confirmedAt
			if !session.TermsUpdateNeeded {
				session.TermsValidatedAt = time.Time{}
			}
			activated = claimed
			region = publicRegion(string(session.Region))
			validatedAt = confirmedAt
			return nil
		})
		if callErr != nil && (!reachedActivateCall || failedBeforeWrite) && !errors.Is(callErr, applenative.ErrICloudMailFailedBeforeWrite) {
			return errors.Join(applenative.ErrICloudMailFailedBeforeWrite, callErr)
		}
		return callErr
	}
	err = run()
	if !postWriteUnconfirmed && isPlainWebLoginOrSessionExpired(err) {
		if ensureErr := s.ensureHMEOperation(ctx, accountID, domain.HMEIntentWebmail, domain.AutoLoginChannelICloudWeb); ensureErr == nil {
			err = run()
		} else if isNonRecoverableAccountOrContextError(ensureErr) {
			if (!reachedActivateCall || failedBeforeWrite) && !errors.Is(ensureErr, applenative.ErrICloudMailFailedBeforeWrite) {
				err = errors.Join(applenative.ErrICloudMailFailedBeforeWrite, ensureErr)
			} else {
				err = ensureErr
			}
		}
	}
	return activated, region, validatedAt, err
}
