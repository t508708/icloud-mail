package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type trackC3Repo struct {
	mu                sync.Mutex
	accounts          map[int64]domain.Account
	nativeSessions    map[int64]domain.NativeSession
	accountSess       map[int64]domain.AppleWebSession
	webSess           map[int64]domain.AppleWebSession
	autoCfgs          map[int64]domain.AccountAutoLoginConfig
	autoStates        map[int64]map[string]domain.AccountAutoLoginState
	schedules         map[int64]domain.AliasCreationSchedule
	occupancy         map[int64]int
	demands           []store.AccountAutoLoginDemand
	dueWebIDs         []int64
	webQueryCalls     int
	dueAcctCalls      int
	onWebList         func(staleBefore time.Time, limit int, after int64)
	beforeAtomicWrite func()
	getWebCalls       int
	getWebErrHook     func(call int) error
}

func newTrackC3Repo() *trackC3Repo {
	return &trackC3Repo{
		accounts:       make(map[int64]domain.Account),
		nativeSessions: make(map[int64]domain.NativeSession),
		accountSess:    make(map[int64]domain.AppleWebSession),
		webSess:        make(map[int64]domain.AppleWebSession),
		autoCfgs:       make(map[int64]domain.AccountAutoLoginConfig),
		autoStates:     make(map[int64]map[string]domain.AccountAutoLoginState),
		schedules:      make(map[int64]domain.AliasCreationSchedule),
		occupancy:      make(map[int64]int),
	}
}

func (r *trackC3Repo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc, ok := r.accounts[id]; ok {
		return acc, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *trackC3Repo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.nativeSessions[id]; ok {
		return sess, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *trackC3Repo) GetAppleAccountSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row, ok := r.accountSess[id]; ok {
		return row, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *trackC3Repo) UpsertAppleAccountSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.accountSess[row.AccountID] = row
	return row, nil
}

func (r *trackC3Repo) DeleteAppleAccountSession(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.accountSess, id)
	return nil
}

func (r *trackC3Repo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getWebCalls++
	if r.getWebErrHook != nil {
		if err := r.getWebErrHook(r.getWebCalls); err != nil {
			return domain.AppleWebSession{}, err
		}
	}
	if row, ok := r.webSess[id]; ok {
		return row, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *trackC3Repo) UpsertAppleWebSession(_ context.Context, row domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.webSess[row.AccountID] = row
	return row, nil
}

func (r *trackC3Repo) DeleteAppleWebSession(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.webSess, id)
	return nil
}

