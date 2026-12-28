package applenative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

// [#61.2] Circle PAKE 384B fixed-width zero padding when A/B/premaster has MSB == 0x00.
func TestCirclePAKE_FixedWidth384Padding_MSBZero(t *testing.T) {
	n := circleN()
	g := big.NewInt(5)

	// Construct a requester with small secretA so publicA = 5^10 has 381 leading 0x00 bytes.
	secretA := big.NewInt(10)
	publicA := new(big.Int).Exp(g, secretA, n)
	if len(publicA.Bytes()) >= 384 {
		t.Fatalf("expected publicA shorter than 384 bytes, got %d", len(publicA.Bytes()))
	}
	paddedA := circlePad384(publicA)
	if len(paddedA) != 384 || paddedA[0] != 0x00 {
		t.Fatalf("circlePad384(publicA) must be 384 bytes starting with 0x00")
	}

	step0DER, err := asn1.Marshal(circleStep0{
		Step:    0,
		Public:  paddedA,
		Version: 1,
		UUID:    bytes.Repeat([]byte{0x11}, 16),
		Tag:     []byte("o"),
	})
	if err != nil {
		t.Fatalf("marshal step0: %v", err)
	}
	step0B64 := base64.StdEncoding.EncodeToString(step0DER)

	dsid := "123456789"
	responder, step1B64, err := NewCircleResponder(dsid, "tx-msb-zero", "idms-data", step0B64)
	if err != nil {
		t.Fatalf("NewCircleResponder failed on MSB==0x00 A: %v", err)
	}

	// Verify both sides complete the full Circle PAKE exchange with 384B zero-padded values.
	requester := &CircleClient{
		dsid:        dsid,
		transaction: "tx-msb-zero",
		secretA:     secretA,
		publicA:     publicA,
	}
	if err := requester.AcceptStep1(step1B64); err != nil {
		t.Fatalf("AcceptStep1 failed: %v", err)
	}
	step2B64, err := requester.Prove(responder.PairingCode())
	if err != nil {
		t.Fatalf("Prove failed on MSB==0x00 A: %v", err)
	}
	step3B64, err := responder.RespondStep2(step2B64, "654321")
	if err != nil {
		t.Fatalf("RespondStep2 failed on MSB==0x00 A: %v", err)
	}
	gotCode, err := requester.ReceiveStep3(step3B64)
	if err != nil {
		t.Fatalf("ReceiveStep3 failed: %v", err)
	}
	if gotCode != "654321" {
		t.Fatalf("got code %q, want 654321", gotCode)
	}

	// Explicitly construct a deterministic MSB==0x00 premaster vector and verify Prove derives the
	// key from the 384-byte zero-padded premaster rather than stripping leading zero bytes.
	salt := []byte("0123456789abcdef")
	x := new(big.Int).SetBytes(circleHash(salt, circleHash([]byte(dsid+":123456"))))
	v := new(big.Int).Exp(g, x, n)
	k := new(big.Int).SetBytes(circleHash(circlePad384(n), circlePaddedG()))
	var foundB, foundPremaster *big.Int
	for bInt := int64(1); bInt <= 4096; bInt++ {
		b := big.NewInt(bInt)
		B := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(k, v), new(big.Int).Exp(g, b, n)), n)
		if !circleValidPublicKey(B, n) {
			continue
		}
		u := new(big.Int).SetBytes(circleHash(circlePad384(publicA), circlePad384(B)))
		if u.Sign() == 0 {
			continue
		}
		av := new(big.Int).Mod(new(big.Int).Mul(publicA, new(big.Int).Exp(v, u, n)), n)
		pre := new(big.Int).Exp(av, b, n)
		if pre.Sign() > 0 && len(pre.Bytes()) < 384 {
			foundB = B
			foundPremaster = pre
			break
		}
	}
	if foundB == nil || foundPremaster == nil {
		t.Fatal("failed to construct MSB==0x00 Circle premaster vector")
	}
	c2 := &CircleClient{
		dsid:        dsid,
		transaction: "tx-premaster-msb0",
		secretA:     secretA,
		publicA:     publicA,
		salt:        salt,
		publicB:     foundB,
	}
	if _, err := c2.Prove("123456"); err != nil {
		t.Fatalf("Prove with MSB==0x00 premaster failed: %v", err)
	}
	wantKey := circleHash(circlePad384(foundPremaster))
	unpaddedKey := circleHash(foundPremaster.Bytes())
	if !bytes.Equal(c2.key, wantKey) {
		t.Fatal("CircleClient.Prove did not zero-pad premaster to 384 bytes")
	}
	if bytes.Equal(c2.key, unpaddedKey) {
		t.Fatal("test vector failed to distinguish padded vs unpadded premaster")
	}
}

// [#64.1] Verify the 6 corrected real Apple hardware ModelIdentifier <-> BoardID presets.
func TestDevicePresets_ExactModelBoardMapping(t *testing.T) {
	want := map[string]struct {
		model string
		board string
	}{
		"imac_m4_2024":        {model: "Mac16,3", board: "J624AP"},
		"mbp_14_m4_pro_2024":  {model: "Mac16,6", board: "J614sAP"},
		"mbp_16_m4_pro_2024":  {model: "Mac16,7", board: "J616sAP"},
		"mbp_14_m2_pro_2023":  {model: "Mac14,9", board: "J414sAP"},
		"imac_m3_2023":        {model: "Mac15,5", board: "J434AP"},
		"iphone_16_pro_ios18": {model: "iPhone17,1", board: "D93AP"},
	}
	for id, exp := range want {
		preset, ok := GetDevicePreset(id)
		if !ok {
			t.Fatalf("missing preset %q", id)
		}
		if preset.HardwareProfile.ModelIdentifier != exp.model {
			t.Fatalf("%s: ModelIdentifier=%q want %q", id, preset.HardwareProfile.ModelIdentifier, exp.model)
		}
		if preset.HardwareProfile.BoardID != exp.board {
			t.Fatalf("%s: BoardID=%q want %q", id, preset.HardwareProfile.BoardID, exp.board)
		}
	}
	// Ensure no preset in the entire catalog has an empty ModelIdentifier/BoardID or duplicate ID.
	seen := make(map[string]bool)
	for _, p := range ListDevicePresets() {
		if seen[p.ID] {
			t.Fatalf("duplicate preset id %q", p.ID)
		}
		seen[p.ID] = true
		if p.HardwareProfile.ModelIdentifier == "" || p.HardwareProfile.BoardID == "" {
			t.Fatalf("preset %q has empty ModelIdentifier or BoardID", p.ID)
		}
	}
}

