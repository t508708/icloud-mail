package applefamily

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"howett.net/plist"

	"icloud-api/internal/applenative"
	"icloud-api/internal/applenative/srp"
	"icloud-api/internal/config"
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

	if err := svc.discoverMemberAddPhones(context.Background(), ch); err != nil {
		t.Fatalf("expected discoverMemberAddPhones to succeed, got %v", err)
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

type rc19GSAStubRoundTripper struct {
	server *httptest.Server
	base   http.RoundTripper
}

func (rt rc19GSAStubRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := url.Parse(rt.server.URL)
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = target.Scheme
	clone.URL.Host = target.Host
	clone.Host = req.URL.Host
	return rt.base.RoundTrip(clone)
}

type rc19PhoneDiscoveryRepo struct {
	Repository
}

func (*rc19PhoneDiscoveryRepo) GetAppleAPSDevice(context.Context, int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func rc19Header(pairs ...string) http.Header {
	h := make(http.Header, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}
	return h
}

type rc19Store28248GSA struct {
	continuation  string
	discoverErr   error
	discoverResp  applenative.PhoneDiscovery
	smsDiscovery  applenative.PhoneDiscovery
	sendPhoneIDs  []int
	discoverCalls int
	sendCodeCalls int
	closeCalls    int
}

func (g *rc19Store28248GSA) Login(_ context.Context, _ string, _ []byte) (*applenative.GSALogin, error) {
	cont := g.continuation
	if cont == "" {
		cont = "secondaryAuth"
	}
	return &applenative.GSALogin{ADSID: "adsid-store-28248", Continuation: cont}, nil
}

func (g *rc19Store28248GSA) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	g.discoverCalls++
	return g.discoverResp, g.discoverErr
}

func (g *rc19Store28248GSA) SendCode(_ context.Context, _ *applenative.GSALogin, _ string, phoneID int) error {
	g.sendCodeCalls++
	g.sendPhoneIDs = append(g.sendPhoneIDs, phoneID)
	return nil
}

func (g *rc19Store28248GSA) SendSMSCodeWithDiscovery(_ context.Context, _ *applenative.GSALogin, phoneID int) (applenative.PhoneDiscovery, error) {
	g.sendCodeCalls++
	g.sendPhoneIDs = append(g.sendPhoneIDs, phoneID)
	return g.smsDiscovery, nil
}

func (g *rc19Store28248GSA) VerifyCode(_ context.Context, _ *applenative.GSALogin, _ string, _ int, _ string) error {
	return nil
}

func (g *rc19Store28248GSA) Close() {
	g.closeCalls++
}

func TestRC19_PhoneDiscovery28248FallbackAcrossFlows(t *testing.T) {
	var mode string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth" {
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

	newNativeChallenge := func(continuation string) *nativeChallenge {
		client := applenative.NewGSAClient(
			rc19GSAStubRoundTripper{server: srv, base: srv.Client().Transport},
			5*time.Second,
			func(context.Context) (map[string]string, error) {
				return map[string]string{
					"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
				}, nil
			},
		)
		t.Cleanup(client.Close)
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

	t.Run("native secondaryAuth -28248 with phone metadata degrades cleanly", func(t *testing.T) {
		mode = "28248_with_phone"
		ch := newNativeChallenge("secondaryAuth")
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

	t.Run("native secondaryAuth -28248 with empty body synthesizes fallback phone", func(t *testing.T) {
		mode = "28248_empty"
		ch := newNativeChallenge("secondaryAuth")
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

	t.Run("native secondaryAuth non-28248 500 fails closed", func(t *testing.T) {
		mode = "non_28248_500"
		ch := newNativeChallenge("secondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); !errors.Is(err, applenative.ErrUpstreamService) {
			t.Fatalf("expected ErrUpstreamService, got %v", err)
		}
	})

	t.Run("native trustedDeviceSecondaryAuth non-28248 500 preserves degraded fallback", func(t *testing.T) {
		mode = "non_28248_500"
		ch := newNativeChallenge("trustedDeviceSecondaryAuth")
		if err := svc.populateChallengePhonesFromGSA(context.Background(), ch); err != nil {
			t.Fatalf("expected degraded nil error, got %v", err)
		}
		if !ch.phoneDiscoveryDegraded || ch.method != applenative.MethodTrustedDevice {
			t.Fatalf("expected degraded trusted_device challenge, got degraded=%v method=%s", ch.phoneDiscoveryDegraded, ch.method)
		}
	})

	t.Run("member_verification discoverMemberAddPhones -28248 empty synthesizes fallback phone", func(t *testing.T) {
		mode = "28248_empty"
		client := applenative.NewGSAClient(
			rc19GSAStubRoundTripper{server: srv, base: srv.Client().Transport},
			5*time.Second,
			func(context.Context) (map[string]string, error) {
				return map[string]string{"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>"}, nil
			},
		)
		t.Cleanup(client.Close)
		ch := &memberAddChallenge{
			id:        "ch-member-28248",
			target:    domain.Account{ID: 89, Email: "sub89@icloud.com", AppleLoginID: "sub89@icloud.com"},
			client:    client,
			state:     &applenative.GSALogin{ADSID: "adsid-m", Continuation: "secondaryAuth"},
			method:    applenative.MethodSMS,
			expiresAt: svc.now().Add(5 * time.Minute),
		}
		if err := svc.discoverMemberAddPhones(context.Background(), ch); err != nil {
			t.Fatalf("expected discoverMemberAddPhones to degrade cleanly on -28248, got %v", err)
		}
		if !ch.verification.phoneDiscoveryDegraded || !ch.verification.noTrustedDevices || ch.phoneID != 1 {
			t.Fatalf("unexpected member challenge degraded state: degraded=%v noTD=%v phoneID=%d",
				ch.verification.phoneDiscoveryDegraded, ch.verification.noTrustedDevices, ch.phoneID)
		}
		if len(ch.verification.phones) != 1 || ch.verification.phones[0].ID != 1 || ch.verification.phones[0].Label != "SMS Phone #1" {
			t.Fatalf("expected synthetic phone #1, got %+v", ch.verification.phones)
		}
	})

	t.Run("store_verification prepareStoreVerification and ensureStoreVerificationGSA degrade on -28248 and sync SMS phoneID", func(t *testing.T) {
		ctx := context.Background()
		storeSvc, _, acc, now := setupW2AStoreService(t, nil)
		storeSvc.sidecar = nil
		err28248 := &applenative.GSAAuthError{
			Stage:          "phone_discovery",
			Endpoint:       "/auth",
			HTTPStatus:     http.StatusInternalServerError,
			AppleErrorCode: "-28248",
			Err:            applenative.ErrUpstreamService,
		}
		fakeGSA := &rc19Store28248GSA{
			continuation: "secondaryAuth",
			discoverErr:  err28248,
			smsDiscovery: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{{
					ID:            2,
					Number:        "+86 138••••02",
					LastTwoDigits: "02",
				}},
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		lifeCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ch := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "ch-store-28248-prep",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			expires:            now.Add(5 * time.Minute),
		}
		if err := storeSvc.prepareStoreVerification(ctx, ch, []byte("secret-pass")); err != nil {
			t.Fatalf("prepareStoreVerification(-28248) failed: %v", err)
		}
		if ch.verification == nil || !ch.verification.phoneDiscoveryDegraded || ch.verification.method != applenative.MethodSMS || ch.verification.phoneID != 1 {
			t.Fatalf("unexpected degraded store verification after prepare: %+v", ch.verification)
		}
		if len(ch.verification.phones) != 1 || ch.verification.phones[0].ID != 1 || ch.verification.phones[0].Label != "SMS Phone #1" {
			t.Fatalf("expected synthetic phone #1, got %+v", ch.verification.phones)
		}
		if err := storeSvc.keepStoreChallenge(ch); err != nil {
			t.Fatalf("keepStoreChallenge: %v", err)
		}

		updated, err := storeSvc.RequestStoreCode(ctx, acc.ID, 1, ch.id, applenative.MethodSMS, 1)
		if err != nil {
			t.Fatalf("RequestStoreCode after -28248 failed: %v", err)
		}
		if updated.PhoneDiscoveryDegraded {
			t.Fatal("expected PhoneDiscoveryDegraded == false after SendSMSCodeWithDiscovery refreshed phones")
		}
		if len(updated.TrustedPhones) != 1 || updated.TrustedPhones[0].ID != 2 || updated.SelectedPhoneID == nil || *updated.SelectedPhoneID != 2 {
			t.Fatalf("expected store challenge synced to real phone ID=2, got %+v", updated)
		}
		if ch.verification.phoneID != 2 {
			t.Fatalf("expected ch.verification.phoneID == 2, got %d", ch.verification.phoneID)
		}

		// ensureStoreVerificationGSA must also degrade on -28248 and keep client alive (keep=true).
		lazyCh := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "ch-store-28248-lazy",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			expires:            now.Add(5 * time.Minute),
			verification:       &storeVerification{method: applenative.MethodTrustedDevice},
		}
		lazyCh.passwordBox, err = storeSvc.cipher.EncryptNativeChallengePassword(lazyCh.binding(), []byte("secret-pass"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		disc, err := storeSvc.ensureStoreVerificationGSA(ctx, lazyCh)
		if err != nil {
			t.Fatalf("ensureStoreVerificationGSA(-28248) failed: %v", err)
		}
		if lazyCh.verification.client == nil || !lazyCh.verification.phoneDiscoveryDegraded || len(disc.Phones) != 1 || disc.Phones[0].ID != 1 {
			t.Fatalf("expected ensureStoreVerificationGSA(-28248) to keep client and synthesize phone #1, clientNil=%v degraded=%v disc=%+v",
				lazyCh.verification.client == nil, lazyCh.verification.phoneDiscoveryDegraded, disc)
		}

		// Non-28248 upstream error in ensureStoreVerificationGSA still fails closed and closes client.
		fakeGSA.discoverErr = &applenative.GSAAuthError{
			Stage:          "phone_discovery",
			Endpoint:       "/auth",
			HTTPStatus:     http.StatusInternalServerError,
			AppleErrorCode: "-20101",
			Err:            applenative.ErrUpstreamService,
		}
		failCh := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "ch-store-20101-lazy",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			expires:            now.Add(5 * time.Minute),
			verification:       &storeVerification{method: applenative.MethodTrustedDevice},
		}
		failCh.passwordBox, err = storeSvc.cipher.EncryptNativeChallengePassword(failCh.binding(), []byte("secret-pass"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if _, err := storeSvc.ensureStoreVerificationGSA(ctx, failCh); !errors.Is(err, applenative.ErrUpstreamService) {
			t.Fatalf("expected ErrUpstreamService for non-28248 error, got %v", err)
		}
		if failCh.verification.client != nil {
			t.Fatal("expected failed ensureStoreVerificationGSA to close and clear client")
		}
	})
}

func rc19PadBigInt256(v *big.Int) []byte {
	out := make([]byte, 256)
	if v == nil {
		return out
	}
	b := v.Bytes()
	if len(b) >= 256 {
		return b[len(b)-256:]
	}
	copy(out[256-len(b):], b)
	return out
}

func rc19GSAMac(key []byte, input string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, input)
	return mac.Sum(nil)
}

func newRC19GSASRPHandler(
	t *testing.T,
	password, adsid, idms string,
	steps *[]string,
	onComplete func(call int) (cont, pet string, extraHeaders http.Header, status int),
) func(*http.Request) (*http.Response, error) {
	t.Helper()
	params := srp.NewParams()
	salt := []byte("0123456789abcdef")
	bExp := big.NewInt(19)
	sk := bytes.Repeat([]byte{0x5a}, 32)
	var sessionKey []byte
	var pubA *big.Int
	completeCalls := 0

	return func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var doc map[string]any
		if _, err := plist.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal GsService2: %v", err)
		}
		reqDoc, _ := doc["Request"].(map[string]any)
		op, _ := reqDoc["o"].(string)
		switch op {
		case "init":
			if steps != nil {
				*steps = append(*steps, "gsa_init")
			}
			passHash := sha256.Sum256([]byte(password))
			derived, err := pbkdf2.Key(sha256.New, string(passHash[:]), salt, 1000, 32)
			if err != nil {
				t.Fatalf("pbkdf2.Key: %v", err)
			}
			x := params.DeriveX(salt, derived)
			v := new(big.Int).Exp(params.G, x, params.N)
			kDigest := sha256.Sum256(append(rc19PadBigInt256(params.N), rc19PadBigInt256(params.G)...))
			kVal := new(big.Int).SetBytes(kDigest[:])
			gb := new(big.Int).Exp(params.G, bExp, params.N)
			B := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(kVal, v), gb), params.N)
			aBytes, _ := reqDoc["A2k"].([]byte)
			pubA = new(big.Int).SetBytes(aBytes)
			uDigest := sha256.Sum256(append(rc19PadBigInt256(pubA), rc19PadBigInt256(B)...))
			uVal := new(big.Int).SetBytes(uDigest[:])
			S := new(big.Int).Exp(new(big.Int).Mod(new(big.Int).Mul(pubA, new(big.Int).Exp(v, uVal, params.N)), params.N), bExp, params.N)
			sHash := sha256.Sum256(rc19PadBigInt256(S))
			sessionKey = sHash[:]
			respBytes, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0)},
					"sp":     "s2k",
					"s":      salt,
					"i":      int64(1000),
					"B":      rc19PadBigInt256(B),
					"c":      "ch-1",
				},
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(respBytes)),
				Request:    r,
			}, nil
		case "complete":
			completeCalls++
			if steps != nil {
				*steps = append(*steps, "gsa_complete")
			}
			cont, petTok, extraHeaders, status := onComplete(completeCalls)
			if status != 0 && status != http.StatusOK {
				h := http.Header{"Content-Type": []string{"text/x-xml-plist"}}
				for k, vals := range extraHeaders {
					h[k] = slices.Clone(vals)
				}
				return &http.Response{
					StatusCode: status,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			m1, _ := reqDoc["M1"].([]byte)
			m2 := sha256.Sum256(append(append(rc19PadBigInt256(pubA), m1...), sessionKey...))
			spdPlain, _ := plist.Marshal(map[string]any{
				"dsid":        "11223344",
				"adsid":       adsid,
				"GsIdmsToken": idms,
				"sk":          sk,
				"c":           []byte("ticket-1"),
				"t": map[string]any{
					applenative.TokenPET: map[string]any{"token": petTok},
				},
			}, plist.BinaryFormat)
			pad := aes.BlockSize - (len(spdPlain) % aes.BlockSize)
			spdPadded := append(spdPlain, bytes.Repeat([]byte{byte(pad)}, pad)...)
			block, _ := aes.NewCipher(rc19GSAMac(sessionKey, "extra data key:"))
			spdEnc := make([]byte, len(spdPadded))
			cipher.NewCBCEncrypter(block, rc19GSAMac(sessionKey, "extra data iv:")[:aes.BlockSize]).CryptBlocks(spdEnc, spdPadded)
			respBytes, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0), "au": cont},
					"M2":     m2[:],
					"spd":    spdEnc,
				},
			}, plist.XMLFormat)
			h := rc19Header("Content-Type", "text/x-xml-plist")
			for k, vals := range extraHeaders {
				for _, v := range vals {
					h.Add(k, v)
				}
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     h,
				Body:       io.NopCloser(bytes.NewReader(respBytes)),
				Request:    r,
			}, nil
		case "apptokens":
			if steps != nil {
				*steps = append(*steps, "gsa_apptokens")
			}
			apps, _ := reqDoc["app"].([]any)
			tokens := map[string]any{}
			for _, app := range apps {
				name, _ := app.(string)
				tokens[name] = map[string]any{"token": "tok-" + name}
			}
			plain, _ := plist.Marshal(map[string]any{"t": tokens}, plist.BinaryFormat)
			block, _ := aes.NewCipher(sk)
			gcm, _ := cipher.NewGCMWithNonceSize(block, 16)
			nonce := bytes.Repeat([]byte{0x22}, 16)
			et := append([]byte("XYZ"), nonce...)
			et = append(et, gcm.Seal(nil, nonce, plain, []byte("XYZ"))...)
			respBytes, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0)},
					"et":     et,
				},
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(respBytes)),
				Request:    r,
			}, nil
		default:
			t.Fatalf("unexpected GsService2 op %q", op)
			return nil, nil
		}
	}
}

