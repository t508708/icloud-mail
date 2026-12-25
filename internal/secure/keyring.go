package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"sort"
	"strings"
)

// PrimaryKeyID retains the original master key for legacy reads and token signing.
const PrimaryKeyID = "primary"

const maxKeyIDBytes = 64

var errKeyRingCiphertext = errors.New("invalid encrypted material")

// ErrPrimaryKeyRetired indicates an unkeyed legacy ciphertext cannot be opened
// because the original primary master key has been retired from the key ring.
var ErrPrimaryKeyRetired = errors.New("primary master key is retired")

// CiphertextEnvelopeInfo describes untrusted envelope metadata for key-ring
// inventory and legacy AAD version tracking. Only decryption authenticates it.
type CiphertextEnvelopeInfo struct {
	Version       string
	KeyID         string
	Keyed         bool
	LegacyVersion bool
}

var (
	legacyEnvelopeVersions = map[string]struct{}{
		"v1":   {},
		"ak1":  {},
		"mc1":  {},
		"as1":  {},
		"al1":  {},
		"afi1": {},
		"an1":  {},
		"ans1": {},
		"aap1": {},
		"ast1": {},
		"dg1":  {},
		"anp1": {},
	}
	v2EnvelopeVersions = map[string]struct{}{
		"ap2":  {},
		"mrp2": {},
		"apc2": {},
		"spc2": {},
		"whs2": {},
		"pck2": {},
		"ak2":  {},
		"ak2i": {},
		"mc2":  {},
		"as2":  {},
		"al2":  {},
		"afi2": {},
		"an2":  {},
		"ans2": {},
		"aap2": {},
		"ast2": {},
		"dg2":  {},
		"app2": {},
	}
)

func (c *Cipher) String() string       { return "[redacted cipher]" }
func (c *Cipher) GoString() string     { return "[redacted cipher]" }
func (c *Cipher) LogValue() slog.Value { return slog.StringValue("[redacted cipher]") }

func (c *Cipher) ready() bool {
	if c == nil {
		return false
	}
	if c.activeID != "" {
		return c.keys != nil && c.keys[c.activeID] != nil
	}
	return c.aead != nil
}

func (c *Cipher) activeAEAD() cipher.AEAD {
	if c == nil {
		return nil
	}
	if c.activeID != "" && c.keys != nil {
		return c.keys[c.activeID]
	}
	return c.aead
}

// NewKeyRingCipher snapshots the keys. PrimaryKeyID is optional once all legacy
// unkeyed ciphertexts and unkeyed tokens have been migrated and retired.
func NewKeyRingCipher(keys map[string][]byte, activeID string) (*Cipher, error) {
	if !validKeyID(activeID) || len(keys) == 0 {
		return nil, errors.New("invalid key ring configuration")
	}
	if activeKey, ok := keys[activeID]; !ok || len(activeKey) != 32 {
		return nil, errors.New("invalid key ring configuration")
	}
	c := &Cipher{
		keys:            make(map[string]cipher.AEAD, len(keys)),
		directLinkKeys:  make(map[string][sha256.Size]byte, len(keys)),
		accessTokenKeys: make(map[string][sha256.Size]byte, len(keys)),
		activeID:        activeID,
	}
	for id, key := range keys {
		if !validKeyID(id) || len(key) != 32 {
			return nil, errors.New("invalid key ring configuration")
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, errors.New("invalid key ring configuration")
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			return nil, errors.New("invalid key ring configuration")
		}
		c.keys[id] = aead
		c.directLinkKeys[id] = deriveSubkey(key, directLinkKeyContext)
		c.accessTokenKeys[id] = deriveSubkey(key, accessTokenKeyContext)
	}
	if primaryAEAD, ok := c.keys[PrimaryKeyID]; ok {
		c.aead = primaryAEAD
		c.hasPrimary = true
		c.directLinkKey = c.directLinkKeys[PrimaryKeyID]
		c.accessTokenKey = c.accessTokenKeys[PrimaryKeyID]
	}
	c.v2WriteEnabled.Store(true)
	return c, nil
}

// SetV2WriteEnabled controls whether v2 row-bound ciphertexts and keyed tokens
// are written when the active key is primary, allowing dual-read transition writes.
func (c *Cipher) SetV2WriteEnabled(enabled bool) {
	if c == nil {
		return
	}
	c.v2WriteEnabled.Store(enabled)
}

// V2WriteEnabled reports whether v2 ciphertext and keyed token writes are enabled.
func (c *Cipher) V2WriteEnabled() bool {
	if c == nil {
		return false
	}
	return c.v2WriteEnabled.Load()
}

