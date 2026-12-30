package applenative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"
	"icloud-api/internal/domain"
)

func TestAppleSiliconPresetsAndLegacyConsistency(t *testing.T) {
	wantBoards := map[string]struct {
		model    string
		board    string
		buildNum int
	}{
		"mbp_m4_2024":  {model: "Mac16,1", board: "J604AP", buildNum: 2100},
		"mba_m4_2025":  {model: "Mac16,12", board: "J713AP", buildNum: 2100},
		"mba_m3_2024":  {model: "Mac15,12", board: "J613AP", buildNum: 2100},
		"mini_m4_2024": {model: "Mac16,10", board: "J773gAP", buildNum: 2100},
		"imac_m4_2024": {model: "Mac16,3", board: "J624AP", buildNum: 2100},
	}
	for id, want := range wantBoards {
		preset, ok := GetDevicePreset(id)
		if !ok {
			t.Fatalf("missing preset %s", id)
		}
		hp := preset.HardwareProfile
		if hp.ModelIdentifier != want.model {
			t.Fatalf("%s: model=%q want %q", id, hp.ModelIdentifier, want.model)
		}
		if hp.BoardID != want.board {
			t.Fatalf("%s: board=%q want %q", id, hp.BoardID, want.board)
		}
		if strings.HasPrefix(hp.BoardID, "Mac-") {
			t.Fatalf("%s: Apple Silicon preset must not use Intel Mac- hash (%q)", id, hp.BoardID)
		}
		if hp.OSBuildNum != want.buildNum {
			t.Fatalf("%s: OSBuildNum=%d want %d", id, hp.OSBuildNum, want.buildNum)
		}
	}

	// Verify all Apple Silicon macOS presets avoid Intel Mac- board hashes and have OSBuildNum >= 2000 for 14+/15+.
	for _, preset := range ListDevicePresets() {
		if preset.Platform != "macos" || IsIntelMacModel(preset.HardwareProfile.ModelIdentifier) {
			continue
		}
		if strings.HasPrefix(preset.HardwareProfile.BoardID, "Mac-") {
			t.Fatalf("Apple Silicon preset %s uses Intel board hash %q", preset.ID, preset.HardwareProfile.BoardID)
		}
	}

	// newDevicePreset OSBuildNum mapping for 13.x / 14.x / 15.x
	for _, tc := range []struct {
		ver  string
		want int
	}{
		{"13.6.7", 1800},
		{"14.6.1", 2000},
		{"15.2", 2100},
	} {
		p := newDevicePreset("test_p", "Test", "Mac", 2024, domain.DeviceHardwareProfile{OSVersion: tc.ver}, "CFNetwork/1568 Darwin/24.2.0")
		if p.HardwareProfile.OSBuildNum != tc.want {
			t.Fatalf("newDevicePreset(%s) OSBuildNum=%d want %d", tc.ver, p.HardwareProfile.OSBuildNum, tc.want)
		}
	}

	// legacyDevicePreset unified CFNetwork/1399 Darwin/22.1.0
	legacy, ok := GetDevicePreset(legacyDevicePresetID)
	if !ok {
		t.Fatal("missing legacy preset")
	}
	wantNet := "CFNetwork/1399 Darwin/22.1.0"
	for name, ua := range map[string]string{
		"HelperUserAgent": legacy.HardwareProfile.HelperUserAgent,
		"AKDUserAgent":    legacy.HardwareProfile.AKDUserAgent,
		"SetupUserAgent":  legacy.HardwareProfile.SetupUserAgent,
	} {
		if !strings.HasSuffix(ua, wantNet) {
			t.Fatalf("legacy %s=%q must end with %q", name, ua, wantNet)
		}
	}
}

func TestFamilyApplyHeaders_PreservesDeviceIDNoDuplicateMDNoFakeNAC(t *testing.T) {
	client := NewFamilyClient(nil, time.Second)
	persona := domain.DevicePersona{
		HardwareProfile: defaultDeviceHardwareProfile(),
		Route:           domain.ServiceRoute{Region: "US", Language: "en-US", Locale: "en_US", Timezone: "America/New_York"},
	}
	creds := FamilyCredentials{
		AppleID:      "u@example.com",
		DSID:         "100001",
		ADSID:        "adsid",
		MMEAuthToken: "mme",
		ICloudToken:  "ic",
		FamilyToken:  "fam",
		DeviceID:     "a1b2c3d4-e5f6-4789-abcd-ef0123456789",
		AnisetteHeaders: map[string]string{
			"X-Apple-I-MD":    "otp-val",
			"X-Apple-I-MD-M":  "mid-val",
			"X-Mme-Device-Id": "a1b2c3d4-e5f6-4789-abcd-ef0123456789",
		},
	}

	req, _ := http.NewRequest(http.MethodGet, "https://setup.icloud.com/setup/family/getFamilyDetails", nil)
	client.applyHeaders(req, creds, persona, familyAPI, "")

	if got := req.Header.Get("X-MMe-Device-Id"); got != "a1b2c3d4-e5f6-4789-abcd-ef0123456789" {
		t.Fatalf("X-MMe-Device-Id case was altered: got %q", got)
	}
	if got := req.Header.Get("X-Apple-I-MD"); got != "otp-val" {
		t.Fatalf("X-Apple-I-MD=%q want otp-val", got)
	}
	if got := req.Header.Get("X-Apple-I-MD-M"); got != "mid-val" {
		t.Fatalf("X-Apple-I-MD-M=%q want mid-val", got)
	}
	if req.Header.Get("X-Apple-MD") != "" || req.Header.Get("X-Apple-MD-M") != "" {
		t.Fatalf("must not duplicate X-Apple-MD/X-Apple-MD-M: md=%q mdm=%q", req.Header.Get("X-Apple-MD"), req.Header.Get("X-Apple-MD-M"))
	}
	if got := req.Header.Get("X-MMe-Nac-Version"); got != "" {
		t.Fatalf("X-MMe-Nac-Version must not be forged with OSBuild: got %q", got)
	}

	// Valid numeric NAC version from upstream headers should be preserved.
	creds.AnisetteHeaders["X-MMe-Nac-Version"] = "1"
	req2, _ := http.NewRequest(http.MethodGet, "https://setup.icloud.com/setup/family/getFamilyDetails", nil)
	client.applyHeaders(req2, creds, persona, familyAPI, "")
	if got := req2.Header.Get("X-MMe-Nac-Version"); got != "1" {
		t.Fatalf("valid X-MMe-Nac-Version should be preserved, got %q", got)
	}
}

