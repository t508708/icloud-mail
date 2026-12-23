package secure

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"icloud-api/internal/domain"
)

func (c *Cipher) AppleStoreGUID(accountID int64, email string) string {
	var key [sha256.Size]byte
	if c != nil {
		if c.hasPrimary {
			key = c.accessTokenKey
		} else if c.activeID != "" {
			key = c.accessTokenKeys[c.activeID]
		}
	}
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte("icloud-api/apple-store-guid/v1/" + strconv.FormatInt(accountID, 10) + "/" + strings.ToLower(email)))
	guid := mac.Sum(nil)[:6]
	guid[0] = guid[0]&^1 | 2
	return strings.ToUpper(hex.EncodeToString(guid))
}

func (c *Cipher) EncryptAppleStoreSession(id int64, value domain.AppleStoreSecrets, loginID ...string) (string, error) {
	if id < 1 || value.DSID == "" || value.PasswordToken == "" {
		return "", errors.New("invalid Apple Store session")
	}
	body, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	defer clear(body)
	return c.encryptAppleIdentity("ast1", "ast2", "ast1."+strconv.FormatInt(id, 10), "apple-store-session", id, body, loginID)
}

func (c *Cipher) DecryptAppleStoreSession(id int64, ciphertext string, loginID ...string) (domain.AppleStoreSecrets, error) {
	var value domain.AppleStoreSecrets
	if id < 1 {
		return value, errors.New("invalid Apple Store account")
	}
	data, err := c.decryptAppleIdentity("ast1", "ast2", "ast1."+strconv.FormatInt(id, 10), "apple-store-session", id, ciphertext, loginID)
	defer clear(data)
	if err != nil || json.Unmarshal(data, &value) != nil || value.DSID == "" || value.PasswordToken == "" {
		return domain.AppleStoreSecrets{}, errors.New("invalid Apple Store session")
	}
	return value, nil
}
