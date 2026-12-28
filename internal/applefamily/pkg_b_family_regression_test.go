package applefamily

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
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

type pkgBFakeRepo struct {
	Repository
	mu sync.Mutex

	accounts  map[int64]domain.Account
	sessions  map[int64]domain.NativeSession
	devices   map[int64]domain.NativeDevice
	snapshots map[int64]domain.FamilySnapshot
	invRows   []store.FamilyInvitation
	invCipher map[string]string

	consumeCalls  atomic.Int32
	releaseCalls  atomic.Int32
	acceptCalls   atomic.Int32
	saveInvCalls  atomic.Int32
	markAcceptErr error

	eventCalls atomic.Int32
	eventCh    chan domain.AccountAntiBanEvent

	// Optional hook invoked right before GetNativeSession returns during recovery so
	// tests can simulate a refreshed delegate session with updated core tokens.
	onGetNativeSession func(accountID int64)
}

func newPkgBFakeRepo() *pkgBFakeRepo {
	return &pkgBFakeRepo{
		accounts:  make(map[int64]domain.Account),
		sessions:  make(map[int64]domain.NativeSession),
		devices:   make(map[int64]domain.NativeDevice),
		snapshots: make(map[int64]domain.FamilySnapshot),
		invCipher: make(map[string]string),
		eventCh:   make(chan domain.AccountAntiBanEvent, 16),
	}
}

