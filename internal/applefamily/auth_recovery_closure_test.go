package applefamily

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
)

type staticRoundTripper struct {
	status int
	body   string
	header http.Header
}

func (rt staticRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: rt.status,
		Header:     rt.header.Clone(),
		Body:       io.NopCloser(strings.NewReader(rt.body)),
		Request:    req,
	}, nil
}

func TestEgressObservedTransport421And403Classification(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantCat int
		wantErr error
	}{
		{"plain 421 misdirected", 421, `{"error":"misdirected"}`, 0, nil},
		{"empty 421", 421, ``, 0, nil},
		{"plain 403 forbidden", 403, `{"error":"access_denied"}`, 0, nil},
		{"403 explicit -22421", 403, `{"ec":-22421,"em":"blocked"}`, 3, applenative.ErrRiskBlocked},
		{"421 explicit -22410", 421, `{"ec":-22410,"em":"cannot complete"}`, 3, applenative.ErrRiskBlocked},
		{"403 account locked", 403, `Account is locked for security`, 3, applenative.ErrAccountLocked},
		{"403 signin restricted", 403, `APPLE_SIGNIN_RESTRICTED`, 3, applenative.ErrSignInRestricted},
		{"429 rate limit", 429, `too many requests`, 2, apple.ErrRateLimited},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := withEgressObservation(context.Background())
			tr := egressObservedTransport{base: staticRoundTripper{status: tc.status, body: tc.body}}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com/test", nil)
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			defer resp.Body.Close()
			gotBody, _ := io.ReadAll(resp.Body)
			if string(gotBody) != tc.body {
				t.Fatalf("response body corrupted: got %q want %q", string(gotBody), tc.body)
			}
			obs := ctx.Value(egressObservationKey{}).(*egressObservation)
			if tc.wantErr == nil {
				if obs.err != nil {
					t.Fatalf("expected nil observation error, got %v (cat=%d)", obs.err, egressErrorCategory(obs.err))
				}
				return
			}
			if !errors.Is(obs.err, tc.wantErr) || egressErrorCategory(obs.err) != tc.wantCat {
				t.Fatalf("got err=%v cat=%d, want err=%v cat=%d", obs.err, egressErrorCategory(obs.err), tc.wantErr, tc.wantCat)
			}
		})
	}
}

func TestIsExplicitAuthOrSessionError(t *testing.T) {
	wrapped := fmt.Errorf("wrapped: %w", applenative.ErrNativeSessionExpired)
	if !isExplicitAuthOrSessionError(wrapped) {
		t.Fatal("expected wrapped ErrNativeSessionExpired to be protected from obsErr overwrite")
	}
	if isExplicitAuthOrSessionError(applenative.ErrUpstreamService) {
		t.Fatal("ErrUpstreamService should remain eligible for obsErr enrichment")
	}
}