type rc19MemberSMSDiscoveryClient struct {
	discoverErr  error
	smsDiscovery applenative.PhoneDiscovery
	sendPhoneIDs []int
}

func (c *rc19MemberSMSDiscoveryClient) Login(_ context.Context, _ string, _ []byte) (*applenative.GSALogin, error) {
	return &applenative.GSALogin{ADSID: "adsid-m-sms", Continuation: "secondaryAuth"}, nil
}

func (c *rc19MemberSMSDiscoveryClient) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	return applenative.PhoneDiscovery{}, c.discoverErr
}

func (c *rc19MemberSMSDiscoveryClient) SendCode(_ context.Context, _ *applenative.GSALogin, _ string, phoneID int) error {
	c.sendPhoneIDs = append(c.sendPhoneIDs, phoneID)
	return nil
}

func (c *rc19MemberSMSDiscoveryClient) SendSMSCodeWithDiscovery(_ context.Context, _ *applenative.GSALogin, phoneID int) (applenative.PhoneDiscovery, error) {
	c.sendPhoneIDs = append(c.sendPhoneIDs, phoneID)
	return c.smsDiscovery, nil
}

func (c *rc19MemberSMSDiscoveryClient) VerifyCode(_ context.Context, _ *applenative.GSALogin, _ string, _ int, _ string) error {
	return nil
}

