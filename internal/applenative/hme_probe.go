package applenative

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"howett.net/plist"

	"icloud-api/internal/domain"
)

const (
	HMEProbeModeReadOnly     = "readonly"
	HMEProbeModeSingleCreate = "single-create"

	HMEProbeChannelGSAPrivateEmail = "gsa_private_email"
	HMEProbeChannelGSARegisterHME  = "gsa_register_hme"
	HMEProbeChannelMailDomainWSGS  = "maildomainws_gs"

	gsaPrivateEmailFetchURL = "https://gsa.apple.com/appleid/account/manage/email/private/fetch"
	gsaPrivateEmailAddURL   = "https://gsa.apple.com/appleid/account/manage/email/private/add"
	gsaHMEFetchListURL      = "https://gsa.apple.com/grandslam/ws/hme/fetchHmeList"
	gsaHMERegisterURL       = "https://gsa.apple.com/grandslam/ws/hme/registerHme"

	maxHMEProbeBodyBytes = 64 << 10
)

// HMEProbeOptions controls an on-demand, zero-persistence native HME channel probe.
// Probes are strictly manual CLI diagnostics: single-shot, zero retries, zero DB writes,
// and fail-fast circuit breaking on any 401/403/412/421/429 upstream signal.
type HMEProbeOptions struct {
	Mode     string
	Channels []string
	Timeout  time.Duration

	// test-only overrides (unexported; nil in all production calls).
	testEndpointOverrides map[string]string
	testSkipURLAllowlist  bool
}

// HMEProbeChannelResult is a strictly redacted diagnostic record for one probe attempt.
// It never contains emails, local-parts, DSIDs, tokens, cookies, or raw error text.
type HMEProbeChannelResult struct {
	Channel          string   `json:"channel"`
	Mode             string   `json:"mode"`
	Method           string   `json:"method,omitempty"`
	Host             string   `json:"host,omitempty"`
	EndpointPath     string   `json:"endpoint_path,omitempty"`
	HTTPStatus       int      `json:"http_status,omitempty"`
	ContentType      string   `json:"content_type,omitempty"`
	TokenSource      string   `json:"token_source,omitempty"`
	Success          *bool    `json:"success,omitempty"`
	ErrorCode        string   `json:"error_code,omitempty"`
	TopKeys          []string `json:"top_keys,omitempty"`
	TopKeyCount      int      `json:"top_key_count,omitempty"`
	ResultKeys       []string `json:"result_keys,omitempty"`
	ResultKeyCount   int      `json:"result_key_count,omitempty"`
	ItemCount        int      `json:"item_count,omitempty"`
	AddressDomain    string   `json:"address_domain,omitempty"`
	LatencyMS        int64    `json:"latency_ms,omitempty"`
	Skipped          bool     `json:"skipped,omitempty"`
	SkipReason       string   `json:"skip_reason,omitempty"`
	CircuitTriggered bool     `json:"circuit_triggered,omitempty"`
}

// HMEProbeReport aggregates redacted results from one manual probe run.
type HMEProbeReport struct {
	AccountID            int64                   `json:"account_id,omitempty"`
	Mode                 string                  `json:"mode"`
	StartedAt            time.Time               `json:"started_at"`
	CompletedAt          time.Time               `json:"completed_at"`
	CircuitBroken        bool                    `json:"circuit_broken"`
	CircuitReason        string                  `json:"circuit_reason,omitempty"`
	HasPremiumMailURL    bool                    `json:"has_premium_mail_url"`
	HasDeviceIdentityTok bool                    `json:"has_device_identity_token"`
	HasGSAAppSession     bool                    `json:"has_gsa_app_session"`
	HasCachedMailGSToken bool                    `json:"has_cached_mail_gs_token"`
	AuthoritativeRegion  string                  `json:"authoritative_region,omitempty"`
	DelegateProfile      string                  `json:"delegate_profile,omitempty"`
	Results              []HMEProbeChannelResult `json:"results"`
}

func DefaultHMEProbeChannels() []string {
	return []string{
		HMEProbeChannelGSAPrivateEmail,
		HMEProbeChannelGSARegisterHME,
		HMEProbeChannelMailDomainWSGS,
	}
}

func NormalizeHMEProbeMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", HMEProbeModeReadOnly:
		return HMEProbeModeReadOnly, nil
	case HMEProbeModeSingleCreate:
		return HMEProbeModeSingleCreate, nil
	default:
		return "", fmt.Errorf("不支持的探针模式 %q（仅支持 readonly 或 single-create）", raw)
	}
}

func NormalizeHMEProbeChannels(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return DefaultHMEProbeChannels(), nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			ch := strings.ToLower(strings.TrimSpace(part))
			if ch == "" || ch == "all" {
				if ch == "all" {
					return DefaultHMEProbeChannels(), nil
				}
				continue
			}
			switch ch {
			case HMEProbeChannelGSAPrivateEmail, HMEProbeChannelGSARegisterHME, HMEProbeChannelMailDomainWSGS:
				if _, exists := seen[ch]; !exists {
					seen[ch] = struct{}{}
					out = append(out, ch)
				}
			default:
				return nil, fmt.Errorf("不支持的探针通道 %q（可选：%s）", ch, strings.Join(DefaultHMEProbeChannels(), ", "))
			}
		}
	}
	if len(out) == 0 {
		return DefaultHMEProbeChannels(), nil
	}
	return out, nil
}

// ProbeNativeHMEChannels executes single-shot, zero-retry, zero-persistence probes
// across the selected candidate Apple native HME endpoints using an existing decrypted
// native session in memory.
func ProbeNativeHMEChannels(
	ctx context.Context,
	transport http.RoundTripper,
	headers func(context.Context) (map[string]string, error),
	pushToken []byte,
	session domain.NativeSessionSecrets,
	opts HMEProbeOptions,
) (HMEProbeReport, error) {
	mode, err := NormalizeHMEProbeMode(opts.Mode)
	if err != nil {
		return HMEProbeReport{}, err
	}
	channels, err := NormalizeHMEProbeChannels(opts.Channels)
	if err != nil {
		return HMEProbeReport{}, err
	}
	if mode == HMEProbeModeSingleCreate && len(channels) != 1 {
		return HMEProbeReport{}, errors.New("single-create 模式强制只允许指定单条通道（--channel）以防并发/连发触发风控")
	}
	if headers == nil {
		return HMEProbeReport{}, errors.New("缺少 Anisette 请求头提供器")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}

	report := HMEProbeReport{
		Mode:                 mode,
		StartedAt:            time.Now().UTC(),
		HasPremiumMailURL:    strings.TrimSpace(session.ServiceDataURLs["premiumMailSettingsURL"]) != "",
		HasDeviceIdentityTok: strings.TrimSpace(session.DeviceIdentityToken) != "" || strings.TrimSpace(session.GSTokens[TokenAppleIDAuth]) != "",
		HasGSAAppSession:     session.GSAAppSession != nil && strings.TrimSpace(session.GSAAppSession.IdentityToken) != "" && len(session.GSAAppSession.SessionKey) == 32 && len(session.GSAAppSession.Ticket) > 0,
		HasCachedMailGSToken: strings.TrimSpace(session.GSTokens[TokenICloudMail]) != "",
		AuthoritativeRegion:  session.AuthoritativeRegion(),
		DelegateProfile:      strings.TrimSpace(session.DelegateProfile),
		Results:              make([]HMEProbeChannelResult, 0, len(channels)),
	}

	httpClient := nativeHTTPClient(wrapNativeAppleTransport(transport), timeout, true)
	defer httpClient.CloseIdleConnections()

	gsaClient := NewGSAClient(transport, timeout, headers)
	defer gsaClient.Close()
	if len(pushToken) == 32 {
		gsaClient.SetPushToken(pushToken)
	}

	// Keep in-memory tokens ephemeral to this single probe call and scrub them on exit.
	type probeTokenFailure struct {
		code    string
		circuit bool
	}
	ephemeralTokens := make(map[string]string, 2)
	failedTokens := make(map[string]probeTokenFailure, 2)
	defer func() {
		for k := range ephemeralTokens {
			ephemeralTokens[k] = ""
			delete(ephemeralTokens, k)
		}
	}()

	resolveToken := func(service string) (token string, source string, circuit bool, errCode string) {
		if service == TokenAppleIDAuth {
			if cached := strings.TrimSpace(session.DeviceIdentityToken); cached != "" {
				return cached, "cached_device_identity", false, ""
			}
		}
		if cached := strings.TrimSpace(session.GSTokens[service]); cached != "" {
			return cached, "cached_gs_token", false, ""
		}
		if cached := strings.TrimSpace(ephemeralTokens[service]); cached != "" {
			return cached, "memory_exchanged", false, ""
		}
		if prevFail, failed := failedTokens[service]; failed {
			return "", "exchange_failed_cached", prevFail.circuit, prevFail.code
		}
		if session.GSAAppSession == nil || strings.TrimSpace(session.ADSID) == "" ||
			strings.TrimSpace(session.GSAAppSession.IdentityToken) == "" ||
			len(session.GSAAppSession.SessionKey) != 32 || len(session.GSAAppSession.Ticket) == 0 {
			return "", "unavailable", false, "missing_gsa_app_session"
		}
		tok, exErr := gsaClient.fetchProbeServiceToken(ctx, session.ADSID, *session.GSAAppSession, service)
		if exErr != nil {
			code, trig := classifyProbeError(exErr)
			failedTokens[service] = probeTokenFailure{code: code, circuit: trig}
			return "", "exchange_failed", trig, code
		}
		ephemeralTokens[service] = tok
		return tok, "memory_exchanged", false, ""
	}

	for _, channel := range channels {
		if report.CircuitBroken {
			report.Results = append(report.Results, HMEProbeChannelResult{
				Channel:    channel,
				Mode:       mode,
				Skipped:    true,
				SkipReason: "circuit_broken:" + report.CircuitReason,
			})
			continue
		}
		var res HMEProbeChannelResult
		switch channel {
		case HMEProbeChannelGSAPrivateEmail:
			res = probeGSAPrivateEmail(ctx, httpClient, gsaClient, headers, session, mode, opts, resolveToken)
		case HMEProbeChannelGSARegisterHME:
			res = probeGSARegisterHME(ctx, httpClient, gsaClient, headers, session, mode, opts, resolveToken)
		case HMEProbeChannelMailDomainWSGS:
			res = probeMailDomainWSGS(ctx, httpClient, headers, session, mode, opts, resolveToken)
		}
		report.Results = append(report.Results, res)
		if res.CircuitTriggered {
			report.CircuitBroken = true
			if res.HTTPStatus > 0 {
				report.CircuitReason = fmt.Sprintf("%s:http_%d", res.Channel, res.HTTPStatus)
			} else if res.ErrorCode != "" {
				report.CircuitReason = fmt.Sprintf("%s:%s", res.Channel, res.ErrorCode)
			} else {
				report.CircuitReason = res.Channel + ":circuit_triggered"
			}
		}
	}

	report.CompletedAt = time.Now().UTC()
	return report, nil
}

