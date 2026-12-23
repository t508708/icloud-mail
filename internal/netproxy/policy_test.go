package netproxy

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"testing"
	"time"
)

func TestPolicyCheckDefaultBlocksSpecialRanges(t *testing.T) {
	policy := Policy{}
	for _, raw := range []string{
		"127.0.0.1", "127.8.8.8", "::1", "0.0.0.0", "::", "169.254.169.254", "169.254.0.1",
		"fe80::1", "224.0.0.1", "ff02::1", "100.100.100.200", "fd00:ec2::254", "::ffff:127.0.0.1",
	} {
		if err := policy.Check(netip.MustParseAddr(raw)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s was not blocked: %v", raw, err)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "10.0.0.5", "172.17.0.1", "192.168.1.10", "100.64.1.1"} {
		if err := policy.Check(netip.MustParseAddr(raw)); err != nil {
			t.Errorf("%s was unexpectedly blocked in default mode: %v", raw, err)
		}
	}
}

func TestPolicyCheckStrictBlocksPrivateRanges(t *testing.T) {
	policy := Policy{BlockPrivate: true}
	for _, raw := range []string{"10.0.0.5", "172.16.3.4", "192.168.0.1", "100.64.1.1", "fd12::1", "198.18.0.1"} {
		if err := policy.Check(netip.MustParseAddr(raw)); !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s was not blocked in strict mode: %v", raw, err)
		}
	}
	if err := policy.Check(netip.MustParseAddr("8.8.4.4")); err != nil {
		t.Errorf("public address blocked: %v", err)
	}
}

func TestPolicyAllowListOverridesBlocks(t *testing.T) {
	policy, err := ParsePolicy("true", "127.0.0.1/32, 10.1.0.0/16;::1")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"127.0.0.1", "10.1.2.3", "::1"} {
		if err := policy.Check(netip.MustParseAddr(raw)); err != nil {
			t.Errorf("%s should be allow-listed: %v", raw, err)
		}
	}
	if err := policy.Check(netip.MustParseAddr("127.0.0.2")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("127.0.0.2 should remain blocked: %v", err)
	}
	if err := policy.Check(netip.MustParseAddr("10.2.0.1")); !errors.Is(err, ErrBlockedAddress) {
		t.Errorf("10.2.0.1 should remain blocked in strict mode: %v", err)
	}
}

func TestParsePolicyRejectsInvalidValues(t *testing.T) {
	if _, err := ParsePolicy("maybe", ""); err == nil {
		t.Fatal("invalid boolean accepted")
	}
	if _, err := ParsePolicy("", "not-a-cidr"); err == nil {
		t.Fatal("invalid CIDR accepted")
	}
	policy, err := ParsePolicy("", "")
	if err != nil || policy.BlockPrivate || len(policy.Allow) != 0 {
		t.Fatalf("empty policy = %+v, %v", policy, err)
	}
}

func TestPolicyCheckEndpointLiteralHosts(t *testing.T) {
	policy := Policy{}
	if err := policy.CheckEndpoint("http://127.0.0.1:7890"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("loopback endpoint accepted: %v", err)
	}
	if err := policy.CheckEndpoint("socks5://[::1]:1080"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("IPv6 loopback endpoint accepted: %v", err)
	}
	if err := policy.CheckEndpoint("user:pass@169.254.169.254:80"); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("metadata endpoint accepted: %v", err)
	}
	if err := policy.CheckEndpoint("http://proxy.example.com:8080"); err != nil {
		t.Fatalf("hostname endpoint rejected before resolution: %v", err)
	}
	if err := policy.CheckEndpoint("http://8.8.8.8:8080"); err != nil {
		t.Fatalf("public endpoint rejected: %v", err)
	}
}

func startConnectProxy(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				request, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil || request.Method != http.MethodConnect {
					return
				}
				_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
			}()
		}
	}()
	return listener.Addr().String()
}

func TestDialContextRefusesLoopbackProxyByDefault(t *testing.T) {
	address := startConnectProxy(t)
	config := Config{Endpoint: "http://" + address, Policy: &Policy{}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := config.DialContext(ctx, "tcp", "example.com:443")
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("DialContext error = %v, want ErrBlockedAddress", err)
	}
	var connectErr *ConnectError
	if !errors.As(err, &connectErr) || !connectErr.Internal || connectErr.Stage != "connect" {
		t.Fatalf("ConnectError = %+v", connectErr)
	}
}

func TestDialContextAllowsAllowListedLoopbackProxy(t *testing.T) {
	address := startConnectProxy(t)
	policy, err := ParsePolicy("", "127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	config := Config{Endpoint: "http://" + address, Policy: &policy}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := config.DialContext(ctx, "tcp", "example.com:443")
	if err != nil {
		t.Fatalf("allow-listed proxy rejected: %v", err)
	}
	_ = conn.Close()
}

func TestDialContextRefusesLiteralFinalHopBehindUpstream(t *testing.T) {
	config := Config{Endpoint: "http://127.0.0.1:9", Upstream: "http://203.0.113.9:8080", Policy: &Policy{}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := config.DialContext(ctx, "tcp", "example.com:443")
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("DialContext error = %v, want ErrBlockedAddress", err)
	}
}

func TestSetDefaultPolicyIsUsedWhenConfigHasNoOverride(t *testing.T) {
	previous := DefaultPolicy()
	t.Cleanup(func() { SetDefaultPolicy(previous) })
	SetDefaultPolicy(Policy{BlockPrivate: true})
	if !DefaultPolicy().BlockPrivate {
		t.Fatal("default policy was not replaced")
	}
	if !(Config{}).policy().BlockPrivate {
		t.Fatal("Config without override ignored the default policy")
	}
}
