package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type w2aStoreTestRepo struct {
	*w12TestRepo
	storeMu       sync.Mutex
	storeSessions map[int64]store.AppleStoreSession
	challenges    map[string]store.AuthChallenge
	leaseUntil    time.Time
}

func newW2AStoreTestRepo() *w2aStoreTestRepo {
	return &w2aStoreTestRepo{
		w12TestRepo:   newW12TestRepo(),
		storeSessions: make(map[int64]store.AppleStoreSession),
		challenges:    make(map[string]store.AuthChallenge),
	}
}

func (r *w2aStoreTestRepo) SaveNativeDeviceForAccount(_ context.Context, row domain.NativeDevice, _ string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices[row.AccountID] = row
	return nil
}

func (r *w2aStoreTestRepo) GetAccountLease(_ context.Context, accountID int64) (store.AccountRuntimeLease, error) {
	return store.AccountRuntimeLease{
		AccountID:  accountID,
		OwnerID:    "node-w2a",
		OwnerEpoch: 1,
		LeaseUntil: r.leaseUntil,
	}, nil
}

func (r *w2aStoreTestRepo) SaveAuthChallenge(_ context.Context, row store.AuthChallenge) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	r.challenges[row.ChallengeID] = row
	return nil
}

func (r *w2aStoreTestRepo) GetAuthChallenge(_ context.Context, id string) (store.AuthChallenge, error) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	if row, ok := r.challenges[id]; ok {
		return row, nil
	}
	return store.AuthChallenge{}, store.ErrNotFound
}

func (r *w2aStoreTestRepo) ListAuthChallenges(_ context.Context, status string, accountID int64, purpose string, _ int) ([]store.AuthChallenge, error) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	var out []store.AuthChallenge
	for _, row := range r.challenges {
		if status != "" && row.Status != status {
			continue
		}
		if accountID > 0 && row.AccountID != accountID {
			continue
		}
		if purpose != "" && row.Purpose != purpose {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

func (r *w2aStoreTestRepo) ResolveAuthChallenge(_ context.Context, id string, _ int64, status string) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	if row, ok := r.challenges[id]; ok {
		row.Status = status
		r.challenges[id] = row
	}
	return nil
}

func (r *w2aStoreTestRepo) GetAppleStoreSession(_ context.Context, accountID int64) (store.AppleStoreSession, error) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	if row, ok := r.storeSessions[accountID]; ok {
		return row, nil
	}
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *w2aStoreTestRepo) SaveAppleStoreSession(_ context.Context, row store.AppleStoreSession, _ int64) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	r.storeSessions[row.AccountID] = row
	return nil
}

func (r *w2aStoreTestRepo) ExpireAppleStoreSession(_ context.Context, row store.AppleStoreSession) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	r.storeSessions[row.AccountID] = row
	return nil
}

func (r *w2aStoreTestRepo) DeleteAppleStoreSession(_ context.Context, accountID int64) error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	delete(r.storeSessions, accountID)
	return nil
}

type w2aFakeStoreGSA struct {
	mu           sync.Mutex
	loginCalls   int
	loginPass    []string
	loginState   *applenative.GSALogin
	loginErr     error
	discoverResp applenative.PhoneDiscovery
	discoverErr  error
	sendCalls    []string
	sendPhoneIDs []int
	sendErr      error
	verifyCalls  []string
	verifyErr    error
	closed       bool
}

func (f *w2aFakeStoreGSA) Login(_ context.Context, _ string, password []byte) (*applenative.GSALogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loginCalls++
	f.loginPass = append(f.loginPass, string(password))
	if f.loginErr != nil {
		return nil, f.loginErr
	}
	if f.loginState != nil {
		return f.loginState, nil
	}
	return &applenative.GSALogin{Continuation: "trustedDeviceSecondaryAuth"}, nil
}

func (f *w2aFakeStoreGSA) DiscoverPhones(_ context.Context, _ *applenative.GSALogin) (applenative.PhoneDiscovery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.discoverErr != nil {
		return applenative.PhoneDiscovery{}, f.discoverErr
	}
	return f.discoverResp, nil
}

func (f *w2aFakeStoreGSA) SendCode(_ context.Context, _ *applenative.GSALogin, method string, phoneID int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, method)
	f.sendPhoneIDs = append(f.sendPhoneIDs, phoneID)
	return f.sendErr
}

func (f *w2aFakeStoreGSA) VerifyCode(_ context.Context, _ *applenative.GSALogin, method string, phoneID int, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls = append(f.verifyCalls, method+":"+code)
	return f.verifyErr
}

