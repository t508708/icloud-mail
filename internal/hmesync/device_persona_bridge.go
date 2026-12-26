package hmesync

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func (s *Service) accountDevicePersona(ctx context.Context, account domain.Account) (context.Context, error) {
	if apple.HasAccountPersona(ctx) {
		return ctx, nil
	}
	repo, ok := s.repo.(interface {
		GetNativeDevice(context.Context, int64) (domain.NativeDevice, error)
	})
	cipher, decrypts := s.cipher.(interface {
		DecryptNativeDevice(int64, string, ...string) (domain.NativeDeviceSecrets, error)
	})
	if !ok || !decrypts {
		return ctx, nil
	}
	device, err := repo.GetNativeDevice(ctx, account.ID)
	if errors.Is(err, store.ErrNotFound) {
		return ctx, nil
	}
	if err != nil {
		return nil, err
	}
	identity, err := cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, account.LoginID())
	if err != nil {
		return ctx, nil
	}
	region := ""
	countryCode := ""
	if nativeRepo, ok := s.repo.(interface {
		GetNativeSession(context.Context, int64) (domain.NativeSession, error)
	}); ok {
		if nativeCipher, ok := s.cipher.(interface {
			DecryptNativeSession(int64, string, ...string) (domain.NativeSessionSecrets, error)
		}); ok {
			if nativeRow, err := nativeRepo.GetNativeSession(ctx, account.ID); err == nil && nativeRow.Status == "authenticated" && nativeRow.SessionCiphertext != "" {
				if secrets, decErr := nativeCipher.DecryptNativeSession(account.ID, nativeRow.SessionCiphertext, account.LoginID()); decErr == nil {
					inferred := secrets.AuthoritativeRegion()
					if c := strings.TrimSpace(secrets.ServiceDataURLs["nativeCountry"]); c != "" {
						countryCode = c
					}
					if secrets.GSAAppSession != nil {
						secrets.GSAAppSession.Clear()
					}
					clear(secrets.GSTokens)
					if inferred != "" {
						region = inferred
					}
				}
			}
		}
	}
	if region == "" || countryCode == "" {
		webRow, webErr := s.repo.GetAppleWebSession(ctx, account.ID)
		if webErr != nil && !errors.Is(webErr, store.ErrNotFound) {
			return nil, webErr
		}
		if webErr == nil && webRow.Authenticated {
			if region == "" {
				if norm := domain.NormalizeAuthoritativeRegion(webRow.Region); norm != "" {
					region = norm
				}
			}
			if countryCode == "" && strings.TrimSpace(webRow.Ciphertext) != "" {
				if web, decErr := s.decryptSessionForChannel(ctx, webRow, LocalCodePurposeICloudWeb); decErr == nil && strings.TrimSpace(web.CountryCode) != "" {
					countryCode = strings.TrimSpace(web.CountryCode)
				}
			}
		}
	}
	if region == "" || countryCode == "" {
		if sessions, ok := s.repo.(accountSessionRepository); ok {
			acctRow, err := sessions.GetAppleAccountSession(ctx, account.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			if err == nil && acctRow.Authenticated {
				if region == "" {
					if norm := domain.NormalizeAuthoritativeRegion(acctRow.Region); norm != "" {
						region = norm
					}
				}
				if countryCode == "" && strings.TrimSpace(acctRow.Ciphertext) != "" {
					if env, decErr := s.decryptSessionForChannel(ctx, acctRow, LocalCodePurposeAccountWeb); decErr == nil && env.Account != nil && strings.TrimSpace(env.Account.CountryCode) != "" {
						countryCode = strings.TrimSpace(env.Account.CountryCode)
					}
				}
			}
		}
	}
	if region == "" {
		if configs, ok := s.repo.(automaticLoginRepository); ok {
			config, err := configs.GetAccountAutoLoginConfig(ctx, account.ID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			region = domain.NormalizeAuthoritativeRegion(config.Region)
		}
	}
	if region == "" && countryCode != "" {
		if detected, known := apple.RegionForCountry(countryCode); known {
			region = string(detected)
		} else {
			region = string(apple.RegionGlobal)
		}
	}
	headers := map[string]string{}
	if region != "" || countryCode != "" {
		appleRegion := apple.RegionGlobal
		if strings.EqualFold(region, "cn") {
			appleRegion = apple.RegionChina
		}
		profile := apple.LocaleProfileForCountry(countryCode, appleRegion)
		headers["Accept-Language"] = profile.Language
		headers["X-Apple-I-Locale"] = profile.LocaleHeader()
		headers["X-Apple-I-TimeZone"] = profile.Timezone
	}
	persona := applenative.ResolveDevicePersona(identity, headers)
	if region == "" && countryCode == "" {
		persona.Route.Language, persona.Route.Timezone = "", ""
	}
	ua := fmt.Sprintf("Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/%s Safari/605.1.15",
		frozenSafariVersion(persona.HardwareProfile.OSVersion))
	ctx = apple.WithAccountPersona(ctx, apple.AccountPersona{Language: persona.Route.Language, Timezone: persona.Route.Timezone, UserAgent: ua})
	if model := strings.TrimSpace(persona.HardwareProfile.ModelIdentifier); model != "" {
		ctx = apple.WithAccountDeviceModel(ctx, model)
	}
	return ctx, nil
}

func frozenSafariVersion(osVersion string) string {
	parts := strings.Split(strings.TrimSpace(osVersion), ".")
	if len(parts) == 0 || parts[0] == "" {
		return "18.6"
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return "18.6"
	}
	minor := -1
	if len(parts) > 1 {
		if parsed, minorErr := strconv.Atoi(parts[1]); minorErr == nil && parsed >= 0 {
			minor = parsed
		}
	}
	switch major {
	case 26:
		// macOS 26 Tahoe ships Safari 26.x.
		if minor >= 0 && minor <= 6 {
			return fmt.Sprintf("26.%d", minor)
		}
		return "26.0"
	case 15:
		// macOS 15 Sequoia ships Safari 18.x.
		if minor >= 0 && minor <= 6 {
			return fmt.Sprintf("18.%d", minor)
		}
		return "18.6"
	case 14:
		// macOS 14 Sonoma ships Safari 17.x (capped at 17.6).
		if minor >= 0 && minor <= 6 {
			return fmt.Sprintf("17.%d", minor)
		}
		return "17.6"
	case 13:
		// macOS 13 Ventura ships Safari 16.x (never Safari 18).
		if minor >= 0 && minor <= 6 {
			return fmt.Sprintf("16.%d", minor)
		}
		return "16.6"
	case 12:
		// macOS 12 Monterey ships Safari 15.x.
		if minor >= 0 && minor <= 6 {
			return fmt.Sprintf("15.%d", minor)
		}
		return "15.6"
	default:
		return "18.6"
	}
}
