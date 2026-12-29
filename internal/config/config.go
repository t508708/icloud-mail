package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

const (
	minPollInterval       = 10 * time.Second
	maxPollInterval       = 24 * time.Hour
	DefaultDBMaxOpenConns = 64
	MinDBMaxOpenConns     = 4
	MaxDBMaxOpenConns     = 256
)

type Config struct {
	Addr              string
	DatabaseURL       string
	WebRoot           string
	MasterKeyFile     string
	MasterKeyRing     string
	MasterKeyRingFile string
	ActiveKeyID       string
	StrictSecretPerms bool
	// EnableV2CryptoWrites permits writing the versioned key envelope and is
	// required before selecting a non-primary active key or rejecting legacy tokens.
	EnableV2CryptoWrites bool
	RejectUnkeyedTokens  bool
	// Emergency query-key compatibility expires 2027-01-05.
	AllowRawAPIKeyInQuery bool
	MetricsBearerToken    string
	// OAuthToken authenticates the legacy external alias-registration API.
	// It is hashed into the HTTP server at startup and never retained in cfg.
	OAuthToken                 string
	AdminPath                  string
	AdminPathFile              string
	MailContentDir             string
	MailContentLimitBytes      int64
	MailContentRetentionDays   int
	PublicIMAPAddr             string
	PublicIMAPServerName       string
	PublicIMAPTLSCertFile      string
	PublicIMAPTLSKeyFile       string
	AdminUsername              string
	AdminPassword              string
	CookieSecure               bool
	SessionTTL                 time.Duration
	PollInterval               time.Duration
	IMAPIdleEnabled            bool
	CNIMAPDirect               bool
	MailOnDemandOnly           bool
	IMAPFallbackInterval       time.Duration
	IMAPTimeout                time.Duration
	SyncTimeout                time.Duration
	ReadHeaderTimeout          time.Duration
	ReadTimeout                time.Duration
	WriteTimeout               time.Duration
	IdleTimeout                time.Duration
	DBSlowQueryMS              int
	DBMaxOpenConns             int
	SyncConcurrency            int
	ShutdownTimeout            time.Duration
	MaxMessageBytes            int64
	MaxBodyBytes               int64
	OTPReturnLatestOnly        bool
	OTPMaxAge                  time.Duration
	AllowWeakRecipientHeaders  bool
	EnableLegacyAdminAPICompat bool
	LegacyAdminAPICompatSet    bool
	PublicRateLimitMode        string
	PublicRateLimitIPPerMin    int
	PublicRateLimitIPBurst     int
	PublicRateLimitKeyPerMin   int
	PublicRateLimitKeyBurst    int
	TrustedProxies             []string
	LogLevel                   string
	GinMode                    string
	Timezone                   *time.Location
	AnisetteServers            []string
	DeviceSidecarURL           string
	DeviceSidecarToken         string
	StoreHTTPTransport         string
	DeviceSidecarNodes         map[string]string
	DeviceSidecarEgressGroups  map[string]string
	NativeBreakerThreshold     int
	NativeBreakerWindow        time.Duration
	DeviceRuntimeMode          string
	DeviceRuntimeURL           string
	DeviceRuntimeAddr          string
	DeviceRuntimeToken         string
	FamilyCacheTTL             time.Duration
	NativeTimeout              time.Duration
	CodeReplayWindow           time.Duration
	LocalCodePollInterval      time.Duration
	CreationMatureSpecRaw      string
	CreationMaturePolicy       *domain.CreationCadencePolicy
	CreationCanarySpecsRaw     string
	CreationCanaryPolicies     map[int64]domain.CreationCadencePolicy
}

// HasBroadPrivateTrustedProxies reports whether trusted-proxy configuration
// delegates a whole private or special-use network instead of a narrow host.
func HasBroadPrivateTrustedProxies(cfg Config) bool {
	for _, raw := range cfg.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if ip := net.ParseIP(raw); ip != nil {
			continue
		}
		_, network, err := net.ParseCIDR(raw)
		if err != nil {
			continue
		}
		ones, bits := network.Mask.Size()
		if ones == 0 || ones == bits {
			continue
		}
		if bits == 32 {
			if (network.Contains(net.ParseIP("10.0.0.1")) && ones <= 8) ||
				(network.Contains(net.ParseIP("172.16.0.1")) && ones <= 12) ||
				(network.Contains(net.ParseIP("192.168.0.1")) && ones <= 16) ||
				(network.Contains(net.ParseIP("127.0.0.1")) && ones <= 8) {
				return true
			}
		} else if bits == 128 && ones <= 7 && network.Contains(net.ParseIP("fc00::1")) {
			return true
		}
	}
	return false
}

