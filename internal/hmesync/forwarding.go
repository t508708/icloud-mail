package hmesync

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// ErrHMEFirstAliasRequired signals an empty HME directory on a forwarding update.
var ErrHMEFirstAliasRequired = errors.New("create the first Hide My Email alias before updating forwarding")

const (
	forwardingWebFallbackWaitTimeout = 45 * time.Second
	forwardingReadbackTimeout        = 20 * time.Second
)

func (s *Service) ensureForwardingWebChannel(ctx context.Context, id int64) error {
	waitCtx, cancel := context.WithTimeout(ctx, forwardingWebFallbackWaitTimeout)
	defer cancel()
	if row, session, err := s.loadSession(waitCtx, id); err == nil && HMEWebReady(row, session, s.now()) {
		return nil
	}
	return s.ensureHMEOperation(waitCtx, id, domain.HMEIntentManage, domain.AutoLoginChannelICloudWeb)
}

func (s *Service) nativeForwardingReady(ctx context.Context, id int64) (bool, error) {
	ready, err := s.nativeHMEDirectReady(ctx, id)
	if s.forwardingWebFallback(ctx, id, err) {
		return false, nil
	}
	return ready, err
}

type mailForwardGuardKey struct{}

// WithMailForwardGuard checks that a queued request is still current under
// the account operation lock, before writing or accepting an existing target.
func WithMailForwardGuard(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, mailForwardGuardKey{}, check)
}

// ReachableEmailClient is optional; ordinary AppleClient mocks need not implement it.
type ReachableEmailClient interface {
	BeginAccountReachableEmail(context.Context, apple.AccountSession, string, string) (apple.ReachableEmailPending, apple.AccountSession, error)
	VerifyAccountReachableEmail(context.Context, apple.AccountSession, apple.ReachableEmailPending, string) (apple.AccountSession, error)
}

// withRuntimeAccountProxy runs a stateless account-scoped upstream call bound to
// runtime eviction cancellation and the account's egress proxy without taking
// the per-account mutable web-session operation lock.
func (s *Service) withRuntimeAccountProxy(ctx context.Context, id int64, fn func(context.Context, context.Context, domain.Account) error) error {
	if id < 1 {
		return errors.New("account ID must be positive")
	}
	ctx, finish, err := s.beginRuntimeFlow(ctx, id)
	if err != nil {
		return err
	}
	defer finish()
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	account.Proxy = cloneAccountProxy(account.Proxy)
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return err
	}
	return fn(ctx, appleCtx, account)
}

// withForwardingOperation serializes remote operations without holding the
// repository lock across network calls. Publication compares the original login.
func (s *Service) withForwardingOperation(ctx context.Context, id int64, fn func(context.Context, context.Context, domain.Account) error) error {
	if id < 1 {
		return errors.New("account ID must be positive")
	}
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
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return err
	}
	return fn(ctx, appleCtx, account)
}

