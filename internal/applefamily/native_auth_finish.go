package applefamily

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func shouldRetryNativeDelegateTermsViaWeb(err error) bool {
	if !errors.Is(err, applenative.ErrDelegateRejected) ||
		isUnsupportedDeviceDelegateError(err) ||
		applenative.IsNACRefreshFailedDelegateError(err) ||
		applenative.DelegatePartitionMismatchHint(err) {
		return false
	}
	code := applenative.DelegateDiagnosticCode(err)
	for _, suffix := range []string{
		"_NOT_ICLOUD_ACCOUNT",
		"_NOT_ACTIVATED",
		"_ACCOUNT_LOCKED",
		"_ACCOUNT_DISABLED",
		"_DEVICE_ACCOUNT_LIMIT",
		"_UNSUPPORTED_DEVICE",
	} {
		if strings.HasSuffix(code, suffix) {
			return false
		}
	}
	switch applenative.DelegateUpstreamReason(err) {
	case "not_icloud_account", "not_activated", "mail_not_activated", "account_locked", "server_blocking_signin", "wrong_partition", "device_account_limit", "unsupported_device":
		return false
	}
	_, nacReason, _ := applenative.DelegateNACDiagnostics(err)
	if applenative.IsOABSConfigNACReason(nacReason) {
		return false
	}
	if applenative.IsInvalidMacIdentityDelegateError(err) {
		return applenative.IsUnprovenInvalidMacIdentityDelegateError(err)
	}
	return true
}

func resolveNativeDelegateTermsRegion(err error, fallbackRegion string) string {
	if origin := applenative.DelegateAttemptedOrigin(err); origin != "" {
		if strings.HasSuffix(origin, ".icloud.com.cn") {
			return "cn"
		}
		return "global"
	}
	return fallbackRegion
}

func isFatalTermsBridgeError(err error) bool {
	if err == nil {
		return false
	}
	return stopDelegateActivation(err) ||
		matchesAccountRiskStateError(err) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		errors.Is(err, apple.ErrAuthentication) ||
		errors.Is(err, hmesync.ErrCredentialsInvalid) ||
		errors.Is(err, hmesync.ErrRateLimited) ||
		apple.IsRateLimited(err)
}

func sameNativeRootCheckpoint(a, b domain.NativeSessionSecrets) bool {
	return a.ADSID != "" &&
		a.ADSID == b.ADSID &&
		maps.Equal(a.GSTokens, b.GSTokens) &&
		slices.Equal(a.GSACookies, b.GSACookies)
}

func (c *nativeChallenge) operationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.lifetime, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

func post2FAFailureSummary(err error) string {
	switch {
	case errors.Is(err, applenative.ErrAccountRepairRequired):
		return "account_repair_required"
	case errors.Is(err, applenative.ErrAccountLocked):
		return "account_locked"
	case errors.Is(err, applenative.ErrSignInRestricted):
		return "signin_restricted"
	case errors.Is(err, applenative.ErrRateLimited):
		return "rate_limited"
	case errors.Is(err, applenative.ErrInvalidCredentials):
		return "invalid_credentials"
	case errors.Is(err, applenative.ErrNativeSessionExpired):
		return "session_expired"
	case errors.Is(err, applenative.ErrAppTokenMissing):
		return "app_token_missing"
	case errors.Is(err, applenative.ErrDelegateRejected):
		return "delegate_rejected"
	case errors.Is(err, applenative.ErrUpstreamService):
		return "upstream_error"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "unknown"
	}
}

func logPost2FAReloginFailure(ctx context.Context, accountID int64, summary string) {
	// Keep upstream diagnostics on the returned error only.
	logGSAAuthFailure(ctx, "apple_native_relogin_after_2fa", accountID, &applenative.GSAAuthError{
		Stage:   "gsa_relogin_after_2fa",
		Summary: summary,
	})
}

func canFallbackToDirectPET(state *applenative.GSALogin) bool {
	return state != nil &&
		strings.TrimSpace(state.ADSID) != "" &&
		strings.TrimSpace(state.PasswordEquivalentToken()) != "" &&
		!state.RepairDeferred()
}

// Token fetching and encrypted checkpoints consume the service map. Copy the
// direct PET before merging older tokens so a fresh login always wins.
func prepareNativeLoginTokens(state *applenative.GSALogin, previous map[string]string) {
	if state.Tokens == nil {
		state.Tokens = make(map[string]string)
	}
	if pet := state.PasswordEquivalentToken(); pet != "" {
		state.Tokens[applenative.TokenPET] = pet
	}
	for service, token := range previous {
		if state.Tokens[service] == "" {
			state.Tokens[service] = token
		}
	}
}

func post2FAReloginFatal(err error) bool {
	return errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, context.Canceled)
}

func hasVerifiedNativeRootCredentials(state *applenative.GSALogin, cookies []domain.NativeCookie) bool {
	if state == nil || strings.TrimSpace(state.ADSID) == "" {
		return false
	}
	return strings.TrimSpace(state.PasswordEquivalentToken()) != "" ||
		strings.TrimSpace(state.Tokens[applenative.TokenHeartbeat]) != "" ||
		len(cookies) > 0
}

