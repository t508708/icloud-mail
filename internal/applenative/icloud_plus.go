package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
	"howett.net/plist"
	"icloud-api/internal/domain"
)

const (
	storageSettingsURL = "https://setup.icloud.com/setup/get_account_settings"
	storeOffersURL     = "https://buy.itunes.apple.com/WebObjects/MZFinance.woa/wa/presentOffers"
	storeBuyPath       = "/WebObjects/MZFinance.woa/wa/buyProduct"
	maxPlusBody        = 2 << 20
	Offer50GB          = "com.apple.icloud50GB_monthly"
	Offer200GB         = "com.apple.icloud200GB_monthly"
	Offer2TB           = "com.apple.icloud2TB_monthly"
	Bytes50GB          = 50 << 30
	Bytes200GB         = 200 << 30
	Bytes2TB           = 2 << 40
	StoreProductID     = 6449562876
)

var iCloudAgent = defaultDeviceHardwareProfile().HelperUserAgent

// StorageUpstreamError describes a quote failure without retaining request URLs or bodies.
type StorageUpstreamError struct {
	Endpoint    string
	Stage       string
	HTTPStatus  int
	ContentType string
	Cause       error
}

func (e *StorageUpstreamError) Error() string {
	return fmt.Sprintf("ICLOUD_PLANS_UNAVAILABLE (%s/%s; HTTP %d)", e.Endpoint, e.Stage, e.HTTPStatus)
}

func (e *StorageUpstreamError) Unwrap() error { return e.Cause }

func storagePlanFailure(endpoint, stage string, status int, headers http.Header, cause error) error {
	contentType, _, _ := mime.ParseMediaType(headers.Get("Content-Type"))
	if cause == nil {
		cause = ErrPlansUnavailable
	}
	return &StorageUpstreamError{Endpoint: endpoint, Stage: stage, HTTPStatus: status, ContentType: contentType, Cause: cause}
}

var (
	ErrStorageUnavailable = errors.New("ICLOUD_STORAGE_UNAVAILABLE")
	ErrPlansUnavailable   = errors.New("ICLOUD_PLANS_UNAVAILABLE")
	safePlanID            = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

type StorageInfo struct {
	MemberUsage           []domain.FamilyMemberUsage `json:"member_usage,omitempty"`
	Available             bool                       `json:"available"`
	OverQuota             bool                       `json:"over_quota,omitempty"`
	TotalBytes            uint64                     `json:"total_bytes"`
	UsedBytes             uint64                     `json:"used_bytes"`
	AvailableBytes        uint64                     `json:"available_bytes"`
	PaidBytes             uint64                     `json:"paid_bytes"`
	PlanEndpointAvailable bool                       `json:"plan_endpoint_available"`
	Error                 string                     `json:"error,omitempty"`
}

// IsFull reports whether iCloud storage is full/over-quota.
// It avoids treating legacy snapshots that omit AvailableBytes as full unless
// OverQuota is explicitly set or UsedBytes reaches TotalBytes.
func (s StorageInfo) IsFull() bool {
	return s.Available && (s.OverQuota || (s.TotalBytes > 0 && s.UsedBytes >= s.TotalBytes))
}

type StoragePlan struct {
	ID                   string `json:"id"`
	Bytes                uint64 `json:"bytes"`
	PriceMinor           int64  `json:"price_minor"`
	PriceDisplay         string `json:"price_display"`
	Currency             string `json:"currency"`
	Period               string `json:"period"`
	Available            bool   `json:"available"`
	SupportedForPurchase bool   `json:"supported_for_purchase"`
}

type StoragePlans struct {
	CurrentBytes     uint64        `json:"current_bytes"`
	Currency         string        `json:"currency"`
	CountryCode      string        `json:"country_code,omitempty"`
	StoreFrontPrefix string        `json:"store_front_prefix,omitempty"`
	Items            []StoragePlan `json:"items"`
	Error            string        `json:"error,omitempty"`
}

type StorageClient struct {
	http           *http.Client
	session        domain.NativeSessionSecrets
	headers        map[string]string
	headerSource   func(context.Context) (map[string]string, error)
	endpoints      map[string]string
	settingsLoaded bool
}

func NewStorageClient(transport http.RoundTripper, timeout time.Duration, session domain.NativeSessionSecrets, headers map[string]string) *StorageClient {
	endpoints := make(map[string]string, 3)
	for _, key := range []string{"storageInfoURL", "storagePlanURL", "quotaUpdateURL"} {
		if value := session.ServiceDataURLs[key]; value != "" {
			endpoints[key] = value
		}
	}
	return &StorageClient{http: nativeHTTPClient(transport, timeout, false), session: session, headers: headers, endpoints: endpoints}
}

// SetHeaderSource configures an optional per-hop Anisette header source so each
// outbound storage request and retry uses fresh one-time Anisette headers.
func (c *StorageClient) SetHeaderSource(source func(context.Context) (map[string]string, error)) {
	if c != nil {
		c.headerSource = source
	}
}

func (c *StorageClient) requestHeaders(ctx context.Context) (map[string]string, error) {
	if c.headerSource == nil {
		return c.headers, nil
	}
	fresh, err := c.headerSource(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrAnisetteFailed) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrAnisetteFailed, err)
	}
	if len(fresh) == 0 {
		return c.headers, nil
	}
	return mergeFreshAnisetteIntoHeaders(c.headers, fresh), nil
}

