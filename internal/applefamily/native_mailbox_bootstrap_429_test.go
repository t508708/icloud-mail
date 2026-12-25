package applefamily

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type nativeMailboxTestRepo struct {
	*finishTestRepo
	mu                     sync.Mutex
	mailTransportSetCalls  int
	lastMailTransportMode  string
	riskEvents             []domain.AccountRiskState
	generations            map[int64]store.DeviceGeneration
	capabilitySessions     map[int64][]store.CapabilitySession
	authChallenges         map[string]store.AuthChallenge
	autoLoginConfigs       map[int64]domain.AccountAutoLoginConfig
}

func newNativeMailboxTestRepo(base *fakeDeviceRepo) *nativeMailboxTestRepo {
	return &nativeMailboxTestRepo{
		finishTestRepo:     &finishTestRepo{fakeDeviceRepo: base, sessions: map[int64]domain.NativeSession{}},
		generations:        map[int64]store.DeviceGeneration{},
		capabilitySessions: map[int64][]store.CapabilitySession{},
		authChallenges:     map[string]store.AuthChallenge{},
		autoLoginConfigs:   map[int64]domain.AccountAutoLoginConfig{},
	}
}

func (r *nativeMailboxTestRepo) SetAccountMailTransport(_ context.Context, accountID int64, mode string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mailTransportSetCalls++
	r.lastMailTransportMode = mode
	if acc, ok := r.accounts[accountID]; ok {
		acc.ReceiveMode = mode
		r.accounts[accountID] = acc
	}
	return nil
}

func (r *nativeMailboxTestRepo) UpsertAccountRiskState(_ context.Context, state domain.AccountRiskState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.riskEvents = append(r.riskEvents, state)
	return nil
}

func (r *nativeMailboxTestRepo) GetAccountRiskState(_ context.Context, accountID int64) (domain.AccountRiskState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.riskEvents) - 1; i >= 0; i-- {
		if r.riskEvents[i].AccountID == accountID {
			return r.riskEvents[i], nil
		}
	}
	return domain.AccountRiskState{}, store.ErrNotFound
}

func (r *nativeMailboxTestRepo) CreateAccount(_ context.Context, acc domain.Account) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc.ID == 0 {
		acc.ID = int64(len(r.accounts) + 100)
	}
	r.accounts[acc.ID] = acc
	return acc, nil
}

func (r *nativeMailboxTestRepo) DeleteAccount(_ context.Context, accountID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.accounts, accountID)
	return nil
}

func (r *nativeMailboxTestRepo) GetAccountByEmail(_ context.Context, email string) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, acc := range r.accounts {
		if strings.EqualFold(acc.Email, email) || strings.EqualFold(acc.AppleLoginID, email) {
			return acc, nil
		}
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *nativeMailboxTestRepo) GetAccountAutoLoginConfig(_ context.Context, accountID int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cfg, ok := r.autoLoginConfigs[accountID]; ok {
		return cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *nativeMailboxTestRepo) UpdateAccountAutoLoginConfig(_ context.Context, cfg domain.AccountAutoLoginConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.autoLoginConfigs[cfg.AccountID] = cfg
	return nil
}

func (r *nativeMailboxTestRepo) CreateDeviceGeneration(_ context.Context, gen store.DeviceGeneration) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen.ID == "" {
		gen.ID = fmt.Sprintf("gen-%d", gen.AccountID)
	}
	if gen.GenerationNo == 0 {
		gen.GenerationNo = 1
	}
	r.generations[gen.AccountID] = gen
	return gen, nil
}

func (r *nativeMailboxTestRepo) GetLatestDeviceGeneration(_ context.Context, accountID int64) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, ok := r.generations[accountID]
	if !ok {
		return store.DeviceGeneration{}, store.ErrNotFound
	}
	return gen, nil
}

func (r *nativeMailboxTestRepo) GetActiveDeviceGeneration(_ context.Context, accountID int64) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, ok := r.generations[accountID]
	if !ok || gen.Status != "active" {
		return store.DeviceGeneration{}, store.ErrNotFound
	}
	return gen, nil
}

func (r *nativeMailboxTestRepo) ActivateDeviceGeneration(_ context.Context, gen store.DeviceGeneration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen.Status = "active"
	r.generations[gen.AccountID] = gen
	return nil
}

