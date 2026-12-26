package applefamily

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

type finishTestRepo struct {
	*fakeDeviceRepo
	mu       sync.Mutex
	sessions map[int64]domain.NativeSession
}

func (r *finishTestRepo) GetNativeSession(_ context.Context, accountID int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[accountID]
	if !ok {
		return domain.NativeSession{}, store.ErrNotFound
	}
	return sess, nil
}

func (r *finishTestRepo) SaveNativeSessionForAccount(_ context.Context, session domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[session.AccountID] = session
	return nil
}

func (r *finishTestRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

type nativeFinishTestBridge struct {
	ForwardingBackend
	mu sync.Mutex

	pre2FAAccepted bool
	pre2FAErr      error
	pre2FACalls    int
	pre2FARegions  []string

	mailBridgeCalls int
	mailBridgeErr   error
	mailBridgeRes   hmesync.ICloudMailBridgeResult
}

var (
	_ ICloudMailSetupBridge    = (*nativeFinishTestBridge)(nil)
	_ accountRepairSetupBridge = (*nativeFinishTestBridge)(nil)
)

func (b *nativeFinishTestBridge) BridgeInspectICloudMailSetup(context.Context, int64, bool) (hmesync.ICloudMailBridgeResult, bool, error) {
	return hmesync.ICloudMailBridgeResult{}, false, nil
}

func (b *nativeFinishTestBridge) BridgeAcceptTermsPre2FA(_ context.Context, _ int64, _, preferredRegion, _ string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pre2FACalls++
	b.pre2FARegions = append(b.pre2FARegions, preferredRegion)
	return b.pre2FAAccepted, b.pre2FAErr
}

func (b *nativeFinishTestBridge) BridgeStartAccountRepair(context.Context, int64, int64, string, bool, bool, string, string) (hmesync.ICloudMailBridgeResult, error) {
	return hmesync.ICloudMailBridgeResult{}, nil
}

func (b *nativeFinishTestBridge) BridgeVerifyAccountRepair(context.Context, int64, int64, string, string, string, string, int64, string) (hmesync.ICloudMailBridgeResult, error) {
	return hmesync.ICloudMailBridgeResult{}, nil
}

func (b *nativeFinishTestBridge) BridgeAcceptICloudTermsAndSuggestions(context.Context, int64, int64, string, bool, bool, string, string) (hmesync.ICloudMailBridgeResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mailBridgeCalls++
	if b.mailBridgeErr != nil {
		return hmesync.ICloudMailBridgeResult{}, b.mailBridgeErr
	}
	return b.mailBridgeRes, nil
}

func (b *nativeFinishTestBridge) snapshotCounts() (pre2FA int, regions []string, mailCalls int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cp := append([]string(nil), b.pre2FARegions...)
	return b.pre2FACalls, cp, b.mailBridgeCalls
}

func (b *nativeFinishTestBridge) BridgeVerifyICloudActivation(context.Context, int64, int64, string, string, string, string, int64, string) (hmesync.ICloudMailBridgeResult, error) {
	return hmesync.ICloudMailBridgeResult{}, nil
}

func (b *nativeFinishTestBridge) BridgeCheckICloudEmailAvailability(context.Context, int64, string) (apple.EmailAvailabilityResult, error) {
	return apple.EmailAvailabilityResult{Available: true}, nil
}

func (b *nativeFinishTestBridge) BridgeActivateICloudEmail(_ context.Context, _ int64, email, _ string) (string, string, time.Time, error) {
	return email, "", time.Now().UTC(), nil
}

func TestLoginNativeDelegatesUnproven3005PrecedenceAndOABSGuard(t *testing.T) {
	for _, tc := range []struct {
		name         string
		sidecarBody  string
		v1Status     int
		v1Body       string
		wantCode     string
		wantWebRetry bool
	}{
		{
			name:         "not_activated_preserved_over_unproven_3005",
			sidecarBody:  `{"available":false,"reason":"nac_hardware_enc_unavailable"}`,
			v1Status:     http.StatusConflict,
			v1Body:       `<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`,
			wantCode:     "DELEGATE_HTTP_409_NOT_ACTIVATED",
			wantWebRetry: false,
		},
		{
			name:         "mobileme_status_1_preserved_over_unproven_3005",
			sidecarBody:  `{"available":false,"reason":"nac_hardware_enc_unavailable"}`,
			v1Status:     http.StatusOK,
			v1Body:       `<plist version="1.0"><dict><key>status</key><integer>0</integer><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>1</integer></dict></dict></dict></plist>`,
			wantCode:     "DELEGATE_MOBILEME_STATUS_1",
			wantWebRetry: true,
		},
		{
			name:         "bare_403_preserves_unproven_3005_diagnostics_and_allows_web_terms",
			sidecarBody:  `{"available":false,"reason":"nac_hardware_enc_unavailable"}`,
			v1Status:     http.StatusForbidden,
			v1Body:       `forbidden`,
			wantCode:     "DELEGATE_HTTP_400_REASON_3005",
			wantWebRetry: true,
		},
		{
			name:         "oabs_account_mismatch_surfaces_and_blocks_web_terms",
			sidecarBody:  `{"available":false,"reason":"nac_oabs_account_mismatch"}`,
			v1Status:     http.StatusConflict,
			v1Body:       `<plist version="1.0"><dict><key>status</key><integer>3001</integer></dict></plist>`,
			wantCode:     "DELEGATE_HTTP_400_REASON_3005",
			wantWebRetry: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.sidecarBody)
			}))
			defer srv.Close()

			svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
			account := domain.Account{ID: 41, Email: "paid50g@example.com", AppleLoginID: "paid50g@example.com"}
			repo.accounts[41] = account

			tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/setup/iosbuddy/loginDelegates":
					return &http.Response{StatusCode: tc.v1Status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.v1Body)), Request: r}, nil
				case "/setup/update_account_ui":
					return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip terms")), Request: r}, nil
				case "/setup/signin/v2/login":
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Header:     http.Header{"X-Apple-Reason-Code": {"3005"}},
						Body:       io.NopCloser(strings.NewReader("bad request")),
						Request:    r,
					}, nil
				default:
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
				}
			})
			client := applenative.NewGSAClient(tr, time.Second, func(context.Context) (map[string]string, error) {
				return map[string]string{"X-Mme-Device-Id": "acct-dev-41"}, nil
			})
			ctx := context.WithValue(context.Background(), nativeRegionContextKey{}, "global")
			_, err := svc.loginNativeDelegates(ctx, account, &applenative.GSALogin{ADSID: "1", PET: "pet"}, tr, map[string]string{"X-Mme-Device-Id": "acct-dev-41"}, client)
			if got := applenative.DelegateDiagnosticCode(err); got != tc.wantCode {
				t.Fatalf("code=%q want %q (err=%v)", got, tc.wantCode, err)
			}
			if got := shouldRetryNativeDelegateTermsViaWeb(err); got != tc.wantWebRetry {
				t.Fatalf("shouldRetryNativeDelegateTermsViaWeb=%v want %v (err=%v)", got, tc.wantWebRetry, err)
			}
		})
	}
}

