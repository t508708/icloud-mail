package apple

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AccountFingerprintInput carries stable account/device context for building a
// deterministic, unique Safari/Mac environment profile inside Apple's FD payload.
type AccountFingerprintInput struct {
	Seed      string
	UserAgent string
	Locale    string
	Timezone  string
	Model     string
}

type accountDeviceModelContextKey struct{}

// WithAccountDeviceModel binds the virtual Mac model identifier (for example
// "Mac16,1" or "MacBookPro15,1") to ctx so FD payloads stay hardware-consistent
// with the account's native device persona.
func WithAccountDeviceModel(ctx context.Context, model string) context.Context {
	model = strings.TrimSpace(model)
	if model == "" {
		return ctx
	}
	return context.WithValue(ctx, accountDeviceModelContextKey{}, model)
}

// AccountDeviceModelFromContext returns the virtual Mac model identifier bound to ctx.
func AccountDeviceModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(accountDeviceModelContextKey{}).(string)
	return strings.TrimSpace(model)
}

type macDisplayProfile struct {
	screen string
	avail  string
	depth  string
	dpr    string
}

var appleSiliconDisplayProfiles = [...]macDisplayProfile{
	{screen: "1470x956", avail: "1470x918", depth: "30", dpr: "2"},
	{screen: "1512x982", avail: "1512x944", depth: "30", dpr: "2"},
	{screen: "1680x1050", avail: "1680x1012", depth: "30", dpr: "2"},
	{screen: "1728x1117", avail: "1728x1079", depth: "30", dpr: "2"},
	{screen: "2048x1152", avail: "2048x1114", depth: "30", dpr: "2"},
	{screen: "2240x1260", avail: "2240x1222", depth: "30", dpr: "2"},
	{screen: "2560x1440", avail: "2560x1402", depth: "30", dpr: "2"},
}

var intelMacDisplayProfiles = [...]macDisplayProfile{
	{screen: "1440x900", avail: "1440x862", depth: "24", dpr: "2"},
	{screen: "1680x1050", avail: "1680x1012", depth: "24", dpr: "2"},
	{screen: "1792x1120", avail: "1792x1082", depth: "30", dpr: "2"},
	{screen: "1920x1080", avail: "1920x1042", depth: "24", dpr: "2"},
	{screen: "2048x1280", avail: "2048x1242", depth: "30", dpr: "2"},
	{screen: "2560x1440", avail: "2560x1402", depth: "30", dpr: "2"},
}

var appleSiliconCoreCounts = [...]string{"8", "10", "12", "14"}

var intelMacCoreCounts = [...]string{"4", "6", "8", "12"}

var appleSiliconWebGLRenderers = []string{
	"Apple Inc./Apple GPU",
	"Apple Inc./Apple M2",
	"Apple Inc./Apple M3",
	"Apple Inc./Apple M4",
}

var appleSiliconM2WebGLRenderers = []string{
	"Apple Inc./Apple GPU",
	"Apple Inc./Apple M2",
}

var appleSiliconM3WebGLRenderers = []string{
	"Apple Inc./Apple GPU",
	"Apple Inc./Apple M3",
}

var appleSiliconM4WebGLRenderers = []string{
	"Apple Inc./Apple GPU",
	"Apple Inc./Apple M4",
}

var intelMacWebGLRenderers = []string{
	"Intel Inc./Intel(R) Iris(TM) Plus Graphics",
	"Intel Inc./Intel(R) UHD Graphics 630",
	"ATI Technologies Inc./AMD Radeon Pro 5300M OpenGL Engine",
}

// isAppleSiliconMacModel reports whether model identifies an Apple Silicon Mac.
// Empty or unknown models default to the Intel T2 Mac family for backwards
// compatibility with legacy callers.
func isAppleSiliconMacModel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return false
	}
	for _, prefix := range []string{
		"mac13,", "mac14,", "mac15,", "mac16,", "mac17,",
		"macbookair10,", "macbookpro17,", "macbookpro18,",
		"macmini9,", "imac21,",
	} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

func macHardwareProfilePools(model string) (displays []macDisplayProfile, cores []string, renderers []string) {
	if !isAppleSiliconMacModel(model) {
		return intelMacDisplayProfiles[:], intelMacCoreCounts[:], intelMacWebGLRenderers
	}
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "mac14,"):
		renderers = appleSiliconM2WebGLRenderers
	case strings.HasPrefix(m, "mac15,"):
		renderers = appleSiliconM3WebGLRenderers
	case strings.HasPrefix(m, "mac16,"):
		renderers = appleSiliconM4WebGLRenderers
	default:
		renderers = appleSiliconWebGLRenderers
	}
	return appleSiliconDisplayProfiles[:], appleSiliconCoreCounts[:], renderers
}

