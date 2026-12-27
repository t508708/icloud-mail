package applefamily

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/config"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type liveDTestRepo struct {
	*fakeDeviceRepo
	mu                 sync.Mutex
	now                func() time.Time
	nextAccountID      int64
	sessions           map[int64]domain.NativeSession
	generations        map[int64]store.DeviceGeneration
	capabilitySessions map[int64][]store.CapabilitySession
	authChallenges     map[string]store.AuthChallenge
	autoLoginConfigs   map[int64]domain.AccountAutoLoginConfig
	sidecarNodes       map[int64]string
	auditLogs          []domain.AuditLog
	listChallengesErr  error

	sawGetAccountByEmailOnboardCtx atomic.Bool
}

var (
	_ deviceFirstRepository     = (*liveDTestRepo)(nil)
	_ challengeRepository       = (*liveDTestRepo)(nil)
	_ sidecarAffinityRepository = (*liveDTestRepo)(nil)
	_ readinessWebRepository    = (*liveDTestRepo)(nil)
)

func newLiveDTestRepo(now func() time.Time) *liveDTestRepo {
	return &liveDTestRepo{
		fakeDeviceRepo:     newFakeDeviceRepo(),
		now:                now,
		nextAccountID:      100,
		sessions:           make(map[int64]domain.NativeSession),
		generations:        make(map[int64]store.DeviceGeneration),
		capabilitySessions: make(map[int64][]store.CapabilitySession),
		authChallenges:     make(map[string]store.AuthChallenge),
		autoLoginConfigs:   make(map[int64]domain.AccountAutoLoginConfig),
		sidecarNodes:       make(map[int64]string),
	}
}

func (r *liveDTestRepo) CreateAccount(_ context.Context, acc domain.Account) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc.ID == 0 {
		r.nextAccountID++
		acc.ID = r.nextAccountID
	}
	r.fakeDeviceRepo.mu.Lock()
	r.fakeDeviceRepo.accounts[acc.ID] = acc
	r.fakeDeviceRepo.mu.Unlock()
	if acc.AutoLogin != nil {
		cfg := *acc.AutoLogin
		cfg.AccountID = acc.ID
		if cfg.Revision == 0 {
			cfg.Revision = 1
		}
		r.autoLoginConfigs[acc.ID] = cfg
	}
	return acc, nil
}

func (r *liveDTestRepo) DeleteAccount(_ context.Context, accountID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fakeDeviceRepo.mu.Lock()
	delete(r.fakeDeviceRepo.accounts, accountID)
	delete(r.fakeDeviceRepo.devices, accountID)
	delete(r.fakeDeviceRepo.aps, accountID)
	r.fakeDeviceRepo.mu.Unlock()
	delete(r.sessions, accountID)
	delete(r.generations, accountID)
	delete(r.autoLoginConfigs, accountID)
	return nil
}

func (r *liveDTestRepo) GetAccountByEmail(ctx context.Context, email string) (domain.Account, error) {
	if v, _ := ctx.Value(inDeviceOnboardContextKey{}).(bool); v {
		r.sawGetAccountByEmailOnboardCtx.Store(true)
	}
	r.fakeDeviceRepo.mu.Lock()
	defer r.fakeDeviceRepo.mu.Unlock()
	for _, acc := range r.fakeDeviceRepo.accounts {
		if strings.EqualFold(acc.Email, email) || strings.EqualFold(acc.AppleLoginID, email) {
			return acc, nil
		}
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *liveDTestRepo) GetNativeSession(_ context.Context, accountID int64) (domain.NativeSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[accountID]
	if !ok {
		return domain.NativeSession{}, store.ErrNotFound
	}
	return sess, nil
}

func (r *liveDTestRepo) SaveNativeSessionForAccount(_ context.Context, session domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[session.AccountID] = session
	return nil
}

func (r *liveDTestRepo) DeleteNativeSession(_ context.Context, accountID int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, accountID)
	return nil
}

func (r *liveDTestRepo) SaveAppleAPSDevice(_ context.Context, d store.AppleAPSDevice, _ string, _ int64) error {
	r.fakeDeviceRepo.mu.Lock()
	defer r.fakeDeviceRepo.mu.Unlock()
	r.fakeDeviceRepo.aps[d.AccountID] = d
	return nil
}

func (r *liveDTestRepo) UpdateAppleAPSConnection(_ context.Context, d store.AppleAPSDevice, _ string, _ string, _ int64) error {
	r.fakeDeviceRepo.mu.Lock()
	defer r.fakeDeviceRepo.mu.Unlock()
	if cur, ok := r.fakeDeviceRepo.aps[d.AccountID]; ok {
		cur.LastConnectedAt = d.LastConnectedAt
		cur.LastError = d.LastError
		r.fakeDeviceRepo.aps[d.AccountID] = cur
	}
	return nil
}

