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

func hasPendingWebTermsSession(s apple.Session) bool {
	return s.SessionToken != "" && (s.TermsUpdateNeeded || s.RepairNeeded || s.ShowGCBDPrivacyNotice || s.ShowApplePrivacyNotice)
}

func preservedSetupServiceURL(raw string, region apple.Region) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	setupRegion, ok := apple.SetupServiceRegion(raw)
	if !ok {
		return ""
	}
	if region != "" && setupRegion != region {
		return ""
	}
	return raw
}

// A failed service exchange can follow successful browser trust. Retain only
// that checkpoint, or rotate the trust on an existing working Web session.
func (s *Service) preserveFailedWebTrust(ctx context.Context, id int64, expected accountIdentity, appleID string, region apple.Region, failed apple.Session) error {
	pendingTerms := hasPendingWebTermsSession(failed)
	if failed.TrustToken == "" && !pendingTerms {
		return nil
	}
	if failed.Region == "" {
		failed.Region = region
	}
	failedRegion, err := normalizeRegion(failed.Region)
	if err != nil || !sameEmail(failed.AppleID, appleID) {
		return wrapError(CodeAccountMismatch, ErrAccountMismatch, err)
	}
	region = failedRegion
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
	defer cancel()
	return s.locker.WithAccountLock(persistCtx, id, func() error {
		account, err := s.repo.GetAccount(persistCtx, id)
		if err != nil {
			return err
		}
		if !sameIdentity(identityOf(account), expected) {
			return wrapError(CodeAccountChanged, ErrAccountChanged, nil)
		}
		record, err := s.repo.GetAppleWebSession(persistCtx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		trusted := apple.Session{
			AppleID:         failed.AppleID,
			Region:          region,
			CountryCode:     failed.CountryCode,
			ClientID:        failed.ClientID,
			TrustToken:      failed.TrustToken,
			SetupServiceURL: preservedSetupServiceURL(failed.SetupServiceURL, region),
		}
		if err == nil {
			storedRegion, regionErr := normalizeRegion(apple.Region(record.Region))
			if regionErr != nil || !sameEmail(record.AppleID, appleID) {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, regionErr)
			}
			stored, err := s.decryptSessionForChannel(persistCtx, record, LocalCodePurposeICloudWeb)
			if err != nil {
				return err
			}
			if !sameEmail(stored.AppleID, appleID) || stored.Region != storedRegion {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			if stored.ClientID != "" && stored.ClientID != failed.ClientID {
				return wrapError(CodeAccountMismatch, ErrAccountMismatch, nil)
			}
			if !pendingTerms && stored.TrustToken == failed.TrustToken && (record.Authenticated || stored.Region == region && stored.CountryCode == failed.CountryCode) {
				return nil
			}
			if record.Authenticated {
				if failed.TrustToken == "" {
					return nil
				}
				trusted = stored
				trusted.TrustToken = failed.TrustToken
				if trusted.ClientID == "" {
					trusted.ClientID = failed.ClientID
				}
			} else {
				// Legacy adapters keep the independent management session here.
				trusted.Account = stored.Account
				if trusted.SetupServiceURL == "" {
					trusted.SetupServiceURL = preservedSetupServiceURL(stored.SetupServiceURL, region)
				}
				record.LastValidatedAt = nil
			}
		} else {
			record = domain.AppleWebSession{AccountID: id, AppleID: failed.AppleID, Region: publicRegion(string(region))}
		}
		if !record.Authenticated {
			trusted.Region = region
			if failed.CountryCode != "" {
				trusted.CountryCode = failed.CountryCode
			}
			if pendingTerms {
				trusted.SessionToken = failed.SessionToken
				trusted.TrustToken = failed.TrustToken
				trusted.Cookies = append([]apple.PersistentCookie(nil), failed.Cookies...)
				trusted.DSID = failed.DSID
				trusted.SetupServiceURL = failed.SetupServiceURL
				trusted.TermsUpdateNeeded = failed.TermsUpdateNeeded
				trusted.RepairNeeded = failed.RepairNeeded
				trusted.ShowGCBDPrivacyNotice = failed.ShowGCBDPrivacyNotice
				trusted.ShowApplePrivacyNotice = failed.ShowApplePrivacyNotice
			}
		}
		record.Region = publicRegion(string(trusted.Region))
		payload, err := json.Marshal(trusted)
		if err != nil {
			return err
		}
		record.Ciphertext, err = s.encryptAppleSessionPayload(persistCtx, id, LocalCodePurposeICloudWeb, string(payload))
		if err != nil {
			return err
		}
		_, err = s.repo.UpsertAppleWebSession(persistCtx, withSessionRefreshProjection(record, trusted))
		if err == nil {
			s.NotifyAutomaticLogin(id)
		}
		return err
	})
}

// Automatic expiry invalidates service access but retains the Apple-issued
// browser trust token for the next explicit login. Explicit logout still deletes it.
// The caller holds the account publication lock.
func (s *Service) expireWebSessionPreservingTrust(ctx context.Context, id int64) error {
	record, err := s.repo.GetAppleWebSession(ctx, id)
	if err != nil {
		return err
	}
	previous, err := s.decryptSessionForChannel(ctx, record, LocalCodePurposeICloudWeb)
	if err != nil || previous.TrustToken == "" {
		return s.deleteWebSessionPreservingAccount(ctx, id)
	}
	if _, supported := s.repo.(accountSessionRepository); supported {
		managed, err := s.readAccountManagementSession(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) && Code(err) != CodeAccountSessionExpired {
			return err
		}
		if err == nil {
			if err := s.saveAccountManagementSession(ctx, id, *managed); err != nil {
				return err
			}
		}
	}
	trusted := apple.Session{
		AppleID:         previous.AppleID,
		Region:          previous.Region,
		CountryCode:     previous.CountryCode,
		ClientID:        previous.ClientID,
		TrustToken:      previous.TrustToken,
		SetupServiceURL: preservedSetupServiceURL(previous.SetupServiceURL, previous.Region),
	}
	if _, supported := s.repo.(accountSessionRepository); !supported {
		trusted.Account = previous.Account
	}
	payload, err := json.Marshal(trusted)
	if err != nil {
		return err
	}
	record.Ciphertext, err = s.encryptAppleSessionPayload(ctx, id, LocalCodePurposeICloudWeb, string(payload))
	if err != nil {
		return err
	}
	record.Authenticated = false
	_, err = s.repo.UpsertAppleWebSession(ctx, withSessionRefreshProjection(record, trusted))
	if err == nil {
		s.NotifyAutomaticLogin(id)
	}
	return err
}

// expireWebSessionPreservingTrustIfCurrent invalidates an authenticated Web session
// atomically at the database layer only when the stored row still matches every
// concurrency-relevant field of expected, preventing any interleaved checkpoint or
// fresh login from being clobbered even without holding the operation lock.
func (s *Service) expireWebSessionPreservingTrustIfCurrent(ctx context.Context, id int64, expected domain.AppleWebSession) error {
	if !expected.Authenticated || strings.TrimSpace(expected.Ciphertext) == "" {
		return nil
	}
	return s.WithAutoLoginSettingsLock(ctx, id, func() error {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), autoCreatePersistTimeout)
		defer cancel()
		_, err := s.expireWebSessionPreservingTrustIfCurrentBody(persistCtx, id, expected)
		return err
	})
}