// [#64.2/.3/.4] Native daemon UA/MD-LU consistency, stripped browser/web headers, ADSID GS-Token, and per-request fresh OTP.
func TestDaemonHeaders_ADSIDToken_AndFreshPerRequestOTP(t *testing.T) {
	t.Run("delegate UA tracks device OS and MD-LU matches AnisetteDevice", func(t *testing.T) {
		ua15 := delegateHelperUserAgent("<Mac16,1> <macOS;15.4.1;24E263> <com.apple.AuthKit/1>", nil, "24E263")
		if strings.Contains(ua15, "Darwin/22.5.0") {
			t.Fatalf("delegateHelperUserAgent still contains hardcoded Darwin/22.5.0: %q", ua15)
		}
		if !strings.Contains(ua15, "Darwin/24.4.0") {
			t.Fatalf("expected macOS 15.4.1 -> Darwin/24.4.0, got %q", ua15)
		}
		ua14 := delegateHelperUserAgent("<Mac15,12> <macOS;14.7.4;23H420> <com.apple.AuthKit/1>", nil, "23H420")
		if !strings.Contains(ua14, "Darwin/23.6.0") {
			t.Fatalf("expected macOS 14.7.4 -> Darwin/23.6.0, got %q", ua14)
		}

		uuidStr := "550e8400-e29b-41d4-a716-446655440000"
		rawID, _ := hex.DecodeString("550e8400e29b41d4a716446655440000")
		dev := AnisetteDevice{Identifier: rawID}
		req, _ := http.NewRequest(http.MethodPost, "https://setup.icloud.com/setup/mac/loginDelegates", nil)
		applyAlignedNACPlatformUUID(req, uuidStr)
		if got, want := req.Header.Get("X-Apple-I-MD-LU"), dev.mdlu(); got != want {
			t.Fatalf("delegate X-Apple-I-MD-LU=%q != AnisetteDevice.mdlu()=%q", got, want)
		}
	})

	t.Run("native mail removes Origin/Referer and setupActionURL omits web clientBuildNumber", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, "https://p01-mailws.icloud.com/v2/hme/list", nil)
		req.Header.Set("Origin", "https://www.icloud.com")
		req.Header.Set("Referer", "https://www.icloud.com/")
		nativeMailHeaders(req, domain.NativeSessionSecrets{
			DSID:         "100001",
			MMEAuthToken: "mme-tok",
		}, map[string]string{
			"X-Apple-I-MD":    "otp-1",
			"X-MMe-Device-Id": "DEV-UUID-1234",
		})
		if req.Header.Get("Origin") != "" || req.Header.Get("Referer") != "" {
			t.Fatalf("native MME request must not carry browser Origin/Referer: origin=%q referer=%q", req.Header.Get("Origin"), req.Header.Get("Referer"))
		}

		setupClient := &ICloudMailSetupClient{
			session: domain.NativeSessionSecrets{DSID: "100001"},
			headers: map[string]string{"X-MMe-Device-Id": "DEV-UUID-1234"},
		}
		gotURL := setupClient.setupActionURL("https://setup.icloud.com", "/setup/ws/1/accountLogin")
		u, err := url.Parse(gotURL)
		if err != nil {
			t.Fatalf("parse setupActionURL: %v", err)
		}
		q := u.Query()
		if q.Get("clientBuildNumber") != "" || q.Get("clientMasteringNumber") != "" || q.Get("clientId") != "" {
			t.Fatalf("native setupActionURL leaked web build params or hardware clientId: %s", gotURL)
		}
		if q.Get("dsid") != "100001" {
			t.Fatalf("expected dsid=100001, got %q", q.Get("dsid"))
		}
	})

	t.Run("family GS-Token prefers ADSID and every request/concurrent call gets fresh OTP", func(t *testing.T) {
		var mu sync.Mutex
		seenOTPs := make([]string, 0, 8)
		seenGSTokens := make([]string, 0, 8)
		seenFamilyGSTokens := make([]string, 0, 8)
		var otpSeq atomic.Int32

		creds := familyTestCreds("org@example.com", "100001")
		creds.ADSID = "000100-01-adsid-canonical"
		creds.FamilyToken = "fam-gs-tok"
		creds.AnisetteHeaders = map[string]string{
			"X-Apple-I-MD":       "stale-initial-otp",
			"X-Apple-I-MD-M":     "machine-id",
			"X-Apple-I-MD-RINFO": "17106176",
			"X-MMe-Device-Id":    "DEV-1",
		}

		client := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/configurations/init" {
				mu.Lock()
				seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
				seenGSTokens = append(seenGSTokens, r.Header.Get("X-Apple-GS-Token"))
				seenFamilyGSTokens = append(seenFamilyGSTokens, r.Header.Get("X-Apple-Family-GS-Token"))
				mu.Unlock()
			}
			switch r.URL.Path {
			case "/configurations/init":
				bag := testURLBag()
				urls := bag["urls"].(map[string]any)
				urls["acceptFamilyInvitation"] = "https://setup.icloud.com/setup/family/acceptFamilyInvitation"
				writeJSON(t, w, http.StatusOK, bag)
			case "/setup/family/getFamilyDetails":
				writeJSON(t, w, http.StatusOK, map[string]any{
					"is-member-of-family": true,
					"family-id":           "fam-123",
					"family-members": []any{
						map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true, "member-is-child-account": false},
					},
				})
			case "/setup/family/v2/macos/storage":
				writeJSON(t, w, http.StatusOK, testStoragePayload(true, true, true))
			case "/setup/family/getFamilySubscriptions":
				writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		})
		client.RefreshAnisette = func(context.Context) (map[string]string, error) {
			n := otpSeq.Add(1)
			return map[string]string{
				"X-Apple-I-MD":       fmt.Sprintf("fresh-otp-%d", n),
				"X-Apple-I-MD-M":     "machine-id",
				"X-Apple-I-MD-RINFO": "17106176",
			}, nil
		}

		if _, err := client.FetchFamily(context.Background(), creds); err != nil {
			t.Fatalf("FetchFamily failed: %v", err)
		}
		if len(seenOTPs) != 3 {
			t.Fatalf("expected 3 authenticated family requests (details + storage + subs), got %d (%v)", len(seenOTPs), seenOTPs)
		}
		uniq := make(map[string]bool)
		for _, otp := range seenOTPs {
			if otp == "" || otp == "stale-initial-otp" {
				t.Fatalf("request used empty or stale OTP: %q", otp)
			}
			if uniq[otp] {
				t.Fatalf("OTP replayed across family requests: %v", seenOTPs)
			}
			uniq[otp] = true
		}
		wantICloudToken := base64.StdEncoding.EncodeToString([]byte(creds.DSID + ":" + creds.ICloudToken))
		wantFamilyToken := base64.StdEncoding.EncodeToString([]byte(creds.DSID + ":" + creds.FamilyToken))
		for _, tok := range seenGSTokens {
			if tok != wantICloudToken {
				t.Fatalf("X-Apple-GS-Token=%q, want DSID-based token %q", tok, wantICloudToken)
			}
		}
		for _, tok := range seenFamilyGSTokens {
			if tok != wantFamilyToken {
				t.Fatalf("X-Apple-Family-GS-Token=%q, want DSID-based token %q", tok, wantFamilyToken)
			}
		}
	})
}

