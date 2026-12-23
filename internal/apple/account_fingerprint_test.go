package apple

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func decodeAccountFingerprintForTest(t *testing.T, encoded string) (string, bool) {
	t.Helper()
	const alphabet = ".0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz"
	if len(encoded) < 5 {
		t.Fatalf("fingerprint too short: %q", encoded)
	}
	payload := encoded[:len(encoded)-3]
	crcSuffix := encoded[len(encoded)-3:]

	idx := make(map[byte]uint64, len(alphabet))
	for i := 0; i < len(alphabet); i++ {
		idx[alphabet[i]] = uint64(i)
	}
	// Build reverse lookup table for variable-length codes.
	type codeKey struct {
		width uint
		value uint64
	}
	rev := make(map[codeKey]byte, len(accountFDCodes))
	maxWidth := uint(0)
	for b, c := range accountFDCodes {
		rev[codeKey{width: c[0], value: uint64(c[1])}] = b
		if c[0] > maxWidth {
			maxWidth = c[0]
		}
	}

	var bits []uint8
	for i := 0; i < len(payload); i++ {
		v, ok := idx[payload[i]]
		if !ok {
			t.Fatalf("invalid alphabet char %q in %q", payload[i], encoded)
		}
		for shift := 5; shift >= 0; shift-- {
			bits = append(bits, uint8((v>>shift)&1))
		}
	}
	// Skip 12-bit header prefix (two 6-bit words).
	pos := 12
	var compressed []byte
	for pos < len(bits) {
		var acc uint64
		matched := false
		for w := uint(1); w <= maxWidth && pos+int(w) <= len(bits); w++ {
			acc = (acc << 1) | uint64(bits[pos+int(w)-1])
			if b, ok := rev[codeKey{width: w, value: acc}]; ok {
				pos += int(w)
				if b == 0 {
					matched = true
					pos = len(bits)
					break
				}
				compressed = append(compressed, b)
				matched = true
				break
			}
		}
		if !matched {
			t.Fatalf("failed to decode FD bitstream at bit %d", pos)
		}
	}

	tokens := strings.Split("%20 ;;; %3B %2C und fin ed; %28 %29 %3A /53 ike Web 0; .0 e; on il ck 01 in Mo fa 00 32 la .1 ri it %u le", " ")
	var rawBuilder strings.Builder
	for _, b := range compressed {
		if b >= 1 && int(b) <= len(tokens) {
			rawBuilder.WriteString(tokens[b-1])
		} else {
			rawBuilder.WriteByte(b)
		}
	}
	raw := rawBuilder.String()

	crc := uint16(0xffff)
	for _, b := range []byte(raw) {
		crc = crc>>8 | crc<<8
		crc ^= uint16(b)
		crc ^= (crc & 255) >> 4
		crc ^= crc << 12
		crc ^= (crc & 255) << 5
	}
	wantCRC := string([]byte{
		alphabet[(crc>>12)&63],
		alphabet[(crc>>6)&63],
		alphabet[crc&63],
	})
	return raw, crcSuffix == wantCRC
}

func TestAccountFingerprint_DeterministicUniqueAndCompliant(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		loc = time.FixedZone("EST", -5*3600)
	}
	now := time.Date(2026, 6, 15, 14, 30, 0, 0, loc)

	// Legacy signature remains compatible and valid.
	legacyFP := accountFingerprint(now)
	rawLegacy, crcOK := decodeAccountFingerprintForTest(t, legacyFP)
	if !crcOK {
		t.Fatalf("legacy accountFingerprint CRC mismatch")
	}
	if !strings.HasPrefix(rawLegacy, "TF1;020;") || !strings.Contains(rawLegacy, ";MacIntel;") {
		t.Fatalf("legacy accountFingerprint missing MacIntel Safari profile: %q", rawLegacy)
	}

	inA := AccountFingerprintInput{
		Seed:      "acct-alpha-uuid",
		UserAgent: userAgent,
		Locale:    "en-US",
		Timezone:  "America/New_York",
	}
	inB := AccountFingerprintInput{
		Seed:      "acct-beta-uuid",
		UserAgent: userAgent,
		Locale:    "ja-JP",
		Timezone:  "Asia/Tokyo",
	}
	fpA1 := accountFingerprintFor(now, inA)
	fpA2 := accountFingerprintFor(now, inA)
	fpB := accountFingerprintFor(now, inB)

	if fpA1 != fpA2 {
		t.Fatalf("fingerprint must be deterministic for same account seed")
	}
	if fpA1 == fpB {
		t.Fatalf("different accounts must produce distinct fingerprints")
	}

	rawA, okA := decodeAccountFingerprintForTest(t, fpA1)
	if !okA {
		t.Fatalf("account A fingerprint CRC mismatch")
	}
	fields := strings.Split(strings.TrimSuffix(rawA, ";"), ";")
	if len(fields) != 91 {
		t.Fatalf("expected 91 FD fields, got %d", len(fields))
	}
	if fields[4] != "MacIntel" {
		t.Fatalf("expected platform MacIntel, got %q", fields[4])
	}
	if fields[9] != "24" && fields[9] != "30" {
		t.Fatalf("expected color depth 24 or 30, got %q", fields[9])
	}
	if !strings.HasPrefix(fields[19], "cnv_") || !strings.HasPrefix(fields[21], "wgl_") || !strings.HasPrefix(fields[22], "fnt_") {
		t.Fatalf("missing canvas/webgl/font hashes: %q %q %q", fields[19], fields[21], fields[22])
	}
	if fields[89] != "5.6.1-0" {
		t.Fatalf("unexpected FD trailer version %q", fields[89])
	}
}

