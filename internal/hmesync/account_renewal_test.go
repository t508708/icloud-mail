package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type manualRenewalClient struct {
	stubAppleClient
	accountCalls, webCalls int
}

func (c *manualRenewalClient) RefreshAccountSession(ctx context.Context, session apple.AccountSession) (apple.AccountSession, error) {
	if !netproxy.ManualEgress(ctx) {
		return session, errors.New("missing manual context")
	}
	c.accountCalls++
	return session, context.Canceled
}

func (c *manualRenewalClient) Validate(ctx context.Context, session apple.Session) (apple.Session, error) {
	if !netproxy.ManualEgress(ctx) {
		return session, errors.New("missing manual context")
	}
	c.webCalls++
	return session, &apple.Error{StatusCode: 429, Kind: apple.ErrRateLimited}
}

func TestManualKeepAliveBothChannelsIgnoreRenewalIntervals(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	account := domain.Account{ID: 42, Email: "user@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
	managed := apple.AccountSession{AppleID: account.Email, Region: apple.RegionGlobal, APIKey: "key", SCNT: "scnt", AuthenticatedAt: now, RefreshedAt: now, ExpiresAt: now.Add(time.Hour), RefreshFailures: 2, RefreshAfter: now.Add(time.Hour)}
	web := apple.Session{AppleID: account.Email, Region: apple.RegionGlobal, DSID: "123"}
	raw, err := json.Marshal(web)
	if err != nil {
		t.Fatal(err)
	}
	repo := &nativeFirstRenewalRepo{account: account, hasAccountSess: true, hasWebSess: true,
		accountSession: domain.AppleWebSession{AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionGlobal), Authenticated: true, Ciphertext: encodeTestAccountSession(t, managed), LastValidatedAt: &now},
		webSession:     domain.AppleWebSession{AccountID: account.ID, AppleID: account.Email, Region: string(apple.RegionGlobal), Authenticated: true, Ciphertext: string(raw), LastValidatedAt: &now},
	}
	client := &manualRenewalClient{}
	svc, err := New(repo, plainSessionCipher{}, client, stubLocker{}, func(s *Service) { s.now = func() time.Time { return now } })
	if err != nil {
		t.Fatal(err)
	}
	result := svc.KeepAliveWebSessionsManual(context.Background(), account.ID)
	if client.accountCalls != 1 || client.webCalls != 1 || !errors.Is(result.AppleAccount, context.Canceled) || !errors.Is(result.ICloudWeb, ErrRateLimited) {
		t.Fatalf("account calls=%d web calls=%d result=%+v", client.accountCalls, client.webCalls, result)
	}
}

func TestRenewalSpacingAndWorkerLimit(t *testing.T) {
	if accountRenewalMaxConcurrency != 2 {
		t.Fatal("renewal worker limit must be two")
	}
	for i := 0; i < 32; i++ {
		if gap := standbyHealJitter(accountRenewalGapMin, accountRenewalGapSpread); gap < 1500*time.Millisecond || gap >= 4*time.Second {
			t.Fatalf("renewal spacing: %v", gap)
		}
	}
}

type renewalStartupRepo struct {
	Repository
	cutoff time.Time
	cancel context.CancelFunc
}

func (r *renewalStartupRepo) RecoverStaleAutoLoginStates(_ context.Context, cutoff time.Time) (int64, error) {
	r.cutoff = cutoff
	return 0, nil
}

func (r *renewalStartupRepo) ListDueAppleAccountSessionIDs(context.Context, time.Time, int, int64) ([]int64, error) {
	r.cancel()
	return nil, nil
}

func TestAccountRenewalStartupUsesServiceBootTime(t *testing.T) {
	boot := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := boot
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := &renewalStartupRepo{cancel: cancel}
	s, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.autoLoginWait = func(context.Context, time.Duration) error { return nil }
	})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	s.runAccountSessionRenewal(ctx, nil, make(chan time.Time))
	if !s.bootAt.Equal(boot) || !repo.cutoff.Equal(boot) {
		t.Fatalf("startup would include new login attempts: boot=%s cutoff=%s now=%s", s.bootAt, repo.cutoff, now)
	}
}

