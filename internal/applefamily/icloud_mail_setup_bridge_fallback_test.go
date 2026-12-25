package applefamily

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type mailSetupBridgeStub struct {
	*fakeForwardingBackend

	mu                    sync.Mutex
	inspectRes            hmesync.ICloudMailBridgeResult
	inspectOK             bool
	inspectErr            error
	inspectCalls          int
	inspectRefreshCalls   int
	acceptRes             hmesync.ICloudMailBridgeResult
	acceptErr             error
	acceptCalls           int
	availRes              apple.EmailAvailabilityResult
	availErr              error
	availCalls            int
	availEmails           []string
	activateEmail         string
	activateRegion        string
	activateConfirmedAt   time.Time
	activateErr           error
	activateCalls         int
	activateEmails        []string
	onActivateSetInspect  bool
}

var _ ICloudMailSetupBridge = (*mailSetupBridgeStub)(nil)

func (b *mailSetupBridgeStub) BridgeInspectICloudMailSetup(_ context.Context, _ int64, refresh bool) (hmesync.ICloudMailBridgeResult, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inspectCalls++
	if refresh {
		b.inspectRefreshCalls++
	}
	return b.inspectRes, b.inspectOK, b.inspectErr
}

func (b *mailSetupBridgeStub) BridgeAcceptICloudTermsAndSuggestions(_ context.Context, _, _ int64, _ string, _, _ bool, _, _ string) (hmesync.ICloudMailBridgeResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.acceptCalls++
	return b.acceptRes, b.acceptErr
}

func (b *mailSetupBridgeStub) BridgeVerifyICloudActivation(_ context.Context, _, _ int64, _, _, _, _ string, _ int64, _ string) (hmesync.ICloudMailBridgeResult, error) {
	return hmesync.ICloudMailBridgeResult{}, nil
}

func (b *mailSetupBridgeStub) BridgeCheckICloudEmailAvailability(_ context.Context, _ int64, email string) (apple.EmailAvailabilityResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.availCalls++
	b.availEmails = append(b.availEmails, email)
	return b.availRes, b.availErr
}

func (b *mailSetupBridgeStub) BridgeActivateICloudEmail(_ context.Context, _ int64, email, _ string) (string, string, time.Time, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.activateCalls++
	b.activateEmails = append(b.activateEmails, email)
	if b.activateErr != nil {
		return "", "", time.Time{}, b.activateErr
	}
	claimed := b.activateEmail
	if claimed == "" {
		claimed = email
	}
	ts := b.activateConfirmedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	if b.onActivateSetInspect {
		b.inspectOK = true
		b.inspectRes.TermsAccepted = true
		b.inspectRes.TermsUpdateNeeded = false
		b.inspectRes.HasICloudMail = true
		b.inspectRes.ICloudEmail = claimed
		b.inspectRes.MailUpdatedAt = ts
		b.inspectRes.TermsUpdatedAt = ts
		b.inspectRes.UpdatedAt = ts
	}
	return claimed, b.activateRegion, ts, nil
}

type trackingMailSetupRepo struct {
	*fakeSetupStateRepo
	finishStates []string
}

func (r *trackingMailSetupRepo) BeginMailSetup(_ context.Context, account domain.Account, candidate, opID string, _ ...bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.progress[account.ID] = store.MailSetupProgress{
		State:          "pending",
		CandidateEmail: candidate,
		OperationID:    opID,
		UpdatedAt:      time.Now().UTC(),
	}
	return true, nil
}

func (r *trackingMailSetupRepo) FinishMailSetup(_ context.Context, account domain.Account, opID, next string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.progress[account.ID]
	if cur.OperationID != opID {
		return false, nil
	}
	cur.State = next
	cur.UpdatedAt = time.Now().UTC()
	r.progress[account.ID] = cur
	r.finishStates = append(r.finishStates, next)
	return true, nil
}

