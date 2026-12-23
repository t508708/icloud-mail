package secure

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
)

const (
	inboxTokenContext        = "icloud-api/direct-link/token/inbox/v1"
	inboxTokenVersion        = byte(4)
	projectOTPTokenContext   = "icloud-api/direct-link/token/project-otp/v1"
	projectOTPTokenPrefix    = "icp_"
	projectOTPTokenVersion   = byte(1)
	projectOTPTokenVersionV2 = byte(2)
	projectOTPMACBytes       = 20
	maxProjectClientIDLen    = 128
	maxProjectOTPTokenLen    = 420
)

var projectOTPTokenMagic = [3]byte{'p', 'o', 't'}

// InboxToken derives a read-only URL credential scoped strictly to viewing
// recent messages of one alias. Rotating the alias API key revokes it.
func (c *Cipher) InboxToken(aliasID int64, apiKeyHash []byte) (string, error) {
	return c.directLinkToken(aliasID, apiKeyHash, inboxTokenVersion, inboxTokenContext)
}

// InboxTokenAliasID parses an untrusted alias ID from an inbox share token.
func InboxTokenAliasID(token string) (int64, bool) {
	return directLinkTokenAliasID(token, inboxTokenVersion)
}

// VerifyInboxToken authenticates a read-only inbox share token against the
// alias's current API key hash.
func (c *Cipher) VerifyInboxToken(token string, aliasID int64, apiKeyHash []byte) bool {
	return c.verifyDirectLinkToken(token, aliasID, apiKeyHash, inboxTokenVersion, inboxTokenContext)
}