func (r *liveDTestRepo) UpdateAppleAPSRegistration(_ context.Context, accountID int64, deviceName string, registeredAt time.Time, expectedCiphertext string, _ bool, _ string, _ int64) error {
	r.fakeDeviceRepo.mu.Lock()
	defer r.fakeDeviceRepo.mu.Unlock()
	cur, ok := r.fakeDeviceRepo.aps[accountID]
	if !ok {
		return store.ErrNotFound
	}
	if expectedCiphertext != "" && cur.Ciphertext != expectedCiphertext {
		return store.ErrNativeAccountChanged
	}
	cur.DeviceRegistered = true
	if deviceName != "" {
		cur.DeviceName = deviceName
	}
	cur.LastRegisteredAt = &registeredAt
	r.fakeDeviceRepo.aps[accountID] = cur
	return nil
}

func (r *liveDTestRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	return domain.FamilySnapshot{}, sql.ErrNoRows
}

func (r *liveDTestRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *liveDTestRepo) GetAppleDeviceListSnapshot(_ context.Context, _ int64) (domain.AppleDeviceListSnapshot, error) {
	return domain.AppleDeviceListSnapshot{}, store.ErrNotFound
}

func (r *liveDTestRepo) SaveAppleDeviceListSnapshot(_ context.Context, _ domain.AppleDeviceListSnapshot, _ string, _ int64) error {
	return nil
}

func (r *liveDTestRepo) GetAccountAutoLoginConfig(_ context.Context, accountID int64) (domain.AccountAutoLoginConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg, ok := r.autoLoginConfigs[accountID]
	if !ok {
		return domain.AccountAutoLoginConfig{}, store.ErrNotFound
	}
	return cfg, nil
}

func (r *liveDTestRepo) UpdateAccountAutoLoginConfig(_ context.Context, cfg domain.AccountAutoLoginConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cfg.Revision++
	r.autoLoginConfigs[cfg.AccountID] = cfg
	return nil
}

func (r *liveDTestRepo) CreateDeviceGeneration(_ context.Context, gen store.DeviceGeneration) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen.ID == "" {
		gen.ID = fmt.Sprintf("gen-%d-%d", gen.AccountID, max(gen.GenerationNo, 1))
	}
	if gen.GenerationNo == 0 {
		gen.GenerationNo = 1
	}
	r.generations[gen.AccountID] = gen
	return gen, nil
}

func (r *liveDTestRepo) GetLatestDeviceGeneration(_ context.Context, accountID int64) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, ok := r.generations[accountID]
	if !ok {
		return store.DeviceGeneration{}, store.ErrNotFound
	}
	return gen, nil
}

func (r *liveDTestRepo) GetActiveDeviceGeneration(_ context.Context, accountID int64) (store.DeviceGeneration, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen, ok := r.generations[accountID]
	if !ok || gen.Status != "active" {
		return store.DeviceGeneration{}, store.ErrNotFound
	}
	return gen, nil
}

func (r *liveDTestRepo) ActivateDeviceGeneration(_ context.Context, gen store.DeviceGeneration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	gen.Status = "active"
	if gen.ActivatedAt.IsZero() {
		gen.ActivatedAt = r.now()
	}
	r.generations[gen.AccountID] = gen
	return nil
}

func (r *liveDTestRepo) ListCapabilitySessions(_ context.Context, accountID int64) ([]store.CapabilitySession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]store.CapabilitySession(nil), r.capabilitySessions[accountID]...), nil
}

func (r *liveDTestRepo) SaveCapabilitySession(_ context.Context, row store.CapabilitySession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.capabilitySessions[row.AccountID]
	for i := range rows {
		if rows[i].Capability == row.Capability {
			rows[i] = row
			r.capabilitySessions[row.AccountID] = rows
			return nil
		}
	}
	r.capabilitySessions[row.AccountID] = append(rows, row)
	return nil
}

func (r *liveDTestRepo) SaveAuthChallenge(_ context.Context, c store.AuthChallenge) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.Status == "" {
		c.Status = "pending"
	}
	r.authChallenges[c.ChallengeID] = c
	return nil
}

func (r *liveDTestRepo) GetAuthChallenge(_ context.Context, id string) (store.AuthChallenge, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.authChallenges[id]
	if !ok {
		return store.AuthChallenge{}, store.ErrNotFound
	}
	return c, nil
}

func (r *liveDTestRepo) UpdateAuthChallengeVerification(_ context.Context, source store.AuthChallenge, summary, channel string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.authChallenges[source.ChallengeID]
	if !ok {
		return store.ErrNotFound
	}
	c.SummaryJSON = summary
	c.Channel = channel
	r.authChallenges[source.ChallengeID] = c
	return nil
}

