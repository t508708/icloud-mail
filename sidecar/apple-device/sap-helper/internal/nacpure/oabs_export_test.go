// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"strings"
	"testing"
)

// Test-local protobuf wire writer (main package only decodes).
func pbVarint(v uint64) []byte {
	var out []byte
	for {
		if v&^uint64(0x7f) == 0 {
			return append(out, byte(v))
		}
		out = append(out, byte((v&0x7f)|0x80))
		v >>= 7
	}
}

func pbTag(num uint64, wireType uint64) []byte {
	return pbVarint((num << 3) | wireType)
}

func pbBytesField(num uint64, payload []byte) []byte {
	var out []byte
	out = append(out, pbTag(num, 2)...)
	out = append(out, pbVarint(uint64(len(payload)))...)
	out = append(out, payload...)
	return out
}

func pbStringField(num uint64, value string) []byte {
	return pbBytesField(num, []byte(value))
}

func pbVarintField(num uint64, value uint64) []byte {
	var out []byte
	out = append(out, pbTag(num, 0)...)
	out = append(out, pbVarint(value)...)
	return out
}

func pbMessage(fields ...[]byte) []byte {
	var out []byte
	for _, f := range fields {
		out = append(out, f...)
	}
	return out
}

// Independent test-side OpenSSL Salted__ encryptor (EVP_BytesToKey MD5 + AES-256-CBC/PKCS7).
func buildTestRestrictedContainer(t *testing.T, payload []byte, activationCode string) []byte {
	t.Helper()
	salt := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	var derived []byte
	var prev []byte
	for len(derived) < 48 {
		h := md5.New()
		h.Write(prev)
		h.Write([]byte(activationCode))
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	key := derived[:32]
	iv := derived[32:48]

	padLen := aes.BlockSize - (len(payload) % aes.BlockSize)
	padded := make([]byte, len(payload)+padLen)
	copy(padded, payload)
	for i := len(payload); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("aes.NewCipher failed: %v", err)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	out := make([]byte, 0, 8+len(salt)+len(ct))
	out = append(out, []byte("Salted__")...)
	out = append(out, salt...)
	out = append(out, ct...)
	return out
}

var (
	testOABSMAC = []byte{0xa1, 0xb2, 0xc3, 0x01, 0x02, 0x03}
	testOABSROM = []byte{0x1a, 0x2b, 0x3c, 0x4d, 0x5e, 0x6f}
)

func buildTestIdentifierMessage() []byte {
	return pbMessage(
		pbStringField(1, "MacBookPro18,3"),
		pbBytesField(2, testOABSMAC),
		pbStringField(3, "C02SERIALVALUE"),
		pbStringField(4, "PLATFORM-UUID"),
		pbStringField(5, "ROOT-DISK-UUID"),
		pbStringField(6, "Mac-BBAA2211FFEE0011"),
		pbStringField(7, "21G217"),
		pbBytesField(8, []byte{1, 2, 3}),
		pbBytesField(9, []byte{4, 5}),
		pbBytesField(10, []byte{6}),
		pbBytesField(11, testOABSROM),
		pbBytesField(12, []byte{7, 8, 9, 10}),
		pbStringField(13, "MLB-STRING-VALUE"),
		pbBytesField(14, []byte{11, 12}),
	)
}

func buildTestFullOABSPayload(flag byte) []byte {
	outer := pbMessage(
		pbBytesField(1, buildTestIdentifierMessage()),
		pbStringField(2, "13.4"),
		pbVarintField(3, 1640),
		pbStringField(4, "DEVICE-UUID"),
		pbStringField(5, "iCloudHelper/282 (test)"),
		pbStringField(6, "AOSKit/282 (test)"),
	)
	out := make([]byte, 0, 5+len(outer))
	out = append(out, []byte("OABS")...)
	out = append(out, flag)
	out = append(out, outer...)
	return out
}

func TestParseOABSPayloadFullFields(t *testing.T) {
	exp, err := ParseOABSPayload(buildTestFullOABSPayload(0))
	if err != nil {
		t.Fatalf("ParseOABSPayload failed: %v", err)
	}
	if exp.PreventSharing {
		t.Fatalf("want PreventSharing=false")
	}
	if exp.MacOSProductVersion != "13.4" {
		t.Fatalf("MacOSProductVersion=%q", exp.MacOSProductVersion)
	}
	if exp.ProtocolVersion != 1640 {
		t.Fatalf("ProtocolVersion=%d", exp.ProtocolVersion)
	}
	if exp.DeviceID != "DEVICE-UUID" {
		t.Fatalf("DeviceID=%q", exp.DeviceID)
	}
	if exp.ICloudHelperUA != "iCloudHelper/282 (test)" {
		t.Fatalf("ICloudHelperUA=%q", exp.ICloudHelperUA)
	}
	if exp.AOSKitVersion != "AOSKit/282 (test)" {
		t.Fatalf("AOSKitVersion=%q", exp.AOSKitVersion)
	}

	hw := exp.Hardware
	if hw.ProductName != "MacBookPro18,3" {
		t.Fatalf("ProductName=%q", hw.ProductName)
	}
	if !bytes.Equal(testOABSMAC, hw.MACAddress) {
		t.Fatalf("MACAddress mismatch")
	}
	if hw.PlatformSerial != "C02SERIALVALUE" {
		t.Fatalf("PlatformSerial=%q", hw.PlatformSerial)
	}
	if hw.PlatformUUID != "PLATFORM-UUID" {
		t.Fatalf("PlatformUUID=%q", hw.PlatformUUID)
	}
	if hw.RootDiskUUID != "ROOT-DISK-UUID" {
		t.Fatalf("RootDiskUUID=%q", hw.RootDiskUUID)
	}
	if hw.BoardID != "Mac-BBAA2211FFEE0011" {
		t.Fatalf("BoardID=%q", hw.BoardID)
	}
	if hw.OSBuildNumber != "21G217" {
		t.Fatalf("OSBuildNumber=%q", hw.OSBuildNumber)
	}
	if !bytes.Equal([]byte{1, 2, 3}, hw.SerialEnc) {
		t.Fatalf("SerialEnc mismatch")
	}
	if !bytes.Equal([]byte{4, 5}, hw.PlatformUUIDEnc) {
		t.Fatalf("PlatformUUIDEnc mismatch")
	}
	if !bytes.Equal([]byte{6}, hw.RootDiskUUIDEnc) {
		t.Fatalf("RootDiskUUIDEnc mismatch")
	}
	if !bytes.Equal(testOABSROM, hw.ROM) {
		t.Fatalf("ROM mismatch")
	}
	if !bytes.Equal([]byte{7, 8, 9, 10}, hw.ROMEnc) {
		t.Fatalf("ROMEnc mismatch")
	}
	if hw.MLB != "MLB-STRING-VALUE" {
		t.Fatalf("MLB=%q", hw.MLB)
	}
	if !bytes.Equal([]byte{11, 12}, hw.MLBEnc) {
		t.Fatalf("MLBEnc mismatch")
	}
}

func TestParseOABSPlainBase64(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(buildTestFullOABSPayload(0))
	exp, err := ParseOABS(b64, "")
	if err != nil {
		t.Fatalf("ParseOABS failed: %v", err)
	}
	if exp.Hardware.PlatformSerial != "C02SERIALVALUE" {
		t.Fatalf("PlatformSerial=%q", exp.Hardware.PlatformSerial)
	}
}

func TestParseOABSFlagSelectsPreventSharing(t *testing.T) {
	exp1, err := ParseOABSPayload(buildTestFullOABSPayload(1))
	if err != nil {
		t.Fatalf("flag=1 failed: %v", err)
	}
	if !exp1.PreventSharing {
		t.Fatalf("flag=1 should set PreventSharing=true")
	}
	exp0, err := ParseOABSPayload(buildTestFullOABSPayload(0))
	if err != nil {
		t.Fatalf("flag=0 failed: %v", err)
	}
	if exp0.PreventSharing {
		t.Fatalf("flag=0 should set PreventSharing=false")
	}
}

func TestParseOABSUnknownFieldsSkipped(t *testing.T) {
	ident := pbMessage(
		pbStringField(1, "MacBookPro18,3"),
		pbBytesField(2, testOABSMAC),
		pbStringField(3, "C02SERIALVALUE"),
		pbStringField(13, "MLB-STRING-VALUE"),
		pbBytesField(11, testOABSROM),
		pbVarintField(20, 12345),
		pbBytesField(21, []byte{9, 9}),
		append(pbTag(22, 1), make([]byte, 8)...), // fixed64
		append(pbTag(23, 5), make([]byte, 4)...), // fixed32
	)
	outer := pbMessage(
		pbBytesField(1, ident),
		pbVarintField(15, 7),
		pbBytesField(16, []byte("unknown")),
	)
	payload := append([]byte("OABS\x00"), outer...)
	exp, err := ParseOABSPayload(payload)
	if err != nil {
		t.Fatalf("ParseOABSPayload with unknown fields failed: %v", err)
	}
	if exp.Hardware.PlatformSerial != "C02SERIALVALUE" {
		t.Fatalf("PlatformSerial=%q", exp.Hardware.PlatformSerial)
	}
	if exp.MacOSProductVersion != "" {
		t.Fatalf("want empty MacOSProductVersion, got %q", exp.MacOSProductVersion)
	}
}

func TestParseOABSWrongMagicFails(t *testing.T) {
	payload := []byte("XABS\x00")
	_, err := ParseOABSPayload(payload)
	if err == nil || !strings.Contains(err.Error(), "nac_oabs_invalid_magic") {
		t.Fatalf("expected nac_oabs_invalid_magic, got %v", err)
	}
	_, err = ParseOABS(base64.StdEncoding.EncodeToString(payload), "")
	if err == nil || !strings.Contains(err.Error(), "nac_oabs_invalid_magic") {
		t.Fatalf("expected nac_oabs_invalid_magic from ParseOABS, got %v", err)
	}
}

func TestParseOABSTruncatedMissingIdentAndBadFlag(t *testing.T) {
	if _, err := ParseOABSPayload([]byte("OA")); err == nil {
		t.Fatalf("expected error for truncated payload")
	}
	if _, err := ParseOABSPayload([]byte("OABS\x00")); err == nil {
		t.Fatalf("expected error for empty outer message")
	}
	noIdent := pbMessage(pbStringField(2, "13.4"))
	if _, err := ParseOABSPayload(append([]byte("OABS\x00"), noIdent...)); err == nil {
		t.Fatalf("expected error for missing identifier message")
	}
	if _, err := ParseOABSPayload(append([]byte("OABS\x02"), noIdent...)); err == nil {
		t.Fatalf("expected error for flag=2")
	}
}

func TestParseOABSMissingRequiredIdentifierFields(t *testing.T) {
	// Missing serial, MLB, ROM
	ident := pbMessage(pbStringField(1, "MacBookPro18,3"))
	outer := pbMessage(pbBytesField(1, ident))
	if _, err := ParseOABSPayload(append([]byte("OABS\x00"), outer...)); err == nil {
		t.Fatalf("expected error for missing required fields")
	}
	// Missing ROM only
	identNoROM := pbMessage(pbStringField(3, "SER"), pbStringField(13, "MLB"))
	if _, err := ParseOABSPayload(append([]byte("OABS\x00"), pbMessage(pbBytesField(1, identNoROM))...)); err == nil {
		t.Fatalf("expected error for missing ROM")
	}
	// Missing MLB only
	identNoMLB := pbMessage(pbStringField(3, "SER"), pbBytesField(11, testOABSROM))
	if _, err := ParseOABSPayload(append([]byte("OABS\x00"), pbMessage(pbBytesField(1, identNoMLB))...)); err == nil {
		t.Fatalf("expected error for missing MLB")
	}
}

func TestParseOABSProtocolVersionConstant(t *testing.T) {
	if OABSProtocolVersion != 1640 {
		t.Fatalf("want OABSProtocolVersion=1640, got %d", OABSProtocolVersion)
	}
}

func TestParseOABSRestrictedModeDecrypts(t *testing.T) {
	code := "MBABCDEFGH23456789ABCDEFGH234567"
	container := buildTestRestrictedContainer(t, buildTestFullOABSPayload(1), code)
	exp, err := ParseOABS(base64.StdEncoding.EncodeToString(container), code)
	if err != nil {
		t.Fatalf("ParseOABS restricted failed: %v", err)
	}
	if !exp.PreventSharing {
		t.Fatalf("want PreventSharing=true")
	}
	if exp.Hardware.PlatformSerial != "C02SERIALVALUE" || exp.Hardware.MLB != "MLB-STRING-VALUE" {
		t.Fatalf("decrypted hardware fields mismatch")
	}
}

func TestParseOABSRestrictedModeMissingOrWrongCode(t *testing.T) {
	code := "MBABCDEFGH23456789ABCDEFGH234567"
	containerB64 := base64.StdEncoding.EncodeToString(buildTestRestrictedContainer(t, buildTestFullOABSPayload(0), code))

	_, err := ParseOABS(containerB64, "")
	if err == nil || !strings.Contains(err.Error(), "nac_oabs_code_required") {
		t.Fatalf("expected nac_oabs_code_required, got %v", err)
	}

	_, err = ParseOABS(containerB64, "MBZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ")
	if err == nil || !strings.Contains(err.Error(), "nac_oabs_decrypt_failed") {
		t.Fatalf("expected nac_oabs_decrypt_failed, got %v", err)
	}
}

func TestParseOABSPlainIgnoresActivationCode(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(buildTestFullOABSPayload(0))
	exp, err := ParseOABS(b64, "not-a-code-for-plain-mode")
	if err != nil {
		t.Fatalf("ParseOABS plain with code failed: %v", err)
	}
	if exp.Hardware.PlatformSerial != "C02SERIALVALUE" {
		t.Fatalf("PlatformSerial=%q", exp.Hardware.PlatformSerial)
	}
}

func TestParseOABSMIMEBase64WithWhitespaceAndNewlines(t *testing.T) {
	raw := base64.StdEncoding.EncodeToString(buildTestFullOABSPayload(0))
	// Wrap with CRLF, LF, spaces, tabs (MIME-style).
	var b strings.Builder
	b.WriteString("  \r\n")
	for i := 0; i < len(raw); i += 16 {
		end := i + 16
		if end > len(raw) {
			end = len(raw)
		}
		b.WriteString(raw[i:end])
		b.WriteString("\r\n\t ")
	}
	exp, err := ParseOABS(b.String(), "")
	if err != nil {
		t.Fatalf("ParseOABS with MIME whitespace failed: %v", err)
	}
	if exp.Hardware.PlatformSerial != "C02SERIALVALUE" {
		t.Fatalf("PlatformSerial=%q", exp.Hardware.PlatformSerial)
	}
	// Also test unpadded base64.
	unpadded := strings.TrimRight(raw, "=")
	if _, err := ParseOABS(unpadded, ""); err != nil {
		t.Fatalf("ParseOABS unpadded base64 failed: %v", err)
	}
}

func TestParseOABSMalformedPKCS7PaddingDoesNotPanic(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"not block aligned", []byte{1, 2, 3}},
		{"pad byte 0", append(make([]byte, 15), 0x00)},
		{"pad byte 17", append(make([]byte, 15), 0x11)},
		{"inconsistent pad bytes", []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x01, 0x03, 0x03}},
		{"all 0xff", bytes.Repeat([]byte{0xff}, 16)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pkcs7Unpad(tc.data, aes.BlockSize); err == nil {
				t.Fatalf("expected pkcs7Unpad failure for %s", tc.name)
			}
		})
	}
	// Short / unaligned Salted__ container must fail cleanly without panic.
	shortCont := base64.StdEncoding.EncodeToString([]byte("Salted__12345678short"))
	if _, err := ParseOABS(shortCont, "some-code"); err == nil {
		t.Fatalf("expected error for short Salted__ container")
	}
	unalignedCont := base64.StdEncoding.EncodeToString(append([]byte("Salted__12345678"), make([]byte, 17)...))
	if _, err := ParseOABS(unalignedCont, "some-code"); err == nil {
		t.Fatalf("expected error for unaligned Salted__ container")
	}
}