func (f *w2aFakeStoreGSA) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

type w2aRoundTripFunc func(*http.Request) (*http.Response, error)

func (f w2aRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func setupW2AStoreService(t *testing.T, sidecarHandler http.HandlerFunc) (*Service, *w2aStoreTestRepo, domain.Account, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	cipher, err := secure.NewCipher(bytes.Repeat([]byte("w"), 32))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	repo := newW2AStoreTestRepo()
	repo.leaseUntil = now.Add(time.Hour)
	acc := domain.Account{
		ID:           701,
		Email:        "store-w2a@example.com",
		AppleLoginID: "store-w2a@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	repo.accounts[acc.ID] = acc

	devBox, err := cipher.EncryptNativeDevice(acc.ID, domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")),
		SerialNumber:  "C02W2A001MAC",
		AdiPBB64:      base64.StdEncoding.EncodeToString([]byte("adi-pb-bytes")),
		APSTokenB64:   base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32)),
	}, acc.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	repo.devices[acc.ID] = domain.NativeDevice{
		AccountID:        acc.ID,
		Provider:         "sidecar_adi",
		DeviceIDHash:     "dev-w2a-hash",
		Provisioned:      true,
		HasAPSCredential: true,
		DeviceCiphertext: devBox,
	}
	repo.sessions[acc.ID] = domain.NativeSession{
		AccountID: acc.ID,
		AppleID:   acc.AppleLoginID,
		Status:    "authenticated",
	}
	apsSecrets := mustTestAPSSecrets(t, now)
	apsSecrets.MACAddress = []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55}
	apsBox, err := cipher.EncryptAppleAPS(acc.ID, apsSecrets)
	if err != nil {
		t.Fatalf("EncryptAppleAPS: %v", err)
	}
	repo.apsDevices[acc.ID] = store.AppleAPSDevice{
		AccountID:        acc.ID,
		Enabled:          true,
		DeviceRegistered: true,
		CertNotAfter:     now.Add(24 * time.Hour),
		Ciphertext:       apsBox,
	}

	var sidecarURL string
	if sidecarHandler != nil {
		srv := httptest.NewServer(sidecarHandler)
		t.Cleanup(srv.Close)
		sidecarURL = srv.URL
	}

	svc := New(repo, cipher, config.Config{
		NativeTimeout:      5 * time.Second,
		DeviceSidecarURL:   sidecarURL,
		DeviceSidecarToken: strings.Repeat("s", 32),
	}, fakeHeaderProvider{})
	svc.sidecarPool = nil
	svc.now = func() time.Time { return now }
	svc.deviceCodeWindow = 150 * time.Millisecond
	svc.deviceCodeRetryInterval = 20 * time.Millisecond
	t.Cleanup(svc.Close)
	if _, _, err := svc.loadOrCreateDeviceSecrets(context.Background(), acc); err != nil {
		t.Fatalf("loadOrCreateDeviceSecrets: %v", err)
	}
	return svc, repo, acc, now
}

func makeW2AStoreClient(rt http.RoundTripper) *applenative.StoreClient {
	c := applenative.NewStoreClient(rt, 5*time.Second)
	c.SAPSigner = func(context.Context, string, applenative.StoreSAPBag, []byte) (string, error) {
		return base64.StdEncoding.EncodeToString([]byte("sap-sig-w2a")), nil
	}
	c.RestoreFrameworkState(applenative.StoreFrameworkState{
		GUID:                "001122334455",
		BagAuthEndpoint:     "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
		SetupURL:            "https://buy.itunes.apple.com/setup",
		CertificateURL:      "https://buy.itunes.apple.com/cert",
		SAPVersion:          200,
		ConfiguratorProfile: "Configurator/2.18",
	})
	return c
}

