package applefamily

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type rc19PlusRepo struct {
	Repository
	account       domain.Account
	native        domain.NativeSession
	storeS        store.AppleStoreSession
	snap          store.ApplePlusSnapshot
	listFamilyErr error
}

func (r *rc19PlusRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	return r.account, nil
}
func (r *rc19PlusRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	return r.native, nil
}
func (r *rc19PlusRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return r.storeS, nil
}
func (r *rc19PlusRepo) GetApplePlusSnapshot(_ context.Context, _ int64) (store.ApplePlusSnapshot, error) {
	return r.snap, nil
}
func (r *rc19PlusRepo) GetApplePlusSnapshotGeneration(_ context.Context, _ int64) (int64, error) {
	return r.snap.Generation, nil
}
func (r *rc19PlusRepo) SaveApplePlusSnapshot(_ context.Context, _ store.ApplePlusSnapshot, _, _ string) error {
	return nil
}
func (r *rc19PlusRepo) ListApplePurchases(_ context.Context, _, _ int64, _ string) ([]store.ApplePurchaseAttempt, error) {
	return nil, nil
}
func (r *rc19PlusRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, store.ErrNotFound
}
func (r *rc19PlusRepo) ListFamilyOverview(_ context.Context, _, _ string, _, _ int) ([]store.FamilyOverviewRow, int, error) {
	if r.listFamilyErr != nil {
		return nil, 0, r.listFamilyErr
	}
	return nil, 0, nil
}

