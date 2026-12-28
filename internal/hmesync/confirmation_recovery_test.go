package hmesync

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type confirmationRepo struct {
	*fakeForwardingRepo
	creationIntentRepository
	intent    *store.HMECreationIntent
	intentErr error
	pending   []domain.PendingAliasAPIKey
	known     map[string]domain.Alias
	full      bool
	locked    bool
	importErr error
	events    []string
}

func (r *confirmationRepo) WithAccountLock(_ context.Context, _ int64, fn func() error) error {
	r.locked = true
	defer func() { r.locked = false }()
	return fn()
}

func (r *confirmationRepo) GetHMECreationIntent(context.Context, int64) (store.HMECreationIntent, error) {
	if r.intent == nil {
		return store.HMECreationIntent{}, store.ErrNotFound
	}
	return *r.intent, nil
}

func (r *confirmationRepo) ReserveHMECreationIntent(context.Context, domain.Account, store.HMECreationIntent) (store.HMECreationIntent, bool, error) {
	return *r.intent, true, nil
}

func (r *confirmationRepo) DeleteHMECreationIntent(context.Context, store.HMECreationIntent) error {
	r.events = append(r.events, "delete")
	r.intent = nil
	return nil
}

func (r *confirmationRepo) ConfirmHMECreationIntentFromDirectory(_ context.Context, account domain.Account, id, address, label string) (domain.Alias, error) {
	r.events = append(r.events, "intent:"+id+":"+address+":"+label)
	if r.intentErr != nil {
		return domain.Alias{}, r.intentErr
	}
	alias := domain.Alias{ID: 9, AccountID: account.ID, Address: address, Enabled: true}
	r.known[address] = alias
	r.intent = nil
	return alias, nil
}

func (r *confirmationRepo) ListDirectoryConfirmablePendingAliases(context.Context, int64) ([]domain.PendingAliasAPIKey, error) {
	return r.pending, nil
}

func (r *confirmationRepo) ConfirmPendingAliasFromDirectory(_ context.Context, _ int64, address string) (domain.Alias, error) {
	r.events = append(r.events, "pending:"+address)
	alias, ok := r.known[address]
	if !ok {
		return domain.Alias{}, store.ErrNotFound
	}
	if r.full && alias.LastSyncError == domain.AppleAliasConfirmationTimeout {
		return domain.Alias{}, store.ErrAliasLimit
	}
	alias.Enabled, alias.LastSyncError = true, ""
	r.known[address] = alias
	return alias, nil
}

func (r *confirmationRepo) ImportAliases(_ context.Context, id int64, candidates []domain.AliasImportCandidate) (domain.AliasImportResult, error) {
	var result domain.AliasImportResult
	for _, c := range candidates {
		r.events = append(r.events, "import:"+c.Address)
		if alias, exists := r.known[c.Address]; exists {
			result.Existing = append(result.Existing, alias)
		} else {
			result.Created = append(result.Created, domain.Alias{AccountID: id, Address: c.Address})
		}
	}
	return result, r.importErr
}

func (r *confirmationRepo) ListAliasesByAccount(context.Context, int64) ([]domain.Alias, error) {
	return nil, nil
}

func (r *confirmationRepo) ReconcileAppleDirectory(context.Context, domain.Account, time.Time, []string) (int, error) {
	r.events = append(r.events, "directory")
	return 0, nil
}

func (r *confirmationRepo) ReconcileTimedOutPendingAliases(context.Context, domain.Account, time.Time) (int, error) {
	r.events = append(r.events, "timeout")
	return 2, nil
}

func (r *confirmationRepo) GetMailSetupProgress(context.Context, domain.Account) (store.MailSetupProgress, error) {
	return store.MailSetupProgress{ForwardStatus: "pending_first_alias", ForwardID: "forward", TargetEmail: r.account.Email}, nil
}

type confirmationNative struct {
	*fakeNativeForwardingBackend
	forward func(context.Context, int64)
}

func (b *confirmationNative) ReconcileFirstAliasForwarding(ctx context.Context, a domain.Account) error {
	b.forward(ctx, a.ID)
	return nil
}

