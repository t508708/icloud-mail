package netproxy

import (
	"fmt"
	"os"
	"strings"
	"sync"
)

const (
	// EnvDefaultProxyURL configures an optional process-wide fallback proxy for
	// Apple outbound requests whenever an account does not define its own
	// dedicated proxy. Per-account proxies always take precedence.
	EnvDefaultProxyURL = "ICLOUD_API_DEFAULT_PROXY_URL"
	// EnvDefaultUpstreamProxyURL configures an optional upstream proxy chained
	// in front of EnvDefaultProxyURL.
	EnvDefaultUpstreamProxyURL = "ICLOUD_API_DEFAULT_UPSTREAM_PROXY_URL"

	// EgressSourceDirect reports that no process-wide fallback proxy is active.
	EgressSourceDirect = "direct"
	// EgressSourceEnv reports that the fallback proxy comes from environment variables.
	EgressSourceEnv = "env"
	// EgressSourceAdmin reports that an admin-configured override is active.
	EgressSourceAdmin = "admin"
)

// DefaultEgressState captures the active process-wide fallback proxy, its
// origin, and the environment baseline it falls back to when cleared.
type DefaultEgressState struct {
	Config    Config
	Source    string
	EnvConfig Config
}

// ParseDefaultEgress validates the textual form of the fallback proxy
// environment variables against policy. Errors never include raw proxy URLs or
// credentials.
func ParseDefaultEgress(rawEndpoint, rawUpstream string, policy Policy) (Config, error) {
	endpoint := strings.TrimSpace(rawEndpoint)
	upstream := strings.TrimSpace(rawUpstream)
	if endpoint == "" {
		if upstream != "" {
			return Config{}, fmt.Errorf("%s 需要先配置 %s", EnvDefaultUpstreamProxyURL, EnvDefaultProxyURL)
		}
		return Config{}, nil
	}
	parsedEndpoint, err := Parse(endpoint)
	if err != nil {
		return Config{}, fmt.Errorf("%s 格式无效", EnvDefaultProxyURL)
	}
	if err := policy.CheckEndpoint(endpoint); err != nil {
		return Config{}, fmt.Errorf("%s 被代理网络策略拒绝", EnvDefaultProxyURL)
	}
	if upstream != "" {
		if _, err := Parse(upstream); err != nil {
			return Config{}, fmt.Errorf("%s 格式无效", EnvDefaultUpstreamProxyURL)
		}
		if err := policy.CheckEndpoint(upstream); err != nil {
			return Config{}, fmt.Errorf("%s 被代理网络策略拒绝", EnvDefaultUpstreamProxyURL)
		}
	}
	// Validate through Config.Validate as well so hop checks match runtime dialing.
	candidate := Config{Endpoint: endpoint, Upstream: upstream, Policy: &policy}
	if err := candidate.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s 配置无效", EnvDefaultProxyURL)
	}
	_ = parsedEndpoint
	return Config{Endpoint: endpoint, Upstream: upstream}, nil
}

// DefaultEgressFromEnv reads and validates the process-wide fallback proxy
// from the environment using the current proxy network policy.
func DefaultEgressFromEnv() (Config, error) {
	policy, err := PolicyFromEnv()
	if err != nil {
		return Config{}, err
	}
	return ParseDefaultEgress(os.Getenv(EnvDefaultProxyURL), os.Getenv(EnvDefaultUpstreamProxyURL), policy)
}

var (
	defaultEgressMu          sync.RWMutex
	defaultEgressInitialized bool
	envDefaultEgress         Config
	defaultEgressConfig      Config
	defaultEgressSource      = EgressSourceDirect
)

func trimEgressConfig(cfg Config) Config {
	return Config{
		Endpoint: strings.TrimSpace(cfg.Endpoint),
		Upstream: strings.TrimSpace(cfg.Upstream),
	}
}

func sourceForConfig(cfg Config) string {
	if cfg.Endpoint != "" {
		return EgressSourceEnv
	}
	return EgressSourceDirect
}