func (r *pkgBFakeRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if acc, ok := r.accounts[id]; ok {
		return acc, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) GetNativeSession(_ context.Context, id int64) (domain.NativeSession, error) {
	if r.onGetNativeSession != nil {
		r.onGetNativeSession(id)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if sess, ok := r.sessions[id]; ok {
		return sess, nil
	}
	return domain.NativeSession{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) SaveNativeSession(_ context.Context, sess domain.NativeSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[sess.AccountID] = sess
	return nil
}

func (r *pkgBFakeRepo) SaveNativeSessionForAccount(ctx context.Context, sess domain.NativeSession, _ int64) error {
	return r.SaveNativeSession(ctx, sess)
}

func (r *pkgBFakeRepo) DeleteNativeSession(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, id)
	return nil
}

func (r *pkgBFakeRepo) SaveNativeDeviceForAccount(_ context.Context, dev domain.NativeDevice, _ string, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.devices[dev.AccountID] = dev
	return nil
}

func (r *pkgBFakeRepo) ListFamilyOverview(_ context.Context, _, _ string, _, _ int) ([]store.FamilyOverviewRow, int, error) {
	return nil, 0, nil
}

func (r *pkgBFakeRepo) FamilyOverviewCounts(_ context.Context, _ time.Time) (store.FamilyOverviewCounts, error) {
	return store.FamilyOverviewCounts{}, nil
}

func (r *pkgBFakeRepo) GetNativeDevice(_ context.Context, id int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if dev, ok := r.devices[id]; ok {
		return dev, nil
	}
	return domain.NativeDevice{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) GetFamilySnapshot(_ context.Context, id int64) (domain.FamilySnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap, ok := r.snapshots[id]; ok {
		return snap, nil
	}
	return domain.FamilySnapshot{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) SaveFamilySnapshot(_ context.Context, snap domain.FamilySnapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshots[snap.AccountID] = snap
	return nil
}

func (r *pkgBFakeRepo) SaveFamilySnapshotForIdentity(_ context.Context, snap domain.FamilySnapshot, _ string) error {
	return r.SaveFamilySnapshot(context.Background(), snap)
}

func (r *pkgBFakeRepo) ListAccounts(_ context.Context) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		out = append(out, acc)
	}
	return out, nil
}

func (r *pkgBFakeRepo) GetAccountAutoLoginConfig(_ context.Context, _ int64) (domain.AccountAutoLoginConfig, error) {
	return domain.AccountAutoLoginConfig{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) GetActiveDeviceGeneration(_ context.Context, _ int64) (store.DeviceGeneration, error) {
	return store.DeviceGeneration{}, store.ErrNotFound
}

func (r *pkgBFakeRepo) CompareAndSwapNativeSessionForDevice(_ context.Context, _, _ string, _ int, _ int64, sess domain.NativeSession, _ int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[sess.AccountID] = sess
	return nil
}

func (r *pkgBFakeRepo) RecordAccountAntiBanEvent(_ context.Context, ev domain.AccountAntiBanEvent) error {
	r.eventCalls.Add(1)
	select {
	case r.eventCh <- ev:
	default:
	}
	return nil
}

func (r *pkgBFakeRepo) ExpireFamilyInvitations(_ context.Context, _ time.Time) error { return nil }

func (r *pkgBFakeRepo) ListPendingFamilyInvitations(_ context.Context, _, _ int64, _ time.Time) ([]store.FamilyInvitation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]store.FamilyInvitation(nil), r.invRows...), nil
}

func (r *pkgBFakeRepo) SaveFamilyInvitation(_ context.Context, inv store.FamilyInvitation, ciphertext string, _ time.Time) error {
	r.saveInvCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.invRows = append(r.invRows, inv)
	r.invCipher[inv.ID] = ciphertext
	return nil
}

func (r *pkgBFakeRepo) ConsumeFamilyInvitation(_ context.Context, id string, targetID, adminID int64, emailHash string, _ time.Time) (store.FamilyInvitation, string, error) {
	r.consumeCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, row := range r.invRows {
		if row.ID == id && row.TargetAccountID == targetID && row.OwnerAdminID == adminID && row.TargetEmailHash == emailHash {
			return row, r.invCipher[id], nil
		}
	}
	return store.FamilyInvitation{}, "", store.ErrNotFound
}

func (r *pkgBFakeRepo) MarkFamilyInvitationAccepted(_ context.Context, _ string) error {
	r.acceptCalls.Add(1)
	if r.markAcceptErr != nil {
		return r.markAcceptErr
	}
	return nil
}

func (r *pkgBFakeRepo) ReleaseFamilyInvitationClaim(_ context.Context, _ string, _, _ int64, _ string) error {
	r.releaseCalls.Add(1)
	return nil
}

func (r *pkgBFakeRepo) SetAccountFamilyStorageSource(_ context.Context, _ int64, _ string) error {
	return nil
}

type pkgBStaticHeaders struct {
	seq atomic.Int32
}

func (p *pkgBStaticHeaders) Headers(_ context.Context, _ int64, _ domain.NativeDeviceSecrets, _ http.RoundTripper) (map[string]string, error) {
	n := p.seq.Add(1)
	return map[string]string{
		"X-Apple-I-MD":       fmt.Sprintf("pkgb-otp-%d", n),
		"X-Apple-I-MD-M":     "pkgb-mid",
		"X-Apple-I-MD-RINFO": "17106176",
		"X-MMe-Client-Info":  "<MacBookPro15,1> <Mac OS X;15.3.2;24D81> <com.apple.akd/1.0>",
	}, nil
}

func pkgBSeedAccount(t *testing.T, repo *pkgBFakeRepo, cipher *secure.Cipher, id int64, email, dsid, mmeTok, famTok string, extraURLs map[string]string) {
	t.Helper()
	now := time.Now().UTC()
	acc := domain.Account{
		ID:           id,
		Email:        email,
		AppleLoginID: email,
		MailboxType:  domain.MailboxTypeICloud,
		Enabled:      true,
	}
	urls := map[string]string{}
	for k, v := range extraURLs {
		urls[k] = v
	}
	secrets := domain.NativeSessionSecrets{
		AppleID:         email,
		ADSID:           fmt.Sprintf("adsid-%d", id),
		DSID:            dsid,
		MMEAuthToken:    mmeTok,
		GSTokens:        map[string]string{applenative.TokenICloud: "ic-" + mmeTok, applenative.TokenFamily: famTok},
		ServiceDataURLs: urls,
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}
	sessCT, err := cipher.EncryptNativeSession(id, secrets, email)
	if err != nil {
		t.Fatalf("EncryptNativeSession(%d): %v", id, err)
	}
	rawID := make([]byte, 16)
	rawID[0] = byte(id)
	pushToken := make([]byte, 32)
	pushToken[0] = byte(id + 10)
	devCT, err := cipher.EncryptNativeDevice(id, domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString(rawID),
		SerialNumber:  fmt.Sprintf("C02PKGB%05d", id),
		APSTokenB64:   base64.StdEncoding.EncodeToString(pushToken),
	}, email)
	if err != nil {
		t.Fatalf("EncryptNativeDevice(%d): %v", id, err)
	}
	repo.mu.Lock()
	repo.accounts[id] = acc
	repo.sessions[id] = domain.NativeSession{
		AccountID:         id,
		AccountEmail:      email,
		AppleID:           email,
		Status:            "authenticated",
		HasMMEToken:       true,
		HasFamilyToken:    famTok != "",
		SessionCiphertext: sessCT,
		AuthenticatedAt:   &now,
		LastValidatedAt:   &now,
	}
	repo.devices[id] = domain.NativeDevice{
		AccountID:        id,
		Provider:         "remote_v3",
		Provisioned:      true,
		HasAPSCredential: true,
		DeviceCiphertext: devCT,
	}
	repo.mu.Unlock()
}

