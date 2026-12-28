package applenative

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
)

type countryLocaleDefault struct {
	language  string
	locale    string
	timezone  string
	partition string
}

var countryLocaleDefaultsTable = map[string]countryLocaleDefault{
	"CN": {"zh-CN", "zh_CN", "Asia/Shanghai", "1"},
	"US": {"en-US", "en_US", "America/New_York", "0"},
	"BR": {"pt-BR", "pt_BR", "America/Sao_Paulo", "0"},
	"JP": {"ja-JP", "ja_JP", "Asia/Tokyo", "0"},
	"KR": {"ko-KR", "ko_KR", "Asia/Seoul", "0"},
	"HK": {"zh-HK", "zh_HK", "Asia/Hong_Kong", "0"},
	"TW": {"zh-TW", "zh_TW", "Asia/Taipei", "0"},
	"MO": {"zh-MO", "zh_MO", "Asia/Macau", "0"},
	"GB": {"en-GB", "en_GB", "Europe/London", "0"},
	"DE": {"de-DE", "de_DE", "Europe/Berlin", "0"},
	"FR": {"fr-FR", "fr_FR", "Europe/Paris", "0"},
	"ES": {"es-ES", "es_ES", "Europe/Madrid", "0"},
	"IT": {"it-IT", "it_IT", "Europe/Rome", "0"},
	"NL": {"nl-NL", "nl_NL", "Europe/Amsterdam", "0"},
	"PT": {"pt-PT", "pt_PT", "Europe/Lisbon", "0"},
	"SG": {"en-SG", "en_SG", "Asia/Singapore", "0"},
	"CA": {"en-CA", "en_CA", "America/Toronto", "0"},
	"AU": {"en-AU", "en_AU", "Australia/Sydney", "0"},
	"NZ": {"en-NZ", "en_NZ", "Pacific/Auckland", "0"},
	"MX": {"es-MX", "es_MX", "America/Mexico_City", "0"},
	"IN": {"en-IN", "en_IN", "Asia/Kolkata", "0"},
	"TR": {"tr-TR", "tr_TR", "Europe/Istanbul", "0"},
	"AE": {"ar-AE", "en_AE", "Asia/Dubai", "0"},
	"SA": {"ar-SA", "en_SA", "Asia/Riyadh", "0"},
	"RU": {"ru-RU", "ru_RU", "Europe/Moscow", "0"},
	"TH": {"th-TH", "th_TH", "Asia/Bangkok", "0"},
	"MY": {"en-MY", "en_MY", "Asia/Kuala_Lumpur", "0"},
	"ID": {"id-ID", "id_ID", "Asia/Jakarta", "0"},
	"PH": {"en-PH", "en_PH", "Asia/Manila", "0"},
	"VN": {"vi-VN", "vi_VN", "Asia/Ho_Chi_Minh", "0"},
	"CH": {"de-CH", "de_CH", "Europe/Zurich", "0"},
	"SE": {"sv-SE", "sv_SE", "Europe/Stockholm", "0"},
	"NO": {"nb-NO", "nb_NO", "Europe/Oslo", "0"},
	"DK": {"da-DK", "da_DK", "Europe/Copenhagen", "0"},
	"FI": {"fi-FI", "fi_FI", "Europe/Helsinki", "0"},
	"AT": {"de-AT", "de_AT", "Europe/Vienna", "0"},
	"BE": {"nl-BE", "nl_BE", "Europe/Brussels", "0"},
	"IE": {"en-IE", "en_IE", "Europe/Dublin", "0"},
	"LU": {"fr-LU", "fr_LU", "Europe/Luxembourg", "0"},
	"GR": {"el-GR", "el_GR", "Europe/Athens", "0"},
	"PL": {"pl-PL", "pl_PL", "Europe/Warsaw", "0"},
	"CZ": {"cs-CZ", "cs_CZ", "Europe/Prague", "0"},
	"HU": {"hu-HU", "hu_HU", "Europe/Budapest", "0"},
	"RO": {"ro-RO", "ro_RO", "Europe/Bucharest", "0"},
	"BG": {"bg-BG", "bg_BG", "Europe/Sofia", "0"},
	"HR": {"hr-HR", "hr_HR", "Europe/Zagreb", "0"},
	"SI": {"sl-SI", "sl_SI", "Europe/Ljubljana", "0"},
	"SK": {"sk-SK", "sk_SK", "Europe/Bratislava", "0"},
	"LT": {"lt-LT", "lt_LT", "Europe/Vilnius", "0"},
	"LV": {"lv-LV", "lv_LV", "Europe/Riga", "0"},
	"EE": {"et-EE", "et_EE", "Europe/Tallinn", "0"},
	"CY": {"el-CY", "el_CY", "Asia/Nicosia", "0"},
	"MT": {"en-MT", "en_MT", "Europe/Malta", "0"},
	"IS": {"is-IS", "is_IS", "Atlantic/Reykjavik", "0"},
	"UA": {"uk-UA", "uk_UA", "Europe/Kyiv", "0"},
	"KZ": {"kk-KZ", "kk_KZ", "Asia/Almaty", "0"},
	"IL": {"he-IL", "he_IL", "Asia/Jerusalem", "0"},
	"EG": {"ar-EG", "en_EG", "Africa/Cairo", "0"},
	"QA": {"ar-QA", "en_QA", "Asia/Qatar", "0"},
	"KW": {"ar-KW", "en_KW", "Asia/Kuwait", "0"},
	"BH": {"ar-BH", "en_BH", "Asia/Bahrain", "0"},
	"OM": {"ar-OM", "en_OM", "Asia/Muscat", "0"},
	"JO": {"ar-JO", "en_JO", "Asia/Amman", "0"},
	"PK": {"en-PK", "en_PK", "Asia/Karachi", "0"},
	"LK": {"en-LK", "en_LK", "Asia/Colombo", "0"},
	"ZA": {"en-ZA", "en_ZA", "Africa/Johannesburg", "0"},
	"NG": {"en-NG", "en_NG", "Africa/Lagos", "0"},
	"KE": {"en-KE", "en_KE", "Africa/Nairobi", "0"},
	"GH": {"en-GH", "en_GH", "Africa/Accra", "0"},
	"TZ": {"en-TZ", "en_TZ", "Africa/Dar_es_Salaam", "0"},
	"AR": {"es-AR", "es_AR", "America/Argentina/Buenos_Aires", "0"},
	"CL": {"es-CL", "es_CL", "America/Santiago", "0"},
	"CO": {"es-CO", "es_CO", "America/Bogota", "0"},
	"PE": {"es-PE", "es_PE", "America/Lima", "0"},
	"CR": {"es-CR", "es_CR", "America/Costa_Rica", "0"},
	"PA": {"es-PA", "es_PA", "America/Panama", "0"},
	"EC": {"es-EC", "es_EC", "America/Guayaquil", "0"},
	"DO": {"es-DO", "es_DO", "America/Santo_Domingo", "0"},
	"UY": {"es-UY", "es_UY", "America/Montevideo", "0"},
}