func (s *Service) forwardingAccountUnchanged(ctx context.Context, expected domain.Account) error {
	current, err := s.repo.GetAccount(ctx, expected.ID)
	if err != nil {
		return err
	}
	if !sameIdentity(identityOf(current), identityOf(expected)) || !sameAccountProxy(current.Proxy, expected.Proxy) {
		return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	return nil
}

func (s *Service) withForwardingWebSession(ctx context.Context, id int64, fn func(context.Context, *apple.Session) error) error {
	return s.withForwardingWebSnapshot(ctx, id, nil, "", fn)
}

// The mutation endpoint reports the same HTTP rejection as ErrInvalidSession
// while the directory reports ErrHMEAuthentication. Only Validate can establish
// that the underlying Web login has expired.
func (s *Service) forwardingWebResponse(ctx context.Context, session *apple.Session, returned apple.Session, err error) error {
	var upstream *apple.Error
	status421 := errors.As(err, &upstream) && upstream.StatusCode == http.StatusMisdirectedRequest
	if explicitWebFailure(err, apple.ErrInvalidSession) && errors.As(err, &upstream) &&
		(upstream.StatusCode == http.StatusUnauthorized || upstream.StatusCode == http.StatusForbidden || upstream.StatusCode == 450 || status421) {
		rejection := *upstream
		rejection.Kind = apple.ErrHMEAuthentication
		err = &rejection
	}
	if explicitWebFailure(err, apple.ErrHMEAuthentication) {
		validateSession := *session
		if status421 && strings.TrimSpace(session.SessionToken) != "" {
			// Strip stale WebAuth cookies so Apple /validate triggers one
			// trusted-token accountLogin exchange instead of keeping stale cookies.
			validateSession.Cookies = nil
		}
		validated, validateErr := s.client.Validate(ctx, validateSession)
		if validateErr != nil {
			var exchangeErr *apple.Error
			if errors.As(validateErr, &exchangeErr) &&
				exchangeErr.Op == "exchange Apple session token" &&
				exchangeErr.StatusCode == http.StatusMisdirectedRequest &&
				!apple.IsRateLimited(validateErr) && !errors.Is(validateErr, apple.ErrTermsRequired) {
				// Treat a 421 on trusted-token accountLogin as an expired Web checkpoint
				// so withForwardingWebSnapshot preserves TrustToken and triggers auto-login once.
				return wrapError(CodeSessionExpired, ErrSessionExpired, errors.Join(apple.ErrInvalidSession, validateErr))
			}
			return mapAppleError(validateErr, false)
		}
		if identityErr := forwardingSessionIdentity(*session, validated); identityErr != nil {
			return identityErr
		}
		*session = validated
		// Preserve ErrHMEAuthentication as the cause so withForwardingWebSnapshot
		// persists the refreshed session while withForwardingWebRecovery retries once.
		return wrapError(CodeSessionExpired, ErrSessionExpired, err)
	} else if hasAppleSessionState(returned) {
		*session = returned
	}
	return mapAppleError(err, false)
}

func (s *Service) withForwardingWebRecovery(ctx context.Context, id int64, confirmed *apple.ListResult, target string, fn func(context.Context, *apple.Session) error) error {
	var original apple.Session
	for attempt := 0; ; attempt++ {
		if err := s.ensureForwardingWebChannel(ctx, id); err != nil {
			return err
		}
		*confirmed = apple.ListResult{}
		err := s.withForwardingWebSnapshot(ctx, id, confirmed, target, func(appleCtx context.Context, session *apple.Session) error {
			if original.DSID == "" {
				original = *session
			} else if err := forwardingSessionIdentity(original, *session); err != nil {
				return err
			}
			return fn(appleCtx, session)
		})
		// The operation and publication locks have both been released.
		if attempt != 0 || ctx.Err() != nil || (Code(err) != CodeSessionExpired && Code(err) != CodeLoginRequired) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
	}
}

func (s *Service) withForwardingWebSnapshot(ctx context.Context, id int64, confirmed *apple.ListResult, pendingFirstAliasTarget string, fn func(context.Context, *apple.Session) error) error {
	return s.withForwardingOperation(ctx, id, func(ctx, appleCtx context.Context, account domain.Account) error {
		generation := s.automaticAuthGeneration(id)
		startedAt := s.forwardingSnapshotNow()
		record, session, err := s.loadSession(ctx, id)
		if err != nil {
			return err
		}
		original := session
		var operationErr error
		if strings.TrimSpace(original.DSID) == "" {
			operationErr = wrapError(CodeSessionExpired, ErrSessionExpired, nil)
		} else {
			operationErr = fn(appleCtx, &session)
		}
		expired := strings.TrimSpace(original.DSID) == "" || explicitWebFailure(operationErr, apple.ErrInvalidSession)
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
			if !sameEmail(session.AppleID, original.AppleID) {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			if err := validateSessionDSID(original.DSID, session); err != nil {
				return err
			}
			normalizeSession(&session, record.AppleID, original.Region, s.now())
			_, err = s.saveSession(persistCtx, id, session)
			if err == nil && operationErr == nil && confirmed != nil {
				if pendingFirstAliasTarget == "" {
					selected, saveErr := s.saveReadForwardingSnapshot(persistCtx, account, syncDirectory{list: *confirmed}, startedAt)
					confirmed.SelectedForwardTo = selected
					return saveErr
				}
				confirmed.SelectedForwardTo = confirmedForwardingTarget(*confirmed)
				return s.saveSyncForwardingSnapshot(persistCtx, account, syncDirectory{list: *confirmed})
			}
			if err == nil && errors.Is(operationErr, ErrHMEFirstAliasRequired) && pendingFirstAliasTarget != "" {
				s.recordPendingFirstAliasForward(persistCtx, ctx, account, pendingFirstAliasTarget)
			}
			return err
		})
		if persistErr == nil {
			return operationErr
		}
		if errors.Is(operationErr, ErrHMEFirstAliasRequired) {
			return persistErr
		}
		return errors.Join(wrapPersistenceError(persistErr), operationErr)
	})
}