func (c *rc19MemberSMSDiscoveryClient) FetchPET(_ context.Context, _ *applenative.GSALogin) (string, error) {
	return "GSt5-member", nil
}

func (c *rc19MemberSMSDiscoveryClient) Close() {}

func TestRC19_DegradedSMSDiscoverySyncsPhoneIDAndVerifies(t *testing.T) {
	t.Run("native_auth RequestNativeCode syncs real phone ID=2 and VerifyNativeCode succeeds", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		ctx := context.Background()
		svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)

		email := "sms-sync@icloud.com"
		password := "TestPass!2026"
		fix := seedCandidateOnboardAccount(t, ctx, repo, rowCipher, now, email, true, false)

		const adsid = "adsid-sms-sync"
		const idms = "idms-sms-sync"
		trusted := false
		var verifiedPhoneID int
		var delegateBasicPass string

		handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, nil, func(_ int) (string, string, http.Header, int) {
			if trusted {
				return "", "GSt5-sync-fresh", nil, http.StatusOK
			}
			return "secondaryAuth", "GTMd-pre-2fa", nil, http.StatusOK
		})
		okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>11223344</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-sms-sync</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>` + email + `</string></dict></dict></dict></dict></dict></plist>`
		const okPlist = `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/auth":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-sync-1",
					"X-Apple-ID-Session-Id", "sess-sync-1",
				)
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)),
					Request:    r,
				}, nil
			case "/auth/verify/phone":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-sync-2",
					"X-Apple-ID-Session-Id", "sess-sync-2",
				)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     h,
					Body: io.NopCloser(strings.NewReader(`{
						"trustedPhoneNumbers": [{
							"id": 2,
							"numberWithDialCode": "+86 138••••02",
							"lastTwoDigits": "02",
							"pushMode": "sms"
						}]
					}`)),
					Request: r,
				}, nil
			case "/auth/verify/phone/securitycode":
				var payload struct {
					PhoneNumber struct {
						ID int `json:"id"`
					} `json:"phoneNumber"`
				}
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &payload)
				verifiedPhoneID = payload.PhoneNumber.ID
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-sync-3",
					"X-Apple-ID-Session-Id", "sess-sync-3",
					"X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-old-untrusted")),
				)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader(`{"success":0}`)),
					Request:    r,
				}, nil
			case "/auth/2sv/trust":
				trusted = true
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				_, pass, _ := r.BasicAuth()
				delegateBasicPass = pass
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			case "/setup/get_account_settings":
				settingsPlist := `<plist version="1.0"><dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>sms-sync@icloud.com</string></dict><key>com.apple.mobileme</key><dict><key>email</key><string>sms-sync@icloud.com</string></dict></dict></plist>`
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(settingsPlist)), Request: r}, nil
			case "/grandslam/GsService2/postdata":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okPlist)), Request: r}, nil
			case "/appleid/account/manage/security/devices/summary":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"manageDevices":{"devices":[]}}`)), Request: r}, nil
			default:
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		tr, err := svc.familyTransport(fix.account)
		if err != nil {
			t.Fatalf("familyTransport: %v", err)
		}
		client := applenative.NewGSAClient(svc.familyHTTPTransport(tr), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{
				"X-Apple-I-MD":      "otp-sync",
				"X-Apple-I-MD-M":    "mid-sync",
				"X-Mme-Device-Id":   "device-sync",
				"X-Mme-Client-Info": "<MacBookPro16,3> <Mac OS X;14.7.1;23H222> <com.apple.akd/1.0>",
			}, nil
		})
		t.Cleanup(client.Close)

		state, err := client.Login(ctx, email, []byte(password))
		if err != nil {
			t.Fatalf("initial Login: %v", err)
		}
		const challengeID = "ch-sms-sync-id2"
		ch := &nativeChallenge{
			id:            challengeID,
			adminID:       7,
			region:        "global",
			account:       fix.account,
			client:        client,
			transport:     svc.familyHTTPTransport(tr),
			method:        applenative.MethodSMS,
			sourceMissing: true,
			state:         state,
			expiresAt:     now.Add(10 * time.Minute),
		}
		if err := svc.populateChallengePhonesFromGSA(ctx, ch); err != nil {
			t.Fatalf("populateChallengePhonesFromGSA: %v", err)
		}
		if !ch.phoneDiscoveryDegraded || ch.phoneID != 1 || len(ch.phones) != 1 || ch.phones[0].ID != 1 {
			t.Fatalf("expected degraded synthetic phone ID=1, got degraded=%v phoneID=%d phones=%+v", ch.phoneDiscoveryDegraded, ch.phoneID, ch.phones)
		}
		ch.passwordBox, err = rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte(password))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if err := svc.keepChallenge(ch, false); err != nil {
			t.Fatalf("keepChallenge: %v", err)
		}
		if _, err := svc.RegisterSystemChallenge(ctx, challengeID, fix.account.ID, 7, "native_login", applenative.MethodSMS, ch.expiresAt, "MacBook Pro"); err != nil {
			t.Fatalf("RegisterSystemChallenge: %v", err)
		}
		if err := svc.UpdateChallengeVerification(ctx, challengeID, 7, ch.result()); err != nil {
			t.Fatalf("UpdateChallengeVerification: %v", err)
		}

		reqRes, err := svc.RequestNativeCode(ctx, fix.account.ID, 7, challengeID, applenative.MethodSMS, 1)
		if err != nil {
			t.Fatalf("RequestNativeCode(sms, 1): %v", err)
		}
		if reqRes.PhoneDiscoveryDegraded {
			t.Fatal("expected PhoneDiscoveryDegraded == false after SendSMSCodeWithDiscovery")
		}
		if len(reqRes.TrustedPhones) != 1 || reqRes.TrustedPhones[0].ID != 2 {
			t.Fatalf("expected refreshed real phone ID=2, got %+v", reqRes.TrustedPhones)
		}
		if reqRes.SelectedPhoneID == nil || *reqRes.SelectedPhoneID != 2 || ch.phoneID != 2 {
			t.Fatalf("expected SelectedPhoneID & ch.phoneID synced to 2, got selected=%v ch.phoneID=%d", reqRes.SelectedPhoneID, ch.phoneID)
		}

		// Subsequent VerifyNativeCode without phone override must pass validateMethod and verify against phone ID=2.
		if _, err := svc.VerifyNativeCode(ctx, fix.account.ID, 7, challengeID, "654321", nil, nil); err != nil {
			t.Fatalf("VerifyNativeCode after phone ID sync failed: %v", err)
		}
		if verifiedPhoneID != 2 {
			t.Fatalf("VerifyNativeCode submitted phoneNumber.id = %d, want 2", verifiedPhoneID)
		}
		if delegateBasicPass != "GSt5-sync-fresh" {
			t.Fatalf("loginDelegates BasicAuth password = %q, want GSt5-sync-fresh", delegateBasicPass)
		}
	})

	t.Run("member_verification RequestFamilyMemberAddCode syncs real phone ID=2", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 10, 5, 0, 0, time.UTC)
		ctx := context.Background()
		svc, repo, _, _ := newOnboardTestEnv(t, now)

		org, err := repo.CreateAccount(ctx, domain.Account{
			Name:         "Organizer",
			AccountRole:  domain.AccountRolePrimary,
			Email:        "org-sync@icloud.com",
			AppleLoginID: "org-sync@icloud.com",
			MailboxType:  domain.MailboxTypeICloud,
			Enabled:      true,
		})
		if err != nil {
			t.Fatalf("CreateAccount organizer: %v", err)
		}
		target, err := repo.CreateAccount(ctx, domain.Account{
			Name:         "Member",
			AccountRole:  domain.AccountRoleMember,
			Email:        "member-sync@icloud.com",
			AppleLoginID: "member-sync@icloud.com",
			MailboxType:  domain.MailboxTypeICloud,
			Enabled:      true,
		})
		if err != nil {
			t.Fatalf("CreateAccount target: %v", err)
		}
		cli := &rc19MemberSMSDiscoveryClient{
			discoverErr: &applenative.GSAAuthError{
				Stage:          "phone_discovery",
				Endpoint:       "/auth",
				HTTPStatus:     http.StatusInternalServerError,
				AppleErrorCode: "-28248",
				Err:            applenative.ErrUpstreamService,
			},
			smsDiscovery: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{{
					ID:            2,
					Number:        "+86 138••••02",
					LastTwoDigits: "02",
				}},
			},
		}
		const challengeID = "ch-member-sync-id2"
		ch := &memberAddChallenge{
			id:        challengeID,
			adminID:   7,
			organizer: org,
			target:    target,
			client:    cli,
			state:     &applenative.GSALogin{ADSID: "adsid-m-sync", Continuation: "secondaryAuth"},
			method:    applenative.MethodSMS,
			phoneID:   1,
			expiresAt: now.Add(10 * time.Minute),
		}
		ch.verification.phones = []applenative.TrustedPhone{{ID: 1, Label: "SMS Phone #1"}}
		ch.verification.noTrustedDevices = true
		ch.verification.phoneDiscoveryDegraded = true

		if err := svc.parkMemberAdd(ch); err != nil {
			t.Fatalf("parkMemberAdd: %v", err)
		}
		if _, err := svc.RegisterSystemChallenge(ctx, challengeID, target.ID, 7, "family_member_add", applenative.MethodSMS, ch.expiresAt); err != nil {
			t.Fatalf("RegisterSystemChallenge: %v", err)
		}
		if err := svc.UpdateChallengeVerification(ctx, challengeID, 7, ch.result().NativeAuthResult); err != nil {
			t.Fatalf("UpdateChallengeVerification: %v", err)
		}

		res, err := svc.RequestFamilyMemberAddCode(ctx, org.ID, 7, challengeID, applenative.MethodSMS, 1)
		if err != nil {
			t.Fatalf("RequestFamilyMemberAddCode: %v", err)
		}
		if res.PhoneDiscoveryDegraded {
			t.Fatal("expected PhoneDiscoveryDegraded == false after SendSMSCodeWithDiscovery")
		}
		if len(res.TrustedPhones) != 1 || res.TrustedPhones[0].ID != 2 || res.SelectedPhoneID == nil || *res.SelectedPhoneID != 2 {
			t.Fatalf("expected member add challenge synced to real phone ID=2, got %+v", res)
		}
		if ch.phoneID != 2 {
			t.Fatalf("expected ch.phoneID == 2, got %d", ch.phoneID)
		}
		ch.verification.continuation = ch.state.Continuation
		if err := ch.verification.validateMethod(applenative.MethodSMS, ch.phoneID); err != nil {
			t.Fatalf("validateMethod(sms, 2) must pass after phoneID sync, got %v", err)
		}
	})
}

func TestRC19_Web2FAFinishNativeLoginTrustsReloginsAndBlocksOldGTMd(t *testing.T) {
	t.Run("full_flow_trusts_relogins_with_fresh_pet", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
		ctx := context.Background()
		svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)

		email := "sms-onboard@gmail.com"
		password := "TestPass!2026"
		fix := seedCandidateOnboardAccount(t, ctx, repo, rowCipher, now, email, true, false)

		const adsid = "adsid-sms-onboard"
		const idms = "idms-sms-onboard"
		trusted := false
		var steps []string
		var delegateBasicPass string
		var trustIdentityHeader string

		handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, &steps, func(_ int) (string, string, http.Header, int) {
			if trusted {
				return "", "GSt5-post-2fa-trusted", nil, http.StatusOK
			}
			return "secondaryAuth", "GTMd-pre-2fa-untrusted", nil, http.StatusOK
		})

		okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>11223344</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-sms-ok</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>` + email + `</string></dict></dict></dict></dict></dict></plist>`
		const okPlist = `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/auth":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-sms",
					"X-Apple-ID-Session-Id", "sess-sms",
				)
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: h, Body: io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)), Request: r}, nil
			case "/auth/verify/phone/securitycode":
				steps = append(steps, "verify_sms")
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-sms-2",
					"X-Apple-ID-Session-Id", "sess-sms-2",
					"X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-verify-pre-trust")),
				)
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{"success":0}`)), Request: r}, nil
			case "/auth/2sv/trust":
				steps = append(steps, "trust_2sv")
				trustIdentityHeader = r.Header.Get("X-Apple-Identity-Token")
				trusted = true
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				steps = append(steps, "login_delegates")
				_, pass, _ := r.BasicAuth()
				delegateBasicPass = pass
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			case "/setup/get_account_settings":
				settingsPlist := `<plist version="1.0"><dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>sms-onboard@icloud.com</string></dict><key>com.apple.mobileme</key><dict><key>email</key><string>sms-onboard@icloud.com</string></dict></dict></plist>`
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(settingsPlist)), Request: r}, nil
			case "/grandslam/GsService2/postdata":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okPlist)), Request: r}, nil
			case "/appleid/account/manage/security/devices/summary":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"manageDevices":{"devices":[]}}`)), Request: r}, nil
			default:
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		tr, err := svc.familyTransport(fix.account)
		if err != nil {
			t.Fatalf("familyTransport: %v", err)
		}
		client := applenative.NewGSAClient(svc.familyHTTPTransport(tr), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{
				"X-Apple-I-MD":      "otp-sms",
				"X-Apple-I-MD-M":    "mid-sms",
				"X-Mme-Device-Id":   "device-sms",
				"X-Mme-Client-Info": "<MacBookPro16,3> <Mac OS X;14.7.1;23H222> <com.apple.akd/1.0>",
			}, nil
		})
		t.Cleanup(client.Close)

		state, err := client.Login(ctx, email, []byte(password))
		if err != nil {
			t.Fatalf("initial Login: %v", err)
		}
		const challengeID = "ch-sms-web2fa"
		ch := &nativeChallenge{
			id:            challengeID,
			adminID:       7,
			region:        "global",
			account:       fix.account,
			client:        client,
			transport:     svc.familyHTTPTransport(tr),
			onboarding:    true,
			method:        applenative.MethodSMS,
			phoneID:       1,
			sourceMissing: true,
			state:         state,
			expiresAt:     now.Add(10 * time.Minute),
		}
		if err := svc.populateChallengePhonesFromGSA(ctx, ch); err != nil {
			t.Fatalf("populateChallengePhonesFromGSA: %v", err)
		}
		ch.passwordBox, err = rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte(password))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if err := svc.keepChallenge(ch, false); err != nil {
			t.Fatalf("keepChallenge: %v", err)
		}
		if _, err := svc.RegisterSystemChallenge(ctx, challengeID, fix.account.ID, 7, "device_onboard", applenative.MethodSMS, ch.expiresAt, "MacBook Pro"); err != nil {
			t.Fatalf("RegisterSystemChallenge: %v", err)
		}
		if err := svc.UpdateChallengeVerification(ctx, challengeID, 7, ch.result()); err != nil {
			t.Fatalf("UpdateChallengeVerification: %v", err)
		}

		steps = nil
		if _, err := svc.VerifyDeviceOnboard(ctx, fix.account.ID, 7, challengeID, "654321", applenative.MethodSMS, 1); err != nil {
			t.Fatalf("VerifyDeviceOnboard(MethodSMS): %v (steps=%v)", err, steps)
		}
		ns, nsErr := repo.GetNativeSession(ctx, fix.account.ID)
		if nsErr != nil || ns.Status != "authenticated" {
			t.Fatalf("native session = %+v (err=%v), want status=authenticated", ns, nsErr)
		}
		wantTrustToken := base64.StdEncoding.EncodeToString([]byte(adsid + ":" + idms))
		if trustIdentityHeader != wantTrustToken {
			t.Fatalf("2sv/trust X-Apple-Identity-Token = %q, want %q", trustIdentityHeader, wantTrustToken)
		}
		if delegateBasicPass != "GSt5-post-2fa-trusted" {
			t.Fatalf("loginDelegates BasicAuth password = %q, want GSt5-post-2fa-trusted", delegateBasicPass)
		}
		trustIdx := slices.Index(steps, "trust_2sv")
		reloginIdx := slices.Index(steps, "gsa_complete")
		delegateIdx := slices.Index(steps, "login_delegates")
		if trustIdx < 0 || reloginIdx < 0 || delegateIdx < 0 || !(trustIdx < reloginIdx && reloginIdx < delegateIdx) {
			t.Fatalf("unexpected step order %v (want trust_2sv -> gsa_complete -> login_delegates)", steps)
		}
	})

	t.Run("missing_password_box_rejects_old_gtmd_and_never_checkpoints_it", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 9, 10, 0, 0, time.UTC)
		ctx := context.Background()
		svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)

		email := "sms-nopass@gmail.com"
		password := "TestPass!2026"
		fix := seedCandidateOnboardAccount(t, ctx, repo, rowCipher, now, email, true, false)

		const adsid = "adsid-sms-nopass"
		const idms = "idms-sms-nopass"
		delegateCalls := 0
		trustCalls := 0

		handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, nil, func(_ int) (string, string, http.Header, int) {
			return "secondaryAuth", "GTMd-pre-2fa", nil, http.StatusOK
		})
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/auth":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-np-1",
					"X-Apple-ID-Session-Id", "sess-np-1",
				)
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: h, Body: io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)), Request: r}, nil
			case "/auth/verify/phone/securitycode":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-np-2",
					"X-Apple-ID-Session-Id", "sess-np-2",
					"X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-stale-must-reject")),
				)
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{"success":0}`)), Request: r}, nil
			case "/auth/2sv/trust":
				trustCalls++
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				delegateCalls++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			default:
				t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		tr, err := svc.familyTransport(fix.account)
		if err != nil {
			t.Fatalf("familyTransport: %v", err)
		}
		client := applenative.NewGSAClient(svc.familyHTTPTransport(tr), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Client-Info": "<MacBookPro16,3> <Mac OS X;14.7.1;23H222> <com.apple.akd/1.0>"}, nil
		})
		t.Cleanup(client.Close)

		state, err := client.Login(ctx, email, []byte(password))
		if err != nil {
			t.Fatalf("Login: %v", err)
		}
		_, _ = client.DiscoverPhones(ctx, state)
		if err := client.VerifyCode(ctx, state, applenative.MethodSMS, 1, "654321"); err != nil {
			t.Fatalf("VerifyCode: %v", err)
		}
		if !state.Web2FAVerified() {
			t.Fatal("expected state.Web2FAVerified() == true")
		}
		if state.PasswordEquivalentToken() == "" {
			state.PET = "GTMd-stale-must-reject"
			state.Tokens[applenative.TokenPET] = "GTMd-stale-must-reject"
		}
		ch := &nativeChallenge{
			id:            "ch-nopass",
			adminID:       7,
			region:        "global",
			account:       fix.account,
			client:        client,
			transport:     svc.familyHTTPTransport(tr),
			sourceMissing: true,
			state:         state,
			passwordBox:   "", // 缺失密码框，严禁放行旧 GTMd
			expiresAt:     now.Add(10 * time.Minute),
		}
		if _, err := svc.finishNativeLogin(ctx, ch); !errors.Is(err, applenative.ErrAppTokenMissing) {
			t.Fatalf("finishNativeLogin without passwordBox = %v, want ErrAppTokenMissing", err)
		}
		if delegateCalls != 0 || trustCalls != 0 {
			t.Fatalf("must not proceed to trust or loginDelegates without passwordBox, got trust=%d delegate=%d", trustCalls, delegateCalls)
		}
		if state.PasswordEquivalentToken() != "" || state.Tokens[applenative.TokenPET] != "" {
			t.Fatalf("expected old GTMd cleared from state, got PET=%q tokenPET=%q", state.PET, state.Tokens[applenative.TokenPET])
		}
		if ns, nsErr := repo.GetNativeSession(ctx, fix.account.ID); nsErr == nil && ns.SessionCiphertext != "" {
			if cp, decErr := rowCipher.DecryptNativeCheckpoint(fix.account.ID, ns.SessionCiphertext, email); decErr == nil {
				if cp.GSTokens[applenative.TokenPET] != "" {
					t.Fatalf("checkpoint must not contain stale GTMd PET, got %q", cp.GSTokens[applenative.TokenPET])
				}
			}
		}
	})
}