func newConfirmationService(t *testing.T, aliases ...apple.Alias) (*Service, *confirmationRepo) {
	t.Helper()
	account := domain.Account{ID: 1, Email: "owner@icloud.com", Enabled: true, MailboxType: domain.MailboxTypeICloud}
	r := &confirmationRepo{fakeForwardingRepo: &fakeForwardingRepo{account: account}, known: make(map[string]domain.Alias)}
	s, err := New(r, plainSessionCipher{}, &fakeForwardingWebClient{}, r)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNativeHMEBackend(&confirmationNative{
		fakeNativeForwardingBackend: &fakeNativeForwardingBackend{listFn: func(context.Context, int64) (apple.ListResult, error) {
			return apple.ListResult{Aliases: aliases, SelectedForwardTo: "Target@example.org", ForwardToEmails: []string{"target@example.org"}}, nil
		}},
		forward: func(ctx context.Context, id int64) {
			if r.locked {
				t.Error("forwarding still holds account lock")
			}
			ctx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			release, err := s.acquireOperation(ctx, id)
			if err != nil {
				t.Fatalf("forwarding could not re-enter operation: %v", err)
			}
			defer release()
			r.events = append(r.events, "forward")
		},
	})
	return s, r
}

func (r *confirmationRepo) addPending(address, status string) {
	a := domain.Alias{ID: int64(len(r.pending) + 1), AccountID: r.account.ID, Address: address, LastSyncError: status}
	r.known[address] = a
	r.pending = append(r.pending, domain.PendingAliasAPIKey{Alias: a})
}

func confirmationRemote(address string) apple.Alias {
	return apple.Alias{HME: address, IsActive: true, ForwardToEmail: "target@example.org", Label: "shared"}
}

func TestConfirmationRecoveryPending(t *testing.T) {
	for _, tc := range []struct {
		name    string
		full    bool
		count   int
		warning string
	}{
		{"both", false, 2, ""},
		{"capacity", true, 1, "APPLE_CANDIDATE_REVIEW_PENDING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := confirmationRemote("a@icloud.com"), confirmationRemote("b@icloud.com")
			s, r := newConfirmationService(t, a, b)
			r.full = tc.full
			r.addPending(a.HME, domain.AppleAliasConfirmationTimeout)
			r.addPending(b.HME, domain.AppleAliasConfirmationPending)
			result, err := s.SyncAliases(context.Background(), 1)
			if err != nil || result.Summary.ReviewedCount != tc.count || result.Summary.DirectoryWarning != tc.warning || len(result.Created) != 0 {
				t.Fatalf("summary=%+v err=%v", result.Summary, err)
			}
			want := []string{"pending:" + a.HME, "pending:" + b.HME, "import:" + a.HME, "import:" + b.HME, "directory", "forward"}
			if !slices.Equal(r.events, want) || !r.known[b.HME].Enabled || r.known[a.HME].Enabled == tc.full {
				t.Fatalf("events=%v", r.events)
			}
		})
	}
}

func TestConfirmationRecoveryForwardTarget(t *testing.T) {
	a, b := confirmationRemote("a@icloud.com"), confirmationRemote("b@icloud.com")
	a.ForwardToEmail = "owner@icloud.com"
	b.IsActive = false
	s, r := newConfirmationService(t, a, b)
	r.addPending(a.HME, domain.AppleAliasConfirmationTimeout)
	r.addPending(b.HME, domain.AppleAliasConfirmationPending)
	r.intent = &store.HMECreationIntent{Address: a.HME}
	result, err := s.SyncAliases(context.Background(), 1)
	if err != nil || result.Summary.ReviewedCount != 0 || !slices.Equal(r.events, []string{"import:" + b.HME, "directory"}) {
		t.Fatalf("events=%v summary=%+v err=%v", r.events, result.Summary, err)
	}
	if directoryAliasForwardMatches(syncDirectory{fromNative: true}, r.account.Email, a) ||
		!directoryAliasForwardMatches(syncDirectory{}, r.account.Email, a) || directoryAliasForwardMatches(syncDirectory{}, "other@example.org", a) {
		t.Fatal("incorrect native or web target selection")
	}
}

