package applefamily

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

// verifiedFamilyRegion captures an account's authoritative iCloud physical
// service partition strictly from verified iCloud Web or Native service hosts:
// "cn" (icloud.com.cn), "global" (icloud.com), or "" (unknown).
type verifiedFamilyRegion struct {
	Partition string // "cn" | "global" | ""
}

// AccountMarket captures an account's authoritative Apple Storefront country /
// currency identity alongside its iCloud physical partition.
type AccountMarket struct {
	CountryCode      string // Uppercase ISO-3166-1 alpha-2, e.g. "CN", "US", "BR"
	StoreFrontPrefix string // 6-digit Apple storefront prefix, e.g. "143465"
	Currency         string // Uppercase ISO-4217 currency code, e.g. "CNY", "USD", "EUR"
	Partition        string // "cn" | "global" | ""
}

var iso3ToISO2Country = map[string]string{
	"CHN": "CN", "USA": "US", "HKG": "HK", "TWN": "TW", "JPN": "JP", "SGP": "SG",
	"GBR": "GB", "CAN": "CA", "AUS": "AU", "KOR": "KR", "TUR": "TR", "NGA": "NG",
	"MYS": "MY", "DEU": "DE", "FRA": "FR", "ITA": "IT", "ESP": "ES", "NLD": "NL",
	"AUT": "AT", "BEL": "BE", "FIN": "FI", "GRC": "GR", "IRL": "IE", "LUX": "LU",
	"PRT": "PT", "NZL": "NZ", "DNK": "DK", "NOR": "NO", "SWE": "SE", "CHE": "CH",
	"IND": "IN", "MEX": "MX", "RUS": "RU", "IDN": "ID", "PHL": "PH", "THA": "TH",
	"VNM": "VN", "ZAF": "ZA", "BRA": "BR", "ARE": "AE", "SAU": "SA", "ISR": "IL",
	"POL": "PL", "CZE": "CZ", "HUN": "HU", "ROU": "RO", "CHL": "CL", "COL": "CO",
	"PER": "PE", "EGY": "EG", "PAK": "PK", "MAC": "MO",
}

var marketCountryNamesZH = map[string]string{
	"CN": "中国大陆", "US": "美国", "HK": "中国香港", "MO": "中国澳门", "TW": "中国台湾",
	"JP": "日本", "KR": "韩国", "SG": "新加坡", "GB": "英国", "CA": "加拿大",
	"AU": "澳大利亚", "NZ": "新西兰", "DE": "德国", "FR": "法国", "IT": "意大利",
	"ES": "西班牙", "NL": "荷兰", "AT": "奥地利", "BE": "比利时", "FI": "芬兰",
	"GR": "希腊", "IE": "爱尔兰", "LU": "卢森堡", "PT": "葡萄牙", "BR": "巴西",
	"TR": "土耳其", "NG": "尼日利亚", "MY": "马来西亚", "IN": "印度", "ID": "印度尼西亚",
	"PH": "菲律宾", "TH": "泰国", "VN": "越南", "MX": "墨西哥", "RU": "俄罗斯",
	"AE": "阿联酋", "SA": "沙特", "IL": "以色列", "CH": "瑞士", "SE": "瑞典",
	"NO": "挪威", "DK": "丹麦", "PL": "波兰", "CZ": "捷克", "HU": "匈牙利",
	"RO": "罗马尼亚", "CL": "智利", "CO": "哥伦比亚", "PE": "秘鲁", "EG": "埃及",
	"PK": "巴基斯坦", "ZA": "南非",
}

func icloudDomainPartition(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	switch {
	case host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn"):
		return "cn"
	case host == "icloud.com" || strings.HasSuffix(host, ".icloud.com"):
		return "global"
	default:
		return ""
	}
}

func (r verifiedFamilyRegion) normalized() verifiedFamilyRegion {
	return verifiedFamilyRegion{
		Partition: domain.NormalizeAuthoritativeRegion(r.Partition),
	}
}

func (r verifiedFamilyRegion) ShortLabel() string {
	switch r.normalized().Partition {
	case "cn":
		return "icloud.com.cn"
	case "global":
		return "icloud.com"
	default:
		return ""
	}
}

