package applefamily

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type forwardIntentTrackingRepo struct {
	*trackingMailSetupRepo
}

func (r *forwardIntentTrackingRepo) SetMailForwardIntent(_ context.Context, account domain.Account, target, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.progress[account.ID]
	cur.ForwardID = id
	cur.TargetEmail = target
	cur.ForwardStatus = "pending"
	r.progress[account.ID] = cur
	return nil
}

func (r *forwardIntentTrackingRepo) FinishMailForwardIntent(_ context.Context, account domain.Account, id, status string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.progress[account.ID]
	if cur.ForwardID != id {
		return false, nil
	}
	cur.ForwardStatus = status
	r.progress[account.ID] = cur
	return true, nil
}

type entitlementForwardingStub struct {
	*fakeForwardingBackend
	selected    string
	candidates  []string
	updateErr   error
	updateCalls atomic.Int32
}

func (f *entitlementForwardingStub) LoadForwardingTargets(context.Context, int64) (string, []string, error) {
	f.loadCalls.Add(1)
	out := make([]string, len(f.candidates))
	copy(out, f.candidates)
	return f.selected, out, nil
}

func (f *entitlementForwardingStub) UpdateAccountForwardTo(context.Context, int64, string) error {
	f.updateCalls.Add(1)
	return f.updateErr
}

func TestHMEEntitlement_FreeAccountWithCandidatesAllowedAnd26115RecordsPendingIntent(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 5, 0, 0, time.UTC)
	svc, repo, account := newMailSetupBridgeTestFixture(t, 101, map[string]string{
		"nativeICloudAlias": "member101@icloud.com",
	}, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     make(http.Header),
			Body:       http.NoBody,
		}, nil
	}), nil, now)
	intentRepo := &forwardIntentTrackingRepo{trackingMailSetupRepo: repo}
	svc.repo = intentRepo

	fwd := &entitlementForwardingStub{
		fakeForwardingBackend: &fakeForwardingBackend{},
		selected:              "",
		candidates:            []string{account.Email, "member101@icloud.com"},
	}
	svc.SetForwardingBackend(fwd)

	// 1. Free account with Apple-provided candidate forwardToEmails must remain usable
	// (production accounts with an initialized HME profile succeed even without iCloud+).
	state, err := svc.GetAccountHMEForwarding(context.Background(), account.ID, true)
	if err != nil {
		t.Fatalf("GetAccountHMEForwarding failed: %v", err)
	}
	if !state.HMEAvailable {
		t.Fatalf("expected HMEAvailable=true for free account with candidates, got %+v", state)
	}

	updated, err := svc.UpdateAccountHMEForwarding(context.Background(), account.ID, "member101@icloud.com")
	if err != nil {
		t.Fatalf("expected free account with candidates to reach Apple updateForwardTo, got %v", err)
	}
	if updated.SelectedForwardTo != "member101@icloud.com" || fwd.updateCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream updateForwardTo call, got state=%+v calls=%d", updated, fwd.updateCalls.Load())
	}

	// 2. When a blank free account hits Apple -26115 ("Invalid opaque user information")
	// during auto-switch on mailbox creation, stop immediately (1 upstream attempt) and
	// record pending_first_alias so creation does not spin or fail.
	fwd.updateCalls.Store(0)
	fwd.updateErr = &apple.Error{
		Kind:        apple.ErrService,
		Op:          "update Hide My Email forwarding target",
		StatusCode:  http.StatusOK,
		ServiceCode: "-26115",
	}
	if err := intentRepo.SetMailForwardIntent(context.Background(), account, "member101@icloud.com", "op-26115"); err != nil {
		t.Fatalf("SetMailForwardIntent: %v", err)
	}
	pending, warning, fatalErr := svc.tryAutoSwitchHMEForwardingOnCreate(context.Background(), account, "member101@icloud.com", "op-26115")
	if fatalErr != nil {
		t.Fatalf("expected non-fatal warning on -26115, got fatalErr=%v", fatalErr)
	}
	if !pending || !strings.Contains(warning, "-26115") {
		t.Fatalf("expected pending=true with -26115 warning, got pending=%v warning=%q", pending, warning)
	}
	if fwd.updateCalls.Load() != 1 {
		t.Fatalf("expected immediate stop after 1 -26115 response, got %d calls", fwd.updateCalls.Load())
	}
	if got := intentRepo.progress[account.ID].ForwardStatus; got != "pending_first_alias" {
		t.Fatalf("expected forward status pending_first_alias, got %q", got)
	}

	// 2b. Fatal identity mismatch joined with -26115 must propagate instead of being
	// swallowed into pending_first_alias.
	fwd.updateCalls.Store(0)
	fwd.updateErr = errors.Join(store.ErrNativeAccountChanged, &apple.Error{
		Kind:        apple.ErrService,
		Op:          "update Hide My Email forwarding target",
		StatusCode:  http.StatusOK,
		ServiceCode: "-26115",
	})
	if err := intentRepo.SetMailForwardIntent(context.Background(), account, "member101@icloud.com", "op-26115-changed"); err != nil {
		t.Fatalf("SetMailForwardIntent: %v", err)
	}
	_, _, fatalErr = svc.tryAutoSwitchHMEForwardingOnCreate(context.Background(), account, "member101@icloud.com", "op-26115-changed")
	if !errors.Is(fatalErr, store.ErrNativeAccountChanged) {
		t.Fatalf("expected ErrNativeAccountChanged to take precedence over -26115, got %v", fatalErr)
	}
	if got := intentRepo.progress[account.ID].ForwardStatus; got != "pending" {
		t.Fatalf("expected forward status to remain pending on fatal identity error, got %q", got)
	}

	// 3. Account with empty candidates and stale local Plus snapshot falls back to live
	// paid storage check without triggering Store JIT.
	paidSvc, paidRepo, paidAccount := newMailSetupBridgeTestFixture(t, 102, map[string]string{
		"nativeICloudAlias": "paid102@icloud.com",
		"storageInfoURL":    "https://p01-quota.icloud.com/quotaservice/external/ios/$dsid$/storageUsageInfo",
	}, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "storageUsageInfo") {
			body := `{"status":0,"storage_data":{"quota_info_in_bytes":{"total_quota":53687091200,"total_used":1048576,"total_available":53686042624},"storage_info_in_bytes":{"commerce_storage_in_bytes":53687091200}}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     make(http.Header),
			Body:       http.NoBody,
		}, nil
	}), nil, now)
	paidSvc.repo = &forwardIntentTrackingRepo{trackingMailSetupRepo: paidRepo}
	_ = store.MailSetupProgress{}
	if !paidSvc.ensureAccountHMEEntitlement(context.Background(), paidAccount, "", nil) {
		t.Fatalf("expected ensureAccountHMEEntitlement=true via live paid storage check when candidates are empty")
	}
}