// SetRejectUnkeyedTokens controls whether verify-only fallback for legacy
// unkeyed derived tokens (icm_, icp_, ica_) is rejected.
func (c *Cipher) SetRejectUnkeyedTokens(reject bool) {
	if c == nil {
		return
	}
	c.rejectUnkeyedTokens.Store(reject)
}

// RejectUnkeyedTokens reports whether legacy unkeyed derived tokens are rejected.
func (c *Cipher) RejectUnkeyedTokens() bool {
	if c == nil {
		return false
	}
	return c.rejectUnkeyedTokens.Load()
}

func validKeyID(id string) bool {
	if len(id) == 0 || len(id) > maxKeyIDBytes {
		return false
	}
	for _, ch := range []byte(id) {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

func keyRingAAD(version, id, aad string) string {
	var buf [256]byte
	dst := append(buf[:0], `["icloud-api/key-ring/v1",`...)
	dst = appendAADString(dst, version)
	dst = appendAADString(append(dst, ','), id)
	dst = appendAADString(append(dst, ','), aad)
	return string(append(dst, ']'))
}

func (c *Cipher) ActiveKeyID() string {
	if !c.ready() {
		return ""
	}
	if c.activeID == "" {
		return PrimaryKeyID
	}
	return c.activeID
}

// HasKey reports whether id is loaded in this cipher.
func (c *Cipher) HasKey(id string) bool {
	if !c.ready() || !validKeyID(id) {
		return false
	}
	if c.keys == nil {
		return id == PrimaryKeyID
	}
	_, ok := c.keys[id]
	return ok
}

// KeyBindingFingerprint derives a deterministic, one-way 32-byte database
// binding fingerprint for the named loaded key without exposing raw key bytes.
func (c *Cipher) KeyBindingFingerprint(id string) ([sha256.Size]byte, error) {
	var out [sha256.Size]byte
	if !c.ready() || !validKeyID(id) {
		return out, errKeyRingConfig
	}
	var subkey [sha256.Size]byte
	if c.keys == nil {
		if id != PrimaryKeyID {
			return out, errKeyRingConfig
		}
		subkey = c.directLinkKey
	} else {
		k, ok := c.directLinkKeys[id]
		if !ok {
			return out, errKeyRingConfig
		}
		subkey = k
	}
	h := sha256.New()
	_, _ = h.Write([]byte("icloud-api/key-ring-binding-fingerprint/v1"))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(id))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(subkey[:])
	copy(out[:], h.Sum(nil))
	return out, nil
}

// LoadedKeyIDs returns an independent, sorted list.
func (c *Cipher) LoadedKeyIDs() []string {
	if !c.ready() {
		return nil
	}
	if c.keys == nil {
		return []string{PrimaryKeyID}
	}
	ids := make([]string, 0, len(c.keys))
	for id := range c.keys {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// CiphertextKeyID reads untrusted envelope metadata; only decryption authenticates it.
func CiphertextKeyID(value string) (string, error) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 && len(parts) != 3 || !validKeyID(parts[0]) {
		return "", errKeyRingCiphertext
	}
	id := PrimaryKeyID
	if len(parts) == 3 {
		id = parts[1]
		if !validKeyID(id) {
			return "", errKeyRingCiphertext
		}
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[len(parts)-1])
	if err != nil || len(payload) < 12+16 {
		return "", errKeyRingCiphertext
	}
	return id, nil
}

func (c *Cipher) CiphertextKeyID(value string) (string, error) {
	return CiphertextKeyID(value)
}

// InspectCiphertextEnvelope classifies untrusted 2-part and 3-part ciphertext
// envelopes by version family and key ID without decrypting.
func InspectCiphertextEnvelope(value string) (CiphertextEnvelopeInfo, error) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 && len(parts) != 3 {
		return CiphertextEnvelopeInfo{}, errKeyRingCiphertext
	}
	version := parts[0]
	_, isLegacy := legacyEnvelopeVersions[version]
	_, isV2 := v2EnvelopeVersions[version]
	if !isLegacy && !isV2 {
		return CiphertextEnvelopeInfo{}, errKeyRingCiphertext
	}
	info := CiphertextEnvelopeInfo{
		Version:       version,
		KeyID:         PrimaryKeyID,
		Keyed:         false,
		LegacyVersion: isLegacy,
	}
	if len(parts) == 3 {
		if !validKeyID(parts[1]) {
			return CiphertextEnvelopeInfo{}, errKeyRingCiphertext
		}
		info.KeyID = parts[1]
		info.Keyed = true
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(parts[len(parts)-1])
	if err != nil || len(payload) < 12+16 {
		return CiphertextEnvelopeInfo{}, errKeyRingCiphertext
	}
	return info, nil
}

func (c *Cipher) InspectCiphertextEnvelope(value string) (CiphertextEnvelopeInfo, error) {
	return InspectCiphertextEnvelope(value)
}