// standardTimezoneOffsets provides fixed standard-time UTC offsets in seconds
// for environments (such as minimal Alpine containers) without OS tzdata.
var standardTimezoneOffsets = map[string]int{
	"UTC":                            0,
	"GMT":                            0,
	"Etc/UTC":                        0,
	"Etc/GMT":                        0,
	"Asia/Shanghai":                  28800,
	"Asia/Hong_Kong":                 28800,
	"Asia/Taipei":                    28800,
	"Asia/Macau":                     28800,
	"Asia/Singapore":                 28800,
	"Asia/Kuala_Lumpur":              28800,
	"Asia/Manila":                    28800,
	"Asia/Tokyo":                     32400,
	"Asia/Seoul":                     32400,
	"Asia/Bangkok":                   25200,
	"Asia/Jakarta":                   25200,
	"Asia/Ho_Chi_Minh":               25200,
	"Asia/Kolkata":                   19800,
	"Asia/Colombo":                   19800,
	"Asia/Karachi":                   18000,
	"Asia/Almaty":                    18000,
	"Asia/Dubai":                     14400,
	"Asia/Muscat":                    14400,
	"Asia/Riyadh":                    10800,
	"Asia/Qatar":                     10800,
	"Asia/Kuwait":                    10800,
	"Asia/Bahrain":                   10800,
	"Asia/Amman":                     10800,
	"Asia/Jerusalem":                 7200,
	"Asia/Nicosia":                   7200,
	"Europe/London":                  0,
	"Europe/Dublin":                  0,
	"Europe/Lisbon":                  0,
	"Atlantic/Reykjavik":             0,
	"Europe/Berlin":                  3600,
	"Europe/Paris":                   3600,
	"Europe/Madrid":                  3600,
	"Europe/Rome":                    3600,
	"Europe/Amsterdam":               3600,
	"Europe/Zurich":                  3600,
	"Europe/Stockholm":               3600,
	"Europe/Oslo":                    3600,
	"Europe/Copenhagen":              3600,
	"Europe/Vienna":                  3600,
	"Europe/Brussels":                3600,
	"Europe/Luxembourg":              3600,
	"Europe/Warsaw":                  3600,
	"Europe/Prague":                  3600,
	"Europe/Budapest":                3600,
	"Europe/Zagreb":                  3600,
	"Europe/Ljubljana":               3600,
	"Europe/Bratislava":              3600,
	"Europe/Malta":                   3600,
	"Europe/Helsinki":                7200,
	"Europe/Athens":                  7200,
	"Europe/Bucharest":               7200,
	"Europe/Sofia":                   7200,
	"Europe/Vilnius":                 7200,
	"Europe/Riga":                    7200,
	"Europe/Tallinn":                 7200,
	"Europe/Kyiv":                    7200,
	"Europe/Kiev":                    7200,
	"Europe/Istanbul":                10800,
	"Europe/Moscow":                  10800,
	"Africa/Accra":                   0,
	"Africa/Lagos":                   3600,
	"Africa/Cairo":                   7200,
	"Africa/Johannesburg":            7200,
	"Africa/Nairobi":                 10800,
	"Africa/Dar_es_Salaam":           10800,
	"Australia/Sydney":               36000,
	"Pacific/Auckland":               43200,
	"America/Sao_Paulo":              -10800,
	"America/Argentina/Buenos_Aires": -10800,
	"America/Montevideo":             -10800,
	"America/Santiago":               -14400,
	"America/Santo_Domingo":          -14400,
	"America/Toronto":                -18000,
	"America/New_York":               -18000,
	"America/Bogota":                 -18000,
	"America/Lima":                   -18000,
	"America/Panama":                 -18000,
	"America/Guayaquil":              -18000,
	"America/Chicago":                -21600,
	"America/Mexico_City":            -21600,
	"America/Costa_Rica":             -21600,
	"America/Denver":                 -25200,
	"America/Phoenix":                -25200,
	"America/Los_Angeles":            -28800,
	"America/Vancouver":              -28800,
}