func (c *StorageClient) Close() { c.http.CloseIdleConnections() }

func allowedAppleURL(raw string, domains ...string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if len(raw) > 8192 || err != nil || u.Scheme != "https" || u.User != nil ||
		u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return u, true
		}
	}
	return nil, false
}

func (c *StorageClient) resolve(template string) (string, bool) {
	domains := []string{"icloud.com", "apple.com", "icloud.com.cn", "apple.com.cn"}
	original, ok := allowedAppleURL(template, domains...)
	if !ok || strings.Contains(original.Host, "$") {
		return "", false
	}
	escape := func(value string) string { return strings.ReplaceAll(url.QueryEscape(value), "+", "%20") }
	deviceID := lookupFamilyHeader(c.headers, "X-Mme-Device-Id")
	if strings.Contains(template, "$UDID$") && deviceID == "" {
		return "", false
	}
	resolved := strings.NewReplacer(
		"$apple_id$", escape(c.session.AppleID), "$APPLE_ID$", escape(c.session.AppleID),
		"$dsid$", escape(c.session.DSID), "$DS_PRS_ID$", escape(c.session.DSID),
		"$MMeAuthToken$", escape(c.session.MMEAuthToken), "$UDID$", escape(deviceID),
	).Replace(template)
	u, valid := allowedAppleURL(resolved, domains...)
	return resolved, valid && u.Host == original.Host && !strings.Contains(resolved, "$")
}

func plusDocument(data []byte) (map[string]any, bool) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, false
	}
	var doc map[string]any
	if _, err := plist.Unmarshal(data, &doc); err == nil && doc != nil {
		return doc, true
	}
	doc = nil
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&doc); err != nil || doc == nil {
		return nil, false
	}
	return doc, decoder.Decode(new(any)) == io.EOF
}

func plusAmount(value any) (uint64, bool) {
	switch n := value.(type) {
	case uint64:
		return n, true
	case uint:
		return uint64(n), true
	case uint32:
		return uint64(n), true
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	case int32:
		return uint64(n), n >= 0
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n >= float64(1<<63) || math.Trunc(n) != n {
			return 0, false
		}
		return uint64(n), true
	case json.Number:
		return plusAmount(n.String())
	case string:
		trimmed := strings.TrimSpace(n)
		if trimmed == "" {
			return 0, false
		}
		if v, err := strconv.ParseUint(trimmed, 10, 64); err == nil {
			return v, true
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			if !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f < float64(1<<63) && math.Trunc(f) == f {
				return uint64(f), true
			}
		}
		return 0, false
	default:
		return 0, false
	}
}

func plusBool(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0) && v != 0
	case json.Number:
		return plusBool(v.String())
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes":
			return true
		default:
			return false
		}
	default:
		return false
	}
}

