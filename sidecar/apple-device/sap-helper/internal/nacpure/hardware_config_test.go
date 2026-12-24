// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"bytes"
	"strings"
	"testing"
)

func testValidHardwareConfig() *HardwareConfig {
	return &HardwareConfig{
		ProductName:     "TestMac1,1",
		OSBuildNumber:   "25A1",
		PlatformSerial:  "ABC123",
		PlatformUUID:    "UUID-1",
		RootDiskUUID:    "UUID-2",
		BoardID:         "Mac-ZZ",
		MACAddress:      []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55},
		ROM:             []byte{0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f},
		MLB:             "MLB17CHARS000001",
		SerialEnc:       []byte{1, 2, 3},
		PlatformUUIDEnc: []byte{4, 4},
		RootDiskUUIDEnc: []byte{5, 5, 5, 5, 5},
		ROMEnc:          []byte{6, 6, 6, 6, 6, 6, 6},
		MLBEnc:          []byte{0xfe, 0xff},
	}
}

func toBinTestStr(s string) []byte {
	out := make([]byte, 0, len(s)+2)
	out = append(out, byte(len(s)+1))
	out = append(out, s...)
	out = append(out, 0)
	return out
}

func toBinTestItem(b ...byte) []byte {
	out := make([]byte, 0, len(b)+1)
	out = append(out, byte(len(b)))
	out = append(out, b...)
	return out
}

func TestHardwareConfigToBinMatchesClosedGrammar(t *testing.T) {
	var expected []byte
	expected = append(expected, toBinTestStr("TestMac1,1")...)
	expected = append(expected, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55)
	expected = append(expected, toBinTestStr("ABC123")...)
	expected = append(expected, toBinTestStr("UUID-1")...)
	expected = append(expected, toBinTestStr("UUID-2")...)
	expected = append(expected, toBinTestStr("Mac-ZZ")...)
	expected = append(expected, toBinTestStr("25A1")...)
	expected = append(expected, 0x00, 0x03, 0x0b, 0x52)
	expected = append(expected, toBinTestItem(1, 2, 3)...)
	expected = append(expected, toBinTestItem(4, 4)...)
	expected = append(expected, toBinTestItem(5, 5, 5, 5, 5)...)
	expected = append(expected, toBinTestItem(0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f)...)
	expected = append(expected, toBinTestItem(6, 6, 6, 6, 6, 6, 6)...)
	expected = append(expected, toBinTestItem([]byte("MLB17CHARS000001")...)...)
	expected = append(expected, toBinTestItem(0xfe, 0xff)...)

	got, err := testValidHardwareConfig().ToBin()
	if err != nil {
		t.Fatalf("ToBin failed: %v", err)
	}
	if !bytes.Equal(expected, got) {
		t.Fatalf("ToBin grammar mismatch:\n got=%x\nwant=%x", got, expected)
	}
}

func TestHardwareConfigLongerMachineSerializesAtOwnLength(t *testing.T) {
	cfg := testValidHardwareConfig()
	cfg.SerialEnc = make([]byte, 200)
	got, err := cfg.ToBin()
	if err != nil {
		t.Fatalf("ToBin failed: %v", err)
	}
	constIdx := bytes.Index(got, toBinConstant[:])
	if constIdx < 0 {
		t.Fatalf("toBinConstant not found in output")
	}
	if got[constIdx+4] != 200 {
		t.Fatalf("want serialEnc length 200, got %d", got[constIdx+4])
	}
	if len(got) != constIdx+4+1+200+44 {
		t.Fatalf("want total length %d, got %d", constIdx+4+1+200+44, len(got))
	}
}

