package secure

import (
	"encoding/hex"
	"errors"
	"strings"
)

func (c *Cipher) EncryptFamilyInvite(id string, code []byte) (string, error) {
	if !validFamilyInviteID(id) || len(code) == 0 || len(code) > 4096 {
		return "", errors.New("invalid family invitation")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("afi1", "afi1."+id, code)
	}
	return c.encryptBytes("afi1", "afi1."+id, code)
}

func (c *Cipher) DecryptFamilyInvite(id, ciphertext string) ([]byte, error) {
	if !validFamilyInviteID(id) {
		return nil, errors.New("invalid family invitation")
	}
	return c.decryptBytes("afi1", "afi1."+id, ciphertext)
}

func familyInviteV2AAD(id string, organizerAccountID, targetAccountID, ownerAdminID int64, targetEmailHash string) (string, error) {
	normalizedHash := strings.ToLower(strings.TrimSpace(targetEmailHash))
	if !validFamilyInviteID(id) || organizerAccountID < 1 || targetAccountID < 1 || ownerAdminID < 0 || normalizedHash == "" {
		return "", errors.New("invalid family invitation")
	}
	return rowBoundAAD("icloud-api/apple-family-invite/v2", id, organizerAccountID, targetAccountID, ownerAdminID, normalizedHash)
}

// EncryptFamilyInviteCodeV2 binds an invitation code to its full row ownership tuple.
func (c *Cipher) EncryptFamilyInviteCodeV2(
	id string,
	organizerAccountID, targetAccountID, ownerAdminID int64,
	targetEmailHash, code string,
) (string, error) {
	aad, err := familyInviteV2AAD(id, organizerAccountID, targetAccountID, ownerAdminID, targetEmailHash)
	if err != nil || len(code) == 0 || len(code) > 4096 {
		return "", errors.New("invalid family invitation")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("afi1", "afi1."+id, []byte(code))
	}
	return c.encryptBytes("afi2", aad, []byte(code))
}

// DecryptFamilyInviteCodeV2 authenticates an afi2 tuple-bound invitation code
// or falls back to legacy afi1 ID-bound material during migration.
func (c *Cipher) DecryptFamilyInviteCodeV2(
	id string,
	organizerAccountID, targetAccountID, ownerAdminID int64,
	targetEmailHash, ct string,
) (string, error) {
	aad, err := familyInviteV2AAD(id, organizerAccountID, targetAccountID, ownerAdminID, targetEmailHash)
	if err != nil {
		return "", err
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("invalid family invitation")
	}
	var plain []byte
	switch version {
	case "afi2":
		plain, err = c.decryptBytes("afi2", aad, ct)
	case "afi1":
		plain, err = c.DecryptFamilyInvite(id, ct)
	default:
		return "", errors.New("invalid family invitation")
	}
	if err != nil {
		return "", err
	}
	defer clear(plain)
	return string(plain), nil
}

func validFamilyInviteID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
