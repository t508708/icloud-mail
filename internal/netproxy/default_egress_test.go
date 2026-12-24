package netproxy

import (
	"strings"
	"testing"
)

func TestParseDefaultEgress(t *testing.T) {
	t.Parallel()

	allowPrivate := Policy{BlockPrivate: false}
	blockPrivate := Policy{BlockPrivate: true}

	t.Run("empty returns empty config", func(t *testing.T) {
		cfg, err := ParseDefaultEgress("  ", "", allowPrivate)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Endpoint != "" || cfg.Upstream != "" {
			t.Fatalf("expected empty config, got %+v", cfg)
		}
	})

	t.Run("upstream without endpoint fails", func(t *testing.T) {
		_, err := ParseDefaultEgress("", "http://user:secret-pass@proxy.example.com:8080", allowPrivate)
		if err == nil {
			t.Fatal("expected error when upstream is set without endpoint")
		}
		if strings.Contains(err.Error(), "secret-pass") {
			t.Fatalf("error leaked credentials: %v", err)
		}
	})

	t.Run("malformed endpoint fails without credential leak", func(t *testing.T) {
		_, err := ParseDefaultEgress("ftp://user:super-secret@proxy.example.com:21", "", allowPrivate)
		if err == nil {
			t.Fatal("expected error for unsupported scheme")
		}
		if strings.Contains(err.Error(), "super-secret") {
			t.Fatalf("error leaked credentials: %v", err)
		}
	})

	t.Run("policy violation fails without credential leak", func(t *testing.T) {
		_, err := ParseDefaultEgress("http://user:top-secret@127.0.0.1:17902", "", allowPrivate)
		if err == nil {
			t.Fatal("expected loopback endpoint to be rejected")
		}
		if strings.Contains(err.Error(), "top-secret") {
			t.Fatalf("error leaked credentials: %v", err)
		}

		_, err = ParseDefaultEgress("http://user:priv-secret@172.17.0.1:17902", "", blockPrivate)
		if err == nil {
			t.Fatal("expected private endpoint to be rejected when BlockPrivate=true")
		}
		if strings.Contains(err.Error(), "priv-secret") {
			t.Fatalf("error leaked credentials: %v", err)
		}
	})

	t.Run("valid host gateway and upstream succeed", func(t *testing.T) {
		cfg, err := ParseDefaultEgress(
			"http://user:pass@host.docker.internal:17902",
			"socks5://upuser:uppass@203.0.113.10:1080",
			allowPrivate,
		)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Endpoint != "http://user:pass@host.docker.internal:17902" {
			t.Fatalf("unexpected endpoint: %q", cfg.Endpoint)
		}
		if cfg.Upstream != "socks5://upuser:uppass@203.0.113.10:1080" {
			t.Fatalf("unexpected upstream: %q", cfg.Upstream)
		}
	})
}

func TestDefaultEgressSummaryRedactsCredentials(t *testing.T) {
	t.Parallel()

	if got := DefaultEgressSummary(Config{}); got != "" {
		t.Fatalf("expected empty summary, got %q", got)
	}

	got := DefaultEgressSummary(Config{
		Endpoint: "http://proxyuser:secret123@host.docker.internal:17902",
	})
	if got != "http://host.docker.internal:17902" {
		t.Fatalf("unexpected summary: %q", got)
	}
	if strings.Contains(got, "proxyuser") || strings.Contains(got, "secret123") {
		t.Fatalf("summary leaked credentials: %q", got)
	}

	chained := DefaultEgressSummary(Config{
		Endpoint: "http://proxyuser:secret123@host.docker.internal:17902",
		Upstream: "socks5://upuser:upsecret@203.0.113.10:1080",
	})
	if chained != "socks5://203.0.113.10:1080 -> http://host.docker.internal:17902" {
		t.Fatalf("unexpected chained summary: %q", chained)
	}
	if strings.Contains(chained, "secret123") || strings.Contains(chained, "upsecret") {
		t.Fatalf("chained summary leaked credentials: %q", chained)
	}
}