func TestAnisetteClientHeaders_DoesNotHardcodeUTCorEnUS(t *testing.T) {
	c := &AnisetteClient{info: "<MacBookPro15,1> <Mac OS X;13.4.1;22F8> <com.apple.akd/1.0>"}
	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	h := c.clientHeaders(AnisetteDevice{Identifier: rawID, SerialNumber: "C02ZQ123MD6R"})
	if _, ok := h["X-Apple-I-TimeZone"]; ok {
		t.Fatalf("AnisetteClient.clientHeaders must not hardcode X-Apple-I-TimeZone, got %q", h["X-Apple-I-TimeZone"])
	}
	if _, ok := h["X-Apple-Locale"]; ok {
		t.Fatalf("AnisetteClient.clientHeaders must not hardcode X-Apple-Locale, got %q", h["X-Apple-Locale"])
	}
	// Persona resolution on top of these headers should pick a real US timezone instead of UTC.
	h["X-Apple-I-Country"] = "US"
	route := ResolveServiceRoute(h)
	if route.Timezone == "" || route.Timezone == "UTC" {
		t.Fatalf("expected real US timezone when Anisette leaves TZ unset, got %q", route.Timezone)
	}
}

func TestStoreSession_UnifiedUA_DynamicAttempt_StopOnEmptyOrWAF_AndJitterBackoff(t *testing.T) {
	t.Run("pre-send dial retry increments attempt and keeps unified Configurator/2.18 UA", func(t *testing.T) {
		var mu sync.Mutex
		var attemptsSeen []string
		var uasSeen []string
		var sigsSeen []string
		var callCount atomic.Int32

		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			mu.Lock()
			attemptsSeen = append(attemptsSeen, plusText(doc["attempt"]))
			uasSeen = append(uasSeen, r.Header.Get("User-Agent"))
			sigsSeen = append(sigsSeen, r.Header.Get("X-Apple-ActionSignature"))
			mu.Unlock()

			if callCount.Add(1) == 1 {
				// Pre-send dial failure may retry once when MaxRetryAttempts >= 2.
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
			}
			out, _ := plist.Marshal(map[string]any{
				"dsPersonId":    "100001",
				"passwordToken": "tok-123",
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"X-Set-Apple-Store-Front": {"143441-1,29"},
					"Pod":                     {"42"},
				},
				Body:    io.NopCloser(bytes.NewReader(out)),
				Request: r,
			}, nil
		})

		client := NewStoreClient(rt, 5*time.Second)
		client.MaxRetryAttempts = 2
		client.retryBackoff = func(int) time.Duration { return 0 }
		client.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
		client.sapBagGUID = "001122334455"
		client.SAPSigner = func(_ context.Context, _ string, _ StoreSAPBag, body []byte) (string, error) {
			sum := sha256.Sum256(body)
			return base64.StdEncoding.EncodeToString(sum[:]), nil
		}

		if _, err := client.Authenticate(context.Background(), "u@example.com", "001122334455", []byte("secret"), nil); err != nil {
			t.Fatalf("Authenticate failed: %v", err)
		}
		if len(attemptsSeen) != 2 || attemptsSeen[0] != "1" || attemptsSeen[1] != "2" {
			t.Fatalf("expected attempts [1 2], got %v", attemptsSeen)
		}
		for i, ua := range uasSeen {
			if !strings.HasPrefix(ua, "Configurator/2.18 ") {
				t.Fatalf("request %d UA=%q, want Configurator/2.18", i, ua)
			}
		}
		if sigsSeen[0] == "" || sigsSeen[1] == "" || sigsSeen[0] == sigsSeen[1] {
			t.Fatalf("expected fresh body-specific SAP signature on retry")
		}
	})

	t.Run("origin_and_edge_shield_retry_bounds", func(t *testing.T) {
		cases := []struct {
			name      string
			status    int
			ct        string
			header    http.Header
			body      string
			wantCalls int32
		}{
			{"origin 503 stops immediately", http.StatusServiceUnavailable, "text/plain", http.Header{"Apple-Originating-System": {"MZFinance"}}, "", 1},
			{"origin 403 stops immediately", http.StatusForbidden, "text/html", http.Header{"X-Responding-Instance": {"pod42"}}, "<html><body>Access Denied</body></html>", 1},
			{"json 403 stops immediately", http.StatusForbidden, "application/json", http.Header{}, `{"error":"denied"}`, 1},
			{"gateway 502 stops immediately", http.StatusBadGateway, "text/plain", http.Header{}, "", 1},
			{"gateway 504 stops immediately", http.StatusGatewayTimeout, "text/plain", http.Header{}, "", 1},
			{"pure edge empty 503 capped at max sends", http.StatusServiceUnavailable, "text/plain", http.Header{}, "", storeAuthMaxSends},
			{"pure edge html 403 capped at max sends", http.StatusForbidden, "text/html", http.Header{}, "<html><body>Access Denied</body></html>", storeAuthMaxSends},
			{"pure edge waf html 503 capped at max sends", http.StatusServiceUnavailable, "text/html", http.Header{}, "<!DOCTYPE html><html>Cloudflare</html>", storeAuthMaxSends},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					for k, vals := range tc.header {
						for _, v := range vals {
							w.Header().Add(k, v)
						}
					}
					if tc.ct != "" {
						w.Header().Set("Content-Type", tc.ct)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()
				client := NewStoreClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second)
				client.MaxRetryAttempts = 4
				client.retryBackoff = func(int) time.Duration { return 0 }
				client.edgeShieldBackoff = func(int) time.Duration { return 0 }
				client.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
				client.sapBagGUID = "001122334455"
				client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
					return base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")), nil
				}
				_, err := client.Authenticate(context.Background(), "u@example.com", "001122334455", []byte("secret"), nil)
				if err == nil {
					t.Fatal("expected error")
				}
				if got := calls.Load(); got != tc.wantCalls {
					t.Fatalf("got %d calls, want %d", got, tc.wantCalls)
				}
			})
		}
	})

	t.Run("storeRetryBackoff uses exponential jitter", func(t *testing.T) {
		seen := make(map[time.Duration]bool)
		for i := 0; i < 16; i++ {
			d0 := storeRetryBackoff(0)
			if d0 < 112*time.Millisecond || d0 > 188*time.Millisecond {
				t.Fatalf("attempt 0 backoff out of range: %s", d0)
			}
			seen[d0] = true
			d2 := storeRetryBackoff(2)
			if d2 < 450*time.Millisecond || d2 > 750*time.Millisecond {
				t.Fatalf("attempt 2 backoff out of range: %s", d2)
			}
		}
		if len(seen) < 2 {
			t.Fatalf("expected jittered storeRetryBackoff, got constant %v", seen)
		}
	})
}

