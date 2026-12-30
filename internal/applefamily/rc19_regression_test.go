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
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"howett.net/plist"

	"icloud-api/internal/applenative"
	"icloud-api/internal/applenative/srp"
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

func TestWeb2FASMSVerifyTrustsAndReloginsBeforeDelegate(t *testing.T) {
	now := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, rowCipher, _ := newOnboardTestEnv(t, now)

	email := "sms-onboard@gmail.com"
	password := "TestPass!2026"
	fix := seedCandidateOnboardAccount(t, ctx, repo, rowCipher, now, email, true, false)

	params := srp.NewParams()
	salt := []byte("0123456789abcdef")
	bExp := big.NewInt(19)
	sk := bytes.Repeat([]byte{0x5a}, 32)
	const adsid = "adsid-sms-onboard"
	const idms = "idms-sms-onboard"

	trusted := false
	var sessionKey []byte
	var pubA *big.Int
	var steps []string
	var delegateBasicPass string
	var trustIdentityHeader string

	handleGsService2 := func(r *http.Request) (*http.Response, error) {
		raw, _ := io.ReadAll(r.Body)
		var doc map[string]any
		if _, err := plist.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal GsService2: %v", err)
		}
		reqDoc, _ := doc["Request"].(map[string]any)
		op, _ := reqDoc["o"].(string)
		switch op {
		case "init":
			steps = append(steps, "gsa_init")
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
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/x-xml-plist"}}, Body: io.NopCloser(bytes.NewReader(respBytes)), Request: r}, nil
		case "complete":
			steps = append(steps, "gsa_complete")
			m1, _ := reqDoc["M1"].([]byte)
			m2 := sha256.Sum256(append(append(rc19PadBigInt256(pubA), m1...), sessionKey...))
			cont := "secondaryAuth"
			petTok := "GTMd-pre-2fa-untrusted"
			if trusted {
				cont = ""
				petTok = "GSt5-post-2fa-trusted"
			}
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
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/x-xml-plist"}}, Body: io.NopCloser(bytes.NewReader(respBytes)), Request: r}, nil
		case "apptokens":
			steps = append(steps, "gsa_apptokens")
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
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/x-xml-plist"}}, Body: io.NopCloser(bytes.NewReader(respBytes)), Request: r}, nil
		default:
			t.Fatalf("unexpected GsService2 op %q", op)
			return nil, nil
		}
	}

	okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>11223344</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-sms-ok</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>` + email + `</string></dict></dict></dict></dict></dict></plist>`
	const okPlist = `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/grandslam/GsService2":
			return handleGsService2(r)
		case "/auth":
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			h.Set("scnt", "scnt-sms")
			h.Set("X-Apple-ID-Session-Id", "sess-sms")
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: h, Body: io.NopCloser(strings.NewReader(`{"serviceErrors":[{"code":"-28248"}]}`)), Request: r}, nil
		case "/auth/verify/phone/securitycode":
			steps = append(steps, "verify_sms")
			h := make(http.Header)
			h.Set("Content-Type", "application/json")
			h.Set("scnt", "scnt-sms-2")
			h.Set("X-Apple-ID-Session-Id", "sess-sms-2")
			h.Set("X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(adsid+":GTMd-verify-pre-trust")))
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
	if state.PasswordEquivalentToken() != "" {
		t.Fatalf("pre-2FA Login retained PET %q, want empty", state.PasswordEquivalentToken())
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
	_, err = svc.VerifyDeviceOnboard(ctx, fix.account.ID, 7, challengeID, "654321", applenative.MethodSMS, 1)
	if err != nil {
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
}