func (r *liveDTestRepo) ListAuthChallenges(_ context.Context, status string, accountID int64, purpose string, limit int) ([]store.AuthChallenge, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.listChallengesErr != nil {
		return nil, r.listChallengesErr
	}
	var out []store.AuthChallenge
	for _, c := range r.authChallenges {
		if status != "" && c.Status != status {
			continue
		}
		if accountID > 0 && c.AccountID != accountID {
			continue
		}
		if purpose != "" && c.Purpose != purpose {
			continue
		}
		out = append(out, c)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (r *liveDTestRepo) ResolveAuthChallenge(_ context.Context, id string, adminID int64, status string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.authChallenges[id]
	if !ok {
		return store.ErrNotFound
	}
	c.Status = status
	c.ResolverAdminID = adminID
	resolvedAt := r.now()
	c.ResolvedAt = resolvedAt
	r.authChallenges[id] = c
	return nil
}

func (r *liveDTestRepo) GetAppleWebSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *liveDTestRepo) GetAppleAccountSession(_ context.Context, _ int64) (domain.AppleWebSession, error) {
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *liveDTestRepo) AppendAuditLog(_ context.Context, row domain.AuditLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auditLogs = append(r.auditLogs, row)
	return nil
}

func (r *liveDTestRepo) GetAccountSidecarNode(_ context.Context, accountID int64) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.sidecarNodes[accountID]
	if !ok {
		return "", store.ErrNotFound
	}
	return node, nil
}

func (r *liveDTestRepo) BindAccountSidecarNode(_ context.Context, account domain.Account, node string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.sidecarNodes[account.ID]; ok && cur != "" {
		return cur, nil
	}
	r.sidecarNodes[account.ID] = node
	return node, nil
}

func (r *liveDTestRepo) CommitAccountSidecarNode(_ context.Context, lease store.AccountRuntimeLease, _ store.DeviceGeneration, node string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sidecarNodes[lease.AccountID] = node
	return nil
}

func (r *liveDTestRepo) CommitAccountSidecarNodeFrom(_ context.Context, lease store.AccountRuntimeLease, _ store.DeviceGeneration, _ string, node string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sidecarNodes[lease.AccountID] = node
	return nil
}

func (r *liveDTestRepo) snapshotAuditLogs() []domain.AuditLog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.AuditLog(nil), r.auditLogs...)
}

