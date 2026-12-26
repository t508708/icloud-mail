package netproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	utls "github.com/refraction-networking/utls"
)

const (
	// EnvCNIMAPDirect explicitly enables bypassing the global default egress
	// proxy for mainland China Apple IMAP hosts (*.icloud.com.cn and
	// imap.mail.me.com.cn) when an account has no dedicated proxy configured.
	EnvCNIMAPDirect = "ICLOUD_API_CN_IMAP_DIRECT"
)

var (
	cnIMAPDirect atomic.Bool
)

// AppleUTLSSessionCache is an isolated, bounded TLS session cache intended to
// be scoped to a single account and egress identity so session tickets are
// never shared across accounts or proxies. It also binds itself to the initial
// RootCAs trust store via content equality so sessions verified under one CA
// pool can never be resumed under a different trust store.
type AppleUTLSSessionCache struct {
	mu      sync.Mutex
	bound   bool
	rootCAs *x509.CertPool
	cache   utls.ClientSessionCache
}

// NewAppleUTLSSessionCache constructs a bounded, concurrency-safe session cache
// for a single isolated account/proxy identity.
func NewAppleUTLSSessionCache(capacity int) *AppleUTLSSessionCache {
	if capacity <= 0 {
		capacity = 4
	}
	return &AppleUTLSSessionCache{
		cache: utls.NewLRUClientSessionCache(capacity),
	}
}

func (c *AppleUTLSSessionCache) clientSessionCacheForRoots(roots *x509.CertPool) utls.ClientSessionCache {
	if c == nil || c.cache == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bound {
		c.rootCAs = roots
		c.bound = true
		return c.cache
	}
	if !c.rootCAs.Equal(roots) {
		return nil
	}
	return c.cache
}

type appleUTLSSessionCacheContextKey struct{}

// WithAppleUTLSSessionCache attaches an isolated session cache to ctx so
// DialAppleUTLS may resume TLS sessions solely within that cache's scope.
func WithAppleUTLSSessionCache(ctx context.Context, cache *AppleUTLSSessionCache) context.Context {
	if ctx == nil || cache == nil || cache.cache == nil {
		return ctx
	}
	return context.WithValue(ctx, appleUTLSSessionCacheContextKey{}, cache)
}

func appleUTLSSessionCacheFromContext(ctx context.Context) *AppleUTLSSessionCache {
	if ctx == nil {
		return nil
	}
	cache, _ := ctx.Value(appleUTLSSessionCacheContextKey{}).(*AppleUTLSSessionCache)
	return cache
}

// SetCNIMAPDirect configures whether mainland China Apple IMAP hosts may bypass
// the process-wide default egress proxy when no per-account proxy is configured.
func SetCNIMAPDirect(enabled bool) {
	cnIMAPDirect.Store(enabled)
}

// CNIMAPDirect reports whether explicit CN IMAP direct routing is enabled.
func CNIMAPDirect() bool {
	return cnIMAPDirect.Load()
}

// IsCNIMAPHost reports whether host (or host:port) targets a mainland China
// Apple IMAP server (*.icloud.com.cn or imap.mail.me.com.cn), case-insensitively.
func IsCNIMAPHost(host string) bool {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = parsedHost
	}
	h := normalizeAppleHost(trimmed)
	if h == "" {
		return false
	}
	if h == "imap.mail.me.com.cn" {
		return true
	}
	const suffix = ".icloud.com.cn"
	if strings.HasSuffix(h, suffix) {
		sub := strings.TrimSuffix(h, suffix)
		return sub != "" && !strings.HasPrefix(sub, ".") && !strings.HasSuffix(sub, ".") && !strings.Contains(sub, "..")
	}
	return false
}

// IsAppleIMAPHost reports whether host belongs to Apple's IMAP service
// (imap.mail.me.com, imap.mail.me.com.cn, *.mail.me.com, *.icloud.com, or *.icloud.com.cn).
func IsAppleIMAPHost(host string) bool {
	h := normalizeAppleHost(host)
	if h == "" {
		return false
	}
	if h == "imap.mail.me.com" || h == "imap.mail.me.com.cn" {
		return true
	}
	for _, suffix := range []string{".mail.me.com", ".icloud.com", ".icloud.com.cn"} {
		if strings.HasSuffix(h, suffix) {
			sub := strings.TrimSuffix(h, suffix)
			return sub != "" && !strings.HasPrefix(sub, ".") && !strings.HasSuffix(sub, ".") && !strings.Contains(sub, "..")
		}
	}
	return false
}

