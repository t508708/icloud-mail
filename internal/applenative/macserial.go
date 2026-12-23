package applenative

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

const (
	openCoreBase34    = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	openCoreWeekChars = "123456789CDFGHJKLMNPQRSTVW"
	openCoreMLBAlpha  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	openCoreMLBRev    = "ABCDEFGHJKLMNPQRSTUVWXYZ123456789"
)

type intelMacFactorySpec struct {
	model      string
	factory    string
	mlbPrefix  string
	halfYears  string
	modelCodes []string
	eeeCodes   []string
}

var intelMacFactorySpecs = []intelMacFactorySpec{
	{
		model:      "MacBookPro15,1",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "XY",
		modelCodes: []string{"LVDC", "LVDL", "MR9Q", "JHCC"},
		eeeCodes:   []string{"J1GH", "J1GJ", "KGYG", "L40G"},
	},
	{
		model:      "MacBookPro16,1",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "ZC",
		modelCodes: []string{"MD6M", "MD6N", "MD6P", "MD6R"},
		eeeCodes:   []string{"N72F", "N72G", "MD6H", "MD6J"},
	},
	{
		model:      "MacBookAir8,1",
		factory:    "FVF",
		mlbPrefix:  "FV9",
		halfYears:  "XY",
		modelCodes: []string{"JK77", "JK78", "JK79", "JK7G"},
		eeeCodes:   []string{"KN2R", "KN2P", "KN2Q", "KN2T"},
	},
	{
		model:      "Macmini8,1",
		factory:    "C07",
		mlbPrefix:  "C07",
		halfYears:  "XY",
		modelCodes: []string{"JYVX", "JYVY", "JYVZ", "JYW0"},
		eeeCodes:   []string{"K41F", "K41G", "K41H", "K41J"},
	},
	{
		model:      "MacBookPro15,2",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "XY",
		modelCodes: []string{"LVDQ", "LVDR", "LVDT", "LVF0"},
		eeeCodes:   []string{"LVCG", "LVCH", "J1GQ", "J1GR"},
	},
	{
		model:      "MacBookPro15,4",
		factory:    "FVF",
		mlbPrefix:  "FV9",
		halfYears:  "YZ",
		modelCodes: []string{"L40Y", "L410", "L411", "L412"},
		eeeCodes:   []string{"N3H7", "N3H8", "N3H9", "N3HC"},
	},
	{
		model:      "MacBookPro16,2",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "CD",
		modelCodes: []string{"ML7H", "ML7J", "ML7K", "ML7L"},
		eeeCodes:   []string{"P43K", "P43L", "P43M", "P43N"},
	},
	{
		model:      "MacBookPro16,3",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "CD",
		modelCodes: []string{"P3XY", "P3Y0", "P3Y1", "P3Y2"},
		eeeCodes:   []string{"P29F", "P29G", "P29H", "P29J"},
	},
	{
		model:      "MacBookAir8,2",
		factory:    "FVF",
		mlbPrefix:  "FV9",
		halfYears:  "YZ",
		modelCodes: []string{"LYWG", "LYWH", "LYWJ", "LYWK"},
		eeeCodes:   []string{"MD7F", "MD7G", "MD7H", "MD7J"},
	},
	{
		model:      "MacBookAir9,1",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "CD",
		modelCodes: []string{"MNHP", "MNHQ", "MNHR", "MNHT"},
		eeeCodes:   []string{"P3Q6", "P3Q7", "P3Q8", "P3Q9"},
	},
	{
		model:      "iMac19,1",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "YZ",
		modelCodes: []string{"JV3Q", "JV3R", "JV3T", "JV3V"},
		eeeCodes:   []string{"L9X6", "L9X7", "L9X8", "L9X9"},
	},
	{
		model:      "iMac20,1",
		factory:    "C02",
		mlbPrefix:  "C02",
		halfYears:  "CD",
		modelCodes: []string{"PN5T", "PN5V", "PN5W", "PN5X"},
		eeeCodes:   []string{"Q11F", "Q11G", "Q11H", "Q11J"},
	},
}