func (r *trackC3Repo) SaveAppleWebSessionIfCurrent(_ context.Context, _ domain.Account, expected, next domain.AppleWebSession) (domain.AppleWebSession, error) {
	if r.beforeAtomicWrite != nil {
		r.beforeAtomicWrite()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.webSess[expected.AccountID]
	if !ok || !sameAppleSessionCheckpoint(cur, expected) {
		return domain.AppleWebSession{}, store.ErrNativeAccountChanged
	}
	r.webSess[next.AccountID] = next
	return next, nil
}

func (r *trackC3Repo) ExpireAppleWebSessionIfCurrent(_ context.Context, expected, next domain.AppleWebSession) (bool, error) {
	if r.beforeAtomicWrite != nil {
		r.beforeAtomicWrite()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.webSess[expected.AccountID]
	if !ok || !sameAppleSessionCheckpoint(cur, expected) {
		return false, nil
	}
	r.webSess[next.AccountID] = next
	return true, nil
}

func (r *trackC3Repo) DeleteAppleWebSessionIfCurrent(_ context.Context, expected domain.AppleWebSession) (bool, error) {
	if r.beforeAtomicWrite != nil {
		r.beforeAtomicWrite()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.webSess[expected.AccountID]
	if !ok || !sameAppleSessionCheckpoint(cur, expected) {
		return false, nil
	}
	delete(r.webSess, expected.AccountID)
	return true, nil
}

func (r *trackC3Repo) ImportAliases(context.Context, int64, []domain.AliasImportCandidate) (domain.AliasImportResult, error) {
	return domain.AliasImportResult{}, nil
}

func (r *trackC3Repo) GetAccountAutoLoginConfig(_ context.Context, id int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cfg, ok := r.autoCfgs[id]; ok {
		return cfg, nil
	}
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *trackC3Repo) ListEnabledAccountAutoLoginConfigs(context.Context) ([]domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.AccountAutoLoginConfig, 0, len(r.autoCfgs))
	for _, cfg := range r.autoCfgs {
		if cfg.Enabled {
			out = append(out, cfg)
		}
	}
	return out, nil
}

func (r *trackC3Repo) GetAccountAutoLoginState(_ context.Context, id int64, channel string) (domain.AccountAutoLoginState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if chMap, ok := r.autoStates[id]; ok {
		if st, exists := chMap[channel]; exists {
			return st, nil
		}
	}
	return domain.AccountAutoLoginState{}, store.ErrNotFound
}

func (r *trackC3Repo) SaveAccountAutoLoginState(_ context.Context, state domain.AccountAutoLoginState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.autoStates[state.AccountID] == nil {
		r.autoStates[state.AccountID] = make(map[string]domain.AccountAutoLoginState)
	}
	r.autoStates[state.AccountID][state.Channel] = state
	return nil
}

func (r *trackC3Repo) RequestAccountAutoLoginDemand(_ context.Context, id int64, revision int64, requests []store.AccountAutoLoginDemand, demandedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.demands = append(r.demands, requests...)
	if r.autoStates[id] == nil {
		r.autoStates[id] = make(map[string]domain.AccountAutoLoginState)
	}
	for _, req := range requests {
		st := req.Expected
		st.AccountID = id
		st.ConfigRevision = revision
		ts := demandedAt
		st.DemandedAt = &ts
		if req.ResetBackoff {
			st.Status = "idle"
			st.Failures = 0
			st.LastErrorCode = ""
			st.NextAttemptAt = nil
		}
		r.autoStates[id][st.Channel] = st
	}
	return nil
}

func (r *trackC3Repo) GetAliasCreationSchedule(_ context.Context, id int64) (domain.AliasCreationSchedule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sched, ok := r.schedules[id]; ok {
		return sched, nil
	}
	return domain.AliasCreationSchedule{}, store.ErrNotFound
}

func (r *trackC3Repo) CountAliasCreationOccupancy(_ context.Context, id int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.occupancy[id], nil
}

func (r *trackC3Repo) ListDueAppleAccountSessionIDs(context.Context, time.Time, int, int64) ([]int64, error) {
	r.mu.Lock()
	r.dueAcctCalls++
	r.mu.Unlock()
	return nil, nil
}

func (r *trackC3Repo) ListDueICloudWebKeepAliveIDs(_ context.Context, staleBefore time.Time, limit int, after int64) ([]int64, error) {
	r.mu.Lock()
	r.webQueryCalls++
	cb := r.onWebList
	all := append([]int64(nil), r.dueWebIDs...)
	r.mu.Unlock()
	if cb != nil {
		cb(staleBefore, limit, after)
	}
	out := make([]int64, 0, limit)
	for _, id := range all {
		if id > after {
			out = append(out, id)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

type trackC3NativeBackend struct {
	available   bool
	availErr    error
	directReady bool
	directErr   error
	omitted     bool
	version     string
}

func (b *trackC3NativeBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return b.available, b.availErr
}
func (b *trackC3NativeBackend) NativeHMEDirectReady(context.Context, int64) (bool, error) {
	return b.directReady, b.directErr
}
func (b *trackC3NativeBackend) NativeHMEOmitted(context.Context, int64) (bool, error) {
	return b.omitted, nil
}
func (b *trackC3NativeBackend) NativeHMESessionVersion(context.Context, int64) (string, error) {
	return b.version, nil
}
func (b *trackC3NativeBackend) NativeHMEList(context.Context, int64) (apple.ListResult, error) {
	return apple.ListResult{}, nil
}
func (b *trackC3NativeBackend) NativeHMEGenerate(context.Context, int64) (apple.Alias, error) {
	return apple.Alias{}, nil
}
func (b *trackC3Repo) GetActiveDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, store.ErrNotFound
}
func (b *trackC3NativeBackend) NativeHMEReserve(context.Context, int64, string, string, string) (apple.Alias, error) {
	return apple.Alias{}, nil
}
func (b *trackC3NativeBackend) NativeHMEUpdateMetadata(context.Context, int64, string, string, string) error {
	return nil
}
func (b *trackC3NativeBackend) NativeHMEDeactivate(context.Context, int64, string) error { return nil }
func (b *trackC3NativeBackend) NativeHMEReactivate(context.Context, int64, string) error { return nil }
func (b *trackC3NativeBackend) NativeHMEDelete(context.Context, int64, string) error     { return nil }
func (b *trackC3NativeBackend) NativeHMEUpdateForwardTo(context.Context, int64, string) error {
	return nil
}

type trackC3AntiBanGuard struct {
	frozen map[int64]bool
}

func (g *trackC3AntiBanGuard) IsPanicStopActive(context.Context) bool { return false }
func (g *trackC3AntiBanGuard) IsAccountRiskFrozen(_ context.Context, id int64) bool {
	return g.frozen[id]
}
func (g *trackC3AntiBanGuard) CheckAntiBanGuard(context.Context, domain.Account, bool) error {
	return nil
}
func (g *trackC3AntiBanGuard) RecordAccountRiskOutcome(context.Context, domain.Account, string, error) {
}

type trackC3AppleClient struct {
	stubAppleClient
	validateFn func(context.Context, apple.Session) (apple.Session, error)
	refreshFn  func(context.Context, apple.AccountSession) (apple.AccountSession, error)
}

func (c *trackC3AppleClient) Validate(ctx context.Context, s apple.Session) (apple.Session, error) {
	if c.validateFn != nil {
		return c.validateFn(ctx, s)
	}
	return s, nil
}

func (c *trackC3AppleClient) RefreshAccountSession(ctx context.Context, s apple.AccountSession) (apple.AccountSession, error) {
	if c.refreshFn != nil {
		return c.refreshFn(ctx, s)
	}
	return s, nil
}

func encodeTrackC3WebSession(t *testing.T, sess apple.Session) string {
	t.Helper()
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTrackCStandbyNativeAccountZeroExtraRequests(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	lastVal := now.Add(-10 * time.Hour)
	repo := newTrackC3Repo()
	repo.accounts[10] = domain.Account{
		ID:          10,
		Email:       "standby@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo.nativeSessions[10] = domain.NativeSession{AccountID: 10, Status: "authenticated"}
	repo.schedules[10] = domain.AliasCreationSchedule{AccountID: 10, Enabled: false}
	repo.webSess[10] = domain.AppleWebSession{
		AccountID:       10,
		AppleID:         "standby@icloud.com",
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "standby@icloud.com", Region: apple.RegionGlobal, DSID: "10", ValidatedAt: lastVal}),
		LastValidatedAt: &lastVal,
	}
	repo.autoCfgs[10] = domain.AccountAutoLoginConfig{
		AccountID:             10,
		Enabled:               true,
		Revision:              1,
		CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
		CredentialsCiphertext: "enc-cred",
	}

	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		WithTrustedDeviceCodeContext(func(ctx context.Context) context.Context { return ctx }),
		func(s *Service) {
			s.now = func() time.Time { return now }
			s.nativeHME = &trackC3NativeBackend{available: true, directReady: false, omitted: true, version: "v1"}
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	if active, err := svc.activeLegacyCreationWorkRequired(ctx, 10); err != nil || active {
		t.Fatalf("standby native activeLegacyCreationWorkRequired = (%v, %v), want (false, nil)", active, err)
	}
	for _, ch := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		if allowed, err := svc.backgroundRenewalAllowed(ctx, 10, ch); err != nil || allowed {
			t.Fatalf("standby native backgroundRenewalAllowed(%s) = (%v, %v), want (false, nil)", ch, allowed, err)
		}
		if enabled, err := svc.automaticWebChannelEnabled(ctx, repo.accounts[10], repo.autoCfgs[10], ch); err != nil || enabled {
			t.Fatalf("standby native automaticWebChannelEnabled(%s) = (%v, %v), want (false, nil)", ch, enabled, err)
		}
	}
	if due, err := svc.icloudWebKeepAliveDue(ctx, 10); err != nil || due {
		t.Fatalf("standby native icloudWebKeepAliveDue = (%v, %v), want (false, nil)", due, err)
	}
}

func TestTrackCActiveLegacyWorkAccountKeepAliveAndExpiryDemand(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	oldVal := now.Add(-7 * time.Hour)
	confirmedAt := now.Add(-10 * time.Minute)
	expiredAt := now.Add(-1 * time.Minute)

	acctSess := apple.AccountSession{
		AppleID:         "worker@icloud.com",
		Region:          apple.RegionGlobal,
		APIKey:          "key-1",
		SCNT:            "scnt-1",
		AuthenticatedAt: confirmedAt,
		RefreshedAt:     confirmedAt,
		ExpiresAt:       expiredAt,
	}
	webSess := apple.Session{
		AppleID:     "worker@icloud.com",
		Region:      apple.RegionGlobal,
		DSID:        "20",
		ValidatedAt: oldVal,
		Cookies:     []apple.PersistentCookie{{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "tok", Domain: ".icloud.com", Expires: now.Add(24 * time.Hour)}},
	}

	repo := newTrackC3Repo()
	repo.accounts[20] = domain.Account{
		ID:          20,
		Email:       "worker@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo.nativeSessions[20] = domain.NativeSession{AccountID: 20, Status: "authenticated"}
	repo.schedules[20] = domain.AliasCreationSchedule{AccountID: 20, Enabled: true}
	repo.occupancy[20] = 100
	repo.accountSess[20] = domain.AppleWebSession{
		AccountID:       20,
		AppleID:         "worker@icloud.com",
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTestAccountSession(t, acctSess),
		LastValidatedAt: &confirmedAt,
		UpdatedAt:       confirmedAt,
	}
	repo.webSess[20] = domain.AppleWebSession{
		AccountID:       20,
		AppleID:         "worker@icloud.com",
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTrackC3WebSession(t, webSess),
		LastValidatedAt: &oldVal,
		UpdatedAt:       oldVal,
	}
	repo.autoCfgs[20] = domain.AccountAutoLoginConfig{
		AccountID:             20,
		Enabled:               true,
		Revision:              1,
		CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
		CredentialsCiphertext: "enc-cred",
	}

	client := &trackC3AppleClient{
		validateFn: func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{StatusCode: 421, Kind: apple.ErrInvalidSession}
		},
		refreshFn: func(_ context.Context, s apple.AccountSession) (apple.AccountSession, error) {
			return s, &apple.Error{StatusCode: http.StatusUnauthorized, Kind: apple.ErrInvalidSession}
		},
	}

	svc, err := New(repo, plainSessionCipher{}, client, stubLocker{},
		WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
		WithTrustedDeviceCodeContext(func(ctx context.Context) context.Context { return ctx }),
		func(s *Service) {
			s.now = func() time.Time { return now }
			s.nativeHME = &trackC3NativeBackend{available: true, directReady: false, omitted: true, version: "v1"}
		},
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	if active, err := svc.activeLegacyCreationWorkRequired(ctx, 20); err != nil || !active {
		t.Fatalf("active worker activeLegacyCreationWorkRequired = (%v, %v), want (true, nil)", active, err)
	}
	for _, ch := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		if allowed, err := svc.backgroundRenewalAllowed(ctx, 20, ch); err != nil || !allowed {
			t.Fatalf("active worker backgroundRenewalAllowed(%s) = (%v, %v), want (true, nil)", ch, allowed, err)
		}
		if enabled, err := svc.automaticWebChannelEnabled(ctx, repo.accounts[20], repo.autoCfgs[20], ch); err != nil || !enabled {
			t.Fatalf("active worker automaticWebChannelEnabled(%s) = (%v, %v), want (true, nil)", ch, enabled, err)
		}
	}
	iv := svc.effectiveICloudWebKeepAliveInterval(ctx, repo.accounts[20], &oldVal)
	if iv < activeLegacyICloudWebKeepAliveBase || iv >= activeLegacyICloudWebKeepAliveBase+activeLegacyICloudWebKeepAliveJitter {
		t.Fatalf("effectiveICloudWebKeepAliveInterval = %v, want [6h, 7h)", iv)
	}
	if due, err := svc.icloudWebKeepAliveDue(ctx, 20); err != nil || !due {
		t.Fatalf("7h-old active worker icloudWebKeepAliveDue = (%v, %v), want (true, nil)", due, err)
	}

	// icloud_web 421 expiry immediately records demand and notifies auto-login.
	if err := svc.keepAliveICloudWebSession(ctx, 20, nil); err != nil {
		t.Fatalf("background keepAliveICloudWebSession unexpected err: %v", err)
	}
	webState, err := repo.GetAccountAutoLoginState(ctx, 20, domain.AutoLoginChannelICloudWeb)
	if err != nil || webState.DemandedAt == nil {
		t.Fatalf("expected icloud_web demand recorded on 421 expiry, got state=%+v err=%v", webState, err)
	}
	if events := svc.takeAutomaticLoginEvents(); len(events) == 0 {
		t.Fatal("expected NotifyAutomaticLogin event after icloud_web 421 expiry")
	}

	// apple_account 401/RefreshRejected immediately records demand and notifies auto-login after releasing lock.
	_, rejected, _ := svc.keepAliveAccountSessionAttempt(ctx, 20, true, nil)
	if !rejected {
		t.Fatal("expected RefreshRejected=true on 401")
	}
	acctState, err := repo.GetAccountAutoLoginState(ctx, 20, domain.AutoLoginChannelAppleAccount)
	if err != nil || acctState.DemandedAt == nil {
		t.Fatalf("expected apple_account demand recorded on RefreshRejected, got state=%+v err=%v", acctState, err)
	}
	if events := svc.takeAutomaticLoginEvents(); len(events) == 0 {
		t.Fatal("expected NotifyAutomaticLogin event after apple_account RefreshRejected")
	}

	// healStandbyWebAccount also demands unauthenticated channels for active legacy workers.
	repo.autoStates = make(map[int64]map[string]domain.AccountAutoLoginState)
	repo.deleteBothForHealTest(20)
	svc.healStandbyWebAccount(ctx, 20, nil)
	for _, ch := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		st, stErr := repo.GetAccountAutoLoginState(ctx, 20, ch)
		if stErr != nil || st.DemandedAt == nil {
			t.Fatalf("healStandbyWebAccount did not demand unauthenticated %s: st=%+v err=%v", ch, st, stErr)
		}
	}
	if events := svc.takeAutomaticLoginEvents(); len(events) == 0 {
		t.Fatal("expected NotifyAutomaticLogin event from healStandbyWebAccount")
	}
}

func (r *trackC3Repo) deleteBothForHealTest(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.accountSess, id)
	delete(r.webSess, id)
}

func TestTrackCNativeAuthErrorNeverWakesWeb(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	repo := newTrackC3Repo()
	repo.accounts[30] = domain.Account{
		ID:          30,
		Email:       "native401@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo.nativeSessions[30] = domain.NativeSession{AccountID: 30, Status: "authenticated"}
	repo.schedules[30] = domain.AliasCreationSchedule{AccountID: 30, Enabled: true}
	repo.occupancy[30] = 10

	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.nativeHME = &trackC3NativeBackend{
			available:   true,
			directReady: false,
			directErr:   &apple.Error{StatusCode: http.StatusUnauthorized, Kind: apple.ErrHMEAuthentication},
			omitted:     false,
			version:     "v1",
		}
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	active, err := svc.activeLegacyCreationWorkRequired(context.Background(), 30)
	if err != nil || active {
		t.Fatalf("native 401 error must keep activeLegacyCreationWorkRequired=false, got (%v, %v)", active, err)
	}
}

func TestTrackCFullCapacityAndRiskFrozenReturnFalse(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	repo := newTrackC3Repo()
	repo.accounts[40] = domain.Account{
		ID:          40,
		Email:       "full@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo.schedules[40] = domain.AliasCreationSchedule{AccountID: 40, Enabled: true}
	repo.occupancy[40] = domain.MaxEnabledAliasesPerAccount

	guard := &trackC3AntiBanGuard{frozen: map[int64]bool{}}
	svc, err := New(repo, plainSessionCipher{}, stubAppleClient{}, stubLocker{},
		WithAntiBanGuard(guard),
		func(s *Service) { s.now = func() time.Time { return now } },
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if active, err := svc.activeLegacyCreationWorkRequired(context.Background(), 40); err != nil || active {
		t.Fatalf("full capacity (%d) must return false, got (%v, %v)", domain.MaxEnabledAliasesPerAccount, active, err)
	}

	repo.occupancy[40] = domain.MaxEnabledAliasesPerAccount - 1
	guard.frozen[40] = true
	if active, err := svc.activeLegacyCreationWorkRequired(context.Background(), 40); err != nil || active {
		t.Fatalf("risk-frozen account must return false, got (%v, %v)", active, err)
	}

	guard.frozen[40] = false
	if active, err := svc.activeLegacyCreationWorkRequired(context.Background(), 40); err != nil || !active {
		t.Fatalf("unfrozen below-capacity account with nil nativeHME must return true, got (%v, %v)", active, err)
	}
}

func TestTrackCExplicitConnectProbesStaleICloudWebAndCASProtectsConcurrentSession(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	staleVal := now.Add(-7 * time.Hour)

	t.Run("stale_icloud_web_421_expired_and_queued_for_relogin", func(t *testing.T) {
		repo := newTrackC3Repo()
		repo.accounts[50] = domain.Account{
			ID:          50,
			Email:       "stale@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		}
		repo.nativeSessions[50] = domain.NativeSession{AccountID: 50, Status: "authenticated"}
		repo.webSess[50] = domain.AppleWebSession{
			AccountID:       50,
			AppleID:         "stale@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "stale@icloud.com", Region: apple.RegionGlobal, DSID: "50", ValidatedAt: staleVal, Cookies: []apple.PersistentCookie{{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "old", Domain: ".icloud.com", Expires: now.Add(24 * time.Hour)}}}),
			LastValidatedAt: &staleVal,
			UpdatedAt:       staleVal,
		}
		repo.autoCfgs[50] = domain.AccountAutoLoginConfig{
			AccountID:             50,
			Enabled:               true,
			Revision:              1,
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: "enc-cred",
		}

		var validateCalls atomic.Int32
		client := &trackC3AppleClient{
			validateFn: func(ctx context.Context, _ apple.Session) (apple.Session, error) {
				validateCalls.Add(1)
				if !netproxy.ManualEgress(ctx) {
					t.Error("expected probe to run with ManualEgress context")
				}
				return apple.Session{}, &apple.Error{StatusCode: 421, Kind: apple.ErrInvalidSession}
			},
		}
		cipher := stubAutoLoginCipher{
			creds: secure.AccountAutoLoginCredentials{
				Password:         "secret-pass",
				CodeSource:       domain.AutoLoginCodeSourceTrustedDeviceLocal,
				WebChannelPolicy: domain.AutoLoginWebChannelPolicyOnDemand,
			},
		}
		svc, err := New(repo, cipher, client, stubLocker{},
			WithLocalCodeCoordinator(readyLocalCodeCoordinator{}),
			WithTrustedDeviceCodeContext(func(ctx context.Context) context.Context { return ctx }),
			func(s *Service) {
				s.now = func() time.Time { return now }
				// Even if directReady reports true due to stale cached URL, omitted/bypassed must force native=false.
				s.nativeHME = &trackC3NativeBackend{available: true, directReady: true, omitted: true, version: "v1"}
			},
		)
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		// Verify readHMEConnection does not lie about AppleNative when bypassed.
		snap, err := svc.readHMEConnection(context.Background(), 50)
		if err != nil {
			t.Fatalf("readHMEConnection: %v", err)
		}
		if snap.info.Channels.AppleNative.Status == StatusAuthenticated {
			t.Fatalf("bypassed native HME must not report authenticated: %+v", snap.info)
		}

		// Short timeout so waitForExplicitHMEConnection exits promptly after demand is persisted.
		reqCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		_, _ = svc.RequestHMEConnection(reqCtx, 1, 50, domain.HMEIntentConnect)

		if validateCalls.Load() != 1 {
			t.Fatalf("expected 1 out-of-lock Validate probe, got %d", validateCalls.Load())
		}
		if _, exists := repo.webSess[50]; exists && repo.webSess[50].Authenticated {
			t.Fatalf("expected stale fake-live web session to be expired after 421, got %+v", repo.webSess[50])
		}
		queuedWeb := false
		for _, d := range repo.demands {
			if d.Expected.Channel == domain.AutoLoginChannelICloudWeb {
				queuedWeb = true
			}
		}
		if !queuedWeb {
			t.Fatalf("expected icloud_web to be queued for relogin after 421 probe, demands=%+v", repo.demands)
		}
	})

	t.Run("cas_protects_concurrently_written_new_session", func(t *testing.T) {
		repo := newTrackC3Repo()
		repo.accounts[51] = domain.Account{
			ID:          51,
			Email:       "cas@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeWebmail,
		}
		oldCipher := encodeTrackC3WebSession(t, apple.Session{AppleID: "cas@icloud.com", Region: apple.RegionGlobal, DSID: "51", ValidatedAt: staleVal, Cookies: []apple.PersistentCookie{{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "old", Domain: ".icloud.com", Expires: now.Add(24 * time.Hour)}}})
		newCipher := encodeTrackC3WebSession(t, apple.Session{AppleID: "cas@icloud.com", Region: apple.RegionGlobal, DSID: "51", ValidatedAt: now, Cookies: []apple.PersistentCookie{{Name: "X-APPLE-WEBAUTH-TOKEN", Value: "fresh", Domain: ".icloud.com", Expires: now.Add(48 * time.Hour)}}})
		repo.webSess[51] = domain.AppleWebSession{
			AccountID:       51,
			AppleID:         "cas@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      oldCipher,
			LastValidatedAt: &staleVal,
			UpdatedAt:       staleVal,
		}

		client := &trackC3AppleClient{
			validateFn: func(context.Context, apple.Session) (apple.Session, error) {
				// Simulate a concurrent fresh login landing before the stale 421 probe writes back.
				repo.mu.Lock()
				freshAt := now
				repo.webSess[51] = domain.AppleWebSession{
					AccountID:       51,
					AppleID:         "cas@icloud.com",
					Region:          string(apple.RegionGlobal),
					Authenticated:   true,
					Ciphertext:      newCipher,
					LastValidatedAt: &freshAt,
					UpdatedAt:       freshAt,
				}
				repo.mu.Unlock()
				return apple.Session{}, &apple.Error{StatusCode: 421, Kind: apple.ErrInvalidSession}
			},
		}
		svc, err := New(repo, trackC3ProxyCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		reqCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
		defer cancel()
		_, _ = svc.RequestHMEConnection(reqCtx, 1, 51, domain.HMEIntentConnect)

		repo.mu.Lock()
		got := repo.webSess[51]
		repo.mu.Unlock()
		if !got.Authenticated || got.Ciphertext != newCipher {
			t.Fatalf("CAS failed: concurrent fresh session was clobbered, got=%+v", got)
		}
	})
}

type trackC3ProxyCipher struct{ plainSessionCipher }

func (trackC3ProxyCipher) DecryptAccountProxyValue(_ int64, _ string, ciphertext string) (string, error) {
	return ciphertext, nil
}

func TestTrackCRunWebKeepAliveNoCursorStarvation(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	notDueWebmailAt := now.Add(-10 * time.Hour) // older than 6h SQL cutoff, newer than 36h webmail interval
	dueWorkerAt := now.Add(-8 * time.Hour)      // older than 6-7h active worker interval

	repo := newTrackC3Repo()
	// Put 130 non-due webmail accounts (across >2 pages of 64) ahead of 3 due active native workers.
	for id := int64(1); id <= 130; id++ {
		repo.accounts[id] = domain.Account{
			ID:          id,
			Email:       "wm@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeWebmail,
		}
		repo.webSess[id] = domain.AppleWebSession{
			AccountID:       id,
			AppleID:         "wm@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "wm@icloud.com", Region: apple.RegionGlobal, DSID: "1", ValidatedAt: notDueWebmailAt}),
			LastValidatedAt: &notDueWebmailAt,
			UpdatedAt:       notDueWebmailAt,
		}
		repo.dueWebIDs = append(repo.dueWebIDs, id)
	}
	for id := int64(131); id <= 133; id++ {
		repo.accounts[id] = domain.Account{
			ID:          id,
			Email:       "worker@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
			Proxy: &domain.AccountProxyConfig{
				Enabled:            true,
				AccountID:          id,
				EndpointCiphertext: "http://proxy-" + string(rune('a'+(id-131))) + ".local:8080",
			},
		}
		repo.nativeSessions[id] = domain.NativeSession{AccountID: id, Status: "authenticated"}
		repo.schedules[id] = domain.AliasCreationSchedule{AccountID: id, Enabled: true}
		repo.webSess[id] = domain.AppleWebSession{
			AccountID:       id,
			AppleID:         "worker@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "worker@icloud.com", Region: apple.RegionGlobal, DSID: strconv.FormatInt(id, 10), ValidatedAt: dueWorkerAt}),
			LastValidatedAt: &dueWorkerAt,
			UpdatedAt:       dueWorkerAt,
		}
		repo.dueWebIDs = append(repo.dueWebIDs, id)
	}

	var validatedMu sync.Mutex
	validatedDSIDs := make(map[string]bool)
	gate := make(chan struct{})
	twoStarted := make(chan struct{})
	thirdDone := make(chan struct{})
	var startedCount atomic.Int32
	var recordedLimit atomic.Int32

	repo.onWebList = func(_ time.Time, limit int, _ int64) {
		recordedLimit.Store(int32(limit))
	}

	client := &trackC3AppleClient{
		validateFn: func(ctx context.Context, s apple.Session) (apple.Session, error) {
			n := startedCount.Add(1)
			if n == 2 {
				close(twoStarted)
			}
			if n <= 2 {
				select {
				case <-gate:
				case <-ctx.Done():
					return s, ctx.Err()
				}
			}
			validatedMu.Lock()
			validatedDSIDs[s.DSID] = true
			validatedMu.Unlock()
			if n == 3 {
				close(thirdDone)
			}
			return s, nil
		},
	}

	svc, err := New(repo, trackC3ProxyCipher{}, client, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
		s.autoLoginWait = func(context.Context, time.Duration) error { return nil }
		s.nativeHME = &trackC3NativeBackend{available: true, directReady: false, omitted: true, version: "v1"}
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	ticks := make(chan time.Time, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.runAccountSessionRenewal(ctx, nil, ticks)
	}()

	// Tick 1: must scan past all 130 non-due webmail rows in a single tick,
	// start 131 & 132 (filling concurrency=2), and pause cursor before 133.
	ticks <- now
	select {
	case <-twoStarted:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for first 2 due workers past 130 skipped rows")
	}
	if got := recordedLimit.Load(); got != 64 {
		cancel()
		<-done
		t.Fatalf("runWebKeepAlive batchSize = %d, want 64", got)
	}

	// Release first 2 workers, wait briefly for semaphore drain, then send tick 2:
	// cursor must resume right at 133 without losing it.
	close(gate)
	time.Sleep(50 * time.Millisecond)
	ticks <- now.Add(time.Minute)
	select {
	case <-thirdDone:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		t.Fatal("timed out waiting for 3rd worker (133) on next tick; cursor was lost")
	}

	cancel()
	<-done

	validatedMu.Lock()
	defer validatedMu.Unlock()
	for _, want := range []string{"131", "132", "133"} {
		if !validatedDSIDs[want] {
			t.Fatalf("expected worker DSID %s to be validated, got %+v", want, validatedDSIDs)
		}
	}
}

func TestTrackCExplicitConnectPropagatesProbeFailures(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	staleAt := now.Add(-12 * time.Hour)
	freshAt := now.Add(-10 * time.Minute)

	makeSvc := func(t *testing.T, validateFn func(context.Context, apple.Session) (apple.Session, error)) (*Service, *trackC3Repo) {
		t.Helper()
		repo := newTrackC3Repo()
		repo.accounts[61] = domain.Account{
			ID:          61,
			Email:       "probe-err@icloud.com",
			Enabled:     true,
			MailboxType: domain.MailboxTypeICloud,
			ReceiveMode: domain.ReceiveModeNative,
		}
		repo.accountSess[61] = domain.AppleWebSession{
			AccountID:     61,
			AppleID:       "probe-err@icloud.com",
			Region:        string(apple.RegionGlobal),
			Authenticated: true,
			Ciphertext: encodeTrackC3WebSession(t, apple.Session{
				AppleID: "probe-err@icloud.com",
				Region:  apple.RegionGlobal,
				Account: &apple.AccountSession{
					AppleID:         "probe-err@icloud.com",
					Region:          apple.RegionGlobal,
					APIKey:          "k-61",
					SCNT:            "scnt-61",
					SessionID:       "sid-61",
					Cookies:         []apple.PersistentCookie{{Name: "myacinfo", Value: "v", Domain: "appleid.apple.com"}},
					AuthenticatedAt: freshAt,
					RefreshedAt:     freshAt,
				},
			}),
			LastValidatedAt: &freshAt,
			UpdatedAt:       freshAt,
		}
		repo.webSess[61] = domain.AppleWebSession{
			AccountID:       61,
			AppleID:         "probe-err@icloud.com",
			Region:          string(apple.RegionGlobal),
			Authenticated:   true,
			Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "probe-err@icloud.com", Region: apple.RegionGlobal, DSID: "6100", ValidatedAt: staleAt, HideMyEmailActive: true, PremiumMailSettingsURL: "https://p1-maildomainws.icloud.com"}),
			LastValidatedAt: &staleAt,
			UpdatedAt:       staleAt,
		}
		client := &trackC3AppleClient{validateFn: validateFn}
		svc, err := New(repo, trackC3ProxyCipher{}, client, stubLocker{}, func(s *Service) {
			s.now = func() time.Time { return now }
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return svc, repo
	}

	t.Run("terms_required_returns_action_required", func(t *testing.T) {
		svc, _ := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{Op: "validate", Kind: apple.ErrTermsRequired, StatusCode: http.StatusForbidden}
		})
		info, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, ErrHMEConnectionActionRequired) {
			t.Fatalf("expected ErrHMEConnectionActionRequired, got err=%v info=%+v", err, info)
		}
		if info.State != "action_required" {
			t.Fatalf("expected info.State=action_required, got %q (info=%+v)", info.State, info)
		}
		if info.RequiredAction == nil || info.RequiredAction.Code != "terms_update" {
			t.Fatalf("expected terms_update RequiredAction, got %+v", info.RequiredAction)
		}
	})

	t.Run("account_locked_not_misclassified_as_terms", func(t *testing.T) {
		svc, _ := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{Op: "validate", Kind: apple.ErrAccountLocked, StatusCode: http.StatusForbidden}
		})
		info, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, ErrAccountActionRequired) || Code(err) != CodeAccountLocked {
			t.Fatalf("expected CodeAccountLocked, got err=%v code=%q info=%+v", err, Code(err), info)
		}
		if info.RequiredAction != nil && info.RequiredAction.Code == "terms_update" {
			t.Fatalf("locked account must not be misclassified as terms_update: %+v", info)
		}
	})

	t.Run("account_repair_with_terms_kind_not_misclassified", func(t *testing.T) {
		svc, _ := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{
				Op:            "validate",
				Kind:          apple.ErrTermsRequired,
				StatusCode:    http.StatusForbidden,
				AccountAction: &apple.AccountActionDiagnostics{Reason: "account_repair"},
			}
		})
		info, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, ErrAccountActionRequired) || errors.Is(err, ErrHMEConnectionActionRequired) {
			t.Fatalf("expected raw ErrAccountActionRequired (not terms_update), got err=%v info=%+v", err, info)
		}
		if info.RequiredAction != nil && info.RequiredAction.Code == "terms_update" {
			t.Fatalf("account_repair must not be misclassified as terms_update: %+v", info)
		}
	})

	t.Run("transient_db_read_error_propagates_instead_of_skipping_probe", func(t *testing.T) {
		dbBoom := errors.New("transient db timeout")
		svc, repo := makeSvc(t, func(_ context.Context, s apple.Session) (apple.Session, error) {
			return s, nil
		})
		// readHMEConnection calls GetAppleWebSession twice (GetSession + direct read);
		// the 3rd call is the probe pre-check in requestHMEConnection.
		repo.getWebErrHook = func(call int) error {
			if call == 3 {
				return dbBoom
			}
			return nil
		}
		_, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, dbBoom) {
			t.Fatalf("expected transient db error to propagate, got %v", err)
		}
	})

	t.Run("phase3_db_read_error_after_expired_validate_not_swallowed_as_account_changed", func(t *testing.T) {
		dbBoom := errors.New("phase3 db timeout")
		svc, repo := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{Op: "validate", Kind: apple.ErrInvalidSession, StatusCode: http.StatusMisdirectedRequest}
		})
		// Calls 1-2: readHMEConnection; Call 3: requestHMEConnection probe pre-check;
		// Call 4: keepAlive Phase 1 loadSession; Call 5: keepAlive Phase 3 re-check before expire.
		repo.getWebErrHook = func(call int) error {
			if call == 5 {
				return dbBoom
			}
			return nil
		}
		_, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, dbBoom) {
			t.Fatalf("expected phase3 transient db error to propagate instead of ErrAccountChanged, got %v", err)
		}
		if errors.Is(err, ErrAccountChanged) {
			t.Fatalf("phase3 transient db error must not be wrapped as ErrAccountChanged: %v", err)
		}
	})

	t.Run("rate_limited_429_propagates_instead_of_200_ready", func(t *testing.T) {
		svc, _ := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, &apple.Error{Op: "validate", Kind: apple.ErrRateLimited, StatusCode: http.StatusTooManyRequests, RetryAfter: 45 * time.Second}
		})
		_, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if err == nil || Code(err) != CodeRateLimited {
			t.Fatalf("expected CodeRateLimited error, got %v", err)
		}
	})

	t.Run("timeout_propagates_instead_of_200_ready", func(t *testing.T) {
		svc, _ := makeSvc(t, func(context.Context, apple.Session) (apple.Session, error) {
			return apple.Session{}, context.DeadlineExceeded
		})
		_, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})

	t.Run("concurrent_update_does_not_fail_connect", func(t *testing.T) {
		var repo *trackC3Repo
		newCipher := encodeTrackC3WebSession(t, apple.Session{AppleID: "probe-err@icloud.com", Region: apple.RegionGlobal, DSID: "6100", ValidatedAt: freshAt, HideMyEmailActive: true, PremiumMailSettingsURL: "https://p1-maildomainws.icloud.com"})
		var svc *Service
		svc, repo = makeSvc(t, func(_ context.Context, s apple.Session) (apple.Session, error) {
			// Concurrent writer advances session before probe writeback.
			repo.mu.Lock()
			repo.webSess[61] = domain.AppleWebSession{
				AccountID:       61,
				AppleID:         "probe-err@icloud.com",
				Region:          string(apple.RegionGlobal),
				Authenticated:   true,
				Ciphertext:      newCipher,
				LastValidatedAt: &freshAt,
				UpdatedAt:       freshAt,
			}
			repo.mu.Unlock()
			return s, nil
		})
		info, err := svc.RequestHMEConnection(context.Background(), 1, 61, domain.HMEIntentConnect)
		if err != nil {
			t.Fatalf("expected nil error on concurrent fresh session, got %v", err)
		}
		if info.State != "ready" {
			t.Fatalf("expected ready state, got %+v", info)
		}
		repo.mu.Lock()
		gotCipher := repo.webSess[61].Ciphertext
		repo.mu.Unlock()
		if gotCipher != newCipher {
			t.Fatalf("concurrent fresh session was overwritten")
		}
	})
}