// checkVerifiedFamilyRegionCompatibility allows all physical partition pairings
// because Apple enforces Storefront country compatibility rather than iCloud
// domain partition (.icloud.com vs .icloud.com.cn).
func checkVerifiedFamilyRegionCompatibility(_, _ verifiedFamilyRegion) *applenative.FamilyPreconditionError {
	return nil
}

func normalizeMarketCountryCode(raw string) string {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) == 3 {
		if iso2, ok := iso3ToISO2Country[code]; ok {
			return iso2
		}
		return ""
	}
	if len(code) == 2 && code[0] >= 'A' && code[0] <= 'Z' && code[1] >= 'A' && code[1] <= 'Z' {
		if cur, sf := applenative.StoreCountryMarket(code); cur != "" || sf != "" {
			return code
		}
	}
	return ""
}

func normalizeMarketCurrency(raw string) string {
	cur := strings.ToUpper(strings.TrimSpace(raw))
	if len(cur) != 3 {
		return ""
	}
	for i := 0; i < 3; i++ {
		if cur[i] < 'A' || cur[i] > 'Z' {
			return ""
		}
	}
	return cur
}

func normalizeStoreFrontPrefix6(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) < 6 {
		return ""
	}
	prefix := trimmed[:6]
	for i := 0; i < 6; i++ {
		if prefix[i] < '0' || prefix[i] > '9' {
			return ""
		}
	}
	return prefix
}

func (m AccountMarket) normalized() AccountMarket {
	return AccountMarket{
		CountryCode:      normalizeMarketCountryCode(m.CountryCode),
		StoreFrontPrefix: normalizeStoreFrontPrefix6(m.StoreFrontPrefix),
		Currency:         normalizeMarketCurrency(m.Currency),
		Partition:        domain.NormalizeAuthoritativeRegion(m.Partition),
	}
}

func (m AccountMarket) MarketLabel() string {
	norm := m.normalized()
	if norm.CountryCode != "" {
		if name := marketCountryNamesZH[norm.CountryCode]; name != "" {
			return name
		}
		return norm.CountryCode
	}
	if norm.Currency != "" {
		return fmt.Sprintf("%s 区", norm.Currency)
	}
	if norm.StoreFrontPrefix != "" {
		return fmt.Sprintf("Store %s", norm.StoreFrontPrefix)
	}
	return ""
}

func (m AccountMarket) ConflictLabel() string {
	if label := m.MarketLabel(); label != "" {
		return label
	}
	return "未知地区"
}

// CheckAccountMarketCompatibility determines whether organizer and target belong
// to a compatible Apple Storefront country/market. Same-country cross-partition
// pairings (e.g. CN on icloud.com.cn + CN on icloud.com) are always compatible.
// Accounts with completely unknown market metadata are conservatively allowed.
func CheckAccountMarketCompatibility(org, target AccountMarket) (compatible bool, summary string) {
	orgNorm := org.normalized()
	targetNorm := target.normalized()
	conflictSummary := func() string {
		return fmt.Sprintf("主号 %s / 子号 %s", orgNorm.ConflictLabel(), targetNorm.ConflictLabel())
	}

	if orgNorm.StoreFrontPrefix != "" && targetNorm.StoreFrontPrefix != "" {
		if orgNorm.StoreFrontPrefix == targetNorm.StoreFrontPrefix {
			return true, ""
		}
		return false, conflictSummary()
	}
	if orgNorm.CountryCode != "" && targetNorm.CountryCode != "" {
		if orgNorm.CountryCode == targetNorm.CountryCode {
			return true, ""
		}
		return false, conflictSummary()
	}
	if orgNorm.Currency != "" && targetNorm.Currency != "" {
		if orgNorm.Currency != targetNorm.Currency {
			return false, conflictSummary()
		}
		return true, ""
	}
	return true, ""
}