func TestStorePurchaseAndGiftCard_HeadersSAPAndDynamicAppIDs(t *testing.T) {
	var (
		mu          sync.Mutex
		buyHeaders  http.Header
		buyPlist    map[string]any
		giftHeaders http.Header
		speedyUA    string
		buyUA       string
		giftUA      string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subscription/v3/manage/list":
			mu.Lock()
			speedyUA = r.Header.Get("User-Agent")
			mu.Unlock()
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":      0,
				"appAdamId":   "1999000111",
				"appExtVrsId": "987654321",
			})
		case "/WebObjects/MZFinance.woa/wa/buyProduct":
			raw, _ := io.ReadAll(r.Body)
			var doc map[string]any
			_, _ = plist.Unmarshal(raw, &doc)
			mu.Lock()
			buyHeaders = r.Header.Clone()
			buyUA = r.Header.Get("User-Agent")
			buyPlist = doc
			mu.Unlock()
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":        "0",
				"jingleDocType": "purchaseSuccess",
			})
		case "/redeem":
			mu.Lock()
			giftHeaders = r.Header.Clone()
			giftUA = r.Header.Get("User-Agent")
			mu.Unlock()
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":         0,
				"creditDisplay":  "$10.00",
				"balanceDisplay": "$10.00",
				"currency":       "USD",
				"appleId":        "user@example.com",
			})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := NewStoreClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second)
	client.Persona = domain.DevicePersona{
		HardwareProfile: defaultDeviceHardwareProfile(),
		DeviceID:        "12345678-1234-4321-8888-aabbccddeeff",
		Route:           domain.ServiceRoute{Region: "US", Language: "en-US", Locale: "en_US", Timezone: "America/New_York"},
	}
	client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Apple-I-MD":    "store-otp",
			"X-Apple-I-MD-M":  "store-mid",
			"X-Mme-Device-Id": "12345678-1234-4321-8888-aabbccddeeff",
		}, nil
	}
	client.sapBag = &StoreSAPBag{AuthEndpoint: storeLoginURL, SetupURL: "https://buy.itunes.apple.com/setup", CertificateURL: "https://buy.itunes.apple.com/cert", Version: 200}
	identity := testStoreIdentity()
	client.sapBagGUID = identity.GUID
	wantSig := base64.StdEncoding.EncodeToString([]byte("sap-signature-bytes"))
	client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
		return wantSig, nil
	}
	client.redeemLandingPage = "https://finance-app.itunes.apple.com/redeem/landing"

	// 1) Pre-page call parses dynamic appAdamId / appExtVrsId.
	if _, err := client.readSpeedySubscription(context.Background(), identity); err != nil {
		t.Fatalf("readSpeedySubscription failed: %v", err)
	}

	// 2) SubmitICloudPurchase uses parsed appAdamId/appExtVrsId + SAP + Anisette headers.
	plan := StoragePlan{
		ID:                   Offer50GB,
		Bytes:                Bytes50GB,
		PriceMinor:           99,
		Currency:             "USD",
		Period:               "month",
		Available:            true,
		SupportedForPurchase: true,
	}
	if err := client.SubmitICloudPurchase(context.Background(), identity, plan, ""); err != nil {
		t.Fatalf("SubmitICloudPurchase failed: %v", err)
	}
	if buyHeaders.Get("X-Apple-ActionSignature") != wantSig {
		t.Fatalf("buyProduct missing SAP signature: got %q", buyHeaders.Get("X-Apple-ActionSignature"))
	}
	if buyHeaders.Get("X-Apple-I-MD") != "store-otp" || buyHeaders.Get("X-Apple-I-MD-M") != "store-mid" || buyHeaders.Get("X-Mme-Device-Id") != "12345678-1234-4321-8888-aabbccddeeff" {
		t.Fatalf("buyProduct missing anisette headers: md=%q mdm=%q dev=%q", buyHeaders.Get("X-Apple-I-MD"), buyHeaders.Get("X-Apple-I-MD-M"), buyHeaders.Get("X-Mme-Device-Id"))
	}
	if plusText(buyPlist["appAdamId"]) != "1999000111" || plusText(buyPlist["appExtVrsId"]) != "987654321" {
		t.Fatalf("expected dynamically parsed appAdamId/appExtVrsId, got adam=%q ext=%q", plusText(buyPlist["appAdamId"]), plusText(buyPlist["appExtVrsId"]))
	}

	// Context override takes highest precedence.
	ctxOverride := WithStorePurchaseAppInfo(context.Background(), "2222333344", "555566667")
	if err := client.SubmitICloudPurchase(ctxOverride, identity, plan, ""); err != nil {
		t.Fatalf("SubmitICloudPurchase with ctx override failed: %v", err)
	}
	if plusText(buyPlist["appAdamId"]) != "2222333344" || plusText(buyPlist["appExtVrsId"]) != "555566667" {
		t.Fatalf("expected ctx appAdamId/appExtVrsId override, got adam=%q ext=%q", plusText(buyPlist["appAdamId"]), plusText(buyPlist["appExtVrsId"]))
	}

	// 3) SubmitGiftCardRedeem sets Referer, Origin, and Anisette headers.
	res, err := client.SubmitGiftCardRedeem(context.Background(), identity, "https://buy.itunes.apple.com/redeem", "X123456789012345")
	if err != nil || res.Outcome != "completed" {
		t.Fatalf("SubmitGiftCardRedeem failed: res=%+v err=%v", res, err)
	}
	if giftHeaders.Get("Referer") != "https://finance-app.itunes.apple.com/redeem/landing" {
		t.Fatalf("gift card Referer=%q", giftHeaders.Get("Referer"))
	}
	if giftHeaders.Get("Origin") != "https://finance-app.itunes.apple.com" {
		t.Fatalf("gift card Origin=%q", giftHeaders.Get("Origin"))
	}
	if giftHeaders.Get("X-Apple-I-MD") != "store-otp" || giftHeaders.Get("X-Apple-I-MD-M") != "store-mid" || giftHeaders.Get("X-Mme-Device-Id") != "12345678-1234-4321-8888-aabbccddeeff" {
		t.Fatalf("gift card missing anisette headers: md=%q mdm=%q dev=%q", giftHeaders.Get("X-Apple-I-MD"), giftHeaders.Get("X-Apple-I-MD-M"), giftHeaders.Get("X-Mme-Device-Id"))
	}

	// 4) Unified UA across speedysub, buyProduct, and giftcard within one Store session.
	if speedyUA != buyUA || buyUA != giftUA || !strings.HasPrefix(buyUA, "Configurator/2.18 ") {
		t.Fatalf("Store session UA drifted: speedy=%q buy=%q gift=%q", speedyUA, buyUA, giftUA)
	}
}

