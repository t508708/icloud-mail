package applenative

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"howett.net/plist"
	"icloud-api/internal/domain"
)

// AccountBalanceResult captures the result of reading the live App Store
// account summary page. Known is true only when a verified balance (or verified
// zero balance for the matching Apple Account) was observed.
type AccountBalanceResult struct {
	Display string
	Known   bool
}

const (
	storeAccountSummaryPath = "/WebObjects/MZFinance.woa/wa/accountSummary"
	storeBalanceMaxNodes    = 25000
	storeBalanceMaxDepth    = 96
	storeBalanceMaxRedirect = 4
)

var storeBalanceMetricsDSIDPattern = regexp.MustCompile(`(?i)(?:[?&]|&amp;|\\u0026)dsid=([0-9]{6,20})(?:[&'"\s\\;]|$)`)

var storeBalanceLabelKeywords = []string{
	"balance",
	"store credit",
	"credit",
	"余额",
	"餘額",
	"残高",
	"잔액",
	"saldo",
	"solde",
	"guthaben",
}

func storeAppStoreUserAgent(persona domain.DevicePersona) string {
	return fmt.Sprintf("AppStore/3.0 (Macintosh; OS X %s) AppleWebKit/605.1.15", storePersonaOSVersion(persona))
}

func fallbackStoreBalanceURL(pod string) string {
	host := "buy.itunes.apple.com"
	if pod != "" && validStorePod(pod) {
		host = "p" + pod + "-buy.itunes.apple.com"
	}
	return "https://" + host + storeAccountSummaryPath
}

func rewriteStoreBalancePodHost(rawURL, pod string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return rawURL
	}
	if pod != "" && validStorePod(pod) && strings.EqualFold(u.Hostname(), "buy.itunes.apple.com") {
		u.Host = "p" + pod + "-buy.itunes.apple.com"
	}
	return u.String()
}