func partitionFromWebSessionPayload(plaintext, loginID string) string {
	if strings.TrimSpace(plaintext) == "" {
		return ""
	}
	buf := []byte(plaintext)
	defer clear(buf)
	var payload struct {
		AppleID                string `json:"apple_id"`
		SetupServiceURL        string `json:"setup_service_url"`
		PremiumMailSettingsURL string `json:"premium_mail_settings_url"`
		MailURL                string `json:"mail_url"`
		MailGatewayURL         string `json:"mail_gateway_url"`
		MCCGatewayURL          string `json:"mcc_gateway_url"`
	}
	if json.Unmarshal(buf, &payload) != nil {
		return ""
	}
	if payload.AppleID != "" && loginID != "" && !strings.EqualFold(payload.AppleID, loginID) {
		return ""
	}
	for _, rawURL := range []string{
		payload.SetupServiceURL,
		payload.PremiumMailSettingsURL,
		payload.MailURL,
		payload.MailGatewayURL,
		payload.MCCGatewayURL,
	} {
		if part := icloudDomainPartition(rawURL); part != "" {
			return part
		}
	}
	return ""
}

func countryCodeFromWebSessionPayload(plaintext, loginID string) string {
	if strings.TrimSpace(plaintext) == "" {
		return ""
	}
	buf := []byte(plaintext)
	defer clear(buf)
	var payload struct {
		AppleID        string `json:"apple_id"`
		CountryCode    string `json:"country_code"`
		AccountSession *struct {
			AppleID     string `json:"apple_id"`
			CountryCode string `json:"country_code"`
		} `json:"account_session"`
	}
	if json.Unmarshal(buf, &payload) != nil {
		return ""
	}
	if payload.AppleID != "" && loginID != "" && !strings.EqualFold(payload.AppleID, loginID) {
		return ""
	}
	if cc := normalizeMarketCountryCode(apple.NormalizeCountryCode(payload.CountryCode)); cc != "" {
		return cc
	}
	if payload.AccountSession != nil {
		if payload.AccountSession.AppleID != "" && loginID != "" && !strings.EqualFold(payload.AccountSession.AppleID, loginID) {
			return ""
		}
		return normalizeMarketCountryCode(apple.NormalizeCountryCode(payload.AccountSession.CountryCode))
	}
	return ""
}

func partitionFromServiceDataURLs(urls map[string]string) string {
	if len(urls) == 0 {
		return ""
	}
	keys := make([]string, 0, len(urls))
	for k := range urls {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if part := icloudDomainPartition(urls[k]); part != "" {
			return part
		}
	}
	return ""
}

type marketReader interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	GetNativeSession(context.Context, int64) (domain.NativeSession, error)
}

type marketBatch map[int64]store.FamilyMarketInput

func (b marketBatch) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	return b[id].Account, nil
}

func (b marketBatch) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	return b[id].Native, nil
}

func (b marketBatch) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	return b[id].Web, nil
}

func (b marketBatch) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	return b[id].Identity, nil
}

func (s *Service) marketReaderFor(ctx context.Context, ids []int64) (marketReader, error) {
	if repo, ok := s.repo.(interface {
		FamilyMarketInputs(context.Context, []int64) (map[int64]store.FamilyMarketInput, error)
	}); ok {
		inputs, err := repo.FamilyMarketInputs(ctx, ids)
		return marketBatch(inputs), err
	}
	return s.repo, nil
}