var usTimezonePool = [...]string{
	"America/Los_Angeles",
	"America/New_York",
	"America/Chicago",
	"America/Denver",
	"America/Phoenix",
}

// DeterministicUSTimezone maps a device seed (DeviceID/SerialNumber) to a
// stable real US IANA timezone instead of collapsing to UTC.
func DeterministicUSTimezone(seed string) string {
	clean := strings.ToUpper(strings.TrimSpace(seed))
	if clean == "" {
		return usTimezonePool[0]
	}
	sum := sha256.Sum256([]byte("us-timezone-v1:" + clean))
	return usTimezonePool[int(sum[0])%len(usTimezonePool)]
}

func isISO2Country(code string) bool {
	return len(code) == 2 && code[0] >= 'A' && code[0] <= 'Z' && code[1] >= 'A' && code[1] <= 'Z'
}

// CountryLocaleDefaults returns the canonical country, BCP-47 language, Apple
// locale, IANA timezone, and iCloud partition defaults for an ISO-3166-1
// alpha-2 country code. Unknown countries fall back to en-US / en_US / UTC / 0.
func CountryLocaleDefaults(country string) (normCountry, language, locale, timezone, partition string) {
	code := strings.ToUpper(strings.TrimSpace(country))
	if entry, ok := countryLocaleDefaultsTable[code]; ok {
		return code, entry.language, entry.locale, entry.timezone, entry.partition
	}
	if isISO2Country(code) {
		return code, "en-US", "en_US", "UTC", "0"
	}
	return "US", "en-US", "en_US", "UTC", "0"
}

