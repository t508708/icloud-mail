package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"howett.net/plist"

	"sidecar-sap-helper/internal/nacpure"
)

func pbAppendVarint(dst []byte, v uint64) []byte {
	for v >= 0x80 {
		dst = append(dst, byte(v)|0x80)
		v >>= 7
	}
	return append(dst, byte(v))
}

func pbAppendBytes(dst []byte, fieldNum uint64, val []byte) []byte {
	dst = pbAppendVarint(dst, (fieldNum<<3)|2)
	dst = pbAppendVarint(dst, uint64(len(val)))
	return append(dst, val...)
}

func pbAppendString(dst []byte, fieldNum uint64, val string) []byte {
	return pbAppendBytes(dst, fieldNum, []byte(val))
}

func pbAppendIntVarint(dst []byte, fieldNum uint64, val uint64) []byte {
	dst = pbAppendVarint(dst, (fieldNum<<3)|0)
	return pbAppendVarint(dst, val)
}

func testEVPBytesToKeyMD5(password, salt []byte) []byte {
	out := make([]byte, 48)
	var prev []byte
	at := 0
	for at < len(out) {
		h := md5.New()
		h.Write(prev)
		h.Write(password)
		h.Write(salt)
		sum := h.Sum(nil)
		chunk := len(sum)
		if rem := len(out) - at; rem < chunk {
			chunk = rem
		}
		copy(out[at:at+chunk], sum[:chunk])
		prev = sum
		at += chunk
	}
	return out
}

func makeSyntheticHardwareConfig(serial, mlb, uuidHexSuffix string) nacpure.HardwareConfig {
	return nacpure.HardwareConfig{
		ProductName:     "MacBookPro16,2",
		OSBuildNumber:   "23G93",
		PlatformSerial:  serial,
		PlatformUUID:    "11111111-2222-3333-4444-" + uuidHexSuffix,
		RootDiskUUID:    "55555555-6666-7777-8888-" + uuidHexSuffix,
		BoardID:         "Mac-5F9802EFE386AA28",
		MACAddress:      []byte{0x38, 0xf9, 0xd3, 0x11, 0x22, 0x33},
		ROM:             []byte{0xa0, 0x87, 0x3d, 0x59, 0xca, 0x54},
		MLB:             mlb,
		SerialEnc:       bytes.Repeat([]byte{0x11}, 17),
		PlatformUUIDEnc: bytes.Repeat([]byte{0x22}, 17),
		RootDiskUUIDEnc: bytes.Repeat([]byte{0x33}, 17),
		ROMEnc:          bytes.Repeat([]byte{0x44}, 17),
		MLBEnc:          bytes.Repeat([]byte{0x55}, 17),
	}
}

func makeSyntheticOABSExport(t *testing.T, hw nacpure.HardwareConfig, ua, osVer, activationCode string) string {
	t.Helper()
	var ident []byte
	ident = pbAppendString(ident, 1, hw.ProductName)
	ident = pbAppendBytes(ident, 2, hw.MACAddress)
	ident = pbAppendString(ident, 3, hw.PlatformSerial)
	ident = pbAppendString(ident, 4, hw.PlatformUUID)
	ident = pbAppendString(ident, 5, hw.RootDiskUUID)
	ident = pbAppendString(ident, 6, hw.BoardID)
	ident = pbAppendString(ident, 7, hw.OSBuildNumber)
	ident = pbAppendBytes(ident, 8, hw.SerialEnc)
	ident = pbAppendBytes(ident, 9, hw.PlatformUUIDEnc)
	ident = pbAppendBytes(ident, 10, hw.RootDiskUUIDEnc)
	ident = pbAppendBytes(ident, 11, hw.ROM)
	ident = pbAppendBytes(ident, 12, hw.ROMEnc)
	ident = pbAppendString(ident, 13, hw.MLB)
	ident = pbAppendBytes(ident, 14, hw.MLBEnc)

	var outer []byte
	outer = pbAppendBytes(outer, 1, ident)
	if osVer != "" {
		outer = pbAppendString(outer, 2, osVer)
	}
	outer = pbAppendIntVarint(outer, 3, 1)
	outer = pbAppendString(outer, 4, hw.PlatformUUID)
	if ua != "" {
		outer = pbAppendString(outer, 5, ua)
	}

	payload := make([]byte, 0, 5+len(outer))
	payload = append(payload, []byte("OABS")...)
	if activationCode != "" {
		payload = append(payload, 1)
	} else {
		payload = append(payload, 0)
	}
	payload = append(payload, outer...)

	if activationCode == "" {
		return base64.StdEncoding.EncodeToString(payload)
	}

	salt := []byte("12345678")
	derived := testEVPBytesToKeyMD5([]byte(activationCode), salt)
	block, err := aes.NewCipher(derived[:32])
	if err != nil {
		t.Fatalf("new aes cipher: %v", err)
	}
	padLen := aes.BlockSize - (len(payload) % aes.BlockSize)
	padded := append(append([]byte(nil), payload...), bytes.Repeat([]byte{byte(padLen)}, padLen)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, derived[32:48]).CryptBlocks(ct, padded)

	container := make([]byte, 0, 16+len(ct))
	container = append(container, []byte("Salted__")...)
	container = append(container, salt...)
	container = append(container, ct...)
	return base64.StdEncoding.EncodeToString(container)
}

func makeRSA2048TestCert(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa2048: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(100),
		Subject:      pkix.Name{CommonName: "Apple Validation Mock RSA2048"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create rsa2048 cert: %v", err)
	}
	return priv, der
}

func makeMockSessionInfo(cert79 []byte) []byte {
	const bodyLen = 592 // multiple of 16 and >= 2 + 576
	out := make([]byte, 21+bodyLen+len(cert79))
	out[0] = 0x02
	for i := 1; i < 17; i++ {
		out[i] = byte(i * 7)
	}
	binary.BigEndian.PutUint32(out[17:21], bodyLen)
	for i := 0; i < bodyLen; i++ {
		out[21+i] = byte((i*31 + 17) & 0xff)
	}
	copy(out[21+bodyLen:], cert79)
	return out
}

func clearNACEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"SIDECAR_NAC_MODE",
		"SIDECAR_NAC_ENGINE",
		"NAC_BINARY_PATH",
		"SIDECAR_NAC_BINARY_PATH",
		"SIDECAR_NAC_XNU_LIB_PATH",
		"SIDECAR_NAC_OABS_EXPORT",
		"SIDECAR_NAC_OABS_FILE",
		"SIDECAR_NAC_OABS_CODE",
		"SIDECAR_NAC_OABS_CODE_FILE",
		"SIDECAR_NAC_HARDWARE_JSON",
		"SIDECAR_NAC_HARDWARE_FILE",
		"NAC_ALLOW_SHARED_HARDWARE_FALLBACK",
		"SIDECAR_ALLOW_UNSAFE_BASELINE_FALLBACK",
	} {
		t.Setenv(k, "")
	}
}

func TestPureEngineEndToEndWithMockAppleHTTP(t *testing.T) {
	clearNACEnv(t)
	priv, certDER := makeRSA2048TestCert(t)
	cert79 := make([]byte, nacpure.CertChunkBytes)
	for i := range cert79 {
		cert79[i] = byte(0x80 + i)
	}
	sessionInfo := makeMockSessionInfo(cert79)

	var certHits, initHits atomic.Int32
	var seenCertUA, seenInitUA atomic.Value
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cert":
			certHits.Add(1)
			seenCertUA.Store(r.Header.Get("User-Agent"))
			raw, err := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
			if err != nil {
				t.Errorf("marshal cert plist: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		case "/init":
			initHits.Add(1)
			seenInitUA.Store(r.Header.Get("User-Agent"))
			body, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var doc map[string]any
			if _, err := plist.Unmarshal(body, &doc); err != nil {
				t.Errorf("unmarshal init request plist: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			blob, ok := doc["session-info-request"].([]byte)
			if !ok || len(blob) != nacpure.RequestBlobBytes {
				t.Errorf("unexpected session-info-request len=%d ok=%v", len(blob), ok)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// Verify RSA-OAEP-SHA1 envelope and HMAC-SHA1 tail.
			oaepPlain, err := rsa.DecryptOAEP(sha1.New(), rand.Reader, priv, blob[10:266], nil)
			if err != nil || len(oaepPlain) != 36 {
				t.Errorf("decrypt OAEP failed: len=%d err=%v", len(oaepPlain), err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			hmacKey := oaepPlain[16:36]
			mac := hmac.New(sha1.New, hmacKey)
			mac.Write(blob[286:318])
			if !hmac.Equal(mac.Sum(nil), blob[318:338]) {
				t.Errorf("HMAC-SHA1 mismatch on 338-byte request blob")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			raw, err := plist.Marshal(map[string]any{"session-info": sessionInfo}, plist.XMLFormat)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	hw := makeSyntheticHardwareConfig("C02SYNTH0001", "C02901100J9L12345", "AABBCCDDEE01")
	customUA := "com.apple.iCloudHelper/282 CFNetwork/1568.500.101 Darwin/24.4.0"

	for _, tc := range []struct {
		name string
		code string
	}{
		{"plain-oabs", ""},
		{"restricted-oabs", "TEST-CODE-1234-5678"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oabs := makeSyntheticOABSExport(t, hw, customUA, "15.4", tc.code)
			var stderr bytes.Buffer
			resp, exitCode := executeRequest(context.Background(), nacRequest{
				AccountKey: "acct-e2e-" + tc.name,
				NACMode:    "pure",
				BinaryPath: "/nonexistent/IMDAppleServices",
				OABSExport: oabs,
				OABSCode:   tc.code,
			}, &nacRuntimeOptions{
				HTTPClient: client,
				CertURL:    "https://static.ess.apple.com/cert",
				IDSBagURL:  "https://init.ess.apple.com/bag",
				InitURL:    "https://identity.ess.apple.com/init",
				LoadEncryptor: func() (func([]byte) ([17]byte, error), bool) {
					return nil, false
				},
				Stderr: &stderr,
			})
			if exitCode != 0 {
				t.Fatalf("expected exitCode=0, got %d stderr=%q", exitCode, stderr.String())
			}
			if !resp.Available {
				t.Fatalf("expected available=true, got resp=%+v", resp)
			}
			if resp.Engine != "pure" || resp.HardwareSource != "oabs_export" {
				t.Fatalf("unexpected engine/source: %+v", resp)
			}
			if resp.PlatformUUID != hw.PlatformUUID || resp.SerialNumber != hw.PlatformSerial {
				t.Fatalf("unexpected identity: got (%s, %s) want (%s, %s)", resp.PlatformUUID, resp.SerialNumber, hw.PlatformUUID, hw.PlatformSerial)
			}
			stamp, err := base64.StdEncoding.DecodeString(resp.ValidationB64)
			if err != nil {
				t.Fatalf("decode validation_b64: %v", err)
			}
			if len(stamp) != nacpure.StampBytes {
				t.Fatalf("stamp len=%d want %d", len(stamp), nacpure.StampBytes)
			}
			if stamp[0] != 0x02 {
				t.Fatalf("stamp header=0x%02x want 0x02", stamp[0])
			}
			if gotBodyLen := binary.BigEndian.Uint32(stamp[33:37]); gotBodyLen != 480 {
				t.Fatalf("stamp body len=%d want 480", gotBodyLen)
			}
			if !bytes.Equal(stamp[len(stamp)-nacpure.CertChunkBytes:], cert79) {
				t.Fatalf("stamp trailing cert79 mismatch")
			}
			if gotUA, _ := seenInitUA.Load().(string); gotUA != customUA {
				t.Fatalf("expected OABS UA %q on wire, got %q", customUA, gotUA)
			}
			if stderr.Len() != 0 {
				t.Fatalf("expected empty stderr on success, got %q", stderr.String())
			}
		})
	}
	if certHits.Load() < 2 || initHits.Load() < 2 {
		t.Fatalf("expected both step-1 and step-2 HTTP calls, cert=%d init=%d", certHits.Load(), initHits.Load())
	}
}

func TestHardwareResolutionFiveTierPriority(t *testing.T) {
	clearNACEnv(t)

	oabsHW := makeSyntheticHardwareConfig("C02OABS00001", "C02901100J9L12345", "AABBCCDDEE02")
	oabsPlain := makeSyntheticOABSExport(t, oabsHW, "", "14.6.1", "")
	oabsEnc := makeSyntheticOABSExport(t, oabsHW, "", "14.6.1", "ACTV-1111-2222-3333")

	acctBase := &nacHardwareJSON{
		SerialNumber:    "C02ACCT00001",
		DeviceID:        "11111111-2222-3333-4444-555555555555",
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,2",
		BoardID:         "Mac-5F9802EFE386AA28",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,2", "C02ACCT00001"),
	}

	acctWithEnc := *acctBase
	acctWithEnc.SerialEncHex = hex.EncodeToString(bytes.Repeat([]byte{0xa1}, 17))
	acctWithEnc.PlatformUUIDEncHex = hex.EncodeToString(bytes.Repeat([]byte{0xa2}, 17))
	acctWithEnc.RootDiskUUIDEncHex = hex.EncodeToString(bytes.Repeat([]byte{0xa3}, 17))
	acctWithEnc.ROMEncHex = hex.EncodeToString(bytes.Repeat([]byte{0xa4}, 17))
	acctWithEnc.MLBEncHex = hex.EncodeToString(bytes.Repeat([]byte{0xa5}, 17))

	noXNU := func() (func([]byte) ([17]byte, error), bool) { return nil, false }
	withXNU := func() (func([]byte) ([17]byte, error), bool) { return testFakeEncryptor, true }

	t.Run("priority1-account-embedded-5-enc-beats-oabs-without-xnu", func(t *testing.T) {
		res, err := resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-p1",
			Hardware:   &acctWithEnc,
			OABSExport: oabsPlain,
		}, noXNU)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Source != "account_xnu" || res.Hardware.Serial != "C02ACCT00001" {
			t.Fatalf("got source=%q serial=%q", res.Source, res.Hardware.Serial)
		}
		if !bytes.Equal(res.Hardware.SerialEnc, bytes.Repeat([]byte{0xa1}, 17)) {
			t.Fatalf("expected embedded serial_enc")
		}
	})

	t.Run("priority2-account-with-xnu-beats-oabs", func(t *testing.T) {
		res, err := resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-p2",
			Hardware:   acctBase,
			OABSExport: oabsPlain,
		}, withXNU)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Source != "account_xnu" || res.Hardware.Serial != "C02ACCT00001" {
			t.Fatalf("got source=%q serial=%q", res.Source, res.Hardware.Serial)
		}
	})

	t.Run("priority3-account-without-enc-and-without-xnu-yields-to-explicit-oabs", func(t *testing.T) {
		// Regression guard for P0 risk B: req.Hardware without 5 enc and without libxnu_io_enc.so
		// MUST NOT shadow explicit OABS.
		res, err := resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-p3",
			Hardware:   acctBase,
			OABSExport: oabsPlain,
		}, noXNU)
		if err != nil {
			t.Fatalf("expected OABS fallback when libxnu missing, got err: %v", err)
		}
		if res.Source != "oabs_export" || res.Hardware.Serial != oabsHW.PlatformSerial {
			t.Fatalf("got source=%q serial=%q want oabs_export/%s", res.Source, res.Hardware.Serial, oabsHW.PlatformSerial)
		}
	})

	t.Run("priority3-oabs-precedence-stdin-file-env-and-error-codes", func(t *testing.T) {
		clearNACEnv(t)
		dir := t.TempDir()
		hwFile := makeSyntheticHardwareConfig("C02FILE00001", "C02901100J9L12345", "AABBCCDDEE03")
		hwEnv := makeSyntheticHardwareConfig("C02ENV000001", "C02901100J9L12345", "AABBCCDDEE04")
		oabsFilePath := filepath.Join(dir, "oabs.txt")
		codeFilePath := filepath.Join(dir, "code.txt")
		_ = os.WriteFile(oabsFilePath, []byte(makeSyntheticOABSExport(t, hwFile, "", "", "FILE-CODE-9999")), 0o600)
		_ = os.WriteFile(codeFilePath, []byte("FILE-CODE-9999\n"), 0o600)

		t.Setenv("SIDECAR_NAC_OABS_EXPORT", makeSyntheticOABSExport(t, hwEnv, "", "", ""))
		t.Setenv("SIDECAR_NAC_OABS_FILE", oabsFilePath)
		t.Setenv("SIDECAR_NAC_OABS_CODE_FILE", codeFilePath)
		t.Setenv("SIDECAR_NAC_OABS_CODE", "WRONG-ENV-CODE")

		// File beats env for both OABS and code.
		res, err := resolveHardwareForRequest(&nacRequest{AccountKey: "acct-file"}, noXNU)
		if err != nil || res.Source != "oabs_export" || res.Hardware.Serial != "C02FILE00001" {
			t.Fatalf("file precedence failed: res=%+v err=%v", res, err)
		}

		// Stdin beats file.
		res, err = resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-stdin",
			OABSExport: oabsPlain,
		}, noXNU)
		if err != nil || res.Source != "oabs_export" || res.Hardware.Serial != oabsHW.PlatformSerial {
			t.Fatalf("stdin precedence failed: res=%+v err=%v", res, err)
		}

		// Encrypted OABS without code -> nac_oabs_code_required.
		clearNACEnv(t)
		_, err = resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-nocode",
			OABSExport: oabsEnc,
		}, noXNU)
		if err == nil || err.Error() != "nac_oabs_code_required" {
			t.Fatalf("expected nac_oabs_code_required, got %v", err)
		}

		// Wrong code -> nac_oabs_invalid.
		_, err = resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-badcode",
			OABSExport: oabsEnc,
			OABSCode:   "WRONG-CODE",
		}, noXNU)
		if err == nil || err.Error() != "nac_oabs_invalid" {
			t.Fatalf("expected nac_oabs_invalid for wrong code, got %v", err)
		}

		// Malformed OABS -> nac_oabs_invalid.
		_, err = resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-corrupt",
			OABSExport: "!!!not-base64!!!",
		}, noXNU)
		if err == nil || err.Error() != "nac_oabs_invalid" {
			t.Fatalf("expected nac_oabs_invalid for corrupt oabs, got %v", err)
		}
	})

	t.Run("priority4-shared-pool-gated-and-deterministic", func(t *testing.T) {
		clearNACEnv(t)
		poolHW1 := makeSyntheticHardwareConfig("C02POOL00001", "C02901100J9L12345", "AABBCCDDEE11")
		poolOABS1 := makeSyntheticOABSExport(t, poolHW1, "", "", "POOL-CODE-1")
		poolEntryEnc := acctWithEnc
		poolEntryEnc.SerialNumber = "C02POOL00002"
		poolBare := *acctBase
		poolBare.SerialNumber = "C02POOLBARE1"

		req := &nacRequest{
			AccountKey: "acct-pool-user",
			HardwarePool: []nacHardwareJSON{
				{OABSExport: poolOABS1, OABSCode: "POOL-CODE-1"},
				poolEntryEnc,
				poolBare, // ineligible without xnu
			},
		}

		// Disabled by default -> fail-closed.
		if _, err := resolveHardwareForRequest(req, noXNU); err == nil || err.Error() != "nac_hardware_enc_unavailable" {
			t.Fatalf("expected fail-closed without fallback flag, got %v", err)
		}

		// Enabled -> deterministic pick among eligible items (OABS & 5-enc), skipping bare item.
		t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "1")
		res1, err := resolveHardwareForRequest(req, noXNU)
		if err != nil {
			t.Fatalf("expected pool selection, got %v", err)
		}
		res2, err := resolveHardwareForRequest(req, noXNU)
		if err != nil {
			t.Fatalf("second pool selection failed: %v", err)
		}
		if res1.Source != "shared_pool" || res1.Hardware.Serial != res2.Hardware.Serial {
			t.Fatalf("expected deterministic shared_pool selection, got %+v vs %+v", res1, res2)
		}
		if res1.Hardware.Serial == "C02POOLBARE1" {
			t.Fatalf("bare pool item without enc/xnu must not be selected")
		}

		// Pool with only bare items and no xnu -> fail-closed.
		_, err = resolveHardwareForRequest(&nacRequest{
			AccountKey:   "acct-bare-only",
			HardwarePool: []nacHardwareJSON{poolBare},
		}, noXNU)
		if err == nil || err.Error() != "nac_hardware_enc_unavailable" {
			t.Fatalf("expected nac_hardware_enc_unavailable for bare-only pool, got %v", err)
		}
	})

	t.Run("priority5-fail-closed-when-nothing-available", func(t *testing.T) {
		clearNACEnv(t)
		_, err := resolveHardwareForRequest(&nacRequest{
			AccountKey: "acct-empty",
			Hardware:   acctBase,
		}, noXNU)
		if err == nil || err.Error() != "nac_hardware_enc_unavailable" {
			t.Fatalf("expected nac_hardware_enc_unavailable, got %v", err)
		}
	})
}