// plusAvailableAmount parses Apple's total_available byte field. When an account
// exceeds its storage quota, Apple may return 0 or a negative signed integer;
// negative values are clamped to 0 and reported via overQuota=true.
func plusAvailableAmount(value any) (amount uint64, overQuota bool, ok bool) {
	if v, valid := plusAmount(value); valid {
		return v, false, true
	}
	switch n := value.(type) {
	case int64:
		if n < 0 {
			return 0, true, true
		}
	case int:
		if n < 0 {
			return 0, true, true
		}
	case int32:
		if n < 0 {
			return 0, true, true
		}
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && n < 0 && math.Trunc(n) == n {
			return 0, true, true
		}
	case json.Number:
		return plusAvailableAmount(n.String())
	case string:
		trimmed := strings.TrimSpace(n)
		if trimmed == "" {
			return 0, false, false
		}
		if v, err := strconv.ParseInt(trimmed, 10, 64); err == nil && v < 0 {
			return 0, true, true
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f < 0 && math.Trunc(f) == f {
			return 0, true, true
		}
	}
	return 0, false, false
}

func plusDSID(value any) string {
	switch v := value.(type) {
	case string:
		return domain.NormalizeDSID(v)
	case json.Number:
		return domain.NormalizeDSID(v.String())
	case int:
		if v > 0 {
			return strconv.Itoa(v)
		}
	case int64:
		if v > 0 {
			return strconv.FormatInt(v, 10)
		}
	case uint64:
		if v > 0 {
			return strconv.FormatUint(v, 10)
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 && v < float64(1<<63) && math.Trunc(v) == v {
			return strconv.FormatInt(int64(v), 10)
		}
	}
	return ""
}

func extractMemberDSID(member map[string]any) string {
	if len(member) == 0 {
		return ""
	}
	for _, field := range []string{"member-dsid", "dsid", "memberDsid", "memberDSID", "member_dsid", "prsId", "prs_id", "personId"} {
		if dsid := plusDSID(member[field]); dsid != "" {
			return dsid
		}
	}
	for _, nestedKey := range []string{"member", "user", "owner"} {
		if nested := plusMap(member[nestedKey]); nested != nil {
			for _, field := range []string{"member-dsid", "dsid", "memberDsid", "memberDSID", "member_dsid", "prsId", "prs_id", "personId"} {
				if dsid := plusDSID(nested[field]); dsid != "" {
					return dsid
				}
			}
		}
	}
	return ""
}

func familyUsageBytes(member map[string]any) *int64 {
	return familyUsageBytesDepth(member, 0)
}

func familyUsageBytesDepth(member map[string]any, depth int) *int64 {
	if len(member) == 0 || depth > 2 {
		return nil
	}
	for _, key := range []string{
		"storageUsedBytes", "storage_used_bytes", "storage-used-bytes",
		"usageInBytes", "usage-in-bytes", "usedStorageInBytes",
		"totalUsedBytes", "total_used_bytes",
		"bytesUsed", "usedBytes", "used_bytes", "used-bytes",
		"storage_used", "storageUsed", "total_used", "usedStorage",
	} {
		if amount, ok := plusAmount(member[key]); ok && amount <= 1<<63-1 {
			n := int64(amount)
			return &n
		}
	}
	for _, nestedKey := range []string{
		"memberUsage", "member_usage", "member-usage",
		"storageUsage", "storage_usage", "storage-usage",
		"storageUsageInfo", "storage_usage_info", "storage-usage-info",
		"usage", "storage",
	} {
		if nested := familyObject(member[nestedKey]); len(nested) > 0 {
			if amount := familyUsageBytesDepth(nested, depth+1); amount != nil {
				return amount
			}
		}
	}
	return nil
}

func familyUsageEmail(member map[string]any) string {
	for _, identity := range []map[string]any{member, plusMap(member["member"]), plusMap(member["user"]), plusMap(member["owner"])} {
		for _, key := range []string{"member-apple-id", "appleId", "appleID", "apple_id", "memberAppleID", "email", "emailAddress", "identifier"} {
			value := strings.ToLower(strings.TrimSpace(plusText(identity[key])))
			local, host, ok := strings.Cut(value, "@")
			if ok && local != "" && host != "" && !strings.ContainsAny(value, " \t\r\n") && !strings.Contains(host, "@") {
				return value
			}
		}
	}
	return ""
}

func familyQuotaMemberUsage(storage map[string]any) []domain.FamilyMemberUsage {
	var result []domain.FamilyMemberUsage
	var visit func(any, int)
	visit = func(value any, depth int) {
		if depth > 6 || len(result) == 10 {
			return
		}
		switch node := value.(type) {
		case []any:
			for _, row := range node {
				visit(row, depth+1)
			}
		case map[string]any:
			if depth > 0 {
				key := domain.FamilyUsageKey(familyUsageEmail(node))
				dsidKey := domain.FamilyUsageDSIDKey(extractMemberDSID(node))
				if used := familyUsageBytes(node); (key != "" || dsidKey != "") && used != nil {
					for i := range result {
						prior := &result[i]
						if dsidKey != "" && prior.DSIDKey != "" && prior.DSIDKey != dsidKey {
							continue
						}
						if (dsidKey != "" && prior.DSIDKey == dsidKey) || (key != "" && prior.IdentityKey == key) {
							if prior.DSIDKey == "" {
								prior.DSIDKey = dsidKey
							}
							if prior.IdentityKey == "" {
								prior.IdentityKey = key
							}
							return
						}
					}
					result = append(result, domain.FamilyMemberUsage{IdentityKey: key, DSIDKey: dsidKey, StorageUsedBytes: *used})
					return
				}
			}
			for _, name := range []string{
				"family_members", "familyMembers", "family-members", "members", "participants",
				"family_usage", "family_storage_usage", "memberUsage", "member_usage", "member-usage",
				"memberStorageUsage", "member_storage_usage", "storageUsageByMember",
				"familyUsageInfo", "family_usage_info", "family-usage-info",
				"storageUsageInfo", "storage_usage_info", "storage-usage-info",
				"quota_info_in_bytes", "family_storage_info", "familyStorage", "family_storage", "storage_data", "storage", "data",
			} {
				visit(node[name], depth+1)
			}
		}
	}
	visit(storage, 0)
	return result
}

func plusMap(value any) map[string]any {
	result, _ := value.(map[string]any)
	return result
}

func plusText(value any) string {
	result, _ := value.(string)
	return result
}

func plusReadWithBuilder(ctx context.Context, client *http.Client, idempotent bool, buildReq func() (*http.Request, error)) ([]byte, http.Header, int, error) {
	var buildErr error
	resp, err := doNativeWithTransientRetry(ctx, client, idempotent, func() (*http.Request, error) {
		buildErr = nil
		req, err := buildReq()
		if err != nil {
			buildErr = err
			return nil, err
		}
		return req, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, 0, ctx.Err()
		}
		if buildErr != nil {
			return nil, nil, 0, buildErr
		}
		return nil, nil, 0, ErrUpstreamService
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlusBody+1))
	if err != nil || len(body) > maxPlusBody {
		clear(body)
		return nil, resp.Header, resp.StatusCode, ErrUpstreamService
	}
	return body, resp.Header, resp.StatusCode, nil
}

func plusRead(client *http.Client, req *http.Request) ([]byte, http.Header, int, error) {
	ctx := req.Context()
	idempotent := req.Method == http.MethodGet || req.Method == http.MethodHead
	canReplay := req.Body == nil || req.GetBody != nil
	if canReplay {
		attempt := 0
		return plusReadWithBuilder(ctx, client, idempotent, func() (*http.Request, error) {
			attempt++
			if attempt == 1 {
				return req, nil
			}
			cloned := req.Clone(ctx)
			if req.Body != nil {
				b, bodyErr := req.GetBody()
				if bodyErr != nil {
					return nil, bodyErr
				}
				cloned.Body = b
			}
			return cloned, nil
		})
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, 0, ctx.Err()
		}
		return nil, nil, 0, ErrUpstreamService
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlusBody+1))
	if err != nil || len(body) > maxPlusBody {
		clear(body)
		return nil, resp.Header, resp.StatusCode, ErrUpstreamService
	}
	return body, resp.Header, resp.StatusCode, nil
}