func newFinishTestChallenge(t *testing.T, svc *Service, account domain.Account, region string, tr http.RoundTripper) *nativeChallenge {
	t.Helper()
	if svc.challenges == nil {
		svc.challenges = make(map[int64]*nativeChallenge)
	}
	if svc.locks == nil {
		svc.locks = make(map[int64]*accountLock)
	}
	if svc.nativeRecovery == nil {
		svc.nativeRecovery = make(map[int64]nativeRecoveryAttempt)
	}
	if svc.recoveryMailboxTasks == nil {
		svc.recoveryMailboxTasks = make(map[int64]*recoveryMailboxTask)
	}
	if svc.apsWorkers == nil {
		svc.apsWorkers = make(map[int64]*apsWorker)
	}
	client := applenative.NewGSAClient(tr, time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Mme-Device-Id": "acct-dev"}, nil
	})
	state := &applenative.GSALogin{
		ADSID: "adsid-test",
		PET:   "pet-test",
		Tokens: map[string]string{
			applenative.TokenPET:         "pet-test",
			applenative.TokenFamily:      "fam-test",
			applenative.TokenICloud:      "ic-test",
			applenative.TokenAppleIDAuth: "aid-test",
		},
	}
	ch := &nativeChallenge{
		id:            "ch-" + account.Email,
		adminID:       1,
		region:        region,
		account:       account,
		sourceMissing: true,
		client:        client,
		state:         state,
		transport:     tr,
		expiresAt:     svc.now().Add(time.Minute),
	}
	pwBox, err := svc.cipher.EncryptNativeChallengePassword(ch.passwordBinding(), []byte("secret-pw"))
	if err != nil {
		t.Fatal(err)
	}
	ch.passwordBox = pwBox
	if err := svc.keepChallenge(ch, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.releaseNativeChallenge(ch)
		svc.removeNativeChallenge(account.ID, ch.id)
	})
	return ch
}