type rc19MemberAddGSASpy struct {
	*applenative.GSAClient
	steps          []string
	trustErr       error
	reloginErr     error
	reloginFresh   *applenative.GSALogin
	reloginPrevPET string
	fetchedPETs    []string
	fetchPETFunc   func(*applenative.GSALogin) (string, error)
}

func (s *rc19MemberAddGSASpy) TrustWebAuthSession(_ context.Context, _ *applenative.GSALogin) error {
	s.steps = append(s.steps, "trust_2sv")
	return s.trustErr
}

func (s *rc19MemberAddGSASpy) LoginAfter2FAWithState(_ context.Context, prev *applenative.GSALogin, _ string, _ []byte) (*applenative.GSALogin, error) {
	s.steps = append(s.steps, "relogin_with_state")
	if prev != nil {
		s.reloginPrevPET = prev.PasswordEquivalentToken()
	}
	if s.reloginErr != nil {
		return nil, s.reloginErr
	}
	return s.reloginFresh, nil
}

func (s *rc19MemberAddGSASpy) FetchPET(_ context.Context, state *applenative.GSALogin) (string, error) {
	s.steps = append(s.steps, "fetch_pet")
	if s.fetchPETFunc != nil {
		pet, err := s.fetchPETFunc(state)
		s.fetchedPETs = append(s.fetchedPETs, pet)
		return pet, err
	}
	pet := ""
	if state != nil {
		pet = state.PasswordEquivalentToken()
	}
	s.fetchedPETs = append(s.fetchedPETs, pet)
	if pet == "" {
		return "", applenative.ErrAppTokenMissing
	}
	return pet, nil
}

