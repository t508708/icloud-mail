package secure

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

var errAppleIdentity = errors.New("invalid Apple identity material")

func normalizeAppleLoginID(loginID string) string {
	return strings.ToLower(strings.TrimSpace(loginID))
}

func appleIdentityLogin(accountID int64, loginID []string) (string, error) {
	if accountID < 1 || len(loginID) > 1 {
		return "", errAppleIdentity
	}
	if len(loginID) == 0 {
		return "", nil
	}
	login := normalizeAppleLoginID(loginID[0])
	if login == "" {
		return "", errAppleIdentity
	}
	return login, nil
}

func appleIdentityAAD(purpose string, accountID int64, login string, scope []string) string {
	// JSON framing keeps login IDs and channel names from changing field positions.
	var buf [192]byte
	dst := appendAADString(append(buf[:0], '['), "icloud-api/"+purpose+"/v2")
	dst = strconv.AppendInt(append(dst, ',', '"'), accountID, 10)
	dst = appendAADString(append(dst, '"', ','), login)
	for _, field := range scope {
		dst = appendAADString(append(dst, ','), field)
	}
	return string(append(dst, ']'))
}

type appleIdentityFields struct {
	AppleID json.RawMessage `json:"apple_id"`
	appleIdentityExtras
}

type appleIdentityExtras struct {
	AppleLoginID   json.RawMessage `json:"apple_login_id"`
	LoginID        json.RawMessage `json:"login_id"`
	AccountSession json.RawMessage `json:"account_session"`
}

func (f appleIdentityExtras) validate(login string, appleID json.RawMessage) error {
	if login == "" {
		return nil
	}
	for _, raw := range []json.RawMessage{appleID, f.AppleLoginID, f.LoginID} {
		if raw != nil {
			var value string
			if json.Unmarshal(raw, &value) != nil || normalizeAppleLoginID(value) != login {
				return errAppleIdentity
			}
		}
	}
	if len(f.AccountSession) != 0 && string(f.AccountSession) != "null" {
		return validateAppleIdentityPayload(f.AccountSession, login)
	}
	return nil
}

func validateAppleIdentityPayload(payload []byte, login string) error {
	// Device generation bundles can also contain opaque non-JSON material.
	var fields appleIdentityFields
	if json.Unmarshal(payload, &fields) != nil {
		return nil
	}
	return fields.validate(login, fields.AppleID)
}

func (c *Cipher) encryptAppleIdentity(v1, v2, legacyAAD, purpose string, accountID int64, payload []byte, loginID []string, scope ...string) (string, error) {
	login, err := appleIdentityLogin(accountID, loginID)
	if err != nil || !c.ready() {
		return "", errAppleIdentity
	}
	version, aad := v1, legacyAAD
	if login != "" {
		if validateAppleIdentityPayload(payload, login) != nil {
			return "", errAppleIdentity
		}
		version, aad = v2, appleIdentityAAD(purpose, accountID, login, scope)
	}
	if c.shouldWriteLegacyCompat() {
		value, err := c.encryptLegacyCompatBytes(version, aad, payload)
		if err != nil {
			return "", errAppleIdentity
		}
		return value, nil
	}
	value, err := c.encryptBytes(version, aad, payload)
	if err != nil {
		return "", errAppleIdentity
	}
	return value, nil
}

func (c *Cipher) appleReadBinding(v1, v2, legacyAAD, purpose string, accountID int64, ciphertext string, loginID []string, scope ...string) (version, aad, login string, err error) {
	login, err = appleIdentityLogin(accountID, loginID)
	if err != nil || !c.ready() {
		return "", "", "", errAppleIdentity
	}
	version, _, _ = strings.Cut(ciphertext, ".")
	aad = legacyAAD
	switch version {
	case v1:
	case v2:
		if login == "" {
			return "", "", "", errAppleIdentity
		}
		aad = appleIdentityAAD(purpose, accountID, login, scope)
	default:
		return "", "", "", errAppleIdentity
	}
	return version, aad, login, nil
}

func (c *Cipher) decryptAppleIdentity(v1, v2, legacyAAD, purpose string, accountID int64, ciphertext string, loginID []string, scope ...string) ([]byte, error) {
	version, aad, login, err := c.appleReadBinding(v1, v2, legacyAAD, purpose, accountID, ciphertext, loginID, scope...)
	if err != nil {
		return nil, errAppleIdentity
	}
	payload, err := c.decryptBytes(version, aad, ciphertext)
	if err != nil || (login != "" && validateAppleIdentityPayload(payload, login) != nil) {
		clear(payload)
		return nil, errAppleIdentity
	}
	return payload, nil
}

// EncryptAppleSessionForAccount binds Web material to an account, login and channel.
func (c *Cipher) EncryptAppleSessionForAccount(accountID int64, loginID, channel, plaintext string) (string, error) {
	if normalizeAppleLoginID(loginID) == "" || strings.TrimSpace(channel) == "" {
		return "", errAppleIdentity
	}
	return c.encryptAppleIdentity("as1", "as2", appleSessionAAD, "apple-web-session", accountID, []byte(plaintext), []string{loginID}, channel)
}

// DecryptAppleSessionForAccount also reads as1 material and checks embedded logins.
func (c *Cipher) DecryptAppleSessionForAccount(accountID int64, loginID, channel, ciphertext string) (string, error) {
	if normalizeAppleLoginID(loginID) == "" || strings.TrimSpace(channel) == "" {
		return "", errAppleIdentity
	}
	payload, err := c.decryptAppleIdentity("as1", "as2", appleSessionAAD, "apple-web-session", accountID, ciphertext, []string{loginID}, channel)
	defer clear(payload)
	if err != nil {
		return "", errAppleIdentity
	}
	return string(payload), nil
}