func resolveAppleUTLSSessionCache(ctx context.Context, baseTLS *tls.Config) (utls.ClientSessionCache, bool) {
	// Session resumption is disabled by default so unrelated accounts and egress
	// routes can never correlate TLS tickets. Callers must opt in by attaching an
	// isolated per-account/per-proxy AppleUTLSSessionCache on ctx and not setting
	// SessionTicketsDisabled or custom VerifyPeerCertificate on baseTLS.
	if baseTLS != nil && (baseTLS.SessionTicketsDisabled || baseTLS.VerifyPeerCertificate != nil) {
		return nil, true
	}
	scoped := appleUTLSSessionCacheFromContext(ctx)
	if scoped == nil {
		return nil, true
	}
	var roots *x509.CertPool
	if baseTLS != nil {
		roots = baseTLS.RootCAs
	}
	cache := scoped.clientSessionCacheForRoots(roots)
	if cache == nil {
		return nil, true
	}
	return cache, false
}

// DialAppleUTLS performs a Safari/Apple uTLS handshake over an already
// established TCP/tunnel connection using the caller's ALPN protocols and
// strict certificate/SNI verification. TLS session ticket resumption stays
// disabled unless the caller explicitly attaches an isolated
// AppleUTLSSessionCache via WithAppleUTLSSessionCache and does not disable
// tickets or provide VerifyPeerCertificate. On failure, rawConn is left open
// for the caller to close.
func DialAppleUTLS(ctx context.Context, rawConn net.Conn, serverName string, nextProtos []string, baseTLS *tls.Config) (net.Conn, error) {
	if rawConn == nil {
		return nil, &utlsHandshakeError{err: errors.New("nil underlying connection")}
	}
	resolvedSNI := strings.Trim(strings.TrimSpace(serverName), "[]")
	if resolvedSNI == "" && baseTLS != nil {
		resolvedSNI = strings.Trim(strings.TrimSpace(baseTLS.ServerName), "[]")
	}

	sessionCache, ticketsDisabled := resolveAppleUTLSSessionCache(ctx, baseTLS)
	cfg := &utls.Config{
		ServerName:                         resolvedSNI,
		MinVersion:                         tls.VersionTLS12,
		InsecureSkipVerify:                 false,
		SessionTicketsDisabled:             ticketsDisabled,
		ClientSessionCache:                 sessionCache,
		OmitEmptyPsk:                       true,
		PreferSkipResumptionOnNilExtension: true,
	}
	if len(nextProtos) > 0 {
		cfg.NextProtos = slices.Clone(nextProtos)
	}
	if baseTLS != nil {
		cfg.RootCAs = baseTLS.RootCAs
		if baseTLS.MinVersion >= tls.VersionTLS12 {
			cfg.MinVersion = baseTLS.MinVersion
		}
		if baseTLS.MaxVersion != 0 {
			cfg.MaxVersion = baseTLS.MaxVersion
		}
		cfg.VerifyPeerCertificate = baseTLS.VerifyPeerCertificate
		cfg.Time = baseTLS.Time
		cfg.Rand = baseTLS.Rand
		cfg.KeyLogWriter = baseTLS.KeyLogWriter
	}

	spec, err := buildSafariClientHelloSpec(nextProtos, cfg.MinVersion, cfg.MaxVersion)
	if err != nil {
		return nil, &utlsHandshakeError{err: err}
	}
	if !cfg.SessionTicketsDisabled && cfg.ClientSessionCache != nil {
		ensureSafariSessionResumptionExtensions(&spec, cfg.MinVersion, cfg.MaxVersion)
	}

	uconn := utls.UClient(rawConn, cfg, utls.HelloCustom)
	if err := uconn.ApplyPreset(&spec); err != nil {
		return nil, &utlsHandshakeError{err: err}
	}
	if err := uconn.HandshakeContext(ctx); err != nil {
		if isUTLSNetworkTransportError(err) {
			return nil, err
		}
		return nil, &utlsHandshakeError{err: err}
	}
	return adaptUTLSConn(uconn), nil
}

func ensureSafariSessionResumptionExtensions(spec *utls.ClientHelloSpec, minVer, maxVer uint16) {
	if spec == nil {
		return
	}
	if minVer == 0 || minVer <= tls.VersionTLS12 {
		hasTicket := false
		for _, ext := range spec.Extensions {
			if _, ok := ext.(*utls.SessionTicketExtension); ok {
				hasTicket = true
				break
			}
		}
		if !hasTicket {
			insertAt := len(spec.Extensions)
			for i := len(spec.Extensions) - 1; i >= 0; i-- {
				switch spec.Extensions[i].(type) {
				case *utls.UtlsPaddingExtension, *utls.UtlsGREASEExtension, utls.PreSharedKeyExtension:
					insertAt = i
				default:
					i = 0
				}
			}
			spec.Extensions = slices.Insert(spec.Extensions, insertAt, utls.TLSExtension(&utls.SessionTicketExtension{}))
		}
	}
	if maxVer == 0 || maxVer >= tls.VersionTLS13 {
		hasPSK := false
		for _, ext := range spec.Extensions {
			if _, ok := ext.(utls.PreSharedKeyExtension); ok {
				hasPSK = true
				break
			}
		}
		if !hasPSK {
			// RFC 8446 Section 4.2.11 requires pre_shared_key to be the final extension.
			spec.Extensions = append(spec.Extensions, &utls.UtlsPreSharedKeyExtension{})
		}
	}
}

