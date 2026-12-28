package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
	"howett.net/plist"
)

var (
	ErrGiftCardInvalidCode             = errors.New("APPLE_GIFT_CARD_INVALID")
	ErrGiftCardAccountMismatch         = errors.New("APPLE_STORE_ACCOUNT_MISMATCH")
	ErrStoreRedeemRejected             = errors.New("APPLE_GIFT_CARD_REJECTED")
	ErrStoreRedeemConfirmationRequired = errors.New("APPLE_GIFT_CARD_CONFIRMATION_REQUIRED")
	ErrStoreRedeemUnconfirmed          = errors.New("APPLE_GIFT_CARD_RESULT_UNCONFIRMED")
	ErrStoreRedeemUnavailable          = errors.New("APPLE_GIFT_CARD_FAILED")

	giftCardCodePattern              = regexp.MustCompile(`^X[A-Z0-9]{15}$`)
	giftCardPrimaryBalanceJSONRegex  = regexp.MustCompile(`"(?:balanceDisplay|formattedBalance|creditBalance|totalCreditDisplay)"\s*:\s*"([^"\\]{1,64})"`)
	giftCardFallbackBalanceJSONRegex = regexp.MustCompile(`"creditDisplay"\s*:\s*"([^"\\]{1,64})"`)
	giftCardEmailJSONRegex           = regexp.MustCompile(`"(?i:appleId|accountEmail|email)"\s*:\s*"([^"]*)"`)
)

// GiftCardPrepareResult captures the validated redeem form target and account balance snapshot.
type GiftCardPrepareResult struct {
	LandingURL     string `json:"landing_url,omitempty"`
	SubmitURL      string `json:"submit_url"`
	AccountEmail   string `json:"account_email,omitempty"`
	BalanceDisplay string `json:"balance_display,omitempty"`
	Currency       string `json:"currency,omitempty"`
}

// GiftCardRedeemResult captures the strict classification of a single redeem submission.
type GiftCardRedeemResult struct {
	Outcome        string `json:"outcome"`
	CreditDisplay  string `json:"credit_display,omitempty"`
	BalanceDisplay string `json:"balance_display,omitempty"`
	Currency       string `json:"currency,omitempty"`
	ErrorNumber    string `json:"error_number,omitempty"`
}

