package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type autoChannelExpiryRepo struct {
	mu               sync.Mutex
	account          domain.Account
	nativeSession    domain.NativeSession
	hasNative        bool
	accountSession   domain.AppleWebSession
	hasAccountSess   bool
	webSession       domain.AppleWebSession
	hasWebSess       bool
	deleteWebSessErr error
	autoCfg          domain.AccountAutoLoginConfig
	hasAutoCfg       bool
	autoStates       map[string]domain.AccountAutoLoginState
	aliases          map[int64]domain.Alias
	nextAliasID      int64
	demands          []store.AccountAutoLoginDemand
}

func (r *autoChannelExpiryRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasNative && r.nativeSession.AccountID == id {
		return r.nativeSession, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasWebSess && r.webSession.AccountID == id {
		return r.webSession, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) UpsertAppleWebSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.webSession = row
	r.hasWebSess = true
	return row, nil
}

func (r *autoChannelExpiryRepo) DeleteAppleWebSession(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.deleteWebSessErr != nil {
		return r.deleteWebSessErr
	}
	if !r.hasWebSess || r.webSession.AccountID != id {
		return store.ErrNotFound
	}
	r.hasWebSess = false
	r.webSession = domain.AppleWebSession{}
	return nil
}

func (r *autoChannelExpiryRepo) ImportAliases(context.Context, int64, []domain.AliasImportCandidate) (domain.AliasImportResult, error) {
	return domain.AliasImportResult{}, nil
}

func (r *autoChannelExpiryRepo) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasAccountSess && r.accountSession.AccountID == id {
		return r.accountSession, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) UpsertAppleAccountSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accountSession = row
	r.hasAccountSess = true
	return row, nil
}

func (r *autoChannelExpiryRepo) DeleteAppleAccountSession(context.Context, int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hasAccountSess = false
	return nil
}

func (r *autoChannelExpiryRepo) CountEnabledAliasesByAccount(context.Context, int64) (int, error) {
	return 0, nil
}

func (r *autoChannelExpiryRepo) GetPendingAutoAliasConfirmation(context.Context, int64) (domain.PendingAliasAPIKey, error) {
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) CreateAliasWithPendingAPIKey(_ context.Context, sess domain.AppleWebSession, alias domain.Alias, _ string) (domain.Alias, domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextAliasID++
	alias.ID = r.nextAliasID
	if r.aliases == nil {
		r.aliases = make(map[int64]domain.Alias)
	}
	r.aliases[alias.ID] = alias
	r.webSession = sess
	r.hasWebSess = true
	return alias, sess, nil
}

func (r *autoChannelExpiryRepo) ConfirmPendingAutoAlias(_ context.Context, sess domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alias := r.aliases[id]
	alias.Enabled = true
	alias.LastSyncStatus = domain.SyncStatusOK
	r.aliases[id] = alias
	r.webSession = sess
	r.hasWebSess = true
	return alias, sess, nil
}

func (r *autoChannelExpiryRepo) CreateAliasWithPendingAPIKeyForChannel(_ context.Context, channel string, sess domain.AppleWebSession, alias domain.Alias, _ string) (domain.Alias, domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextAliasID++
	alias.ID = r.nextAliasID
	if r.aliases == nil {
		r.aliases = make(map[int64]domain.Alias)
	}
	r.aliases[alias.ID] = alias
	if channel == domain.AutoLoginChannelAppleAccount {
		r.accountSession = sess
		r.hasAccountSess = true
	} else {
		r.webSession = sess
		r.hasWebSess = true
	}
	return alias, sess, nil
}

func (r *autoChannelExpiryRepo) ConfirmPendingAutoAliasForChannel(_ context.Context, channel string, sess domain.AppleWebSession, id int64) (domain.Alias, domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alias := r.aliases[id]
	alias.Enabled = true
	alias.LastSyncStatus = domain.SyncStatusOK
	r.aliases[id] = alias
	if channel == domain.AutoLoginChannelAppleAccount {
		r.accountSession = sess
		r.hasAccountSess = true
	} else {
		r.webSession = sess
		r.hasWebSess = true
	}
	return alias, sess, nil
}

