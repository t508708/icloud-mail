package secure

import (
	"bytes"
	"strings"
	"testing"
)

func TestEncryptDecryptSystemProxyValue(t *testing.T) {
	t.Parallel()

	cipher, err := NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}

	epCT, err := cipher.EncryptSystemProxyValue("endpoint", "http://user:s3cr3t@proxy.example.com:8080")
	if err != nil {
		t.Fatalf("EncryptSystemProxyValue(endpoint): %v", err)
	}
	if !strings.HasPrefix(epCT, "spc2.") {
		t.Fatalf("expected spc2 prefix, got %q", epCT)
	}
	info, err := InspectCiphertextEnvelope(epCT)
	if err != nil || info.Version != "spc2" || info.LegacyVersion {
		t.Fatalf("InspectCiphertextEnvelope(%q) = (%+v, %v)", epCT, info, err)
	}
	got, err := cipher.DecryptSystemProxyValue("endpoint", epCT)
	if err != nil || got != "http://user:s3cr3t@proxy.example.com:8080" {
		t.Fatalf("DecryptSystemProxyValue(endpoint) = (%q, %v)", got, err)
	}

	// Cross-field binding must reject swapping endpoint ciphertext into upstream.
	if _, err := cipher.DecryptSystemProxyValue("upstream", epCT); err == nil {
		t.Fatal("expected cross-field decryption to fail")
	}

	// Invalid field names are rejected for both encrypt and decrypt.
	if _, err := cipher.EncryptSystemProxyValue("other", "x"); err == nil {
		t.Fatal("expected invalid field error on encrypt")
	}
	if _, err := cipher.DecryptSystemProxyValue("other", epCT); err == nil {
		t.Fatal("expected invalid field error on decrypt")
	}

	// Legacy v1 fallback decryption must remain supported.
	v1CT, err := cipher.Encrypt("socks5://up:pw@relay.example.com:1080")
	if err != nil {
		t.Fatalf("Encrypt(v1): %v", err)
	}
	upPlain, err := cipher.DecryptSystemProxyValue("upstream", v1CT)
	if err != nil || upPlain != "socks5://up:pw@relay.example.com:1080" {
		t.Fatalf("DecryptSystemProxyValue(v1 fallback) = (%q, %v)", upPlain, err)
	}

	// Key-ring rotation writes spc2.<activeKeyID>.<payload> while reading old key.
	ring, err := NewKeyRingCipher(map[string][]byte{
		PrimaryKeyID: bytes.Repeat([]byte{0x42}, 32),
		"k2":         bytes.Repeat([]byte{0x77}, 32),
	}, "k2")
	if err != nil {
		t.Fatalf("NewKeyRingCipher: %v", err)
	}
	if _, err := ring.DecryptSystemProxyValue("endpoint", epCT); err != nil {
		t.Fatalf("ring failed to decrypt old key spc2: %v", err)
	}
	k2CT, err := ring.EncryptSystemProxyValue("endpoint", "http://new.example.com:8080")
	if err != nil {
		t.Fatalf("ring EncryptSystemProxyValue: %v", err)
	}
	if !strings.HasPrefix(k2CT, "spc2.k2.") {
		t.Fatalf("expected spc2.k2. prefix, got %q", k2CT)
	}
	k2Info, err := InspectCiphertextEnvelope(k2CT)
	if err != nil || k2Info.Version != "spc2" || k2Info.KeyID != "k2" || !k2Info.Keyed {
		t.Fatalf("unexpected k2 envelope info: (%+v, %v)", k2Info, err)
	}
}
