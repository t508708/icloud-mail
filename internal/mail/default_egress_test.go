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