func TestRC19_CachedPlusOverviewDecouplesStoreAndNativeVersion(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	nativeCipher := "native-session-v1"
	oldStoreCipher := "store-session-old"
	newStoreCipher := "store-session-new"

	repo := &rc19PlusRepo{
		account: domain.Account{ID: 7, Email: "u7@icloud.com", AppleLoginID: "u7@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
		native:  domain.NativeSession{AccountID: 7, AppleID: "u7@icloud.com", Status: "authenticated", SessionCiphertext: nativeCipher},
		storeS:  store.AppleStoreSession{AccountID: 7, AppleID: "u7@icloud.com", Status: "authenticated", Ciphertext: newStoreCipher},
		snap: store.ApplePlusSnapshot{
			AccountID:     7,
			AppleID:       "u7@icloud.com",
			NativeVersion: PlusSessionVersion(nativeCipher, "authenticated"),
			StoreVersion:  PlusSessionVersion(oldStoreCipher, "authenticated"),
			JSON:          `{"storage":{"available":true,"over_quota":true,"total_bytes":53687091200,"used_bytes":53687091200,"available_bytes":0},"subscription":{"checked":true,"present":true,"plan_name":"OldPlan"}}`,
			ObservedAt:    now,
		},
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	overview, err := svc.cachedPlusOverview(context.Background(), 7, 1)
	if err != nil {
		t.Fatalf("cachedPlusOverview: %v", err)
	}
	if !overview.Storage.Available || !overview.Storage.OverQuota || !overview.Storage.IsFull() {
		t.Fatalf("real-time storage must survive store version mismatch, got %+v", overview.Storage)
	}
	if overview.Subscription.Checked || overview.Subscription.Present {
		t.Fatalf("stale store subscription must be cleared on store version mismatch, got %+v", overview.Subscription)
	}
}

func TestRC19_InteractiveSavedPasswordAllowedWhileAutoRemainsStrict(t *testing.T) {
	cipher := newW1CTestCipher(t)
	acc := domain.Account{ID: 41, Email: "u41@icloud.com", AppleLoginID: "u41@icloud.com", Enabled: true}
	ct, err := cipher.EncryptAccountAutoLoginV2(41, acc.AppleLoginID, secure.AccountAutoLoginCredentials{
		Password:   "SavedInteractive!41",
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
	})
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	repo := &w1cAutoLoginRepo{
		account: acc,
		hasCfg:  true,
		cfg: domain.AccountAutoLoginConfig{
			AccountID:             41,
			Enabled:               false, // 自动登录关闭，但已存密码
			Revision:              2,
			CredentialsCiphertext: ct,
		},
	}
	svc := &Service{repo: repo, cipher: cipher, now: time.Now}

	// 显式管理员交互路径允许使用已保存密码
	if !svc.hasInteractiveSavedPassword(context.Background(), acc) {
		t.Fatal("hasInteractiveSavedPassword must return true when password is stored even if auto-login disabled")
	}
	pwd, rev, err := svc.loadInteractiveSavedPassword(context.Background(), 41, 99)
	if err != nil || string(pwd) != "SavedInteractive!41" || rev != 2 {
		t.Fatalf("loadInteractiveSavedPassword(admin=99): pwd=%q rev=%d err=%v", string(pwd), rev, err)
	}

	// 后台自动上下文（adminID=0 / storeAutoContextKey / storeMaintenanceKey）必须严格拒绝
	if _, _, err := svc.loadInteractiveSavedPassword(context.Background(), 41, 0); !errors.Is(err, ErrSavedPasswordUnavailable) {
		t.Fatalf("adminID=0 must reject config.Enabled=false, got %v", err)
	}
	autoCtx := context.WithValue(context.Background(), storeAutoContextKey{}, int64(41))
	if _, _, err := svc.loadInteractiveSavedPassword(autoCtx, 41, 99); !errors.Is(err, ErrSavedPasswordUnavailable) {
		t.Fatalf("storeAutoContextKey must reject config.Enabled=false, got %v", err)
	}
	maintCtx := context.WithValue(context.Background(), storeMaintenanceKey{}, true)
	if _, _, err := svc.loadInteractiveSavedPassword(maintCtx, 41, 99); !errors.Is(err, ErrSavedPasswordUnavailable) {
		t.Fatalf("storeMaintenanceKey must reject config.Enabled=false, got %v", err)
	}
}

type rc19DiscoverClient struct {
	memberGSA
	discoverCalls int
	phones        []applenative.TrustedPhone
}

func (c *rc19DiscoverClient) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	c.discoverCalls++
	return applenative.PhoneDiscovery{
		Phones:             c.phones,
		TrustedDeviceCount: 1,
	}, nil
}

func TestRC19_DiscoverMemberAddPhonesFallback(t *testing.T) {
	now := time.Now().UTC()
	cli := &rc19DiscoverClient{
		phones: []applenative.TrustedPhone{{ID: 3, Label: "+1 •••• 8899"}},
	}
	svc := &Service{now: func() time.Time { return now }}
	ch := &memberAddChallenge{
		id:        "ch-27589",
		target:    domain.Account{ID: 88, Email: "sub88@icloud.com"},
		client:    cli,
		state:     &applenative.GSALogin{Continuation: "trustedDeviceSecondaryAuth"},
		method:    applenative.MethodTrustedDevice,
		expiresAt: now.Add(5 * time.Minute),
	}
	ch.verification.localCodeEligible = true

	if !svc.discoverMemberAddPhones(context.Background(), ch) {
		t.Fatal("expected discoverMemberAddPhones to succeed")
	}
	if cli.discoverCalls != 1 {
		t.Fatalf("expected 1 DiscoverPhones call, got %d", cli.discoverCalls)
	}
	res := ch.result()
	if len(res.TrustedPhones) != 1 || res.TrustedPhones[0].ID != 3 {
		t.Fatalf("expected refreshed trusted phones in challenge result, got %+v", res.TrustedPhones)
	}
}

func TestRC19_RefreshLatestStoreSessionClearsStaleSubscriptionOnRotation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	oldStore := store.AppleStoreSession{AccountID: 9, AppleID: "u9@icloud.com", Status: "authenticated", Ciphertext: "store-v1"}
	newStore := store.AppleStoreSession{AccountID: 9, AppleID: "u9@icloud.com", Status: "authenticated", Ciphertext: "store-v2"}
	repo := &rc19PlusRepo{
		account: domain.Account{ID: 9, Email: "u9@icloud.com", AppleLoginID: "u9@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud},
		storeS:  newStore,
	}
	svc := &Service{repo: repo, now: func() time.Time { return now }}
	overview := PlusOverview{
		AccountRole:         domain.AccountRolePrimary,
		NativeAuthenticated: true,
		StoreSession:        storeSessionDTO(oldStore),
		sourceStore:         oldStore,
		Subscription: applenative.ICloudSubscriptionInfo{
			Checked:       true,
			Present:       true,
			DisplayName:   "iCloud+ 50GB",
			StorageAmount: "50 GB",
			Cancellable:   true,
		},
		Capabilities: &FamilyCapabilities{
			StorageMode: "personal_paid",
			Items:       []CapabilityItem{{Key: "subscribe_50gb", State: "completed"}},
		},
		AvailableActions: []string{"downgrade_free"},
	}
	svc.refreshLatestStoreSession(context.Background(), 9, &overview)
	if overview.Subscription.Checked || overview.Subscription.Present || overview.Subscription.DisplayName != "" {
		t.Fatalf("rotated store session must clear stale in-memory subscription, got %+v", overview.Subscription)
	}
	if len(overview.AvailableActions) != 0 {
		t.Fatalf("rotated store session must recompute available actions after clearing subscription, got %v", overview.AvailableActions)
	}
	if overview.Capabilities == nil || overview.Capabilities.StorageMode == "personal_paid" {
		t.Fatalf("rotated store session must recompute Capabilities after clearing subscription, got %+v", overview.Capabilities)
	}
	foundSubscribe := false
	for _, item := range overview.Capabilities.Items {
		if item.Key == "subscribe_50gb" {
			foundSubscribe = true
			if item.State == "completed" {
				t.Fatalf("subscribe_50gb capability must not remain completed after subscription cleared: %+v", item)
			}
		}
	}
	if !foundSubscribe {
		t.Fatalf("expected subscribe_50gb capability item to exist, got %+v", overview.Capabilities.Items)
	}
	if overview.sourceStore.Ciphertext != newStore.Ciphertext {
		t.Fatalf("expected sourceStore updated to %q, got %q", newStore.Ciphertext, overview.sourceStore.Ciphertext)
	}

	// 即使 applyPlusCapabilities 读库失败，也不得保留旧快照的 personal_paid 与 subscribe_50gb=completed
	repoErr := &rc19PlusRepo{
		account:       repo.account,
		storeS:        newStore,
		listFamilyErr: errors.New("transient db failure"),
	}
	svcErr := &Service{repo: repoErr, now: func() time.Time { return now }}
	overviewFallback := PlusOverview{
		AccountRole:         domain.AccountRolePrimary,
		NativeAuthenticated: true,
		StoreSession:        storeSessionDTO(oldStore),
		sourceStore:         oldStore,
		Subscription: applenative.ICloudSubscriptionInfo{
			Checked:       true,
			Present:       true,
			DisplayName:   "iCloud+ 50GB",
			StorageAmount: "50 GB",
			Cancellable:   true,
		},
		Capabilities: &FamilyCapabilities{
			StorageMode: "personal_paid",
			Items:       []CapabilityItem{{Key: "subscribe_50gb", State: "completed"}},
		},
		AvailableActions: []string{"downgrade_free"},
	}
	svcErr.refreshLatestStoreSession(context.Background(), 9, &overviewFallback)
	if overviewFallback.Capabilities == nil || overviewFallback.Capabilities.StorageMode == "personal_paid" {
		t.Fatalf("fallback capability recompute must drop stale personal_paid, got %+v", overviewFallback.Capabilities)
	}
	foundFallbackSubscribe := false
	for _, item := range overviewFallback.Capabilities.Items {
		if item.Key == "subscribe_50gb" {
			foundFallbackSubscribe = true
			if item.State == "completed" {
				t.Fatalf("fallback recompute must not keep subscribe_50gb completed: %+v", item)
			}
		}
	}
	if !foundFallbackSubscribe {
		t.Fatalf("expected subscribe_50gb in fallback capabilities, got %+v", overviewFallback.Capabilities.Items)
	}

	// 同版本 Store 会话时必须保留有效订阅及对应可操作动作
	overviewSame := PlusOverview{
		AccountRole:  domain.AccountRolePrimary,
		StoreSession: storeSessionDTO(newStore),
		sourceStore:  newStore,
		Subscription: applenative.ICloudSubscriptionInfo{
			Checked:       true,
			Present:       true,
			DisplayName:   "iCloud+ 50GB",
			StorageAmount: "50 GB",
			Cancellable:   true,
		},
	}
	svc.refreshLatestStoreSession(context.Background(), 9, &overviewSame)
	if !overviewSame.Subscription.Checked || !overviewSame.Subscription.Present || overviewSame.Subscription.DisplayName != "iCloud+ 50GB" {
		t.Fatalf("same store version must preserve subscription, got %+v", overviewSame.Subscription)
	}
	if len(overviewSame.AvailableActions) != 1 || overviewSame.AvailableActions[0] != "downgrade_free" {
		t.Fatalf("expected downgrade_free action preserved, got %v", overviewSame.AvailableActions)
	}
}

type gsaStubRoundTripper struct {
	server *httptest.Server
	base   http.RoundTripper
}

func (rt gsaStubRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	target, err := url.Parse(rt.server.URL)
	if err != nil {
		return nil, err
	}
	clone.URL.Scheme = target.Scheme
	clone.URL.Host = target.Host
	return rt.base.RoundTrip(clone)
}

type rc19PhoneDiscoveryRepo struct {
	Repository
}

func (r *rc19PhoneDiscoveryRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func TestSecondaryAuthPhoneDiscovery28248Fallback(t *testing.T) {
	var mode string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/auth" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("scnt", "scnt-test")
		w.Header().Set("X-Apple-ID-Session-Id", "sess-test")
		w.WriteHeader(http.StatusInternalServerError)
		switch mode {
		case "28248_with_phone":
			_, _ = io.WriteString(w, `{
				"direct": {
					"twoSV": {
						"phoneNumberVerification": {
							"noTrustedDevices": true,
							"phoneNumber": {
								"id": 1,
								"numberWithDialCode": "+86 138••••01",
								"lastTwoDigits": "01",
								"pushMode": "sms"
							}
						}
					}
				},
				"serviceErrors": [{"code": "-28248", "message": "Verification codes can't be sent"}]
			}`)
		case "28248_empty":
			_, _ = io.WriteString(w, `{"serviceErrors": [{"code": "-28248", "message": "Verification codes can't be sent"}]}`)
		case "non_28248_500":
			_, _ = io.WriteString(w, `{"serviceErrors": [{"code": "-20101", "message": "Other upstream failure"}]}`)
		}
	}))
	defer srv.Close()

	newChallenge := func(continuation string) *nativeChallenge {
		client := applenative.NewGSAClient(
			gsaStubRoundTripper{server: srv, base: srv.Client().Transport},
			5*time.Second,
			func(context.Context) (map[string]string, error) {
				return map[string]string{
					"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
				}, nil
			},
		)
		return &nativeChallenge{
			account: domain.Account{ID: 88, Email: "sms@icloud.com", AppleLoginID: "sms@icloud.com"},
			client:  client,
			state: &applenative.GSALogin{
				ADSID:        "12345",
				Continuation: continuation,
			},
		}
	}

	svc := &Service{
		repo: &rc19PhoneDiscoveryRepo{},
		now:  func() time.Time { return time.Unix(1700000000, 0).UTC() },
	}

	t.Run("secondaryAuth -28248 with phone metadata degrades cleanly", func(t *testing.T) {
		mode = "28248_with_phone"
		ch := newChallenge("secondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); err != nil {
			t.Fatalf("populateChallengePhonesFromGSA: %v", err)
		}
		if !ch.phoneDiscoveryDegraded || !ch.noTrustedDevices {
			t.Fatalf("expected degraded sms challenge, got degraded=%v noTrustedDevices=%v", ch.phoneDiscoveryDegraded, ch.noTrustedDevices)
		}
		if ch.method != applenative.MethodSMS || ch.phoneID != 1 {
			t.Fatalf("expected sms phoneID=1, got method=%s phoneID=%d", ch.method, ch.phoneID)
		}
		if len(ch.phones) != 1 || ch.phones[0].LastTwoDigits != "01" {
			t.Fatalf("expected parsed phone ending in 01, got %+v", ch.phones)
		}
		if !ch.requestAfter.IsZero() {
			t.Fatalf("expected requestAfter zero when AutoSent=false, got %v", ch.requestAfter)
		}
	})

	t.Run("secondaryAuth -28248 with empty body synthesizes fallback phone", func(t *testing.T) {
		mode = "28248_empty"
		ch := newChallenge("secondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); err != nil {
			t.Fatalf("populateChallengePhonesFromGSA: %v", err)
		}
		if !ch.phoneDiscoveryDegraded || !ch.noTrustedDevices {
			t.Fatalf("expected degraded sms challenge, got degraded=%v noTrustedDevices=%v", ch.phoneDiscoveryDegraded, ch.noTrustedDevices)
		}
		if ch.method != applenative.MethodSMS || ch.phoneID != 1 {
			t.Fatalf("expected sms phoneID=1, got method=%s phoneID=%d", ch.method, ch.phoneID)
		}
		if len(ch.phones) != 1 || ch.phones[0].ID != 1 || ch.phones[0].Label != "SMS Phone #1" {
			t.Fatalf("expected synthetic phone #1, got %+v", ch.phones)
		}
	})

	t.Run("secondaryAuth non-28248 500 fails closed", func(t *testing.T) {
		mode = "non_28248_500"
		ch := newChallenge("secondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); !errors.Is(err, applenative.ErrUpstreamService) {
			t.Fatalf("expected ErrUpstreamService, got %v", err)
		}
	})

	t.Run("trustedDeviceSecondaryAuth non-28248 500 preserves degraded fallback", func(t *testing.T) {
		mode = "non_28248_500"
		ch := newChallenge("trustedDeviceSecondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); err != nil {
			t.Fatalf("expected degraded nil error, got %v", err)
		}
		if !ch.phoneDiscoveryDegraded || ch.method != applenative.MethodTrustedDevice {
			t.Fatalf("expected degraded trusted_device challenge, got degraded=%v method=%s", ch.phoneDiscoveryDegraded, ch.method)
		}
	})
}