func (r *nativeMailboxTestRepo) ListCapabilitySessions(_ context.Context, accountID int64) ([]store.CapabilitySession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]store.CapabilitySession(nil), r.capabilitySessions[accountID]...), nil
}

func (r *nativeMailboxTestRepo) SaveCapabilitySession(_ context.Context, row store.CapabilitySession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.capabilitySessions[row.AccountID]
	updated := false
	for i := range rows {
		if rows[i].Capability == row.Capability {
			rows[i] = row
			updated = true
			break
		}
	}
	if !updated {
		rows = append(rows, row)
	}
	r.capabilitySessions[row.AccountID] = rows
	return nil
}

func (r *nativeMailboxTestRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *nativeMailboxTestRepo) GetAppleWebSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *nativeMailboxTestRepo) GetAppleAccountSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

func TestIsDeferrableNativeMailboxBootstrapErrorMatrix(t *testing.T) {
	deferrable := []struct {
		name string
		err  error
	}{
		{"applenative_rate_limited", &applenative.RetryError{Kind: applenative.ErrRateLimited, After: 60 * time.Second}},
		{"apple_rate_limited", apple.ErrRateLimited},
		{"apple_429_error", &apple.Error{StatusCode: http.StatusTooManyRequests, Kind: apple.ErrService}},
		{"mail_unavailable", applenative.ErrICloudMailUnavailable},
		{"mail_unconfirmed", applenative.ErrICloudMailUnconfirmed},
		{"mail_failed_before_write", applenative.ErrICloudMailFailedBeforeWrite},
		{"mail_contradictory", applenative.ErrICloudMailContradictoryResponse},
		{"upstream_service", applenative.ErrUpstreamService},
		{"apple_service", apple.ErrService},
		{"bridge_required", applenative.ErrNativeSetupBridgeRequired},
	}
	for _, tc := range deferrable {
		if !isDeferrableNativeMailboxBootstrapError(tc.err) {
			t.Errorf("%s: expected deferrable=true for %v", tc.name, tc.err)
		}
	}

	nonDeferrable := []struct {
		name string
		err  error
	}{
		{"nil", nil},
		{"canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded},
		{"native_terms_pending", applenative.ErrICloudTermsStillPending},
		{"family_terms_pending", ErrICloudTermsStillPending},
		{"apple_terms_required", apple.ErrTermsRequired},
		{"apple_account_action", &apple.Error{Kind: apple.ErrService, AccountAction: &apple.AccountActionDiagnostics{Reason: "terms"}}},
		{"hmesync_account_action", hmesync.ErrAccountActionRequired},
		{"account_locked", applenative.ErrAccountLocked},
		{"signin_restricted", applenative.ErrSignInRestricted},
		{"risk_blocked", applenative.ErrRiskBlocked},
		{"session_expired", applenative.ErrNativeSessionExpired},
		{"invalid_credentials", applenative.ErrInvalidCredentials},
		{"account_repair_required", applenative.ErrAccountRepairRequired},
		{"terms_mismatch", applenative.ErrNativeTermsMismatch},
		{"nac_refresh_failed", &applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed}},
		{"hardware_unsupported", &applenative.DelegateError{Code: "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE"}},
		{"proven_3005", applenative.AttachDelegateNACDiagnostics(&applenative.DelegateError{Code: "DELEGATE_STATUS_3005"}, true, "", "")},
		{"locked_joined_with_rate_limit", errors.Join(applenative.ErrAccountLocked, applenative.ErrRateLimited)},
	}
	for _, tc := range nonDeferrable {
		if isDeferrableNativeMailboxBootstrapError(tc.err) {
			t.Errorf("%s: expected deferrable=false for %v", tc.name, tc.err)
		}
	}
}

