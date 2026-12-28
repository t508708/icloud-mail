package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/net/html"
	"howett.net/plist"
)

const (
	subscriptionBase        = "https://speedysub.itunes.apple.com/subscription/v3/manage/"
	defaultStoreAppExtVrsID = "843583569"
	defaultStoreAppAdamID   = "1581031638"
)

type storePurchaseAppInfo struct {
	AppAdamID   string
	AppExtVrsID string
}

type storePurchaseAppContextKey struct{}

// WithStorePurchaseAppInfo binds dynamically parsed appAdamId / appExtVrsId for
// SubmitICloudPurchase so requests avoid hardcoded fallback constants when known.
func WithStorePurchaseAppInfo(ctx context.Context, appAdamID, appExtVrsID string) context.Context {
	return context.WithValue(ctx, storePurchaseAppContextKey{}, storePurchaseAppInfo{
		AppAdamID:   strings.TrimSpace(appAdamID),
		AppExtVrsID: strings.TrimSpace(appExtVrsID),
	})
}

var (
	storeNumericIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	storeAppAdamIDRegex   = regexp.MustCompile(`(?:["']appAdamId["']\s*[:=]\s*["']?|appAdamId=)([0-9]{1,20})`)
	storeAppExtVrsIDRegex = regexp.MustCompile(`(?:["'](?:appExtVrsId|externalVersionId|softwareVersionExternalIdentifier)["']\s*[:=]\s*["']?|appExtVrsId=)([0-9]{1,20})`)
)

func validStoreNumericID(v string) bool {
	return storeNumericIDPattern.MatchString(strings.TrimSpace(v))
}

func (c *StoreClient) captureStorePurchaseAppIDs(raw []byte) {
	if c == nil || len(raw) == 0 {
		return
	}
	if doc, ok := plusDocument(raw); ok {
		if id := strings.TrimSpace(storeValue(subscriptionField(doc, "appAdamId"))); validStoreNumericID(id) {
			c.lastAppAdamID = id
		}
		for _, key := range []string{"appExtVrsId", "externalVersionId", "softwareVersionExternalIdentifier"} {
			if id := strings.TrimSpace(storeValue(subscriptionField(doc, key))); validStoreNumericID(id) {
				c.lastAppExtVrsID = id
				break
			}
		}
		return
	}
	if m := storeAppAdamIDRegex.FindSubmatch(raw); len(m) == 2 && validStoreNumericID(string(m[1])) {
		c.lastAppAdamID = string(m[1])
	}
	if m := storeAppExtVrsIDRegex.FindSubmatch(raw); len(m) == 2 && validStoreNumericID(string(m[1])) {
		c.lastAppExtVrsID = string(m[1])
	}
}

func (c *StoreClient) resolveStorePurchaseAppIDs(ctx context.Context) (appAdamID, appExtVrsID string) {
	if ctx != nil {
		if info, ok := ctx.Value(storePurchaseAppContextKey{}).(storePurchaseAppInfo); ok {
			if validStoreNumericID(info.AppAdamID) {
				appAdamID = info.AppAdamID
			}
			if validStoreNumericID(info.AppExtVrsID) {
				appExtVrsID = info.AppExtVrsID
			}
		}
	}
	if appAdamID == "" && c != nil && validStoreNumericID(c.lastAppAdamID) {
		appAdamID = c.lastAppAdamID
	}
	if appExtVrsID == "" && c != nil && validStoreNumericID(c.lastAppExtVrsID) {
		appExtVrsID = c.lastAppExtVrsID
	}
	if appAdamID == "" {
		appAdamID = defaultStoreAppAdamID
	}
	if appExtVrsID == "" {
		appExtVrsID = defaultStoreAppExtVrsID
	}
	return appAdamID, appExtVrsID
}

var (
	ErrPurchaseTerms           = errors.New("APPLE_PURCHASE_TERMS_REQUIRED")
	ErrPurchaseConfirmation    = errors.New("APPLE_PURCHASE_CONFIRMATION_REQUIRED")
	ErrPurchaseRejected        = errors.New("APPLE_PURCHASE_REJECTED")
	ErrPurchaseUnconfirmed     = errors.New("APPLE_PURCHASE_RESULT_UNCONFIRMED")
	ErrSubscriptionUnavailable = errors.New("APPLE_SUBSCRIPTION_UNAVAILABLE")
	ErrInsufficientBalance     = errors.New("APPLE_INSUFFICIENT_BALANCE")
	ErrPaymentRequired         = errors.New("APPLE_PAYMENT_METHOD_REQUIRED")
	ErrFamilyBillingRestricted = errors.New("APPLE_FAMILY_BILLING_RESTRICTED")
	subscriptionIDPattern      = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
)

type ICloudSubscriptionInfo struct {
	Checked                bool   `json:"checked"`
	Present                bool   `json:"present"`
	SubscriptionID         string `json:"subscription_id"`
	StorageAmount          string `json:"storage_amount"`
	StorageUsage           string `json:"storage_usage"`
	DisplayName            string `json:"display_name"`
	PaidPrice              string `json:"paid_price"`
	PriceMinor             int64  `json:"price_minor"`
	PriceKnown             bool   `json:"price_known"`
	Currency               string `json:"currency"`
	AutoRenewKnown         bool   `json:"auto_renew_known"`
	AutoRenewEnabled       bool   `json:"auto_renew_enabled"`
	IsBundle               bool   `json:"is_bundle"`
	Cancellable            bool   `json:"cancellable"`
	ExpirationDate         string `json:"expiration_date,omitempty"`
	Protocol               string `json:"protocol,omitempty"`
	NextRenewalTier        string `json:"next_renewal_tier,omitempty"`
	Resumable50GB          bool   `json:"resumable_50gb"`
	DowngradeBlockedReason string `json:"downgrade_blocked_reason,omitempty"`
	ncsubFreeURL           string
	ncsub50URL             string
	Error                  string `json:"error,omitempty"`
}