func pkgBRefreshSessionTokens(t *testing.T, repo *pkgBFakeRepo, cipher *secure.Cipher, id int64, email, dsid, newMME, newFam string, extraURLs map[string]string) {
	t.Helper()
	now := time.Now().UTC()
	urls := map[string]string{}
	for k, v := range extraURLs {
		urls[k] = v
	}
	secrets := domain.NativeSessionSecrets{
		AppleID:         email,
		ADSID:           fmt.Sprintf("adsid-%d", id),
		DSID:            dsid,
		MMEAuthToken:    newMME,
		GSTokens:        map[string]string{applenative.TokenICloud: "ic-" + newMME, applenative.TokenFamily: newFam},
		ServiceDataURLs: urls,
		AuthenticatedAt: now,
		UpdatedAt:       now,
	}
	sessCT, err := cipher.EncryptNativeSession(id, secrets, email)
	if err != nil {
		t.Fatalf("EncryptNativeSession refresh(%d): %v", id, err)
	}
	repo.mu.Lock()
	s := repo.sessions[id]
	s.SessionCiphertext = sessCT
	s.Status = "authenticated"
	s.HasMMEToken = true
	s.HasFamilyToken = newFam != ""
	repo.sessions[id] = s
	repo.mu.Unlock()
}

func pkgBHTTPResp(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func pkgBAttachRT(t *testing.T, svc *Service, acc domain.Account, fn func(*http.Request) (*http.Response, error)) {
	t.Helper()
	tr, err := svc.familyTransport(acc)
	if err != nil {
		t.Fatalf("familyTransport(%d): %v", acc.ID, err)
	}
	trH1, err := svc.familyTransportHTTP1(acc)
	if err != nil {
		t.Fatalf("familyTransportHTTP1(%d): %v", acc.ID, err)
	}
	svc.familyTransportMu.Lock()
	svc.familyAppleRTs[tr] = w1cRoundTripperFunc(fn)
	svc.familyAppleRTs[trH1] = w1cRoundTripperFunc(fn)
	svc.familyTransportMu.Unlock()
}

func TestPkgB_RunFamilyChangeTrackedReplayOnWrite401AndNoDoubleEvent(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	pkgBSeedAccount(t, repo, cipher, 10, "org@icloud.com", "100010", "old-mme", "old-fam", nil)

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	var createHits atomic.Int32
	var created atomic.Bool
	pkgBAttachRT(t, svc, repo.accounts[10], func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/configurations/init"):
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"createFamily":"https://setup.icloud.com/setup/mac/family/createFamily","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		case strings.HasSuffix(req.URL.Path, "/createFamily"):
			n := createHits.Add(1)
			if n == 1 {
				// Simulate concurrent/background session refresh before recovery checks GetNativeSession.
				pkgBRefreshSessionTokens(t, repo, cipher, 10, "org@icloud.com", "100010", "new-mme", "new-fam", nil)
				return pkgBHTTPResp(req, http.StatusUnauthorized, `{"status":1}`), nil
			}
			// Second attempt must carry refreshed token.
			wantFam := base64.StdEncoding.EncodeToString([]byte("100010:new-fam"))
			if got := req.Header.Get("X-Apple-Family-GS-Token"); got != wantFam {
				t.Errorf("replay X-Apple-Family-GS-Token=%q want %q", got, wantFam)
			}
			created.Store(true)
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
			if created.Load() {
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-10","organizer":"100010"},"family-members":[{"member-dsid":"100010","member-apple-id":"org@icloud.com","member-is-organizer":true,"is-me":true}]}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":false}`), nil
		default:
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		}
	})

	conn, err := svc.openFamily(context.Background(), 10)
	if err != nil {
		t.Fatalf("openFamily: %v", err)
	}
	defer conn.close()
	_, err = svc.runFamilyChangeTracked(context.Background(), conn, nil, "create_family_test", false, (*applenative.FamilyClient).CreateFamily)
	if err != nil {
		t.Fatalf("runFamilyChangeTracked should recover and replay once on write 401: %v", err)
	}
	if createHits.Load() != 2 {
		t.Fatalf("expected 2 createFamily requests (initial 401 + 1 replay), got %d", createHits.Load())
	}
	select {
	case <-repo.eventCh:
	case <-time.After(time.Second):
		t.Fatal("expected sensitive business event to be recorded")
	}
	time.Sleep(30 * time.Millisecond)
	if got := repo.eventCalls.Load(); got != 1 {
		t.Fatalf("RecordSensitiveBusinessEvent must NOT double-count on replay: got %d, want 1", got)
	}

	// Confirm read 401 after write succeeds MUST NOT replay write!
	var createHitsConfirm atomic.Int32
	var writeDoneConfirm atomic.Bool
	pkgBAttachRT(t, svc, repo.accounts[10], func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/configurations/init"):
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"createFamily":"https://setup.icloud.com/setup/mac/family/createFamily","getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		case strings.HasSuffix(req.URL.Path, "/createFamily"):
			createHitsConfirm.Add(1)
			writeDoneConfirm.Store(true)
			pkgBRefreshSessionTokens(t, repo, cipher, 10, "org@icloud.com", "100010", "new-mme-2", "new-fam-2", nil)
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
			if writeDoneConfirm.Load() {
				return pkgBHTTPResp(req, http.StatusUnauthorized, `{"status":1}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":false}`), nil
		default:
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		}
	})
	conn2, err := svc.openFamily(context.Background(), 10)
	if err != nil {
		t.Fatalf("openFamily2: %v", err)
	}
	defer conn2.close()
	if _, err := svc.runFamilyChangeTracked(context.Background(), conn2, nil, "create_confirm_401", false, (*applenative.FamilyClient).CreateFamily); err == nil {
		t.Fatal("expected confirm read 401 to fail")
	}
	if createHitsConfirm.Load() != 1 {
		t.Fatalf("post-write confirm read 401 MUST NOT replay write: createHits=%d want 1", createHitsConfirm.Load())
	}
}