func TestNACModeRoutingAndNoSilentFallback(t *testing.T) {
	clearNACEnv(t)

	// Priority: stdin > SIDECAR_NAC_MODE > SIDECAR_NAC_ENGINE > pure
	if mode, err := resolveNACMode(""); err != nil || mode != "pure" {
		t.Fatalf("default mode got (%q, %v) want (pure, nil)", mode, err)
	}
	t.Setenv("SIDECAR_NAC_ENGINE", "legacy")
	if mode, err := resolveNACMode(""); err != nil || mode != "native" {
		t.Fatalf("legacy alias got (%q, %v) want (native, nil)", mode, err)
	}
	t.Setenv("SIDECAR_NAC_MODE", "pure")
	if mode, err := resolveNACMode(""); err != nil || mode != "pure" {
		t.Fatalf("SIDECAR_NAC_MODE should beat SIDECAR_NAC_ENGINE: got (%q, %v)", mode, err)
	}
	if mode, err := resolveNACMode("native"); err != nil || mode != "native" {
		t.Fatalf("stdin nac_mode should beat env: got (%q, %v)", mode, err)
	}
	if _, err := resolveNACMode("bogus"); err == nil || err.Error() != "nac_mode_invalid" {
		t.Fatalf("invalid mode should return nac_mode_invalid, got %v", err)
	}

	clearNACEnv(t)
	oabs := makeSyntheticOABSExport(t, makeSyntheticHardwareConfig("C02MODE00001", "C02901100J9L12345", "AABBCCDDEE20"), "", "", "")
	badBin := filepath.Join(t.TempDir(), "IMDAppleServices")
	_ = os.WriteFile(badBin, []byte("not-a-valid-macho-binary"), 0o600)

	// Native mode with missing binary MUST NOT silently fallback to pure.
	resp, code := executeRequest(context.Background(), nacRequest{
		NACMode:    "native",
		BinaryPath: "/nonexistent/IMDAppleServices",
		OABSExport: oabs,
	}, &nacRuntimeOptions{Stderr: &bytes.Buffer{}})
	if code != 0 || resp.Available || resp.Reason != "nac_asset_not_mounted" || resp.Engine != "native" {
		t.Fatalf("native missing asset unexpected: code=%d resp=%+v", code, resp)
	}

	// Native mode with bad hash binary MUST NOT silently fallback to pure.
	resp, code = executeRequest(context.Background(), nacRequest{
		NACMode:    "native",
		BinaryPath: badBin,
		OABSExport: oabs,
	}, &nacRuntimeOptions{Stderr: &bytes.Buffer{}})
	if code != 0 || resp.Available || resp.Reason != "nac_binary_hash_mismatch" || resp.Engine != "native" {
		t.Fatalf("native hash mismatch unexpected: code=%d resp=%+v", code, resp)
	}

	// Auto mode when binary exists selects native and MUST NOT silently fallback to pure on hash mismatch.
	resp, code = executeRequest(context.Background(), nacRequest{
		NACMode:    "auto",
		BinaryPath: badBin,
		OABSExport: oabs,
	}, &nacRuntimeOptions{Stderr: &bytes.Buffer{}})
	if code != 0 || resp.Available || resp.Reason != "nac_binary_hash_mismatch" || resp.Engine != "native" {
		t.Fatalf("auto with existing bad binary must stay native and fail: code=%d resp=%+v", code, resp)
	}

	// Auto mode when binary does not exist selects pure and completes signing.
	_, certDER := makeRSA2048TestCert(t)
	cert79 := bytes.Repeat([]byte{0x5a}, nacpure.CertChunkBytes)
	sessInfo := makeMockSessionInfo(cert79)
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cert" {
			raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
			_, _ = w.Write(raw)
			return
		}
		raw, _ := plist.Marshal(map[string]any{"session-info": sessInfo}, plist.XMLFormat)
		_, _ = w.Write(raw)
	}))
	resp, code = executeRequest(context.Background(), nacRequest{
		AccountKey: "acct-auto-pure",
		NACMode:    "auto",
		BinaryPath: "/nonexistent/IMDAppleServices",
		OABSExport: oabs,
	}, &nacRuntimeOptions{
		HTTPClient: client,
		CertURL:    "https://static.ess.apple.com/cert",
		IDSBagURL:  "https://init.ess.apple.com/bag",
		InitURL:    "https://identity.ess.apple.com/init",
		LoadEncryptor: func() (func([]byte) ([17]byte, error), bool) {
			return nil, false
		},
		Stderr: &bytes.Buffer{},
	})
	if code != 0 || !resp.Available || resp.Engine != "pure" || resp.HardwareSource != "oabs_export" {
		t.Fatalf("auto missing binary should sign via pure: code=%d resp=%+v", code, resp)
	}
	if rawStamp, err := base64.StdEncoding.DecodeString(resp.ValidationB64); err != nil || len(rawStamp) != nacpure.StampBytes {
		t.Fatalf("auto pure stamp invalid: len=%d err=%v", len(rawStamp), err)
	}

	// Pure mode unavailable reasons return exit 0 + available=false + safe reason code.
	encOABS := makeSyntheticOABSExport(t, makeSyntheticHardwareConfig("C02MODE00002", "C02901100J9L12345", "AABBCCDDEE21"), "", "", "REQ-CODE-1234")
	resp, code = executeRequest(context.Background(), nacRequest{
		NACMode:    "pure",
		OABSExport: encOABS,
	}, &nacRuntimeOptions{Stderr: &bytes.Buffer{}})
	if code != 0 || resp.Available || resp.Reason != "nac_oabs_code_required" || resp.Engine != "pure" {
		t.Fatalf("encrypted OABS missing code unexpected: code=%d resp=%+v", code, resp)
	}
	resp, code = executeRequest(context.Background(), nacRequest{
		NACMode: "pure",
	}, &nacRuntimeOptions{
		LoadEncryptor: func() (func([]byte) ([17]byte, error), bool) { return nil, false },
		Stderr:        &bytes.Buffer{},
	})
	if code != 0 || resp.Available || resp.Reason != "nac_hardware_enc_unavailable" || resp.Engine != "pure" {
		t.Fatalf("pure missing hardware/OABS unexpected: code=%d resp=%+v", code, resp)
	}

	// Invalid mode returns unavailable with nac_mode_invalid.
	resp, code = executeRequest(context.Background(), nacRequest{
		NACMode: "invalid-mode",
	}, &nacRuntimeOptions{Stderr: &bytes.Buffer{}})
	if code != 0 || resp.Available || resp.Reason != "nac_mode_invalid" {
		t.Fatalf("invalid mode unexpected: code=%d resp=%+v", code, resp)
	}
}