// fetchProbeServiceToken performs a single-shot in-memory GSA apptokens exchange
// without persisting or mutating any database state.
func (c *GSAClient) fetchProbeServiceToken(ctx context.Context, adsid string, session domain.NativeGSAAppSession, service string) (string, error) {
	if adsid == "" || session.IdentityToken == "" || len(session.SessionKey) != 32 || len(session.Ticket) == 0 {
		return "", ErrAppTokenMissing
	}
	if service != TokenAppleIDAuth && service != TokenICloudMail {
		return "", ErrAppTokenMissing
	}
	state := &GSALogin{
		ADSID:  adsid,
		idms:   session.IdentityToken,
		key:    bytes.Clone(session.SessionKey),
		ticket: bytes.Clone(session.Ticket),
		Tokens: make(map[string]string),
	}
	defer state.Clear()
	if err := c.fetchTokens(ctx, state, service); err != nil {
		return "", err
	}
	return state.Tokens[service], nil
}

func probeGSAPrivateEmail(
	ctx context.Context,
	httpClient *http.Client,
	gsaClient *GSAClient,
	headers func(context.Context) (map[string]string, error),
	session domain.NativeSessionSecrets,
	mode string,
	opts HMEProbeOptions,
	resolveToken func(string) (string, string, bool, string),
) HMEProbeChannelResult {
	res := HMEProbeChannelResult{
		Channel: HMEProbeChannelGSAPrivateEmail,
		Mode:    mode,
	}
	if strings.TrimSpace(session.ADSID) == "" {
		res.Skipped = true
		res.SkipReason = "missing_adsid"
		return res
	}
	token, source, trig, errCode := resolveToken(TokenAppleIDAuth)
	res.TokenSource = source
	if token == "" {
		res.ErrorCode = errCode
		res.CircuitTriggered = trig
		res.Skipped = !trig
		if !trig {
			res.SkipReason = "missing_appleid_auth_token"
		}
		return res
	}

	method := http.MethodGet
	target := gsaPrivateEmailFetchURL
	var payload []byte
	if mode == HMEProbeModeSingleCreate {
		method = http.MethodPost
		target = gsaPrivateEmailAddURL
		payload = []byte(`{}`)
	}
	if override := opts.testEndpointOverrides[HMEProbeChannelGSAPrivateEmail+":"+mode]; override != "" {
		target = override
	}
	return executeSingleProbeHTTP(ctx, httpClient, target, method, payload, opts, res, func(req *http.Request) error {
		anisette, err := headers(ctx)
		if err != nil {
			return err
		}
		gsaClient.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Accept", "application/json")
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(session.ADSID+":"+token)))
		return nil
	})
}