func TestPkgB_CreateFamilyInvitationSecondHop401OnlyReplaysRegister(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	pkgBSeedAccount(t, repo, cipher, 20, "org20@icloud.com", "100020", "old-mme-20", "old-fam-20", nil)
	pkgBSeedAccount(t, repo, cipher, 21, "child21@icloud.com", "100021", "mme-21", "fam-21", nil)

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	var buildHits, registerHits atomic.Int32
	pkgBAttachRT(t, svc, repo.accounts[20], func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/configurations/init"):
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","checkFamilyMember":"https://setup.icloud.com/setup/mac/family/checkFamilyMember","buildInvite":"https://setup.icloud.com/setup/mac/family/buildInvite","registerInviteSent":"https://setup.icloud.com/setup/mac/family/registerInviteSent"}}`), nil
		case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-20","organizer":"100020"},"family-members":[{"member-dsid":"100020","member-apple-id":"org20@icloud.com","member-is-organizer":true,"is-me":true}]}`), nil
		case strings.HasSuffix(req.URL.Path, "/checkFamilyMember"):
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-valid-icloud-account":true,"terms-accepted":true,"eligible":true}`), nil
		case strings.HasSuffix(req.URL.Path, "/buildInvite"):
			buildHits.Add(1)
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"inviteCode":"SINGLE-BUILD-CODE-99"}`), nil
		case strings.HasSuffix(req.URL.Path, "/registerInviteSent"):
			n := registerHits.Add(1)
			if n == 1 {
				pkgBRefreshSessionTokens(t, repo, cipher, 20, "org20@icloud.com", "100020", "new-mme-20", "new-fam-20", nil)
				return pkgBHTTPResp(req, http.StatusUnauthorized, `{"status":1}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		default:
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		}
	})

	inv, err := svc.CreateFamilyInvitation(context.Background(), 20, 21, 1)
	if err != nil {
		t.Fatalf("CreateFamilyInvitation failed: %v", err)
	}
	if inv.ID == "" || repo.saveInvCalls.Load() != 1 {
		t.Fatalf("expected saved invitation, got inv=%+v saveCalls=%d", inv, repo.saveInvCalls.Load())
	}
	if buildHits.Load() != 1 {
		t.Fatalf("buildInvite MUST NOT be replayed when registerInviteSent returns 401: got %d, want 1", buildHits.Load())
	}
	if registerHits.Load() != 2 {
		t.Fatalf("expected registerInviteSent to replay once: got %d, want 2", registerHits.Load())
	}
	select {
	case <-repo.eventCh:
	case <-time.After(time.Second):
		t.Fatal("expected invite_member sensitive event")
	}
	time.Sleep(30 * time.Millisecond)
	if got := repo.eventCalls.Load(); got != 1 {
		t.Fatalf("invite_member sensitive event recorded %d times, want 1", got)
	}
}