func TestStderrZeroSensitiveLeakage(t *testing.T) {
	clearNACEnv(t)

	secretSerial := "C02SECRETSER1"
	secretMLB := "C02999999SECRTMLB"
	secretUUIDSuffix := "DEADBEEF0099"
	secretCode := "ACTV-9999-SECRET-8888"
	secretProxy := "http://alice:SuperSecretPass@127.0.0.1:99999"

	hw := makeSyntheticHardwareConfig(secretSerial, secretMLB, secretUUIDSuffix)
	oabs := makeSyntheticOABSExport(t, hw, "", "15.1", secretCode)
	_, certDER := makeRSA2048TestCert(t)

	forbidden := []string{
		oabs,
		oabs[:24],
		secretCode,
		secretSerial,
		secretMLB,
		secretUUIDSuffix,
		"a0873d59ca54",
		"SuperSecretPass",
		"alice:",
	}

	assertSafeStderr := func(t *testing.T, got, wantCode string) {
		t.Helper()
		trimmed := strings.TrimSpace(got)
		if trimmed != wantCode {
			t.Fatalf("stderr=%q want %q", trimmed, wantCode)
		}
		if _, ok := safeStderrCodes[trimmed]; !ok {
			t.Fatalf("stderr code %q not in safeStderrCodes allowlist", trimmed)
		}
		for _, secret := range forbidden {
			if strings.Contains(got, secret) {
				t.Fatalf("sensitive string %q leaked into stderr %q", secret, got)
			}
		}
	}

	t.Run("proxy-config-failed", func(t *testing.T) {
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode:    "pure",
			ProxyURL:   secretProxy,
			OABSExport: oabs,
			OABSCode:   secretCode,
		}, &nacRuntimeOptions{Stderr: &stderr})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_proxy_config_failed")
	})

	t.Run("xnu-encrypt-failed", func(t *testing.T) {
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode: "pure",
			Hardware: &nacHardwareJSON{
				SerialNumber:    secretSerial,
				DeviceID:        "11111111-2222-3333-4444-" + secretUUIDSuffix,
				IdentityVersion: 3,
				ProductName:     "MacBookPro16,2",
				BoardID:         "Mac-5F9802EFE386AA28",
				OSBuild:         "23G93",
				MLB:             secretMLB,
			},
		}, &nacRuntimeOptions{
			LoadEncryptor: func() (func([]byte) ([17]byte, error), bool) {
				return func(b []byte) ([17]byte, error) {
					return [17]byte{}, errors.New("raw leak " + secretSerial + " " + secretMLB)
				}, true
			},
			Stderr: &stderr,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_xnu_encrypt_failed")
	})

	t.Run("cert-fetch-failed", func(t *testing.T) {
		client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("server error " + secretSerial))
		}))
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode:    "pure",
			OABSExport: oabs,
			OABSCode:   secretCode,
		}, &nacRuntimeOptions{
			HTTPClient: client,
			CertURL:    "https://static.ess.apple.com/cert",
			IDSBagURL:  "https://init.ess.apple.com/bag",
			InitURL:    "https://identity.ess.apple.com/init",
			Stderr:     &stderr,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_cert_fetch_failed")
	})

	t.Run("request-blob-failed-on-bad-cert", func(t *testing.T) {
		client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := plist.Marshal(map[string]any{"cert": []byte("not-der")}, plist.XMLFormat)
			_, _ = w.Write(raw)
		}))
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode:    "pure",
			OABSExport: oabs,
			OABSCode:   secretCode,
		}, &nacRuntimeOptions{
			HTTPClient: client,
			CertURL:    "https://static.ess.apple.com/cert",
			IDSBagURL:  "https://init.ess.apple.com/bag",
			InitURL:    "https://identity.ess.apple.com/init",
			Stderr:     &stderr,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_request_blob_failed")
	})

	t.Run("session-init-failed", func(t *testing.T) {
		client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/cert" {
				raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
				_, _ = w.Write(raw)
				return
			}
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream fail " + secretCode))
		}))
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode:    "pure",
			OABSExport: oabs,
			OABSCode:   secretCode,
		}, &nacRuntimeOptions{
			HTTPClient: client,
			CertURL:    "https://static.ess.apple.com/cert",
			IDSBagURL:  "https://init.ess.apple.com/bag",
			InitURL:    "https://identity.ess.apple.com/init",
			Stderr:     &stderr,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_session_init_failed")
	})

	t.Run("key-establish-failed-on-truncated-session-info", func(t *testing.T) {
		client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/cert" {
				raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
				_, _ = w.Write(raw)
				return
			}
			raw, _ := plist.Marshal(map[string]any{"session-info": []byte("short")}, plist.XMLFormat)
			_, _ = w.Write(raw)
		}))
		var stderr bytes.Buffer
		_, code := executeRequest(context.Background(), nacRequest{
			NACMode:    "pure",
			OABSExport: oabs,
			OABSCode:   secretCode,
		}, &nacRuntimeOptions{
			HTTPClient: client,
			CertURL:    "https://static.ess.apple.com/cert",
			IDSBagURL:  "https://init.ess.apple.com/bag",
			InitURL:    "https://identity.ess.apple.com/init",
			Stderr:     &stderr,
		})
		if code != 1 {
			t.Fatalf("expected exit code 1, got %d", code)
		}
		assertSafeStderr(t, stderr.String(), "nac_key_establish_failed")
	})
}