func TestParseOABSMalformedProtobufSafety(t *testing.T) {
	malformedBodies := []struct {
		name string
		body []byte
	}{
		{"truncated varint tag", []byte{0x80}},
		{"truncated varint value", []byte{0x18, 0x80, 0x80}},
		{"overlong 11-byte varint", []byte{0x18, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x01}},
		{"10th byte overflow varint", []byte{0x18, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x02}},
		{"huge length-delimited (max uint64)", append([]byte{0x0a}, pbVarint(^uint64(0))...)},
		{"negative-when-signed int64 length", append([]byte{0x0a}, pbVarint(uint64(1)<<63)...)},
		{"length exceeds buffer by 1", []byte{0x0a, 0x05, 1, 2, 3, 4}},
		{"field number 0", []byte{0x00, 0x01}},
		{"wire type 3 unsupported", []byte{(1 << 3) | 3}},
		{"wire type 4 unsupported", []byte{(1 << 3) | 4}},
		{"wire type 6 unsupported", []byte{(1 << 3) | 6}},
		{"wire type 7 unsupported", []byte{(1 << 3) | 7}},
		{"truncated fixed64", []byte{(20 << 3) | 1, 1, 2, 3}},
		{"truncated fixed32", []byte{(20 << 3) | 5, 1, 2}},
		{"wrong wire type for outer field 1", pbVarintField(1, 42)},
		{"wrong wire type for outer field 3", pbStringField(3, "not-varint")},
	}
	for _, tc := range malformedBodies {
		t.Run(tc.name, func(t *testing.T) {
			payload := append([]byte("OABS\x00"), tc.body...)
			_, err := ParseOABSPayload(payload)
			if err == nil {
				t.Fatalf("expected error for malformed protobuf: %s", tc.name)
			}
			if !strings.Contains(err.Error(), "nac_oabs_invalid_protobuf") {
				t.Fatalf("expected nac_oabs_invalid_protobuf for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestParseOABSFeedsHardwareToBinAndMint(t *testing.T) {
	exp, err := ParseOABSPayload(buildTestFullOABSPayload(0))
	if err != nil {
		t.Fatalf("ParseOABSPayload failed: %v", err)
	}
	if err := exp.Hardware.Validate(); err != nil {
		t.Fatalf("parsed hardware Validate failed: %v", err)
	}
	sessionBin, err := exp.Hardware.ToBin()
	if err != nil {
		t.Fatalf("parsed hardware ToBin failed: %v", err)
	}
	if len(sessionBin) == 0 || len(sessionBin) > SessionScrambleTarget {
		t.Fatalf("unexpected sessionBin length: %d", len(sessionBin))
	}
	est, err := EstablishKeys(mustHex(t, vecValKESessionInfo), seedForModelKey(mustHex(t, vecValKEPearKey)))
	if err != nil {
		t.Fatalf("EstablishKeys failed: %v", err)
	}
	stamp, err := Mint(est, &exp.Hardware, nil)
	if err != nil {
		t.Fatalf("Mint from parsed OABS failed: %v", err)
	}
	if len(stamp) != StampBytes {
		t.Fatalf("want %d bytes, got %d", StampBytes, len(stamp))
	}
}

func TestParseOABSErrorsDoNotLeakSecrets(t *testing.T) {
	secretCode := "MB-SUPER-SECRET-ACTIVATION-CODE-999"
	secretRawText := "!!!NOT-VALID-BASE64-SUPER-SECRET-OABS-RAW!!!"
	secretSerial := "C02-SECRET-SERIAL-XYZ"
	secretMLB := "MLB-SECRET-BOARD-XYZ"

	// 1. Invalid base64 must not echo raw text or activation code.
	_, err := ParseOABS(secretRawText, secretCode)
	assertNoSecretInError(t, err, secretRawText, secretCode)

	// 2. Empty text must not echo activation code.
	_, err = ParseOABS("   \r\n\t ", secretCode)
	assertNoSecretInError(t, err, secretCode)

	// 3. Restricted missing code & wrong code must not echo container or code.
	ident := pbMessage(
		pbStringField(3, secretSerial),
		pbStringField(13, secretMLB),
		pbBytesField(11, testOABSROM),
	)
	payload := append([]byte("OABS\x01"), pbMessage(pbBytesField(1, ident))...)
	cont := buildTestRestrictedContainer(t, payload, secretCode)
	contB64 := base64.StdEncoding.EncodeToString(cont)

	_, err = ParseOABS(contB64, "")
	assertNoSecretInError(t, err, contB64, secretCode, secretSerial, secretMLB)

	wrongCode := "WRONG-SECRET-ACTIVATION-CODE-888"
	_, err = ParseOABS(contB64, wrongCode)
	assertNoSecretInError(t, err, contB64, secretCode, wrongCode, secretSerial, secretMLB)

	// 4. Invalid magic must not echo raw payload.
	badMagic := base64.StdEncoding.EncodeToString([]byte("NOPE\x00" + secretSerial))
	_, err = ParseOABS(badMagic, secretCode)
	assertNoSecretInError(t, err, badMagic, secretCode, secretSerial)

	// 5. Missing required field inside identifier must not echo other identifier fields.
	partialIdent := pbMessage(pbStringField(3, secretSerial))
	partialPayload := append([]byte("OABS\x00"), pbMessage(pbBytesField(1, partialIdent))...)
	_, err = ParseOABSPayload(partialPayload)
	assertNoSecretInError(t, err, secretSerial)
}

func assertNoSecretInError(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected non-nil error")
	}
	msg := err.Error()
	for _, s := range secrets {
		if s != "" && strings.Contains(msg, s) {
			t.Fatalf("error leaked secret %q: %s", s, msg)
		}
	}
}