func normalizeLanguageTag(tag string) string {
	tag = strings.ReplaceAll(strings.TrimSpace(tag), "_", "-")
	if tag == "" {
		return ""
	}
	parts := strings.Split(tag, "-")
	for i, part := range parts {
		if part == "" {
			continue
		}
		switch {
		case i == 0:
			parts[i] = strings.ToLower(part)
		case len(part) == 4:
			parts[i] = strings.ToUpper(part[:1]) + strings.ToLower(part[1:])
		case len(part) == 2 && isASCIIAlpha(part):
			parts[i] = strings.ToUpper(part)
		default:
			parts[i] = part
		}
	}
	return strings.Join(parts, "-")
}

func isASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func acceptLanguageHeader(explicitLang, fallbackLang string) string {
	lang := strings.TrimSpace(explicitLang)
	if lang != "" && (strings.Contains(lang, ",") || strings.Contains(lang, ";")) {
		items := strings.Split(lang, ",")
		out := make([]string, 0, len(items))
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			tag, rest, hasParams := strings.Cut(item, ";")
			norm := normalizeLanguageTag(tag)
			if norm == "" {
				continue
			}
			if hasParams {
				out = append(out, norm+";"+strings.TrimSpace(rest))
			} else {
				out = append(out, norm)
			}
		}
		if len(out) > 0 {
			return strings.Join(out, ",")
		}
	}
	primary := primaryLanguage(lang)
	if primary == "" {
		primary = primaryLanguage(fallbackLang)
	}
	if primary == "" {
		primary = "en-US"
	}
	primary = normalizeLanguageTag(primary)
	if base, _, found := strings.Cut(primary, "-"); found && base != "" {
		return primary + "," + strings.ToLower(base) + ";q=0.9"
	}
	return primary
}

func fallbackTimezoneOffset(timezone string) (int, bool) {
	tz := strings.TrimSpace(timezone)
	if tz == "" {
		return 0, false
	}
	offset, ok := standardTimezoneOffsets[tz]
	return offset, ok
}

// ResolveServiceRoute uses each explicit header independently and fills missing
// language, locale, timezone, and partition defaults from CountryLocaleDefaults.
// A storefront is commerce metadata and does not select the iCloud partition or timezone.
func ResolveServiceRoute(headers map[string]string) domain.ServiceRoute {
	first := func(names ...string) string {
		for _, name := range names {
			if value := strings.TrimSpace(lookupFamilyHeader(headers, name)); value != "" {
				return value
			}
		}
		return ""
	}
	explicitRegion := strings.ToUpper(first("X-Apple-I-Country", "X-MMe-Country"))
	route := domain.ServiceRoute{
		Region:     explicitRegion,
		Partition:  first("X-Apple-Requested-Partition"),
		Storefront: first("X-Apple-Store-Front"),
		Language:   first("Accept-Language", "X-MMe-Language"),
		Locale:     first("X-Apple-Locale", "X-Apple-I-Locale"),
		Timezone:   first("X-Apple-I-TimeZone", "X-Mme-Timezone"),
	}
	normCountry, defaultLang, defaultLocale, defaultTZ, defaultPartition := CountryLocaleDefaults(route.Region)
	if route.Region == "" {
		route.Region = normCountry
	}
	if route.Partition == "" {
		route.Partition = defaultPartition
	}
	if route.Language == "" && route.Locale != "" {
		route.Language = strings.ReplaceAll(route.Locale, "_", "-")
	}
	if route.Language == "" {
		route.Language = defaultLang
	}
	if route.Locale == "" {
		if explicitRegion != "" && route.Language == defaultLang {
			route.Locale = defaultLocale
		} else {
			route.Locale = strings.ReplaceAll(primaryLanguage(route.Language), "-", "_")
		}
	}
	if route.Timezone == "" {
		if route.Region == "US" {
			seed := first("X-Mme-Device-Id", "X-Apple-I-SRL-NO")
			route.Timezone = DeterministicUSTimezone(seed)
		} else {
			route.Timezone = defaultTZ
		}
	}
	return route
}