func TestStoreVerify_Upstream204DoesNotIncrementInvalidCodes(t *testing.T) {
	svc, _, acc, now := setupW2AStoreService(t, nil)
	ctx := context.Background()

	var mode atomic.Int32 // 0: HTTP 204 upstream rejection, 1: explicit Apple invalid code
	invalidCodePlist, _ := plist.Marshal(map[string]any{
		"failureType":     "-5000",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
	}, plist.XMLFormat)

	client := makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if mode.Load() == 0 {
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
			Body:       io.NopCloser(bytes.NewReader(invalidCodePlist)),
			Request:    r,
		}, nil
	}))

	chID := "store-ch-204"
	guid := "001122334455"
	lifeCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch := &storeChallenge{
		challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
		id:                 chID,
		account:            acc,
		adminID:            1,
		guid:               guid,
		client:             client,
		expires:            now.Add(5 * time.Minute),
		verification:       &storeVerification{method: applenative.MethodTrustedDevice, localCodeEligible: true},
	}
	var err error
	ch.passwordBox, err = svc.cipher.EncryptNativeChallengePassword(ch.binding(), []byte("secret-pass"))
	if err != nil {
		t.Fatalf("EncryptNativeChallengePassword: %v", err)
	}
	if err := svc.keepStoreChallenge(ch); err != nil {
		t.Fatalf("keepStoreChallenge: %v", err)
	}
	if _, err := svc.RegisterSystemChallenge(ctx, ch.id, acc.ID, 1, "store_login", applenative.MethodTrustedDevice, ch.expires); err != nil {
		t.Fatalf("RegisterSystemChallenge: %v", err)
	}
	if err := svc.UpdateChallengeVerification(ctx, ch.id, 1, ch.storeVerificationMetadata()); err != nil {
		t.Fatalf("UpdateChallengeVerification: %v", err)
	}

	// 4 consecutive HTTP 204 responses (> maxInvalidCodes=3) must NOT increment invalidCodes or evict the challenge.
	for i := 0; i < maxInvalidCodes+1; i++ {
		code := []byte("12345" + string(rune('0'+i)))
		_, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, chID, code, nil, nil)
		if !errors.Is(err, applenative.ErrStoreRejected) {
			t.Fatalf("attempt %d expected ErrStoreRejected, got %v", i, err)
		}
		var upstream *applenative.StoreUpstreamError
		if !errors.As(err, &upstream) || upstream.Stage != "auth_code" || upstream.HTTPStatus != http.StatusNoContent {
			t.Fatalf("attempt %d expected StoreUpstreamError(auth_code, 204), got %+v", i, upstream)
		}
		if ch.invalidCodes != 0 {
			t.Fatalf("HTTP 204 must never increment invalidCodes, got %d", ch.invalidCodes)
		}
	}

	// Explicit Apple verification code rejection MUST increment invalidCodes.
	mode.Store(1)
	if _, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, chID, []byte("654321"), nil, nil); !errors.Is(err, applenative.ErrVerificationCode) {
		t.Fatalf("expected ErrVerificationCode, got %v", err)
	}
	if ch.invalidCodes != 1 {
		t.Fatalf("explicit ErrVerificationCode should increment invalidCodes to 1, got %d", ch.invalidCodes)
	}
}