func TestAPSHeartbeatJitterRange(t *testing.T) {
	seen := make(map[time.Duration]bool)
	for i := 0; i < 32; i++ {
		d := apsJitteredHeartbeat(time.Minute)
		if d < 53*time.Second || d > 67*time.Second {
			t.Fatalf("APS 60s heartbeat jitter out of [53s, 67s]: got %s", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Fatalf("expected randomized APS heartbeat intervals, got constant %v", seen)
	}
}

func TestSidecarDeviceOptions_ForwardsOptionalFields(t *testing.T) {
	var seenBodies []map[string]any
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		seenBodies = append(seenBodies, body)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/headers"):
			writeJSON(t, w, http.StatusOK, map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   "otp",
					"X-Apple-I-MD-M": "mid",
				},
			})
		case strings.HasSuffix(r.URL.Path, "/store/sap-sign"):
			writeJSON(t, w, http.StatusOK, map[string]any{
				"signature_b64": base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")),
			})
		case strings.HasSuffix(r.URL.Path, "/store/http"):
			writeJSON(t, w, http.StatusOK, map[string]any{
				"status":   http.StatusOK,
				"proto":    "HTTP/1.1",
				"headers":  map[string][]string{"Content-Type": {"text/plain"}},
				"body_b64": base64.StdEncoding.EncodeToString([]byte("ok")),
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	rawID, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	token := bytes.Repeat([]byte{0x11}, 32)
	base := NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second)

	// With new optional fields populated.
	client := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:         "socks5://127.0.0.1:1080",
		UpstreamProxyURL: "http://10.0.0.2:8080",
		UserAgent:        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
		OSVersion:        "15.2",
		IdentityVersion:  3,
	})
	if _, err := client.GetHeaders(context.Background(), rawID, "C02ZQ123MD6R", token); err != nil {
		t.Fatalf("GetHeaders failed: %v", err)
	}
	if _, err := client.SignStoreSAP(context.Background(), StoreSAPSignInput{
		HardwareHex: "001122334455",
		SetupURL:    "https://buy.itunes.apple.com/setup",
		CertURL:     "https://buy.itunes.apple.com/cert",
		Version:     200,
		Body:        []byte("<plist/>"),
	}); err != nil {
		t.Fatalf("SignStoreSAP failed: %v", err)
	}
	storeReq, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate", nil)
	if err != nil {
		t.Fatalf("new store request: %v", err)
	}
	storeResp, err := client.StoreHTTPTransport("", 5*time.Second).RoundTrip(storeReq)
	if err != nil {
		t.Fatalf("StoreHTTPTransport RoundTrip failed: %v", err)
	}
	_ = storeResp.Body.Close()

	// Without optional fields populated -> omitempty preserved.
	legacyClient := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:        "socks5://127.0.0.1:1080",
		IdentityVersion: 3,
	})
	if _, err := legacyClient.GetHeaders(context.Background(), rawID, "C02ZQ123MD6R", token); err != nil {
		t.Fatalf("legacy GetHeaders failed: %v", err)
	}

	if len(seenBodies) != 4 {
		t.Fatalf("expected 4 sidecar requests, got %d", len(seenBodies))
	}
	if seenBodies[0]["upstream_proxy_url"] != "http://10.0.0.2:8080" ||
		seenBodies[0]["user_agent"] != "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0" ||
		seenBodies[0]["os_version"] != "15.2" {
		t.Fatalf("headers request missing forwarded options: %v", seenBodies[0])
	}
	if seenBodies[1]["upstream_proxy_url"] != "http://10.0.0.2:8080" ||
		seenBodies[1]["os_version"] != "15.2" {
		t.Fatalf("sap-sign request missing forwarded non-UA options: %v", seenBodies[1])
	}
	if ua, exists := seenBodies[1]["user_agent"]; exists {
		t.Fatalf("sap-sign request must not inherit akd/1.0 user_agent from deviceOptions: %v", ua)
	}
	if seenBodies[2]["upstream_proxy_url"] != "http://10.0.0.2:8080" ||
		seenBodies[2]["os_version"] != "15.2" {
		t.Fatalf("store/http request missing forwarded non-UA options: %v", seenBodies[2])
	}
	if ua, exists := seenBodies[2]["user_agent"]; exists {
		t.Fatalf("store/http request must not inherit akd/1.0 user_agent from deviceOptions: %v", ua)
	}
	for _, key := range []string{"upstream_proxy_url", "user_agent", "os_version"} {
		if _, exists := seenBodies[3][key]; exists {
			t.Fatalf("legacy request should omit empty %s, got %v", key, seenBodies[3])
		}
	}
}

