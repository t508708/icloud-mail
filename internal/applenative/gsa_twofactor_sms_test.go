package applenative

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"

	"icloud-api/internal/applenative/srp"
)

func TestAuthResponseError28248Priority(t *testing.T) {
	hdr := http.Header{"Content-Type": {"application/json"}}

	// -28248 must win over earlier unknown 0-priority codes in the same payload.
	bodyMasked := []byte(`{"serviceErrors":[{"code":"-20001","message":"generic"},{"code":"-28248","message":"cannot send"}]}`)
	err := authResponseErrorWithContext("phone_discovery", "", "/auth", http.StatusInternalServerError, hdr, bodyMasked, false)
	if !errors.Is(err, ErrUpstreamService) || !IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("expected IsPhoneDiscoveryUnavailableError=true (ErrUpstreamService), got %v", err)
	}

	// -28248 in errors array after unknown code in serviceErrors must still win.
	bodyErrors := []byte(`{"serviceErrors":[{"code":"0"}],"errors":[{"code":"-28248"}]}`)
	err = authResponseErrorWithContext("phone_discovery", "", "/auth", http.StatusInternalServerError, hdr, bodyErrors, false)
	if !IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("expected IsPhoneDiscoveryUnavailableError=true from errors array, got %v", err)
	}

	// Higher-priority errors (ErrAccountLocked / ErrSignInRestricted) must override -28248.
	bodyLocked := []byte(`{"serviceErrors":[{"code":"-28248"},{"code":"-20208"}]}`)
	err = authResponseErrorWithContext("phone_discovery", "", "/auth", http.StatusInternalServerError, hdr, bodyLocked, false)
	if !errors.Is(err, ErrAccountLocked) || IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("expected ErrAccountLocked to outrank -28248, got %v", err)
	}

	bodyRestricted := []byte(`{"serviceErrors":[{"code":"-28248"},{"code":"-20283"}]}`)
	err = authResponseErrorWithContext("phone_discovery", "", "/auth", http.StatusInternalServerError, hdr, bodyRestricted, false)
	if !errors.Is(err, ErrSignInRestricted) || IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("expected ErrSignInRestricted to outrank -28248, got %v", err)
	}
}