func validStoreBalanceURL(u *url.URL) bool {
	if !validStoreHTTPURL(u) {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return storeBuyHost(host) || host == "finance-app.itunes.apple.com"
}

func isStoreLoginRedirect(u *url.URL) bool {
	if u == nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "idmsa.apple.com" || host == "auth.itunes.apple.com" || host == "signin.apple.com" {
		return true
	}
	pathLower := strings.ToLower(u.Path)
	return strings.Contains(pathLower, "/signin") ||
		strings.Contains(pathLower, "/sign-in") ||
		strings.Contains(pathLower, "/authenticate") ||
		strings.Contains(pathLower, "/login")
}

// bagValue fetches the Store bag.xml plist and returns the validated value for key
// (falling back to loc-<key>) with pod host rewriting when applicable.
func (c *StoreClient) bagValue(ctx context.Context, id StoreIdentity, key string) (string, error) {
	if c == nil || c.http == nil {
		return "", ErrStoreRejected
	}
	if !validStoreGUID(id.GUID) || !validStorePod(id.Pod) || !storeFrontPattern.MatchString(id.StoreFront) {
		return "", ErrStoreExpired
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"https://init.itunes.apple.com/bag.xml?"+url.Values{"ix": {"6"}, "guid": {id.GUID}}.Encode(), nil)
	if err != nil {
		return "", ErrStoreRejected
	}
	persona := c.Persona
	if id.Persona.HardwareProfile.OSVersion != "" {
		persona = id.Persona
	}
	applyPersonaRouteHeaders(req, persona.Route)
	applyStoreConfiguratorHeaders(req, persona)
	req.Header.Set("Accept", "application/xml, text/xml, */*")
	req.Header.Set("X-Apple-Store-Front", id.StoreFront)

	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	raw, header, status, err := storeRead(&client, req)
	defer clear(raw)
	c.captureStoreCookies(req.URL, header)
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || header.Get("Retry-After") != "" {
		return "", c.storeHTTPFailure("balance_bag", status, header, ErrRateLimited)
	}
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", ErrStoreRejected
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(raw, &doc); err != nil || doc == nil {
		return "", ErrStoreRejected
	}
	val := plusText(doc[key])
	if val == "" {
		val = plusText(doc["loc-"+key])
	}
	if val == "" {
		return "", ErrStoreRejected
	}
	return rewriteStoreBalancePodHost(val, id.Pod), nil
}

// ReadAccountBalance fetches the live App Store accountSummary HTML page using
// an AppStore/3.0 User-Agent and extracts the verified account credit balance.
func (c *StoreClient) ReadAccountBalance(ctx context.Context, id StoreIdentity) (AccountBalanceResult, error) {
	if c == nil || c.http == nil {
		return AccountBalanceResult{}, ErrStoreRejected
	}
	if numericDSID(id.Secrets.DSID) == "" || id.Secrets.PasswordToken == "" ||
		!validStoreGUID(id.GUID) || !validStorePod(id.Pod) || !storeFrontPattern.MatchString(id.StoreFront) {
		return AccountBalanceResult{}, ErrStoreExpired
	}
	if err := ctx.Err(); err != nil {
		return AccountBalanceResult{}, err
	}

	endpoint := fallbackStoreBalanceURL(id.Pod)
	if bagURL, bagErr := c.bagValue(ctx, id, "accountSummary"); bagErr == nil {
		if parsed, parseErr := url.Parse(bagURL); parseErr == nil && validStoreBalanceURL(parsed) {
			endpoint = parsed.String()
		}
	} else if ctxErr := ctx.Err(); ctxErr != nil {
		return AccountBalanceResult{}, ctxErr
	}

	persona := c.Persona
	if id.Persona.HardwareProfile.OSVersion != "" {
		persona = id.Persona
	}
	currency := strings.ToUpper(strings.TrimSpace(id.Currency))
	if currency == "" {
		_, currency = StorefrontMarket(id.StoreFront)
	}

	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	currentURL := endpoint
	visited := make(map[string]bool, storeBalanceMaxRedirect+1)
	for redirects := 0; ; redirects++ {
		if err := ctx.Err(); err != nil {
			return AccountBalanceResult{}, err
		}
		parsedCurrent, parseErr := url.Parse(currentURL)
		if parseErr != nil || !validStoreBalanceURL(parsedCurrent) {
			return AccountBalanceResult{}, ErrStoreRejected
		}
		visited[parsedCurrent.String()] = true

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsedCurrent.String(), nil)
		if err != nil {
			return AccountBalanceResult{}, ErrStoreRejected
		}
		applyPersonaRouteHeaders(req, persona.Route)
		req.Header.Set("User-Agent", storeAppStoreUserAgent(persona))
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		if req.Header.Get("Accept-Language") == "" {
			_, defaultLang, _, _, _ := CountryLocaleDefaults(persona.Route.Region)
			req.Header.Set("Accept-Language", acceptLanguageHeader(persona.Route.Language, defaultLang))
		}
		req.Header.Set("X-Dsid", id.Secrets.DSID)
		req.Header.Set("iCloud-DSID", id.Secrets.DSID)
		req.Header.Set("X-Token", id.Secrets.PasswordToken)
		req.Header.Set("X-Apple-Store-Front", id.StoreFront)

		raw, header, status, err := storeRead(&client, req)
		c.captureStoreCookies(req.URL, header)

		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
			clear(raw)
			return AccountBalanceResult{}, c.storeHTTPFailure("account_balance", status, header, ErrRateLimited)
		}
		if err != nil {
			clear(raw)
			return AccountBalanceResult{}, err
		}
		if status == http.StatusMovedPermanently || status == http.StatusFound ||
			status == http.StatusSeeOther || status == http.StatusTemporaryRedirect ||
			status == http.StatusPermanentRedirect {
			loc := strings.TrimSpace(header.Get("Location"))
			clear(raw)
			if loc == "" {
				return AccountBalanceResult{}, ErrStoreRejected
			}
			next, nextErr := req.URL.Parse(loc)
			if nextErr != nil {
				return AccountBalanceResult{}, ErrStoreRejected
			}
			if isStoreLoginRedirect(next) {
				return AccountBalanceResult{}, ErrStoreExpired
			}
			if redirects >= storeBalanceMaxRedirect || !validStoreBalanceURL(next) || visited[next.String()] {
				return AccountBalanceResult{}, ErrStoreRejected
			}
			currentURL = next.String()
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMisdirectedRequest {
			riskBlocked := false
			if doc, ok := plusDocument(raw); ok && storeDocumentRiskBlocked(doc) {
				riskBlocked = true
			}
			clear(raw)
			if riskBlocked {
				return AccountBalanceResult{}, ErrRiskBlocked
			}
			return AccountBalanceResult{}, ErrStoreExpired
		}
		if status != http.StatusOK {
			clear(raw)
			return AccountBalanceResult{}, ErrStoreRejected
		}

		res, parseResErr := parseAccountSummaryBalanceResponseWithDSID(raw, header.Get("Content-Type"), id.AppleID, numericDSID(id.Secrets.DSID), currency)
		clear(raw)
		return res, parseResErr
	}
}

