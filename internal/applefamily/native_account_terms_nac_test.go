package applefamily

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
)

func TestNativeTermsNACIdentityFlow(t *testing.T) {
	const rawUUID = "01020304-0506-0708-090a-0b0c0d0e0f10"
	const importedUUID = "aabbccdd-1122-3344-5566-77889900eeff"
	for _, mode := range []string{"missing", "account_xnu", "oabs_export", "oabs_changed"} {
		t.Run(mode, func(t *testing.T) {
			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(oldLogger)
			nacCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nacCalls++
				if mode == "missing" {
					_, _ = io.WriteString(w, `{"available":false,"reason":"nac_asset_not_mounted"}`)
					return
				}
				source := mode
				if strings.HasPrefix(mode, "oabs_") {
					source = "oabs_export"
				}
				uuid := importedUUID
				if mode == "oabs_changed" && nacCalls > 1 {
					uuid = "bbccddee-1122-3344-5566-77889900eeff"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"available": true, "validation_b64": "AQID", "platform_uuid": uuid,
					"engine": "pure", "hardware_source": source,
				})
			}))
			defer srv.Close()
			sidecar := applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second)
			svc, repo, cipher := newTestDeviceService(t, sidecar)
			repo.accounts[23] = domain.Account{ID: 23, Email: "nac@example.com", AppleLoginID: "nac@example.com"}
			identity := domain.NativeDeviceSecrets{
				IdentifierB64:   base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
				IdentityVersion: 3, SerialNumber: "C02TEST1JHCC",
			}
			ciphertext, err := cipher.EncryptNativeDevice(23, identity, "nac@example.com")
			if err != nil {
				t.Fatal(err)
			}
			repo.devices[23] = domain.NativeDevice{AccountID: 23, DeviceCiphertext: ciphertext}
			if expected := svc.expectedAccountPlatformUUID(context.Background(), 23); expected == "" || strings.EqualFold(expected, importedUUID) || strings.EqualFold(expected, rawUUID) {
				t.Fatalf("expected distinct derived platform UUID, got %q", expected)
			}
			var paths []string
			v2Calls, termsCalls, refreshCalls := 0, 0, 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				paths = append(paths, r.URL.Path)
				wantUUID := importedUUID
				if mode == "missing" {
					wantUUID = rawUUID
				}
				if got := r.Header.Get("X-Mme-Device-Id"); !strings.EqualFold(got, wantUUID) {
					t.Errorf("%s device=%q want %q", r.URL.Path, got, wantUUID)
				}
				status, body := http.StatusBadRequest, "unexpected path"
				switch {
				case r.URL.Path == "/setup/update_account_ui":
					status, body = http.StatusOK, `<input name="setuptoken_field" value="token"><input name="appleId" value="nac@example.com">`
				case strings.Contains(r.URL.Path, "/basic_auth_update_account/"):
					termsCalls++
					status, body = http.StatusNoContent, ""
					if got := r.Header.Get("X-Mme-Nas-Qualify") != ""; got != (mode != "missing") {
						t.Errorf("terms NAC=%v mode=%s", got, mode)
					}
				case r.URL.Path == "/setup/signin/v2/login":
					v2Calls++
					status = http.StatusConflict
					body = `<plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`
					if mode == "missing" {
						status, body = http.StatusOK, `<plist version="1.0"><dict><key>status</key><integer>3005</integer><key>description</key><string>invalid_mac_identity</string></dict></plist>`
					}
				default:
					status, body = http.StatusForbidden, "forbidden"
				}
				return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			input := nativeAccountTermsActivationInput{
				AccountID: 23, AppleID: "nac@example.com", ADSID: "1", PET: "pet", DeviceID: rawUUID,
				Transport: transport, Headers: map[string]string{"X-Mme-Device-Id": rawUUID},
				RefreshHeaders: func(context.Context) (map[string]string, error) {
					refreshCalls++
					return map[string]string{"x-mme-device-id": rawUUID}, nil
				},
			}
			result, err := svc.acceptNativeTermsAndActivateDelegates(context.Background(), input)
			if mode == "account_xnu" || mode == "oabs_changed" {
				if !errors.Is(err, errNACPlatformUUIDMismatch) || !stopDelegateActivation(err) || v2Calls != 0 {
					t.Fatalf("identity conflict continued: result=%+v err=%v paths=%v", result, err, paths)
				}
				if mode == "account_xnu" && len(paths) != 0 {
					t.Fatalf("foreign identity submitted: %v", paths)
				}
				if strings.Contains(logs.String(), importedUUID) || strings.Contains(logs.String(), rawUUID) || !strings.Contains(logs.String(), "account_id=23") || !strings.Contains(logs.String(), "aabb****eeff") {
					t.Fatalf("UUID audit should contain masked values: %s", logs.String())
				}
				return
			}
			if refreshCalls == 0 || termsCalls != 1 || v2Calls == 0 || !result.TermsAccepted {
				t.Fatalf("incomplete flow: result=%+v refresh=%d terms=%d v2=%d err=%v", result, refreshCalls, termsCalls, v2Calls, err)
			}
			if strings.Contains(logs.String(), "platform_uuid_mismatch") {
				t.Fatalf("false mismatch: %s", logs.String())
			}
			var de *applenative.DelegateError
			if !errors.As(err, &de) || de.HasNAC == nil {
				t.Fatalf("missing request diagnostics: %v", err)
			}
			if mode == "missing" {
				if *de.HasNAC || de.NACReason != "nac_asset_not_mounted" || !applenative.IsInvalidMacIdentityDelegateError(err) {
					t.Fatalf("missing NAC diagnostics: %+v", de)
				}
			} else if !*de.HasNAC || de.NACSource != "oabs_export" {
				t.Fatalf("OABS diagnostics: %+v", de)
			}
			if input.Headers["X-Mme-Device-Id"] != rawUUID {
				t.Fatal("caller headers mutated")
			}
		})
	}
}

