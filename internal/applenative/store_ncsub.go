package applenative

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync/atomic"

	"golang.org/x/net/html"
	"icloud-api/internal/domain"
)

const ncsubFinishPath = "/WebObjects/MZFinance.woa/wa/DirectAction/finishEditNCSub"

var ncsubAgent = personaSettingsUserAgent(domain.DevicePersona{})

func ncsubReadURL(raw string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.RawPath != "" {
		return nil
	}
	if _, err := url.ParseQuery(u.RawQuery); err != nil {
		return nil
	}
	if u.Path == "/WebObjects/MZFinance.woa/wa/presentOffers" {
		probe := *u
		probe.Path = "/WebObjects/MZFinance.woa/wa/DirectAction/manageNCSub"
		if ncsubURL(probe.String(), nil, "", "") != nil {
			return u
		}
		return nil
	}
	return ncsubURL(raw, nil, "", "")
}

func setNCSubHeaders(req *http.Request, identity StoreIdentity) {
	applyPersonaRouteHeaders(req, identity.Persona.Route)
	req.Header.Set("User-Agent", personaSettingsUserAgent(identity.Persona))
	req.Header.Set("Accept", "text/html, application/xhtml+xml")
	if identity.ADSID != "" {
		req.Header.Set("X-Apple-ADSID", identity.ADSID)
		if identity.StorageBuyToken != "" {
			token := []byte(identity.ADSID + ":" + identity.StorageBuyToken)
			req.Header.Set("X-Apple-GS-Token", base64.StdEncoding.EncodeToString(token))
			clear(token)
		}
	}
}

// Read-only routing can move between the Store front door and numbered pods.
// Apply credentials only after checking each target, including the initial URL.
func (c *StoreClient) ncsubReadRequest(ctx context.Context, identity StoreIdentity, endpoint string) ([]byte, *url.URL, error) {
	if identity.Persona.HardwareProfile.OSVersion == "" {
		identity.Persona = c.Persona
	}
	last := ncsubReadURL(endpoint)
	if last == nil {
		return nil, nil, ErrSubscriptionUnavailable
	}
	client := *c.http
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || ncsubReadURL(req.URL.String()) == nil {
			return http.ErrUseLastResponse
		}
		req.Header.Del("Referer")
		setNCSubHeaders(req, identity)
		last = req.URL
		return nil
	}
	reader := *c
	reader.http = &client
	body, err := reader.commerceRequest(ctx, identity, http.MethodGet, endpoint, "", nil)
	return body, last, err
}

func storeDocumentExpired(doc map[string]any) bool {
	status := strings.TrimSpace(storeValue(doc["status"]))
	code := strings.TrimSpace(storeValue(doc["failureType"]))
	return status == "401" || status == "403" || status == "421" || code == "2002" || code == "2034" || code == "5008"
}

func storeDocumentRiskBlocked(doc map[string]any) bool {
	return strings.TrimSpace(storeValue(doc["failureType"])) == "-22421" ||
		strings.TrimSpace(storeValue(doc["status"])) == "-22421"
}

func isHTMLConfirmationBody(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	lower := bytes.ToLower(body)
	return bytes.Contains(lower, []byte("<html")) ||
		bytes.Contains(lower, []byte("<!doctype html")) ||
		bytes.Contains(lower, []byte("<body"))
}

func ncsubURL(raw string, base *url.URL, finish, quota string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return nil
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	host := strings.ToLower(u.Hostname())
	pod := strings.TrimSuffix(strings.TrimPrefix(host, "p"), "-buy.itunes.apple.com")
	validHost := host == "buy.itunes.apple.com" || host == "p"+pod+"-buy.itunes.apple.com" && pod != "" && validStorePod(pod)
	if u.Scheme != "https" || !validHost || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return nil
	}
	if finish != "" {
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil || u.RawPath != "" || u.Path != ncsubFinishPath || len(query["quota"]) != 1 || query.Get("quota") != quota {
			return nil
		}
	} else if u.Path != "/WebObjects/MZFinance.woa/wa/DirectAction/manageNCSub" && u.Path != "/WebObjects/MZFinance.woa/wa/manageNCSub" {
		return nil
	}
	return u
}

func nodeAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}
func nodeClass(n *html.Node, name string) bool {
	for _, c := range strings.Fields(nodeAttr(n, "class")) {
		if c == name {
			return true
		}
	}
	return false
}
func ncsubText(n *html.Node) string {
	var b strings.Builder
	var visit func(*html.Node, int)
	visit = func(p *html.Node, depth int) {
		if depth > 48 || b.Len() >= 1024 || p.Type == html.ElementNode && (p.Data == "script" || p.Data == "style") {
			return
		}
		if p.Type == html.TextNode {
			text := p.Data
			if len(text) > 1024-b.Len() {
				text = text[:1024-b.Len()]
			}
			b.WriteString(text)
			b.WriteByte(' ')
		}
		for ch := p.FirstChild; ch != nil; ch = ch.NextSibling {
			visit(ch, depth+1)
		}
	}
	visit(n, 0)
	return strings.Join(strings.Fields(b.String()), " ")
}

func ncsubPlanDetails(n *html.Node) (price, expiration string) {
	var visit func(*html.Node, int, bool)
	visit = func(p *html.Node, depth int, details bool) {
		if depth > 12 || len(expiration) >= 1024 {
			return
		}
		details = details || nodeClass(p, "plan-details")
		if details && p.Type == html.ElementNode && p.Data == "li" {
			text := ncsubText(p)
			if price == "" {
				price = text
			} else if text != "" {
				if expiration != "" {
					expiration += " "
				}
				expiration += text
			}
			return
		}
		for child := p.FirstChild; child != nil; child = child.NextSibling {
			visit(child, depth+1, details)
		}
	}
	visit(n, 0, false)
	if len(expiration) > 1024 {
		expiration = expiration[:1024]
	}
	if expiration == "" {
		expiration = ncsubText(n)
	}
	return price, expiration
}

// Parsing keeps only a small plan summary; action URLs remain request-local.
func parseNCSub(raw []byte, base *url.URL) (ICloudSubscriptionInfo, error) {
	result := ICloudSubscriptionInfo{Protocol: "ncsub", Checked: true}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return result, ErrSubscriptionUnavailable
	}
	count, plans, nextRank := 0, 0, 0
	currentFound, nextFound := false, false
	currentQuota, nextQuota := "", ""
	currentConflict, nextConflict, actionConflict := false, false, false
	var walk func(*html.Node, int, bool)
	walk = func(n *html.Node, depth int, current bool) {
		count++
		if count > 12000 || depth > 64 {
			return
		}
		current = current || nodeClass(n, "plans-section") && nodeClass(n, "current")
		if n.Type == html.ElementNode && nodeClass(n, "plan") && plans < 10 {
			plans++
			quota, action := "", ""
			var fields func(*html.Node, int)
			fields = func(p *html.Node, d int) {
				if d > 12 {
					return
				}
				if p.Type == html.ElementNode && p.Data == "input" && nodeAttr(p, "type") == "hidden" {
					for _, q := range []string{"FREE", "6449562876"} {
						if u := ncsubURL(nodeAttr(p, "value"), base, "finish", q); u != nil {
							if quota != "" && quota != q {
								actionConflict = true
							}
							quota, action = q, u.String()
						}
					}
				}
				for ch := p.FirstChild; ch != nil; ch = ch.NextSibling {
					fields(ch, d+1)
				}
			}
			fields(n, 0)
			if quota != "" {
				if quota == "FREE" {
					result.ncsubFreeURL = action
				} else {
					result.ncsub50URL = action
				}
				if current || nodeClass(n, "current") {
					if currentFound && currentQuota != quota {
						currentConflict = true
					}
					currentQuota = quota
					currentFound = true
					result.Present = quota != "FREE"
					if result.Present {
						result.StorageAmount = "50 GB"
						result.DisplayName = "iCloud+ 50 GB"
						result.SubscriptionID = "ncsub-50gb"
						result.PaidPrice, result.ExpirationDate = ncsubPlanDetails(n)
					}
				}
				rank := 0
				if nodeClass(n, "selected") || nodeAttr(n, "aria-checked") == "true" {
					rank = 1
				}
				if nodeClass(n, "curr_auto_renew") {
					rank = 2
				}
				if rank > nextRank {
					nextRank = rank
					nextQuota = quota
					nextConflict = false
					nextFound = true
					if quota == "FREE" {
						result.NextRenewalTier = "free_5gb"
					} else {
						result.NextRenewalTier = "50gb"
					}
				} else if rank > 0 && rank == nextRank && nextQuota != quota {
					nextConflict = true
				}
				if quota == "FREE" {
					var warning func(*html.Node, int)
					warning = func(p *html.Node, d int) {
						if d > 12 {
							return
						}
						if nodeClass(p, "error") {
							if s := ncsubText(p); s != "" {
								result.DowngradeBlockedReason = s
							}
						}
						for ch := p.FirstChild; ch != nil; ch = ch.NextSibling {
							warning(ch, d+1)
						}
					}
					warning(n, 0)
					attention := nodeClass(n, "attention")
					for parent := n.Parent; parent != nil && !nodeClass(parent, "plans-section"); parent = parent.Parent {
						if nodeClass(parent, "plan-row") && nodeClass(parent, "attention") {
							attention = true
						}
					}
					if attention && result.DowngradeBlockedReason == "" {
						result.DowngradeBlockedReason = "当前用量超过免费方案容量，请先处理储存空间"
					}
				}
			}
		}
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch, depth+1, current)
		}
	}
	walk(doc, 0, false)
	if count > 12000 || !currentFound || !nextFound || currentConflict || nextConflict || actionConflict {
		return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
	}
	result.AutoRenewEnabled = result.Present && result.NextRenewalTier == "50gb"
	result.Cancellable = result.AutoRenewEnabled && result.ncsubFreeURL != "" && result.DowngradeBlockedReason == ""
	result.Resumable50GB = result.Present && !result.AutoRenewEnabled && result.ncsub50URL != ""
	return result, nil
}

