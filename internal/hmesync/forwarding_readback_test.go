package hmesync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type fakeForwardingRepo struct {
	Repository
	account  domain.Account
	session  domain.AppleWebSession
	snapshot store.HMEForwardingSnapshot
	hasSnap  bool
	saves    int
}

func (r *fakeForwardingRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) GetAppleWebSession(_ context.Context, id int64) (domain.AppleWebSession, error) {
	if r.session.AccountID == id {
		return r.session, nil
	}
	return domain.AppleWebSession{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) UpsertAppleWebSession(_ context.Context, rec domain.AppleWebSession) (domain.AppleWebSession, error) {
	r.session = rec
	return rec, nil
}

func (r *fakeForwardingRepo) DeleteAppleWebSession(_ context.Context, id int64) error {
	if r.session.AccountID == id {
		r.session = domain.AppleWebSession{}
	}
	return nil
}

func (r *fakeForwardingRepo) GetHMEForwardingSnapshot(_ context.Context, accountID int64, digest string) (store.HMEForwardingSnapshot, error) {
	if r.hasSnap && r.snapshot.AccountID == accountID && r.snapshot.IdentityDigest == digest {
		return r.snapshot, nil
	}
	return store.HMEForwardingSnapshot{}, store.ErrNotFound
}

func (r *fakeForwardingRepo) SaveHMEForwardingSnapshot(_ context.Context, snap store.HMEForwardingSnapshot) error {
	r.snapshot = snap
	r.hasSnap = true
	r.saves++
	return nil
}

type plainSessionCipher struct{}

func (plainSessionCipher) EncryptAppleSession(raw string) (string, error) { return "as1." + raw, nil }
func (plainSessionCipher) DecryptAppleSession(raw string) (string, error) {
	if len(raw) >= 4 && raw[:4] == "as1." {
		return raw[4:], nil
	}
	return raw, nil
}
func (plainSessionCipher) EncryptAppleSessionForAccount(_ int64, _, _, raw string) (string, error) {
	return raw, nil
}
func (plainSessionCipher) DecryptAppleSessionForAccount(_ int64, _, _, raw string) (string, error) {
	return raw, nil
}

type fakeForwardingWebClient struct {
	AppleClient
	listFn     func(context.Context, apple.Session) (apple.ListResult, apple.Session, error)
	validateFn func(context.Context, apple.Session) (apple.Session, error)
	updateFn   func(context.Context, apple.Session, string) (apple.Session, error)
}

func (c *fakeForwardingWebClient) ListAliases(ctx context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
	return c.listFn(ctx, s)
}

func (c *fakeForwardingWebClient) Validate(ctx context.Context, s apple.Session) (apple.Session, error) {
	if c.validateFn != nil {
		return c.validateFn(ctx, s)
	}
	return s, nil
}

func (c *fakeForwardingWebClient) UpdateForwardTo(ctx context.Context, s apple.Session, target string) (apple.Session, error) {
	return c.updateFn(ctx, s, target)
}

type fakeNativeForwardingBackend struct {
	NativeHMEBackend
	listFn   func(context.Context, int64) (apple.ListResult, error)
	updateFn func(context.Context, int64, string) error
}

func (b *fakeNativeForwardingBackend) NativeHMEAvailable(context.Context, int64) (bool, error) {
	return true, nil
}

func (b *fakeNativeForwardingBackend) NativeHMEList(ctx context.Context, id int64) (apple.ListResult, error) {
	return b.listFn(ctx, id)
}

func (b *fakeNativeForwardingBackend) NativeHMEUpdateForwardTo(ctx context.Context, id int64, target string) error {
	return b.updateFn(ctx, id, target)
}

func newTestForwardingWebService(t *testing.T, nowFn func() time.Time, client *fakeForwardingWebClient) (*Service, *fakeForwardingRepo) {
	t.Helper()
	account := domain.Account{
		ID:          1,
		Email:       "user@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	sess := apple.Session{
		AppleID: "user@icloud.com",
		DSID:    "123456",
		Region:  apple.RegionGlobal,
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	repo := &fakeForwardingRepo{
		account: account,
		session: domain.AppleWebSession{
			AccountID:     account.ID,
			AppleID:       account.Email,
			Region:        string(sess.Region),
			Authenticated: true,
			Ciphertext:    string(raw),
		},
	}
	svc, err := New(repo, plainSessionCipher{}, client, stubLocker{})
	if err != nil {
		t.Fatalf("new hmesync service: %v", err)
	}
	svc.now = nowFn
	return svc, repo
}

func TestCheckForwardingReadbackZeroAliasConverges(t *testing.T) {
	emptyZeroAlias := apple.ListResult{
		ForwardToEmails: []string{"old@icloud.com", "new@icloud.com"},
	}
	if err := checkForwardingReadback(emptyZeroAlias, "new@icloud.com", nil); err != nil {
		t.Fatalf("expected zero-alias readback convergence, got %v", err)
	}
	if err := checkForwardingReadback(emptyZeroAlias, "missing@icloud.com", nil); err == nil || errors.Is(err, ErrHMEFirstAliasRequired) {
		t.Fatalf("expected mismatch error (not ErrHMEFirstAliasRequired), got %v", err)
	}
	writeErr := errors.New("write timeout")
	if err := checkForwardingReadback(emptyZeroAlias, "new@icloud.com", writeErr); !errors.Is(err, writeErr) {
		t.Fatalf("expected writeErr, got %v", err)
	}
	withAlias := apple.ListResult{
		SelectedForwardTo: "old@icloud.com",
		ForwardToEmails:   []string{"old@icloud.com", "new@icloud.com"},
		Aliases:           []apple.Alias{{HME: "a1@icloud.com", IsActive: true, ForwardToEmail: "old@icloud.com"}},
	}
	if err := checkForwardingReadback(withAlias, "new@icloud.com", nil); err == nil {
		t.Fatal("expected error when non-zero-alias readback differs from target")
	}
	withAlias.SelectedForwardTo = "new@icloud.com"
	if err := checkForwardingReadback(withAlias, "new@icloud.com", nil); err != nil {
		t.Fatalf("expected matching readback success, got %v", err)
	}
}

func TestUpdateAccountForwardToWebZeroAliasConvergesAndPreservesSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	candidates := []string{"old@icloud.com", "new@icloud.com"}
	updates := 0
	client := &fakeForwardingWebClient{
		listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
			return apple.ListResult{ForwardToEmails: candidates}, s, nil
		},
		updateFn: func(_ context.Context, s apple.Session, target string) (apple.Session, error) {
			updates++
			if target != "new@icloud.com" {
				t.Fatalf("unexpected target %q", target)
			}
			return s, nil
		},
	}
	svc, repo := newTestForwardingWebService(t, func() time.Time { return now }, client)

	if err := svc.UpdateAccountForwardTo(context.Background(), 1, "new@icloud.com"); err != nil {
		t.Fatalf("UpdateAccountForwardTo failed: %v", err)
	}
	if updates != 1 {
		t.Fatalf("expected 1 UpdateForwardTo call, got %d", updates)
	}
	if !repo.hasSnap || repo.snapshot.SelectedForwardTo != "new@icloud.com" {
		t.Fatalf("expected snapshot selected_forward_to=new@icloud.com, got %+v", repo.snapshot)
	}

	now = now.Add(time.Second)
	forward, targets, err := svc.LoadForwardingTargets(context.Background(), 1)
	if err != nil {
		t.Fatalf("LoadForwardingTargets failed: %v", err)
	}
	if forward != "new@icloud.com" {
		t.Fatalf("expected preserved forward new@icloud.com, got %q", forward)
	}
	if len(targets) != 2 {
		t.Fatalf("expected 2 targets, got %v", targets)
	}
	if repo.snapshot.SelectedForwardTo != "new@icloud.com" {
		t.Fatalf("snapshot overwritten with %q", repo.snapshot.SelectedForwardTo)
	}

	candidates = []string{"other@icloud.com"}
	now = now.Add(time.Second)
	forward, _, err = svc.LoadForwardingTargets(context.Background(), 1)
	if err != nil {
		t.Fatalf("LoadForwardingTargets after candidate removal failed: %v", err)
	}
	if forward != "" || repo.snapshot.SelectedForwardTo != "" {
		t.Fatalf("expected empty forward once removed from candidates, got forward=%q snap=%q", forward, repo.snapshot.SelectedForwardTo)
	}
}