// [#62.2] .icloud.com.cn must never fall back to setup.icloud.com carrying CN MME credentials.
func TestICloudMailSetup_CNPartitionNeverFallsBackToGlobal(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusNotImplemented} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			var hosts []string
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hosts = append(hosts, r.URL.Hostname())
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"cn_rejected"}`)),
					Request:    r,
				}, nil
			})
			client := NewICloudMailSetupClient(rt, 5*time.Second, domain.NativeSessionSecrets{
				DSID:         "100001",
				ADSID:        "000100-01-cn-adsid",
				MMEAuthToken: "cn-mme-secret",
			}, map[string]string{
				"X-Apple-Requested-Partition": "CN",
				"X-Apple-I-MD":                "otp-cn",
			})
			_, _, gotStatus, _, err := client.doRequestSpec(context.Background(), http.MethodGet, "https://setup.icloud.com.cn/setup/ws/1/accountLogin", nil, nativeSetupRequestSpec{})
			if status == http.StatusUnauthorized {
				if !errors.Is(err, ErrNativeSessionExpired) {
					t.Fatalf("status 401 on CN must return ErrNativeSessionExpired without global fallback, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("doRequestSpec unexpected error for status %d: %v", status, err)
			}
			if gotStatus != status {
				t.Fatalf("expected status %d, got %d", status, gotStatus)
			}
			if len(hosts) != 1 || hosts[0] != "setup.icloud.com.cn" {
				t.Fatalf("CN request must never fall back to global setup.icloud.com; hosts=%v", hosts)
			}
		})
	}
}

// [#60.3 & #69.3] StoreHTTPTransport passes upstream_proxy_url & account_key, and allows finance-app.itunes.apple.com.
func TestStoreHTTPTransport_DoubleHopAccountKeyAndFinanceAppAllowlist(t *testing.T) {
	var captured struct {
		Method           string `json:"method"`
		URL              string `json:"url"`
		ProxyURL         string `json:"proxy_url"`
		UpstreamProxyURL string `json:"upstream_proxy_url"`
		AccountKey       string `json:"account_key"`
		DirectEgress     bool   `json:"direct_egress"`
	}
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/store/http" {
			t.Fatalf("unexpected sidecar path %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
			t.Fatalf("decode sidecar request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":   200,
			"proto":    "HTTP/1.1",
			"headers":  map[string][]string{"Content-Type": {"text/html"}},
			"body_b64": base64.StdEncoding.EncodeToString([]byte("<html>ok</html>")),
		})
	}))
	defer sidecarSrv.Close()

	sidecar := &DeviceSidecarClient{
		baseURL: sidecarSrv.URL,
		client:  sidecarSrv.Client(),
		timeout: 5 * time.Second,
	}
	tr := sidecar.StoreHTTPTransportWithOptions(StoreHTTPTransportOptions{
		ProxyURL:         "socks5://127.0.0.1:1080",
		UpstreamProxyURL: "http://upstream.proxy.local:8080",
		AccountKey:       "acct-42",
		Timeout:          5 * time.Second,
	})
	req, _ := http.NewRequest(http.MethodGet, "https://finance-app.itunes.apple.com/redeem/landing", nil)
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip to finance-app.itunes.apple.com failed: %v", err)
	}
	_ = resp.Body.Close()

	if captured.ProxyURL != "socks5://127.0.0.1:1080" ||
		captured.UpstreamProxyURL != "http://upstream.proxy.local:8080" ||
		captured.AccountKey != "acct-42" {
		t.Fatalf("sidecar /v1/store/http missing double-hop/account fields: %+v", captured)
	}

	// Verify legacy StoreHTTPTransport inherits UpstreamProxyURL from deviceOptions.
	captured = struct {
		Method           string `json:"method"`
		URL              string `json:"url"`
		ProxyURL         string `json:"proxy_url"`
		UpstreamProxyURL string `json:"upstream_proxy_url"`
		AccountKey       string `json:"account_key"`
		DirectEgress     bool   `json:"direct_egress"`
	}{}
	legacyRT := sidecar.WithDeviceOptions(SidecarDeviceOptions{
		UpstreamProxyURL: "socks5://inherited.local:1081",
	}).StoreHTTPTransport("http://hop1.local:8000", 5*time.Second)
	req2, _ := http.NewRequest(http.MethodPost, "https://finance-app.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv", strings.NewReader("{}"))
	resp2, err := legacyRT.RoundTrip(req2)
	if err != nil {
		t.Fatalf("legacy RoundTrip failed: %v", err)
	}
	_ = resp2.Body.Close()
	if captured.UpstreamProxyURL != "socks5://inherited.local:1081" {
		t.Fatalf("legacy StoreHTTPTransport failed to inherit UpstreamProxyURL: %+v", captured)
	}

	// Verify finance-app path allowlist rejects traversal and unrelated paths.
	for _, badURL := range []string{
		"https://finance-app.itunes.apple.com/redeem/../admin",
		"https://finance-app.itunes.apple.com/arbitrary/path",
		"https://evil.itunes.apple.com/redeem/landing",
	} {
		u, _ := url.Parse(badURL)
		if validStoreHTTPURL(u) {
			t.Fatalf("validStoreHTTPURL must reject %q", badURL)
		}
	}
}

// [#68.3] Native HME HTTP 403 must NOT map to ErrNativeSessionExpired.
func TestNativeHME_HTTP403NotMappedToSessionExpired(t *testing.T) {
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"success":false,"error":{"errorCode":"403","errorMessage":"Forbidden"}}`)),
			Request:    r,
		}, nil
	})
	hme := NewHMEClient(rt, 5*time.Second, domain.NativeSessionSecrets{
		DSID:         "100001",
		ADSID:        "000100-01-hme-adsid",
		MMEAuthToken: "mme-tok",
	}, map[string]string{"X-Apple-I-MD": "otp-1"})
	hme.settings.loaded = true
	hme.settings.cache["premiumMailSettingsURL"] = "https://p01-maildomainws.icloud.com"

	_, err := hme.ListAliases(context.Background())
	if err == nil {
		t.Fatal("expected error for HTTP 403")
	}
	if errors.Is(err, ErrNativeSessionExpired) {
		t.Fatalf("HTTP 403 must not map to ErrNativeSessionExpired: %v", err)
	}
	var appleErr *apple.Error
	if !errors.As(err, &appleErr) || appleErr.Kind != apple.ErrService {
		t.Fatalf("expected apple.ErrService for HTTP 403, got %v", err)
	}
	if appleErr.AccountAction == nil || appleErr.AccountAction.Reason != "forbidden" {
		t.Fatalf("expected forbidden reason, got %+v", appleErr.AccountAction)
	}

	// Contrast: maildomainws HTTP 401 maps to apple.ErrHMEAuthentication (not ErrNativeSessionExpired)
	// so maildomainws rejection never forces full native device session recovery.
	err401 := parseNativeHMEError(http.StatusUnauthorized, []byte(`{"success":false,"error":{"errorCode":"401"}}`))
	if !errors.Is(err401, apple.ErrHMEAuthentication) || errors.Is(err401, ErrNativeSessionExpired) {
		t.Fatalf("maildomainws HTTP 401 must map to apple.ErrHMEAuthentication without ErrNativeSessionExpired, got %v", err401)
	}
}