func TestPkgB_AcceptFamilyInvitationWrite401DoesNotReconsumeCode(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	pkgBSeedAccount(t, repo, cipher, 30, "org30@icloud.com", "100030", "mme-30", "fam-30", nil)
	pkgBSeedAccount(t, repo, cipher, 31, "child31@icloud.com", "100031", "old-mme-31", "old-fam-31", nil)

	invID := "0123456789abcdef0123456789abcdef"
	emailHash := familyEmailDigest("child31@icloud.com")
	ct, err := cipher.EncryptFamilyInviteCodeV2(invID, 30, 31, 1, emailHash, "PLAIN-INVITE-31")
	if err != nil {
		t.Fatalf("EncryptFamilyInviteCodeV2: %v", err)
	}
	repo.invRows = []store.FamilyInvitation{{
		ID:                 invID,
		OwnerAdminID:       1,
		OrganizerAccountID: 30,
		TargetAccountID:    31,
		TargetEmail:        "child31@icloud.com",
		OrganizerEmail:     "org30@icloud.com",
		TargetEmailHash:    emailHash,
		Status:             "pending",
		CreatedAt:          now,
		ExpiresAt:          now.Add(15 * time.Minute),
	}}
	repo.invCipher[invID] = ct

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	var acceptHits atomic.Int32
	var seenCodes []string
	pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/configurations/init"):
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
		case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
			rawBody, _ := io.ReadAll(req.Body)
			seenCodes = append(seenCodes, string(rawBody))
			n := acceptHits.Add(1)
			if n == 1 {
				pkgBRefreshSessionTokens(t, repo, cipher, 31, "child31@icloud.com", "100031", "new-mme-31", "new-fam-31", nil)
				return pkgBHTTPResp(req, http.StatusUnauthorized, `{"status":1}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
			if acceptHits.Load() >= 2 {
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":false}`), nil
		default:
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
		}
	})
	pkgBAttachRT(t, svc, repo.accounts[30], func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/configurations/init") {
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		}
		return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":true},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":false}]}`), nil
	})

	if _, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID); err != nil {
		t.Fatalf("AcceptFamilyInvitation failed: %v", err)
	}
	if repo.consumeCalls.Load() != 1 {
		t.Fatalf("ConsumeFamilyInvitation must be called EXACTLY once (never burn invite on 401 replay): got %d", repo.consumeCalls.Load())
	}
	if acceptHits.Load() != 2 {
		t.Fatalf("expected 2 acceptFamilyInvitation HTTP calls (401 + 1 replay), got %d", acceptHits.Load())
	}
	if len(seenCodes) != 2 || !strings.Contains(seenCodes[0], "PLAIN-INVITE-31") || !strings.Contains(seenCodes[1], "PLAIN-INVITE-31") {
		t.Fatalf("expected both HTTP attempts to carry the same plaintext invite code, got %v", seenCodes)
	}
	if repo.acceptCalls.Load() != 1 || repo.releaseCalls.Load() != 0 {
		t.Fatalf("expected acceptCalls=1 releaseCalls=0, got accept=%d release=%d", repo.acceptCalls.Load(), repo.releaseCalls.Load())
	}
	select {
	case <-repo.eventCh:
	case <-time.After(time.Second):
		t.Fatal("expected accept_invitation sensitive event")
	}
	time.Sleep(30 * time.Millisecond)
	if got := repo.eventCalls.Load(); got != 1 {
		t.Fatalf("accept_invitation sensitive event recorded %d times, want 1", got)
	}
}

func TestPkgB_AcceptFamilyInvitationAmbiguousErrorClaimSafety(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()

	setupInvite := func(t *testing.T, invID string) (*pkgBFakeRepo, *Service) {
		t.Helper()
		repo := newPkgBFakeRepo()
		pkgBSeedAccount(t, repo, cipher, 30, "org30@icloud.com", "100030", "mme-30", "fam-30", nil)
		pkgBSeedAccount(t, repo, cipher, 31, "child31@icloud.com", "100031", "mme-31", "fam-31", nil)
		emailHash := familyEmailDigest("child31@icloud.com")
		ct, err := cipher.EncryptFamilyInviteCodeV2(invID, 30, 31, 1, emailHash, "PLAIN-INVITE-SAFE")
		if err != nil {
			t.Fatalf("EncryptFamilyInviteCodeV2: %v", err)
		}
		repo.invRows = []store.FamilyInvitation{{
			ID: invID, OwnerAdminID: 1, OrganizerAccountID: 30, TargetAccountID: 31,
			TargetEmail: "child31@icloud.com", OrganizerEmail: "org30@icloud.com",
			TargetEmailHash: emailHash, Status: "pending", CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
		}}
		repo.invCipher[invID] = ct
		svc := &Service{
			repo:        repo,
			cipher:      cipher,
			headers:     &pkgBStaticHeaders{},
			coordinator: newChallengeCoordinator(),
			cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
			now:         func() time.Time { return now },
		}
		t.Cleanup(svc.Close)
		return repo, svc
	}

	t.Run("unconfirmed_timeout_without_membership_keeps_claim_consumed", func(t *testing.T) {
		const invID = "11111111111111111111111111111111"
		repo, svc := setupInvite(t, invID)
		pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/configurations/init"):
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
			case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
				return pkgBHTTPResp(req, http.StatusInternalServerError, `{"status":1}`), nil
			default:
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":false}`), nil
			}
		})
		_, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID)
		if err == nil {
			t.Fatal("expected error on 500 unconfirmed accept")
		}
		if repo.releaseCalls.Load() != 0 {
			t.Fatalf("ambiguous write failure MUST NOT release consumed_at claim, got releaseCalls=%d", repo.releaseCalls.Load())
		}
		if repo.acceptCalls.Load() != 0 {
			t.Fatalf("unconfirmed membership must not mark accepted, got acceptCalls=%d", repo.acceptCalls.Load())
		}
	})

	t.Run("unconfirmed_500_confirmed_via_target_family_readback_marks_accepted", func(t *testing.T) {
		const invID = "22222222222222222222222222222222"
		repo, svc := setupInvite(t, invID)
		pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/configurations/init"):
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
			case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
				return pkgBHTTPResp(req, http.StatusInternalServerError, `{"status":1}`), nil
			case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			default:
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
			}
		})
		pkgBAttachRT(t, svc, repo.accounts[30], func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/configurations/init") {
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":true},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":false}]}`), nil
		})
		res, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID)
		if err != nil {
			t.Fatalf("expected target family readback confirmation to succeed, got %v", err)
		}
		if res.Snapshot == nil || !res.Snapshot.Member || repo.acceptCalls.Load() != 1 || repo.releaseCalls.Load() != 0 {
			t.Fatalf("unexpected recovery result: snap=%+v accept=%d release=%d", res.Snapshot, repo.acceptCalls.Load(), repo.releaseCalls.Load())
		}
	})

	t.Run("explicit_400_rejection_releases_claim", func(t *testing.T) {
		const invID = "33333333333333333333333333333333"
		repo, svc := setupInvite(t, invID)
		pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/configurations/init"):
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
			case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
				return pkgBHTTPResp(req, http.StatusBadRequest, `{"status":1,"status-message":"family is full"}`), nil
			default:
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":false}`), nil
			}
		})
		_, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID)
		if err == nil {
			t.Fatal("expected error on 400 rejection")
		}
		if repo.releaseCalls.Load() != 1 {
			t.Fatalf("explicit 400 rejection should release consumed_at claim, got releaseCalls=%d", repo.releaseCalls.Load())
		}
	})

	t.Run("confirmed_membership_mark_accepted_db_error_surfaces_and_keeps_claim", func(t *testing.T) {
		const invID = "44444444444444444444444444444444"
		repo, svc := setupInvite(t, invID)
		repo.markAcceptErr = errors.New("db mark accepted write failed")
		pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/configurations/init"):
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
			case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
				return pkgBHTTPResp(req, http.StatusInternalServerError, `{"status":1}`), nil
			case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			default:
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
			}
		})
		pkgBAttachRT(t, svc, repo.accounts[30], func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/configurations/init") {
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			}
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":true},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":false}]}`), nil
		})
		_, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID)
		if err == nil || !strings.Contains(err.Error(), "db mark accepted write failed") {
			t.Fatalf("expected mark accepted DB error to surface, got %v", err)
		}
		if repo.releaseCalls.Load() != 0 {
			t.Fatalf("must NOT release consumed_at claim when membership already confirmed, got releaseCalls=%d", repo.releaseCalls.Load())
		}
		if repo.acceptCalls.Load() != 2 {
			t.Fatalf("expected 1 initial attempt + 1 short retry on MarkFamilyInvitationAccepted, got %d", repo.acceptCalls.Load())
		}
	})

	t.Run("record_accepted_callback_db_error_retries_refreshes_organizer_and_keeps_claim", func(t *testing.T) {
		const invID = "55555555555555555555555555555555"
		repo, svc := setupInvite(t, invID)
		repo.markAcceptErr = errors.New("db mark accepted callback failed")
		var orgRefreshes atomic.Int32
		pkgBAttachRT(t, svc, repo.accounts[31], func(req *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(req.URL.Path, "/configurations/init"):
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails","acceptFamilyInvitation":"https://setup.icloud.com/setup/mac/family/acceptFamilyInvitation"}}`), nil
			case strings.HasSuffix(req.URL.Path, "/acceptFamilyInvitation"):
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
			case strings.HasSuffix(req.URL.Path, "/getFamilyDetails"):
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
			default:
				return pkgBHTTPResp(req, http.StatusOK, `{"status":0}`), nil
			}
		})
		pkgBAttachRT(t, svc, repo.accounts[30], func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/configurations/init") {
				return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
			}
			orgRefreshes.Add(1)
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-30","organizer":"100030"},"family-members":[{"member-dsid":"100030","member-apple-id":"org30@icloud.com","member-is-organizer":true,"is-me":true},{"member-dsid":"100031","member-apple-id":"child31@icloud.com","member-is-organizer":false,"is-me":false}]}`), nil
		})
		_, err := svc.AcceptFamilyInvitation(context.Background(), 31, 1, invID)
		if err == nil || !strings.Contains(err.Error(), "db mark accepted callback failed") {
			t.Fatalf("expected callback DB error to surface, got %v", err)
		}
		if repo.releaseCalls.Load() != 0 {
			t.Fatalf("must NOT release consumed_at claim after 200 accept + callback DB failure, got %d", repo.releaseCalls.Load())
		}
		if repo.acceptCalls.Load() != 2 {
			t.Fatalf("expected initial callback attempt + 100ms retry = 2 MarkFamilyInvitationAccepted calls, got %d", repo.acceptCalls.Load())
		}
		if orgRefreshes.Load() == 0 {
			t.Fatalf("expected organizer cache refresh even when MarkFamilyInvitationAccepted failed")
		}
	})
}