func TestUpdateAccountForwardToNativeZeroAliasConvergesAndPreservesSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	updates := 0
	repo := &fakeForwardingRepo{
		account: domain.Account{
			ID:          2,
			Email:       "native@icloud.com",
			MailboxType: domain.MailboxTypeICloud,
			Enabled:     true,
		},
	}
	native := &fakeNativeForwardingBackend{
		listFn: func(context.Context, int64) (apple.ListResult, error) {
			return apple.ListResult{
				ForwardToEmails: []string{"old@icloud.com", "new@icloud.com"},
			}, nil
		},
		updateFn: func(_ context.Context, _ int64, target string) error {
			updates++
			if target != "new@icloud.com" {
				t.Fatalf("unexpected target %q", target)
			}
			return nil
		},
	}
	svc, err := New(repo, plainSessionCipher{}, &fakeForwardingWebClient{}, stubLocker{})
	if err != nil {
		t.Fatalf("new hmesync service: %v", err)
	}
	svc.nativeHME = native
	svc.now = func() time.Time { return now }

	if err := svc.UpdateAccountForwardTo(context.Background(), 2, "new@icloud.com"); err != nil {
		t.Fatalf("native UpdateAccountForwardTo failed: %v", err)
	}
	if updates != 1 {
		t.Fatalf("expected 1 native UpdateForwardTo call, got %d", updates)
	}
	if !repo.hasSnap || repo.snapshot.SelectedForwardTo != "new@icloud.com" || repo.snapshot.Source != "apple_native" {
		t.Fatalf("unexpected native snapshot: %+v", repo.snapshot)
	}

	now = now.Add(time.Second)
	forward, _, err := svc.LoadForwardingTargets(context.Background(), 2)
	if err != nil {
		t.Fatalf("native LoadForwardingTargets failed: %v", err)
	}
	if forward != "new@icloud.com" || repo.snapshot.SelectedForwardTo != "new@icloud.com" {
		t.Fatalf("expected preserved native forward new@icloud.com, got forward=%q snap=%q", forward, repo.snapshot.SelectedForwardTo)
	}
}