// [#69.1/.2/.3] Multi-currency gift card & iCloud+ plans, errorNumber sanitization, and SubmitURL allowlist.
func TestGiftCardAndICloudPlus_MultiCurrencyErrorSanitizationAndSubmitURL(t *testing.T) {
	t.Run("zero-decimal and three-decimal gift card amounts parse accurately", func(t *testing.T) {
		cases := []struct {
			currency string
			credit   string
			balance  string
			wantCred int64
		}{
			{"JPY", "¥1,000", "¥3,000", 1_000_000},
			{"KRW", "₩1,000,000", "₩2,500,000", 1_000_000_000},
			{"VND", "₫500,000", "₫1,000,000", 500_000_000},
			{"CLP", "$10.000", "$20.000", 10_000_000},
			{"ISK", "1,000 kr", "5,000 kr", 1_000_000},
			{"TWD", "NT$1,000", "NT$2,000", 1_000_000},
			{"KWD", "KWD 1.250", "KWD 5.500", 1_250},
			{"BHD", "BHD 2.005", "BHD 4.010", 2_005},
			{"OMR", "OMR 0.750", "OMR 1.500", 750},
			{"JOD", "JOD 3.125", "JOD 6.250", 3_125},
			{"TND", "TND 10.500", "TND 20.000", 10_500},
		}
		for _, tc := range cases {
			doc := map[string]any{
				"status":         0,
				"currency":       tc.currency,
				"creditDisplay":  tc.credit,
				"balanceDisplay": tc.balance,
			}
			res, err := classifyGiftCardRedeemDocument(doc, tc.currency)
			if err != nil {
				t.Fatalf("%s (%s): classifyGiftCardRedeemDocument failed: %v", tc.currency, tc.credit, err)
			}
			if res.Outcome != "completed" {
				t.Fatalf("%s: outcome=%q want completed", tc.currency, res.Outcome)
			}
			got, ok := giftCardMoney(tc.credit, tc.currency)
			if !ok || got != tc.wantCred {
				t.Fatalf("%s (%s): got %d (ok=%v), want %d", tc.currency, tc.credit, got, ok, tc.wantCred)
			}
		}
	})

	t.Run("ParseStorefrontPlans converts 0/2/3 minor-digit currencies via 10^(3-minorDigits)", func(t *testing.T) {
		buildHTML := func(cc string, priceMillis int64) []byte {
			return []byte(fmt.Sprintf(
				`<html><a href="https://buy.itunes.apple.com%s?cc=%s&offerName=%s&price=%d&storagePlanInBytes=%d&salableAdamId=%d">50GB</a></html>`,
				storeBuyPath, cc, Offer50GB, priceMillis, Bytes50GB, StoreProductID,
			))
		}
		// JPY (0 decimals): ¥150 => 150000 thousandths => PriceMinor=150, display="JPY 150"
		jpyPlans, err := ParseStorefrontPlans(buildHTML("JP", 150000))
		if err != nil || len(jpyPlans.Items) != 1 {
			t.Fatalf("JPY ParseStorefrontPlans failed: plans=%+v err=%v", jpyPlans, err)
		}
		if p := jpyPlans.Items[0]; p.PriceMinor != 150 || p.PriceDisplay != "JPY 150" || !p.SupportedForPurchase {
			t.Fatalf("unexpected JPY plan: %+v", p)
		}

		// KWD (3 decimals): 0.295 KWD => 295 thousandths => PriceMinor=295, display="KWD 0.295"
		kwdPlans, err := ParseStorefrontPlans(buildHTML("KW", 295))
		if err != nil || len(kwdPlans.Items) != 1 {
			t.Fatalf("KWD ParseStorefrontPlans failed: plans=%+v err=%v", kwdPlans, err)
		}
		if p := kwdPlans.Items[0]; p.PriceMinor != 295 || p.PriceDisplay != "KWD 0.295" || !p.SupportedForPurchase {
			t.Fatalf("unexpected KWD plan: %+v", p)
		}

		// USD (2 decimals): $0.99 => 990 thousandths => PriceMinor=99, display="USD 0.99"
		usdPlans, err := ParseStorefrontPlans(buildHTML("US", 990))
		if err != nil || len(usdPlans.Items) != 1 {
			t.Fatalf("USD ParseStorefrontPlans failed: plans=%+v err=%v", usdPlans, err)
		}
		if p := usdPlans.Items[0]; p.PriceMinor != 99 || p.PriceDisplay != "USD 0.99" || !p.SupportedForPurchase {
			t.Fatalf("unexpected USD plan: %+v", p)
		}
	})

	t.Run("giftCardErrorNumber sanitizes raw upstream text and ValidGiftCardSubmitURL enforces host+path allowlist", func(t *testing.T) {
		if got := giftCardErrorNumber(map[string]any{"errorNumber": "-50"}); got != "-50" {
			t.Fatalf("expected clean code -50, got %q", got)
		}
		rawPII := "MZFinance error for alice@example.com: card already redeemed on 2026-01-01"
		gotSanitized := giftCardErrorNumber(map[string]any{"errorNumber": rawPII})
		if gotSanitized != "upstream_error" || strings.Contains(gotSanitized, "alice@example.com") {
			t.Fatalf("expected sanitized upstream_error without PII, got %q", gotSanitized)
		}

		goodURLs := []string{
			"https://finance-app.itunes.apple.com/redeem",
			"https://finance-app.itunes.apple.com/redeem/submit",
			"https://finance-app.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv",
			"https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv",
			"https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv",
		}
		for _, u := range goodURLs {
			if !ValidGiftCardSubmitURL(u) {
				t.Fatalf("ValidGiftCardSubmitURL must allow %q", u)
			}
		}
		badURLs := []string{
			"https://www.apple.com/redeem",
			"https://gsa.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv",
			"https://buy.itunes.apple.com/arbitrary",
			"https://finance-app.itunes.apple.com/account/profile",
			"https://finance-app.itunes.apple.com/redeem/../evil",
		}
		for _, u := range badURLs {
			if ValidGiftCardSubmitURL(u) {
				t.Fatalf("ValidGiftCardSubmitURL must reject %q", u)
			}
		}
	})
}

