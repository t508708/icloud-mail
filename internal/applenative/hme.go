package applenative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
)

var ErrNativeHMEUnavailable = apple.ErrHMEUnavailable

// HMEClient uses native MME authorization and the PremiumMailSettings dataclass.
type HMEClient struct{ settings *nativeAccountSettings }

func NewHMEClient(transport http.RoundTripper, timeout time.Duration, session domain.NativeSessionSecrets, headers map[string]string) *HMEClient {
	return &HMEClient{settings: newNativeAccountSettings(transport, timeout, session, headers)}
}

// SetHeaderSource configures an optional per-hop Anisette header source so each
// HME request and discovery hop uses fresh one-time Anisette headers.
func (c *HMEClient) SetHeaderSource(source func(context.Context) (map[string]string, error)) {
	if c != nil && c.settings != nil {
		c.settings.headerSource = source
	}
}

func (c *HMEClient) Close() { c.settings.http.CloseIdleConnections() }

func (c *HMEClient) ServiceDataURLs() map[string]string { return c.settings.snapshot() }

// ServiceUnavailable reports a successful discovery that omitted native HME.
func (c *HMEClient) ServiceUnavailable() bool {
	return c.settings.loaded && strings.TrimSpace(c.settings.cache["premiumMailSettingsURL"]) == ""
}

// Discover loads account settings once so callers can persist discovered HME capability URLs.
func (c *HMEClient) Discover(ctx context.Context) error {
	_, err := c.endpoint(ctx, "")
	return err
}

func (c *HMEClient) endpoint(ctx context.Context, path string) (string, error) {
	raw := c.settings.cache["premiumMailSettingsURL"]
	if raw == "" {
		if err := c.settings.load(ctx); err != nil {
			if errors.Is(err, ErrNativeMailUnavailable) {
				return "", ErrNativeHMEUnavailable
			}
			return "", err
		}
		raw = c.settings.cache["premiumMailSettingsURL"]
	}
	u, ok := allowedAppleURL(raw, "icloud.com", "icloud.com.cn")
	if !ok || u.Opaque != "" || strings.Contains(raw, "$") {
		return "", ErrNativeHMEUnavailable
	}
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawPath = ""
	query := u.Query()
	query.Set("dsid", c.settings.session.DSID)
	u.RawQuery = query.Encode()
	return u.String(), nil
}

func (c *HMEClient) request(ctx context.Context, method, path string, payload any) (json.RawMessage, int, error) {
	return c.requestWithEmptyPolicy(ctx, method, path, payload, false)
}

func (c *HMEClient) requestWithEmptyPolicy(ctx context.Context, method, path string, payload any, allowEmpty bool) (json.RawMessage, int, error) {
	endpoint, err := c.endpoint(ctx, path)
	if err != nil {
		return nil, 0, err
	}
	var body []byte
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, 0, apple.ErrInvalidConfig
		}
		defer clear(body)
	}
	response, status, err := c.settings.requestAllowForbidden(ctx, method, endpoint, body)
	defer clear(response)
	if err != nil {
		return nil, status, err
	}
	if status < 200 || status >= 300 {
		return nil, status, parseNativeHMEError(status, response)
	}
	if status == http.StatusNoContent || len(bytes.TrimSpace(response)) == 0 {
		if allowEmpty {
			return nil, status, nil
		}
		return nil, status, apple.ErrInvalidResponse
	}
	var envelope struct {
		Success *bool           `json:"success"`
		Result  json.RawMessage `json:"result"`
	}
	if json.Unmarshal(response, &envelope) != nil || envelope.Success == nil {
		return nil, status, apple.ErrInvalidResponse
	}
	if !*envelope.Success {
		return nil, status, parseNativeHMEError(status, response)
	}
	return envelope.Result, status, nil
}

func (c *HMEClient) ListAliases(ctx context.Context) (apple.ListResult, error) {
	list, status, err := c.listPage(ctx, "/v2/hme/list")
	if status == http.StatusNotFound {
		list, _, err = c.listPage(ctx, "/v1/hme/list")
	}
	return list, err
}

func (c *HMEClient) listPage(ctx context.Context, path string) (apple.ListResult, int, error) {
	endpoint, err := c.endpoint(ctx, path)
	if err != nil {
		return apple.ListResult{}, 0, err
	}
	data, status, err := c.settings.requestAllowForbidden(ctx, http.MethodGet, endpoint, nil)
	defer clear(data)
	if err != nil {
		return apple.ListResult{}, status, err
	}
	if status < 200 || status >= 300 {
		return apple.ListResult{}, status, parseNativeHMEError(status, data)
	}
	list, err := decodeNativeHMEList(data, status)
	return list, status, err
}