func sanitizeStoreCreditDisplay(raw, currency string) (string, bool) {
	clean := cleanStoreBalanceDisplay(raw)
	if clean == "" {
		return "", false
	}
	firstDigit, lastDigit := -1, -1
	for i := 0; i < len(clean); i++ {
		if clean[i] >= '0' && clean[i] <= '9' {
			if firstDigit == -1 {
				firstDigit = i
			}
			lastDigit = i
		}
	}
	if firstDigit == -1 || lastDigit == -1 {
		return "", false
	}
	prefix := strings.TrimSpace(clean[:firstDigit])
	suffix := strings.TrimSpace(clean[lastDigit+1:])
	// Reject bare numbers without currency symbol/code (e.g. card last-4 digits)
	// and malformed values with text on both sides of the amount.
	if (prefix == "" && suffix == "") || (prefix != "" && suffix != "") {
		return "", false
	}
	checkText := clean
	for _, p := range []string{"CN¥", "CN￥", "JP¥", "JP￥"} {
		if rest, ok := strings.CutPrefix(checkText, p); ok {
			checkText = "¥" + strings.TrimSpace(rest)
			break
		}
	}
	curr := strings.ToUpper(strings.TrimSpace(currency))
	if curr != "" && isValidGiftCardCurrency(curr) {
		if _, ok := giftCardMoney(checkText, curr); ok {
			return clean, true
		}
		return "", false
	}
	if _, ok := giftCardMoney(checkText, ""); ok {
		return clean, true
	}
	return "", false
}

func parseAccountSummaryBalanceResponse(raw []byte, contentType, expectedEmail, currency string) (AccountBalanceResult, error) {
	return parseAccountSummaryBalanceResponseWithDSID(raw, contentType, expectedEmail, "", currency)
}