func TestStoreBag_UsesUnifiedConfiguratorUA(t *testing.T) {
	var seenUA, seenApp string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		seenApp = r.Header.Get("X-Apple-Client-Application")
		out, _ := plist.Marshal(map[string]any{
			"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
			"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
			"authenticateAccount": storeLoginURL,
			"sign-sap-version":    "200",
		}, plist.XMLFormat)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(out)
	}))
	defer srv.Close()

	httpClient := &http.Client{Transport: familyTestTransport{server: srv, base: srv.Client().Transport}}
	if _, err := LoadStoreSAPBag(context.Background(), httpClient, "001122334455"); err != nil {
		t.Fatalf("LoadStoreSAPBag failed: %v", err)
	}
	if !strings.HasPrefix(seenUA, "Configurator/2.18 ") {
		t.Fatalf("store_bag User-Agent=%q, want Configurator/2.18", seenUA)
	}
	if seenApp != "Configurator" {
		t.Fatalf("store_bag X-Apple-Client-Application=%q, want Configurator", seenApp)
	}
}

func TestSidecarNAC_ForwardsOptionalDeviceOptions(t *testing.T) {
	var seenBodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		seenBodies = append(seenBodies, body)
		writeJSON(t, w, http.StatusOK, map[string]any{
			"available":      true,
			"validation_b64": base64.StdEncoding.EncodeToString([]byte("nac-bytes")),
		})
	}))
	defer srv.Close()

	base := NewDeviceSidecarClient(srv.URL, "", nil, 5*time.Second)
	withOpts := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL:         "socks5://127.0.0.1:1080",
		UpstreamProxyURL: "http://10.0.0.2:8080",
		UserAgent:        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0",
		OSVersion:        "15.2",
	})
	if _, err := withOpts.GenerateNACAttestation(context.Background(), "acct-1", nil); err != nil {
		t.Fatalf("GenerateNACAttestation with options failed: %v", err)
	}

	withoutOpts := base.WithDeviceOptions(SidecarDeviceOptions{
		ProxyURL: "socks5://127.0.0.1:1080",
	})
	if _, err := withoutOpts.GenerateNACAttestation(context.Background(), "acct-2", nil); err != nil {
		t.Fatalf("GenerateNACAttestation without optional fields failed: %v", err)
	}

	if len(seenBodies) != 2 {
		t.Fatalf("expected 2 NAC requests, got %d", len(seenBodies))
	}
	if seenBodies[0]["upstream_proxy_url"] != "http://10.0.0.2:8080" ||
		seenBodies[0]["user_agent"] != "akd/1.0 CFNetwork/1568.300.101 Darwin/24.2.0" ||
		seenBodies[0]["os_version"] != "15.2" {
		t.Fatalf("NAC request missing optional fields: %v", seenBodies[0])
	}
	for _, key := range []string{"upstream_proxy_url", "user_agent", "os_version"} {
		if _, exists := seenBodies[1][key]; exists {
			t.Fatalf("NAC request should omit empty %s, got %v", key, seenBodies[1])
		}
	}
}