func newOnboardTestEnv(t *testing.T, now time.Time) (*Service, *liveDTestRepo, *secure.Cipher, *httptest.Server) {
	t.Helper()
	repo := newLiveDTestRepo(func() time.Time { return now })
	cipher := newW1CTestCipher(t)
	snapBytes := []byte("fake-sidecar-snapshot-archive")
	snapSum := sha256.Sum256(snapBytes)
	sidecarSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/headers"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"headers": map[string]string{
					"X-Apple-I-MD":   "otp-onboard-1",
					"X-Apple-I-MD-M": "mid-onboard-1",
				},
			})
		case strings.HasSuffix(r.URL.Path, "/snapshot"):
			profileKey := strings.TrimPrefix(r.URL.Path, "/v1/profiles/")
			profileKey = strings.TrimSuffix(profileKey, "/snapshot")
			if r.Method == http.MethodPut {
				var req applenative.SidecarSnapshot
				_ = json.NewDecoder(r.Body).Decode(&req)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"profile_key": req.ProfileKey,
					"sha256":      req.SHA256,
					"file_count":  req.FileCount,
					"restored":    true,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(applenative.SidecarSnapshot{
				ProfileKey:    profileKey,
				ArchiveTGZB64: base64.StdEncoding.EncodeToString(snapBytes),
				SHA256:        hex.EncodeToString(snapSum[:]),
				FileCount:     1,
				SizeBytes:     len(snapBytes),
			})
		case strings.HasSuffix(r.URL.Path, "/provision"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(sidecarSrv.Close)

	svc := New(repo, cipher, config.Config{
		DeviceSidecarURL: sidecarSrv.URL,
		NativeTimeout:    10 * time.Second,
	}, nil)
	svc.now = func() time.Time { return now }
	t.Cleanup(svc.Close)
	return svc, repo, cipher, sidecarSrv
}

func installMockAppleRoundTripper(t *testing.T, svc *Service, account domain.Account, rt http.RoundTripper) {
	t.Helper()
	trH2, err := svc.familyTransport(account)
	if err != nil {
		t.Fatalf("familyTransport: %v", err)
	}
	trH1, err := svc.familyTransportHTTP1(account)
	if err != nil {
		t.Fatalf("familyTransportHTTP1: %v", err)
	}
	svc.familyTransportMu.Lock()
	svc.familyAppleRTs[trH2] = rt
	svc.familyAppleRTs[trH1] = rt
	svc.familyTransportMu.Unlock()
}

type onboardCandidateFixture struct {
	account   domain.Account
	device    domain.NativeDevice
	identity  domain.NativeDeviceSecrets
	pushToken []byte
	gen       store.DeviceGeneration
}

func seedCandidateOnboardAccount(t *testing.T, ctx context.Context, repo *liveDTestRepo, cipher *secure.Cipher, now time.Time, email string, enableAutoLogin bool, apsRegistered bool) onboardCandidateFixture {
	t.Helper()
	acc := domain.Account{
		Name:         "Primary Test",
		AccountRole:  domain.AccountRolePrimary,
		Email:        email,
		AppleLoginID: email,
		ReceiveMode:  domain.ReceiveModeNone,
		MailboxType:  domain.MailboxTypeICloud,
		IMAPHost:     "imap.mail.me.com",
		IMAPPort:     993,
		Enabled:      true,
	}
	if enableAutoLogin {
		box, err := cipher.EncryptAccountAutoLogin(email, secure.AccountAutoLoginCredentials{
			Password:             "S3cretPass!",
			CodeSource:           domain.AutoLoginCodeSourceTrustedDeviceLocal,
			DeviceOnboardPending: true,
			WebChannelPolicy:     domain.AutoLoginWebChannelPolicyOnDemand,
		})
		if err != nil {
			t.Fatalf("EncryptAccountAutoLogin: %v", err)
		}
		acc.AutoLogin = &domain.AccountAutoLoginConfig{
			Enabled:               false,
			Region:                "global",
			CodeSource:            domain.AutoLoginCodeSourceTrustedDeviceLocal,
			CredentialsCiphertext: box,
		}
	}
	created, err := repo.CreateAccount(ctx, acc)
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	rawID := bytes.Repeat([]byte{0x5a}, 16)
	pushToken := bytes.Repeat([]byte{0x7c}, 32)
	idDigest := sha256.Sum256(rawID)
	deviceIDHash := hex.EncodeToString(idDigest[:8])
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  "C02ONBOARD01",
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
	}
	devCT, err := cipher.EncryptNativeDevice(created.ID, identity, email)
	if err != nil {
		t.Fatalf("EncryptNativeDevice: %v", err)
	}
	devRow := domain.NativeDevice{
		AccountID:        created.ID,
		Provider:         "sidecar_adi",
		DeviceIDHash:     deviceIDHash,
		DeviceCiphertext: devCT,
		Provisioned:      true,
		HasAPSCredential: true,
	}
	if err := repo.SaveNativeDeviceForAccount(ctx, devRow, email, 0); err != nil {
		t.Fatalf("SaveNativeDeviceForAccount: %v", err)
	}

	gen, err := repo.CreateDeviceGeneration(ctx, store.DeviceGeneration{
		AccountID:       created.ID,
		Status:          "candidate",
		ProfileRevision: 1,
		Provider:        "sidecar_adi",
		DeviceIDHash:    deviceIDHash,
		KeyID:           cipher.ActiveKeyID(),
	})
	if err != nil {
		t.Fatalf("CreateDeviceGeneration: %v", err)
	}

	certPEM, keyPEM := makeBatch2CertPEM(t, now.Add(-24*time.Hour), now.Add(30*24*time.Hour))
	apsCT, err := cipher.EncryptAppleAPS(created.ID, secure.AppleAPSSecrets{
		CertificatePEM: certPEM,
		PrivateKeyPEM:  keyPEM,
		PushTokenHex:   hex.EncodeToString(pushToken),
		MACAddress:     []byte{0x02, 0xaa, 0xbb, 0xcc, 0xdd, 0xee},
	})
	if err != nil {
		t.Fatalf("EncryptAppleAPS: %v", err)
	}
	apsRow := store.AppleAPSDevice{
		AccountID:        created.ID,
		Enabled:          true,
		DeviceName:       "MacBook Pro",
		CertNotAfter:     now.Add(30 * 24 * time.Hour),
		DeviceRegistered: apsRegistered,
		Ciphertext:       apsCT,
	}
	if err := repo.SaveAppleAPSDevice(ctx, apsRow, email, 0); err != nil {
		t.Fatalf("SaveAppleAPSDevice: %v", err)
	}

	return onboardCandidateFixture{
		account:   created,
		device:    devRow,
		identity:  identity,
		pushToken: pushToken,
		gen:       gen,
	}
}

