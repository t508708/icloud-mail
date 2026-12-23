package httpserver

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type stubDemandHMESync struct {
	HMESyncService
	demanded map[int64]bool
}

func (s *stubDemandHMESync) MarkExplicitManagementDemand(accountID int64) {
	if s.demanded == nil {
		s.demanded = make(map[int64]bool)
	}
	s.demanded[accountID] = true
}

func (s *stubDemandHMESync) HasExplicitManagementDemand(accountID int64) bool {
	return s.demanded[accountID]
}

func TestAccountHealthSilentOnDemandWebOnlyNotMisclassifiedAsAuthInvalid(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	cipher, err := secure.NewCipher(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	account := domain.Account{
		ID:          55,
		Email:       "idle@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeWebmail,
	}

	expiredAcctSess := apple.Session{
		AppleID: account.Email,
		Region:  apple.RegionGlobal,
		Account: &apple.AccountSession{
			AppleID:         account.Email,
			Region:          apple.RegionGlobal,
			APIKey:          "key",
			SCNT:            "scnt",
			AuthenticatedAt: now.Add(-2 * time.Hour),
			RefreshedAt:     now.Add(-2 * time.Hour),
			ExpiresAt:       now.Add(-time.Hour), // naturally expired while silenced
		},
	}
	rawAcctSess, err := json.Marshal(expiredAcctSess)
	if err != nil {
		t.Fatalf("marshal account session: %v", err)
	}
	acctCiphertext, err := cipher.EncryptAppleSessionForAccount(account.ID, account.LoginID(), "account_web", string(rawAcctSess))
	if err != nil {
		t.Fatalf("encrypt account session: %v", err)
	}
	autoLoginCiphertext, err := cipher.EncryptAccountAutoLoginV2(account.ID, account.LoginID(), secure.AccountAutoLoginCredentials{
		Password:         "secret-pass",
		CodeSource:       domain.AutoLoginCodeSourceURL,
		CodeURL:          "https://code.example.com/otp",
		WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
	})
	if err != nil {
		t.Fatalf("encrypt auto login creds: %v", err)
	}

	hme := &stubDemandHMESync{}
	srv := &Server{
		cipher:  cipher,
		hmeSync: hme,
		now:     func() time.Time { return now },
	}
	baseSignals := store.AccountHealthSignals{
		AccountID:                           account.ID,
		AccountCiphertext:                   acctCiphertext,
		AccountState:                        "expired",
		WebState:                            "healthy",
		CoreCapabilityAbnormal:              true,  // account_web degraded while silenced
		CoreNonAccountWebCapabilityAbnormal: false, // receive path itself healthy
		AutoLoginEnabled:                    true,
		AutoLoginCodeSource:                 domain.AutoLoginCodeSourceURL,
		AutoLoginCredentialsCiphertext:      autoLoginCiphertext,
		AliasCreationScheduleEnabled:        false,
	}

	// 1. Idle web-only on-demand account stays healthy even though apple_account.ExpiresAt is in the past.
	got := srv.accountHealth(account, baseSignals, now)
	if got.bucket != "healthy" || got.expiresAt != nil {
		t.Fatalf("silent on-demand web-only account misclassified: bucket=%q expiresAt=%v", got.bucket, got.expiresAt)
	}

	// 2. Active AliasCreationSchedule re-enables expiry/auth_invalid detection.
	withSchedule := baseSignals
	withSchedule.AliasCreationScheduleEnabled = true
	if res := srv.accountHealth(account, withSchedule, now); res.bucket != "auth_invalid" {
		t.Fatalf("account with enabled AliasCreationSchedule must be auth_invalid, got %q", res.bucket)
	}

	// 3. Explicit 30-minute management demand window re-enables expiry/auth_invalid detection.
	srv.markExplicitManagementDemand(account.ID)
	if res := srv.accountHealth(account, baseSignals, now); res.bucket != "auth_invalid" {
		t.Fatalf("account inside explicit management demand window must be auth_invalid, got %q", res.bucket)
	}
	delete(hme.demanded, account.ID)

	// 4. Unsatisfied DemandedAt newer than last account confirmation must be auth_invalid.
	demandedAt := now.Add(-10 * time.Minute)
	withDemand := baseSignals
	withDemand.AutoLoginAccountDemandedAt = &demandedAt
	if res := srv.accountHealth(account, withDemand, now); res.bucket != "auth_invalid" {
		t.Fatalf("account with unsatisfied DemandedAt must be auth_invalid, got %q", res.bucket)
	}

	// 5. Real failures (AutoLoginNeedsAction, WebState expired, or non-account_web core capability abnormal) still yield auth_invalid.
	withNeedsAction := baseSignals
	withNeedsAction.AutoLoginNeedsAction = true
	if res := srv.accountHealth(account, withNeedsAction, now); res.bucket != "auth_invalid" {
		t.Fatalf("AutoLoginNeedsAction must yield auth_invalid, got %q", res.bucket)
	}
	withWebExpired := baseSignals
	withWebExpired.WebState = "expired"
	if res := srv.accountHealth(account, withWebExpired, now); res.bucket != "auth_invalid" {
		t.Fatalf("expired icloud_web must yield auth_invalid, got %q", res.bucket)
	}
	withNonAccountCore := baseSignals
	withNonAccountCore.CoreNonAccountWebCapabilityAbnormal = true
	if res := srv.accountHealth(account, withNonAccountCore, now); res.bucket != "auth_invalid" {
		t.Fatalf("non-account_web core capability failure must yield auth_invalid, got %q", res.bucket)
	}
}

func TestSelfHealWorkerIntervalJitterRange(t *testing.T) {
	for i := 0; i < 128; i++ {
		d := selfHealWorkerInterval()
		if d < 25*time.Second || d > 35*time.Second {
			t.Fatalf("selfHealWorkerInterval() = %v, want [25s, 35s]", d)
		}
	}
}
