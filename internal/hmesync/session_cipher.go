package hmesync

import (
	"context"
	"errors"
	"strings"

	"icloud-api/internal/domain"
)

func (s *Service) encryptAppleSessionPayload(ctx context.Context, id int64, channel, payload string) (string, error) {
	account, err := s.repo.GetAccount(ctx, id)
	if err != nil {
		return "", err
	}
	if loginID := account.LoginID(); id > 0 && loginID != "" {
		if cipher, ok := s.cipher.(AccountBoundSessionCipher); ok {
			return cipher.EncryptAppleSessionForAccount(id, loginID, channel, payload)
		}
	}
	return s.cipher.EncryptAppleSession(payload)
}

func (s *Service) hasPendingAPIKeyCipher() bool {
	if _, ok := s.cipher.(HMEIntentAPIKeyCipher); ok {
		return true
	}
	_, ok := s.cipher.(PendingAPIKeyCipher)
	return ok
}

func (s *Service) encryptHMEIntentAPIKey(accountID int64, rawKey string) (string, error) {
	if accountID > 0 {
		if intentCipher, ok := s.cipher.(HMEIntentAPIKeyCipher); ok {
			return intentCipher.EncryptHMEIntentAPIKey(accountID, rawKey)
		}
	}
	keyCipher, ok := s.cipher.(PendingAPIKeyCipher)
	if !ok {
		return "", errors.New("automatic alias key encryption is unavailable")
	}
	return keyCipher.EncryptPendingAliasAPIKey(rawKey)
}

func (s *Service) decryptAppleSessionPayloadForAccount(id int64, account domain.Account, channel, ciphertext string) (string, error) {
	if strings.HasPrefix(ciphertext, "as1.") {
		return s.cipher.DecryptAppleSession(ciphertext)
	}
	if cipher, ok := s.cipher.(AccountBoundSessionCipher); ok {
		return cipher.DecryptAppleSessionForAccount(id, account.LoginID(), channel, ciphertext)
	}
	return "", errors.New("account-bound Apple session cipher is unavailable")
}