func TestRC19_Web2FAMemberAddTrustsReloginsAndBlocksOldGTMd(t *testing.T) {
	now := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	ctx := context.Background()
	errStopAtFamilyAdd := errors.New("rc19_stop_at_family_add")

	makeWeb2FAState := func(t *testing.T, withWebVerify bool) (*applenative.GSAClient, *applenative.GSALogin) {
		t.Helper()
		const adsid = "adsid-member-web2fa"
		const idms = "idms-member-web2fa"
		handleGsService2 := newRC19GSASRPHandler(t, "MemberPass!1", adsid, idms, nil, func(_ int) (string, string, http.Header, int) {
			return "secondaryAuth", "GTMd-pre-2fa", nil, http.StatusOK
		})
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/auth":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-m-1",
					"X-Apple-ID-Session-Id", "sess-m-1",
				)
				return &http.Response{StatusCode: http.StatusInternalServerError, Header: h, Body: io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)), Request: r}, nil
			case "/auth/verify/phone/securitycode":
				h := rc19Header(
					"Content-Type", "application/json",
					"scnt", "scnt-m-2",
					"X-Apple-ID-Session-Id", "sess-m-2",
					"X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-member-old")),
				)
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{"success":0}`)), Request: r}, nil
			default:
				t.Fatalf("unexpected GSA request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		gsa := applenative.NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>"}, nil
		})
		t.Cleanup(gsa.Close)
		state, err := gsa.Login(ctx, "member-web2fa@icloud.com", []byte("MemberPass!1"))
		if err != nil {
			t.Fatalf("Login: %v", err)
		}
		_, _ = gsa.DiscoverPhones(ctx, state)
		if withWebVerify {
			if err := gsa.VerifyCode(ctx, state, applenative.MethodSMS, 1, "123456"); err != nil {
				t.Fatalf("VerifyCode: %v", err)
			}
			if !state.Web2FAVerified() {
				t.Fatal("expected state.Web2FAVerified() == true")
			}
			state.PET = "GTMd-member-old"
			state.Tokens[applenative.TokenPET] = "GTMd-member-old"
		} else {
			state.Continuation = ""
			state.PET = "GSt5-direct-non-web"
			state.Tokens[applenative.TokenPET] = "GSt5-direct-non-web"
		}
		return gsa, state
	}

	setupMemberEnv := func(t *testing.T) (*Service, *secure.Cipher, *familyConnection, domain.Account, domain.Account, *int) {
		t.Helper()
		svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)
		org, err := repo.CreateAccount(ctx, domain.Account{
			Name:         "Org",
			AccountRole:  domain.AccountRolePrimary,
			Email:        "org-m@icloud.com",
			AppleLoginID: "org-m@icloud.com",
			MailboxType:  domain.MailboxTypeICloud,
			Enabled:      true,
		})
		if err != nil {
			t.Fatalf("CreateAccount org: %v", err)
		}
		target, err := repo.CreateAccount(ctx, domain.Account{
			Name:         "Target",
			AccountRole:  domain.AccountRoleMember,
			Email:        "member-web2fa@icloud.com",
			AppleLoginID: "member-web2fa@icloud.com",
			MailboxType:  domain.MailboxTypeICloud,
			Enabled:      true,
		})
		if err != nil {
			t.Fatalf("CreateAccount target: %v", err)
		}
		orgBox, err := rowCipher.EncryptNativeSession(org.ID, domain.NativeSessionSecrets{
			AppleID:      org.AppleLoginID,
			ADSID:        "adsid-org-m",
			DSID:         "99887766",
			MMEAuthToken: "mme-org-m",
		}, org.Email)
		if err != nil {
			t.Fatalf("EncryptNativeSession org: %v", err)
		}
		orgSession := domain.NativeSession{
			AccountID:         org.ID,
			AccountEmail:      org.Email,
			AppleID:           org.AppleLoginID,
			Status:            "authenticated",
			SessionCiphertext: orgBox,
		}
		if err := repo.SaveNativeSessionForAccount(ctx, orgSession, 0); err != nil {
			t.Fatalf("SaveNativeSessionForAccount org: %v", err)
		}
		addMemberCalls := 0
		orgConn := &familyConnection{
			account: org,
			session: orgSession,
			creds: applenative.FamilyCredentials{
				AppleID:      org.AppleLoginID,
				ADSID:        "adsid-org-m",
				DSID:         "99887766",
				MMEAuthToken: "mme-org-m",
				ICloudToken:  "icloud-org-m",
				FamilyToken:  "fam-org-m",
				DeviceID:     "device-org-m",
				AnisetteHeaders: map[string]string{
					"X-Apple-I-MD":      "otp-org-m",
					"X-Apple-I-MD-M":    "mid-org-m",
					"X-Mme-Device-Id":   "device-org-m",
					"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
				},
			},
			client: applenative.NewFamilyClient(roundTripFunc(func(*http.Request) (*http.Response, error) {
				addMemberCalls++
				return nil, errStopAtFamilyAdd
			}), 5*time.Second),
		}
		return svc, rowCipher, orgConn, org, target, &addMemberCalls
	}

	t.Run("web2fa_old_gtmd_trusts_relogins_and_fetches_fresh_pet", func(t *testing.T) {
		svc, rowCipher, orgConn, org, target, addMemberCalls := setupMemberEnv(t)
		gsa, state := makeWeb2FAState(t, true)
		spy := &rc19MemberAddGSASpy{
			GSAClient: gsa,
			reloginFresh: &applenative.GSALogin{
				ADSID:  state.ADSID,
				PET:    "GSt5-member-fresh",
				Tokens: map[string]string{applenative.TokenPET: "GSt5-member-fresh"},
			},
		}
		ch := &memberAddChallenge{
			id:        "ch-m-web2fa",
			adminID:   7,
			organizer: org,
			target:    target,
			client:    spy,
			state:     state,
			expiresAt: now.Add(10 * time.Minute),
		}
		var err error
		ch.passwordBox, err = rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte("MemberPass!1"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}

		_, err = svc.finishMemberAdd(ctx, orgConn, ch)
		if err == nil || *addMemberCalls == 0 {
			t.Fatalf("expected finishMemberAdd to reach family add endpoint, got err=%v addMemberCalls=%d", err, *addMemberCalls)
		}
		wantSteps := []string{"trust_2sv", "relogin_with_state", "fetch_pet"}
		if !slices.Equal(spy.steps, wantSteps) {
			t.Fatalf("member add steps = %v, want %v", spy.steps, wantSteps)
		}
		if spy.reloginPrevPET != "" {
			t.Fatalf("expected old GTMd cleared before LoginAfter2FAWithState, got %q", spy.reloginPrevPET)
		}
		if len(spy.fetchedPETs) != 1 || spy.fetchedPETs[0] != "GSt5-member-fresh" {
			t.Fatalf("expected FetchPET to yield fresh PET only, got %v", spy.fetchedPETs)
		}
	})

	t.Run("trust_risk_blocked_aborts_immediately", func(t *testing.T) {
		svc, rowCipher, orgConn, org, target, _ := setupMemberEnv(t)
		gsa, state := makeWeb2FAState(t, true)
		spy := &rc19MemberAddGSASpy{
			GSAClient: gsa,
			trustErr:  applenative.ErrRiskBlocked,
		}
		ch := &memberAddChallenge{
			id:        "ch-m-risk",
			adminID:   7,
			organizer: org,
			target:    target,
			client:    spy,
			state:     state,
			expiresAt: now.Add(10 * time.Minute),
		}
		var err error
		ch.passwordBox, err = rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte("MemberPass!1"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if _, err := svc.finishMemberAdd(ctx, orgConn, ch); !errors.Is(err, applenative.ErrRiskBlocked) {
			t.Fatalf("expected ErrRiskBlocked abort, got %v", err)
		}
		if !slices.Equal(spy.steps, []string{"trust_2sv"}) {
			t.Fatalf("expected abort right after trust_2sv, got steps=%v", spy.steps)
		}
	})

	t.Run("missing_password_box_rejects_old_gtmd", func(t *testing.T) {
		svc, _, orgConn, org, target, _ := setupMemberEnv(t)
		gsa, state := makeWeb2FAState(t, true)
		spy := &rc19MemberAddGSASpy{GSAClient: gsa}
		ch := &memberAddChallenge{
			id:          "ch-m-nopass",
			adminID:     7,
			organizer:   org,
			target:      target,
			client:      spy,
			state:       state,
			passwordBox: "",
			expiresAt:   now.Add(10 * time.Minute),
		}
		if _, err := svc.finishMemberAdd(ctx, orgConn, ch); !errors.Is(err, applenative.ErrAppTokenMissing) {
			t.Fatalf("expected ErrAppTokenMissing without passwordBox, got %v", err)
		}
		if len(spy.steps) != 0 {
			t.Fatalf("expected no trust/relogin/fetch calls without passwordBox, got %v", spy.steps)
		}
		if state.PasswordEquivalentToken() != "" {
			t.Fatalf("expected old GTMd cleared from state, got %q", state.PasswordEquivalentToken())
		}
	})

	t.Run("non_web2fa_fetch_pet_success_skips_trust", func(t *testing.T) {
		svc, rowCipher, orgConn, org, target, addMemberCalls := setupMemberEnv(t)
		gsa, state := makeWeb2FAState(t, false)
		spy := &rc19MemberAddGSASpy{GSAClient: gsa}
		ch := &memberAddChallenge{
			id:        "ch-m-nonweb",
			adminID:   7,
			organizer: org,
			target:    target,
			client:    spy,
			state:     state,
			expiresAt: now.Add(10 * time.Minute),
		}
		var err error
		ch.passwordBox, err = rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte("MemberPass!1"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		_, err = svc.finishMemberAdd(ctx, orgConn, ch)
		if err == nil || *addMemberCalls == 0 {
			t.Fatalf("expected finishMemberAdd to reach family add endpoint, got err=%v addMemberCalls=%d", err, *addMemberCalls)
		}
		if !slices.Equal(spy.steps, []string{"fetch_pet"}) {
			t.Fatalf("non-web2FA path must not call TrustWebAuthSession when FetchPET succeeds, got steps=%v", spy.steps)
		}
	})
}

type rc19RecoveryRepo struct {
	*liveDTestRepo
	casMu     sync.Mutex
	savedRows []domain.NativeSession
}

var _ nativeRecoveryRepository = (*rc19RecoveryRepo)(nil)

func (r *rc19RecoveryRepo) CompareAndSwapNativeSessionForDevice(_ context.Context, expected, _ string, _ int, _ int64, row domain.NativeSession, _ int64) error {
	r.liveDTestRepo.mu.Lock()
	defer r.liveDTestRepo.mu.Unlock()
	cur, ok := r.liveDTestRepo.sessions[row.AccountID]
	if expected != "" && (!ok || cur.SessionCiphertext != expected) {
		return store.ErrNativeAccountChanged
	}
	r.liveDTestRepo.sessions[row.AccountID] = row
	r.casMu.Lock()
	r.savedRows = append(r.savedRows, row)
	r.casMu.Unlock()
	return nil
}

func TestRC19_Web2FANativeRecoveryTrustsReloginsAndBlocksOldGTMd(t *testing.T) {
	setupRecoveryEnv := func(t *testing.T, now time.Time, email, password string) (*Service, *rc19RecoveryRepo, *secure.Cipher, onboardCandidateFixture, string) {
		t.Helper()
		ctx := context.Background()
		repo := &rc19RecoveryRepo{liveDTestRepo: newLiveDTestRepo(func() time.Time { return now })}
		rowCipher := newW1CTestCipher(t)
		snapBytes := []byte("fake-sidecar-snapshot-archive")
		snapSum := sha256.Sum256(snapBytes)
		sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/headers"):
				_ = json.NewEncoder(w).Encode(map[string]any{
					"headers": map[string]string{
						"X-Apple-I-MD":   "otp-rec-1",
						"X-Apple-I-MD-M": "mid-rec-1",
					},
				})
			case strings.HasSuffix(r.URL.Path, "/code"):
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "654321"})
			case strings.HasSuffix(r.URL.Path, "/snapshot"):
				profileKey := strings.TrimPrefix(r.URL.Path, "/v1/profiles/")
				profileKey = strings.TrimSuffix(profileKey, "/snapshot")
				_ = json.NewEncoder(w).Encode(applenative.SidecarSnapshot{
					ProfileKey:    profileKey,
					ArchiveTGZB64: base64.StdEncoding.EncodeToString(snapBytes),
					SHA256:        hex.EncodeToString(snapSum[:]),
					FileCount:     1,
					SizeBytes:     len(snapBytes),
				})
			default:
				_, _ = io.WriteString(w, `{}`)
			}
		}))
		t.Cleanup(sidecarSrv.Close)

		svc := New(repo, rowCipher, config.Config{
			DeviceSidecarURL: sidecarSrv.URL,
			NativeTimeout:    10 * time.Second,
		}, nil)
		svc.now = func() time.Time { return now }
		t.Cleanup(svc.Close)

		fix := seedCandidateOnboardAccount(t, ctx, repo.liveDTestRepo, rowCipher, now, email, false, true)
		bundleJSON, err := json.Marshal(deviceGenerationBundle{
			LoginID:  email,
			Identity: fix.identity,
		})
		if err != nil {
			t.Fatalf("marshal generation bundle: %v", err)
		}
		encBundle, err := rowCipher.EncryptDeviceGeneration(fix.account.ID, int64(fix.gen.GenerationNo), bundleJSON, email)
		if err != nil {
			t.Fatalf("EncryptDeviceGeneration: %v", err)
		}
		fix.gen.EncryptedBundle = encBundle
		fix.gen.ActivatedAt = now.Add(-time.Hour)
		if err := repo.ActivateDeviceGeneration(ctx, fix.gen); err != nil {
			t.Fatalf("ActivateDeviceGeneration: %v", err)
		}
		credBox, err := rowCipher.EncryptAccountAutoLoginV2(fix.account.ID, email, secure.AccountAutoLoginCredentials{
			Password:   password,
			CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
		})
		if err != nil {
			t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
		}
		repo.liveDTestRepo.mu.Lock()
		repo.liveDTestRepo.autoLoginConfigs[fix.account.ID] = domain.AccountAutoLoginConfig{
			AccountID:             fix.account.ID,
			Enabled:               true,
			Revision:              1,
			Region:                "global",
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: credBox,
		}
		repo.liveDTestRepo.mu.Unlock()

		oldBox, err := rowCipher.EncryptNativeSession(fix.account.ID, domain.NativeSessionSecrets{
			AppleID:      email,
			ADSID:        "adsid-rec-old",
			DSID:         "11223344",
			MMEAuthToken: "expired-mme",
		}, email)
		if err != nil {
			t.Fatalf("EncryptNativeSession old: %v", err)
		}
		if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
			AccountID:         fix.account.ID,
			AccountEmail:      email,
			AppleID:           email,
			Status:            "expired",
			SessionCiphertext: oldBox,
		}, 0); err != nil {
			t.Fatalf("SaveNativeSessionForAccount old: %v", err)
		}
		return svc, repo, rowCipher, fix, oldBox
	}

	t.Run("native_recovery_relogins_after_validate_and_uses_fresh_pet", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		ctx := context.Background()
		email := "rec-web2fa@icloud.com"
		password := "RecPass!2026"
		svc, repo, rowCipher, fix, oldBox := setupRecoveryEnv(t, now, email, password)

		const adsid = "adsid-rec-web2fa"
		const idms = "idms-rec-web2fa"
		validated := false
		var steps []string
		var delegateBasicPass string

		handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, &steps, func(_ int) (string, string, http.Header, int) {
			if validated {
				return "", "GSt5-recovery-fresh", nil, http.StatusOK
			}
			h := rc19Header(
				"scnt", "scnt-rec-1",
				"X-Apple-ID-Session-Id", "sess-rec-1",
			)
			return "trustedDeviceSecondaryAuth", "GTMd-recovery-pre-2fa", h, http.StatusOK
		})
		okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>11223344</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-rec-ok</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>` + email + `</string></dict></dict></dict></dict></dict></plist>`
		okValidatePlist := `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/grandslam/GsService2/validate":
				steps = append(steps, "verify_td_validate")
				validated = true
				h := rc19Header(
					"Content-Type", "text/x-xml-plist",
					"scnt", "scnt-rec-2",
					"X-Apple-ID-Session-Id", "sess-rec-2",
				)
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(okValidatePlist)), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				steps = append(steps, "login_delegates")
				_, pass, _ := r.BasicAuth()
				delegateBasicPass = pass
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			default:
				t.Fatalf("unexpected recovery request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		if err := svc.recoverNativeSessionWithOptions(ctx, fix.account.ID, oldBox, true); err != nil {
			t.Fatalf("recoverNativeSessionWithOptions: %v (steps=%v)", err, steps)
		}
		if delegateBasicPass != "GSt5-recovery-fresh" {
			t.Fatalf("loginDelegates BasicAuth password = %q, want GSt5-recovery-fresh", delegateBasicPass)
		}
		verifyIdx := slices.Index(steps, "verify_td_validate")
		delegateIdx := slices.Index(steps, "login_delegates")
		secondCompleteIdx := -1
		for i := verifyIdx + 1; i < len(steps); i++ {
			if steps[i] == "gsa_complete" {
				secondCompleteIdx = i
				break
			}
		}
		if verifyIdx < 0 || secondCompleteIdx < 0 || delegateIdx < 0 || !(verifyIdx < secondCompleteIdx && secondCompleteIdx < delegateIdx) {
			t.Fatalf("unexpected recovery step order %v", steps)
		}
		// Any intermediate checkpoint saved before relogin must never contain pre-2FA GTMd.
		repo.casMu.Lock()
		saved := slices.Clone(repo.savedRows)
		repo.casMu.Unlock()
		for _, row := range saved {
			if row.Status == "delegate_failed" {
				if cp, decErr := rowCipher.DecryptNativeCheckpoint(fix.account.ID, row.SessionCiphertext, email); decErr == nil {
					if cp.GSTokens[applenative.TokenPET] == "GTMd-recovery-pre-2fa" {
						t.Fatalf("recovery checkpoint leaked pre-2FA GTMd PET: %+v", cp.GSTokens)
					}
				}
			}
		}
	})

	t.Run("native_recovery_relogin_failure_does_not_fallback_to_pre2fa_gtmd", func(t *testing.T) {
		now := time.Date(2026, 12, 29, 12, 10, 0, 0, time.UTC)
		ctx := context.Background()
		email := "rec-web2fa-fail@icloud.com"
		password := "RecPass!2026"
		svc, _, _, fix, oldBox := setupRecoveryEnv(t, now, email, password)

		const adsid = "adsid-rec-fail"
		const idms = "idms-rec-fail"
		var steps []string
		delegateCalls := 0

		handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, &steps, func(call int) (string, string, http.Header, int) {
			if call == 1 {
				h := rc19Header(
					"scnt", "scnt-recf-1",
					"X-Apple-ID-Session-Id", "sess-recf-1",
				)
				return "trustedDeviceSecondaryAuth", "GTMd-recovery-pre-2fa", h, http.StatusOK
			}
			// Relogin fails with upstream 500; recovery must NOT fall back to cleared pre-2FA GTMd.
			return "", "", nil, http.StatusInternalServerError
		})
		okValidatePlist := `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2":
				return handleGsService2(r)
			case "/grandslam/GsService2/validate":
				steps = append(steps, "verify_td_validate")
				h := rc19Header(
					"Content-Type", "text/x-xml-plist",
					"scnt", "scnt-recf-2",
					"X-Apple-ID-Session-Id", "sess-recf-2",
				)
				return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(okValidatePlist)), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				delegateCalls++
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			default:
				t.Fatalf("unexpected recovery request %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		if err := svc.recoverNativeSessionWithOptions(ctx, fix.account.ID, oldBox, true); err == nil {
			t.Fatalf("expected relogin failure to abort recovery instead of falling back to stale GTMd (steps=%v)", steps)
		}
		if delegateCalls != 0 {
			t.Fatalf("must not invoke loginDelegates after web2FA relogin failure, got %d calls", delegateCalls)
		}
	})
}

