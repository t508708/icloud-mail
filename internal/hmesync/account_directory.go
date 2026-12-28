package hmesync

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type webSessionAccountLoginClient interface {
	AccountLogin(context.Context, apple.Session) (apple.Session, error)
}

type accountDirectoryLister interface {
	ListAccountAliases(context.Context, apple.AccountSession) (apple.ListResult, apple.AccountSession, error)
}

type syncDirectory struct {
	list                     apple.ListResult
	web                      apple.Session
	fromAccount              bool
	fromNative               bool
	accountAliasAddresses    map[string]bool
	accountSelectedForwardTo string
	snapshotDirectory        *syncDirectory
}

func (d syncDirectory) filterAliases(accountEmail string) ([]apple.Alias, int, error) {
	if d.fromNative {
		return filterNativeAliases(d.list, accountEmail)
	}
	return filterAliases(d.list, accountEmail)
}

// Read directories before acquiring the publication lock. Explicit Web auth
// failures and an unresolved 421 permit the independent Account read channel.
func (s *Service) readSyncDirectory(ctx context.Context, account domain.Account) (syncDirectory, error) {
	if native, err := s.nativeHMEForOperation(ctx, account.ID); err != nil {
		return syncDirectory{}, err
	} else if native {
		list, err := s.nativeHME.NativeHMEList(ctx, account.ID)
		if !s.rememberNativeHMEUnavailable(ctx, account.ID, err) {
			return syncDirectory{list: list, fromNative: true}, mapAppleError(err, false)
		}
		return syncDirectory{}, errors.Join(errNativeHMEFallback, err)
	}
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return syncDirectory{}, err
	}
	ctx = appleCtx
	record, session, err := s.loadSession(ctx, account.ID)
	if err != nil {
		if errors.Is(err, ErrSessionExpired) {
			if expireErr := s.removeSessionForIdentity(ctx, account.ID, identityOf(account)); expireErr != nil {
				return syncDirectory{}, errors.Join(err, expireErr)
			}
		}
		if errors.Is(err, ErrLoginRequired) || errors.Is(err, ErrSessionExpired) {
			return s.readAccountDirectoryForSync(ctx, account, err)
		}
		return syncDirectory{}, err
	}
	validated, err := s.client.Validate(ctx, session)
	if err != nil {
		// On HTTP 401/403 from /validate (not only 421) when we still hold a
		// trusted SessionToken, attempt one same-round accountLogin recovery
		// before clearing the Web session.
		var validateUpstream *apple.Error
		if errors.As(err, &validateUpstream) &&
			(validateUpstream.StatusCode == http.StatusUnauthorized || validateUpstream.StatusCode == http.StatusForbidden) &&
			validateUpstream.Op == "validate Apple session" &&
			strings.TrimSpace(session.SessionToken) != "" &&
			!apple.IsRateLimited(err) && !errors.Is(err, apple.ErrTermsRequired) &&
			ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			if loginClient, ok := s.client.(webSessionAccountLoginClient); ok {
				recovered, recErr := loginClient.AccountLogin(ctx, session)
				validated, err = recovered, recErr
			} else if len(session.Cookies) > 0 {
				// Strip stale WebAuth cookies so Apple /validate returns 421 and
				// apple.Client.Validate executes its built-in accountLogin exchange.
				clean := session
				clean.Cookies = nil
				recovered, recErr := s.client.Validate(ctx, clean)
				validated, err = recovered, recErr
			}
		}
	}
	if err != nil {
		mapped := mapAppleError(err, false)
		if explicitWebFailure(err, apple.ErrInvalidSession) {
			if expireErr := s.removeSessionForIdentity(ctx, account.ID, identityOf(account)); expireErr != nil {
				return syncDirectory{}, errors.Join(mapped, expireErr)
			}
			return s.readAccountDirectoryForSync(ctx, account, mapped)
		}
		// A failed trusted-token exchange (421) leaves the Web checkpoint intact.
		// The independent Account directory may still serve this read.
		var upstream *apple.Error
		if errors.As(err, &upstream) && upstream.StatusCode == http.StatusMisdirectedRequest &&
			!apple.IsRateLimited(err) && ctx.Err() == nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			return s.readAccountDirectoryForSync(ctx, account, mapped)
		}
		return syncDirectory{}, mapped
	}
	if strings.TrimSpace(validated.AppleID) != "" && !sameEmail(validated.AppleID, record.AppleID) {
		return syncDirectory{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if strings.TrimSpace(session.DSID) != "" {
		if err := validateSessionDSID(session.DSID, validated); err != nil {
			return syncDirectory{}, err
		}
	}
	normalizeSession(&validated, record.AppleID, session.Region, s.now())
	list, updated, err := s.client.ListAliases(ctx, validated)
	if err != nil {
		mapped := mapAppleError(err, false)
		if explicitWebFailure(err, apple.ErrHMEAuthentication) {
			if checkpointErr := s.preserveValidatedDirectorySession(ctx, account, record, session, validated, false); checkpointErr != nil {
				return syncDirectory{}, errors.Join(wrapPersistenceError(checkpointErr), mapped)
			}
			return s.readAccountDirectoryForSync(ctx, account, mapped)
		}
		if explicitWebFailure(err, apple.ErrInvalidSession) {
			if expireErr := s.removeSessionForIdentity(ctx, account.ID, identityOf(account)); expireErr != nil {
				return syncDirectory{}, errors.Join(mapped, expireErr)
			}
		}
		return syncDirectory{}, mapped
	}
	if strings.TrimSpace(updated.AppleID) != "" && !sameEmail(updated.AppleID, record.AppleID) {
		return syncDirectory{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if strings.TrimSpace(validated.DSID) != "" {
		if err := validateSessionDSID(validated.DSID, updated); err != nil {
			return syncDirectory{}, err
		}
	}
	normalizeSession(&updated, record.AppleID, validated.Region, s.now())
	return syncDirectory{list: list, web: updated}, nil
}

func explicitWebFailure(err, kind error) bool {
	if !errors.Is(err, kind) || apple.IsRateLimited(err) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var upstream *apple.Error
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusTooManyRequests || upstream.StatusCode >= 500) {
		return false
	}
	return true
}

func (s *Service) readAccountDirectoryForSync(ctx context.Context, account domain.Account, webErr error) (syncDirectory, error) {
	appleCtx, err := s.accountProxyForAccount(ctx, account)
	if err != nil {
		return syncDirectory{}, err
	}
	client, ok := s.client.(accountDirectoryLister)
	if !ok {
		return syncDirectory{}, webErr
	}
	// Adapters without independent storage must retain the original Web error;
	// their legacy save path authenticates the outer Web envelope.
	if _, ok := s.repo.(accountSessionRepository); !ok {
		return syncDirectory{}, webErr
	}
	managed, err := s.readAccountManagementSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired {
		return syncDirectory{}, webErr
	}
	if err != nil {
		return syncDirectory{}, err
	}
	if managed == nil || managed.APIKey == "" || managed.SCNT == "" || managed.RefreshRejected {
		return syncDirectory{}, webErr
	}
	current, err := s.repo.GetAccount(ctx, account.ID)
	if err != nil {
		return syncDirectory{}, err
	}
	if !sameIdentity(identityOf(current), identityOf(account)) {
		return syncDirectory{}, wrapError(CodeAccountChanged, ErrAccountChanged, nil)
	}
	list, returned, readErr := client.ListAccountAliases(appleCtx, *managed)
	acceptedCheckpoint := returned.UpdatedAt.After(managed.UpdatedAt)
	if readErr == nil || acceptedCheckpoint || returned.AppleID != "" || returned.Region != "" {
		if err := validateAccountDirectorySession(*managed, returned); err != nil {
			return syncDirectory{}, err
		}
	}
	if explicitWebFailure(readErr, apple.ErrInvalidSession) {
		if !acceptedCheckpoint {
			returned = *managed
		}
		returned.RefreshRejected, returned.UpdatedAt = true, s.now()
		acceptedCheckpoint = true
	}
	if readErr == nil || acceptedCheckpoint {
		// Accepted cookie/token rotations survive later read failures, including
		// cancellation. The Account checkpoint never rewrites Web authentication.
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		if err := s.persistAccountManagementSession(persistCtx, account.ID, identityOf(account), returned); err != nil {
			if readErr != nil {
				return syncDirectory{}, errors.Join(mapAppleError(readErr, false), wrapPersistenceError(err))
			}
			return syncDirectory{}, wrapPersistenceError(err)
		}
	}
	if readErr != nil {
		return syncDirectory{}, mapAppleError(readErr, false)
	}
	return syncDirectory{list: list, fromAccount: true}, nil
}

func validateAccountDirectorySession(expected, returned apple.AccountSession) error {
	expectedRegion, expectedErr := normalizeRegion(expected.Region)
	returnedRegion, returnedErr := normalizeRegion(returned.Region)
	discovered, known := apple.RegionForCountry(returned.CountryCode)
	if !sameEmail(expected.AppleID, returned.AppleID) || expectedErr != nil || returnedErr != nil || expectedRegion != returnedRegion && !(known && discovered == returnedRegion) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	return nil
}

type hmeForwardingSnapshotRepository interface {
	SaveHMEForwardingSnapshot(context.Context, store.HMEForwardingSnapshot) error
}

func (s *Service) saveSyncForwardingSnapshot(ctx context.Context, account domain.Account, directory syncDirectory) error {
	repo, ok := s.repo.(hmeForwardingSnapshotRepository)
	if !ok {
		return nil
	}
	if directory.snapshotDirectory != nil {
		directory = *directory.snapshotDirectory
	}
	source, complete := "icloud_web", true
	if directory.fromNative {
		source = "apple_native"
	}
	if directory.fromAccount {
		source, complete = "apple_account", false
	}
	selected := domain.NormalizeEmail(directory.list.SelectedForwardTo)
	targets := make([]string, 0, len(directory.list.ForwardToEmails))
	seen := make(map[string]struct{}, len(directory.list.ForwardToEmails))
	for _, target := range directory.list.ForwardToEmails {
		target = domain.NormalizeEmail(target)
		if target == "" {
			continue
		}
		if _, exists := seen[target]; exists {
			continue
		}
		seen[target] = struct{}{}
		targets = append(targets, target)
	}
	if targets == nil {
		targets = []string{}
	}
	return repo.SaveHMEForwardingSnapshot(ctx, store.HMEForwardingSnapshot{
		AccountID: account.ID, IdentityDigest: store.HMEForwardingIdentityDigest(account), Known: true,
		Complete: complete, Source: source, SelectedForwardTo: selected, ForwardToEmails: targets,
		RefreshedAt: s.now().UTC(),
	})
}
