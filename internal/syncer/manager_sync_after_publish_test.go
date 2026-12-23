package syncer

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type afterPublishTestRepo struct {
	mu           sync.Mutex
	account      domain.Account
	aliases      []domain.Alias
	state        *domain.IMAPSyncState
	silentSkip   bool
	applyCalls   int
	failureCalls int
}

func (r *afterPublishTestRepo) ListEnabledAccounts(context.Context) ([]domain.Account, error) {
	return []domain.Account{r.account}, nil
}

func (r *afterPublishTestRepo) GetAccount(context.Context, int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account, nil
}

func (r *afterPublishTestRepo) ListEnabledAliasesByAccount(context.Context, int64) ([]domain.Alias, error) {
	return r.aliases, nil
}

func (r *afterPublishTestRepo) ListMailboxSnapshotPositions(context.Context, int64) (map[int64]domain.MailboxSnapshotPosition, error) {
	return map[int64]domain.MailboxSnapshotPosition{}, nil
}

func (r *afterPublishTestRepo) GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == nil {
		return domain.IMAPSyncState{}, store.ErrNotFound
	}
	return *r.state, nil
}

func (r *afterPublishTestRepo) ApplyMailboxSync(_ context.Context, _ int64, _ time.Time, _ []domain.Alias, result domain.MailboxSyncResult, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyCalls++
	if r.silentSkip {
		return nil
	}
	next := result.State
	r.state = &next
	return nil
}

func (r *afterPublishTestRepo) RecordMailboxSyncFailure(context.Context, int64, time.Time, string, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failureCalls++
	return nil
}

type afterPublishTestCipher struct{}

func (afterPublishTestCipher) Decrypt(v string) (string, error) { return v, nil }

type afterPublishTestFetcher struct {
	result domain.MailboxSyncResult
}

func (f *afterPublishTestFetcher) FetchIncremental(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	return f.result, nil
}

func (f *afterPublishTestFetcher) FetchActiveIncremental(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	return f.result, nil
}

func TestSyncAccountAfterPublishOnlyWhenCursorAdvances(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)

	baseAccount := domain.Account{
		ID:                 1,
		Email:              "acct@icloud.com",
		PasswordCiphertext: "secret",
		Enabled:            true,
		ReceiveMode:        domain.ReceiveModeIMAP,
		UpdatedAt:          t0,
	}
	baseAliases := []domain.Alias{{ID: 10, AccountID: 1, Address: "alias@icloud.com", Enabled: true}}

	cases := []struct {
		name            string
		prevState       *domain.IMAPSyncState
		resultState     domain.IMAPSyncState
		reset           bool
		silentSkip      bool
		active          bool
		wantCalls       int
		wantErrDeferred bool
	}{
		{
			name:        "cursor_advances_invokes_after_publish",
			prevState:   &domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 10, UpdatedAt: t0},
			resultState: domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 15, UpdatedAt: t1},
			wantCalls:   1,
		},
		{
			name:        "same_cursor_does_not_invoke_after_publish",
			prevState:   &domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 15, UpdatedAt: t0},
			resultState: domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 15, UpdatedAt: t1},
			wantCalls:   0,
		},
		{
			name:        "silent_skip_in_store_does_not_invoke_after_publish",
			prevState:   &domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 10, UpdatedAt: t0},
			resultState: domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 15, UpdatedAt: t1},
			silentSkip:  true,
			wantCalls:   0,
		},
		{
			name:        "reset_with_persisted_state_invokes_after_publish",
			prevState:   &domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 50, UpdatedAt: t0},
			resultState: domain.IMAPSyncState{AccountID: 1, UIDValidity: 200, LastUID: 1, UpdatedAt: t1},
			reset:       true,
			wantCalls:   1,
		},
		{
			name:            "active_discarded_publish_defers_without_after_publish",
			prevState:       &domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 10, UpdatedAt: t0},
			resultState:     domain.IMAPSyncState{AccountID: 1, UIDValidity: 100, LastUID: 15, UpdatedAt: t1},
			silentSkip:      true,
			active:          true,
			wantCalls:       0,
			wantErrDeferred: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			afterPublishCalls := 0
			var prevCopy *domain.IMAPSyncState
			if tc.prevState != nil {
				cp := *tc.prevState
				prevCopy = &cp
			}
			repo := &afterPublishTestRepo{
				account:    baseAccount,
				aliases:    baseAliases,
				state:      prevCopy,
				silentSkip: tc.silentSkip,
			}
			fetcher := &afterPublishTestFetcher{
				result: domain.MailboxSyncResult{
					State: tc.resultState,
					Reset: tc.reset,
					AfterPublish: func(context.Context) error {
						afterPublishCalls++
						return nil
					},
				},
			}
			m := New(repo, afterPublishTestCipher{}, fetcher, nil, time.Minute, 1)
			ctx := context.Background()
			if tc.active {
				ctx = context.WithValue(ctx, activeReceiveContextKey{}, true)
			}
			err := m.syncAccountLocked(ctx, 1, domain.MailboxSyncTriggerManual, syncFlowSnapshot{batch: 1})
			if tc.wantErrDeferred {
				if !errors.Is(err, ErrSyncDeferred) {
					t.Fatalf("expected ErrSyncDeferred, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("syncAccountLocked failed: %v", err)
			}
			if afterPublishCalls != tc.wantCalls {
				t.Fatalf("AfterPublish calls=%d, want %d", afterPublishCalls, tc.wantCalls)
			}
		})
	}
}