func (s ICloudSubscriptionInfo) StorageBytes() uint64 {
	if !s.Checked || !s.Present {
		return 0
	}
	switch strings.ToUpper(strings.TrimSpace(s.StorageAmount)) {
	case "50GB", "50 GB":
		return Bytes50GB
	case "200GB", "200 GB":
		return Bytes200GB
	case "2TB", "2 TB":
		return Bytes2TB
	default:
		return 0
	}
}

func (s ICloudSubscriptionInfo) Matches50GB(currency string) bool {
	return s.StorageBytes() == Bytes50GB && (currency == "" || s.Currency == "" || s.Currency == currency)
}

// A localized paidPrice string is display text. Only explicit minor units
// and currency codes from the current subscription can identify a quote.
func (s *ICloudSubscriptionInfo) readPlanFields(current, plan map[string]any) error {
	if id, exists := plan["subscriptionId"]; exists && storeValue(id) != s.SubscriptionID {
		plan = nil
	}
	if s.StorageAmount == "" {
		s.StorageAmount = shortStoreText(plan["storageAmount"])
	}
	size := s.StorageBytes()
	for _, source := range []map[string]any{current, plan} {
		for _, key := range []string{"priceMinor", "priceInMinorUnits", "paidPriceMinor"} {
			if value, exists := source[key]; exists {
				price, err := strconv.ParseUint(storeValue(value), 10, 63)
				if err != nil || s.PriceKnown && s.PriceMinor != int64(price) {
					return ErrSubscriptionUnavailable
				}
				s.PriceMinor, s.PriceKnown = int64(price), true
			}
		}
		for _, key := range []string{"currency", "currencyCode"} {
			if value, exists := source[key]; exists {
				code := strings.ToUpper(plusText(value))
				if code == "" || knownStoreCurrency(code) != code || s.Currency != "" && s.Currency != code {
					return ErrSubscriptionUnavailable
				}
				s.Currency = code
			}
		}
		for _, key := range []string{"storagePlanInBytes", "storageBytes", "capacityBytes", "offerName"} {
			value, exists := source[key]
			if !exists {
				continue
			}
			var n uint64
			if key == "offerName" {
				n = StorageOfferBytes(plusText(value))
			} else {
				var err error
				n, err = strconv.ParseUint(storeValue(value), 10, 64)
				if err != nil {
					return ErrSubscriptionUnavailable
				}
			}
			if n == 0 || size != 0 && size != n {
				return ErrSubscriptionUnavailable
			}
			size = n
		}
	}
	if s.StorageAmount == "" {
		switch size {
		case Bytes50GB:
			s.StorageAmount = "50 GB"
		case Bytes200GB:
			s.StorageAmount = "200 GB"
		case Bytes2TB:
			s.StorageAmount = "2 TB"
		}
	}
	return nil
}

func (c *StoreClient) commerceRequest(ctx context.Context, identity StoreIdentity, method, endpoint, contentType string, body []byte) ([]byte, error) {
	return c.commerceRequestWithHeaders(ctx, identity, method, endpoint, contentType, body, nil)
}

