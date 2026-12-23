package applefamily

import (
	"context"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type fakeForwardingServiceRepo struct {
	*fakeAntiBanRepo
	account   domain.Account
	route     store.ForwardRoute
	snapshot  store.HMEForwardingSnapshot
	activated bool
}

func (r *fakeForwardingServiceRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	if r.account.ID == id {
		return r.account, nil
	}
	return domain.Account{}, store.ErrNotFound
}

func (r *fakeForwardingServiceRepo) GetMailReceiver(context.Context, int64) (store.MailReceiver, error) {
	return store.MailReceiver{}, store.ErrNotFound
}

func (r *fakeForwardingServiceRepo) CreateForwardRoute(_ context.Context, route store.ForwardRoute) (store.ForwardRoute, error) {
	r.route = route
	return route, nil
}

func (r *fakeForwardingServiceRepo) FailReachableBegin(context.Context, int64, int64, string) (store.ForwardRoute, error) {
	return r.route, nil
}

func (r *fakeForwardingServiceRepo) GetForwardRoute(_ context.Context, accountID, routeID int64) (store.ForwardRoute, error) {
	if r.route.AccountID == accountID && r.route.ID == routeID {
		return r.route, nil
	}
	return store.ForwardRoute{}, store.ErrNotFound
}

func (r *fakeForwardingServiceRepo) ListForwardRoutes(_ context.Context, _ int64) ([]store.ForwardRoute, error) {
	return []store.ForwardRoute{r.route}, nil
}

func (r *fakeForwardingServiceRepo) UpdateForwardRoute(_ context.Context, route store.ForwardRoute) (store.ForwardRoute, error) {
	r.route = route
	return route, nil
}

func (r *fakeForwardingServiceRepo) ActivateForwardRoute(_ context.Context, accountID, routeID int64, previous string, receiverID *int64, _ time.Time) (store.ForwardRoute, error) {
	r.activated = true
	r.route.AccountID = accountID
	r.route.ID = routeID
	r.route.State = "active"
	r.route.PreviousTargetEmail = previous
	r.route.ReceiverID = receiverID
	return r.route, nil
}

func (r *fakeForwardingServiceRepo) GetHMEForwardingSnapshot(_ context.Context, accountID int64, digest string) (store.HMEForwardingSnapshot, error) {
	if r.snapshot.AccountID == accountID && r.snapshot.IdentityDigest == digest {
		return r.snapshot, nil
	}
	return store.HMEForwardingSnapshot{}, store.ErrNotFound
}

func (r *fakeForwardingServiceRepo) SaveHMEForwardingSnapshot(_ context.Context, snap store.HMEForwardingSnapshot) error {
	r.snapshot = snap
	return nil
}

type fakeSwitchForwardingBackend struct {
	ForwardingBackend
	loadCalls   int
	updateCalls int
	onUpdate    func(string) error
	onLoad      func(int) (string, []string, error)
}

func (b *fakeSwitchForwardingBackend) LoadForwardingTargets(_ context.Context, _ int64) (string, []string, error) {
	b.loadCalls++
	return b.onLoad(b.loadCalls)
}

func (b *fakeSwitchForwardingBackend) UpdateAccountForwardTo(_ context.Context, _ int64, target string) error {
	b.updateCalls++
	return b.onUpdate(target)
}

func TestSwitchForwardRouteDoesNotReloadLaggingSnapshotAfterUpdate(t *testing.T) {
	now := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	verifiedAt := now.Add(-time.Minute)
	account := domain.Account{
		ID:          11,
		Email:       "user@icloud.com",
		MailboxType: domain.MailboxTypeICloud,
		Enabled:     true,
	}
	repo := &fakeForwardingServiceRepo{
		fakeAntiBanRepo: newFakeAntiBanRepo(),
		account:         account,
		route: store.ForwardRoute{
			ID:          7,
			AccountID:   account.ID,
			TargetEmail: "new@icloud.com",
			State:       "verified",
			VerifiedAt:  &verifiedAt,
		},
		snapshot: store.HMEForwardingSnapshot{
			AccountID:         account.ID,
			IdentityDigest:    store.HMEForwardingIdentityDigest(account),
			Known:             true,
			Complete:          true,
			Source:            "icloud_web",
			SelectedForwardTo: "old@icloud.com",
			ForwardToEmails:   []string{"old@icloud.com", "new@icloud.com"},
			RefreshedAt:       now.Add(-time.Minute),
		},
	}
	backend := &fakeSwitchForwardingBackend{
		onLoad: func(call int) (string, []string, error) {
			if call > 1 {
				// Simulate a lagging upstream read that would revert the snapshot if called again.
				repo.snapshot.SelectedForwardTo = "old@icloud.com"
				return "old@icloud.com", []string{"old@icloud.com", "new@icloud.com"}, nil
			}
			return "old@icloud.com", []string{"old@icloud.com", "new@icloud.com"}, nil
		},
		onUpdate: func(target string) error {
			repo.snapshot.SelectedForwardTo = target
			repo.snapshot.RefreshedAt = now
			return nil
		},
	}
	svc := &Service{
		repo:       repo,
		forwarding: backend,
		now:        func() time.Time { return now },
	}

	route, err := svc.SwitchForwardRoute(context.Background(), account.ID, ForwardSwitchInput{
		RouteID:     7,
		TargetEmail: "new@icloud.com",
	})
	if err != nil {
		t.Fatalf("SwitchForwardRoute failed: %v", err)
	}
	if backend.loadCalls != 1 {
		t.Fatalf("expected exactly 1 LoadForwardingTargets call, got %d", backend.loadCalls)
	}
	if backend.updateCalls != 1 {
		t.Fatalf("expected 1 UpdateAccountForwardTo call, got %d", backend.updateCalls)
	}
	if !repo.activated || route.State != "active" {
		t.Fatalf("expected route activated, got activated=%v state=%q", repo.activated, route.State)
	}
	if repo.snapshot.SelectedForwardTo != "new@icloud.com" {
		t.Fatalf("expected snapshot to stay new@icloud.com, got %q", repo.snapshot.SelectedForwardTo)
	}
}
