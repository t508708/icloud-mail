package applenative

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

// B1(native): ProvisionAPSForceRenew + ErrSidecarProfileUnchanged
func TestBatch2_ProvisionAPSForceRenew_AndProfileUnchanged(t *testing.T) {
	identifier := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10}
	serial := "C02ZN123MD6R"

	t.Run("force_renew_flag_and_success", func(t *testing.T) {
		var (
			mu       sync.Mutex
			requests []map[string]any
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			requests = append(requests, payload)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(SidecarProvisionResult{
				DeviceID:       "DEV-1",
				CertificatePEM: "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----",
				PrivateKeyPEM:  "-----BEGIN PRIVATE KEY-----\nxyz\n-----END PRIVATE KEY-----",
				PushTokenHex:   strings.Repeat("ab", 32),
			})
		}))
		defer srv.Close()

		client := NewDeviceSidecarClient(srv.URL, strings.Repeat("k", 32), srv.Client().Transport, 5*time.Second)
		if _, err := client.ProvisionAPS(context.Background(), identifier, serial); err != nil {
			t.Fatalf("ProvisionAPS failed: %v", err)
		}
		res, err := client.ProvisionAPSForceRenew(context.Background(), identifier, serial)
		if err != nil {
			t.Fatalf("ProvisionAPSForceRenew failed: %v", err)
		}
		if res.DeviceID != "DEV-1" || len(res.PushTokenHex) != 64 {
			t.Fatalf("unexpected provision result: %+v", res)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(requests) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(requests))
		}
		if _, exists := requests[0]["force_renew"]; exists {
			t.Fatalf("ProvisionAPS must not send force_renew, got %v", requests[0]["force_renew"])
		}
		if fr, ok := requests[1]["force_renew"].(bool); !ok || !fr {
			t.Fatalf("ProvisionAPSForceRenew must send force_renew=true, got %#v", requests[1]["force_renew"])
		}
	})

	t.Run("profile_mutated_error_wrapping", func(t *testing.T) {
		cases := []struct {
			name          string
			status        int
			body          string
			wantUnchanged bool
			wantBase      error
		}{
			{
				name:          "generic_error_profile_mutated_false",
				status:        http.StatusBadGateway,
				body:          `{"error":"aps_renew_failed","profile_mutated":false}`,
				wantUnchanged: true,
				wantBase:      ErrSidecarFailed,
			},
			{
				name:          "proxy_required_profile_mutated_false",
				status:        http.StatusForbidden,
				body:          `{"error":"SIDECAR_PROXY_REQUIRED","profile_mutated":false}`,
				wantUnchanged: true,
				wantBase:      ErrSidecarProxyRequired,
			},
			{
				name:          "proxy_unsupported_profile_mutated_false",
				status:        http.StatusBadRequest,
				body:          `{"error":"native_device_proxy_context_unsupported","profile_mutated":false}`,
				wantUnchanged: true,
				wantBase:      ErrSidecarProxyUnsupported,
			},
			{
				name:          "profile_mutated_true",
				status:        http.StatusBadGateway,
				body:          `{"error":"aps_renew_failed","profile_mutated":true}`,
				wantUnchanged: false,
				wantBase:      ErrSidecarFailed,
			},
			{
				name:          "profile_mutated_omitted",
				status:        http.StatusBadGateway,
				body:          `{"error":"aps_renew_failed"}`,
				wantUnchanged: false,
				wantBase:      ErrSidecarFailed,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				client := NewDeviceSidecarClient(srv.URL, strings.Repeat("k", 32), srv.Client().Transport, 5*time.Second)
				_, err := client.ProvisionAPSForceRenew(context.Background(), identifier, serial)
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if got := errors.Is(err, ErrSidecarProfileUnchanged); got != tc.wantUnchanged {
					t.Fatalf("errors.Is(err, ErrSidecarProfileUnchanged)=%v want %v (err=%v)", got, tc.wantUnchanged, err)
				}
				if !errors.Is(err, tc.wantBase) {
					t.Fatalf("errors.Is(err, %v)=false (err=%v)", tc.wantBase, err)
				}
			})
		}
	})
}

