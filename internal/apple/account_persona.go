package apple

import (
	"context"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata"
)

// AccountPersona contains account-owned locale settings shared by web requests.
type AccountPersona struct {
	Language  string
	Timezone  string
	UserAgent string
}

type accountPersonaContextKey struct{}

// WithAccountPersona binds locale settings without consulting the host locale.
func WithAccountPersona(ctx context.Context, persona AccountPersona) context.Context {
	return context.WithValue(ctx, accountPersonaContextKey{}, persona)
}

func HasAccountPersona(ctx context.Context) bool {
	_, ok := ctx.Value(accountPersonaContextKey{}).(AccountPersona)
	return ok
}

func defaultAccountPersonaForSession(region Region, countryCode string) AccountPersona {
	profile := LocaleProfileForCountry(countryCode, region)
	return AccountPersona{Language: profile.Language, Timezone: profile.Timezone}
}

func accountPersonaFromContext(ctx context.Context, region Region) AccountPersona {
	return accountPersonaFromContextForSession(ctx, region, "")
}

func accountPersonaFromContextForSession(ctx context.Context, region Region, countryCode string) AccountPersona {
	if persona, ok := ctx.Value(accountPersonaContextKey{}).(AccountPersona); ok {
		defaults := defaultAccountPersonaForSession(region, countryCode)
		if strings.TrimSpace(persona.Language) == "" {
			persona.Language = defaults.Language
		}
		if strings.TrimSpace(persona.Timezone) == "" {
			persona.Timezone = defaults.Timezone
		}
		return persona
	}
	return defaultAccountPersonaForSession(region, countryCode)
}

func normalizePersonaLanguage(raw string) string {
	language := strings.TrimSpace(raw)
	if first, _, found := strings.Cut(language, ","); found {
		language = strings.TrimSpace(first)
	}
	if first, _, found := strings.Cut(language, ";"); found {
		language = strings.TrimSpace(first)
	}
	language = strings.ReplaceAll(language, "_", "-")
	if language == "" || strings.IndexFunc(language, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
	}) >= 0 {
		return "en-US"
	}
	parts := strings.Split(language, "-")
	cleaned := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		cleaned = append(cleaned, part)
	}
	if len(cleaned) == 0 || len(cleaned[0]) < 2 {
		return "en-US"
	}
	cleaned[0] = strings.ToLower(cleaned[0])
	for i := 1; i < len(cleaned); i++ {
		switch len(cleaned[i]) {
		case 2:
			cleaned[i] = strings.ToUpper(cleaned[i])
		case 4:
			cleaned[i] = strings.ToUpper(cleaned[i][:1]) + strings.ToLower(cleaned[i][1:])
		default:
			cleaned[i] = strings.ToLower(cleaned[i])
		}
	}
	return strings.Join(cleaned, "-")
}

func (p AccountPersona) locale() (string, *time.Location) {
	language := normalizePersonaLanguage(p.Language)
	location := time.UTC
	if name := strings.TrimSpace(p.Timezone); name != "" && name != "Local" {
		if configured, err := time.LoadLocation(name); err == nil {
			location = configured
		}
	}
	return language, location
}

func applyBrowserOnlyPersonaHeaders(headers http.Header, persona AccountPersona) {
	language, _ := persona.locale()
	ua := strings.TrimSpace(persona.UserAgent)
	if ua == "" || strings.IndexFunc(ua, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		ua = userAgent
	}
	headers.Set("User-Agent", ua)
	acceptLanguage := language
	if primary, _, found := strings.Cut(language, "-"); found {
		acceptLanguage += "," + primary + ";q=0.9"
	}
	headers.Set("Accept-Language", acceptLanguage)
	for _, name := range []string{"Sec-CH-UA", "Sec-CH-UA-Mobile", "Sec-CH-UA-Platform", "X-Apple-I-Locale", "X-Apple-I-TimeZone"} {
		headers.Del(name)
	}
}

func applyAccountPersonaHeaders(headers http.Header, persona AccountPersona, now time.Time) {
	applyAccountPersonaHeadersWithSeed(headers, persona, "", "", now)
}

func applyAccountPersonaHeadersWithSeed(headers http.Header, persona AccountPersona, seed, model string, now time.Time) {
	language, location := persona.locale()
	ua := strings.TrimSpace(persona.UserAgent)
	if ua == "" || strings.IndexFunc(ua, func(r rune) bool { return r < 32 || r > 126 }) >= 0 {
		ua = userAgent
	}
	headers.Set("User-Agent", ua)
	acceptLanguage := language
	if primary, _, found := strings.Cut(language, "-"); found {
		acceptLanguage += "," + primary + ";q=0.9"
	}
	headers.Set("Accept-Language", acceptLanguage)
	headers.Set("X-Apple-I-Locale", strings.ReplaceAll(language, "-", "_"))
	for _, name := range []string{"Sec-CH-UA", "Sec-CH-UA-Mobile", "Sec-CH-UA-Platform"} {
		headers.Del(name)
	}
	headers.Set("X-Apple-I-TimeZone", location.String())
	if headers.Get("X-Apple-I-FD-Client-Info") != "" {
		applyAccountFDClientInfo(headers, persona, seed, model, now)
	}
}