func TestDiscoverPhones28248AndSendSMSCodeWithDiscovery(t *testing.T) {
	var authWithSession atomic.Bool
	authWithSession.Store(true)
	var smsBody atomic.Value
	smsBody.Store(`{
		"trustedPhoneNumbers": [{
			"id": 1,
			"numberWithDialCode": "+86 •••• •••• 01",
			"lastTwoDigits": "01",
			"pushMode": "sms"
		}]
	}`)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/auth":
			w.Header().Set("Content-Type", "application/json")
			if authWithSession.Load() {
				w.Header().Set("scnt", "scnt-28248")
				w.Header().Set("X-Apple-ID-Session-Id", "sess-28248")
			}
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{
				"direct": {
					"twoSV": {
						"phoneNumberVerification": {
							"noTrustedDevices": true,
							"phoneNumber": {
								"id": 1,
								"numberWithDialCode": "+86 138••••01",
								"obfuscatedNumber": "••••••01",
								"lastTwoDigits": "01",
								"pushMode": "sms"
							}
						}
					}
				},
				"serviceErrors": [{"code": "-20001"}, {"code": "-28248", "message": "Verification codes can't be sent"}]
			}`)
		case r.Method == http.MethodPut && r.URL.Path == "/auth/verify/phone":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-sms-sent")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-sms-sent")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, smsBody.Load().(string))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewGSAClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
		}, nil
	})

	// secondaryAuth with web session headers -> sets webAuthReady = true and returns parsed phones + error.
	state := &GSALogin{ADSID: "adsid-1", idms: "idms-1", Continuation: "secondaryAuth"}
	discovery, err := client.DiscoverPhones(context.Background(), state)
	if !errors.Is(err, ErrUpstreamService) || !IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("DiscoverPhones err = %v, want ErrUpstreamService(-28248)", err)
	}
	if discovery.AutoSent {
		t.Fatal("AutoSent = true on -28248 error, want false")
	}
	if !discovery.NoTrustedDevices || len(discovery.Phones) != 1 || discovery.Phones[0].ID != 1 || discovery.Phones[0].LastTwoDigits != "01" {
		t.Fatalf("unexpected discovery from -28248 body: %+v", discovery)
	}
	if !state.HasWebVerificationSession() {
		t.Fatal("expected state.HasWebVerificationSession() == true for secondaryAuth with scnt/session headers on -28248")
	}

	// trustedDeviceSecondaryAuth on -28248 must NOT flip webAuthReady to true.
	tdState := &GSALogin{ADSID: "adsid-td", idms: "idms-td", Continuation: "trustedDeviceSecondaryAuth"}
	tdDiscovery, tdErr := client.DiscoverPhones(context.Background(), tdState)
	if !IsPhoneDiscoveryUnavailableError(tdErr) {
		t.Fatalf("trustedDeviceSecondaryAuth err = %v, want -28248", tdErr)
	}
	if len(tdDiscovery.Phones) != 1 {
		t.Fatalf("expected parsed phones on trustedDeviceSecondaryAuth -28248, got %+v", tdDiscovery)
	}
	if tdState.HasWebVerificationSession() || tdState.webAuthReady {
		t.Fatal("trustedDeviceSecondaryAuth must not set webAuthReady on -28248")
	}

	// secondaryAuth WITHOUT scnt/session headers must NOT set webAuthReady.
	authWithSession.Store(false)
	noSessState := &GSALogin{ADSID: "adsid-nosess", idms: "idms-nosess", Continuation: "secondaryAuth"}
	_, noSessErr := client.DiscoverPhones(context.Background(), noSessState)
	if !IsPhoneDiscoveryUnavailableError(noSessErr) {
		t.Fatalf("no-session err = %v, want -28248", noSessErr)
	}
	if noSessState.HasWebVerificationSession() || noSessState.webAuthReady {
		t.Fatal("secondaryAuth without scnt/session headers must not set webAuthReady")
	}
	authWithSession.Store(true)

	// SendSMSCodeWithDiscovery extracts phone metadata from PUT /auth/verify/phone.
	smsDiscovery, err := client.SendSMSCodeWithDiscovery(context.Background(), state, 1)
	if err != nil {
		t.Fatalf("SendSMSCodeWithDiscovery: %v", err)
	}
	if len(smsDiscovery.Phones) != 1 || smsDiscovery.Phones[0].ID != 1 || !strings.Contains(smsDiscovery.Phones[0].Number, "01") {
		t.Fatalf("unexpected SendSMSCodeWithDiscovery phones: %+v", smsDiscovery)
	}

	// Non-JSON / empty body must NOT fail SMS send; returns empty PhoneDiscovery and nil error.
	smsBody.Store("not-json-body")
	emptyDiscovery, err := client.SendSMSCodeWithDiscovery(context.Background(), state, 1)
	if err != nil {
		t.Fatalf("SendSMSCodeWithDiscovery with non-JSON body must still succeed, got err=%v", err)
	}
	if len(emptyDiscovery.Phones) != 0 {
		t.Fatalf("expected empty PhoneDiscovery for unparseable body, got %+v", emptyDiscovery)
	}
}

func encryptMockSPD(t *testing.T, key []byte, doc map[string]any) []byte {
	t.Helper()
	plain, err := plist.Marshal(doc, plist.BinaryFormat)
	if err != nil {
		t.Fatalf("marshal spd: %v", err)
	}
	pad := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append(plain, bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(gsaMAC(key, "extra data key:"))
	if err != nil {
		t.Fatalf("aes cipher: %v", err)
	}
	iv := gsaMAC(key, "extra data iv:")[:aes.BlockSize]
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out
}

func padBigInt256(v *big.Int) []byte {
	out := make([]byte, 256)
	if v == nil {
		return out
	}
	b := v.Bytes()
	if len(b) >= 256 {
		return b[len(b)-256:]
	}
	copy(out[256-len(b):], b)
	return out
}

type mockGSASRPConfig struct {
	password         string
	continuation     string
	adsid            string
	idms             string
	pet              string
	includeAllTokens bool
	emitHeaderTokens bool
	completeStatus   int
}

func serveMockGSASRP(t *testing.T, cfg *mockGSASRPConfig) http.HandlerFunc {
	t.Helper()
	params := srp.NewParams()
	salt := []byte("0123456789abcdef")
	bExp := big.NewInt(17)
	var sessionKey []byte
	var pubA *big.Int
	sk := bytes.Repeat([]byte{0x42}, 32)

	return func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		var doc map[string]any
		if _, err := plist.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal gsa req: %v", err)
		}
		reqDoc := familyObject(doc["Request"])
		op := familyString(reqDoc["o"])
		w.Header().Set("Content-Type", "text/x-xml-plist")
		switch op {
		case "init":
			derived, err := deriveGSAKey([]byte(cfg.password), "s2k", salt, 1000)
			if err != nil {
				t.Fatalf("deriveGSAKey: %v", err)
			}
			x := params.DeriveX(salt, derived)
			v := new(big.Int).Exp(params.G, x, params.N)
			kHashInput := append(padBigInt256(params.N), padBigInt256(params.G)...)
			kDigest := sha256.Sum256(kHashInput)
			kVal := new(big.Int).SetBytes(kDigest[:])

			gb := new(big.Int).Exp(params.G, bExp, params.N)
			challengeB := new(big.Int).Mod(new(big.Int).Add(new(big.Int).Mul(kVal, v), gb), params.N)
			aBytes, _ := reqDoc["A2k"].([]byte)
			pubA = new(big.Int).SetBytes(aBytes)
			uHashInput := append(padBigInt256(pubA), padBigInt256(challengeB)...)
			uDigest := sha256.Sum256(uHashInput)
			uVal := new(big.Int).SetBytes(uDigest[:])
			vu := new(big.Int).Exp(v, uVal, params.N)
			av := new(big.Int).Mod(new(big.Int).Mul(pubA, vu), params.N)
			S := new(big.Int).Exp(av, bExp, params.N)
			sHash := sha256.Sum256(padBigInt256(S))
			sessionKey = sHash[:]

			resp, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0)},
					"sp":     "s2k",
					"s":      salt,
					"i":      int64(1000),
					"B":      padBigInt256(challengeB),
					"c":      "mock-challenge",
				},
			}, plist.XMLFormat)
			_, _ = w.Write(resp)
		case "complete":
			if cfg.completeStatus != 0 && cfg.completeStatus != http.StatusOK {
				w.WriteHeader(cfg.completeStatus)
				return
			}
			m1, _ := reqDoc["M1"].([]byte)
			m2Input := append(padBigInt256(pubA), m1...)
			m2Input = append(m2Input, sessionKey...)
			m2 := sha256.Sum256(m2Input)
			tokenMap := map[string]any{}
			if cfg.pet != "" {
				tokenMap[TokenPET] = map[string]any{"token": cfg.pet}
			}
			if cfg.includeAllTokens {
				tokenMap[TokenICloud] = map[string]any{"token": "icloud-pre"}
				tokenMap[TokenICloudMail] = map[string]any{"token": "mail-pre"}
				tokenMap[TokenFamily] = map[string]any{"token": "family-pre"}
				tokenMap[TokenStorageBuy] = map[string]any{"token": "storage-pre"}
				tokenMap[TokenAppleIDAuth] = map[string]any{"token": "appleid-pre"}
				tokenMap[TokenHeartbeat] = map[string]any{"token": "hb-pre"}
			}
			if cfg.emitHeaderTokens {
				w.Header().Set("X-Apple-PE-Token", base64.StdEncoding.EncodeToString([]byte(cfg.adsid+":GTMd-hdr")))
				w.Header().Set("X-Apple-HB-Token", base64.StdEncoding.EncodeToString([]byte(cfg.adsid+":hb-hdr")))
				w.Header().Add("X-Apple-GS-Token", base64.StdEncoding.EncodeToString([]byte(TokenPET+":GTMd-gs-hdr")))
				w.Header().Add("X-Apple-GS-Token", base64.StdEncoding.EncodeToString([]byte("com.apple.gs.other:other-gs")))
			}
			spd := encryptMockSPD(t, sessionKey, map[string]any{
				"dsid":        "123456789",
				"adsid":       cfg.adsid,
				"GsIdmsToken": cfg.idms,
				"sk":          sk,
				"c":           []byte("ticket-1"),
				"t":           tokenMap,
			})
			resp, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0), "au": cfg.continuation},
					"M2":     m2[:],
					"spd":    spd,
				},
			}, plist.XMLFormat)
			_, _ = w.Write(resp)
		case "apptokens":
			apps, _ := reqDoc["app"].([]any)
			tokens := map[string]any{}
			for _, app := range apps {
				svcName := familyString(app)
				tokens[svcName] = map[string]any{"token": "tok-" + svcName}
			}
			plain, _ := plist.Marshal(map[string]any{"t": tokens}, plist.BinaryFormat)
			block, _ := aes.NewCipher(sk)
			gcm, _ := cipher.NewGCMWithNonceSize(block, 16)
			nonce := bytes.Repeat([]byte{0x11}, 16)
			et := append([]byte("XYZ"), nonce...)
			et = append(et, gcm.Seal(nil, nonce, plain, []byte("XYZ"))...)
			resp, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0)},
					"et":     et,
				},
			}, plist.XMLFormat)
			_, _ = w.Write(resp)
		default:
			http.NotFound(w, r)
		}
	}
}

func TestLoginOnceClearsPre2FATokensAndVerifyCodeSetsWeb2FAVerified(t *testing.T) {
	cfg := &mockGSASRPConfig{
		password:         "Secret!123",
		continuation:     "secondaryAuth",
		adsid:            "adsid-sms-1",
		idms:             "idms-pre-2fa",
		pet:              "GTMd-pre-2fa-untrusted",
		includeAllTokens: true,
		emitHeaderTokens: true,
	}
	gsaHandler := serveMockGSASRP(t, cfg)

	var seenTrustIdentityToken string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/grandslam/GsService2":
			gsaHandler(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/auth":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-1")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-1")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"serviceErrors": [{"code": "-28248"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/auth/verify/phone/securitycode":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-2")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-2")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"success": 0}`)
		case r.Method == http.MethodGet && r.URL.Path == "/grandslam/GsService2/validate":
			w.Header().Set("Content-Type", "text/x-xml-plist")
			w.WriteHeader(http.StatusOK)
			resp, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{"Status": map[string]any{"ec": int64(0)}},
			}, plist.XMLFormat)
			_, _ = w.Write(resp)
		case r.Method == http.MethodGet && r.URL.Path == "/auth/2sv/trust":
			seenTrustIdentityToken = r.Header.Get("X-Apple-Identity-Token")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewGSAClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
		}, nil
	})

	state, err := client.Login(context.Background(), "sms-user@gmail.com", []byte("Secret!123"))
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if state.Continuation != "secondaryAuth" {
		t.Fatalf("Continuation = %q, want secondaryAuth", state.Continuation)
	}
	if got := state.PasswordEquivalentToken(); got != "" {
		t.Fatalf("pre-2FA TokenPET must be cleared when Continuation != \"\", got %q", got)
	}
	if got := state.HeartbeatToken(); got != "" {
		t.Fatalf("pre-2FA TokenHeartbeat must be cleared when Continuation != \"\", got %q", got)
	}
	for _, svc := range []string{TokenPET, TokenICloud, TokenICloudMail, TokenFamily, TokenStorageBuy, TokenAppleIDAuth, TokenHeartbeat} {
		if tok := state.Tokens[svc]; tok != "" {
			t.Fatalf("pre-2FA token %s must be cleared, got %q", svc, tok)
		}
	}
	if cached := state.CachedGSTokens(); len(cached) != 0 {
		t.Fatalf("pre-2FA cachedGSTokens must be cleared, got %v", cached)
	}

	if _, err := client.DiscoverPhones(context.Background(), state); !IsPhoneDiscoveryUnavailableError(err) {
		t.Fatalf("expected -28248 discovery error, got %v", err)
	}
	if err := client.VerifyCode(context.Background(), state, MethodSMS, 1, "123456"); err != nil {
		t.Fatalf("VerifyCode(MethodSMS): %v", err)
	}
	if !state.Web2FAVerified() {
		t.Fatal("expected state.Web2FAVerified() == true after /auth/verify/phone/securitycode")
	}
	if err := client.TrustWebAuthSession(context.Background(), state); err != nil {
		t.Fatalf("TrustWebAuthSession: %v", err)
	}
	wantToken := base64.StdEncoding.EncodeToString([]byte(cfg.adsid + ":" + cfg.idms))
	if seenTrustIdentityToken != wantToken {
		t.Fatalf("2sv/trust X-Apple-Identity-Token = %q, want %q", seenTrustIdentityToken, wantToken)
	}
	state.Clear()
	if state.Web2FAVerified() {
		t.Fatal("expected state.Web2FAVerified() == false after Clear()")
	}

	// Native /grandslam/GsService2/validate path must NOT set web2FAVerified.
	nativeState := &GSALogin{ADSID: cfg.adsid, idms: cfg.idms, Continuation: "trustedDeviceSecondaryAuth"}
	if err := client.VerifyCode(context.Background(), nativeState, MethodTrustedDevice, 0, "654321"); err != nil {
		t.Fatalf("VerifyCode(/validate): %v", err)
	}
	if nativeState.Web2FAVerified() {
		t.Fatal("native /grandslam/GsService2/validate must not set web2FAVerified")
	}
}

