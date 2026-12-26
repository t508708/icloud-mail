package config

import (
	"testing"

	"icloud-api/internal/netproxy"
)

func TestHasBroadPrivateTrustedProxies(t *testing.T) {
	for _, raw := range []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "fc00::/7"} {
		if !HasBroadPrivateTrustedProxies(Config{TrustedProxies: []string{raw}}) {
			t.Fatalf("%s should be considered broad private proxy trust", raw)
		}
	}
	for _, raw := range []string{"10.0.0.1", "10.0.0.0/32", "192.168.1.0/24", "203.0.113.0/24"} {
		if HasBroadPrivateTrustedProxies(Config{TrustedProxies: []string{raw}}) {
			t.Fatalf("%s should remain narrow", raw)
		}
	}
}

func TestCNIMAPDirectEnvConfig(t *testing.T) {
	prevDirect := netproxy.CNIMAPDirect()
	prevEgress := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetCNIMAPDirect(prevDirect)
		netproxy.SetEnvDefaultEgress(prevEgress)
		netproxy.SetDefaultPolicy(prevPolicy)
	})

	setMinimal := func(t *testing.T) {
		t.Helper()
		t.Setenv("ICLOUD_API_DATABASE_URL", "postgres://user:pass@127.0.0.1:5432/icloud_api?sslmode=disable")
		t.Setenv("ICLOUD_API_MASTER_KEY_FILE", t.TempDir()+"/master.key")
		t.Setenv("ICLOUD_API_ADMIN_PATH_FILE", t.TempDir()+"/admin.path")
		t.Setenv("ICLOUD_API_MAIL_CONTENT_DIR", t.TempDir()+"/mail")
	}

	t.Run("default_false", func(t *testing.T) {
		setMinimal(t)
		t.Setenv(netproxy.EnvCNIMAPDirect, "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.CNIMAPDirect {
			t.Fatal("expected CNIMAPDirect to default to false")
		}
		if netproxy.CNIMAPDirect() {
			t.Fatal("expected netproxy.CNIMAPDirect() to default to false")
		}
	})

	t.Run("explicit_true", func(t *testing.T) {
		setMinimal(t)
		t.Setenv(netproxy.EnvCNIMAPDirect, "true")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if !cfg.CNIMAPDirect {
			t.Fatal("expected CNIMAPDirect to be true when ICLOUD_API_CN_IMAP_DIRECT=true")
		}
		if !netproxy.CNIMAPDirect() {
			t.Fatal("expected netproxy.CNIMAPDirect() to be synced to true")
		}
	})

	t.Run("invalid_bool_rejected", func(t *testing.T) {
		setMinimal(t)
		t.Setenv(netproxy.EnvCNIMAPDirect, "not-a-bool")
		if _, err := Load(); err == nil {
			t.Fatal("expected invalid ICLOUD_API_CN_IMAP_DIRECT value to fail Load()")
		}
	})
}
