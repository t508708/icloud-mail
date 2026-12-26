package secure

import (
	"container/list"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"

	"icloud-api/internal/domain"
)

const nativeCacheShardLimit = 64

type nativeCacheKey struct {
	kind, keyID, aad, login string
	digest                  [sha256.Size]byte
}

type nativeCacheEntry struct {
	key   nativeCacheKey
	value any
}

type nativeCacheShard struct {
	mu    sync.Mutex
	items map[nativeCacheKey]*list.Element
	order *list.List
}

func (s *nativeCacheShard) get(key nativeCacheKey) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		return nil, false
	}
	elem, ok := s.items[key]
	if !ok {
		return nil, false
	}
	s.order.MoveToFront(elem)
	return elem.Value.(nativeCacheEntry).value, true
}

func (s *nativeCacheShard) put(key nativeCacheKey, value any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.items == nil {
		s.items = make(map[nativeCacheKey]*list.Element, nativeCacheShardLimit)
		s.order = list.New()
	}
	if elem, ok := s.items[key]; ok {
		elem.Value = nativeCacheEntry{key: key, value: value}
		s.order.MoveToFront(elem)
		return
	}
	if s.order.Len() >= nativeCacheShardLimit {
		if oldest := s.order.Back(); oldest != nil {
			s.order.Remove(oldest)
			delete(s.items, oldest.Value.(nativeCacheEntry).key)
		}
	}
	s.items[key] = s.order.PushFront(nativeCacheEntry{key: key, value: value})
}

func (c *Cipher) decryptCached(expectedVersion, aad, value string) (string, error) {
	if !c.ready() {
		return "", errKeyRingCiphertext
	}
	var key nativeCacheKey
	var shard *nativeCacheShard
	if len(value) <= 64<<10 && len(aad) <= 2048 {
		key = nativeCacheKey{
			kind:   "str:" + expectedVersion,
			keyID:  c.ActiveKeyID(),
			aad:    aad,
			digest: sha256.Sum256([]byte(value)),
		}
		shard = &c.nativeCache[key.digest[0]&63]
		if hit, ok := shard.get(key); ok {
			if plain, ok := hit.(string); ok {
				return plain, nil
			}
		}
	}
	plain, err := c.decrypt(expectedVersion, aad, value)
	if err != nil {
		return "", err
	}
	if shard != nil {
		shard.put(key, plain)
	}
	return plain, nil
}

// Every Cipher owns its own shards. Legacy AAD omits the login, so include
// the requested login separately even when the ciphertext is unchanged.
func readNative[T any](c *Cipher, v1, v2, purpose string, accountID int64, ciphertext string, loginID []string,
	decode func([]byte, string) (T, error), clone func(T) T,
) (T, error) {
	var zero T
	legacy := "icloud-api/" + purpose + "/v1/" + strconv.FormatInt(accountID, 10)
	version, aad, login, err := c.appleReadBinding(v1, v2, legacy, purpose, accountID, ciphertext, loginID)
	if err != nil {
		return zero, err
	}
	var key nativeCacheKey
	var shard *nativeCacheShard
	if len(ciphertext) <= 64<<10 && len(aad)+len(login) <= 2048 {
		key = nativeCacheKey{
			kind:   "native:" + version + ":" + purpose,
			keyID:  c.ActiveKeyID(),
			aad:    aad,
			login:  login,
			digest: sha256.Sum256([]byte(ciphertext)),
		}
		shard = &c.nativeCache[key.digest[0]&63]
		if raw, ok := shard.get(key); ok {
			if hit, ok := raw.(T); ok {
				return clone(hit), nil
			}
		}
	}
	payload, err := c.decryptBytes(version, aad, ciphertext)
	defer clear(payload)
	if err != nil {
		return zero, errAppleIdentity
	}
	value, err := decode(payload, login)
	if err != nil {
		return zero, err
	}
	if shard != nil {
		shard.put(key, value)
		return clone(value), nil
	}
	return value, nil
}

func cloneNativeDevice(device domain.NativeDeviceSecrets) domain.NativeDeviceSecrets {
	if device.HardwareProfile != nil {
		profile := *device.HardwareProfile
		device.HardwareProfile = &profile
	}
	return device
}

func cloneNativeSession(session domain.NativeSessionSecrets) domain.NativeSessionSecrets {
	session.GSTokens = maps.Clone(session.GSTokens)
	session.ServiceDataURLs = maps.Clone(session.ServiceDataURLs)
	session.GSACookies = slices.Clone(session.GSACookies)
	if session.GSAAppSession != nil {
		app := *session.GSAAppSession
		app.SessionKey = slices.Clone(app.SessionKey)
		app.Ticket = slices.Clone(app.Ticket)
		session.GSAAppSession = &app
	}
	return session
}

func decodeNativeDevice(payload []byte, login string) (domain.NativeDeviceSecrets, error) {
	var decoded struct {
		domain.NativeDeviceSecrets
		appleIdentityFields
	}
	if json.Unmarshal(payload, &decoded) != nil || decoded.IdentifierB64 == "" || decoded.SerialNumber == "" ||
		decoded.validate(login, decoded.AppleID) != nil {
		return domain.NativeDeviceSecrets{}, errors.New("invalid native device payload")
	}
	return decoded.NativeDeviceSecrets, nil
}

func decodeNativeCheckpoint(payload []byte, login string) (domain.NativeSessionSecrets, error) {
	var decoded struct {
		domain.NativeSessionSecrets
		appleIdentityExtras
	}
	if json.Unmarshal(payload, &decoded) != nil || decoded.AppleID == "" || decoded.ADSID == "" ||
		(login != "" && normalizeAppleLoginID(decoded.AppleID) != login) || decoded.validate(login, nil) != nil {
		return domain.NativeSessionSecrets{}, errors.New("invalid native checkpoint payload")
	}
	return decoded.NativeSessionSecrets, nil
}

