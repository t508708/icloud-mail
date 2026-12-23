package applefamily

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type storageTestTransport struct {
	server *httptest.Server
	base   http.RoundTripper
}

func (t storageTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	target, err := url.Parse(t.server.URL)
	if err != nil {
		return nil, err
	}
	clone := req.Clone(req.Context())
	clone.URL.Scheme = target.Scheme
	clone.URL.Host = target.Host
	clone.Host = req.URL.Host
	return t.base.RoundTrip(clone)
}

type autoJoinTestRepo struct {
	Repository
	mu          sync.Mutex
	account     domain.Account
	session     domain.NativeSession
	device      domain.NativeDevice
	snapshot    domain.FamilySnapshot
	generation  int64
	sessionHook func()
}

func (r *autoJoinTestRepo) GetAccount(_ context.Context, _ int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account, nil
}

func (r *autoJoinTestRepo) GetNativeSession(_ context.Context, _ int64) (domain.NativeSession, error) {
	r.mu.Lock()
	hook := r.sessionHook
	sess := r.session
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	if sess.AccountID == 0 {
		return domain.NativeSession{}, sql.ErrNoRows
	}
	return sess, nil
}

func (r *autoJoinTestRepo) GetNativeDevice(_ context.Context, _ int64) (domain.NativeDevice, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.device.AccountID == 0 {
		return domain.NativeDevice{}, sql.ErrNoRows
	}
	return r.device, nil
}

func (r *autoJoinTestRepo) GetFamilySnapshot(_ context.Context, _ int64) (domain.FamilySnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot, nil
}

func (r *autoJoinTestRepo) SaveFamilySnapshotForIdentity(_ context.Context, snap domain.FamilySnapshot, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot = snap
	return nil
}

func (r *autoJoinTestRepo) GetApplePlusSnapshotGeneration(_ context.Context, _ int64) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.generation, nil
}

func (r *autoJoinTestRepo) SaveFamilySnapshotForGeneration(_ context.Context, snap domain.FamilySnapshot, _ string, generation int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot = snap
	r.generation = generation
	return nil
}

func (r *autoJoinTestRepo) ListFamilyOverview(_ context.Context, _ string, _ string, _ int, _ int) ([]store.FamilyOverviewRow, int, error) {
	return nil, 0, nil
}

func (r *autoJoinTestRepo) GetAppleAPSDevice(_ context.Context, _ int64) (store.AppleAPSDevice, error) {
	return store.AppleAPSDevice{}, sql.ErrNoRows
}

func (r *autoJoinTestRepo) GetAppleStoreSession(_ context.Context, _ int64) (store.AppleStoreSession, error) {
	return store.AppleStoreSession{}, sql.ErrNoRows
}

func (r *autoJoinTestRepo) UpdateAccountRoleIfChanged(_ context.Context, _ int64, _ string) (bool, error) {
	return false, nil
}

func writeTestJSON(t *testing.T, w http.ResponseWriter, status int, payload map[string]any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Fatalf("encode json: %v", err)
	}
}

func newAutoJoinTestFixture(t *testing.T, handler http.HandlerFunc) (*Service, *familyConnection, *autoJoinTestRepo) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	account := domain.Account{
		ID:                   77,
		Email:                "member@example.com",
		AppleLoginID:         "member@example.com",
		Enabled:              true,
		MailboxConfigVersion: 1,
	}
	session := domain.NativeSession{
		AccountID:         account.ID,
		AppleID:           account.Email,
		Status:            "authenticated",
		SessionCiphertext: "session-cipher-1",
	}
	device := domain.NativeDevice{
		AccountID:        account.ID,
		DeviceCiphertext: "device-cipher-1",
	}
	repo := &autoJoinTestRepo{
		account: account,
		session: session,
		device:  device,
	}
	svc := &Service{
		repo: repo,
		now:  time.Now,
	}
	client := applenative.NewFamilyClient(storageTestTransport{server: srv, base: srv.Client().Transport}, 5*time.Second)
	conn := &familyConnection{
		account:          account,
		session:          session,
		deviceCiphertext: device.DeviceCiphertext,
		creds: applenative.FamilyCredentials{
			AppleID:      account.Email,
			DSID:         "200002",
			ADSID:        "001122-02-test-adsid",
			MMEAuthToken: "mme-token",
			ICloudToken:  "icloud-token",
			FamilyToken:  "family-token",
			DeviceID:     "DEVICE-UUID-2",
			AnisetteHeaders: map[string]string{
				"X-Apple-I-Country": "US",
				"X-Apple-I-Locale":  "en_US",
			},
		},
		client: client,
	}
	return svc, conn, repo
}

func testFamilyBag() map[string]any {
	return map[string]any{
		"urls": map[string]any{
			"getFamilyDetails":       "https://setup.icloud.com/setup/family/getFamilyDetails",
			"checkFamilyEligibility": "https://setup.icloud.com/setup/family/checkFamilyEligibility",
			"getFamilySubscriptions": "https://setup.icloud.com/setup/family/getFamilySubscriptions",
		},
	}
}