func newMailSetupBridgeTestFixture(
	t *testing.T,
	accountID int64,
	serviceDataURLs map[string]string,
	mockRT http.RoundTripper,
	bridge *mailSetupBridgeStub,
	now time.Time,
) (*Service, *trackingMailSetupRepo, domain.Account) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 19)
	}
	cipher, err := secure.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	baseRepo := &fakeSetupStateRepo{
		fakeDeviceRepo:  newFakeDeviceRepo(),
		sessions:        make(map[int64]domain.NativeSession),
		progress:        make(map[int64]store.MailSetupProgress),
		familySnapshots: make(map[int64]domain.FamilySnapshot),
	}
	repo := &trackingMailSetupRepo{fakeSetupStateRepo: baseRepo}
	account := domain.Account{
		ID:           accountID,
		Email:        "member81@example.com",
		AppleLoginID: "member81@example.com",
		MailboxType:  domain.MailboxTypeICloud,
		ReceiveMode:  domain.ReceiveModeNone,
		Enabled:      true,
	}
	repo.accounts[accountID] = account

	deviceSecrets := domain.NativeDeviceSecrets{
		IdentifierB64:   base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
		IdentityVersion: 3,
		SerialNumber:    "C02MAIL81TEST",
	}
	devBox, err := cipher.EncryptNativeDevice(accountID, deviceSecrets, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	repo.devices[accountID] = domain.NativeDevice{AccountID: accountID, DeviceCiphertext: devBox}

	urls := make(map[string]string, len(serviceDataURLs))
	for k, v := range serviceDataURLs {
		urls[k] = v
	}
	sessionSecrets := domain.NativeSessionSecrets{
		AppleID:         account.AppleLoginID,
		DSID:            "123456789",
		ADSID:           "000123-alt",
		MMEAuthToken:    "mme-tok",
		GSTokens:        map[string]string{applenative.TokenFamily: "family-tok"},
		ServiceDataURLs: urls,
	}
	sessBox, err := cipher.EncryptNativeSession(accountID, sessionSecrets, account.AppleLoginID)
	if err != nil {
		t.Fatal(err)
	}
	repo.sessions[accountID] = domain.NativeSession{
		AccountID:         accountID,
		AccountEmail:      account.Email,
		AppleID:           account.AppleLoginID,
		Status:            "authenticated",
		SessionCiphertext: sessBox,
		UpdatedAt:         now,
	}

	svc := &Service{
		repo:       repo,
		cipher:     cipher,
		cfg:        config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.test"}},
		headers:    fakeHeaderProvider{},
		forwarding: bridge,
		now:        func() time.Time { return now },
	}
	tr, err := svc.familyTransport(account)
	if err != nil {
		t.Fatalf("familyTransport failed: %v", err)
	}
	svc.familyTransportMu.Lock()
	svc.familyAppleRTs[tr] = mockRT
	svc.familyTransportMu.Unlock()
	return svc, repo, account
}