func probeGSARegisterHME(
	ctx context.Context,
	httpClient *http.Client,
	gsaClient *GSAClient,
	headers func(context.Context) (map[string]string, error),
	session domain.NativeSessionSecrets,
	mode string,
	opts HMEProbeOptions,
	resolveToken func(string) (string, string, bool, string),
) HMEProbeChannelResult {
	res := HMEProbeChannelResult{
		Channel: HMEProbeChannelGSARegisterHME,
		Mode:    mode,
	}
	if strings.TrimSpace(session.ADSID) == "" {
		res.Skipped = true
		res.SkipReason = "missing_adsid"
		return res
	}
	token, source, trig, errCode := resolveToken(TokenAppleIDAuth)
	res.TokenSource = source
	if token == "" {
		res.ErrorCode = errCode
		res.CircuitTriggered = trig
		res.Skipped = !trig
		if !trig {
			res.SkipReason = "missing_appleid_auth_token"
		}
		return res
	}

	method := http.MethodGet
	target := gsaHMEFetchListURL
	var payload []byte
	if mode == HMEProbeModeSingleCreate {
		method = http.MethodPost
		target = gsaHMERegisterURL
		payload = []byte(`{}`)
	}
	if override := opts.testEndpointOverrides[HMEProbeChannelGSARegisterHME+":"+mode]; override != "" {
		target = override
	}
	return executeSingleProbeHTTP(ctx, httpClient, target, method, payload, opts, res, func(req *http.Request) error {
		anisette, err := headers(ctx)
		if err != nil {
			return err
		}
		gsaClient.applyAuthKitDeviceHeaders(req, anisette)
		req.Header.Set("Accept", "application/json")
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-Apple-Identity-Token", base64.StdEncoding.EncodeToString([]byte(session.ADSID+":"+token)))
		return nil
	})
}