func (c *StoreClient) commerceRequestWithHeaders(ctx context.Context, identity StoreIdentity, method, endpoint, contentType string, body []byte, extraHeaders http.Header) ([]byte, error) {
	if numericDSID(identity.Secrets.DSID) == "" || identity.Secrets.PasswordToken == "" ||
		!validStoreGUID(identity.GUID) || !validStorePod(identity.Pod) || !storeFrontPattern.MatchString(identity.StoreFront) {
		return nil, ErrStoreExpired
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, ErrStoreRejected
	}
	if method == http.MethodPost {
		req.GetBody = nil
	}
	persona := c.Persona
	if identity.Persona.HardwareProfile.OSVersion != "" {
		persona = identity.Persona
	}
	identity.Persona = persona
	applyPersonaRouteHeaders(req, persona.Route)
	applyStoreConfiguratorHeaders(req, persona)
	req.Header.Set("Accept", "application/json, application/x-apple-plist, text/html")
	req.Header.Set("X-Dsid", identity.Secrets.DSID)
	req.Header.Set("iCloud-DSID", identity.Secrets.DSID)
	req.Header.Set("X-Apple-Store-Front", identity.StoreFront)
	req.Header.Set("X-Token", identity.Secrets.PasswordToken)
	for key, values := range extraHeaders {
		for _, val := range values {
			req.Header.Set(key, val)
		}
	}
	ncsub := ncsubReadURL(endpoint) != nil
	expiredError := ErrStoreExpired
	if ncsub {
		setNCSubHeaders(req, identity)
		if identity.MMEAuthToken != "" {
			expiredError = ErrNativeSessionExpired
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	isPurchase := method == http.MethodPost && req.URL.Path == storeBuyPath
	var sent atomic.Bool
	if isPurchase {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		_, standard := c.http.Transport.(*http.Transport)
		if standard || c.PurchaseWriteTracing {
			// A dial or TLS failure before acquiring a connection has no purchase side effect.
			// Once GotConn/WroteHeaders/WroteRequest fires, any transport error enters reconciliation.
			req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
				GotConn:      func(httptrace.GotConnInfo) { sent.Store(true) },
				WroteHeaders: func() { sent.Store(true) },
				WroteRequest: func(httptrace.WroteRequestInfo) { sent.Store(true) },
			}))
		} else {
			sent.Store(true)
		}
	}
	raw, header, status, err := storeRead(c.http, req)
	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		clear(raw)
		if isPurchase {
			return nil, c.storeHTTPFailure("buy_product", status, header, ErrPurchaseUnconfirmed)
		}
		return nil, c.storeHTTPFailure("commerce", status, header, nil)
	}
	if err == nil && status == http.StatusOK {
		if doc, ok := plusDocument(raw); ok {
			if storeDocumentRiskBlocked(doc) {
				clear(raw)
				return nil, ErrRiskBlocked
			}
			if storeDocumentExpired(doc) {
				clear(raw)
				return nil, expiredError
			}
		}
	}
	if err != nil || (status != http.StatusOK && status != http.StatusNoContent) {
		expired := status == http.StatusUnauthorized || status == http.StatusMisdirectedRequest
		riskBlocked := false
		var failureType string
		doc, hasDoc := plusDocument(raw)
		if hasDoc {
			if storeDocumentRiskBlocked(doc) {
				riskBlocked = true
			}
			if status == http.StatusForbidden {
				// Store code 2002 means BadPasswordToken; an empty or HTML 403 can come from the edge.
				expired = storeDocumentExpired(doc)
			}
			failureType = safeStoreFailureType(storeValue(doc["failureType"]))
		}
		clear(raw)
		if riskBlocked {
			return nil, ErrRiskBlocked
		}
		if expired {
			return nil, expiredError
		}
		if isPurchase {
			if status/100 == 4 && status != http.StatusRequestTimeout {
				if hasDoc {
					if failureType == "3038" {
						version := storeValue(uniqueStoreField(doc, "latestTermsVersionId", "termsId"))
						if termsIDPattern.MatchString(version) {
							return nil, &PurchaseTermsError{Version: version}
						}
						return nil, ErrPurchaseTerms
					}
					classified := storePurchaseRejection(doc)
					var classifiedUpstream *StoreUpstreamError
					if errors.As(classified, &classifiedUpstream) && classifiedUpstream != nil {
						classifiedUpstream.Stage = "buy_product"
						classifiedUpstream.HTTPStatus = status
						classifiedUpstream.OriginatingSystem = storeOriginatingSystem(header)
						classifiedUpstream.Transport = c.TransportName
						return nil, classifiedUpstream
					}
					if classified != nil && !errors.Is(classified, ErrPurchaseRejected) {
						msgKind := "purchase_rejected"
						switch {
						case errors.Is(classified, ErrPaymentRequired):
							msgKind = "payment_required"
						case errors.Is(classified, ErrInsufficientBalance):
							msgKind = "insufficient_balance"
						case errors.Is(classified, ErrFamilyBillingRestricted):
							msgKind = "family_billing_restricted"
						}
						return nil, &StoreUpstreamError{
							Stage:             "buy_product",
							HTTPStatus:        status,
							OriginatingSystem: storeOriginatingSystem(header),
							Transport:         c.TransportName,
							FailureType:       failureType,
							MessageKind:       msgKind,
							Err:               classified,
						}
					}
				}
				return nil, &StoreUpstreamError{
					Stage:             "buy_product",
					HTTPStatus:        status,
					OriginatingSystem: storeOriginatingSystem(header),
					Transport:         c.TransportName,
					FailureType:       failureType,
					MessageKind:       "purchase_rejected",
					Err:               ErrPurchaseRejected,
				}
			}
			if status != 0 || sent.Load() {
				return nil, ErrPurchaseUnconfirmed
			}
		}
		if err != nil {
			return nil, err
		}
		if status/100 == 4 && status != http.StatusRequestTimeout {
			return nil, &StoreUpstreamError{
				Stage:             "commerce",
				HTTPStatus:        status,
				OriginatingSystem: storeOriginatingSystem(header),
				Transport:         c.TransportName,
				FailureType:       failureType,
				MessageKind:       "store_rejected",
				Err:               ErrStoreRejected,
			}
		}
		return nil, ErrStoreRejected
	}
	c.captureStorePurchaseAppIDs(raw)
	return raw, nil
}

func uniqueStoreField(value any, keys ...string) any {
	var result any
	count := 0
	var visit func(any, int)
	visit = func(value any, depth int) {
		if depth > 12 {
			count = 2
		}
		if count > 1 {
			return
		}
		switch node := value.(type) {
		case map[string]any:
			for name, child := range node {
				if slices.Contains(keys, name) {
					result = child
					count++
				} else {
					visit(child, depth+1)
				}
			}
		case []any:
			for _, child := range node {
				visit(child, depth+1)
			}
		}
	}
	visit(value, 0)
	if count != 1 {
		return nil
	}
	return result
}

func storeValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case int64:
		return strconv.FormatInt(v, 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case int:
		return strconv.Itoa(v)
	case float64:
		if !math.IsInf(v, 0) && !math.IsNaN(v) && math.Trunc(v) == v {
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return ""
	default:
		return ""
	}
}

// Subscription responses repeat fields in historical and renewal plans.
// Prefer the current object, then traverse children in a stable order.
func subscriptionField(value any, key string) any {
	var find func(any, int) (any, bool)
	find = func(value any, depth int) (any, bool) {
		if depth > 12 {
			return nil, false
		}
		switch node := value.(type) {
		case map[string]any:
			if result, exists := node[key]; exists {
				return result, true
			}
			keys := make([]string, 0, len(node))
			for name := range node {
				keys = append(keys, name)
			}
			sort.Strings(keys)
			for _, name := range keys {
				if strings.EqualFold(name, key) {
					return node[name], true
				}
			}
			for _, name := range keys {
				if result, exists := find(node[name], depth+1); exists {
					return result, true
				}
			}
		case []any:
			for _, child := range node {
				if result, exists := find(child, depth+1); exists {
					return result, true
				}
			}
		}
		return nil, false
	}
	result, _ := find(value, 0)
	return result
}

func subscriptionDocumentOK(doc map[string]any) bool {
	for _, key := range []string{"status", "failureType", "errorCode"} {
		if value := doc[key]; value != nil && value != "" && storeValue(value) != "0" {
			return false
		}
	}
	return doc["error"] == nil || doc["error"] == "" || doc["error"] == false
}

func shortStoreText(value any) string {
	if s := plusText(value); len(s) <= 128 && !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return ""
}