func TestGSAAndAnisette_WrapSafariTransportAndPreserveMock(t *testing.T) {
	// Default nil and standard *http.Transport are wrapped with Safari uTLS RoundTripper.
	gsaDefault := NewGSAClient(nil, 5*time.Second, func(context.Context) (map[string]string, error) { return nil, nil })
	if _, isRawStd := gsaDefault.client.Transport.(*http.Transport); isRawStd {
		t.Fatalf("GSAClient default transport should be wrapped with Safari uTLS transport, not raw *http.Transport")
	}
	gsaStd := NewGSAClient(&http.Transport{}, 5*time.Second, func(context.Context) (map[string]string, error) { return nil, nil })
	if _, isRawStd := gsaStd.client.Transport.(*http.Transport); isRawStd {
		t.Fatalf("GSAClient *http.Transport should be wrapped with Safari uTLS transport")
	}

	// Custom mock RoundTripper is preserved untouched.
	var mockCalled atomic.Bool
	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mockCalled.Store(true)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	gsaMock := NewGSAClient(mockRT, 5*time.Second, func(context.Context) (map[string]string, error) { return nil, nil })
	if _, ok := gsaMock.client.Transport.(roundTripFunc); !ok {
		t.Fatalf("GSAClient must preserve custom mock RoundTripper, got %T", gsaMock.client.Transport)
	}

	// AnisetteClient appleClient wraps nil/*http.Transport and preserves custom mock.
	aniDefault, err := NewAnisetteClient("https://ani.example.com", nil, nil, 5*time.Second)
	if err != nil {
		t.Fatalf("NewAnisetteClient: %v", err)
	}
	if _, isRawStd := aniDefault.appleClient.Transport.(*http.Transport); isRawStd {
		t.Fatalf("AnisetteClient appleClient should be wrapped with Safari uTLS transport")
	}
	aniMock, err := NewAnisetteClient("https://ani.example.com", mockRT, mockRT, 5*time.Second)
	if err != nil {
		t.Fatalf("NewAnisetteClient mock: %v", err)
	}
	if _, ok := aniMock.appleClient.Transport.(roundTripFunc); !ok {
		t.Fatalf("AnisetteClient must preserve custom mock appleTransport, got %T", aniMock.appleClient.Transport)
	}
}

func TestFamilyClient_RefreshAnisetteCached_NeverReplaysOTP(t *testing.T) {
	client := NewFamilyClient(nil, time.Second)
	var seq atomic.Int32
	client.RefreshAnisette = func(ctx context.Context) (map[string]string, error) {
		n := seq.Add(1)
		return map[string]string{
			"X-Apple-I-MD":   "fresh-otp-" + strconv.Itoa(int(n)),
			"X-Apple-I-MD-M": "mid-1",
		}, nil
	}

	// Seeding must NOT cause subsequent RefreshAnisetteCached calls to replay cached OTP.
	client.SeedAnisetteCache(map[string]string{
		"X-Apple-I-MD":   "seeded-stale-otp",
		"X-Apple-I-MD-M": "mid-1",
	}, time.Now())

	h1, err := client.RefreshAnisetteCached(context.Background(), false)
	if err != nil {
		t.Fatalf("first RefreshAnisetteCached: %v", err)
	}
	h2, err := client.RefreshAnisetteCached(context.Background(), false)
	if err != nil {
		t.Fatalf("second RefreshAnisetteCached: %v", err)
	}
	if h1["X-Apple-I-MD"] != "fresh-otp-1" || h2["X-Apple-I-MD"] != "fresh-otp-2" {
		t.Fatalf("OTP must be freshly minted on every call: h1=%q h2=%q", h1["X-Apple-I-MD"], h2["X-Apple-I-MD"])
	}
	if seq.Load() != 2 {
		t.Fatalf("expected RefreshAnisette to be called twice, got %d", seq.Load())
	}
}

func TestStoreGiftCard_BeforeWriteRunsBeforeSAPAndAnisetteAndUsesMergedPersona(t *testing.T) {
	guid := "001122334455"
	submitURL := "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/redeemCodeSrv"
	code := "X1234567890ABCDE"
	idPersona := domain.DevicePersona{
		DeviceID: "DEV-IDENTITY-1",
		HardwareProfile: domain.DeviceHardwareProfile{
			OSVersion:      "15.4",
			OSBuild:        "24E248",
			SetupUserAgent: "Setup/1.0 CFNetwork/1568.500.101 Darwin/24.4.0",
		},
		Route: domain.ServiceRoute{
			Region:     "JP",
			Language:   "ja-JP",
			Storefront: "143462-9,29",
		},
	}
	identity := StoreIdentity{
		AppleID:    "user@example.com",
		GUID:       guid,
		StoreFront: "143462-9,29",
		Currency:   "JPY",
		Persona:    idPersona,
		Secrets:    domain.AppleStoreSecrets{DSID: "123456", PasswordToken: "tok"},
	}

	t.Run("blocked_BeforeWrite_does_not_burn_OTP_or_SAP", func(t *testing.T) {
		var sapCalls, aniCalls, httpCalls atomic.Int32
		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			httpCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}), 5*time.Second)
		blockedErr := errors.New("paced_or_blocked")
		client.BeforeWrite = func(context.Context) error { return blockedErr }
		client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			sapCalls.Add(1)
			return base64.StdEncoding.EncodeToString([]byte("sig-bytes")), nil
		}
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			aniCalls.Add(1)
			return map[string]string{"X-Apple-I-MD": "otp-wasted"}, nil
		}

		_, err := client.SubmitGiftCardRedeem(context.Background(), identity, submitURL, code)
		if !errors.Is(err, blockedErr) {
			t.Fatalf("expected BeforeWrite error, got %v", err)
		}
		if sapCalls.Load() != 0 || aniCalls.Load() != 0 || httpCalls.Load() != 0 {
			t.Fatalf("blocked BeforeWrite must not call SAP/Anisette/HTTP: sap=%d ani=%d http=%d", sapCalls.Load(), aniCalls.Load(), httpCalls.Load())
		}
	})

	t.Run("order_BeforeWrite_then_bag_with_identity_persona_then_SAP_then_Anisette", func(t *testing.T) {
		var mu sync.Mutex
		var order []string
		var bagUA string
		record := func(step string) {
			mu.Lock()
			order = append(order, step)
			mu.Unlock()
		}

		bagXML, _ := plist.Marshal(map[string]any{
			"sign-sap-setup":      "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/signSapSetup",
			"sign-sap-setup-cert": "https://static.ips.apple.com/ipa_cms/resources/sign-sap-setup-cert",
			"authenticateAccount": storeLoginURL,
		}, plist.XMLFormat)
		redeemReply, _ := plist.Marshal(map[string]any{
			"status":         0,
			"creditDisplay":  "¥1000",
			"balanceDisplay": "¥2000",
			"currency":       "JPY",
		}, plist.XMLFormat)

		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "bag.xml") {
				record("bag")
				bagUA = r.Header.Get("User-Agent")
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(bagXML)), Request: r}, nil
			}
			record("redeem")
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(redeemReply)), Request: r}, nil
		}), 5*time.Second)
		client.BeforeWrite = func(context.Context) error {
			record("before_write")
			return nil
		}
		client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
			record("sap")
			return base64.StdEncoding.EncodeToString([]byte("valid-sap-signature")), nil
		}
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			record("anisette")
			return map[string]string{"X-Apple-I-MD": "fresh-otp"}, nil
		}

		res, err := client.SubmitGiftCardRedeem(context.Background(), identity, submitURL, code)
		if err != nil {
			t.Fatalf("SubmitGiftCardRedeem failed: %v", err)
		}
		if res.Outcome != "completed" {
			t.Fatalf("unexpected redeem outcome: %+v", res)
		}
		wantOrder := "before_write,bag,sap,anisette,redeem"
		if got := strings.Join(order, ","); got != wantOrder {
			t.Fatalf("execution order = %q, want %q", got, wantOrder)
		}
		if !strings.Contains(bagUA, "OS X 15.4; 24E248") {
			t.Fatalf("bag.xml request did not use merged identity.Persona (OS X 15.4; 24E248): UA=%q", bagUA)
		}
	})
}