func TestStoreAutoLocalCode_Upstream204PropagatesErrorWhileCodeFailureFallsBack(t *testing.T) {
	twoFactorPlist, _ := plist.Marshal(map[string]any{
		"failureType":     "",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
		"m-allowed":       false,
	}, plist.XMLFormat)
	invalidCodePlist, _ := plist.Marshal(map[string]any{
		"failureType":     "-5000",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
	}, plist.XMLFormat)

	sidecarOK := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/code") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"device_id": "DEV-W2A-001", "code": "246810"})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}

	t.Run("stage2_http_204_not_swallowed_and_no_code_replay", func(t *testing.T) {
		svc, _, acc, _ := setupW2AStoreService(t, sidecarOK)
		var stage2Posts atomic.Int32

		origStoreFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			return makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				var doc map[string]any
				_, _ = plist.Unmarshal(raw, &doc)
				if doc["password"] == "secret-pass" {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
						Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
						Request:    r,
					}, nil
				}
				stage2Posts.Add(1)
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			})), nil
		}
		t.Cleanup(func() { newStoreClientFn = origStoreFn })

		_, ch, err := svc.StartStoreSessionWithOptions(context.Background(), acc.ID, 1, []byte("secret-pass"), StoreLoginOptions{UseLocalDeviceCode: true})
		if ch != nil {
			t.Fatalf("expected nil challenge on stage-2 upstream 204 (must not swallow error), got %+v", ch)
		}
		if !errors.Is(err, applenative.ErrStoreRejected) {
			t.Fatalf("expected ErrStoreRejected, got %v", err)
		}
		var upstream *applenative.StoreUpstreamError
		if !errors.As(err, &upstream) || upstream.Stage != "auth_code" || upstream.HTTPStatus != http.StatusNoContent {
			t.Fatalf("expected structured StoreUpstreamError(auth_code, 204), got %+v", upstream)
		}
		if stage2Posts.Load() != 5 {
			t.Fatalf("stage-2 bare edge 204 must retry up to budget 5, got %d", stage2Posts.Load())
		}
		svc.challengeMu.Lock()
		orphan := svc.storeChallenges[acc.ID]
		svc.challengeMu.Unlock()
		if orphan != nil {
			t.Fatalf("expected orphan challenge cleaned up after upstream rejection")
		}
	})

	t.Run("stage2_origin_http_204_never_replays_2fa_code", func(t *testing.T) {
		svc, _, acc, _ := setupW2AStoreService(t, sidecarOK)
		var stage2Posts atomic.Int32

		origStoreFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			return makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				var doc map[string]any
				_, _ = plist.Unmarshal(raw, &doc)
				if doc["password"] == "secret-pass" {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
						Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
						Request:    r,
					}, nil
				}
				stage2Posts.Add(1)
				return &http.Response{
					StatusCode: http.StatusNoContent,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			})), nil
		}
		t.Cleanup(func() { newStoreClientFn = origStoreFn })

		_, ch, err := svc.StartStoreSessionWithOptions(context.Background(), acc.ID, 1, []byte("secret-pass"), StoreLoginOptions{UseLocalDeviceCode: true})
		if ch != nil {
			t.Fatalf("expected nil challenge on stage-2 origin 204, got %+v", ch)
		}
		if !errors.Is(err, applenative.ErrStoreRejected) {
			t.Fatalf("expected ErrStoreRejected, got %v", err)
		}
		if stage2Posts.Load() != 1 {
			t.Fatalf("stage-2 origin-headed 204 must never replay 2FA code, got %d", stage2Posts.Load())
		}
	})

	t.Run("stage2_explicit_invalid_code_falls_back_to_manual_dialog", func(t *testing.T) {
		svc, _, acc, _ := setupW2AStoreService(t, sidecarOK)

		origStoreFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			return makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				var doc map[string]any
				_, _ = plist.Unmarshal(raw, &doc)
				if doc["password"] == "secret-pass" {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
						Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
						Request:    r,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(bytes.NewReader(invalidCodePlist)),
					Request:    r,
				}, nil
			})), nil
		}
		t.Cleanup(func() { newStoreClientFn = origStoreFn })

		_, ch, err := svc.StartStoreSessionWithOptions(context.Background(), acc.ID, 1, []byte("secret-pass"), StoreLoginOptions{UseLocalDeviceCode: true})
		if err != nil || ch == nil {
			t.Fatalf("expected fallback to manual challenge on ErrVerificationCode, got ch=%+v err=%v", ch, err)
		}
		svc.challengeMu.Lock()
		stored := svc.storeChallenges[acc.ID]
		svc.challengeMu.Unlock()
		if stored == nil || stored.invalidCodes != 1 {
			t.Fatalf("expected stored challenge with invalidCodes=1, got %+v", stored)
		}
	})

	t.Run("local_code_provider_failure_falls_back_to_manual_dialog", func(t *testing.T) {
		svc, _, acc, _ := setupW2AStoreService(t, func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "sidecar unavailable", http.StatusServiceUnavailable)
		})

		origStoreFn := newStoreClientFn
		newStoreClientFn = func(*Service, context.Context, domain.Account) (*applenative.StoreClient, error) {
			return makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
					Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
					Request:    r,
				}, nil
			})), nil
		}
		t.Cleanup(func() { newStoreClientFn = origStoreFn })

		_, ch, err := svc.StartStoreSessionWithOptions(context.Background(), acc.ID, 1, []byte("secret-pass"), StoreLoginOptions{UseLocalDeviceCode: true})
		if err != nil || ch == nil {
			t.Fatalf("expected fallback to manual challenge on local code failure, got ch=%+v err=%v", ch, err)
		}
		svc.challengeMu.Lock()
		stored := svc.storeChallenges[acc.ID]
		svc.challengeMu.Unlock()
		if stored == nil || stored.invalidCodes != 0 || stored.verification == nil || stored.verification.client != nil {
			t.Fatalf("expected challenge kept with invalidCodes=0 and deferred GSA init, got %+v", stored)
		}
	})
}