func TestLoadForwardingTargetsSkipsStaleSnapshotOverwrite(t *testing.T) {
	base := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	now := base
	account := domain.Account{
		ID:          3,
		Email:       "race@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	repo := &fakeForwardingRepo{account: account}
	native := &fakeNativeForwardingBackend{
		listFn: func(context.Context, int64) (apple.ListResult, error) {
			// Simulate a concurrent UpdateAccountForwardTo committing a newer snapshot while this read is in flight.
			repo.snapshot = store.HMEForwardingSnapshot{
				AccountID:         account.ID,
				IdentityDigest:    store.HMEForwardingIdentityDigest(account),
				Known:             true,
				Complete:          true,
				Source:            "apple_native",
				SelectedForwardTo: "new@icloud.com",
				ForwardToEmails:   []string{"old@icloud.com", "new@icloud.com"},
				RefreshedAt:       base.Add(2 * time.Second),
			}
			repo.hasSnap = true
			return apple.ListResult{
				SelectedForwardTo: "old@icloud.com",
				ForwardToEmails:   []string{"old@icloud.com", "new@icloud.com"},
				Aliases:           []apple.Alias{{HME: "a1@icloud.com", IsActive: true, ForwardToEmail: "old@icloud.com"}},
			}, nil
		},
	}
	svc, err := New(repo, plainSessionCipher{}, &fakeForwardingWebClient{}, stubLocker{})
	if err != nil {
		t.Fatalf("new hmesync service: %v", err)
	}
	svc.nativeHME = native
	svc.now = func() time.Time { return now }

	forward, _, err := svc.LoadForwardingTargets(context.Background(), 3)
	if err != nil {
		t.Fatalf("LoadForwardingTargets failed: %v", err)
	}
	if repo.saves != 0 {
		t.Fatalf("expected stale read to skip saving snapshot, got %d saves", repo.saves)
	}
	if repo.snapshot.SelectedForwardTo != "new@icloud.com" || forward != "new@icloud.com" {
		t.Fatalf("expected newer snapshot target new@icloud.com preserved, got forward=%q snap=%q", forward, repo.snapshot.SelectedForwardTo)
	}
}

func TestUpdateAccountForwardToWebRetriesOnceOn421ReadbackAndConverges(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	listCalls := 0
	updateCalls := 0
	validateCalls := 0
	client := &fakeForwardingWebClient{
		listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
			listCalls++
			if listCalls == 2 {
				return apple.ListResult{}, s, &apple.Error{
					Op:         "list Hide My Email aliases",
					Kind:       apple.ErrHMEAuthentication,
					StatusCode: http.StatusMisdirectedRequest,
				}
			}
			return apple.ListResult{ForwardToEmails: []string{"old@icloud.com", "new@icloud.com"}}, s, nil
		},
		validateFn: func(_ context.Context, s apple.Session) (apple.Session, error) {
			validateCalls++
			return s, nil
		},
		updateFn: func(_ context.Context, s apple.Session, _ string) (apple.Session, error) {
			updateCalls++
			return s, nil
		},
	}
	svc, repo := newTestForwardingWebService(t, func() time.Time { return now }, client)

	if err := svc.UpdateAccountForwardTo(context.Background(), 1, "new@icloud.com"); err != nil {
		t.Fatalf("expected 421 readback recovery + zero-alias convergence, got %v", err)
	}
	if updateCalls != 1 {
		t.Fatalf("expected UpdateForwardTo not to be replayed, got %d calls", updateCalls)
	}
	if validateCalls != 1 || listCalls != 3 {
		t.Fatalf("expected 1 validate and 3 list calls, got validate=%d list=%d", validateCalls, listCalls)
	}
	if !repo.hasSnap || repo.snapshot.SelectedForwardTo != "new@icloud.com" {
		t.Fatalf("expected converged snapshot new@icloud.com, got %+v", repo.snapshot)
	}
}

