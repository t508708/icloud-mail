package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"icloud-api/internal/domain"
)

const (
	credentialAAD             = "icloud-api/imap-credential/v1"
	appleSessionAAD           = "icloud-api/apple-web-session/v1"
	pendingAliasAPIKeyAAD     = "icloud-api/pending-alias-api-key/v1"
	aliasCredentialsAAD       = "icloud-api/alias-credentials/v1/"
	directLinkKeyContext      = "icloud-api/direct-link/key/v1"
	directLinkTokenContext    = "icloud-api/direct-link/token/v1"
	directLinkTokenPrefix     = "icm_"
	directLinkTokenVersion    = byte(1)
	recentMailTokenContext    = "icloud-api/direct-link/token/recent-mail/v2"
	recentMailTokenVersion    = byte(2)
	otpTokenContext           = "icloud-api/direct-link/token/otp/v2"
	otpTokenVersion           = byte(3)
	directLinkTokenKeyedFlag  = byte(0x80)
	directLinkTokenHeaderSize = 12
	directLinkTokenMACSize    = 20
	directLinkTokenSize       = directLinkTokenHeaderSize + directLinkTokenMACSize
	tokenKeyIDDomainContext   = "icloud-api/token-kid/v1"
	accessTokenKeyContext     = "icloud-api/imap-access-token/key/v1"
	accessTokenContext        = "icloud-api/imap-access-token/token/v1"
	accessTokenPrefix         = "ica_"
	accessTokenVersion        = byte(1)
	accessTokenVersionV2      = byte(2)
	accessTokenHeaderSize     = 25
	accessTokenHeaderBaseV2   = 26
	accessTokenSize           = accessTokenHeaderSize + sha256.Size
)

var directLinkTokenMagic = [3]byte{'d', 'l', 't'}

type Cipher struct {
	aead                cipher.AEAD
	keys                map[string]cipher.AEAD
	activeID            string
	directLinkKey       [sha256.Size]byte
	accessTokenKey      [sha256.Size]byte
	directLinkKeys      map[string][sha256.Size]byte
	accessTokenKeys     map[string][sha256.Size]byte
	hasPrimary          bool
	rejectUnkeyedTokens atomic.Bool
	v2WriteEnabled      atomic.Bool
	nativeCache         [64]nativeCacheShard
}

func deriveSubkey(key []byte, context string) [sha256.Size]byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(context))
	var derived [sha256.Size]byte
	copy(derived[:], mac.Sum(nil))
	return derived
}

// Go and JSON quote printable ASCII identically except for HTML escaping.
// Match encoding/json for control bytes, invalid UTF-8 and line separators.
func appendAADString(dst []byte, value string) []byte {
	const digits = "0123456789abcdef"
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= ' ' && b < 0x7f && b != '&' && b != '<' && b != '>' {
			continue
		}
		dst = append(dst, '"')
		for pos, r := range value {
			switch r {
			case '"', '\\':
				dst = append(dst, '\\', byte(r))
			case '\b', '\f', '\n', '\r', '\t':
				dst = append(dst, '\\', "btn fr"[r-'\b'])
			case '\u2028', '\u2029':
				dst = append(dst, '\\', 'u', '2', '0', '2', digits[r&15])
			default:
				if r < ' ' || r == '&' || r == '<' || r == '>' {
					dst = append(dst, '\\', 'u', '0', '0', digits[r>>4], digits[r&15])
				} else if r == utf8.RuneError && !strings.HasPrefix(value[pos:], "\ufffd") {
					dst = append(dst, "\\ufffd"...)
				} else {
					dst = utf8.AppendRune(dst, r)
				}
			}
		}
		return append(dst, '"')
	}
	return strconv.AppendQuote(dst, value)
}

func rowBoundAAD(domainTag string, fields ...any) (string, error) {
	var buf [192]byte
	dst := appendAADString(append(buf[:0], '['), domainTag)
	for _, field := range fields {
		dst = append(dst, ',')
		switch value := field.(type) {
		case string:
			dst = appendAADString(dst, value)
		case int64:
			dst = strconv.AppendInt(dst, value, 10)
		case int:
			dst = strconv.AppendInt(dst, int64(value), 10)
		case nil:
			dst = append(dst, "null"...)
		default:
			// Preserve the original JSON error types for unsupported fields.
			raw, err := json.Marshal(field)
			if err != nil {
				return "", fmt.Errorf("encode row-bound AAD: %w", err)
			}
			dst = append(dst, raw...)
		}
	}
	return string(append(dst, ']')), nil
}

func NewCipher(key []byte) (*Cipher, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("主密钥必须是 32 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	directLinkKey := deriveSubkey(key, directLinkKeyContext)
	accessTokenKey := deriveSubkey(key, accessTokenKeyContext)
	c := &Cipher{
		aead:            aead,
		directLinkKey:   directLinkKey,
		accessTokenKey:  accessTokenKey,
		directLinkKeys:  map[string][sha256.Size]byte{PrimaryKeyID: directLinkKey},
		accessTokenKeys: map[string][sha256.Size]byte{PrimaryKeyID: accessTokenKey},
		hasPrimary:      true,
	}
	c.v2WriteEnabled.Store(true)
	return c, nil
}

func (c *Cipher) shouldWriteLegacyCompat() bool {
	return c != nil && !c.V2WriteEnabled() && c.ActiveKeyID() == PrimaryKeyID
}

func (c *Cipher) encryptLegacyCompat(version, aad, plaintext string) (string, error) {
	return c.encryptLegacyCompatBytes(version, aad, []byte(plaintext))
}

func (c *Cipher) encryptLegacyCompatBytes(version, aad string, plaintext []byte) (string, error) {
	if !c.ready() || !c.hasPrimary || c.aead == nil {
		return "", errKeyRingCiphertext
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("生成随机数: %w", err)
	}
	ciphertext := c.aead.Seal(nil, nonce, plaintext, []byte(aad))
	payload := append(nonce, ciphertext...)
	return version + "." + base64.RawURLEncoding.EncodeToString(payload), nil
}

func (c *Cipher) Encrypt(plaintext string) (string, error) {
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	return c.encrypt("v1", credentialAAD, plaintext)
}

func (c *Cipher) EncryptAppleSession(plaintext string) (string, error) {
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("as1", appleSessionAAD, plaintext)
	}
	return c.encrypt("as1", appleSessionAAD, plaintext)
}

