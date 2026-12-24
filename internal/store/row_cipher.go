package store

import (
	"crypto/subtle"
	"fmt"
	"strings"

	"icloud-api/internal/secure"
)

// RowCipher provides row-bound v2 encryption and legacy v1 fallback decryption
// for store-managed entity creation and cross-table credential synchronization.
type RowCipher interface {
	Decrypt(value string) (string, error)
	EncryptAccountPassword(accountID int64, plaintext string) (string, error)
	DecryptAccountPassword(accountID int64, ct string) (string, error)
	EncryptAppPassword(accountID int64, plaintext string) (string, error)
	DecryptAppPassword(accountID int64, ct string) (string, error)
	EncryptReceiverPassword(receiverID int64, plaintext string) (string, error)
	DecryptReceiverPassword(receiverID int64, ct string) (string, error)
	EncryptAccountProxyValue(accountID int64, field, plaintext string) (string, error)
	DecryptAccountProxyValue(accountID int64, field, ct string) (string, error)
	EncryptSystemProxyValue(field, plaintext string) (string, error)
	DecryptSystemProxyValue(field, ct string) (string, error)
	EncryptAutoLoginCredentialsV2(accountID int64, email string, payload []byte) (string, error)
	DecryptAutoLoginCredentialsV2(accountID int64, email, ct string) ([]byte, error)
	EncryptWebhookSecret(clientID, plaintext string) (string, error)
	DecryptWebhookSecret(clientID, ct string) (string, error)
	EncryptPoolClientToken(clientID, plaintext string) (string, error)
	DecryptPoolClientToken(clientID, ct string) (string, error)
	DecryptHMEIntentAPIKey(accountID int64, ct string) (string, error)
	DecryptPendingAliasAPIKey(value string) (string, error)
	EncryptPendingAliasAPIKeyV2(aliasID int64, apiKey string) (string, error)
	DecryptPendingAliasAPIKeyV2(aliasID int64, ct string) (string, error)
}

var _ RowCipher = (*secure.Cipher)(nil)

func hasAPSCiphertextPrefix(ct string) bool {
	return strings.HasPrefix(ct, "aap1.") || strings.HasPrefix(ct, "aap2.")
}

// ConfigureRowCipher installs the optional row-bound cipher used to upgrade
// newly inserted entities to v2 envelopes and rewrap credentials across tables.
func (s *Store) ConfigureRowCipher(cipher RowCipher) {
	s.rowCipher = cipher
}

type rowCipherKeyState interface {
	V2WriteEnabled() bool
	ActiveKeyID() string
	LoadedKeyIDs() []string
}

var _ rowCipherKeyState = (*secure.Cipher)(nil)

func (s *Store) rowCipherState() (v2WriteEnabled bool, activeKeyID string, loadedKeyIDs []string) {
	v2WriteEnabled = true
	if state, ok := s.rowCipher.(rowCipherKeyState); ok {
		v2WriteEnabled = state.V2WriteEnabled()
		activeKeyID = state.ActiveKeyID()
		loadedKeyIDs = state.LoadedKeyIDs()
	}
	return v2WriteEnabled, activeKeyID, loadedKeyIDs
}

func shouldRewrapV2Envelope(info secure.CiphertextEnvelopeInfo, activeKeyID string, loadedKeyIDs []string) bool {
	if activeKeyID == "" {
		return false
	}
	return info.KeyID != activeKeyID || (!info.Keyed && (activeKeyID != secure.PrimaryKeyID || len(loadedKeyIDs) > 1))
}