func TestUpdateAccountForwardToNativeAuthRejectAllowsFallbackOnce(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	account := domain.Account{
		ID:          1,
		Email:       "user@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	sess := apple.Session{
		AppleID: "user@icloud.com",
		DSID:    "123456",
		Region:  apple.RegionGlobal,
	}
	raw, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	repo := &fakeForwardingRepo{
		account: account,
		session: domain.AppleWebSession{
			AccountID:     account.ID,
			AppleID:       account.Email,
			Region:        string(sess.Region),
			Authenticated: true,
			Ciphertext:    string(raw),
		},
	}
	nativeUpdates := 0
	webUpdates := 0
	native := &fakeNativeForwardingBackend{
		listFn: func(context.Context, int64) (apple.ListResult, error) {
			return apple.ListResult{ForwardToEmails: []string{"old@icloud.com", "new@icloud.com"}}, nil
		},
		updateFn: func(context.Context, int64, string) error {
			nativeUpdates++
			return &apple.Error{
				Op:         "native Hide My Email",
				Kind:       apple.ErrHMEAuthentication,
				StatusCode: http.StatusOK,
				Err:        applenative.ErrNativeSessionExpired,
			}
		},
	}
	web := &fakeForwardingWebClient{
		listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
			return apple.ListResult{ForwardToEmails: []string{"old@icloud.com", "new@icloud.com"}}, s, nil
		},
		updateFn: func(_ context.Context, s apple.Session, _ string) (apple.Session, error) {
			webUpdates++
			return s, nil
		},
	}
	svc, err := New(repo, plainSessionCipher{}, web, stubLocker{})
	if err != nil {
		t.Fatalf("new hmesync service: %v", err)
	}
	svc.nativeHME = native
	svc.now = func() time.Time { return now }

	if err := svc.UpdateAccountForwardTo(context.Background(), 1, "new@icloud.com"); err != nil {
		t.Fatalf("expected web fallback on explicit native auth rejection, got %v", err)
	}
	if nativeUpdates != 1 || webUpdates != 1 {
		t.Fatalf("expected native=1 web=1 updates, got native=%d web=%d", nativeUpdates, webUpdates)
	}
	if repo.snapshot.SelectedForwardTo != "new@icloud.com" || repo.snapshot.Source != "icloud_web" {
		t.Fatalf("unexpected fallback snapshot: %+v", repo.snapshot)
	}
}