func TestLoginAfter2FAWithStatePreventsStaleGTMdResurrection(t *testing.T) {
	cfg := &mockGSASRPConfig{
		password:     "Secret!123",
		continuation: "",
		adsid:        "adsid-relogin",
		idms:         "idms-relogin",
		pet:          "",
	}
	var gsaCalls atomic.Int32
	gsaHandler := serveMockGSASRP(t, cfg)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/grandslam/GsService2" {
			gsaCalls.Add(1)
			gsaHandler(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	client := NewGSAClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "com.apple.akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
		}, nil
	})
	client.grandSlamRetryDelay = func(int) time.Duration { return 0 }

	newWebVerifiedPrev := func() *GSALogin {
		return &GSALogin{
			DSID:           "123456789",
			ADSID:          "adsid-relogin",
			PET:            "GTMd-stale-untrusted",
			Country:        "US",
			scnt:           "scnt-prev",
			authSessionID:  "sess-prev",
			webAuthReady:   true,
			web2FAVerified: true,
			Tokens: map[string]string{
				TokenPET:       "GTMd-stale-untrusted",
				TokenHeartbeat: "hb-prev",
			},
			cachedGSTokens: map[string]string{
				TokenPET:                 "GTMd-stale-untrusted",
				"com.apple.gs.extra.app": "extra-tok",
			},
		}
	}

	t.Run("web2FAVerified_forbids_empty_password_shortcut_and_failure_fallback", func(t *testing.T) {
		prev := newWebVerifiedPrev()
		if !prev.HasDirectSessionTokens() {
			t.Fatal("precondition: prev must satisfy HasDirectSessionTokens()")
		}
		cfg.completeStatus = http.StatusServiceUnavailable
		gsaCalls.Store(0)

		got, err := client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", nil)
		if err == nil || got != nil {
			t.Fatalf("expected error without stale GTMd fallback when Web2FAVerified, got state=%+v err=%v", got, err)
		}
		if gsaCalls.Load() == 0 {
			t.Fatal("expected real SRP attempt instead of empty-password shortcut when Web2FAVerified")
		}
		// Even with non-empty password, upstream 503 must NOT resurrect stale GTMd.
		got, err = client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", []byte("Secret!123"))
		if err == nil || got != nil {
			t.Fatalf("expected error without stale GTMd fallback on 503 when Web2FAVerified, got state=%+v err=%v", got, err)
		}
		if prev.PET != "GTMd-stale-untrusted" || prev.Tokens[TokenPET] != "GTMd-stale-untrusted" {
			t.Fatal("LoginAfter2FAWithState must not mutate caller prev")
		}
	})

	t.Run("web2FAVerified_success_without_new_PET_never_merges_stale_GTMd", func(t *testing.T) {
		prev := newWebVerifiedPrev()
		cfg.completeStatus = http.StatusOK
		cfg.pet = ""

		got, err := client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", []byte("Secret!123"))
		if err != nil {
			t.Fatalf("LoginAfter2FAWithState failed: %v", err)
		}
		if got.PET != "" || got.Tokens[TokenPET] != "" || got.PasswordEquivalentToken() != "" {
			t.Fatalf("stale GTMd PET leaked into post-2FA state: PET=%q Tokens[PET]=%q", got.PET, got.Tokens[TokenPET])
		}
		if got.CachedGSTokens()[TokenPET] != "" {
			t.Fatalf("stale GTMd PET leaked into cachedGSTokens: %v", got.CachedGSTokens())
		}
		if got.HeartbeatToken() != "hb-prev" {
			t.Fatalf("expected non-PET HeartbeatToken preserved via safePrev, got %q", got.HeartbeatToken())
		}
		if got.CachedGSTokens()["com.apple.gs.extra.app"] != "extra-tok" {
			t.Fatalf("expected non-PET cachedGSTokens preserved, got %v", got.CachedGSTokens())
		}
	})

	t.Run("web2FAVerified_success_with_fresh_GSt5_PET", func(t *testing.T) {
		prev := newWebVerifiedPrev()
		cfg.completeStatus = http.StatusOK
		cfg.pet = "GSt5-fresh-trusted"

		got, err := client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", []byte("Secret!123"))
		if err != nil {
			t.Fatalf("LoginAfter2FAWithState failed: %v", err)
		}
		if got.PasswordEquivalentToken() != "GSt5-fresh-trusted" {
			t.Fatalf("PET = %q, want GSt5-fresh-trusted", got.PasswordEquivalentToken())
		}
	})

	t.Run("non_web2FA_prev_preserves_existing_direct_token_shortcut_and_fallback", func(t *testing.T) {
		prev := newWebVerifiedPrev()
		prev.web2FAVerified = false
		gsaCalls.Store(0)

		got, err := client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", nil)
		if err != nil {
			t.Fatalf("expected direct-token shortcut for non-web2FA prev, got err=%v", err)
		}
		if gsaCalls.Load() != 0 || got.PasswordEquivalentToken() != "GTMd-stale-untrusted" {
			t.Fatalf("expected zero SRP calls and cloned direct token, calls=%d PET=%q", gsaCalls.Load(), got.PasswordEquivalentToken())
		}

		cfg.completeStatus = http.StatusServiceUnavailable
		got, err = client.LoginAfter2FAWithState(context.Background(), prev, "user@icloud.com", []byte("Secret!123"))
		if err != nil || got == nil || got.PasswordEquivalentToken() != "GTMd-stale-untrusted" {
			t.Fatalf("expected fallback for non-web2FA prev on transient 503, got state=%+v err=%v", got, err)
		}
	})
}