func TestStoreRequestCode_LazyInitGSAForSMSAndExternalDeviceAfterLocalFallback(t *testing.T) {
	ctx := context.Background()
	twoFactorPlist, _ := plist.Marshal(map[string]any{
		"failureType":     "",
		"customerMessage": "MZFinance.BadLogin.Configurator_message",
		"m-allowed":       false,
	}, plist.XMLFormat)
	okPlist, _ := plist.Marshal(map[string]any{
		"dsPersonId":    "100001",
		"passwordToken": "tok-sms-verified",
	}, plist.XMLFormat)

	newFallbackChallenge := func(t *testing.T, svc *Service, acc domain.Account, now time.Time) *storeChallenge {
		t.Helper()
		client := makeW2AStoreClient(w2aRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			if doc["password"] == "secret-pass654321" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Apple-Originating-System": {"MZFinance"},
						"X-Set-Apple-Store-Front":  {"143441-1,29"},
						"Pod":                      {"25"},
					},
					Body:    io.NopCloser(bytes.NewReader(okPlist)),
					Request: r,
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
				Body:       io.NopCloser(bytes.NewReader(twoFactorPlist)),
				Request:    r,
			}, nil
		}))
		lifeCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ch := &storeChallenge{
			challengeLifecycle: challengeLifecycle{lifetime: lifeCtx, cancel: cancel},
			id:                 "lazy-gsa-ch",
			account:            acc,
			adminID:            1,
			guid:               "001122334455",
			client:             client,
			expires:            now.Add(5 * time.Minute),
			// Simulates prepareStoreVerification skipping initial GSA because local virtual device was ready.
			verification: &storeVerification{
				method:            applenative.MethodTrustedDevice,
				localCodeEligible: true,
			},
		}
		var err error
		ch.passwordBox, err = svc.cipher.EncryptNativeChallengePassword(ch.binding(), []byte("secret-pass"))
		if err != nil {
			t.Fatalf("EncryptNativeChallengePassword: %v", err)
		}
		if err := svc.keepStoreChallenge(ch); err != nil {
			t.Fatalf("keepStoreChallenge: %v", err)
		}
		return ch
	}

	t.Run("single_phone_lazy_sms_switch_and_verify_closure", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		newFallbackChallenge(t, svc, acc, now)

		fakeGSA := &w2aFakeStoreGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:             []applenative.TrustedPhone{{ID: 1, Number: "+1 (***) ***-0101"}},
				DefaultID:          1,
				TrustedDeviceCount: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 0)
		if err != nil {
			t.Fatalf("RequestStoreCode(sms, 0) failed: %v", err)
		}
		if updated.Method != applenative.MethodSMS || updated.SelectedPhoneID == nil || *updated.SelectedPhoneID != 1 || len(updated.TrustedPhones) != 1 {
			t.Fatalf("unexpected updated challenge: %+v", updated)
		}
		if fakeGSA.loginCalls != 1 || len(fakeGSA.loginPass) != 1 || fakeGSA.loginPass[0] != "secret-pass" {
			t.Fatalf("expected 1 lazy GSA login with decrypted password, got calls=%d", fakeGSA.loginCalls)
		}
		if len(fakeGSA.sendCalls) != 1 || fakeGSA.sendCalls[0] != applenative.MethodSMS || fakeGSA.sendPhoneIDs[0] != 1 {
			t.Fatalf("expected SendCode(sms, 1), got calls=%v ids=%v", fakeGSA.sendCalls, fakeGSA.sendPhoneIDs)
		}

		// Verify with SMS code completes the full Store authentication flow.
		smsMethod := applenative.MethodSMS
		phoneID := 1
		sess, err := svc.VerifyStoreSessionWithMethod(ctx, acc.ID, 1, "lazy-gsa-ch", []byte("654321"), &smsMethod, &phoneID)
		if err != nil {
			t.Fatalf("VerifyStoreSessionWithMethod(sms) failed: %v", err)
		}
		if sess.Status != "authenticated" || sess.Method != applenative.MethodSMS {
			t.Fatalf("unexpected verified session: %+v", sess)
		}
		if len(fakeGSA.verifyCalls) != 1 || fakeGSA.verifyCalls[0] != "sms:654321" {
			t.Fatalf("expected GSA VerifyCode(sms:654321), got %v", fakeGSA.verifyCalls)
		}
	})

	t.Run("multiple_phones_returns_phone_list_then_reuses_gsa_for_send", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		newFallbackChallenge(t, svc, acc, now)

		fakeGSA := &w2aFakeStoreGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones: []applenative.TrustedPhone{
					{ID: 1, Number: "+1 (***) ***-0101"},
					{ID: 2, Number: "+1 (***) ***-0202"},
				},
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		discovered, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 0)
		if err != nil {
			t.Fatalf("first RequestStoreCode(sms, 0) failed: %v", err)
		}
		if len(discovered.TrustedPhones) != 2 || len(fakeGSA.sendCalls) != 0 {
			t.Fatalf("expected 2 discovered phones without sending yet: phones=%+v sends=%v", discovered.TrustedPhones, fakeGSA.sendCalls)
		}

		sent, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 2)
		if err != nil {
			t.Fatalf("second RequestStoreCode(sms, 2) failed: %v", err)
		}
		if sent.Method != applenative.MethodSMS || sent.SelectedPhoneID == nil || *sent.SelectedPhoneID != 2 {
			t.Fatalf("unexpected sent challenge: %+v", sent)
		}
		if fakeGSA.loginCalls != 1 || len(fakeGSA.sendCalls) != 1 || fakeGSA.sendPhoneIDs[0] != 2 {
			t.Fatalf("expected reused GSA login(1) + SendCode(phone=2), got login=%d sends=%v ids=%v", fakeGSA.loginCalls, fakeGSA.sendCalls, fakeGSA.sendPhoneIDs)
		}
	})

	t.Run("autosent_sms_does_not_double_send", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		newFallbackChallenge(t, svc, acc, now)

		fakeGSA := &w2aFakeStoreGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:    []applenative.TrustedPhone{{ID: 3, Number: "+1 (***) ***-0303"}},
				DefaultID: 3,
				AutoSent:  true,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 0)
		if err != nil {
			t.Fatalf("RequestStoreCode(sms, 0) with AutoSent failed: %v", err)
		}
		if updated.Method != applenative.MethodSMS || updated.SelectedPhoneID == nil || *updated.SelectedPhoneID != 3 {
			t.Fatalf("unexpected AutoSent challenge: %+v", updated)
		}
		if len(fakeGSA.sendCalls) != 0 {
			t.Fatalf("AutoSent must not double-send SMS, got %v", fakeGSA.sendCalls)
		}
	})

	t.Run("external_trusted_device_code_request_actually_sends_push", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		newFallbackChallenge(t, svc, acc, now)

		fakeGSA := &w2aFakeStoreGSA{
			discoverResp: applenative.PhoneDiscovery{
				TrustedDeviceCount: 2,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodTrustedDevice, 0)
		if err != nil {
			t.Fatalf("RequestStoreCode(trusted_device, 0) failed: %v", err)
		}
		if updated.Method != applenative.MethodTrustedDevice {
			t.Fatalf("unexpected method: %+v", updated)
		}
		if len(fakeGSA.sendCalls) != 1 || fakeGSA.sendCalls[0] != applenative.MethodTrustedDevice {
			t.Fatalf("expected external device SendCode call, got %v", fakeGSA.sendCalls)
		}
	})

	t.Run("native_auth_mutex_blocks_concurrent_lazy_gsa_and_preserves_challenge", func(t *testing.T) {
		svc, _, acc, now := setupW2AStoreService(t, nil)
		newFallbackChallenge(t, svc, acc, now)

		fakeGSA := &w2aFakeStoreGSA{
			discoverResp: applenative.PhoneDiscovery{
				Phones:    []applenative.TrustedPhone{{ID: 1, Number: "+1 (***) ***-0101"}},
				DefaultID: 1,
			},
		}
		origGSAFn := newStoreGSAFn
		newStoreGSAFn = func(*Service, context.Context, *storeChallenge, *storeVerification) (storeGSA, error) {
			return fakeGSA, nil
		}
		t.Cleanup(func() { newStoreGSAFn = origGSAFn })

		release, err := svc.nativeAuthOperations.admit(acc.ID, 0)
		if err != nil {
			t.Fatalf("admit lock failed: %v", err)
		}
		if _, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 0); !errors.Is(err, ErrNativeAuthBusy) {
			release()
			t.Fatalf("expected ErrNativeAuthBusy while native auth lock held, got %v", err)
		}
		if fakeGSA.loginCalls != 0 {
			release()
			t.Fatalf("must not invoke GSA Login while nativeAuthOperations lock is held")
		}
		release()

		// Once lock is released, the preserved challenge succeeds switching to SMS.
		updated, err := svc.RequestStoreCode(ctx, acc.ID, 1, "lazy-gsa-ch", applenative.MethodSMS, 0)
		if err != nil || updated.Method != applenative.MethodSMS {
			t.Fatalf("expected SMS switch to succeed after lock release, got %+v err=%v", updated, err)
		}
	})
}