func TestDeviceOnboardVerifyNo409RaceWithRegisteredAPSAndAutoLogin(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	runPath := func(t *testing.T, viaVerifyNativeCode bool) {
		t.Helper()
		ctx := context.Background()
		svc, repo, cipher, _ := newOnboardTestEnv(t, now)

		var notifiedAccount atomic.Int64
		svc.SetAutomaticLoginNotifier(func(accountID int64) {
			notifiedAccount.Store(accountID)
		})

		// 模拟 StartDeviceOnboard 已完成账号创建（EnableAutoLogin=true）+ candidate generation=1，
		// 且在登录期 RegisterDevice 已将 apple_aps_devices.device_registered 标记为 true。
		email := "onboard-d1@icloud.com"
		if viaVerifyNativeCode {
			email = "onboard-d1-native@icloud.com"
		}
		fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, email, true, true)

		okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>99887766</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-d1-token</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>` + email + `</string></dict></dict></dict></dict></dict></plist>`
		const okPlist = `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`

		var postdataCalls atomic.Int32
		rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/grandslam/GsService2/validate":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(okPlist)),
					Request:    r,
				}, nil
			case "/setup/iosbuddy/loginDelegates":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(okDelegatePlist)),
					Request:    r,
				}, nil
			case "/grandslam/GsService2/postdata":
				postdataCalls.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(strings.NewReader(okPlist)),
					Request:    r,
				}, nil
			case "/appleid/account/manage/security/devices/summary":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"manageDevices":{"devices":[{"id":"dev-d1","name":"MacBook Pro","currentDevice":true,"isTrustedDevice":true}]}}`)),
					Request:    r,
				}, nil
			default:
				t.Fatalf("unexpected upstream request: %s %s", r.Method, r.URL.String())
				return nil, nil
			}
		})
		installMockAppleRoundTripper(t, svc, fix.account, rt)

		tr, err := svc.familyTransport(fix.account)
		if err != nil {
			t.Fatalf("familyTransport: %v", err)
		}
		client := applenative.NewGSAClient(svc.familyHTTPTransport(tr), 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{
				"X-Apple-I-MD":    "otp-d1",
				"X-Apple-I-MD-M":  "mid-d1",
				"X-Mme-Device-Id": "device-d1",
			}, nil
		})
		t.Cleanup(client.Close)

		const adminID int64 = 7
		const challengeID = "ch-device-onboard-d1"
		ch := &nativeChallenge{
			id:            challengeID,
			adminID:       adminID,
			region:        "global",
			account:       fix.account,
			client:        client,
			transport:     svc.familyHTTPTransport(tr),
			onboarding:    true,
			method:        applenative.MethodTrustedDevice,
			sourceMissing: true,
			state: &applenative.GSALogin{
				ADSID:        "adsid-d1",
				PET:          "pet-d1",
				Continuation: "trustedDeviceSecondaryAuth",
				Tokens: map[string]string{
					applenative.TokenPET:         "pet-d1",
					applenative.TokenICloud:      "ic-d1",
					applenative.TokenFamily:      "fam-d1",
					applenative.TokenStorageBuy:  "buy-d1",
					applenative.TokenHeartbeat:   "hb-d1",
					applenative.TokenAppleIDAuth: "aid-d1",
				},
			},
			expiresAt: now.Add(10 * time.Minute),
		}
		if err := svc.keepChallenge(ch, false); err != nil {
			t.Fatalf("keepChallenge: %v", err)
		}
		if ch.activeGeneration != 0 || !ch.generationKnown {
			t.Fatalf("expected activeGeneration=0 generationKnown=true before verify, got gen=%d known=%v", ch.activeGeneration, ch.generationKnown)
		}
		if _, err := svc.RegisterSystemChallenge(ctx, challengeID, fix.account.ID, adminID, "device_onboard", applenative.MethodTrustedDevice, ch.expiresAt, "MacBook Pro"); err != nil {
			t.Fatalf("RegisterSystemChallenge: %v", err)
		}
		if err := svc.UpdateChallengeVerification(ctx, challengeID, adminID, ch.result()); err != nil {
			t.Fatalf("UpdateChallengeVerification: %v", err)
		}

		if viaVerifyNativeCode {
			authRes, err := svc.VerifyNativeCode(ctx, fix.account.ID, adminID, challengeID, "123456", nil, nil)
			if err != nil {
				t.Fatalf("VerifyNativeCode(device_onboard) must not fail with 409/ErrNativeAccountChanged: %v", err)
			}
			if authRes.Status != "authenticated" {
				t.Fatalf("VerifyNativeCode status=%q want authenticated", authRes.Status)
			}
		} else {
			res, err := svc.VerifyDeviceOnboard(ctx, fix.account.ID, adminID, challengeID, "123456", applenative.MethodTrustedDevice, 0)
			if err != nil {
				t.Fatalf("VerifyDeviceOnboard must not fail with 409/ErrNativeAccountChanged: %v", err)
			}
			if !res.AutoLoginActivated {
				t.Fatalf("expected DeviceOnboardResult.AutoLoginActivated=true, got false (result=%+v)", res)
			}
		}

		activeGen, err := repo.GetActiveDeviceGeneration(ctx, fix.account.ID)
		if err != nil {
			t.Fatalf("GetActiveDeviceGeneration: %v", err)
		}
		if activeGen.GenerationNo != 1 || activeGen.Status != "active" {
			t.Fatalf("expected generation_no=1 status=active, got %+v", activeGen)
		}

		challengeRow, err := repo.GetAuthChallenge(ctx, challengeID)
		if err != nil {
			t.Fatalf("GetAuthChallenge: %v", err)
		}
		if challengeRow.Status != "consumed" {
			t.Fatalf("expected challenge consumed, got %q", challengeRow.Status)
		}

		autoCfg, err := repo.GetAccountAutoLoginConfig(ctx, fix.account.ID)
		if err != nil {
			t.Fatalf("GetAccountAutoLoginConfig: %v", err)
		}
		if !autoCfg.Enabled {
			t.Fatalf("expected auto-login config enabled=true after onboard finish")
		}
		creds, err := cipher.DecryptAccountAutoLoginV2(fix.account.ID, fix.account.AppleLoginID, autoCfg.CredentialsCiphertext)
		if err != nil {
			t.Fatalf("DecryptAccountAutoLoginV2: %v", err)
		}
		if creds.DeviceOnboardPending {
			t.Fatalf("expected DeviceOnboardPending=false after promotion")
		}
		if notifiedAccount.Load() != fix.account.ID {
			t.Fatalf("expected automatic login notifier called for account %d, got %d", fix.account.ID, notifiedAccount.Load())
		}
		if postdataCalls.Load() < 1 {
			t.Fatalf("expected RegisterTrustedDevice postdata called during finishDeviceOnboardWithWarning")
		}
	}

	t.Run("verify_device_onboard_route", func(t *testing.T) {
		runPath(t, false)
	})
	t.Run("verify_native_code_onboard_route", func(t *testing.T) {
		runPath(t, true)
	})
	t.Run("finish_native_login_does_not_promote_candidate_during_onboarding", func(t *testing.T) {
		// 专门验证防线 2：即便 ctx 未携带 inDeviceOnboardContextKey 且内存/DB 无挑战，
		// 只要 ch.onboarding == true，finishNativeLogin 也绝不抢跑调用 promotePendingDeviceOnboardAutoLogin。
		ctx := context.Background()
		svc, repo, cipher, _ := newOnboardTestEnv(t, now)
		fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "finish-guard@icloud.com", true, true)

		okDelegatePlist := `<plist version="1.0"><dict><key>dsid</key><string>88776655</string><key>delegates</key><dict><key>com.apple.mobileme</key><dict><key>status</key><integer>0</integer><key>service-data</key><dict><key>tokens</key><dict><key>mmeAuthToken</key><string>mme-fg</string></dict><key>appleAccountInfo</key><dict><key>primaryEmail</key><string>finish-guard@icloud.com</string></dict></dict></dict></dict></dict></plist>`
		tr := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/setup/iosbuddy/loginDelegates" {
				t.Fatalf("unexpected request: %s", r.URL.Path)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okDelegatePlist)), Request: r}, nil
		})
		client := applenative.NewGSAClient(tr, 5*time.Second, func(context.Context) (map[string]string, error) {
			return map[string]string{"X-Apple-I-MD": "otp", "X-Apple-I-MD-M": "mid", "X-Mme-Device-Id": "dev"}, nil
		})
		t.Cleanup(client.Close)
		ch := &nativeChallenge{
			id:            "ch-finish-guard",
			adminID:       1,
			region:        "global",
			account:       fix.account,
			client:        client,
			transport:     tr,
			onboarding:    true,
			sourceMissing: true,
			state: &applenative.GSALogin{
				ADSID: "adsid-fg",
				PET:   "pet-fg",
				Tokens: map[string]string{
					applenative.TokenPET:         "pet-fg",
					applenative.TokenICloud:      "ic-fg",
					applenative.TokenFamily:      "fam-fg",
					applenative.TokenStorageBuy:  "buy-fg",
					applenative.TokenHeartbeat:   "hb-fg",
					applenative.TokenAppleIDAuth: "aid-fg",
				},
			},
			expiresAt: now.Add(10 * time.Minute),
		}
		if err := svc.keepChallenge(ch, false); err != nil {
			t.Fatalf("keepChallenge: %v", err)
		}
		res, err := svc.finishNativeLogin(ctx, ch)
		if err != nil || res.Status != "authenticated" {
			t.Fatalf("finishNativeLogin failed: res=%+v err=%v", res, err)
		}
		latest, err := repo.GetLatestDeviceGeneration(ctx, fix.account.ID)
		if err != nil || latest.Status != "candidate" {
			t.Fatalf("finishNativeLogin with ch.onboarding=true must not activate candidate early, got %+v err=%v", latest, err)
		}
		autoCfg, err := repo.GetAccountAutoLoginConfig(ctx, fix.account.ID)
		if err != nil || autoCfg.Enabled {
			t.Fatalf("finishNativeLogin with ch.onboarding=true must not promote auto-login early, got %+v err=%v", autoCfg, err)
		}
	})
}