func lookupIntelMacFactorySpec(modelIdentifier, serial string) (intelMacFactorySpec, bool) {
	cleanModel := strings.TrimSpace(modelIdentifier)
	for _, spec := range intelMacFactorySpecs {
		if strings.EqualFold(spec.model, cleanModel) {
			return spec, true
		}
	}
	cleanSerial := strings.ToUpper(strings.TrimSpace(serial))
	if len(cleanSerial) >= 3 {
		switch cleanSerial[:3] {
		case "FVF", "FV9":
			return intelMacFactorySpecs[2], false
		case "C07":
			return intelMacFactorySpecs[3], false
		}
	}
	return intelMacFactorySpecs[0], false
}

// DeriveValidIntelMacSerial generates an OpenCore macserial-compliant 12-char
// Intel Mac serial number (PPPYWSSSCCCC) matching the factory model/EEE table.
func DeriveValidIntelMacSerial(modelIdentifier string, seed [32]byte) string {
	spec, _ := lookupIntelMacFactorySpec(modelIdentifier, "")
	var out [12]byte
	copy(out[0:3], spec.factory)
	out[3] = spec.halfYears[int(seed[0])%len(spec.halfYears)]
	out[4] = openCoreWeekChars[int(seed[1])%len(openCoreWeekChars)]
	out[5] = openCoreBase34[int(seed[2])%len(openCoreBase34)]
	out[6] = openCoreBase34[int(seed[3])%len(openCoreBase34)]
	out[7] = openCoreBase34[int(seed[4])%len(openCoreBase34)]
	if out[5] == '0' && out[6] == '0' && out[7] == '0' {
		out[7] = '1'
	}
	modelCode := spec.modelCodes[int(seed[5])%len(spec.modelCodes)]
	copy(out[8:12], modelCode)
	return string(out[:])
}

// IsValidIntelMacSerial reports whether modelIdentifier is an Intel Mac model
// paired with a 12-char factory-valid macserial serial number.
func IsValidIntelMacSerial(modelIdentifier, serial string) bool {
	if !IsIntelMacModel(modelIdentifier) {
		return false
	}
	spec, ok := lookupIntelMacFactorySpec(modelIdentifier, serial)
	if !ok {
		return false
	}
	clean := strings.ToUpper(strings.TrimSpace(serial))
	if len(clean) != 12 || clean[:3] != spec.factory {
		return false
	}
	if !strings.ContainsRune(spec.halfYears, rune(clean[3])) {
		return false
	}
	if !strings.ContainsRune(openCoreWeekChars, rune(clean[4])) {
		return false
	}
	if clean[5:8] == "000" {
		return false
	}
	for i := 5; i < 8; i++ {
		if strings.IndexByte(openCoreBase34, clean[i]) < 0 {
			return false
		}
	}
	return slices.Contains(spec.modelCodes, clean[8:12])
}