func testMemberDetails() map[string]any {
	return map[string]any{
		"is-member-of-family": true,
		"family-id":           "fam-77",
		"family-members": []any{
			map[string]any{
				"member-dsid":             "100001",
				"member-apple-id":         "org@example.com",
				"member-is-organizer":     true,
				"is-me":                   false,
				"member-is-child-account": false,
			},
			map[string]any{
				"member-dsid":             "200002",
				"member-apple-id":         "member@example.com",
				"member-is-organizer":     false,
				"is-me":                   true,
				"member-is-child-account": false,
			},
		},
	}
}

func TestAutoJoinTargetStorage_WaitsForMemberPropagationThenJoins(t *testing.T) {
	var detailsCalls atomic.Int32
	var joinCalls atomic.Int32
	var joined atomic.Bool

	svc, conn, _ := newAutoJoinTestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeTestJSON(t, w, http.StatusOK, testFamilyBag())
		case "/setup/family/getFamilyDetails":
			call := detailsCalls.Add(1)
			if call == 1 {
				writeTestJSON(t, w, http.StatusOK, map[string]any{"is-member-of-family": false})
				return
			}
			writeTestJSON(t, w, http.StatusOK, testMemberDetails())
		case "/setup/family/checkFamilyEligibility":
			writeTestJSON(t, w, http.StatusOK, map[string]any{"eligible": true})
		case "/setup/family/v2/macos/storage":
			isJoined := joined.Load()
			writeTestJSON(t, w, http.StatusOK, map[string]any{
				"isParticipatingInFamilyStorage": isJoined,
				"familyStorageAvailable":         isJoined,
				"isEnabled":                      isJoined,
				"storageInBytes":                 int64(applenative.Bytes50GB),
			})
		case "/setup/family/getFamilySubscriptions":
			writeTestJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		case "/setup/family/v2/macos/updateStorage":
			joinCalls.Add(1)
			joined.Store(true)
			writeTestJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})

	initial := FamilyStatus{
		Snapshot: &Snapshot{
			FamilySnapshot: &domain.FamilySnapshot{AccountID: 77, Member: false},
		},
	}
	got, err := svc.autoJoinTargetStorage(
		context.Background(),
		conn,
		initial,
		true,
		[]time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond},
		5*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("autoJoinTargetStorage failed: %v", err)
	}
	if !confirmedTargetStorage(got.Snapshot) {
		t.Fatalf("expected confirmed target storage, got %+v", got.Snapshot)
	}
	if joinCalls.Load() != 1 {
		t.Fatalf("expected 1 JoinSharedStorage call, got %d", joinCalls.Load())
	}
	if detailsCalls.Load() < 2 {
		t.Fatalf("expected at least 2 getFamilyDetails calls during propagation, got %d", detailsCalls.Load())
	}
}

func TestAutoJoinTargetStorage_WaitsForStorageAvailablePropagationThenJoins(t *testing.T) {
	var detailsCalls atomic.Int32
	var joinCalls atomic.Int32
	var joined atomic.Bool

	svc, conn, _ := newAutoJoinTestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeTestJSON(t, w, http.StatusOK, testFamilyBag())
		case "/setup/family/getFamilyDetails":
			detailsCalls.Add(1)
			writeTestJSON(t, w, http.StatusOK, testMemberDetails())
		case "/setup/family/v2/macos/storage":
			avail := detailsCalls.Load() >= 2
			isJoined := joined.Load()
			writeTestJSON(t, w, http.StatusOK, map[string]any{
				"isParticipatingInFamilyStorage": isJoined,
				"familyStorageAvailable":         avail,
				"isEnabled":                      isJoined,
				"storageInBytes":                 int64(applenative.Bytes50GB),
			})
		case "/setup/family/getFamilySubscriptions":
			writeTestJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		case "/setup/family/v2/macos/updateStorage":
			joinCalls.Add(1)
			joined.Store(true)
			writeTestJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})

	initial := FamilyStatus{
		Snapshot: &Snapshot{
			FamilySnapshot: &domain.FamilySnapshot{
				AccountID:            77,
				Member:               true,
				StorageKnown:         true,
				StorageAvailable:     false,
				StorageParticipating: false,
				StorageEnabled:       false,
			},
		},
	}
	got, err := svc.autoJoinTargetStorage(
		context.Background(),
		conn,
		initial,
		true,
		[]time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond},
		5*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("autoJoinTargetStorage failed: %v", err)
	}
	if !confirmedTargetStorage(got.Snapshot) {
		t.Fatalf("expected confirmed target storage, got %+v", got.Snapshot)
	}
	if joinCalls.Load() != 1 || detailsCalls.Load() < 2 {
		t.Fatalf("expected join=1 and details>=2, got join=%d details=%d", joinCalls.Load(), detailsCalls.Load())
	}
}