func TestNativeAuthFinishMailboxBootstrapDeferrable429PreservesSessionAndRecordsRiskOnce(t *testing.T) {
	const okDelegate = `<plist version="1.0"><dict><key>dsid</key><string>77701</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-token-77701</string></dict></dict></dict></dict></dict></plist>`

	t.Run("429_defers_mailbox_bootstrap_persists_authenticated_session_and_keeps_receive_mode_none", func(t *testing.T) {
		svc, baseRepo, _ := newTestDeviceService(t, nil)
		repo := newNativeMailboxTestRepo(baseRepo)
		svc.repo = repo
		svc.breaker = NewEgressBreakerWithOptions(svc.now, EgressBreakerOptions{})

		account := domain.Account{
			ID:           79,
			Email:        "thirdparty79@gmail.com",
			AppleLoginID: "thirdparty79@gmail.com",
			MailboxType:  domain.MailboxTypeICloud,
			ReceiveMode:  domain.ReceiveModeNone,
		}
		repo.accounts[account.ID] = account

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegate)), Request: r}, nil
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Retry-After": {"60"}},
					Body:       io.NopCloser(strings.NewReader("rate limited")),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected request path: %s", r.URL.Path)
				return nil, nil
			}
		})

		ch := newFinishTestChallenge(t, svc, account, "global", tr)

		// Exercise outer guardEgress defer pattern with ch.dispose() semantics.
		identity, err := svc.egressIdentityForAccount(account)
		if err != nil {
			t.Fatal(err)
		}
		identity.AccountID = account.ID
		var (
			res              NativeAuthResult
			operationErr     error
			capturedRiskErr  error
			guardFinishCalls int
		)
		func() {
			guardedCtx, finish, gErr := svc.guardEgress(context.Background(), account)
			if gErr != nil {
				t.Fatal(gErr)
			}
			defer func() {
				egressErr := operationErr
				if egressErr == nil {
					if capturedRiskErr != nil {
						egressErr = capturedRiskErr
					} else if ch != nil && ch.deferredRiskErr != nil {
						egressErr = ch.deferredRiskErr
					}
				}
				guardFinishCalls++
				finish(egressErr)
			}()
			defer func() {
				if ch != nil && ch.deferredRiskErr != nil {
					capturedRiskErr = ch.deferredRiskErr
				}
			}()
			res, operationErr = svc.finishNativeLogin(guardedCtx, ch)
		}()

		if operationErr != nil {
			t.Fatalf("expected finishNativeLogin to succeed despite 429 on first mailbox bootstrap, got err=%v", operationErr)
		}
		if res.Status != "authenticated" {
			t.Fatalf("status=%q want authenticated", res.Status)
		}
		if !strings.Contains(res.MailboxBootstrapWarning, "原生设备登录已完成") || !strings.Contains(res.MailboxBootstrapWarning, "60") {
			t.Fatalf("unexpected MailboxBootstrapWarning: %q", res.MailboxBootstrapWarning)
		}
		if !errors.Is(capturedRiskErr, applenative.ErrRateLimited) {
			t.Fatalf("expected deferredRiskErr to wrap ErrRateLimited, got %v", capturedRiskErr)
		}
		if guardFinishCalls != 1 {
			t.Fatalf("expected guardEgress finish called once, got %d", guardFinishCalls)
		}
		if len(repo.riskEvents) != 0 {
			t.Fatalf("must not double-record account risk state via RecordAccountRiskOutcome for deferred 429, got %+v", repo.riskEvents)
		}
		// Verify breaker recorded exactly one 429 event on this egress identity + account scope.
		svc.breaker.mu.Lock()
		sharedCircuit := svc.breaker.circuits[identity.Fingerprint()]
		acctCircuit := svc.breaker.circuits[egressAccountKey(identity.Fingerprint(), account.ID)]
		rateFailureCount := 0
		if acctCircuit != nil {
			for _, f := range acctCircuit.failures {
				if f.rate {
					rateFailureCount++
				}
			}
		}
		sharedRateEvents := 0
		if sharedCircuit != nil {
			sharedRateEvents = len(sharedCircuit.rateEvents)
		}
		svc.breaker.mu.Unlock()
		if rateFailureCount != 1 || sharedRateEvents != 1 {
			t.Fatalf("expected breaker single 429 accounting via guardEgress, got acctRateFailures=%d sharedRateEvents=%d", rateFailureCount, sharedRateEvents)
		}

		savedSess, sessErr := repo.GetNativeSession(context.Background(), account.ID)
		if sessErr != nil || savedSess.Status != "authenticated" || savedSess.SessionCiphertext == "" {
			t.Fatalf("expected authenticated native session persisted, got sess=%+v err=%v", savedSess, sessErr)
		}
		if repo.mailTransportSetCalls != 0 || repo.accounts[account.ID].ReceiveMode != domain.ReceiveModeNone {
			t.Fatalf("must not promote account without @icloud.com mailbox to ReceiveModeNative: calls=%d mode=%q",
				repo.mailTransportSetCalls, repo.accounts[account.ID].ReceiveMode)
		}
	})

	t.Run("non_deferrable_terms_pending_still_blocks_native_login", func(t *testing.T) {
		svc, baseRepo, _ := newTestDeviceService(t, nil)
		repo := newNativeMailboxTestRepo(baseRepo)
		svc.repo = repo

		account := domain.Account{
			ID:           80,
			Email:        "terms80@gmail.com",
			AppleLoginID: "terms80@gmail.com",
			MailboxType:  domain.MailboxTypeICloud,
			ReceiveMode:  domain.ReceiveModeNone,
		}
		repo.accounts[account.ID] = account

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegate)), Request: r}, nil
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":true,"primaryEmail":"terms80@gmail.com"}}`)),
					Request:    r,
				}, nil
			case "/setup/ws/1/getTerms":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"iCloudTerms":{"version":"1"}}`)),
					Request:    r,
				}, nil
			case "/setup/ws/1/repairDone":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"success":true}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})

		ch := newFinishTestChallenge(t, svc, account, "global", tr)
		res, err := svc.finishNativeLogin(context.Background(), ch)
		if !errors.Is(err, applenative.ErrICloudTermsStillPending) {
			t.Fatalf("expected ErrICloudTermsStillPending to block login, got res=%+v err=%v", res, err)
		}
		if _, sessErr := repo.GetNativeSession(context.Background(), account.ID); sessErr == nil {
			sess, _ := repo.GetNativeSession(context.Background(), account.ID)
			if sess.Status == "authenticated" {
				t.Fatalf("must not persist authenticated session when terms remain pending")
			}
		}
	})
}

func TestNativeAuthFinishSkipsRedundantMailboxBootstrapForExistingICloudAddress(t *testing.T) {
	delegateWithAlias := func(primary string, termsNeeded bool) string {
		termsVal := "<false/>"
		if termsNeeded {
			termsVal = "<true/>"
		}
		return fmt.Sprintf(`<plist version="1.0"><dict><key>dsid</key><string>88801</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-88801</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>%s</string><key>termsUpdateNeeded</key>%s</dict></dict></dict></dict></dict></plist>`, primary, termsVal)
	}

	for _, tc := range []struct {
		name              string
		email             string
		delegatePrimary   string
		termsNeeded       bool
		wantInspectCalls  int32
	}{
		{
			name:             "existing_icloud_account_email_skips_setup_probe",
			email:            "already@icloud.com",
			delegatePrimary:  "already@icloud.com",
			termsNeeded:      false,
			wantInspectCalls: 0,
		},
		{
			name:             "third_party_login_with_delegate_icloud_alias_skips_setup_probe",
			email:            "login@gmail.com",
			delegatePrimary:  "alias@icloud.com",
			termsNeeded:      false,
			wantInspectCalls: 0,
		},
		{
			name:             "existing_icloud_email_with_terms_needed_still_probes",
			email:            "terms@icloud.com",
			delegatePrimary:  "terms@icloud.com",
			termsNeeded:      true,
			wantInspectCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, baseRepo, _ := newTestDeviceService(t, nil)
			repo := newNativeMailboxTestRepo(baseRepo)
			svc.repo = repo

			account := domain.Account{
				ID:           91,
				Email:        tc.email,
				AppleLoginID: tc.email,
				MailboxType:  domain.MailboxTypeICloud,
				ReceiveMode:  domain.ReceiveModeNone,
			}
			repo.accounts[account.ID] = account

			var inspectCalls atomic.Int32
			tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/setup/iosbuddy/loginDelegates":
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader(delegateWithAlias(tc.delegatePrimary, tc.termsNeeded))),
						Request:    r,
					}, nil
				case "/setup/get_account_settings":
					inspectCalls.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"` + tc.delegatePrimary + `"},"com.apple.Dataclass.Mail":{"email":"` + tc.delegatePrimary + `"}}`)),
						Request:    r,
					}, nil
				default:
					t.Fatalf("unexpected request: %s", r.URL.Path)
					return nil, nil
				}
			})

			ch := newFinishTestChallenge(t, svc, account, "global", tr)
			res, err := svc.finishNativeLogin(context.Background(), ch)
			if err != nil {
				t.Fatalf("finishNativeLogin failed: %v", err)
			}
			if res.Status != "authenticated" {
				t.Fatalf("status=%q want authenticated", res.Status)
			}
			if got := inspectCalls.Load(); got != tc.wantInspectCalls {
				t.Fatalf("setup inspect calls=%d want %d", got, tc.wantInspectCalls)
			}
		})
	}
}