func subscriptionResult(doc map[string]any) (map[string]any, bool) {
	if !subscriptionDocumentOK(doc) {
		return nil, false
	}
	if value, exists := doc["result"]; exists {
		result := plusMap(value)
		return result, result != nil && subscriptionDocumentOK(result)
	}
	return doc, true
}

func (c *StoreClient) readSpeedySubscription(ctx context.Context, identity StoreIdentity) (ICloudSubscriptionInfo, error) {
	raw, err := c.commerceRequest(ctx, identity, http.MethodGet, subscriptionBase+"list", "", nil)
	defer clear(raw)
	if err != nil {
		return ICloudSubscriptionInfo{}, err
	}
	doc, ok := plusDocument(raw)
	current, valid := subscriptionResult(doc)
	if !ok || !valid {
		return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
	}
	activeValue := current["active"]
	if activeValue == nil {
		return ICloudSubscriptionInfo{Checked: true}, nil
	}
	active, ok := activeValue.([]any)
	if !ok {
		return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
	}
	id, selectedRank := "", 0
	for _, entry := range active {
		if plusMap(entry) == nil {
			return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
		}
		rank := subscriptionRank(entry)
		if rank == 0 || rank <= selectedRank {
			continue
		}
		next := storeValue(plusMap(entry)["subscriptionId"])
		if !subscriptionIDPattern.MatchString(next) {
			return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
		}
		id, selectedRank = next, rank
	}
	if id == "" {
		return ICloudSubscriptionInfo{Checked: true}, nil
	}
	detail, err := c.commerceRequest(ctx, identity, http.MethodGet, subscriptionBase+"detail?subscriptionId="+url.QueryEscape(id), "", nil)
	defer clear(detail)
	if err != nil {
		return ICloudSubscriptionInfo{}, err
	}
	doc, ok = plusDocument(detail)
	current, valid = subscriptionResult(doc)
	bundle := selectedRank == 1
	if got, exists := current["subscriptionId"]; !ok || !valid || exists && storeValue(got) != id {
		return ICloudSubscriptionInfo{}, ErrSubscriptionUnavailable
	}
	renew, known := current["isAutoRenewEnabled"].(bool)
	plan := plusMap(current["latestPlan"])
	sub := ICloudSubscriptionInfo{
		Checked: true, Present: true, Protocol: "speedysub", SubscriptionID: id,
		AutoRenewKnown: known, AutoRenewEnabled: renew, IsBundle: bundle, Cancellable: !bundle && known && renew,
		ExpirationDate: subscriptionExpiration(current),
		StorageAmount:  shortStoreText(current["storageAmount"]),
		StorageUsage:   shortStoreText(current["storageUsage"]),
		PaidPrice:      shortStoreText(plan["paidPrice"]),
		DisplayName:    shortStoreText(plan["displayName"]),
	}
	if err := sub.readPlanFields(current, plan); err != nil {
		return ICloudSubscriptionInfo{}, err
	}
	return sub, nil
}

func subscriptionRank(entry any) int {
	var explicit, cloud, bundle bool
	var visit func(any, int)
	visit = func(value any, depth int) {
		if depth > 12 {
			return
		}
		switch node := value.(type) {
		case map[string]any:
			for key, child := range node {
				switch key {
				case "history", "renewalOptions":
					continue
				case "salableAdamId", "adamId", "productId":
					explicit = explicit || storeValue(child) == strconv.Itoa(StoreProductID)
				}
				visit(child, depth+1)
			}
		case []any:
			for _, child := range node {
				visit(child, depth+1)
			}
		default:
			label := strings.ToLower(storeValue(node))
			cloud = cloud || strings.Contains(label, "icloud")
			bundle = bundle || strings.Contains(label, "apple one") || strings.Contains(label, "appleone")
		}
	}
	visit(entry, 0)
	switch {
	case bundle:
		return 1
	case explicit:
		return 3
	case cloud:
		return 2
	default:
		return 0
	}
}

func subscriptionExpiration(doc map[string]any) string {
	var find func(any, int) string
	find = func(value any, depth int) string {
		if depth > 12 {
			return ""
		}
		switch node := value.(type) {
		case map[string]any:
			keys := make([]string, 0, len(node))
			for key := range node {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				switch normalizedPlanKey(key) {
				case "expirationdate", "expirydate", "expiresdate", "expiredate", "expirationtime", "expirationtimestamp", "expirationdatemillis", "enddate",
					"expirationdateformattedinshortmonthdayyear", "nextbillingdateformatted", "renewaldate":
					if date, ok := node[key].(time.Time); ok {
						return date.Format(time.RFC3339)
					}
					if date := storeValue(node[key]); date != "" && len(date) <= 128 && !strings.ContainsAny(date, "\r\n") {
						return date
					}
				}
			}
			if date := find(node["latestPlan"], depth+1); date != "" {
				return date
			}
			for _, key := range keys {
				if key != "latestPlan" {
					if date := find(node[key], depth+1); date != "" {
						return date
					}
				}
			}
		case []any:
			for _, child := range node {
				if date := find(child, depth+1); date != "" {
					return date
				}
			}
		}
		return ""
	}
	return find(doc, 0)
}

