package apple

import "strings"

// CountryLocaleProfile describes locale, HTTP Accept-Language, terms locale,
// and timezone settings derived from an Apple account's country code and region.
type CountryLocaleProfile struct {
	CountryCode    string
	Language       string
	AcceptLanguage string
	TermsLocale    string
	Timezone       string
	GMTOffset      string
}

var countryAlpha3To2 = map[string]string{
	"CHN": "CN", "USA": "US", "BRA": "BR", "PRT": "PT", "JPN": "JP", "KOR": "KR",
	"HKG": "HK", "TWN": "TW", "MAC": "MO", "SGP": "SG", "GBR": "GB", "UK": "GB",
	"DEU": "DE", "FRA": "FR", "ESP": "ES", "ITA": "IT", "CAN": "CA", "AUS": "AU",
	"NZL": "NZ", "MEX": "MX", "IND": "IN", "TUR": "TR", "ARE": "AE", "SAU": "SA",
	"RUS": "RU", "THA": "TH", "MYS": "MY", "IDN": "ID", "PHL": "PH", "VNM": "VN",
	"CHE": "CH", "NLD": "NL", "SWE": "SE", "NOR": "NO", "DNK": "DK", "FIN": "FI",
	"AUT": "AT", "BEL": "BE", "IRL": "IE", "LUX": "LU", "GRC": "GR", "POL": "PL",
	"CZE": "CZ", "HUN": "HU", "ROU": "RO", "BGR": "BG", "HRV": "HR", "SVN": "SI",
	"SVK": "SK", "LTU": "LT", "LVA": "LV", "EST": "EE", "CYP": "CY", "MLT": "MT",
	"ISL": "IS", "UKR": "UA", "KAZ": "KZ", "ISR": "IL", "EGY": "EG", "QAT": "QA",
	"KWT": "KW", "BHR": "BH", "OMN": "OM", "JOR": "JO", "PAK": "PK", "LKA": "LK",
	"ZAF": "ZA", "NGA": "NG", "KEN": "KE", "GHA": "GH", "TZA": "TZ", "ARG": "AR",
	"CHL": "CL", "COL": "CO", "PER": "PE", "CRI": "CR", "PAN": "PA", "ECU": "EC",
	"DOM": "DO", "URY": "UY",
}

