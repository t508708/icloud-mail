package applefamily

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/config"
)

const runtimeTokenHeader = "X-Apple-Runtime-Token"

var runtimeInternalHTTPTransport = &http.Transport{
	Proxy:                 nil,
	DialContext:           runtimePrivateDial,
	MaxIdleConns:          32,
	MaxIdleConnsPerHost:   16,
	IdleConnTimeout:       45 * time.Second,
	TLSHandshakeTimeout:   20 * time.Second,
	ResponseHeaderTimeout: 2 * time.Minute,
}

func classifyRemoteRuntimeRequestError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRuntimeNotConfigured) {
		return err
	}
	return fmt.Errorf("remote runtime request failed: %w", err)
}

func classifyRemoteRuntimeResponseError(statusCode int, body []byte) error {
	var envelope struct {
		Code  string `json:"code"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	code := strings.TrimSpace(envelope.Error.Code)
	if code == "" {
		code = strings.TrimSpace(envelope.Code)
	}
	switch code {
	case ErrRuntimeNotOwner.Error():
		return ErrRuntimeNotOwner
	case ErrRuntimeDraining.Error():
		return ErrRuntimeDraining
	case ErrRuntimeNotConfigured.Error():
		return ErrRuntimeNotConfigured
	}
	if statusCode == http.StatusConflict && code == "" {
		return ErrRuntimeNotOwner
	}
	if code != "" {
		return fmt.Errorf("remote runtime http %d: %s", statusCode, code)
	}
	return fmt.Errorf("remote runtime http %d", statusCode)
}

// RuntimeRoute 将保留进程内状态的设备操作交给同一个运行进程。
func RuntimeRoute(requestPath, adminPath string, methods ...string) bool {
	path := runtimeRoutePath(requestPath, adminPath)
	switch path {
	case "system/metrics", "system/self-check", "system/egress-health":
		return len(methods) == 0 || methods[0] == http.MethodGet
	}
	if path == "accounts/device-onboard" || path == "family/overview" || path == "challenges" || strings.HasPrefix(path, "challenges/") {
		return true
	}
	parts := strings.SplitN(path, "/", 3)
	if len(parts) != 3 || parts[0] != "accounts" {
		return false
	}
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || id < 1 {
		return false
	}
	if parts[2] == "doctor" {
		return len(methods) == 0 || methods[0] == http.MethodGet
	}
	switch parts[2] {
	case "goals/prepare_hme", "goals/prepare_family", "goals/connect_store":
		return len(methods) == 0 || methods[0] == http.MethodPost
	}
	for _, resource := range []string{"apple-aps", "apple-device", "apple-native-auth", "device-onboard", "readiness", "hme-connection", "family", "icloud-plus", "apple-auth", "apple-account-auth", "auto-login", "forward-routes", "reachable-emails"} {
		if parts[2] == resource || strings.HasPrefix(parts[2], resource+"/") {
			return true
		}
	}
	return false
}

func runtimeRoutePath(requestPath, adminPath string) string {
	for _, prefix := range []string{strings.TrimRight(adminPath, "/") + "/api/v1/", "/admin/api/v1/"} {
		if strings.HasPrefix(requestPath, prefix) {
			return strings.TrimPrefix(requestPath, prefix)
		}
	}
	return ""
}

// RuntimeControlHandler 复用管理端的登录态、CSRF、账号授权及审计。
func (s *Service) RuntimeControlHandler(token, adminPath string, admin http.Handler, evictHooks ...func(context.Context, int64) error) (http.Handler, error) {
	if !validRuntimeToken(token) || admin == nil {
		return nil, errors.New("设备运行接口需要至少 32 字符的内部令牌")
	}
	expected := sha256.Sum256([]byte(token))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		host, _, err := net.SplitHostPort(req.RemoteAddr)
		peer := net.ParseIP(host)
		if err != nil || peer == nil || !(peer.IsPrivate() || peer.IsLoopback()) {
			http.Error(w, "运行接口仅接收内部网络请求", http.StatusForbidden)
			return
		}
		provided := sha256.Sum256([]byte(req.Header.Get(runtimeTokenHeader)))
		if subtle.ConstantTimeCompare(provided[:], expected[:]) != 1 {
			http.Error(w, "运行接口凭据无效", http.StatusUnauthorized)
			return
		}
		req.Header.Del(runtimeTokenHeader)
		if req.URL.Path == "/internal/apple-runtime/evict" && req.Method == http.MethodPost {
			var input struct {
				AccountID int64 `json:"account_id"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1024))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&input) != nil || input.AccountID < 1 || decoder.Decode(new(any)) != io.EOF {
				http.Error(w, "账号 ID 无效", http.StatusBadRequest)
				return
			}
			if err := s.EvictRuntimeAccount(req.Context(), input.AccountID); err != nil {
				http.Error(w, "旧设备连接正在停止", http.StatusServiceUnavailable)
				return
			}
			for _, hook := range evictHooks {
				if err := hook(req.Context(), input.AccountID); err != nil {
					http.Error(w, "账号认证流程正在停止", http.StatusServiceUnavailable)
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if req.URL.Path == "/internal/apple-runtime/health" && req.Method == http.MethodGet {
			s.apsMu.Lock()
			r := s.runtime
			s.apsMu.Unlock()
			if r == nil || r.ctx.Err() != nil {
				http.Error(w, "设备运行进程正在停止", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"running"}`))
			return
		}
		if !RuntimeRoute(req.URL.Path, adminPath, req.Method) {
			http.NotFound(w, req)
			return
		}
		admin.ServeHTTP(w, req)
	}), nil
}

// EvictRemoteRuntimeAccount 在账号变更持久保存后同步通知设备进程。
func EvictRemoteRuntimeAccount(ctx context.Context, rawURL, token string, accountID int64) error {
	return evictRemoteRuntimeAccount(ctx, rawURL, token, accountID, nil)
}

func evictRemoteRuntimeAccount(ctx context.Context, rawURL, token string, accountID int64, transport http.RoundTripper) error {
	if accountID < 1 || !validRuntimeToken(token) {
		return ErrAccountUnavailable
	}
	target, err := url.Parse(rawURL)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") || target.User != nil ||
		!config.IsPrivateAnisetteHost(rawURL) {
		return ErrRuntimeNotConfigured
	}
	target.Path, target.RawPath, target.RawQuery, target.Fragment = "/internal/apple-runtime/evict", "", "", ""
	payload, _ := json.Marshal(struct {
		AccountID int64 `json:"account_id"`
	}{accountID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(payload))
	if err != nil {
		return ErrRuntimeNotConfigured
	}
	req.Header.Set(runtimeTokenHeader, token)
	req.Header.Set("Content-Type", "application/json")
	if transport == nil {
		transport = runtimeInternalHTTPTransport
	}
	client := &http.Client{Transport: transport, Timeout: runtimeDrainTimeout + 5*time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return classifyRemoteRuntimeRequestError(ctx, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusNoContent {
		return classifyRemoteRuntimeResponseError(resp.StatusCode, body)
	}
	return nil
}

// NewRuntimeProxy 仅转发设备路由，API 重启时由独立进程继续持有 APS。
func NewRuntimeProxy(rawURL, token, adminPath string, next http.Handler) (http.Handler, error) {
	return newRuntimeProxy(rawURL, token, adminPath, next, nil)
}

func newRuntimeProxy(rawURL, token, adminPath string, next http.Handler, transport http.RoundTripper) (http.Handler, error) {
	target, err := url.Parse(rawURL)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") ||
		target.User != nil || target.RawQuery != "" || target.Fragment != "" || (target.Path != "" && target.Path != "/") ||
		!validRuntimeToken(token) || !config.IsPrivateAnisetteHost(rawURL) || next == nil {
		return nil, errors.New("设备运行进程地址或内部令牌无效")
	}
	if transport == nil {
		transport = &http.Transport{
			Proxy: nil, DialContext: runtimePrivateDial,
			MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 45 * time.Second,
			TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: 2 * time.Minute,
			HTTP2: &http.HTTP2Config{
				SendPingTimeout: 30 * time.Second,
				PingTimeout:     10 * time.Second,
			},
		}
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(req *httputil.ProxyRequest) {
			req.SetURL(target)
			req.Out.Host = req.In.Host
			req.Out.Header.Set(runtimeTokenHeader, token)
			// 保留原始客户端协议，供管理接口判断 Cookie 与 CSRF。
			req.SetXForwarded()
			if proto := req.In.Header.Get("X-Forwarded-Proto"); proto == "https" {
				req.Out.Header.Set("X-Forwarded-Proto", proto)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"code":"APPLE_RUNTIME_UNAVAILABLE","message":"设备运行进程暂时未连接"}}`))
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if RuntimeRoute(req.URL.Path, adminPath, req.Method) {
			proxy.ServeHTTP(w, req)
			return
		}
		next.ServeHTTP(w, req)
	}), nil
}