func TestBootstrapFirstICloudMailboxNativelyFreshOTPAndProbeCap(t *testing.T) {
	const okRefreshDelegate = `<plist version="1.0"><dict><key>dsid</key><string>90001</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-refreshed-90001</string></dict></dict></dict></dict></dict></plist>`

	t.Run("caps_availability_probes_to_3_prioritizes_suggestions_and_mints_fresh_otp_every_hop", func(t *testing.T) {
		svc, baseRepo, _ := newTestDeviceService(t, nil)
		svc.repo = newNativeMailboxTestRepo(baseRepo)
		account := domain.Account{ID: 95, Email: "probe95@gmail.com", AppleLoginID: "probe95@gmail.com"}
		baseRepo.accounts[account.ID] = account

		var (
			mu             sync.Mutex
			seenOTPs       []string
			probedEmails   []string
			activatedEmail string
			delegateCalls  int
		)
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
			mu.Unlock()

			switch r.URL.Path {
			case "/setup/get_account_settings":
				if activatedEmail != "" {
					body := fmt.Sprintf(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"%s"},"com.apple.Dataclass.Mail":{"email":"%s"}}`, activatedEmail, activatedEmail)
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"probe95@gmail.com"}}`)),
					Request:    r,
				}, nil
			case "/mailacct/v1/web/emailSuggestions":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"suggestions":[
						{"patternId":"p1","email":"suggest1@icloud.com"},
						{"patternId":"p2","email":"suggest2@icloud.com"}
					]}`)),
					Request: r,
				}, nil
			case "/mailacct/v1/web/emailAvailability":
				raw, _ := io.ReadAll(r.Body)
				var payload struct {
					Email string `json:"email"`
				}
				_ = json.Unmarshal(raw, &payload)
				mu.Lock()
				probedEmails = append(probedEmails, payload.Email)
				probeIdx := len(probedEmails)
				mu.Unlock()
				// First two official suggestions unavailable, 3rd candidate (first fallback) available.
				avail := probeIdx == 3
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"available":%t}`, avail))),
					Request:    r,
				}, nil
			case "/mailacct/v1/web/activateEmail":
				raw, _ := io.ReadAll(r.Body)
				var payload struct {
					Email string `json:"email"`
				}
				_ = json.Unmarshal(raw, &payload)
				mu.Lock()
				activatedEmail = payload.Email
				mu.Unlock()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(fmt.Sprintf(`{"success":true,"email":"%s"}`, payload.Email))),
					Request:    r,
				}, nil
			case "/setup/iosbuddy/loginDelegates":
				mu.Lock()
				delegateCalls++
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okRefreshDelegate)), Request: r}, nil
			default:
				t.Fatalf("unexpected request: %s", r.URL.Path)
				return nil, nil
			}
		})

		var mint atomic.Int32
		headerSource := func(context.Context) (map[string]string, error) {
			n := mint.Add(1)
			return map[string]string{
				"X-Apple-I-MD":   fmt.Sprintf("fresh-otp-%d", n),
				"X-Apple-I-MD-M": fmt.Sprintf("fresh-mdm-%d", n),
			}, nil
		}
		state := &applenative.GSALogin{ADSID: "adsid-95", PET: "pet-95"}
		delegate := applenative.DelegateTokens{
			DSID:         "90001",
			MMEAuthToken: "mme-initial-90001",
			ServiceDataURLs: map[string]string{
				"nativeMCCGatewayURL": "https://p66-mccgateway.icloud.com",
			},
		}
		staleHeaders := map[string]string{"X-Apple-I-MD": "stale-initial-otp", "X-Apple-I-Country": "US"}

		claimed, err := svc.bootstrapFirstICloudMailboxNatively(context.Background(), account, state, tr, staleHeaders, headerSource, &delegate)
		if err != nil {
			t.Fatalf("bootstrapFirstICloudMailboxNatively failed: %v", err)
		}
		if !isAppleICloudMailboxAddress(claimed) {
			t.Fatalf("expected valid @icloud.com claimed mailbox, got %q", claimed)
		}
		if len(probedEmails) != maxAutoMailboxAvailabilityProbes {
			t.Fatalf("expected exactly %d probes, got %d (%v)", maxAutoMailboxAvailabilityProbes, len(probedEmails), probedEmails)
		}
		if probedEmails[0] != "suggest1@icloud.com" || probedEmails[1] != "suggest2@icloud.com" {
			t.Fatalf("official suggestions must be probed first, got %v", probedEmails)
		}
		if delegateCalls != 1 || delegate.MMEAuthToken != "mme-refreshed-90001" {
			t.Fatalf("expected trailing delegate refresh once, calls=%d token=%q", delegateCalls, delegate.MMEAuthToken)
		}
		unique := make(map[string]struct{}, len(seenOTPs))
		for i, otp := range seenOTPs {
			if otp == "" || otp == "stale-initial-otp" {
				t.Fatalf("hop %d used stale or empty OTP: %q", i, otp)
			}
			if _, dup := unique[otp]; dup {
				t.Fatalf("hop %d replayed OTP %q (all=%v)", i, otp, seenOTPs)
			}
			unique[otp] = struct{}{}
		}
	})

	t.Run("cap_stops_at_3_when_all_candidates_unavailable", func(t *testing.T) {
		svc, baseRepo, _ := newTestDeviceService(t, nil)
		svc.repo = newNativeMailboxTestRepo(baseRepo)
		account := domain.Account{ID: 96, Email: "probe96@gmail.com", AppleLoginID: "probe96@gmail.com"}
		baseRepo.accounts[account.ID] = account

		var probeCalls atomic.Int32
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"probe96@gmail.com"}}`)), Request: r}, nil
			case "/mailacct/v1/web/emailSuggestions":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"suggestions":[{"patternId":"p1","email":"cand01@icloud.com"},{"patternId":"p2","email":"cand02@icloud.com"},{"patternId":"p3","email":"cand03@icloud.com"},{"patternId":"p4","email":"cand04@icloud.com"}]}`)), Request: r}, nil
			case "/mailacct/v1/web/emailAvailability":
				probeCalls.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"available":false}`)), Request: r}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})
		var mint atomic.Int32
		headerSource := func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": fmt.Sprintf("otp-%d", mint.Add(1))}, nil
		}
		state := &applenative.GSALogin{ADSID: "adsid-96", PET: "pet-96"}
		delegate := applenative.DelegateTokens{
			DSID:         "90002",
			MMEAuthToken: "mme-90002",
			ServiceDataURLs: map[string]string{
				"nativeMCCGatewayURL": "https://p66-mccgateway.icloud.com",
			},
		}
		_, err := svc.bootstrapFirstICloudMailboxNatively(context.Background(), account, state, tr, nil, headerSource, &delegate)
		if !errors.Is(err, applenative.ErrICloudMailUnavailable) {
			t.Fatalf("expected ErrICloudMailUnavailable, got %v", err)
		}
		if got := probeCalls.Load(); got != maxAutoMailboxAvailabilityProbes {
			t.Fatalf("expected probe count capped at %d, got %d", maxAutoMailboxAvailabilityProbes, got)
		}
	})

	t.Run("tail_delegate_refresh_skipped_when_header_source_fails_retaining_claimed_mailbox", func(t *testing.T) {
		svc, baseRepo, _ := newTestDeviceService(t, nil)
		svc.repo = newNativeMailboxTestRepo(baseRepo)
		account := domain.Account{ID: 97, Email: "probe97@gmail.com", AppleLoginID: "probe97@gmail.com"}
		baseRepo.accounts[account.ID] = account

		var delegateRefreshCalls atomic.Int32
		activated := false
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/get_account_settings":
				if activated {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"ok97@icloud.com"},"com.apple.Dataclass.Mail":{"email":"ok97@icloud.com"}}`)), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"appleAccountInfo":{"statusCode":2,"termsUpdateNeeded":false,"primaryEmail":"probe97@gmail.com"}}`)), Request: r}, nil
			case "/mailacct/v1/web/emailSuggestions":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"suggestions":[{"patternId":"p1","email":"ok97@icloud.com"}]}`)), Request: r}, nil
			case "/mailacct/v1/web/emailAvailability":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"available":true}`)), Request: r}, nil
			case "/mailacct/v1/web/activateEmail":
				activated = true
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"success":true,"email":"ok97@icloud.com"}`)), Request: r}, nil
			case "/setup/iosbuddy/loginDelegates":
				delegateRefreshCalls.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okRefreshDelegate)), Request: r}, nil
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
				return nil, nil
			}
		})

		var mint atomic.Int32
		headerSource := func(context.Context) (map[string]string, error) {
			n := mint.Add(1)
			// 1: Inspect, 2: Suggestions, 3: Availability, 4: Activate, 5: Post-activate readback Inspect, 6: Tail delegate refresh (fail)
			if n >= 6 {
				return nil, errors.New("anisette_temporarily_unavailable")
			}
			return map[string]string{"X-Apple-I-MD": fmt.Sprintf("otp-%d", n)}, nil
		}
		state := &applenative.GSALogin{ADSID: "adsid-97", PET: "pet-97"}
		delegate := applenative.DelegateTokens{
			DSID:         "90003",
			MMEAuthToken: "mme-initial-90003",
			ServiceDataURLs: map[string]string{
				"nativeMCCGatewayURL": "https://p66-mccgateway.icloud.com",
			},
		}
		claimed, err := svc.bootstrapFirstICloudMailboxNatively(context.Background(), account, state, tr, map[string]string{"X-Apple-I-MD": "stale"}, headerSource, &delegate)
		if err != nil {
			t.Fatalf("expected claimed mailbox to succeed when tail refresh header mint fails, got err=%v", err)
		}
		if claimed != "ok97@icloud.com" {
			t.Fatalf("claimed=%q want ok97@icloud.com", claimed)
		}
		if delegateRefreshCalls.Load() != 0 {
			t.Fatalf("must skip tail LoginDelegatesWithRegion instead of replaying stale headers, got %d calls", delegateRefreshCalls.Load())
		}
		if delegate.ServiceDataURLs["nativeICloudAlias"] != "ok97@icloud.com" && delegate.ServiceDataURLs["mailPrimaryEmail"] != "ok97@icloud.com" {
			t.Fatalf("expected confirmed mailbox retained in delegate ServiceDataURLs, got %+v", delegate.ServiceDataURLs)
		}
	})
}