func TestMigrateLegacyTrustedDeviceSkipsWhileDeviceOnboardChallengeActive(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, cipher, _ := newOnboardTestEnv(t, now)

	fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "migrate-guard@icloud.com", false, true)

	// 落盘 authenticated native session，使账号具备除活跃 onboarding 挑战外的一切迁移条件。
	sessCipher, err := cipher.EncryptNativeSession(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:         fix.account.AppleLoginID,
		ADSID:           "adsid-guard",
		DSID:            "123456",
		MMEAuthToken:    "mme-guard",
		GSTokens:        map[string]string{applenative.TokenHeartbeat: "hb-guard"},
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession: %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "authenticated",
		HasMMEToken:       true,
		SessionCiphertext: sessCipher,
		AuthenticatedAt:   &now,
		LastValidatedAt:   &now,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount: %v", err)
	}

	// 场景 1：仅内存存在活跃未过期的 device_onboard 挑战（无 DB challenge 行）→ 跳过迁移。
	svc.challengeMu.Lock()
	svc.challenges[fix.account.ID] = &nativeChallenge{
		id:         "mem-onboard-1",
		account:    fix.account,
		onboarding: true,
		expiresAt:  now.Add(5 * time.Minute),
	}
	svc.challengeMu.Unlock()

	migrated, err := svc.MigrateLegacyTrustedDevice(ctx, fix.account.ID)
	if err != nil || migrated {
		t.Fatalf("memory active device_onboard challenge must block migration: migrated=%v err=%v", migrated, err)
	}
	latest, err := repo.GetLatestDeviceGeneration(ctx, fix.account.ID)
	if err != nil || latest.Status != "candidate" {
		t.Fatalf("expected generation still candidate during memory challenge, got %+v err=%v", latest, err)
	}

	// 清理内存挑战，验证跨实例/DB 视图。
	svc.challengeMu.Lock()
	delete(svc.challenges, fix.account.ID)
	svc.challengeMu.Unlock()

	// 场景 2：内存无挑战，但 DB 存在未过期 pending device_onboard 挑战 → 跳过迁移。
	const dbChallengeID = "db-onboard-pending-1"
	if err := repo.SaveAuthChallenge(ctx, store.AuthChallenge{
		ChallengeID:      dbChallengeID,
		AccountID:        fix.account.ID,
		Purpose:          "device_onboard",
		Channel:          "trusted_device",
		Status:           "pending",
		DeviceGeneration: fix.gen.GenerationNo,
		InitiatorAdminID: 1,
		SummaryJSON:      `{"device_name":"MacBook Pro"}`,
		ExpiresAt:        now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("SaveAuthChallenge: %v", err)
	}

	migrated, err = svc.MigrateLegacyTrustedDevice(ctx, fix.account.ID)
	if err != nil || migrated {
		t.Fatalf("DB pending device_onboard challenge must block migration: migrated=%v err=%v", migrated, err)
	}
	latest, err = repo.GetLatestDeviceGeneration(ctx, fix.account.ID)
	if err != nil || latest.Status != "candidate" {
		t.Fatalf("expected generation still candidate during DB pending challenge, got %+v err=%v", latest, err)
	}

	// 场景 3：ListAuthChallenges 返回真实 DB 错误 → 必须返回错误，绝不吞错放行激活。
	dbErr := errors.New("postgres connection lost")
	repo.mu.Lock()
	repo.listChallengesErr = dbErr
	repo.mu.Unlock()
	migrated, err = svc.MigrateLegacyTrustedDevice(ctx, fix.account.ID)
	repo.mu.Lock()
	repo.listChallengesErr = nil
	repo.mu.Unlock()
	if migrated || !errors.Is(err, dbErr) {
		t.Fatalf("DB error from ListAuthChallenges must abort migration without promoting: migrated=%v err=%v", migrated, err)
	}
	latest, err = repo.GetLatestDeviceGeneration(ctx, fix.account.ID)
	if err != nil || latest.Status != "candidate" {
		t.Fatalf("expected generation still candidate after ListAuthChallenges error, got %+v err=%v", latest, err)
	}

	// 场景 4：device_onboard 挑战已 consumed 后，携带 inDeviceOnboardContextKey 仍跳过（防线 1），脱离后允许激活。
	if err := svc.ResolveSystemChallenge(ctx, fix.account.ID, dbChallengeID, "consumed"); err != nil {
		t.Fatalf("ResolveSystemChallenge: %v", err)
	}
	inOnboardCtx := context.WithValue(ctx, inDeviceOnboardContextKey{}, true)
	migrated, err = svc.MigrateLegacyTrustedDevice(inOnboardCtx, fix.account.ID)
	if err != nil || migrated {
		t.Fatalf("inDeviceOnboardContextKey must block migration: migrated=%v err=%v", migrated, err)
	}
	migrated, err = svc.MigrateLegacyTrustedDevice(ctx, fix.account.ID)
	if err != nil || !migrated {
		t.Fatalf("expected migration to succeed once challenge consumed: migrated=%v err=%v", migrated, err)
	}
	activeGen, err := repo.GetActiveDeviceGeneration(ctx, fix.account.ID)
	if err != nil || activeGen.Status != "active" || activeGen.GenerationNo != 1 {
		t.Fatalf("expected generation_no=1 active after migration, got %+v err=%v", activeGen, err)
	}
}

