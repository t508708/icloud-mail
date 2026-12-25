package hmesync

import (
	"context"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
)

type rootCauseForwardingNativeBackend struct {
	NativeHMEBackend
	list        apple.ListResult
	updateCalls int
}

func (b *rootCauseForwardingNativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}

func (b *rootCauseForwardingNativeBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	return b.list, nil
}

func (b *rootCauseForwardingNativeBackend) NativeHMEUpdateForwardTo(context.Context, int64, string) error {
	b.updateCalls++
	return nil
}

type rootCauseForwardingRepo struct {
	*nativeFirstRenewalRepo
	savedForwardTo string
}

func (r *rootCauseForwardingRepo) ReplaceAccountHMEForwardingSnapshot(_ context.Context, _ int64, selected string, _ []string, _ time.Time) error {
	r.savedForwardTo = selected
	return nil
}

func (r *rootCauseForwardingRepo) GetAccountPendingFirstAliasForward(context.Context, int64) (string, error) {
	return "", nil
}

func (r *rootCauseForwardingRepo) ClearAccountPendingFirstAliasForward(context.Context, int64) error {
	return nil
}

func (r *rootCauseForwardingRepo) SaveAccountForwardTo(_ context.Context, _ int64, target string) error {
	r.savedForwardTo = target
	return nil
}

func (r *rootCauseForwardingRepo) UpsertAliases(context.Context, int64, []domain.Alias) error {
	return nil
}

func TestForwardingOperationsDoNotWakeAppleAccountManagementDemand(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	repo := &rootCauseForwardingRepo{
		nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
			account: domain.Account{
				ID:          82,
				Email:       "native82@icloud.com",
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeNative,
			},
			nativeSession: domain.NativeSession{
				AccountID:       82,
				Status:          "authenticated",
				HasMMEToken:     true,
				AuthenticatedAt: &now,
				LastValidatedAt: &now,
			},
			hasNative:  true,
			autoStates: map[string]domain.AccountAutoLoginState{},
		},
	}
	backend := &rootCauseForwardingNativeBackend{
		list: apple.ListResult{
			SelectedForwardTo: "native82@icloud.com",
			ForwardToEmails:   []string{"native82@icloud.com", "alt@example.com"},
		},
	}
	svc, err := New(repo, stubSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.nativeHME = backend
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, targets, err := svc.LoadForwardingTargets(context.Background(), 82); err != nil {
		t.Fatalf("LoadForwardingTargets: %v", err)
	} else if len(targets) != 2 {
		t.Fatalf("targets = %v, want 2", targets)
	}
	if svc.HasExplicitManagementDemand(82) {
		t.Fatal("LoadForwardingTargets must not wake apple_account explicit management demand")
	}

	if err := svc.UpdateAccountForwardTo(context.Background(), 82, "native82@icloud.com"); err != nil {
		t.Fatalf("UpdateAccountForwardTo: %v", err)
	}
	if svc.HasExplicitManagementDemand(82) {
		t.Fatal("UpdateAccountForwardTo must not wake apple_account explicit management demand")
	}
}