func TestNativeCredentialFingerprintIgnoresServiceDataURLs(t *testing.T) {
	base := domain.NativeSessionSecrets{
		AppleID:             "User@Example.com",
		ADSID:               "adsid-1",
		DSID:                "10001",
		MMEAuthToken:        "mme-1",
		CloudKitToken:       "ck-1",
		DeviceIdentityToken: "dev-1",
		GSTokens: map[string]string{
			applenative.TokenFamily:      "fam-1",
			applenative.TokenICloud:      "ic-1",
			applenative.TokenAppleIDAuth: "aid-1",
		},
		GSAAppSession: &domain.NativeGSAAppSession{
			IdentityToken: "idms-1",
			SessionKey:    make([]byte, 32),
			Ticket:        []byte("ticket-1"),
		},
		ServiceDataURLs: map[string]string{"urlA": "https://a.example"},
		UpdatedAt:       time.Unix(100, 0),
	}
	urlOnlyChanged := base
	urlOnlyChanged.ServiceDataURLs = map[string]string{"urlA": "https://b.example"}
	urlOnlyChanged.UpdatedAt = time.Unix(200, 0)

	fp1 := nativeCredentialFingerprint(base)
	fp2 := nativeCredentialFingerprint(urlOnlyChanged)
	if fp1 != fp2 {
		t.Fatalf("ServiceDataURLs/UpdatedAt change must not alter fingerprint: %s vs %s", fp1, fp2)
	}

	tokenChanged := base
	tokenChanged.GSTokens = map[string]string{
		applenative.TokenFamily:      "fam-2",
		applenative.TokenICloud:      "ic-1",
		applenative.TokenAppleIDAuth: "aid-1",
	}
	if fp3 := nativeCredentialFingerprint(tokenChanged); fp3 == fp1 {
		t.Fatal("token rotation must change credential fingerprint")
	}

	attempt := nativeRecoveryAttempt{ciphertext: "old-cipher", fingerprint: fp1}
	if !attempt.matches("new-cipher-with-same-tokens", fp2) {
		t.Fatal("attempt.matches must deduplicate by fingerprint when ciphertext differs only by URLs")
	}
	if attempt.matches("old-cipher", nativeCredentialFingerprint(tokenChanged)) {
		t.Fatal("attempt.matches must not treat rotated tokens as identical")
	}
}

func TestNativeRecoveryBackoffAndStopLoss(t *testing.T) {
	if d, bind := nativeRecoveryBackoff(applenative.ErrRiskBlocked); d != 12*time.Hour || !bind {
		t.Fatalf("ErrRiskBlocked backoff = %v, bind=%v", d, bind)
	}
	if d, _ := nativeRecoveryBackoff(applenative.ErrRateLimited); d < 30*time.Minute {
		t.Fatalf("ErrRateLimited backoff = %v, want >= 30m", d)
	}
	if d, _ := nativeRecoveryBackoff(&applenative.RetryError{Kind: applenative.ErrRateLimited, After: 45 * time.Minute}); d != 45*time.Minute {
		t.Fatalf("ErrRateLimited Retry-After backoff = %v, want 45m", d)
	}
	for _, err := range []error{
		applenative.ErrInvalidCredentials,
		applenative.ErrAccountLocked,
		applenative.ErrSignInRestricted,
		applenative.ErrRiskBlocked,
		applenative.ErrRateLimited,
		applenative.ErrVerificationCode,
		ErrLocalCodeUnavailable,
	} {
		if !isNativeRecoveryStopLossError(err) {
			t.Fatalf("expected stop-loss for %v", err)
		}
	}
	if isNativeRecoveryStopLossError(applenative.ErrNativeSessionExpired) {
		t.Fatal("pure ErrNativeSessionExpired must remain recoverable")
	}
}

func TestStoreFailureRiskAndRateLimitBackoff(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if got := storeFailureCode(applenative.ErrRiskBlocked); got != storeRiskBlocked {
		t.Fatalf("storeFailureCode(ErrRiskBlocked) = %q, want %q", got, storeRiskBlocked)
	}
	if got := storeFailureCode(applenative.ErrRateLimited); got != storeRateLimited {
		t.Fatalf("storeFailureCode(ErrRateLimited) = %q, want %q", got, storeRateLimited)
	}
	var riskAttempt storeAutoAttempt
	riskAttempt.recordFailure(now, applenative.ErrRiskBlocked, true)
	if got := riskAttempt.failedUntil.Sub(now); got != 12*time.Hour {
		t.Fatalf("risk backoff = %v, want 12h", got)
	}
	var rateAttempt storeAutoAttempt
	rateAttempt.recordFailure(now, applenative.ErrRateLimited, false)
	if got := rateAttempt.failedUntil.Sub(now); got < 30*time.Minute {
		t.Fatalf("rate limit backoff = %v, want >= 30m", got)
	}
	if !isPlusRateLimitedError(&apple.Error{StatusCode: 429}) || !isPlusRateLimitedError(&applenative.StorageUpstreamError{HTTPStatus: 429}) {
		t.Fatal("expected isPlusRateLimitedError to detect HTTP 429 errors")
	}
}