func (c *StoreClient) buyProduct(ctx context.Context, identity StoreIdentity, values url.Values, cancellation bool) (map[string]any, error) {
	if c.BeforeWrite != nil {
		if err := c.BeforeWrite(ctx); err != nil {
			return nil, err
		}
	}
	var body []byte
	var err error
	contentType := "application/x-apple-plist"
	if cancellation {
		body = []byte(values.Encode())
		contentType = "application/x-www-form-urlencoded"
	} else {
		input := make(map[string]any, len(values))
		for key, list := range values {
			switch key {
			case "storagePlanInBytes", "salableAdamId":
				input[key], err = strconv.ParseInt(list[0], 10, 64)
				if err != nil {
					return nil, ErrPurchaseConfirmation
				}
			default:
				input[key] = list[0]
			}
		}
		body, err = plist.Marshal(input, plist.XMLFormat)
		if err != nil {
			return nil, ErrStoreRejected
		}
	}
	defer clear(body)
	if !validStorePod(identity.Pod) {
		return nil, ErrStoreExpired
	}
	host := "buy.itunes.apple.com"
	if identity.Pod != "" {
		host = "p" + identity.Pod + "-buy.itunes.apple.com"
	}
	endpoint := (&url.URL{Scheme: "https", Host: host, Path: storeBuyPath, RawQuery: url.Values{"guid": {identity.GUID}}.Encode()}).String()
	persona := c.Persona
	if identity.Persona.HardwareProfile.OSVersion != "" {
		persona = identity.Persona
	}
	extraHeaders := make(http.Header)
	if c.AnisetteHeaders != nil {
		fresh, anisetteErr := c.AnisetteHeaders(ctx)
		if anisetteErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, &StoreUpstreamError{Stage: "buy_anisette", Transport: c.TransportName, Err: ErrUpstreamService}
		}
		if !applyStoreAnisetteHeaders(extraHeaders, fresh) {
			return nil, &StoreUpstreamError{Stage: "buy_anisette", Transport: c.TransportName, Err: ErrUpstreamService}
		}
	}
	if extraHeaders.Get("X-Mme-Device-Id") == "" && strings.TrimSpace(persona.DeviceID) != "" {
		extraHeaders.Set("X-Mme-Device-Id", strings.TrimSpace(persona.DeviceID))
	}
	if c.SAPSigner != nil {
		if c.sapBag == nil || c.sapBagGUID != identity.GUID {
			bag, bagErr := loadStoreSAPBagWithPersona(ctx, c.http, identity.GUID, c.captureStoreCookies, persona)
			if bagErr != nil {
				var upstream *StoreUpstreamError
				if errors.As(bagErr, &upstream) {
					upstream.Transport = c.TransportName
				}
				return nil, bagErr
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
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, &StoreUpstreamError{Stage: "buy_sap", Transport: c.TransportName, Err: ErrUpstreamService}
		}
		extraHeaders.Set("X-Apple-ActionSignature", signature)
	}
	if c.BeforeTransmit != nil {
		if err := c.BeforeTransmit(ctx); err != nil {
			return nil, err
		}
	}
	raw, err := c.commerceRequestWithHeaders(ctx, identity, http.MethodPost, endpoint, contentType, body, extraHeaders)
	defer clear(raw)
	if err != nil {
		return nil, err
	}
	doc, ok := plusDocument(raw)
	if !ok {
		return nil, ErrPurchaseUnconfirmed
	}
	// A terminal response must never trigger a second write.
	if plusText(doc["jingleDocType"]) == "purchaseSuccess" && (doc["dialog"] != nil || !subscriptionDocumentOK(doc)) {
		return nil, ErrPurchaseUnconfirmed
	}
	switch code := storeValue(doc["failureType"]); {
	case code == "3038":
		if doc["dialog"] != nil && storeTermsPage(doc, host, 0) == nil {
			return nil, ErrPurchaseUnconfirmed
		}
		return doc, ErrPurchaseTerms
	case code != "" && code != "0":
		return nil, storePurchaseRejection(doc)
	case code == "" && doc["failureType"] != nil && doc["failureType"] != "":
		return nil, ErrPurchaseUnconfirmed
	}
	if !subscriptionDocumentOK(doc) {
		return nil, ErrPurchaseUnconfirmed
	}
	if rawBalance, keyPresent := extractStoreAuthCreditDisplay(doc); keyPresent && strings.TrimSpace(rawBalance) != "" {
		currency := strings.ToUpper(strings.TrimSpace(identity.Currency))
		if currency == "" {
			currency = storeFrontCurrency(identity.StoreFront)
		}
		if bal, ok := sanitizeStoreCreditDisplay(rawBalance, currency); ok {
			c.SetBalanceSnapshot(bal, true, time.Now().UTC())
		}
	}
	return doc, nil
}

func buyConfirmation(doc map[string]any) (url.Values, error) {
	action := plusMap(plusMap(doc["dialog"])["okButtonAction"])
	params := plusText(action["buyParams"])
	if plusText(action["kind"]) != "Buy" || params == "" || len(params) > 8192 {
		return nil, ErrPurchaseConfirmation
	}
	q, err := url.ParseQuery(params)
	if err != nil || !uniquePlusValues(q) {
		return nil, ErrPurchaseConfirmation
	}
	return q, nil
}

func matchesStoreConfirmation(got, order url.Values, identity StoreIdentity, cancellation bool) bool {
	for key, values := range got {
		if key == "" || len(values) != 1 || strings.ContainsAny(key, "\r\n\x00") || strings.ContainsAny(values[0], "\r\n\x00") {
			return false
		}
		value := values[0]
		switch key {
		case "guid":
			if identity.GUID == "" || value != identity.GUID {
				return false
			}
			continue
		case "dsid", "prsId":
			if identity.Secrets.DSID == "" || value != identity.Secrets.DSID {
				return false
			}
			continue
		case "xToken":
			if identity.Secrets.PasswordToken == "" || value != identity.Secrets.PasswordToken {
				return false
			}
			continue
		}
		if order.Has(key) && value != order.Get(key) {
			return false
		}
	}
	if cancellation {
		if got.Has("offerName") || got.Has("price") || got.Has("storagePlanInBytes") || got.Has("cc") {
			return false
		}
		for _, key := range []string{"subscriptionId", "cancelSubscription", "salableAdamId"} {
			if got.Get(key) == "" || got.Get(key) != order.Get(key) {
				return false
			}
		}
		return true
	}
	if got.Has("cancelSubscription") || got.Has("subscriptionId") || got.Get("hasConfirmAutoRenew") != "true" {
		return false
	}
	for _, key := range []string{"cc", "offerName", "price", "storagePlanInBytes", "salableAdamId"} {
		if got.Get(key) == "" || got.Get(key) != order.Get(key) {
			return false
		}
	}
	return true
}

