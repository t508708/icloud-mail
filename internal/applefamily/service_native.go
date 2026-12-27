package applefamily

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
)

type egressRiskGuardKey struct{}

type egressRiskGuard struct {
	inGuardEgress bool
	recorded      *atomic.Bool
}

func egressRiskGuardFromContext(ctx context.Context) (*egressRiskGuard, bool) {
	if ctx == nil {
		return nil, false
	}
	guard, ok := ctx.Value(egressRiskGuardKey{}).(*egressRiskGuard)
	return guard, ok && guard != nil && guard.inGuardEgress
}

// checkAccountEgressAvailable performs a side-effect-free read-only preflight
// check against the egress breaker before expensive local preparation starts.
func (s *Service) checkAccountEgressAvailable(ctx context.Context, accountID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if netproxy.ManualEgress(ctx) {
		return nil
	}
	if s == nil || s.breaker == nil || s.repo == nil || accountID <= 0 {
		return nil
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return ErrAccountUnavailable
	}
	identity, err := s.egressIdentityForAccount(account)
	if err != nil {
		return err
	}
	identity.AccountID = account.ID
	if openErr := s.breaker.OpenError(identity); openErr != nil {
		return openErr
	}
	return nil
}

// guardAccountEgress is intended for entry points that have not loaded an account.
// Call finish for every granted permit, passing the actual upstream error.
func (s *Service) guardAccountEgress(ctx context.Context, accountID int64) (context.Context, func(error), error) {
	return s.guardAccountEgressWithMode(ctx, accountID, true)
}

// guardAccountReadOnlyEgress applies read-only anti-ban/egress guards for entry
// points that have not loaded an account.
func (s *Service) guardAccountReadOnlyEgress(ctx context.Context, accountID int64) (context.Context, func(error), error) {
	return s.guardAccountEgressWithMode(ctx, accountID, false)
}

func (s *Service) guardAccountEgressWithMode(ctx context.Context, accountID int64, writeOp bool) (context.Context, func(error), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	account, err := s.repo.GetAccount(ctx, accountID)
	if err != nil {
		return ctx, nil, err
	}
	if writeOp {
		return s.guardEgress(ctx, account)
	}
	return s.guardReadOnlyEgress(ctx, account)
}

// guardEgress uses the same account revision as the caller's transport.
func (s *Service) guardEgress(ctx context.Context, account domain.Account) (context.Context, func(error), error) {
	return s.guardEgressWithMode(ctx, account, true)
}

// guardReadOnlyEgress applies egress breaker, panic-stop, and risk-freeze guards
// for pure read-only queries without enforcing write-only proxy/geo restrictions.
func (s *Service) guardReadOnlyEgress(ctx context.Context, account domain.Account) (context.Context, func(error), error) {
	return s.guardEgressWithMode(ctx, account, false)
}