func (s *Service) expireWebSessionPreservingTrustIfCurrentBody(ctx context.Context, id int64, expected domain.AppleWebSession) (bool, error) {
	if !expected.Authenticated || strings.TrimSpace(expected.Ciphertext) == "" {
		return false, nil
	}
	current, err := s.repo.GetAppleWebSession(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if !sameAppleSessionCheckpoint(current, expected) {
		return false, nil
	}
	casRepo, hasCAS := s.repo.(interface {
		ExpireAppleWebSessionIfCurrent(context.Context, domain.AppleWebSession, domain.AppleWebSession) (bool, error)
		DeleteAppleWebSessionIfCurrent(context.Context, domain.AppleWebSession) (bool, error)
	})
	if !hasCAS {
		err := s.expireWebSessionPreservingTrust(ctx, id)
		return err == nil, err
	}
	previous, decErr := s.decryptSessionForChannel(ctx, expected, LocalCodePurposeICloudWeb)
	if accRepo, supported := s.repo.(accountSessionRepository); supported && decErr == nil && previous.Account != nil && previous.Account.APIKey != "" {
		if _, accErr := accRepo.GetAppleAccountSession(ctx, id); errors.Is(accErr, store.ErrNotFound) {
			if saveErr := s.saveAccountManagementSession(ctx, id, *previous.Account); saveErr != nil {
				return false, saveErr
			}
		} else if accErr != nil {
			return false, accErr
		}
	}
	if decErr != nil || previous.TrustToken == "" {
		if _, supported := s.repo.(accountSessionRepository); !supported && decErr == nil && previous.Account != nil && previous.Account.APIKey != "" {
			// Preserve legacy embedded account management session if no dedicated table exists.
			err := s.expireWebSessionPreservingTrust(ctx, id)
			return err == nil, err
		}
		changed, delErr := casRepo.DeleteAppleWebSessionIfCurrent(ctx, expected)
		if delErr == nil && changed {
			s.NotifyAutomaticLogin(id)
		}
		return changed, delErr
	}
	trusted := apple.Session{
		AppleID:         previous.AppleID,
		Region:          previous.Region,
		CountryCode:     previous.CountryCode,
		ClientID:        previous.ClientID,
		TrustToken:      previous.TrustToken,
		SetupServiceURL: preservedSetupServiceURL(previous.SetupServiceURL, previous.Region),
	}
	if _, supported := s.repo.(accountSessionRepository); !supported {
		trusted.Account = previous.Account
	}
	payload, err := json.Marshal(trusted)
	if err != nil {
		return false, err
	}
	next := expected
	next.Ciphertext, err = s.encryptAppleSessionPayload(ctx, id, LocalCodePurposeICloudWeb, string(payload))
	if err != nil {
		return false, err
	}
	next.Authenticated = false
	next = withSessionRefreshProjection(next, trusted)
	changed, err := casRepo.ExpireAppleWebSessionIfCurrent(ctx, expected, next)
	if err == nil && changed {
		s.NotifyAutomaticLogin(id)
	}
	return changed, err
}