// Callers use the selected address to skip writes or activate a route. Keep
// candidates available even when there is no confirmed selection.
func confirmedForwardingTarget(list apple.ListResult) string {
	// Individual aliases can lag behind the account-wide selection.
	if selected := domain.NormalizeEmail(list.SelectedForwardTo); selected != "" {
		return selected
	}
	var selected string
	for _, alias := range list.Aliases {
		if !alias.IsActive {
			continue
		}
		target := domain.NormalizeEmail(alias.ForwardToEmail)
		if target == "" || (selected != "" && selected != target) {
			return ""
		}
		selected = target
	}
	return selected
}

func (s *Service) LoadForwardingTargets(ctx context.Context, id int64) (forward string, targets []string, err error) {
	if native, nativeErr := s.nativeForwardingReady(ctx, id); nativeErr != nil {
		return "", nil, nativeErr
	} else if native {
		err = s.withNativeHMEOperation(ctx, id, func(ctx context.Context, account domain.Account) error {
			startedAt := s.forwardingSnapshotNow()
			list, err := s.nativeHME.NativeHMEList(ctx, id)
			if err != nil {
				return mapAppleError(err, false)
			}
			if _, _, err := filterNativeAliases(list, account.Email); err != nil {
				return err
			}
			forward = confirmedForwardingTarget(list)
			seen := make(map[string]bool)
			for _, value := range list.ForwardToEmails {
				value = domain.NormalizeEmail(value)
				if value != "" && !seen[value] {
					targets = append(targets, value)
					seen[value] = true
				}
			}
			return s.locker.WithAccountLock(ctx, id, func() error {
				if err := s.nativeAccountUnchanged(ctx, account); err != nil {
					return err
				}
				var saveErr error
				forward, saveErr = s.saveReadForwardingSnapshot(ctx, account, syncDirectory{list: list, fromNative: true}, startedAt)
				return saveErr
			})
		})
		if targets == nil {
			targets = []string{}
		}
		if !s.forwardingWebFallback(ctx, id, err) {
			return forward, targets, err
		}
		forward, targets = "", nil
	}
	var confirmed apple.ListResult
	err = s.withForwardingWebRecovery(ctx, id, &confirmed, "", func(ctx context.Context, session *apple.Session) error {
		forward, targets = "", nil
		result, returned, err := s.client.ListAliases(ctx, *session)
		if err := s.forwardingWebResponse(ctx, session, returned, err); err != nil {
			return err
		}
		confirmed = result
		forward = confirmedForwardingTarget(result)
		seen := make(map[string]bool)
		for _, candidate := range result.ForwardToEmails {
			candidate = domain.NormalizeEmail(candidate)
			if candidate != "" && !seen[candidate] {
				targets = append(targets, candidate)
				seen[candidate] = true
			}
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	forward = confirmedForwardingTarget(confirmed)
	if targets == nil {
		targets = []string{}
	}
	return
}

func checkForwardingUpdate(ctx context.Context, list apple.ListResult, target string) error {
	if !containsForwardingCandidate(list.ForwardToEmails, target) {
		return errors.New("forwarding target is absent from Apple candidates")
	}
	if check, _ := ctx.Value(mailForwardGuardKey{}).(func(context.Context) error); check != nil {
		return check(ctx)
	}
	return nil
}

// A matching directory can resolve a transport failure, but not an explicit
// rejection of the write, even if another client selected the same target.
func forwardingWriteRejected(err error) bool {
	if err == nil {
		return false
	}
	if nativeHMEAuthFailure(err) || errors.Is(err, ErrSessionExpired) || errors.Is(err, ErrLoginRequired) ||
		errors.Is(err, ErrCredentialsInvalid) || errors.Is(err, ErrAccountActionRequired) {
		return true
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusUnauthorized || upstream.StatusCode == http.StatusForbidden || upstream.StatusCode == 450 || upstream.StatusCode == http.StatusMisdirectedRequest) {
		return true
	}
	code := Code(err)
	return code != "" && code != CodeUpstreamError
}

func (s *Service) forwardingSnapshotNow() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) saveReadForwardingSnapshot(ctx context.Context, account domain.Account, directory syncDirectory, startedAt time.Time) (string, error) {
	selected := confirmedForwardingTarget(directory.list)
	if repo, ok := s.repo.(hmeForwardingSnapshotReader); ok {
		if snap, err := repo.GetHMEForwardingSnapshot(ctx, account.ID, store.HMEForwardingIdentityDigest(account)); err == nil && snap.Known {
			saved := domain.NormalizeEmail(snap.SelectedForwardTo)
			// Never let a slower read overwrite a snapshot that was refreshed after
			// this upstream read began (for example, by a concurrent UpdateAccountForwardTo).
			if !startedAt.IsZero() && snap.RefreshedAt.After(startedAt) {
				if saved != "" && (len(directory.list.ForwardToEmails) == 0 || containsForwardingCandidate(directory.list.ForwardToEmails, saved)) {
					return saved, nil
				}
				return selected, nil
			}
			// Apple's /v2/hme/list can keep returning empty selectedForwardTo on a
			// zero-alias account after UpdateForwardTo already persisted a confirmed target.
			if selected == "" && len(directory.list.Aliases) == 0 && saved != "" && containsForwardingCandidate(directory.list.ForwardToEmails, saved) {
				selected = saved
			}
		}
	}
	directory.list.SelectedForwardTo = selected
	if err := s.saveSyncForwardingSnapshot(ctx, account, directory); err != nil {
		return selected, err
	}
	return selected, nil
}

func checkForwardingReadback(list apple.ListResult, target string, writeErr error) error {
	normalizedTarget := domain.NormalizeEmail(target)
	selected := confirmedForwardingTarget(list)
	if selected != "" && strings.EqualFold(selected, normalizedTarget) {
		return nil
	}
	if writeErr != nil {
		return writeErr
	}
	if len(list.Aliases) == 0 && selected == "" {
		// Apple's /v2/hme/list can still report empty selectedForwardTo on a
		// zero-alias account even after UpdateForwardTo returns HTTP 200.
		if normalizedTarget != "" && (len(list.ForwardToEmails) == 0 || containsForwardingCandidate(list.ForwardToEmails, normalizedTarget)) {
			return nil
		}
	}
	return errors.New("Apple forwarding readback differs from requested target")
}

func (s *Service) recordPendingFirstAliasForward(persistCtx, callerCtx context.Context, account domain.Account, target string) {
	if callerCtx.Value(mailForwardGuardKey{}) != nil {
		return
	}
	repo, ok := s.repo.(interface {
		SetMailForwardIntent(context.Context, domain.Account, string, string) error
		FinishMailForwardIntent(context.Context, domain.Account, string, string) (bool, error)
	})
	if !ok {
		return
	}
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	forwardID := "fwd-" + hex.EncodeToString(buf[:])
	if err := repo.SetMailForwardIntent(persistCtx, account, target, forwardID); err == nil {
		_, _ = repo.FinishMailForwardIntent(persistCtx, account, forwardID, "pending_first_alias")
	}
}

type hmeForwardingSnapshotReader interface {
	GetHMEForwardingSnapshot(context.Context, int64, string) (store.HMEForwardingSnapshot, error)
}

// selectInitialForwardingTarget chooses the initial forwarding target for a
// zero-alias account in strict priority order:
//  1. Saved mail_forward_intents.TargetEmail present in ForwardToEmails
//  2. Saved hme_forwarding_snapshots.SelectedForwardTo present in ForwardToEmails
//  3. account.Email present in ForwardToEmails
//  4. First valid address in ForwardToEmails
func (s *Service) selectInitialForwardingTarget(ctx context.Context, account domain.Account, candidates []string) string {
	if len(candidates) == 0 {
		return ""
	}
	if repo, ok := s.repo.(interface {
		GetMailSetupProgress(context.Context, domain.Account) (store.MailSetupProgress, error)
	}); ok {
		if progress, err := repo.GetMailSetupProgress(ctx, account); err == nil {
			if target := domain.NormalizeEmail(progress.TargetEmail); target != "" && containsForwardingCandidate(candidates, target) {
				return target
			}
		}
	}
	if repo, ok := s.repo.(hmeForwardingSnapshotReader); ok {
		if snap, err := repo.GetHMEForwardingSnapshot(ctx, account.ID, store.HMEForwardingIdentityDigest(account)); err == nil && snap.Known {
			if target := domain.NormalizeEmail(snap.SelectedForwardTo); target != "" && containsForwardingCandidate(candidates, target) {
				return target
			}
		}
	}
	if email := domain.NormalizeEmail(account.Email); email != "" && containsForwardingCandidate(candidates, email) {
		return email
	}
	for _, candidate := range candidates {
		if normalized := domain.NormalizeEmail(candidate); normalized != "" && strings.Contains(normalized, "@") {
			return normalized
		}
	}
	return ""
}

// UpdateAccountForwardTo never replays a potentially accepted write.
func (s *Service) UpdateAccountForwardTo(ctx context.Context, id int64, target string) error {
	target = domain.NormalizeEmail(target)
	if target == "" || !strings.Contains(target, "@") {
		return errors.New("forwarding target is invalid")
	}
	if native, err := s.nativeForwardingReady(ctx, id); err != nil {
		return err
	} else if native {
		allowFallback := false
		nativeErr := s.withNativeHMEOperation(ctx, id, func(ctx context.Context, account domain.Account) error {
			settings, err := s.nativeHME.NativeHMEList(ctx, id)
			if err != nil {
				allowFallback = true
				return mapAppleError(err, false)
			}
			if _, _, err := filterNativeAliases(settings, account.Email); err != nil {
				return err
			}
			if err := checkForwardingUpdate(ctx, settings, target); err != nil {
				return err
			}
			readCtx, confirmed := ctx, settings
			if confirmedForwardingTarget(settings) != target {
				writeErr := mapAppleError(s.nativeHME.NativeHMEUpdateForwardTo(ctx, id, target), false)
				if nativeHMECapabilityMissing(writeErr) {
					allowFallback = true
					return writeErr
				}
				if forwardingWriteRejected(writeErr) {
					if nativeHMEAuthFailure(writeErr) {
						allowFallback = true
					}
					return writeErr
				}
				var cancel context.CancelFunc
				readCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), forwardingReadbackTimeout)
				defer cancel()
				confirmed, err = s.nativeHME.NativeHMEList(readCtx, id)
				if err != nil {
					return errors.Join(writeErr, mapAppleError(err, false))
				}
				if _, _, err := filterNativeAliases(confirmed, account.Email); err != nil {
					return errors.Join(writeErr, err)
				}
				if err := checkForwardingReadback(confirmed, target, writeErr); err != nil {
					if errors.Is(err, ErrHMEFirstAliasRequired) {
						_ = s.locker.WithAccountLock(readCtx, id, func() error {
							if err := s.nativeAccountUnchanged(readCtx, account); err != nil {
								return err
							}
							s.recordPendingFirstAliasForward(readCtx, ctx, account, target)
							return nil
						})
					}
					return err
				}
				if len(confirmed.ForwardToEmails) == 0 && len(settings.ForwardToEmails) > 0 {
					confirmed.ForwardToEmails = settings.ForwardToEmails
				}
			}
			return s.locker.WithAccountLock(readCtx, id, func() error {
				if err := s.nativeAccountUnchanged(readCtx, account); err != nil {
					return err
				}
				confirmed.SelectedForwardTo = target
				return s.saveSyncForwardingSnapshot(readCtx, account, syncDirectory{list: confirmed, fromNative: true})
			})
		})
		if !allowFallback || !s.forwardingWebFallback(ctx, id, nativeErr) {
			return nativeErr
		}
	}
	updater, ok := s.client.(ForwardingTargetUpdater)
	if !ok {
		return errors.New("Apple forwarding update is unavailable")
	}
	var confirmed apple.ListResult
	var writeErr error
	readbackOnly := false
	err := s.withForwardingWebRecovery(ctx, id, &confirmed, target, func(ctx context.Context, session *apple.Session) error {
		original := *session
		settings, returned, err := s.client.ListAliases(ctx, *session)
		if err := s.forwardingWebResponse(ctx, session, returned, err); err != nil {
			return err
		}
		if err := forwardingSessionIdentity(original, *session); err != nil {
			return err
		}
		if err := checkForwardingUpdate(ctx, settings, target); err != nil {
			return err
		}
		if readbackOnly {
			confirmed = settings
			if err := checkForwardingReadback(confirmed, target, writeErr); err != nil {
				return err
			}
			if confirmedForwardingTarget(confirmed) == "" {
				confirmed.SelectedForwardTo = target
			}
			return nil
		}
		if confirmedForwardingTarget(settings) == target {
			confirmed = settings
			return nil
		}
		returned, updateErr := updater.UpdateForwardTo(ctx, *session, target)
		rejected := forwardingWriteRejected(mapAppleError(updateErr, false))
		updateErr = s.forwardingWebResponse(ctx, session, returned, updateErr)
		if rejected {
			return updateErr
		}
		readbackOnly, writeErr = true, updateErr
		// Check identity before issuing another request with returned credentials.
		if err := forwardingSessionIdentity(original, *session); err != nil {
			return err
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), forwardingReadbackTimeout)
		defer cancel()
		confirmed, returned, err = s.client.ListAliases(readCtx, *session)
		// Let recovery classify the read alone: a write timeout must not mask
		// an expired session or cause the mutation to be replayed.
		if readErr := s.forwardingWebResponse(readCtx, session, returned, err); readErr != nil {
			return readErr
		}
		if err := forwardingSessionIdentity(original, *session); err != nil {
			return err
		}
		if err := checkForwardingReadback(confirmed, target, writeErr); err != nil {
			return err
		}
		if confirmedForwardingTarget(confirmed) == "" {
			confirmed.SelectedForwardTo = target
		}
		if len(confirmed.ForwardToEmails) == 0 && len(settings.ForwardToEmails) > 0 {
			confirmed.ForwardToEmails = settings.ForwardToEmails
		}
		return nil
	})
	if err != nil && writeErr != nil && !errors.Is(err, writeErr) {
		return errors.Join(err, writeErr)
	}
	return err
}