func nativeRootSecrets(appleID string, state *applenative.GSALogin, cookies []domain.NativeCookie) domain.NativeSessionSecrets {
	return domain.NativeSessionSecrets{AppleID: appleID, ADSID: state.ADSID, GSACookies: slices.Clone(cookies), GSTokens: maps.Clone(state.Tokens)}
}

func (s *Service) checkpointVerifiedNativeRoot(ctx context.Context, ch *nativeChallenge, code string) error {
	if s == nil || s.cipher == nil || s.repo == nil || ch == nil || ch.state == nil || ch.client == nil || ch.lifetime == nil {
		return nil
	}
	appleID := accountAppleLoginID(ch.account)
	if !ch.sourceMissing && ch.source.Status == "authenticated" && strings.EqualFold(ch.source.AppleID, appleID) {
		return nil
	}
	cookies := ch.client.Cookies()
	if !hasVerifiedNativeRootCredentials(ch.state, cookies) {
		return nil
	}
	ciphertext, err := s.cipher.EncryptNativeRootCheckpoint(ch.account.ID, nativeRootSecrets(appleID, ch.state, cookies), appleID)
	if err != nil {
		return err
	}
	return s.publishNativeLoginSession(ctx, ch, domain.NativeSession{
		AccountID:         ch.account.ID,
		AccountEmail:      ch.account.Email,
		AppleID:           appleID,
		Status:            "delegate_failed",
		HasFamilyToken:    ch.state.Tokens[applenative.TokenFamily] != "",
		DelegateProfile:   "iosbuddy",
		LastErrorCode:     code,
		SessionCiphertext: ciphertext,
	})
}

func existingNativeICloudMailbox(account domain.Account, urls map[string]string) string {
	if strings.EqualFold(strings.TrimSpace(urls["mailAvailable"]), "false") {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(urls["nativeTermsUpdateNeeded"]), "true") ||
		strings.EqualFold(strings.TrimSpace(urls["nativeTermsNeeded"]), "true") ||
		strings.EqualFold(strings.TrimSpace(urls["nativeAccountActivated"]), "false") {
		return ""
	}
	for _, candidate := range []string{
		urls["nativeICloudAlias"],
		urls["mailPrimaryEmail"],
		account.Email,
	} {
		if isAppleICloudMailboxAddress(candidate) {
			return strings.ToLower(strings.TrimSpace(candidate))
		}
	}
	return ""
}

func isDeferrableNativeMailboxBootstrapError(err error) bool {
	if err == nil {
		return false
	}
	var appleErr *apple.Error
	hasAccountAction := errors.As(err, &appleErr) && appleErr != nil && appleErr.AccountAction != nil
	if hasAccountAction ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, applenative.ErrICloudTermsStillPending) ||
		errors.Is(err, ErrICloudTermsStillPending) ||
		errors.Is(err, apple.ErrTermsRequired) ||
		errors.Is(err, hmesync.ErrAccountActionRequired) ||
		errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, apple.ErrSignInRestricted) ||
		errors.Is(err, applenative.ErrRiskBlocked) ||
		errors.Is(err, applenative.ErrNativeSessionExpired) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		errors.Is(err, applenative.ErrAccountRepairRequired) ||
		errors.Is(err, applenative.ErrNativeTermsMismatch) ||
		applenative.IsNACRefreshFailedDelegateError(err) ||
		isHardwareQualificationUnsupportedError(err) ||
		(applenative.IsInvalidMacIdentityDelegateError(err) && !applenative.IsUnprovenInvalidMacIdentityDelegateError(err)) ||
		isFatalSetupAccountIdentityError(err) ||
		errors.Is(err, store.ErrNativeAccountChanged) ||
		errors.Is(err, ErrAccountUnavailable) {
		return false
	}
	if isSetupRateLimitedError(err) ||
		errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, apple.ErrRateLimited) ||
		errors.Is(err, applenative.ErrICloudMailUnavailable) ||
		errors.Is(err, applenative.ErrICloudMailUnconfirmed) ||
		errors.Is(err, applenative.ErrICloudMailFailedBeforeWrite) ||
		errors.Is(err, applenative.ErrICloudMailContradictoryResponse) ||
		errors.Is(err, applenative.ErrUpstreamService) ||
		errors.Is(err, apple.ErrService) ||
		errors.Is(err, apple.ErrMailActivationUnconfirmed) ||
		errors.Is(err, applenative.ErrNativeSetupBridgeRequired) ||
		errors.Is(err, ErrICloudMailBridgeRequired) {
		return true
	}
	if stopDelegateActivation(err) {
		return false
	}
	return false
}

func mailboxBootstrapRetryAfterSeconds(err error, now time.Time) int {
	if err == nil {
		return 0
	}
	var maxDelay time.Duration
	var nativeRetry *applenative.RetryError
	if errors.As(err, &nativeRetry) && nativeRetry != nil && nativeRetry.After > maxDelay {
		maxDelay = nativeRetry.After
	}
	if d := apple.RetryDelay(err); d > maxDelay {
		maxDelay = d
	}
	if d := hmesync.ConnectionRetryAfter(err, now); d > maxDelay {
		maxDelay = d
	}
	if maxDelay <= 0 {
		return 0
	}
	return int(math.Ceil(maxDelay.Seconds()))
}

