package secure

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

type AppleAPSSecrets struct {
	CertificatePEM string `json:"certificate_pem"`
	PrivateKeyPEM  string `json:"private_key_pem"`
	PushTokenHex   string `json:"push_token_hex"`
	MACAddress     []byte `json:"mac_address,omitempty"`
}

var errAppleAPSSecrets = errors.New("invalid Apple APS credentials")

func (c *Cipher) EncryptAppleAPS(accountID int64, value AppleAPSSecrets) (string, error) {
	if accountID < 1 || value.CertificatePEM == "" || value.PrivateKeyPEM == "" {
		return "", errAppleAPSSecrets
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	defer clear(data)
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("aap1", "aap1."+strconv.FormatInt(accountID, 10), data)
	}
	aad, err := rowBoundAAD("icloud-api/apple-aps/v2", accountID)
	if err != nil {
		return "", err
	}
	return c.encryptBytes("aap2", aad, data)
}

func (c *Cipher) DecryptAppleAPS(accountID int64, ciphertext string) (AppleAPSSecrets, error) {
	var value AppleAPSSecrets
	if accountID < 1 {
		return value, errAppleAPSSecrets
	}
	version, _, ok := strings.Cut(ciphertext, ".")
	if !ok {
		return AppleAPSSecrets{}, errAppleAPSSecrets
	}
	var (
		data []byte
		err  error
	)
	switch version {
	case "aap2":
		aad, aadErr := rowBoundAAD("icloud-api/apple-aps/v2", accountID)
		if aadErr != nil {
			return AppleAPSSecrets{}, aadErr
		}
		data, err = c.decryptBytes("aap2", aad, ciphertext)
	case "aap1":
		data, err = c.decryptBytes("aap1", "aap1."+strconv.FormatInt(accountID, 10), ciphertext)
	default:
		return AppleAPSSecrets{}, errAppleAPSSecrets
	}
	defer clear(data)
	if err != nil || json.Unmarshal(data, &value) != nil || value.CertificatePEM == "" || value.PrivateKeyPEM == "" {
		return AppleAPSSecrets{}, errAppleAPSSecrets
	}
	return value, nil
}
