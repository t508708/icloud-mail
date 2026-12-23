package applefamily

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) nativeHMECapabilityScope(ctx context.Context, accountID int64) (string, error) {
	digest := sha256.New()
	hasSnapshot := false
	family, err := s.repo.GetFamilySnapshot(ctx, accountID)
	if err != nil && !readinessMissing(err) {
		return "", err
	}
	if err == nil {
		// Only membership and sharing affect discovery, not roster usage or refresh times.
		hasSnapshot = true
		fmt.Fprintf(digest, "family:%q:%q:%t:%t:%t:%t:%t:%t:%t:%t:%t:%q",
			family.FamilyGroupKey, family.MembershipStatus, family.Member, family.Organizer,
			family.EligibilityKnown, family.Eligible, family.StorageKnown, family.StorageAvailable,
			family.StorageEnabled, family.StorageParticipating, family.StorageSharedService, family.StorageSource)
	}
	if repo, ok := s.repo.(plusSnapshotRepository); ok {
		snapshot, err := repo.GetApplePlusSnapshot(ctx, accountID)
		if err != nil && !readinessMissing(err) {
			return "", err
		}
		if err == nil {
			var plus compactPlusSnapshot
			if json.Unmarshal([]byte(snapshot.JSON), &plus) == nil {
				hasSnapshot = true
				fmt.Fprintf(digest, "\x00plus:%d:%q:%t:%t:%q", plus.Storage.PaidBytes, plus.Plans.CountryCode,
					plus.Subscription.Checked, plus.Subscription.Present, plus.Subscription.SubscriptionID)
			}
		}
	}
	if !hasSnapshot {
		return "none", nil
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

const entitledNativeHMEUnavailableTTL = 10 * time.Minute

func (s *Service) hasLocalPaidOrFamilyStorage(ctx context.Context, accountID int64) bool {
	if family, err := s.repo.GetFamilySnapshot(ctx, accountID); err == nil && family.Member &&
		(family.StorageParticipating || family.StorageEnabled || family.StorageSharedService) {
		return true
	}
	if repo, ok := s.repo.(plusSnapshotRepository); ok {
		if snapshot, err := repo.GetApplePlusSnapshot(ctx, accountID); err == nil {
			var plus compactPlusSnapshot
			if json.Unmarshal([]byte(snapshot.JSON), &plus) == nil && plus.Storage.PaidBytes >= 50<<30 {
				return true
			}
		}
	}
	return false
}

func (s *Service) nativeHMEUnavailableStillValid(ctx context.Context, accountID int64, urls map[string]string) (bool, error) {
	if urls["nativeHMEUnavailable"] != "1" || strings.TrimSpace(urls["premiumMailSettingsURL"]) != "" {
		return false, nil
	}
	scope, err := s.nativeHMECapabilityScope(ctx, accountID)
	if err != nil {
		return false, err
	}
	stored := urls["nativeHMEUnavailableScope"]
	if !(stored == scope || (stored == "" && scope == "none")) {
		return false, nil
	}
	if s.hasLocalPaidOrFamilyStorage(ctx, accountID) {
		rawTS := strings.TrimSpace(urls["nativeHMEUnavailableAt"])
		if rawTS == "" {
			return false, nil
		}
		sec, parseErr := strconv.ParseInt(rawTS, 10, 64)
		if parseErr != nil || s.now().Sub(time.Unix(sec, 0)) >= entitledNativeHMEUnavailableTTL {
			return false, nil
		}
	}
	return true, nil
}

// NativeHMEOmitted reports an authenticated native session whose current
// subscription/family scope confirmed that Hide My Email is absent.
func (s *Service) NativeHMEOmitted(ctx context.Context, accountID int64) (bool, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return false, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud || s.cipher == nil {
		return false, nil
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if err != nil || device.DeviceCiphertext == "" {
		return false, nil
	}
	if _, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account)); err != nil {
		return false, nil
	}
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil || row.Status != "authenticated" || !strings.EqualFold(row.AppleID, accountAppleLoginID(account)) {
		return false, nil
	}
	secrets, err := s.cipher.DecryptNativeSession(accountID, row.SessionCiphertext, accountAppleLoginID(account))
	if err != nil || !strings.EqualFold(secrets.AppleID, row.AppleID) {
		return false, nil
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
	}()
	if secrets.DSID == "" || secrets.MMEAuthToken == "" {
		return false, nil
	}
	return s.nativeHMEUnavailableStillValid(ctx, accountID, secrets.ServiceDataURLs)
}

// NativeHMESessionVersion also tracks persisted subscription and family changes
// so API and remote runtime processes observe the same capability updates.
func (s *Service) NativeHMESessionVersion(ctx context.Context, accountID int64) (string, error) {
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	scope, err := s.nativeHMECapabilityScope(ctx, accountID)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(row.SessionCiphertext + "\x00" + row.Status + "\x00" + scope))
	return hex.EncodeToString(digest[:]), nil
}

// NativeHMEDirectReady requires a discovered HME service in the native session.
func (s *Service) NativeHMEDirectReady(ctx context.Context, accountID int64) (bool, error) {
	available, err := s.NativeHMEAvailable(ctx, accountID)
	if err != nil || !available {
		return false, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return false, err
	}
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil {
		return false, err
	}
	secrets, err := s.cipher.DecryptNativeSession(accountID, row.SessionCiphertext, accountAppleLoginID(account))
	if err != nil {
		return false, ErrAuthRequired
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
	}()
	return strings.TrimSpace(secrets.ServiceDataURLs["premiumMailSettingsURL"]) != "", nil
}