func formatDeferrableMailboxBootstrapWarning(err error, now time.Time) string {
	retrySec := mailboxBootstrapRetryAfterSeconds(err, now)
	switch {
	case isSetupRateLimitedError(err) || errors.Is(err, applenative.ErrRateLimited) || errors.Is(err, apple.ErrRateLimited):
		if retrySec > 0 {
			return fmt.Sprintf("原生设备登录已完成，首个 @icloud.com 邮箱因 Apple 频率限制暂未自动开通（建议约 %d 秒后再试），请稍后在邮箱开通页一键完成", retrySec)
		}
		return "原生设备登录已完成，首个 @icloud.com 邮箱因 Apple 频率限制暂未自动开通，请稍后在邮箱开通页一键完成"
	case errors.Is(err, applenative.ErrNativeSetupBridgeRequired) || errors.Is(err, ErrICloudMailBridgeRequired):
		return "原生设备登录已完成，首个 @icloud.com 邮箱需补充网页桥接开通，请稍后在邮箱开通页一键完成"
	default:
		return "原生设备登录已完成，首个 @icloud.com 邮箱暂未自动开通，请稍后在邮箱开通页一键完成"
	}
}

func (s *Service) finishNativeLogin(ctx context.Context, ch *nativeChallenge) (NativeAuthResult, error) {
	ch.deferredRiskErr = nil
	if existingRegion, _ := ctx.Value(nativeRegionContextKey{}).(string); strings.TrimSpace(existingRegion) == "" && strings.TrimSpace(ch.region) != "" {
		ctx = context.WithValue(ctx, nativeRegionContextKey{}, strings.TrimSpace(ch.region))
	}
	riskRegion := s.resolveAccountNativeRegion(ctx, ch.account.ID)
	abortWithRisk := func(err error) (NativeAuthResult, error) {
		if err != nil {
			s.RecordAccountRiskOutcome(ctx, ch.account, riskRegion, err)
		}
		return NativeAuthResult{}, err
	}
	web2FAVerified := ch.state != nil && ch.state.Web2FAVerified()
	if web2FAVerified {
		ch.state.PET = ""
		delete(ch.state.Tokens, applenative.TokenPET)
	}
	prepareNativeLoginTokens(ch.state, nil)
	appSession := ch.state.AppTokenSession()
	defer appSession.Clear()
	var plainPassword []byte
	keepChallengePassword := false
	defer func() {
		clear(plainPassword)
		if !keepChallengePassword {
			ch.passwordBox = ""
		}
	}()
	var lastCheckpointed domain.NativeSessionSecrets
	checkpointed := false
	checkpointRoot := func(force bool) error {
		var curr domain.NativeSessionSecrets
		hasRoot := ch != nil && ch.state != nil && ch.client != nil && hasVerifiedNativeRootCredentials(ch.state, ch.client.Cookies())
		if hasRoot {
			curr = nativeRootSecrets(accountAppleLoginID(ch.account), ch.state, ch.client.Cookies())
		}
		if checkpointed && !force && (!hasRoot || sameNativeRootCheckpoint(lastCheckpointed, curr)) {
			return nil
		}
		if err := s.checkpointVerifiedNativeRoot(ctx, ch, "ROOT_CHECKPOINT_PENDING"); err != nil {
			return err
		}
		if hasRoot {
			lastCheckpointed = curr
			checkpointed = true
		}
		return nil
	}
	if err := checkpointRoot(false); err != nil {
		return NativeAuthResult{}, err
	}
	ran2SVTrust := false
	ranReloginAfter2FA := false
	trustWebSessionIfNeeded := func() (NativeAuthResult, bool, error) {
		if ch.webSessionTrusted || ch.state == nil || !ch.state.HasWebVerificationSession() {
			return NativeAuthResult{}, false, nil
		}
		ch.webSessionTrusted = true
		ran2SVTrust = true
		if trustErr := ch.client.TrustWebAuthSession(ctx, ch.state); trustErr != nil {
			if ctx.Err() != nil {
				return NativeAuthResult{}, true, ctx.Err()
			}
			logGSAAuthFailure(ctx, "apple_native_2sv_trust", ch.account.ID, trustErr)
			if errors.Is(trustErr, applenative.ErrRateLimited) || errors.Is(trustErr, applenative.ErrAccountLocked) || errors.Is(trustErr, applenative.ErrSignInRestricted) || errors.Is(trustErr, applenative.ErrRiskBlocked) {
				res, retErr := abortWithRisk(trustErr)
				return res, true, retErr
			}
		}
		return NativeAuthResult{}, false, nil
	}
	var err error
	forcePost2FARelogin := false
	if web2FAVerified {
		if ch.passwordBox == "" || s.cipher == nil {
			return abortWithRisk(applenative.ErrAppTokenMissing)
		}
		// Trust the web verification session BEFORE any token fetch or relogin can wipe state.idms.
		if res, abort, trustErr := trustWebSessionIfNeeded(); abort {
			return res, trustErr
		}
		forcePost2FARelogin = true
	} else {
		err = ch.client.FetchRequiredTokens(ctx, ch.state)
	}
	if (forcePost2FARelogin || errors.Is(err, applenative.ErrAppTokenMissing)) && ch.passwordBox != "" && s.cipher != nil {
		box := ch.passwordBox
		if !web2FAVerified {
			if res, abort, trustErr := trustWebSessionIfNeeded(); abort {
				return res, trustErr
			}
		}
		var decryptErr error
		plainPassword, decryptErr = s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), box)
		if decryptErr != nil {
			return NativeAuthResult{}, decryptErr
		}
		loginAfter2FA := func() (*applenative.GSALogin, error) {
			ranReloginAfter2FA = true
			return ch.client.LoginAfter2FAWithState(ctx, ch.state, accountAppleLoginID(ch.account), plainPassword)
		}
		state, loginErr := loginAfter2FA()
		if errors.Is(loginErr, applenative.ErrAccountRepairRequired) {
			if repairBridge := s.accountRepairBridge(); repairBridge != nil {
				if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, ch.account); paceErr != nil {
					return NativeAuthResult{}, paceErr
				}
				res, bridgeErr := repairBridge.BridgeStartAccountRepair(ctx, ch.adminID, ch.account.ID, string(plainPassword), false, ch.localCodeEligible, riskRegion, "")
				if bridgeErr != nil {
					slog.WarnContext(ctx, "apple_native_web_repair_start_failed",
						"account_id", ch.account.ID,
						"stage", "post_2fa",
						"terms_pending", res.Status == "web_authenticated_terms_pending",
						"summary", post2FAFailureSummary(bridgeErr))
					if res.Status == "web_authenticated_terms_pending" {
						keepChallengePassword = true
						ch.passwordBox = box
						ch.webRepairChallengeID = ""
						ch.webRepairTermsPending = true
						ch.webRepairPreGSA = false
					}
					return abortWithRisk(mapWebRepairBridgeError(bridgeErr))
				}
				if res.Status == "two_factor_required" && res.ChallengeID != "" {
					keepChallengePassword = true
					ch.passwordBox = box
					ch.webRepairChallengeID = res.ChallengeID
					ch.webRepairTermsPending = false
					ch.webRepairPreGSA = false
					s.applyWebVerificationToChallenge(ch, res.Verification, true)
					if _, ok := s.repo.(challengeRepository); ok {
						_ = s.UpdateChallengeVerification(ctx, ch.id, ch.adminID, ch.result())
					}
					return ch.result(), nil
				}
				state, loginErr = loginAfter2FA()
			}
		}
		if loginErr != nil {
			logPost2FAReloginFailure(ctx, ch.account.ID, post2FAFailureSummary(loginErr))
			if !web2FAVerified && !post2FAReloginFatal(loginErr) && canFallbackToDirectPET(ch.state) {
				err = nil
			} else {
				return abortWithRisk(loginErr)
			}
		} else if state.Continuation != "" || state.ADSID != ch.state.ADSID {
			summary := "continuation_still_required"
			adsidMatches := state.ADSID == ch.state.ADSID
			if !adsidMatches {
				summary = "adsid_mismatch"
			}
			au := state.Continuation
			state.Clear()
			logPost2FAReloginFailure(ctx, ch.account.ID, summary)
			if !web2FAVerified && adsidMatches && canFallbackToDirectPET(ch.state) {
				err = nil
			} else {
				return NativeAuthResult{}, &applenative.GSAAuthError{
					Stage:          "gsa_relogin_after_2fa",
					Endpoint:       "/grandslam/GsService2",
					AppleErrorCode: au,
					Summary:        summary,
					Err:            applenative.ErrAppTokenMissing,
				}
			}
		} else {
			if web2FAVerified {
				delete(ch.state.Tokens, applenative.TokenPET)
				ch.state.PET = ""
			}
			prepareNativeLoginTokens(state, ch.state.Tokens)
			ch.state.Clear()
			ch.state = state
			appSession.Clear()
			appSession = state.AppTokenSession()
			err = ch.client.FetchRequiredTokens(ctx, state)
			if errors.Is(err, applenative.ErrAppTokenMissing) && canFallbackToDirectPET(ch.state) {
				err = nil
			}
			if err == nil {
				if cpErr := checkpointRoot(true); cpErr != nil {
					return NativeAuthResult{}, cpErr
				}
			}
		}
	} else if !web2FAVerified && errors.Is(err, applenative.ErrAppTokenMissing) && canFallbackToDirectPET(ch.state) {
		err = nil
	}
	if err != nil {
		return abortWithRisk(err)
	}
	if err := checkpointRoot(false); err != nil {
		return NativeAuthResult{}, err
	}
	headers, err := ch.client.Headers(ctx)
	if err != nil {
		return NativeAuthResult{}, err
	}
	if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, ch.account); paceErr != nil {
		return NativeAuthResult{}, paceErr
	}
	state := ch.state
	account := ch.account
	appleID := accountAppleLoginID(account)
	if web2FAVerified || ran2SVTrust || ranReloginAfter2FA {
		slog.InfoContext(ctx, "apple_native_post_2fa_tokens_ready",
			"account_id", account.ID,
			"web_2fa_verified", web2FAVerified,
			"ran_2sv_trust", ran2SVTrust,
			"ran_relogin_after_2fa", ranReloginAfter2FA,
			"pet_len", len(state.PasswordEquivalentToken()),
			"hb_len", len(state.HeartbeatToken()),
			"has_icloud_token", state.Tokens[applenative.TokenICloud] != "",
			"has_family_token", state.Tokens[applenative.TokenFamily] != "")
	}
	delegate, err := s.loginNativeDelegates(ctx, account, state, ch.transport, headers, ch.client)
	var bootstrappedMailbox string
	var mailboxBootstrapWarning string
	nativeMailboxNeedsBridge := false
	didRunWebMailboxBootstrap := false
	hasValidDelegate := func() bool {
		return strings.TrimSpace(delegate.DSID) != "" && strings.TrimSpace(delegate.MMEAuthToken) != ""
	}
	deferNativeMailboxBootstrap := func(stage string, mailErr error) {
		retrySec := mailboxBootstrapRetryAfterSeconds(mailErr, s.now())
		slog.WarnContext(ctx, "apple_native_first_mailbox_bootstrap_deferred",
			"account_id", account.ID,
			"stage", stage,
			"error", mailErr.Error(),
			"deferred", true,
			"retry_after_seconds", retrySec)
		if isSetupRateLimitedError(mailErr) ||
			errors.Is(mailErr, applenative.ErrRateLimited) ||
			errors.Is(mailErr, apple.ErrRateLimited) ||
			applenative.AccountRiskEvidence(mailErr) != nil {
			ch.deferredRiskErr = mailErr
		}
		bootstrappedMailbox = ""
		mailboxBootstrapWarning = formatDeferrableMailboxBootstrapWarning(mailErr, s.now())
	}
	runNativeMailboxBootstrap := func(activeHeaders map[string]string) error {
		nativeMailboxNeedsBridge = false
		if existing := existingNativeICloudMailbox(account, delegate.ServiceDataURLs); existing != "" {
			bootstrappedMailbox = existing
			return nil
		}
		if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, ch.account); paceErr != nil {
			return paceErr
		}
		claimedMail, nativeMailErr := s.bootstrapFirstICloudMailboxNatively(ctx, account, state, ch.transport, activeHeaders, ch.client.Headers, &delegate)
		if nativeMailErr == nil {
			bootstrappedMailbox = claimedMail
			return nil
		}
		if errors.Is(nativeMailErr, applenative.ErrNativeSetupBridgeRequired) {
			nativeMailboxNeedsBridge = true
			return nil
		}
		if hasValidDelegate() && isDeferrableNativeMailboxBootstrapError(nativeMailErr) {
			deferNativeMailboxBootstrap("native_setup", nativeMailErr)
			return nil
		}
		slog.WarnContext(ctx, "apple_native_first_mailbox_native_failed",
			"account_id", account.ID, "error", nativeMailErr.Error())
		err = nativeMailErr
		return nil
	}
	runWebMailboxBootstrap := func(activeHeaders map[string]string) error {
		if didRunWebMailboxBootstrap {
			return nil
		}
		if s.icloudMailBridge() == nil {
			if nativeMailboxNeedsBridge && err == nil && hasValidDelegate() {
				nativeMailboxNeedsBridge = false
				deferNativeMailboxBootstrap("native_bridge_unavailable", applenative.ErrNativeSetupBridgeRequired)
			}
			return nil
		}
		didRunWebMailboxBootstrap = true
		if len(plainPassword) == 0 && ch.passwordBox != "" && s.cipher != nil {
			if dec, decErr := s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), ch.passwordBox); decErr == nil {
				plainPassword = dec
			}
		}
		if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, ch.account); paceErr != nil {
			return paceErr
		}
		bootDelegate, claimedMail, bootErr := s.bootstrapFirstICloudMailboxForNativeLogin(
			ctx, ch.adminID, account, state, ch.transport, activeHeaders, ch.client, plainPassword,
		)
		if bootErr == nil {
			delegate = bootDelegate
			bootstrappedMailbox = claimedMail
			nativeMailboxNeedsBridge = false
			mailboxBootstrapWarning = ""
			ch.deferredRiskErr = nil
			err = nil
		} else if hasValidDelegate() && err == nil && nativeMailboxNeedsBridge && isDeferrableNativeMailboxBootstrapError(bootErr) {
			nativeMailboxNeedsBridge = false
			deferNativeMailboxBootstrap("web_bridge", bootErr)
		} else if hasValidDelegate() && err == nil && nativeMailboxNeedsBridge {
			nativeMailboxNeedsBridge = false
			var appleOp, appleServiceCode string
			var appleStatus int
			var appleErr *apple.Error
			if errors.As(bootErr, &appleErr) && appleErr != nil {
				appleOp = appleErr.Op
				appleStatus = appleErr.StatusCode
				appleServiceCode = appleErr.ServiceCode
			}
			slog.WarnContext(ctx, "apple_native_first_mailbox_bootstrap_failed",
				"account_id", account.ID,
				"error", bootErr.Error(),
				"apple_op", appleOp,
				"apple_status", appleStatus,
				"apple_service_code", appleServiceCode)
			err = bootErr
		} else if stopDelegateActivation(bootErr) || isHardwareQualificationUnsupportedError(bootErr) ||
			(applenative.IsInvalidMacIdentityDelegateError(bootErr) && !applenative.IsUnprovenInvalidMacIdentityDelegateError(bootErr)) {
			err = bootErr
		} else {
			var appleOp, appleServiceCode string
			var appleStatus int
			var appleErr *apple.Error
			if errors.As(bootErr, &appleErr) && appleErr != nil {
				appleOp = appleErr.Op
				appleStatus = appleErr.StatusCode
				appleServiceCode = appleErr.ServiceCode
			}
			slog.WarnContext(ctx, "apple_native_first_mailbox_bootstrap_failed",
				"account_id", account.ID,
				"error", bootErr.Error(),
				"apple_op", appleOp,
				"apple_status", appleStatus,
				"apple_service_code", appleServiceCode)
		}
		return nil
	}
	if err == nil {
		if paceErr := runNativeMailboxBootstrap(headers); paceErr != nil {
			return NativeAuthResult{}, paceErr
		}
	}
	if (!isHardwareQualificationUnsupportedError(err) && isUnsupportedDeviceDelegateError(err)) || nativeMailboxNeedsBridge {
		if paceErr := runWebMailboxBootstrap(headers); paceErr != nil {
			return NativeAuthResult{}, paceErr
		}
	}
	if shouldRetryNativeDelegateTermsViaWeb(err) {
		if repairBridge := s.accountRepairBridge(); repairBridge != nil {
			if len(plainPassword) == 0 && ch.passwordBox != "" && s.cipher != nil {
				if dec, decErr := s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), ch.passwordBox); decErr == nil {
					plainPassword = dec
				}
			}
			if paceErr := s.WaitSensitiveOpPaceForAccount(ctx, ch.account); paceErr != nil {
				return NativeAuthResult{}, paceErr
			}
			termsRegion := resolveNativeDelegateTermsRegion(err, riskRegion)
			if accepted, termsErr := repairBridge.BridgeAcceptTermsPre2FA(ctx, account.ID, string(plainPassword), termsRegion, ""); termsErr == nil && accepted {
				if freshHeaders, hErr := ch.client.Headers(ctx); hErr == nil {
					var retryErr error
					delegate, retryErr = s.loginNativeDelegates(ctx, account, state, ch.transport, freshHeaders, ch.client)
					if retryErr == nil {
						err = nil
						if paceErr := runNativeMailboxBootstrap(freshHeaders); paceErr != nil {
							return NativeAuthResult{}, paceErr
						}
					} else if stopDelegateActivation(retryErr) {
						err = retryErr
					} else {
						err = applenative.PreferDelegateError(err, retryErr)
					}
					if (!isHardwareQualificationUnsupportedError(err) && isUnsupportedDeviceDelegateError(err)) || nativeMailboxNeedsBridge {
						if paceErr := runWebMailboxBootstrap(freshHeaders); paceErr != nil {
							return NativeAuthResult{}, paceErr
						}
					}
				} else if stopDelegateActivation(hErr) {
					err = hErr
				}
			} else if isFatalTermsBridgeError(termsErr) {
				err = termsErr
			} else if termsErr != nil {
				slog.WarnContext(ctx, "apple_native_pre2fa_terms_bridge_failed",
					"account_id", account.ID,
					"stage", "delegate_rejected",
					"error_category", post2FAFailureSummary(termsErr))
			}
		}
	}
	if err != nil {
		if code := applenative.DelegateDiagnosticCode(err); code != "" {
			if saveErr := s.checkpointVerifiedNativeRoot(ctx, ch, code); saveErr != nil {
				s.RecordAccountRiskOutcome(ctx, ch.account, riskRegion, err)
				return NativeAuthResult{}, saveErr
			}
		}
		return abortWithRisk(err)
	}
	now := s.now()
	secrets := domain.NativeSessionSecrets{
		AppleID: appleID, ADSID: state.ADSID, DSID: delegate.DSID, MMEAuthToken: delegate.MMEAuthToken,
		CloudKitToken: delegate.CloudKitToken, GSTokens: maps.Clone(state.Tokens), GSACookies: ch.client.Cookies(),
		ServiceDataURLs: delegate.ServiceDataURLs,
		DelegateProfile: "iosbuddy", AuthenticatedAt: now, UpdatedAt: now,
	}
	if appSession.IdentityToken != "" {
		secrets.GSAAppSession = &appSession
	}
	inferredRegion := secrets.AuthoritativeRegion()
	ciphertext, err := s.cipher.EncryptNativeSession(account.ID, secrets, appleID)
	clear(secrets.GSTokens)
	if err != nil {
		return NativeAuthResult{}, err
	}
	if err := s.publishNativeLoginSession(ctx, ch, domain.NativeSession{
		AccountID: account.ID, AccountEmail: account.Email, AppleID: appleID, Status: "authenticated", HasMMEToken: true, HasFamilyToken: state.Tokens[applenative.TokenFamily] != "",
		DelegateProfile: "iosbuddy", SessionCiphertext: ciphertext, AuthenticatedAt: &now, LastValidatedAt: &now,
	}); err != nil {
		return NativeAuthResult{}, err
	}
	s.syncNativeAuthoritativeRegion(ctx, account.ID, inferredRegion)
	if bootstrappedMailbox != "" {
		s.promoteAccountNativeMailTransportBestEffort(ctx, account)
	}
	fusionPassword := plainPassword
	var decryptedFusionPassword []byte
	if len(fusionPassword) == 0 && ch.passwordBox != "" && s.cipher != nil {
		if dec, decErr := s.cipher.DecryptNativeChallengePassword(ch.passwordBinding(), ch.passwordBox); decErr == nil {
			decryptedFusionPassword = dec
			defer clear(decryptedFusionPassword)
			fusionPassword = decryptedFusionPassword
		}
	}
	s.fuseAutoLoginAfterNativeAuth(ctx, account, inferredRegion, fusionPassword, ch.onboarding)
	if !ch.onboarding {
		_, _ = s.promotePendingDeviceOnboardAutoLogin(ctx, account.ID)
	}
	status, err := s.GetAccountNativeStatus(ctx, account.ID)
	if err != nil {
		return NativeAuthResult{}, err
	}
	result := ch.result()
	result.Status, result.Session = "authenticated", &status
	result.ChallengeID, result.ExpiresAt = "", nil
	result.MailboxBootstrapWarning = mailboxBootstrapWarning
	result.VerifiedAutoLoginConfigRevision = s.verifiedEnabledAutoLoginConfigRevision(ctx, account, fusionPassword)
	return result, nil
}

