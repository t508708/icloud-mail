package apple

import (
	"net/http"
	"net/url"
	"strings"
)

const maxSetupRedirects = 4

func chinaCountry(country string) bool {
	switch strings.ToUpper(strings.TrimSpace(country)) {
	case "CN", "CHN":
		return true
	default:
		return false
	}
}

// chinaPartitionFor 判定是否位于贵州 cn 分区：已确认的分区优先，
// CHN/CN 注册国可能托管在全球 icloud.com，因此国家码仅在分区未知时作为回退。
func chinaPartitionFor(region Region, country string) bool {
	switch region {
	case RegionChina:
		return true
	case RegionGlobal:
		return false
	}
	return chinaCountry(country)
}

func nonChinaCountry(country string) bool {
	country = strings.TrimSpace(country)
	if len(country) < 2 || len(country) > 3 || chinaCountry(country) {
		return false
	}
	for _, letter := range []byte(country) {
		if !(letter >= 'a' && letter <= 'z' || letter >= 'A' && letter <= 'Z') {
			return false
		}
	}
	return true
}

// RegionForCountry resolves an explicit Apple account country, leaving unknown
// or malformed country values to the caller's existing routing choice.
func RegionForCountry(country string) (Region, bool) {
	if chinaCountry(country) {
		return RegionChina, true
	}
	if nonChinaCountry(country) {
		return RegionGlobal, true
	}
	return "", false
}

func isValidSetupPartitionPrefix(prefix string) bool {
	if len(prefix) < 2 || len(prefix) > 5 || prefix[0] != 'p' {
		return false
	}
	for i := 1; i < len(prefix); i++ {
		if prefix[i] < '0' || prefix[i] > '9' {
			return false
		}
	}
	return true
}

// isApprovedSetupHost validates Apple's global and China setup hosts,
// including partition-pinned hosts p<1..4 digits>-setup.icloud.com(.cn).
func isApprovedSetupHost(host string) (Region, bool) {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return "", false
		}
	}
	h := strings.ToLower(host)
	switch {
	case h == "setup.icloud.com":
		return RegionGlobal, true
	case h == "setup.icloud.com.cn":
		return RegionChina, true
	case strings.HasSuffix(h, "-setup.icloud.com"):
		if isValidSetupPartitionPrefix(strings.TrimSuffix(h, "-setup.icloud.com")) {
			return RegionGlobal, true
		}
	case strings.HasSuffix(h, "-setup.icloud.com.cn"):
		if isValidSetupPartitionPrefix(strings.TrimSuffix(h, "-setup.icloud.com.cn")) {
			return RegionChina, true
		}
	}
	return "", false
}