func (s *Service) guardEgressWithMode(ctx context.Context, account domain.Account, writeOp bool) (context.Context, func(error), error) {
	if err := ctx.Err(); err != nil {
		return ctx, nil, err
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return ctx, nil, ErrAccountUnavailable
	}
	if err := s.CheckAntiBanGuard(ctx, account, writeOp); err != nil {
		return ctx, nil, err
	}
	region, _ := ctx.Value(nativeRegionContextKey{}).(string)
	guard := &egressRiskGuard{inGuardEgress: true, recorded: &atomic.Bool{}}
	guardedCtx := context.WithValue(ctx, egressRiskGuardKey{}, guard)
	if s.breaker == nil {
		return guardedCtx, func(err error) {
			if err != nil && guardedCtx.Err() == nil && guard.recorded.CompareAndSwap(false, true) {
				s.recordAccountRiskState(guardedCtx, account, region, err, false)
			}
		}, nil
	}
	identity, err := s.egressIdentityForAccount(account)
	if err != nil {
		return ctx, nil, err
	}
	identity.AccountID = account.ID
	permit, err := s.breaker.begin(identity, netproxy.ManualEgress(ctx))
	if err != nil {
		return ctx, nil, err
	}
	return guardedCtx, func(err error) {
		if err != nil && guardedCtx.Err() != nil {
			err = guardedCtx.Err()
		}
		observation, hasObservation := guardedCtx.Value(egressObservationKey{}).(*egressObservation)
		if hasObservation && observation != nil {
			observation.mu.Lock()
			obsErr := observation.err
			observation.mu.Unlock()
			if obsErr != nil && !isExplicitAuthOrSessionError(err) {
				if errors.Is(err, applenative.ErrUpstreamService) ||
					errors.Is(err, applenative.ErrStoreRejected) ||
					errors.Is(err, applenative.ErrPurchaseUnconfirmed) {
					err = obsErr
				}
			}
		}
		if err != nil && !errors.Is(err, apple.ErrRateLimited) && !errors.Is(err, applenative.ErrRateLimited) {
			var upstreamErr *apple.Error
			isRateStatus := errors.As(err, &upstreamErr) && upstreamErr != nil && (upstreamErr.StatusCode == 429 || upstreamErr.StatusCode == 423)
			var ne net.Error
			if !isRateStatus && errors.As(err, &ne) && ne.Timeout() {
				if guardedCtx.Value(storeAutoContextKey{}) != nil ||
					(identity.Fingerprint() == "direct" && observation != nil && observation.isWroteOK()) {
					err = context.DeadlineExceeded
				}
			}
		}
		s.breaker.ObserveWithAccount(permit, account.ID, err)
		if err != nil && guard.recorded.CompareAndSwap(false, true) {
			s.recordAccountRiskState(guardedCtx, account, region, err, false)
		}
	}, nil
}

// egressIdentityForAccount is shared by admission, runtime grouping and sidecars.
func (s *Service) egressIdentityForAccount(account domain.Account) (EgressIdentity, error) {
	config, err := s.accountProxy(account)
	if err != nil {
		return EgressIdentity{}, err
	}
	return accountEgressIdentity(config)
}

type egressObservationKey struct{}
type egressObservation struct {
	mu      sync.Mutex
	err     error
	wroteOK bool
}

func withEgressObservation(ctx context.Context) context.Context {
	observation := &egressObservation{}
	ctx = context.WithValue(ctx, egressObservationKey{}, observation)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectDone:      func(_, _ string, err error) { observation.record(err) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) { observation.record(err) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				observation.markWroteOK()
			}
			observation.record(info.Err)
		},
	})
}

func (o *egressObservation) markWroteOK() {
	o.mu.Lock()
	o.wroteOK = true
	o.mu.Unlock()
}

func (o *egressObservation) isWroteOK() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.wroteOK
}

func (o *egressObservation) record(err error) {
	if egressErrorCategory(err) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err == nil {
		o.err = err
	}
}

type pooledRoundTripper struct {
	transport *http.Transport
}

func (p pooledRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return p.transport.RoundTrip(req)
}

func (p pooledRoundTripper) CloseIdleConnections() {
	// No-op: idle connection lifecycle is managed by Service's LRU pool.
}

func unwrapPooledTransport(rt http.RoundTripper) (pooledRoundTripper, bool) {
	for rt != nil {
		if p, ok := rt.(pooledRoundTripper); ok {
			return p, true
		}
		wrapper, ok := rt.(applenative.TransportWrapper)
		if !ok {
			return pooledRoundTripper{}, false
		}
		rt = wrapper.UnwrapTransport()
	}
	return pooledRoundTripper{}, false
}

type egressObservedTransport struct {
	base      http.RoundTripper
	pooled    bool
	http1Only bool
	http1Pool func() http.RoundTripper
}

func (t egressObservedTransport) UnwrapTransport() http.RoundTripper { return t.base }