func TestPkgB_JoinFamilyOrganizerRespectsAutoJoinAndSurfacesFatalErrors(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	pkgBSeedAccount(t, repo, cipher, 40, "org40@icloud.com", "100040", "mme-40", "fam-40", nil)
	pkgBSeedAccount(t, repo, cipher, 41, "child41@icloud.com", "100041", "mme-41", "fam-41", nil)

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	// Organizer reports child41 is already in family.
	pkgBAttachRT(t, svc, repo.accounts[40], func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.HasSuffix(req.URL.Path, "/configurations/init"):
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		default:
			return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-40","organizer":"100040"},"family-members":[{"member-dsid":"100040","member-apple-id":"org40@icloud.com","member-is-organizer":true,"is-me":true},{"member-dsid":"100041","member-apple-id":"child41@icloud.com","member-is-organizer":false,"is-me":false}]}`), nil
		}
	})

	// 1) AutoJoinStorage=false -> must NOT invoke join/update storage mutation (POST)!
	var storageWriteHits atomic.Int32
	pkgBAttachRT(t, svc, repo.accounts[41], func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && (strings.Contains(req.URL.Path, "Storage") || strings.Contains(req.URL.Path, "storage") || strings.Contains(req.URL.Path, "SharedServices")) {
			storageWriteHits.Add(1)
		}
		if strings.HasSuffix(req.URL.Path, "/configurations/init") {
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		}
		return pkgBHTTPResp(req, http.StatusOK, `{"status":0,"is-member-of-family":true,"family":{"family-id":"fam-40","organizer":"100040"},"family-members":[{"member-dsid":"100040","member-apple-id":"org40@icloud.com","member-is-organizer":true,"is-me":false},{"member-dsid":"100041","member-apple-id":"child41@icloud.com","member-is-organizer":false,"is-me":true}]}`), nil
	})
	res, err := svc.JoinFamilyOrganizer(context.Background(), 41, 40, 1, nil, MemberAddOptions{AutoJoinStorage: false})
	if err != nil {
		t.Fatalf("JoinFamilyOrganizer(AutoJoinStorage=false) failed: %v", err)
	}
	if res.Status != "added" || storageWriteHits.Load() != 0 {
		t.Fatalf("AutoJoinStorage=false must not call storage write: res=%+v storageWriteHits=%d", res, storageWriteHits.Load())
	}

	// 2) AutoJoinStorage=true + HTTP 429 rate-limit -> MUST NOT swallow rate-limit error!
	pkgBAttachRT(t, svc, repo.accounts[41], func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/configurations/init") {
			return pkgBHTTPResp(req, http.StatusOK, `{"urls":{"getFamilyDetails":"https://setup.icloud.com/setup/mac/family/getFamilyDetails"}}`), nil
		}
		return pkgBHTTPResp(req, http.StatusTooManyRequests, `{}`), nil
	})
	_, err = svc.JoinFamilyOrganizer(context.Background(), 41, 40, 1, nil, MemberAddOptions{AutoJoinStorage: true})
	if !errors.Is(err, applenative.ErrRateLimited) {
		t.Fatalf("JoinFamilyOrganizer must surface rate-limit error instead of swallowing it, got %v", err)
	}
}