func TestMaskUUIDForLog(t *testing.T) {
	for input, want := range map[string]string{"": "", "short": "****", "12345678": "****", "123456789": "1234****6789", "aabbccdd-1122-3344-5566-77889900eeff": "aabb****eeff"} {
		if got := maskUUIDForLog(input); got != want {
			t.Errorf("mask %q=%q want %q", input, got, want)
		}
	}
}

func TestNativeDelegateWebTermsRetryEligibility(t *testing.T) {
	missing, attached := false, true
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{context.Canceled, false},
		{&applenative.DelegateError{Code: "DELEGATE_STATUS_3005"}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_409_STATUS_3005"}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_403", Detail: "reason=invalid_mac_identity"}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &attached, NACSource: "oabs_export"}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: applenative.NACReasonOABSAccountMismatch}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: applenative.NACReasonOABSSharedDisabled}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_400_REASON_3005", HasNAC: &missing, NACReason: "nac_hardware_enc_unavailable"}, true},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE"}, false},
		{&applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed}, false},
		{&applenative.DelegateError{Code: "DELEGATE_HTTP_403"}, true},
		{&applenative.DelegateError{Code: "DELEGATE_STATUS_3001"}, true},
	} {
		if got := shouldRetryNativeDelegateTermsViaWeb(tc.err); got != tc.want {
			t.Errorf("retry(%+v)=%v want %v", tc.err, got, tc.want)
		}
	}
}

func TestAlignOABSUUIDCanonicalHeaders(t *testing.T) {
	const importedUUID = "aabbccdd-1122-3344-5566-77889900eeff"
	headers := map[string]string{
		"x-mme-device-id": "raw-id", "X-Mme-Device-Id": "other-id",
		"x-apple-i-md-lu": "old-lu", "x-apple-md-lu": "old-legacy-lu",
	}
	aligned, err := alignHeadersPlatformUUID(headers, importedUUID, "different-account-uuid", "oabs_export", 23)
	if err != nil || aligned != importedUUID || len(headers) != 3 || headers["X-Mme-Device-Id"] != importedUUID || headers["X-Apple-I-MD-LU"] == "" || headers["X-Apple-I-MD-LU"] != headers["X-Apple-MD-LU"] {
		t.Fatalf("OABS canonical headers: %+v %q %v", headers, aligned, err)
	}
}

