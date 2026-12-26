package secure

import (
	"fmt"
	"sync"
	"testing"

	"icloud-api/internal/domain"
)

func TestDecryptHotCache_ProxyAndPassword(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	c, err := NewCipher(key)
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	proxyCT, err := c.EncryptAccountProxyValue(42, "endpoint", "http://u:p@198.51.100.10:8080")
	if err != nil {
		t.Fatalf("EncryptAccountProxyValue: %v", err)
	}
	pwdCT, err := c.EncryptAccountPassword(42, "s3cr3t-pass!")
	if err != nil {
		t.Fatalf("EncryptAccountPassword: %v", err)
	}
	appPwdCT, err := c.EncryptAppPassword(42, "abcd-efgh-ijkl-mnop")
	if err != nil {
		t.Fatalf("EncryptAppPassword: %v", err)
	}
	sysProxyCT, err := c.EncryptSystemProxyValue("upstream", "socks5://198.51.100.20:1080")
	if err != nil {
		t.Fatalf("EncryptSystemProxyValue: %v", err)
	}
	recvCT, err := c.EncryptReceiverPassword(7, "recv-pass")
	if err != nil {
		t.Fatalf("EncryptReceiverPassword: %v", err)
	}

	// First decrypt populates cache; second hits cache.
	for range 2 {
		if got, err := c.DecryptAccountProxyValue(42, "endpoint", proxyCT); err != nil || got != "http://u:p@198.51.100.10:8080" {
			t.Fatalf("DecryptAccountProxyValue got=%q err=%v", got, err)
		}
		if got, err := c.DecryptAccountPassword(42, pwdCT); err != nil || got != "s3cr3t-pass!" {
			t.Fatalf("DecryptAccountPassword got=%q err=%v", got, err)
		}
		if got, err := c.DecryptAppPassword(42, appPwdCT); err != nil || got != "abcd-efgh-ijkl-mnop" {
			t.Fatalf("DecryptAppPassword got=%q err=%v", got, err)
		}
		if got, err := c.DecryptSystemProxyValue("upstream", sysProxyCT); err != nil || got != "socks5://198.51.100.20:1080" {
			t.Fatalf("DecryptSystemProxyValue got=%q err=%v", got, err)
		}
		if got, err := c.DecryptReceiverPassword(7, recvCT); err != nil || got != "recv-pass" {
			t.Fatalf("DecryptReceiverPassword got=%q err=%v", got, err)
		}
	}

	// Wrong AAD (wrong accountID or field) must never hit cache and must fail.
	if _, err := c.DecryptAccountProxyValue(43, "endpoint", proxyCT); err == nil {
		t.Fatal("expected AAD mismatch error for wrong accountID")
	}
	if _, err := c.DecryptAccountProxyValue(42, "upstream", proxyCT); err == nil {
		t.Fatal("expected AAD mismatch error for wrong proxy field")
	}
	if _, err := c.DecryptAccountPassword(43, pwdCT); err == nil {
		t.Fatal("expected AAD mismatch error for wrong password accountID")
	}

	// Rotating/re-encrypting ciphertext misses old entry naturally and returns new value.
	newProxyCT, err := c.EncryptAccountProxyValue(42, "endpoint", "http://u2:p2@198.51.100.11:8080")
	if err != nil {
		t.Fatalf("re-encrypt proxy: %v", err)
	}
	if got, err := c.DecryptAccountProxyValue(42, "endpoint", newProxyCT); err != nil || got != "http://u2:p2@198.51.100.11:8080" {
		t.Fatalf("rotated proxy decrypt got=%q err=%v", got, err)
	}

	// Corrupted ciphertext must fail and never poison cache.
	badCT := proxyCT[:len(proxyCT)-4] + "AAAA"
	for range 2 {
		if _, err := c.DecryptAccountProxyValue(42, "endpoint", badCT); err == nil {
			t.Fatal("expected error for corrupted ciphertext")
		}
	}
}

func TestNativeCacheShardCapacity64LRUAndConcurrency(t *testing.T) {
	c, err := NewCipher([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	// Verify per-shard LRU capacity is 64 (and evicts LRU at 65).
	shard := &c.nativeCache[0]
	var keys [nativeCacheShardLimit + 5]nativeCacheKey
	for i := range keys {
		keys[i] = nativeCacheKey{kind: "test", keyID: "primary", aad: fmt.Sprintf("aad-%d", i)}
		keys[i].digest[1] = byte(i)
		shard.put(keys[i], i)
	}
	if shard.order.Len() != nativeCacheShardLimit || len(shard.items) != nativeCacheShardLimit {
		t.Fatalf("expected shard capped at %d, got list=%d map=%d", nativeCacheShardLimit, shard.order.Len(), len(shard.items))
	}
	// Oldest 5 entries (0..4) must be evicted; newest 64 must remain.
	for i := 0; i < 5; i++ {
		if _, ok := shard.get(keys[i]); ok {
			t.Fatalf("expected evicted key %d to miss", i)
		}
	}
	for i := 5; i < len(keys); i++ {
		if v, ok := shard.get(keys[i]); !ok || v.(int) != i {
			t.Fatalf("expected retained key %d to hit, got ok=%v v=%v", i, ok, v)
		}
	}

	// Concurrent reads of native device + proxy + password must be race-free and return isolated clones.
	devCT, err := c.EncryptNativeDevice(9, domain.NativeDeviceSecrets{
		IdentifierB64:   "MDEyMzQ1Njc4OWFiY2RlZg==",
		SerialNumber:    "C02TEST12345",
		HardwareProfile: &domain.DeviceHardwareProfile{ModelIdentifier: "MacBookAir9,1"},
	}, "u9@icloud.com")
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	pwdCT, err := c.EncryptAccountPassword(9, "pass-9")
	if err != nil {
		t.Fatalf("EncryptAccountPassword: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 32; i++ {
				dev, err := c.DecryptNativeDevice(9, devCT, "u9@icloud.com")
				if err != nil || dev.HardwareProfile == nil || dev.HardwareProfile.ModelIdentifier != "MacBookAir9,1" {
					t.Errorf("DecryptNativeDevice unexpected: dev=%+v err=%v", dev, err)
					return
				}
				// Mutate returned clone to prove cached copy is isolated.
				dev.HardwareProfile.ModelIdentifier = "MUTATED"
				if p, err := c.DecryptAccountPassword(9, pwdCT); err != nil || p != "pass-9" {
					t.Errorf("DecryptAccountPassword unexpected: p=%q err=%v", p, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}