type rc19TerminalDiscoveryGSAStub struct {
	discoverErr   error
	discoverCalls int
	sendCalls     int
}

func (s *rc19TerminalDiscoveryGSAStub) Login(context.Context, string, []byte) (*applenative.GSALogin, error) {
	return nil, errors.New("unused")
}

func (s *rc19TerminalDiscoveryGSAStub) DiscoverPhones(context.Context, *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	s.discoverCalls++
	return applenative.PhoneDiscovery{}, s.discoverErr
}

func (s *rc19TerminalDiscoveryGSAStub) SendCode(context.Context, *applenative.GSALogin, string, int) error {
	s.sendCalls++
	return nil
}

func (s *rc19TerminalDiscoveryGSAStub) SendSMSCodeWithDiscovery(context.Context, *applenative.GSALogin, int) (applenative.PhoneDiscovery, error) {
	s.sendCalls++
	return applenative.PhoneDiscovery{}, nil
}

func (s *rc19TerminalDiscoveryGSAStub) VerifyCode(context.Context, *applenative.GSALogin, string, int, string) error {
	return nil
}

func (s *rc19TerminalDiscoveryGSAStub) FetchPET(context.Context, *applenative.GSALogin) (string, error) {
	return "", nil
}

func (s *rc19TerminalDiscoveryGSAStub) FetchRequiredTokens(context.Context, *applenative.GSALogin, ...string) error {
	return nil
}