func TestSetAndGetDefaultEgress(t *testing.T) {
	prev := DefaultEgress()
	t.Cleanup(func() { SetDefaultEgress(prev) })

	SetDefaultEgress(Config{
		Endpoint: "  http://host.docker.internal:17902  ",
		Upstream: "  socks5://203.0.113.10:1080  ",
	})
	got := DefaultEgress()
	if got.Endpoint != "http://host.docker.internal:17902" || got.Upstream != "socks5://203.0.113.10:1080" {
		t.Fatalf("unexpected stored default egress: %+v", got)
	}

	SetDefaultEgress(Config{})
	if cleared := DefaultEgress(); cleared.Endpoint != "" || cleared.Upstream != "" {
		t.Fatalf("expected cleared default egress, got %+v", cleared)
	}
}

func TestDefaultEgressSourcesAndFallback(t *testing.T) {
	defaultEgressMu.Lock()
	savedInit := defaultEgressInitialized
	savedEnv := envDefaultEgress
	savedCfg := defaultEgressConfig
	savedSrc := defaultEgressSource
	defaultEgressMu.Unlock()
	t.Cleanup(func() {
		defaultEgressMu.Lock()
		defaultEgressInitialized = savedInit
		envDefaultEgress = savedEnv
		defaultEgressConfig = savedCfg
		defaultEgressSource = savedSrc
		defaultEgressMu.Unlock()
	})

	SetEnvDefaultEgress(Config{})
	SetAdminDefaultEgress(Config{})
	info := DefaultEgressInfo()
	if info.Source != EgressSourceDirect || info.Config.Endpoint != "" || info.EnvConfig.Endpoint != "" {
		t.Fatalf("expected direct state, got %+v", info)
	}

	SetEnvDefaultEgress(Config{Endpoint: "http://env.example.com:8080"})
	info = DefaultEgressInfo()
	if info.Source != EgressSourceEnv || info.Config.Endpoint != "http://env.example.com:8080" || info.EnvConfig.Endpoint != "http://env.example.com:8080" {
		t.Fatalf("expected env state, got %+v", info)
	}

	SetAdminDefaultEgress(Config{Endpoint: "http://admin.example.com:9090", Upstream: "socks5://up.example.com:1080"})
	info = DefaultEgressInfo()
	if info.Source != EgressSourceAdmin || info.Config.Endpoint != "http://admin.example.com:9090" || info.EnvConfig.Endpoint != "http://env.example.com:8080" {
		t.Fatalf("expected admin override preserving env baseline, got %+v", info)
	}

	// Updating env baseline while admin override is active must not clobber admin.
	SetEnvDefaultEgress(Config{Endpoint: "http://env2.example.com:8080"})
	info = DefaultEgressInfo()
	if info.Source != EgressSourceAdmin || info.Config.Endpoint != "http://admin.example.com:9090" || info.EnvConfig.Endpoint != "http://env2.example.com:8080" {
		t.Fatalf("env update must not override active admin source, got %+v", info)
	}

	// Clearing admin override reverts to latest env baseline.
	SetAdminDefaultEgress(Config{})
	info = DefaultEgressInfo()
	if info.Source != EgressSourceEnv || info.Config.Endpoint != "http://env2.example.com:8080" || info.Config.Upstream != "" {
		t.Fatalf("expected revert to env2, got %+v", info)
	}

	// Clearing env baseline reverts to direct.
	SetEnvDefaultEgress(Config{})
	info = DefaultEgressInfo()
	if info.Source != EgressSourceDirect || info.Config.Endpoint != "" {
		t.Fatalf("expected revert to direct, got %+v", info)
	}
}

func TestMaskProxyEndpoint(t *testing.T) {
	t.Parallel()

	if got := MaskProxyEndpoint(""); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := MaskProxyEndpoint("http://host.docker.internal:17902"); got != "http://host.docker.internal:17902" {
		t.Fatalf("unexpected unauthenticated mask: %q", got)
	}
	authURL := MaskProxyEndpoint("http://alice:supersecret@host.docker.internal:17902")
	if authURL != "http://***@host.docker.internal:17902" || strings.Contains(authURL, "alice") || strings.Contains(authURL, "supersecret") {
		t.Fatalf("unexpected authenticated mask: %q", authURL)
	}
	colonForm := MaskProxyEndpoint("proxy.example.com:8080:bob:secretpw")
	if colonForm != "http://***@proxy.example.com:8080" || strings.Contains(colonForm, "bob") || strings.Contains(colonForm, "secretpw") {
		t.Fatalf("unexpected colon-form mask: %q", colonForm)
	}
	if got := MaskProxyEndpoint("ftp://alice:secret@proxy.example.com:21"); got != "(invalid)" {
		t.Fatalf("expected (invalid), got %q", got)
	}
}