func TestTrackCKeepAliveAtomicCASPreventsConcurrentWebmailClobber(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	staleAt := now.Add(-48 * time.Hour)
	newAt := now.Add(-1 * time.Second)

	for _, tc := range []struct {
		name    string
		expired bool
	}{
		{name: "renew_cas_conflict_preserves_webmail_cursor", expired: false},
		{name: "expire_cas_conflict_preserves_webmail_session_and_no_demand", expired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTrackC3Repo()
			repo.accounts[62] = domain.Account{
				ID:          62,
				Email:       "cas@icloud.com",
				Enabled:     true,
				MailboxType: domain.MailboxTypeICloud,
				ReceiveMode: domain.ReceiveModeWebmail,
			}
			repo.autoCfgs[62] = domain.AccountAutoLoginConfig{
				AccountID: 62,
				Enabled:   true,
				Revision:  1,
			}
			repo.schedules[62] = domain.AliasCreationSchedule{
				AccountID: 62,
				Enabled:   true,
			}
			repo.autoStates[62] = map[string]domain.AccountAutoLoginState{
				domain.AutoLoginChannelICloudWeb: {
					AccountID: 62,
					Channel:   domain.AutoLoginChannelICloudWeb,
					Status:    "authenticated",
				},
			}
			oldCipher := encodeTrackC3WebSession(t, apple.Session{
				AppleID:       "cas@icloud.com",
				Region:        apple.RegionGlobal,
				DSID:          "6200",
				TrustToken:    "trust-old",
				ValidatedAt:   staleAt,
				WebMailCursor: &apple.WebMailCursor{ThreadID: "cursor-old"},
			})
			newCipher := encodeTrackC3WebSession(t, apple.Session{
				AppleID:       "cas@icloud.com",
				Region:        apple.RegionGlobal,
				DSID:          "6200",
				TrustToken:    "trust-new",
				ValidatedAt:   newAt,
				WebMailCursor: &apple.WebMailCursor{ThreadID: "cursor-new"},
			})
			repo.webSess[62] = domain.AppleWebSession{
				AccountID:       62,
				AppleID:         "cas@icloud.com",
				Region:          string(apple.RegionGlobal),
				Authenticated:   true,
				Ciphertext:      oldCipher,
				LastValidatedAt: &staleAt,
				UpdatedAt:       staleAt,
			}
			// Inject concurrent non-shared Webmail write AFTER WithAccountLock's pre-check
			// and right BEFORE the database-level atomic CAS SQL runs.
			injected := false
			var validateCalled, casAttempted atomic.Bool
			repo.beforeAtomicWrite = func() {
				casAttempted.Store(true)
				repo.mu.Lock()
				defer repo.mu.Unlock()
				if injected {
					return
				}
				injected = true
				repo.webSess[62] = domain.AppleWebSession{
					AccountID:       62,
					AppleID:         "cas@icloud.com",
					Region:          string(apple.RegionGlobal),
					Authenticated:   true,
					Ciphertext:      newCipher,
					LastValidatedAt: &newAt,
					UpdatedAt:       newAt,
				}
			}
			client := &trackC3AppleClient{
				validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) {
					validateCalled.Store(true)
					if tc.expired {
						return apple.Session{}, &apple.Error{Op: "validate", Kind: apple.ErrInvalidSession, StatusCode: http.StatusMisdirectedRequest}
					}
					return s, nil
				},
			}
			svc, err := New(repo, trackC3ProxyCipher{}, client, stubLocker{}, func(s *Service) {
				s.now = func() time.Time { return now }
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			err = svc.keepAliveICloudWebSession(context.Background(), 62, nil)
			if !validateCalled.Load() || !casAttempted.Load() {
				t.Fatalf("expected validate & atomic CAS to execute (validate=%v cas=%v, err=%v)", validateCalled.Load(), casAttempted.Load(), err)
			}
			if !errors.Is(err, ErrAccountChanged) {
				t.Fatalf("expected ErrAccountChanged on DB CAS race, got %v", err)
			}
			repo.mu.Lock()
			got := repo.webSess[62]
			demands := len(repo.demands)
			webState := repo.autoStates[62][domain.AutoLoginChannelICloudWeb]
			repo.mu.Unlock()
			if !got.Authenticated || got.Ciphertext != newCipher {
				t.Fatalf("concurrent Webmail session/cursor was clobbered: got=%+v", got)
			}
			if demands != 0 || webState.DemandedAt != nil {
				t.Fatalf("stale expire CAS conflict must not enqueue demand or stamp DemandedAt: demands=%d state=%+v", demands, webState)
			}
		})
	}
}