func TestTrustWebSessionPropagatesRiskBlocked(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		status    int
		body      string
		wantCode  string
		wantError error
	}{
		{
			name:      "trust_2sv_returns_22421_risk_blocked",
			status:    http.StatusPreconditionFailed,
			body:      `{"serviceErrors":[{"code":"-22421","message":"Your request could not be completed at this time."}]}`,
			wantCode:  "-22421",
			wantError: ErrRiskBlocked,
		},
		{
			name:      "trust_2sv_returns_22410_risk_blocked_on_http_200",
			status:    http.StatusOK,
			body:      `{"serviceErrors":[{"code":"-22410","message":"Cannot complete action."}]}`,
			wantCode:  "-22410",
			wantError: ErrRiskBlocked,
		},
		{
			name:      "risk_blocked_outranks_28248_in_multi_error_payload",
			status:    http.StatusPreconditionFailed,
			body:      `{"serviceErrors":[{"code":"-28248","message":"Cannot send verification code."},{"code":"-22421","message":"Action blocked."}]}`,
			wantCode:  "-22421",
			wantError: ErrRiskBlocked,
		},
		{
			name:      "risk_blocked_outranks_too_many_codes_sent_on_412",
			status:    http.StatusPreconditionFailed,
			body:      `{"securityCode":{"tooManyCodesSent":true},"serviceErrors":[{"code":"-22421","message":"Action blocked."}]}`,
			wantCode:  "-22421",
			wantError: ErrRiskBlocked,
		},
		{
			name:      "account_locked_outranks_too_many_codes_sent_on_412",
			status:    http.StatusPreconditionFailed,
			body:      `{"securityCode":{"tooManyCodesSent":true,"securityCodeLocked":true},"serviceErrors":[{"code":"-20208","message":"Account locked."}]}`,
			wantCode:  "-20208",
			wantError: ErrAccountLocked,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/auth/2sv/trust" {
					t.Errorf("unexpected fallback request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client := NewGSAClient(
				familyTestTransport{server: srv, base: srv.Client().Transport},
				5*time.Second,
				func(context.Context) (map[string]string, error) {
					return map[string]string{"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>"}, nil
				},
			)
			defer client.Close()

			state := &GSALogin{
				ADSID:         "adsid-risk-1",
				scnt:          "scnt-risk-1",
				authSessionID: "sess-risk-1",
				webAuthReady:  true,
			}
			err := client.TrustWebAuthSession(context.Background(), state)
			if !errors.Is(err, tc.wantError) {
				t.Fatalf("TrustWebAuthSession err = %v, want errors.Is(_, %v)", err, tc.wantError)
			}
			var authErr *GSAAuthError
			if !errors.As(err, &authErr) || authErr.AppleErrorCode != tc.wantCode {
				t.Fatalf("expected GSAAuthError code=%s, got %#v", tc.wantCode, authErr)
			}
			if AccountRiskEvidence(err) == nil {
				t.Fatalf("expected AccountRiskEvidence to detect risk error %v", err)
			}
		})
	}
}