func (c *StorageClient) request(ctx context.Context, method, endpoint string, storefront bool) ([]byte, http.Header, int, error) {
	if numericDSID(c.session.DSID) == "" || c.session.ADSID == "" || c.session.MMEAuthToken == "" {
		return nil, nil, 0, ErrNativeSessionExpired
	}
	idempotent := method == http.MethodGet || method == http.MethodHead
	body, header, status, err := plusReadWithBuilder(ctx, c.http, idempotent, func() (*http.Request, error) {
		reqHeaders, hErr := c.requestHeaders(ctx)
		if hErr != nil {
			return nil, hErr
		}
		req, reqErr := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if reqErr != nil {
			return nil, ErrUpstreamService
		}
		for _, key := range []string{"X-Apple-MD", "X-Apple-MD-M", "X-Apple-MD-RINFO", "X-Apple-MD-LU", "X-Apple-I-MD", "X-Apple-I-MD-M", "X-Apple-I-MD-RINFO", "X-Apple-I-MD-LU", "X-Apple-I-Client-Time", "X-Apple-I-TimeZone", "X-Apple-Locale", "X-Apple-I-SRL-NO", "X-MMe-Device-Id", "X-MMe-Client-Info", "X-Apple-Requested-Partition"} {
			if value := lookupFamilyHeader(reqHeaders, key); value != "" {
				if strings.EqualFold(key, "X-MMe-Client-Info") {
					value = normalizeGSAClientInfo(value)
				}
				req.Header.Set(key, value)
			}
		}
		for _, pair := range [][2]string{{"X-Apple-MD", "X-Apple-I-MD"}, {"X-Apple-MD-M", "X-Apple-I-MD-M"}, {"X-Apple-MD-RINFO", "X-Apple-I-MD-RINFO"}, {"X-Apple-MD-LU", "X-Apple-I-MD-LU"}} {
			if value := lookupFamilyHeader(reqHeaders, pair[0]); value != "" {
				req.Header.Set(pair[0], value)
			} else if value := lookupFamilyHeader(reqHeaders, pair[1]); value != "" {
				req.Header.Set(pair[0], value)
			}
		}
		if req.URL != nil {
			host := strings.ToLower(req.URL.Hostname())
			if host == "icloud.com.cn" || strings.HasSuffix(host, ".icloud.com.cn") ||
				host == "apple.com.cn" || strings.HasSuffix(host, ".apple.com.cn") {
				req.Header.Set("X-Apple-Requested-Partition", "1")
			} else if req.Header.Get("X-Apple-Requested-Partition") == "1" {
				req.Header.Del("X-Apple-Requested-Partition")
			}
		}
		req.Header.Set("X-Apple-ADSID", c.session.ADSID)
		persona := devicePersonaFromHeaders(reqHeaders)
		ua := persona.HardwareProfile.HelperUserAgent
		req.Header.Set("User-Agent", ua)
		if storefront {
			if suffix := providerNetworkUA.FindStringSubmatch(ua); len(suffix) == 2 {
				ua = "com.apple.iCloudSettings/1.0 " + suffix[1]
			}
			req.Header.Set("User-Agent", ua)
			req.Header.Set("Accept", "text/html, application/xhtml+xml")
			req.Header.Set("Accept-Language", persona.Route.Language)
			req.Header.Set("X-Mme-Timezone", persona.Route.Timezone)
			if token := c.session.GSTokens[TokenStorageBuy]; token != "" {
				req.Header.Set("X-Apple-GS-Token", base64.StdEncoding.EncodeToString([]byte(c.session.ADSID+":"+token)))
			}
		} else {
			req.SetBasicAuth(c.session.DSID, c.session.MMEAuthToken)
			req.Header.Set("Accept", "application/x-plist, application/json")
			req.Header.Set("X-MMe-Language", primaryLanguage(persona.Route.Language))
			if country := lookupFamilyHeader(reqHeaders, "X-Apple-I-Country"); country != "" {
				req.Header.Set("X-MMe-Country", country)
			} else if country := c.session.ServiceDataURLs["nativeCountry"]; country != "" {
				req.Header.Set("X-MMe-Country", country)
			}
		}
		return req, nil
	})
	if status == http.StatusTooManyRequests {
		clear(body)
		return nil, header, status, retryError(ErrRateLimited, header)
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusMisdirectedRequest || status == 450 {
		clear(body)
		return nil, header, status, &nativeHTTPAuthError{statusCode: status}
	}
	return body, header, status, err
}

func quotaEndpoints(doc map[string]any) map[string]string {
	result := make(map[string]string)
	for _, block := range []map[string]any{
		plusMap(doc["com.apple.Dataclass.Quota"]),
		plusMap(plusMap(doc["mme-info"])["quota"]),
		plusMap(plusMap(doc["config"])["com.apple.Dataclass.Quota"]),
		plusMap(plusMap(doc["service-data"])["com.apple.Dataclass.Quota"]),
		plusMap(plusMap(plusMap(doc["delegates"])["com.apple.mobileme"])["service-data"]),
		doc,
	} {
		if nested := plusMap(block["com.apple.Dataclass.Quota"]); nested != nil {
			block = nested
		}
		for _, key := range []string{"storageInfoURL", "storagePlanURL", "quotaUpdateURL"} {
			if value := plusText(block[key]); result[key] == "" && value != "" {
				result[key] = value
			}
		}
	}
	// Delegate and settings responses have used additional nested quota containers.
	var visit func(map[string]any, int)
	visit = func(block map[string]any, depth int) {
		if depth > 8 {
			return
		}
		for _, key := range []string{"storageInfoURL", "storagePlanURL", "quotaUpdateURL"} {
			if value := plusText(block[key]); result[key] == "" && value != "" {
				result[key] = value
			}
		}
		for _, value := range block {
			if nested := plusMap(value); nested != nil {
				visit(nested, depth+1)
			}
		}
	}
	visit(doc, 0)
	return result
}

func (c *StorageClient) loadSettings(ctx context.Context) error {
	if c.settingsLoaded {
		return nil
	}
	// setup.icloud.com.cn/setup/get_account_settings returns HTTP 401 "Not Implemented";
	// global setup.icloud.com serves CN partition URLs when native CN headers are present.
	settingsURL := storageSettingsURL
	body, headers, status, err := c.request(ctx, http.MethodPost, settingsURL, false)
	if err == nil && status == http.StatusConflict {
		clear(body)
		body, headers, status, err = c.request(ctx, http.MethodGet, settingsURL, false)
	}
	defer clear(body)
	if err != nil {
		return storagePlanFailure("account-settings", "settings-request", status, headers, err)
	}
	doc, ok := plusDocument(body)
	if status != http.StatusOK || !ok || !delegateAccepted(doc) {
		return storagePlanFailure("account-settings", "settings-decode", status, headers, ErrStorageUnavailable)
	}
	for key, value := range quotaEndpoints(doc) {
		if c.endpoints[key] == "" {
			c.endpoints[key] = value
		}
	}
	c.settingsLoaded = true
	return nil
}

func (c *StorageClient) FetchStorageInfo(ctx context.Context) (StorageInfo, error) {
	if c.endpoints["storageInfoURL"] == "" {
		if err := c.loadSettings(ctx); err != nil {
			return StorageInfo{}, err
		}
	}
	template := c.endpoints["storageInfoURL"]
	if template == "" {
		template = "https://p01-quota.icloud.com/quotaservice/external/ios/$dsid$/storageUsageInfo"
	}
	endpoint, ok := c.resolve(template)
	if !ok {
		return StorageInfo{}, ErrStorageUnavailable
	}
	body, _, status, err := c.request(ctx, http.MethodGet, endpoint, false)
	defer clear(body)
	if err != nil {
		return StorageInfo{}, err
	}
	doc, ok := plusDocument(body)
	if !ok || status != http.StatusOK || !delegateAccepted(doc) {
		return StorageInfo{}, ErrStorageUnavailable
	}
	storage := plusMap(doc["storage_data"])
	quota := plusMap(storage["quota_info_in_bytes"])
	total, totalOK := plusAmount(quota["total_quota"])
	used, usedOK := plusAmount(quota["total_used"])
	available, availNegative, availableOK := plusAvailableAmount(quota["total_available"])
	if !(totalOK && usedOK && availableOK) {
		return StorageInfo{}, ErrStorageUnavailable
	}
	quotaStatus := plusMap(doc["quota_status"])
	overQuota := plusBool(quotaStatus["over_quota"]) || plusBool(quota["over_quota"]) || availNegative || (total > 0 && (available == 0 || used >= total))
	paid, _ := plusAmount(plusMap(storage["storage_info_in_bytes"])["commerce_storage_in_bytes"])
	_, hasPlan := c.resolve(c.endpoints["storagePlanURL"])
	if !hasPlan {
		_, hasPlan = c.resolve(c.endpoints["quotaUpdateURL"])
	}
	return StorageInfo{Available: true, OverQuota: overQuota, TotalBytes: total, UsedBytes: used, AvailableBytes: available, PaidBytes: paid, PlanEndpointAvailable: hasPlan, MemberUsage: familyQuotaMemberUsage(doc)}, nil
}

var storageStoreMarkets = map[string]struct{ currency, storefront string }{
	"CN": {"CNY", "143465"}, "US": {"USD", "143441"}, "HK": {"HKD", "143463"},
	"TW": {"TWD", "143470"}, "JP": {"JPY", "143462"}, "SG": {"SGD", "143464"},
	"GB": {"GBP", "143444"}, "CA": {"CAD", "143455"}, "AU": {"AUD", "143460"},
	"KR": {"KRW", "143466"}, "TR": {"TRY", "143480"}, "NG": {"NGN", "143561"},
	"MY": {"MYR", "143473"}, "DE": {"EUR", "143443"}, "FR": {"EUR", "143442"},
	"IT": {"EUR", "143450"}, "ES": {"EUR", "143454"}, "NL": {"EUR", "143452"},
	"AT": {"EUR", "143445"}, "BE": {"EUR", "143446"}, "FI": {"EUR", "143447"},
	"GR": {"EUR", "143448"}, "IE": {"EUR", "143449"}, "LU": {"EUR", "143451"},
	"PT": {"EUR", "143453"}, "NZ": {"NZD", "143461"}, "DK": {"DKK", "143458"},
	"NO": {"NOK", "143457"}, "SE": {"SEK", "143456"}, "CH": {"CHF", "143459"},
	"IN": {"INR", "143467"}, "MX": {"MXN", "143468"}, "RU": {"RUB", "143469"},
	"ID": {"IDR", "143476"}, "PH": {"PHP", "143474"}, "TH": {"THB", "143475"},
	"VN": {"VND", "143471"}, "ZA": {"ZAR", "143472"}, "BR": {"BRL", "143503"},
	"AE": {"AED", "143481"}, "SA": {"SAR", "143479"}, "IL": {"ILS", "143491"},
	"PL": {"PLN", "143478"}, "CZ": {"CZK", "143489"}, "HU": {"HUF", "143482"},
	"RO": {"RON", "143487"}, "CL": {"CLP", "143483"}, "CO": {"COP", "143501"},
	"PE": {"PEN", "143507"}, "EG": {"EGP", "143516"}, "PK": {"PKR", "143477"},
	"MO": {"USD", "143515"}, "AR": {"ARS", "143505"}, "QA": {"QAR", "143498"},
	"KW": {"KWD", "143493"}, "BH": {"BHD", "143559"}, "OM": {"OMR", "143562"},
	"UA": {"UAH", "143492"}, "KZ": {"KZT", "143517"}, "BG": {"BGN", "143526"},
	"HR": {"EUR", "143494"}, "SI": {"EUR", "143499"}, "SK": {"EUR", "143496"},
	"LT": {"EUR", "143520"}, "LV": {"EUR", "143519"}, "EE": {"EUR", "143518"},
	"CY": {"EUR", "143557"}, "MT": {"EUR", "143521"}, "IS": {"ISK", "143558"},
	"CR": {"CRC", "143495"}, "PA": {"USD", "143485"}, "EC": {"USD", "143509"},
	"DO": {"DOP", "143508"}, "UY": {"UYU", "143514"}, "JO": {"JOD", "143528"},
	"KE": {"KES", "143529"}, "GH": {"GHS", "143573"}, "TZ": {"TZS", "143572"},
	"LK": {"LKR", "143486"},
}

func StoreCountryCurrency(country string) string {
	return storageStoreMarkets[strings.ToUpper(strings.TrimSpace(country))].currency
}

// StoreCountryMarket returns the ISO-4217 currency and 6-digit Apple storefront
// prefix for a known ISO-3166-1 alpha-2 country code.
func StoreCountryMarket(country string) (currency, storefront string) {
	m := storageStoreMarkets[strings.ToUpper(strings.TrimSpace(country))]
	return m.currency, m.storefront
}

// UniqueCurrencyCountry returns the country code and 6-digit storefront prefix
// ONLY when exactly one country in storageStoreMarkets uses the given currency.
// Shared currencies (e.g. EUR, USD) and unknown currencies return ("", "").
func UniqueCurrencyCountry(currency string) (country, storefront string) {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == "" {
		return "", ""
	}
	var matchedCountry, matchedStorefront string
	count := 0
	for code, market := range storageStoreMarkets {
		if market.currency == cur {
			matchedCountry = code
			matchedStorefront = market.storefront
			count++
			if count > 1 {
				return "", ""
			}
		}
	}
	if count == 1 {
		return matchedCountry, matchedStorefront
	}
	return "", ""
}

func StorefrontMarket(storefront string) (region, currency string) {
	region = storeFrontCountry(strings.TrimSpace(storefront))
	return region, StoreCountryCurrency(region)
}

// ParseStorefrontPlans decodes the native storage quote without requesting Apple.
func ParseStorefrontPlans(body []byte) (StoragePlans, error) {
	if len(body) > maxPlusBody {
		return StoragePlans{}, ErrPlansUnavailable
	}
	return parseStorefrontPlans(body)
}

func storeFrontCountry(front string) string {
	if !storeFrontPattern.MatchString(front) {
		return ""
	}
	for country, market := range storageStoreMarkets {
		if market.storefront == front[:6] {
			return country
		}
	}
	return ""
}

// StorageOfferBytes returns zero for unknown offers, including other billing periods.
func StorageOfferBytes(offer string) uint64 {
	switch offer {
	case Offer50GB:
		return Bytes50GB
	case Offer200GB:
		return Bytes200GB
	case Offer2TB:
		return Bytes2TB
	default:
		return 0
	}
}

func storageCurrencyMillisFactor(currency string) int64 {
	switch giftCardCurrencyMinorDigits(currency) {
	case 0:
		return 1000
	case 3:
		return 1
	default:
		return 10
	}
}

func SupportedStorageOffer(offer, currency string, bytes uint64, price int64) bool {
	// Storefront prices must round-trip between minor units and thousandths (10^(3-minorDigits)).
	factor := storageCurrencyMillisFactor(currency)
	return bytes != 0 && StorageOfferBytes(offer) == bytes && price > 0 && price <= math.MaxInt64/factor &&
		currency != "" && knownStoreCurrency(currency) == currency
}

func (p *StoragePlan) setDisplay() {
	if p.Currency == "" || p.PriceMinor < 0 {
		return
	}
	switch giftCardCurrencyMinorDigits(p.Currency) {
	case 0:
		p.PriceDisplay = fmt.Sprintf("%s %d", p.Currency, p.PriceMinor)
	case 3:
		p.PriceDisplay = fmt.Sprintf("%s %d.%03d", p.Currency, p.PriceMinor/1000, p.PriceMinor%1000)
	default:
		p.PriceDisplay = fmt.Sprintf("%s %d.%02d", p.Currency, p.PriceMinor/100, p.PriceMinor%100)
	}
}

func parseStorefrontPlans(body []byte) (StoragePlans, error) {
	result := StoragePlans{Items: []StoragePlan{}}
	scanner := html.NewTokenizer(bytes.NewReader(body))
	seen := make(map[StoragePlan]bool)
	prices := make(map[string]int64)
	var country string
	var countryConflict bool
	for tt := scanner.Next(); tt != html.ErrorToken; tt = scanner.Next() {
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		tag := scanner.Token()
		for _, attr := range tag.Attr {
			if attr.Key != "value" && attr.Key != "href" {
				continue
			}
			u, err := url.Parse(attr.Val)
			if err != nil || u.Path != storeBuyPath {
				continue
			}
			if u.Host != "" || u.Scheme != "" {
				if _, ok := allowedAppleURL(attr.Val, "itunes.apple.com"); !ok {
					continue
				}
			}
			q, err := url.ParseQuery(u.RawQuery)
			if err != nil || !uniquePlusValues(q) {
				continue
			}
			size, sizeErr := strconv.ParseUint(q.Get("storagePlanInBytes"), 10, 64)
			price, priceErr := strconv.ParseUint(q.Get("price"), 10, 63)
			id := q.Get("offerName")
			if sizeErr != nil || priceErr != nil || size == 0 || (id != "" && !safePlanID.MatchString(id)) {
				continue
			}
			cc := strings.TrimSpace(q.Get("cc"))
			switch {
			case cc == "":
				countryConflict = true
			case country == "":
				country = cc
			case country != cc:
				countryConflict = true
			}
			currency := StoreCountryCurrency(q.Get("cc"))
			factor := uint64(storageCurrencyMillisFactor(currency))
			p := StoragePlan{ID: id, Bytes: size, Currency: currency,
				PriceMinor: int64(price / factor), Available: id != "" && size > 5<<30}
			if strings.HasSuffix(id, "_monthly") {
				p.Period = "month"
			}
			p.SupportedForPurchase = p.Available && price%factor == 0 && q.Get("salableAdamId") == strconv.Itoa(StoreProductID) &&
				SupportedStorageOffer(p.ID, p.Currency, p.Bytes, p.PriceMinor)
			if p.SupportedForPurchase {
				if prior, ok := prices[id]; ok && prior != p.PriceMinor {
					prices[id] = 0 // Conflicting quotes stay display-only, even if a price repeats.
				} else {
					prices[id] = p.PriceMinor
				}
			}
			p.setDisplay()
			if result.Currency == "" {
				result.Currency = p.Currency
			}
			if result.CurrentBytes == 0 && !p.Available {
				result.CurrentBytes = p.Bytes
			}
			if !seen[p] && len(result.Items) < 100 {
				result.Items = append(result.Items, p)
				seen[p] = true
			}
		}
	}
	if len(result.Items) == 0 || countryConflict {
		return StoragePlans{Items: []StoragePlan{}}, ErrPlansUnavailable
	}
	if cc := strings.ToUpper(strings.TrimSpace(country)); len(cc) == 2 &&
		cc[0] >= 'A' && cc[0] <= 'Z' && cc[1] >= 'A' && cc[1] <= 'Z' {
		result.CountryCode = cc
		if _, sf := StoreCountryMarket(cc); sf != "" {
			result.StoreFrontPrefix = sf
		}
	}
	for i := range result.Items {
		if prices[result.Items[i].ID] == 0 {
			result.Items[i].SupportedForPurchase = false
		}
	}
	return result, nil
}

func uniquePlusValues(values url.Values) bool {
	for _, list := range values {
		if len(list) != 1 {
			return false
		}
	}
	return true
}

func (c *StorageClient) FetchStorefrontPlanInfo(ctx context.Context) (StoragePlans, error) {
	query := url.Values{"appleId": {c.session.AppleID}, "dsid": {c.session.DSID}, "authToken": {c.session.MMEAuthToken}}
	return c.fetchHTMLPlanInfo(ctx, storeOffersURL+"?"+query.Encode(), "storefront")
}

func (c *StorageClient) fetchHTMLPlanInfo(ctx context.Context, endpoint, source string) (StoragePlans, error) {
	body, headers, status, err := c.request(ctx, http.MethodGet, endpoint, true)
	defer clear(body)
	if err != nil {
		stage := "plan-transport"
		if status != 0 {
			stage = "plan-response"
		}
		return StoragePlans{}, storagePlanFailure(source, stage, status, headers, err)
	}
	if status != http.StatusOK {
		return StoragePlans{}, storagePlanFailure(source, "plan", status, headers, nil)
	}
	plans, err := parseStorefrontPlans(body)
	if err != nil {
		return StoragePlans{}, storagePlanFailure(source, "plan-decode", status, headers, err)
	}
	return plans, nil
}

func (c *StorageClient) FetchQuotaUpdatePlanInfo(ctx context.Context) (StoragePlans, error) {
	if c.endpoints["quotaUpdateURL"] == "" {
		return StoragePlans{}, storagePlanFailure("quota-update", "configuration", 0, nil, nil)
	}
	endpoint, ok := c.resolve(c.endpoints["quotaUpdateURL"])
	if !ok {
		return StoragePlans{}, storagePlanFailure("quota-update", "endpoint", 0, nil, nil)
	}
	return c.fetchHTMLPlanInfo(ctx, endpoint, "quota-update")
}

// FetchPlanInfo applies the same native quote selection before display and purchase.
func (c *StorageClient) FetchPlanInfo(ctx context.Context) (StoragePlans, error) {
	if c.endpoints["quotaUpdateURL"] == "" && c.endpoints["storagePlanURL"] == "" {
		if err := c.loadSettings(ctx); err != nil {
			return StoragePlans{}, err
		}
	}
	if c.endpoints["quotaUpdateURL"] != "" {
		plans, err := c.FetchQuotaUpdatePlanInfo(ctx)
		var failure *StorageUpstreamError
		if errors.As(err, &failure) && failure.Stage == "plan-decode" {
			return c.FetchStorefrontPlanInfo(ctx)
		}
		return plans, err
	}
	plans, err := c.FetchStoragePlanInfo(ctx)
	var failure *StorageUpstreamError
	if errors.As(err, &failure) && failure.Stage == "configuration" {
		return c.FetchStorefrontPlanInfo(ctx)
	}
	return plans, err
}

func normalizedPlanKey(key string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(key))
}