func TestLoginNativeDelegatesKeepsActivationNACDiagnostics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"available":true,"validation_b64":"AQID","hardware_source":"oabs_export","engine":"pure"}`)
	}))
	defer srv.Close()
	svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
	account := domain.Account{ID: 31, Email: "diag@example.com", AppleLoginID: "diag@example.com"}
	repo.accounts[31] = account
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusBadRequest, "skip terms"
		if strings.Contains(r.URL.Path, "loginDelegates") || r.URL.Path == "/setup/signin/v2/login" {
			status, body = http.StatusOK, `<plist version="1.0"><dict><key>status</key><integer>3005</integer><key>description</key><string>invalid_mac_identity</string></dict></plist>`
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	client := applenative.NewGSAClient(transport, time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{"X-Mme-Device-Id": "account-device"}, nil
	})
	ctx := context.WithValue(context.Background(), nativeRegionContextKey{}, "global")
	_, err := svc.loginNativeDelegates(ctx, account, &applenative.GSALogin{ADSID: "1", PET: "pet"}, transport, map[string]string{"X-Mme-Device-Id": "account-device"}, client)
	var de *applenative.DelegateError
	if !errors.As(err, &de) || de.HasNAC == nil || !*de.HasNAC || de.NACSource != "oabs_export" || de.UpstreamReason != "invalid_mac_identity" {
		t.Fatalf("activation diagnostics replaced by initial v1 error: %+v", de)
	}
}

func TestNativeTermsNACSharedPoolAlignmentAndIdentityChange(t *testing.T) {
	const rawUUID = "01020304-0506-0708-090a-0b0c0d0e0f10"
	const poolUUID = "ccddeeff-1122-3344-5566-77889900aabb"
	const changedPoolUUID = "ddeeff00-1122-3344-5566-77889900aabb"

	for _, mode := range []string{"shared_pool", "shared_pool_changed"} {
		t.Run(mode, func(t *testing.T) {
			var logs bytes.Buffer
			oldLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(oldLogger)

			nacCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				nacCalls++
				uuid := poolUUID
				if mode == "shared_pool_changed" && nacCalls > 1 {
					uuid = changedPoolUUID
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"available": true, "validation_b64": "AQID", "platform_uuid": uuid,
					"engine": "pure", "hardware_source": "shared_pool",
				})
			}))
			defer srv.Close()

			svc, repo, cipher := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
			repo.accounts[29] = domain.Account{ID: 29, Email: "pool@example.com", AppleLoginID: "pool@example.com"}
			identity := domain.NativeDeviceSecrets{
				IdentifierB64:   base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}),
				IdentityVersion: 3, SerialNumber: "C02POOL1JHCC",
			}
			origCiphertext, err := cipher.EncryptNativeDevice(29, identity, "pool@example.com")
			if err != nil {
				t.Fatal(err)
			}
			repo.devices[29] = domain.NativeDevice{AccountID: 29, DeviceCiphertext: origCiphertext}

			v2Calls := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if got := r.Header.Get("X-Mme-Device-Id"); !strings.EqualFold(got, poolUUID) {
					t.Errorf("%s device=%q want %q", r.URL.Path, got, poolUUID)
				}
				switch {
				case r.URL.Path == "/setup/update_account_ui":
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<input name="setuptoken_field" value="token"><input name="appleId" value="pool@example.com">`)), Request: r}, nil
				case strings.Contains(r.URL.Path, "/basic_auth_update_account/"):
					return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case r.URL.Path == "/setup/signin/v2/login":
					v2Calls++
					return &http.Response{StatusCode: http.StatusConflict, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>ErrorID</key><string>ICLOUD_UNSUPPORTED_DEVICE</string></dict></plist>`)), Request: r}, nil
				default:
					return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
				}
			})

			origHeaders := map[string]string{"X-Mme-Device-Id": rawUUID}
			_, err = svc.acceptNativeTermsAndActivateDelegates(context.Background(), nativeAccountTermsActivationInput{
				AccountID: 29, AppleID: "pool@example.com", ADSID: "1", PET: "pet", DeviceID: rawUUID,
				Transport: transport, Headers: origHeaders,
				RefreshHeaders: func(context.Context) (map[string]string, error) {
					return map[string]string{"x-mme-device-id": rawUUID}, nil
				},
			})

			// DB NativeDevice and caller headers must never be polluted by shared_pool UUID.
			if repo.devices[29].DeviceCiphertext != origCiphertext {
				t.Fatal("DB NativeDevice mutated by shared_pool alignment")
			}
			if origHeaders["X-Mme-Device-Id"] != rawUUID {
				t.Fatal("caller headers mutated")
			}
			if strings.Contains(logs.String(), poolUUID) || strings.Contains(logs.String(), changedPoolUUID) || strings.Contains(logs.String(), rawUUID) {
				t.Fatalf("logs leaked raw UUID: %s", logs.String())
			}

			if mode == "shared_pool_changed" {
				if !errors.Is(err, errNACPlatformUUIDMismatch) || !stopDelegateActivation(err) || v2Calls != 0 {
					t.Fatalf("shared_pool identity switch not blocked: err=%v v2Calls=%d", err, v2Calls)
				}
				if !strings.Contains(logs.String(), "conflict_type=proof_identity_changed") {
					t.Fatalf("missing proof_identity_changed audit log: %s", logs.String())
				}
				return
			}

			if v2Calls == 0 {
				t.Fatalf("shared_pool alignment did not reach v2: err=%v logs=%s", err, logs.String())
			}
			if !strings.Contains(logs.String(), "apple_native_nac_external_platform_uuid_selected") || !strings.Contains(logs.String(), "hardware_source=shared_pool") {
				t.Fatalf("missing external platform UUID selected log: %s", logs.String())
			}
			var de *applenative.DelegateError
			if !errors.As(err, &de) || de.HasNAC == nil || !*de.HasNAC || de.NACSource != "shared_pool" {
				t.Fatalf("unexpected shared_pool diagnostics: %+v (err=%v)", de, err)
			}
		})
	}
}

func TestNativeTermsNACRefreshFailureAbortsWithoutUnprovenDelegateRequests(t *testing.T) {
	const rawUUID = "01020304-0506-0708-090a-0b0c0d0e0f10"
	const importedUUID = "aabbccdd-1122-3344-5566-77889900eeff"

	t.Run("terms_consumed_v2_refresh_failed", func(t *testing.T) {
		nacCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nacCalls++
			if nacCalls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"available": true, "validation_b64": "AQID", "platform_uuid": importedUUID,
					"engine": "pure", "hardware_source": "oabs_export",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available": false, "reason": applenative.NACReasonOABSSharedDisabled, "engine": "pure",
			})
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		repo.accounts[35] = domain.Account{ID: 35, Email: "refresh@example.com", AppleLoginID: "refresh@example.com"}

		v2Calls, prefpaneCalls := 0, 0
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<input name="setuptoken_field" value="token"><input name="appleId" value="refresh@example.com">`)), Request: r}, nil
			case strings.Contains(r.URL.Path, "/basic_auth_update_account/"):
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case r.URL.Path == "/setup/signin/v2/login":
				v2Calls++
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected v2")), Request: r}, nil
			case r.URL.Path == "/setup/prefpane/loginDelegates":
				prefpaneCalls++
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected prefpane")), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})

		_, err := svc.acceptNativeTermsAndActivateDelegates(context.Background(), nativeAccountTermsActivationInput{
			AccountID: 35, AppleID: "refresh@example.com", ADSID: "1", PET: "pet", DeviceID: rawUUID,
			Transport: transport, Headers: map[string]string{"X-Mme-Device-Id": rawUUID},
		})
		if v2Calls != 0 || prefpaneCalls != 0 {
			t.Fatalf("unproven delegate request sent after NAC refresh failure: v2=%d prefpane=%d", v2Calls, prefpaneCalls)
		}
		var de *applenative.DelegateError
		if !errors.As(err, &de) || !applenative.IsNACRefreshFailedDelegateError(err) || de.HasNAC == nil || *de.HasNAC || de.NACReason != applenative.NACReasonOABSSharedDisabled {
			t.Fatalf("expected DELEGATE_ERR_NAC_REFRESH_FAILED with HasNAC=false & NACReason=%q, got %+v (err=%v)", applenative.NACReasonOABSSharedDisabled, de, err)
		}
		if shouldRetryNativeDelegateTermsViaWeb(err) {
			t.Fatal("DELEGATE_ERR_NAC_REFRESH_FAILED must not trigger web terms retry")
		}
	})

	t.Run("login_native_delegates_preserves_refresh_failed", func(t *testing.T) {
		nacCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nacCalls++
			if nacCalls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"available": true, "validation_b64": "AQID", "platform_uuid": importedUUID,
					"engine": "pure", "hardware_source": "oabs_export",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available": false, "reason": applenative.NACReasonOABSAccountMismatch, "engine": "pure",
			})
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		account := domain.Account{ID: 36, Email: "refresh2@example.com", AppleLoginID: "refresh2@example.com"}
		repo.accounts[36] = account

		v2Calls, prefpaneCalls := 0, 0
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/setup/iosbuddy/loginDelegates":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>ErrorID</key><string>NOT_ACTIVATED</string></dict></plist>`)), Request: r}, nil
			case r.URL.Path == "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<input name="setuptoken_field" value="token"><input name="appleId" value="refresh2@example.com">`)), Request: r}, nil
			case strings.Contains(r.URL.Path, "/basic_auth_update_account/"):
				return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			case r.URL.Path == "/setup/signin/v2/login":
				v2Calls++
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected v2")), Request: r}, nil
			case r.URL.Path == "/setup/prefpane/loginDelegates":
				prefpaneCalls++
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected prefpane")), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})
		client := applenative.NewGSAClient(transport, time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Device-Id": rawUUID}, nil
		})
		ctx := context.WithValue(context.Background(), nativeRegionContextKey{}, "global")
		_, err := svc.loginNativeDelegates(ctx, account, &applenative.GSALogin{ADSID: "1", PET: "pet"}, transport, map[string]string{"X-Mme-Device-Id": rawUUID}, client)
		if v2Calls != 0 || prefpaneCalls != 0 {
			t.Fatalf("unexpected v2=%d prefpane=%d calls", v2Calls, prefpaneCalls)
		}
		var de *applenative.DelegateError
		if !errors.As(err, &de) || !applenative.IsNACRefreshFailedDelegateError(err) || de.HasNAC == nil || *de.HasNAC || de.NACReason != applenative.NACReasonOABSAccountMismatch {
			t.Fatalf("DELEGATE_ERR_NAC_REFRESH_FAILED swallowed by v1 error: %+v (err=%v)", de, err)
		}
	})

	t.Run("prefpane_refresh_failed_after_v2_nac", func(t *testing.T) {
		nacCalls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nacCalls++
			if nacCalls == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"available": true, "validation_b64": "AQID", "platform_uuid": importedUUID,
					"engine": "pure", "hardware_source": "oabs_export",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available": false, "reason": applenative.NACReasonOABSSharedDisabled, "engine": "pure",
			})
		}))
		defer srv.Close()

		svc, repo, _ := newTestDeviceService(t, applenative.NewDeviceSidecarClient(srv.URL, "", nil, time.Second))
		repo.accounts[37] = domain.Account{ID: 37, Email: "pref@example.com", AppleLoginID: "pref@example.com"}

		v2Calls, prefpaneCalls := 0, 0
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/setup/update_account_ui":
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("skip terms")), Request: r}, nil
			case "/setup/signin/v2/login":
				v2Calls++
				return &http.Response{StatusCode: http.StatusConflict, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`<plist version="1.0"><dict><key>status</key><integer>3005</integer><key>description</key><string>invalid_mac_identity</string></dict></plist>`)), Request: r}, nil
			case "/setup/prefpane/loginDelegates":
				prefpaneCalls++
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unexpected prefpane")), Request: r}, nil
			default:
				return &http.Response{StatusCode: http.StatusForbidden, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("forbidden")), Request: r}, nil
			}
		})

		_, err := svc.acceptNativeTermsAndActivateDelegates(context.Background(), nativeAccountTermsActivationInput{
			AccountID: 37, AppleID: "pref@example.com", ADSID: "1", PET: "pet", DeviceID: rawUUID,
			Transport: transport, Headers: map[string]string{"X-Mme-Device-Id": rawUUID},
		})
		if v2Calls == 0 || prefpaneCalls != 0 {
			t.Fatalf("expected v2>0 and prefpane==0 after prefpane NAC refresh failure, got v2=%d prefpane=%d", v2Calls, prefpaneCalls)
		}
		var de *applenative.DelegateError
		if !errors.As(err, &de) || !applenative.IsNACRefreshFailedDelegateError(err) || de.HasNAC == nil || *de.HasNAC || de.NACReason != applenative.NACReasonOABSSharedDisabled {
			t.Fatalf("expected DELEGATE_ERR_NAC_REFRESH_FAILED with HasNAC=false and prefReason, got %+v (err=%v)", de, err)
		}
		if !stopDelegateActivation(err) {
			t.Fatalf("prefpane NAC refresh failure must trigger stopDelegateActivation")
		}
	})

	t.Run("stop_delegate_activation_recognizes_nac_refresh_failed", func(t *testing.T) {
		refreshErr := applenative.AttachDelegateNACDiagnostics(
			&applenative.DelegateError{Code: applenative.DelegateCodeNACRefreshFailed, Detail: "nac_refresh_failed"},
			false, applenative.NACReasonOABSSharedDisabled, "",
		)
		if !stopDelegateActivation(refreshErr) {
			t.Fatalf("stopDelegateActivation must stop on DELEGATE_ERR_NAC_REFRESH_FAILED")
		}
		if shouldRetryNativeDelegateTermsViaWeb(refreshErr) {
			t.Fatalf("shouldRetryNativeDelegateTermsViaWeb must return false on DELEGATE_ERR_NAC_REFRESH_FAILED")
		}
	})
}