func TestWebMailboxBootstrapTerminalRejectionStopsNativeLogin(t *testing.T) {
	const okDelegate = `<plist version="1.0"><dict><key>dsid</key><string>55555</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>old-token</string></dict></dict></dict></dict></dict></plist>`
	for _, tc := range []struct {
		name, wantCode string
		bridgeErr      error
		wantRefresh    int
	}{
		{"unsupported_on_refresh", "DELEGATE_ERR_ICLOUD_UNSUPPORTED_DEVICE", nil, 1},
		// The post-mailbox refresh is V1, so only the bridge can return a proven 3005 here.
		{"proven_3005_from_bridge", "DELEGATE_STATUS_3005", applenative.AttachDelegateNACDiagnostics(
			&applenative.DelegateError{Code: "DELEGATE_STATUS_3005"}, true, "", ""), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, repo, _ := newTestDeviceService(t, nil)
			svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
			account := domain.Account{ID: 54, Email: "user54@example.com", AppleLoginID: "user54@example.com"}
			repo.accounts[account.ID] = account
			bridge := &nativeFinishTestBridge{
				mailBridgeErr: tc.bridgeErr,
				mailBridgeRes: hmesync.ICloudMailBridgeResult{
					Status: "authenticated", HasICloudMail: true, ICloudEmail: "claimed54@icloud.com",
				},
			}
			svc.forwarding = bridge
			delegates, inspections := 0, 0
			tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.Path {
				case "/setup/iosbuddy/loginDelegates":
					delegates++
					body = okDelegate
					if delegates > 1 {
						body = `<plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`
					}
				case "/setup/get_account_settings":
					inspections++
					body = "{}" // No native settings: mailbox setup must use the bridge.
				default:
					t.Fatalf("unexpected request: %s", r.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			ch := newFinishTestChallenge(t, svc, account, "global", tr)
			res, err := svc.finishNativeLogin(t.Context(), ch)
			if res.Status == "authenticated" || applenative.DelegateDiagnosticCode(err) != tc.wantCode {
				t.Fatalf("status=%q err=%v, want %s", res.Status, err, tc.wantCode)
			}
			pre2FA, _, mailCalls := bridge.snapshotCounts()
			if inspections != 1 || mailCalls == 0 || pre2FA != 0 || delegates != 1+tc.wantRefresh {
				t.Fatalf("inspections=%d mailbox=%d pre2FA=%d delegates=%d", inspections, mailCalls, pre2FA, delegates)
			}
		})
	}
}

func TestFinishNativeLoginRegionPreservationAndWebFallbackGuards(t *testing.T) {
	okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>55555</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-ok</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>paid50g@icloud.com</string></dict></dict></dict></dict></dict></plist>`
	okSettingsPlist := `<plist version="1.0"><dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>paid50g@icloud.com</string><key>statusCode</key><integer>2</integer><key>termsUpdateNeeded</key><false/></dict><key>com.apple.Dataclass.Mail</key><dict><key>email</key><string>paid50g@icloud.com</string></dict></dict></plist>`
	t.Run("preserves_challenge_region_and_recovers_after_pre2fa_web_terms_without_nac", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
		bridge := &nativeFinishTestBridge{pre2FAAccepted: true}
		svc.forwarding = bridge

		account := domain.Account{ID: 51, Email: "paid50g@icloud.com", AppleLoginID: "paid50g@icloud.com"}
		repo.accounts[51] = account

		var hostsMu sync.Mutex
		var delegateHosts []string
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				hostsMu.Lock()
				delegateHosts = append(delegateHosts, r.URL.Host)
				hostsMu.Unlock()
				pre2FA, _, _ := bridge.snapshotCounts()
				if pre2FA == 0 {
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("terms required")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/xml"}},
					Body:       io.NopCloser(strings.NewReader(okSettingsPlist)),
					Request:    r,
				}, nil
			case "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
			case "/setup/signin/v2/login":
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Apple-Reason-Code": {"3005"}},
					Body:       io.NopCloser(strings.NewReader("missing nac")),
					Request:    r,
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})
		ch := newFinishTestChallenge(t, svc, account, "cn", tr)

		// Simulate 2FA callback HTTP request without nativeRegionContextKey in ctx.
		res, err := svc.finishNativeLogin(context.Background(), ch)
		if err != nil {
			t.Fatalf("expected finishNativeLogin to recover via web terms without NAC, got err=%v", err)
		}
		if res.Status != "authenticated" {
			t.Fatalf("status=%q want authenticated", res.Status)
		}
		pre2FA, pre2FARegions, _ := bridge.snapshotCounts()
		if pre2FA != 1 || len(pre2FARegions) != 1 || pre2FARegions[0] != "cn" {
			t.Fatalf("expected single BridgeAcceptTermsPre2FA call with region=cn, got calls=%d regions=%v", pre2FA, pre2FARegions)
		}
		hostsMu.Lock()
		gotHosts := append([]string(nil), delegateHosts...)
		hostsMu.Unlock()
		if len(gotHosts) == 0 || gotHosts[0] != "setup.icloud.com.cn" {
			t.Fatalf("expected first LoginDelegates hop to honor ch.region=cn, got hosts=%v", gotHosts)
		}
	})

	t.Run("runs_web_mailbox_bootstrap_at_most_once_per_finish", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
		bridge := &nativeFinishTestBridge{
			pre2FAAccepted: true,
			mailBridgeErr:  errors.New("web bridge temporary error"),
		}
		svc.forwarding = bridge

		account := domain.Account{ID: 52, Email: "thirdparty@example.com", AppleLoginID: "thirdparty@example.com"}
		repo.accounts[52] = account

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				return &http.Response{
					StatusCode: http.StatusConflict,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`)),
					Request:    r,
				}, nil
			case "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
			case "/setup/signin/v2/login":
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Apple-Reason-Code": {"3005"}},
					Body:       io.NopCloser(strings.NewReader("missing nac")),
					Request:    r,
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})
		ch := newFinishTestChallenge(t, svc, account, "global", tr)

		_, err := svc.finishNativeLogin(context.Background(), ch)
		if got := applenative.DelegateDiagnosticCode(err); got != "DELEGATE_HTTP_409_NOT_ACTIVATED" {
			t.Fatalf("expected NOT_ACTIVATED to surface instead of unproven 3005, got %q (err=%v)", got, err)
		}
		pre2FA, _, mailCalls := bridge.snapshotCounts()
		if mailCalls > 2 {
			// Inside a single bootstrapFirstICloudMailboxForNativeLogin call, at most
			// 2 bridge attempts happen (cached session probe + password fallback), never 2 full rounds.
			t.Fatalf("web mailbox bootstrap ran more than once: calls=%d", mailCalls)
		}
		if pre2FA != 0 {
			t.Fatalf("NOT_ACTIVATED must not trigger pre2FA terms retry, got calls=%d", pre2FA)
		}
	})

	t.Run("terms_then_not_activated_recovers_via_single_web_mailbox_bootstrap", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
		bridge := &nativeFinishTestBridge{
			pre2FAAccepted: true,
			mailBridgeRes: hmesync.ICloudMailBridgeResult{
				Status:        "authenticated",
				HasICloudMail: true,
				ICloudEmail:   "claimed53@icloud.com",
			},
		}
		svc.forwarding = bridge

		account := domain.Account{ID: 53, Email: "thirdparty53@example.com", AppleLoginID: "thirdparty53@example.com"}
		repo.accounts[53] = account

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				pre2FA, _, mailCalls := bridge.snapshotCounts()
				if pre2FA == 0 {
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("terms required")), Request: r}, nil
				}
				if mailCalls == 0 {
					return &http.Response{
						StatusCode: http.StatusConflict,
						Header:     http.Header{},
						Body:       io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`)),
						Request:    r,
					}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			case "/setup/get_account_settings":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/xml"}},
					Body:       io.NopCloser(strings.NewReader(okSettingsPlist)),
					Request:    r,
				}, nil
			case "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
			case "/setup/signin/v2/login":
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Apple-Reason-Code": {"3005"}},
					Body:       io.NopCloser(strings.NewReader("missing nac")),
					Request:    r,
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})
		ch := newFinishTestChallenge(t, svc, account, "global", tr)

		res, err := svc.finishNativeLogin(context.Background(), ch)
		if err != nil {
			t.Fatalf("expected terms->mailbox bootstrap recovery, got err=%v", err)
		}
		if res.Status != "authenticated" {
			t.Fatalf("status=%q want authenticated", res.Status)
		}
		pre2FA, _, mailCalls := bridge.snapshotCounts()
		if pre2FA != 1 || mailCalls != 1 {
			t.Fatalf("expected pre2FA=1 mailBridge=1, got pre2FA=%d mailBridge=%d", pre2FA, mailCalls)
		}
	})
}

func TestNativeRecoveryLoginDelegatesTermsBridgeFallback(t *testing.T) {
	okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>7788</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-recovered-ok</string></dict></dict></dict></dict></dict></plist>`
	bareStatus1Plist := `<plist version="1.0"><dict><key>status</key><integer>0</integer><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>1</integer></dict></dict></dict></plist>`
	notICloudPlist := `<plist version="1.0"><dict><key>status</key><integer>0</integer><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>1</integer><key>status-message</key><string>This Apple ID is not an iCloud account</string></dict></dict></dict></plist>`

	t.Run("mobileme_status_1_recovers_via_pre2fa_terms_bridge", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
		bridge := &nativeFinishTestBridge{pre2FAAccepted: true}
		svc.forwarding = bridge

		account := domain.Account{ID: 61, Email: "cn61@example.com", AppleLoginID: "cn61@example.com"}
		repo.accounts[61] = account

		var hosts []string
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hosts = append(hosts, r.URL.Host)
			switch r.URL.Path {
			case "/setup/iosbuddy/loginDelegates":
				pre2FA, _, _ := bridge.snapshotCounts()
				if pre2FA == 0 {
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(bareStatus1Plist)), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
			case "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
			case "/setup/signin/v2/login":
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     http.Header{"X-Apple-Reason-Code": {"3005"}},
					Body:       io.NopCloser(strings.NewReader("bad request")),
					Request:    r,
				}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})
		headerCalls := 0
		headerCallsAfterPre2FA := 0
		client := applenative.NewGSAClient(tr, time.Second, func(context.Context) (map[string]string, error) {
			headerCalls++
			if pre2FA, _, _ := bridge.snapshotCounts(); pre2FA > 0 {
				headerCallsAfterPre2FA++
			}
			return map[string]string{"X-Mme-Device-Id": "acct-dev-61"}, nil
		})
		state := &applenative.GSALogin{ADSID: "adsid-61", PET: "pet-61", Tokens: map[string]string{applenative.TokenPET: "pet-61"}}
		tokens, err := svc.loginNativeDelegatesWithRecoveryTermsBridge(context.Background(), account, "cn", []byte("pw61"), state, tr, map[string]string{"X-Mme-Device-Id": "acct-dev-61"}, client)
		if err != nil || tokens.MMEAuthToken != "mme-recovered-ok" {
			t.Fatalf("expected recovery terms bridge success, tokens=%+v err=%v", tokens, err)
		}
		pre2FA, regions, _ := bridge.snapshotCounts()
		if pre2FA != 1 || len(regions) != 1 || regions[0] != "cn" || headerCallsAfterPre2FA < 1 || headerCalls < headerCallsAfterPre2FA {
			t.Fatalf("expected pre2FA=1 region=cn headerCallsAfterPre2FA>=1, got pre2FA=%d regions=%v headerCalls=%d after=%d", pre2FA, regions, headerCalls, headerCallsAfterPre2FA)
		}
		if len(hosts) == 0 || hosts[0] != "setup.icloud.com.cn" {
			t.Fatalf("expected cn regionCtx to hit setup.icloud.com.cn first, got hosts=%v", hosts)
		}
	})

	t.Run("not_icloud_account_skips_pre2fa_terms_bridge", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
		bridge := &nativeFinishTestBridge{pre2FAAccepted: true}
		svc.forwarding = bridge

		account := domain.Account{ID: 62, Email: "unact62@example.com", AppleLoginID: "unact62@example.com"}
		repo.accounts[62] = account

		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/setup/iosbuddy/loginDelegates" {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(notICloudPlist)), Request: r}, nil
			}
			return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
		})
		client := applenative.NewGSAClient(tr, time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Device-Id": "acct-dev-62"}, nil
		})
		state := &applenative.GSALogin{ADSID: "adsid-62", PET: "pet-62", Tokens: map[string]string{applenative.TokenPET: "pet-62"}}
		_, err := svc.loginNativeDelegatesWithRecoveryTermsBridge(context.Background(), account, "global", []byte("pw62"), state, tr, map[string]string{"X-Mme-Device-Id": "acct-dev-62"}, client)
		if applenative.DelegateUpstreamReason(err) != "not_icloud_account" {
			t.Fatalf("expected not_icloud_account, got reason=%q err=%v", applenative.DelegateUpstreamReason(err), err)
		}
		pre2FA, _, _ := bridge.snapshotCounts()
		if pre2FA != 0 {
			t.Fatalf("not_icloud_account must not invoke BridgeAcceptTermsPre2FA, got calls=%d", pre2FA)
		}
	})

	t.Run("shouldRetryNativeDelegateTermsViaWeb_blocks_terminal_non_terms_reasons", func(t *testing.T) {
		for _, tc := range []struct {
			err  error
			want bool
		}{
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1"}, true},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "terms_required"}, true},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "not_icloud_account"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "not_activated"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "mail_not_activated"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "account_locked"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "server_blocking_signin"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "wrong_partition"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_HTTP_409_NOT_ICLOUD_ACCOUNT"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_ERR_NOT_ICLOUD_ACCOUNT"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_ERR_ACCOUNT_LOCKED"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_HTTP_409_ACCOUNT_DISABLED"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamReason: "unsupported_device"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_HTTP_409_UNSUPPORTED_DEVICE"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_ERR_UNSUPPORTED_DEVICE"}, false},
			{&applenative.DelegateError{Code: "DELEGATE_MOBILEME_STATUS_1", UpstreamMessage: "Account migrated to China mainland", AttemptedOrigin: "setup.icloud.com"}, false},
		} {
			if got := shouldRetryNativeDelegateTermsViaWeb(tc.err); got != tc.want {
				t.Errorf("shouldRetryNativeDelegateTermsViaWeb(%+v)=%v want %v", tc.err, got, tc.want)
			}
		}
		nestedUnsupportedPlist := `<plist version="1.0"><dict><key>status</key><integer>0</integer><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>1</integer><key>ErrorID</key><string>UNSUPPORTED_DEVICE</string></dict></dict></dict></plist>`
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(nestedUnsupportedPlist)), Request: r}, nil
		})
		_, nestedErr := applenative.LoginDelegatesWithRegion(context.Background(), tr, 0, "global", nil, "u@example.com", "1", "pet")
		if nestedErr == nil || shouldRetryNativeDelegateTermsViaWeb(nestedErr) {
			t.Fatalf("real HTTP 200 plist with nested mobileme ErrorID=UNSUPPORTED_DEVICE must block web terms retry, err=%v", nestedErr)
		}
		if got := resolveNativeDelegateTermsRegion(&applenative.DelegateError{AttemptedOrigin: "setup.icloud.com.cn"}, "global"); got != "cn" {
			t.Fatalf("resolveNativeDelegateTermsRegion(cn origin)=%q want cn", got)
		}
		if got := resolveNativeDelegateTermsRegion(&applenative.DelegateError{AttemptedOrigin: "setup.icloud.com"}, "cn"); got != "global" {
			t.Fatalf("resolveNativeDelegateTermsRegion(global origin)=%q want global", got)
		}
		if got := resolveNativeDelegateTermsRegion(&applenative.DelegateError{}, "cn"); got != "cn" {
			t.Fatalf("resolveNativeDelegateTermsRegion(empty origin)=%q want cn", got)
		}
	})

	t.Run("fatal_terms_bridge_risk_and_lock_errors_are_propagated_for_stop_loss", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			bridgeErr   error
			wantBackoff time.Duration
		}{
			{"apple_account_locked", apple.ErrAccountLocked, 12 * time.Hour},
			{"apple_signin_restricted", apple.ErrSignInRestricted, 2 * time.Hour},
			{"apple_authentication", apple.ErrAuthentication, 12 * time.Hour},
			{"hmesync_credentials_invalid", hmesync.ErrCredentialsInvalid, 12 * time.Hour},
			{"hmesync_rate_limited", hmesync.ErrRateLimited, 30 * time.Minute},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.WriteString(w, `{"available":false,"reason":"nac_hardware_enc_unavailable"}`)
				}))
				defer srv.Close()

				svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
				svc.repo = &finishTestRepo{fakeDeviceRepo: repo, sessions: map[int64]domain.NativeSession{}}
				bridge := &nativeFinishTestBridge{pre2FAErr: tc.bridgeErr}
				svc.forwarding = bridge

				account := domain.Account{ID: 63, Email: "risk63@example.com", AppleLoginID: "risk63@example.com"}
				repo.accounts[63] = account
				tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/setup/iosbuddy/loginDelegates" {
						return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(bareStatus1Plist)), Request: r}, nil
					}
					return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip")), Request: r}, nil
				})
				client := applenative.NewGSAClient(tr, time.Second, func(context.Context) (map[string]string, error) {
					return map[string]string{"X-Mme-Device-Id": "acct-dev-63"}, nil
				})
				state := &applenative.GSALogin{ADSID: "adsid-63", PET: "pet-63", Tokens: map[string]string{applenative.TokenPET: "pet-63"}}
				_, err := svc.loginNativeDelegatesWithRecoveryTermsBridge(context.Background(), account, "global", []byte("pw63"), state, tr, map[string]string{"X-Mme-Device-Id": "acct-dev-63"}, client)
				if !errors.Is(err, tc.bridgeErr) {
					t.Fatalf("expected bridge error %v to propagate, got %v", tc.bridgeErr, err)
				}
				if !isNativeRecoveryStopLossError(err) {
					t.Fatalf("expected stop-loss for propagated error %v", err)
				}
				if backoff, _ := nativeRecoveryBackoff(err); backoff < tc.wantBackoff {
					t.Fatalf("backoff(%v)=%v want >= %v", err, backoff, tc.wantBackoff)
				}
			})
		}
	})
}