func (s *Service) verifiedRegionFrom(ctx context.Context, accountID int64, reader marketReader) verifiedFamilyRegion {
	var info verifiedFamilyRegion
	if s == nil || s.repo == nil || accountID <= 0 {
		return info
	}
	account, err := reader.GetAccount(ctx, accountID)
	if err != nil || !sameNativeAccount(account, account) {
		return info
	}
	loginID := accountAppleLoginID(account)

	// 1. Authenticated Apple Web session matching current Apple ID is the primary
	// authoritative source for the actual iCloud physical cluster (.icloud.com.cn vs .icloud.com).
	if webRepo, ok := reader.(readinessWebRepository); ok {
		if session, wErr := webRepo.GetAppleWebSession(ctx, accountID); wErr == nil && session.Authenticated &&
			(session.AppleID == "" || strings.EqualFold(session.AppleID, loginID)) {
			if s.cipher != nil && session.Ciphertext != "" {
				if plain, decErr := s.cipher.DecryptAppleSessionForAccount(accountID, loginID, "icloud_web", session.Ciphertext); decErr == nil {
					if part := partitionFromWebSessionPayload(plain, loginID); part != "" {
						info.Partition = part
					}
				}
			}
			if info.Partition == "" {
				if norm := domain.NormalizeAuthoritativeRegion(session.Region); norm != "" {
					info.Partition = norm
				}
			}
		}
	}

	// 2. Fallback to authenticated Apple Native session ServiceDataURLs real hostnames only
	// (never infer from country/region labels, store sessions, plus snapshots, or account sessions).
	if info.Partition == "" && s.cipher != nil {
		if nativeRow, nativeErr := reader.GetNativeSession(ctx, accountID); nativeErr == nil &&
			nativeRow.Status == "authenticated" &&
			strings.EqualFold(nativeRow.AppleID, loginID) &&
			nativeRow.SessionCiphertext != "" {
			if secrets, decErr := s.cipher.DecryptNativeSession(accountID, nativeRow.SessionCiphertext, loginID); decErr == nil {
				var inferred string
				if strings.EqualFold(secrets.AppleID, loginID) {
					inferred = partitionFromServiceDataURLs(secrets.ServiceDataURLs)
				}
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
				clear(secrets.GSACookies)
				clear(secrets.ServiceDataURLs)
				secrets.MMEAuthToken = ""
				secrets.CloudKitToken = ""
				secrets.DeviceIdentityToken = ""
				if inferred != "" {
					info.Partition = inferred
				}
			}
		}
	}

	return info.normalized()
}

func extractPlusSnapshotMarketJSON(rawJSON string) (currency, countryCode, storeFrontPrefix string) {
	if strings.TrimSpace(rawJSON) == "" {
		return "", "", ""
	}
	var payload struct {
		Currency         string `json:"currency"`
		CountryCode      string `json:"country_code"`
		StoreFrontPrefix string `json:"store_front_prefix"`
		Plans            struct {
			Currency         string `json:"currency"`
			CountryCode      string `json:"country_code"`
			StoreFrontPrefix string `json:"store_front_prefix"`
		} `json:"plans"`
	}
	if json.Unmarshal([]byte(rawJSON), &payload) != nil {
		return "", "", ""
	}
	currency = normalizeMarketCurrency(payload.Plans.Currency)
	if currency == "" {
		currency = normalizeMarketCurrency(payload.Currency)
	}
	countryCode = normalizeMarketCountryCode(payload.Plans.CountryCode)
	if countryCode == "" {
		countryCode = normalizeMarketCountryCode(payload.CountryCode)
	}
	storeFrontPrefix = normalizeStoreFrontPrefix6(payload.Plans.StoreFrontPrefix)
	if storeFrontPrefix == "" {
		storeFrontPrefix = normalizeStoreFrontPrefix6(payload.StoreFrontPrefix)
	}
	return currency, countryCode, storeFrontPrefix
}

func (s *Service) resolveAccountMarket(ctx context.Context, accountID int64, hint *store.FamilyOverviewRow) AccountMarket {
	if s == nil {
		return AccountMarket{}
	}
	return s.resolveMarketFrom(ctx, accountID, hint, s.repo)
}

