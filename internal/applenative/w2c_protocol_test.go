package applenative

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"howett.net/plist"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

func TestW2CNativeHME_PaginationAndLegacyDomains(t *testing.T) {
	benignPayload := `{
		"success": true,
		"result": {
			"hasMore": false,
			"has_more": null,
			"next": null,
			"cursor": "",
			"nextCursor": [],
			"nextPage": {},
			"offset": 0,
			"page": 1,
			"pagination": {"hasMore": false, "page": 1, "offset": 0, "next": "", "total": 4},
			"hmeEmails": [
				{"hme": "alpha@icloud.com", "forwardToEmail": "owner@icloud.com", "isActive": true, "anonymousId": "id-1"},
				{"hme": "legacy@me.com", "forwardToEmail": "owner@icloud.com", "isActive": true, "anonymousId": "id-2"},
				{"hme": "vintage@mac.com", "forwardToEmail": "owner@icloud.com", "isActive": false, "anonymousId": "id-3"},
				{"hme": "relay@privaterelay.appleid.com", "forwardToEmail": "owner@icloud.com", "isActive": true, "anonymousId": "id-4"}
			]
		}
	}`
	list, err := decodeNativeHMEList([]byte(benignPayload), http.StatusOK)
	if err != nil {
		t.Fatalf("decodeNativeHMEList benign payload failed: %v", err)
	}
	if len(list.Aliases) != 3 {
		t.Fatalf("len(list.Aliases) = %d, want 3 (privaterelay skipped, icloud/me/mac retained)", len(list.Aliases))
	}
	wantAddrs := []string{"alpha@icloud.com", "legacy@me.com", "vintage@mac.com"}
	for i, want := range wantAddrs {
		if list.Aliases[i].HME != want {
			t.Fatalf("alias[%d] = %q, want %q", i, list.Aliases[i].HME, want)
		}
	}

	rejectCases := []struct {
		name string
		body string
	}{
		{"hasMore_true", `{"success":true,"result":{"hasMore":true,"hmeEmails":[]}}`},
		{"hasMore_nonbool", `{"success":true,"result":{"hasMore":"false","hmeEmails":[]}}`},
		{"next_nonempty", `{"success":true,"result":{"next":"cursor-2","hmeEmails":[]}}`},
		{"offset_positive", `{"success":true,"result":{"offset":10,"hmeEmails":[]}}`},
		{"offset_negative", `{"success":true,"result":{"offset":-1,"hmeEmails":[]}}`},
		{"page_two", `{"success":true,"result":{"page":2,"hmeEmails":[]}}`},
		{"pagination_true", `{"success":true,"result":{"pagination":true,"hmeEmails":[]}}`},
		{"pagination_nested_hasMore", `{"success":true,"result":{"pagination":{"hasMore":true},"hmeEmails":[]}}`},
		{"pagination_nested_page2", `{"success":true,"result":{"pagination":{"page":2},"hmeEmails":[]}}`},
		{"totalPages_two", `{"success":true,"result":{"pagination":{"page":1,"totalPages":2},"hmeEmails":[]}}`},
		{"pageCount_two", `{"success":true,"result":{"pageCount":2,"hmeEmails":[]}}`},
		{"hasNextPage_true", `{"success":true,"result":{"hasNextPage":true,"hmeEmails":[]}}`},
		{"nextOffset_nonempty", `{"success":true,"result":{"nextOffset":20,"hmeEmails":[]}}`},
		{"bookmark_nonempty", `{"success":true,"result":{"bookmark":"bm-2","hmeEmails":[]}}`},
		{"page_float", `{"success":true,"result":{"page":1.5,"hmeEmails":[]}}`},
		{"offset_float", `{"success":true,"result":{"offset":0.0,"hmeEmails":[]}}`},
		{"pagination_unknown_key", `{"success":true,"result":{"pagination":{"page":1,"remaining":3},"hmeEmails":[]}}`},
		{"limit_truncated_without_completion", `{"success":true,"result":{"limit":1,"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`},
		{"pageSize_truncated_without_completion", `{"success":true,"result":{"pagination":{"page":1,"pageSize":1},"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`},
		{"nonempty_with_totalPages_zero", `{"success":true,"result":{"limit":1,"totalPages":0,"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`},
		{"nested_entry_hasMore_false_not_completion", `{"success":true,"result":{"limit":1,"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1","hasMore":false}]}}`},
		{"unrelated_meta_hasMore_false_not_completion", `{"success":true,"result":{"limit":1,"meta":{"hasMore":false},"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`},
		{"total_mismatch", `{"success":true,"result":{"pagination":{"hasMore":false,"total":5},"hmeEmails":[]}}`},
		{"disallowed_domain", `{"success":true,"result":{"hmeEmails":[{"hme":"x@evil.example.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := decodeNativeHMEList([]byte(tc.body), http.StatusOK); !errors.Is(err, apple.ErrInvalidResponse) {
				t.Fatalf("decodeNativeHMEList(%s) err = %v, want ErrInvalidResponse", tc.name, err)
			}
		})
	}

	// Verify explicit completion markers allow a full page matching limit/pageSize.
	fullPageOK := []string{
		`{"success":true,"result":{"limit":1,"hasMore":false,"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`,
		`{"success":true,"result":{"pagination":{"page":1,"pageSize":1,"totalPages":1},"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`,
		`{"success":true,"result":{"pagination":{"page":1,"pageSize":1,"total":1},"hmeEmails":[{"hme":"a@icloud.com","forwardToEmail":"owner@icloud.com","isActive":true,"anonymousId":"id-1"}]}}`,
	}
	for i, body := range fullPageOK {
		if list, err := decodeNativeHMEList([]byte(body), http.StatusOK); err != nil || len(list.Aliases) != 1 {
			t.Fatalf("fullPageOK[%d] err=%v len=%d", i, err, len(list.Aliases))
		}
	}
}

func TestW2CGSA_HTTPHeadersMirrorAndErrorCodes(t *testing.T) {
	t.Run("mirrors_device_headers_into_http_headers_and_skips_missing", func(t *testing.T) {
		var seenHeaders http.Header
		var seenCPD map[string]any
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenHeaders = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			var reqDoc map[string]any
			_, _ = plist.Unmarshal(raw, &reqDoc)
			if reqMap, ok := reqDoc["Request"].(map[string]any); ok {
				seenCPD, _ = reqMap["cpd"].(map[string]any)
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
				"X-Apple-I-MD":       "otp-w2c",
				"X-Apple-I-MD-M":     "mid-w2c",
				"X-MMe-Device-Id":    "DEV-W2C",
				"X-Apple-I-MD-LU":    "lu-w2c",
				"X-Apple-I-MD-RINFO": "17106176",
			}, nil
		})
		if _, _, err := gsa.grandSlam(context.Background(), map[string]any{"o": "init", "u": "user@icloud.com"}); err != nil {
			t.Fatalf("grandSlam failed: %v", err)
		}
		for k, want := range map[string]string{
			"X-Apple-I-MD":       "otp-w2c",
			"X-Apple-I-MD-M":     "mid-w2c",
			"X-Mme-Device-Id":    "DEV-W2C",
			"X-Apple-I-MD-LU":    "lu-w2c",
			"X-Apple-I-MD-RINFO": "17106176",
		} {
			if got := seenHeaders.Get(k); got != want {
				t.Fatalf("HTTP header %s = %q, want %q", k, got, want)
			}
			if got := seenCPD[k]; got != want {
				t.Fatalf("plist cpd[%s] = %v, want %q", k, got, want)
			}
		}

		// When optional headers are absent, none of them should be synthesized as empty headers.
		seenHeaders = nil
		gsaEmpty := NewGSAClient(rt, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{}, nil
		})
		if _, _, err := gsaEmpty.grandSlam(context.Background(), map[string]any{"o": "init", "u": "user@icloud.com"}); err != nil {
			t.Fatalf("grandSlam (empty headers) failed: %v", err)
		}
		for _, k := range []string{"X-Apple-I-MD", "X-Apple-I-MD-M", "X-Mme-Device-Id", "X-Apple-I-MD-LU", "X-Apple-I-MD-RINFO"} {
			if got := seenHeaders.Get(k); got != "" {
				t.Fatalf("expected absent HTTP header %s, got %q", k, got)
			}
		}
	})

	t.Run("gsaErrorKind_covers_new_codes_without_false_account_lock", func(t *testing.T) {
		cases := []struct {
			ec       int64
			wantKind error
			wantRisk error
		}{
			{-20208, ErrAccountLocked, ErrAccountLocked},
			{-22420, ErrSignInRestricted, ErrSignInRestricted},
			{-22422, ErrSignInRestricted, ErrSignInRestricted},
			{-28043, ErrDeviceIdentityRequired, nil},
			{-29004, ErrInvalidCredentials, nil},
		}
		for _, tc := range cases {
			got := gsaErrorKind(tc.ec)
			if !errors.Is(got, tc.wantKind) {
				t.Errorf("gsaErrorKind(%d) = %v, want %v", tc.ec, got, tc.wantKind)
			}
			err := &GSAStatusError{Code: tc.ec, Kind: got}
			if risk := AccountRiskEvidence(err); risk != tc.wantRisk {
				t.Errorf("AccountRiskEvidence(%d) = %v, want %v", tc.ec, risk, tc.wantRisk)
			}
		}

		// Verify RefreshAppToken propagates -28043 as ErrDeviceIdentityRequired and not ErrAccountLocked.
		client := NewGSAClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := `<?xml version="1.0"?><plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>-28043</integer></dict></dict></dict></plist>`
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		}), time.Second, func(context.Context) (map[string]string, error) { return map[string]string{}, nil })
		_, err := client.RefreshAppToken(context.Background(), "123", domain.NativeGSAAppSession{
			IdentityToken: "idms",
			SessionKey:    make([]byte, 32),
			Ticket:        []byte("ticket"),
		}, TokenICloud)
		if !errors.Is(err, ErrDeviceIdentityRequired) {
			t.Fatalf("RefreshAppToken(-28043) = %v, want ErrDeviceIdentityRequired", err)
		}
		if errors.Is(err, ErrAccountLocked) || AccountRiskEvidence(err) != nil {
			t.Fatalf("RefreshAppToken(-28043) must not classify as lock/risk: %v", err)
		}
	})
}