type nativeFirstRenewalRepo struct {
	Repository
	account        domain.Account
	nativeSession  domain.NativeSession
	hasNative      bool
	nativeDevice   domain.NativeDevice
	hasDevice      bool
	accountSession domain.AppleWebSession
	hasAccountSess bool
	webSession     domain.AppleWebSession
	hasWebSess     bool
	autoCfg        domain.AccountAutoLoginConfig
	hasAutoCfg     bool
	autoStates     map[string]domain.AccountAutoLoginState
}

func (r *nativeFirstRenewalRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	if r.hasNative && r.nativeSession.AccountID == id {
		return r.nativeSession, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	if r.hasDevice && r.nativeDevice.AccountID == id {
		return r.nativeDevice, nil
	}
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	if r.hasAccountSess && r.accountSession.AccountID == id {
		return r.accountSession, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) UpsertAppleAccountSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.accountSession = row
	r.hasAccountSess = true
	return row, nil
}

func (r *nativeFirstRenewalRepo) DeleteAppleAccountSession(context.Context, int64) error {
	r.hasAccountSess = false
	return nil
}

type readyLocalCodeCoordinator struct{}

func (readyLocalCodeCoordinator) LocalDeviceReady(context.Context, int64) (bool, error) {
	return true, nil
}
func (readyLocalCodeCoordinator) GetLocalDeviceStatus(context.Context, int64) (LocalDeviceStatus, error) {
	return LocalDeviceStatus{OnboardingCompleted: true, LocalCodeEligible: true, NativeSessionStatus: "authenticated"}, nil
}
func (readyLocalCodeCoordinator) WithCodePermit(ctx context.Context, _ int64, fn func(context.Context) error) error {
	return fn(ctx)
}
func (readyLocalCodeCoordinator) RegisterChallenge(context.Context, LocalCodeChallenge) (LocalCodeBinding, error) {
	return LocalCodeBinding{}, nil
}
func (readyLocalCodeCoordinator) WaitLocalCode(context.Context, int64, string, int64, int64) (string, error) {
	return "", nil
}

func (r *nativeFirstRenewalRepo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	if r.hasWebSess && r.webSession.AccountID == id {
		return r.webSession, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	if r.hasAutoCfg && r.autoCfg.AccountID == id {
		return r.autoCfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) ListEnabledAccountAutoLoginConfigs(context.Context) ([]domain.AccountAutoLoginConfig, error) {
	if r.hasAutoCfg && r.autoCfg.Enabled {
		return []domain.AccountAutoLoginConfig{r.autoCfg}, nil
	}
	return nil, nil
}

func (r *nativeFirstRenewalRepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	if st, ok := r.autoStates[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *nativeFirstRenewalRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	if r.autoStates == nil {
		r.autoStates = make(map[string]domain.AccountAutoLoginState)
	}
	r.autoStates[state.Channel] = state
	return nil
}

func encodeTestAccountSession(t *testing.T, sess apple.AccountSession) string {
	t.Helper()
	envelope := apple.Session{
		AppleID: sess.AppleID,
		Region:  sess.Region,
		Account: &sess,
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return "as1." + string(raw)
}

func TestNativeFirstAccountRenewalDefersHighFrequencyIDMSA(t *testing.T) {
	baseNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := baseNow

	confirmedAt := baseNow.Add(-10 * time.Minute)
	oldDemand := baseNow.Add(-20 * time.Minute)
	acctSess := apple.AccountSession{
		AppleID:         "native@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-1",
		AuthenticatedAt: confirmedAt,
		RefreshedAt:     confirmedAt,
		ExpiresAt:       baseNow.Add(5 * time.Minute),
	}

	repo := &nativeFirstRenewalRepo{
		account: domain.Account{
			ID:          101,
			Email:       "native@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
		nativeSession: domain.NativeSession{AccountID: 101, Status: "authenticated"},
		hasNative:     true,
		accountSession: domain.AppleWebSession{
			AccountID:       101,
			AppleID:         "native@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, acctSess),
			LastValidatedAt: &confirmedAt,
		},
		hasAccountSess: true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             101,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-cred",
		},
		hasAutoCfg: true,
		autoStates: map[string]domain.AccountAutoLoginState{
			domain.AutoLoginChannelAppleAccount: {
				AccountID:      101,
				Channel:        domain.AutoLoginChannelAppleAccount,
				ConfigRevision: 1,
				DemandedAt:     &oldDemand,
			},
		},
	}

	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. Healthy native session with already-satisfied historical DemandedAt must
	//    defer background idmsa.apple.com renewal even when short ExpiresAt is due or past.
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 101); err != nil || eligible {
		t.Fatalf("healthy native account should defer frequent idmsa renewal, got (%v, %v)", eligible, err)
	}
	now = baseNow.Add(30 * time.Minute) // past short 15m ExpiresAt, still well within 72h+jitter
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 101); err != nil || eligible {
		t.Fatalf("healthy native account should stay deferred after short ExpiresAt, got (%v, %v)", eligible, err)
	}

	// 2. New unsatisfied explicit demand (e.g. manual wake / on-demand flow) must pass immediately.
	freshDemand := now.Add(-time.Minute)
	st := repo.autoStates[domain.AutoLoginChannelAppleAccount]
	st.DemandedAt = &freshDemand
	repo.autoStates[domain.AutoLoginChannelAppleAccount] = st
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 101); err != nil || !eligible {
		t.Fatalf("fresh unsatisfied demand must not be blocked, got (%v, %v)", eligible, err)
	}

	// 3. Restore historical demand; under Native-First even after 96h+, a healthy
	//    native non-webmail account does NOT trigger periodic Web renewal without fresh demand.
	st.DemandedAt = &oldDemand
	repo.autoStates[domain.AutoLoginChannelAppleAccount] = st
	now = confirmedAt.Add(nativeFirstAccountWebRenewalBase + nativeFirstWebJitterSpread + time.Minute)
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 101); err != nil || eligible {
		t.Fatalf("healthy native account should stay quiet without explicit demand even past 96h, got (%v, %v)", eligible, err)
	}

	// 4. Unauthenticated native session must keep normal background renewal without deferral.
	now = baseNow
	repo.nativeSession.Status = "unauthenticated"
	repo.account.ReceiveMode = domain.ReceiveModeWebmail
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 101); err != nil || !eligible {
		t.Fatalf("unauthenticated native account must keep normal background renewal, got (%v, %v)", eligible, err)
	}

	// 5. Verify jitter bounds [72h, 96h), per-cycle stability, and cross-account spread.
	seen := make(map[time.Duration]bool)
	for id := int64(1); id <= 16; id++ {
		d1 := effectiveNativeFirstAccountWebRenewalInterval(id, &confirmedAt)
		d2 := effectiveNativeFirstAccountWebRenewalInterval(id, &confirmedAt)
		if d1 != d2 {
			t.Fatalf("jitter must be stable within same cycle for account %d: %v vs %v", id, d1, d2)
		}
		if d1 < nativeFirstAccountWebRenewalBase || d1 >= nativeFirstAccountWebRenewalBase+nativeFirstWebJitterSpread {
			t.Fatalf("interval out of [72h,96h) range for account %d: %v", id, d1)
		}
		seen[d1] = true
	}
	if len(seen) < 8 {
		t.Fatalf("expected randomized spread across accounts, only got %d unique intervals", len(seen))
	}
}

