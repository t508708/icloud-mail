package sap

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// NewHTTPClient owns its transport; no connections or environment proxy rules
// are inherited from http.DefaultTransport or another route.
func NewHTTPClient(rawProxy string, timeout time.Duration, redirect func(*http.Request, []*http.Request) error) (*http.Client, error) {
	if timeout <= 0 {
		return nil, errors.New("invalid HTTP timeout")
	}
	dialTimeout := min(timeout, 8*time.Second)
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		DialContext:            dialer.DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: AppleRootCertPool()},
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    8 * time.Second,
		ResponseHeaderTimeout:  15 * time.Second,
		ExpectContinueTimeout:  time.Second,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConns:           32,
		MaxIdleConnsPerHost:    8,
		MaxConnsPerHost:        32,
		MaxResponseHeaderBytes: 64 << 10,
	}
	rawProxy = strings.TrimSpace(rawProxy)
	if rawProxy != "" {
		u, err := url.Parse(rawProxy)
		if err != nil || u.Hostname() == "" || u.Opaque != "" || u.Fragment != "" ||
			u.RawQuery != "" || u.ForceQuery || (u.Path != "" && u.Path != "/") {
			return nil, errors.New("invalid proxy URL")
		}
		port, err := strconv.Atoi(u.Port())
		if err != nil || port < 1 || port > 65535 {
			return nil, errors.New("invalid proxy port")
		}
		u.Scheme = strings.ToLower(u.Scheme)
		switch u.Scheme {
		case "http", "https":
			tr.Proxy = http.ProxyURL(u)
		case "socks5", "socks5h":
			var auth *proxy.Auth
			if u.User != nil {
				password, _ := u.User.Password()
				auth = &proxy.Auth{User: u.User.Username(), Password: password}
			}
			socks, err := proxy.SOCKS5("tcp", net.JoinHostPort(u.Hostname(), u.Port()), auth, dialer)
			if err != nil {
				return nil, errors.New("invalid SOCKS proxy")
			}
			cd, ok := socks.(proxy.ContextDialer)
			if !ok {
				return nil, errors.New("SOCKS proxy does not support cancellation")
			}
			tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				// Transport may keep a dial alive after its original request exits.
				// Bound the SOCKS handshake as well as the initial TCP connection.
				ctx, cancel := context.WithTimeout(ctx, dialTimeout)
				defer cancel()
				return cd.DialContext(ctx, network, address)
			}
		default:
			return nil, errors.New("unsupported proxy scheme")
		}
	}
	return &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: redirect}, nil
}