func primaryLanguage(language string) string {
	return strings.TrimSpace(strings.SplitN(strings.SplitN(language, ",", 2)[0], ";", 2)[0])
}

func routeTimezoneOffset(route domain.ServiceRoute, now time.Time) string {
	tz := strings.TrimSpace(route.Timezone)
	if tz == "" {
		return ""
	}
	if location, err := time.LoadLocation(tz); err == nil {
		_, offset := now.In(location).Zone()
		return strconv.Itoa(offset)
	}
	if offset, ok := fallbackTimezoneOffset(tz); ok {
		return strconv.Itoa(offset)
	}
	return ""
}

// TimezoneOffsetForIANA returns the UTC offset in seconds for an IANA timezone name.
func TimezoneOffsetForIANA(tz string, now time.Time) string {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return ""
	}
	if now.IsZero() {
		now = time.Now()
	}
	return routeTimezoneOffset(domain.ServiceRoute{Timezone: tz}, now)
}

func ResolveDevicePersona(secrets domain.NativeDeviceSecrets, headers map[string]string) domain.DevicePersona {
	persona := domain.DevicePersona{
		HardwareProfile: ResolveDeviceHardwareProfile(secrets), IdentityVersion: secrets.IdentityVersion,
		SerialNumber: secrets.SerialNumber, DeviceID: lookupFamilyHeader(headers, "X-Mme-Device-Id"),
		Route: ResolveServiceRoute(headers),
	}
	identifier, err := base64.StdEncoding.DecodeString(secrets.IdentifierB64)
	defer clear(identifier)
	if persona.DeviceID == "" && err == nil && len(identifier) == 16 {
		persona.DeviceID = (AnisetteDevice{Identifier: identifier}).identifier()
	}
	if persona.Route.Region == "US" && strings.TrimSpace(lookupFamilyHeader(headers, "X-Apple-I-TimeZone")) == "" &&
		strings.TrimSpace(lookupFamilyHeader(headers, "X-Mme-Timezone")) == "" {
		seed := persona.DeviceID
		if seed == "" {
			seed = persona.SerialNumber
		}
		if seed != "" {
			persona.Route.Timezone = DeterministicUSTimezone(seed)
		}
	}
	return persona
}

func devicePersonaFromHeaders(headers map[string]string) domain.DevicePersona {
	profile, parsed := hardwareProfileFromClientInfo(normalizeGSAClientInfo(lookupFamilyHeader(headers, "X-Mme-Client-Info")))
	knownNetwork := false
	if !parsed {
		profile = defaultDeviceHardwareProfile()
		knownNetwork = true
	} else if known, ok := hardwareProfileForOSVersion(profile.OSVersion); ok {
		profile.HelperUserAgent, profile.AKDUserAgent, profile.SetupUserAgent = known.HelperUserAgent, known.AKDUserAgent, known.SetupUserAgent
		knownNetwork = true
	} else if ua := delegateHelperUserAgentForVersion(profile.OSVersion, profile.OSBuild); ua != "" {
		if suffix := providerNetworkUA.FindStringSubmatch(ua); len(suffix) == 2 {
			profile.HelperUserAgent = "com.apple.iCloudHelper/282 " + suffix[1]
			profile.AKDUserAgent = "akd/1.0 " + suffix[1]
			profile.SetupUserAgent = "Setup/1.0 " + suffix[1]
			knownNetwork = true
		}
	}
	if suffix := providerNetworkUA.FindStringSubmatch(lookupFamilyHeader(headers, "User-Agent")); !knownNetwork && len(suffix) == 2 {
		profile.HelperUserAgent = "com.apple.iCloudHelper/282 " + suffix[1]
		profile.AKDUserAgent = "akd/1.0 " + suffix[1]
		profile.SetupUserAgent = "Setup/1.0 " + suffix[1]
	}
	def := defaultDeviceHardwareProfile()
	if profile.HelperUserAgent == "" {
		profile.HelperUserAgent = def.HelperUserAgent
	}
	if profile.AKDUserAgent == "" {
		profile.AKDUserAgent = def.AKDUserAgent
	}
	if profile.SetupUserAgent == "" {
		profile.SetupUserAgent = def.SetupUserAgent
	}
	return domain.DevicePersona{HardwareProfile: profile, Route: ResolveServiceRoute(headers),
		DeviceID: lookupFamilyHeader(headers, "X-Mme-Device-Id"), SerialNumber: lookupFamilyHeader(headers, "X-Apple-I-SRL-NO")}
}