func forwardingSessionIdentity(original, returned apple.Session) error {
	if !sameEmail(original.AppleID, returned.AppleID) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	return validateSessionDSID(original.DSID, returned)
}

func (s *Service) withReachableSession(ctx context.Context, id int64, verification bool, fn func(context.Context, ReachableEmailClient, apple.AccountSession) (apple.AccountSession, error)) error {
	client, ok := s.client.(ReachableEmailClient)
	if !ok {
		return errors.New("Apple reachable email management is unavailable")
	}
	// Reachable email uses the login established by the caller. Waiting for
	// a background login here would both block its code permit and invalidate
	// the pending verification's session binding.
	return s.withCodePermit(ctx, id, func(ctx context.Context) error {
		return s.withForwardingOperation(ctx, id, func(ctx, appleCtx context.Context, account domain.Account) error {
			generation := s.automaticAuthGeneration(id)
			managed, err := s.readAccountManagementSession(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				return wrapError(CodeAccountLoginRequired, ErrLoginRequired, err)
			}
			if err != nil {
				return err
			}
			_, directory := s.client.(accountDirectoryLister)
			if !accountCreationSessionUsable(managed, s.now()) || (directory && managed.SCNT == "") {
				return wrapError(CodeAccountSessionExpired, ErrSessionExpired, nil)
			}
			original := *managed
			// Keep the comparison snapshot independent of mutable cookie slices.
			payload, err := json.Marshal(original)
			if err != nil {
				return err
			}
			var working apple.AccountSession
			if err := json.Unmarshal(payload, &working); err != nil {
				return err
			}
			updated, operationErr := fn(appleCtx, client, working)
			if reflect.DeepEqual(updated, apple.AccountSession{}) {
				updated = original
			}
			if explicitWebFailure(operationErr, apple.ErrInvalidSession) {
				updated.RefreshRejected = true
			}
			operationErr = mapReachableOperationError(operationErr, verification)
			if !reflect.DeepEqual(updated, original) {
				updated.UpdatedAt = s.now().UTC()
			}
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
			defer cancel()
			persistErr := s.locker.WithAccountLock(persistCtx, id, func() error {
				if s.automaticAuthGeneration(id) != generation {
					return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
				}
				if err := s.forwardingAccountUnchanged(persistCtx, account); err != nil {
					return err
				}
				current, err := s.readAccountManagementSession(persistCtx, id)
				if err != nil {
					return wrapError(CodeAccountChanged, ErrAccountChanged, err)
				}
				if !reflect.DeepEqual(*current, original) {
					return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
				}
				if !sameEmail(updated.AppleID, original.AppleID) {
					return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
				}
				return s.saveAccountManagementSession(persistCtx, id, updated)
			})
			return errors.Join(operationErr, persistErr)
		})
	})
}

