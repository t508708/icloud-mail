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

	spec, err := utls.UTLSIdToSpec(utls.HelloSafari_Auto)
	if err != nil {
		return nil, &utlsHandshakeError{err: err}
	}
	applySafariALPN(&spec, nextProtos)
	applySafariTLSBounds(&spec, cfg.MinVersion, cfg.MaxVersion)

	uconn := utls.UClient(rawConn, cfg, utls.HelloCustom)
	if err := uconn.ApplyPreset(&spec); err != nil {
		return nil, &utlsHandshakeError{err: err}
	}
	if err := uconn.HandshakeContext(ctx); err != nil {
		return nil, &utlsHandshakeError{err: err}
	}
	return adaptUTLSConn(uconn), nil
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