func (s *Service) verifiedEnabledAutoLoginConfigRevision(ctx context.Context, account domain.Account, verifiedPassword []byte) int64 {
	if s == nil || s.cipher == nil || len(verifiedPassword) == 0 || !account.Enabled {
		return 0
	}
	repo, ok := s.repo.(storeCredentialsRepository)
	if !ok {
		return 0
	}
	cfg, err := repo.GetAccountAutoLoginConfig(ctx, account.ID)
	if err != nil || !cfg.Enabled || cfg.Revision < 1 || strings.TrimSpace(cfg.CredentialsCiphertext) == "" {
		return 0
	}
	saved, valid := s.decryptSavedPasswordForAccount(account, cfg.CredentialsCiphertext)
	defer clear(saved)
	if !valid || len(saved) == 0 || subtle.ConstantTimeCompare(verifiedPassword, saved) != 1 {
		return 0
	}
	return cfg.Revision
}

func (s *Service) fuseAutoLoginAfterNativeAuth(ctx context.Context, account domain.Account, inferredRegion string, rawPassword []byte, onboarding bool) {
	if onboarding || s.cipher == nil || strings.TrimSpace(string(rawPassword)) == "" {
		return
	}
	acc, err := s.repo.GetAccount(ctx, account.ID)
	if err != nil || domain.NormalizeMailboxType(acc.MailboxType) != domain.MailboxTypeICloud {
		return
	}
	repo, ok := s.repo.(deviceFirstRepository)
	if !ok {
		return
	}
	localStatus, err := s.GetLocalDeviceStatus(ctx, acc.ID)
	if err != nil {
		return
	}
	if !localStatus.LocalCodeEligible && localStatus.NativeSessionStatus == "authenticated" {
		if _, migErr := s.MigrateLegacyTrustedDevice(ctx, acc.ID); migErr == nil {
			if refreshed, refreshErr := s.GetLocalDeviceStatus(ctx, acc.ID); refreshErr == nil {
				localStatus = refreshed
			}
		}
	}
	if !localStatus.LocalCodeEligible || localStatus.NativeSessionStatus != "authenticated" {
		return
	}
	region := strings.TrimSpace(inferredRegion)
	if region != "cn" && region != "global" {
		region = strings.TrimSpace(s.resolveAccountNativeRegion(ctx, acc.ID))
	}
	if region != "cn" {
		region = "global"
	}
	notify := false
	_ = s.withAccountLock(ctx, acc.ID, func() error {
		existing, err := repo.GetAccountAutoLoginConfig(ctx, acc.ID)
		switch {
		case errors.Is(err, store.ErrNotFound) || errors.Is(err, sql.ErrNoRows):
			// 普通手动原生登录（onboarding == false）绝不静默新建自动登录配置、持久化密码或擅自开启自动登录。
			return nil
		case err != nil:
			return err
		}
		if domain.NormalizeAutoLoginCodeSource(existing.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal || existing.CredentialsCiphertext == "" {
			return nil
		}
		creds, decErr := s.cipher.DecryptAccountAutoLoginV2(acc.ID, accountAppleLoginID(acc), existing.CredentialsCiphertext)
		if decErr != nil {
			return nil
		}
		defer func() { creds = secure.AccountAutoLoginCredentials{} }()
		if creds.DeviceOnboardPending {
			creds.Password = string(rawPassword)
			creds.DeviceOnboardPending = false
			if creds.WebChannelPolicy == "" {
				creds.WebChannelPolicy = domain.AutoLoginWebChannelPolicyOnDemand
			}
			box, encErr := s.cipher.EncryptAccountAutoLoginV2(acc.ID, accountAppleLoginID(acc), creds)
			if encErr != nil {
				return encErr
			}
			if acc.Enabled {
				existing.Enabled = true
			}
			existing.Region = region
			existing.CredentialsCiphertext = box
			if saveErr := repo.UpdateAccountAutoLoginConfig(ctx, existing); saveErr != nil {
				return saveErr
			}
			notify = acc.Enabled
			return nil
		}
		// 仅在账号与自动登录均已显式启用时，才允许补充/刷新已启用自动登录配置中的缺失密码。
		if existing.Enabled && acc.Enabled && strings.TrimSpace(creds.Password) == "" {
			creds.Password = string(rawPassword)
			box, encErr := s.cipher.EncryptAccountAutoLoginV2(acc.ID, accountAppleLoginID(acc), creds)
			if encErr != nil {
				return encErr
			}
			existing.CredentialsCiphertext = box
			if saveErr := repo.UpdateAccountAutoLoginConfig(ctx, existing); saveErr != nil {
				return saveErr
			}
			notify = true
			return nil
		}
		return nil
	})
	if notify {
		s.notifyOnboardAutoLogin(acc.ID)
	}
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (s *Service) markChallengeSyncDeviceRegistration(accountID int64, challengeID string) {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if ch := s.challenges[accountID]; ch != nil && ch.id == challengeID {
		ch.syncDeviceRegistration = true
	}
}

func (s *Service) isChallengeSyncDeviceRegistration(accountID int64, challengeID string) bool {
	s.challengeMu.Lock()
	defer s.challengeMu.Unlock()
	if ch := s.challenges[accountID]; ch != nil && ch.id == challengeID {
		return ch.syncDeviceRegistration
	}
	return false
}

func (s *Service) trySyncDeviceCredentialsInPlace(ctx context.Context, accountID int64) (NativeAuthResult, bool) {
	sess, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil || sess.Status != "authenticated" {
		return NativeAuthResult{}, false
	}
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err != nil || !aps.Enabled || !aps.CertNotAfter.After(s.now()) {
		return NativeAuthResult{}, false
	}
	regRes, regErr := s.registerTrustedDeviceOnce(ctx, accountID, aps.DeviceName, false)
	if regErr != nil || !regRes.Registered || regRes.deviceListErr != nil {
		return NativeAuthResult{}, false
	}
	status, statusErr := s.GetAccountNativeStatus(ctx, accountID)
	if statusErr != nil || status.Status != "authenticated" || !status.HasDeviceToken {
		return NativeAuthResult{}, false
	}
	return NativeAuthResult{
		Status:                  "authenticated",
		Session:                 &status,
		DeviceCredentialsSynced: true,
		TrustedPhones:           []applenative.TrustedPhone{},
		TrustedDeviceNames:      []string{},
	}, true
}

func (s *Service) recordAccountLockedOnExpiredNativeSession(ctx context.Context, account domain.Account) {
	_ = s.withAccountLock(ctx, account.ID, func() error {
		cur, err := s.repo.GetNativeSession(ctx, account.ID)
		if err != nil || cur.Status == "authenticated" || cur.LastErrorCode == applenative.ErrAccountLocked.Error() {
			return nil
		}
		updated := cur
		updated.LastErrorCode = applenative.ErrAccountLocked.Error()
		return s.saveNativeSessionCAS(ctx, cur.SessionCiphertext, updated, proxyRevision(account))
	})
}

func (s *Service) syncExistingAPSDeviceAfterNativeLogin(ctx context.Context, accountID int64, result *NativeAuthResult) {
	if result == nil || result.Status != "authenticated" {
		return
	}
	aps, err := s.repo.GetAppleAPSDevice(ctx, accountID)
	if err != nil || !aps.Enabled || !aps.CertNotAfter.After(s.now()) {
		return
	}
	regRes, regErr := s.registerTrustedDeviceOnce(ctx, accountID, aps.DeviceName, false)
	if regErr != nil {
		slog.WarnContext(ctx, "native_login_post_sync_device", "account_id", accountID, "error", regErr.Error())
		result.DeviceSyncWarning = "原生管理凭据已补全，本机推送登记待稍后在受信任设备页重试同步"
	} else {
		result.DeviceCredentialsSynced = regRes.Registered
	}
	if status, statusErr := s.GetAccountNativeStatus(ctx, accountID); statusErr == nil {
		result.Session = &status
	}
}
