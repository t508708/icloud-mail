package store

import (
	"bytes"
	"testing"

	"icloud-api/internal/secure"
)

func tamperBase64Envelope(s string) string {
	idx := len(s) - 2
	if idx < 0 {
		idx = 0
	}
	repl := byte('A')
	if s[idx] == 'A' {
		repl = 'B'
	}
	b := []byte(s)
	b[idx] = repl
	return string(b)
}

func TestMasterKeyHistoricalCiphertextPaths(t *testing.T) {
	old, err := secure.NewCipher(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := secure.NewCipher(bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}

	app2, err := old.EncryptAppPassword(7, "historical-app-password")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decryptAppleAppPasswordSnapshot(old, 7, "", "", app2); err != nil || got != "historical-app-password" {
		t.Fatalf("app2 historical ciphertext: got=%q err=%v", got, err)
	}
	if _, err := decryptAppleAppPasswordSnapshot(wrong, 7, "", "", app2); err == nil {
		t.Fatal("wrong key must reject app2 historical ciphertext")
	}
	if _, err := decryptAppleAppPasswordSnapshot(old, 7, "", "", tamperBase64Envelope(app2)); err == nil {
		t.Fatal("tampered app2 ciphertext must be rejected")
	}

	as2, err := old.EncryptAppleSessionForAccount(7, "owner@example.com", appleAppPasswordChannel("123"), "session-app-password")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decryptAppleAppPasswordSnapshot(old, 7, "owner@example.com", "123", as2); err != nil || got != "session-app-password" {
		t.Fatalf("as2 ciphertext: got=%q err=%v", got, err)
	}
	if _, err := decryptAppleAppPasswordSnapshot(wrong, 7, "owner@example.com", "123", as2); err == nil {
		t.Fatal("wrong key must reject as2 ciphertext")
	}

	frameworkStore := Store{rowCipher: old}
	al2, err := old.EncryptAutoLoginCredentialsV2(7, storeFrameworkStateChannel+":owner@example.com", []byte("historical-framework"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := frameworkStore.decryptStoreFrameworkState(7, "owner@example.com", al2); err != nil || got != "historical-framework" {
		t.Fatalf("al2 historical ciphertext: got=%q err=%v", got, err)
	}
	wrongStore := Store{rowCipher: wrong}
	if _, err := wrongStore.decryptStoreFrameworkState(7, "owner@example.com", al2); err == nil {
		t.Fatal("wrong key must reject al2 historical ciphertext")
	}
	if _, err := frameworkStore.decryptStoreFrameworkState(7, "owner@example.com", tamperBase64Envelope(al2)); err == nil {
		t.Fatal("tampered al2 ciphertext must be rejected")
	}

	frameworkAS2, err := old.EncryptAppleSessionForAccount(7, "owner@example.com", storeFrameworkStateChannel, "session-framework")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := frameworkStore.decryptStoreFrameworkState(7, "owner@example.com", frameworkAS2); err != nil || got != "session-framework" {
		t.Fatalf("as2 framework ciphertext: got=%q err=%v", got, err)
	}
	if _, err := wrongStore.decryptStoreFrameworkState(7, "owner@example.com", frameworkAS2); err == nil {
		t.Fatal("wrong key must reject as2 framework ciphertext")
	}
}