func (s *rc19TerminalDiscoveryGSAStub) Close() {}

func TestRC19_MemberVerificationDegradedDiscoveryPropagatesTerminalErrors(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "account_locked", err: &applenative.GSAAuthError{AppleErrorCode: "-20208", Err: applenative.ErrAccountLocked}},
		{name: "sign_in_restricted", err: &applenative.GSAAuthError{AppleErrorCode: "-20283", Err: applenative.ErrSignInRestricted}},
		{name: "risk_blocked", err: &applenative.GSAAuthError{AppleErrorCode: "-22421", Err: applenative.ErrRiskBlocked}},
		{name: "rate_limited", err: &applenative.RetryError{Kind: applenative.ErrRateLimited, After: 30 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, _, _ := newOnboardTestEnv(t, now)
			org, err := repo.CreateAccount(ctx, domain.Account{
				Name:         "Organizer",
				AccountRole:  domain.AccountRolePrimary,
				Email:        "org-term-" + tc.name + "@icloud.com",
				AppleLoginID: "org-term-" + tc.name + "@icloud.com",
				MailboxType:  domain.MailboxTypeICloud,
				Enabled:      true,
			})
			if err != nil {
				t.Fatalf("CreateAccount organizer: %v", err)
			}
			target, err := repo.CreateAccount(ctx, domain.Account{
				Name:         "Member",
				AccountRole:  domain.AccountRoleMember,
				Email:        "sub-term-" + tc.name + "@icloud.com",
				AppleLoginID: "sub-term-" + tc.name + "@icloud.com",
				MailboxType:  domain.MailboxTypeICloud,
				Enabled:      true,
			})
			if err != nil {
				t.Fatalf("CreateAccount target: %v", err)
			}
			stub := &rc19TerminalDiscoveryGSAStub{discoverErr: tc.err}
			challengeID := "ch-term-" + tc.name
			ch := &memberAddChallenge{
				id:        challengeID,
				adminID:   7,
				organizer: org,
				target:    target,
				client:    stub,
				state:     &applenative.GSALogin{ADSID: "adsid-term", Continuation: "secondaryAuth"},
				method:    applenative.MethodSMS,
				phoneID:   1,
				expiresAt: now.Add(10 * time.Minute),
			}
			ch.verification.continuation = "secondaryAuth"
			ch.verification.phones = []applenative.TrustedPhone{{ID: 1, Label: "SMS Phone #1"}}
			ch.verification.phoneDiscoveryDegraded = true
			ch.verification.noTrustedDevices = true

			if err := svc.parkMemberAdd(ch); err != nil {
				t.Fatalf("parkMemberAdd: %v", err)
			}
			if _, err := svc.RegisterSystemChallenge(ctx, challengeID, target.ID, 7, "family_member_add", applenative.MethodSMS, ch.expiresAt); err != nil {
				t.Fatalf("RegisterSystemChallenge: %v", err)
			}
			if err := svc.UpdateChallengeVerification(ctx, challengeID, 7, ch.result().NativeAuthResult); err != nil {
				t.Fatalf("UpdateChallengeVerification: %v", err)
			}

			_, err = svc.RequestFamilyMemberAddCode(ctx, org.ID, 7, challengeID, applenative.MethodSMS, 1)
			if !errors.Is(err, tc.err) {
				t.Fatalf("RequestFamilyMemberAddCode err = %v, want %v", err, tc.err)
			}
			if stub.discoverCalls != 1 {
				t.Fatalf("expected 1 DiscoverPhones call, got %d", stub.discoverCalls)
			}
			if stub.sendCalls != 0 {
				t.Fatalf("must not send SMS after terminal discovery error, got %d send calls", stub.sendCalls)
			}
			_, ok, refreshErr := svc.refreshMemberAddFallbackVerification(ctx, org.ID, 7, challengeID)
			if ok || !errors.Is(refreshErr, tc.err) {
				t.Fatalf("refreshMemberAddFallbackVerification ok=%v err=%v, want ok=false err=%v", ok, refreshErr, tc.err)
			}
		})
	}
}

