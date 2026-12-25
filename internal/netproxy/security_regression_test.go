package netproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPConnectRejectsControlCharsAndInvalidPorts(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	badTargets := []string{
		"example.com\r\nX-Injected: 1:443",
		"example.com\nEvil: 1:443",
		"example.com bad:443",
		"example.com/path:443",
		"example.com:0",
		"example.com:65536",
		"example.com:-1",
		":443",
	}
	for _, target := range badTargets {
		if _, err := httpConnect(c1, Endpoint{}, target); err == nil {
			t.Errorf("httpConnect(%q) unexpectedly succeeded", target)
		}
	}
}

func TestSOCKS5ConnectChecksAuthSubnegotiationVersion(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()

	go func() {
		buf := make([]byte, 256)
		_, _ = server.Read(buf)
		_, _ = server.Write([]byte{5, 2})
		_, _ = server.Read(buf)
		// Invalid RFC 1929 version byte (0x02 instead of 0x01) with status 0x00.
		_, _ = server.Write([]byte{2, 0})
	}()

	err := socks5Connect(client, Endpoint{username: "u", password: "p"}, "example.com:443")
	if !errors.Is(err, ErrAuthentication) {
		t.Fatalf("socks5Connect error = %v, want ErrAuthentication", err)
	}
}

func TestUTLSNetworkDropDoesNotFallbackToStdlib(t *testing.T) {
	t.Setenv(EnvAppleTLSProfile, string(AppleTLSProfileSafari))

	fixture := newTestAppleTLSServer(t, true, []string{"gsa.apple.com"})
	targetAddr := fixture.server.Listener.Addr().String()

	eofLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eofLn.Close() })
	go func() {
		for {
			conn, err := eofLn.Accept()
			if err != nil {
				return
			}
			// Simulate transient proxy EOF during TLS handshake.
			_ = conn.Close()
		}
	}()

	var baseDials atomic.Int32
	base := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			baseDials.Add(1)
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, targetAddr)
		},
		TLSClientConfig: &tls.Config{
			RootCAs:    fixture.rootCAs,
			MinVersion: tls.VersionTLS12,
		},
		ForceAttemptHTTP2: true,
	}
	dropDial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, eofLn.Addr().String())
	}

	rt := WrapAppleTransport(base, dropDial)
	client := &http.Client{Transport: rt, Timeout: 5 * time.Second}

	before := AppleTLSFallbackCount()
	if _, err := client.Get("https://gsa.apple.com/plain"); err == nil {
		t.Fatal("expected GET to fail on proxy EOF without falling back to stdlib")
	}
	if got := AppleTLSFallbackCount(); got != before {
		t.Fatalf("AppleTLSFallbackCount = %d, want %d", got, before)
	}
	if baseDials.Load() != 0 {
		t.Fatalf("stdlib base DialContext called %d times on network EOF, want 0", baseDials.Load())
	}
}

func TestGuardedPublicDialContextBlocksLoopbackUnlessAllowed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	prev := DefaultPolicy()
	t.Cleanup(func() { SetDefaultPolicy(prev) })
	SetDefaultPolicy(Policy{})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := GuardedPublicDialContext(ctx, "tcp", ln.Addr().String())
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("GuardedPublicDialContext error = %v, want ErrBlockedAddress", err)
	}

	allow, err := ParsePolicy("", "127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	SetDefaultPolicy(allow)
	conn, err = GuardedPublicDialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("GuardedPublicDialContext with allow-list failed: %v", err)
	}
	_ = conn.Close()
}