func exactPurchaseSuccess(doc map[string]any) bool {
	return doc["dialog"] == nil && plusText(doc["jingleDocType"]) == "purchaseSuccess" && storeValue(doc["status"]) == "0"
}

func (c *StoreClient) SubmitICloudPurchase(ctx context.Context, identity StoreIdentity, plan StoragePlan, expectedTerms string) error {
	country := storeFrontCountry(identity.StoreFront)
	factor := storageCurrencyMillisFactor(plan.Currency)
	if !plan.Available || !plan.SupportedForPurchase || !SupportedStorageOffer(plan.ID, plan.Currency, plan.Bytes, plan.PriceMinor) ||
		identity.Currency != plan.Currency || plan.Period != "" && plan.Period != "month" ||
		country == "" || StoreCountryCurrency(country) != plan.Currency || plan.PriceMinor > math.MaxInt64/factor {
		return ErrPurchaseRejected
	}
	if expectedTerms != "" && !termsIDPattern.MatchString(expectedTerms) {
		return ErrPurchaseTerms
	}
	appAdamID, appExtVrsID := c.resolveStorePurchaseAppIDs(ctx)
	q := url.Values{
		"cc": {country}, "offerName": {plan.ID}, "price": {strconv.FormatInt(plan.PriceMinor*factor, 10)},
		"storagePlanInBytes": {strconv.FormatUint(plan.Bytes, 10)}, "salableAdamId": {strconv.Itoa(StoreProductID)},
		"guid": {identity.GUID}, "pricingParameters": {"STDQ"}, "productType": {"A"},
		"appExtVrsId": {appExtVrsID}, "appAdamId": {appAdamID},
	}
	doc, err := c.buyProduct(ctx, identity, q, false)
	if errors.Is(err, ErrPurchaseTerms) {
		if err = c.acceptStoreTerms(ctx, identity, doc, expectedTerms); err != nil {
			return err
		}
		doc, err = c.buyProduct(ctx, identity, q, false)
	}
	if err != nil {
		return err
	}
	if doc["dialog"] != nil {
		confirmation, err := buyConfirmation(doc)
		if err != nil {
			return err
		}
		if !matchesStoreConfirmation(confirmation, q, identity, false) {
			return ErrPurchaseConfirmation
		}
		confirmation.Set("guid", identity.GUID)
		confirmation.Set("dsid", identity.Secrets.DSID)
		confirmation.Set("hasConfirmAutoRenew", "true")
		confirmation.Set("hasShownExtraConfirmationNeededForBuyRecurringItem", "true")
		doc, err = c.buyProduct(ctx, identity, confirmation, false)
		if err != nil {
			return err
		}
	}
	if !exactPurchaseSuccess(doc) {
		return ErrPurchaseUnconfirmed
	}
	return nil
}

const (
	storeCommercePath = "/WebObjects/MZFinance.woa/wa/"
	storeWOAPath      = "/WebObjects/MZFinance.woa/"
)

func validTermsURL(u *url.URL, host, path string) bool {
	if path != "termsPage" && path != "DirectAction/termsPage" && path != "agreeToTermsUpdate" {
		return false
	}
	if !validStoreHTTPURL(u) || !storeBuyHost(u.Host) || u.Host != host && u.Host != "buy.itunes.apple.com" {
		return false
	}
	if u.Path != storeCommercePath+path && !(path == "DirectAction/termsPage" && u.Path == storeWOAPath+path) {
		return false
	}
	version, ok := strings.CutPrefix(u.RawQuery, "termsId=")
	return ok && termsIDPattern.MatchString(version)
}

func validTermsPageURL(u *url.URL, host string) bool {
	return validTermsURL(u, host, "termsPage") || validTermsURL(u, host, "DirectAction/termsPage")
}

func storeTermsPage(doc any, host string, depth int) *url.URL {
	if depth > 12 {
		return nil
	}
	raw := plusText(uniqueStoreField(doc, "terms"))
	u, err := url.Parse(raw)
	// DirectAction is a read-only page. Only the original termsPage can supply a form.
	if err != nil || strings.Contains(raw, "#") || !validTermsPageURL(u, host) {
		return nil
	}
	return u
}

func storeTermsAction(raw string, page *url.URL) *url.URL {
	if page == nil || !validTermsURL(page, page.Host, "termsPage") {
		return nil
	}
	// Match before resolving a reference, which would erase dot segments.
	relative := "agreeToTermsUpdate?" + page.RawQuery
	path := storeCommercePath + relative
	switch raw {
	case relative, path, "https://" + page.Host + path, "https://buy.itunes.apple.com" + path:
		return &url.URL{Scheme: "https", Host: page.Host, Path: storeCommercePath + "agreeToTermsUpdate", RawQuery: page.RawQuery}
	default:
		return nil
	}
}