func (r *autoChannelExpiryRepo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasAutoCfg && r.autoCfg.AccountID == id {
		return r.autoCfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) ListEnabledAccountAutoLoginConfigs(context.Context) ([]domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasAutoCfg && r.autoCfg.Enabled {
		return []domain.AccountAutoLoginConfig{r.autoCfg}, nil
	}
	return nil, nil
}

func (r *autoChannelExpiryRepo) GetAccountAutoLoginState(_ context.Context, _ int64, channel string) (domain.AccountAutoLoginState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st, ok := r.autoStates[channel]; ok {
		return st, nil
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.autoStates == nil {
		r.autoStates = make(map[string]domain.AccountAutoLoginState)
	}
	r.autoStates[state.Channel] = state
	return nil
}

func (r *autoChannelExpiryRepo) RequestAccountAutoLoginDemand(_ context.Context, _ int64, _ int64, demands []store.AccountAutoLoginDemand, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.demands = append(r.demands, demands...)
	return nil
}

func (r *autoChannelExpiryRepo) GetPendingAutoAliasConfirmationForChannel(context.Context, int64, string) (domain.PendingAliasAPIKey, error) {
	return domain.PendingAliasAPIKey{}, store.ErrNotFound
}

func (r *autoChannelExpiryRepo) CountAliasCreationOccupancy(context.Context, int64) (int, error) {
	return 0, nil
}

func (r *autoChannelExpiryRepo) CreateNativeAliasCandidate(_ context.Context, _ domain.Account, alias domain.Alias, _ string) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextAliasID++
	alias.ID = r.nextAliasID
	if r.aliases == nil {
		r.aliases = make(map[int64]domain.Alias)
	}
	r.aliases[alias.ID] = alias
	return alias, nil
}

func (r *autoChannelExpiryRepo) ConfirmNativeAliasCandidate(_ context.Context, _ domain.Account, id int64) (domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alias := r.aliases[id]
	alias.Enabled = true
	alias.LastSyncStatus = domain.SyncStatusOK
	r.aliases[id] = alias
	return alias, nil
}

func (r *autoChannelExpiryRepo) SaveAliasCreationCandidateDetail(context.Context, int64, int64, string, string) error {
	return nil
}

type autoChannelExpiryCipher struct {
	stubAutoLoginCipher
}

func (autoChannelExpiryCipher) EncryptPendingAliasAPIKey(raw string) (string, error) {
	return "enc-key:" + raw, nil
}

type autoChannelExpiryClient struct {
	stubAppleClient
	validateFn           func(context.Context, apple.Session) (apple.Session, error)
	listAliasesFn        func(context.Context, apple.Session) (apple.ListResult, apple.Session, error)
	createAliasFn        func(context.Context, apple.Session, string, string) (apple.Alias, apple.Session, error)
	listAccountAliasesFn func(context.Context, apple.AccountSession) (apple.ListResult, apple.AccountSession, error)
	createAccountAliasFn func(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error)
}

func (c *autoChannelExpiryClient) Validate(ctx context.Context, s apple.Session) (apple.Session, error) {
	if c.validateFn != nil {
		return c.validateFn(ctx, s)
	}
	return s, nil
}

func (c *autoChannelExpiryClient) ListAliases(ctx context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
	if c.listAliasesFn != nil {
		return c.listAliasesFn(ctx, s)
	}
	return apple.ListResult{SelectedForwardTo: s.AppleID}, s, nil
}

func (c *autoChannelExpiryClient) CreateAlias(ctx context.Context, s apple.Session, label, note string) (apple.Alias, apple.Session, error) {
	if c.createAliasFn != nil {
		return c.createAliasFn(ctx, s, label, note)
	}
	return apple.Alias{HME: "created-web@icloud.com", Label: label, IsActive: true, ForwardToEmail: s.AppleID}, s, nil
}

func (c *autoChannelExpiryClient) SignInAccount(context.Context, string, string, apple.Region, *apple.AccountSession) (apple.AccountSession, bool, error) {
	return apple.AccountSession{}, false, errors.New("not implemented")
}

func (c *autoChannelExpiryClient) VerifyAccountCode(context.Context, apple.AccountSession, string) (apple.AccountSession, error) {
	return apple.AccountSession{}, errors.New("not implemented")
}

func (c *autoChannelExpiryClient) ListAccountAliases(ctx context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
	if c.listAccountAliasesFn != nil {
		return c.listAccountAliasesFn(ctx, s)
	}
	return apple.ListResult{SelectedForwardTo: s.AppleID}, s, nil
}

func (c *autoChannelExpiryClient) CreateAccountAlias(ctx context.Context, s apple.AccountSession, label, note string) (apple.Alias, apple.AccountSession, error) {
	if c.createAccountAliasFn != nil {
		return c.createAccountAliasFn(ctx, s, label, note)
	}
	return apple.Alias{HME: "created-acc@icloud.com", Label: label, IsActive: true, ForwardToEmail: s.AppleID}, s, nil
}

type autoChannelExpiryNativeBackend struct {
	NativeHMEBackend
	available bool
	omitted   bool
	listErr   error
}

func (b *autoChannelExpiryNativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return b.available, nil
}

func (b *autoChannelExpiryNativeBackend) NativeHMEOmitted(context.Context, int64) (bool, error) {
	return b.omitted, nil
}

func (b *autoChannelExpiryNativeBackend) NativeHMESessionVersion(context.Context, int64) (string, error) {
	return "v1", nil
}

func (b *autoChannelExpiryNativeBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	return apple.ListResult{}, b.listErr
}

func encodePlainWebSession(t *testing.T, sess apple.Session) string {
	t.Helper()
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func drainWake(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func newAutoExpiryTestService(t *testing.T, repo *autoChannelExpiryRepo, client *autoChannelExpiryClient, now time.Time) *Service {
	t.Helper()
	cipher := autoChannelExpiryCipher{
		stubAutoLoginCipher: stubAutoLoginCipher{
			creds: secure.AccountAutoLoginCredentials{
				Password:         "secret-pass",
				CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
				WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
			},
		},
	}
	svc, err := New(repo, cipher, client, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		func(s *Service) {
			s.now = func() time.Time { return now }
			s.autoCreateConfirmationDelays = []time.Duration{0}
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return svc
}

func TestAutoChannelExpiryAndNativeFallbackSelfHealing(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	prevAuth := now.Add(-10 * time.Minute)
	email := "main-auto@icloud.com"

	makeBaseRepo := func() *autoChannelExpiryRepo {
		return &autoChannelExpiryRepo{
			account: domain.Account{
				ID:          77,
				Email:       email,
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeNative,
			},
			nativeSession: domain.NativeSession{
				AccountID:       77,
				AppleID:         email,
				Status:          "authenticated",
				HasMMEToken:     true,
				AuthenticatedAt: &prevAuth,
				LastValidatedAt: &prevAuth,
			},
			hasNative: true,
			autoCfg: domain.AccountAutoLoginConfig{
				AccountID:             77,
				Enabled:               true,
				Revision:              1,
				CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
				CredentialsCiphertext: "enc-creds",
			},
			hasAutoCfg: true,
			autoStates: map[string]domain.AccountAutoLoginState{},
		}
	}

	t.Run("mid_create_account_401_in_auto_demands_autologin_and_probe_does_not", func(t *testing.T) {
		repo := makeBaseRepo()
		managed := apple.AccountSession{
			AppleID:         email,
			Region:          apple.RegionGlobal,
			APIKey:          "acc-key",
			SCNT:            "scnt-1",
			AuthenticatedAt: prevAuth,
			RefreshedAt:     prevAuth,
			ExpiresAt:       now.Add(time.Hour),
		}
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, managed),
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true

		client := &autoChannelExpiryClient{
			createAccountAliasFn: func(context.Context, apple.AccountSession, string, string) (apple.Alias, apple.AccountSession, error) {
				return apple.Alias{}, managed, &apple.Error{Op: "create account alias", Kind: apple.ErrInvalidSession, StatusCode: http.StatusUnauthorized}
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)

		// Probe mode must NOT demand automatic login.
		if _, err := svc.ProbeAliasWithChannel(context.Background(), 77, "auto"); err == nil {
			t.Fatal("expected probe 401 error")
		}
		if st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("probe must not demand autologin, got %+v", st)
		}

		// Reset healthy session and run non-probe auto creation.
		repo.accountSession.Authenticated = true
		repo.accountSession.Ciphertext = encodeTestAccountSession(t, managed)
		drainWake(svc.autoLoginWake)

		if _, err := svc.CreateAutoAlias(context.Background(), 77); err == nil {
			t.Fatal("expected 401 error on CreateAutoAlias")
		}
		st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]
		if !ok || st.DemandedAt == nil || !st.DemandedAt.Equal(now) {
			t.Fatalf("expected apple_account DemandedAt=%v, got %+v (ok=%v)", now, st, ok)
		}
		if !drainWake(svc.autoLoginWake) {
			t.Fatal("expected NotifyAutomaticLogin wake signal")
		}
		if !svc.channelDemandPending(context.Background(), repo.autoCfg, domain.AutoLoginChannelAppleAccount, st, nil) {
			t.Fatal("expected apple_account demand to be pending")
		}
	})

	t.Run("list_aliases_account_401_fallback_to_web_still_demands_autologin", func(t *testing.T) {
		repo := makeBaseRepo()
		managed := apple.AccountSession{
			AppleID:         email,
			Region:          apple.RegionGlobal,
			APIKey:          "acc-key",
			SCNT:            "scnt-1",
			AuthenticatedAt: prevAuth,
			RefreshedAt:     prevAuth,
			ExpiresAt:       now.Add(time.Hour),
		}
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, managed),
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repo.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasWebSess = true

		webCreated := false
		client := &autoChannelExpiryClient{
			listAccountAliasesFn: func(context.Context, apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{}, managed, &apple.Error{Op: "list account aliases", Kind: apple.ErrInvalidSession, StatusCode: http.StatusUnauthorized}
			},
			listAliasesFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
				res := apple.ListResult{SelectedForwardTo: email}
				if webCreated {
					res.Aliases = []apple.Alias{{HME: "fallback-web@icloud.com", IsActive: true, ForwardToEmail: email}}
				}
				return res, s, nil
			},
			createAliasFn: func(_ context.Context, s apple.Session, label, _ string) (apple.Alias, apple.Session, error) {
				webCreated = true
				return apple.Alias{HME: "fallback-web@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)
		drainWake(svc.autoLoginWake)

		alias, err := svc.CreateAutoAlias(context.Background(), 77)
		if err != nil {
			t.Fatalf("expected fallback web creation to succeed, got %v", err)
		}
		if alias.Address != "fallback-web@icloud.com" {
			t.Fatalf("unexpected alias address %q", alias.Address)
		}
		st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]
		if !ok || st.DemandedAt == nil || !st.DemandedAt.Equal(now) {
			t.Fatalf("expected apple_account DemandedAt=%v after list 401 fallback, got %+v (ok=%v)", now, st, ok)
		}
		if !drainWake(svc.autoLoginWake) {
			t.Fatal("expected NotifyAutomaticLogin wake signal after list 401 fallback")
		}
	})

	t.Run("already_expired_account_with_web_only_creation_ctx_demands_autologin", func(t *testing.T) {
		repo := makeBaseRepo()
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   false,
			Ciphertext:      "stale",
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repo.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasWebSess = true

		webCreated := false
		client := &autoChannelExpiryClient{
			listAliasesFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
				res := apple.ListResult{SelectedForwardTo: email}
				if webCreated {
					res.Aliases = []apple.Alias{{HME: "web-only-slot@icloud.com", IsActive: true, ForwardToEmail: email}}
				}
				return res, s, nil
			},
			createAliasFn: func(_ context.Context, s apple.Session, label, _ string) (apple.Alias, apple.Session, error) {
				webCreated = true
				return apple.Alias{HME: "web-only-slot@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)
		drainWake(svc.autoLoginWake)

		// Real autocreate/process_due.go injects domain.WithWebOnlyCreation(ctx) when apple_account is unavailable.
		alias, err := svc.CreateAutoAlias(domain.WithWebOnlyCreation(context.Background()), 77)
		if err != nil {
			t.Fatalf("expected WebOnlyCreation fallback to succeed, got %v", err)
		}
		if alias.Address != "web-only-slot@icloud.com" {
			t.Fatalf("unexpected alias %q", alias.Address)
		}
		st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]
		if !ok || st.DemandedAt == nil || !st.DemandedAt.Equal(now) {
			t.Fatalf("expected apple_account DemandedAt=%v under WithWebOnlyCreation, got %+v (ok=%v)", now, st, ok)
		}
		if !drainWake(svc.autoLoginWake) {
			t.Fatal("expected NotifyAutomaticLogin wake signal")
		}
	})

	t.Run("never_logged_in_account_web_only_does_not_false_wake", func(t *testing.T) {
		repo := makeBaseRepo()
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repo.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasWebSess = true

		webCreated := false
		client := &autoChannelExpiryClient{
			listAliasesFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
				res := apple.ListResult{SelectedForwardTo: email}
				if webCreated {
					res.Aliases = []apple.Alias{{HME: "pure-web@icloud.com", IsActive: true, ForwardToEmail: email}}
				}
				return res, s, nil
			},
			createAliasFn: func(_ context.Context, s apple.Session, label, _ string) (apple.Alias, apple.Session, error) {
				webCreated = true
				return apple.Alias{HME: "pure-web@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)
		if _, err := svc.CreateAutoAlias(domain.WithWebOnlyCreation(context.Background()), 77); err != nil {
			t.Fatalf("CreateAutoAlias: %v", err)
		}
		if st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("never-logged-in account must not false-wake apple_account, got %+v", st)
		}
	})

	t.Run("mid_create_web_421_in_auto_demands_web_autologin", func(t *testing.T) {
		repo := makeBaseRepo()
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repo.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasWebSess = true

		client := &autoChannelExpiryClient{
			validateFn: func(context.Context, apple.Session) (apple.Session, error) {
				return apple.Session{}, &apple.Error{Op: "validate web", Kind: apple.ErrInvalidSession, StatusCode: 421}
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)
		drainWake(svc.autoLoginWake)

		if _, err := svc.CreateAutoAlias(context.Background(), 77); !errors.Is(err, ErrSessionExpired) {
			t.Fatalf("expected ErrSessionExpired, got %v", err)
		}
		st, ok := repo.autoStates[domain.AutoLoginChannelICloudWeb]
		if !ok || st.DemandedAt == nil || !st.DemandedAt.Equal(now) {
			t.Fatalf("expected icloud_web DemandedAt=%v, got %+v (ok=%v)", now, st, ok)
		}
		if !drainWake(svc.autoLoginWake) {
			t.Fatal("expected NotifyAutomaticLogin wake signal for icloud_web")
		}
	})

	t.Run("native_capability_missing_falls_back_on_first_attempt_while_401_still_blocks", func(t *testing.T) {
		repo := makeBaseRepo()
		managed := apple.AccountSession{
			AppleID:         email,
			Region:          apple.RegionGlobal,
			APIKey:          "acc-key",
			SCNT:            "scnt-1",
			AuthenticatedAt: prevAuth,
			RefreshedAt:     prevAuth,
			ExpiresAt:       now.Add(time.Hour),
		}
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, managed),
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true

		accCreated := false
		client := &autoChannelExpiryClient{
			listAccountAliasesFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				res := apple.ListResult{SelectedForwardTo: email}
				if accCreated {
					res.Aliases = []apple.Alias{{HME: "first-attempt-fallback@icloud.com", IsActive: true, ForwardToEmail: email}}
				}
				return res, s, nil
			},
			createAccountAliasFn: func(_ context.Context, s apple.AccountSession, label, _ string) (apple.Alias, apple.AccountSession, error) {
				accCreated = true
				return apple.Alias{HME: "first-attempt-fallback@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)

		// 1) Genuine native device session expiry (ErrNativeSessionExpired) must still respect Native-First and NOT fall back silently.
		svc.nativeHME = &autoChannelExpiryNativeBackend{
			available: true,
			listErr:   applenative.ErrNativeSessionExpired,
		}
		if _, err := svc.CreateAutoAlias(context.Background(), 77); err == nil {
			t.Fatal("expected genuine native session expiry not to fall back silently")
		}
		if accCreated {
			t.Fatal("genuine native session expiry must not fall back to apple_account creation")
		}

		// 2) Definite native capability missing (ErrNativeHMEUnavailable) seamlessly falls back on first attempt.
		svc.InvalidateNativeHMEAvailability(77)
		svc.nativeHME = &autoChannelExpiryNativeBackend{
			available: true,
			listErr:   applenative.ErrNativeHMEUnavailable,
		}
		alias, err := svc.CreateAutoAlias(context.Background(), 77)
		if err != nil {
			t.Fatalf("expected capability-missing native HME to fall back on first attempt, got %v", err)
		}
		if alias.Address != "first-attempt-fallback@icloud.com" {
			t.Fatalf("unexpected fallback alias %q", alias.Address)
		}
		if !svc.nativeHMEOmitted(context.Background(), 77) {
			t.Fatal("expected nativeHMEOmitted to be cached after capability missing fallback")
		}

		// 3) ensureHMEOperation must NOT return early nil when nativeHMEOmitted is true and both Web/ACC are gone.
		repo.hasAccountSess = false
		repo.hasWebSess = false
		svc.nativeHME = &autoChannelExpiryNativeBackend{available: false, omitted: true}
		ctxEnsure, cancelEnsure := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancelEnsure()
		_ = svc.ensureHMEOperation(ctxEnsure, 77, domain.HMEIntentCreate, "auto")
		if len(repo.demands) == 0 {
			t.Fatal("expected ensureHMEOperation to queue connection demand when nativeHMEOmitted is true")
		}
	})

	t.Run("demand_scheduled_creation_recovery_guards", func(t *testing.T) {
		// 1) Expired apple_account on skipped slot wakes autologin and dedups within channelDemandTTL.
		repo := makeBaseRepo()
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   false,
			Ciphertext:      "expired",
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true
		svc := newAutoExpiryTestService(t, repo, &autoChannelExpiryClient{}, now)
		drainWake(svc.autoLoginWake)

		svc.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]
		if !ok || st.DemandedAt == nil || !st.DemandedAt.Equal(now) {
			t.Fatalf("expected DemandScheduledCreationRecovery to demand apple_account, got %+v", st)
		}
		if !drainWake(svc.autoLoginWake) {
			t.Fatal("expected wake signal from DemandScheduledCreationRecovery")
		}
		// Second call inside 10m TTL must be deduplicated without sending another wake.
		svc.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		if drainWake(svc.autoLoginWake) {
			t.Fatal("expected second recovery call inside channelDemandTTL to be deduplicated")
		}

		// 2) Channel under 429 cooldown must NOT trigger relogin demand.
		repoCooldown := makeBaseRepo()
		repoCooldown.accountSession = repo.accountSession
		repoCooldown.hasAccountSess = true
		svcCooldown := newAutoExpiryTestService(t, repoCooldown, &autoChannelExpiryClient{}, now)
		svcCooldown.operationMu.Lock()
		svcCooldown.rememberCreationCooldownLocked(77, domain.AutoLoginChannelAppleAccount, now.Add(10*time.Minute))
		svcCooldown.operationMu.Unlock()
		drainWake(svcCooldown.autoLoginWake)
		svcCooldown.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		if st, ok := repoCooldown.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("429-cooled channel must not wake relogin, got %+v", st)
		}
		if drainWake(svcCooldown.autoLoginWake) {
			t.Fatal("429-cooled channel must not emit wake signal from DemandScheduledCreationRecovery")
		}

		// 3) Terminal needs_action dead-letter state must NOT trigger relogin demand.
		repoTerm := makeBaseRepo()
		repoTerm.accountSession = repo.accountSession
		repoTerm.hasAccountSess = true
		repoTerm.autoStates[domain.AutoLoginChannelAppleAccount] = domain.AccountAutoLoginState{
			AccountID:      77,
			Channel:        domain.AutoLoginChannelAppleAccount,
			ConfigRevision: 1,
			Status:         "needs_action",
			LastErrorCode:  codeAutoLoginCredentials,
		}
		svcTerm := newAutoExpiryTestService(t, repoTerm, &autoChannelExpiryClient{}, now)
		drainWake(svcTerm.autoLoginWake)
		svcTerm.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		if st := repoTerm.autoStates[domain.AutoLoginChannelAppleAccount]; st.DemandedAt != nil {
			t.Fatalf("terminal needs_action must not wake relogin, got %+v", st)
		}
		if drainWake(svcTerm.autoLoginWake) {
			t.Fatal("terminal needs_action must not emit wake signal")
		}

		// 4) Pure native account with native HME omitted and zero Web/Account history must NOT trigger first-time bootstrap login.
		repoPureNative := makeBaseRepo()
		svcPureNative := newAutoExpiryTestService(t, repoPureNative, &autoChannelExpiryClient{}, now)
		svcPureNative.nativeHME = &autoChannelExpiryNativeBackend{available: false, omitted: true}
		drainWake(svcPureNative.autoLoginWake)
		svcPureNative.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		if st, ok := repoPureNative.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("never-logged-in pure native account must not bootstrap apple_account, got %+v", st)
		}
		if st, ok := repoPureNative.autoStates[domain.AutoLoginChannelICloudWeb]; ok && st.DemandedAt != nil {
			t.Fatalf("never-logged-in pure native account must not bootstrap icloud_web, got %+v", st)
		}
		if drainWake(svcPureNative.autoLoginWake) {
			t.Fatal("never-logged-in pure native account must not emit wake signal")
		}

		// 5) WithWebOnlyCreation slot must NOT demand apple_account while apple_account is under 429 cooldown.
		repoWebSlotCooldown := makeBaseRepo()
		repoWebSlotCooldown.accountSession = repo.accountSession
		repoWebSlotCooldown.hasAccountSess = true
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repoWebSlotCooldown.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repoWebSlotCooldown.hasWebSess = true
		webCreated := false
		clientWebSlot := &autoChannelExpiryClient{
			listAliasesFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
				res := apple.ListResult{SelectedForwardTo: email}
				if webCreated {
					res.Aliases = []apple.Alias{{HME: "cooled-web@icloud.com", IsActive: true, ForwardToEmail: email}}
				}
				return res, s, nil
			},
			createAliasFn: func(_ context.Context, s apple.Session, label, _ string) (apple.Alias, apple.Session, error) {
				webCreated = true
				return apple.Alias{HME: "cooled-web@icloud.com", Label: label, IsActive: true, ForwardToEmail: email}, s, nil
			},
		}
		svcWebSlotCooldown := newAutoExpiryTestService(t, repoWebSlotCooldown, clientWebSlot, now)
		svcWebSlotCooldown.operationMu.Lock()
		svcWebSlotCooldown.rememberCreationCooldownLocked(77, domain.AutoLoginChannelAppleAccount, now.Add(10*time.Minute))
		svcWebSlotCooldown.operationMu.Unlock()
		drainWake(svcWebSlotCooldown.autoLoginWake)
		if _, err := svcWebSlotCooldown.CreateAutoAlias(domain.WithWebOnlyCreation(context.Background()), 77); err != nil {
			t.Fatalf("CreateAutoAlias under WithWebOnlyCreation: %v", err)
		}
		if st, ok := repoWebSlotCooldown.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("429-cooled apple_account must not demand relogin during WebOnlyCreation slot, got %+v", st)
		}
		if demanded, err := svcWebSlotCooldown.automaticChannelDemanded(context.Background(), repoWebSlotCooldown.autoCfg, domain.AutoLoginChannelAppleAccount); err != nil || demanded {
			t.Fatalf("expected apple_account automaticChannelDemanded=false during 429 cooldown, got demanded=%v err=%v", demanded, err)
		}

		// 6) DemandScheduledCreationRecovery must re-verify state after acquiring settings lock.
		repoLockRace := makeBaseRepo()
		repoLockRace.accountSession = repo.accountSession
		repoLockRace.hasAccountSess = true
		svcLockRace := newAutoExpiryTestService(t, repoLockRace, &autoChannelExpiryClient{}, now)
		drainWake(svcLockRace.autoLoginWake)
		lockHeld := make(chan struct{})
		releaseLock := make(chan struct{})
		holderDone := make(chan struct{})
		go func() {
			defer close(holderDone)
			_ = svcLockRace.WithAutoLoginSettingsLock(context.Background(), 77, func() error {
				close(lockHeld)
				<-releaseLock
				// Flip state to terminal needs_action while recovery waits on the lock.
				repoLockRace.mu.Lock()
				repoLockRace.autoStates[domain.AutoLoginChannelAppleAccount] = domain.AccountAutoLoginState{
					AccountID:      77,
					Channel:        domain.AutoLoginChannelAppleAccount,
					ConfigRevision: 1,
					Status:         "needs_action",
					LastErrorCode:  codeAutoLoginCredentials,
				}
				repoLockRace.mu.Unlock()
				return nil
			})
		}()
		<-lockHeld
		recoveryDone := make(chan struct{})
		go func() {
			defer close(recoveryDone)
			svcLockRace.DemandScheduledCreationRecovery(context.Background(), 77, domain.CreationChannelAvailability{AppleNative: false, AppleAccount: false, ICloudWeb: false})
		}()
		time.Sleep(20 * time.Millisecond)
		close(releaseLock)
		<-holderDone
		<-recoveryDone
		if st := repoLockRace.autoStates[domain.AutoLoginChannelAppleAccount]; st.DemandedAt != nil {
			t.Fatalf("state flipped to terminal needs_action before lock acquisition must not write DemandedAt, got %+v", st)
		}
		if drainWake(svcLockRace.autoLoginWake) {
			t.Fatal("state flipped to terminal needs_action before lock acquisition must not emit wake signal")
		}
	})

	t.Run("account_412_with_expired_web_fallback_does_not_corrupt_account_session", func(t *testing.T) {
		repo := makeBaseRepo()
		acctSess := apple.AccountSession{
			AppleID:         email,
			Region:          apple.RegionGlobal,
			SCNT:            "scnt-valid",
			APIKey:          "key-valid",
			AuthenticatedAt: prevAuth,
			RefreshedAt:     prevAuth,
			ExpiresAt:       now.Add(time.Hour),
		}
		repo.accountSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTestAccountSession(t, acctSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasAccountSess = true
		webSess := apple.Session{AppleID: email, DSID: "dsid-77", Region: apple.RegionGlobal}
		repo.webSession = domain.AppleWebSession{
			AccountID:       77,
			AppleID:         email,
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodePlainWebSession(t, webSess),
			LastValidatedAt: &prevAuth,
		}
		repo.hasWebSess = true
		deleteErr := errors.New("simulated web delete persistence error")
		repo.deleteWebSessErr = deleteErr

		client := &autoChannelExpiryClient{
			listAccountAliasesFn: func(_ context.Context, s apple.AccountSession) (apple.ListResult, apple.AccountSession, error) {
				return apple.ListResult{SelectedForwardTo: email}, s, nil
			},
			createAccountAliasFn: func(_ context.Context, s apple.AccountSession, _, _ string) (apple.Alias, apple.AccountSession, error) {
				return apple.Alias{}, s, &apple.Error{
					Op:         "create account alias",
					Kind:       apple.ErrCreationNotAllowed,
					StatusCode: 412,
					AccountFailure: &apple.AccountFailureDiagnostics{
						UpstreamStatus: 412,
						Evidence:       "account_creation_rejected",
					},
				}
			},
			validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) {
				return s, apple.ErrInvalidSession
			},
		}
		svc := newAutoExpiryTestService(t, repo, client, now)
		drainWake(svc.autoLoginWake)

		_, err := svc.CreateAutoAlias(context.Background(), 77)
		if err == nil {
			t.Fatal("expected error when apple_account returns 412 and web fallback is expired")
		}
		if !errors.Is(err, deleteErr) {
			t.Fatalf("expected web cleanup persistence error to be preserved, got %v", err)
		}
		// Crucial regression check: valid apple_account session must NOT be marked RefreshRejected or demanded.
		savedAcct, readErr := svc.readAccountManagementSession(context.Background(), 77)
		if readErr != nil || savedAcct == nil {
			t.Fatalf("read saved account session: err=%v sess=%+v", readErr, savedAcct)
		}
		if savedAcct.RefreshRejected {
			t.Fatal("apple_account returned 412 (non-auth); valid apple_account session must NOT be marked RefreshRejected")
		}
		if st, ok := repo.autoStates[domain.AutoLoginChannelAppleAccount]; ok && st.DemandedAt != nil {
			t.Fatalf("apple_account returned 412 (non-auth); must NOT demand apple_account relogin, got %+v", st)
		}
		// Meanwhile, expired icloud_web fallback MUST be demanded for relogin.
		webState, ok := repo.autoStates[domain.AutoLoginChannelICloudWeb]
		if !ok || webState.DemandedAt == nil || !webState.DemandedAt.Equal(now) {
			t.Fatalf("expected expired icloud_web fallback to demand icloud_web relogin, got %+v", webState)
		}
	})
}