func Load() (Config, error) {
	cfg := Config{
		Addr:                  env("ICLOUD_API_ADDR", "127.0.0.1:8080"),
		DatabaseURL:           env("ICLOUD_API_DATABASE_URL", "postgres://icloud_api@/icloud_api?host=/var/run/postgresql&sslmode=disable"),
		WebRoot:               strings.TrimSpace(os.Getenv("ICLOUD_API_WEB_ROOT")),
		OAuthToken:            strings.TrimSpace(os.Getenv("ICLOUD_API_OAUTH_TOKEN")),
		AdminPath:             strings.TrimSpace(os.Getenv("ICLOUD_API_ADMIN_PATH")),
		AdminPathFile:         env("ICLOUD_API_ADMIN_PATH_FILE", "/app/keys/admin-path"),
		MailContentDir:        env("ICLOUD_API_MAIL_CONTENT_DIR", "/app/mail-archive"),
		PublicIMAPAddr:        env("ICLOUD_API_PUBLIC_IMAP_ADDR", "127.0.0.1:1993"),
		PublicIMAPServerName:  env("ICLOUD_API_PUBLIC_IMAP_SERVER_NAME", "localhost"),
		PublicIMAPTLSCertFile: strings.TrimSpace(os.Getenv("ICLOUD_API_PUBLIC_IMAP_TLS_CERT_FILE")),
		PublicIMAPTLSKeyFile:  strings.TrimSpace(os.Getenv("ICLOUD_API_PUBLIC_IMAP_TLS_KEY_FILE")),
		AdminUsername:         env("ICLOUD_API_ADMIN_USER", "admin"),
		AdminPassword:         os.Getenv("ICLOUD_API_ADMIN_PASSWORD"),
		GinMode:               env("GIN_MODE", "release"),
		Timezone:              time.Local,
	}
	if value := strings.TrimSpace(os.Getenv("TZ")); value != "" {
		location, err := time.LoadLocation(value)
		if err != nil {
			return Config{}, fmt.Errorf("TZ 不是有效时区: %w", err)
		}
		cfg.Timezone = location
	}
	cfg.MasterKeyFile = env("ICLOUD_API_MASTER_KEY_FILE", "data/master.key")
	cfg.MasterKeyRing = strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY_RING"))
	cfg.MasterKeyRingFile = strings.TrimSpace(os.Getenv("ICLOUD_API_MASTER_KEY_RING_FILE"))
	cfg.ActiveKeyID = env("ICLOUD_API_ACTIVE_KEY_ID", "primary")
	if len(cfg.MasterKeyRing) > 64<<10 || len(cfg.MasterKeyRingFile) > 64<<10 || !validConfigName(cfg.ActiveKeyID) {
		return Config{}, fmt.Errorf("invalid master key ring configuration")
	}
	if cfg.MasterKeyRing != "" && cfg.MasterKeyRingFile != "" {
		return Config{}, fmt.Errorf("set only one of ICLOUD_API_MASTER_KEY_RING and ICLOUD_API_MASTER_KEY_RING_FILE")
	}
	if value := strings.TrimSpace(os.Getenv("ICLOUD_API_TRUSTED_PROXIES")); value != "" {
		for _, proxy := range strings.Split(value, ",") {
			if proxy = strings.TrimSpace(proxy); proxy != "" {
				cfg.TrustedProxies = append(cfg.TrustedProxies, proxy)
			}
		}
	}

	cfg.LogLevel = strings.ToLower(env("ICLOUD_API_LOG_LEVEL", "info"))
	switch cfg.LogLevel {
	case "debug", "info", "warn", "warning", "error":
	default:
		return Config{}, fmt.Errorf("ICLOUD_API_LOG_LEVEL 必须是 debug、info、warn 或 error")
	}
	// Reject malformed proxy address policy at startup instead of silently
	// falling back to defaults at first dial.
	policy, policyErr := netproxy.PolicyFromEnv()
	if policyErr != nil {
		return Config{}, policyErr
	}
	netproxy.SetDefaultPolicy(policy)
	defaultEgress, egressErr := netproxy.ParseDefaultEgress(
		os.Getenv(netproxy.EnvDefaultProxyURL),
		os.Getenv(netproxy.EnvDefaultUpstreamProxyURL),
		policy,
	)
	if egressErr != nil {
		return Config{}, egressErr
	}
	netproxy.SetEnvDefaultEgress(defaultEgress)

	var err error
	if cfg.CNIMAPDirect, err = envBool(netproxy.EnvCNIMAPDirect, false); err != nil {
		return Config{}, err
	}
	netproxy.SetCNIMAPDirect(cfg.CNIMAPDirect)
	if cfg.StrictSecretPerms, err = envBool("ICLOUD_API_STRICT_SECRET_PERMS", false); err != nil {
		return Config{}, err
	}
	if cfg.CookieSecure, err = envBool("ICLOUD_API_COOKIE_SECURE", false); err != nil {
		return Config{}, err
	}
	otpReturnLatestOnlyName := "ICLOUD_API_OTP_RETURN_LAST_ONLY"
	if strings.TrimSpace(os.Getenv("ICLOUD_API_OTP_RETURN_LATEST_ONLY")) != "" {
		otpReturnLatestOnlyName = "ICLOUD_API_OTP_RETURN_LATEST_ONLY"
	}
	if cfg.OTPReturnLatestOnly, err = envBool(otpReturnLatestOnlyName, false); err != nil {
		return Config{}, err
	}
	if otpMaxAgeSec, envErr := envInt("ICLOUD_API_OTP_MAX_AGE_SECONDS", 1800); envErr != nil {
		return Config{}, envErr
	} else if otpMaxAgeSec < 0 {
		return Config{}, fmt.Errorf("ICLOUD_API_OTP_MAX_AGE_SECONDS must be >= 0")
	} else {
		cfg.OTPMaxAge = time.Duration(otpMaxAgeSec) * time.Second
	}
	if cfg.AllowWeakRecipientHeaders, err = envBool("ICLOUD_API_ALLOW_WEAK_RECIPIENT_HEADERS", false); err != nil {
		return Config{}, err
	}
	if cfg.EnableV2CryptoWrites, err = envBool("ICLOUD_API_ENABLE_V2_CRYPTO_WRITES", false); err != nil {
		return Config{}, err
	}
	if cfg.RejectUnkeyedTokens, err = envBool("ICLOUD_API_REJECT_UNKEYED_TOKENS", false); err != nil {
		return Config{}, err
	}
	if (cfg.ActiveKeyID != "" && cfg.ActiveKeyID != "primary") && !cfg.EnableV2CryptoWrites {
		return Config{}, fmt.Errorf("ICLOUD_API_ENABLE_V2_CRYPTO_WRITES must be true when ICLOUD_API_ACTIVE_KEY_ID is not primary")
	}
	if cfg.RejectUnkeyedTokens && !cfg.EnableV2CryptoWrites {
		return Config{}, fmt.Errorf("ICLOUD_API_ENABLE_V2_CRYPTO_WRITES must be true when ICLOUD_API_REJECT_UNKEYED_TOKENS is enabled")
	}
	// Production Compose defaults to false; emergency compatibility expires 2027-01-05.
	if cfg.EnableLegacyAdminAPICompat, err = envBool("ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT", false); err != nil {
		return Config{}, err
	}
	cfg.LegacyAdminAPICompatSet = true
	if cfg.AllowRawAPIKeyInQuery, err = envBool("ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY", false); err != nil {
		return Config{}, err
	}
	cfg.MetricsBearerToken = strings.TrimSpace(os.Getenv("ICLOUD_API_METRICS_BEARER_TOKEN"))
	if strings.ContainsAny(cfg.MetricsBearerToken, " \t\r\n") {
		return Config{}, fmt.Errorf("ICLOUD_API_METRICS_BEARER_TOKEN must not contain whitespace")
	}
	// Enforce public limits; read-only pickup endpoints fall back to archives.
	cfg.PublicRateLimitMode = env("ICLOUD_API_PUBLIC_RATE_LIMIT_MODE", "enforce")
	for _, item := range []struct {
		name     string
		dst      *int
		fallback int
	}{
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_IP_PER_MIN", &cfg.PublicRateLimitIPPerMin, 600},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_IP_BURST", &cfg.PublicRateLimitIPBurst, 120},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_PER_MIN", &cfg.PublicRateLimitKeyPerMin, 60},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_BURST", &cfg.PublicRateLimitKeyBurst, 20},
	} {
		if *item.dst, err = envInt(item.name, item.fallback); err != nil {
			return Config{}, err
		}
		if *item.dst <= 0 {
			return Config{}, fmt.Errorf("%s must be a positive integer", item.name)
		}
	}
	if err := NormalizePublicRateLimit(&cfg); err != nil {
		return Config{}, err
	}
	if cfg.SessionTTL, err = envDuration("ICLOUD_API_SESSION_TTL", 8*time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.PollInterval, err = envDuration("ICLOUD_API_POLL_INTERVAL", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.IMAPIdleEnabled, err = envBool("ICLOUD_API_IMAP_IDLE_ENABLED", true); err != nil {
		return Config{}, err
	}
	if cfg.MailOnDemandOnly, err = envBool("ICLOUD_API_MAIL_ON_DEMAND_ONLY", true); err != nil {
		return Config{}, err
	}
	if cfg.IMAPFallbackInterval, err = envDuration("ICLOUD_API_IMAP_FALLBACK_INTERVAL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.IMAPFallbackInterval < time.Minute || cfg.IMAPFallbackInterval > 24*time.Hour {
		return Config{}, fmt.Errorf("ICLOUD_API_IMAP_FALLBACK_INTERVAL 应在 1m 到 24h 之间")
	}
	if cfg.IMAPTimeout, err = envDuration("ICLOUD_API_IMAP_TIMEOUT", 8*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.SyncTimeout, err = envDuration("ICLOUD_API_SYNC_TIMEOUT", 70*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ReadHeaderTimeout, err = envDuration("ICLOUD_API_READ_HEADER_TIMEOUT", 5*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ReadTimeout, err = envDuration("ICLOUD_API_READ_TIMEOUT", 20*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.WriteTimeout, err = envDuration("ICLOUD_API_WRITE_TIMEOUT", 2*cfg.SyncTimeout+10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.IdleTimeout, err = envDuration("ICLOUD_API_IDLE_TIMEOUT", 90*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.DBSlowQueryMS, err = envInt("ICLOUD_DB_SLOW_QUERY_MS", 500); err != nil {
		return Config{}, err
	}
	cfg.DBMaxOpenConns = parseDBMaxOpenConns(os.Getenv("ICLOUD_API_DB_MAX_OPEN_CONNS"), slog.Default())
	if cfg.ShutdownTimeout, err = envDuration("ICLOUD_API_SHUTDOWN_TIMEOUT", 10*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.SyncConcurrency, err = envInt("ICLOUD_API_SYNC_CONCURRENCY", 0); err != nil {
		return Config{}, err
	}
	if cfg.MaxMessageBytes, err = envInt64("ICLOUD_API_MAX_MESSAGE_BYTES", 100<<20); err != nil {
		return Config{}, err
	}
	if cfg.MaxBodyBytes, err = envInt64("ICLOUD_API_MAX_BODY_BYTES", 512<<10); err != nil {
		return Config{}, err
	}
	if cfg.MailContentLimitBytes, err = envInt64("ICLOUD_API_MAIL_CONTENT_LIMIT_BYTES", 10<<30); err != nil {
		return Config{}, err
	}
	if cfg.MailContentRetentionDays, err = envInt("ICLOUD_API_MAIL_CONTENT_RETENTION_DAYS", 0); err != nil {
		return Config{}, err
	}
	if cfg.MailContentRetentionDays < 0 || cfg.MailContentRetentionDays > 3650 {
		return Config{}, fmt.Errorf("ICLOUD_API_MAIL_CONTENT_RETENTION_DAYS must be between 0 and 3650")
	}
	// 15m matches compose.yaml, compose.baota.yaml and docs/REFERENCE.md.
	if cfg.FamilyCacheTTL, err = envDuration("ICLOUD_API_FAMILY_CACHE_TTL", 15*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.NativeTimeout, err = envDuration("ICLOUD_API_NATIVE_TIMEOUT", 30*time.Second); err != nil {
		return Config{}, err
	}
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_ANISETTE_SERVERS")); raw != "" {
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			parsed, parseErr := url.Parse(entry)
			if parseErr != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
				(parsed.Path != "" && parsed.Path != "/") || (parsed.Scheme != "https" && parsed.Scheme != "http") ||
				(parsed.Scheme == "http" && !IsPrivateAnisetteHost(entry)) {
				return Config{}, fmt.Errorf("ICLOUD_API_ANISETTE_SERVERS 包含无效服务地址")
			}
			cfg.AnisetteServers = append(cfg.AnisetteServers, strings.TrimRight(entry, "/"))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_SIDECAR_URL")); raw != "" {
		if !privateSidecarURL(raw) {
			return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_URL 不是有效服务地址")
		}
		cfg.DeviceSidecarURL = strings.TrimRight(raw, "/")
	}
	cfg.DeviceSidecarToken = strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_SIDECAR_TOKEN"))
	cfg.StoreHTTPTransport = strings.TrimSpace(os.Getenv("ICLOUD_API_STORE_HTTP_TRANSPORT"))
	switch cfg.StoreHTTPTransport {
	case "", "auto", "go", "sidecar":
	default:
		return Config{}, fmt.Errorf("ICLOUD_API_STORE_HTTP_TRANSPORT must be auto, go, or sidecar")
	}
	if len(cfg.DeviceSidecarToken) > 4096 || strings.ContainsAny(cfg.DeviceSidecarToken, " \t\r\n") {
		return Config{}, fmt.Errorf("invalid ICLOUD_API_DEVICE_SIDECAR_TOKEN")
	}
	cfg.DeviceSidecarNodes = make(map[string]string)
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_SIDECAR_NODES")); raw != "" {
		if len(raw) > 32<<10 {
			return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_NODES is too large")
		}
		for _, entry := range strings.Split(raw, ";") {
			name, address, ok := strings.Cut(strings.TrimSpace(entry), "=")
			name, address = strings.TrimSpace(name), strings.TrimSpace(address)
			if !ok || !validConfigName(name) || !privateSidecarURL(address) {
				return Config{}, fmt.Errorf("invalid ICLOUD_API_DEVICE_SIDECAR_NODES entry")
			}
			if _, exists := cfg.DeviceSidecarNodes[name]; exists {
				return Config{}, fmt.Errorf("duplicate ICLOUD_API_DEVICE_SIDECAR_NODES name")
			}
			cfg.DeviceSidecarNodes[name] = strings.TrimRight(address, "/")
		}
		if len(cfg.DeviceSidecarNodes) > 64 {
			return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_NODES supports at most 64 nodes")
		}
	}
	if _, exists := cfg.DeviceSidecarNodes["default"]; !exists && cfg.DeviceSidecarURL != "" {
		cfg.DeviceSidecarNodes["default"] = cfg.DeviceSidecarURL
	}
	if len(cfg.DeviceSidecarNodes) > 64 {
		return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_NODES supports at most 64 nodes including default")
	}
	cfg.DeviceSidecarEgressGroups = make(map[string]string)
	if raw := strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_SIDECAR_EGRESS_GROUPS")); raw != "" {
		if len(raw) > 64<<10 {
			return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_EGRESS_GROUPS is too large")
		}
		for _, entry := range strings.Split(raw, ";") {
			fingerprint, group, ok := strings.Cut(strings.TrimSpace(entry), "=")
			fingerprint, group = strings.TrimSpace(fingerprint), strings.TrimSpace(group)
			valid := fingerprint == "direct"
			if strings.HasPrefix(fingerprint, "egress:") && len(fingerprint) == 71 {
				valid = true
				for _, c := range fingerprint[7:] {
					if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
						valid = false
					}
				}
			}
			_, nodeExists := cfg.DeviceSidecarNodes[group]
			_, duplicate := cfg.DeviceSidecarEgressGroups[fingerprint]
			if !ok || !valid || !nodeExists || duplicate {
				return Config{}, fmt.Errorf("invalid ICLOUD_API_DEVICE_SIDECAR_EGRESS_GROUPS entry")
			}
			cfg.DeviceSidecarEgressGroups[fingerprint] = group
		}
		if len(cfg.DeviceSidecarEgressGroups) > 256 {
			return Config{}, fmt.Errorf("ICLOUD_API_DEVICE_SIDECAR_EGRESS_GROUPS supports at most 256 routes")
		}
	}
	if cfg.NativeBreakerThreshold, err = envInt("ICLOUD_API_NATIVE_BREAKER_THRESHOLD", 5); err != nil {
		return Config{}, err
	}
	if cfg.NativeBreakerWindow, err = envDuration("ICLOUD_API_NATIVE_BREAKER_WINDOW", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.NativeBreakerThreshold < 1 || cfg.NativeBreakerThreshold > 1000 || cfg.NativeBreakerWindow < time.Second || cfg.NativeBreakerWindow > 24*time.Hour {
		return Config{}, fmt.Errorf("invalid ICLOUD_API_NATIVE_BREAKER_THRESHOLD or ICLOUD_API_NATIVE_BREAKER_WINDOW")
	}
	cfg.DeviceRuntimeMode = env("ICLOUD_API_DEVICE_RUNTIME_MODE", "embedded")
	cfg.DeviceRuntimeAddr = env("ICLOUD_API_DEVICE_RUNTIME_ADDR", "127.0.0.1:8091")
	cfg.DeviceRuntimeURL = strings.TrimRight(strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_RUNTIME_URL")), "/")
	cfg.DeviceRuntimeToken = strings.TrimSpace(os.Getenv("ICLOUD_API_DEVICE_RUNTIME_TOKEN"))
	switch cfg.DeviceRuntimeMode {
	case "embedded":
	case "remote", "worker":
		if len(cfg.DeviceRuntimeToken) < 32 || len(cfg.DeviceRuntimeToken) > 4096 || strings.ContainsAny(cfg.DeviceRuntimeToken, " \t\r\n") {
			return cfg, fmt.Errorf("ICLOUD_API_DEVICE_RUNTIME_TOKEN must contain 32 to 4096 non-whitespace characters")
		}
	default:
		return cfg, fmt.Errorf("ICLOUD_API_DEVICE_RUNTIME_MODE must be embedded, remote, or worker")
	}
	if cfg.DeviceRuntimeMode == "remote" {
		parsed, parseErr := url.Parse(cfg.DeviceRuntimeURL)
		if parseErr != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path != "" ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") || !IsPrivateAnisetteHost(cfg.DeviceRuntimeURL) {
			return cfg, fmt.Errorf("ICLOUD_API_DEVICE_RUNTIME_URL must be a private HTTP(S) service origin")
		}
	}
	if cfg.CodeReplayWindow, err = envDuration("ICLOUD_API_CODE_REPLAY_WINDOW", 90*time.Second); err != nil {
		return cfg, err
	}
	if cfg.LocalCodePollInterval, err = envDuration("ICLOUD_API_LOCAL_CODE_POLL_INTERVAL", 2*time.Second); err != nil {
		return cfg, err
	}
	if cfg.CodeReplayWindow < 30*time.Second || cfg.CodeReplayWindow > 10*time.Minute {
		return cfg, fmt.Errorf("ICLOUD_API_CODE_REPLAY_WINDOW must be between 30s and 10m")
	}
	if cfg.LocalCodePollInterval < time.Second || cfg.LocalCodePollInterval > 30*time.Second {
		return cfg, fmt.Errorf("ICLOUD_API_LOCAL_CODE_POLL_INTERVAL must be between 1s and 30s")
	}
	if cfg.FamilyCacheTTL < time.Minute || cfg.FamilyCacheTTL > 24*time.Hour {
		return Config{}, fmt.Errorf("ICLOUD_API_FAMILY_CACHE_TTL 必须在 1m 到 24h 之间")
	}
	if cfg.NativeTimeout < 5*time.Second || cfg.NativeTimeout > 2*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_NATIVE_TIMEOUT 必须在 5s 到 2m 之间")
	}
	cfg.CreationMatureSpecRaw = strings.TrimSpace(os.Getenv("ICLOUD_API_CREATION_MATURE_SPEC"))
	switch strings.ToLower(cfg.CreationMatureSpecRaw) {
	case "":
		mature := domain.DefaultMatureCreationCadencePolicy()
		cfg.CreationMaturePolicy = &mature
	case "off", "disabled", "none", "conservative", "false":
		cfg.CreationMaturePolicy = nil
	default:
		mature, parseErr := domain.ParseCreationPolicySpec(cfg.CreationMatureSpecRaw, false)
		if parseErr != nil {
			// Fail closed: invalid override falls back to conservative 23/h policy.
			slog.Error("invalid ICLOUD_API_CREATION_MATURE_SPEC; failing closed to conservative 23/h policy", "error", parseErr)
			cfg.CreationMaturePolicy = nil
		} else {
			cfg.CreationMaturePolicy = &mature
		}
	}
	cfg.CreationCanarySpecsRaw = strings.TrimSpace(os.Getenv("ICLOUD_API_CREATION_CANARY_SPECS"))
	if cfg.CreationCanarySpecsRaw != "" {
		policies, parseErr := domain.ParseCreationCanarySpecs(cfg.CreationCanarySpecsRaw)
		if parseErr != nil {
			// Fail closed: malformed or out-of-bounds canary specs also disable
			// default mature acceleration so all accounts stay on conservative 23/h.
			slog.Error("invalid ICLOUD_API_CREATION_CANARY_SPECS; failing closed to conservative 23/h policy", "error", parseErr)
			cfg.CreationMaturePolicy = nil
		} else {
			cfg.CreationCanaryPolicies = policies
		}
	}

	if strings.TrimSpace(cfg.AdminUsername) == "" {
		return Config{}, fmt.Errorf("ICLOUD_API_ADMIN_USER 不能为空")
	}
	if err := store.ValidatePostgresURL(cfg.DatabaseURL); err != nil {
		return Config{}, fmt.Errorf("ICLOUD_API_DATABASE_URL 必须使用合法的 postgres:// 或 postgresql:// URL")
	}
	if cfg.OAuthToken != "" && (len(cfg.OAuthToken) < 32 || len(cfg.OAuthToken) > 4096 || strings.ContainsAny(cfg.OAuthToken, " \t\r\n")) {
		return Config{}, fmt.Errorf("ICLOUD_API_OAUTH_TOKEN 必须为 32 到 4096 个不含空白的字符")
	}
	if cfg.SyncConcurrency < 0 || cfg.SyncConcurrency > 512 {
		return Config{}, fmt.Errorf("ICLOUD_API_SYNC_CONCURRENCY 必须在 0 到 512 之间")
	}
	if cfg.SyncConcurrency == 0 {
		cfg.SyncConcurrency = resolveAdaptiveSyncConcurrency(cfg.DBMaxOpenConns)
	}
	if cfg.PollInterval < minPollInterval || cfg.PollInterval > maxPollInterval {
		return Config{}, fmt.Errorf("ICLOUD_API_POLL_INTERVAL 必须在 10s 到 24h 之间")
	}
	if cfg.SessionTTL < 5*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_SESSION_TTL 不能短于 5m")
	}
	if cfg.IMAPTimeout < time.Second || cfg.IMAPTimeout > 5*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_IMAP_TIMEOUT 必须在 1s 到 5m 之间")
	}
	if cfg.SyncTimeout < 10*time.Second || cfg.SyncTimeout > 30*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_SYNC_TIMEOUT 必须在 10s 到 30m 之间")
	}
	if cfg.SyncTimeout < 2*cfg.IMAPTimeout {
		return Config{}, fmt.Errorf(
			"ICLOUD_API_SYNC_TIMEOUT 必须至少为 ICLOUD_API_IMAP_TIMEOUT 的两倍（当前分别为 %s 和 %s）",
			cfg.SyncTimeout,
			cfg.IMAPTimeout,
		)
	}
	if cfg.ReadHeaderTimeout < time.Second || cfg.ReadHeaderTimeout > time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_READ_HEADER_TIMEOUT must be between 1s and 1m")
	}
	if cfg.ReadTimeout < time.Second || cfg.ReadTimeout > 30*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_READ_TIMEOUT must be between 1s and 30m")
	}
	if cfg.WriteTimeout < time.Second || cfg.WriteTimeout > 2*time.Hour {
		return Config{}, fmt.Errorf("ICLOUD_API_WRITE_TIMEOUT must be between 1s and 2h")
	}
	if cfg.IdleTimeout < time.Second || cfg.IdleTimeout > 10*time.Minute {
		return Config{}, fmt.Errorf("ICLOUD_API_IDLE_TIMEOUT must be between 1s and 10m")
	}
	if cfg.DBSlowQueryMS < 0 || cfg.DBSlowQueryMS > 3600000 {
		return Config{}, fmt.Errorf("ICLOUD_DB_SLOW_QUERY_MS must be between 0 and 3600000")
	}
	if cfg.ShutdownTimeout < time.Second {
		return Config{}, fmt.Errorf("ICLOUD_API_SHUTDOWN_TIMEOUT 不能短于 1s")
	}
	if cfg.MaxMessageBytes < 64<<10 || cfg.MaxMessageBytes > 100<<20 {
		return Config{}, fmt.Errorf("ICLOUD_API_MAX_MESSAGE_BYTES 必须在 64 KiB 到 100 MiB 之间")
	}
	if cfg.MaxBodyBytes < 1<<10 || cfg.MaxBodyBytes > cfg.MaxMessageBytes {
		return Config{}, fmt.Errorf("ICLOUD_API_MAX_BODY_BYTES 必须在 1 KiB 到邮件上限之间")
	}
	if cfg.MailContentLimitBytes < 1<<20 || cfg.MailContentLimitBytes > 1<<50 {
		return Config{}, fmt.Errorf("ICLOUD_API_MAIL_CONTENT_LIMIT_BYTES 必须在 1 MiB 到 1 PiB 之间")
	}
	if strings.TrimSpace(cfg.MailContentDir) == "" {
		return Config{}, fmt.Errorf("ICLOUD_API_MAIL_CONTENT_DIR 不能为空")
	}
	if strings.TrimSpace(cfg.AdminPathFile) == "" {
		return Config{}, fmt.Errorf("ICLOUD_API_ADMIN_PATH_FILE 不能为空")
	}
	if _, _, err := net.SplitHostPort(cfg.PublicIMAPAddr); err != nil {
		return Config{}, fmt.Errorf("ICLOUD_API_PUBLIC_IMAP_ADDR 必须是 host:port")
	}
	if cfg.PublicIMAPServerName == "" || strings.ContainsAny(cfg.PublicIMAPServerName, " \t\r\n") {
		return Config{}, fmt.Errorf("ICLOUD_API_PUBLIC_IMAP_SERVER_NAME 必须是非空且不含空白的名称")
	}
	if (cfg.PublicIMAPTLSCertFile == "") != (cfg.PublicIMAPTLSKeyFile == "") {
		return Config{}, fmt.Errorf("公开 IMAPS 证书与私钥必须同时配置")
	}
	return cfg, nil
}