// DeriveOpenCoreMLB deterministically derives a 17-char Intel Mac Board Serial
// Number (MLB) whose plant prefix, manufacture year/week, model EEE code, and
// base-34 weighted mod-34 check digit match the 12-char serial number.
func DeriveOpenCoreMLB(modelIdentifier, serial string) string {
	cleanModel := strings.ToUpper(strings.TrimSpace(modelIdentifier))
	cleanSerial := strings.ToUpper(strings.TrimSpace(serial))
	spec, _ := lookupIntelMacFactorySpec(modelIdentifier, cleanSerial)
	sum := sha256.Sum256([]byte("opencore-mlb-v1:" + cleanModel + ":" + cleanSerial))

	yearDigit := byte('9')
	halfOffset := 0
	if len(cleanSerial) >= 4 {
		switch cleanSerial[3] {
		case 'W':
			yearDigit, halfOffset = '8', 0
		case 'X':
			yearDigit, halfOffset = '8', 26
		case 'Y':
			yearDigit, halfOffset = '9', 0
		case 'Z':
			yearDigit, halfOffset = '9', 26
		case 'C':
			yearDigit, halfOffset = '0', 0
		case 'D':
			yearDigit, halfOffset = '0', 26
		case 'F':
			yearDigit, halfOffset = '1', 0
		case 'G':
			yearDigit, halfOffset = '1', 26
		}
	}
	weekNum := int(sum[6]%52) + 1
	if len(cleanSerial) >= 5 {
		if wIdx := strings.IndexByte(openCoreWeekChars, cleanSerial[4]); wIdx >= 0 {
			weekNum = halfOffset + wIdx + 1
		}
	}
	weekStr := fmt.Sprintf("%02d", weekNum)
	eee := spec.eeeCodes[int(sum[4])%len(spec.eeeCodes)]

	var mlb [17]byte
	copy(mlb[0:3], spec.mlbPrefix)
	mlb[3] = yearDigit
	copy(mlb[4:6], weekStr)
	mlb[6] = byte('1' + (sum[0] % 7))
	mlb[7] = '0'
	mlb[8] = byte('0' + (sum[1] % 10))
	mlb[9] = openCoreMLBAlpha[int(sum[2])%len(openCoreMLBAlpha)]
	mlb[10] = openCoreMLBAlpha[int(sum[3])%len(openCoreMLBAlpha)]
	copy(mlb[11:15], eee)
	mlb[15] = openCoreMLBRev[int(sum[5])%len(openCoreMLBRev)]

	total := 0
	for i := 0; i < 16; i++ {
		idx := strings.IndexByte(openCoreBase34, mlb[i])
		if idx < 0 {
			idx = 0
		}
		weight := 1
		if i%2 == 1 {
			weight = 3
		}
		total += idx * weight
	}
	checkIdx := (34 - (total % 34)) % 34
	mlb[16] = openCoreBase34[checkIdx]
	return string(mlb[:])
}

// DeriveDeterministicROM deterministically derives a 6-byte ROM distinct from mac.
func DeriveDeterministicROM(deviceID, serial string, mac []byte) []byte {
	cleanDev := strings.ToUpper(strings.TrimSpace(deviceID))
	cleanSerial := strings.ToUpper(strings.TrimSpace(serial))
	macHex := strings.ToLower(hex.EncodeToString(mac))
	sum := sha256.Sum256([]byte("intel-rom-v1:" + cleanDev + ":" + cleanSerial + ":" + macHex))
	rom := append([]byte(nil), sum[:6]...)
	if len(mac) == 6 && bytes.Equal(rom, mac) {
		rom[5] ^= 0xff
	}
	return rom
}

// DeriveDeviceHardwareUUIDs matches bridge.py and nac-signer UUIDv5 derivation for v2 identities.
func DeriveDeviceHardwareUUIDs(deviceID string, identityVersion int) (platformUUID, rootUUID string) {
	clean := strings.TrimSpace(deviceID)
	if identityVersion < 2 {
		return clean, clean
	}
	hexOnly := strings.ReplaceAll(clean, "-", "")
	if len(hexOnly) != 32 {
		return clean, clean
	}
	ns, err := hex.DecodeString(hexOnly)
	if err != nil || len(ns) != 16 {
		return clean, clean
	}
	makeV5 := func(name string) string {
		h := sha1.New()
		_, _ = h.Write(ns)
		_, _ = h.Write([]byte(name))
		sum := h.Sum(nil)
		var out [16]byte
		copy(out[:], sum[:16])
		out[6] = (out[6] & 0x0f) | 0x50
		out[8] = (out[8] & 0x3f) | 0x80
		return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", out[0:4], out[4:6], out[6:8], out[8:10], out[10:16]))
	}
	return makeV5("icloud-mail-platform-v2"), makeV5("icloud-mail-root-v2")
}