func TestDeviceOnboardPropagatesMailboxBootstrapWarningAllPaths(t *testing.T) {
	const warningMsg = "原生设备登录已完成，首个 @icloud.com 邮箱因 Apple 频率限制暂未自动开通（建议约 60 秒后再试），请稍后在邮箱开通页一键完成"

	t.Run("direct_no_2fa_dual_write_constructs_verification_when_nil", func(t *testing.T) {
		var res DeviceOnboardResult
		applyOnboardMailboxBootstrapWarning(&res, warningMsg)
		if res.MailboxBootstrapWarning != warningMsg {
			t.Fatalf("top-level warning=%q want %q", res.MailboxBootstrapWarning, warningMsg)
		}
		if res.Verification == nil || res.Verification.Status != "authenticated" || res.Verification.MailboxBootstrapWarning != warningMsg {
			t.Fatalf("expected verification dual-write, got %+v", res.Verification)
		}
	})

	t.Run("finish_device_onboard_reads_challenge_completed_warning_and_keeps_receive_mode_none", func(t *testing.T) {
		svc, baseRepo, cipher := newTestDeviceService(t, nil)
		repo := newNativeMailboxTestRepo(baseRepo)
		svc.repo = repo
		svc.challenges = map[int64]*nativeChallenge{}
		svc.locks = map[int64]*accountLock{}

		account := domain.Account{
			ID:           101,
			Email:        "onboard101@gmail.com",
			AppleLoginID: "onboard101@gmail.com",
			MailboxType:  domain.MailboxTypeICloud,
			ReceiveMode:  domain.ReceiveModeNone,
			Enabled:      true,
		}
		repo.accounts[account.ID] = account

		identity, rawID, err := svc.loadOrCreateNamedDeviceSecrets(context.Background(), account, "MacBook")
		clear(rawID)
		if err != nil {
			t.Fatalf("loadOrCreateNamedDeviceSecrets failed: %v", err)
		}
		_ = identity
		devRow, err := repo.GetNativeDevice(context.Background(), account.ID)
		if err != nil {
			t.Fatalf("GetNativeDevice failed: %v", err)
		}
		if _, err := repo.CreateDeviceGeneration(context.Background(), store.DeviceGeneration{
			AccountID:       account.ID,
			Status:          "candidate",
			GenerationNo:    1,
			ProfileRevision: 1,
			Provider:        devRow.Provider,
			DeviceIDHash:    devRow.DeviceIDHash,
			KeyID:           cipher.ActiveKeyID(),
		}); err != nil {
			t.Fatalf("CreateDeviceGeneration failed: %v", err)
		}

		now := svc.now()
		sessCipher, err := cipher.EncryptNativeSession(account.ID, domain.NativeSessionSecrets{
			AppleID:         account.AppleLoginID,
			ADSID:           "adsid-101",
			DSID:            "10101",
			MMEAuthToken:    "mme-101",
			ServiceDataURLs: map[string]string{},
			AuthenticatedAt: now,
			UpdatedAt:       now,
		}, account.AppleLoginID)
		if err != nil {
			t.Fatalf("EncryptNativeSession failed: %v", err)
		}
		if err := repo.SaveNativeSessionForAccount(context.Background(), domain.NativeSession{
			AccountID:         account.ID,
			AccountEmail:      account.Email,
			AppleID:           account.AppleLoginID,
			Status:            "authenticated",
			HasMMEToken:       true,
			SessionCiphertext: sessCipher,
			AuthenticatedAt:   &now,
			LastValidatedAt:   &now,
		}, 0); err != nil {
			t.Fatalf("SaveNativeSessionForAccount failed: %v", err)
		}

		// Simulate SubmitChallenge / VerifyDeviceOnboard path where verifyNativeCode stored ch.authCompleted.
		svc.challenges[account.ID] = &nativeChallenge{
			id:         "ch-onboard-101",
			account:    account,
			onboarding: true,
			authCompleted: &NativeAuthResult{
				Status:                  "authenticated",
				MailboxBootstrapWarning: warningMsg,
			},
			authCiphertext: sessCipher,
		}

		res, err := svc.finishDeviceOnboard(context.Background(), account.ID, 1, "MacBook", 1)
		if err != nil {
			t.Fatalf("finishDeviceOnboard failed: %v", err)
		}
		if res.MailboxBootstrapWarning != warningMsg {
			t.Fatalf("DeviceOnboardResult.MailboxBootstrapWarning=%q want %q", res.MailboxBootstrapWarning, warningMsg)
		}
		if res.Verification == nil || res.Verification.MailboxBootstrapWarning != warningMsg {
			t.Fatalf("DeviceOnboardResult.Verification.MailboxBootstrapWarning=%+v want %q", res.Verification, warningMsg)
		}
		if repo.mailTransportSetCalls != 0 || repo.accounts[account.ID].ReceiveMode != domain.ReceiveModeNone {
			t.Fatalf("must not switch non-icloud account without mailbox to ReceiveModeNative: calls=%d mode=%q",
				repo.mailTransportSetCalls, repo.accounts[account.ID].ReceiveMode)
		}

		// Simulate tryOnboardLocalCode merge preserving warning after overwriting Verification with &auth.
		localAuth := NativeAuthResult{
			Status:            "verification_required",
			ChallengeID:       "ch-onboard-101",
			Method:            applenative.MethodTrustedDevice,
			LocalCodeEligible: true,
		}
		localAuth.Status, localAuth.ChallengeID, localAuth.AutoVerified = "authenticated", "", true
		localAuth.VerificationOwner = "local_virtual_device"
		w := res.MailboxBootstrapWarning
		if w == "" && res.Verification != nil {
			w = res.Verification.MailboxBootstrapWarning
		}
		localAuth.MailboxBootstrapWarning = w
		res.Verification = &localAuth
		applyOnboardMailboxBootstrapWarning(&res, w)
		if res.MailboxBootstrapWarning != warningMsg || res.Verification.MailboxBootstrapWarning != warningMsg || !res.Verification.AutoVerified {
			t.Fatalf("local auto-2FA onboard merge lost warning or auto_verified: %+v / %+v", res, res.Verification)
		}
	})
}
