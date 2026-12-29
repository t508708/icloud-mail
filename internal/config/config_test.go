package config

import (
	"runtime"
	"testing"
	"time"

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

func TestSyncConcurrencyConfig(t *testing.T) {
	setMinimal := func(t *testing.T) {
		t.Helper()
		t.Setenv("ICLOUD_API_DATABASE_URL", "postgres://user:pass@127.0.0.1:5432/icloud_api?sslmode=disable")
		t.Setenv("ICLOUD_API_MASTER_KEY_FILE", t.TempDir()+"/master.key")
		t.Setenv("ICLOUD_API_ADMIN_PATH_FILE", t.TempDir()+"/admin.path")
		t.Setenv("ICLOUD_API_MAIL_CONTENT_DIR", t.TempDir()+"/mail")
	}

	t.Run("default_adaptive", func(t *testing.T) {
		setMinimal(t)
		t.Setenv("ICLOUD_API_SYNC_CONCURRENCY", "")
		t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "64")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		want := min(max(min(runtime.GOMAXPROCS(0)*4, 32), 8), 64)
		if cfg.SyncConcurrency != want {
			t.Fatalf("SyncConcurrency = %d, want %d", cfg.SyncConcurrency, want)
		}
		if cfg.IdleTimeout != 90*time.Second {
			t.Fatalf("IdleTimeout = %v, want 90s", cfg.IdleTimeout)
		}
	})

	t.Run("explicit_zero_adaptive", func(t *testing.T) {
		setMinimal(t)
		t.Setenv("ICLOUD_API_SYNC_CONCURRENCY", "0")
		t.Setenv("ICLOUD_API_DB_MAX_OPEN_CONNS", "16")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.SyncConcurrency != 8 {
			t.Fatalf("SyncConcurrency = %d, want 8 (clamped floor)", cfg.SyncConcurrency)
		}
	})

	t.Run("explicit_positive_and_upper_bound", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want int
		}{
			{"3", 3},
			{"64", 64},
			{"512", 512},
		} {
			setMinimal(t)
			t.Setenv("ICLOUD_API_SYNC_CONCURRENCY", tc.raw)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%s) unexpected error: %v", tc.raw, err)
			}
			if cfg.SyncConcurrency != tc.want {
				t.Fatalf("SyncConcurrency(%s) = %d, want %d", tc.raw, cfg.SyncConcurrency, tc.want)
			}
		}
	})

	t.Run("out_of_range_rejected", func(t *testing.T) {
		for _, raw := range []string{"-1", "513"} {
			setMinimal(t)
			t.Setenv("ICLOUD_API_SYNC_CONCURRENCY", raw)
			if _, err := Load(); err == nil {
				t.Fatalf("expected ICLOUD_API_SYNC_CONCURRENCY=%s to fail Load()", raw)
			}
		}
	})
}

func TestCreationMatureSpecConfig(t *testing.T) {
	setMinimal := func(t *testing.T) {
		t.Helper()
		t.Setenv("ICLOUD_API_ADMIN_USER", "admin")
		t.Setenv("ICLOUD_API_ADMIN_PASSWORD", "test-password-123456")
		t.Setenv("ICLOUD_API_DATABASE_URL", "postgres://user:pass@127.0.0.1:5432/icloud_mail?sslmode=disable")
		t.Setenv("ICLOUD_API_MASTER_KEY", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	}

	t.Run("default_enables_mature_optimal_26_plus_4_at_90s", func(t *testing.T) {
		setMinimal(t)
		t.Setenv("ICLOUD_API_CREATION_MATURE_SPEC", "")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.CreationMaturePolicy == nil {
			t.Fatal("expected CreationMaturePolicy to default to mature optimal policy")
		}
		p := *cfg.CreationMaturePolicy
		if p.AccountHourly != 26 || p.WebHourly != 4 || p.HourlyLimit() != 30 || p.EffectiveDailyLimit() != 720 || p.ProfileName() != "mature_optimal" {
			t.Fatalf("unexpected default mature policy: %+v", p)
		}
	})

	t.Run("explicit_off_disables_mature_boost", func(t *testing.T) {
		for _, offVal := range []string{"off", "OFF", "disabled", "conservative", "false", "none"} {
			setMinimal(t)
			t.Setenv("ICLOUD_API_CREATION_MATURE_SPEC", offVal)
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load(%q) unexpected error: %v", offVal, err)
			}
			if cfg.CreationMaturePolicy != nil {
				t.Fatalf("Load(%q) CreationMaturePolicy = %+v, want nil", offVal, *cfg.CreationMaturePolicy)
			}
		}
	})

	t.Run("custom_valid_and_invalid_fail_closed", func(t *testing.T) {
		setMinimal(t)
		t.Setenv("ICLOUD_API_CREATION_MATURE_SPEC", "24+4@95s")
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load(custom) unexpected error: %v", err)
		}
		if cfg.CreationMaturePolicy == nil || cfg.CreationMaturePolicy.HourlyLimit() != 28 || cfg.CreationMaturePolicy.EffectiveDailyLimit() != 672 {
			t.Fatalf("unexpected custom mature policy: %+v", cfg.CreationMaturePolicy)
		}

		setMinimal(t)
		t.Setenv("ICLOUD_API_CREATION_MATURE_SPEC", "28+4@90s") // exceeds hard account cap 27
		cfg, err = Load()
		if err != nil {
			t.Fatalf("Load(invalid) should fail closed without blocking startup, got: %v", err)
		}
		if cfg.CreationMaturePolicy != nil {
			t.Fatalf("expected invalid mature spec to fail closed to nil, got %+v", *cfg.CreationMaturePolicy)
		}
	})

	t.Run("invalid_canary_spec_also_fails_closed_mature_policy", func(t *testing.T) {
		setMinimal(t)
		t.Setenv("ICLOUD_API_CREATION_MATURE_SPEC", "")
		t.Setenv("ICLOUD_API_CREATION_CANARY_SPECS", "81:24+6@90s") // exceeds hard web cap 5
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load(invalid canary) should fail closed without blocking startup, got: %v", err)
		}
		if len(cfg.CreationCanaryPolicies) != 0 {
			t.Fatalf("expected nil/empty canary policies on parse failure, got %+v", cfg.CreationCanaryPolicies)
		}
		if cfg.CreationMaturePolicy != nil {
			t.Fatalf("expected invalid canary specs to also clear CreationMaturePolicy (fail closed to 23/h), got %+v", *cfg.CreationMaturePolicy)
		}
	})
}
