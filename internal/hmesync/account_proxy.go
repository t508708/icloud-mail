package hmesync

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

type accountProxyCipher interface {
	Decrypt(string) (string, error)
}

type accountBoundProxyCipher interface {
	DecryptAccountProxyValue(int64, string, string) (string, error)
}

func cloneAccountProxy(proxy *domain.AccountProxyConfig) *domain.AccountProxyConfig {
	if proxy == nil {
		return nil
	}
	copy := *proxy
	return &copy
}

func sameAccountProxy(left, right *domain.AccountProxyConfig) bool {
	if left == nil {
		left = &domain.AccountProxyConfig{}
	}
	if right == nil {
		right = &domain.AccountProxyConfig{}
	}
	return left.Enabled == right.Enabled && left.Revision == right.Revision &&
		left.EndpointCiphertext == right.EndpointCiphertext &&
		left.UpstreamCiphertext == right.UpstreamCiphertext
}

func (s *Service) requiresDedicatedProxy(ctx context.Context) bool {
	guard := s.antiBan()
	if guard == nil {
		return false
	}
	if provider, ok := guard.(interface {
		AntiBanPolicy(context.Context) domain.AntiBanPolicy
	}); ok {
		return provider.AntiBanPolicy(ctx).RequireDedicatedProxy
	}
	if checker, ok := guard.(interface {
		RequireDedicatedProxy(context.Context) bool
	}); ok {
		return checker.RequireDedicatedProxy(ctx)
	}
	return false
}

func (s *Service) accountProxyForAccount(ctx context.Context, account domain.Account) (context.Context, error) {
	ctx, err := s.accountDevicePersona(ctx, account)
	if err != nil {
		return nil, err
	}
	requireDedicated := s.requiresDedicatedProxy(ctx)
	if account.Proxy == nil || !account.Proxy.Enabled {
		if requireDedicated {
			return nil, wrapError(CodeDedicatedProxyRequired, ErrDedicatedProxyRequired, nil)
		}
		fallback := netproxy.DefaultEgress()
		if strings.TrimSpace(fallback.Endpoint) == "" {
			return ctx, nil
		}
		if err := fallback.Validate(); err != nil {
			return nil, fmt.Errorf("invalid Apple default proxy configuration")
		}
		return apple.WithAccountProxy(ctx, account.ID, fallback), nil
	}
	if requireDedicated && strings.TrimSpace(account.Proxy.EndpointCiphertext) == "" {
		return nil, wrapError(CodeDedicatedProxyRequired, ErrDedicatedProxyRequired, nil)
	}
	ownerID := account.Proxy.AccountID
	if ownerID <= 0 {
		ownerID = account.ID
	}
	boundCipher, hasBound := s.cipher.(accountBoundProxyCipher)
	legacyCipher, hasLegacy := s.cipher.(accountProxyCipher)
	if (!hasBound || ownerID <= 0) && !hasLegacy {
		return nil, errors.New("Apple proxy cipher is unavailable")
	}
	decryptField := func(field, ciphertext string) (string, error) {
		if hasBound && ownerID > 0 {
			return boundCipher.DecryptAccountProxyValue(ownerID, field, ciphertext)
		}
		return legacyCipher.Decrypt(ciphertext)
	}
	endpoint, err := decryptField("endpoint", account.Proxy.EndpointCiphertext)
	if err != nil {
		return nil, fmt.Errorf("decrypt Apple proxy endpoint: %w", err)
	}
	if requireDedicated && strings.TrimSpace(endpoint) == "" {
		return nil, wrapError(CodeDedicatedProxyRequired, ErrDedicatedProxyRequired, nil)
	}
	upstream := ""
	if account.Proxy.UpstreamCiphertext != "" {
		upstream, err = decryptField("upstream", account.Proxy.UpstreamCiphertext)
		if err != nil {
			return nil, fmt.Errorf("decrypt Apple upstream proxy: %w", err)
		}
	}
	config := netproxy.Config{Endpoint: endpoint, Upstream: upstream}
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid Apple proxy configuration")
	}
	return apple.WithAccountProxy(ctx, account.ID, config), nil
}

// EvictAccountTransport closes any cached direct or proxy HTTP transports for
// accountID when its network configuration is updated or the account is removed.
func (s *Service) EvictAccountTransport(accountID int64) {
	if s == nil || accountID < 1 {
		return
	}
	if evictor, ok := s.client.(interface{ EvictAccountTransports(int64) }); ok {
		evictor.EvictAccountTransports(accountID)
	}
}

// EvictAllTransports closes all cached HTTP transports when the process-wide
// fallback proxy changes.
func (s *Service) EvictAllTransports() {
	if s == nil {
		return
	}
	if evictor, ok := s.client.(interface{ EvictAllTransports() }); ok {
		evictor.EvictAllTransports()
	}
}