func TestNativeFirstStopsPeriodicAppleAccountTTLRenewalAndExpiryRelogin(t *testing.T) {
	baseNow := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	authAt := baseNow.Add(-5 * time.Minute)
	oldDemand := baseNow.Add(-6 * time.Minute) // satisfied by authAt/lastSuccessAt
	expiresAt := baseNow.Add(10 * time.Minute) // 15m TTL session

	acctSess := apple.AccountSession{
		AppleID:         "native80@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-1",
		AuthenticatedAt: authAt,
		RefreshedAt:     authAt,
		ExpiresAt:       expiresAt,
	}
	now := baseNow
	repo := &nativeFirstRenewalRepo{
		account: domain.Account{
			ID:          80,
			Email:       "native80@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
		nativeSession: domain.NativeSession{
			AccountID:       80,
			Status:          "authenticated",
			HasMMEToken:     true,
			AuthenticatedAt: &authAt,
			LastValidatedAt: &authAt,
		},
		hasNative:    true,
		nativeDevice: domain.NativeDevice{AccountID: 80},
		hasDevice:    true,
		accountSession: domain.AppleWebSession{
			AccountID:       80,
			AppleID:         "native80@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, acctSess),
			LastValidatedAt: &authAt,
		},
		hasAccountSess: true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             80,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-native",
		},
		hasAutoCfg: true,
		autoStates: map[string]domain.AccountAutoLoginState{
			domain.AutoLoginChannelAppleAccount: {
				AccountID:      80,
				Channel:        domain.AutoLoginChannelAppleAccount,
				ConfigRevision: 1,
				Status:         "authenticated",
				LastSuccessAt:  &authAt,
				DemandedAt:     &oldDemand, // stale historical demand already satisfied
			},
		},
	}
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		func(s *Service) {
			s.now = func() time.Time { return now }
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1) Satisfied historical demanded_at must not keep channel demanded.
	if demanded, err := svc.automaticChannelDemanded(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || demanded {
		t.Fatalf("satisfied historical demand should not stay pending: (%v, %v)", demanded, err)
	}

	// 2) Active 15m TTL apple_account session on Native-First must NOT schedule 13m proactive renewal.
	if info, err := svc.GetAccountSession(context.Background(), 80); err != nil || info.Status != StatusAuthenticated {
		t.Fatalf("GetAccountSession = (%+v, %v), want authenticated", info, err)
	} else if wake := svc.nextAutomaticLoginWake(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount, info); !wake.IsZero() {
		t.Fatalf("Native-First apple_account must not schedule TTL renewal, got wake=%v", wake)
	}
	if _, next, err := svc.nextAutomaticLogin(context.Background(), 80); err != nil || !next.IsZero() {
		t.Fatalf("expected zero schedule while authenticated on Native-First, got next=%v err=%v", next, err)
	}

	// 3) After 15m TTL expires, Native-First must NOT auto-relogin apple_account either.
	now = expiresAt.Add(time.Minute)
	if svc.automaticChannelDue(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount) {
		t.Fatal("expired apple_account on Native-First must not be due for background relogin")
	}
	if _, next, err := svc.nextAutomaticLogin(context.Background(), 80); err != nil || !next.IsZero() {
		t.Fatalf("expected zero schedule after 15m expiry on Native-First, got next=%v err=%v", next, err)
	}
}

func TestExplicitConnectSkipsRedundantWebSupplementWhenNativeReady(t *testing.T) {
	now := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
	repo := &nativeFirstRenewalRepo{
		account: domain.Account{
			ID:          83,
			Email:       "native83@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
		nativeSession: domain.NativeSession{
			AccountID:       83,
			Status:          "authenticated",
			HasMMEToken:     true,
			AuthenticatedAt: &now,
			LastValidatedAt: &now,
		},
		hasNative:    true,
		nativeDevice: domain.NativeDevice{AccountID: 83},
		hasDevice:    true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             83,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-native",
		},
		hasAutoCfg: true,
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		func(s *Service) {
			s.now = func() time.Time { return now }
			s.nativeHME = &rootCauseForwardingNativeBackend{
				list: apple.ListResult{SelectedForwardTo: "native83@icloud.com"},
			}
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	info, err := svc.RequestHMEConnection(context.Background(), 1, 83, domain.HMEIntentConnect)
	if err != nil {
		t.Fatalf("RequestHMEConnection: %v", err)
	}
	if !info.Satisfies(domain.HMEIntentConnect) {
		t.Fatalf("expected connect satisfied natively, got %+v", info)
	}
	if len(repo.autoStates) != 0 {
		t.Fatalf("expected no redundant web auto-login demand when native is ready, got states=%+v", repo.autoStates)
	}
}
