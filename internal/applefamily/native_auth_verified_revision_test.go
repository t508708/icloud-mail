package applefamily

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

func TestVerifiedEnabledAutoLoginConfigRevision(t *testing.T) {
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x61}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	acc := domain.Account{
		ID:          78,
		Email:       "u78@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
	}
	ct, err := cipher.EncryptAccountAutoLoginV2(acc.ID, accountAppleLoginID(acc), secure.AccountAutoLoginCredentials{
		Password:   "VerifiedPassword!78",
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
	})
	if err != nil {
		t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
	}
	repo := &w1cAutoLoginRepo{
		account: acc,
		hasCfg:  true,
		cfg: domain.AccountAutoLoginConfig{
			AccountID:             acc.ID,
			Enabled:               true,
			Revision:              7,
			CredentialsCiphertext: ct,
		},
	}
	svc := &Service{repo: repo, cipher: cipher, now: time.Now}

	if got := svc.verifiedEnabledAutoLoginConfigRevision(context.Background(), acc, []byte("VerifiedPassword!78")); got != 7 {
		t.Fatalf("matching password revision = %d, want 7", got)
	}
	if got := svc.verifiedEnabledAutoLoginConfigRevision(context.Background(), acc, []byte("WrongPassword!78")); got != 0 {
		t.Fatalf("mismatched password revision = %d, want 0", got)
	}
	if got := svc.verifiedEnabledAutoLoginConfigRevision(context.Background(), acc, nil); got != 0 {
		t.Fatalf("empty password revision = %d, want 0", got)
	}

	repo.cfg.Enabled = false
	if got := svc.verifiedEnabledAutoLoginConfigRevision(context.Background(), acc, []byte("VerifiedPassword!78")); got != 0 {
		t.Fatalf("disabled config revision = %d, want 0", got)
	}

	repo.cfg.Enabled = true
	disabledAcc := acc
	disabledAcc.Enabled = false
	if got := svc.verifiedEnabledAutoLoginConfigRevision(context.Background(), disabledAcc, []byte("VerifiedPassword!78")); got != 0 {
		t.Fatalf("disabled account revision = %d, want 0", got)
	}

	// Verify VerifiedAutoLoginConfigRevision is never exposed over JSON.
	raw, err := json.Marshal(NativeAuthResult{
		Status:                          "authenticated",
		VerifiedAutoLoginConfigRevision: 7,
	})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "verified_auto_login") ||
		strings.Contains(string(raw), "VerifiedAutoLoginConfigRevision") ||
		strings.Contains(strings.ToLower(string(raw)), "revision") {
		t.Fatalf("internal verified revision leaked in JSON: %s", string(raw))
	}
}