func (s *Service) resolveMarketFrom(ctx context.Context, accountID int64, hint *store.FamilyOverviewRow, reader marketReader) AccountMarket {
	var market AccountMarket
	if s == nil || s.repo == nil || accountID <= 0 {
		return market
	}
	regionInfo := s.verifiedRegionFrom(ctx, accountID, reader)
	market.Partition = regionInfo.Partition

	var (
		account domain.Account
		loginID string
		hasAcc  bool
	)
	if hint != nil && strings.TrimSpace(hint.LoginID) != "" {
		loginID = strings.TrimSpace(hint.LoginID)
	} else if acc, err := reader.GetAccount(ctx, accountID); err == nil && sameNativeAccount(acc, acc) {
		account = acc
		loginID = accountAppleLoginID(acc)
		hasAcc = true
	}

	applyStorefront := func(rawSF, rawCur string) {
		if market.StoreFrontPrefix == "" {
			if sf := normalizeStoreFrontPrefix6(rawSF); sf != "" {
				market.StoreFrontPrefix = sf
				cc, cur := applenative.StorefrontMarket(sf)
				if market.CountryCode == "" && cc != "" {
					market.CountryCode = normalizeMarketCountryCode(cc)
				}
				if market.Currency == "" && cur != "" {
					market.Currency = normalizeMarketCurrency(cur)
				}
			}
		}
		if market.Currency == "" {
			if cur := normalizeMarketCurrency(rawCur); cur != "" {
				market.Currency = cur
			}
		}
	}

	applyPlus := func(rawSF, rawCC, rawCur string) {
		if market.StoreFrontPrefix == "" {
			if sf := normalizeStoreFrontPrefix6(rawSF); sf != "" {
				market.StoreFrontPrefix = sf
				cc, cur := applenative.StorefrontMarket(sf)
				if market.CountryCode == "" && cc != "" {
					market.CountryCode = normalizeMarketCountryCode(cc)
				}
				if market.Currency == "" && cur != "" {
					market.Currency = normalizeMarketCurrency(cur)
				}
			}
		}
		if market.CountryCode == "" {
			if cc := normalizeMarketCountryCode(rawCC); cc != "" {
				market.CountryCode = cc
				cur, sf := applenative.StoreCountryMarket(cc)
				if market.StoreFrontPrefix == "" && sf != "" {
					market.StoreFrontPrefix = sf
				}
				if market.Currency == "" && cur != "" {
					market.Currency = cur
				}
			}
		}
		if market.Currency == "" {
			if cur := normalizeMarketCurrency(rawCur); cur != "" {
				market.Currency = cur
			}
		}
	}

	// Level 1 & 2: StoreSession & PlusSnapshot (from hint or direct repo lookup).
	if hint != nil {
		applyStorefront(hint.StoreFront, hint.StoreCurrency)
		applyPlus(hint.PlusStoreFrontPrefix, hint.PlusCountryCode, hint.PlusCurrency)
	} else {
		var (
			storeSess store.AppleStoreSession
			storeErr  error
		)
		if hinted, ok := ctx.Value(storeSessionHintContextKey{}).(store.AppleStoreSession); ok && hinted.AccountID == accountID {
			storeSess = hinted
		} else {
			storeSess, storeErr = s.repo.GetAppleStoreSession(ctx, accountID)
		}
		if storeErr == nil &&
			(storeSess.AppleID == "" || loginID == "" || strings.EqualFold(storeSess.AppleID, loginID)) {
			applyStorefront(storeSess.StoreFront, storeSess.Currency)
		}
		if hasAcc && (market.StoreFrontPrefix == "" || market.CountryCode == "" || market.Currency == "") {
			if plus, err := s.savedCapabilityPlus(ctx, account); err == nil {
				applyPlus(plus.Plans.StoreFrontPrefix, plus.Plans.CountryCode, plus.Plans.Currency)
			}
		}
		if market.StoreFrontPrefix == "" || market.CountryCode == "" || market.Currency == "" {
			if plusRepo, ok := s.repo.(plusSnapshotRepository); ok {
				if snap, err := plusRepo.GetApplePlusSnapshot(ctx, accountID); err == nil &&
					(snap.AppleID == "" || loginID == "" || strings.EqualFold(snap.AppleID, loginID)) {
					pCur, pCC, pSF := extractPlusSnapshotMarketJSON(snap.JSON)
					applyPlus(pSF, pCC, pCur)
				}
			}
		}
	}

	// Level 3: AppleWebSession / AppleNativeSession(nativeCountry) / AppleAccountSession decrypted country_code.
	applyCountryCode := func(rawCC string) {
		if market.CountryCode != "" {
			return
		}
		cc := normalizeMarketCountryCode(apple.NormalizeCountryCode(rawCC))
		if cc == "" {
			return
		}
		market.CountryCode = cc
		cur, sf := applenative.StoreCountryMarket(cc)
		if market.StoreFrontPrefix == "" && sf != "" {
			market.StoreFrontPrefix = sf
		}
		if market.Currency == "" && cur != "" {
			market.Currency = cur
		}
	}
	if market.CountryCode == "" && s.cipher != nil {
		if webRepo, ok := reader.(readinessWebRepository); ok {
			if session, err := webRepo.GetAppleWebSession(ctx, accountID); err == nil &&
				session.Ciphertext != "" &&
				(session.AppleID == "" || loginID == "" || strings.EqualFold(session.AppleID, loginID)) {
				if plain, decErr := s.cipher.DecryptAppleSessionForAccount(accountID, loginID, "icloud_web", session.Ciphertext); decErr == nil {
					applyCountryCode(countryCodeFromWebSessionPayload(plain, loginID))
				}
			}
		}
	}
	if market.CountryCode == "" && s.cipher != nil && loginID != "" {
		if nativeRow, err := reader.GetNativeSession(ctx, accountID); err == nil &&
			nativeRow.SessionCiphertext != "" &&
			(nativeRow.AppleID == "" || strings.EqualFold(nativeRow.AppleID, loginID)) {
			if secrets, decErr := s.cipher.DecryptNativeSession(accountID, nativeRow.SessionCiphertext, loginID); decErr == nil {
				nativeCC := ""
				if secrets.AppleID == "" || strings.EqualFold(secrets.AppleID, loginID) {
					nativeCC = secrets.ServiceDataURLs["nativeCountry"]
				}
				if secrets.GSAAppSession != nil {
					secrets.GSAAppSession.Clear()
				}
				clear(secrets.GSTokens)
				clear(secrets.GSACookies)
				clear(secrets.ServiceDataURLs)
				secrets.MMEAuthToken = ""
				secrets.CloudKitToken = ""
				secrets.DeviceIdentityToken = ""
				applyCountryCode(nativeCC)
			}
		}
	}
	if market.CountryCode == "" && s.cipher != nil {
		if webRepo, ok := reader.(readinessWebRepository); ok {
			if session, err := webRepo.GetAppleAccountSession(ctx, accountID); err == nil &&
				session.Ciphertext != "" &&
				(session.AppleID == "" || loginID == "" || strings.EqualFold(session.AppleID, loginID)) {
				if plain, decErr := s.cipher.DecryptAppleSessionForAccount(accountID, loginID, "account_web", session.Ciphertext); decErr == nil {
					applyCountryCode(countryCodeFromWebSessionPayload(plain, loginID))
				}
			}
		}
	}

	// Level 4: Unique single-country currency inference (never infer for shared currencies like USD/EUR).
	if market.CountryCode == "" && market.Currency != "" {
		if cc, sf := applenative.UniqueCurrencyCountry(market.Currency); cc != "" {
			market.CountryCode = cc
			if market.StoreFrontPrefix == "" && sf != "" {
				market.StoreFrontPrefix = sf
			}
		}
	}

	// Level 5: Guizhou-Cloud physical partition fallback ONLY when all 4 higher levels are empty.
	if market.CountryCode == "" && market.StoreFrontPrefix == "" && market.Currency == "" && market.Partition == "cn" {
		market.CountryCode = "CN"
		market.StoreFrontPrefix = "143465"
		market.Currency = "CNY"
	}

	return market.normalized()
}

func (s *Service) verifyFamilyAccountsRegionCompatible(ctx context.Context, organizerID, targetID int64) error {
	if s == nil || s.repo == nil || organizerID <= 0 || targetID <= 0 {
		return nil
	}
	orgMarket := s.resolveAccountMarket(ctx, organizerID, nil)
	targetMarket := s.resolveAccountMarket(ctx, targetID, nil)
	compatible, summary := CheckAccountMarketCompatibility(orgMarket, targetMarket)
	if !compatible {
		return &applenative.FamilyPreconditionError{
			Check:            "region_mismatch",
			SafeLocalSummary: summary,
		}
	}
	return nil
}
