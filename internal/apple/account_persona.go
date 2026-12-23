package apple

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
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

func (p AccountPersona) locale() (string, *time.Location) {
	language := strings.TrimSpace(p.Language)
	if language == "" || strings.IndexFunc(language, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
	}) >= 0 {
		language = "en-US"
	}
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
		_, offset := now.In(location).Zone()
		sign := "+"
		if offset < 0 {
			sign, offset = "-", -offset
		}
		fd, _ := json.Marshal(map[string]string{
			"U": ua, "L": language, "Z": fmt.Sprintf("GMT%s%02d:%02d", sign, offset/3600, offset%3600/60),
			"V": "1.1", "F": accountFingerprint(now.In(location)),
		})
		headers.Set("X-Apple-I-FD-Client-Info", string(fd))
	}
}