func TestRC19_Web2FATrustRiskBlockedAbortsFinishNativeLogin(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 5, 0, 0, time.UTC)
	password := "Secret!Risk22421"
	adsid := "adsid-trust-risk"
	idms := "idms-trust-risk"
	svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)
	fix := seedCandidateOnboardAccount(t, ctx, repo, rowCipher, now, "trust-risk@icloud.com", true, false)

	var steps []string
	var srpCalls, delegateCalls int
	handleGsService2 := newRC19GSASRPHandler(t, password, adsid, idms, &steps, func(call int) (string, string, http.Header, int) {
		srpCalls = call
		return "", "", nil, http.StatusInternalServerError
	})

	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/grandslam/GsService2":
			return handleGsService2(r)
		case "/auth":
			h := rc19Header(
				"Content-Type", "application/json",
				"scnt", "scnt-risk-1",
				"X-Apple-ID-Session-Id", "sess-risk-1",
			)
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: h, Body: io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)), Request: r}, nil
		case "/auth/verify/phone/securitycode":
			steps = append(steps, "verify_sms")
			h := rc19Header(
				"Content-Type", "application/json",
				"scnt", "scnt-risk-2",
				"X-Apple-ID-Session-Id", "sess-risk-2",
				"X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-pre-trust-risk")),
			)
			return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		case "/auth/2sv/trust":
			steps = append(steps, "trust_2sv_risk")
			h := rc19Header("Content-Type", "application/json")
			return &http.Response{
				StatusCode: http.StatusPreconditionFailed,
				Header:     h,
				Body:       io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-22421","message":"High-risk rejection"}]}`)),
				Request:    r,
			}, nil
		case "/setup/iosbuddy/loginDelegates":
			delegateCalls++
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
			return nil, nil
		}
	})
	client := applenative.NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>"}, nil
	})
	t.Cleanup(client.Close)

	state := &applenative.GSALogin{ADSID: adsid, Continuation: "secondaryAuth"}
	_, _ = client.DiscoverPhones(ctx, state)
	if err := client.VerifyCode(ctx, state, applenative.MethodSMS, 1, "123456"); err != nil {
		t.Fatalf("VerifyCode: %v", err)
	}
	ch := &nativeChallenge{
		id:            "ch-trust-risk",
		account:       fix.account,
		adminID:       7,
		region:        "global",
		client:        client,
		transport:     rt,
		sourceMissing: true,
		state:         state,
		method:        applenative.MethodSMS,
		phoneID:       1,
		phones:        []applenative.TrustedPhone{{ID: 1, Label: "+1 •••• 1234"}},
		expiresAt:     now.Add(5 * time.Minute),
	}
	pwBox, err := rowCipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte(password))
	if err != nil {
		t.Fatalf("EncryptNativeChallengePassword: %v", err)
	}
	ch.passwordBox = pwBox

	_, err = svc.finishNativeLogin(ctx, ch)
	if !errors.Is(err, applenative.ErrRiskBlocked) {
		t.Fatalf("finishNativeLogin err = %v, want ErrRiskBlocked (steps=%v)", err, steps)
	}
	if srpCalls != 0 || delegateCalls != 0 {
		t.Fatalf("must abort immediately on /auth/2sv/trust -22421 without relogin/delegates: srpCalls=%d delegateCalls=%d", srpCalls, delegateCalls)
	}
}
