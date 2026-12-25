package applefamily

import (
	"context"
	"errors"
	"strings"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// Delegate recovery uses saved credentials and a registered local device. App
// tokens never substitute for the PET required by loginDelegates.
func (s *Service) refreshNativeDelegateSession(ctx context.Context, conn *familyConnection) error {
	if err := s.recoverNativeSession(ctx, conn.account.ID, conn.session.SessionCiphertext); err != nil {
		return err
	}
	fresh, err := s.openFamily(ctx, conn.account.ID)
	if err != nil {
		return err
	}
	if !sameNativeAccount(conn.account, fresh.account) {
		fresh.close()
		return store.ErrNativeAccountChanged
	}
	peerID := conn.peerAccountID
	conn.close()
	*conn = *fresh
	conn.peerAccountID = peerID
	return nil
}

func (s *Service) persistNativeConnection(ctx context.Context, conn *familyConnection) error {
	conn.secrets.UpdatedAt = s.now()
	box, err := s.cipher.EncryptNativeSession(conn.account.ID, conn.secrets, accountAppleLoginID(conn.account))
	if err != nil {
		return err
	}
	row := conn.session
	row.AccountEmail, row.Status = conn.account.Email, "authenticated"
	row.SessionCiphertext, row.HasMMEToken = box, conn.secrets.MMEAuthToken != ""
	row.HasFamilyToken = conn.secrets.GSTokens[applenative.TokenFamily] != ""
	row.LastErrorCode, row.LastValidatedAt = "", &conn.secrets.UpdatedAt
	if err := s.saveNativeSessionCAS(ctx, conn.session.SessionCiphertext, row, proxyRevision(conn.account)); err != nil {
		return err
	}
	conn.session = row
	s.syncNativeAuthoritativeRegion(ctx, conn.account.ID, conn.secrets.AuthoritativeRegion())
	return nil
}

func (s *Service) checkNativeConnectionSource(ctx context.Context, conn *familyConnection) error {
	if err := s.checkFamilyAccount(ctx, conn.account); err != nil {
		return err
	}
	if conn.deviceCiphertext != "" {
		curDevice, err := s.repo.GetNativeDevice(ctx, conn.account.ID)
		if err != nil {
			if readinessMissing(err) {
				return store.ErrNativeAccountChanged
			}
			return err
		}
		if curDevice.DeviceCiphertext != conn.deviceCiphertext {
			return store.ErrNativeAccountChanged
		}
	}
	current, err := s.repo.GetNativeSession(ctx, conn.account.ID)
	if err != nil {
		return err
	}
	if current.Status != "authenticated" {
		return store.ErrNativeAccountChanged
	}
	if current.SessionCiphertext == conn.session.SessionCiphertext {
		return nil
	}
	if s.cipher == nil {
		return store.ErrNativeAccountChanged
	}
	curSecrets, decErr := s.cipher.DecryptNativeSession(conn.account.ID, current.SessionCiphertext, accountAppleLoginID(conn.account))
	if decErr != nil {
		return store.ErrNativeAccountChanged
	}
	defer func() {
		if curSecrets.GSAAppSession != nil {
			curSecrets.GSAAppSession.Clear()
		}
		clear(curSecrets.GSTokens)
		curSecrets.MMEAuthToken = ""
		curSecrets.DeviceIdentityToken = ""
	}()
	if curSecrets.DSID != "" && curSecrets.DSID == conn.secrets.DSID &&
		strings.EqualFold(curSecrets.AppleID, conn.secrets.AppleID) &&
		curSecrets.MMEAuthToken != "" && curSecrets.MMEAuthToken == conn.secrets.MMEAuthToken {
		conn.session.SessionCiphertext = current.SessionCiphertext
		conn.session.AuthenticatedAt = current.AuthenticatedAt
		conn.session.LastValidatedAt = current.LastValidatedAt
		return nil
	}
	return store.ErrNativeAccountChanged
}

func (s *Service) withNativeFamilyRetry(ctx context.Context, conn *familyConnection, operation func() error) error {
	return s.withNativeDelegateServicesRetry(ctx, conn, operation)
}

func (s *Service) withNativeDelegateServicesRetry(ctx context.Context, conn *familyConnection, operation func() error) error {
	if conn.session.Status == "expired" {
		if err := s.refreshNativeDelegateSession(ctx, conn); err != nil {
			return err
		}
		return operation()
	}
	err := operation()
	if !errors.Is(err, applenative.ErrNativeSessionExpired) {
		return err
	}
	if err := s.refreshNativeDelegateSession(ctx, conn); err != nil {
		return err
	}
	return operation()
}

// NativeHMEAvailable reads local material only; a registered device with an
// invalid session reports its auth error rather than selecting a Web fallback.
func (s *Service) NativeHMEAvailable(ctx context.Context, accountID int64) (bool, error) {
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return false, err
	}
	if !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false, nil
	}
	device, err := s.repo.GetNativeDevice(ctx, accountID)
	if readinessMissing(err) || err == nil && device.DeviceCiphertext == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if s.cipher == nil {
		return false, ErrAuthRequired
	}
	if _, err := s.cipher.DecryptNativeDevice(accountID, device.DeviceCiphertext, accountAppleLoginID(account)); err != nil {
		return false, ErrAuthRequired
	}
	row, err := s.repo.GetNativeSession(ctx, accountID)
	if err != nil {
		return false, ErrAuthRequired
	}
	if !strings.EqualFold(row.AppleID, accountAppleLoginID(account)) || s.cipher == nil {
		return false, ErrAuthRequired
	}
	secrets, err := s.cipher.DecryptNativeSession(accountID, row.SessionCiphertext, accountAppleLoginID(account))
	if err != nil || !strings.EqualFold(secrets.AppleID, row.AppleID) {
		return false, ErrAuthRequired
	}
	defer func() {
		if secrets.GSAAppSession != nil {
			secrets.GSAAppSession.Clear()
		}
		clear(secrets.GSTokens)
	}()
	if row.Status == "authenticated" && secrets.DSID != "" && secrets.MMEAuthToken != "" {
		if unavailable, err := s.nativeHMEUnavailableStillValid(ctx, accountID, secrets.ServiceDataURLs); err != nil {
			return false, err
		} else if unavailable {
			return false, nil
		}
		return true, nil
	}
	return false, ErrAuthRequired
}