func TestPureModeNeverLoadsXNUEncryptorAndSelectsOABS(t *testing.T) {
	clearNACEnv(t)
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc is not installed")
	}

	dir := t.TempDir()
	srcPath := filepath.Join(dir, "xnu_mock.c")
	soPath := filepath.Join(dir, "libxnu_io_enc.so")
	src := `
#include <string.h>
int xnu_io_encrypt(const void *in, unsigned long len, void *out) {
	(void)in;
	(void)len;
	memset(out, 0x7E, 17);
	return 0;
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(compiler, "-shared", "-fPIC", "-Wall", "-Wextra", "-Werror", "-o", soPath, srcPath).CombinedOutput(); err != nil {
		t.Fatalf("compile mock xnu lib: %s: %v", out, err)
	}

	// Sanity check: the compiled library really works when explicitly loaded.
	enc, closeLib, ok := loadXNUEncryptor(soPath)
	if !ok {
		t.Fatal("expected mock libxnu_io_enc.so to load")
	}
	if _, err := enc([]byte("probe")); err != nil {
		closeLib()
		t.Fatalf("mock libxnu_io_enc.so failed: %v", err)
	}
	closeLib()

	_, certDER := makeRSA2048TestCert(t)
	cert79 := bytes.Repeat([]byte{0x6b}, nacpure.CertChunkBytes)
	sessInfo := makeMockSessionInfo(cert79)
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cert" {
			raw, _ := plist.Marshal(map[string]any{"cert": certDER}, plist.XMLFormat)
			_, _ = w.Write(raw)
			return
		}
		raw, _ := plist.Marshal(map[string]any{"session-info": sessInfo}, plist.XMLFormat)
		_, _ = w.Write(raw)
	}))

	oabsHW := makeSyntheticHardwareConfig("C02OABSPURE1", "C02901100J9L12345", "AABBCCDDEE88")
	oabsPlain := makeSyntheticOABSExport(t, oabsHW, "", "15.2", "")
	acctBare := &nacHardwareJSON{
		SerialNumber:    "C02BAREACCT1",
		DeviceID:        "11111111-2222-3333-4444-555555555555",
		IdentityVersion: 3,
		ProductName:     "MacBookPro16,2",
		BoardID:         "Mac-5F9802EFE386AA28",
		OSBuild:         "23G93",
		MLB:             deriveOpenCoreMLB("MacBookPro16,2", "C02BAREACCT1"),
	}

	t.Setenv("SIDECAR_NAC_XNU_LIB_PATH", soPath)

	// Production path (opts.LoadEncryptor == nil) in pure mode must NOT load libxnu_io_enc.so
	// and must hit Priority 3 oabs_export instead of letting req.Hardware preempt via XNU.
	var stderr bytes.Buffer
	resp, code := executeRequest(context.Background(), nacRequest{
		AccountKey: "acct-pure-no-xnu",
		NACMode:    "pure",
		XNULibPath: soPath,
		Hardware:   acctBare,
		OABSExport: oabsPlain,
	}, &nacRuntimeOptions{
		HTTPClient: client,
		CertURL:    "https://static.ess.apple.com/cert",
		IDSBagURL:  "https://init.ess.apple.com/bag",
		InitURL:    "https://identity.ess.apple.com/init",
		Stderr:     &stderr,
	})
	if code != 0 || !resp.Available {
		t.Fatalf("expected pure OABS success, got code=%d resp=%+v stderr=%q", code, resp, stderr.String())
	}
	if resp.Engine != "pure" || resp.HardwareSource != "oabs_export" {
		t.Fatalf("expected engine=pure source=oabs_export, got %+v", resp)
	}
	if resp.SerialNumber != oabsHW.PlatformSerial {
		t.Fatalf("expected OABS serial %s, got %s (req.Hardware preempted via XNU!)", oabsHW.PlatformSerial, resp.SerialNumber)
	}

	// Without OABS, bare req.Hardware in pure mode must fail closed instead of loading XNU.
	respNoOABS, codeNoOABS := executeRequest(context.Background(), nacRequest{
		AccountKey: "acct-pure-bare-only",
		NACMode:    "pure",
		XNULibPath: soPath,
		Hardware:   acctBare,
	}, &nacRuntimeOptions{
		HTTPClient: client,
		CertURL:    "https://static.ess.apple.com/cert",
		IDSBagURL:  "https://init.ess.apple.com/bag",
		InitURL:    "https://identity.ess.apple.com/init",
		Stderr:     &stderr,
	})
	if codeNoOABS != 0 || respNoOABS.Available || respNoOABS.Reason != "nac_hardware_enc_unavailable" {
		t.Fatalf("expected fail-closed nac_hardware_enc_unavailable, got code=%d resp=%+v", codeNoOABS, respNoOABS)
	}
}

func TestReadNACRequestSizeLimit(t *testing.T) {
	if _, ok := safeStderrCodes["nac_stdin_too_large"]; !ok {
		t.Fatal("nac_stdin_too_large missing from safeStderrCodes")
	}

	// 3 MiB valid JSON exceeds the legacy 2 MiB ceiling and must now succeed under 6 MiB.
	pad3MiB := strings.Repeat("a", 3<<20)
	json3MiB := `{"account_key":"acct-large","oabs_export":"` + pad3MiB + `"}`
	req, errCode := readNACRequest(strings.NewReader(json3MiB))
	if errCode != "" {
		t.Fatalf("expected 3 MiB stdin JSON to parse cleanly, got errCode=%q", errCode)
	}
	if req.AccountKey != "acct-large" || len(req.OABSExport) != 3<<20 {
		t.Fatalf("unexpected parsed request: key=%q len=%d", req.AccountKey, len(req.OABSExport))
	}

	// Over 6 MiB must fail closed with nac_stdin_too_large.
	oversize := strings.NewReader(strings.Repeat(" ", int(maxNACStdinBytes)+1))
	_, errCode = readNACRequest(oversize)
	if errCode != "nac_stdin_too_large" {
		t.Fatalf("expected nac_stdin_too_large for >6MiB input, got %q", errCode)
	}
}

func TestCertCacheReadOnlyPrimaryFallsBackToTempDir(t *testing.T) {
	_, roCertV1 := makeRSA2048TestCert(t)
	var hits atomic.Int32
	client := newTrustedAppleMockClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, err := plist.Marshal(map[string]any{"cert": roCertV1}, plist.XMLFormat)
		if err != nil {
			t.Fatalf("marshal plist: %v", err)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	}))

	certEndpoint := "https://static.ess.apple.com/ro-cert"
	bagEndpoint := "https://init.ess.apple.com/ro-bag"
	initEndpoint := "https://identity.ess.apple.com/ro-validate"

	for _, tc := range []struct {
		name           string
		makePrimaryDir func(base string) string
	}{
		{
			name: "mkdir-fails-under-readonly-anchor",
			makePrimaryDir: func(base string) string {
				anchor := filepath.Join(base, "readonly-anchor")
				if err := os.WriteFile(anchor, []byte("immutable"), 0o444); err != nil {
					t.Fatal(err)
				}
				return filepath.Join(anchor, "nac-cert-cache")
			},
		},
		{
			name: "createtemp-fails-on-unwritable-primary",
			makePrimaryDir: func(base string) string {
				anchor := filepath.Join(base, "readonly-dir-as-file")
				if err := os.WriteFile(anchor, []byte("immutable"), 0o444); err != nil {
					t.Fatal(err)
				}
				return anchor
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits.Store(0)
			base := t.TempDir()
			fallbackTmpRoot := filepath.Join(base, "tmp-root")
			if err := os.MkdirAll(fallbackTmpRoot, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", fallbackTmpRoot)

			primaryDir := tc.makePrimaryDir(base)
			now := time.Unix(1700001000, 0)
			cache1 := newCertBagCache(primaryDir, 10*time.Minute)
			cache1.nowFn = func() time.Time { return now }

			cert1, init1, err := fetchValidationCertWithCache(
				context.Background(), client, "socks5h://u:p@10.0.0.9:1080", "TestUA/1.0", cache1,
				certEndpoint, bagEndpoint, initEndpoint,
			)
			if err != nil || !bytes.Equal(cert1, roCertV1) || init1 != initEndpoint || hits.Load() != 1 {
				t.Fatalf("initial fetch unexpected: len=%d init=%q hits=%d err=%v", len(cert1), init1, hits.Load(), err)
			}

			expectedFallbackDir := filepath.Join(fallbackTmpRoot, fmt.Sprintf("icloud-mail-nac-cache-%d", os.Getuid()))
			entries, err := os.ReadDir(expectedFallbackDir)
			jsonCount := 0
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".json") {
					jsonCount++
				}
			}
			if err != nil || jsonCount != 1 {
				t.Fatalf("expected 1 persisted cache json file in fallback dir %s, got json=%d total=%d err=%v", expectedFallbackDir, jsonCount, len(entries), err)
			}

			// New cache instance with empty memory must hit persisted TempDir fallback without HTTP fetch.
			cache2 := newCertBagCache(primaryDir, 10*time.Minute)
			cache2.nowFn = func() time.Time { return now.Add(time.Minute) }
			cert2, init2, err := fetchValidationCertWithCache(
				context.Background(), client, "socks5h://u:p@10.0.0.9:1080", "TestUA/1.0", cache2,
				certEndpoint, bagEndpoint, initEndpoint,
			)
			if err != nil || !bytes.Equal(cert2, roCertV1) || init2 != initEndpoint || hits.Load() != 1 {
				t.Fatalf("expected TempDir fallback cache hit with hits=1, got len=%d init=%q hits=%d err=%v", len(cert2), init2, hits.Load(), err)
			}
		})
	}
}

func TestPreventSharingEnforcedFailClosed(t *testing.T) {
	hw := makeSyntheticHardwareConfig("C02PRIV1JHCC", "C02901100J9LPRIV1", "123456789abc")

	// Encrypted OABS has OABS header flag=1 -> PreventSharing=true.
	oabsEncNoShare := makeSyntheticOABSExport(t, hw, "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0", "14.6.1", "PRIV-ACT-CODE")

	// Plain OABS with explicit OABS header flag=1 -> PreventSharing=true without activation code.
	plainZero := makeSyntheticOABSExport(t, hw, "com.apple.iCloudHelper/282 CFNetwork/1498.700.2 Darwin/23.6.0", "14.6.1", "")
	rawPlain, err := base64.StdEncoding.DecodeString(plainZero)
	if err != nil {
		t.Fatal(err)
	}
	rawPlain[4] = 1 // OABS flag=1 => PreventSharing=true
	oabsPlainNoShare := base64.StdEncoding.EncodeToString(rawPlain)

	t.Setenv("SIDECAR_NAC_HARDWARE_JSON", "")
	t.Setenv("SIDECAR_NAC_HARDWARE_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE_FILE", "")
	t.Setenv("SIDECAR_NAC_OABS_OWNER_ACCOUNT_KEY", "")
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "1")

	// 1. Shared pool (Priority 4): PreventSharing=true must ALWAYS fail closed with nac_oabs_shared_disabled.
	_, err = resolveHardwareForRequest(&nacRequest{
		AccountKey: "acct-victim",
		HardwarePool: []nacHardwareJSON{
			{OABSExport: oabsEncNoShare, OABSCode: "PRIV-ACT-CODE"},
		},
	}, nil)
	if err == nil || err.Error() != "nac_oabs_shared_disabled" {
		t.Fatalf("expected nac_oabs_shared_disabled for shared pool PreventSharing entry, got %v", err)
	}

	// 2. Global env OABS (Priority 3) while shared fallback is enabled must reject PreventSharing.
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", oabsEncNoShare)
	t.Setenv("SIDECAR_NAC_OABS_CODE", "PRIV-ACT-CODE")
	_, err = resolveHardwareForRequest(&nacRequest{AccountKey: "acct-a"}, nil)
	if err == nil || err.Error() != "nac_oabs_shared_disabled" {
		t.Fatalf("expected nac_oabs_shared_disabled for global OABS with shared fallback enabled, got %v", err)
	}

	// 3. Global env OABS with SIDECAR_NAC_OABS_OWNER_ACCOUNT_KEY rejects mismatched owner and allows owner.
	t.Setenv("NAC_ALLOW_SHARED_HARDWARE_FALLBACK", "")
	t.Setenv("SIDECAR_NAC_OABS_OWNER_ACCOUNT_KEY", "acct-owner")
	if _, err := resolveHardwareForRequest(&nacRequest{AccountKey: "acct-other"}, nil); err == nil || err.Error() != "nac_oabs_shared_disabled" {
		t.Fatalf("expected nac_oabs_shared_disabled for mismatched owner, got %v", err)
	}
	res, err := resolveHardwareForRequest(&nacRequest{AccountKey: "acct-owner"}, nil)
	if err != nil || res.Hardware.Serial != hw.PlatformSerial {
		t.Fatalf("expected matching owner to succeed, got serial=%q err=%v", res.Hardware.Serial, err)
	}

	// 4. Plain request-scoped PreventSharing OABS without AccountKey fails closed, with AccountKey succeeds.
	t.Setenv("SIDECAR_NAC_OABS_EXPORT", "")
	t.Setenv("SIDECAR_NAC_OABS_CODE", "")
	t.Setenv("SIDECAR_NAC_OABS_OWNER_ACCOUNT_KEY", "")
	if _, err := resolveHardwareForRequest(&nacRequest{OABSExport: oabsPlainNoShare}, nil); err == nil || err.Error() != "nac_oabs_shared_disabled" {
		t.Fatalf("expected nac_oabs_shared_disabled when AccountKey is empty, got %v", err)
	}
	res, err = resolveHardwareForRequest(&nacRequest{AccountKey: "acct-bound", OABSExport: oabsPlainNoShare}, nil)
	if err != nil || res.Hardware.Serial != hw.PlatformSerial {
		t.Fatalf("expected request-scoped OABS with AccountKey to succeed, got serial=%q err=%v", res.Hardware.Serial, err)
	}
}