func (c *StoreClient) readNCSub(ctx context.Context, identity StoreIdentity) (ICloudSubscriptionInfo, error) {
	base, _ := url.Parse("https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/presentOffers")
	appleID := identity.AppleID
	if appleID == "" {
		appleID = identity.Secrets.DSID
	}
	token := identity.MMEAuthToken
	if token == "" {
		token = identity.Secrets.PasswordToken
	}
	base.RawQuery = url.Values{"appleId": {appleID}, "dsid": {identity.Secrets.DSID}, "authToken": {token}}.Encode()
	raw, finalURL, err := c.ncsubReadRequest(ctx, identity, base.String())
	if err != nil {
		return ICloudSubscriptionInfo{}, err
	}
	z := html.NewTokenizer(bytes.NewReader(raw))
	var target *url.URL
	for {
		t := z.Next()
		if t == html.ErrorToken {
			break
		}
		if t == html.StartTagToken {
			tag := z.Token()
			if tag.Data == "a" {
				id, href := "", ""
				for _, a := range tag.Attr {
					if a.Key == "id" {
						id = a.Val
					}
					if a.Key == "href" {
						href = a.Val
					}
				}
				if id == "downgradeButton" {
					target = ncsubURL(href, finalURL, "", "")
					break
				}
			}
		}
	}
	if target == nil {
		plans, planErr := ParseStorefrontPlans(raw)
		clear(raw)
		if planErr == nil {
			for _, plan := range plans.Items {
				if plan.ID == Offer50GB && plan.Bytes == Bytes50GB && plan.SupportedForPurchase {
					return ICloudSubscriptionInfo{Checked: true, Protocol: "ncsub", NextRenewalTier: "free_5gb"}, nil
				}
			}
		}
		return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
	}
	clear(raw)
	raw, finalURL, err = c.ncsubReadRequest(ctx, identity, target.String())
	defer clear(raw)
	if err != nil {
		return ICloudSubscriptionInfo{}, err
	}
	return parseNCSub(raw, finalURL)
}

func (c *StoreClient) ReadICloudSubscription(ctx context.Context, identity StoreIdentity) (ICloudSubscriptionInfo, error) {
	sub, err := c.readSpeedySubscription(ctx, identity)
	if err == nil && sub.Present {
		return sub, nil
	}
	if err != nil {
		return sub, err
	}
	return c.readNCSub(ctx, identity)
}