func storeTermsForm(raw []byte, page *url.URL, version string) (*url.URL, url.Values) {
	if page == nil || !validTermsURL(page, page.Host, "termsPage") || page.RawQuery != "termsId="+version {
		return nil, nil
	}
	tokenizer := html.NewTokenizer(bytes.NewReader(raw))
	var action *url.URL
	fields := make(url.Values)
	closed := false
	for {
		kind := tokenizer.Next()
		if kind == html.ErrorToken {
			if tokenizer.Err() != io.EOF || !closed || fields.Get("agree") == "" {
				return nil, nil
			}
			return action, fields
		}
		if kind != html.StartTagToken && kind != html.SelfClosingTagToken && kind != html.EndTagToken {
			continue
		}
		tag := tokenizer.Token()
		if kind == html.EndTagToken {
			if tag.Data == "form" {
				if action == nil || closed {
					return nil, nil
				}
				closed = true
			}
			continue
		}
		switch tag.Data {
		case "base", "template", "fieldset", "select", "textarea", "button":
			return nil, nil
		case "form", "input":
		default:
			continue
		}
		attrs := make(map[string]string, len(tag.Attr))
		for _, attr := range tag.Attr {
			if _, duplicate := attrs[attr.Key]; duplicate {
				return nil, nil
			}
			switch attr.Key {
			case "form", "formaction", "formmethod", "formenctype", "disabled":
				return nil, nil
			}
			attrs[attr.Key] = attr.Val
		}
		if tag.Data == "form" {
			if action != nil || kind != html.StartTagToken || !strings.EqualFold(attrs["method"], http.MethodPost) ||
				attrs["enctype"] != "" && !strings.EqualFold(attrs["enctype"], "application/x-www-form-urlencoded") {
				return nil, nil
			}
			action = storeTermsAction(attrs["action"], page)
			if action == nil {
				return nil, nil
			}
			continue
		}
		name, value := attrs["name"], attrs["value"]
		if action == nil || closed || fields.Has(name) || len(value) > 2048 || strings.ContainsAny(value, "\r\n\x00") {
			return nil, nil
		}
		switch strings.ToLower(attrs["type"]) {
		case "checkbox":
			if _, exists := attrs["value"]; !exists {
				value = "on"
			}
			if name != "agree" || value != "yes" && value != "on" && value != "true" {
				return nil, nil
			}
		case "hidden":
			if name != "nonce" || strings.TrimSpace(value) == "" {
				return nil, nil
			}
		default:
			return nil, nil
		}
		fields.Set(name, value)
	}
}

func (c *StoreClient) acceptStoreTerms(ctx context.Context, identity StoreIdentity, doc map[string]any, version string) error {
	host := "buy.itunes.apple.com"
	if identity.Pod != "" {
		host = "p" + identity.Pod + "-buy.itunes.apple.com"
	}
	page := storeTermsPage(doc, host, 0)
	if page == nil {
		return ErrPurchaseTerms
	}
	stateURL := "https://" + host + storeCommercePath + "termsCheckSrv?guid=" + url.QueryEscape(identity.GUID)
	raw, err := c.commerceRequest(ctx, identity, http.MethodGet, stateURL, "", nil)
	if err != nil {
		return err
	}
	state, ok := plusDocument(raw)
	clear(raw)
	latest := storeValue(uniqueStoreField(state, "latestTermsVersionId", "termsId"))
	if !ok || !subscriptionDocumentOK(state) || !termsIDPattern.MatchString(latest) {
		return ErrPurchaseTerms
	}
	if latest != version || page.RawQuery != "termsId="+latest {
		return &PurchaseTermsError{Version: latest}
	}
	raw, err = c.commerceRequest(ctx, identity, http.MethodGet, page.String(), "", nil)
	if err != nil {
		return err
	}
	action, fields := storeTermsForm(raw, page, version)
	clear(raw)
	if action == nil {
		return ErrPurchaseTerms
	}
	if action.Hostname() == "buy.itunes.apple.com" && identity.Pod != "" {
		action.Host = host
	}
	if !validTermsURL(action, host, "agreeToTermsUpdate") || action.RawQuery != page.RawQuery {
		return ErrPurchaseTerms
	}
	if c.BeforeWrite != nil {
		if err := c.BeforeWrite(ctx); err != nil {
			return err
		}
	}
	encoded := []byte(fields.Encode())
	defer clear(encoded)
	if c.BeforeTransmit != nil {
		if err := c.BeforeTransmit(ctx); err != nil {
			return err
		}
	}
	ack, err := c.commerceRequest(ctx, identity, http.MethodPost, action.String(), "application/x-www-form-urlencoded", encoded)
	defer clear(ack)
	if err != nil {
		return err
	}
	if !isStoreTermsAcceptedResponse(ack) {
		return ErrPurchaseTerms
	}
	return nil
}

func storeFieldExplicitFalse(doc map[string]any, key string) bool {
	raw, exists := doc[key]
	if !exists || raw == nil {
		return false
	}
	switch v := raw.(type) {
	case bool:
		return !v
	case string:
		lower := strings.ToLower(strings.TrimSpace(v))
		return lower == "false" || lower == "0"
	case int:
		return v == 0
	case int64:
		return v == 0
	case uint64:
		return v == 0
	case float64:
		return v == 0
	case json.Number:
		return strings.TrimSpace(v.String()) == "0"
	default:
		return false
	}
}

func storeTermsDocumentMessage(doc map[string]any) (string, bool) {
	parts := make([]string, 0, 4)
	for _, raw := range []string{
		storeValue(subscriptionField(doc, "customerMessage")),
		storeValue(subscriptionField(doc, "message")),
	} {
		if t := strings.TrimSpace(raw); t != "" {
			parts = append(parts, t)
		}
	}
	hasDialog := false
	if dialog := plusMap(doc["dialog"]); len(dialog) > 0 {
		hasDialog = true
		for _, key := range []string{"message", "explanation", "title"} {
			if t := strings.TrimSpace(storeValue(dialog[key])); t != "" {
				parts = append(parts, t)
			}
		}
	} else if doc["dialog"] != nil {
		hasDialog = true
	}
	return strings.TrimSpace(strings.Join(parts, " ")), hasDialog
}

func isStoreTermsAcceptedResponse(ack []byte) bool {
	trimmed := bytes.TrimSpace(ack)
	if len(trimmed) == 0 {
		return true
	}
	if doc, ok := plusDocument(trimmed); ok {
		if code := storeValue(doc["failureType"]); code != "" && code != "0" {
			return false
		}
		if code := storeValue(doc["errorNumber"]); code != "" && code != "0" {
			return false
		}
		if storeFieldExplicitFalse(doc, "accepted") || storeFieldExplicitFalse(doc, "success") {
			return false
		}
		msg, hasDialog := storeTermsDocumentMessage(doc)
		if statusRaw, hasStatus := doc["status"]; hasStatus && statusRaw != nil {
			if n, valid := giftCardStatusInt(statusRaw); !valid || n != 0 {
				return false
			}
			if hasDialog || msg != "" {
				return isStoreTermsAcceptedText(msg)
			}
			return true
		}
		if strings.EqualFold(plusText(doc["jingleDocType"]), "termsSuccess") {
			if hasDialog || msg != "" {
				return isStoreTermsAcceptedText(msg)
			}
			return true
		}
		if accepted, ok := doc["accepted"].(bool); ok && accepted {
			if hasDialog || msg != "" {
				return isStoreTermsAcceptedText(msg)
			}
			return true
		}
		if success, ok := doc["success"].(bool); ok && success {
			if hasDialog || msg != "" {
				return isStoreTermsAcceptedText(msg)
			}
			return true
		}
		return isStoreTermsAcceptedText(msg)
	}
	return isStoreTermsAcceptedText(string(trimmed))
}