func probeMailDomainWSGS(
	ctx context.Context,
	httpClient *http.Client,
	headers func(context.Context) (map[string]string, error),
	session domain.NativeSessionSecrets,
	mode string,
	opts HMEProbeOptions,
	resolveToken func(string) (string, string, bool, string),
) HMEProbeChannelResult {
	res := HMEProbeChannelResult{
		Channel: HMEProbeChannelMailDomainWSGS,
		Mode:    mode,
	}
	if numericDSID(session.DSID) == "" || strings.TrimSpace(session.ADSID) == "" || strings.TrimSpace(session.MMEAuthToken) == "" {
		res.Skipped = true
		res.SkipReason = "missing_native_mme_credentials"
		return res
	}

	rawBase := strings.TrimSpace(session.ServiceDataURLs["premiumMailSettingsURL"])
	if override := opts.testEndpointOverrides[HMEProbeChannelMailDomainWSGS+":base"]; override != "" {
		rawBase = override
	}
	if rawBase == "" {
		res.Skipped = true
		res.SkipReason = "missing_premium_mail_settings_url"
		return res
	}

	var u *url.URL
	if opts.testSkipURLAllowlist {
		parsed, err := url.Parse(rawBase)
		if err != nil || parsed.Host == "" {
			res.Skipped = true
			res.SkipReason = "invalid_premium_mail_settings_url"
			return res
		}
		u = parsed
	} else {
		parsed, ok := allowedAppleURL(rawBase, "icloud.com", "icloud.com.cn")
		if !ok || parsed.Opaque != "" || strings.Contains(rawBase, "$") {
			res.Skipped = true
			res.SkipReason = "disallowed_premium_mail_settings_url"
			return res
		}
		u = parsed
	}

	mailToken, source, trig, errCode := resolveToken(TokenICloudMail)
	res.TokenSource = source
	if mailToken == "" {
		res.ErrorCode = errCode
		res.CircuitTriggered = trig
		res.Skipped = !trig
		if !trig {
			res.SkipReason = "missing_icloud_mail_gs_token"
		}
		return res
	}

	method := http.MethodGet
	pathSuffix := "/v2/hme/list"
	var payload []byte
	if mode == HMEProbeModeSingleCreate {
		method = http.MethodPost
		pathSuffix = "/v1/hme/generate"
		payload = []byte(`{"langCode":"en-us"}`)
	}
	u.Path = strings.TrimRight(u.Path, "/") + pathSuffix
	u.RawPath = ""
	q := u.Query()
	q.Set("dsid", session.DSID)
	u.RawQuery = q.Encode()

	return executeSingleProbeHTTP(ctx, httpClient, u.String(), method, payload, opts, res, func(req *http.Request) error {
		anisette, err := headers(ctx)
		if err != nil {
			return err
		}
		nativeMailHeaders(req, session, anisette)
		req.Header.Set("Accept", "application/json")
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json")
		}
		// Attach the ephemeral iCloud Mail GS token alongside native MME Basic auth.
		req.Header.Set("X-Apple-GS-Token", base64.StdEncoding.EncodeToString([]byte(session.DSID+":"+mailToken)))
		return nil
	})
}

func executeSingleProbeHTTP(
	ctx context.Context,
	httpClient *http.Client,
	target string,
	method string,
	payload []byte,
	opts HMEProbeOptions,
	res HMEProbeChannelResult,
	prepareHeaders func(*http.Request) error,
) HMEProbeChannelResult {
	res.Method = method
	var parsed *url.URL
	if opts.testSkipURLAllowlist {
		var err error
		parsed, err = url.Parse(target)
		if err != nil || parsed.Host == "" {
			res.ErrorCode = "invalid_url"
			return res
		}
	} else {
		var ok bool
		parsed, ok = allowedAppleURL(target, "apple.com", "icloud.com", "icloud.com.cn")
		if !ok || parsed.Opaque != "" {
			res.ErrorCode = "disallowed_url"
			return res
		}
	}
	// Never include query string (which may contain dsid) in reported metadata.
	res.Host = parsed.Host
	res.EndpointPath = parsed.Path

	var bodyReader io.Reader
	if len(payload) > 0 {
		bodyReader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		res.ErrorCode = "request_build_failed"
		return res
	}
	if err := prepareHeaders(req); err != nil {
		res.ErrorCode = "header_build_failed"
		return res
	}

	started := time.Now()
	resp, err := httpClient.Do(req)
	res.LatencyMS = time.Since(started).Milliseconds()
	if err != nil {
		code, trig := classifyProbeError(err)
		res.ErrorCode = code
		res.CircuitTriggered = trig
		return res
	}
	defer resp.Body.Close()

	res.HTTPStatus = resp.StatusCode
	if ct := strings.TrimSpace(resp.Header.Get("Content-Type")); ct != "" {
		if semi := strings.IndexByte(ct, ';'); semi >= 0 {
			ct = strings.TrimSpace(ct[:semi])
		}
		res.ContentType = ct
	}
	if isCircuitBreakerProbeStatus(resp.StatusCode) {
		res.CircuitTriggered = true
	}

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHMEProbeBodyBytes))
	defer clear(raw)
	if readErr != nil && len(raw) == 0 {
		res.ErrorCode = "body_read_failed"
		return res
	}
	inspectProbeBodyRedacted(raw, &res)
	if res.ErrorCode == "" && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		res.ErrorCode = "http_" + strconv.Itoa(resp.StatusCode)
	}
	return res
}

func isCircuitBreakerProbeStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusPreconditionFailed,
		http.StatusMisdirectedRequest,
		http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

func classifyProbeError(err error) (code string, circuit bool) {
	if err == nil {
		return "", false
	}
	var protoErr *GSAAuthError
	if errors.As(err, &protoErr) && protoErr != nil {
		c := strings.TrimSpace(protoErr.AppleErrorCode)
		if c == "" {
			c = strings.TrimSpace(protoErr.Summary)
		}
		if c == "" {
			c = "gsa_auth_error"
		}
		trig := isCircuitBreakerProbeStatus(protoErr.HTTPStatus) ||
			errors.Is(err, ErrAccountLocked) ||
			errors.Is(err, ErrRiskBlocked) ||
			errors.Is(err, ErrSignInRestricted) ||
			errors.Is(err, ErrRateLimited) ||
			errors.Is(err, ErrNativeSessionExpired) ||
			errors.Is(err, ErrDeviceIdentityRequired)
		return c, trig
	}
	var statusErr *GSAStatusError
	if errors.As(err, &statusErr) && statusErr != nil {
		trig := errors.Is(err, ErrAccountLocked) ||
			errors.Is(err, ErrRiskBlocked) ||
			errors.Is(err, ErrSignInRestricted) ||
			errors.Is(err, ErrNativeSessionExpired) ||
			errors.Is(err, ErrDeviceIdentityRequired)
		return "gsa_ec_" + strconv.FormatInt(statusErr.Code, 10), trig
	}
	switch {
	case errors.Is(err, ErrRateLimited):
		return "rate_limited", true
	case errors.Is(err, ErrAccountLocked):
		return "account_locked", true
	case errors.Is(err, ErrRiskBlocked):
		return "risk_blocked", true
	case errors.Is(err, ErrSignInRestricted):
		return "signin_restricted", true
	case errors.Is(err, ErrNativeSessionExpired):
		return "native_session_expired", true
	case errors.Is(err, ErrDeviceIdentityRequired):
		return "device_identity_required", true
	case errors.Is(err, ErrAppTokenMissing):
		return "app_token_missing", false
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", false
	case errors.Is(err, context.Canceled):
		return "canceled", false
	default:
		return "transport_error", false
	}
}

func inspectProbeBodyRedacted(raw []byte, res *HMEProbeChannelResult) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return
	}
	var doc map[string]any
	if trimmed[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil || doc == nil {
			return
		}
	} else if bytes.HasPrefix(trimmed, []byte("<?xml")) || bytes.HasPrefix(trimmed, []byte("<plist")) || bytes.HasPrefix(trimmed, []byte("bplist")) {
		if _, err := plist.Unmarshal(trimmed, &doc); err != nil || doc == nil {
			return
		}
	} else {
		return
	}

	res.TopKeys, res.TopKeyCount = sortedAllowedMapKeys(doc)

	if okVal, ok := doc["success"].(bool); ok {
		v := okVal
		res.Success = &v
	}
	if code := extractRedactedErrorCode(doc); code != "" {
		res.ErrorCode = code
	}
	if resultObj, ok := doc["result"].(map[string]any); ok && resultObj != nil {
		res.ResultKeys, res.ResultKeyCount = sortedAllowedMapKeys(resultObj)
		if count := extractProbeItemCount(resultObj); count > 0 {
			res.ItemCount = count
		}
		if domain := extractFirstEmailDomain(resultObj); domain != "" {
			res.AddressDomain = domain
		}
	} else {
		if count := extractProbeItemCount(doc); count > 0 {
			res.ItemCount = count
		}
		if domain := extractFirstEmailDomain(doc); domain != "" {
			res.AddressDomain = domain
		}
	}
}