func (c *StoreClient) ResumeICloudAutoRenew(ctx context.Context, identity StoreIdentity, sub ICloudSubscriptionInfo) error {
	if !sub.Checked || !sub.Present || sub.IsBundle || sub.AutoRenewEnabled || !sub.Resumable50GB || sub.Protocol != "ncsub" {
		return ErrPurchaseRejected
	}
	return c.changeNCSub(ctx, identity, sub.ncsub50URL, "6449562876")
}

// NCSub uses GET for a mutation. A fresh HTTP/1 connection prevents Transport's
// automatic replay of an idempotent GET on a reused connection.
func (c *StoreClient) changeNCSub(ctx context.Context, identity StoreIdentity, rawURL, quota string) error {
	if identity.Persona.HardwareProfile.OSVersion == "" {
		identity.Persona = c.Persona
	}
	u := ncsubURL(rawURL, nil, "finish", quota)
	if u == nil {
		return ErrPurchaseConfirmation
	}
	if c.BeforeWrite != nil {
		if err := c.BeforeWrite(ctx); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ErrPurchaseRejected
	}
	req.Header.Set("X-Dsid", identity.Secrets.DSID)
	req.Header.Set("iCloud-DSID", identity.Secrets.DSID)
	req.Header.Set("X-Apple-Store-Front", identity.StoreFront)
	req.Header.Set("X-Token", identity.Secrets.PasswordToken)
	setNCSubHeaders(req, identity)
	client := *c.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var sent atomic.Bool
	if tr, ok := client.Transport.(*http.Transport); ok {
		tr = tr.Clone()
		tr.DisableKeepAlives = true
		tr.ForceAttemptHTTP2 = false
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		tr.Protocols = new(http.Protocols)
		tr.Protocols.SetHTTP1(true)
		client.Transport = tr
		defer tr.CloseIdleConnections()
	} else if factory, ok := client.Transport.(interface{ NewSingleUseTransport() http.RoundTripper }); ok {
		single := factory.NewSingleUseTransport()
		if single == nil {
			sent.Store(true)
		} else {
			client.Transport = single
			if closer, ok := single.(interface{ CloseIdleConnections() }); ok {
				defer closer.CloseIdleConnections()
			}
			if !supportsSingleUseWriteTrace(single) {
				sent.Store(true)
			}
		}
	} else {
		sent.Store(true)
	}
	req.Close = true
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn:      func(httptrace.GotConnInfo) { sent.Store(true) },
		WroteHeaders: func() { sent.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) { sent.Store(true) },
	}))
	if c.BeforeTransmit != nil {
		if err := c.BeforeTransmit(ctx); err != nil {
			return err
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if sent.Load() {
			return ErrPurchaseUnconfirmed
		}
		return err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	defer clear(body)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable {
		return c.storeHTTPFailure("ncsub", resp.StatusCode, resp.Header, ErrRateLimited)
	}
	if readErr != nil || len(body) > 2<<20 || resp.StatusCode >= 500 || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return ErrPurchaseUnconfirmed
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusMisdirectedRequest {
		if doc, ok := plusDocument(body); ok && storeDocumentRiskBlocked(doc) {
			return ErrRiskBlocked
		}
		return ErrStoreExpired
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return ErrPurchaseRejected
	}
	trimmed := bytes.TrimSpace(body)
	if resp.StatusCode == http.StatusNoContent || len(trimmed) == 0 {
		return nil
	}
	doc, ok := plusDocument(trimmed)
	if !ok {
		if isHTMLConfirmationBody(resp.Header.Get("Content-Type"), trimmed) {
			return nil
		}
		return ErrPurchaseUnconfirmed
	}
	if storeDocumentRiskBlocked(doc) {
		return ErrRiskBlocked
	}
	if storeDocumentExpired(doc) {
		return ErrStoreExpired
	}
	if code := storeValue(doc["failureType"]); code != "" && code != "0" {
		return ErrPurchaseRejected
	}
	return nil
}

func supportsSingleUseWriteTrace(rt http.RoundTripper) bool {
	for rt != nil {
		wrapper, ok := rt.(TransportWrapper)
		if !ok {
			break
		}
		rt = wrapper.UnwrapTransport()
	}
	if _, ok := rt.(*http.Transport); ok {
		return true
	}
	_, ok := rt.(interface{ NewSingleUseTransport() http.RoundTripper })
	return ok
}