func mapReachableOperationError(err error, verification bool) error {
	if err == nil || Code(err) != "" {
		return err
	}
	if explicitWebFailure(err, apple.ErrInvalidSession) {
		return wrapError(CodeAccountSessionExpired, ErrSessionExpired, err)
	}
	// mapAppleError wraps its cause, preserving errors.Is/As for Family readback.
	return mapAppleError(err, verification)
}

func (s *Service) BeginReachableEmail(ctx context.Context, id int64, target, password string) (pending apple.ReachableEmailPending, err error) {
	s.MarkExplicitManagementDemand(id)
	err = s.withReachableSession(ctx, id, false, func(ctx context.Context, client ReachableEmailClient, session apple.AccountSession) (apple.AccountSession, error) {
		binding := s.reachableSessionBinding(id, session)
		if binding == "" {
			return session, wrapError(CodeAccountSessionExpired, ErrSessionExpired, nil)
		}
		var updated apple.AccountSession
		var callErr error
		pending, updated, callErr = client.BeginAccountReachableEmail(ctx, session, target, password)
		if callErr == nil {
			pending.SessionBinding = binding
		}
		return updated, callErr
	})
	if err != nil {
		return apple.ReachableEmailPending{}, err
	}
	return
}

func (s *Service) VerifyReachableEmail(ctx context.Context, id int64, pending apple.ReachableEmailPending, code string) error {
	s.MarkExplicitManagementDemand(id)
	return s.withReachableSession(ctx, id, true, func(ctx context.Context, client ReachableEmailClient, session apple.AccountSession) (apple.AccountSession, error) {
		if pending.SessionBinding == "" || pending.SessionBinding != s.reachableSessionBinding(id, session) {
			return session, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		return client.VerifyAccountReachableEmail(ctx, session, pending, code)
	})
}

// Login time and the local auth generation identify the login. Management
// requests can rotate every transport credential without replacing that login.
func (s *Service) reachableSessionBinding(id int64, session apple.AccountSession) string {
	if session.AuthenticatedAt.IsZero() || domain.NormalizeEmail(session.AppleID) == "" {
		return ""
	}
	payload, _ := json.Marshal(struct {
		AccountID       int64
		AppleID         string
		Region          apple.Region
		AuthenticatedAt string
		Generation      uint64
	}{id, domain.NormalizeEmail(session.AppleID), session.Region,
		session.AuthenticatedAt.UTC().Format(time.RFC3339Nano), s.reachableAuthGeneration(id)})
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:])
}