// [#75.1 & #82.1 & #84.3] Accept-Language consistency, cpd whitelist, keep-alive, TLS session ticket isolation, AES error check.
func TestGSAAndTransport_SecurityAndStability(t *testing.T) {
	t.Run("Accept-Language normalized across GSA/2FA/Device and cpd whitelist blocks header injection", func(t *testing.T) {
		var seenLang string
		var seenCPD map[string]any
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenLang = r.Header.Get("Accept-Language")
			raw, _ := io.ReadAll(r.Body)
			var reqDoc map[string]any
			_, _ = plist.Unmarshal(raw, &reqDoc)
			if reqMap, ok := reqDoc["Request"].(map[string]any); ok {
				if cpd, ok := reqMap["cpd"].(map[string]any); ok {
					seenCPD = cpd
				}
			}
			respPlist, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{"Status": map[string]any{"ec": int64(0)}},
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(respPlist)),
				Request:    r,
			}, nil
		})
		gsa := NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{
				"X-Apple-I-MD":        "otp-1",
				"X-Apple-I-MD-M":      "mid-1",
				"X-Apple-I-MD-RINFO":  "17106176",
				"X-MMe-Device-Id":     "DEV-1",
				"X-Injected-Header":   "evil-value",
				"X-Apple-Store-Front": "143465-19,29",
				"Accept-Language":     "zh-cn",
				"X-Apple-I-Locale":    "zh_CN",
				"X-Apple-I-Country":   "CN",
			}, nil
		})
		gsa.country = "CN"

		if _, _, err := gsa.grandSlam(context.Background(), map[string]any{"o": "init", "u": "u@example.com"}); err != nil {
			t.Fatalf("grandSlam init failed: %v", err)
		}
		if seenLang == "" || strings.Contains(seenLang, "zh-cn") || !strings.HasPrefix(seenLang, "zh-CN") {
			t.Fatalf("grandSlam Accept-Language not normalized: %q", seenLang)
		}
		if _, leaked := seenCPD["X-Injected-Header"]; leaked {
			t.Fatalf("cpd allowed injected header: %+v", seenCPD)
		}
		if _, leaked := seenCPD["X-Apple-Store-Front"]; leaked {
			t.Fatalf("cpd leaked non-AuthKit header X-Apple-Store-Front: %+v", seenCPD)
		}
		if _, leaked := seenCPD["Accept-Language"]; leaked {
			t.Fatalf("cpd leaked Accept-Language into plist cpd: %+v", seenCPD)
		}
		if seenCPD["X-Apple-I-MD"] != "otp-1" {
			t.Fatalf("cpd dropped allowlisted X-Apple-I-MD: %+v", seenCPD)
		}

		tfHeaders, err := gsa.twoFactorHeaders(context.Background(), &GSALogin{DSID: "100001", ADSID: "adsid-1", idms: "tok"})
		if err != nil {
			t.Fatalf("twoFactorHeaders failed: %v", err)
		}
		if lang := tfHeaders["Accept-Language"]; strings.Contains(lang, "zh-cn") || !strings.HasPrefix(lang, "zh-CN") {
			t.Fatalf("twoFactorHeaders Accept-Language not normalized: %q", lang)
		}

		devReq, _ := http.NewRequest(http.MethodGet, "https://gsa.apple.com/auth/verify/trusteddevice", nil)
		gsa.applyAuthKitDeviceHeaders(devReq, map[string]string{"X-Apple-I-Locale": "zh_CN", "X-Apple-I-Country": "CN"})
		if lang := devReq.Header.Get("Accept-Language"); strings.Contains(lang, "zh-cn") || !strings.HasPrefix(lang, "zh-CN") {
			t.Fatalf("applyAuthKitDeviceHeaders Accept-Language not normalized: %q", lang)
		}
	})

	t.Run("gsa_device preserves keep-alive (req.Close == false)", func(t *testing.T) {
		var sawClose bool
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sawClose = r.Close
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"manageDevices":{"devices":[]}}`)),
				Request:    r,
			}, nil
		})
		gsa := NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-1", "X-Apple-I-MD-M": "mid-1"}, nil
		})
		if _, err := gsa.ListAccountDevices(context.Background(), "adsid-1", "id-tok-1"); err != nil {
			t.Fatalf("ListAccountDevices failed: %v", err)
		}
		if sawClose {
			t.Fatal("ListAccountDevices must not force req.Close = true")
		}
	})

	t.Run("ForceHTTP1Transport isolates per-transport TLS session cache and disables for singleUse", func(t *testing.T) {
		baseCache := tls.NewLRUClientSessionCache(4)
		for _, tc := range []struct {
			name string
			base *http.Transport
		}{
			{"nil base", nil},
			{"custom base with cache", &http.Transport{TLSClientConfig: &tls.Config{ClientSessionCache: baseCache}}},
		} {
			rt := ForceHTTP1Transport(tc.base, false)
			tr, ok := rt.(*http.Transport)
			if !ok {
				t.Fatalf("%s: expected *http.Transport, got %T", tc.name, rt)
			}
			if tr.TLSClientConfig == nil || tr.TLSClientConfig.SessionTicketsDisabled || tr.TLSClientConfig.ClientSessionCache == nil {
				t.Fatalf("%s: pooled HTTP/1.1 transport must enable an isolated TLS session cache: %+v", tc.name, tr.TLSClientConfig)
			}
			if tr.TLSClientConfig.ClientSessionCache == baseCache {
				t.Fatalf("%s: cloned transport must never share caller's ClientSessionCache", tc.name)
			}

			singleRT := ForceHTTP1Transport(tc.base, true)
			singleTr, ok := singleRT.(*http.Transport)
			if !ok {
				t.Fatalf("%s singleUse: expected *http.Transport, got %T", tc.name, singleRT)
			}
			if singleTr.TLSClientConfig == nil || !singleTr.TLSClientConfig.SessionTicketsDisabled || singleTr.TLSClientConfig.ClientSessionCache != nil {
				t.Fatalf("%s singleUse: TLS session ticket isolation missing: %+v", tc.name, singleTr.TLSClientConfig)
			}
		}
	})

	t.Run("fetchTokens checks AES/GCM errors instead of panicking on malformed et box", func(t *testing.T) {
		key32 := sha256.Sum256([]byte("test-session-key"))
		gsa := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			// Valid "XYZ" prefix + 32+ bytes triggers aes.NewCipher + NewGCMWithNonceSize path.
			et := append([]byte("XYZ"), bytes.Repeat([]byte{0x41}, 48)...)
			respPlist, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0)},
					"et":     et,
				},
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/x-xml-plist"}},
				Body:       io.NopCloser(bytes.NewReader(respPlist)),
				Request:    r,
			}, nil
		}), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-1"}, nil
		})
		state := &GSALogin{
			DSID:   "100001",
			ADSID:  "adsid-1",
			idms:   "id-tok",
			key:    key32[:],
			ticket: []byte("ticket-1"),
			Tokens: map[string]string{},
		}
		err := gsa.fetchTokens(context.Background(), state, "com.apple.gs.icloud.auth")
		if err == nil {
			t.Fatal("expected error for forged/corrupt et token payload")
		}
	})
}

// [#28 P10-05/06/08 & #50 P10-04] Non-idempotent replay guards, Store 2FA/password retry cap, Family no-fake-success, GSA privacy consent gate.
func TestReplayProtectionFakeSuccessAndPrivacyConsentBoundary(t *testing.T) {
	t.Run("grandSlam never retries one-shot complete or apptokens on 503/204", func(t *testing.T) {
		for _, op := range []string{"complete", "apptokens"} {
			var calls atomic.Int32
			gsa := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}), 5*time.Second, func(context.Context) (map[string]string, error) {
				return map[string]string{"X-Apple-I-MD": "otp-1"}, nil
			})
			_, _, err := gsa.grandSlam(context.Background(), map[string]any{"o": op})
			if err == nil {
				t.Fatalf("op=%s expected error on 503", op)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("op=%s must not blindly retry after send: got %d calls", op, got)
			}
		}
	})

	t.Run("StoreClient.Authenticate never retries 6-digit 2FA and caps password dial retries at 2", func(t *testing.T) {
		guid := "001122334455"
		// 1) 6-digit 2FA code with dial failure + MaxRetryAttempts=32 must execute exactly 1 call.
		var twoFACalls atomic.Int32
		c2fa := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			twoFACalls.Add(1)
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("dial failed")}
		}), 5*time.Second)
		c2fa.MaxRetryAttempts = 32
		c2fa.retryBackoff = func(int) time.Duration { return 0 }
		if _, err := c2fa.Authenticate(context.Background(), "u@example.com", guid, []byte("pw"), []byte("123456")); err == nil {
			t.Fatal("expected error for 2FA dial failure")
		}
		if got := twoFACalls.Load(); got != 1 {
			t.Fatalf("6-digit 2FA must never auto-retry: got %d calls", got)
		}

		// 2) Password dial failure with MaxRetryAttempts=32 must be capped at 2 calls (never 32).
		var pwDialCalls atomic.Int32
		cPwDial := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			pwDialCalls.Add(1)
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("dial failed")}
		}), 5*time.Second)
		cPwDial.MaxRetryAttempts = 32
		cPwDial.retryBackoff = func(int) time.Duration { return 0 }
		if _, err := cPwDial.Authenticate(context.Background(), "u@example.com", guid, []byte("pw"), nil); err == nil {
			t.Fatal("expected error for password dial failure")
		}
		if got := pwDialCalls.Load(); got != 2 {
			t.Fatalf("password dial retry must cap at 2 even when MaxRetryAttempts=32, got %d", got)
		}

		// 3) Origin HTTP 503 after send stops immediately at 1 call; pure edge 503 caps at storeAuthMaxSends.
		var pwOrigin503Calls atomic.Int32
		cPwOrigin503 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			pwOrigin503Calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header: http.Header{
					"Content-Type":             {"text/plain"},
					"Apple-Originating-System": {"MZFinance"},
				},
				Body:    io.NopCloser(strings.NewReader("origin unavailable")),
				Request: r,
			}, nil
		}), 5*time.Second)
		cPwOrigin503.MaxRetryAttempts = 32
		cPwOrigin503.retryBackoff = func(int) time.Duration { return 0 }
		cPwOrigin503.edgeShieldBackoff = func(int) time.Duration { return 0 }
		if _, err := cPwOrigin503.Authenticate(context.Background(), "u@example.com", guid, []byte("pw"), nil); err == nil {
			t.Fatal("expected error on origin HTTP 503")
		}
		if got := pwOrigin503Calls.Load(); got != 1 {
			t.Fatalf("origin HTTP 503 after send must not replay password: got %d calls", got)
		}

		var pwEdge503Calls atomic.Int32
		cPwEdge503 := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			pwEdge503Calls.Add(1)
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": {"text/plain"}},
				Body:       io.NopCloser(strings.NewReader("edge unavailable")),
				Request:    r,
			}, nil
		}), 5*time.Second)
		cPwEdge503.MaxRetryAttempts = 32
		cPwEdge503.retryBackoff = func(int) time.Duration { return 0 }
		cPwEdge503.edgeShieldBackoff = func(int) time.Duration { return 0 }
		if _, err := cPwEdge503.Authenticate(context.Background(), "u@example.com", guid, []byte("pw"), nil); err == nil {
			t.Fatal("expected error on pure edge HTTP 503")
		}
		if got := pwEdge503Calls.Load(); got != storeAuthMaxSends {
			t.Fatalf("pure edge HTTP 503 must be capped at %d sends even when MaxRetryAttempts=32: got %d calls", storeAuthMaxSends, got)
		}
	})

	t.Run("FamilyClient storage and accept-invitation return ErrFamilyWriteUnconfirmed when unconfirmed", func(t *testing.T) {
		orgCreds := familyTestCreds("org@example.com", "100001")
		storageClient := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/configurations/init":
				bag := testURLBag()
				urls := bag["urls"].(map[string]any)
				urls["acceptFamilyInvitation"] = "https://setup.icloud.com/setup/family/acceptFamilyInvitation"
				writeJSON(t, w, http.StatusOK, bag)
			case "/setup/family/getFamilyDetails":
				writeJSON(t, w, http.StatusOK, map[string]any{
					"is-member-of-family": true,
					"family-id":           "fam-1",
					"family-members": []any{
						map[string]any{"member-dsid": "100001", "member-apple-id": "org@example.com", "member-is-organizer": true, "is-me": true},
					},
				})
			case "/setup/family/v2/macos/updateStorage":
				writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
			case "/setup/family/v2/macos/storage":
				// Never flips to enabled=true.
				writeJSON(t, w, http.StatusOK, testStoragePayload(false, false, false))
			case "/setup/family/getFamilySubscriptions":
				writeJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		})
		if _, err := storageClient.ShareICloudStorage(context.Background(), orgCreds); !errors.Is(err, ErrFamilyWriteUnconfirmed) {
			t.Fatalf("ShareICloudStorage must return ErrFamilyWriteUnconfirmed when read never confirms, got %v", err)
		}

		memCreds := familyTestCreds("mem@example.com", "200002")
		inviteClient := newFamilyTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/configurations/init":
				bag := testURLBag()
				urls := bag["urls"].(map[string]any)
				urls["acceptFamilyInvitation"] = "https://setup.icloud.com/setup/family/acceptFamilyInvitation"
				writeJSON(t, w, http.StatusOK, bag)
			case "/setup/family/acceptFamilyInvitation":
				writeJSON(t, w, http.StatusOK, map[string]any{"status": 0})
			case "/setup/family/getFamilyDetails":
				// Read never reflects joined family.
				writeJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
			default:
				t.Fatalf("unexpected path: %s", r.URL.Path)
			}
		})
		_, err := inviteClient.AcceptFamilyInvitation(context.Background(), memCreds, func() ([]byte, error) {
			return []byte("INVITE-CODE-1"), nil
		}, nil)
		if !errors.Is(err, ErrFamilyWriteUnconfirmed) {
			t.Fatalf("AcceptFamilyInvitation must return ErrFamilyWriteUnconfirmed when roster never confirms, got %v", err)
		}
	})

	t.Run("gsa_repair requires explicit bool/enum and blocks silent privacy POST without opt-in", func(t *testing.T) {
		// Free-text mentioning "gcbd" or "privacy" must NOT match.
		freeTextBody := []byte(`{"message":"Notice about gcbd privacy policy updates","status":"ok"}`)
		if _, _, ok := parseGSAPrivacyConsentPlan(freeTextBody, "", true); ok {
			t.Fatal("parseGSAPrivacyConsentPlan must not match free-text gcbd/privacy strings")
		}

		// Explicit structured bool/enum matches.
		explicitBody := []byte(`{"repairType":"privacyConsent","privacyConsentRequired":true}`)
		plan, _, ok := parseGSAPrivacyConsentPlan(explicitBody, "", false)
		if !ok || plan.RepairType == "" {
			t.Fatalf("expected explicit privacy consent plan, got ok=%v plan=%+v", ok, plan)
		}

		// Default GSAClient (AllowAutoPrivacyConsent == false) must NEVER silently POST consent.
		var postCount atomic.Int32
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodPost {
				postCount.Add(1)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(explicitBody)),
				Request:    r,
			}, nil
		})
		gsa := NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp-1", "X-Apple-I-MD-M": "mid-1"}, nil
		})
		if gsa.AllowAutoPrivacyConsent {
			t.Fatal("AllowAutoPrivacyConsent must default to false")
		}
		err := gsa.completeAccountRepair(context.Background(), &GSALogin{
			DSID:  "100001",
			ADSID: "adsid-1",
			idms:  "id-tok",
		}, http.Header{}, gsaRepairMode{})
		if !errors.Is(err, ErrAccountRepairRequired) {
			t.Fatalf("expected ErrAccountRepairRequired when AllowAutoPrivacyConsent is false, got %v", err)
		}
		if postCount.Load() != 0 {
			t.Fatalf("completeAccountRepair silently POSTed privacy consent without opt-in: posts=%d", postCount.Load())
		}
	})
}

func TestGiftCardZeroDecimalTrailingZerosAndMalformedReject(t *testing.T) {
	t.Run("accepts_zero_decimal_currencies_with_all_zero_fraction_suffix", func(t *testing.T) {
		validCases := []struct {
			name     string
			text     string
			currency string
			want     int64
		}{
			{name: "twd_plain_two_zeros", text: "NT$150.00", currency: "TWD", want: 150000},
			{name: "twd_grouped_two_zeros", text: "NT$1,000.00", currency: "TWD", want: 1000000},
			{name: "twd_plain_one_zero", text: "NT$150.0", currency: "TWD", want: 150000},
			{name: "twd_dollar_symbol_grouped", text: "$1,000.00", currency: "TWD", want: 1000000},
			{name: "jpy_plain_two_zeros", text: "¥150.00", currency: "JPY", want: 150000},
			{name: "jpy_grouped_two_zeros", text: "¥1,000.00", currency: "JPY", want: 1000000},
			{name: "krw_grouped_two_zeros", text: "₩1,000.00", currency: "KRW", want: 1000000},
			{name: "krw_multi_group_two_zeros", text: "₩1,000,000.00", currency: "KRW", want: 1000000000},
			{name: "isk_eu_grouped_comma_zeros", text: "1.000,00 kr", currency: "ISK", want: 1000000},
			{name: "isk_plain_comma_zeros", text: "150,00 kr", currency: "ISK", want: 150000},
			{name: "clp_eu_grouped_comma_zeros", text: "$10.000,00", currency: "CLP", want: 10000000},
			{name: "twd_plain_integer", text: "NT$150", currency: "TWD", want: 150000},
			{name: "jpy_grouped_integer", text: "¥1,000", currency: "JPY", want: 1000000},
		}
		for _, tc := range validCases {
			t.Run(tc.name, func(t *testing.T) {
				got, ok := giftCardMoney(tc.text, tc.currency)
				if !ok || got != tc.want {
					t.Fatalf("giftCardMoney(%q, %q) = (%d, %v), want (%d, true)", tc.text, tc.currency, got, ok, tc.want)
				}
			})
		}

		// End-to-end redeem classification with TWD/JPY .00 balance & credit strings.
		res, err := classifyGiftCardRedeemDocument(map[string]any{
			"status":         0,
			"currency":       "TWD",
			"creditDisplay":  "NT$150.00",
			"balanceDisplay": "NT$1,000.00",
		}, "TWD")
		if err != nil {
			t.Fatalf("classifyGiftCardRedeemDocument TWD .00 failed: %v", err)
		}
		if res.Outcome != "completed" || res.CreditDisplay != "NT$150.00" || res.BalanceDisplay != "NT$1,000.00" || res.Currency != "TWD" {
			t.Fatalf("unexpected TWD redeem result: %+v", res)
		}
	})

	t.Run("rejects_nonzero_fraction_and_malformed_grouping_for_zero_decimal", func(t *testing.T) {
		invalidCases := []struct {
			name     string
			text     string
			currency string
		}{
			{name: "twd_nonzero_two_digits", text: "NT$150.50", currency: "TWD"},
			{name: "twd_grouped_nonzero", text: "NT$1,000.25", currency: "TWD"},
			{name: "jpy_nonzero_cent", text: "¥150.01", currency: "JPY"},
			{name: "isk_eu_nonzero", text: "1.000,50 kr", currency: "ISK"},
			{name: "twd_nonzero_one_digit", text: "NT$150.5", currency: "TWD"},
			{name: "malformed_two_digit_group_with_zeros", text: "NT$1,00.00", currency: "TWD"},
			{name: "malformed_four_digit_leading_group", text: "NT$1234,000.00", currency: "TWD"},
			{name: "malformed_same_sep_comma_trailing_zeros", text: "NT$1,000,00", currency: "TWD"},
			{name: "malformed_same_sep_dot_trailing_zeros", text: "NT$1.000.00", currency: "TWD"},
			{name: "malformed_three_trailing_zeros_after_group", text: "NT$1,000.000", currency: "TWD"},
			{name: "malformed_four_digit_trailing_group", text: "NT$1,2345", currency: "TWD"},
			{name: "malformed_middle_two_digit_group", text: "NT$1,00,000", currency: "TWD"},
		}
		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				if got, ok := giftCardMoney(tc.text, tc.currency); ok {
					t.Fatalf("giftCardMoney(%q, %q) unexpectedly succeeded with %d", tc.text, tc.currency, got)
				}
			})
		}

		// End-to-end redeem classification must stay unconfirmed on non-zero TWD fraction.
		if res, err := classifyGiftCardRedeemDocument(map[string]any{
			"status":         0,
			"currency":       "TWD",
			"creditDisplay":  "NT$150.50",
			"balanceDisplay": "NT$1,000.00",
		}, "TWD"); !errors.Is(err, ErrStoreRedeemUnconfirmed) || res.Outcome != "unknown" {
			t.Fatalf("expected ErrStoreRedeemUnconfirmed on TWD .50, got res=%+v err=%v", res, err)
		}
	})
}

var _ = strconv.Itoa
