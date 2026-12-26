package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

type dedicatedProxyAntiBanGuard struct {
	requireDedicated bool
}

func (g dedicatedProxyAntiBanGuard) IsPanicStopActive(context.Context) bool          { return false }
func (g dedicatedProxyAntiBanGuard) IsAccountRiskFrozen(context.Context, int64) bool { return false }
func (g dedicatedProxyAntiBanGuard) CheckAntiBanGuard(context.Context, domain.Account, bool) error {
	return nil
}
func (g dedicatedProxyAntiBanGuard) RecordAccountRiskOutcome(context.Context, domain.Account, string, error) {
}
func (g dedicatedProxyAntiBanGuard) AntiBanPolicy(context.Context) domain.AntiBanPolicy {
	return domain.AntiBanPolicy{RequireDedicatedProxy: g.requireDedicated}
}

func TestAccountProxyRequiresDedicatedProxyBlocksFallbackAndDirect(t *testing.T) {
	prev := netproxy.DefaultEgress()
	prevPolicy := netproxy.DefaultPolicy()
	t.Cleanup(func() {
		netproxy.SetDefaultEgress(prev)
		netproxy.SetDefaultPolicy(prevPolicy)
	})
	netproxy.SetDefaultPolicy(netproxy.Policy{BlockPrivate: false})
	netproxy.SetDefaultEgress(netproxy.Config{
		Endpoint: "http://shared-default.example.com:17902",
	})

	svc := &Service{
		cipher: stubAccountProxyCipher{
			values: map[string]string{
				"enc-empty":     "   ",
				"enc-dedicated": "socks5://203.0.113.88:1080",
			},
		},
	}
	svc.SetAntiBanGuard(dedicatedProxyAntiBanGuard{requireDedicated: true})

	cases := []struct {
		name    string
		account domain.Account
	}{
		{
			name:    "nil_proxy",
			account: domain.Account{ID: 1, Email: "a@icloud.com", Enabled: true},
		},
		{
			name: "disabled_proxy",
			account: domain.Account{
				ID: 2, Email: "b@icloud.com", Enabled: true,
				Proxy: &domain.AccountProxyConfig{AccountID: 2, Enabled: false, EndpointCiphertext: "enc-dedicated"},
			},
		},
		{
			name: "empty_ciphertext",
			account: domain.Account{
				ID: 3, Email: "c@icloud.com", Enabled: true,
				Proxy: &domain.AccountProxyConfig{AccountID: 3, Enabled: true, EndpointCiphertext: ""},
			},
		},
		{
			name: "blank_decrypted_endpoint",
			account: domain.Account{
				ID: 4, Email: "d@icloud.com", Enabled: true,
				Proxy: &domain.AccountProxyConfig{AccountID: 4, Enabled: true, EndpointCiphertext: "enc-empty"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.accountProxyForAccount(context.Background(), tc.account)
			if !errors.Is(err, ErrDedicatedProxyRequired) || Code(err) != CodeDedicatedProxyRequired {
				t.Fatalf("accountProxyForAccount(%s) err=%v code=%q, want ErrDedicatedProxyRequired", tc.name, err, Code(err))
			}
		})
	}

	// Valid dedicated proxy succeeds even under strict isolation.
	ctx, err := svc.accountProxyForAccount(context.Background(), domain.Account{
		ID: 5, Email: "ok@icloud.com", Enabled: true,
		Proxy: &domain.AccountProxyConfig{AccountID: 5, Enabled: true, EndpointCiphertext: "enc-dedicated"},
	})
	if err != nil {
		t.Fatalf("dedicated proxy failed unexpectedly: %v", err)
	}
	got, ok := apple.ProxyConfigFromContext(ctx)
	if !ok || got.Endpoint != "socks5://203.0.113.88:1080" {
		t.Fatalf("expected dedicated proxy config, got ok=%v cfg=%+v", ok, got)
	}
}

type nativeAuthenticatedForwardingRepo struct {
	*fakeForwardingRepo
	nativeSession domain.NativeSession
}

func (r *nativeAuthenticatedForwardingRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	if r.nativeSession.AccountID == id {
		return r.nativeSession, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func TestNativeFirstAuthenticatedNativeSessionNeverFallsBackToWeb(t *testing.T) {
	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          88,
		Email:       "native-first@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	sess := apple.Session{AppleID: account.Email, DSID: "777", Region: apple.RegionGlobal}
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatal(err)
	}
	repo := &nativeAuthenticatedForwardingRepo{
		fakeForwardingRepo: &fakeForwardingRepo{
			account: account,
			session: domain.AppleWebSession{
				AccountID:     account.ID,
				AppleID:       account.Email,
				Region:        string(apple.RegionGlobal),
				Authenticated: true,
				Ciphertext:    string(raw),
			},
		},
		nativeSession: domain.NativeSession{
			AccountID: account.ID,
			AppleID:   account.Email,
			Status:    "authenticated",
		},
	}

	webCalls := 0
	webClient := &fakeForwardingWebClient{
		listFn: func(context.Context, apple.Session) (apple.ListResult, apple.Session, error) {
			webCalls++
			return apple.ListResult{}, apple.Session{}, nil
		},
		updateFn: func(context.Context, apple.Session, string) (apple.Session, error) {
			webCalls++
			return apple.Session{}, nil
		},
	}
	svc, err := New(repo, plainSessionCipher{}, webClient, stubLocker{})
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return now }

	authErr := &apple.Error{StatusCode: http.StatusUnauthorized, Kind: apple.ErrHMEAuthentication}
	svc.SetNativeHMEBackend(&fakeNativeForwardingBackend{
		listFn: func(context.Context, int64) (apple.ListResult, error) {
			return apple.ListResult{}, authErr
		},
		updateFn: func(context.Context, int64, string) error {
			return authErr
		},
	})

	if _, _, err := svc.LoadForwardingTargets(context.Background(), account.ID); err == nil {
		t.Fatal("expected LoadForwardingTargets to return native auth error")
	}
	if err := svc.UpdateAccountForwardTo(context.Background(), account.ID, "target@icloud.com"); err == nil {
		t.Fatal("expected UpdateAccountForwardTo to return native auth error")
	}
	if webCalls != 0 {
		t.Fatalf("expected 0 legacy Web HME fallback calls for authenticated native account, got %d", webCalls)
	}
}

func TestWrappedErrorHierarchyPreservesCodeIsUnwrapAndMarkers(t *testing.T) {
	root := errors.New("db disk full")
	coded := wrapError(CodePersistenceError, ErrPersistence, root)
	if Code(coded) != CodePersistenceError || !errors.Is(coded, ErrPersistence) || !errors.Is(coded, root) {
		t.Fatalf("unexpected codedError behavior: err=%v code=%q", coded, Code(coded))
	}

	pending := markPendingConfirmation(coded)
	var pendingMarker interface{ PendingConfirmation() bool }
	if !errors.As(pending, &pendingMarker) || !pendingMarker.PendingConfirmation() {
		t.Fatal("pendingConfirmationError lost PendingConfirmation marker")
	}
	if !errors.Is(pending, ErrPersistence) || !errors.Is(pending, root) || Code(pending) != CodePersistenceError {
		t.Fatalf("pendingConfirmationError lost wrapped error chain: err=%v code=%q", pending, Code(pending))
	}
	if markPendingConfirmation(pending) != pending {
		t.Fatal("markPendingConfirmation must be idempotent")
	}

	sideEffect := markRemoteSideEffectPossible(coded)
	var sideEffectMarker interface{ RemoteSideEffectPossible() bool }
	if !errors.As(sideEffect, &sideEffectMarker) || !sideEffectMarker.RemoteSideEffectPossible() {
		t.Fatal("remoteSideEffectError lost RemoteSideEffectPossible marker")
	}
	if !errors.Is(sideEffect, ErrPersistence) || !errors.Is(sideEffect, root) || Code(sideEffect) != CodePersistenceError {
		t.Fatalf("remoteSideEffectError lost wrapped error chain: err=%v code=%q", sideEffect, Code(sideEffect))
	}
	if markRemoteSideEffectPossible(sideEffect) != sideEffect {
		t.Fatal("markRemoteSideEffectPossible must be idempotent")
	}
}

func TestServiceNewInitializesSharedAutoLoginCodeFetcherAndClose(t *testing.T) {
	repo := &fakeForwardingRepo{}
	svc, err := New(repo, plainSessionCipher{}, &fakeForwardingWebClient{}, stubLocker{})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if svc.autoLoginCodeFetcher == nil {
		t.Fatal("expected New to initialize shared autoLoginCodeFetcher by default")
	}
	// Close must be safe and idempotent.
	svc.Close()
	svc.Close()

	// Explicit nil-safe custom fetcher option overrides default without crashing Close.
	customCalled := false
	customSvc, err := New(repo, plainSessionCipher{}, &fakeForwardingWebClient{}, stubLocker{},
		WithAutomaticLoginCodeFetcher(automaticLoginCodeFetcherFunc(func(context.Context, string) (autologincode.Result, error) {
			customCalled = true
			return autologincode.Result{Code: "123456"}, nil
		})),
	)
	if err != nil {
		t.Fatalf("New with custom fetcher failed: %v", err)
	}
	if res, err := customSvc.autoLoginCodeFetcher.Fetch(context.Background(), "https://example.invalid"); err != nil || !customCalled || res.Code != "123456" {
		t.Fatalf("unexpected custom fetcher result: res=%+v err=%v called=%v", res, err, customCalled)
	}
	customSvc.Close()
}

type automaticLoginCodeFetcherFunc func(context.Context, string) (autologincode.Result, error)

func (f automaticLoginCodeFetcherFunc) Fetch(ctx context.Context, rawURL string) (autologincode.Result, error) {
	return f(ctx, rawURL)
}