func TestInspectTermsAcceptedWithPoll(t *testing.T) {
	calls := 0
	status, err := inspectTermsAcceptedWithPoll(context.Background(), func(context.Context) (applenative.NativeICloudSetupStatus, error) {
		calls++
		if calls < 3 {
			return applenative.NativeICloudSetupStatus{AccountActivated: false, TermsUpdateNeeded: true}, nil
		}
		return applenative.NativeICloudSetupStatus{AccountActivated: true, TermsUpdateNeeded: false}, nil
	}, 3, time.Millisecond)
	if err != nil || !status.AccountActivated || status.TermsUpdateNeeded || calls != 3 {
		t.Fatalf("unexpected poll result: status=%+v err=%v calls=%d", status, err, calls)
	}

	calls = 0
	_, err = inspectTermsAcceptedWithPoll(context.Background(), func(context.Context) (applenative.NativeICloudSetupStatus, error) {
		calls++
		return applenative.NativeICloudSetupStatus{}, applenative.ErrNativeSessionExpired
	}, 3, time.Millisecond)
	if !errors.Is(err, applenative.ErrNativeSessionExpired) || calls != 1 {
		t.Fatalf("expected immediate stop on ErrNativeSessionExpired, got err=%v calls=%d", err, calls)
	}

	calls = 0
	_, err = inspectTermsAcceptedWithPoll(context.Background(), func(context.Context) (applenative.NativeICloudSetupStatus, error) {
		calls++
		return applenative.NativeICloudSetupStatus{}, applenative.ErrRateLimited
	}, 3, time.Millisecond)
	if !errors.Is(err, applenative.ErrRateLimited) || calls != 1 {
		t.Fatalf("expected immediate stop on ErrRateLimited, got err=%v calls=%d", err, calls)
	}
}

func TestHMEWrappedSessionExpiredRetryEligibility(t *testing.T) {
	// Pure maildomainws 401/421/450 rejections (ErrHMEAuthentication without
	// ErrNativeSessionExpired) must NEVER trigger full native session recovery.
	for _, status := range []int{http.StatusUnauthorized, http.StatusMisdirectedRequest, 450} {
		endpointErr := &apple.Error{Kind: apple.ErrHMEAuthentication, StatusCode: status}
		if errors.Is(endpointErr, applenative.ErrNativeSessionExpired) {
			t.Fatalf("pure maildomainws HTTP %d must not match ErrNativeSessionExpired: %v", status, endpointErr)
		}
		if isReplayableNativeHMESessionExpired(endpointErr) {
			t.Fatalf("pure maildomainws HTTP %d must not be replayable via native session recovery: %v", status, endpointErr)
		}
	}
	// True native session expiry (non-stop-loss) remains eligible for 1 recovery retry.
	if !isReplayableNativeHMESessionExpired(applenative.ErrNativeSessionExpired) {
		t.Fatal("pure ErrNativeSessionExpired must remain eligible for 1 recovery retry")
	}
	stopWrapped := fmt.Errorf("wrap %w: %w", applenative.ErrNativeSessionExpired, applenative.ErrRiskBlocked)
	if !isNativeRecoveryStopLossError(stopWrapped) {
		t.Fatalf("wrapped ErrRiskBlocked must trigger stop-loss: %v", stopWrapped)
	}
	if isReplayableNativeHMESessionExpired(stopWrapped) {
		t.Fatalf("stop-loss wrapped ErrNativeSessionExpired must not be replayable: %v", stopWrapped)
	}
}