var countryLocaleProfiles = map[string]CountryLocaleProfile{
	"CN": {CountryCode: "CN", Language: "zh-CN", AcceptLanguage: "zh-CN,zh;q=0.9,en;q=0.8", TermsLocale: "zh-cn", Timezone: "Asia/Shanghai", GMTOffset: "GMT+08:00"},
	"US": {CountryCode: "US", Language: "en-US", AcceptLanguage: "en-US,en;q=0.9", TermsLocale: "en-us", Timezone: "America/New_York", GMTOffset: "GMT-05:00"},
	"BR": {CountryCode: "BR", Language: "pt-BR", AcceptLanguage: "pt-BR,pt;q=0.9,en;q=0.8", TermsLocale: "pt-br", Timezone: "America/Sao_Paulo", GMTOffset: "GMT-03:00"},
	"PT": {CountryCode: "PT", Language: "pt-PT", AcceptLanguage: "pt-PT,pt;q=0.9,en;q=0.8", TermsLocale: "pt-br", Timezone: "Europe/Lisbon", GMTOffset: "GMT+00:00"},
	"JP": {CountryCode: "JP", Language: "ja-JP", AcceptLanguage: "ja-JP,ja;q=0.9,en;q=0.8", TermsLocale: "ja-jp", Timezone: "Asia/Tokyo", GMTOffset: "GMT+09:00"},
	"KR": {CountryCode: "KR", Language: "ko-KR", AcceptLanguage: "ko-KR,ko;q=0.9,en;q=0.8", TermsLocale: "ko-kr", Timezone: "Asia/Seoul", GMTOffset: "GMT+09:00"},
	"HK": {CountryCode: "HK", Language: "zh-HK", AcceptLanguage: "zh-HK,zh;q=0.9,en;q=0.8", TermsLocale: "zh-hk", Timezone: "Asia/Hong_Kong", GMTOffset: "GMT+08:00"},
	"TW": {CountryCode: "TW", Language: "zh-TW", AcceptLanguage: "zh-TW,zh;q=0.9,en;q=0.8", TermsLocale: "zh-tw", Timezone: "Asia/Taipei", GMTOffset: "GMT+08:00"},
	"MO": {CountryCode: "MO", Language: "zh-MO", AcceptLanguage: "zh-MO,zh;q=0.9,en;q=0.8", TermsLocale: "zh-hk", Timezone: "Asia/Macau", GMTOffset: "GMT+08:00"},
	"SG": {CountryCode: "SG", Language: "en-SG", AcceptLanguage: "en-SG,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Singapore", GMTOffset: "GMT+08:00"},
	"GB": {CountryCode: "GB", Language: "en-GB", AcceptLanguage: "en-GB,en;q=0.9", TermsLocale: "en-us", Timezone: "Europe/London", GMTOffset: "GMT+00:00"},
	"DE": {CountryCode: "DE", Language: "de-DE", AcceptLanguage: "de-DE,de;q=0.9,en;q=0.8", TermsLocale: "de-de", Timezone: "Europe/Berlin", GMTOffset: "GMT+01:00"},
	"FR": {CountryCode: "FR", Language: "fr-FR", AcceptLanguage: "fr-FR,fr;q=0.9,en;q=0.8", TermsLocale: "fr-fr", Timezone: "Europe/Paris", GMTOffset: "GMT+01:00"},
	"ES": {CountryCode: "ES", Language: "es-ES", AcceptLanguage: "es-ES,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "Europe/Madrid", GMTOffset: "GMT+01:00"},
	"IT": {CountryCode: "IT", Language: "it-IT", AcceptLanguage: "it-IT,it;q=0.9,en;q=0.8", TermsLocale: "it-it", Timezone: "Europe/Rome", GMTOffset: "GMT+01:00"},
	"CA": {CountryCode: "CA", Language: "en-CA", AcceptLanguage: "en-CA,en;q=0.9", TermsLocale: "en-us", Timezone: "America/Toronto", GMTOffset: "GMT-05:00"},
	"AU": {CountryCode: "AU", Language: "en-AU", AcceptLanguage: "en-AU,en;q=0.9", TermsLocale: "en-us", Timezone: "Australia/Sydney", GMTOffset: "GMT+10:00"},
	"NZ": {CountryCode: "NZ", Language: "en-NZ", AcceptLanguage: "en-NZ,en;q=0.9", TermsLocale: "en-us", Timezone: "Pacific/Auckland", GMTOffset: "GMT+12:00"},
	"MX": {CountryCode: "MX", Language: "es-MX", AcceptLanguage: "es-MX,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Mexico_City", GMTOffset: "GMT-06:00"},
	"IN": {CountryCode: "IN", Language: "en-IN", AcceptLanguage: "en-IN,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Kolkata", GMTOffset: "GMT+05:30"},
	"TR": {CountryCode: "TR", Language: "tr-TR", AcceptLanguage: "tr-TR,tr;q=0.9,en;q=0.8", TermsLocale: "tr-tr", Timezone: "Europe/Istanbul", GMTOffset: "GMT+03:00"},
	"AE": {CountryCode: "AE", Language: "ar-AE", AcceptLanguage: "ar-AE,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Dubai", GMTOffset: "GMT+04:00"},
	"SA": {CountryCode: "SA", Language: "ar-SA", AcceptLanguage: "ar-SA,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Riyadh", GMTOffset: "GMT+03:00"},
	"RU": {CountryCode: "RU", Language: "ru-RU", AcceptLanguage: "ru-RU,ru;q=0.9,en;q=0.8", TermsLocale: "ru-ru", Timezone: "Europe/Moscow", GMTOffset: "GMT+03:00"},
	"TH": {CountryCode: "TH", Language: "th-TH", AcceptLanguage: "th-TH,th;q=0.9,en;q=0.8", TermsLocale: "th-th", Timezone: "Asia/Bangkok", GMTOffset: "GMT+07:00"},
	"MY": {CountryCode: "MY", Language: "en-MY", AcceptLanguage: "en-MY,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Kuala_Lumpur", GMTOffset: "GMT+08:00"},
	"ID": {CountryCode: "ID", Language: "id-ID", AcceptLanguage: "id-ID,id;q=0.9,en;q=0.8", TermsLocale: "id-id", Timezone: "Asia/Jakarta", GMTOffset: "GMT+07:00"},
	"PH": {CountryCode: "PH", Language: "en-PH", AcceptLanguage: "en-PH,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Manila", GMTOffset: "GMT+08:00"},
	"VN": {CountryCode: "VN", Language: "vi-VN", AcceptLanguage: "vi-VN,vi;q=0.9,en;q=0.8", TermsLocale: "vi-vn", Timezone: "Asia/Ho_Chi_Minh", GMTOffset: "GMT+07:00"},
	"CH": {CountryCode: "CH", Language: "de-CH", AcceptLanguage: "de-CH,de;q=0.9,en;q=0.8", TermsLocale: "de-de", Timezone: "Europe/Zurich", GMTOffset: "GMT+01:00"},
	"NL": {CountryCode: "NL", Language: "nl-NL", AcceptLanguage: "nl-NL,nl;q=0.9,en;q=0.8", TermsLocale: "nl-nl", Timezone: "Europe/Amsterdam", GMTOffset: "GMT+01:00"},
	"SE": {CountryCode: "SE", Language: "sv-SE", AcceptLanguage: "sv-SE,sv;q=0.9,en;q=0.8", TermsLocale: "sv-se", Timezone: "Europe/Stockholm", GMTOffset: "GMT+01:00"},
	"NO": {CountryCode: "NO", Language: "nb-NO", AcceptLanguage: "nb-NO,nb;q=0.9,en;q=0.8", TermsLocale: "nb-no", Timezone: "Europe/Oslo", GMTOffset: "GMT+01:00"},
	"DK": {CountryCode: "DK", Language: "da-DK", AcceptLanguage: "da-DK,da;q=0.9,en;q=0.8", TermsLocale: "da-dk", Timezone: "Europe/Copenhagen", GMTOffset: "GMT+01:00"},
	"FI": {CountryCode: "FI", Language: "fi-FI", AcceptLanguage: "fi-FI,fi;q=0.9,en;q=0.8", TermsLocale: "fi-fi", Timezone: "Europe/Helsinki", GMTOffset: "GMT+02:00"},
	"AT": {CountryCode: "AT", Language: "de-AT", AcceptLanguage: "de-AT,de;q=0.9,en;q=0.8", TermsLocale: "de-de", Timezone: "Europe/Vienna", GMTOffset: "GMT+01:00"},
	"BE": {CountryCode: "BE", Language: "nl-BE", AcceptLanguage: "nl-BE,nl;q=0.9,en;q=0.8", TermsLocale: "nl-nl", Timezone: "Europe/Brussels", GMTOffset: "GMT+01:00"},
	"IE": {CountryCode: "IE", Language: "en-IE", AcceptLanguage: "en-IE,en;q=0.9", TermsLocale: "en-us", Timezone: "Europe/Dublin", GMTOffset: "GMT+00:00"},
	"LU": {CountryCode: "LU", Language: "fr-LU", AcceptLanguage: "fr-LU,fr;q=0.9,en;q=0.8", TermsLocale: "fr-fr", Timezone: "Europe/Luxembourg", GMTOffset: "GMT+01:00"},
	"GR": {CountryCode: "GR", Language: "el-GR", AcceptLanguage: "el-GR,el;q=0.9,en;q=0.8", TermsLocale: "el-gr", Timezone: "Europe/Athens", GMTOffset: "GMT+02:00"},
	"PL": {CountryCode: "PL", Language: "pl-PL", AcceptLanguage: "pl-PL,pl;q=0.9,en;q=0.8", TermsLocale: "pl-pl", Timezone: "Europe/Warsaw", GMTOffset: "GMT+01:00"},
	"CZ": {CountryCode: "CZ", Language: "cs-CZ", AcceptLanguage: "cs-CZ,cs;q=0.9,en;q=0.8", TermsLocale: "cs-cz", Timezone: "Europe/Prague", GMTOffset: "GMT+01:00"},
	"HU": {CountryCode: "HU", Language: "hu-HU", AcceptLanguage: "hu-HU,hu;q=0.9,en;q=0.8", TermsLocale: "hu-hu", Timezone: "Europe/Budapest", GMTOffset: "GMT+01:00"},
	"RO": {CountryCode: "RO", Language: "ro-RO", AcceptLanguage: "ro-RO,ro;q=0.9,en;q=0.8", TermsLocale: "ro-ro", Timezone: "Europe/Bucharest", GMTOffset: "GMT+02:00"},
	"BG": {CountryCode: "BG", Language: "bg-BG", AcceptLanguage: "bg-BG,bg;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Europe/Sofia", GMTOffset: "GMT+02:00"},
	"HR": {CountryCode: "HR", Language: "hr-HR", AcceptLanguage: "hr-HR,hr;q=0.9,en;q=0.8", TermsLocale: "hr-hr", Timezone: "Europe/Zagreb", GMTOffset: "GMT+01:00"},
	"SI": {CountryCode: "SI", Language: "sl-SI", AcceptLanguage: "sl-SI,sl;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Europe/Ljubljana", GMTOffset: "GMT+01:00"},
	"SK": {CountryCode: "SK", Language: "sk-SK", AcceptLanguage: "sk-SK,sk;q=0.9,en;q=0.8", TermsLocale: "sk-sk", Timezone: "Europe/Bratislava", GMTOffset: "GMT+01:00"},
	"LT": {CountryCode: "LT", Language: "lt-LT", AcceptLanguage: "lt-LT,lt;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Europe/Vilnius", GMTOffset: "GMT+02:00"},
	"LV": {CountryCode: "LV", Language: "lv-LV", AcceptLanguage: "lv-LV,lv;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Europe/Riga", GMTOffset: "GMT+02:00"},
	"EE": {CountryCode: "EE", Language: "et-EE", AcceptLanguage: "et-EE,et;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Europe/Tallinn", GMTOffset: "GMT+02:00"},
	"CY": {CountryCode: "CY", Language: "el-CY", AcceptLanguage: "el-CY,el;q=0.9,en;q=0.8", TermsLocale: "el-gr", Timezone: "Asia/Nicosia", GMTOffset: "GMT+02:00"},
	"MT": {CountryCode: "MT", Language: "en-MT", AcceptLanguage: "en-MT,en;q=0.9", TermsLocale: "en-us", Timezone: "Europe/Malta", GMTOffset: "GMT+01:00"},
	"IS": {CountryCode: "IS", Language: "is-IS", AcceptLanguage: "is-IS,is;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Atlantic/Reykjavik", GMTOffset: "GMT+00:00"},
	"UA": {CountryCode: "UA", Language: "uk-UA", AcceptLanguage: "uk-UA,uk;q=0.9,en;q=0.8", TermsLocale: "uk-ua", Timezone: "Europe/Kyiv", GMTOffset: "GMT+02:00"},
	"KZ": {CountryCode: "KZ", Language: "kk-KZ", AcceptLanguage: "kk-KZ,kk;q=0.9,en;q=0.8", TermsLocale: "ru-ru", Timezone: "Asia/Almaty", GMTOffset: "GMT+05:00"},
	"IL": {CountryCode: "IL", Language: "he-IL", AcceptLanguage: "he-IL,he;q=0.9,en;q=0.8", TermsLocale: "he-il", Timezone: "Asia/Jerusalem", GMTOffset: "GMT+02:00"},
	"EG": {CountryCode: "EG", Language: "ar-EG", AcceptLanguage: "ar-EG,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Africa/Cairo", GMTOffset: "GMT+02:00"},
	"QA": {CountryCode: "QA", Language: "ar-QA", AcceptLanguage: "ar-QA,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Qatar", GMTOffset: "GMT+03:00"},
	"KW": {CountryCode: "KW", Language: "ar-KW", AcceptLanguage: "ar-KW,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Kuwait", GMTOffset: "GMT+03:00"},
	"BH": {CountryCode: "BH", Language: "ar-BH", AcceptLanguage: "ar-BH,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Bahrain", GMTOffset: "GMT+03:00"},
	"OM": {CountryCode: "OM", Language: "ar-OM", AcceptLanguage: "ar-OM,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Muscat", GMTOffset: "GMT+04:00"},
	"JO": {CountryCode: "JO", Language: "ar-JO", AcceptLanguage: "ar-JO,ar;q=0.9,en;q=0.8", TermsLocale: "en-us", Timezone: "Asia/Amman", GMTOffset: "GMT+03:00"},
	"PK": {CountryCode: "PK", Language: "en-PK", AcceptLanguage: "en-PK,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Karachi", GMTOffset: "GMT+05:00"},
	"LK": {CountryCode: "LK", Language: "en-LK", AcceptLanguage: "en-LK,en;q=0.9", TermsLocale: "en-us", Timezone: "Asia/Colombo", GMTOffset: "GMT+05:30"},
	"ZA": {CountryCode: "ZA", Language: "en-ZA", AcceptLanguage: "en-ZA,en;q=0.9", TermsLocale: "en-us", Timezone: "Africa/Johannesburg", GMTOffset: "GMT+02:00"},
	"NG": {CountryCode: "NG", Language: "en-NG", AcceptLanguage: "en-NG,en;q=0.9", TermsLocale: "en-us", Timezone: "Africa/Lagos", GMTOffset: "GMT+01:00"},
	"KE": {CountryCode: "KE", Language: "en-KE", AcceptLanguage: "en-KE,en;q=0.9", TermsLocale: "en-us", Timezone: "Africa/Nairobi", GMTOffset: "GMT+03:00"},
	"GH": {CountryCode: "GH", Language: "en-GH", AcceptLanguage: "en-GH,en;q=0.9", TermsLocale: "en-us", Timezone: "Africa/Accra", GMTOffset: "GMT+00:00"},
	"TZ": {CountryCode: "TZ", Language: "en-TZ", AcceptLanguage: "en-TZ,en;q=0.9", TermsLocale: "en-us", Timezone: "Africa/Dar_es_Salaam", GMTOffset: "GMT+03:00"},
	"AR": {CountryCode: "AR", Language: "es-AR", AcceptLanguage: "es-AR,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Argentina/Buenos_Aires", GMTOffset: "GMT-03:00"},
	"CL": {CountryCode: "CL", Language: "es-CL", AcceptLanguage: "es-CL,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Santiago", GMTOffset: "GMT-04:00"},
	"CO": {CountryCode: "CO", Language: "es-CO", AcceptLanguage: "es-CO,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Bogota", GMTOffset: "GMT-05:00"},
	"PE": {CountryCode: "PE", Language: "es-PE", AcceptLanguage: "es-PE,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Lima", GMTOffset: "GMT-05:00"},
	"CR": {CountryCode: "CR", Language: "es-CR", AcceptLanguage: "es-CR,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Costa_Rica", GMTOffset: "GMT-06:00"},
	"PA": {CountryCode: "PA", Language: "es-PA", AcceptLanguage: "es-PA,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Panama", GMTOffset: "GMT-05:00"},
	"EC": {CountryCode: "EC", Language: "es-EC", AcceptLanguage: "es-EC,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Guayaquil", GMTOffset: "GMT-05:00"},
	"DO": {CountryCode: "DO", Language: "es-DO", AcceptLanguage: "es-DO,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Santo_Domingo", GMTOffset: "GMT-04:00"},
	"UY": {CountryCode: "UY", Language: "es-UY", AcceptLanguage: "es-UY,es;q=0.9,en;q=0.8", TermsLocale: "es-es", Timezone: "America/Montevideo", GMTOffset: "GMT-03:00"},
}

var defaultGlobalLocaleProfile = CountryLocaleProfile{
	CountryCode:    "",
	Language:       "en-US",
	AcceptLanguage: "en-US,en;q=0.9",
	TermsLocale:    "en-us",
	Timezone:       "UTC",
	GMTOffset:      "GMT+00:00",
}

// NormalizeCountryCode converts an ISO alpha-2 or alpha-3 country code to
// uppercase alpha-2 when recognized.
func NormalizeCountryCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if mapped, ok := countryAlpha3To2[code]; ok {
		return mapped
	}
	return code
}

// LocaleProfileForCountry derives a coherent locale and timezone profile from
// an ISO country code and Apple partition region. Unknown international
// accounts fall back to en-US / UTC without forcing CN settings.
func LocaleProfileForCountry(countryCode string, region Region) CountryLocaleProfile {
	if code := NormalizeCountryCode(countryCode); code != "" {
		if profile, ok := countryLocaleProfiles[code]; ok {
			return profile
		}
	}
	if region == RegionChina {
		return countryLocaleProfiles["CN"]
	}
	return defaultGlobalLocaleProfile
}

// LocaleHeader returns the underscore locale tag expected by X-Apple-I-Locale
// (for example "pt_BR", "en_US", "zh_CN").
func (p CountryLocaleProfile) LocaleHeader() string {
	lang := strings.TrimSpace(p.Language)
	if lang == "" {
		return "en_US"
	}
	return strings.ReplaceAll(lang, "-", "_")
}
