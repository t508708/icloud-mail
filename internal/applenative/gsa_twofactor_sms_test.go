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
	"testing"
	"time"

	"howett.net/plist"

	"icloud-api/internal/applenative/srp"
)

func TestDiscoverPhones28248PreservesSessionAndPhoneMetadata(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/auth":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-28248")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-28248")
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
				"serviceErrors": [{"code": "-28248", "message": "Verification codes can't be sent"}]
			}`)
		case r.Method == http.MethodPut && r.URL.Path == "/auth/verify/phone":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("scnt", "scnt-sms-sent")
			w.Header().Set("X-Apple-ID-Session-Id", "sess-sms-sent")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{
				"trustedPhoneNumbers": [{
					"id": 1,
					"numberWithDialCode": "+86 •••• •••• 01",
					"lastTwoDigits": "01",
					"pushMode": "sms"
				}]
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewGSAClient(familyTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second, func(context.Context) (map[string]string, error) {
		return map[string]string{
			"X-Mme-Client-Info": "<Mac15,12> <Mac OS X;15.4.1;24E263> <com.apple.AuthKit/1 (com.apple.akd/1.0)>",
			"User-Agent":        "com.apple.akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
		}, nil
	})
	state := &GSALogin{ADSID: "adsid-1", idms: "idms-1", Continuation: "secondaryAuth"}

	discovery, err := client.DiscoverPhones(context.Background(), state)
	if !errors.Is(err, ErrUpstreamService) || !IsGSAAppleErrorCode(err, "-28248") {
		t.Fatalf("DiscoverPhones err = %v, want ErrUpstreamService(-28248)", err)
	}
	if discovery.AutoSent {
		t.Fatal("AutoSent = true on -28248 error, want false")
	}
	if !discovery.NoTrustedDevices || len(discovery.Phones) != 1 || discovery.Phones[0].ID != 1 || discovery.Phones[0].LastTwoDigits != "01" {
		t.Fatalf("unexpected discovery from -28248 body: %+v", discovery)
	}
	if !state.HasWebVerificationSession() {
		t.Fatal("expected state.HasWebVerificationSession() == true after capturing scnt/session headers on -28248")
	}

	smsDiscovery, err := client.SendSMSCodeWithDiscovery(context.Background(), state, 1)
	if err != nil {
		t.Fatalf("SendSMSCodeWithDiscovery: %v", err)
	}
	if len(smsDiscovery.Phones) != 1 || smsDiscovery.Phones[0].ID != 1 || !strings.Contains(smsDiscovery.Phones[0].Number, "01") {
		t.Fatalf("unexpected SendSMSCodeWithDiscovery phones: %+v", smsDiscovery)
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

func serveMockGSASRP(t *testing.T, password string, continuation *string, adsid, idms, pet *string) http.HandlerFunc {
	t.Helper()
	params := srp.NewParams()
	salt := []byte("0123456789abcdef")
	bExp := big.NewInt(17)
	var sessionKey []byte
	var pubA *big.Int
	var sk = bytes.Repeat([]byte{0x42}, 32)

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
			derived, err := deriveGSAKey([]byte(password), "s2k", salt, 1000)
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
			m1, _ := reqDoc["M1"].([]byte)
			m2Input := append(padBigInt256(pubA), m1...)
			m2Input = append(m2Input, sessionKey...)
			m2 := sha256.Sum256(m2Input)
			spd := encryptMockSPD(t, sessionKey, map[string]any{
				"dsid":        "123456789",
				"adsid":       *adsid,
				"GsIdmsToken": *idms,
				"sk":          sk,
				"c":           []byte("ticket-1"),
				"t": map[string]any{
					TokenPET: map[string]any{"token": *pet},
				},
			})
			resp, _ := plist.Marshal(map[string]any{
				"Response": map[string]any{
					"Status": map[string]any{"ec": int64(0), "au": *continuation},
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

func TestLoginOnceIgnoresPre2FAPETAndVerifyCodeTrustsSessionWithIDMS(t *testing.T) {
	continuation := "secondaryAuth"
	adsid := "adsid-sms-1"
	idms := "idms-pre-2fa"
	pet := "GTMd-pre-2fa-untrusted"
	gsaHandler := serveMockGSASRP(t, "Secret!123", &continuation, &adsid, &idms, &pet)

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
			"User-Agent":        "com.apple.akd/1.0 CFNetwork/1568.300.101 Darwin/24.3.0",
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
		t.Fatalf("expected pre-2FA GTMd TokenPET to be ignored when Continuation != \"\", got %q", got)
	}
	if _, err := client.DiscoverPhones(context.Background(), state); !IsGSAAppleErrorCode(err, "-28248") {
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
	wantToken := base64.StdEncoding.EncodeToString([]byte(adsid + ":" + idms))
	if seenTrustIdentityToken != wantToken {
		t.Fatalf("2sv/trust X-Apple-Identity-Token = %q, want %q (idms must not be wiped before 2sv/trust)", seenTrustIdentityToken, wantToken)
	}
}