func TestConfirmationRecoveryIntent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		warning string
	}{
		{"confirmed", nil, ""},
		{"leased", store.ErrAliasConfirmationPending, ""},
		{"retry", errors.New("write failed"), "APPLE_DIRECTORY_RECONCILIATION_PENDING"},
		{"conflict", store.ErrAliasOwnershipConflict, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := confirmationRemote("a@icloud.com"), confirmationRemote("b@icloud.com")
			a.AnonymousID = "remote"
			s, r := newConfirmationService(t, a, b)
			r.intent = &store.HMECreationIntent{ID: "i", RemoteID: " remote ", Label: a.Label}
			r.intentErr = tc.err
			if tc.err != nil {
				r.addPending(a.HME, domain.AppleAliasConfirmationPending)
			}
			r.addPending(b.HME, domain.AppleAliasConfirmationPending)
			result, err := s.SyncAliases(context.Background(), 1)
			want := []string{"intent:i:" + a.HME + ":" + a.Label}
			if tc.err == store.ErrAliasOwnershipConflict {
				if !errors.Is(err, ErrAliasOwnershipConflict) || Code(err) != CodeAliasOwnershipConflict || !slices.Equal(r.events, want) {
					t.Fatalf("events=%v err=%v", r.events, err)
				}
				return
			}
			want = append(want, "pending:"+b.HME)
			count := 1
			if tc.err == nil {
				want = append(want, "import:"+a.HME)
				count++
			}
			want = append(want, "import:"+b.HME, "directory", "forward")
			if err != nil || !slices.Equal(r.events, want) || result.Summary.ReviewedCount != count || result.Summary.DirectoryWarning != tc.warning || len(result.Created) != 0 {
				t.Fatalf("events=%v summary=%+v err=%v", r.events, result.Summary, err)
			}
		})
	}
}

func TestConfirmationRecoveryAmbiguous(t *testing.T) {
	ctx := context.Background()
	a, b := confirmationRemote("a@icloud.com"), confirmationRemote("b@icloud.com")
	list := []apple.Alias{a, b}
	s, r := newConfirmationService(t, list...)
	r.intent = &store.HMECreationIntent{AccountID: 1, Label: a.Label, CreatedAt: s.now().Add(-time.Hour)}
	if _, status := matchCreationIntentAlias(list, r.intent); status != creationIntentMatchAmbiguous {
		t.Fatalf("status=%v", status)
	}
	if _, status := matchCreationIntentAlias(list, &store.HMECreationIntent{Address: "missing@icloud.com", Label: a.Label}); status != creationIntentMatchMissing {
		t.Fatalf("address mismatch status=%v", status)
	}
	if got, ok := findCreationIntentAlias(list[:1], r.intent); !ok || got.HME != a.HME {
		t.Fatal("unique label not matched")
	}
	if _, err := s.SyncAliases(ctx, 1); err != nil || r.intent == nil {
		t.Fatalf("events=%v err=%v", r.events, err)
	}
	_, err := s.reconcileCreationIntent(ctx, r.account, store.HMECreationIntent{}, list, s.now())
	var wait *intentConfirmationWait
	if !errors.As(err, &wait) || r.intent == nil || slices.Contains(r.events, "delete") {
		t.Fatalf("events=%v err=%v", r.events, err)
	}
}

func TestConfirmationRecoveryEmptyDirectory(t *testing.T) {
	s, r := newConfirmationService(t)
	r.intent = &store.HMECreationIntent{Label: "absent", CreatedAt: s.now().Add(-time.Hour)}
	result, err := s.SyncAliases(context.Background(), 1)
	if err != nil || result.Summary.RemovedCount != 2 || !slices.Equal(r.events, []string{"timeout", "delete"}) {
		t.Fatalf("events=%v summary=%+v err=%v", r.events, result.Summary, err)
	}
}

func TestConfirmationRecoveryForwardAfterConfirmedEvenOnImportFailure(t *testing.T) {
	t.Run("confirmed_alias_still_triggers_forward_after_import_error", func(t *testing.T) {
		a := confirmationRemote("a@icloud.com")
		s, r := newConfirmationService(t, a)
		r.addPending(a.HME, domain.AppleAliasConfirmationPending)
		r.importErr = errors.New("import failed")
		_, err := s.SyncAliases(context.Background(), 1)
		if !errors.Is(err, r.importErr) || !slices.Equal(r.events, []string{"pending:" + a.HME, "import:" + a.HME, "forward"}) {
			t.Fatalf("events=%v err=%v", r.events, err)
		}
	})
	t.Run("no_confirmed_alias_does_not_trigger_forward_on_import_error", func(t *testing.T) {
		a := confirmationRemote("a@icloud.com")
		s, r := newConfirmationService(t, a)
		r.importErr = errors.New("import failed")
		_, err := s.SyncAliases(context.Background(), 1)
		if !errors.Is(err, r.importErr) || !slices.Equal(r.events, []string{"import:" + a.HME}) {
			t.Fatalf("events=%v err=%v", r.events, err)
		}
	})
}

func TestConfirmationRecoveryDelays(t *testing.T) {
	var total time.Duration
	for _, delay := range defaultAutoCreateConfirmationDelays {
		total += delay
	}
	if len(defaultAutoCreateConfirmationDelays) != 4 || total != 10*time.Second {
		t.Fatalf("delays=%v", defaultAutoCreateConfirmationDelays)
	}
}