func ensureDefaultEgressLocked() {
	if defaultEgressInitialized {
		return
	}
	cfg, err := DefaultEgressFromEnv()
	if err != nil {
		cfg = Config{}
	}
	envDefaultEgress = trimEgressConfig(cfg)
	defaultEgressConfig = envDefaultEgress
	defaultEgressSource = sourceForConfig(envDefaultEgress)
	defaultEgressInitialized = true
}

// DefaultEgress returns the process-wide fallback proxy for accounts without a
// dedicated per-account proxy. When unconfigured, it returns an empty Config.
func DefaultEgress() Config {
	return DefaultEgressInfo().Config
}

// EnvDefaultEgress returns the environment-configured fallback proxy baseline.
func EnvDefaultEgress() Config {
	return DefaultEgressInfo().EnvConfig
}

// DefaultEgressInfo returns the active fallback proxy, its effective source
// (direct, env, or admin), and the environment baseline.
func DefaultEgressInfo() DefaultEgressState {
	defaultEgressMu.RLock()
	if defaultEgressInitialized {
		state := DefaultEgressState{
			Config:    defaultEgressConfig,
			Source:    defaultEgressSource,
			EnvConfig: envDefaultEgress,
		}
		defaultEgressMu.RUnlock()
		return state
	}
	defaultEgressMu.RUnlock()

	defaultEgressMu.Lock()
	defer defaultEgressMu.Unlock()
	ensureDefaultEgressLocked()
	return DefaultEgressState{
		Config:    defaultEgressConfig,
		Source:    defaultEgressSource,
		EnvConfig: envDefaultEgress,
	}
}

// SetEnvDefaultEgress records the environment baseline. If no admin override
// is active, the effective fallback proxy is updated to match the baseline.
func SetEnvDefaultEgress(cfg Config) {
	copied := trimEgressConfig(cfg)
	defaultEgressMu.Lock()
	defer defaultEgressMu.Unlock()
	defaultEgressInitialized = true
	envDefaultEgress = copied
	if defaultEgressSource != EgressSourceAdmin {
		defaultEgressConfig = copied
		defaultEgressSource = sourceForConfig(copied)
	}
}

// SetAdminDefaultEgress applies or clears the admin-managed fallback proxy
// override. Passing an empty Endpoint clears the override and falls back to the
// environment baseline (or direct when unset).
func SetAdminDefaultEgress(cfg Config) {
	copied := trimEgressConfig(cfg)
	defaultEgressMu.Lock()
	defer defaultEgressMu.Unlock()
	ensureDefaultEgressLocked()
	if copied.Endpoint != "" {
		defaultEgressConfig = copied
		defaultEgressSource = EgressSourceAdmin
		return
	}
	defaultEgressConfig = envDefaultEgress
	defaultEgressSource = sourceForConfig(envDefaultEgress)
}

// SetDefaultEgress replaces the active process-wide fallback proxy. Intended
// for startup configuration wiring and tests.
func SetDefaultEgress(cfg Config) {
	copied := trimEgressConfig(cfg)
	defaultEgressMu.Lock()
	defer defaultEgressMu.Unlock()
	defaultEgressInitialized = true
	defaultEgressConfig = copied
	defaultEgressSource = sourceForConfig(copied)
}

// MaskProxyEndpoint returns a credential-free display form of raw, keeping a
// generic auth marker ("***@") when credentials are present.
func MaskProxyEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	ep, err := Parse(trimmed)
	if err != nil {
		return "(invalid)"
	}
	if ep.username != "" || ep.password != "" {
		return ep.scheme + "://***@" + ep.address
	}
	return ep.String()
}

// DefaultEgressSummary returns a credential-free description of cfg suitable
// for startup diagnostics (for example "http://host.docker.internal:17902").
func DefaultEgressSummary(cfg Config) string {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return ""
	}
	ep, err := Parse(endpoint)
	if err != nil {
		return "(invalid)"
	}
	upstream := strings.TrimSpace(cfg.Upstream)
	if upstream == "" {
		return ep.String()
	}
	up, err := Parse(upstream)
	if err != nil {
		return ep.String()
	}
	return up.String() + " -> " + ep.String()
}