// B2: APS readTimeout formula + SetReadDeadline reset after connected/apsWindow/apsFilter
func TestBatch2_APSReadTimeout_AndDeadlineResetAfterConnected(t *testing.T) {
	t.Run("formula", func(t *testing.T) {
		if got := apsReadTimeout(4 * time.Minute); got != 328*time.Second {
			t.Fatalf("apsReadTimeout(4m)=%v want 328s", got)
		}
		if got := apsReadTimeout(60 * time.Second); got != 97*time.Second {
			t.Fatalf("apsReadTimeout(60s)=%v want 97s", got)
		}
		want20s := 20*time.Second + (20*time.Second)*7/60 + 20*time.Second
		if got := apsReadTimeout(20 * time.Second); got != want20s {
			t.Fatalf("apsReadTimeout(20s)=%v want %v", got, want20s)
		}
	})

	t.Run("deadline_reset_after_slow_connected_callback", func(t *testing.T) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			DNSNames:     []string{apsServerName},
			NotBefore:    time.Now().Add(-time.Minute),
			NotAfter:     time.Now().Add(time.Hour),
		}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(cert)
		raw, peer := net.Pipe()
		defer peer.Close()
		defer raw.Close()
		_ = peer.SetDeadline(time.Now().Add(5 * time.Second))
		server := tls.Server(peer, &tls.Config{
			Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
			NextProtos:   []string{apsALPN},
		})

		// heartbeat=240ms -> maxHeartbeat=268ms -> readTimeout=508ms.
		// Sleeping 380ms in connected() would leave only ~128ms (< min jittered heartbeat 212ms)
		// if SetReadDeadline were NOT reset before starting the heartbeat goroutine.
		const hb = 240 * time.Millisecond
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		client := apsCourierClient{
			roots:     roots,
			heartbeat: hb,
			dial:      func(context.Context, string, string) (net.Conn, error) { return raw, nil },
		}
		done := make(chan error, 1)
		go func() {
			done <- client.listen(ctx, &APSCredentials{cert, key}, make([]byte, 32), func([]byte) error {
				time.Sleep(380 * time.Millisecond)
				return nil
			}, func(APSNotice) {})
		}()

		if frame, err := readAPSFrame(server); err != nil || frame.command != apsConnect {
			t.Fatalf("connect frame: cmd=%d err=%v", frame.command, err)
		}
		if err := writeAPSFrame(server, apsFrame{apsConnectAck, []apsField{{1, []byte{0}}}}); err != nil {
			t.Fatal(err)
		}
		for _, wantCmd := range []byte{apsWindow, apsFilter, apsKeepAlive} {
			if frame, err := readAPSFrame(server); err != nil || frame.command != wantCmd {
				t.Fatalf("want cmd=%d got cmd=%d err=%v", wantCmd, frame.command, err)
			}
		}
		// Reply keepalive ack (cmd=13) and confirm connection survives into second keepalive.
		if err := writeAPSFrame(server, apsFrame{command: 13}); err != nil {
			t.Fatal(err)
		}
		if frame, err := readAPSFrame(server); err != nil || frame.command != apsKeepAlive {
			t.Fatalf("second keepalive: cmd=%d err=%v", frame.command, err)
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("listen exited with %v want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("listen did not exit after cancel")
		}
	})
}

