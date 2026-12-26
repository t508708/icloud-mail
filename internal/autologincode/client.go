// Package autologincode fetches a two-factor code without exposing provider secrets.
package autologincode

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"icloud-api/internal/netproxy"
)

var (
	ErrNoCode          = errors.New("AUTO_LOGIN_CODE_PENDING")
	ErrInvalidResponse = errors.New("AUTO_LOGIN_CODE_INVALID_RESPONSE")
	ErrUnavailable     = errors.New("AUTO_LOGIN_CODE_UNAVAILABLE")
	ErrInvalidURL      = errors.New("AUTO_LOGIN_CODE_INVALID_URL")
)

const (
	maxResponseBytes          = 64 << 10
	defaultProxyTransportPool = 64
)

type Result struct {
	Code        string
	ReceivedAt  *time.Time
	Fingerprint string
}

type proxyTransportEntry struct {
	key       string
	transport *http.Transport
	client    *http.Client
}

type Client struct {
	httpClient     *http.Client
	proxyPoolMu    sync.Mutex
	proxyPoolLimit int
	proxyPool      map[string]*list.Element
	proxyLRU       *list.List
}

type proxyContextKey struct{}
type allowInsecureHTTPKey struct{}

// WithProxy routes a code-provider fetch through the account's proxy chain.
func WithProxy(ctx context.Context, config netproxy.Config) context.Context {
	return context.WithValue(ctx, proxyContextKey{}, config)
}

// WithAllowInsecureHTTP explicitly permits plain HTTP code-provider URLs for
// local development or opt-in compatibility without weakening HTTPS defaults.
func WithAllowInsecureHTTP(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowInsecureHTTPKey{}, true)
}

func allowInsecureHTTPByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func allowInsecureHTTP(ctx context.Context) bool {
	if ctx != nil {
		if allowed, ok := ctx.Value(allowInsecureHTTPKey{}).(bool); ok && allowed {
			return true
		}
	}
	return allowInsecureHTTPByEnv()
}

func isLoopbackOrLocalHost(host string) bool {
	lower := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
		return true
	}
	if ip, err := netip.ParseAddr(lower); err == nil {
		ip = ip.Unmap()
		return ip.IsLoopback()
	}
	return false
}

func NewClient() *Client {
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            publicDialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
		DisableKeepAlives:      true,
	}
	return &Client{
		httpClient: &http.Client{
			Transport:     transport,
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		proxyPoolLimit: defaultProxyTransportPool,
		proxyPool:      make(map[string]*list.Element),
		proxyLRU:       list.New(),
	}
}

func proxyTransportKey(proxy netproxy.Config) string {
	return strings.TrimSpace(proxy.Endpoint) + "\x00" + strings.TrimSpace(proxy.Upstream)
}

func (c *Client) proxyHTTPClient(proxy netproxy.Config) *http.Client {
	key := proxyTransportKey(proxy)
	var evicted []*http.Transport

	c.proxyPoolMu.Lock()
	if c.proxyPool == nil {
		c.proxyPool = make(map[string]*list.Element)
	}
	if c.proxyLRU == nil {
		c.proxyLRU = list.New()
	}
	limit := c.proxyPoolLimit
	if limit <= 0 {
		limit = defaultProxyTransportPool
	}
	if elem, ok := c.proxyPool[key]; ok {
		c.proxyLRU.MoveToFront(elem)
		client := elem.Value.(*proxyTransportEntry).client
		c.proxyPoolMu.Unlock()
		return client
	}
	proxyCopy := proxy
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			return dialThroughProxy(dialCtx, network, address, proxyCopy)
		},
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  8 * time.Second,
		MaxResponseHeaderBytes: 16 << 10,
		MaxIdleConns:           16,
		MaxIdleConnsPerHost:    4,
		IdleConnTimeout:        60 * time.Second,
		DisableKeepAlives:      false,
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	entry := &proxyTransportEntry{key: key, transport: transport, client: client}
	elem := c.proxyLRU.PushFront(entry)
	c.proxyPool[key] = elem
	for c.proxyLRU.Len() > limit {
		back := c.proxyLRU.Back()
		if back == nil {
			break
		}
		c.proxyLRU.Remove(back)
		old := back.Value.(*proxyTransportEntry)
		delete(c.proxyPool, old.key)
		if old.transport != nil {
			evicted = append(evicted, old.transport)
		}
	}
	c.proxyPoolMu.Unlock()

	for _, tr := range evicted {
		tr.CloseIdleConnections()
	}
	return client
}