func TestStartDeviceOnboardInjectsOnboardContextAndResumesCleanly(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 30, 0, 0, time.UTC)
	ctx := context.Background()
	svc, repo, cipher, _ := newOnboardTestEnv(t, now)

	fix := seedCandidateOnboardAccount(t, ctx, repo, cipher, now, "resume-onboard@icloud.com", true, true)
	sessCipher, err := cipher.EncryptNativeSession(fix.account.ID, domain.NativeSessionSecrets{
		AppleID:         fix.account.AppleLoginID,
		ADSID:           "adsid-resume",
		DSID:            "334455",
		MMEAuthToken:    "mme-resume",
		GSTokens:        map[string]string{applenative.TokenHeartbeat: "hb-resume"},
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}, fix.account.AppleLoginID)
	if err != nil {
		t.Fatalf("EncryptNativeSession: %v", err)
	}
	if err := repo.SaveNativeSessionForAccount(ctx, domain.NativeSession{
		AccountID:         fix.account.ID,
		AccountEmail:      fix.account.Email,
		AppleID:           fix.account.AppleLoginID,
		Status:            "authenticated",
		HasMMEToken:       true,
		SessionCiphertext: sessCipher,
		AuthenticatedAt:   &now,
		LastValidatedAt:   &now,
	}, 0); err != nil {
		t.Fatalf("SaveNativeSessionForAccount: %v", err)
	}

	const okPlist = `<plist version="1.0"><dict><key>Response</key><dict><key>Status</key><dict><key>ec</key><integer>0</integer></dict></dict></dict></plist>`
	installMockAppleRoundTripper(t, svc, fix.account, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/grandslam/GsService2/postdata":
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(okPlist)), Request: r}, nil
		case "/appleid/account/manage/security/devices/summary":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"manageDevices":{"devices":[{"id":"dev-resume","name":"MacBook Pro","currentDevice":true,"isTrustedDevice":true}]}}`)),
				Request:    r,
			}, nil
		default:
			t.Fatalf("unexpected request: %s", r.URL.Path)
			return nil, nil
		}
	}))

	res, err := svc.StartDeviceOnboard(ctx, 1, DeviceOnboardInput{
		AccountRole:     domain.AccountRolePrimary,
		AppleLoginID:    fix.account.AppleLoginID,
		Password:        []byte("S3cretPass!"),
		DeviceName:      "MacBook Pro",
		Region:          "global",
		EnableAutoLogin: true,
	})
	if err != nil {
		t.Fatalf("StartDeviceOnboard(resume) failed: %v", err)
	}
	if !repo.sawGetAccountByEmailOnboardCtx.Load() {
		t.Fatalf("StartDeviceOnboard did not inject inDeviceOnboardContextKey at entry")
	}
	if !res.AutoLoginActivated {
		t.Fatalf("expected AutoLoginActivated=true after StartDeviceOnboard resume, got false")
	}
	activeGen, err := repo.GetActiveDeviceGeneration(ctx, fix.account.ID)
	if err != nil || activeGen.Status != "active" || activeGen.GenerationNo != 1 {
		t.Fatalf("expected generation_no=1 active after resume, got %+v err=%v", activeGen, err)
	}
}