// B3: ICloudMailSetupClient.Inspect CN 401/404/501 fallback to storageSettingsURL
func TestBatch2_ICloudMailSetupInspect_CNFallbackToGlobalSettings(t *testing.T) {
	validSettingsJSON := `{"appleAccountInfo":{"primaryEmail":"cnuser@example.com","appleId":"cnuser@example.com","statusCode":2},"tokens":{"mmeAuthToken":"tok-mme"},"com.apple.mobileme":{"com.apple.Dataclass.Mail":{"activated":true,"emailAddress":"cnuser@icloud.com","imapHostname":"p68-imap.mail.icloud.com.cn","imapPort":993,"imapUsername":"cnuser"}}}`

	for _, statusCode := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusNotImplemented} {
		t.Run("cn_status_"+http.StatusText(statusCode), func(t *testing.T) {
			var (
				urls       []string
				partitions []string
			)
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				urls = append(urls, req.URL.String())
				partitions = append(partitions, req.Header.Get("X-Apple-Requested-Partition"))
				if strings.Contains(req.URL.Hostname(), ".icloud.com.cn") {
					return &http.Response{
						StatusCode: statusCode,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader("Not Implemented")),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(validSettingsJSON)),
					Request:    req,
				}, nil
			})

			session := domain.NativeSessionSecrets{
				DSID:         "100001",
				ADSID:        "000001-1234",
				MMEAuthToken: "tok-mme",
				AppleID:      "cnuser@example.com",
				ServiceDataURLs: map[string]string{
					"accountSettingsURL": "https://p68-setup.icloud.com.cn/setup/get_account_settings",
				},
			}
			client := NewICloudMailSetupClient(rt, 5*time.Second, session, map[string]string{
				"X-Apple-Requested-Partition": "1",
				"X-MMe-Client-Info":           "<MacBookAir10,1> <macOS;15.4;24E248> <com.apple.AOSKit/282>",
			})
			defer client.Close()

			status, err := client.Inspect(context.Background())
			if err != nil {
				t.Fatalf("Inspect(%d) failed: %v", statusCode, err)
			}
			if !status.AccountActivated || !status.HasICloudMailbox || status.ICloudEmail != "cnuser@icloud.com" {
				t.Fatalf("unexpected inspect status: %+v", status)
			}
			if len(urls) != 2 {
				t.Fatalf("expected 2 requests (CN then global fallback), got %v", urls)
			}
			if urls[0] != "https://p68-setup.icloud.com.cn/setup/get_account_settings" || urls[1] != storageSettingsURL {
				t.Fatalf("unexpected request sequence: %v", urls)
			}
			if partitions[0] != "1" || partitions[1] != "" {
				t.Fatalf("unexpected partition headers across fallback: %v (want [1, \"\"])", partitions)
			}
			if got := client.ServiceDataURLs()["accountSettingsURL"]; got != "" {
				t.Fatalf("stale CN accountSettingsURL must be cleared, got %q", got)
			}
		})
	}

	t.Run("non_cn_401_does_not_fallback", func(t *testing.T) {
		var calls int
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("Unauthorized")),
				Request:    req,
			}, nil
		})
		session := domain.NativeSessionSecrets{
			DSID:         "100001",
			ADSID:        "000001-1234",
			MMEAuthToken: "tok-mme",
			AppleID:      "global@example.com",
			ServiceDataURLs: map[string]string{
				"accountSettingsURL": "https://p10-setup.icloud.com/setup/get_account_settings",
			},
		}
		client := NewICloudMailSetupClient(rt, 5*time.Second, session, nil)
		defer client.Close()

		_, err := client.Inspect(context.Background())
		if !errors.Is(err, ErrNativeSessionExpired) {
			t.Fatalf("expected ErrNativeSessionExpired, got %v", err)
		}
		if calls != 1 {
			t.Fatalf("non-CN 401 must not fallback, calls=%d", calls)
		}
	})
}

// B4(native): Exported AnisetteMDLUFromUUID matches AnisetteDevice.mdlu()
func TestBatch2_AnisetteMDLUFromUUID_ExportedMatchesDevice(t *testing.T) {
	rawUUID := []byte{
		0x55, 0x0e, 0x84, 0x00, 0xe2, 0x9b, 0x41, 0xd4,
		0xa7, 0x16, 0x44, 0x66, 0x55, 0x44, 0x00, 0x00,
	}
	want := (AnisetteDevice{Identifier: rawUUID}).mdlu()

	for _, input := range []string{
		"550e8400-e29b-41d4-a716-446655440000",
		"550E8400-E29B-41D4-A716-446655440000",
		"550e8400e29b41d4a716446655440000",
		"  550E8400e29b41d4a716446655440000  ",
	} {
		if got := AnisetteMDLUFromUUID(input); got != want {
			t.Fatalf("AnisetteMDLUFromUUID(%q)=%q want %q", input, got, want)
		}
	}

	// Non-16-byte string falls back to SHA-256 of uppercased trimmed input.
	fallbackSum := sha256.Sum256([]byte("CUSTOM-DEVICE-ID"))
	if got := AnisetteMDLUFromUUID(" custom-device-id "); got != hex.EncodeToString(fallbackSum[:]) {
		t.Fatalf("fallback MDLU=%q want %q", got, hex.EncodeToString(fallbackSum[:]))
	}
	if got := AnisetteMDLUFromUUID("   "); got != "" {
		t.Fatalf("empty input must return empty string, got %q", got)
	}
}