func parseAccountSummaryBalanceResponseWithDSID(raw []byte, contentType, expectedEmail, expectedDSID, currency string) (AccountBalanceResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return AccountBalanceResult{Known: false}, nil
	}
	if doc, ok := plusDocument(trimmed); ok {
		if storeDocumentRiskBlocked(doc) {
			return AccountBalanceResult{}, ErrRiskBlocked
		}
		if storeDocumentExpired(doc) {
			return AccountBalanceResult{}, ErrStoreExpired
		}
		return AccountBalanceResult{Known: false}, nil
	}

	isStrictHTML := strings.Contains(strings.ToLower(contentType), "text/html")
	if !isStrictHTML && !isHTMLConfirmationBody(contentType, trimmed) {
		return AccountBalanceResult{Known: false}, nil
	}

	doc, err := html.Parse(bytes.NewReader(trimmed))
	if err != nil || doc == nil {
		return AccountBalanceResult{Known: false}, nil
	}

	var (
		accountInfoSection     *html.Node
		appleIDAccountSection  *html.Node
		hasLoginForm           bool
		sectionAddFundsCount   int
		hasOutsideAddFundsLink bool
		hasErrorNotice         bool
		hasLoadingPlaceholder  bool
		nodesVisited           int
		pageDSIDs              []string
		seenDSID               = make(map[string]bool)
	)
	if bytes.Contains(bytes.ToLower(trimmed), []byte("failuretype")) {
		hasErrorNotice = true
	}

	var inspectPage func(*html.Node, int, bool, bool)
	inspectPage = func(n *html.Node, depth int, inBalanceSection, inHidden bool) {
		nodesVisited++
		if nodesVisited > storeBalanceMaxNodes || depth > storeBalanceMaxDepth {
			return
		}
		nextInBalance := inBalanceSection
		nextInHidden := inHidden
		if n.Type == html.ElementNode {
			id := strings.TrimSpace(htmlAttr(n, "id"))
			classLower := strings.ToLower(htmlAttr(n, "class"))
			if isHiddenHTMLNode(n, classLower) {
				nextInHidden = true
			}
			if !nextInHidden {
				if id == "account-info-section" && accountInfoSection == nil {
					accountInfoSection = n
					nextInBalance = true
				} else if id == "apple-id-account" && appleIDAccountSection == nil {
					appleIDAccountSection = n
					nextInBalance = true
				}
			}

			switch n.Data {
			case "input":
				if strings.EqualFold(strings.TrimSpace(htmlAttr(n, "type")), "password") {
					hasLoginForm = true
				}
			case "form":
				actionLower := strings.ToLower(strings.TrimSpace(htmlAttr(n, "action")))
				nameLower := strings.ToLower(strings.TrimSpace(htmlAttr(n, "name")))
				idLower := strings.ToLower(id)
				if containsAnySubstring(actionLower, "/signin", "/sign-in", "/authenticate", "/login", "idmsa.apple.com") ||
					containsAnySubstring(idLower, "signin", "sign-in", "login") ||
					containsAnySubstring(nameLower, "signin", "login") ||
					containsAnySubstring(classLower, "signin-form", "login-form", "auth-form") {
					hasLoginForm = true
				}
			case "a":
				if !nextInHidden && strings.Contains(strings.ToLower(htmlAttr(n, "href")), "add-funds") {
					if nextInBalance {
						sectionAddFundsCount++
					} else {
						hasOutsideAddFundsLink = true
					}
				}
			case "script":
				var scriptText strings.Builder
				for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
					if ch.Type == html.TextNode {
						scriptText.WriteString(ch.Data)
					}
				}
				rawScript := scriptText.String()
				lowerScript := strings.ToLower(rawScript)
				if strings.Contains(lowerScript, "pagemetricsurl") || strings.Contains(lowerScript, "xp.apple.com") {
					for _, m := range storeBalanceMetricsDSIDPattern.FindAllStringSubmatch(rawScript, 8) {
						if len(m) > 1 && m[1] != "" && !seenDSID[m[1]] {
							seenDSID[m[1]] = true
							pageDSIDs = append(pageDSIDs, m[1])
						}
					}
				}
			}

			if !nextInHidden {
				if containsAnySubstring(classLower, "error", "alert") {
					hasErrorNotice = true
				}
				if strings.EqualFold(strings.TrimSpace(htmlAttr(n, "aria-busy")), "true") ||
					containsAnySubstring(classLower, "skeleton", "loading", "placeholder", "spinner") {
					hasLoadingPlaceholder = true
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			inspectPage(ch, depth+1, nextInBalance, nextInHidden)
		}
	}
	inspectPage(doc, 0, false, false)

	if nodesVisited > storeBalanceMaxNodes || hasLoginForm || accountInfoSection == nil {
		return AccountBalanceResult{Known: false}, nil
	}

	infoRows := collectAccountInfoRows(accountInfoSection)
	if len(infoRows) == 0 {
		return AccountBalanceResult{Known: false}, nil
	}

	// Strong cross-account guard:
	// 1) Prefer exact pageMetrics DSID verification when present in the Apple
	//    accountSummary page — accounts whose login alias differs from their
	//    primary Apple Account email still share the exact same numeric DSID.
	//    Any mismatched DSID is rejected immediately.
	// 2) Fall back to strict email matching in #account-info-section when no
	//    page DSID (or expectedDSID) is present.
	expectedDSID = numericDSID(expectedDSID)
	identityVerified := false
	if len(pageDSIDs) > 0 && expectedDSID != "" {
		for _, pageDSID := range pageDSIDs {
			if pageDSID != expectedDSID {
				return AccountBalanceResult{Known: false}, nil
			}
		}
		identityVerified = true
	} else {
		expectedEmail = strings.TrimSpace(expectedEmail)
		if !isLikelyEmail(expectedEmail) {
			return AccountBalanceResult{Known: false}, nil
		}
		matchedEmail := false
		for _, row := range infoRows {
			for _, email := range extractRowEmails(row) {
				if strings.EqualFold(email, expectedEmail) {
					matchedEmail = true
				} else {
					return AccountBalanceResult{Known: false}, nil
				}
			}
		}
		identityVerified = matchedEmail
	}
	if !identityVerified {
		return AccountBalanceResult{Known: false}, nil
	}

	// Collect candidate balance rows from #apple-id-account first (where live
	// Apple accountSummary pages render the Balance / Add Money subsection),
	// followed by #account-info-section for legacy layouts. Never scan
	// #purchase-history-section so historical order amounts are ignored.
	var balanceRows []*html.Node
	if appleIDAccountSection != nil {
		balanceRows = append(balanceRows, collectAccountInfoRows(appleIDAccountSection)...)
	}
	balanceRows = append(balanceRows, infoRows...)

	// Extract balance row: prioritize rows with an add-funds action link, then
	// rows whose label/aria-label matches multi-locale balance keywords.
	var (
		hasUnparseableBalanceRow bool
		anyAmountRowFound        bool
		fallbackBalance          string
		rowAddFundsCount         int
	)
	for _, row := range balanceRows {
		addFundsInRow := countRowAddFundsLinks(row)
		rowAddFundsCount += addFundsInRow
		rowHasAddFunds := addFundsInRow > 0
		rowHasBalanceLabel := rowMatchesBalanceLabel(row)
		if !rowHasAddFunds && !rowHasBalanceLabel {
			if _, ok := extractRowCreditDisplay(row, currency); ok {
				anyAmountRowFound = true
			}
			continue
		}
		if display, ok := extractRowCreditDisplay(row, currency); ok {
			anyAmountRowFound = true
			if rowHasAddFunds {
				return AccountBalanceResult{Display: display, Known: true}, nil
			}
			if fallbackBalance == "" {
				fallbackBalance = display
			}
			continue
		}
		if rowHasBalanceLabel {
			if rowHasNonEmptyInfo(row) {
				hasUnparseableBalanceRow = true
			}
			continue
		}
		// An add-funds row without a balance label can be Apple's zero-balance
		// top-up prompt (empty <div class="label"></div> + promotional text such
		// as "为 Apple ID 快速充值"). However, if the row has ANY visible label
		// (e.g., an unrecognized locale's balance label) or ANY digit anywhere in
		// the row text (e.g., an unrecognized currency or renamed info wrapper),
		// treat it as unparseable so a real balance is never overwritten with zero.
		if rowHasNonEmptyLabel(row) || rowContainsDigit(row) {
			hasUnparseableBalanceRow = true
		}
	}
	if fallbackBalance != "" {
		return AccountBalanceResult{Display: fallbackBalance, Known: true}, nil
	}

	// Omitted balance row (or verified label-less, digit-less top-up prompt row)
	// -> zero balance only when all strict guards hold:
	// 1) HTTP 200 text/html;
	// 2) #account-info-section exists and identity (DSID or email) matched above;
	// 3) at least one add-funds link exists inside the inspected balance rows,
	//    every add-funds link inside the balance sections was covered by a scanned
	//    .row, and NO add-funds link appeared in an uninspected outside section;
	// 4) no login form, error notice, loading placeholder, unparseable balance
	//    row, or other amount row was observed.
	allSectionAddFundsCovered := sectionAddFundsCount > 0 && rowAddFundsCount == sectionAddFundsCount
	if isStrictHTML && allSectionAddFundsCovered && !hasOutsideAddFundsLink && !hasErrorNotice && !hasLoadingPlaceholder && !hasUnparseableBalanceRow && !anyAmountRowFound {
		if zero := FormatStoreZeroBalance(currency); zero != "" {
			return AccountBalanceResult{Display: zero, Known: true}, nil
		}
	}
	return AccountBalanceResult{Known: false}, nil
}