func makeTestAPSCredentials(t *testing.T) *APSCredentials {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test-aps-device"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("x509.CreateCertificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	creds, err := ParseAPSCredentials(certPEM, keyPEM, time.Now())
	if err != nil {
		t.Fatalf("ParseAPSCredentials: %v", err)
	}
	return creds
}

func TestW2CAPS_DefaultHeartbeatAndConnectAck(t *testing.T) {
	if apsDefaultHeartbeat != 4*time.Minute {
		t.Fatalf("apsDefaultHeartbeat = %s, want 4m0s", apsDefaultHeartbeat)
	}
	for i := 0; i < 16; i++ {
		d := apsJitteredHeartbeat(apsDefaultHeartbeat)
		if d < 212*time.Second || d > 268*time.Second {
			t.Fatalf("apsJitteredHeartbeat(4m) out of expected ±11.67%% range [3m32s, 4m28s]: %s", d)
		}
	}

	creds := makeTestAPSCredentials(t)
	token := bytes.Repeat([]byte{0x42}, 32)

	cases := []struct {
		name    string
		ack     apsFrame
		wantErr error
	}{
		{
			name:    "status_0x00_ok",
			ack:     apsFrame{apsConnectAck, []apsField{{1, []byte{0}}}},
			wantErr: nil,
		},
		{
			name:    "status_0x02_transient_connection",
			ack:     apsFrame{apsConnectAck, []apsField{{1, []byte{2}}}},
			wantErr: ErrAPSConnection,
		},
		{
			name:    "redirect_server_transient_connection",
			ack:     apsFrame{apsConnectAck, []apsField{{1, []byte{1}}, {2, []byte("17-courier.push.apple.com")}}},
			wantErr: ErrAPSConnection,
		},
		{
			name:    "status_0x01_credential_rejected",
			ack:     apsFrame{apsConnectAck, []apsField{{1, []byte{1}}}},
			wantErr: ErrAPSCredential,
		},
		{
			name:    "status_0x03_credential_rejected",
			ack:     apsFrame{apsConnectAck, []apsField{{1, []byte{3}}}},
			wantErr: ErrAPSCredential,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			defer serverConn.Close()

			serverErr := make(chan error, 1)
			go func() {
				defer close(serverErr)
				req, err := readAPSFrame(serverConn)
				if err != nil {
					serverErr <- err
					return
				}
				if req.command != apsConnect {
					serverErr <- errors.New("unexpected command")
					return
				}
				serverErr <- writeAPSFrame(serverConn, tc.ack)
			}()

			gotToken, err := apsConnectCourier(creds, clientConn, func(f apsFrame) error {
				return writeAPSFrame(clientConn, f)
			}, token)
			if sErr := <-serverErr; sErr != nil {
				t.Fatalf("server error: %v", sErr)
			}
			if tc.wantErr == nil {
				if err != nil {
					t.Fatalf("apsConnectCourier unexpected error: %v", err)
				}
				if !bytes.Equal(gotToken, token) {
					t.Fatalf("returned token mismatch")
				}
			} else if !errors.Is(err, tc.wantErr) {
				t.Fatalf("apsConnectCourier err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestGSAUserAgentNormalization(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty_returns_empty",
			in:   "",
			want: "",
		},
		{
			name: "whitespace_only_returns_empty",
			in:   " \t\r\n\u00a0 ",
			want: "",
		},
		{
			name: "rewrites_akd_cfnetwork_prefix",
			in:   "akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
			want: "com.apple.akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
		},
		{
			name: "rewrites_case_insensitive_with_unicode_whitespace",
			in:   "  AKD/1.0\t\u00a0 cfnetwork/1568.300.101 Darwin/24.2.0  ",
			want: "com.apple.akd/1.0 cfnetwork/1568.300.101 Darwin/24.2.0",
		},
		{
			name: "preserves_already_qualified_bundle_ua",
			in:   "com.apple.akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
			want: "com.apple.akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
		},
		{
			name: "preserves_bare_akd",
			in:   "akd/1.0",
			want: "akd/1.0",
		},
		{
			name: "preserves_cfnetwork_without_version",
			in:   "akd/1.0 CFNetwork/",
			want: "akd/1.0 CFNetwork/",
		},
		{
			name: "preserves_cfnetwork_followed_by_space",
			in:   "akd/1.0 CFNetwork/ Darwin/24.2.0",
			want: "akd/1.0 CFNetwork/ Darwin/24.2.0",
		},
		{
			name: "preserves_cfnetwork_followed_by_unicode_space",
			in:   "akd/1.0 CFNetwork/\u00a0Darwin/24.2.0",
			want: "akd/1.0 CFNetwork/\u00a0Darwin/24.2.0",
		},
		{
			name: "preserves_other_ua",
			in:   "AuthKit/1.0 CFNetwork/1410.1 Darwin/22.6.0",
			want: "AuthKit/1.0 CFNetwork/1410.1 Darwin/22.6.0",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeGSAUserAgent(tc.in); got != tc.want {
				t.Fatalf("normalizeGSAUserAgent(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	const wantUA = "com.apple.akd/1.0 CFNetwork/1410.1 Darwin/22.6.0"
	var seenGrandSlamUA string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seenGrandSlamUA = r.Header.Get("User-Agent")
		respPlist, _ := plist.Marshal(map[string]any{
			"Response": map[string]any{"Status": map[string]any{"ec": 0}},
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
			"User-Agent":        "akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
			"X-Mme-Client-Info": "<MacBookAir8,2> <Mac OS X;13.6.7;22G720> <com.apple.akd/1.0>",
		}, nil
	})

	// NewGSAClient.Headers normalizes User-Agent.
	gotHeaders, err := gsa.Headers(context.Background())
	if err != nil {
		t.Fatalf("gsa.Headers failed: %v", err)
	}
	if gotHeaders["User-Agent"] != wantUA {
		t.Fatalf("gsa.Headers User-Agent = %q, want %q", gotHeaders["User-Agent"], wantUA)
	}

	// grandSlam normalizes User-Agent on wire.
	if _, _, err := gsa.grandSlam(context.Background(), map[string]any{"o": "init", "u": "user@icloud.com"}); err != nil {
		t.Fatalf("grandSlam failed: %v", err)
	}
	if seenGrandSlamUA != wantUA {
		t.Fatalf("grandSlam User-Agent = %q, want %q", seenGrandSlamUA, wantUA)
	}

	// twoFactorHeaders normalizes User-Agent even when bypassing NewGSAClient.
	rawGSA := &GSAClient{
		client: gsa.client,
		headers: func(context.Context) (map[string]string, error) {
			return map[string]string{
				"user-agent":        "akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
				"X-Mme-Client-Info": "<MacBookAir8,2> <Mac OS X;13.6.7;22G720> <com.apple.akd/1.0>",
			}, nil
		},
	}
	tfHeaders, err := rawGSA.twoFactorHeaders(context.Background(), &GSALogin{ADSID: "adsid-1", idms: "idms-1"})
	if err != nil {
		t.Fatalf("twoFactorHeaders failed: %v", err)
	}
	if tfHeaders["User-Agent"] != wantUA {
		t.Fatalf("twoFactorHeaders User-Agent = %q, want %q", tfHeaders["User-Agent"], wantUA)
	}
	if _, dup := tfHeaders["user-agent"]; dup {
		t.Fatalf("twoFactorHeaders left duplicate lowercase user-agent key: %v", tfHeaders)
	}

	// applyAuthKitDeviceHeaders normalizes persona.HardwareProfile.AKDUserAgent.
	devReq, _ := http.NewRequest(http.MethodPost, authKitPostDataURL, nil)
	gsa.applyAuthKitDeviceHeaders(devReq, map[string]string{
		"X-Mme-Client-Info": "<MacBookAir8,2> <Mac OS X;13.6.7;22G720> <com.apple.akd/1.0>",
		"User-Agent":        "akd/1.0 CFNetwork/1410.1 Darwin/22.6.0",
	})
	if got := devReq.Header.Get("User-Agent"); !strings.HasPrefix(got, "com.apple.akd/1.0 CFNetwork/") {
		t.Fatalf("applyAuthKitDeviceHeaders User-Agent = %q, want com.apple.akd/1.0 CFNetwork/...", got)
	}

	// repairHeaders normalizes persona.HardwareProfile.AKDUserAgent.
	repHeaders, err := gsa.repairHeaders(context.Background(), &gsaRepairSession{}, gsaOrigin+gsaRepairPath, "application/json", "", "", false)
	if err != nil {
		t.Fatalf("repairHeaders failed: %v", err)
	}
	if got := repHeaders["User-Agent"]; !strings.HasPrefix(got, "com.apple.akd/1.0 CFNetwork/") {
		t.Fatalf("repairHeaders User-Agent = %q, want com.apple.akd/1.0 CFNetwork/...", got)
	}
}