func (s *Store) upgradeAccountPasswordV1(accountID int64, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect account password ciphertext: %w", err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "ap2" {
		plain, err := s.rowCipher.DecryptAccountPassword(accountID, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify account password binding: %w", err)
		}
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptAccountPassword(accountID, plain)
			if err != nil {
				return "", false, fmt.Errorf("rewrap account password to active key: %w", err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	if info.Version != "v1" {
		return "", false, fmt.Errorf("unexpected account password envelope version %q", info.Version)
	}
	plain, err := s.rowCipher.Decrypt(ct)
	if err != nil {
		return "", false, fmt.Errorf("decrypt v1 account password: %w", err)
	}
	if !v2WriteEnabled {
		return ct, false, nil
	}
	rewrapped, err := s.rowCipher.EncryptAccountPassword(accountID, plain)
	if err != nil {
		return "", false, fmt.Errorf("encrypt v2 account password: %w", err)
	}
	return rewrapped, true, nil
}

func (s *Store) upgradeProxyValueV1(accountID int64, field, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect account proxy %s ciphertext: %w", field, err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "apc2" {
		plain, err := s.rowCipher.DecryptAccountProxyValue(accountID, field, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify account proxy %s binding: %w", field, err)
		}
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptAccountProxyValue(accountID, field, plain)
			if err != nil {
				return "", false, fmt.Errorf("rewrap account proxy %s to active key: %w", field, err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	if info.Version != "v1" {
		return "", false, fmt.Errorf("unexpected account proxy %s envelope version %q", field, info.Version)
	}
	plain, err := s.rowCipher.Decrypt(ct)
	if err != nil {
		return "", false, fmt.Errorf("decrypt v1 account proxy %s: %w", field, err)
	}
	if !v2WriteEnabled {
		return ct, false, nil
	}
	rewrapped, err := s.rowCipher.EncryptAccountProxyValue(accountID, field, plain)
	if err != nil {
		return "", false, fmt.Errorf("encrypt v2 account proxy %s: %w", field, err)
	}
	return rewrapped, true, nil
}

func (s *Store) upgradeSystemProxyValueV1(field, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect system proxy %s ciphertext: %w", field, err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "spc2" {
		plain, err := s.rowCipher.DecryptSystemProxyValue(field, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify system proxy %s binding: %w", field, err)
		}
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptSystemProxyValue(field, plain)
			if err != nil {
				return "", false, fmt.Errorf("rewrap system proxy %s to active key: %w", field, err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	if info.Version != "v1" {
		return "", false, fmt.Errorf("unexpected system proxy %s envelope version %q", field, info.Version)
	}
	plain, err := s.rowCipher.Decrypt(ct)
	if err != nil {
		return "", false, fmt.Errorf("decrypt v1 system proxy %s: %w", field, err)
	}
	if !v2WriteEnabled {
		return ct, false, nil
	}
	rewrapped, err := s.rowCipher.EncryptSystemProxyValue(field, plain)
	if err != nil {
		return "", false, fmt.Errorf("encrypt v2 system proxy %s: %w", field, err)
	}
	return rewrapped, true, nil
}

func (s *Store) upgradeAutoLoginV1(accountID int64, email, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect auto login ciphertext: %w", err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "al2" {
		payload, err := s.rowCipher.DecryptAutoLoginCredentialsV2(accountID, email, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify auto login binding: %w", err)
		}
		defer clear(payload)
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptAutoLoginCredentialsV2(accountID, email, payload)
			if err != nil {
				return "", false, fmt.Errorf("rewrap al2 auto login credentials to active key: %w", err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	if info.Version != "al1" {
		return "", false, fmt.Errorf("unexpected auto login envelope version %q", info.Version)
	}
	payload, err := s.rowCipher.DecryptAutoLoginCredentialsV2(accountID, email, ct)
	if err != nil {
		return "", false, fmt.Errorf("decrypt al1 auto login credentials: %w", err)
	}
	defer clear(payload)
	if !v2WriteEnabled {
		return ct, false, nil
	}
	rewrapped, err := s.rowCipher.EncryptAutoLoginCredentialsV2(accountID, email, payload)
	if err != nil {
		return "", false, fmt.Errorf("encrypt al2 auto login credentials: %w", err)
	}
	return rewrapped, true, nil
}

func (s *Store) upgradeWebhookSecretV1(clientID, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect webhook secret ciphertext: %w", err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "whs2" {
		plain, err := s.rowCipher.DecryptWebhookSecret(clientID, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify webhook secret binding: %w", err)
		}
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptWebhookSecret(clientID, plain)
			if err != nil {
				return "", false, fmt.Errorf("rewrap webhook secret to active key: %w", err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	if info.Version != "v1" {
		return "", false, fmt.Errorf("unexpected webhook secret envelope version %q", info.Version)
	}
	plain, err := s.rowCipher.Decrypt(ct)
	if err != nil {
		return "", false, fmt.Errorf("decrypt v1 webhook secret: %w", err)
	}
	if !v2WriteEnabled {
		return ct, false, nil
	}
	rewrapped, err := s.rowCipher.EncryptWebhookSecret(clientID, plain)
	if err != nil {
		return "", false, fmt.Errorf("encrypt v2 webhook secret: %w", err)
	}
	return rewrapped, true, nil
}

func (s *Store) upgradeReceiverPasswordOnCreate(receiverID int64, ownerAccountID *int64, ct string) (string, bool, error) {
	if s.rowCipher == nil || ct == "" {
		return ct, false, nil
	}
	info, err := secure.InspectCiphertextEnvelope(ct)
	if err != nil {
		return "", false, fmt.Errorf("inspect mail receiver password ciphertext: %w", err)
	}
	v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
	if info.Version == "mrp2" {
		plain, err := s.rowCipher.DecryptReceiverPassword(receiverID, ct)
		if err != nil {
			return "", false, fmt.Errorf("verify mail receiver password binding: %w", err)
		}
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptReceiverPassword(receiverID, plain)
			if err != nil {
				return "", false, fmt.Errorf("rewrap mail receiver password to active key: %w", err)
			}
			return rewrapped, true, nil
		}
		return ct, false, nil
	}
	var plain string
	switch {
	case info.Version == "ap2" && ownerAccountID != nil && *ownerAccountID > 0:
		plain, err = s.rowCipher.DecryptAccountPassword(*ownerAccountID, ct)
	case info.Version == "v1":
		plain, err = s.rowCipher.Decrypt(ct)
		if err == nil && !v2WriteEnabled {
			return ct, false, nil
		}
	default:
		return "", false, fmt.Errorf("unexpected mail receiver password envelope version %q", info.Version)
	}
	if err != nil {
		return "", false, fmt.Errorf("decrypt mail receiver password for v2 upgrade: %w", err)
	}
	rewrapped, err := s.rowCipher.EncryptReceiverPassword(receiverID, plain)
	if err != nil {
		return "", false, fmt.Errorf("encrypt v2 mail receiver password: %w", err)
	}
	return rewrapped, true, nil
}

func (s *Store) rewrapAccountToReceiverPassword(accountID, receiverID int64, accountCiphertext, existingReceiverCiphertext string) (string, error) {
	if s.rowCipher == nil || accountCiphertext == "" {
		return accountCiphertext, nil
	}
	plain, err := s.rowCipher.DecryptAccountPassword(accountID, accountCiphertext)
	if err != nil {
		return "", fmt.Errorf("decrypt account password for receiver sync: %w", err)
	}
	if existingReceiverCiphertext != "" {
		v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
		if existingInfo, infoErr := secure.InspectCiphertextEnvelope(existingReceiverCiphertext); infoErr == nil && existingInfo.Version == "mrp2" &&
			(!v2WriteEnabled || !shouldRewrapV2Envelope(existingInfo, activeKeyID, loadedKeyIDs)) {
			if oldPlain, oldErr := s.rowCipher.DecryptReceiverPassword(receiverID, existingReceiverCiphertext); oldErr == nil &&
				subtle.ConstantTimeCompare([]byte(oldPlain), []byte(plain)) == 1 {
				return existingReceiverCiphertext, nil
			}
		}
	}
	rewrapped, err := s.rowCipher.EncryptReceiverPassword(receiverID, plain)
	if err != nil {
		return "", fmt.Errorf("encrypt receiver password from account sync: %w", err)
	}
	return rewrapped, nil
}

func (s *Store) rewrapReceiverToAccountPassword(receiverID, accountID int64, receiverCiphertext, existingAccountCiphertext string) (string, error) {
	if s.rowCipher == nil || receiverCiphertext == "" {
		return receiverCiphertext, nil
	}
	plain, err := s.rowCipher.DecryptReceiverPassword(receiverID, receiverCiphertext)
	if err != nil {
		return "", fmt.Errorf("decrypt receiver password for account sync: %w", err)
	}
	if existingAccountCiphertext != "" {
		v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
		if existingInfo, infoErr := secure.InspectCiphertextEnvelope(existingAccountCiphertext); infoErr == nil && existingInfo.Version == "ap2" &&
			(!v2WriteEnabled || !shouldRewrapV2Envelope(existingInfo, activeKeyID, loadedKeyIDs)) {
			if oldPlain, oldErr := s.rowCipher.DecryptAccountPassword(accountID, existingAccountCiphertext); oldErr == nil &&
				subtle.ConstantTimeCompare([]byte(oldPlain), []byte(plain)) == 1 {
				return existingAccountCiphertext, nil
			}
		}
	}
	rewrapped, err := s.rowCipher.EncryptAccountPassword(accountID, plain)
	if err != nil {
		return "", fmt.Errorf("encrypt account password from receiver sync: %w", err)
	}
	return rewrapped, nil
}

func (s *Store) sameAccountAndReceiverPassword(accountID, receiverID int64, accountCiphertext, receiverCiphertext string) bool {
	if s.rowCipher == nil {
		return accountCiphertext == receiverCiphertext
	}
	if accountCiphertext == "" || receiverCiphertext == "" {
		return accountCiphertext == receiverCiphertext
	}
	accPlain, accErr := s.rowCipher.DecryptAccountPassword(accountID, accountCiphertext)
	rcvPlain, rcvErr := s.rowCipher.DecryptReceiverPassword(receiverID, receiverCiphertext)
	if accErr != nil || rcvErr != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(accPlain), []byte(rcvPlain)) == 1
}

func (s *Store) rewrapIntentToPendingAliasAPIKey(accountID, aliasID int64, intentCiphertext string) (string, error) {
	if s.rowCipher == nil || intentCiphertext == "" {
		return intentCiphertext, nil
	}
	info, err := secure.InspectCiphertextEnvelope(intentCiphertext)
	if err != nil {
		return "", fmt.Errorf("inspect pending alias API key ciphertext: %w", err)
	}
	if info.Version == "ak2" {
		plain, err := s.rowCipher.DecryptPendingAliasAPIKeyV2(aliasID, intentCiphertext)
		if err != nil {
			return "", fmt.Errorf("verify pending alias API key binding: %w", err)
		}
		v2WriteEnabled, activeKeyID, loadedKeyIDs := s.rowCipherState()
		if v2WriteEnabled && shouldRewrapV2Envelope(info, activeKeyID, loadedKeyIDs) {
			rewrapped, err := s.rowCipher.EncryptPendingAliasAPIKeyV2(aliasID, plain)
			if err != nil {
				return "", fmt.Errorf("rewrap pending alias API key to active key: %w", err)
			}
			return rewrapped, nil
		}
		return intentCiphertext, nil
	}
	var plain string
	switch info.Version {
	case "ak2i":
		plain, err = s.rowCipher.DecryptHMEIntentAPIKey(accountID, intentCiphertext)
	case "ak1":
		plain, err = s.rowCipher.DecryptPendingAliasAPIKey(intentCiphertext)
	case "v1":
		plain, err = s.rowCipher.Decrypt(intentCiphertext)
	default:
		return "", fmt.Errorf("unexpected pending alias API key envelope version %q", info.Version)
	}
	if err != nil {
		return "", fmt.Errorf("decrypt pending alias API key for v2 upgrade: %w", err)
	}
	rewrapped, err := s.rowCipher.EncryptPendingAliasAPIKeyV2(aliasID, plain)
	if err != nil {
		return "", fmt.Errorf("encrypt v2 pending alias API key: %w", err)
	}
	return rewrapped, nil
}