func (t egressObservedTransport) WithBaseTransport(base http.RoundTripper) http.RoundTripper {
	return egressObservedTransport{base: base, pooled: false, http1Only: t.http1Only}
}

func (t egressObservedTransport) IsPooled() bool { return t.pooled }

func (t egressObservedTransport) IsHTTP1Only() bool { return t.http1Only }

func (t egressObservedTransport) NewHTTP1Transport() http.RoundTripper {
	if t.http1Only {
		return t
	}
	if t.http1Pool != nil {
		return t.http1Pool()
	}
	return nil
}

type readCloserWrapper struct {
	io.Reader
	io.Closer
}

func isExplicitAuthOrSessionError(err error) bool {
	if err == nil {
		return false
	}
	for _, sentinel := range []error{
		applenative.ErrNativeSessionExpired,
		applenative.ErrStoreExpired,
		applenative.ErrInvalidCredentials,
		applenative.ErrVerificationCode,
		applenative.ErrStoreTwoFactor,
		apple.ErrInvalidSession,
		apple.ErrAuthentication,
		apple.ErrHMEAuthentication,
		apple.ErrTwoFactorCode,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

// classifyHTTPTransportRisk only emits Category 3 errors when an HTTP 403/421
// carries explicit risk/lock/restriction signals in its response body. Routine
// 421 and non-risk 403 responses pass through so upper layers can renew sessions.
func classifyHTTPTransportRisk(resp *http.Response) error {
	if resp == nil || (resp.StatusCode != http.StatusForbidden && resp.StatusCode != 421) {
		return nil
	}
	if resp.Body == nil || strings.TrimSpace(resp.Header.Get("Content-Encoding")) != "" {
		return nil
	}
	peek, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body = readCloserWrapper{
		Reader: io.MultiReader(bytes.NewReader(peek), resp.Body),
		Closer: resp.Body,
	}
	if err != nil || len(peek) == 0 {
		return nil
	}
	lower := strings.ToLower(string(peek))
	matchCode := func(codes ...string) string {
		for _, code := range codes {
			if strings.Contains(lower, code) {
				return code
			}
		}
		return ""
	}
	switch {
	case strings.Contains(lower, "-20209"),
		strings.Contains(lower, "-20210"),
		strings.Contains(lower, "-20755"),
		strings.Contains(lower, "apple_account_locked"),
		strings.Contains(lower, "account is locked"),
		strings.Contains(lower, "account locked"),
		strings.Contains(lower, "account has been disabled"),
		strings.Contains(lower, "account disabled"):
		return &applenative.GSAAuthError{Stage: "http_transport", HTTPStatus: resp.StatusCode, AppleErrorCode: matchCode("-20209", "-20210", "-20755"), Summary: "account_locked", Err: applenative.ErrAccountLocked}
	case strings.Contains(lower, "-20283"),
		strings.Contains(lower, "sign_in_restricted"),
		strings.Contains(lower, "signin_restricted"),
		strings.Contains(lower, "sign-in restricted"):
		return &applenative.GSAAuthError{Stage: "http_transport", HTTPStatus: resp.StatusCode, AppleErrorCode: matchCode("-20283"), Summary: "signin_restricted", Err: applenative.ErrSignInRestricted}
	case strings.Contains(lower, "-22421"),
		strings.Contains(lower, "-22410"),
		strings.Contains(lower, "apple_risk_blocked"),
		strings.Contains(lower, "risk_blocked"),
		strings.Contains(lower, "cannot complete action at this time"),
		strings.Contains(lower, "security reasons"):
		return &applenative.GSAAuthError{Stage: "http_transport", HTTPStatus: resp.StatusCode, AppleErrorCode: matchCode("-22421", "-22410"), Summary: "risk_blocked", Err: applenative.ErrRiskBlocked}
	default:
		return nil
	}
}

// Native clients sometimes replace transport errors with ErrUpstreamService.
// Keep the typed cause in request context without logging or changing errors.
func (t egressObservedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(req)
	if observation, ok := req.Context().Value(egressObservationKey{}).(*egressObservation); ok {
		cause := err
		if err == nil && response != nil {
			switch response.StatusCode {
			case 423, 429:
				cause = &apple.Error{Kind: apple.ErrRateLimited, StatusCode: response.StatusCode}
			case http.StatusForbidden, 421:
				cause = classifyHTTPTransportRisk(response)
			}
		}
		observation.record(cause)
	}
	return response, err
}

func (t egressObservedTransport) CloseIdleConnections() {
	if t.pooled {
		return
	}
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

func (t egressObservedTransport) NewSingleUseTransport() http.RoundTripper {
	return observeEgressTransport(t.base, true)
}

// NewIsolatedHTTP1Transport returns a fresh, non-pooled HTTP/1.1 RoundTripper
// that preserves proxy routing, Safari uTLS, and egress observation while
// isolating Store sessions from the shared account transport pool.
func (t egressObservedTransport) NewIsolatedHTTP1Transport() http.RoundTripper {
	if t.base == nil {
		return nil
	}
	if iso, ok := t.base.(interface{ NewIsolatedHTTP1Transport() http.RoundTripper }); ok {
		if fresh := iso.NewIsolatedHTTP1Transport(); fresh != nil {
			return egressObservedTransport{base: fresh, pooled: false, http1Only: true}
		}
	}
	if h1, ok := t.base.(interface{ NewHTTP1Transport() http.RoundTripper }); ok {
		if fresh := h1.NewHTTP1Transport(); fresh != nil {
			return egressObservedTransport{base: fresh, pooled: false, http1Only: true}
		}
	}
	if p, ok := unwrapPooledTransport(t.base); ok && p.transport != nil {
		isolated := applenative.NewStoreHTTPTransport(p.transport)
		var rt http.RoundTripper = isolated
		if isolated.DialTLSContext == nil {
			rt = netproxy.WrapAppleTransportHTTP1Only(isolated, isolated.DialContext)
		}
		return egressObservedTransport{base: rt, pooled: false, http1Only: true}
	}
	if tr, ok := t.base.(*http.Transport); ok && tr != nil {
		isolated := applenative.NewStoreHTTPTransport(tr)
		var rt http.RoundTripper = isolated
		if isolated.DialTLSContext == nil {
			rt = netproxy.WrapAppleTransportHTTP1Only(isolated, isolated.DialContext)
		}
		return egressObservedTransport{base: rt, pooled: false, http1Only: true}
	}
	return nil
}

// NewFreshEdgeRetryTransport returns a brand-new, unpooled transport instance
// to break out of connection-sticky upstream edge-shield tarpits.
func (t egressObservedTransport) NewFreshEdgeRetryTransport() http.RoundTripper {
	if t.base == nil {
		return nil
	}
	if factory, ok := t.base.(interface{ NewFreshEdgeRetryTransport() http.RoundTripper }); ok {
		if fresh := factory.NewFreshEdgeRetryTransport(); fresh != nil {
			return egressObservedTransport{base: fresh, pooled: false, http1Only: t.http1Only}
		}
	}
	return t.NewIsolatedHTTP1Transport()
}

func observeEgressTransport(base http.RoundTripper, unpooled ...bool) http.RoundTripper {
	if len(unpooled) > 0 && unpooled[0] {
		if p, ok := unwrapPooledTransport(base); ok {
			single := applenative.ForceHTTP1Transport(p.transport, true)
			if tr, ok := single.(*http.Transport); ok && tr.DialTLSContext == nil {
				single = netproxy.WrapAppleTransportHTTP1Only(tr, tr.DialContext)
			}
			return egressObservedTransport{base: single}
		}
		single := applenative.ForceHTTP1Transport(base, true)
		if tr, ok := single.(*http.Transport); ok && tr.DialTLSContext == nil {
			single = netproxy.WrapAppleTransportHTTP1Only(tr, tr.DialContext)
		}
		return egressObservedTransport{base: single}
	}
	if existing, ok := base.(egressObservedTransport); ok && existing.pooled {
		return existing
	}
	// Preserve nativeHTTPClient's TLS setup when introducing a custom wrapper.
	if transport, ok := base.(*http.Transport); ok {
		clone := transport.Clone()
		if clone.TLSClientConfig == nil {
			clone.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		} else {
			clone.TLSClientConfig = clone.TLSClientConfig.Clone()
		}
		if clone.TLSClientConfig.RootCAs == nil {
			clone.TLSClientConfig.RootCAs = applenative.AppleRootCertPool()
		}
		base = clone
	}
	return egressObservedTransport{base: base}
}

func storeClientLimits(ctx context.Context, accountID int64, timeout time.Duration) (time.Duration, int) {
	if ctx.Value(storeMaintenanceKey{}) != accountID {
		return timeout, 3
	}
	const requestLimit = 30 * time.Second
	if timeout <= 0 || timeout > requestLimit {
		timeout = requestLimit
	}
	return timeout, 2
}

func (s *Service) newObservedStoreClient(ctx context.Context, account domain.Account) (*applenative.StoreClient, error) {
	if err := s.CheckAntiBanGuard(ctx, account, true); err != nil {
		return nil, err
	}
	var identity domain.NativeDeviceSecrets
	device, deviceErr := s.repo.GetNativeDevice(ctx, account.ID)
	if deviceErr == nil && device.DeviceCiphertext != "" {
		if s.cipher == nil {
			return nil, ErrAuthRequired
		}
		var err error
		identity, err = s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, accountAppleLoginID(account))
		if err != nil {
			return nil, ErrAuthRequired
		}
	} else if deviceErr != nil && !readinessMissing(deviceErr) {
		return nil, deviceErr
	}
	persona := applenative.ResolveDevicePersona(identity, s.accountDeviceHeaders(ctx, account.ID, identity, nil))
	proxy, requireProxy, err := s.resolveAccountEgress(ctx, account)
	if err != nil {
		return nil, err
	}
	transport, err := s.familyTransportHTTP1(account)
	if err != nil {
		return nil, err
	}
	base := s.familyHTTPTransport(transport)
	name := "go_http1"
	// Default Store HTTP traffic to Go Safari uTLS HTTP/1.1; keep sidecar as explicit opt-in fallback.
	canSign := s.cfg.DeviceSidecarToken != "" && s.sidecar != nil
	useSidecar := s.cfg.StoreHTTPTransport == "sidecar"
	if useSidecar && !canSign {
		return nil, applenative.ErrSidecarNotConfigured
	}
	if !useSidecar {
		// Isolate each StoreClient into its own non-pooled HTTP/1.1 uTLS pool so
		// Apple Daiquiri connection-sticky edge-shield sockets can be evicted on
		// retry without poisoning or tearing down the shared account pool.
		if iso, ok := base.(interface{ NewIsolatedHTTP1Transport() http.RoundTripper }); ok {
			if isolated := iso.NewIsolatedHTTP1Transport(); isolated != nil {
				base = isolated
			}
		}
	}
	var signer *applenative.DeviceSidecarClient
	proxyURL := ""
	upstreamProxyURL := ""
	if canSign {
		signer, err = s.selectedSidecar(ctx, account)
		if err != nil {
			return nil, err
		}
		if proxy.Endpoint != "" {
			endpoint, err := netproxy.Parse(proxy.Endpoint)
			if err != nil {
				return nil, ErrAccountUnavailable
			}
			proxyAddress := endpoint.URL()
			if proxyAddress.Scheme == "socks5" {
				proxyAddress.Scheme = "socks5h"
			}
			proxyURL = proxyAddress.String()
		}
		if strings.TrimSpace(proxy.Upstream) != "" {
			upstream, err := netproxy.Parse(proxy.Upstream)
			if err != nil {
				return nil, ErrAccountUnavailable
			}
			upAddr := upstream.URL()
			if upAddr.Scheme == "socks5" {
				upAddr.Scheme = "socks5h"
			}
			upstreamProxyURL = upAddr.String()
		}
		var mac []byte
		if strings.TrimSpace(identity.IdentifierB64) != "" {
			mac, err = s.persistentDeviceMAC(ctx, account.ID, identity)
			if err != nil {
				return nil, err
			}
		}
		signer = signer.WithDeviceOptions(applenative.SidecarDeviceOptions{
			ProxyURL:         proxyURL,
			UpstreamProxyURL: upstreamProxyURL,
			UserAgent:        persona.HardwareProfile.AKDUserAgent,
			OSVersion:        persona.HardwareProfile.OSVersion,
			RequireProxy:     requireProxy || proxyURL != "",
			IdentityVersion:  identity.IdentityVersion,
			MACAddress:       mac,
		})
	}
	timeout, attempts := storeClientLimits(ctx, account.ID, s.cfg.NativeTimeout)
	if useSidecar {
		base = observeEgressTransport(signer.StoreHTTPTransportWithOptions(applenative.StoreHTTPTransportOptions{
			ProxyURL:         proxyURL,
			UpstreamProxyURL: upstreamProxyURL,
			AccountKey:       strconv.FormatInt(account.ID, 10),
			DirectEgress:     proxyURL == "" && upstreamProxyURL == "",
			Timeout:          timeout,
		}))
		name = "sidecar_openssl"
	}
	client := applenative.NewStoreClient(base, timeout)
	client.Persona = persona
	client.MaxRetryAttempts = attempts
	client.TransportName = name
	client.PurchaseWriteTracing = name == "go_http1"
	if signer != nil {
		client.SAPSigner = func(ctx context.Context, guid string, bag applenative.StoreSAPBag, body []byte) (string, error) {
			return signer.SignStoreSAP(ctx, applenative.StoreSAPSignInput{
				HardwareHex:      guid,
				SetupURL:         bag.SetupURL,
				CertURL:          bag.CertificateURL,
				Version:          bag.Version,
				Body:             body,
				ProxyURL:         proxyURL,
				UpstreamProxyURL: upstreamProxyURL,
				DirectEgress:     proxyURL == "" && upstreamProxyURL == "",
				Timeout:          timeout,
			})
		}
	}
	client.AnisetteHeaders = func(ctx context.Context) (map[string]string, error) {
		observed := s.familyHTTPTransport(transport)
		defer observed.(egressObservedTransport).CloseIdleConnections()
		return s.storeAnisetteHeaders(ctx, account, observed)
	}
	return client, nil
}

func accountEgressIdentity(config netproxy.Config) (EgressIdentity, error) {
	if strings.TrimSpace(config.Endpoint) == "" {
		return EgressIdentity{}, nil
	}
	endpoint, err := netproxy.Parse(config.Endpoint)
	if err != nil {
		return EgressIdentity{}, ErrAccountUnavailable
	}
	// Endpoint.String includes protocol and address but excludes credentials.
	identity := EgressIdentity{Endpoint: endpoint.String()}
	if strings.TrimSpace(config.Upstream) != "" {
		upstream, err := netproxy.Parse(config.Upstream)
		if err != nil {
			return EgressIdentity{}, ErrAccountUnavailable
		}
		identity.Chain = []string{upstream.String()}
	}
	return identity, nil
}

// callAccountEgress observes raw errors before callers convert them to DTOs.
func callAccountEgress[T any](ctx context.Context, s *Service, account domain.Account, operation func(context.Context) (T, error)) (result T, err error) {
	ctx = withEgressObservation(ctx)
	ctx, finish, err := s.guardEgress(ctx, account)
	if err != nil {
		return result, err
	}
	defer func() { finish(err) }()
	return operation(ctx)
}