func computeKeyedProjectOTPMAC(key [sha256.Size]byte, header, apiKeyHash []byte) [projectOTPMACBytes]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(tokenKeyIDDomainContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(projectOTPTokenContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(header)
	_, _ = mac.Write(apiKeyHash)
	var tag [projectOTPMACBytes]byte
	copy(tag[:], mac.Sum(nil)[:projectOTPMACBytes])
	return tag
}

func computeLegacyProjectOTPMAC(key [sha256.Size]byte, header, apiKeyHash []byte) [projectOTPMACBytes]byte {
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write([]byte(projectOTPTokenContext))
	_, _ = mac.Write(header)
	_, _ = mac.Write(apiKeyHash)
	var tag [projectOTPMACBytes]byte
	copy(tag[:], mac.Sum(nil)[:projectOTPMACBytes])
	return tag
}

// ProjectOTPToken derives a project-bound URL credential for /api/v1/otp.
// Unlinking or disabling the project revokes this token without rotating the
// underlying alias credentials used by other projects.
func (c *Cipher) ProjectOTPToken(aliasID int64, apiKeyHash []byte, clientID string) (string, error) {
	if !c.ready() {
		return "", errors.New("项目取码令牌签名器不可用")
	}
	if aliasID < 1 {
		return "", errors.New("隐私邮箱 ID 必须是正整数")
	}
	if len(apiKeyHash) != sha256.Size {
		return "", errors.New("API Key 哈希必须是 32 字节")
	}
	clientID = strings.TrimSpace(clientID)
	if clientID == "" || len(clientID) > maxProjectClientIDLen {
		return "", errors.New("项目标识长度无效")
	}

	if kid := c.signingKeyID(); kid != "" {
		dk, ok := c.directLinkKeyForID(kid)
		if !ok {
			return "", errors.New("项目取码令牌签名密钥不可用")
		}
		headerLen := 14 + len(kid) + len(clientID)
		payload := make([]byte, headerLen+projectOTPMACBytes)
		copy(payload[:3], projectOTPTokenMagic[:])
		payload[3] = projectOTPTokenVersionV2
		payload[4] = byte(len(kid))
		copy(payload[5:5+len(kid)], kid)
		binary.BigEndian.PutUint64(payload[5+len(kid):13+len(kid)], uint64(aliasID))
		payload[13+len(kid)] = byte(len(clientID))
		copy(payload[14+len(kid):headerLen], clientID)
		tag := computeKeyedProjectOTPMAC(dk, payload[:headerLen], apiKeyHash)
		copy(payload[headerLen:], tag[:])
		return projectOTPTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
	}

	headerLen := 3 + 1 + 8 + 1 + len(clientID)
	payload := make([]byte, headerLen+projectOTPMACBytes)
	copy(payload[:3], projectOTPTokenMagic[:])
	payload[3] = projectOTPTokenVersion
	binary.BigEndian.PutUint64(payload[4:12], uint64(aliasID))
	payload[12] = byte(len(clientID))
	copy(payload[13:headerLen], clientID)

	tag := computeLegacyProjectOTPMAC(c.directLinkKey, payload[:headerLen], apiKeyHash)
	copy(payload[headerLen:], tag[:])

	return projectOTPTokenPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

// ProjectOTPTokenIdentity extracts the untrusted alias ID and pool client ID
// from a project-scoped OTP token. Call VerifyProjectOTPToken before trusting.
func ProjectOTPTokenIdentity(token string) (aliasID int64, clientID string, ok bool) {
	_, _, aliasID, clientID, _, _, ok = parseProjectOTPToken(token)
	return aliasID, clientID, ok
}

// VerifyProjectOTPToken authenticates a project-scoped OTP token against both
// the alias's current API key hash and the pool client ID.
func (c *Cipher) VerifyProjectOTPToken(token string, aliasID int64, apiKeyHash []byte, clientID string) bool {
	kid, keyed, parsedAliasID, parsedClientID, header, gotMAC, ok := parseProjectOTPToken(token)
	if !ok || !c.ready() || len(apiKeyHash) != sha256.Size ||
		parsedAliasID != aliasID || parsedClientID != strings.TrimSpace(clientID) {
		return false
	}
	if keyed {
		dk, exists := c.directLinkKeyForID(kid)
		if !exists {
			return false
		}
		expected := computeKeyedProjectOTPMAC(dk, header, apiKeyHash)
		return hmac.Equal(gotMAC, expected[:])
	}
	if c.RejectUnkeyedTokens() || !c.hasPrimary {
		return false
	}
	expected := computeLegacyProjectOTPMAC(c.directLinkKey, header, apiKeyHash)
	return hmac.Equal(gotMAC, expected[:])
}

func parseProjectOTPToken(token string) (
	kid string,
	keyed bool,
	aliasID int64,
	clientID string,
	header, mac []byte,
	ok bool,
) {
	if !strings.HasPrefix(token, projectOTPTokenPrefix) || len(token) > maxProjectOTPTokenLen {
		return "", false, 0, "", nil, nil, false
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(token[len(projectOTPTokenPrefix):])
	if err != nil || len(payload) < 13+1+projectOTPMACBytes ||
		subtle.ConstantTimeCompare(payload[:3], projectOTPTokenMagic[:]) != 1 {
		return "", false, 0, "", nil, nil, false
	}
	var encodedID uint64
	switch payload[3] {
	case projectOTPTokenVersion:
		clientLen := int(payload[12])
		headerLen := 13 + clientLen
		if clientLen < 1 || clientLen > maxProjectClientIDLen || len(payload) != headerLen+projectOTPMACBytes {
			return "", false, 0, "", nil, nil, false
		}
		encodedID = binary.BigEndian.Uint64(payload[4:12])
		clientID = string(payload[13:headerLen])
		header = payload[:headerLen]
		mac = payload[headerLen:]
	case projectOTPTokenVersionV2:
		if len(payload) < 14+1+1+projectOTPMACBytes {
			return "", false, 0, "", nil, nil, false
		}
		kidLen := int(payload[4])
		if kidLen < 1 || kidLen > maxKeyIDBytes || len(payload) < 14+kidLen+1+projectOTPMACBytes {
			return "", false, 0, "", nil, nil, false
		}
		kid = string(payload[5 : 5+kidLen])
		if !validKeyID(kid) {
			return "", false, 0, "", nil, nil, false
		}
		keyed = true
		encodedID = binary.BigEndian.Uint64(payload[5+kidLen : 13+kidLen])
		clientLen := int(payload[13+kidLen])
		headerLen := 14 + kidLen + clientLen
		if clientLen < 1 || clientLen > maxProjectClientIDLen || len(payload) != headerLen+projectOTPMACBytes {
			return "", false, 0, "", nil, nil, false
		}
		clientID = string(payload[14+kidLen : headerLen])
		header = payload[:headerLen]
		mac = payload[headerLen:]
	default:
		return "", false, 0, "", nil, nil, false
	}
	id := int64(encodedID)
	if id < 1 || uint64(id) != encodedID || strings.TrimSpace(clientID) != clientID || clientID == "" {
		return "", false, 0, "", nil, nil, false
	}
	return kid, keyed, id, clientID, header, mac, true
}