func TestAutoJoinTargetStorage_RetriesJoinAfterPreconditionError(t *testing.T) {
	var joinCalls atomic.Int32
	var joined atomic.Bool

	svc, conn, _ := newAutoJoinTestFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configurations/init":
			writeTestJSON(t, w, http.StatusOK, testFamilyBag())
		case "/setup/family/getFamilyDetails":
			writeTestJSON(t, w, http.StatusOK, testMemberDetails())
		case "/setup/family/v2/macos/storage":
			isJoined := joined.Load()
			writeTestJSON(t, w, http.StatusOK, map[string]any{
				"isParticipatingInFamilyStorage": isJoined,
				"familyStorageAvailable":         true,
				"isEnabled":                      isJoined,
				"storageInBytes":                 int64(applenative.Bytes50GB),
			})
		case "/setup/family/getFamilySubscriptions":
			writeTestJSON(t, w, http.StatusOK, map[string]any{"familySharedServices": []any{}})
		case "/setup/family/v2/macos/updateStorage":
			call := joinCalls.Add(1)
			if call == 1 {
				writeTestJSON(t, w, http.StatusBadRequest, map[string]any{
					"status":         1,
					"status-message": "action cannot be completed right now",
				})
				return
			}
			joined.Store(true)
			writeTestJSON(t, w, http.StatusOK, map[string]any{"status": 0})
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	})

	initial := FamilyStatus{
		Snapshot: &Snapshot{
			FamilySnapshot: &domain.FamilySnapshot{
				AccountID:            77,
				Member:               true,
				StorageKnown:         true,
				StorageAvailable:     true,
				StorageParticipating: false,
				StorageEnabled:       false,
			},
		},
	}
	got, err := svc.autoJoinTargetStorage(
		context.Background(),
		conn,
		initial,
		true,
		[]time.Duration{5 * time.Millisecond},
		5*time.Millisecond,
	)
	if err != nil {
		t.Fatalf("autoJoinTargetStorage retry failed: %v", err)
	}
	if !confirmedTargetStorage(got.Snapshot) {
		t.Fatalf("expected confirmed target storage after precondition retry, got %+v", got.Snapshot)
	}
	if joinCalls.Load() != 2 {
		t.Fatalf("expected 2 JoinSharedStorage calls, got %d", joinCalls.Load())
	}
}

func TestRefreshFamilyAccountAsync_GenerationGuardAndCloseWait(t *testing.T) {
	t.Run("runs after when generation unchanged and Close waits", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		afterCalled := make(chan struct{}, 1)
		var once sync.Once
		repo := &autoJoinTestRepo{
			account:    domain.Account{ID: 88, Email: "org@example.com", Enabled: true},
			generation: 5,
			sessionHook: func() {
				once.Do(func() {
					close(started)
					<-release
				})
			},
		}
		svc := &Service{
			repo:            repo,
			now:             time.Now,
			challenges:      make(map[int64]*nativeChallenge),
			addChallenges:   make(map[int64]*memberAddChallenge),
			storeChallenges: make(map[int64]*storeChallenge),
			forwardFlows:    make(map[int64]*forwardingFlow),
		}
		svc.refreshFamilyAccountAsync(context.Background(), 88, func(context.Context) {
			afterCalled <- struct{}{}
		})
		<-started

		closed := make(chan struct{})
		go func() {
			svc.Close()
			close(closed)
		}()
		select {
		case <-closed:
			t.Fatal("Close must wait for in-flight async family refresh")
		case <-time.After(30 * time.Millisecond):
		}
		close(release)
		select {
		case <-closed:
		case <-time.After(2 * time.Second):
			t.Fatal("Close did not finish after async refresh released")
		}
		select {
		case <-afterCalled:
		case <-time.After(1 * time.Second):
			t.Fatal("expected after callback to run when generation unchanged")
		}
	})

	t.Run("skips after when generation changed during refresh", func(t *testing.T) {
		var afterCalled atomic.Bool
		var once sync.Once
		repo := &autoJoinTestRepo{
			account:    domain.Account{ID: 89, Email: "org@example.com", Enabled: true},
			generation: 1,
		}
		hookHit := make(chan struct{})
		repo.sessionHook = func() {
			once.Do(func() {
				repo.mu.Lock()
				repo.generation = 2
				repo.mu.Unlock()
				close(hookHit)
			})
		}
		svc := &Service{
			repo:            repo,
			now:             time.Now,
			challenges:      make(map[int64]*nativeChallenge),
			addChallenges:   make(map[int64]*memberAddChallenge),
			storeChallenges: make(map[int64]*storeChallenge),
			forwardFlows:    make(map[int64]*forwardingFlow),
		}
		svc.refreshFamilyAccountAsync(context.Background(), 89, func(context.Context) {
			afterCalled.Store(true)
		})
		<-hookHit
		svc.Close()
		if afterCalled.Load() {
			t.Fatal("expected after callback to be skipped when generation changed")
		}
	})
}