func TestNativeFirstICloudWebKeepAliveAndStandbyAutoHeal(t *testing.T) {
	baseNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	now := baseNow
	lastValidated := baseNow.Add(-50 * time.Hour) // older than 36h/48h, newer than 72h/96h

	repo := &nativeFirstRenewalRepo{
		account: domain.Account{
			ID:          202,
			Email:       "native2@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		},
		nativeSession: domain.NativeSession{AccountID: 202, Status: "authenticated"},
		hasNative:     true,
		nativeDevice:  domain.NativeDevice{AccountID: 202, DeviceCiphertext: "dev"},
		hasDevice:     true,
		webSession: domain.AppleWebSession{
			AccountID:       202,
			Authenticated:   true,
			LastValidatedAt: &lastValidated,
		},
		hasWebSess: true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             202,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-cred",
		},
		hasAutoCfg: true,
		autoStates: map[string]domain.AccountAutoLoginState{},
	}

	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		WithTrustedDeviceCodeContext(func(ctx context.Context) context.Context { return ctx }),
		func(s *Service) {
			s.now = func() time.Time { return now }
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. Healthy native non-webmail account stretches iCloud Web keepalive to [72h, 96h).
	ivNative := svc.effectiveICloudWebKeepAliveInterval(context.Background(), repo.account, &lastValidated)
	if ivNative < nativeFirstICloudWebKeepAliveBase || ivNative >= nativeFirstICloudWebKeepAliveBase+nativeFirstWebJitterSpread {
		t.Fatalf("native iCloud web keepalive interval = %v, want [72h,96h)", ivNative)
	}
	if due, err := svc.icloudWebKeepAliveDue(context.Background(), 202); err != nil || due {
		t.Fatalf("50h-old iCloud web session should not be due for healthy native account, got (%v, %v)", due, err)
	}

	// 2. Webmail receive mode keeps keepalive in [36h, 42h) so webmail cookies never lapse before 72h.
	webmailAcct := repo.account
	webmailAcct.ReceiveMode = domain.ReceiveModeWebmail
	ivWebmail := svc.effectiveICloudWebKeepAliveInterval(context.Background(), webmailAcct, &lastValidated)
	if ivWebmail < standbyICloudWebKeepAliveInterval || ivWebmail >= standbyICloudWebKeepAliveInterval+webmailKeepAliveJitterSpread {
		t.Fatalf("webmail iCloud web keepalive interval = %v, want [36h,42h)", ivWebmail)
	}

	// 3. Healthy native account with unauthenticated apple_account and no explicit demand must NOT
	//    be proactively logged in by automaticWebChannelEnabled.
	if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || enabled {
		t.Fatalf("unauthenticated standby web channel must stay idle for healthy native account without demand, got (%v, %v)", enabled, err)
	}

	// 4. Explicit demand immediately enables the channel for healthy native account.
	demandedAt := now
	repo.autoStates[domain.AutoLoginChannelAppleAccount] = domain.AccountAutoLoginState{
		AccountID:      202,
		Channel:        domain.AutoLoginChannelAppleAccount,
		ConfigRevision: 1,
		DemandedAt:     &demandedAt,
	}
	if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || !enabled {
		t.Fatalf("explicitly demanded channel must be enabled immediately, got (%v, %v)", enabled, err)
	}
	delete(repo.autoStates, domain.AutoLoginChannelAppleAccount)

	// 5. Authenticated standby session stays quiet for healthy native non-webmail account
	//    even after 120h+ without explicit demand, while pure webmail / non-native accounts still auto-heal.
	acctSess := apple.AccountSession{
		AppleID:         "native2@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-2",
		AuthenticatedAt: lastValidated,
		RefreshedAt:     lastValidated,
		ExpiresAt:       baseNow.Add(time.Hour),
	}
	repo.accountSession = domain.AppleWebSession{
		AccountID:       202,
		AppleID:         "native2@icloud.com",
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTestAccountSession(t, acctSess),
		LastValidatedAt: &lastValidated,
	}
	repo.hasAccountSess = true
	if allowed, err := svc.standbyWebAutoHealAllowed(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || allowed {
		t.Fatalf("50h-old standby session must stay quiet for healthy native account, got (%v, %v)", allowed, err)
	}
	now = lastValidated.Add(nativeFirstStandbyRefreshBase + nativeFirstWebJitterSpread + time.Minute)
	acctSess.ExpiresAt = now.Add(time.Hour)
	repo.accountSession.Ciphertext = encodeTestAccountSession(t, acctSess)
	if allowed, err := svc.standbyWebAutoHealAllowed(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || allowed {
		t.Fatalf("healthy native non-webmail account must not trigger periodic standby web refresh, got (%v, %v)", allowed, err)
	}
	if allowed, err := svc.standbyWebAutoHealAllowed(context.Background(), webmailAcct, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || !allowed {
		t.Fatalf("explicit webmail account must still allow standby web refresh, got (%v, %v)", allowed, err)
	}

	// 6. Custom mailbox accounts remain completely excluded from background web renewal.
	customAcct := repo.account
	customAcct.MailboxType = domain.MailboxTypeCustom
	repo.account = customAcct
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 202); err != nil || eligible {
		t.Fatalf("custom mailbox account must remain excluded, got (%v, %v)", eligible, err)
	}
}

type silentOnDemandRenewalRepo struct {
	*nativeFirstRenewalRepo
	schedule       domain.AliasCreationSchedule
	hasSchedule    bool
	resetHealCalls int
	lastResetKey   string
}

func (r *silentOnDemandRenewalRepo) GetAliasCreationSchedule(_ context.Context, id int64) (domain.AliasCreationSchedule, error) {
	if r.hasSchedule && r.schedule.AccountID == id {
		return r.schedule, nil
	}
	return domain.AliasCreationSchedule{}, store.ErrNotFound
}

func (r *silentOnDemandRenewalRepo) ResetAccountSelfHeal(_ context.Context, _ int64, reason string, _ time.Time) error {
	r.resetHealCalls++
	r.lastResetKey = reason
	return nil
}

type stubAutoLoginCipher struct {
	plainSessionCipher
	creds secure.AccountAutoLoginCredentials
}

func (c stubAutoLoginCipher) DecryptAccountAutoLoginV2(int64, string, string) (secure.AccountAutoLoginCredentials, error) {
	return c.creds, nil
}

func (c stubAutoLoginCipher) DecryptAccountAutoLogin(string, string) (secure.AccountAutoLoginCredentials, error) {
	return c.creds, nil
}

func TestSilentOnDemandWebOnlyAccountPrecisionSilenceAndDemandWindow(t *testing.T) {
	baseNow := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	now := baseNow
	confirmedAt := baseNow.Add(-10 * time.Minute)
	acctSess := apple.AccountSession{
		AppleID:         "webonly@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-1",
		AuthenticatedAt: confirmedAt,
		RefreshedAt:     confirmedAt,
		ExpiresAt:       baseNow.Add(5 * time.Minute),
	}

	baseRepo := &nativeFirstRenewalRepo{
		account: domain.Account{
			ID:          303,
			Email:       "webonly@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeWebmail,
		},
		hasNative: false,
		accountSession: domain.AppleWebSession{
			AccountID:       303,
			AppleID:         "webonly@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, acctSess),
			LastValidatedAt: &confirmedAt,
		},
		hasAccountSess: true,
		autoCfg: domain.AccountAutoLoginConfig{
			AccountID:             303,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceURL,
			CredentialsCiphertext: "enc-ondemand",
		},
		hasAutoCfg: true,
		autoStates: map[string]domain.AccountAutoLoginState{},
	}
	repo := &silentOnDemandRenewalRepo{
		nativeFirstRenewalRepo: baseRepo,
		schedule:               domain.AliasCreationSchedule{AccountID: 303, Enabled: false},
		hasSchedule:            true,
	}
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceURL,
			CodeURL:          "https://code.example.com/otp",
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// 1. All 5 conditions satisfied: background apple_account renewal, proactive wake,
	//    and automaticWebChannelEnabled(apple_account) all stay silent.
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || eligible {
		t.Fatalf("idle on-demand web-only account must skip background renewal, got (%v, %v)", eligible, err)
	}
	if wake := svc.nextAutomaticLoginWake(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount, SessionInfo{Status: StatusAuthenticated, ExpiresAt: &acctSess.ExpiresAt, AuthenticatedAt: &confirmedAt}); !wake.IsZero() {
		t.Fatalf("idle on-demand web-only account must have zero proactive wake, got %v", wake)
	}
	if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || enabled {
		t.Fatalf("idle on-demand web-only apple_account channel must stay silent, got (%v, %v)", enabled, err)
	}

	// 2. Explicit 30-minute management demand window temporarily resumes renewal/wake,
	//    and expires automatically after 30 minutes.
	svc.MarkExplicitManagementDemand(303)
	if !svc.HasExplicitManagementDemand(303) {
		t.Fatal("expected explicit management demand to be active")
	}
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || !eligible {
		t.Fatalf("active explicit management window must allow background renewal, got (%v, %v)", eligible, err)
	}
	now = baseNow.Add(31 * time.Minute)
	if svc.HasExplicitManagementDemand(303) {
		t.Fatal("expected explicit management demand window to expire after 30m")
	}
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || eligible {
		t.Fatalf("expired management window must restore silence, got (%v, %v)", eligible, err)
	}
	now = baseNow

	// 3. Enabling AliasCreationSchedule preserves active HME keepalive immediately.
	repo.schedule.Enabled = true
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || !eligible {
		t.Fatalf("active AliasCreationSchedule must keep apple_account alive, got (%v, %v)", eligible, err)
	}
	repo.schedule.Enabled = false

	// 4. Unsatisfied DemandedAt resumes renewal immediately.
	demand := baseNow.Add(-time.Minute)
	repo.autoStates[domain.AutoLoginChannelAppleAccount] = domain.AccountAutoLoginState{
		AccountID:      303,
		Channel:        domain.AutoLoginChannelAppleAccount,
		ConfigRevision: 1,
		DemandedAt:     &demand,
	}
	if eligible, err := svc.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || !eligible {
		t.Fatalf("unsatisfied DemandedAt must resume renewal, got (%v, %v)", eligible, err)
	}
	delete(repo.autoStates, domain.AutoLoginChannelAppleAccount)

	// 5. Policy != on_demand keeps standard keepalive active.
	svcAlways, err := New(repo, stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceURL,
			CodeURL:          "https://code.example.com/otp",
			WebChannelPolicy: "",
		},
	}, stubAppleClient{}, stubLocker{}, func(s *Service) { s.now = func() time.Time { return now } })
	if err != nil {
		t.Fatalf("New(always): %v", err)
	}
	if eligible, err := svcAlways.accountEligibleForBackgroundAccountRenewal(context.Background(), 303); err != nil || !eligible {
		t.Fatalf("non-on_demand policy must keep normal renewal, got (%v, %v)", eligible, err)
	}

	// 6. healStandbyWebAccount with local device skips apple_account for idle on-demand web-only account.
	repo.autoCfg.CodeSource = domain.AutoLoginCodeSourceTrustedDeviceLocal
	svcLocal, err := New(repo, stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		WithTrustedDeviceCodeContext(func(ctx context.Context) context.Context { return ctx }),
		func(s *Service) { s.now = func() time.Time { return now } },
	)
	if err != nil {
		t.Fatalf("New(local): %v", err)
	}
	repo.hasAccountSess = false
	repo.hasWebSess = true
	repo.webSession = domain.AppleWebSession{AccountID: 303, Authenticated: true, LastValidatedAt: &confirmedAt}
	svcLocal.healStandbyWebAccount(context.Background(), 303, nil)
	if st, exists := repo.autoStates[domain.AutoLoginChannelAppleAccount]; exists && st.DemandedAt != nil {
		t.Fatalf("healStandbyWebAccount must skip apple_account for silent on-demand web-only account, got %+v", st)
	}
}

func TestAccountRenewalTickDelayJitterRange(t *testing.T) {
	sawUpperHalf := false
	for i := 0; i < 128; i++ {
		d := accountRenewalTickDelay()
		if d < 25*time.Second || d > 35*time.Second {
			t.Fatalf("accountRenewalTickDelay() = %v, want [25s, 35s]", d)
		}
		if d > 30*time.Second {
			sawUpperHalf = true
		}
	}
	if !sawUpperHalf {
		t.Fatal("accountRenewalTickDelay() never exceeded 30s across 128 samples")
	}
}

func TestResetSelfHealOnWebAuthOnlyUnlocksMatchingWebmailChannel(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	repo := &silentOnDemandRenewalRepo{nativeFirstRenewalRepo: &nativeFirstRenewalRepo{}}
	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	imapAcct := domain.Account{ID: 11, ReceiveMode: domain.ReceiveModeIMAP}
	webmailAcct := domain.Account{ID: 12, ReceiveMode: domain.ReceiveModeWebmail}

	svc.resetSelfHealOnWebAuth(context.Background(), imapAcct, domain.AutoLoginChannelICloudWeb, "web_session_authenticated")
	svc.resetSelfHealOnWebAuth(context.Background(), webmailAcct, domain.AutoLoginChannelAppleAccount, "web_session_authenticated")
	if repo.resetHealCalls != 0 {
		t.Fatalf("mismatched channel/receive_mode must not reset self-heal, got %d", repo.resetHealCalls)
	}

	svc.resetSelfHealOnWebAuth(context.Background(), webmailAcct, domain.AutoLoginChannelICloudWeb, "auto_login_web_recovered")
	if repo.resetHealCalls != 1 || repo.lastResetKey != "auto_login_web_recovered" {
		t.Fatalf("matching icloud_web + webmail must reset self-heal once, got calls=%d reason=%q", repo.resetHealCalls, repo.lastResetKey)
	}
}

func TestRepeatedReconnectDemandAdvancesPastLastConfirmedAndClearsSilence(t *testing.T) {
	firstDemand := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	confirmedAt := firstDemand.Add(2 * time.Minute)
	now := confirmedAt.Add(30 * time.Minute)
	expiredAt := confirmedAt.Add(15 * time.Minute)

	acctSess := apple.AccountSession{
		AppleID:         "reconnect@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "api-key",
		SCNT:            "scnt-1",
		AuthenticatedAt: confirmedAt,
		RefreshedAt:     confirmedAt,
		ExpiresAt:       expiredAt,
	}
	repo := &silentOnDemandRenewalRepo{
		nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
			account: domain.Account{
				ID:          304,
				Email:       "reconnect@icloud.com",
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeIMAP,
			},
			accountSession: domain.AppleWebSession{
				AccountID:       304,
				AppleID:         "reconnect@icloud.com",
				Region:          string(apple.RegionGlobal),
				Authenticated:   true,
				Ciphertext:      encodeTestAccountSession(t, acctSess),
				LastValidatedAt: &confirmedAt,
			},
			hasAccountSess: true,
			autoCfg: domain.AccountAutoLoginConfig{
				AccountID:             304,
				Enabled:               true,
				Revision:              1,
				CodeSource:            domain.AutoLoginCodeSourceURL,
				CredentialsCiphertext: "enc-ondemand",
			},
			hasAutoCfg: true,
			autoStates: map[string]domain.AccountAutoLoginState{
				domain.AutoLoginChannelAppleAccount: {
					AccountID:      304,
					Channel:        domain.AutoLoginChannelAppleAccount,
					ConfigRevision: 1,
					Status:         "authenticated",
					LastSuccessAt:  &confirmedAt,
					DemandedAt:     &firstDemand,
				},
			},
		},
		schedule:    domain.AliasCreationSchedule{AccountID: 304, Enabled: false},
		hasSchedule: true,
	}
	cipher := stubAutoLoginCipher{
		creds: secure.AccountAutoLoginCredentials{
			Password:         "secret-pass",
			CodeSource:       domain.AutoLoginCodeSourceURL,
			CodeURL:          "https://code.example.com/otp",
			WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
		},
	}
	svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Historical DemandedAt < lastConfirmed stays silent after session expires.
	if !svc.isSilentOnDemandWebOnlyAccount(context.Background(), repo.account, repo.autoCfg) {
		t.Fatal("stale DemandedAt before lastConfirmed should remain silent")
	}

	// Repeated explicit reconnect advances DemandedAt to now (> lastConfirmed), clearing silence.
	reconnectedAt := now
	st := repo.autoStates[domain.AutoLoginChannelAppleAccount]
	st.Status = "idle"
	st.DemandedAt = &reconnectedAt
	repo.autoStates[domain.AutoLoginChannelAppleAccount] = st

	if svc.isSilentOnDemandWebOnlyAccount(context.Background(), repo.account, repo.autoCfg) {
		t.Fatal("advanced DemandedAt after session expiry must clear silence")
	}
	if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || !enabled {
		t.Fatalf("expected apple_account channel enabled after repeated reconnect demand, got (%v, %v)", enabled, err)
	}
	if _, next, err := svc.nextAutomaticLogin(context.Background(), 304); err != nil || next.IsZero() || next.After(now) {
		t.Fatalf("expected immediate recovery schedule after repeated reconnect demand, got next=%v err=%v", next, err)
	}
}