func TestTrackC_MaildomainwsAuthIsolationAndTTL(t *testing.T) {
	if entitledNativeHMEUnavailableTTL != 6*time.Hour {
		t.Fatalf("entitledNativeHMEUnavailableTTL = %v, want 6h", entitledNativeHMEUnavailableTTL)
	}

	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	extraURLs := map[string]string{
		"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com",
	}
	pkgBSeedAccount(t, repo, cipher, 66, "hme66@icloud.com", "100066", "mme-66", "fam-66", extraURLs)

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	// 1) maildomainws 401/421/450 on List/Generate/Reserve must NEVER trigger native
	//    session recovery or replay; they must return apple.ErrHMEAuthentication with
	//    the preserved HTTP status and without wrapping ErrNativeSessionExpired.
	for _, status := range []int{http.StatusUnauthorized, http.StatusMisdirectedRequest, 450} {
		t.Run(fmt.Sprintf("maildomainws_%d_no_native_recovery", status), func(t *testing.T) {
			var hits atomic.Int32
			pkgBAttachRT(t, svc, repo.accounts[66], func(req *http.Request) (*http.Response, error) {
				hits.Add(1)
				// Even if a fresh token were available in storage, maildomainws rejection must not replay.
				pkgBRefreshSessionTokens(t, repo, cipher, 66, "hme66@icloud.com", "100066", fmt.Sprintf("mme-66-%d-%d", status, hits.Load()), "fam-66", extraURLs)
				return pkgBHTTPResp(req, status, fmt.Sprintf(`{"success":false,"error":{"errorCode":"%d"}}`, status)), nil
			})

			checkErr := func(op string, err error) {
				t.Helper()
				if err == nil {
					t.Fatalf("%s: expected error for HTTP %d", op, status)
				}
				if errors.Is(err, applenative.ErrNativeSessionExpired) {
					t.Fatalf("%s: HTTP %d from maildomainws must not wrap ErrNativeSessionExpired: %v", op, status, err)
				}
				var appleErr *apple.Error
				if !errors.As(err, &appleErr) || appleErr.Kind != apple.ErrHMEAuthentication || appleErr.StatusCode != status {
					t.Fatalf("%s: want *apple.Error{Kind: ErrHMEAuthentication, StatusCode: %d}, got %#v", op, status, err)
				}
			}

			hits.Store(0)
			_, listErr := svc.NativeHMEList(context.Background(), 66)
			checkErr("NativeHMEList", listErr)
			if hits.Load() != 1 {
				t.Fatalf("NativeHMEList HTTP %d must not replay/recover native session: hits=%d", status, hits.Load())
			}

			hits.Store(0)
			_, genErr := svc.NativeHMEGenerate(context.Background(), 66)
			checkErr("NativeHMEGenerate", genErr)
			if hits.Load() != 1 {
				t.Fatalf("NativeHMEGenerate HTTP %d must not replay/recover native session: hits=%d", status, hits.Load())
			}

			hits.Store(0)
			_, resErr := svc.NativeHMEReserve(context.Background(), 66, "candidate@icloud.com", "lbl", "note")
			checkErr("NativeHMEReserve", resErr)
			if hits.Load() != 1 {
				t.Fatalf("NativeHMEReserve HTTP %d must not replay/recover native session: hits=%d", status, hits.Load())
			}
		})
	}

	// 2) True native setup/get_account_settings HTTP 401 (when premiumMailSettingsURL is not cached)
	//    still triggers 1 native session recovery and replays successfully.
	pkgBSeedAccount(t, repo, cipher, 67, "hme67@icloud.com", "100067", "old-mme-67", "old-fam-67", nil)
	var setupHits, generateHits atomic.Int32
	pkgBAttachRT(t, svc, repo.accounts[67], func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "get_account_settings") {
			n := setupHits.Add(1)
			if n == 1 {
				pkgBRefreshSessionTokens(t, repo, cipher, 67, "hme67@icloud.com", "100067", "new-mme-67", "new-fam-67", extraURLs)
				return pkgBHTTPResp(req, http.StatusUnauthorized, `{}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"com.apple.mobileme":{"status":0,"service-data":{"com.apple.Dataclass.PremiumMailSettings":{"url":"https://p10-maildomainws.icloud.com"}}}}`), nil
		}
		generateHits.Add(1)
		return pkgBHTTPResp(req, http.StatusOK, `{"success":true,"result":{"hme":"recovered.alias@icloud.com"}}`), nil
	})
	alias, err := svc.NativeHMEGenerate(context.Background(), 67)
	if err != nil || alias.HME != "recovered.alias@icloud.com" {
		t.Fatalf("true setup/get_account_settings 401 should still recover and replay: alias=%+v err=%v", alias, err)
	}
	if setupHits.Load() != 1 || generateHits.Load() != 1 {
		t.Fatalf("expected 1 setup 401 + 1 recovered generate hit, got setup=%d generate=%d", setupHits.Load(), generateHits.Load())
	}
}