func parseQuotaPlans(doc map[string]any) (StoragePlans, error) {
	empty := StoragePlans{Items: []StoragePlan{}}
	var walk func(map[string]any, int)
	walk = func(block map[string]any, depth int) {
		if depth > 8 || len(empty.Items) >= 100 {
			return
		}
		for key, value := range block {
			switch normalizedPlanKey(key) {
			case "currentquota", "currentbytes", "totalquota":
				if empty.CurrentBytes == 0 {
					empty.CurrentBytes, _ = plusAmount(value)
				}
			case "currency", "currencycode", "country", "region":
				if empty.Currency == "" {
					empty.Currency = knownStoreCurrency(plusText(value))
				}
			}
			switch child := value.(type) {
			case map[string]any:
				walk(child, depth+1)
			case []any:
				for _, item := range child {
					if plan, ok := quotaPlan(plusMap(item)); ok && len(empty.Items) < 100 {
						empty.Items = append(empty.Items, plan)
					}
				}
			}
		}
	}
	walk(doc, 0)
	for i := range empty.Items {
		p := &empty.Items[i]
		if p.Currency == "" {
			p.Currency = empty.Currency
		}
		p.setDisplay()
	}
	if len(empty.Items) == 0 {
		return empty, ErrPlansUnavailable
	}
	return empty, nil
}