func CheckSecretFilePermissions(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("secret file %s has mode %04o; regular file with chmod 600 recommended", path, info.Mode().Perm())
	}
	return nil
}

func resolveAdaptiveSyncConcurrency(dbMaxOpenConns int) int {
	target := min(runtime.GOMAXPROCS(0)*4, dbMaxOpenConns/2)
	return min(max(target, 8), 64)
}

func parseDBMaxOpenConns(raw string, logger *slog.Logger) int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultDBMaxOpenConns
	}
	parsed, err := strconv.Atoi(trimmed)
	if err != nil || parsed < MinDBMaxOpenConns || parsed > MaxDBMaxOpenConns {
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn(
			"ICLOUD_API_DB_MAX_OPEN_CONNS 非法或超出区间，已回退默认值",
			"env", "ICLOUD_API_DB_MAX_OPEN_CONNS",
			"value", trimmed,
			"min", MinDBMaxOpenConns,
			"max", MaxDBMaxOpenConns,
			"default", DefaultDBMaxOpenConns,
		)
		return DefaultDBMaxOpenConns
	}
	return parsed
}

func privateSidecarURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(raw, "#") &&
		(u.Path == "" || u.Path == "/") && u.RawPath == "" && IsPrivateAnisetteHost(raw)
}

