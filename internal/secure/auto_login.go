package secure

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"

	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
)

const autoLoginAAD = "icloud-api/account-auto-login/v1/"

// AccountAutoLoginCredentials is only decrypted for a login attempt. Neither
// the password nor the bearer-like code URL belongs in an HTTP response.
type AccountAutoLoginCredentials struct {
	Password             string `json:"password"`
	CodeURL              string `json:"code_url"`
	CodeSource           string `json:"code_source,omitempty"`
	DeviceOnboardPending bool   `json:"device_onboard_pending,omitempty"`
	FallbackCodeURL      string `json:"fallback_code_url,omitempty"`
	FallbackMethod       string `json:"fallback_method,omitempty"`
	WebChannelPolicy     string `json:"web_channel_policy,omitempty"`
}

func (AccountAutoLoginCredentials) String() string { return "[redacted auto-login credentials]" }

func (AccountAutoLoginCredentials) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func (c *Cipher) EncryptAccountAutoLogin(email string, credentials AccountAutoLoginCredentials) (string, error) {
	email = domain.NormalizeEmail(email)
	if credentials.CodeSource == "url" {
		credentials.CodeSource = domain.AutoLoginCodeSourceURL
	}
	if email == "" || !validAccountAutoLoginCredentials(credentials) {
		return "", errors.New("automatic login credentials incomplete")
	}
	payload, err := json.Marshal(credentials)
	if err != nil {
		return "", errors.New("encode automatic login credentials")
	}
	defer clear(payload)
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("al1", autoLoginAAD+email, payload)
	}
	return c.encrypt("al1", autoLoginAAD+email, string(payload))
}

func (c *Cipher) DecryptAccountAutoLogin(email, ciphertext string) (AccountAutoLoginCredentials, error) {
	email = domain.NormalizeEmail(email)
	if email == "" {
		return AccountAutoLoginCredentials{}, errors.New("automatic login account required")
	}
	plaintext, err := c.decrypt("al1", autoLoginAAD+email, ciphertext)
	if err != nil {
		return AccountAutoLoginCredentials{}, errors.New("decrypt automatic login credentials")
	}
	defer func() { plaintext = "" }()
	var credentials AccountAutoLoginCredentials
	if json.Unmarshal([]byte(plaintext), &credentials) != nil || !validAccountAutoLoginCredentials(credentials) {
		return AccountAutoLoginCredentials{}, errors.New("invalid automatic login credentials")
	}
	return credentials, nil
}

// EncryptAutoLoginCredentialsV2 binds raw automatic-login payload bytes to (accountID, normalizedEmail).
func (c *Cipher) EncryptAutoLoginCredentialsV2(accountID int64, email string, payload []byte) (string, error) {
	normalizedEmail := domain.NormalizeEmail(email)
	if accountID < 1 || normalizedEmail == "" || len(payload) == 0 {
		return "", errors.New("automatic login credentials incomplete")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("al1", autoLoginAAD+normalizedEmail, payload)
	}
	aad, err := rowBoundAAD("icloud-api/auto-login/v2", accountID, normalizedEmail)
	if err != nil {
		return "", err
	}
	return c.encryptBytes("al2", aad, payload)
}

// DecryptAutoLoginCredentialsV2 authenticates al2 (accountID, normalizedEmail) material
// or falls back to legacy al1 email-bound material during migration.
func (c *Cipher) DecryptAutoLoginCredentialsV2(accountID int64, email, ct string) ([]byte, error) {
	normalizedEmail := domain.NormalizeEmail(email)
	if accountID < 1 || normalizedEmail == "" {
		return nil, errors.New("automatic login account required")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return nil, errors.New("decrypt automatic login credentials")
	}
	switch version {
	case "al2":
		aad, err := rowBoundAAD("icloud-api/auto-login/v2", accountID, normalizedEmail)
		if err != nil {
			return nil, err
		}
		plain, err := c.decryptBytes("al2", aad, ct)
		if err != nil {
			return nil, errors.New("decrypt automatic login credentials")
		}
		return plain, nil
	case "al1":
		plain, err := c.decryptBytes("al1", autoLoginAAD+normalizedEmail, ct)
		if err != nil {
			return nil, errors.New("decrypt automatic login credentials")
		}
		return plain, nil
	default:
		return nil, errors.New("decrypt automatic login credentials")
	}
}

// EncryptAccountAutoLoginV2 validates and encrypts structured AccountAutoLoginCredentials using al2 row binding.
func (c *Cipher) EncryptAccountAutoLoginV2(accountID int64, email string, credentials AccountAutoLoginCredentials) (string, error) {
	normalizedEmail := domain.NormalizeEmail(email)
	if credentials.CodeSource == "url" {
		credentials.CodeSource = domain.AutoLoginCodeSourceURL
	}
	if accountID < 1 || normalizedEmail == "" || !validAccountAutoLoginCredentials(credentials) {
		return "", errors.New("automatic login credentials incomplete")
	}
	payload, err := json.Marshal(credentials)
	if err != nil {
		return "", errors.New("encode automatic login credentials")
	}
	defer clear(payload)
	return c.EncryptAutoLoginCredentialsV2(accountID, normalizedEmail, payload)
}

// DecryptAccountAutoLoginV2 decrypts and validates structured AccountAutoLoginCredentials from al2 or legacy al1.
func (c *Cipher) DecryptAccountAutoLoginV2(accountID int64, email, ciphertext string) (AccountAutoLoginCredentials, error) {
	payload, err := c.DecryptAutoLoginCredentialsV2(accountID, email, ciphertext)
	if err != nil {
		return AccountAutoLoginCredentials{}, err
	}
	defer clear(payload)
	var credentials AccountAutoLoginCredentials
	if json.Unmarshal(payload, &credentials) != nil || !validAccountAutoLoginCredentials(credentials) {
		return AccountAutoLoginCredentials{}, errors.New("invalid automatic login credentials")
	}
	return credentials, nil
}

func validAccountAutoLoginCredentials(credentials AccountAutoLoginCredentials) bool {
	if credentials.WebChannelPolicy != "" && credentials.WebChannelPolicy != domain.AutoLoginWebChannelPolicyOnDemand {
		return false
	}
	if credentials.Password == "" {
		return false
	}
	if !validAutoLoginFallbackMethod(credentials.FallbackMethod) {
		return false
	}
	if credentials.FallbackCodeURL != "" {
		if domain.NormalizeAutoLoginCodeSource(credentials.CodeSource) != domain.AutoLoginCodeSourceTrustedDeviceLocal || autologincode.ValidateURL(credentials.FallbackCodeURL) != nil {
			return false
		}
	}
	switch domain.NormalizeAutoLoginCodeSource(credentials.CodeSource) {
	case domain.AutoLoginCodeSourceURL:
		return strings.TrimSpace(credentials.CodeURL) != ""
	case domain.AutoLoginCodeSourceTrustedDeviceLocal:
		return credentials.CodeURL == ""
	default:
		return false
	}
}

func validAutoLoginFallbackMethod(method string) bool {
	switch method {
	case "", domain.AutoLoginFallbackMethodAuto, domain.AutoLoginFallbackMethodTrustedDevice, domain.AutoLoginFallbackMethodSMS:
		return true
	default:
		return false
	}
}
