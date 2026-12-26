package mail

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestFetcherAccountProxyOwnershipSingleVsSharedCarrier(t *testing.T) {
	t.Run("single account rejects cross-account proxy ownership mismatch", func(t *testing.T) {
		f := NewFetcher()
		decryptCalls := 0
		f.ProxyAccountDecrypt = func(ownerID int64, field, ciphertext string) (string, error) {
			decryptCalls++
			return ciphertext, nil
		}
		_, err := f.accountSettings(domain.Account{
			ID: 20,
			Proxy: &domain.AccountProxyConfig{
				AccountID:          10,
				Enabled:            true,
				EndpointCiphertext: "http://198.51.100.10:8080",
			},
		}, f.settings())
		if err == nil || err.Error() != "IMAP account proxy ownership mismatch" {
			t.Fatalf("expected ownership mismatch error, got %v", err)
		}
		if decryptCalls != 0 {
			t.Fatalf("expected decryptor not to run on ownership mismatch, got %d calls", decryptCalls)
		}
	})

	t.Run("shared carrier negative ID allows owner proxy and decrypts with proxy AccountID AAD", func(t *testing.T) {
		f := NewFetcher()
		var gotOwnerIDs []int64
		var gotFields []string
		f.ProxyAccountDecrypt = func(ownerID int64, field, ciphertext string) (string, error) {
			gotOwnerIDs = append(gotOwnerIDs, ownerID)
			gotFields = append(gotFields, field)
			return ciphertext, nil
		}
		settings, err := f.accountSettings(domain.Account{
			ID: -77,
			Proxy: &domain.AccountProxyConfig{
				AccountID:          10,
				Enabled:            true,
				EndpointCiphertext: "http://198.51.100.10:8080",
				UpstreamCiphertext: "socks5://198.51.100.11:1080",
			},
		}, f.settings())
		if err != nil {
			t.Fatalf("shared carrier accountSettings failed: %v", err)
		}
		if settings.proxy == nil || settings.proxy.Endpoint != "http://198.51.100.10:8080" || settings.proxy.Upstream != "socks5://198.51.100.11:1080" {
			t.Fatalf("unexpected resolved proxy settings: %+v", settings.proxy)
		}
		if len(gotOwnerIDs) != 2 || gotOwnerIDs[0] != 10 || gotOwnerIDs[1] != 10 {
			t.Fatalf("expected AAD ownerID=10 for endpoint and upstream, got %v (%v)", gotOwnerIDs, gotFields)
		}
	})
}

func TestFetcherDirectDialRespectsBlockPrivateAndKeepsSSRFGuards(t *testing.T) {
	prev := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetDefaultPolicy(prev)
	})

	t.Run("loopback and metadata remain blocked even when BlockPrivate is false", func(t *testing.T) {
		p := prev
		p.BlockPrivate = false
		netproxy.SetDefaultPolicy(p)

		settings := fetchSettings{timeout: 150 * time.Millisecond}
		for _, addr := range []string{"127.0.0.1:993", "169.254.169.254:993"} {
			if _, err := settings.dialContext(context.Background(), addr); !errors.Is(err, netproxy.ErrBlockedAddress) {
				t.Fatalf("direct dial to %s must remain blocked with ErrBlockedAddress, got %v", addr, err)
			}
		}
	})

	t.Run("default blocks RFC1918 and CGNAT against DNS rebinding while permitting TUN Fake-IP 198.18.0.0/15", func(t *testing.T) {
		relaxed := prev
		relaxed.BlockPrivate = false
		relaxed.Allow = nil
		netproxy.SetDefaultPolicy(relaxed)

		settings := fetchSettings{timeout: 100 * time.Millisecond}
		for _, addr := range []string{"10.255.255.1:993", "192.168.1.10:993", "100.64.0.1:993"} {
			if _, err := settings.dialContext(context.Background(), addr); !errors.Is(err, netproxy.ErrBlockedAddress) {
				t.Fatalf("default direct IMAP dial must block %s with ErrBlockedAddress, got %v", addr, err)
			}
		}

		// Clash/mihomo/sing-box TUN Fake-IP 198.18.0.1 must pass SSRF guard when BlockPrivate=false.
		if conn, err := settings.dialContext(context.Background(), "198.18.0.1:1"); err == nil {
			_ = conn.Close()
		} else if errors.Is(err, netproxy.ErrBlockedAddress) {
			t.Fatalf("BlockPrivate=false must allow TUN Fake-IP 198.18.0.1 past SSRF guard, got %v", err)
		}

		// Strict BlockPrivate=true blocks 198.18.0.0/15 as well.
		strict := prev
		strict.BlockPrivate = true
		strict.Allow = nil
		netproxy.SetDefaultPolicy(strict)
		for _, addr := range []string{"198.18.0.1:993", "10.255.255.1:993"} {
			if _, err := settings.dialContext(context.Background(), addr); !errors.Is(err, netproxy.ErrBlockedAddress) {
				t.Fatalf("BlockPrivate=true must block %s with ErrBlockedAddress, got %v", addr, err)
			}
		}

		// Explicitly allow-listed internal IMAP CIDRs still succeed.
		if privIP := firstLocalPrivateIPv4(); privIP != "" {
			parsedIP, err := netip.ParseAddr(privIP)
			if err != nil {
				t.Fatal(err)
			}
			allowed := prev
			allowed.BlockPrivate = false
			allowed.Allow = []netip.Prefix{netip.PrefixFrom(parsedIP, parsedIP.BitLen())}
			netproxy.SetDefaultPolicy(allowed)

			ln, err := net.Listen("tcp", net.JoinHostPort(privIP, "0"))
			if err == nil {
				defer ln.Close()
				go func() {
					c, acceptErr := ln.Accept()
					if acceptErr == nil {
						_ = c.Close()
					}
				}()
				conn, dialErr := settings.dialContext(context.Background(), ln.Addr().String())
				if dialErr != nil {
					t.Fatalf("expected allow-listed private IMAP %s to succeed, got %v", ln.Addr(), dialErr)
				}
				_ = conn.Close()
			}
		}
	})
}

func firstLocalPrivateIPv4() string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP == nil {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || !ip4.IsPrivate() {
			continue
		}
		return ip4.String()
	}
	return ""
}