// buildSafariClientHelloSpec constructs a Safari-compatible ClientHelloSpec
// based on HelloSafari_Auto with RFC 8879 compress_certificate (zlib) enabled
// to align with modern Safari 17/18 (macOS Sonoma/Sequoia) TLS fingerprints.
func buildSafariClientHelloSpec(nextProtos []string, minVer, maxVer uint16) (utls.ClientHelloSpec, error) {
	spec, err := utls.UTLSIdToSpec(utls.HelloSafari_Auto)
	if err != nil {
		return utls.ClientHelloSpec{}, err
	}
	ensureSafariCompressCertExtension(&spec)
	applySafariALPN(&spec, nextProtos)
	applySafariTLSBounds(&spec, minVer, maxVer)
	return spec, nil
}

func ensureSafariCompressCertExtension(spec *utls.ClientHelloSpec) {
	if spec == nil {
		return
	}
	for _, ext := range spec.Extensions {
		if _, ok := ext.(*utls.UtlsCompressCertExtension); ok {
			return
		}
	}
	compressExt := &utls.UtlsCompressCertExtension{
		Algorithms: []utls.CertCompressionAlgo{utls.CertCompressionZlib},
	}
	// Insert right before trailing padding/GREASE extensions to mirror Safari ordering.
	insertAt := len(spec.Extensions)
	for i := len(spec.Extensions) - 1; i >= 0; i-- {
		switch spec.Extensions[i].(type) {
		case *utls.UtlsPaddingExtension, *utls.UtlsGREASEExtension:
			insertAt = i
		default:
			i = 0
		}
	}
	spec.Extensions = slices.Insert(spec.Extensions, insertAt, utls.TLSExtension(compressExt))
}

func applySafariALPN(spec *utls.ClientHelloSpec, nextProtos []string) {
	if spec == nil {
		return
	}
	if len(nextProtos) == 0 {
		filtered := spec.Extensions[:0]
		for _, ext := range spec.Extensions {
			if _, ok := ext.(*utls.ALPNExtension); ok {
				continue
			}
			filtered = append(filtered, ext)
		}
		spec.Extensions = filtered
		return
	}

	protos := slices.Clone(nextProtos)
	for _, ext := range spec.Extensions {
		if alpn, ok := ext.(*utls.ALPNExtension); ok {
			alpn.AlpnProtocols = protos
			return
		}
	}
	spec.Extensions = append(spec.Extensions, &utls.ALPNExtension{AlpnProtocols: protos})
}

func isUTLSGreaseVersion(v uint16) bool {
	return v == utls.GREASE_PLACEHOLDER || ((v&0x0f0f) == 0x0a0a && (v>>8) == (v&0xff))
}

func applySafariTLSBounds(spec *utls.ClientHelloSpec, minVer, maxVer uint16) {
	if spec == nil {
		return
	}
	if minVer < tls.VersionTLS12 {
		minVer = tls.VersionTLS12
	}
	if maxVer != 0 && maxVer < minVer {
		maxVer = minVer
	}
	if spec.TLSVersMin == 0 || spec.TLSVersMin < minVer {
		spec.TLSVersMin = minVer
	}
	if maxVer != 0 && (spec.TLSVersMax == 0 || spec.TLSVersMax > maxVer) {
		spec.TLSVersMax = maxVer
	}
	if spec.TLSVersMax != 0 && spec.TLSVersMin > spec.TLSVersMax {
		spec.TLSVersMin = spec.TLSVersMax
	}

	for _, ext := range spec.Extensions {
		sv, ok := ext.(*utls.SupportedVersionsExtension)
		if !ok {
			continue
		}
		filtered := make([]uint16, 0, len(sv.Versions))
		hasRealVersion := false
		for _, v := range sv.Versions {
			if isUTLSGreaseVersion(v) {
				filtered = append(filtered, v)
				continue
			}
			if v < minVer {
				continue
			}
			if maxVer != 0 && v > maxVer {
				continue
			}
			filtered = append(filtered, v)
			hasRealVersion = true
		}
		if !hasRealVersion {
			filtered = append(filtered, minVer)
		}
		sv.Versions = filtered
	}
}