func validRuntimeToken(token string) bool {
	return len(token) >= 32 && len(token) <= 4096 && !strings.ContainsAny(token, " \t\r\n")
}

// ConnectRemoteRuntimeAPS keeps the mail goal in the API process while the
// device process owns its APS connection and repeats administrator permission checks.
func ConnectRemoteRuntimeAPS(ctx context.Context, rawURL, token string, original *http.Request) error {
	return connectRemoteRuntimeAPS(ctx, rawURL, token, original, nil)
}

func connectRemoteRuntimeAPS(ctx context.Context, rawURL, token string, original *http.Request, transport http.RoundTripper) error {
	target, err := url.Parse(rawURL)
	if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") ||
		target.User != nil || target.RawQuery != "" || target.Fragment != "" || (target.Path != "" && target.Path != "/") ||
		!validRuntimeToken(token) || !config.IsPrivateAnisetteHost(rawURL) || original == nil ||
		!strings.HasSuffix(original.URL.Path, "/goals/restore_mail") {
		return ErrRuntimeNotConfigured
	}
	target.Path = strings.TrimSuffix(original.URL.Path, "/goals/restore_mail") + "/apple-aps/connect"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), nil)
	if err != nil {
		return ErrRuntimeNotConfigured
	}
	req.Host = original.Host
	for _, key := range []string{"Cookie", "Authorization", "X-CSRF-Token", "X-Forwarded-Proto"} {
		if value := original.Header.Get(key); value != "" {
			req.Header.Set(key, value)
		}
	}
	if req.Header.Get("X-Forwarded-Proto") == "" {
		proto := "http"
		if original.TLS != nil {
			proto = "https"
		}
		req.Header.Set("X-Forwarded-Proto", proto)
	}
	req.Header.Set(runtimeTokenHeader, token)
	if transport == nil {
		transport = runtimeInternalHTTPTransport
	}
	client := &http.Client{Transport: transport, Timeout: 2 * time.Minute,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return classifyRemoteRuntimeRequestError(ctx, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return classifyRemoteRuntimeResponseError(resp.StatusCode, body)
	}
	return nil
}

// 解析后的地址也逐一限制，避免服务名切到公网地址后仍发送内部令牌。
func runtimePrivateDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrRuntimeNotConfigured
	}
	addresses, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if len(addresses) == 0 {
		return nil, ErrRuntimeNotConfigured
	}
	for _, candidate := range addresses {
		if !(candidate.IP.IsPrivate() || candidate.IP.IsLoopback()) {
			return nil, ErrRuntimeNotConfigured
		}
	}
	var lastErr error
	for _, candidate := range addresses {
		conn, dialErr := (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, net.JoinHostPort(candidate.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrRuntimeNotConfigured
}