func normalizeStoreTermsPhrase(raw string) string {
	normalized := strings.NewReplacer(
		"\u2019", "'",
		"\u2018", "'",
		"\u00a0", " ",
		"\u202f", " ",
		".", " ", "!", " ", "。", " ", "！", " ",
		",", " ", "，", " ", ":", " ", "：", " ",
		";", " ", "；", " ", "?", " ", "？", " ",
		"\"", " ", "\u201c", " ", "\u201d", " ", "(", " ", ")", " ",
	).Replace(strings.ToLower(strings.TrimSpace(raw)))
	return strings.Join(strings.Fields(normalized), " ")
}

func isStoreTermsAcceptedText(raw string) bool {
	message := strings.TrimSpace(raw)
	if message == "" {
		return false
	}
	// Reject HTML error or re-rendered form pages.
	lower := strings.ToLower(message)
	if strings.Contains(lower, "<form") || strings.Contains(lower, "<input") {
		return false
	}
	clean := normalizeStoreTermsPhrase(message)
	if clean == "" {
		return false
	}
	if containsAnySubstring(clean,
		"error", "failed", "unable", "invalid", "denied",
		"not ", "haven't ", "have not ", "did not ", "didn't ",
		"n'avez pas", "pas accept", "nicht", "não", "nao ",
		"no ha", "no has", "non ", "niet",
		"未", "无法", "不能", "没有", "沒有", "错误", "失败", "無法", "失敗",
		"同意していません", "同意されていません", "同意できません",
		"불", "않", "не ", "etmediniz", "edilemedi",
	) {
		return false
	}
	switch clean {
	case "you've accepted the new terms of service",
		"you have accepted the new terms of service",
		"you've accepted the new terms and conditions",
		"you have accepted the new terms and conditions",
		"terms of service accepted",
		"terms and conditions accepted",
		"您已接受新的服务条款",
		"您已同意新的服务条款",
		"您已接受新的服務條款",
		"您已同意新的服務條款",
		"você aceitou os novos termos de serviço",
		"você aceitou os novos termos e condições",
		"termos de serviço aceitos",
		"has aceptado los nuevos términos de servicio",
		"has aceptado los nuevos términos y condiciones",
		"ha aceptado los nuevos términos de servicio",
		"aceptaste los nuevos términos de servicio",
		"vous avez accepté les nouvelles conditions générales",
		"vous avez accepté les nouvelles conditions d'utilisation",
		"sie haben die neuen nutzungsbedingungen akzeptiert",
		"sie haben die neuen geschäftsbedingungen akzeptiert",
		"hai accettato i nuovi termini e condizioni",
		"hai accettato i nuovi termini di servizio",
		"新しい利用規約に同意しました",
		"利用規約に同意しました",
		"새로운 서비스 약관에 동의했습니다",
		"새로운 이용 약관에 동의했습니다",
		"вы приняли новые условия использования",
		"вы приняли новые условия предоставления услуг",
		"u hebt de nieuwe voorwaarden geaccepteerd",
		"je hebt de nieuwe voorwaarden geaccepteerd",
		"yeni hizmet koşulları'nı kabul ettiniz",
		"yeni hizmet koşullarını kabul ettiniz":
		return true
	default:
		return false
	}
}

func (c *StoreClient) CancelICloudAutoRenew(ctx context.Context, identity StoreIdentity, sub ICloudSubscriptionInfo) error {
	if sub.Protocol == "ncsub" {
		if !sub.Checked || !sub.Present || !sub.AutoRenewEnabled || sub.IsBundle || sub.DowngradeBlockedReason != "" {
			return ErrPurchaseRejected
		}
		return c.changeNCSub(ctx, identity, sub.ncsubFreeURL, "FREE")
	}
	if sub.Protocol != "speedysub" || !sub.Checked || !sub.Present || sub.IsBundle || !sub.AutoRenewKnown ||
		!sub.AutoRenewEnabled || !sub.Cancellable || !subscriptionIDPattern.MatchString(sub.SubscriptionID) {
		return ErrPurchaseRejected
	}
	q := url.Values{"subscriptionId": {sub.SubscriptionID}, "cancelSubscription": {"true"}, "salableAdamId": {strconv.Itoa(StoreProductID)}}
	doc, err := c.buyProduct(ctx, identity, q, true)
	if err != nil {
		return err
	}
	if doc["dialog"] == nil {
		if exactPurchaseSuccess(doc) {
			return nil
		}
		return ErrPurchaseUnconfirmed
	}
	next, err := buyConfirmation(doc)
	if err != nil {
		return err
	}
	if !matchesStoreConfirmation(next, q, identity, true) {
		return ErrPurchaseConfirmation
	}
	next.Set("cancelSubscription", "true")
	next.Set("subscriptionId", sub.SubscriptionID)
	next.Set("salableAdamId", strconv.Itoa(StoreProductID))
	next.Set("guid", identity.GUID)
	next.Set("hasConfirmedBuySubscription", "true")
	doc, err = c.buyProduct(ctx, identity, next, true)
	if err == nil && !exactPurchaseSuccess(doc) {
		return ErrPurchaseUnconfirmed
	}
	return err
}