func TestActivateICloudMailSetupFallsBackToWebInspectSuggestionsOnEmptySetupWeb(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	bridge := &mailSetupBridgeStub{
		fakeForwardingBackend: &fakeForwardingBackend{},
		inspectOK:             true,
		inspectRes: hmesync.ICloudMailBridgeResult{
			Status:            "needs_email_creation",
			Region:            "global",
			TermsAccepted:     true,
			TermsUpdateNeeded: false,
			HasICloudMail:     false,
			Suggestions: []apple.EmailSuggestion{
				{PatternID: "p1", Email: "alpha.one@icloud.com"},
				{PatternID: "p2", Email: "alpha.two@icloud.com"},
				{PatternID: "p3", Email: "alpha.three@icloud.com"},
			},
			UpdatedAt:      now.Add(time.Second),
			TermsUpdatedAt: now.Add(time.Second),
			MailUpdatedAt:  now.Add(time.Second),
		},
	}

	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/setup/get_account_settings":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"status":0,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"member81@example.com"}}`)),
				Request:    r,
			}, nil
		case "/setup/web/activate_email/_":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"passwordErrorCode":0,"success":false,"suggestions":[],"usernameErrorCode":-1}`)),
				Request:    r,
			}, nil
		default:
			t.Fatalf("unexpected native path: %s", r.URL.Path)
			return nil, nil
		}
	})

	svc, _, _ := newMailSetupBridgeTestFixture(t, 81, map[string]string{"mailAvailable": "false"}, mockRT, bridge, now)
	state, err := svc.ActivateICloudMailSetup(context.Background(), 81, 1, ICloudMailActivateInput{
		UseSavedCredentials: true,
		Locale:              "zh_CN",
	})
	if err != nil {
		t.Fatalf("ActivateICloudMailSetup failed: %v", err)
	}
	if len(state.Suggestions) != 3 || state.Suggestions[0].Email != "alpha.one@icloud.com" {
		t.Fatalf("expected 3 official bridge suggestions, got %+v", state.Suggestions)
	}
	if state.Transport != "native_setup_bridge" {
		t.Fatalf("expected transport native_setup_bridge, got %q", state.Transport)
	}
	bridge.mu.Lock()
	inspectRefresh := bridge.inspectRefreshCalls
	acceptCalls := bridge.acceptCalls
	bridge.mu.Unlock()
	if inspectRefresh != 1 {
		t.Fatalf("expected 1 BridgeInspectICloudMailSetup(refresh=true) call, got %d", inspectRefresh)
	}
	if acceptCalls != 0 {
		t.Fatalf("must not repeat sign-in/terms via BridgeAcceptICloudTermsAndSuggestions when web session already has suggestions, got %d calls", acceptCalls)
	}
}

func TestActivateICloudMailSetupFallsBackToWebTermsBridgeOrExplicitSavedPasswordError(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 5, 0, 0, time.UTC)
	makeMockRT := func(t *testing.T) http.RoundTripper {
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status":0,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"member81@example.com"}}`)),
					Request:    r,
				}, nil
			case "/setup/web/activate_email/_":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"passwordErrorCode":0,"success":false,"suggestions":[],"usernameErrorCode":-1}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected native path: %s", r.URL.Path)
				return nil, nil
			}
		})
	}

	t.Run("no_web_session_falls_through_to_accept_bridge_with_credentials", func(t *testing.T) {
		bridge := &mailSetupBridgeStub{
			fakeForwardingBackend: &fakeForwardingBackend{},
			inspectOK:             false,
			acceptRes: hmesync.ICloudMailBridgeResult{
				Status:            "needs_email_creation",
				Region:            "global",
				TermsAccepted:     true,
				TermsUpdateNeeded: false,
				Suggestions: []apple.EmailSuggestion{
					{PatternID: "p1", Email: "bridged.one@icloud.com"},
				},
				UpdatedAt:      now.Add(time.Second),
				TermsUpdatedAt: now.Add(time.Second),
				MailUpdatedAt:  now.Add(time.Second),
			},
		}
		svc, _, _ := newMailSetupBridgeTestFixture(t, 82, map[string]string{"mailAvailable": "false"}, makeMockRT(t), bridge, now)
		state, err := svc.ActivateICloudMailSetup(context.Background(), 82, 1, ICloudMailActivateInput{
			UseSavedCredentials: true,
		})
		if err != nil {
			t.Fatalf("ActivateICloudMailSetup failed: %v", err)
		}
		if len(state.Suggestions) != 1 || state.Suggestions[0].Email != "bridged.one@icloud.com" {
			t.Fatalf("expected bridged suggestions, got %+v", state.Suggestions)
		}
		if bridge.acceptCalls != 1 {
			t.Fatalf("expected 1 BridgeAcceptICloudTermsAndSuggestions call, got %d", bridge.acceptCalls)
		}
	})

	t.Run("missing_saved_credentials_returns_explicit_error_instead_of_empty_200", func(t *testing.T) {
		bridge := &mailSetupBridgeStub{
			fakeForwardingBackend: &fakeForwardingBackend{},
			inspectOK:             false,
			acceptErr:             hmesync.ErrSavedCredentialsRequired,
		}
		svc, _, _ := newMailSetupBridgeTestFixture(t, 83, map[string]string{"mailAvailable": "false"}, makeMockRT(t), bridge, now)
		_, err := svc.ActivateICloudMailSetup(context.Background(), 83, 1, ICloudMailActivateInput{
			UseSavedCredentials: true,
		})
		if !errors.Is(err, ErrSavedPasswordUnavailable) {
			t.Fatalf("expected ErrSavedPasswordUnavailable when no saved password and already activated, got %v", err)
		}
	})
}