func TestTrackCKeepAliveDoesNotHoldOperationLockDuringValidate(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	staleAt := now.Add(-12 * time.Hour)
	repo := newTrackC3Repo()
	repo.accounts[63] = domain.Account{
		ID:          63,
		Email:       "nolock@icloud.com",
		Enabled:     true,
		MailboxType: domain.MailboxTypeICloud,
		ReceiveMode: domain.ReceiveModeNative,
	}
	repo.autoCfgs[63] = domain.AccountAutoLoginConfig{
		AccountID: 63,
		Enabled:   true,
		Revision:  1,
	}
	repo.webSess[63] = domain.AppleWebSession{
		AccountID:       63,
		AppleID:         "nolock@icloud.com",
		Region:          string(apple.RegionGlobal),
		Authenticated:   true,
		Ciphertext:      encodeTrackC3WebSession(t, apple.Session{AppleID: "nolock@icloud.com", Region: apple.RegionGlobal, DSID: "6300", ValidatedAt: staleAt}),
		LastValidatedAt: &staleAt,
		UpdatedAt:       staleAt,
	}

	validateEntered := make(chan struct{})
	releaseValidate := make(chan struct{})
	client := &trackC3AppleClient{
		validateFn: func(ctx context.Context, s apple.Session) (apple.Session, error) {
			close(validateEntered)
			select {
			case <-releaseValidate:
				return s, nil
			case <-ctx.Done():
				return s, ctx.Err()
			}
		},
	}
	svc, err := New(repo, trackC3ProxyCipher{}, client, stubLocker{}, func(s *Service) {
		s.now = func() time.Time { return now }
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	probeDone := make(chan error, 1)
	go func() {
		probeDone <- svc.keepAliveICloudWebSession(netproxy.WithManualEgress(context.Background()), 63, nil)
	}()

	select {
	case <-validateEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Validate to start")
	}

	// While Validate is blocked in network I/O, WithAutoLoginSettingsLock (same lock
	// used by DemandScheduledCreationRecovery) must succeed immediately without blocking.
	lockCtx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	lockErr := svc.WithAutoLoginSettingsLock(lockCtx, 63, func() error { return nil })
	if lockErr != nil {
		close(releaseValidate)
		t.Fatalf("WithAutoLoginSettingsLock blocked during keepAlive Validate: %v", lockErr)
	}

	close(releaseValidate)
	select {
	case err := <-probeDone:
		if err != nil {
			t.Fatalf("keepAliveICloudWebSession returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for keepAliveICloudWebSession to finish")
	}
}