func validConfigName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func IsPrivateAnisetteHost(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") || !strings.Contains(host, ".") && !strings.Contains(host, ":") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	return false
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func envBool(name string, fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s 不是有效布尔值: %w", name, err)
	}
	return parsed, nil
}

func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s 不是有效时长: %w", name, err)
	}
	return parsed, nil
}

// NormalizePublicRateLimit fills omitted values for embedders that bypass Load.
func NormalizePublicRateLimit(cfg *Config) error {
	if cfg == nil {
		return fmt.Errorf("public rate limit configuration is nil")
	}
	cfg.PublicRateLimitMode = strings.TrimSpace(cfg.PublicRateLimitMode)
	if cfg.PublicRateLimitMode == "" {
		cfg.PublicRateLimitMode = "enforce"
	}
	switch cfg.PublicRateLimitMode {
	case "observe", "enforce", "off":
	default:
		return fmt.Errorf("ICLOUD_API_PUBLIC_RATE_LIMIT_MODE must be observe, enforce or off")
	}
	for _, item := range []struct {
		name     string
		dst      *int
		fallback int
	}{
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_IP_PER_MIN", &cfg.PublicRateLimitIPPerMin, 600},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_IP_BURST", &cfg.PublicRateLimitIPBurst, 120},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_PER_MIN", &cfg.PublicRateLimitKeyPerMin, 60},
		{"ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_BURST", &cfg.PublicRateLimitKeyBurst, 20},
	} {
		if *item.dst < 0 {
			return fmt.Errorf("%s must be a positive integer", item.name)
		}
		if *item.dst == 0 {
			*item.dst = item.fallback
		}
	}
	return nil
}

func envInt(name string, fallback int) (int, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s 不是有效整数: %w", name, err)
	}
	return parsed, nil
}

func envInt64(name string, fallback int64) (int64, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s 不是有效整数: %w", name, err)
	}
	return parsed, nil
}