func TestStoreSession_Authenticate_AnisetteErrorFailsClosedAndCrossHostRedirectRefreshesOTP(t *testing.T) {
	guid := "001122334455"

	t.Run("retry_anisette_error_fails_closed_without_replaying_old_OTP", func(t *testing.T) {
		var reqCount atomic.Int32
		var aniCount atomic.Int32
		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			reqCount.Add(1)
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(strings.NewReader("<plist><dict/></plist>")),
				Request:    r,
			}, nil
		}), 5*time.Second)
		client.MaxRetryAttempts = 3
		client.retryBackoff = func(int) time.Duration { return 0 }
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			if aniCount.Add(1) == 1 {
				return map[string]string{"X-Apple-I-MD": "otp-1"}, nil
			}
			return nil, errors.New("anisette sidecar down")
		}

		_, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		if err == nil {
			t.Fatal("expected Authenticate to fail when retry Anisette refresh fails")
		}
		if reqCount.Load() != 1 {
			t.Fatalf("must not resend HTTP request with stale OTP after Anisette failure: reqCount=%d", reqCount.Load())
		}
	})

	t.Run("cross_host_pod_redirect_refreshes_OTP", func(t *testing.T) {
		var seenOTPs []string
		var aniSeq atomic.Int32
		okPlist, _ := plist.Marshal(map[string]any{
			"dsPersonId":    "123456789",
			"passwordToken": "tok-ok",
		}, plist.XMLFormat)

		client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenOTPs = append(seenOTPs, r.Header.Get("X-Apple-I-MD"))
			if len(seenOTPs) == 1 {
				h := make(http.Header)
				h.Set("Location", "https://p42-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate")
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			if len(seenOTPs) == 2 {
				h := make(http.Header)
				h.Set("Location", "https://p99-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate")
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     h,
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}
			h := make(http.Header)
			h.Set("X-Set-Apple-Store-Front", "143441-1,29")
			h.Set("Pod", "99")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     h,
				Body:       io.NopCloser(bytes.NewReader(okPlist)),
				Request:    r,
			}, nil
		}), 5*time.Second)
		client.AnisetteHeaders = func(context.Context) (map[string]string, error) {
			n := aniSeq.Add(1)
			return map[string]string{"X-Apple-I-MD": "otp-" + strconv.Itoa(int(n))}, nil
		}

		id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil)
		if err != nil {
			t.Fatalf("Authenticate across pod redirects failed: %v", err)
		}
		if id.Pod != "99" {
			t.Fatalf("expected Pod 99, got %q", id.Pod)
		}
		if len(seenOTPs) != 3 || seenOTPs[0] != "otp-1" || seenOTPs[1] != "otp-2" || seenOTPs[2] != "otp-3" {
			t.Fatalf("cross-host redirects must mint fresh OTP on every hop: seen=%v", seenOTPs)
		}
	})
}

func TestOSBuildNumForVersion_NumericComparison(t *testing.T) {
	for _, tc := range []struct {
		ver  string
		want int
	}{
		{"", 1800},
		{"abc", 1800},
		{"9.5", 1800},
		{"12.7.6", 1800},
		{"13.6.7", 1800},
		{"14.0", 2000},
		{"14.7.1", 2000},
		{"15.0", 2100},
		{"15.4", 2100},
		{"16.0", 2100},
		{"26.1", 2100},
		{"100.0", 2100},
	} {
		if got := osBuildNumForVersion(tc.ver); got != tc.want {
			t.Errorf("osBuildNumForVersion(%q) = %d, want %d", tc.ver, got, tc.want)
		}
	}
}