func TestClient_DynamicLocaleAndSeededFDClientInfo(t *testing.T) {
	var seenAuthQuery url.Values
	var seenAuthFD string
	var seenHMEBody map[string]string

	c, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.Path, "/authorize/signin"):
				seenAuthQuery = r.URL.Query()
				seenAuthFD = r.Header.Get("X-Apple-I-FD-Client-Info")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
				}, nil
			case strings.HasSuffix(r.URL.Path, "/v1/hme/generate"):
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &seenHMEBody)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"success":true,"result":{"hme":"test@icloud.com"}}`)),
				}, nil
			case strings.HasSuffix(r.URL.Path, "/v1/hme/reserve"):
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"success":true,"result":{"hme":{"anonymousId":"id-1","hme":"test@icloud.com","label":"lbl","isActive":true}}}`)),
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{}`)),
				}, nil
			}
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// Non-CN region with BR country code must emit pt_BR / pt-br instead of hardcoded en_US / en-us.
	sess := &Session{
		AppleID:                "br-user@example.com",
		ClientID:               "client-seed-br-1",
		FrameID:                "frame-1",
		Region:                 RegionGlobal,
		CountryCode:            "BR",
		DSID:                   "100001",
		PremiumMailSettingsURL: "https://p42-maildomainws.icloud.com",
	}
	op, err := c.newOperationForContext(context.Background(), sess)
	if err != nil {
		t.Fatalf("newOperationForContext: %v", err)
	}
	if err := op.authorize(context.Background()); err != nil {
		t.Fatalf("authorize: %v", err)
	}
	if got := seenAuthQuery.Get("language"); got != "pt_BR" {
		t.Fatalf("authorize language=%q want pt_BR", got)
	}
	var fd map[string]string
	if err := json.Unmarshal([]byte(seenAuthFD), &fd); err != nil {
		t.Fatalf("unmarshal X-Apple-I-FD-Client-Info: %v (%q)", err, seenAuthFD)
	}
	if fd["L"] != "pt-BR" || fd["F"] == "" {
		t.Fatalf("unexpected FD client info: %v", fd)
	}
	if _, ok := decodeAccountFingerprintForTest(t, fd["F"]); !ok {
		t.Fatalf("authorize FD payload CRC invalid")
	}

	// CreateAlias with JP persona context must emit ja-jp.
	jpCtx := WithAccountPersona(context.Background(), AccountPersona{
		Language:  "ja-JP",
		Timezone:  "Asia/Tokyo",
		UserAgent: userAgent,
	})
	if _, _, err := c.CreateAlias(jpCtx, *sess, "lbl", "note"); err != nil {
		t.Fatalf("CreateAlias: %v", err)
	}
	if got := seenHMEBody["langCode"]; got != "ja-jp" {
		t.Fatalf("CreateAlias langCode=%q want ja-jp", got)
	}
}

func TestDeviceFidelity_FrozenSafariWebUAValidation(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// Frozen Safari 18.x UA with macOS 15.2 hardware profile must pass without OS mismatch.
	cOK := newCollector(DimensionIdentityPersona, WeightIdentityPersona)
	evaluateChannelUAFingerprint(cOK, ChannelPersonaObservation{
		Channel:   ChannelWeb,
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15",
	}, "Mac16,1", "15.2", "24C101", 15, 2, true, "America/New_York", now)
	if cOK.seen[CodePersonaWebUAOSMismatch] || cOK.seen[CodePersonaWebUAPlatformMismatch] {
		t.Fatalf("frozen Safari 18.x UA should not trigger fidelity findings: %+v", cOK.findings)
	}

	// Non-frozen macOS 15_2 UA must trigger CodePersonaWebUAOSMismatch.
	cBad := newCollector(DimensionIdentityPersona, WeightIdentityPersona)
	evaluateChannelUAFingerprint(cBad, ChannelPersonaObservation{
		Channel:   ChannelWeb,
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 15_2) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15",
	}, "Mac16,1", "15.2", "24C101", 15, 2, true, "America/New_York", now)
	if !cBad.seen[CodePersonaWebUAOSMismatch] {
		t.Fatalf("non-frozen OS X 15_2 UA must trigger %s", CodePersonaWebUAOSMismatch)
	}
}

func TestClient_SafariTransportWrappingAndMockPreservation(t *testing.T) {
	// Default direct client wraps with Safari uTLS transport.
	directClient, err := NewClient(Config{})
	if err != nil {
		t.Fatalf("NewClient default: %v", err)
	}
	if _, isRawStd := directClient.transport.(*http.Transport); isRawStd {
		t.Fatalf("default apple.Client transport should be wrapped with Safari uTLS transport")
	}
	acctRT, err := directClient.requestTransport(WithAccount(context.Background(), 42))
	if err != nil {
		t.Fatalf("requestTransport(WithAccount): %v", err)
	}
	if _, isRawStd := acctRT.(*http.Transport); isRawStd {
		t.Fatalf("per-account direct transport should be wrapped with Safari uTLS transport")
	}
	if acctRT == directClient.transport {
		t.Fatalf("WithAccount must isolate connection pool per account")
	}
	directClient.EvictAccountTransports(42)

	// Standard *http.Transport is wrapped.
	stdClient, err := NewClient(Config{Transport: &http.Transport{}})
	if err != nil {
		t.Fatalf("NewClient std transport: %v", err)
	}
	if _, isRawStd := stdClient.transport.(*http.Transport); isRawStd {
		t.Fatalf("apple.Client with *http.Transport should be wrapped with Safari uTLS transport")
	}

	// Custom mock RoundTripper is preserved untouched.
	mockRT := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	mockClient, err := NewClient(Config{Transport: mockRT})
	if err != nil {
		t.Fatalf("NewClient mock: %v", err)
	}
	if _, ok := mockClient.transport.(roundTripFunc); !ok {
		t.Fatalf("apple.Client must preserve custom mock RoundTripper, got %T", mockClient.transport)
	}
}

func TestAccountFingerprint_TimezoneAlignmentAcrossHostLocations(t *testing.T) {
	// Fixed UTC instant: 2026-07-15 02:30:00 UTC
	// - America/Los_Angeles (PDT, UTC-7): 7/14/2026, 7:30:00 PM, JS offset = +420
	// - Asia/Shanghai (CST, UTC+8):       7/15/2026, 10:30:00 AM, JS offset = -480
	utcNow := time.Date(2026, 7, 15, 2, 30, 0, 0, time.UTC)

	cases := []struct {
		tz         string
		wantOffset string
		wantLocal  string
	}{
		{
			tz:         "America/Los_Angeles",
			wantOffset: "420",
			wantLocal:  "7/14/2026, 7:30:00 PM",
		},
		{
			tz:         "Asia/Shanghai",
			wantOffset: "-480",
			wantLocal:  "7/15/2026, 10:30:00 AM",
		},
	}

	for _, tc := range cases {
		t.Run(tc.tz, func(t *testing.T) {
			fp := accountFingerprintFor(utcNow, AccountFingerprintInput{
				Seed:      "tz-test-seed",
				UserAgent: userAgent,
				Locale:    "en-US",
				Timezone:  tc.tz,
			})
			raw, ok := decodeAccountFingerprintForTest(t, fp)
			if !ok {
				t.Fatalf("CRC mismatch for tz=%s", tc.tz)
			}
			fields := strings.Split(strings.TrimSuffix(raw, ";"), ";")
			if len(fields) != 91 {
				t.Fatalf("expected 91 fields, got %d", len(fields))
			}
			gotTZ, _ := url.QueryUnescape(fields[12])
			gotOffset, _ := url.QueryUnescape(fields[11])
			gotLocal, _ := url.QueryUnescape(fields[54])
			if gotTZ != tc.tz {
				t.Fatalf("fields[12] tz = %q, want %q", gotTZ, tc.tz)
			}
			if gotOffset != tc.wantOffset {
				t.Fatalf("fields[11] jsTZOffset = %q, want %q", gotOffset, tc.wantOffset)
			}
			if gotLocal != tc.wantLocal {
				t.Fatalf("fields[54] local time = %q, want %q", gotLocal, tc.wantLocal)
			}
		})
	}

	// Invalid IANA timezone falls back gracefully without panicking.
	fallbackFP := accountFingerprintFor(utcNow, AccountFingerprintInput{
		Seed:      "tz-invalid-seed",
		UserAgent: userAgent,
		Locale:    "en-US",
		Timezone:  "Invalid/Zone_Name",
	})
	rawFallback, ok := decodeAccountFingerprintForTest(t, fallbackFP)
	if !ok {
		t.Fatalf("fallback CRC mismatch")
	}
	fallbackFields := strings.Split(strings.TrimSuffix(rawFallback, ";"), ";")
	if fallbackFields[11] != "0" {
		t.Fatalf("invalid tz should fall back to original UTC offset 0, got %q", fallbackFields[11])
	}
	if fallbackFields[12] != "UTC" {
		t.Fatalf("invalid tz should keep timezone name aligned with UTC, got %q", fallbackFields[12])
	}
}

func TestAccountFingerprint_Safari18SlotConsistency(t *testing.T) {
	instant := time.Date(2026, 7, 15, 2, 30, 45, 0, time.UTC)
	input := AccountFingerprintInput{
		Seed:      "stable-account-91",
		UserAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.5 Safari/605.1.15",
		Locale:    "ja_jp",
		Timezone:  "Asia/Tokyo",
		Model:     "Mac16,1",
	}
	fp1 := accountFingerprintFor(instant, input)
	fp2 := accountFingerprintFor(instant, input)
	if fp1 != fp2 {
		t.Fatal("fixed Safari 18 persona must produce identical FD payloads")
	}
	raw, ok := decodeAccountFingerprintForTest(t, fp1)
	if !ok {
		t.Fatal("FD CRC mismatch")
	}
	fields := strings.Split(strings.TrimSuffix(raw, ";"), ";")
	if len(fields) != 91 {
		t.Fatalf("expected 91 fields, got %d", len(fields))
	}
	decode := func(index int) string {
		value, err := url.QueryUnescape(fields[index])
		if err != nil {
			t.Fatalf("decode field %d: %v", index, err)
		}
		return value
	}
	if decode(11) != "-540" || decode(12) != "Asia/Tokyo" {
		t.Fatalf("timezone slots diverged: offset=%q zone=%q", decode(11), decode(12))
	}
	if decode(13) != "ja-JP" || decode(14) != "ja-JP,ja" {
		t.Fatalf("language slots diverged: locale=%q languages=%q", decode(13), decode(14))
	}
	if decode(54) != "7/15/2026, 11:30:45" {
		t.Fatalf("Japanese locale should use a 24-hour local clock, got %q", decode(54))
	}

	changedPersona := input
	changedPersona.Locale = "en-US"
	changedPersona.Timezone = "America/New_York"
	changedRaw, changedOK := decodeAccountFingerprintForTest(t, accountFingerprintFor(instant, changedPersona))
	if !changedOK {
		t.Fatal("changed persona FD CRC mismatch")
	}
	changedFields := strings.Split(strings.TrimSuffix(changedRaw, ";"), ";")
	for _, index := range []int{7, 8, 9, 10, 17, 19, 20, 21} {
		if fields[index] != changedFields[index] {
			t.Fatalf("hardware field %d changed with locale/timezone: %q != %q", index, fields[index], changedFields[index])
		}
	}
	changedLocal, _ := url.QueryUnescape(changedFields[54])
	if changedLocal != "7/14/2026, 10:30:45 PM" {
		t.Fatalf("en-US locale should use a 12-hour local clock, got %q", changedLocal)
	}
}

func TestAccountFingerprint_ModelArchitectureConsistency(t *testing.T) {
	now := time.Date(2026, 7, 15, 14, 30, 0, 0, time.UTC)

	intelAllowedCores := map[string]bool{"4": true, "6": true, "8": true, "12": true}
	intelAllowedGPUs := map[string]bool{
		"Intel Inc./Intel(R) Iris(TM) Plus Graphics":                    true,
		"Intel Inc./Intel(R) UHD Graphics 630":                          true,
		"ATI Technologies Inc./AMD Radeon Pro 5300M OpenGL Engine":      true,
	}
	intelAllowedScreens := map[string]bool{}
	for _, p := range intelMacDisplayProfiles {
		intelAllowedScreens[p.screen] = true
	}

	appleAllowedCores := map[string]bool{"8": true, "10": true, "12": true, "14": true}
	appleAllowedGPUs := map[string]bool{
		"Apple Inc./Apple GPU": true,
		"Apple Inc./Apple M2":  true,
		"Apple Inc./Apple M3":  true,
		"Apple Inc./Apple M4":  true,
	}
	appleAllowedScreens := map[string]bool{}
	for _, p := range appleSiliconDisplayProfiles {
		appleAllowedScreens[p.screen] = true
	}

	intelModels := []string{
		"", // legacy empty fallback -> Intel T2 family
		"MacBookPro15,1",
		"MacBookPro16,1",
		"MacBookAir8,1",
		"MacBookAir9,1",
		"iMac19,1",
		"iMac20,1",
		"Macmini8,1",
	}
	for _, model := range intelModels {
		for i := 0; i < 32; i++ {
			in := AccountFingerprintInput{
				Seed:      fmt.Sprintf("intel-acct-%d", i),
				UserAgent: userAgent,
				Locale:    "en-US",
				Timezone:  "America/New_York",
				Model:     model,
			}
			fp := accountFingerprintFor(now, in)
			raw, ok := decodeAccountFingerprintForTest(t, fp)
			if !ok {
				t.Fatalf("model=%q seed=%d CRC mismatch", model, i)
			}
			fields := strings.Split(strings.TrimSuffix(raw, ";"), ";")
			if len(fields) != 91 {
				t.Fatalf("model=%q expected 91 fields, got %d", model, len(fields))
			}
			screen, _ := url.QueryUnescape(fields[7])
			cores, _ := url.QueryUnescape(fields[17])
			gpu, _ := url.QueryUnescape(fields[20])
			if strings.Contains(gpu, "Apple M2") || strings.Contains(gpu, "Apple M3") || strings.Contains(gpu, "Apple M4") || strings.Contains(gpu, "Apple GPU") {
				t.Fatalf("Intel model=%q emitted Apple Silicon GPU %q", model, gpu)
			}
			if !intelAllowedGPUs[gpu] {
				t.Fatalf("Intel model=%q emitted unexpected GPU %q", model, gpu)
			}
			if !intelAllowedCores[cores] {
				t.Fatalf("Intel model=%q emitted unexpected core count %q", model, cores)
			}
			if !intelAllowedScreens[screen] {
				t.Fatalf("Intel model=%q emitted non-Intel display %q", model, screen)
			}
		}
	}

	appleSiliconModels := []string{
		"Mac14,2",
		"Mac14,9",
		"Mac15,12",
		"Mac15,6",
		"Mac16,1",
		"Mac16,12",
		"MacBookAir10,1",
	}
	for _, model := range appleSiliconModels {
		for i := 0; i < 32; i++ {
			in := AccountFingerprintInput{
				Seed:      fmt.Sprintf("as-acct-%d", i),
				UserAgent: userAgent,
				Locale:    "en-US",
				Timezone:  "America/Los_Angeles",
				Model:     model,
			}
			fp := accountFingerprintFor(now, in)
			raw, ok := decodeAccountFingerprintForTest(t, fp)
			if !ok {
				t.Fatalf("model=%q seed=%d CRC mismatch", model, i)
			}
			fields := strings.Split(strings.TrimSuffix(raw, ";"), ";")
			if len(fields) != 91 {
				t.Fatalf("model=%q expected 91 fields, got %d", model, len(fields))
			}
			screen, _ := url.QueryUnescape(fields[7])
			cores, _ := url.QueryUnescape(fields[17])
			gpu, _ := url.QueryUnescape(fields[20])
			if strings.Contains(gpu, "Intel") || strings.Contains(gpu, "Iris") || strings.Contains(gpu, "ATI") || strings.Contains(gpu, "Radeon") {
				t.Fatalf("Apple Silicon model=%q emitted Intel/AMD GPU %q", model, gpu)
			}
			if !appleAllowedGPUs[gpu] {
				t.Fatalf("Apple Silicon model=%q emitted unexpected GPU %q", model, gpu)
			}
			if strings.HasPrefix(model, "Mac14,") && (strings.Contains(gpu, "M3") || strings.Contains(gpu, "M4")) {
				t.Fatalf("M2 model=%q emitted mismatched generation GPU %q", model, gpu)
			}
			if strings.HasPrefix(model, "Mac15,") && (strings.Contains(gpu, "M2") || strings.Contains(gpu, "M4")) {
				t.Fatalf("M3 model=%q emitted mismatched generation GPU %q", model, gpu)
			}
			if strings.HasPrefix(model, "Mac16,") && (strings.Contains(gpu, "M2") || strings.Contains(gpu, "M3")) {
				t.Fatalf("M4 model=%q emitted mismatched generation GPU %q", model, gpu)
			}
			if !appleAllowedCores[cores] {
				t.Fatalf("Apple Silicon model=%q emitted unexpected core count %q", model, cores)
			}
			if !appleAllowedScreens[screen] {
				t.Fatalf("Apple Silicon model=%q emitted non-Apple-Silicon display %q", model, screen)
			}
		}
	}

	// Deterministic for same account+model, distinct across accounts and models.
	in1 := AccountFingerprintInput{Seed: "acct-same", UserAgent: userAgent, Locale: "en-US", Timezone: "UTC", Model: "Mac16,1"}
	in1Again := AccountFingerprintInput{Seed: "acct-same", UserAgent: userAgent, Locale: "en-US", Timezone: "UTC", Model: "Mac16,1"}
	inOtherAcct := AccountFingerprintInput{Seed: "acct-other", UserAgent: userAgent, Locale: "en-US", Timezone: "UTC", Model: "Mac16,1"}
	inIntelSameAcct := AccountFingerprintInput{Seed: "acct-same", UserAgent: userAgent, Locale: "en-US", Timezone: "UTC", Model: "MacBookPro15,1"}

	if accountFingerprintFor(now, in1) != accountFingerprintFor(now, in1Again) {
		t.Fatal("same account + model must produce identical fingerprint")
	}
	if accountFingerprintFor(now, in1) == accountFingerprintFor(now, inOtherAcct) {
		t.Fatal("distinct accounts must produce distinct fingerprints")
	}
	if accountFingerprintFor(now, in1) == accountFingerprintFor(now, inIntelSameAcct) {
		t.Fatal("distinct models for same seed must produce distinct fingerprints")
	}
}

func TestClient_PropagatesAccountDeviceModelToFDClientInfo(t *testing.T) {
	var seenFD string
	c, err := NewClient(Config{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenFD = r.Header.Get("X-Apple-I-FD-Client-Info")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	extractGPU := func(model string) string {
		seenFD = ""
		sess := &Session{
			AppleID:     "model-user@example.com",
			ClientID:    "client-model-seed-1",
			FrameID:     "frame-model",
			Region:      RegionGlobal,
			CountryCode: "US",
		}
		ctx := WithAccountDeviceModel(context.Background(), model)
		op, err := c.newOperationForContext(ctx, sess)
		if err != nil {
			t.Fatalf("newOperationForContext(%s): %v", model, err)
		}
		if err := op.authorize(ctx); err != nil {
			t.Fatalf("authorize(%s): %v", model, err)
		}
		var fd map[string]string
		if err := json.Unmarshal([]byte(seenFD), &fd); err != nil {
			t.Fatalf("unmarshal FD(%s): %v", model, err)
		}
		raw, ok := decodeAccountFingerprintForTest(t, fd["F"])
		if !ok {
			t.Fatalf("FD CRC mismatch for model %s", model)
		}
		fields := strings.Split(strings.TrimSuffix(raw, ";"), ";")
		gpu, _ := url.QueryUnescape(fields[20])
		return gpu
	}

	if gpu := extractGPU("Mac16,1"); !strings.HasPrefix(gpu, "Apple Inc./") {
		t.Fatalf("expected Apple Silicon GPU for Mac16,1 via client context, got %q", gpu)
	}
	if gpu := extractGPU("MacBookPro15,1"); strings.HasPrefix(gpu, "Apple Inc./") {
		t.Fatalf("expected Intel/AMD GPU for MacBookPro15,1 via client context, got %q", gpu)
	}
}
