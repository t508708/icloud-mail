package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type rc16SessionCipher struct{ stubSessionCipher }

func (rc16SessionCipher) EncryptAppleSessionForAccount(_ int64, _, _, plaintext string) (string, error) {
	return "enc:" + plaintext, nil
}

func (rc16SessionCipher) DecryptAppleSessionForAccount(_ int64, _, _, ciphertext string) (string, error) {
	return strings.TrimPrefix(ciphertext, "enc:"), nil
}

type rc16WebRepo struct {
	*stubAutoLoginRepo
	web domain.AppleWebSession
}

func (r *rc16WebRepo) GetAppleWebSession(context.Context, int64) (domain.AppleWebSession, error) {
	return r.web, nil
}

func TestRC16LockedLoginAndConnection(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	ch := domain.AutoLoginChannelICloudWeb
	state := domain.AccountAutoLoginState{AccountID: 91, Channel: ch, ConfigRevision: 1, DemandedAt: &now}
	repo := &rc16WebRepo{stubAutoLoginRepo: &stubAutoLoginRepo{account: domain.Account{ID: 91, Email: "a@example.invalid", Enabled: true}, cfg: domain.AccountAutoLoginConfig{AccountID: 91, Enabled: true, Revision: 1}, states: map[string]domain.AccountAutoLoginState{ch: state}}}
	guard := &stubAntiBanGuard{riskState: domain.AccountRiskState{State: domain.RiskStateFrozenLocked}}
	svc, err := New(repo, rc16SessionCipher{}, stubAppleClient{}, stubLocker{}, WithAntiBanGuard(guard))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.finishAutomaticLogin(ctx, &automaticLoginAttempt{account: repo.account, config: repo.cfg, channel: ch, state: state}, apple.ErrAccountLocked, nil)
	got := repo.states[ch]
	if got.Status != "needs_action" || got.LastErrorCode != CodeAccountLocked || got.NextAttemptAt != nil || got.DemandedAt != nil {
		t.Fatalf("login: %+v", got)
	}
	if svc.markAutomaticChannelDemandedOnExpiry(ctx, 91, ch) || repo.states[ch].DemandedAt != nil {
		t.Fatal("expired session rearmed")
	}
	if _, err := svc.GetAccountSession(ctx, 91); !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	info, err := svc.GetHMEConnection(ctx, 91)
	if err != nil || info.State != "locked" || info.AutoConnectCapable || info.LocalDeviceReady || info.Channels.AppleNative.Status != "locked" || info.Channels.AppleAccount.Status != "locked" || info.Channels.ICloudWeb.Status != "locked" || info.RequiredAction == nil || info.RequiredAction.Code != "account_locked" {
		t.Fatal(info, err)
	}
	raw, _ := json.Marshal(info)
	if !strings.Contains(string(raw), `"operations":{}`) {
		t.Fatal(string(raw))
	}
	info, err = svc.RequestHMEConnection(ctx, 1, 91, domain.HMEIntentConnect)
	if info.State != "locked" || !errors.Is(err, ErrHMEConnectionActionRequired) {
		t.Fatal(info, err)
	}
	guard.riskState = domain.AccountRiskState{}
	for _, web := range []domain.AppleWebSession{{AccountID: 91, AppleID: "a@example.invalid", Region: "global", Authenticated: true, RefreshState: "revoked"}, {AccountID: 91, AppleID: "a@example.invalid", Region: "global", Authenticated: false}} {
		web.Ciphertext = `enc:{"apple_id":"a@example.invalid","region":"global","account_session":{"apple_id":"a@example.invalid"}}`
		repo.web = web
		if _, err := svc.readAccountManagementSession(ctx, 91); !errors.Is(err, store.ErrNotFound) {
			t.Fatal(err)
		}
	}
	// Expired (Authenticated=false) non-revoked session on an unlocked account must retain TrustToken for 2FA-free re-login.
	repo.web = domain.AppleWebSession{
		AccountID:     91,
		AppleID:       "a@example.invalid",
		Region:        "global",
		Authenticated: false,
		RefreshState:  "expired",
		Ciphertext:    `enc:{"apple_id":"a@example.invalid","region":"global","trust_token":"tt-ok","country_code":"US"}`,
	}
	if gotTrust, gotCC, _ := svc.fallbackSignInTrustToken(ctx, 91, "a@example.invalid"); gotTrust != "tt-ok" || gotCC != "US" {
		t.Fatalf("expected TrustToken fallback for expired unlocked session, got trust=%q cc=%q", gotTrust, gotCC)
	}
	// Revoked session must never expose TrustToken.
	repo.web.RefreshState = "revoked"
	if gotTrust, _, _ := svc.fallbackSignInTrustToken(ctx, 91, "a@example.invalid"); gotTrust != "" {
		t.Fatalf("revoked session leaked trust token: %q", gotTrust)
	}
	// Permanently locked account must never expose TrustToken even if session is not revoked.
	repo.web.RefreshState = "expired"
	guard.riskState = domain.AccountRiskState{State: domain.RiskStateFrozenLocked}
	if gotTrust, _, _ := svc.fallbackSignInTrustToken(ctx, 91, "a@example.invalid"); gotTrust != "" {
		t.Fatalf("locked account leaked trust token: %q", gotTrust)
	}
}