func TestCheckICloudMailAvailabilityShortCircuitsAndNeverHitsLegacySetupWeb(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 10, 0, 0, time.UTC)

	t.Run("confirmed_without_mcc_gateway_short_circuits_to_bridge_with_zero_native_http", func(t *testing.T) {
		var nativeHTTP atomic.Int32
		mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			nativeHTTP.Add(1)
			t.Fatalf("expected short-circuit to bridge without native HTTP, got %s", r.URL.Path)
			return nil, nil
		})
		bridge := &mailSetupBridgeStub{
			fakeForwardingBackend: &fakeForwardingBackend{},
			availRes:              apple.EmailAvailabilityResult{Available: true},
		}
		svc, _, _ := newMailSetupBridgeTestFixture(t, 84, map[string]string{
			"nativeSetupConfirmedAt": now.Format(time.RFC3339Nano),
			"mailAvailable":          "false",
		}, mockRT, bridge, now)

		res, err := svc.CheckICloudMailAvailability(context.Background(), 84, "myhandle84")
		if err != nil {
			t.Fatalf("CheckICloudMailAvailability failed: %v", err)
		}
		if !res.ValidFormat || !res.Available || res.Email != "myhandle84@icloud.com" {
			t.Fatalf("unexpected availability result: %+v", res)
		}
		if nativeHTTP.Load() != 0 {
			t.Fatalf("expected 0 native HTTP requests, got %d", nativeHTTP.Load())
		}
		if bridge.availCalls != 1 {
			t.Fatalf("expected 1 bridge availability call, got %d", bridge.availCalls)
		}
	})

	t.Run("unconfirmed_native_inspect_without_mcc_gateway_bridges_without_legacy_429_endpoint", func(t *testing.T) {
		var inspectCalls, legacyCalls atomic.Int32
		mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/setup/web/check_availability") {
				legacyCalls.Add(1)
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}
			if r.URL.Path == "/setup/get_account_settings" {
				inspectCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"status":0,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"member81@example.com"}}`)),
					Request:    r,
				}, nil
			}
			t.Fatalf("unexpected native path: %s", r.URL.Path)
			return nil, nil
		})
		bridge := &mailSetupBridgeStub{
			fakeForwardingBackend: &fakeForwardingBackend{},
			availRes:              apple.EmailAvailabilityResult{Available: true},
		}
		svc, _, _ := newMailSetupBridgeTestFixture(t, 85, map[string]string{"mailAvailable": "false"}, mockRT, bridge, now)

		res, err := svc.CheckICloudMailAvailability(context.Background(), 85, "freshhandle85@icloud.com")
		if err != nil {
			t.Fatalf("CheckICloudMailAvailability failed: %v", err)
		}
		if !res.Available {
			t.Fatalf("expected available=true, got %+v", res)
		}
		if inspectCalls.Load() != 1 {
			t.Fatalf("expected 1 native Inspect call, got %d", inspectCalls.Load())
		}
		if legacyCalls.Load() != 0 {
			t.Fatalf("must never hit legacy /setup/web/check_availability, got %d calls", legacyCalls.Load())
		}
		if bridge.availCalls != 1 {
			t.Fatalf("expected 1 bridge availability call, got %d", bridge.availCalls)
		}
	})
}

func TestCreateICloudMailAddressShortCircuitsToBridgeWithoutLegacySetupWeb(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 15, 0, 0, time.UTC)
	var legacyCalls atomic.Int32
	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasPrefix(r.URL.Path, "/setup/web/activate_email") {
			legacyCalls.Add(1)
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		// Post-create best-effort mail config refresh may call /setup/get_account_settings; return activated state.
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"status":0,"termsUpdateNeeded":false,"appleAccountInfo":{"statusCode":2,"primaryEmail":"member81@example.com"}}`)),
			Request:    r,
		}, nil
	})
	bridge := &mailSetupBridgeStub{
		fakeForwardingBackend: &fakeForwardingBackend{},
		inspectOK:             true,
		inspectRes: hmesync.ICloudMailBridgeResult{
			Status:            "needs_email_creation",
			Region:            "global",
			TermsAccepted:     true,
			TermsUpdateNeeded: false,
			HasICloudMail:     false,
			UpdatedAt:         now,
			TermsUpdatedAt:    now,
			MailUpdatedAt:     now,
		},
		activateEmail:        "chosen86@icloud.com",
		activateRegion:       "global",
		activateConfirmedAt:  now.Add(2 * time.Second),
		onActivateSetInspect: true,
	}
	svc, repo, account := newMailSetupBridgeTestFixture(t, 86, map[string]string{
		"nativeSetupConfirmedAt":  now.Format(time.RFC3339Nano),
		"nativeAccountActivated":  "true",
		"nativeTermsUpdateNeeded": "false",
		"mailAvailable":           "false",
	}, mockRT, bridge, now)

	state, err := svc.CreateICloudMailAddress(context.Background(), 86, ICloudMailCreateInput{
		Email:     "chosen86@icloud.com",
		PatternID: "p1",
	})
	if err != nil {
		t.Fatalf("CreateICloudMailAddress failed: %v", err)
	}
	if state.CreatedEmail != "chosen86@icloud.com" || state.ICloudEmail != "chosen86@icloud.com" || !state.HasICloudMailbox {
		t.Fatalf("unexpected created state: %+v", state)
	}
	if state.Transport != "native_setup_bridge" {
		t.Fatalf("expected transport native_setup_bridge, got %q", state.Transport)
	}
	if legacyCalls.Load() != 0 {
		t.Fatalf("must never hit legacy /setup/web/activate_email, got %d calls", legacyCalls.Load())
	}
	if bridge.activateCalls != 1 {
		t.Fatalf("expected 1 BridgeActivateICloudEmail call, got %d", bridge.activateCalls)
	}
	prog, err := repo.GetMailSetupProgress(context.Background(), account)
	if err != nil || prog.State != "ready" {
		t.Fatalf("expected mail setup progress state=ready, got %+v err=%v", prog, err)
	}
}
