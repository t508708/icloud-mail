package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type channelAutoCreateRepository interface {
	CreateAliasWithPendingAPIKeyForChannel(context.Context, string, domain.AppleWebSession, domain.Alias, string) (domain.Alias, domain.AppleWebSession, error)
	ConfirmPendingAutoAliasForChannel(context.Context, string, domain.AppleWebSession, int64) (domain.Alias, domain.AppleWebSession, error)
}

type aliasCreationContext struct {
	AccountOnly           bool
	AccountSessionExpired bool
	Session               apple.Session
	Record                domain.AppleWebSession
}

func (s *Service) hasExpiredAccountCreationSessionRecord(ctx context.Context, accountID int64) (bool, error) {
	if repo, ok := s.repo.(accountSessionRepository); ok {
		row, err := repo.GetAppleAccountSession(ctx, accountID)
		if err == nil && !row.Authenticated {
			return true, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
	}
	hasHistory, err := s.automaticChannelHasLoginHistory(ctx, accountID, domain.AutoLoginChannelAppleAccount)
	if err != nil {
		return false, err
	}
	return hasHistory, nil
}

func (s *Service) hasExpiredAccountCreationSession(ctx context.Context, account domain.Account) (bool, error) {
	if _, ok := s.repo.(accountSessionRepository); !ok {
		return false, nil
	}
	if _, ok := s.client.(accountDirectoryLister); !ok {
		return false, nil
	}
	managed, err := s.readAccountManagementSession(ctx, account.ID)
	if Code(err) == CodeAccountSessionExpired {
		return true, nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return s.hasExpiredAccountCreationSessionRecord(ctx, account.ID)
	}
	if err != nil {
		return false, err
	}
	if !accountCreationSessionUsable(managed, s.now()) || managed.SCNT == "" {
		return true, nil
	}
	return false, nil
}

// Select the independent Account path before loading or validating Web cookies.
// Legacy adapters retain their original Web-envelope publication contract.
func (s *Service) prepareAliasCreation(ctx context.Context, account domain.Account, channel string) (aliasCreationContext, error) {
	var result aliasCreationContext
	if channel == "icloud_web" {
		return result, nil
	}
	if _, ok := s.repo.(channelAutoCreateRepository); !ok {
		return result, nil
	}
	if _, ok := s.repo.(accountSessionRepository); !ok {
		return result, nil
	}
	if _, ok := s.client.(accountDirectoryLister); !ok {
		return result, nil
	}
	if domain.WebOnlyCreation(ctx) || (channel == "auto" && domain.ScheduledCreationChannel(ctx) == "icloud_web") {
		if channel == "auto" {
			expired, err := s.hasExpiredAccountCreationSession(ctx, account)
			if err != nil {
				return result, err
			}
			result.AccountSessionExpired = expired
		}
		return result, nil
	}
	managed, err := s.readAccountManagementSession(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) || Code(err) == CodeAccountSessionExpired {
		if channel == "apple_account" {
			return result, wrapError(CodeAccountLoginRequired, ErrLoginRequired, err)
		}
		if Code(err) == CodeAccountSessionExpired {
			result.AccountSessionExpired = true
		} else {
			expired, checkErr := s.hasExpiredAccountCreationSessionRecord(ctx, account.ID)
			if checkErr != nil {
				return result, checkErr
			}
			result.AccountSessionExpired = expired
		}
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !accountCreationSessionUsable(managed, s.now()) || managed.SCNT == "" {
		if channel == "apple_account" {
			return result, wrapError(CodeAccountLoginRequired, ErrLoginRequired, nil)
		}
		result.AccountSessionExpired = true
		return result, nil
	}
	if !sameEmail(managed.AppleID, account.LoginID()) {
		return result, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	region, err := normalizeRegion(managed.Region)
	if err != nil {
		return result, err
	}
	result.AccountOnly = true
	result.Session = apple.Session{AppleID: managed.AppleID, Region: region, Account: managed}
	result.Record, err = s.accountCreationSessionRecord(ctx, account.ID, managed.AppleID, result.Session)
	return result, err
}

func (s *Service) accountCreationSessionRecord(ctx context.Context, id int64, expectedAppleID string, session apple.Session) (domain.AppleWebSession, error) {
	managed := session.Account
	if managed == nil || !sameEmail(managed.AppleID, expectedAppleID) || !sameEmail(session.AppleID, expectedAppleID) {
		return domain.AppleWebSession{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	region, err := normalizeRegion(managed.Region)
	if err != nil {
		return domain.AppleWebSession{}, err
	}
	// Only the Account checkpoint belongs in the independently bound envelope.
	payload, err := json.Marshal(apple.Session{AppleID: managed.AppleID, Region: region, Account: managed})
	if err != nil {
		return domain.AppleWebSession{}, wrapCryptoError(err)
	}
	ciphertext, err := s.encryptAppleSessionPayload(ctx, id, LocalCodePurposeAccountWeb, string(payload))
	if err != nil {
		return domain.AppleWebSession{}, wrapCryptoError(err)
	}
	now := s.now().UTC()
	return withSessionRefreshProjection(domain.AppleWebSession{AccountID: id, AppleID: strings.TrimSpace(managed.AppleID), Region: publicRegion(string(region)), Ciphertext: ciphertext, Authenticated: true, LastValidatedAt: &now}, session), nil
}

func (s *Service) listCreationAccountAliases(ctx context.Context, web apple.Session) (apple.ListResult, apple.Session, error) {
	if web.Account == nil {
		return apple.ListResult{}, web, wrapError(CodeAccountLoginRequired, ErrLoginRequired, nil)
	}
	list, managed, err := s.client.(accountDirectoryLister).ListAccountAliases(ctx, *web.Account)
	if managed.AppleID != "" || err == nil {
		if identityErr := validateAccountDirectorySession(*web.Account, managed); identityErr != nil {
			return apple.ListResult{}, web, identityErr
		}
		web.Account = &managed
	}
	return list, web, err
}

func (s *Service) prepareWebCreationFallback(ctx context.Context, account domain.Account, forwardTarget string, accountLocked bool) (aliasCreationContext, apple.ListResult, error) {
	record, web, err := s.loadSession(ctx, account.ID)
	if err != nil {
		return aliasCreationContext{}, apple.ListResult{}, err
	}
	validated, err := s.client.Validate(ctx, web)
	if err != nil {
		return aliasCreationContext{}, apple.ListResult{}, mapAppleError(err, false)
	}
	if !sameEmail(validated.AppleID, account.LoginID()) {
		return aliasCreationContext{}, apple.ListResult{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if err := validateSessionDSID(web.DSID, validated); err != nil {
		return aliasCreationContext{}, apple.ListResult{}, err
	}
	if err := s.preserveValidatedDirectorySession(ctx, account, record, web, validated, accountLocked); err != nil {
		return aliasCreationContext{}, apple.ListResult{}, wrapPersistenceError(err)
	}
	list, returned, err := s.client.ListAliases(ctx, validated)
	if err != nil {
		return aliasCreationContext{}, apple.ListResult{}, mapAppleError(err, false)
	}
	if !sameEmail(returned.AppleID, account.LoginID()) {
		return aliasCreationContext{}, apple.ListResult{}, wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
	}
	if err := validateSessionDSID(web.DSID, returned); err != nil {
		return aliasCreationContext{}, apple.ListResult{}, err
	}
	if err := s.preserveValidatedDirectorySession(ctx, account, record, validated, returned, accountLocked); err != nil {
		return aliasCreationContext{}, apple.ListResult{}, wrapPersistenceError(err)
	}
	if strings.TrimSpace(forwardTarget) != "" {
		if err := validateAutoCreateForwardingTarget(list, forwardTarget); err != nil {
			return aliasCreationContext{}, apple.ListResult{}, err
		}
	}
	normalizeSession(&returned, account.LoginID(), validated.Region, s.now())
	return aliasCreationContext{Record: record, Session: returned}, list, nil
}
