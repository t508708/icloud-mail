package mail

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestArchiveCursorReset(t *testing.T) {
	state := &domain.IMAPSyncState{AccountID: 1, UIDValidity: 8, LastUID: 100}
	for _, tc := range []struct {
		next, validity uint32
		reset, rewind  bool
	}{
		{1, 8, true, true},
		{80, 8, true, true},
		{100, 8, true, true},
		{101, 8, false, false},
		{102, 8, false, false},
		{80, 9, true, false},
	} {
		reset, rewind := archiveCursorReset(state, 1, tc.validity, tc.next-1)
		if reset != tc.reset || rewind != tc.rewind {
			t.Errorf("UIDNEXT=%d UIDVALIDITY=%d: reset=%t rewind=%t", tc.next, tc.validity, reset, rewind)
		}
	}
}

func TestArchiveSequenceLowerBoundAfterAppend(t *testing.T) {
	for _, tc := range []struct {
		uids        []uint32
		last, upper uint32
		want        uint64
	}{
		{[]uint32{1, 5, 31, 38, 41, 42}, 10, 40, 3},
		{[]uint32{2, 6, 40, 50, 60, 70, 80}, 10, 40, 3},
		{[]uint32{2, 6, 41, 42}, 10, 40, 5},
		{[]uint32{41}, 0, 40, 2},
		{[]uint32{1, 2, 3}, 1, 3, 2},
		{nil, 0, 1, 1},
	} {
		got, err := archiveSequenceLowerBound(uint32(len(tc.uids)), tc.last, tc.upper, func(seq uint64) (uint32, error) {
			return tc.uids[seq-1], nil
		})
		if err != nil || got != tc.want {
			t.Errorf("UIDs=%v got %d, %v; want %d", tc.uids, got, err, tc.want)
		}
	}
	failure := errors.New("unstable mailbox")
	if _, err := archiveSequenceLowerBound(2, 1, 4, func(uint64) (uint32, error) { return 0, failure }); !errors.Is(err, failure) {
		t.Fatalf("lost probe error: %v", err)
	}
}

func allowLoopbackForTest(t *testing.T) {
	t.Helper()
	prev := netproxy.DefaultPolicy()
	allowed := prev
	allowed.Allow = append(append([]netip.Prefix(nil), prev.Allow...), netip.MustParsePrefix("127.0.0.1/32"))
	netproxy.SetDefaultPolicy(allowed)
	t.Cleanup(func() {
		netproxy.SetDefaultPolicy(prev)
	})
}

func TestArchiveTLSHandshakeTimeout(t *testing.T) {
	allowLoopbackForTest(t)
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	for _, tc := range []struct {
		host   string
		parent time.Duration
		dials  int
	}{
		{"p209-imap.mail.icloud.com.cn", 3 * time.Second, 2},
		{"imap.mail.icloud.com.cn", 20 * time.Millisecond, 1},
		{"imap.mail.icloud.com", 3 * time.Second, 1},
		{"imap.example.com", 3 * time.Second, 1},
	} {
		t.Run(tc.host, func(t *testing.T) {
			// The TCP backlog accepts the dial but never sends a TLS response.
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ctx, cancel := context.WithTimeout(context.Background(), tc.parent)
			defer cancel()
			settings := fetchSettings{timeout: 100 * time.Millisecond, pool: &connectionPool{}}
			_, err = dialArchiveTLS(ctx, ln.Addr().String(), tc.host, settings)
			if !errors.Is(err, context.DeadlineExceeded) || int(settings.pool.metrics.FreshDials) != tc.dials {
				t.Fatalf("dials=%d want %d, err=%v", settings.pool.metrics.FreshDials, tc.dials, err)
			}
		})
	}
}

func TestDialArchiveIMAP_UsesUTLSForAppleHostsOnly(t *testing.T) {
	allowLoopbackForTest(t)
	t.Setenv(netproxy.EnvAppleTLSProfile, string(netproxy.AppleTLSProfileSafari))
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "IMAP Test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "imap.mail.me.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"imap.mail.me.com", "imap.example.com"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}

	probe := func(serverName string) (*tls.ClientHelloInfo, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		var got *tls.ClientHelloInfo
		done := make(chan struct{})
		go func() {
			defer close(done)
			serverRaw, err := ln.Accept()
			if err != nil {
				return
			}
			defer serverRaw.Close()
			srv := tls.Server(serverRaw, &tls.Config{
				Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
				GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
					got = chi
					return nil, nil
				},
			})
			_ = srv.SetDeadline(time.Now().Add(3 * time.Second))
			_ = srv.Handshake()
		}()
		_, hsErr := dialArchiveIMAP(context.Background(), ln.Addr().String(), serverName, fetchSettings{
			timeout: 3 * time.Second,
		})
		<-done
		return got, hsErr
	}

	appleCHI, appleErr := probe("imap.mail.me.com")
	if appleErr == nil || appleCHI == nil {
		t.Fatalf("expected strict cert failure with captured ClientHello for Apple host, err=%v chi=%v", appleErr, appleCHI)
	}
	if len(appleCHI.SupportedProtos) != 0 {
		t.Fatalf("expected no ALPN for Apple IMAP uTLS, got %v", appleCHI.SupportedProtos)
	}
	hasGREASE := false
	for _, cs := range appleCHI.CipherSuites {
		if cs&0x0f0f == 0x0a0a {
			hasGREASE = true
			break
		}
	}
	if !hasGREASE {
		t.Fatalf("expected Safari uTLS GREASE cipher suite for imap.mail.me.com, got %x", appleCHI.CipherSuites)
	}

	otherCHI, otherErr := probe("imap.example.com")
	if otherErr == nil || otherCHI == nil {
		t.Fatalf("expected strict cert failure with captured ClientHello for non-Apple host, err=%v chi=%v", otherErr, otherCHI)
	}
	for _, cs := range otherCHI.CipherSuites {
		if cs&0x0f0f == 0x0a0a {
			t.Fatalf("non-Apple IMAP host should stay on stdlib TLS without Safari GREASE, got %x", otherCHI.CipherSuites)
		}
	}
}
