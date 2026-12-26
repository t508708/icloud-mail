package mail

import (
	"testing"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

func TestAccountSettingsUsesDefaultEgressAndPrefersDedicated(t *testing.T) {
	prev := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetDefaultEgress(prev)
		netproxy.SetDefaultPolicy(prevPolicy)
	})
	netproxy.SetDefaultPolicy(netproxy.Policy{BlockPrivate: false})
	netproxy.SetDefaultEgress(netproxy.Config{
		Endpoint: "http://host.docker.internal:17902",
	})

	fetcher := &Fetcher{
		ProxyDecrypt: func(ciphertext string) (string, error) {
			if ciphertext == "enc-dedicated" {
				return "socks5://203.0.113.77:1080", nil
			}
			return "", nil
		},
	}

	fallbackSettings, err := fetcher.accountSettings(domain.Account{
		ID:      1,
		Email:   "fallback@icloud.com",
		Enabled: true,
	}, fetchSettings{})
	if err != nil {
		t.Fatalf("accountSettings fallback: %v", err)
	}
	if fallbackSettings.proxy == nil || fallbackSettings.proxy.Endpoint != "http://host.docker.internal:17902" {
		t.Fatalf("expected default fallback proxy, got %+v", fallbackSettings.proxy)
	}

	dedicatedSettings, err := fetcher.accountSettings(domain.Account{
		ID:      2,
		Email:   "dedicated@icloud.com",
		Enabled: true,
		Proxy: &domain.AccountProxyConfig{
			AccountID:          2,
			Enabled:            true,
			EndpointCiphertext: "enc-dedicated",
		},
	}, fetchSettings{})
	if err != nil {
		t.Fatalf("accountSettings dedicated: %v", err)
	}
	if dedicatedSettings.proxy == nil || dedicatedSettings.proxy.Endpoint != "socks5://203.0.113.77:1080" {
		t.Fatalf("expected dedicated proxy override, got %+v", dedicatedSettings.proxy)
	}
}

func TestCNIMAPDirectSwitchRouting(t *testing.T) {
	prevEgress := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	prevDirect := netproxy.CNIMAPDirect()
	t.Cleanup(func() {
		netproxy.SetDefaultEgress(prevEgress)
		netproxy.SetDefaultPolicy(prevPolicy)
		netproxy.SetCNIMAPDirect(prevDirect)
	})
	netproxy.SetDefaultPolicy(netproxy.Policy{BlockPrivate: false})
	netproxy.SetDefaultEgress(netproxy.Config{
		Endpoint: "http://host.docker.internal:17902",
	})
	netproxy.SetCNIMAPDirect(false)

	fetcher := &Fetcher{
		ProxyDecrypt: func(ciphertext string) (string, error) {
			if ciphertext == "enc-dedicated" {
				return "socks5://203.0.113.77:1080", nil
			}
			return "", nil
		},
	}

	// 1. Default (ICLOUD_API_CN_IMAP_DIRECT=false): CN hosts MUST still route through DefaultEgress.
	for _, host := range []string{"p50-imap.mail.icloud.com.cn", "IMAP.MAIL.ME.COM.CN"} {
		got, err := fetcher.accountSettings(domain.Account{
			ID:       10,
			Email:    "cn@icloud.com",
			Enabled:  true,
			IMAPHost: host,
		}, fetcher.settings())
		if err != nil {
			t.Fatalf("accountSettings(%s, direct=false): %v", host, err)
		}
		if eff := got.effectiveProxy(host + ":993"); eff == nil || eff.Endpoint != "http://host.docker.internal:17902" {
			t.Fatalf("direct=false must use DefaultEgress for %s, got %+v", host, eff)
		}
	}

	// 2. Explicit CNIMAPDirect=true: CN hosts without dedicated proxy bypass DefaultEgress.
	fetcher.CNIMAPDirect = true
	for _, host := range []string{"p50-imap.mail.icloud.com.cn", "IMAP.MAIL.ICLOUD.COM.CN", "imap.mail.me.com.cn"} {
		got, err := fetcher.accountSettings(domain.Account{
			ID:       11,
			Email:    "cn@icloud.com",
			Enabled:  true,
			IMAPHost: host,
		}, fetcher.settings())
		if err != nil {
			t.Fatalf("accountSettings(%s, direct=true): %v", host, err)
		}
		if got.proxy != nil || got.effectiveProxy(host+":993") != nil {
			t.Fatalf("direct=true should bypass DefaultEgress for %s, got proxy=%+v", host, got.proxy)
		}
	}

	// 3. Explicit CNIMAPDirect=true with Native account whose IMAP host is discovered later.
	nativeGot, err := fetcher.accountSettings(domain.Account{
		ID:          12,
		Email:       "native@icloud.com",
		Enabled:     true,
		ReceiveMode: domain.ReceiveModeNative,
	}, fetcher.settings())
	if err != nil {
		t.Fatalf("accountSettings(native, direct=true): %v", err)
	}
	if eff := nativeGot.effectiveProxy("p63-imap.mail.icloud.com.cn:993"); eff != nil {
		t.Fatalf("native CN host must bypass DefaultEgress when CNIMAPDirect=true, got %+v", eff)
	}
	if eff := nativeGot.effectiveProxy("p12-imap.mail.icloud.com:993"); eff == nil || eff.Endpoint != "http://host.docker.internal:17902" {
		t.Fatalf("native global host must still use DefaultEgress when CNIMAPDirect=true, got %+v", eff)
	}

	// 4. Non-CN hosts MUST still use DefaultEgress even when CNIMAPDirect=true.
	for _, host := range []string{"imap.mail.me.com", "p12-imap.mail.icloud.com"} {
		got, err := fetcher.accountSettings(domain.Account{
			ID:       13,
			Email:    "global@icloud.com",
			Enabled:  true,
			IMAPHost: host,
		}, fetcher.settings())
		if err != nil {
			t.Fatalf("accountSettings(%s, direct=true): %v", host, err)
		}
		if eff := got.effectiveProxy(host + ":993"); eff == nil || eff.Endpoint != "http://host.docker.internal:17902" {
			t.Fatalf("non-CN host %s must still use DefaultEgress, got %+v", host, eff)
		}
	}

	// 5. Per-account dedicated proxy MUST always take precedence over CNIMAPDirect=true.
	dedicatedCN, err := fetcher.accountSettings(domain.Account{
		ID:       14,
		Email:    "cn-dedicated@icloud.com",
		Enabled:  true,
		IMAPHost: "p50-imap.mail.icloud.com.cn",
		Proxy: &domain.AccountProxyConfig{
			AccountID:          14,
			Enabled:            true,
			EndpointCiphertext: "enc-dedicated",
		},
	}, fetcher.settings())
	if err != nil {
		t.Fatalf("accountSettings(cn dedicated): %v", err)
	}
	if eff := dedicatedCN.effectiveProxy("p50-imap.mail.icloud.com.cn:993"); eff == nil || eff.Endpoint != "socks5://203.0.113.77:1080" {
		t.Fatalf("dedicated proxy must override CNIMAPDirect=true, got %+v", eff)
	}
}