// Close closes idle connections across all pooled proxy transports and the default client.
func (c *Client) Close() {
	if c == nil {
		return
	}
	var transports []*http.Transport
	c.proxyPoolMu.Lock()
	for _, elem := range c.proxyPool {
		if entry, ok := elem.Value.(*proxyTransportEntry); ok && entry.transport != nil {
			transports = append(transports, entry.transport)
		}
	}
	c.proxyPool = make(map[string]*list.Element)
	c.proxyLRU = list.New()
	c.proxyPoolMu.Unlock()

	for _, tr := range transports {
		tr.CloseIdleConnections()
	}
	if c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// ValidateURL validates syntax without contacting the provider or resolving DNS.
// Plain HTTP is rejected by default unless explicitly opted in via
// ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP=true (or local loopback development).
// DNS destinations are checked again at the actual connection boundary.
func ValidateURL(raw string) error {
	return validateURL(raw, allowInsecureHTTPByEnv())
}

func validateURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.Host == "" || strings.TrimSpace(raw) != raw {
		return ErrInvalidURL
	}
	host := u.Hostname()
	if host == "" || strings.ContainsAny(host, "%\\\t\r\n ") || strings.HasSuffix(u.Host, ":") {
		return ErrInvalidURL
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return fmt.Errorf("%w: plain HTTP code URL is disabled by default; use HTTPS or set ICLOUD_API_AUTOLOGIN_ALLOW_INSECURE_HTTP=true", ErrInvalidURL)
		}
	default:
		return ErrInvalidURL
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ErrInvalidURL
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !isPublicIP(ip) {
			if !(allowHTTP && ip.IsLoopback()) {
				return ErrInvalidURL
			}
		}
		return nil
	}
	if strings.ContainsAny(host, ":[]") || len(host) > 253 {
		return ErrInvalidURL
	}
	trimmedHost := strings.TrimSuffix(host, ".")
	if !allowHTTP && (isLoopbackOrLocalHost(trimmedHost) || !strings.Contains(trimmedHost, ".")) {
		return ErrInvalidURL
	}
	for _, label := range strings.Split(trimmedHost, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ErrInvalidURL
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return ErrInvalidURL
			}
		}
	}
	return nil
}

var blockedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

func isPublicIP(ip netip.Addr) bool {
	if !ip.IsValid() || ip.Is4In6() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	for _, prefix := range blockedNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	// Only the currently allocated global IPv6 unicast space is routable here.
	return ip.Is4() || netip.MustParsePrefix("2000::/3").Contains(ip)
}

func publicDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: 8 * time.Second}
	return dialPublic(ctx, network, address, net.DefaultResolver.LookupNetIP, dialer.DialContext)
}

func dialPublic(ctx context.Context, network, address string, lookup func(context.Context, string, string) ([]netip.Addr, error), dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, ErrInvalidURL
	}
	allowLoopback := allowInsecureHTTP(ctx)
	ips, err := lookup(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, ErrUnavailable
	}
	// Reject mixed public/private DNS answers, not merely the first address.
	for index, ip := range ips {
		// LookupNetIP wraps net.IP and can represent an ordinary A record as
		// IPv4-mapped IPv6. Classify and pin its canonical IPv4 destination.
		ips[index] = ip.Unmap()
		if !isPublicIP(ips[index]) && !(allowLoopback && ips[index].IsLoopback()) {
			return nil, ErrInvalidURL
		}
	}
	for _, ip := range ips {
		conn, dialErr := dial(ctx, network, net.JoinHostPort(ip.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, ErrUnavailable
}

func dialThroughProxy(ctx context.Context, network, address string, proxy netproxy.Config) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" {
		return nil, ErrInvalidURL
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if !isPublicIP(ip) {
			return nil, ErrInvalidURL
		}
		return proxy.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	if isLoopbackOrLocalHost(host) || !strings.Contains(strings.TrimSuffix(host, "."), ".") {
		return nil, ErrInvalidURL
	}
	// Forward validated public hostnames directly to the remote proxy (CONNECT /
	// SOCKS5 ATYP=0x03) so the host never leaks code-provider DNS queries locally.
	return proxy.DialContext(ctx, network, net.JoinHostPort(host, port))
}

func (c *Client) Fetch(ctx context.Context, rawURL string) (Result, error) {
	allowHTTP := allowInsecureHTTP(ctx)
	if err := validateURL(rawURL, allowHTTP); err != nil {
		return Result{}, err
	}
	if c == nil || c.httpClient == nil {
		return Result{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Result{}, ErrInvalidURL
	}
	req.Header.Set("Accept", "application/json, text/plain")
	client := c.httpClient
	if proxy, ok := ctx.Value(proxyContextKey{}).(netproxy.Config); ok {
		if err := proxy.Validate(); err != nil {
			return Result{}, ErrUnavailable
		}
		client = c.proxyHTTPClient(proxy)
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrInvalidURL) {
			return Result{}, ErrInvalidURL
		}
		return Result{}, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := strings.TrimSpace(resp.Header.Get("Location")); loc != "" {
			if target, parseErr := req.URL.Parse(loc); parseErr == nil && target.Scheme == "http" && req.URL.Scheme == "https" {
				return Result{}, fmt.Errorf("%w: refused HTTPS to HTTP redirect downgrade", ErrInvalidURL)
			}
		}
		return Result{}, ErrUnavailable
	}
	if resp.StatusCode == http.StatusNoContent {
		return Result{}, ErrNoCode
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Result{}, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if len(body) > maxResponseBytes {
		return Result{}, ErrInvalidResponse
	}
	result, err := parseResponse(body)
	if err != nil {
		return Result{}, err
	}
	stamp := ""
	if result.ReceivedAt != nil {
		stamp = result.ReceivedAt.UTC().Format(time.RFC3339Nano)
	}
	sum := sha256.Sum256([]byte(result.Code + "\n" + stamp))
	result.Fingerprint = hex.EncodeToString(sum[:])
	return result, nil
}