func decodeNativeSession(payload []byte, login string) (domain.NativeSessionSecrets, error) {
	session, err := decodeNativeCheckpoint(payload, login)
	if err != nil || session.DSID == "" || session.MMEAuthToken == "" {
		return domain.NativeSessionSecrets{}, errors.New("invalid native session payload")
	}
	return session, nil
}

func (c *Cipher) EncryptNativeDevice(accountID int64, device domain.NativeDeviceSecrets, loginID ...string) (string, error) {
	if accountID < 1 || device.IdentifierB64 == "" || device.SerialNumber == "" {
		return "", errors.New("invalid native device")
	}
	payload, err := json.Marshal(device)
	if err != nil {
		return "", errors.New("encode native device")
	}
	defer clear(payload)
	return c.encryptAppleIdentity("an1", "an2", "icloud-api/apple-native-device/v1/"+strconv.FormatInt(accountID, 10), "apple-native-device", accountID, payload, loginID)
}

func (c *Cipher) DecryptNativeDevice(accountID int64, ciphertext string, loginID ...string) (domain.NativeDeviceSecrets, error) {
	if accountID < 1 {
		return domain.NativeDeviceSecrets{}, errors.New("invalid native device account")
	}
	device, err := readNative(c, "an1", "an2", "apple-native-device", accountID, ciphertext, loginID, decodeNativeDevice, cloneNativeDevice)
	if err != nil {
		return domain.NativeDeviceSecrets{}, errors.New("decrypt native device")
	}
	return device, nil
}

func (c *Cipher) EncryptNativeSession(accountID int64, session domain.NativeSessionSecrets, loginID ...string) (string, error) {
	if accountID < 1 || session.AppleID == "" || session.ADSID == "" || session.DSID == "" || session.MMEAuthToken == "" {
		return "", errors.New("invalid native session")
	}
	payload, err := json.Marshal(session)
	if err != nil {
		return "", errors.New("encode native session")
	}
	defer clear(payload)
	return c.encryptAppleIdentity("ans1", "ans2", "icloud-api/apple-native-session/v1/"+strconv.FormatInt(accountID, 10), "apple-native-session", accountID, payload, loginID)
}

// EncryptNativeRootCheckpoint keeps only root material in the existing checkpoint envelope.
func (c *Cipher) EncryptNativeRootCheckpoint(accountID int64, root domain.NativeSessionSecrets, loginID ...string) (string, error) {
	if accountID < 1 || root.AppleID == "" || root.ADSID == "" {
		return "", errors.New("invalid native checkpoint")
	}
	checkpoint := domain.NativeSessionSecrets{AppleID: root.AppleID, ADSID: root.ADSID, GSACookies: root.GSACookies}
	for _, name := range []string{"com.apple.gs.idms.pet", "com.apple.gs.idms.hb"} {
		if value := root.GSTokens[name]; value != "" {
			if checkpoint.GSTokens == nil {
				checkpoint.GSTokens = make(map[string]string, 2)
			}
			checkpoint.GSTokens[name] = value
		}
	}
	defer clear(checkpoint.GSTokens)
	payload, err := json.Marshal(checkpoint)
	if err != nil {
		return "", errors.New("encode native checkpoint")
	}
	defer clear(payload)
	return c.encryptAppleIdentity("ans1", "ans2", "icloud-api/apple-native-checkpoint/v1/"+strconv.FormatInt(accountID, 10), "apple-native-checkpoint", accountID, payload, loginID)
}

func (c *Cipher) DecryptNativeCheckpoint(accountID int64, ciphertext string, loginID ...string) (domain.NativeSessionSecrets, error) {
	if accountID < 1 {
		return domain.NativeSessionSecrets{}, errors.New("invalid native checkpoint")
	}
	checkpoint, err := readNative(c, "ans1", "ans2", "apple-native-checkpoint", accountID, ciphertext, loginID, decodeNativeCheckpoint, cloneNativeSession)
	if err != nil {
		return domain.NativeSessionSecrets{}, errors.New("decrypt native checkpoint")
	}
	return checkpoint, nil
}

func (c *Cipher) EncryptNativeChallengePassword(binding string, password []byte) (string, error) {
	if c.shouldWriteLegacyCompat() {
		return c.encryptLegacyCompatBytes("anp1", "icloud-api/apple-native-challenge/v1/"+binding, password)
	}
	return c.encryptBytes("anp1", "icloud-api/apple-native-challenge/v1/"+binding, password)
}

func (c *Cipher) DecryptNativeChallengePassword(binding, ciphertext string) ([]byte, error) {
	value, err := c.decryptBytes("anp1", "icloud-api/apple-native-challenge/v1/"+binding, ciphertext)
	if err != nil {
		return nil, errors.New("decrypt native challenge")
	}
	return value, nil
}

func (c *Cipher) DecryptNativeSession(accountID int64, ciphertext string, loginID ...string) (domain.NativeSessionSecrets, error) {
	if accountID < 1 {
		return domain.NativeSessionSecrets{}, errors.New("invalid native session account")
	}
	session, err := readNative(c, "ans1", "ans2", "apple-native-session", accountID, ciphertext, loginID, decodeNativeSession, cloneNativeSession)
	if err != nil {
		return domain.NativeSessionSecrets{}, errors.New("decrypt native session")
	}
	return session, nil
}