func deterministicFDHash(seed, label string) string {
	sum := sha256.Sum256([]byte("apple-fd-v1:" + label + ":" + seed))
	return hex.EncodeToString(sum[:8])
}

func normalizeFDLocale(raw string) (string, string) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), "_", "-")
	parts := strings.Split(raw, "-")
	if len(parts) == 0 || len(parts[0]) < 2 {
		parts = []string{"en", "US"}
	}
	parts[0] = strings.ToLower(parts[0])
	for i := 1; i < len(parts); i++ {
		switch len(parts[i]) {
		case 2:
			parts[i] = strings.ToUpper(parts[i])
		case 4:
			parts[i] = strings.ToUpper(parts[i][:1]) + strings.ToLower(parts[i][1:])
		default:
			parts[i] = strings.ToLower(parts[i])
		}
	}
	locale := strings.Join(parts, "-")
	languages := locale
	if parts[0] != locale {
		languages += "," + parts[0]
	}
	return locale, languages
}

func fdUses12HourClock(locale string) bool {
	lower := strings.ToLower(locale)
	return strings.HasPrefix(lower, "en-us") || strings.HasPrefix(lower, "en-ca") ||
		strings.HasPrefix(lower, "en-au") || strings.HasPrefix(lower, "en-nz") ||
		strings.HasPrefix(lower, "en-ph") || strings.HasPrefix(lower, "en-in")
}

func fdLocalTime(now time.Time, locale string) string {
	if !fdUses12HourClock(locale) {
		return fmt.Sprintf("%d/%d/%d, %02d:%02d:%02d", now.Month(), now.Day(), now.Year(), now.Hour(), now.Minute(), now.Second())
	}
	hour := now.Hour() % 12
	if hour == 0 {
		hour = 12
	}
	period := "AM"
	if now.Hour() >= 12 {
		period = "PM"
	}
	return fmt.Sprintf("%d/%d/%d, %d:%02d:%02d %s", now.Month(), now.Day(), now.Year(), hour, now.Minute(), now.Second(), period)
}

// Apple's FD wire format: escaped fields, dictionary tokens, fixed prefix
// codes and a CRC-16 suffix. The table is protocol data from the reference.
func accountFingerprint(now time.Time) string {
	return accountFingerprintFor(now, AccountFingerprintInput{})
}

func accountFingerprintFor(now time.Time, input AccountFingerprintInput) string {
	ua := strings.TrimSpace(input.UserAgent)
	if ua == "" {
		ua = userAgent
	}
	locale, languages := normalizeFDLocale(input.Locale)
	tzName := strings.TrimSpace(input.Timezone)
	if tzName == "" {
		tzName = now.Location().String()
	} else {
		if loc, err := time.LoadLocation(tzName); err == nil {
			now = now.In(loc)
		} else {
			tzName = now.Location().String()
		}
	}
	if tzName == "" || tzName == "Local" {
		tzName = "UTC"
	}
	model := strings.TrimSpace(input.Model)
	accountSeed := strings.TrimSpace(input.Seed)
	if accountSeed == "" {
		accountSeed = ua
	}
	personaSeed := accountSeed + "|" + ua + "|" + locale + "|" + tzName
	hardwareSeed := accountSeed + "|" + model
	digest := sha256.Sum256([]byte("apple-fd-hardware-v2:" + hardwareSeed))
	displays, corePool, rendererPool := macHardwareProfilePools(model)
	display := displays[int(digest[0])%len(displays)]
	cores := corePool[int(digest[1])%len(corePool)]
	renderer := rendererPool[int(digest[2])%len(rendererPool)]

	_, offsetSec := now.Zone()
	jsTZOffset := strconv.Itoa(-offsetSec / 60)

	fields := make([]string, 91)
	fields[0] = "TF1"
	fields[1] = "020"
	fields[2] = "WebKit built-in PDF"
	fields[3] = ua
	fields[4] = "MacIntel"
	fields[5] = "20030107"
	fields[6] = "Apple Computer, Inc."
	fields[7] = display.screen
	fields[8] = display.avail
	fields[9] = display.depth
	fields[10] = display.dpr
	fields[11] = jsTZOffset
	fields[12] = tzName
	fields[13] = locale
	fields[14] = languages
	fields[15] = "true"
	fields[16] = "1,1,1"
	fields[17] = cores
	fields[18] = "0"
	fields[19] = "cnv_" + deterministicFDHash(hardwareSeed, "canvas")
	fields[20] = renderer
	fields[21] = "wgl_" + deterministicFDHash(hardwareSeed, "webgl")
	fields[22] = "fnt_" + deterministicFDHash(personaSeed, "fonts")

	stamp := strconv.FormatInt(now.UnixMilli(), 10)
	fields[43] = stamp
	fields[52] = stamp
	fields[54] = fdLocalTime(now, locale)
	fields[89] = "5.6.1-0"
	fields[90] = ""

	for i, v := range fields {
		fields[i] = strings.NewReplacer("+", "%20", "%2F", "/", "%40", "@", "%2A", "*", "~", "%7E").Replace(url.QueryEscape(v))
	}
	raw := strings.Join(fields, ";") + ";"
	encoded := raw
	for i, token := range strings.Split("%20 ;;; %3B %2C und fin ed; %28 %29 %3A /53 ike Web 0; .0 e; on il ck 01 in Mo fa 00 32 la .1 ri it %u le", " ") {
		encoded = strings.ReplaceAll(encoded, token, string(rune(i+1)))
	}
	const alphabet = ".0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz"
	var out strings.Builder
	var buffer uint64
	var count uint
	push := func(width uint, value uint64) {
		buffer = buffer<<width | value
		count += width
		for count >= 6 {
			count -= 6
			out.WriteByte(alphabet[(buffer>>count)&63])
		}
		buffer &= (1 << count) - 1
	}
	push(6, uint64((len(encoded)&7)<<3))
	push(6, uint64((len(encoded)&56)|1))
	for _, value := range []byte(encoded) {
		code, ok := accountFDCodes[value]
		if !ok {
			return raw
		}
		push(code[0], uint64(code[1]))
	}
	push(accountFDCodes[0][0], uint64(accountFDCodes[0][1]))
	if count > 0 {
		push(6-count, 0)
	}
	crc := uint16(0xffff)
	for _, b := range []byte(raw) {
		crc = crc>>8 | crc<<8
		crc ^= uint16(b)
		crc ^= (crc & 255) >> 4
		crc ^= crc << 12
		crc ^= (crc & 255) << 5
	}
	out.WriteByte(alphabet[(crc>>12)&63])
	out.WriteByte(alphabet[(crc>>6)&63])
	out.WriteByte(alphabet[crc&63])
	return out.String()
}