type fallbackSelfHealResetRepo struct {
	Repository
	resetCalls int
	lastReason string
}

func (r *fallbackSelfHealResetRepo) ResetAccountSelfHeal(_ context.Context, _ int64, reason string, _ time.Time) error {
	r.resetCalls++
	r.lastReason = reason
	return nil
}

type nativeAuthSelfHealResetRepo struct {
	Repository
	nativeAuthCalls int
	fallbackCalls   int
}

func (r *nativeAuthSelfHealResetRepo) ResetAccountSelfHealOnNativeAuth(_ context.Context, _ int64, _ time.Time) error {
	r.nativeAuthCalls++
	return nil
}

func (r *nativeAuthSelfHealResetRepo) ResetAccountSelfHeal(_ context.Context, _ int64, _ string, _ time.Time) error {
	r.fallbackCalls++
	return nil
}

func TestResetSelfHealAfterNativeRecoveryFallbackScopedToNativeMode(t *testing.T) {
	now := time.Date(2026, 12, 22, 19, 0, 0, 0, time.UTC)

	// 1. Fallback repo without ResetAccountSelfHealOnNativeAuth must ignore non-native modes.
	fallbackRepo := &fallbackSelfHealResetRepo{}
	svcFallback := &Service{repo: fallbackRepo, now: func() time.Time { return now }}
	svcFallback.resetSelfHealAfterNativeRecovery(context.Background(), 101, domain.ReceiveModeIMAP)
	svcFallback.resetSelfHealAfterNativeRecovery(context.Background(), 101, domain.ReceiveModeWebmail)
	svcFallback.resetSelfHealAfterNativeRecovery(context.Background(), 101, domain.ReceiveModeNone)
	if fallbackRepo.resetCalls != 0 {
		t.Fatalf("fallback must not reset self-heal for non-native receive modes, got %d calls", fallbackRepo.resetCalls)
	}

	svcFallback.resetSelfHealAfterNativeRecovery(context.Background(), 101, domain.ReceiveModeNative)
	if fallbackRepo.resetCalls != 1 || fallbackRepo.lastReason != "native_session_recovered" {
		t.Fatalf("fallback must reset self-heal for apple_native, got calls=%d reason=%q", fallbackRepo.resetCalls, fallbackRepo.lastReason)
	}

	// 2. Repo implementing ResetAccountSelfHealOnNativeAuth uses store-level receive_mode check directly.
	nativeRepo := &nativeAuthSelfHealResetRepo{}
	svcNative := &Service{repo: nativeRepo, now: func() time.Time { return now }}
	svcNative.resetSelfHealAfterNativeRecovery(context.Background(), 102, domain.ReceiveModeIMAP)
	if nativeRepo.nativeAuthCalls != 1 || nativeRepo.fallbackCalls != 0 {
		t.Fatalf("expected ResetAccountSelfHealOnNativeAuth=1 fallback=0, got %d/%d", nativeRepo.nativeAuthCalls, nativeRepo.fallbackCalls)
	}
}