func TestPkgB_MemberAddAndDevicePersonaPartitionAndTimezoneOffset(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	repo := newPkgBFakeRepo()
	pkgBSeedAccount(t, repo, cipher, 50, "cn-global@icloud.com", "100050", "mme-50", "fam-50", map[string]string{
		"accountSettingsURL": "https://setup.icloud.com/setup/get_account_settings",
	})
	svc := &Service{
		repo:   repo,
		cipher: cipher,
		now:    func() time.Time { return now },
	}
	identity := domain.NativeDeviceSecrets{
		IdentifierB64: base64.StdEncoding.EncodeToString([]byte("0123456789abcdef")),
		SerialNumber:  "C02CNGL0B4L1",
	}

	// Authoritative global region with CN countryCode must force Partition=0 (overriding stale "1")
	// and preserveRemotePersona must populate X-Apple-I-TimeZone-Offset matching X-Apple-I-TimeZone.
	inHeaders := map[string]string{
		"X-Apple-Requested-Partition": "1",
		"X-Apple-I-Country":           "CN",
		"X-Mme-Client-Info":           "<MacBookPro15,1> <Mac OS X;15.3.2;24D81> <com.apple.akd/1.0>",
		"User-Agent":                  "akd/1.0 CFNetwork/1568.400.1 Darwin/24.3.0",
		"X-Apple-I-TimeZone":          "Asia/Shanghai",
	}
	out := svc.accountDeviceHeadersMode(context.Background(), 50, identity, inHeaders, true)
	if got := lookupHeader(out, "X-Apple-Requested-Partition"); got != "0" {
		t.Fatalf("authoritative global region with CN country must force Partition=0, got %q", got)
	}
	if got := lookupHeader(out, "X-Apple-I-TimeZone-Offset"); got != "28800" {
		t.Fatalf("preserveRemotePersona must compute X-Apple-I-TimeZone-Offset=28800 for Asia/Shanghai, got %q", got)
	}
	if nativeRegionIsCN("global", "CN") {
		t.Fatal("nativeRegionIsCN(global, CN) must be false")
	}
}