// B5: Store purchase + gift card use signStoreSAP, and /v1/store/sap-sign never inherits akd/1.0 UA
func TestBatch2_StorePurchaseAndGiftCard_SignStoreSAP_NoAKDLeak(t *testing.T) {
	guid := "001122334455"
	var (
		mu       sync.Mutex
		requests []map[string]any
	)
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/store/sap-sign" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, payload)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"signature_b64": base64.StdEncoding.EncodeToString([]byte("signed-sap-bytes")),
		})
	}))
	defer sidecarSrv.Close()

	sidecar := NewDeviceSidecarClient(sidecarSrv.URL, strings.Repeat("k", 32), sidecarSrv.Client().Transport, 5*time.Second).
		WithDeviceOptions(SidecarDeviceOptions{
			UserAgent:        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
			OSVersion:        "15.2",
			UpstreamProxyURL: "http://10.0.0.9:8080",
		})

	identityPersona := domain.DevicePersona{
		HardwareProfile: domain.DeviceHardwareProfile{
			ModelIdentifier: "Mac15,3",
			OSVersion:       "15.4",
			OSBuild:         "24E248",
			AKDUserAgent:    "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
		},
	}
	wantUA := StoreConfiguratorUserAgent(identityPersona)
	if !strings.HasPrefix(wantUA, "Configurator/") {
		t.Fatalf("unexpected StoreConfiguratorUserAgent: %q", wantUA)
	}

	newClient := func(rt http.RoundTripper) *StoreClient {
		c := NewStoreClient(rt, 5*time.Second)
		c.sapBag = &StoreSAPBag{
			AuthEndpoint:   "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:       "https://buy.itunes.apple.com/setup",
			CertificateURL: "https://buy.itunes.apple.com/cert",
			Version:        200,
		}
		c.sapBagGUID = guid
		c.SAPSigner = func(ctx context.Context, g string, bag StoreSAPBag, body []byte) (string, error) {
			return sidecar.SignStoreSAP(ctx, StoreSAPSignInput{
				HardwareHex: g,
				SetupURL:    bag.SetupURL,
				CertURL:     bag.CertificateURL,
				Version:     bag.Version,
				Body:        body,
			})
		}
		return c
	}

	t.Run("submit_icloud_purchase_uses_signStoreSAP", func(t *testing.T) {
		okPlist, _ := plist.Marshal(map[string]any{
			"jingleDocType": "purchaseSuccess",
			"status":        0,
		}, plist.XMLFormat)
		var buyUA string
		client := newClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			buyUA = r.Header.Get("User-Agent")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(bytes.NewReader(okPlist)),
				Request:    r,
			}, nil
		}))
		defer client.Close()

		id := testStoreIdentity()
		id.Persona = identityPersona
		plan := StoragePlan{
			ID:                   Offer50GB,
			Bytes:                Bytes50GB,
			PriceMinor:           99,
			Currency:             "USD",
			Period:               "month",
			Available:            true,
			SupportedForPurchase: true,
		}
		if err := client.SubmitICloudPurchase(context.Background(), id, plan, ""); err != nil {
			t.Fatalf("SubmitICloudPurchase failed: %v", err)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if buyUA != wantUA {
			t.Fatalf("buyProduct HTTP UA=%q want %q", buyUA, wantUA)
		}
		if got["user_agent"] != wantUA || got["os_version"] != "15.4" {
			t.Fatalf("purchase sap-sign payload=%+v want user_agent=%q os_version=15.4", got, wantUA)
		}
	})

	t.Run("submit_gift_card_redeem_uses_signStoreSAP", func(t *testing.T) {
		okPlist, _ := plist.Marshal(map[string]any{
			"status":         0,
			"currency":       "USD",
			"creditDisplay":  "$10.00",
			"balanceDisplay": "$25.00",
			"appleId":        "user@example.com",
		}, plist.XMLFormat)
		var redeemUA string
		client := newClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			redeemUA = r.Header.Get("User-Agent")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(bytes.NewReader(okPlist)),
				Request:    r,
			}, nil
		}))
		defer client.Close()

		id := testStoreIdentity()
		id.Persona = identityPersona
		res, err := client.SubmitGiftCardRedeem(context.Background(), id, "https://buy.itunes.apple.com/redeem", "X123456789012345")
		if err != nil || res.Outcome != "completed" {
			t.Fatalf("SubmitGiftCardRedeem failed: res=%+v err=%v", res, err)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if redeemUA != wantUA {
			t.Fatalf("redeem HTTP UA=%q want %q", redeemUA, wantUA)
		}
		if got["user_agent"] != wantUA || got["os_version"] != "15.4" {
			t.Fatalf("giftcard sap-sign payload=%+v want user_agent=%q os_version=15.4", got, wantUA)
		}
	})

	t.Run("direct_sap_sign_without_ua_never_backfills_akd", func(t *testing.T) {
		sig, err := sidecar.SignStoreSAP(context.Background(), StoreSAPSignInput{
			HardwareHex: guid,
			SetupURL:    "https://buy.itunes.apple.com/setup",
			CertURL:     "https://buy.itunes.apple.com/cert",
			Version:     200,
			Body:        []byte("<plist/>"),
		})
		if err != nil || sig == "" {
			t.Fatalf("SignStoreSAP failed: sig=%q err=%v", sig, err)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if ua, exists := got["user_agent"]; exists {
			t.Fatalf("/v1/store/sap-sign must not backfill deviceOptions.UserAgent, got %#v", ua)
		}
		if got["upstream_proxy_url"] != "http://10.0.0.9:8080" || got["os_version"] != "15.2" {
			t.Fatalf("expected non-UA device options preserved, got %+v", got)
		}
	})
}