func isKnownNativePaginationContainerKey(key string) bool {
	switch strings.ToLower(key) {
	case "hasmore", "has_more", "hasnext", "has_next", "hasnextpage", "has_next_page",
		"next", "cursor", "continuationtoken", "continuation_token", "nexttoken", "next_token",
		"nextpage", "next_page", "nextcursor", "next_cursor", "nextoffset", "next_offset",
		"bookmark", "startkey", "lastevaluatedkey", "last_evaluated_key",
		"offset",
		"page", "currentpage", "current_page", "pagenumber", "page_number",
		"totalpages", "total_pages", "pagecount", "page_count", "pages",
		"total", "totalcount", "total_count", "count",
		"limit", "pagesize", "page_size", "perpage", "per_page",
		"pagination", "paging":
		return true
	default:
		return false
	}
}

func nativeHMEListMetadata(value any, count int) error {
	var (
		hasLimit         bool
		minLimit         int64
		explicitComplete bool
	)
	// scope: 0=root, 1=result, 2=direct pagination/paging container, 3=other nested value.
	var visit func(any, int) error
	visit = func(value any, scope int) error {
		inCompletionScope := scope <= 2
		inPaginationContainer := scope == 2
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				lower := strings.ToLower(key)
				switch lower {
				case "hasmore", "has_more", "hasnext", "has_next", "hasnextpage", "has_next_page":
					if child != nil {
						hasMore, ok := child.(bool)
						if !ok || hasMore {
							return apple.ErrInvalidResponse
						}
						if inCompletionScope {
							explicitComplete = true
						}
					}
				case "next", "cursor", "continuationtoken", "continuation_token", "nexttoken", "next_token",
					"nextpage", "next_page", "nextcursor", "next_cursor", "nextoffset", "next_offset",
					"bookmark", "startkey", "lastevaluatedkey", "last_evaluated_key":
					if !isEmptyNativePaginationToken(child) {
						return apple.ErrInvalidResponse
					}
				case "offset":
					if !isZeroNativePaginationNumber(child) {
						return apple.ErrInvalidResponse
					}
				case "page", "currentpage", "current_page", "pagenumber", "page_number":
					if !isFirstNativePageNumber(child) {
						return apple.ErrInvalidResponse
					}
				case "totalpages", "total_pages", "pagecount", "page_count", "pages":
					if child != nil {
						number, ok := child.(json.Number)
						if !ok {
							return apple.ErrInvalidResponse
						}
						n, err := number.Int64()
						if err != nil || (count == 0 && n != 0 && n != 1) || (count > 0 && n != 1) {
							return apple.ErrInvalidResponse
						}
						if inCompletionScope {
							explicitComplete = true
						}
					}
				case "limit", "pagesize", "page_size", "perpage", "per_page":
					if child != nil {
						number, ok := child.(json.Number)
						if !ok {
							return apple.ErrInvalidResponse
						}
						n, err := number.Int64()
						if err != nil || n <= 0 {
							return apple.ErrInvalidResponse
						}
						if !hasLimit || n < minLimit {
							hasLimit = true
							minLimit = n
						}
					}
				case "pagination", "paging":
					if child != nil {
						switch v := child.(type) {
						case bool:
							if v {
								return apple.ErrInvalidResponse
							}
						case map[string]any:
							for subKey, subVal := range v {
								if !isKnownNativePaginationContainerKey(subKey) && subVal != nil {
									return apple.ErrInvalidResponse
								}
							}
							// Known nested keys are validated recursively below.
						default:
							return apple.ErrInvalidResponse
						}
					}
				case "total", "totalcount", "total_count":
					number, ok := child.(json.Number)
					if !ok {
						return apple.ErrInvalidResponse
					}
					n, err := number.Int64()
					if err != nil || n < 0 || n != int64(count) {
						return apple.ErrInvalidResponse
					}
					if inCompletionScope {
						explicitComplete = true
					}
				case "count":
					if inPaginationContainer && child != nil {
						number, ok := child.(json.Number)
						if !ok {
							return apple.ErrInvalidResponse
						}
						n, err := number.Int64()
						if err != nil || n < 0 || n != int64(count) {
							return apple.ErrInvalidResponse
						}
					}
				}
				childScope := 3
				if scope == 0 && lower == "result" {
					childScope = 1
				} else if (scope == 0 || scope == 1) && (lower == "pagination" || lower == "paging") {
					childScope = 2
				}
				if err := visit(child, childScope); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := visit(child, 3); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(value, 0); err != nil {
		return err
	}
	if hasLimit && int64(count) >= minLimit && !explicitComplete {
		return apple.ErrInvalidResponse
	}
	return nil
}

func isEmptyNativePaginationToken(child any) bool {
	if child == nil {
		return true
	}
	switch v := child.(type) {
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	default:
		return false
	}
}

func isZeroNativePaginationNumber(child any) bool {
	if child == nil {
		return true
	}
	number, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := number.Int64()
	return err == nil && n == 0
}

func isFirstNativePageNumber(child any) bool {
	if child == nil {
		return true
	}
	number, ok := child.(json.Number)
	if !ok {
		return false
	}
	n, err := number.Int64()
	return err == nil && (n == 0 || n == 1)
}

func isAllowedNativeHMEDomain(address string) bool {
	return strings.HasSuffix(address, "@icloud.com") ||
		strings.HasSuffix(address, "@me.com") ||
		strings.HasSuffix(address, "@mac.com")
}

func decodeNativeHMEList(data []byte, status int) (apple.ListResult, error) {
	// Keep exact keys and numeric totals in one tree for all completeness checks.
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&doc) != nil || decoder.Decode(new(any)) != io.EOF {
		return apple.ListResult{}, apple.ErrInvalidResponse
	}
	success, ok := doc["success"].(bool)
	if !ok {
		return apple.ListResult{}, apple.ErrInvalidResponse
	}
	if !success {
		return apple.ListResult{}, parseNativeHMEError(status, data)
	}
	result, _ := doc["result"].(map[string]any)
	entries, ok := result["hmeEmails"].([]any)
	if !ok || nativeHMEListMetadata(doc, len(entries)) != nil {
		return apple.ListResult{}, apple.ErrInvalidResponse
	}
	var envelope struct {
		Result apple.ListResult `json:"result"`
	}
	if json.Unmarshal(data, &envelope) != nil || len(envelope.Result.Aliases) != len(entries) {
		return apple.ListResult{}, apple.ErrInvalidResponse
	}
	list := envelope.Result
	list.Aliases = list.Aliases[:0]
	addresses, ids := make(map[string]bool, len(entries)), make(map[string]bool, len(entries))
	for i, entry := range entries {
		fields, _ := entry.(map[string]any)
		address, _ := fields["hme"].(string)
		address, valid := nativeEmail(address)
		if !valid {
			return apple.ListResult{}, apple.ErrInvalidResponse
		}
		if strings.HasSuffix(address, "@privaterelay.appleid.com") {
			continue
		}
		if !isAllowedNativeHMEDomain(address) {
			return apple.ListResult{}, apple.ErrInvalidResponse
		}
		alias := envelope.Result.Aliases[i]
		forward, _ := fields["forwardToEmail"].(string)
		if _, ok := nativeEmail(forward); !ok {
			return apple.ListResult{}, apple.ErrInvalidResponse
		}
		active, ok := fields["isActive"].(bool)
		if !ok {
			return apple.ListResult{}, apple.ErrInvalidResponse
		}
		id := strings.ToLower(strings.TrimSpace(alias.AnonymousID))
		if addresses[address] || (id != "" && ids[id]) {
			return apple.ListResult{}, apple.ErrInvalidResponse
		}
		addresses[address], ids[id] = true, true
		alias.HME = address
		alias.ForwardToEmail = forward
		alias.IsActive = active
		list.Aliases = append(list.Aliases, alias)
	}
	return list, nil
}