type fakePre2FATermsClient struct {
	*fakeForwardingWebClient
	acceptFn func(context.Context, string, string, apple.Region, string) (bool, error)
}

func (c *fakePre2FATermsClient) AcceptPendingICloudTermsPre2FA(ctx context.Context, loginID, password string, region apple.Region, locale string) (bool, error) {
	return c.acceptFn(ctx, loginID, password, region, locale)
}

func TestBridgeAcceptTermsPre2FADoesNotDeadlockUnderOperationLock(t *testing.T) {
	repo := &fakeForwardingRepo{
		account: domain.Account{
			ID:           9,
			Email:        "hme9@icloud.com",
			AppleLoginID: "hme9@icloud.com",
			Enabled:      true,
			MailboxType:  domain.MailboxTypeICloud,
		},
	}
	called := 0
	client := &fakePre2FATermsClient{
		fakeForwardingWebClient: &fakeForwardingWebClient{},
		acceptFn: func(_ context.Context, loginID, password string, region apple.Region, _ string) (bool, error) {
			called++
			if loginID != "hme9@icloud.com" || password != "pw-secret" || region != apple.RegionChina {
				t.Errorf("unexpected args: loginID=%q region=%q", loginID, region)
			}
			return true, nil
		},
	}
	svc, err := New(repo, plainSessionCipher{}, client, stubLocker{})
	if err != nil {
		t.Fatalf("new hmesync service: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Simulate an outer HME operation already holding acquireOperation(9).
	release, err := svc.acquireOperation(ctx, 9)
	if err != nil {
		t.Fatalf("acquireOperation: %v", err)
	}
	defer release()

	accepted, err := svc.BridgeAcceptTermsPre2FA(ctx, 9, "pw-secret", "cn", "")
	if err != nil || !accepted || called != 1 {
		t.Fatalf("BridgeAcceptTermsPre2FA deadlocked or failed under outer operation lock: accepted=%v called=%d err=%v", accepted, called, err)
	}
}

func TestUpdateAccountForwardToWeb26115SkipsRedundantReadback(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 10, 0, 0, time.UTC)
	listCalls := 0
	updateCalls := 0
	client := &fakeForwardingWebClient{
		listFn: func(_ context.Context, s apple.Session) (apple.ListResult, apple.Session, error) {
			listCalls++
			return apple.ListResult{
				ForwardToEmails: []string{"user@rambler.ru", "user@icloud.com"},
			}, s, nil
		},
		updateFn: func(_ context.Context, s apple.Session, _ string) (apple.Session, error) {
			updateCalls++
			return s, &apple.Error{
				Kind:        apple.ErrService,
				Op:          "update Hide My Email forwarding target",
				StatusCode:  http.StatusOK,
				ServiceCode: "-26115",
			}
		},
	}
	svc, _ := newTestForwardingWebService(t, func() time.Time { return now }, client)
	err := svc.UpdateAccountForwardTo(context.Background(), 1, "user@icloud.com")
	if err == nil {
		t.Fatalf("expected -26115 error, got nil")
	}
	var upstream *apple.Error
	if !errors.As(err, &upstream) || upstream.ServiceCode != "-26115" {
		t.Fatalf("expected *apple.Error with ServiceCode=-26115, got %v", err)
	}
	if updateCalls != 1 || listCalls != 1 {
		t.Fatalf("expected 1 list + 1 update (no redundant readback after -26115), got listCalls=%d updateCalls=%d", listCalls, updateCalls)
	}
}