// B7: GSA repair supports account.apple.com and account.apple.com.cn as first-class manage origins
func TestBatch2_GSARepair_AccountAppleHostSupport(t *testing.T) {
	t.Run("resolveGSARepairTarget_preserves_actual_host", func(t *testing.T) {
		hosts := []string{
			"appleid.apple.com",
			"account.apple.com",
			"appleid.apple.com.cn",
			"account.apple.com.cn",
		}
		for _, host := range hosts {
			loc := "https://" + host + "/account/manage/repair/options?x=1"
			fullURL, label, origin, isStepUp, ok := resolveGSARepairTarget(gsaOrigin+gsaRepairPath, loc)
			if !ok || isStepUp {
				t.Fatalf("host %s: ok=%v isStepUp=%v", host, ok, isStepUp)
			}
			wantOrigin := "https://" + host
			if fullURL != loc || label != "/account/manage/repair/options" || origin != wantOrigin {
				t.Fatalf("host %s: got fullURL=%q label=%q origin=%q want origin=%q", host, fullURL, label, origin, wantOrigin)
			}
		}
		if _, _, _, _, ok := resolveGSARepairTarget(gsaOrigin+gsaRepairPath, "https://evil.apple.com/account/manage/repair/options"); ok {
			t.Fatal("disallowed host must be rejected")
		}
	})

	t.Run("repairChinaPartition_respects_account_apple_origins", func(t *testing.T) {
		cnClient := &GSAClient{country: "CN"}
		if cnClient.repairChinaPartition(&gsaRepairSession{manageOrigin: "https://account.apple.com"}, "1", "CN") {
			t.Fatal("https://account.apple.com must not be treated as CN partition")
		}
		usClient := &GSAClient{country: "US"}
		if !usClient.repairChinaPartition(&gsaRepairSession{manageOrigin: "https://account.apple.com.cn"}, "0", "US") {
			t.Fatal("https://account.apple.com.cn must be treated as CN partition")
		}
	})

	t.Run("repairHeaders_and_repairEndpointsForOrigin", func(t *testing.T) {
		client := NewGSAClient(nil, time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Mme-Client-Info": "<MacBookAir10,1> <Mac OS X;15.4;24E248> <com.apple.AuthKit/1>"}, nil
		})
		defer client.Close()

		for _, origin := range []string{"https://account.apple.com", "https://account.apple.com.cn"} {
			optURL, optLabel, conURL, conLabel, adiURL, adiLabel := repairEndpointsForOrigin(origin)
			if optURL != origin+"/account/manage/repair/options" || optLabel != "/account/manage/repair/options" ||
				conURL != origin+"/account/manage/repair/privacy/consent" || conLabel != "/account/manage/repair/privacy/consent" ||
				adiURL != origin+"/account/manage/repair/privacy/consent/adiToAspPrivacyConsent" || adiLabel != "/account/manage/repair/privacy/consent/adiToAspPrivacyConsent" {
				t.Fatalf("repairEndpointsForOrigin(%q) mismatch: opt=%q con=%q adi=%q", origin, optURL, conURL, adiURL)
			}

			sess := &gsaRepairSession{}
			sess.setManageOrigin(origin)
			hdrs, err := client.repairHeaders(context.Background(), sess, optURL, "application/json", "application/json", "", false)
			if err != nil {
				t.Fatalf("repairHeaders(%q) error: %v", origin, err)
			}
			if hdrs["Referer"] != origin+"/" {
				t.Fatalf("repairHeaders(%q) Referer=%q want %q", origin, hdrs["Referer"], origin+"/")
			}
		}
	})
}