func TestHardwareConfigStringBeyondU8PrefixFailsLoudly(t *testing.T) {
	cfg := testValidHardwareConfig()
	cfg.ProductName = strings.Repeat("M", 300)
	_, err := cfg.ToBin()
	if err == nil {
		t.Fatalf("expected error for 300-char string field")
	}
	if !strings.Contains(err.Error(), "u8 length prefix") {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(err.Error(), "MMMMM") {
		t.Fatalf("error must not leak field value: %v", err)
	}
}

func TestHardwareConfigBinaryItemBeyondU8PrefixFailsLoudly(t *testing.T) {
	cfg := testValidHardwareConfig()
	cfg.SerialEnc = make([]byte, 256)
	_, err := cfg.ToBin()
	if err == nil {
		t.Fatalf("expected error for 256-byte binary item")
	}
	if !strings.Contains(err.Error(), "u8 length prefix") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHardwareConfigTypicalMacStructureLength250(t *testing.T) {
	// Mirrors the live MacBookPro18,3 session250 wire structure (total 250 bytes).
	cfg := &HardwareConfig{
		ProductName:     "MacBookPro18,3",                       // 14 + 2 = 16
		MACAddress:      []byte{0x6c, 0xb1, 0x33, 0xa2, 0x71, 0xc8}, // 6
		PlatformSerial:  "R7KTC4CR60",                           // 10 + 2 = 12 -> wait live has 10 chars + NUL -> 0x0b
		PlatformUUID:    "B3F0E711-7EAA-5600-877A-1ADA235D4C97", // 36 + 2 = 38
		RootDiskUUID:    "7CFDC83A-0F83-49A0-8BCF-EA3AC93D2290", // 36 + 2 = 38
		BoardID:         "Mac-08000000",                         // 12 + 2 = 14
		OSBuildNumber:   "25G83",                                // 5 + 2 = 7
		SerialEnc:       make([]byte, 17),                       // 1 + 17 = 18 (live uses 17? let's check live vector exact lengths)
		PlatformUUIDEnc: make([]byte, 17),
		RootDiskUUIDEnc: make([]byte, 17),
		ROM:             make([]byte, 6),
		ROMEnc:          make([]byte, 17),
		MLB:             "C02244600TX043DAU", // 17 + 1 = 18
		MLBEnc:          make([]byte, 17),
	}
	// Verify against the actual live session250 vector field-by-field parsing.
	live := mustHex(t, vecValLiveMintSession250)
	if len(live) != 250 {
		t.Fatalf("expected live session250 length 250, got %d", len(live))
	}
	// Parse live session250 according to closed grammar and verify ToBin round-trips it verbatim!
	pos := 0
	readStr := func() string {
		n := int(live[pos])
		pos++
		s := string(live[pos : pos+n-1])
		if live[pos+n-1] != 0 {
			t.Fatalf("missing trailing NUL in live string")
		}
		pos += n
		return s
	}
	readItem := func() []byte {
		n := int(live[pos])
		pos++
		b := append([]byte(nil), live[pos:pos+n]...)
		pos += n
		return b
	}
	parsed := &HardwareConfig{}
	parsed.ProductName = readStr()
	parsed.MACAddress = append([]byte(nil), live[pos:pos+6]...)
	pos += 6
	parsed.PlatformSerial = readStr()
	parsed.PlatformUUID = readStr()
	parsed.RootDiskUUID = readStr()
	parsed.BoardID = readStr()
	parsed.OSBuildNumber = readStr()
	if !bytes.Equal(toBinConstant[:], live[pos:pos+4]) {
		t.Fatalf("live session250 missing constant dword")
	}
	pos += 4
	parsed.SerialEnc = readItem()
	parsed.PlatformUUIDEnc = readItem()
	parsed.RootDiskUUIDEnc = readItem()
	parsed.ROM = readItem()
	parsed.ROMEnc = readItem()
	parsed.MLB = string(readItem())
	parsed.MLBEnc = readItem()
	if pos != len(live) {
		t.Fatalf("live session250 parse ended at %d, want %d", pos, len(live))
	}
	rebuilt, err := parsed.ToBin()
	if err != nil {
		t.Fatalf("ToBin on parsed live session250 failed: %v", err)
	}
	if !bytes.Equal(live, rebuilt) {
		t.Fatalf("ToBin round-trip of live session250 mismatch")
	}
	_ = cfg
}

func TestHardwareConfigValidateAllMissingFieldsAndNoSecretLeak(t *testing.T) {
	var nilCfg *HardwareConfig
	if err := nilCfg.Validate(); err == nil {
		t.Fatalf("expected error for nil HardwareConfig")
	}

	secrets := []string{
		"SECRET-SERIAL-999",
		"SECRET-MLB-888",
		"SECRET-PLAT-UUID",
		"SECRET-DISK-UUID",
		"SECRET-BOARD-ID",
	}
	makeSecretCfg := func() *HardwareConfig {
		c := testValidHardwareConfig()
		c.PlatformSerial = secrets[0]
		c.MLB = secrets[1]
		c.PlatformUUID = secrets[2]
		c.RootDiskUUID = secrets[3]
		c.BoardID = secrets[4]
		return c
	}

	cases := []struct {
		name   string
		mutate func(*HardwareConfig)
	}{
		{"missing ProductName", func(c *HardwareConfig) { c.ProductName = "" }},
		{"missing OSBuildNumber", func(c *HardwareConfig) { c.OSBuildNumber = "" }},
		{"missing PlatformSerial", func(c *HardwareConfig) { c.PlatformSerial = "" }},
		{"missing PlatformUUID", func(c *HardwareConfig) { c.PlatformUUID = "" }},
		{"missing RootDiskUUID", func(c *HardwareConfig) { c.RootDiskUUID = "" }},
		{"missing BoardID", func(c *HardwareConfig) { c.BoardID = "" }},
		{"missing MACAddress", func(c *HardwareConfig) { c.MACAddress = nil }},
		{"short MACAddress", func(c *HardwareConfig) { c.MACAddress = []byte{1, 2, 3, 4, 5} }},
		{"long MACAddress", func(c *HardwareConfig) { c.MACAddress = []byte{1, 2, 3, 4, 5, 6, 7} }},
		{"missing ROM", func(c *HardwareConfig) { c.ROM = nil }},
		{"missing MLB", func(c *HardwareConfig) { c.MLB = "" }},
		{"missing SerialEnc", func(c *HardwareConfig) { c.SerialEnc = nil }},
		{"missing PlatformUUIDEnc", func(c *HardwareConfig) { c.PlatformUUIDEnc = nil }},
		{"missing RootDiskUUIDEnc", func(c *HardwareConfig) { c.RootDiskUUIDEnc = nil }},
		{"missing ROMEnc", func(c *HardwareConfig) { c.ROMEnc = nil }},
		{"missing MLBEnc", func(c *HardwareConfig) { c.MLBEnc = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := makeSecretCfg()
			tc.mutate(c)
			err := c.Validate()
			if err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
			msg := err.Error()
			for _, s := range secrets {
				if strings.Contains(msg, s) {
					t.Fatalf("validation error leaked secret %q: %s", s, msg)
				}
			}
		})
	}
}