func TestPkgB_NativeHMEWriteReplayOnlyOn401Or421AndPerHopHeaders(t *testing.T) {
	cipher := newW1CTestCipher(t)
	now := time.Now().UTC()
	repo := newPkgBFakeRepo()
	extraURLs := map[string]string{
		"premiumMailSettingsURL": "https://p10-maildomainws.icloud.com",
	}
	pkgBSeedAccount(t, repo, cipher, 60, "hme60@icloud.com", "100060", "old-mme-60", "old-fam-60", extraURLs)

	svc := &Service{
		repo:        repo,
		cipher:      cipher,
		headers:     &pkgBStaticHeaders{},
		coordinator: newChallengeCoordinator(),
		cfg:         config.Config{NativeTimeout: 5 * time.Second, AnisetteServers: []string{"http://anisette.local"}},
		now:         func() time.Time { return now },
	}
	defer svc.Close()

	// 1) Generate receives 401 -> refreshes session and replays once with a fresh OTP -> succeeds.
	var genHits atomic.Int32
	var genOTPs []string
	pkgBAttachRT(t, svc, repo.accounts[60], func(req *http.Request) (*http.Response, error) {
		genOTPs = append(genOTPs, req.Header.Get("X-Apple-I-MD"))
		n := genHits.Add(1)
		if n == 1 {
			pkgBRefreshSessionTokens(t, repo, cipher, 60, "hme60@icloud.com", "100060", "new-mme-60-gen", "new-fam-60", extraURLs)
			return pkgBHTTPResp(req, http.StatusUnauthorized, `{}`), nil
		}
		return pkgBHTTPResp(req, http.StatusOK, `{"success":true,"result":{"hme":"fresh.alias@icloud.com"}}`), nil
	})
	alias, err := svc.NativeHMEGenerate(context.Background(), 60)
	if err != nil || alias.HME != "fresh.alias@icloud.com" {
		t.Fatalf("NativeHMEGenerate 401 replay failed: alias=%+v err=%v", alias, err)
	}
	if genHits.Load() != 2 || len(genOTPs) != 2 || genOTPs[0] == genOTPs[1] {
		t.Fatalf("expected 2 attempts with distinct OTPs, hits=%d otps=%v", genHits.Load(), genOTPs)
	}

	// 2) Reserve receives 421 -> refreshes session and replays once -> succeeds.
	var resHits atomic.Int32
	pkgBAttachRT(t, svc, repo.accounts[60], func(req *http.Request) (*http.Response, error) {
		n := resHits.Add(1)
		if n == 1 {
			pkgBRefreshSessionTokens(t, repo, cipher, 60, "hme60@icloud.com", "100060", "new-mme-60-res", "new-fam-60", extraURLs)
			return pkgBHTTPResp(req, http.StatusMisdirectedRequest, `{}`), nil
		}
		return pkgBHTTPResp(req, http.StatusOK, `{"success":true,"result":{"hme":{"anonymousId":"id-1","hme":"fresh.alias@icloud.com","label":"lbl","note":"note","isActive":true}}}`), nil
	})
	reserved, err := svc.NativeHMEReserve(context.Background(), 60, "fresh.alias@icloud.com", "lbl", "note")
	if err != nil || reserved.HME != "fresh.alias@icloud.com" {
		t.Fatalf("NativeHMEReserve 421 replay failed: alias=%+v err=%v", reserved, err)
	}
	if resHits.Load() != 2 {
		t.Fatalf("expected 2 reserve attempts on HTTP 421, got %d", resHits.Load())
	}

	// 3) 403 / 500 / network error must NEVER replay even when refreshed credentials exist.
	for _, tc := range []struct {
		name   string
		status int
		netErr bool
	}{
		{"http_403", http.StatusForbidden, false},
		{"http_500", http.StatusInternalServerError, false},
		{"net_err", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			pkgBAttachRT(t, svc, repo.accounts[60], func(req *http.Request) (*http.Response, error) {
				hits.Add(1)
				pkgBRefreshSessionTokens(t, repo, cipher, 60, "hme60@icloud.com", "100060", "new-mme-"+tc.name, "new-fam-60", extraURLs)
				if tc.netErr {
					return nil, errors.New("dial tcp timeout")
				}
				return pkgBHTTPResp(req, tc.status, `{"success":false,"error":{"errorMessage":"failed"}}`), nil
			})
			if _, err := svc.NativeHMEGenerate(context.Background(), 60); err == nil {
				t.Fatalf("%s: expected error", tc.name)
			}
			if hits.Load() != 1 {
				t.Fatalf("%s: NativeHMEGenerate must NOT replay, got %d hits", tc.name, hits.Load())
			}
		})
	}
}