var accountFDCodes = map[byte][2]uint{
	1: {4, 15}, 110: {8, 239}, 74: {8, 238}, 57: {7, 118}, 56: {7, 117}, 71: {8, 233}, 25: {8, 232}, 101: {5, 28}, 104: {7, 111}, 4: {7, 110}, 105: {6, 54}, 5: {7, 107}, 109: {7, 106}, 103: {9, 423}, 82: {9, 422}, 26: {8, 210}, 6: {7, 104}, 46: {6, 51}, 97: {6, 50}, 111: {6, 49}, 7: {7, 97}, 45: {7, 96}, 59: {5, 23}, 15: {7, 91}, 11: {8, 181}, 72: {8, 180}, 27: {8, 179}, 28: {8, 178}, 16: {7, 88}, 88: {10, 703}, 113: {11, 1405}, 89: {12, 2809}, 107: {13, 5617}, 90: {14, 11233}, 42: {15, 22465}, 64: {16, 44929}, 0: {16, 44928}, 81: {9, 350}, 29: {8, 174}, 118: {8, 173}, 30: {8, 172}, 98: {8, 171}, 12: {8, 170}, 99: {7, 84}, 117: {6, 41}, 112: {6, 40}, 102: {9, 319}, 68: {9, 318}, 31: {8, 158}, 100: {7, 78}, 84: {6, 38}, 55: {6, 37}, 17: {7, 73}, 8: {7, 72}, 9: {7, 71}, 77: {7, 70}, 18: {7, 69}, 65: {7, 68}, 48: {6, 33}, 116: {6, 32}, 10: {7, 63}, 121: {8, 125}, 78: {8, 124}, 80: {7, 61}, 69: {7, 60}, 119: {7, 59}, 13: {8, 117}, 79: {8, 116}, 19: {7, 57}, 67: {7, 56}, 114: {6, 27}, 83: {6, 26}, 115: {6, 25}, 14: {6, 24}, 122: {8, 95}, 95: {8, 94}, 76: {7, 46}, 24: {7, 45}, 37: {7, 44}, 50: {5, 10}, 51: {5, 9}, 108: {6, 17}, 22: {7, 33}, 120: {8, 65}, 66: {8, 64}, 21: {7, 31}, 106: {7, 30}, 47: {6, 14}, 53: {5, 6}, 49: {5, 5}, 86: {8, 39}, 85: {8, 38}, 23: {7, 18}, 75: {7, 17}, 20: {7, 16}, 2: {5, 3}, 73: {8, 23}, 43: {9, 45}, 87: {9, 44}, 70: {7, 10}, 3: {6, 4}, 52: {5, 1}, 54: {5, 0},
}