func knownStoreCurrency(value string) string {
	for _, market := range storageStoreMarkets {
		if market.currency == value {
			return value
		}
	}
	switch value {
	case "BIF", "CLP", "DJF", "GNF", "ISK", "JPY", "KMF", "KRW", "PYG", "RWF", "TWD", "UGX", "VND", "VUV", "XAF", "XOF", "XPF",
		"BHD", "IQD", "JOD", "KWD", "LYD", "OMR", "TND":
		return value
	}
	return StoreCountryCurrency(value)
}

func quotaPlan(block map[string]any) (StoragePlan, bool) {
	var plan StoragePlan
	for key, value := range block {
		switch normalizedPlanKey(key) {
		case "id", "sku", "productid", "planid", "offername":
			if id := plusText(value); safePlanID.MatchString(id) {
				plan.ID = id
			}
		case "bytes", "capacity", "capacitybytes", "quotabytes", "storagebytes", "storagecapacity", "storageplaninbytes":
			if n, ok := plusAmount(value); ok {
				plan.Bytes = n
			}
		case "price", "amount", "priceinminorunits", "priceminor":
			if n, ok := plusAmount(value); ok && n <= uint64(1<<63-1) {
				plan.PriceMinor = int64(n)
			}
		case "currency", "currencycode", "cc":
			plan.Currency = knownStoreCurrency(plusText(value))
		case "period", "billingperiod", "billingcycle":
			switch plusText(value) {
			case "month", "monthly":
				plan.Period = "month"
			case "year", "yearly":
				plan.Period = "year"
			}
		case "available", "isavailable", "purchasable":
			plan.Available, _ = value.(bool)
		}
	}
	return plan, plan.Bytes > 0 && (plan.ID != "" || plan.PriceMinor != 0 || plan.Currency != "")
}

