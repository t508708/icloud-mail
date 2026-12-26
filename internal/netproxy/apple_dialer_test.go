package netproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"
)

func TestIsCNIMAPHostAndAppleIMAPHost(t *testing.T) {
	cnHosts := []string{
		"imap.mail.icloud.com.cn",
		"P50-IMAP.MAIL.ICLOUD.COM.CN",
		"p12-imap.mail.icloud.com.cn.",
		"imap.mail.icloud.com.cn:993",
		"imap.mail.me.com.cn",
		"IMAP.MAIL.ME.COM.CN:993",
	}
	for _, h := range cnHosts {
		if !IsCNIMAPHost(h) {
			t.Errorf("IsCNIMAPHost(%q) = false, want true", h)
		}
	}
	if !IsAppleIMAPHost("imap.mail.me.com.cn") {
		t.Fatal("IsAppleIMAPHost(imap.mail.me.com.cn) = false, want true")
	}

	nonCNHosts := []string{
		"",
		"imap.mail.me.com",
		"p12-imap.mail.icloud.com",
		"icloud.com.cn",
		".icloud.com.cn",
		"a..b.icloud.com.cn",
		"evil-icloud.com.cn",
		"imap.mail.me.com.cn.evil.test",
		"mail.example.com",
	}
	for _, h := range nonCNHosts {
		if IsCNIMAPHost(h) {
			t.Errorf("IsCNIMAPHost(%q) = true, want false", h)
		}
	}
}

func TestDialAppleUTLS_ResumesTLS13SessionAndIsolatesRootPools(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Apple CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "imap.mail.icloud.com.cn"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"imap.mail.icloud.com.cn"},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	var ticketKey [32]byte
	if _, err := io.ReadFull(rand.Reader, ticketKey[:]); err != nil {
		t.Fatal(err)
	}
	serverCfg := &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER, caDER}, PrivateKey: leafKey}},
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
	}
	serverCfg.SetSessionTicketKeys([][32]byte{ticketKey})

	handshakeOnce := func(roots *x509.CertPool, cache *AppleUTLSSessionCache, disableTickets bool) (tls.ConnectionState, error) {
		clientRaw, serverRaw := net.Pipe()
		defer clientRaw.Close()
		defer serverRaw.Close()
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			srv := tls.Server(serverRaw, serverCfg.Clone())
			_ = srv.SetDeadline(time.Now().Add(5 * time.Second))
			if hsErr := srv.Handshake(); hsErr != nil {
				return
			}
			// Send one application byte so Go's TLS 1.3 server flushes its
			// post-handshake NewSessionTicket before closing.
			_, _ = srv.Write([]byte("OK\n"))
			var buf [8]byte
			_, _ = srv.Read(buf[:])
			_ = srv.Close()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if cache != nil {
			ctx = WithAppleUTLSSessionCache(ctx, cache)
		}
		conn, hsErr := DialAppleUTLS(ctx, clientRaw, "imap.mail.icloud.com.cn", nil, &tls.Config{
			RootCAs:                roots,
			MinVersion:             tls.VersionTLS12,
			SessionTicketsDisabled: disableTickets,
		})
		if hsErr != nil {
			<-srvDone
			return tls.ConnectionState{}, hsErr
		}
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 3)
		if _, err := io.ReadFull(conn, buf); err != nil {
			_ = conn.Close()
			<-srvDone
			return tls.ConnectionState{}, err
		}
		state := conn.(interface{ ConnectionState() tls.ConnectionState }).ConnectionState()
		_, _ = conn.Write([]byte("BYE\n"))
		_ = conn.Close()
		<-srvDone
		return state, nil
	}

	// Default DialAppleUTLS without an explicit isolated cache must never resume.
	noCache1, err := handshakeOnce(pool, nil, false)
	if err != nil {
		t.Fatalf("default handshake #1 failed: %v", err)
	}
	noCache2, err := handshakeOnce(pool, nil, false)
	if err != nil {
		t.Fatalf("default handshake #2 failed: %v", err)
	}
	if noCache1.DidResume || noCache2.DidResume {
		t.Fatal("default DialAppleUTLS without explicit isolated cache must not resume TLS sessions")
	}

	// Explicit SessionTicketsDisabled must always disable resumption even when a cache is attached.
	cacheA := NewAppleUTLSSessionCache(4)
	first, err := handshakeOnce(pool, cacheA, false)
	if err != nil {
		t.Fatalf("first TLS 1.3 handshake failed: %v", err)
	}
	if first.Version != tls.VersionTLS13 {
		t.Fatalf("first handshake version = %x, want TLS 1.3", first.Version)
	}
	if first.DidResume {
		t.Fatal("first handshake should not have resumed")
	}
	disabledRes, err := handshakeOnce(pool, cacheA, true)
	if err != nil {
		t.Fatalf("SessionTicketsDisabled handshake failed: %v", err)
	}
	if disabledRes.DidResume {
		t.Fatal("baseTLS.SessionTicketsDisabled=true must disable TLS session resumption")
	}

	// Second handshake with the same isolated cache resumes the TLS 1.3 session.
	second, err := handshakeOnce(pool, cacheA, false)
	if err != nil {
		t.Fatalf("second TLS 1.3 handshake failed: %v", err)
	}
	if !second.DidResume {
		t.Fatal("expected second DialAppleUTLS handshake on same isolated cache to resume TLS 1.3 session")
	}

	// A separate isolated cache (distinct account/proxy) must never share tickets.
	cacheB := NewAppleUTLSSessionCache(4)
	otherAccount, err := handshakeOnce(pool, cacheB, false)
	if err != nil {
		t.Fatalf("isolated cacheB handshake failed: %v", err)
	}
	if otherAccount.DidResume {
		t.Fatal("distinct AppleUTLSSessionCache must not resume another account/proxy session")
	}

	// A different untrusted RootCAs pool must fail certificate verification.
	if _, err := handshakeOnce(x509.NewCertPool(), cacheB, false); err == nil {
		t.Fatal("expected untrusted RootCAs pool to fail certificate verification without resuming cached session")
	}

	// Concurrent handshakes on the same isolated cache must remain race-free under -race.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := handshakeOnce(pool, cacheA, false); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent DialAppleUTLS failed: %v", err)
	}
}