func TestMarkExplicitManagementDemandWakesAutoLoginAndRecoversExpiredWebOnlyAccount(t *testing.T) {
	baseNow := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	cases := []struct {
		name           string
		hasAccountSess bool
	}{
		{name: "no_login_history_no_session", hasAccountSess: false},
		{name: "expired_management_session", hasAccountSess: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := baseNow
			expiredAt := baseNow.Add(-15 * time.Minute)
			confirmedAt := baseNow.Add(-45 * time.Minute)
			acctSess := apple.AccountSession{
				AppleID:         "webmanage@icloud.com",
				Region:          apple.RegionGlobal,
				APIKey:          "api-key",
				SCNT:            "scnt-1",
				AuthenticatedAt: confirmedAt,
				RefreshedAt:     confirmedAt,
				ExpiresAt:       expiredAt,
			}
			repo := &silentOnDemandRenewalRepo{
				nativeFirstRenewalRepo: &nativeFirstRenewalRepo{
					account: domain.Account{
						ID:          305,
						Email:       "webmanage@icloud.com",
						Enabled:     true,
						MailboxType: domain.MailboxTypeICloud,
						ReceiveMode: domain.ReceiveModeIMAP,
					},
					accountSession: domain.AppleWebSession{
						AccountID:       305,
						AppleID:         "webmanage@icloud.com",
						Region:          string(apple.RegionGlobal),
						Authenticated:   true,
						Ciphertext:      encodeTestAccountSession(t, acctSess),
						LastValidatedAt: &confirmedAt,
					},
					hasAccountSess: tc.hasAccountSess,
					autoCfg: domain.AccountAutoLoginConfig{
						AccountID:             305,
						Enabled:               true,
						Revision:              1,
						CodeSource:            domain.AutoLoginCodeSourceURL,
						CredentialsCiphertext: "enc-ondemand",
					},
					hasAutoCfg: true,
					autoStates: map[string]domain.AccountAutoLoginState{},
				},
				schedule:    domain.AliasCreationSchedule{AccountID: 305, Enabled: false},
				hasSchedule: true,
			}
			cipher := stubAutoLoginCipher{
				creds: secure.AccountAutoLoginCredentials{
					Password:         "secret-pass",
					CodeSource:       domain.AutoLoginCodeSourceURL,
					CodeURL:          "https://code.example.com/otp",
					WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
				},
			}
			svc, err := New(repo, cipher, stubAppleClient{}, stubLocker{}, func(s *Service) {
				s.now = func() time.Time { return now }
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			// Before explicit management demand: silent and scheduler has zero deadline.
			if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || enabled {
				t.Fatalf("expected apple_account disabled while silent, got (%v, %v)", enabled, err)
			}
			if _, next, err := svc.nextAutomaticLogin(context.Background(), 305); err != nil || !next.IsZero() {
				t.Fatalf("expected zero schedule while silent, got next=%v err=%v", next, err)
			}

			// MarkExplicitManagementDemand must notify auto-login loop and make apple_account immediately due.
			svc.MarkExplicitManagementDemand(305)
			select {
			case <-svc.autoLoginWake:
			default:
				t.Fatal("MarkExplicitManagementDemand must signal autoLoginWake")
			}
			events := svc.takeAutomaticLoginEvents()
			if _, ok := events[305]; !ok {
				t.Fatalf("MarkExplicitManagementDemand must queue account 305 event, got %v", events)
			}
			if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || !enabled {
				t.Fatalf("expected apple_account enabled inside 30m management window, got (%v, %v)", enabled, err)
			}
			if !svc.automaticChannelDue(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount) {
				t.Fatal("expected apple_account channel due for recovery inside 30m management window")
			}
			if _, next, err := svc.nextAutomaticLogin(context.Background(), 305); err != nil || next.IsZero() || next.After(now) {
				t.Fatalf("expected immediate auto-login recovery schedule inside 30m window, got next=%v err=%v", next, err)
			}

			// After 30m window expires, silence returns.
			now = baseNow.Add(31 * time.Minute)
			if enabled, err := svc.automaticWebChannelEnabled(context.Background(), repo.account, repo.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || enabled {
				t.Fatalf("expected apple_account silent again after 30m window, got (%v, %v)", enabled, err)
			}
		})
	}
}