func isHiddenHTMLNode(n *html.Node, classLower string) bool {
	if strings.EqualFold(strings.TrimSpace(htmlAttr(n, "aria-hidden")), "true") {
		return true
	}
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, "hidden") {
			return true
		}
	}
	for _, tok := range strings.Fields(classLower) {
		if tok == "hidden" || tok == "hide" || tok == "d-none" || tok == "sr-only" {
			return true
		}
	}
	styleLower := strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, htmlAttr(n, "style")))
	return strings.Contains(styleLower, "display:none") || strings.Contains(styleLower, "visibility:hidden")
}

func collectAccountInfoRows(section *html.Node) []*html.Node {
	if section == nil {
		return nil
	}
	var rows []*html.Node
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if depth > 32 || len(rows) >= 128 {
			return
		}
		if n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n != section && n.Type == html.ElementNode && nodeClass(n, "row") {
			rows = append(rows, n)
			return
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(section, 0)
	return rows
}

func findRowInfoNodes(row *html.Node) []*html.Node {
	var infos []*html.Node
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if depth > 16 || len(infos) >= 16 {
			return
		}
		if n != row && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n != row && n.Type == html.ElementNode && nodeClass(n, "info") {
			infos = append(infos, n)
			return
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(row, 0)
	return infos
}

func extractRowEmails(row *html.Node) []string {
	var emails []string
	seen := make(map[string]bool)
	addCandidate := func(raw string) {
		for _, tok := range strings.Fields(raw) {
			cleaned := strings.Trim(tok, "()[]<>,;:\"'")
			if strings.Contains(cleaned, "@") && isLikelyEmail(cleaned) {
				lower := strings.ToLower(cleaned)
				if !seen[lower] {
					seen[lower] = true
					emails = append(emails, cleaned)
				}
			}
		}
	}
	for _, info := range findRowInfoNodes(row) {
		foundSpanEmail := false
		var walkSpans func(*html.Node, int)
		walkSpans = func(n *html.Node, depth int) {
			if depth > 12 {
				return
			}
			if n != info && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
				return
			}
			if n.Type == html.ElementNode && n.Data == "span" {
				text := visibleBalanceText(n)
				if strings.Contains(text, "@") {
					before := len(emails)
					addCandidate(text)
					if len(emails) > before {
						foundSpanEmail = true
					}
				}
			}
			for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
				walkSpans(ch, depth+1)
			}
		}
		walkSpans(info, 0)
		if !foundSpanEmail {
			text := visibleBalanceText(info)
			if strings.Contains(text, "@") {
				addCandidate(text)
			}
		}
	}
	return emails
}