func isSetupRedirectStatus(status int) bool {
	switch status {
	case http.StatusMisdirectedRequest,
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func (op *operation) validSetupRedirectParam(key, value string) bool {
	switch key {
	case "clientBuildNumber", "clientMasteringNumber", "clientId", "requestId":
		if !validBuildIdentifier(value) {
			return false
		}
	case "dsid":
		if len(value) == 0 || len(value) > 20 {
			return false
		}
		for i := 0; i < len(value); i++ {
			if value[i] < '0' || value[i] > '9' {
				return false
			}
		}
	default:
		return false
	}
	// An otherwise valid identifier must not echo session material into a URL.
	if s := op.session; s != nil {
		for _, secret := range []string{s.SessionToken, s.TrustToken, s.SessionID, s.SCNT, s.AuthAttributes} {
			if secret != "" && strings.Contains(value, secret) {
				return false
			}
		}
	}
	return true
}

func parseSetupURL(raw string) (*url.URL, Region, bool) {
	if strings.Contains(raw, "#") || raw != strings.TrimSpace(raw) {
		return nil, "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" {
		return nil, "", false
	}
	// A trailing question mark represents an empty query.
	u.ForceQuery = false
	host := u.Hostname()
	region, ok := isApprovedSetupHost(host)
	if !ok || (u.Host != host && u.Host != host+":443") {
		return nil, "", false
	}
	u.Host = strings.ToLower(host)
	return u, region, true
}

func normalizeSetupServiceURL(raw string) (string, Region, bool) {
	u, region, ok := parseSetupURL(raw)
	if !ok || u.RawQuery != "" {
		return "", "", false
	}
	if u.Path != "" && u.Path != "/" && u.Path != "/setup/ws/1" && u.Path != "/setup/ws/1/" {
		return "", "", false
	}
	return "https://" + u.Host, region, true
}

// SetupServiceRegion validates an Apple setup service URL and returns its cluster region.
func SetupServiceRegion(raw string) (Region, bool) {
	_, region, ok := normalizeSetupServiceURL(raw)
	return region, ok
}

func setupOriginFromURL(raw string) string {
	u, _, ok := parseSetupURL(raw)
	if !ok {
		return ""
	}
	return "https://" + u.Host
}

func (op *operation) resolveSetupRegion() {
	if op.session.CountryCode == "" && op.session.Account != nil && strings.EqualFold(strings.TrimSpace(op.session.Account.AppleID), strings.TrimSpace(op.session.AppleID)) {
		op.session.CountryCode = op.session.Account.CountryCode
	}
	// Prefer Apple's verified setup partition or an already established session
	// region over account country codes, because CHN accounts can live on global icloud.com.
	if _, setupRegion, ok := normalizeSetupServiceURL(op.session.SetupServiceURL); ok {
		op.setRegion(setupRegion)
		return
	}
	if (!op.session.ValidatedAt.IsZero() || strings.TrimSpace(op.session.DSID) != "") &&
		(op.session.Region == RegionGlobal || op.session.Region == RegionChina) {
		op.setRegion(op.session.Region)
		return
	}
	if region, ok := RegionForCountry(op.session.CountryCode); ok {
		op.setRegion(region)
	}
}

func (op *operation) setupActionURL(baseSetup, action string, query url.Values) string {
	target := strings.TrimRight(baseSetup, "/") + "/" + action
	if len(query) == 0 {
		return target
	}
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func (op *operation) parseApprovedSetupLocation(location, action string, origQuery url.Values) (targetURL string, region Region, isPartition bool, ok bool) {
	switch action {
	case "accountLogin", "validate", "getTerms", "repairDone":
	default:
		return "", "", false, false
	}
	raw := location
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		baseOrigin, _, valid := normalizeSetupServiceURL(op.endpoints.Setup)
		if !valid {
			return "", "", false, false
		}
		raw = baseOrigin + raw
	}
	u, region, ok := parseSetupURL(raw)
	if !ok {
		return "", "", false, false
	}
	isPartition = strings.HasPrefix(u.Host, "p")
	const approvedBase = "/setup/ws/1"
	expectedPath := approvedBase + "/" + action
	trimmedPath := strings.TrimSuffix(u.Path, "/")
	if trimmedPath != expectedPath && trimmedPath != approvedBase {
		return "", "", false, false
	}
	merged, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", "", false, false
	}
	for key, vals := range merged {
		if len(vals) != 1 || !op.validSetupRedirectParam(key, vals[0]) {
			return "", "", false, false
		}
	}
	for key, vals := range origQuery {
		if len(vals) != 1 || !op.validSetupRedirectParam(key, vals[0]) {
			return "", "", false, false
		}
		if supplied, exists := merged[key]; exists && supplied[0] != vals[0] {
			return "", "", false, false
		}
		merged.Set(key, vals[0])
	}
	u.Path = expectedPath
	u.RawQuery = merged.Encode()
	return u.String(), region, isPartition, true
}

// nextSetupRedirectURL validates setup routing hints and partition redirects,
// returning the next verified setup endpoint URL to execute against.
func (op *operation) nextSetupRedirectURL(response responseData, action string, origQuery url.Values, seen map[string]bool) (string, bool) {
	if !isSetupRedirectStatus(response.status) {
		return "", false
	}
	country := response.header.Get("X-Apple-ID-Account-Country")
	countryRegion, countryKnown := RegionForCountry(country)
	if !countryKnown {
		country = responseCountry(response.body)
		countryRegion, countryKnown = RegionForCountry(country)
	}
	domainRegion, domainPresent, domainValid := responseDomainToUse(response.body)
	if len(response.header.Values("Location")) > 1 {
		return "", false
	}
	location := response.header.Get("Location")
	// A bare action carries no routing information. Never fall back from a bad URL or domain hint.
	hintOnly := location == "" || location == action
	var hintRegion Region
	if hintOnly {
		if domainPresent {
			if !domainValid || domainRegion == op.session.Region {
				return "", false
			}
			hintRegion = domainRegion
		} else {
			if !countryKnown || countryRegion == op.session.Region {
				return "", false
			}
			// 仅有注册国家码时不得把账号推向贵州 cn：CHN 账号可托管在全球 icloud.com，
			// 切到 cn 必须有显式 Location 或 domainToUse。
			if countryRegion == RegionChina {
				return "", false
			}
			hintRegion = countryRegion
		}
		location = op.owner.endpoints[hintRegion].Setup
	}
	locURL, locRegion, _, locOK := op.parseApprovedSetupLocation(location, action, origQuery)
	if !locOK || (hintOnly && locRegion != hintRegion) {
		return "", false
	}
	// A relative path stays on the current host, even after a partition redirect.
	if strings.HasPrefix(location, "/") {
		return "", false
	}
	// The action is fixed for this chain. Query changes do not justify another POST.
	origin := setupOriginFromURL(locURL)
	for previous, visited := range seen {
		if visited && setupOriginFromURL(previous) == origin {
			return "", false
		}
	}
	if countryKnown {
		op.session.CountryCode = country
	} else if locRegion != op.session.Region {
		// A cross-region location-only correction must not retain the contradictory old hint.
		op.session.CountryCode = ""
		if op.session.Account != nil {
			account := *op.session.Account
			if previous, known := RegionForCountry(account.CountryCode); known && previous != locRegion {
				account.CountryCode = ""
				account.Region = locRegion
				op.session.Account = &account
			}
		}
	}
	if locRegion != op.session.Region {
		if _, setupRegion, ok := normalizeSetupServiceURL(op.session.SetupServiceURL); ok && setupRegion != locRegion {
			op.session.SetupServiceURL = ""
		}
	}
	op.setRegion(locRegion)
	return locURL, true
}

func (op *operation) setRegion(region Region) {
	op.session.Region = region
	op.endpoints = op.owner.endpoints[region]
}