var allowedProbeMetadataKeys = map[string]struct{}{
	"Header":            {},
	"Response":          {},
	"Status":            {},
	"active":            {},
	"aliases":           {},
	"code":              {},
	"count":             {},
	"createTimestamp":   {},
	"ec":                {},
	"emails":            {},
	"error":             {},
	"errorCode":         {},
	"forwardToEmails":   {},
	"hasMore":           {},
	"hme":               {},
	"hmeEmail":          {},
	"hmeEmails":         {},
	"isActive":          {},
	"items":             {},
	"privateEmails":     {},
	"reason":            {},
	"records":           {},
	"result":            {},
	"selectedForwardTo": {},
	"status":            {},
	"statusCode":        {},
	"success":           {},
	"timestamp":         {},
	"total":             {},
}

func sortedAllowedMapKeys(m map[string]any) ([]string, int) {
	if len(m) == 0 {
		return nil, 0
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if _, allowed := allowedProbeMetadataKeys[k]; allowed {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys, len(m)
}

func extractRedactedErrorCode(doc map[string]any) string {
	for _, key := range []string{"errorCode", "code", "ec", "statusCode"} {
		if s := sanitizeCodeScalar(doc[key]); s != "" {
			return s
		}
	}
	if errObj, ok := doc["error"].(map[string]any); ok && errObj != nil {
		for _, key := range []string{"errorCode", "code", "statusCode"} {
			if s := sanitizeCodeScalar(errObj[key]); s != "" {
				return s
			}
		}
	}
	if statusObj, ok := doc["Status"].(map[string]any); ok && statusObj != nil {
		if s := sanitizeCodeScalar(statusObj["ec"]); s != "" {
			return s
		}
	}
	if respObj, ok := doc["Response"].(map[string]any); ok && respObj != nil {
		if statusObj, ok := respObj["Status"].(map[string]any); ok && statusObj != nil {
			if s := sanitizeCodeScalar(statusObj["ec"]); s != "" {
				return s
			}
		}
	}
	return ""
}

func sanitizeCodeScalar(v any) string {
	switch x := v.(type) {
	case json.Number:
		return x.String()
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case string:
		s := strings.TrimSpace(x)
		if s == "" || len(s) > 48 || strings.Contains(s, "@") || strings.ContainsAny(s, " \t\r\n") {
			return ""
		}
		return s
	default:
		return ""
	}
}

func extractProbeItemCount(doc map[string]any) int {
	for _, key := range []string{"hmeEmails", "emails", "privateEmails", "aliases", "items", "records"} {
		if list, ok := doc[key].([]any); ok {
			return len(list)
		}
	}
	return 0
}

func extractFirstEmailDomain(v any) string {
	switch node := v.(type) {
	case map[string]any:
		for _, key := range []string{"hme", "email", "address", "privateEmail", "alias"} {
			if raw, ok := node[key].(string); ok {
				if d := emailDomainOnly(raw); d != "" {
					return d
				}
			}
		}
		for _, key := range []string{"hmeEmails", "emails", "privateEmails", "aliases", "items", "hmeEmail"} {
			if child, ok := node[key]; ok {
				if d := extractFirstEmailDomain(child); d != "" {
					return d
				}
			}
		}
	case []any:
		for _, item := range node {
			if d := extractFirstEmailDomain(item); d != "" {
				return d
			}
		}
	case string:
		return emailDomainOnly(node)
	}
	return ""
}

func emailDomainOnly(raw string) string {
	s := strings.TrimSpace(raw)
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at >= len(s)-1 {
		return ""
	}
	domain := strings.ToLower(strings.TrimSpace(s[at+1:]))
	if !strings.Contains(domain, ".") || len(domain) > 64 || strings.ContainsAny(domain, " \t\r\n@:/") {
		return ""
	}
	return domain
}