func countRowAddFundsLinks(row *html.Node) int {
	count := 0
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if depth > 16 || count >= 32 {
			return
		}
		if n != row && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n.Type == html.ElementNode && n.Data == "a" && strings.Contains(strings.ToLower(htmlAttr(n, "href")), "add-funds") {
			count++
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(row, 0)
	return count
}

func matchesBalanceKeyword(raw string) bool {
	text := strings.ToLower(strings.TrimSpace(raw))
	if text == "" {
		return false
	}
	// Exclude payment card labels such as "Credit Card".
	if strings.Contains(text, "credit card") {
		return false
	}
	for _, kw := range storeBalanceLabelKeywords {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

func rowMatchesBalanceLabel(row *html.Node) bool {
	matched := false
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if matched || depth > 16 {
			return
		}
		if n != row && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n.Type == html.ElementNode && n.Data == "label" {
			if matchesBalanceKeyword(htmlAttr(n, "aria-label")) || matchesBalanceKeyword(visibleBalanceText(n)) {
				matched = true
				return
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(row, 0)
	return matched
}

func visibleBalanceText(root *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if depth > 24 {
			return
		}
		if n != root && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(root, 0)
	return strings.TrimSpace(b.String())
}

func extractRowCreditDisplay(row *html.Node, currency string) (string, bool) {
	for _, info := range findRowInfoNodes(row) {
		var spanDisplay string
		var walkSpans func(*html.Node, int)
		walkSpans = func(n *html.Node, depth int) {
			if spanDisplay != "" || depth > 12 {
				return
			}
			if n != info && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
				return
			}
			if n.Type == html.ElementNode && n.Data == "span" {
				if clean, ok := sanitizeStoreCreditDisplay(visibleBalanceText(n), currency); ok {
					spanDisplay = clean
					return
				}
			}
			for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
				walkSpans(ch, depth+1)
			}
		}
		walkSpans(info, 0)
		if spanDisplay != "" {
			return spanDisplay, true
		}
		if clean, ok := sanitizeStoreCreditDisplay(visibleBalanceText(info), currency); ok {
			return clean, true
		}
	}
	return "", false
}

func rowHasNonEmptyInfo(row *html.Node) bool {
	for _, info := range findRowInfoNodes(row) {
		if visibleBalanceText(info) != "" {
			return true
		}
	}
	return false
}

func rowHasNonEmptyLabel(row *html.Node) bool {
	found := false
	var walk func(*html.Node, int)
	walk = func(n *html.Node, depth int) {
		if found || depth > 16 {
			return
		}
		if n != row && n.Type == html.ElementNode && isHiddenHTMLNode(n, strings.ToLower(htmlAttr(n, "class"))) {
			return
		}
		if n.Type == html.ElementNode {
			if n.Data == "label" {
				if strings.TrimSpace(htmlAttr(n, "aria-label")) != "" || visibleBalanceText(n) != "" {
					found = true
					return
				}
			} else if n != row && nodeClass(n, "label") {
				if visibleBalanceText(n) != "" {
					found = true
					return
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1)
		}
	}
	walk(row, 0)
	return found
}

func rowContainsDigit(row *html.Node) bool {
	for _, r := range visibleBalanceText(row) {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
