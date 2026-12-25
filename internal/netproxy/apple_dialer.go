package netproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"slices"
	"strings"

	utls "github.com/refraction-networking/utls"
)

// IsAppleIMAPHost reports whether host belongs to Apple's IMAP service
// (imap.mail.me.com, *.mail.me.com, *.icloud.com, or *.icloud.com.cn).
func IsAppleIMAPHost(host string) bool {
	h := normalizeAppleHost(host)
	if h == "" {
		return false
	}
	if h == "imap.mail.me.com" {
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

// DialAppleUTLS performs a Safari/Apple uTLS handshake over an already
// established TCP/tunnel connection using the caller's ALPN protocols, strict
// certificate/SNI verification, and no cross-account TLS session ticket cache.
// On failure, rawConn is left open for the caller to close.
func DialAppleUTLS(ctx context.Context, rawConn net.Conn, serverName string, nextProtos []string, baseTLS *tls.Config) (net.Conn, error) {
	if rawConn == nil {
		return nil, &utlsHandshakeError{err: errors.New("nil underlying connection")}
	}
	resolvedSNI := strings.Trim(strings.TrimSpace(serverName), "[]")
	if resolvedSNI == "" && baseTLS != nil {
		resolvedSNI = strings.Trim(strings.TrimSpace(baseTLS.ServerName), "[]")
	}

	cfg := &utls.Config{
		ServerName:             resolvedSNI,
		MinVersion:             tls.VersionTLS12,
		InsecureSkipVerify:     false,
		SessionTicketsDisabled: true,
		ClientSessionCache:     nil,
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