func (c *HMEClient) GenerateAlias(ctx context.Context) (apple.Alias, error) {
	if _, err := c.endpoint(ctx, "/v1/hme/generate"); err != nil {
		return apple.Alias{}, err
	}
	language := c.deriveLangCode()
	result, _, err := c.request(ctx, http.MethodPost, "/v1/hme/generate", map[string]string{"langCode": language})
	if err != nil {
		return apple.Alias{}, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(result, &fields) != nil || fields == nil {
		return apple.Alias{}, apple.ErrInvalidResponse
	}
	var address string
	if json.Unmarshal(fields["hme"], &address) != nil {
		var nested map[string]json.RawMessage
		if json.Unmarshal(fields["hme"], &nested) != nil || json.Unmarshal(nested["hme"], &address) != nil {
			return apple.Alias{}, apple.ErrInvalidResponse
		}
	}
	address, valid := nativeEmail(address)
	if !valid || !strings.HasSuffix(address, "@icloud.com") {
		return apple.Alias{}, apple.ErrInvalidResponse
	}
	return apple.Alias{HME: address}, nil
}

func (c *HMEClient) ReserveAlias(ctx context.Context, hme, label, note string) (apple.Alias, error) {
	address, valid := nativeEmail(hme)
	if !valid || !strings.HasSuffix(address, "@icloud.com") {
		return apple.Alias{}, apple.ErrInvalidConfig
	}
	candidate := apple.Alias{HME: address, Label: label, Note: note}
	result, _, err := c.request(ctx, http.MethodPost, "/v1/hme/reserve", map[string]string{"hme": address, "label": label, "note": note})
	if err != nil {
		return candidate, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(result, &fields) != nil || fields == nil {
		return candidate, apple.ErrInvalidResponse
	}
	var aliasFields map[string]json.RawMessage
	var alias apple.Alias
	if json.Unmarshal(fields["hme"], &aliasFields) != nil || aliasFields == nil || json.Unmarshal(fields["hme"], &alias) != nil {
		return candidate, apple.ErrInvalidResponse
	}
	var reservedAddress string
	if json.Unmarshal(aliasFields["hme"], &reservedAddress) != nil {
		return candidate, apple.ErrInvalidResponse
	}
	reservedAddress, valid = nativeEmail(reservedAddress)
	if !valid || reservedAddress != address {
		return candidate, apple.ErrInvalidResponse
	}
	alias.HME = reservedAddress
	if _, present := aliasFields["isActive"]; !present {
		alias.IsActive = true
	} else {
		active := bytes.TrimSpace(aliasFields["isActive"])
		if !bytes.Equal(active, []byte("true")) && !bytes.Equal(active, []byte("false")) {
			return candidate, apple.ErrInvalidResponse
		}
		alias.IsActive = bytes.Equal(active, []byte("true"))
	}
	return alias, nil
}

func (c *HMEClient) CreateAlias(ctx context.Context, label, note string) (apple.Alias, error) {
	generated, err := c.GenerateAlias(ctx)
	if err != nil {
		return apple.Alias{}, err
	}
	return c.ReserveAlias(ctx, generated.HME, label, note)
}

func nativeHMEID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func (c *HMEClient) mutate(ctx context.Context, path string, payload map[string]string) error {
	if id, present := payload["anonymousId"]; present && !nativeHMEID(id) {
		return fmt.Errorf("%w: invalid anonymous ID", apple.ErrInvalidConfig)
	}
	_, _, err := c.requestWithEmptyPolicy(ctx, http.MethodPost, path, payload, true)
	return err
}

func (c *HMEClient) UpdateMetadata(ctx context.Context, id, label, note string) error {
	return c.mutate(ctx, "/v1/hme/updateMetaData", map[string]string{"anonymousId": id, "label": label, "note": note})
}

func (c *HMEClient) DeactivateAlias(ctx context.Context, id string) error {
	return c.mutate(ctx, "/v1/hme/deactivate", map[string]string{"anonymousId": id})
}

func (c *HMEClient) ReactivateAlias(ctx context.Context, id string) error {
	return c.mutate(ctx, "/v1/hme/reactivate", map[string]string{"anonymousId": id})
}

func (c *HMEClient) DeleteAlias(ctx context.Context, id string) error {
	return c.mutate(ctx, "/v1/hme/delete", map[string]string{"anonymousId": id})
}

func (c *HMEClient) UpdateForwardTo(ctx context.Context, email string) error {
	address, valid := nativeEmail(email)
	if !valid {
		return apple.ErrInvalidConfig
	}
	return c.mutate(ctx, "/v1/hme/updateForwardTo", map[string]string{"forwardToEmail": address})
}

func (c *HMEClient) deriveLangCode() string {
	if strings.Contains(c.settings.cache["premiumMailSettingsURL"], ".icloud.com.cn") {
		return "zh-cn"
	}
	for _, key := range []string{"Accept-Language", "X-MMe-Language", "X-Apple-Locale", "X-Apple-I-Locale"} {
		if value := primaryLanguage(lookupFamilyHeader(c.settings.headers, key)); value != "" {
			return strings.ToLower(strings.ReplaceAll(value, "_", "-"))
		}
	}
	country := strings.TrimSpace(lookupFamilyHeader(c.settings.headers, "X-Apple-I-Country"))
	if country == "" {
		country = strings.TrimSpace(lookupFamilyHeader(c.settings.headers, "X-MMe-Country"))
	}
	if country == "" {
		country = strings.TrimSpace(c.settings.cache["nativeCountry"])
	}
	if country == "" {
		country = strings.TrimSpace(c.settings.session.ServiceDataURLs["nativeCountry"])
	}
	_, lang, _, _, _ := CountryLocaleDefaults(country)
	return strings.ToLower(strings.ReplaceAll(lang, "_", "-"))
}

func nativeHMEJSONScalar(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return strings.TrimSpace(v.String())
	case float64:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	default:
		return ""
	}
}

func sanitizeNativeHMEField(raw string, maxLen int) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	clean := strings.Join(fields, " ")
	var b strings.Builder
	b.Grow(min(len(clean), maxLen))
	for _, r := range clean {
		if unicode.IsControl(r) {
			continue
		}
		if b.Len()+len(string(r)) > maxLen {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func parseNativeHMEError(status int, body []byte) error {
	var errCode, errMessage string
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var doc map[string]any
		if dec.Decode(&doc) == nil && doc != nil {
			switch errField := doc["error"].(type) {
			case map[string]any:
				errCode = nativeHMEJSONScalar(errField["errorCode"])
				if errCode == "" {
					errCode = nativeHMEJSONScalar(errField["code"])
				}
				errMessage = nativeHMEJSONScalar(errField["errorMessage"])
				if errMessage == "" {
					errMessage = nativeHMEJSONScalar(errField["message"])
				}
				if errMessage == "" {
					errMessage = nativeHMEJSONScalar(errField["reason"])
				}
			case string:
				errMessage = strings.TrimSpace(errField)
			}
			if errCode == "" {
				errCode = nativeHMEJSONScalar(doc["errorCode"])
			}
			if errCode == "" {
				errCode = nativeHMEJSONScalar(doc["code"])
			}
			if errMessage == "" {
				errMessage = nativeHMEJSONScalar(doc["errorMessage"])
			}
			if errMessage == "" {
				errMessage = nativeHMEJSONScalar(doc["message"])
			}
			if errMessage == "" {
				errMessage = nativeHMEJSONScalar(doc["reason"])
			}
			if errMessage == "" {
				errMessage = nativeHMEJSONScalar(doc["detail"])
			}
		}
	}
	errCode = sanitizeNativeHMEServiceCode(errCode)
	safeMsg := sanitizeNativeHMEField(errMessage, 128)
	lowerMsg := strings.ToLower(safeMsg)
	lowerCode := strings.ToLower(errCode)
	upperCode := strings.ToUpper(errCode)

	kind := apple.ErrService
	retryable := status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
	var cause error
	reasonCode := "hme_service_rejected"

	switch {
	case containsAnySubstring(lowerMsg, "terms", "agreement", "privacy") || containsAnySubstring(lowerCode, "terms", "agreement", "privacy"):
		kind = apple.ErrTermsRequired
		reasonCode = "terms_required"
		retryable = false
	case status == http.StatusPreconditionFailed || errCode == "412" || strings.Contains(lowerMsg, "precondition"):
		kind = apple.ErrCreationNotAllowed
		reasonCode = "creation_not_allowed"
		retryable = false
	case status == http.StatusTooManyRequests || errCode == "-41015" || errCode == "429" ||
		containsAnySubstring(lowerMsg, "rate limit", "too many requests", "try again later", "throttl"):
		kind = apple.ErrRateLimited
		reasonCode = "rate_limited"
		retryable = true
	case errCode == "-22421":
		kind = apple.ErrService
		reasonCode = "risk_blocked"
		cause = ErrRiskBlocked
		retryable = false
	case status == http.StatusUnauthorized || status == http.StatusMisdirectedRequest || status == 450 ||
		errCode == "401" || errCode == "421" || upperCode == "UNAUTHORIZED" || upperCode == "UNAUTHENTICATED":
		kind = apple.ErrHMEAuthentication
		reasonCode = "authentication_required"
		cause = ErrNativeSessionExpired
		retryable = false
	case status == http.StatusForbidden || errCode == "403":
		kind = apple.ErrService
		reasonCode = "forbidden"
		retryable = false
	case containsAnySubstring(lowerMsg, "maximum number", "alias limit", "max aliases"):
		kind = apple.ErrAliasCapacity
		reasonCode = "alias_capacity_reached"
		retryable = false
	}

	var action *apple.AccountActionDiagnostics
	if safeMsg != "" || reasonCode != "hme_service_rejected" {
		action = &apple.AccountActionDiagnostics{Reason: reasonCode}
	}
	return &apple.Error{
		Op:            "native Hide My Email",
		Kind:          kind,
		StatusCode:    status,
		ServiceCode:   errCode,
		Retryable:     retryable,
		AccountAction: action,
		Err:           cause,
	}
}

func sanitizeNativeHMEServiceCode(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 32 || strings.ContainsRune(s, '@') {
		return ""
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		valid := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
			(b >= '0' && b <= '9') || b == '.' || b == '_' || b == ':' || b == '-'
		if !valid {
			return ""
		}
	}
	return s
}
