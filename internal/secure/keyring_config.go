package secure

import (
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"
)

const keyRingConfigMaxBytes = 64 << 10

// DefaultKeyRingConfigFilename names the managed recovery file. Loading a ring
// still requires an explicit inline value or file path.
const DefaultKeyRingConfigFilename = "master-key-ring.conf"

var errKeyRingConfig = errors.New("invalid key ring configuration")

// LoadKeyRingCipher loads additional keys from either inline entries or a file,
// never both. When primary is non-empty it must be 32 bytes and is registered as
// PrimaryKeyID; primary may be empty when PrimaryKeyID has been retired and an
// explicit activeID in the ring is supplied.
func LoadKeyRingCipher(primary []byte, inline, path, activeID string) (*Cipher, error) {
	if (len(primary) != 0 && len(primary) != 32) || len(inline) > keyRingConfigMaxBytes || len(path) > keyRingConfigMaxBytes {
		return nil, errKeyRingConfig
	}
	inline = strings.TrimSpace(inline)
	path = strings.TrimSpace(path)
	activeID = strings.TrimSpace(activeID)
	if inline != "" && path != "" {
		return nil, errKeyRingConfig
	}
	if inline == "" && path == "" {
		if len(primary) != 32 || (activeID != "" && activeID != PrimaryKeyID) {
			return nil, errKeyRingConfig
		}
		return NewCipher(primary)
	}
	data := []byte(inline)
	if path != "" {
		file, err := os.Open(path)
		if err != nil {
			return nil, errKeyRingConfig
		}
		defer file.Close()
		data, err = io.ReadAll(io.LimitReader(file, keyRingConfigMaxBytes+1))
		if err != nil || len(data) > keyRingConfigMaxBytes {
			clear(data)
			return nil, errKeyRingConfig
		}
	}
	defer clear(data)
	if strings.TrimSpace(string(data)) == "" {
		if len(primary) != 32 || (activeID != "" && activeID != PrimaryKeyID) {
			return nil, errKeyRingConfig
		}
		return NewCipher(primary)
	}
	keys := make(map[string][]byte)
	if len(primary) == 32 {
		keys[PrimaryKeyID] = bytes.Clone(primary)
	}
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	seenInRing := make(map[string]struct{})
	for _, entry := range strings.FieldsFunc(string(data), func(r rune) bool { return r == ';' || r == '\n' || r == '\r' }) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		id, encoded, ok := strings.Cut(entry, ":")
		if !ok || !validKeyID(id) || strings.ContainsAny(encoded, " \t\r\n") {
			return nil, errKeyRingConfig
		}
		if _, dup := seenInRing[id]; dup {
			return nil, errKeyRingConfig
		}
		seenInRing[id] = struct{}{}
		key, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			key, err = base64.RawStdEncoding.Strict().DecodeString(encoded)
		}
		if err != nil || len(key) != 32 {
			clear(key)
			return nil, errKeyRingConfig
		}
		if previous, exists := keys[id]; exists {
			matches := subtle.ConstantTimeCompare(previous, key) == 1
			clear(key)
			if id != PrimaryKeyID || !matches {
				return nil, errKeyRingConfig
			}
			continue
		}
		keys[id] = key
	}
	if activeID == "" {
		if _, hasPrimary := keys[PrimaryKeyID]; !hasPrimary {
			return nil, errKeyRingConfig
		}
		activeID = PrimaryKeyID
	}
	c, err := NewKeyRingCipher(keys, activeID)
	if err != nil {
		return nil, errKeyRingConfig
	}
	return c, nil
}