// EncryptPendingAliasAPIKey preserves the one-time key issued by the legacy
// automatic-alias flow until an administrator acknowledges it.
func (c *Cipher) EncryptPendingAliasAPIKey(plaintext string) (string, error) {
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("ak1", pendingAliasAPIKeyAAD, plaintext)
	}
	return c.encrypt("ak1", pendingAliasAPIKeyAAD, plaintext)
}

// EncryptAccountPassword binds an account IMAP password ciphertext to accountID.
func (c *Cipher) EncryptAccountPassword(accountID int64, plaintext string) (string, error) {
	if accountID < 1 {
		return "", errors.New("账号 ID 必须是正整数")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	aad, err := rowBoundAAD("icloud-api/account-password/v2", accountID)
	if err != nil {
		return "", err
	}
	return c.encrypt("ap2", aad, plaintext)
}

// DecryptAccountPassword authenticates an ap2 row-bound password or falls back
// to legacy v1 unbound material during migration.
func (c *Cipher) DecryptAccountPassword(accountID int64, ct string) (string, error) {
	if accountID < 1 {
		return "", errors.New("账号 ID 必须是正整数")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "ap2":
		aad, err := rowBoundAAD("icloud-api/account-password/v2", accountID)
		if err != nil {
			return "", err
		}
		return c.decryptCached("ap2", aad, ct)
	case "v1":
		return c.Decrypt(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptAppPassword stores a device application password in an account-bound
// v2 envelope. It uses a separate domain tag so ciphertext cannot be moved
// between the account password and device-password tables.
func (c *Cipher) EncryptAppPassword(accountID int64, plaintext string) (string, error) {
	if accountID < 1 {
		return "", errors.New("账号 ID 必须是正整数")
	}
	aad, err := rowBoundAAD("icloud-api/app-password/v2", accountID)
	if err != nil {
		return "", err
	}
	return c.encrypt("app2", aad, plaintext)
}

// DecryptAppPassword opens an app2 envelope and authenticates its account AAD.
func (c *Cipher) DecryptAppPassword(accountID int64, ct string) (string, error) {
	if accountID < 1 {
		return "", errors.New("账号 ID 必须是正整数")
	}
	aad, err := rowBoundAAD("icloud-api/app-password/v2", accountID)
	if err != nil {
		return "", err
	}
	return c.decryptCached("app2", aad, ct)
}

// EncryptReceiverPassword binds a mail_receivers password ciphertext to receiverID.
func (c *Cipher) EncryptReceiverPassword(receiverID int64, plaintext string) (string, error) {
	if receiverID < 1 {
		return "", errors.New("收件箱 ID 必须是正整数")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	aad, err := rowBoundAAD("icloud-api/mail-receiver-password/v2", receiverID)
	if err != nil {
		return "", err
	}
	return c.encrypt("mrp2", aad, plaintext)
}

// DecryptReceiverPassword authenticates an mrp2 row-bound password or falls back
// to legacy v1 unbound material during migration.
func (c *Cipher) DecryptReceiverPassword(receiverID int64, ct string) (string, error) {
	if receiverID < 1 {
		return "", errors.New("收件箱 ID 必须是正整数")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "mrp2":
		aad, err := rowBoundAAD("icloud-api/mail-receiver-password/v2", receiverID)
		if err != nil {
			return "", err
		}
		return c.decryptCached("mrp2", aad, ct)
	case "v1":
		return c.Decrypt(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptAccountProxyValue binds an account proxy configuration column ("endpoint" or "upstream") to accountID.
func (c *Cipher) EncryptAccountProxyValue(accountID int64, field, plaintext string) (string, error) {
	if accountID < 1 || (field != "endpoint" && field != "upstream") {
		return "", errors.New("代理配置绑定参数无效")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	aad, err := rowBoundAAD("icloud-api/account-proxy/v2", accountID, field)
	if err != nil {
		return "", err
	}
	return c.encrypt("apc2", aad, plaintext)
}

// DecryptAccountProxyValue authenticates an apc2 row-bound proxy field or falls back to legacy v1.
func (c *Cipher) DecryptAccountProxyValue(accountID int64, field, ct string) (string, error) {
	if accountID < 1 || (field != "endpoint" && field != "upstream") {
		return "", errors.New("代理配置绑定参数无效")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "apc2":
		aad, err := rowBoundAAD("icloud-api/account-proxy/v2", accountID, field)
		if err != nil {
			return "", err
		}
		return c.decryptCached("apc2", aad, ct)
	case "v1":
		return c.Decrypt(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptSystemProxyValue binds a global default proxy configuration column ("endpoint" or "upstream") to singleton row id=1.
func (c *Cipher) EncryptSystemProxyValue(field, plaintext string) (string, error) {
	if field != "endpoint" && field != "upstream" {
		return "", errors.New("系统代理配置绑定参数无效")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	aad, err := rowBoundAAD("icloud-api/system-proxy/v2", int64(1), field)
	if err != nil {
		return "", err
	}
	return c.encrypt("spc2", aad, plaintext)
}

// DecryptSystemProxyValue authenticates an spc2 singleton-bound system proxy field or falls back to legacy v1.
func (c *Cipher) DecryptSystemProxyValue(field, ct string) (string, error) {
	if field != "endpoint" && field != "upstream" {
		return "", errors.New("系统代理配置绑定参数无效")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "spc2":
		aad, err := rowBoundAAD("icloud-api/system-proxy/v2", int64(1), field)
		if err != nil {
			return "", err
		}
		return c.decryptCached("spc2", aad, ct)
	case "v1":
		return c.Decrypt(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptWebhookSecret binds a pool client webhook secret to trimmed clientID.
func (c *Cipher) EncryptWebhookSecret(clientID, plaintext string) (string, error) {
	trimmed := strings.TrimSpace(clientID)
	if trimmed == "" {
		return "", errors.New("客户端 ID 不能为空")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("v1", credentialAAD, plaintext)
	}
	aad, err := rowBoundAAD("icloud-api/webhook-secret/v2", trimmed)
	if err != nil {
		return "", err
	}
	return c.encrypt("whs2", aad, plaintext)
}

// DecryptWebhookSecret authenticates a whs2 client-bound webhook secret or falls back to legacy v1.
func (c *Cipher) DecryptWebhookSecret(clientID, ct string) (string, error) {
	trimmed := strings.TrimSpace(clientID)
	if trimmed == "" {
		return "", errors.New("客户端 ID 不能为空")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "whs2":
		aad, err := rowBoundAAD("icloud-api/webhook-secret/v2", trimmed)
		if err != nil {
			return "", err
		}
		return c.decrypt("whs2", aad, ct)
	case "v1":
		return c.Decrypt(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptPoolClientToken stores a recoverable project key bound to its client.
// The hash remains the authentication source; this envelope only supports an
// administrator copying the currently active key without rotating it.
func (c *Cipher) EncryptPoolClientToken(clientID, plaintext string) (string, error) {
	trimmed := strings.TrimSpace(clientID)
	if trimmed == "" || plaintext == "" {
		return "", errors.New("项目 Key 绑定参数无效")
	}
	aad, err := rowBoundAAD("icloud-api/pool-client-token/v2", trimmed)
	if err != nil {
		return "", err
	}
	return c.encrypt("pck2", aad, plaintext)
}

// DecryptPoolClientToken authenticates a project-key envelope bound to clientID.
func (c *Cipher) DecryptPoolClientToken(clientID, ct string) (string, error) {
	trimmed := strings.TrimSpace(clientID)
	if trimmed == "" {
		return "", errors.New("项目 ID 不能为空")
	}
	aad, err := rowBoundAAD("icloud-api/pool-client-token/v2", trimmed)
	if err != nil {
		return "", err
	}
	return c.decrypt("pck2", aad, ct)
}

// EncryptPendingAliasAPIKeyV2 binds a pending alias API key to aliasID.
func (c *Cipher) EncryptPendingAliasAPIKeyV2(aliasID int64, apiKey string) (string, error) {
	if aliasID < 1 || strings.TrimSpace(apiKey) == "" {
		return "", errors.New("待领取 API Key 绑定参数无效")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("ak1", pendingAliasAPIKeyAAD, apiKey)
	}
	aad, err := rowBoundAAD("icloud-api/pending-alias-api-key/v2", aliasID)
	if err != nil {
		return "", err
	}
	return c.encrypt("ak2", aad, apiKey)
}

// DecryptPendingAliasAPIKeyV2 authenticates an ak2 alias-bound pending API key or falls back to legacy ak1.
func (c *Cipher) DecryptPendingAliasAPIKeyV2(aliasID int64, ct string) (string, error) {
	if aliasID < 1 {
		return "", errors.New("隐私邮箱 ID 必须是正整数")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "ak2":
		aad, err := rowBoundAAD("icloud-api/pending-alias-api-key/v2", aliasID)
		if err != nil {
			return "", err
		}
		return c.decrypt("ak2", aad, ct)
	case "ak1":
		return c.DecryptPendingAliasAPIKey(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

// EncryptHMEIntentAPIKey binds a transient HME creation intent API key to accountID.
func (c *Cipher) EncryptHMEIntentAPIKey(accountID int64, apiKey string) (string, error) {
	if accountID < 1 || strings.TrimSpace(apiKey) == "" {
		return "", errors.New("创建意图 API Key 绑定参数无效")
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("ak1", pendingAliasAPIKeyAAD, apiKey)
	}
	aad, err := rowBoundAAD("icloud-api/hme-intent-api-key/v2", accountID)
	if err != nil {
		return "", err
	}
	return c.encrypt("ak2i", aad, apiKey)
}

// DecryptHMEIntentAPIKey authenticates an ak2i account-bound intent API key or falls back to legacy ak1.
func (c *Cipher) DecryptHMEIntentAPIKey(accountID int64, ct string) (string, error) {
	if accountID < 1 {
		return "", errors.New("账号 ID 必须是正整数")
	}
	version, _, ok := strings.Cut(ct, ".")
	if !ok {
		return "", errors.New("未知的凭据密文版本")
	}
	switch version {
	case "ak2i":
		aad, err := rowBoundAAD("icloud-api/hme-intent-api-key/v2", accountID)
		if err != nil {
			return "", err
		}
		return c.decrypt("ak2i", aad, ct)
	case "ak1":
		return c.DecryptPendingAliasAPIKey(ct)
	default:
		return "", errors.New("未知的凭据密文版本")
	}
}

func (c *Cipher) encrypt(version, aad, plaintext string) (string, error) {
	return c.encryptBytes(version, aad, []byte(plaintext))
}

func (c *Cipher) encryptBytes(version, aad string, plaintext []byte) (string, error) {
	if !c.ready() {
		return "", errKeyRingCiphertext
	}
	aead := c.aead
	prefix := version + "."
	if c.activeID != "" {
		aead = c.keys[c.activeID]
		aad = keyRingAAD(version, c.activeID, aad)
		prefix += c.activeID + "."
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("生成随机数: %w", err)
	}
	ciphertext := aead.Seal(nil, nonce, plaintext, []byte(aad))
	payload := append(nonce, ciphertext...)
	return prefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

func (c *Cipher) Decrypt(value string) (string, error) {
	return c.decryptCached("v1", credentialAAD, value)
}

func (c *Cipher) DecryptAppleSession(value string) (string, error) {
	return c.decrypt("as1", appleSessionAAD, value)
}

func (c *Cipher) DecryptPendingAliasAPIKey(value string) (string, error) {
	return c.decrypt("ak1", pendingAliasAPIKeyAAD, value)
}

// EncryptAliasCredentials binds one full credential bundle to its alias ID.
// Moving ciphertext between rows therefore fails authentication.
func (c *Cipher) EncryptAliasCredentials(aliasID int64, credentials domain.AliasCredentials) (string, error) {
	if aliasID < 1 {
		return "", errors.New("隐私邮箱 ID 必须是正整数")
	}
	if err := validateAliasCredentials(credentials); err != nil {
		return "", err
	}
	payload, err := json.Marshal(credentials)
	if err != nil {
		return "", fmt.Errorf("编码隐私邮箱凭证: %w", err)
	}
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompat("mc1", aliasCredentialsAAD+strconv.FormatInt(aliasID, 10), string(payload))
	}
	aad, err := rowBoundAAD("icloud-api/alias-credentials/v2", aliasID)
	if err != nil {
		return "", err
	}
	return c.encrypt("mc2", aad, string(payload))
}

func (c *Cipher) DecryptAliasCredentials(aliasID int64, value string) (domain.AliasCredentials, error) {
	if aliasID < 1 {
		return domain.AliasCredentials{}, errors.New("隐私邮箱 ID 必须是正整数")
	}
	version, _, ok := strings.Cut(value, ".")
	if !ok {
		return domain.AliasCredentials{}, errors.New("未知的凭据密文版本")
	}
	var (
		payload string
		err     error
	)
	switch version {
	case "mc2":
		aad, aadErr := rowBoundAAD("icloud-api/alias-credentials/v2", aliasID)
		if aadErr != nil {
			return domain.AliasCredentials{}, aadErr
		}
		payload, err = c.decrypt("mc2", aad, value)
	case "mc1":
		payload, err = c.decrypt("mc1", aliasCredentialsAAD+strconv.FormatInt(aliasID, 10), value)
	default:
		return domain.AliasCredentials{}, errors.New("未知的凭据密文版本")
	}
	if err != nil {
		return domain.AliasCredentials{}, err
	}
	var credentials domain.AliasCredentials
	if err := json.Unmarshal([]byte(payload), &credentials); err != nil {
		return domain.AliasCredentials{}, errors.New("隐私邮箱凭证格式错误")
	}
	if err := validateAliasCredentials(credentials); err != nil {
		return domain.AliasCredentials{}, err
	}
	return credentials, nil
}

func validateAliasCredentials(credentials domain.AliasCredentials) error {
	values := []string{credentials.APIKey, credentials.IMAPPassword, credentials.ClientID, credentials.RefreshToken}
	for _, value := range values {
		if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, " \t\r\n") {
			return errors.New("隐私邮箱凭证不完整或格式错误")
		}
	}
	if !validGeneratedToken(credentials.APIKey, "icm_", 32) ||
		!validGeneratedToken(credentials.IMAPPassword, "imp_", 32) ||
		!validGeneratedToken(credentials.ClientID, "icl_", 18) ||
		!validGeneratedToken(credentials.RefreshToken, "icr_", 32) {
		return errors.New("隐私邮箱凭证格式错误")
	}
	return nil
}

func validGeneratedToken(value, prefix string, byteLength int) bool {
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(value[len(prefix):])
	return err == nil && len(decoded) == byteLength
}

func NewAliasCredentials() (domain.AliasCredentials, error) {
	apiKey, err := RandomToken(32)
	if err != nil {
		return domain.AliasCredentials{}, fmt.Errorf("生成 API Key: %w", err)
	}
	password, err := RandomToken(32)
	if err != nil {
		return domain.AliasCredentials{}, fmt.Errorf("生成 IMAP 密码: %w", err)
	}
	clientID, err := RandomToken(18)
	if err != nil {
		return domain.AliasCredentials{}, fmt.Errorf("生成 client ID: %w", err)
	}
	refreshToken, err := RandomToken(32)
	if err != nil {
		return domain.AliasCredentials{}, fmt.Errorf("生成刷新令牌: %w", err)
	}
	return domain.AliasCredentials{
		APIKey:       "icm_" + apiKey,
		IMAPPassword: "imp_" + password,
		ClientID:     "icl_" + clientID,
		RefreshToken: "icr_" + refreshToken,
	}, nil
}

func NewAliasCredentialMaterial(c *Cipher, aliasID, version int64) (domain.AliasCredentials, domain.AliasCredentialMaterial, error) {
	if c == nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, errors.New("凭据加密器不可用")
	}
	if version < 1 {
		version = 1
	}
	credentials, err := NewAliasCredentials()
	if err != nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, err
	}
	ciphertext, err := c.EncryptAliasCredentials(aliasID, credentials)
	if err != nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, err
	}
	material := domain.AliasCredentialMaterial{
		Ciphertext:       ciphertext,
		APIKeyHash:       HashToken(credentials.APIKey),
		APIKeyPrefix:     credentials.APIKey[:12],
		IMAPPasswordHash: HashToken(credentials.IMAPPassword),
		OAuthClientID:    credentials.ClientID,
		RefreshTokenHash: HashToken(credentials.RefreshToken),
		Version:          version,
	}
	return credentials, material, nil
}

// NewAliasCredentialMaterialWithAPIKey issues the non-legacy portion of a
// credential bundle while retaining an already published API Key. This is
// used only when a pending legacy key can still be decrypted during upgrade.
func NewAliasCredentialMaterialWithAPIKey(c *Cipher, aliasID, version int64, apiKey string) (domain.AliasCredentials, domain.AliasCredentialMaterial, error) {
	if c == nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, errors.New("凭据加密器不可用")
	}
	if !validGeneratedToken(apiKey, "icm_", 32) {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, errors.New("API Key 格式错误")
	}
	if version < 1 {
		version = 1
	}
	credentials, err := NewAliasCredentials()
	if err != nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, err
	}
	credentials.APIKey = apiKey
	ciphertext, err := c.EncryptAliasCredentials(aliasID, credentials)
	if err != nil {
		return domain.AliasCredentials{}, domain.AliasCredentialMaterial{}, err
	}
	return credentials, domain.AliasCredentialMaterial{
		Ciphertext:       ciphertext,
		APIKeyHash:       HashToken(apiKey),
		APIKeyPrefix:     apiKey[:12],
		IMAPPasswordHash: HashToken(credentials.IMAPPassword),
		OAuthClientID:    credentials.ClientID,
		RefreshTokenHash: HashToken(credentials.RefreshToken),
		Version:          version,
	}, nil
}

func (c *Cipher) decrypt(expectedVersion, aad, value string) (string, error) {
	plaintext, err := c.decryptBytes(expectedVersion, aad, value)
	if err != nil {
		return "", err
	}
	defer clear(plaintext)
	return string(plaintext), nil
}

func (c *Cipher) decryptBytes(expectedVersion, aad, value string) ([]byte, error) {
	if !c.ready() {
		return nil, errKeyRingCiphertext
	}
	version, encoded, ok := strings.Cut(value, ".")
	if !ok || version != expectedVersion {
		return nil, errors.New("未知的凭据密文版本")
	}
	aead := c.aead
	if id, payload, keyed := strings.Cut(encoded, "."); keyed {
		if !validKeyID(id) {
			return nil, errKeyRingCiphertext
		}
		if c.keys != nil {
			aead = c.keys[id]
		} else if id != PrimaryKeyID {
			aead = nil
		}
		if aead == nil {
			return nil, errKeyRingCiphertext
		}
		encoded = payload
		aad = keyRingAAD(version, id, aad)
	} else if aead == nil {
		return nil, ErrPrimaryKeyRetired
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, errors.New("凭据密文格式错误")
	}
	if len(payload) < aead.NonceSize()+aead.Overhead() {
		return nil, errors.New("凭据密文长度错误")
	}
	nonce := payload[:aead.NonceSize()]
	ciphertext := payload[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, []byte(aad))
	if err != nil {
		return nil, errors.New("凭据解密失败，请检查主密钥")
	}
	return plaintext, nil
}

func LoadMasterKey(path string) ([]byte, error) {
	if value := strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY")); value != "" {
		return decodeKey(value)
	}
	return readMasterKey(path)
}

func LoadOrCreateMasterKey(path string) ([]byte, bool, error) {
	if value := strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY")); value != "" {
		key, err := decodeKey(value)
		return key, false, err
	}
	if key, err := readMasterKey(path); err == nil {
		return key, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, false, fmt.Errorf("生成主密钥: %w", err)
	}
	created, err := publishMasterKey(path, key)
	if err != nil {
		return nil, false, err
	}
	if !created {
		persisted, err := readMasterKey(path)
		if err != nil {
			return nil, false, err
		}
		return persisted, false, nil
	}
	return key, true, nil
}

func readMasterKey(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取主密钥文件: %w", err)
	}
	key, err := decodeKey(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("解析主密钥文件: %w", err)
	}
	return key, nil
}

func publishMasterKey(path string, key []byte) (bool, error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return false, fmt.Errorf("创建主密钥目录: %w", err)
	}
	if directory != "." {
		if err := os.Chmod(directory, 0o700); err != nil {
			return false, fmt.Errorf("设置主密钥目录权限: %w", err)
		}
	}

	temporary, err := os.CreateTemp(directory, ".master-key-*.tmp")
	if err != nil {
		return false, fmt.Errorf("创建主密钥临时文件: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return false, fmt.Errorf("设置主密钥文件权限: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	if _, err := temporary.WriteString(encoded); err != nil {
		temporary.Close()
		return false, fmt.Errorf("写入主密钥临时文件: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return false, fmt.Errorf("同步主密钥临时文件: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return false, fmt.Errorf("关闭主密钥临时文件: %w", err)
	}
	if err := os.Link(temporaryPath, path); err != nil {
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode().IsRegular() {
			return false, nil
		}
		return false, fmt.Errorf("发布主密钥文件: %w", err)
	}
	return true, nil
}

func decodeKey(value string) ([]byte, error) {
	decoders := []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString,
		base64.RawStdEncoding.DecodeString,
		base64.RawURLEncoding.DecodeString,
		hex.DecodeString,
	}
	for _, decode := range decoders {
		if key, err := decode(value); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	return nil, errors.New("ICLOUD_API_MASTER_KEY 必须是 32 字节的 Base64 或十六进制值")
}

func RandomToken(byteLength int) (string, error) {
	value := make([]byte, byteLength)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}

// NewAPIKey creates the legacy administrator-visible API key material. The
// raw value is returned exactly once; persistence stores only its hash and an
// encrypted copy for the pending auto-creation delivery queue.
func NewAPIKey() (raw string, hash []byte, prefix string, err error) {
	secret, err := RandomToken(32)
	if err != nil {
		return "", nil, "", err
	}
	raw = "icm_" + secret
	return raw, HashToken(raw), raw[:12], nil
}

func (c *Cipher) signingKeyID() string {
	if !c.ready() {
		return ""
	}
	if c.shouldWriteLegacyCompat() && c.hasPrimary {
		return ""
	}
	if c.activeID != "" {
		return c.activeID
	}
	if c.RejectUnkeyedTokens() {
		return PrimaryKeyID
	}
	return ""
}

func (c *Cipher) directLinkKeyForID(kid string) ([sha256.Size]byte, bool) {
	if !c.ready() || !validKeyID(kid) {
		return [sha256.Size]byte{}, false
	}
	if c.directLinkKeys != nil {
		key, ok := c.directLinkKeys[kid]
		return key, ok
	}
	if kid == PrimaryKeyID && c.hasPrimary {
		return c.directLinkKey, true
	}
	return [sha256.Size]byte{}, false
}

func (c *Cipher) accessTokenKeyForID(kid string) ([sha256.Size]byte, bool) {
	if !c.ready() || !validKeyID(kid) {
		return [sha256.Size]byte{}, false
	}
	if c.accessTokenKeys != nil {
		key, ok := c.accessTokenKeys[kid]
		return key, ok
	}
	if kid == PrimaryKeyID && c.hasPrimary {
		return c.accessTokenKey, true
	}
	return [sha256.Size]byte{}, false
}

// DirectLinkToken preserves the original v1 URL credential for legacy
// aliases. New v2 callers must use RecentMailToken or OTPToken so a token
// disclosed for one route cannot authorize the other route.
func (c *Cipher) DirectLinkToken(aliasID int64, apiKeyHash []byte) (string, error) {
	return c.directLinkToken(aliasID, apiKeyHash, directLinkTokenVersion, directLinkTokenContext)
}

// RecentMailToken derives a v2 URL credential that can authorize only the
// consuming recent-mail route.
func (c *Cipher) RecentMailToken(aliasID int64, apiKeyHash []byte) (string, error) {
	return c.directLinkToken(aliasID, apiKeyHash, recentMailTokenVersion, recentMailTokenContext)
}

// OTPToken derives a v2 URL credential that can authorize only the repeatable
// OTP-history route.
func (c *Cipher) OTPToken(aliasID int64, apiKeyHash []byte) (string, error) {
	return c.directLinkToken(aliasID, apiKeyHash, otpTokenVersion, otpTokenContext)
}

func computeKeyedDirectLinkMAC(key [sha256.Size]byte, context string, header, apiKeyHash []byte) [directLinkTokenMACSize]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(tokenKeyIDDomainContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(context))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(header)
	_, _ = mac.Write(apiKeyHash)
	var tag [directLinkTokenMACSize]byte
	copy(tag[:], mac.Sum(nil)[:directLinkTokenMACSize])
	return tag
}

func computeLegacyDirectLinkMAC(key [sha256.Size]byte, context string, header, apiKeyHash []byte) [directLinkTokenMACSize]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(context))
	_, _ = mac.Write(header)
	_, _ = mac.Write(apiKeyHash)
	var tag [directLinkTokenMACSize]byte
	copy(tag[:], mac.Sum(nil)[:directLinkTokenMACSize])
	return tag
}

func (c *Cipher) directLinkToken(aliasID int64, apiKeyHash []byte, version byte, context string) (string, error) {
	if !c.ready() {
		return "", errors.New("直达链接签名器不可用")
	}
	if aliasID < 1 {
		return "", errors.New("隐私邮箱 ID 必须是正整数")
	}
	if len(apiKeyHash) != sha256.Size {
		return "", errors.New("API Key 哈希必须是 32 字节")
	}

	if kid := c.signingKeyID(); kid != "" {
		dk, ok := c.directLinkKeyForID(kid)
		if !ok {
			return "", errors.New("直达链接签名密钥不可用")
		}
		headerLen := 13 + len(kid)
		payload := make([]byte, headerLen+directLinkTokenMACSize)
		copy(payload[:len(directLinkTokenMagic)], directLinkTokenMagic[:])
		payload[3] = version | directLinkTokenKeyedFlag
		payload[4] = byte(len(kid))
		copy(payload[5:5+len(kid)], kid)
		binary.BigEndian.PutUint64(payload[5+len(kid):headerLen], uint64(aliasID))
		tag := computeKeyedDirectLinkMAC(dk, context, payload[:headerLen], apiKeyHash)
		copy(payload[headerLen:], tag[:])
		return directLinkTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
	}

	payload := make([]byte, directLinkTokenSize)
	copy(payload[:len(directLinkTokenMagic)], directLinkTokenMagic[:])
	payload[len(directLinkTokenMagic)] = version
	binary.BigEndian.PutUint64(payload[4:directLinkTokenHeaderSize], uint64(aliasID))
	tag := computeLegacyDirectLinkMAC(c.directLinkKey, context, payload[:directLinkTokenHeaderSize], apiKeyHash)
	copy(payload[directLinkTokenHeaderSize:], tag[:])

	return directLinkTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

// DirectLinkTokenAliasID recognizes only the legacy v1 direct-link envelope
// and returns its untrusted alias ID. Call VerifyDirectLinkToken with the
// current stored API key hash before accepting the credential.
func DirectLinkTokenAliasID(token string) (int64, bool) {
	return directLinkTokenAliasID(token, directLinkTokenVersion)
}

// RecentMailTokenAliasID recognizes only a recent-mail-purpose token and
// returns its untrusted alias ID.
func RecentMailTokenAliasID(token string) (int64, bool) {
	return directLinkTokenAliasID(token, recentMailTokenVersion)
}

// OTPTokenAliasID recognizes only an OTP-purpose token and returns its
// untrusted alias ID.
func OTPTokenAliasID(token string) (int64, bool) {
	return directLinkTokenAliasID(token, otpTokenVersion)
}

func directLinkTokenAliasID(token string, version byte) (int64, bool) {
	parsedVersion, _, _, aliasID, _, _, ok := parseDirectLinkToken(token)
	if !ok || parsedVersion != version {
		return 0, false
	}
	return aliasID, true
}

// VerifyDirectLinkToken authenticates a parsed token against the alias's
// current API key hash using a constant-time MAC comparison.
func (c *Cipher) VerifyDirectLinkToken(token string, aliasID int64, apiKeyHash []byte) bool {
	return c.verifyDirectLinkToken(token, aliasID, apiKeyHash, directLinkTokenVersion, directLinkTokenContext)
}

// VerifyRecentMailToken authenticates a recent-mail-purpose token against the
// alias's current API key hash.
func (c *Cipher) VerifyRecentMailToken(token string, aliasID int64, apiKeyHash []byte) bool {
	return c.verifyDirectLinkToken(token, aliasID, apiKeyHash, recentMailTokenVersion, recentMailTokenContext)
}

// VerifyOTPToken authenticates an OTP-purpose token against the alias's
// current API key hash.
func (c *Cipher) VerifyOTPToken(token string, aliasID int64, apiKeyHash []byte) bool {
	return c.verifyDirectLinkToken(token, aliasID, apiKeyHash, otpTokenVersion, otpTokenContext)
}

func (c *Cipher) verifyDirectLinkToken(
	token string,
	aliasID int64,
	apiKeyHash []byte,
	version byte,
	context string,
) bool {
	parsedVersion, kid, keyed, parsedID, header, gotMAC, ok := parseDirectLinkToken(token)
	if !ok || !c.ready() || parsedVersion != version || parsedID != aliasID || len(apiKeyHash) != sha256.Size {
		return false
	}
	if keyed {
		dk, exists := c.directLinkKeyForID(kid)
		if !exists {
			return false
		}
		expected := computeKeyedDirectLinkMAC(dk, context, header, apiKeyHash)
		return hmac.Equal(gotMAC, expected[:])
	}
	if c.RejectUnkeyedTokens() || !c.hasPrimary {
		return false
	}
	expected := computeLegacyDirectLinkMAC(c.directLinkKey, context, header, apiKeyHash)
	return hmac.Equal(gotMAC, expected[:])
}

func computeKeyedAccessTokenMAC(key [sha256.Size]byte, header, refreshTokenHash []byte) [sha256.Size]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(tokenKeyIDDomainContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(accessTokenContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(header)
	_, _ = mac.Write(refreshTokenHash)
	var tag [sha256.Size]byte
	copy(tag[:], mac.Sum(nil))
	return tag
}

func computeLegacyAccessTokenMAC(key [sha256.Size]byte, header, refreshTokenHash []byte) [sha256.Size]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(accessTokenContext))
	_, _ = mac.Write(header)
	_, _ = mac.Write(refreshTokenHash)
	var tag [sha256.Size]byte
	copy(tag[:], mac.Sum(nil))
	return tag
}

// IssueAliasAccessToken creates a short-lived opaque bearer token for IMAP
// XOAUTH2. The MAC is bound to the current refresh-token hash and credential
// version, so a bundle rotation invalidates every outstanding access token.
func (c *Cipher) IssueAliasAccessToken(
	aliasID, credentialVersion int64,
	refreshTokenHash []byte,
	expiresAt time.Time,
) (string, error) {
	if !c.ready() || aliasID < 1 || credentialVersion < 1 || len(refreshTokenHash) != sha256.Size {
		return "", errors.New("访问令牌凭据无效")
	}
	if expiresAt.IsZero() || expiresAt.Unix() <= 0 {
		return "", errors.New("访问令牌过期时间无效")
	}
	if kid := c.signingKeyID(); kid != "" {
		ak, ok := c.accessTokenKeyForID(kid)
		if !ok {
			return "", errors.New("访问令牌签名密钥不可用")
		}
		headerLen := accessTokenHeaderBaseV2 + len(kid)
		payload := make([]byte, headerLen+sha256.Size)
		payload[0] = accessTokenVersionV2
		payload[1] = byte(len(kid))
		copy(payload[2:2+len(kid)], kid)
		binary.BigEndian.PutUint64(payload[2+len(kid):10+len(kid)], uint64(aliasID))
		binary.BigEndian.PutUint64(payload[10+len(kid):18+len(kid)], uint64(credentialVersion))
		binary.BigEndian.PutUint64(payload[18+len(kid):headerLen], uint64(expiresAt.Unix()))
		tag := computeKeyedAccessTokenMAC(ak, payload[:headerLen], refreshTokenHash)
		copy(payload[headerLen:], tag[:])
		return accessTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
	}
	payload := make([]byte, accessTokenSize)
	payload[0] = accessTokenVersion
	binary.BigEndian.PutUint64(payload[1:9], uint64(aliasID))
	binary.BigEndian.PutUint64(payload[9:17], uint64(credentialVersion))
	binary.BigEndian.PutUint64(payload[17:25], uint64(expiresAt.Unix()))
	tag := computeLegacyAccessTokenMAC(c.accessTokenKey, payload[:accessTokenHeaderSize], refreshTokenHash)
	copy(payload[accessTokenHeaderSize:], tag[:])
	return accessTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

func (c *Cipher) VerifyAliasAccessToken(
	token string,
	aliasID, credentialVersion int64,
	refreshTokenHash []byte,
	now time.Time,
) bool {
	kid, keyed, parsedAliasID, parsedVersion, expiresAt, header, gotMAC, ok := parseAliasAccessToken(token)
	if !ok || !c.ready() || parsedAliasID != aliasID || parsedVersion != credentialVersion ||
		len(refreshTokenHash) != sha256.Size || !now.UTC().Before(expiresAt) {
		return false
	}
	if keyed {
		ak, exists := c.accessTokenKeyForID(kid)
		if !exists {
			return false
		}
		expected := computeKeyedAccessTokenMAC(ak, header, refreshTokenHash)
		return hmac.Equal(gotMAC, expected[:])
	}
	if c.RejectUnkeyedTokens() || !c.hasPrimary {
		return false
	}
	expected := computeLegacyAccessTokenMAC(c.accessTokenKey, header, refreshTokenHash)
	return hmac.Equal(gotMAC, expected[:])
}

func parseAliasAccessToken(token string) (
	kid string,
	keyed bool,
	aliasID, credentialVersion int64,
	expiresAt time.Time,
	header, mac []byte,
	ok bool,
) {
	if !strings.HasPrefix(token, accessTokenPrefix) || len(token) > 220 {
		return "", false, 0, 0, time.Time{}, nil, nil, false
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(token[len(accessTokenPrefix):])
	if err != nil || len(payload) < accessTokenSize {
		return "", false, 0, 0, time.Time{}, nil, nil, false
	}
	var rawAliasID, rawVersion, rawExpiry uint64
	switch payload[0] {
	case accessTokenVersion:
		if len(payload) != accessTokenSize {
			return "", false, 0, 0, time.Time{}, nil, nil, false
		}
		rawAliasID = binary.BigEndian.Uint64(payload[1:9])
		rawVersion = binary.BigEndian.Uint64(payload[9:17])
		rawExpiry = binary.BigEndian.Uint64(payload[17:25])
		header = payload[:accessTokenHeaderSize]
		mac = payload[accessTokenHeaderSize:]
	case accessTokenVersionV2:
		if len(payload) < accessTokenHeaderBaseV2+1+sha256.Size {
			return "", false, 0, 0, time.Time{}, nil, nil, false
		}
		kidLen := int(payload[1])
		headerLen := accessTokenHeaderBaseV2 + kidLen
		if kidLen < 1 || kidLen > maxKeyIDBytes || len(payload) != headerLen+sha256.Size {
			return "", false, 0, 0, time.Time{}, nil, nil, false
		}
		kid = string(payload[2 : 2+kidLen])
		if !validKeyID(kid) {
			return "", false, 0, 0, time.Time{}, nil, nil, false
		}
		keyed = true
		rawAliasID = binary.BigEndian.Uint64(payload[2+kidLen : 10+kidLen])
		rawVersion = binary.BigEndian.Uint64(payload[10+kidLen : 18+kidLen])
		rawExpiry = binary.BigEndian.Uint64(payload[18+kidLen : headerLen])
		header = payload[:headerLen]
		mac = payload[headerLen:]
	default:
		return "", false, 0, 0, time.Time{}, nil, nil, false
	}
	if rawAliasID == 0 || rawAliasID > uint64(^uint64(0)>>1) ||
		rawVersion == 0 || rawVersion > uint64(^uint64(0)>>1) ||
		rawExpiry == 0 || rawExpiry > uint64(^uint64(0)>>1) {
		return "", false, 0, 0, time.Time{}, nil, nil, false
	}
	return kid, keyed, int64(rawAliasID), int64(rawVersion), time.Unix(int64(rawExpiry), 0).UTC(), header, mac, true
}

func validDirectLinkPurposeVersion(version byte) bool {
	return version == directLinkTokenVersion ||
		version == recentMailTokenVersion ||
		version == otpTokenVersion ||
		version == inboxTokenVersion
}

func parseDirectLinkToken(token string) (
	version byte,
	kid string,
	keyed bool,
	aliasID int64,
	header, mac []byte,
	ok bool,
) {
	if !strings.HasPrefix(token, directLinkTokenPrefix) ||
		len(token) < len(directLinkTokenPrefix)+43 ||
		len(token) > 180 {
		return 0, "", false, 0, nil, nil, false
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(token[len(directLinkTokenPrefix):])
	if err != nil || len(payload) < directLinkTokenSize ||
		subtle.ConstantTimeCompare(payload[:len(directLinkTokenMagic)], directLinkTokenMagic[:]) != 1 {
		return 0, "", false, 0, nil, nil, false
	}
	var encodedID uint64
	if payload[3]&directLinkTokenKeyedFlag != 0 {
		version = payload[3] &^ directLinkTokenKeyedFlag
		if !validDirectLinkPurposeVersion(version) || len(payload) < 13+1+directLinkTokenMACSize {
			return 0, "", false, 0, nil, nil, false
		}
		kidLen := int(payload[4])
		headerLen := 13 + kidLen
		if kidLen < 1 || kidLen > maxKeyIDBytes || len(payload) != headerLen+directLinkTokenMACSize {
			return 0, "", false, 0, nil, nil, false
		}
		kid = string(payload[5 : 5+kidLen])
		if !validKeyID(kid) {
			return 0, "", false, 0, nil, nil, false
		}
		keyed = true
		encodedID = binary.BigEndian.Uint64(payload[5+kidLen : headerLen])
		header = payload[:headerLen]
		mac = payload[headerLen:]
	} else {
		version = payload[3]
		if !validDirectLinkPurposeVersion(version) || len(payload) != directLinkTokenSize {
			return 0, "", false, 0, nil, nil, false
		}
		encodedID = binary.BigEndian.Uint64(payload[4:directLinkTokenHeaderSize])
		header = payload[:directLinkTokenHeaderSize]
		mac = payload[directLinkTokenHeaderSize:]
	}
	id := int64(encodedID)
	if id < 1 || uint64(id) != encodedID {
		return 0, "", false, 0, nil, nil, false
	}
	return version, kid, keyed, id, header, mac, true
}

// InspectDerivedToken parses untrusted metadata from a derived icm_, icp_, or ica_ token.
// Kind is one of "direct_link", "recent_mail", "otp", "inbox", "project_otp", or "alias_access".
func InspectDerivedToken(token string) (kind, kid string, keyed bool, ok bool) {
	if ver, parsedKID, isKeyed, _, _, _, valid := parseDirectLinkToken(token); valid {
		switch ver {
		case directLinkTokenVersion:
			return "direct_link", parsedKID, isKeyed, true
		case recentMailTokenVersion:
			return "recent_mail", parsedKID, isKeyed, true
		case otpTokenVersion:
			return "otp", parsedKID, isKeyed, true
		case inboxTokenVersion:
			return "inbox", parsedKID, isKeyed, true
		}
	}
	if parsedKID, isKeyed, _, _, _, _, valid := parseProjectOTPToken(token); valid {
		return "project_otp", parsedKID, isKeyed, true
	}
	if parsedKID, isKeyed, _, _, _, _, _, valid := parseAliasAccessToken(token); valid {
		return "alias_access", parsedKID, isKeyed, true
	}
	return "", "", false, false
}

func (c *Cipher) InspectDerivedToken(token string) (kind, kid string, keyed bool, ok bool) {
	return InspectDerivedToken(token)
}

func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func HashEqual(left, right []byte) bool {
	return len(left) == len(right) && subtle.ConstantTimeCompare(left, right) == 1
}

func RandomPassword() (string, error) {
	value, err := RandomToken(18)
	if err != nil {
		return "", err
	}
	return value, nil
}