// NormalizeGiftCardCode strips ASCII spaces, uppercases, and validates ^X[A-Z0-9]{15}$.
func NormalizeGiftCardCode(raw []byte) (string, error) {
	if len(raw) == 0 || len(raw) > 128 {
		return "", ErrGiftCardInvalidCode
	}
	var normalized [16]byte
	defer clear(normalized[:])
	n := 0
	for _, b := range raw {
		if b == ' ' {
			continue
		}
		if b >= 'a' && b <= 'z' {
			b -= 'a' - 'A'
		}
		if n == len(normalized) || !((b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')) {
			return "", ErrGiftCardInvalidCode
		}
		normalized[n] = b
		n++
	}
	if n != len(normalized) || normalized[0] != 'X' {
		return "", ErrGiftCardInvalidCode
	}
	return string(normalized[:]), nil
}

// ValidGiftCardCode checks whether code already matches ^X[A-Z0-9]{15}$.
func ValidGiftCardCode(code string) bool {
	return giftCardCodePattern.MatchString(code)
}

func validGiftCardBagURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" {
		return nil, false
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasPrefix(host, ".") {
		return nil, false
	}
	if host != "finance-app.itunes.apple.com" && !storeBuyHost(host) {
		return nil, false
	}
	if u.Path != "" && (strings.Contains(u.Path, "..") || strings.Contains(u.Path, `\`)) {
		return nil, false
	}
	return u, true
}

// ValidGiftCardSubmitURL validates that submitURL targets an allowed Apple Store
// finance/redeem HTTPS endpoint and path.
func ValidGiftCardSubmitURL(raw string) bool {
	u, ok := validGiftCardBagURL(raw)
	if !ok {
		return false
	}
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "..") || strings.Contains(u.Path, `\`) {
		return false
	}
	return u.Path == "/redeem" ||
		strings.HasPrefix(u.Path, "/redeem/") ||
		strings.HasPrefix(u.Path, "/WebObjects/MZFinance.woa/wa/")
}

func (c *StoreClient) validateGiftCardSession(identity StoreIdentity) error {
	if numericDSID(identity.Secrets.DSID) == "" || identity.Secrets.PasswordToken == "" ||
		!validStoreGUID(identity.GUID) || !validStorePod(identity.Pod) || !storeFrontPattern.MatchString(identity.StoreFront) {
		return ErrStoreExpired
	}
	return nil
}

func (c *StoreClient) loadGiftCardRedeemLandingURL(ctx context.Context, identity StoreIdentity) (string, error) {
	if _, ok := validGiftCardBagURL(c.redeemLandingPage); ok {
		return c.redeemLandingPage, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://init.itunes.apple.com/bag.xml?"+url.Values{"ix": {"6"}, "guid": {identity.GUID}}.Encode(), nil)
	if err != nil {
		return "", ErrStoreRejected
	}
	persona := c.Persona
	if identity.Persona.HardwareProfile.OSVersion != "" {
		persona = identity.Persona
	}
	applyPersonaRouteHeaders(req, persona.Route)
	applyStoreConfiguratorHeaders(req, persona)
	req.Header.Set("Accept", "application/xml, text/xml, */*")
	req.Header.Set("X-Apple-Store-Front", identity.StoreFront)

	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	raw, header, status, err := storeRead(&client, req)
	defer clear(raw)
	c.captureStoreCookies(req.URL, header)
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || header.Get("Retry-After") != "" {
		return "", c.storeHTTPFailure("redeem_bag", status, header, nil)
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
	landing := ""
	for _, key := range []string{"redeemLandingPage", "loc-redeemLandingPage", "redeemCodeLanding", "loc-redeemCodeLanding"} {
		if candidate := plusText(doc[key]); candidate != "" {
			landing = candidate
			break
		}
	}
	if _, ok := validGiftCardBagURL(landing); !ok {
		return "", ErrStoreRejected
	}
	c.redeemLandingPage = landing

	// Cache SAP bag fields when present and strictly validated (version 200 and buy host auth endpoint)
	// to avoid an extra bag.xml round-trip on submit.
	setup := plusText(doc["sign-sap-setup"])
	if setup == "" {
		setup = plusText(doc["loc-sign-sap-setup"])
	}
	cert := plusText(doc["sign-sap-setup-cert"])
	if cert == "" {
		cert = plusText(doc["loc-sign-sap-setup-cert"])
	}
	version := doc["sign-sap-version"]
	if version == nil || version == "" {
		version = doc["loc-sign-sap-version"]
	}
	versionOK := version == nil || version == "" || version == "200" || version == uint64(200) || version == int64(200)
	authVal, authPresent := doc["authenticateAccount"]
	if authVal == nil || authVal == "" {
		localized, present := doc["loc-authenticateAccount"]
		authPresent = authPresent || present
		authVal = localized
	}
	authEndpoint := storeLoginURL
	authOK := true
	if authPresent {
		rawAuth, isStr := authVal.(string)
		parsedAuth, parseErr := url.Parse(strings.TrimSpace(rawAuth))
		if !isStr || parseErr != nil || parsedAuth == nil || !validStoreAuthURL(rawAuth) || !storeBuyHost(strings.ToLower(parsedAuth.Hostname())) {
			authOK = false
		} else {
			authEndpoint = normalizeStoreAuthEndpoint(rawAuth)
		}
	}
	if versionOK && authOK && validStoreSAPURL(setup) && validStoreSAPURL(cert) && (c.sapBag == nil || c.sapBagGUID != identity.GUID) {
		c.sapBag = &StoreSAPBag{
			AuthEndpoint:   authEndpoint,
			SetupURL:       setup,
			CertificateURL: cert,
			Version:        200,
		}
		c.sapBagGUID = identity.GUID
	}
	return landing, nil
}

// PrepareGiftCardRedeem fetches the Store redeemLandingPage using the authenticated
// Store session and account-bound transport, validates the unique #redeemForm and
// #codeField elements, verifies any displayed account email, and returns a balance snapshot.
func (c *StoreClient) PrepareGiftCardRedeem(ctx context.Context, identity StoreIdentity) (GiftCardPrepareResult, error) {
	if err := c.validateGiftCardSession(identity); err != nil {
		return GiftCardPrepareResult{}, err
	}
	landingURL, err := c.loadGiftCardRedeemLandingURL(ctx, identity)
	if err != nil {
		return GiftCardPrepareResult{}, err
	}
	persona := c.Persona
	if identity.Persona.HardwareProfile.OSVersion != "" {
		persona = identity.Persona
	}
	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	currentURL := landingURL
	for redirects := 0; ; redirects++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, currentURL, nil)
		if err != nil {
			return GiftCardPrepareResult{}, ErrStoreRejected
		}
		applyPersonaRouteHeaders(req, persona.Route)
		applyStoreConfiguratorHeaders(req, persona)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("X-Dsid", identity.Secrets.DSID)
		req.Header.Set("iCloud-DSID", identity.Secrets.DSID)
		req.Header.Set("X-Token", identity.Secrets.PasswordToken)
		req.Header.Set("X-Apple-Store-Front", identity.StoreFront)

		raw, header, status, err := storeRead(&client, req)
		c.captureStoreCookies(req.URL, header)
		if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || header.Get("Retry-After") != "" {
			clear(raw)
			return GiftCardPrepareResult{}, c.storeHTTPFailure("redeem_landing", status, header, nil)
		}
		if err != nil {
			clear(raw)
			return GiftCardPrepareResult{}, err
		}
		if (status == 301 || status == 302 || status == 307 || status == 308) && header.Get("Location") != "" {
			next, parseErr := req.URL.Parse(header.Get("Location"))
			clear(raw)
			if parseErr != nil || redirects >= 3 {
				return GiftCardPrepareResult{}, ErrStoreRejected
			}
			if _, ok := validGiftCardBagURL(next.String()); !ok {
				return GiftCardPrepareResult{}, ErrStoreRejected
			}
			currentURL = next.String()
			continue
		}
		if status == http.StatusUnauthorized || status == http.StatusMisdirectedRequest {
			clear(raw)
			return GiftCardPrepareResult{}, ErrStoreExpired
		}
		if status == http.StatusForbidden {
			expired := false
			if doc, ok := plusDocument(raw); ok && storeDocumentExpired(doc) {
				expired = true
			}
			clear(raw)
			if expired {
				return GiftCardPrepareResult{}, ErrStoreExpired
			}
			return GiftCardPrepareResult{}, ErrStoreRejected
		}
		if status != http.StatusOK {
			clear(raw)
			return GiftCardPrepareResult{}, ErrStoreRejected
		}
		if doc, ok := plusDocument(raw); ok && storeDocumentExpired(doc) {
			clear(raw)
			return GiftCardPrepareResult{}, ErrStoreExpired
		}
		result, parseErr := parseGiftCardLandingHTML(raw, req.URL, identity.AppleID, identity.Currency)
		clear(raw)
		if parseErr != nil {
			return GiftCardPrepareResult{}, parseErr
		}
		result.LandingURL = req.URL.String()
		if _, ok := validGiftCardBagURL(result.LandingURL); ok {
			c.redeemLandingPage = result.LandingURL
		}
		if result.BalanceDisplay != "" {
			c.SetBalanceSnapshot(result.BalanceDisplay, true, time.Now().UTC())
		}
		return result, nil
	}
}

func parseGiftCardLandingHTML(raw []byte, pageURL *url.URL, expectedEmail, currency string) (GiftCardPrepareResult, error) {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return GiftCardPrepareResult{}, ErrStoreRejected
	}
	var redeemForms []*html.Node
	var detectedEmail string
	var primaryBalances []string
	var fallbackBalances []string
	expectedEmail = strings.TrimSpace(expectedEmail)
	mismatch := !isLikelyEmail(expectedEmail)
	checkEmail := func(raw string) {
		email := strings.TrimSpace(raw)
		if !strings.EqualFold(email, expectedEmail) {
			mismatch = true
			return
		}
		detectedEmail = email
	}

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			id := htmlAttr(n, "id")
			className := strings.ToLower(htmlAttr(n, "class"))
			if n.Data == "form" && id == "redeemForm" {
				redeemForms = append(redeemForms, n)
			}
			for _, attr := range n.Attr {
				switch attr.Key {
				case "data-apple-id", "data-account-email", "data-email":
					checkEmail(attr.Val)
				}
			}
			accountField := id == "accountEmail" || id == "appleId" || id == "account-email" ||
				strings.Contains(className, "account-email") || strings.Contains(className, "apple-id")
			if n.Data == "input" && (accountField || strings.EqualFold(htmlAttr(n, "name"), "appleId") ||
				strings.EqualFold(htmlAttr(n, "name"), "accountEmail")) {
				checkEmail(htmlAttr(n, "value"))
			} else if accountField {
				for _, token := range strings.Fields(nodeText(n)) {
					if strings.Contains(token, "@") {
						checkEmail(strings.Trim(token, "()[]<>,;:\"'"))
					}
				}
			}
			for _, attrName := range []string{"data-balance", "data-account-balance"} {
				if v := cleanStoreBalanceDisplay(htmlAttr(n, attrName)); v != "" {
					primaryBalances = append(primaryBalances, v)
				}
			}
			if v := cleanStoreBalanceDisplay(htmlAttr(n, "data-credit-display")); v != "" {
				fallbackBalances = append(fallbackBalances, v)
			}
			if id == "creditBalance" || id == "accountBalance" || id == "balance" || id == "storeBalance" ||
				strings.Contains(className, "credit-balance") || strings.Contains(className, "account-balance") || strings.Contains(className, "store-balance") {
				if v := cleanStoreBalanceDisplay(nodeText(n)); v != "" {
					primaryBalances = append(primaryBalances, v)
				}
			}
			if n.Data == "script" {
				text := nodeText(n)
				for _, m := range giftCardPrimaryBalanceJSONRegex.FindAllStringSubmatch(text, -1) {
					if v := cleanStoreBalanceDisplay(m[1]); v != "" {
						primaryBalances = append(primaryBalances, v)
					}
				}
				for _, m := range giftCardFallbackBalanceJSONRegex.FindAllStringSubmatch(text, -1) {
					if v := cleanStoreBalanceDisplay(m[1]); v != "" {
						fallbackBalances = append(fallbackBalances, v)
					}
				}
				for _, match := range giftCardEmailJSONRegex.FindAllStringSubmatch(text, -1) {
					checkEmail(match[1])
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	if len(redeemForms) != 1 {
		return GiftCardPrepareResult{}, ErrStoreRejected
	}
	form := redeemForms[0]
	rawSubmit := strings.TrimSpace(htmlAttr(form, "submit-url"))
	if rawSubmit == "" {
		rawSubmit = strings.TrimSpace(htmlAttr(form, "action"))
	}
	if rawSubmit == "" {
		return GiftCardPrepareResult{}, ErrStoreRejected
	}
	resolved, err := pageURL.Parse(rawSubmit)
	if err != nil || !ValidGiftCardSubmitURL(resolved.String()) {
		return GiftCardPrepareResult{}, ErrStoreRejected
	}

	// Verify unique #codeField inside #redeemForm.
	codeFieldCount := 0
	var countCodeFields func(*html.Node)
	countCodeFields = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "input" && htmlAttr(n, "id") == "codeField" {
			codeFieldCount++
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			countCodeFields(c)
		}
	}
	countCodeFields(form)
	if codeFieldCount != 1 {
		return GiftCardPrepareResult{}, ErrStoreRejected
	}

	if mismatch || detectedEmail == "" {
		return GiftCardPrepareResult{}, ErrGiftCardAccountMismatch
	}
	var detectedBalance string
	if primary, found, conflict := resolveGiftCardBalanceCandidates(primaryBalances, currency); found {
		if !conflict {
			detectedBalance = primary
		}
	} else if fallback, fbFound, fbConflict := resolveGiftCardBalanceCandidates(fallbackBalances, currency); fbFound && !fbConflict {
		detectedBalance = fallback
	}
	return GiftCardPrepareResult{
		SubmitURL:      resolved.String(),
		AccountEmail:   detectedEmail,
		BalanceDisplay: detectedBalance,
		Currency:       currency,
	}, nil
}

func resolveGiftCardBalanceCandidates(candidates []string, currency string) (display string, found bool, conflict bool) {
	var amount int64
	for _, raw := range candidates {
		cleaned := cleanStoreBalanceDisplay(raw)
		if cleaned == "" {
			continue
		}
		n, ok := giftCardMoney(cleaned, currency)
		if !ok {
			continue
		}
		if !found {
			display, amount, found = cleaned, n, true
			continue
		}
		if n != amount {
			return "", true, true
		}
	}
	return display, found, false
}

func htmlAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			visit(c)
		}
	}
	visit(n)
	return b.String()
}

func cleanGiftCardDisplay(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	clean := strings.Join(fields, " ")
	if len(clean) > 64 || strings.ContainsFunc(clean, unicode.IsControl) {
		return ""
	}
	return clean
}

func isLikelyEmail(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 5 || len(s) > 254 || strings.ContainsAny(s, " \t\r\n<>\"'") {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at != strings.LastIndexByte(s, '@') {
		return false
	}
	domainPart := s[at+1:]
	return len(domainPart) >= 3 && strings.Contains(domainPart, ".") && !strings.HasPrefix(domainPart, ".") && !strings.HasSuffix(domainPart, ".")
}

func giftCardRedeemBody(normalizedCode, guid string) ([]byte, error) {
	if !ValidGiftCardCode(normalizedCode) || !validStoreGUID(guid) {
		return nil, ErrGiftCardInvalidCode
	}
	var body bytes.Buffer
	body.WriteString(xml.Header)
	body.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
`)
	body.WriteString("<key>cameraRecognizedCode</key><false/>\n")
	body.WriteString("<key>code</key><string>" + normalizedCode + "</string>\n")
	body.WriteString("<key>guid</key><string>" + guid + "</string>\n")
	body.WriteString("<key>isRedeemAction</key><true/>\n")
	body.WriteString("</dict></plist>")
	return body.Bytes(), nil
}

// SubmitGiftCardRedeem sends a single non-retried, no-redirect POST to submitURL
// with SAP signing (when configured) and strictly classifies the upstream outcome.
// Ambiguous, timed-out, 5xx, or unparseable responses always return ErrStoreRedeemUnconfirmed.
func (c *StoreClient) SubmitGiftCardRedeem(ctx context.Context, identity StoreIdentity, submitURL, normalizedCode string) (GiftCardRedeemResult, error) {
	if !ValidGiftCardCode(normalizedCode) {
		return GiftCardRedeemResult{}, ErrGiftCardInvalidCode
	}
	if !ValidGiftCardSubmitURL(submitURL) {
		return GiftCardRedeemResult{}, ErrStoreRejected
	}
	if err := c.validateGiftCardSession(identity); err != nil {
		return GiftCardRedeemResult{}, err
	}
	body, err := giftCardRedeemBody(normalizedCode, identity.GUID)
	if err != nil {
		return GiftCardRedeemResult{}, err
	}
	defer clear(body)

	// Prepare SAP signature before any irreversible write is transmitted.
	if c.SAPSigner == nil {
		return GiftCardRedeemResult{}, ErrStoreRedeemUnavailable
	}
	if err := ctx.Err(); err != nil {
		return GiftCardRedeemResult{}, err
	}
	persona := c.Persona
	if identity.Persona.HardwareProfile.OSVersion != "" {
		persona = identity.Persona
	}
	if c.BeforeWrite != nil {
		if err := c.BeforeWrite(ctx); err != nil {
			return GiftCardRedeemResult{}, err
		}
	}
	if c.sapBag == nil || c.sapBagGUID != identity.GUID {
		bag, bagErr := loadStoreSAPBagWithPersona(ctx, c.http, identity.GUID, c.captureStoreCookies, persona)
		if bagErr != nil {
			return GiftCardRedeemResult{}, ErrStoreRedeemUnavailable
		}
		c.sapBag, c.sapBagGUID = &bag, identity.GUID
	}
	signClient := c
	if identity.Persona.HardwareProfile.OSVersion != "" {
		copied := *c
		copied.Persona = persona
		signClient = &copied
	}
	signature, signErr := signClient.signStoreSAP(ctx, identity.GUID, *c.sapBag, body)
	if signErr != nil || !validStoreSAPSignature(signature) {
		return GiftCardRedeemResult{}, ErrStoreRedeemUnavailable
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, submitURL, bytes.NewReader(body))
	if err != nil {
		return GiftCardRedeemResult{}, ErrStoreRejected
	}
	req.GetBody = nil
	applyPersonaRouteHeaders(req, persona.Route)
	applyStoreConfiguratorHeaders(req, persona)
	if c.AnisetteHeaders != nil {
		fresh, anisetteErr := c.AnisetteHeaders(ctx)
		if anisetteErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return GiftCardRedeemResult{}, ctxErr
			}
			return GiftCardRedeemResult{}, ErrStoreRedeemUnavailable
		}
		if !applyStoreAnisetteHeaders(req.Header, fresh) {
			return GiftCardRedeemResult{}, ErrStoreRedeemUnavailable
		}
	}
	if req.Header.Get("X-Mme-Device-Id") == "" && strings.TrimSpace(persona.DeviceID) != "" {
		req.Header.Set("X-Mme-Device-Id", strings.TrimSpace(persona.DeviceID))
	}
	refererURL := ""
	if parsedLanding, ok := validGiftCardBagURL(c.redeemLandingPage); ok {
		refererURL = parsedLanding.String()
		req.Header.Set("Origin", parsedLanding.Scheme+"://"+parsedLanding.Host)
	} else if parsedSubmit, ok := validGiftCardBagURL(submitURL); ok {
		origin := parsedSubmit.Scheme + "://" + parsedSubmit.Host
		refererURL = origin + "/"
		req.Header.Set("Origin", origin)
	}
	if refererURL != "" {
		req.Header.Set("Referer", refererURL)
	}
	req.Header.Set("Content-Type", "application/x-apple-plist")
	req.Header.Set("Accept", "application/x-apple-plist, application/json, */*")
	req.Header.Set("X-Dsid", identity.Secrets.DSID)
	req.Header.Set("iCloud-DSID", identity.Secrets.DSID)
	req.Header.Set("X-Token", identity.Secrets.PasswordToken)
	req.Header.Set("X-Apple-Store-Front", identity.StoreFront)
	if signature != "" {
		req.Header.Set("X-Apple-ActionSignature", signature)
	}

	// Zero retries and no automatic redirects.
	noRedirectClient := *c.http
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if err := ctx.Err(); err != nil {
		return GiftCardRedeemResult{}, err
	}
	if c.BeforeTransmit != nil {
		if err := c.BeforeTransmit(ctx); err != nil {
			return GiftCardRedeemResult{}, err
		}
	}
	raw, header, status, err := storeRead(&noRedirectClient, req)
	defer clear(raw)
	c.captureStoreCookies(req.URL, header)

	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		return GiftCardRedeemResult{Outcome: "unknown"}, c.storeHTTPFailure("redeem_submit", status, header, ErrStoreRedeemUnconfirmed)
	}
	if err != nil {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	if status == http.StatusUnauthorized || status == http.StatusMisdirectedRequest {
		return GiftCardRedeemResult{Outcome: "failed"}, ErrStoreExpired
	}
	if status == http.StatusForbidden {
		if doc, ok := plusDocument(raw); ok && storeDocumentExpired(doc) {
			return GiftCardRedeemResult{Outcome: "failed"}, ErrStoreExpired
		}
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	if status >= 500 || status == 0 || (status >= 300 && status < 400) {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	doc, ok := plusDocument(raw)
	if !ok {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	if storeDocumentExpired(doc) {
		return GiftCardRedeemResult{Outcome: "failed"}, ErrStoreExpired
	}
	if status != http.StatusOK {
		for _, block := range giftCardResultBlocks(doc) {
			if errNum := giftCardErrorNumber(block); errNum != "" {
				return GiftCardRedeemResult{Outcome: "rejected", ErrorNumber: errNum}, ErrStoreRedeemRejected
			}
		}
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	result, err := classifyGiftCardRedeemDocument(doc, identity.Currency)
	if err == nil {
		for _, block := range giftCardResultBlocks(doc) {
			for _, key := range []string{"appleId", "appleID", "accountEmail", "email"} {
				if v, ok := block[key]; ok && !strings.EqualFold(strings.TrimSpace(plusText(v)), strings.TrimSpace(identity.AppleID)) {
					return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
				}
			}
		}
		if result.Outcome == "completed" && result.BalanceDisplay != "" {
			c.SetBalanceSnapshot(result.BalanceDisplay, true, time.Now().UTC())
		}
	}
	return result, err
}

func classifyGiftCardRedeemDocument(doc map[string]any, defaultCurrency string) (GiftCardRedeemResult, error) {
	if doc == nil {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	blocks := giftCardResultBlocks(doc)
	for _, block := range blocks {
		if hasGiftCardConfirmationDialog(block) {
			return GiftCardRedeemResult{Outcome: "confirmation_required"}, ErrStoreRedeemConfirmationRequired
		}
	}
	for _, block := range blocks {
		if errNum := giftCardErrorNumber(block); errNum != "" {
			return GiftCardRedeemResult{Outcome: "rejected", ErrorNumber: errNum}, ErrStoreRedeemRejected
		}
	}
	for _, block := range blocks {
		if hasGiftCardSalables(block) {
			return GiftCardRedeemResult{Outcome: "rejected"}, ErrStoreRedeemRejected
		}
	}
	statusVal, hasStatus := giftCardStatusInt(doc["status"])
	if !hasStatus {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	if statusVal != 0 {
		return GiftCardRedeemResult{Outcome: "rejected", ErrorNumber: strconv.FormatInt(statusVal, 10)}, ErrStoreRedeemRejected
	}
	for _, block := range blocks[1:] {
		if rawStatus, exists := block["status"]; exists {
			subStatus, ok := giftCardStatusInt(rawStatus)
			if !ok {
				return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
			}
			if subStatus != 0 {
				return GiftCardRedeemResult{Outcome: "rejected", ErrorNumber: strconv.FormatInt(subStatus, 10)}, ErrStoreRedeemRejected
			}
		}
	}
	currency := strings.ToUpper(strings.TrimSpace(defaultCurrency))
	for _, block := range blocks {
		for _, key := range []string{"currency", "currencyCode"} {
			if v, ok := block[key]; ok {
				code := strings.ToUpper(strings.TrimSpace(plusText(v)))
				if code == "" || currency != "" && currency != code {
					return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
				}
				currency = code
			}
		}
	}
	if currency == "" {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	creditDisplay, credit, creditOK := giftCardMoneyField(blocks, currency, "creditDisplay", "credit", "amountDisplay", "amount", "redeemedAmount")
	balanceDisplay, _, balanceOK := giftCardMoneyField(blocks, currency, "balanceDisplay", "totalCreditDisplay", "balance", "totalCredit", "creditBalance", "formattedBalance")
	// A balance snapshot alone does not establish that the redemption added credit.
	if !creditOK || credit == 0 || !balanceOK {
		return GiftCardRedeemResult{Outcome: "unknown"}, ErrStoreRedeemUnconfirmed
	}
	return GiftCardRedeemResult{
		Outcome:        "completed",
		CreditDisplay:  creditDisplay,
		BalanceDisplay: balanceDisplay,
		Currency:       currency,
	}, nil
}

func hasGiftCardConfirmationDialog(doc map[string]any) bool {
	if v, ok := doc["confirmationRequired"].(bool); ok && v {
		return true
	}
	if v, ok := doc["requiresConfirmation"].(bool); ok && v {
		return true
	}
	for _, key := range []string{"dialog", "confirmationDialog"} {
		if dialog, ok := doc[key].(map[string]any); ok && len(dialog) > 0 {
			// If the response explicitly carries an errorNumber/failureType alongside an error dialog,
			// classify it as rejected unless confirmation buttons/actions are explicitly present.
			hasConfirmAction := dialog["okButtonAction"] != nil || dialog["defaultButton"] != nil ||
				dialog["cancelButtonString"] != nil || dialog["okButtonString"] != nil
			if giftCardErrorNumber(doc) == "" || hasConfirmAction {
				return true
			}
		}
	}
	return false
}

func sanitizeGiftCardErrorCode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "0" {
		return ""
	}
	if len(s) > 32 || strings.ContainsRune(s, '@') {
		return "upstream_error"
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		valid := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-'
		if !valid {
			return "upstream_error"
		}
	}
	return s
}

func giftCardErrorNumber(doc map[string]any) string {
	for _, key := range []string{"errorNumber", "failureType", "errorCode"} {
		if code := sanitizeGiftCardErrorCode(storeValue(doc[key])); code != "" {
			return code
		}
	}
	return ""
}

func hasGiftCardSalables(doc map[string]any) bool {
	raw, exists := doc["salables"]
	if !exists || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case string:
		return strings.TrimSpace(v) != ""
	default:
		return true
	}
}

func giftCardStatusInt(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case uint64:
		if v > 1<<62 {
			return 0, false
		}
		return int64(v), true
	case float64:
		if float64(int64(v)) != v {
			return 0, false
		}
		return int64(v), true
	case json.Number:
		n, err := v.Int64()
		return n, err == nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func giftCardResultBlocks(doc map[string]any) []map[string]any {
	blocks := []map[string]any{doc}
	for _, key := range []string{"account", "creditInfo", "balanceInfo", "result"} {
		if sub, ok := doc[key].(map[string]any); ok {
			blocks = append(blocks, sub)
		}
	}
	return blocks
}

func giftCardMoneyField(blocks []map[string]any, currency string, keys ...string) (string, int64, bool) {
	var display string
	var amount int64
	for _, block := range blocks {
		for _, key := range keys {
			raw, exists := block[key]
			if !exists {
				continue
			}
			text := cleanGiftCardDisplay(giftCardScalarText(raw))
			n, ok := giftCardMoney(text, currency)
			if !ok || display != "" && amount != n {
				return "", 0, false
			}
			if display == "" {
				display, amount = text, n
			}
		}
	}
	return display, amount, display != ""
}

var giftCardExactCurrencySymbol = map[string]string{
	"US$":  "USD",
	"HK$":  "HKD",
	"NT$":  "TWD",
	"MOP$": "MOP",
	"R$":   "BRL",
	"CA$":  "CAD",
	"C$":   "CAD",
	"A$":   "AUD",
	"AU$":  "AUD",
	"NZ$":  "NZD",
	"S$":   "SGD",
	"MX$":  "MXN",
	"€":    "EUR",
	"£":    "GBP",
	"₩":    "KRW",
	"₹":    "INR",
	"₺":    "TRY",
	"₱":    "PHP",
	"RM":   "MYR",
	"฿":    "THB",
	"₪":    "ILS",
	"zł":   "PLN",
	"Kč":   "CZK",
	"Ft":   "HUF",
	"lei":  "RON",
	"R":    "ZAR",
	"₽":    "RUB",
	"Rp":   "IDR",
	"₫":    "VND",
	"S/":   "PEN",
	"₡":    "CRC",
	"₴":    "UAH",
	"₸":    "KZT",
	"₦":    "NGN",
}

func normalizeGiftCardSpaces(text string) string {
	replaced := strings.NewReplacer(
		"\u00a0", " ",
		"\u202f", " ",
		"\u2009", " ",
		"\u2007", " ",
		"\u2008", " ",
	).Replace(text)
	return strings.Join(strings.Fields(strings.TrimSpace(replaced)), " ")
}

func giftCardUnitMatchesCurrency(unit, currency string) bool {
	switch unit {
	case "", currency:
		return true
	case "$":
		switch currency {
		case "USD", "CAD", "AUD", "NZD", "SGD", "HKD", "TWD", "MXN", "CLP", "COP", "ARS", "UYU", "DOP":
			return true
		default:
			return false
		}
	case "¥", "￥":
		return currency == "CNY" || currency == "JPY"
	case "円":
		return currency == "JPY"
	case "kr", "kr.":
		return currency == "SEK" || currency == "NOK" || currency == "DKK" || currency == "ISK"
	default:
		return giftCardExactCurrencySymbol[unit] == currency
	}
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func giftCardCurrencyMinorDigits(currency string) int {
	switch strings.ToUpper(strings.TrimSpace(currency)) {
	case "BIF", "CLP", "DJF", "GNF", "ISK", "JPY", "KMF", "KRW", "PYG", "RWF", "TWD", "UGX", "VND", "VUV", "XAF", "XOF", "XPF":
		return 0
	case "BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return 3
	default:
		return 2
	}
}

func isAllZeroGiftCardFraction(s string) bool {
	return s == "0" || s == "00"
}

func parseGiftCardGroupedInteger(intPart string, grpSep byte) (string, bool) {
	groups := strings.Split(intPart, string(grpSep))
	if len(groups) < 2 || len(groups[0]) < 1 || len(groups[0]) > 3 || !isAllASCIIDigits(groups[0]) {
		return "", false
	}
	var digits strings.Builder
	digits.WriteString(groups[0])
	for _, g := range groups[1:] {
		if len(g) != 3 || !isAllASCIIDigits(g) {
			return "", false
		}
		digits.WriteString(g)
	}
	if digits.Len() < 1 || digits.Len() > 14 {
		return "", false
	}
	return digits.String(), true
}

func parseGiftCardAmount(numPart string, maxFracDigits int) (int64, bool) {
	if numPart == "" || maxFracDigits < 0 || maxFracDigits > 3 {
		return 0, false
	}
	for i := 0; i < len(numPart); i++ {
		b := numPart[i]
		if (b < '0' || b > '9') && b != '.' && b != ',' {
			return 0, false
		}
	}
	dots := strings.Count(numPart, ".")
	commas := strings.Count(numPart, ",")
	if maxFracDigits == 0 {
		switch {
		case dots == 0 && commas == 0:
			if len(numPart) > 14 || !isAllASCIIDigits(numPart) {
				return 0, false
			}
			n, err := strconv.ParseInt(numPart+"000", 10, 64)
			return n, err == nil
		case dots > 0 && commas > 0:
			// Grouped zero-decimal amount with explicit all-zero fractional suffix
			// (e.g. "1,000.00", "1.000,00", "1,000.0").
			lastDot := strings.LastIndexByte(numPart, '.')
			lastComma := strings.LastIndexByte(numPart, ',')
			var decPos int
			var grpSep byte
			if lastDot > lastComma {
				if dots != 1 || lastComma >= lastDot {
					return 0, false
				}
				decPos, grpSep = lastDot, ','
			} else {
				if commas != 1 || lastDot >= lastComma {
					return 0, false
				}
				decPos, grpSep = lastComma, '.'
			}
			intPart := numPart[:decPos]
			fracPart := numPart[decPos+1:]
			if !isAllZeroGiftCardFraction(fracPart) {
				return 0, false
			}
			digits, ok := parseGiftCardGroupedInteger(intPart, grpSep)
			if !ok {
				return 0, false
			}
			n, err := strconv.ParseInt(digits+"000", 10, 64)
			return n, err == nil
		case (commas >= 1 && dots == 0) || (dots >= 1 && commas == 0):
			sep := byte(',')
			sepCount := commas
			if dots > 0 {
				sep = '.'
				sepCount = dots
			}
			if digits, ok := parseGiftCardGroupedInteger(numPart, sep); ok {
				n, err := strconv.ParseInt(digits+"000", 10, 64)
				return n, err == nil
			}
			// Also accept plain integer with 1..2 all-zero fractional digits
			// (e.g. "150.00", "150.0", "150,00") without allowing non-zero fractions
			// or malformed grouping.
			if sepCount == 1 {
				intPart, fracPart, ok := strings.Cut(numPart, string(sep))
				if ok && len(intPart) >= 1 && len(intPart) <= 14 && isAllASCIIDigits(intPart) && isAllZeroGiftCardFraction(fracPart) {
					n, err := strconv.ParseInt(intPart+"000", 10, 64)
					return n, err == nil
				}
			}
			return 0, false
		default:
			return 0, false
		}
	}
	switch {
	case dots == 0 && commas == 0:
		if len(numPart) > 14 || !isAllASCIIDigits(numPart) {
			return 0, false
		}
		n, err := strconv.ParseInt(numPart+"000", 10, 64)
		return n, err == nil
	case dots > 0 && commas > 0:
		// Unambiguous grouped amount: grouping and decimal separators differ,
		// decimal separator appears once at the end with 1..maxFracDigits fractional digits,
		// and every grouped integer segment after the leading 1-3 digits has exactly 3 digits.
		lastDot := strings.LastIndexByte(numPart, '.')
		lastComma := strings.LastIndexByte(numPart, ',')
		var decPos int
		var grpSep byte
		if lastDot > lastComma {
			if dots != 1 || lastComma >= lastDot {
				return 0, false
			}
			decPos, grpSep = lastDot, ','
		} else {
			if commas != 1 || lastDot >= lastComma {
				return 0, false
			}
			decPos, grpSep = lastComma, '.'
		}
		intPart := numPart[:decPos]
		fracPart := numPart[decPos+1:]
		if len(fracPart) < 1 || len(fracPart) > maxFracDigits || !isAllASCIIDigits(fracPart) {
			return 0, false
		}
		groups := strings.Split(intPart, string(grpSep))
		if len(groups) < 2 || len(groups[0]) < 1 || len(groups[0]) > 3 || !isAllASCIIDigits(groups[0]) {
			return 0, false
		}
		var digits strings.Builder
		digits.WriteString(groups[0])
		for _, g := range groups[1:] {
			if len(g) != 3 || !isAllASCIIDigits(g) {
				return 0, false
			}
			digits.WriteString(g)
		}
		if digits.Len() < 1 || digits.Len() > 14 {
			return 0, false
		}
		n, err := strconv.ParseInt(digits.String()+(fracPart + "000")[:3], 10, 64)
		return n, err == nil
	case dots == 1 && commas == 0, commas == 1 && dots == 0:
		// For 2-decimal currencies, reject ambiguous 3-digit tails such as "1,234" or "0.001".
		// For ISO-4217 3-decimal currencies (BHD/IQD/JOD/KWD/LYD/OMR/TND), allow 1..3 fractional digits.
		sep := byte('.')
		if commas == 1 {
			sep = ','
		}
		intPart, fracPart, ok := strings.Cut(numPart, string(sep))
		if !ok || len(intPart) < 1 || len(intPart) > 14 || !isAllASCIIDigits(intPart) ||
			len(fracPart) < 1 || len(fracPart) > maxFracDigits || !isAllASCIIDigits(fracPart) {
			return 0, false
		}
		n, err := strconv.ParseInt(intPart+(fracPart + "000")[:3], 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func isValidGiftCardCurrency(currency string) bool {
	return currency != "" && (knownStoreCurrency(currency) == currency || currency == "MOP")
}

// Compare decimal values exactly in thousandths (x1000) according to ISO-4217
// minor-unit precision, supporting unambiguous thousand grouping when grouping
// and decimal separators differ, without guessing ambiguous forms.
func giftCardMoney(text, currency string) (int64, bool) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency != "" && !isValidGiftCardCurrency(currency) {
		return 0, false
	}
	normalized := normalizeGiftCardSpaces(text)
	if normalized == "" || len(normalized) > 64 {
		return 0, false
	}
	firstDigit, lastDigit := -1, -1
	for i := 0; i < len(normalized); i++ {
		if normalized[i] >= '0' && normalized[i] <= '9' {
			if firstDigit == -1 {
				firstDigit = i
			}
			lastDigit = i
		}
	}
	if firstDigit == -1 || lastDigit == -1 {
		return 0, false
	}
	prefix := strings.TrimSpace(normalized[:firstDigit])
	numPart := normalized[firstDigit : lastDigit+1]
	suffix := strings.TrimSpace(normalized[lastDigit+1:])
	if prefix != "" && suffix != "" {
		return 0, false
	}
	unit := prefix + suffix
	if currency == "" {
		if unit == "" {
			return 0, false
		}
		if inferred, ok := giftCardExactCurrencySymbol[unit]; ok {
			return parseGiftCardAmount(numPart, giftCardCurrencyMinorDigits(inferred))
		}
		switch unit {
		case "$":
			return parseGiftCardAmount(numPart, 2)
		case "¥", "￥":
			if n, ok := parseGiftCardAmount(numPart, 2); ok {
				return n, true
			}
			return parseGiftCardAmount(numPart, 0)
		case "円":
			return parseGiftCardAmount(numPart, 0)
		case "kr", "kr.":
			if n, ok := parseGiftCardAmount(numPart, 2); ok {
				return n, true
			}
			return parseGiftCardAmount(numPart, 0)
		default:
			if isValidGiftCardCurrency(unit) {
				return parseGiftCardAmount(numPart, giftCardCurrencyMinorDigits(unit))
			}
			return 0, false
		}
	}
	if !giftCardUnitMatchesCurrency(unit, currency) {
		return 0, false
	}
	return parseGiftCardAmount(numPart, giftCardCurrencyMinorDigits(currency))
}

func giftCardScalarText(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}