func TestStoreFrameworkState_DiscardsLegacyConfigurator221AndAuthHost(t *testing.T) {
	guid := "001122334455"
	t.Run("drops_legacy_configurator_2_21_snapshot", func(t *testing.T) {
		c := NewStoreClient(nil, time.Second)
		c.RestoreFrameworkState(StoreFrameworkState{
			GUID:                guid,
			BagAuthEndpoint:     "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:            "https://buy.itunes.apple.com/setup",
			CertificateURL:      "https://buy.itunes.apple.com/cert",
			SAPVersion:          200,
			LastAuthHost:        "auth.itunes.apple.com",
			ConfiguratorProfile: "Configurator/2.21",
		})
		if c.sapBag != nil || c.ConfiguratorProfileActive || c.lastAuthHost != "" {
			t.Fatalf("legacy Configurator/2.21 state must be discarded: sapBag=%+v active=%v host=%q", c.sapBag, c.ConfiguratorProfileActive, c.lastAuthHost)
		}
	})

	t.Run("drops_auth_itunes_bag_endpoint", func(t *testing.T) {
		c := NewStoreClient(nil, time.Second)
		c.RestoreFrameworkState(StoreFrameworkState{
			GUID:                guid,
			BagAuthEndpoint:     "https://auth.itunes.apple.com/auth/v1/native",
			SetupURL:            "https://buy.itunes.apple.com/setup",
			CertificateURL:      "https://buy.itunes.apple.com/cert",
			SAPVersion:          200,
			ConfiguratorProfile: "Configurator/2.18",
		})
		if c.sapBag != nil {
			t.Fatalf("auth.itunes.apple.com bag endpoint must be discarded, got %+v", c.sapBag)
		}
		if !c.ConfiguratorProfileActive {
			t.Fatal("Configurator/2.18 profile should remain active")
		}
	})

	t.Run("keeps_buy_itunes_configurator_2_18_snapshot", func(t *testing.T) {
		c := NewStoreClient(nil, time.Second)
		c.RestoreFrameworkState(StoreFrameworkState{
			GUID:                guid,
			BagAuthEndpoint:     "https://p25-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
			SetupURL:            "https://buy.itunes.apple.com/setup",
			CertificateURL:      "https://buy.itunes.apple.com/cert",
			SAPVersion:          200,
			LastAuthHost:        "p25-buy.itunes.apple.com",
			ConfiguratorProfile: "Configurator/2.18",
		})
		if c.sapBag == nil || c.sapBag.AuthEndpoint != "https://p25-buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate/" || !c.ConfiguratorProfileActive || c.lastAuthHost != "p25-buy.itunes.apple.com" {
			t.Fatalf("valid Configurator/2.18 buy host snapshot was not preserved/normalized: sapBag=%+v active=%v host=%q", c.sapBag, c.ConfiguratorProfileActive, c.lastAuthHost)
		}
	})
}

func TestStoreSession_BuyHostTwoFactorWithConfigurator218(t *testing.T) {
	guid := "001122334455"
	var seenPasswords []string
	var seenHosts []string
	var seenUAs []string

	client := NewStoreClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "init.itunes.apple.com" && r.URL.Path == "/bag.xml" {
			seenUAs = append(seenUAs, r.Header.Get("User-Agent"))
			out, _ := plist.Marshal(map[string]any{
				"authenticateAccount": "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/authenticate",
				"sign-sap-setup":      "https://buy.itunes.apple.com/setup",
				"sign-sap-setup-cert": "https://buy.itunes.apple.com/cert",
				"sign-sap-version":    "200",
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/xml"}},
				Body:       io.NopCloser(bytes.NewReader(out)),
				Request:    r,
			}, nil
		}
		raw, _ := io.ReadAll(r.Body)
		var doc map[string]any
		_, _ = plist.Unmarshal(raw, &doc)
		pwd := plusText(doc["password"])
		seenPasswords = append(seenPasswords, pwd)
		seenHosts = append(seenHosts, r.URL.Host)
		seenUAs = append(seenUAs, r.Header.Get("User-Agent"))

		if pwd == "secret" {
			out, _ := plist.Marshal(map[string]any{
				"failureType":     "",
				"customerMessage": "MZFinance.BadLogin.Configurator_message",
				"m-allowed":       false,
			}, plist.XMLFormat)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Apple-Originating-System": {"MZFinance"}},
				Body:       io.NopCloser(bytes.NewReader(out)),
				Request:    r,
			}, nil
		}
		if pwd != "secret123456" {
			t.Fatalf("unexpected password+code payload: %q", pwd)
		}
		out, _ := plist.Marshal(map[string]any{
			"dsPersonId":    "100001",
			"passwordToken": "store-tok-2fa",
		}, plist.XMLFormat)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Apple-Originating-System": {"MZFinance"},
				"X-Set-Apple-Store-Front":  {"143441-1,29"},
				"Pod":                      {"25"},
			},
			Body:    io.NopCloser(bytes.NewReader(out)),
			Request: r,
		}, nil
	}), 5*time.Second)
	client.SAPSigner = func(context.Context, string, StoreSAPBag, []byte) (string, error) {
		return base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")), nil
	}

	if _, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), nil); !errors.Is(err, ErrStoreTwoFactor) {
		t.Fatalf("first step expected ErrStoreTwoFactor, got %v", err)
	}
	id, err := client.Authenticate(context.Background(), "u@example.com", guid, []byte("secret"), []byte("123456"))
	if err != nil {
		t.Fatalf("second step with 2FA code failed: %v", err)
	}
	if id.Pod != "25" || id.Secrets.PasswordToken != "store-tok-2fa" {
		t.Fatalf("unexpected authenticated identity: %+v", id)
	}
	if len(seenHosts) != 2 || seenHosts[0] != "buy.itunes.apple.com" || seenHosts[1] != "buy.itunes.apple.com" {
		t.Fatalf("expected both auth calls on buy.itunes.apple.com, got %v", seenHosts)
	}
	for i, ua := range seenUAs {
		if !strings.HasPrefix(ua, "Configurator/2.18 ") {
			t.Fatalf("call %d UA=%q want Configurator/2.18", i, ua)
		}
	}
}