// B8: Cross-partition X-Apple-Requested-Partition and nativeMailHeaders normalization
func TestBatch2_CrossPartitionHeaders_AndNativeMailClientInfo(t *testing.T) {
	t.Run("applyNativeAnisetteAndDeviceHeaders_partition", func(t *testing.T) {
		// china=true overrides stale "0" or absent partition header with "1".
		for _, hdrs := range []map[string]string{
			{"X-Apple-Requested-Partition": "0"},
			{},
		} {
			req, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com.cn/setup/signin/v2/login", nil)
			applyNativeAnisetteAndDeviceHeaders(req, hdrs, "dev-1", delegateV2ClientInfoApp, true)
			if got := req.Header.Get("X-Apple-Requested-Partition"); got != "1" {
				t.Fatalf("china=true headers=%v: X-Apple-Requested-Partition=%q want 1", hdrs, got)
			}
		}
		// china=false deletes partition header even when input contains "1".
		req, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/setup/signin/v2/login", nil)
		applyNativeAnisetteAndDeviceHeaders(req, map[string]string{"X-Apple-Requested-Partition": "1"}, "dev-1", delegateV2ClientInfoApp, false)
		if got := req.Header.Get("X-Apple-Requested-Partition"); got != "" {
			t.Fatalf("china=false must delete X-Apple-Requested-Partition, got %q", got)
		}
	})

	t.Run("LoginDelegatesWithRegion_sets_partition_header_on_cn", func(t *testing.T) {
		okPlist, _ := plist.Marshal(map[string]any{
			"delegates": map[string]any{
				"com.apple.mobileme": map[string]any{
					"status": 0,
					"service-data": map[string]any{
						"dsid":   "100001",
						"tokens": map[string]any{"mmeAuthToken": "tok-cn"},
					},
				},
			},
		}, plist.XMLFormat)

		var seenCNPart, seenGlobalPart string
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Hostname(), ".icloud.com.cn") {
				seenCNPart = r.Header.Get("X-Apple-Requested-Partition")
			} else {
				seenGlobalPart = r.Header.Get("X-Apple-Requested-Partition")
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(bytes.NewReader(okPlist)),
				Request:    r,
			}, nil
		})

		if _, err := LoginDelegatesWithRegion(context.Background(), rt, 5*time.Second, "cn", map[string]string{
			"X-Apple-Requested-Partition": "0",
			"X-MMe-Client-Info":           "<MacBookAir10,1> <Mac OS X;15.4;24E248> <com.apple.AOSKit/282>",
		}, "cn@example.com", "alt-1", "pet-1"); err != nil {
			t.Fatalf("LoginDelegatesWithRegion(cn) failed: %v", err)
		}
		if seenCNPart != "1" {
			t.Fatalf("CN delegate request X-Apple-Requested-Partition=%q want 1", seenCNPart)
		}

		if _, err := LoginDelegatesWithRegion(context.Background(), rt, 5*time.Second, "global", map[string]string{
			"X-Apple-Requested-Partition": "1",
			"X-MMe-Client-Info":           "<MacBookAir10,1> <Mac OS X;15.4;24E248> <com.apple.AOSKit/282>",
		}, "us@example.com", "alt-2", "pet-2"); err != nil {
			t.Fatalf("LoginDelegatesWithRegion(global) failed: %v", err)
		}
		if seenGlobalPart != "" {
			t.Fatalf("global delegate request must clear X-Apple-Requested-Partition, got %q", seenGlobalPart)
		}
	})

	t.Run("nativeMailHeaders_normalizes_client_info_and_host_partition", func(t *testing.T) {
		session := domain.NativeSessionSecrets{
			DSID:         "100001",
			ADSID:        "000001-1234",
			MMEAuthToken: "tok-mme",
		}
		baseHeaders := map[string]string{
			"X-MMe-Client-Info":           "<MacBookAir10,1> <macOS;15.4;24E248> <com.apple.AOSKit/282>",
			"X-Apple-Requested-Partition": "0",
		}

		for _, target := range []string{
			"https://p68-setup.icloud.com.cn/setup/get_account_settings",
			"https://icloud.com.cn/foo",
			"https://account.apple.com.cn/bar",
			"https://apple.com.cn/baz",
		} {
			req, _ := http.NewRequest(http.MethodPost, target, nil)
			nativeMailHeaders(req, session, baseHeaders)
			if got := req.Header.Get("X-MMe-Client-Info"); !strings.Contains(got, "<Mac OS X;15.4;24E248>") {
				t.Fatalf("%s: X-MMe-Client-Info=%q want normalized <Mac OS X;...>", target, got)
			}
			if got := req.Header.Get("X-Apple-Requested-Partition"); got != "1" {
				t.Fatalf("%s: X-Apple-Requested-Partition=%q want 1", target, got)
			}
		}

		globalHeaders := map[string]string{
			"X-MMe-Client-Info":           "<MacBookAir10,1> <macOS;15.4;24E248> <com.apple.AOSKit/282>",
			"X-Apple-Requested-Partition": "1",
		}
		reqGlobal, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/setup/get_account_settings", nil)
		reqGlobal.Header.Set("X-Apple-Requested-Partition", "1")
		nativeMailHeaders(reqGlobal, session, globalHeaders)
		if got := reqGlobal.Header.Get("X-MMe-Client-Info"); !strings.Contains(got, "<Mac OS X;15.4;24E248>") {
			t.Fatalf("global X-MMe-Client-Info=%q want normalized <Mac OS X;...>", got)
		}
		if got := reqGlobal.Header.Get("X-Apple-Requested-Partition"); got != "" {
			t.Fatalf("global request must delete X-Apple-Requested-Partition, got %q", got)
		}

		reqNilURL := &http.Request{Header: http.Header{"X-Apple-Requested-Partition": {"1"}}}
		nativeMailHeaders(reqNilURL, session, globalHeaders)
		if got := reqNilURL.Header.Get("X-Apple-Requested-Partition"); got != "" {
			t.Fatalf("nil URL request must delete X-Apple-Requested-Partition, got %q", got)
		}
	})
}