// ApplyDevicePersonaHeaders returns a fresh map; saved profiles and identity
// values remain untouched. Internal generation metadata stays off the wire.
func ApplyDevicePersonaHeaders(headers map[string]string, persona domain.DevicePersona) map[string]string {
	result := make(map[string]string, len(headers)+12)
	for name, value := range headers {
		result[name] = value
	}
	set := func(name, value string) {
		if value == "" {
			return
		}
		for old := range result {
			if strings.EqualFold(old, name) {
				delete(result, old)
			}
		}
		result[name] = value
	}
	profile := persona.HardwareProfile
	set("X-Mme-Client-Info", fmt.Sprintf("<%s> <Mac OS X;%s;%s> <com.apple.akd/1.0>", profile.ModelIdentifier, profile.OSVersion, profile.OSBuild))
	set("User-Agent", profile.AKDUserAgent)
	set("X-Mme-Device-Id", persona.DeviceID)
	set("X-Apple-I-SRL-NO", persona.SerialNumber)
	set("X-Apple-I-Country", persona.Route.Region)
	set("X-Apple-Requested-Partition", persona.Route.Partition)
	set("X-Apple-Store-Front", persona.Route.Storefront)
	set("Accept-Language", persona.Route.Language)
	set("X-Apple-Locale", persona.Route.Locale)
	set("X-Apple-I-TimeZone", persona.Route.Timezone)
	set("X-Mme-Timezone", persona.Route.Timezone)
	set("X-Apple-I-TimeZone-Offset", routeTimezoneOffset(persona.Route, time.Now()))
	return result
}

func personaStoreUserAgent(persona domain.DevicePersona, product string) string {
	profile := persona.HardwareProfile
	if profile.OSVersion == "" {
		profile = defaultDeviceHardwareProfile()
	}
	webkit := "605.1.15.1.5 (KHTML, like Gecko)"
	switch product {
	case "Configurator/2.17":
		webkit = "0620.1.16.11.6"
	case "Configurator/2.18":
		webkit = "0621.1.15.11.10"
	}
	return fmt.Sprintf("%s (Macintosh; OS X %s; %s) AppleWebKit/%s", product, profile.OSVersion, profile.OSBuild, webkit)
}

func personaSettingsUserAgent(persona domain.DevicePersona) string {
	profile := persona.HardwareProfile
	if profile.OSVersion == "" {
		profile = defaultDeviceHardwareProfile()
	}
	return fmt.Sprintf("com.apple.iCloudSettings/1.0 (Macintosh; Mac OS X %s) AppleWebKit/605.1.15", strings.ReplaceAll(profile.OSVersion, ".", "_"))
}

func applyPersonaRouteHeaders(req *http.Request, route domain.ServiceRoute) {
	for name, value := range map[string]string{
		"X-Apple-I-Country": route.Region, "X-Apple-Requested-Partition": route.Partition,
		"Accept-Language": route.Language, "X-Apple-Locale": route.Locale,
		"X-Apple-I-TimeZone": route.Timezone,
	} {
		if value != "" {
			req.Header.Set(name, value)
		}
	}
}