func (c *StorageClient) FetchStoragePlanInfo(ctx context.Context) (StoragePlans, error) {
	if c.endpoints["storagePlanURL"] == "" {
		if err := c.loadSettings(ctx); err != nil {
			return StoragePlans{}, err
		}
	}
	endpoint, ok := c.resolve(c.endpoints["storagePlanURL"])
	if c.endpoints["storagePlanURL"] == "" {
		return StoragePlans{}, storagePlanFailure("storage-plan", "configuration", 0, nil, nil)
	}
	if !ok {
		return StoragePlans{}, storagePlanFailure("storage-plan", "endpoint", 0, nil, nil)
	}
	body, headers, status, err := c.request(ctx, http.MethodGet, endpoint, false)
	defer clear(body)
	if err != nil {
		return StoragePlans{}, storagePlanFailure("storage-plan", "plan-response", status, headers, err)
	}
	if status != http.StatusOK {
		return StoragePlans{}, storagePlanFailure("storage-plan", "plan", status, headers, nil)
	}
	doc, ok := plusDocument(body)
	if !ok || !delegateAccepted(doc) {
		return StoragePlans{}, storagePlanFailure("storage-plan", "plan-decode", status, headers, nil)
	}
	plans, err := parseQuotaPlans(doc)
	if err != nil {
		return StoragePlans{}, storagePlanFailure("storage-plan", "plan-decode", status, headers, err)
	}
	return plans, nil
}
