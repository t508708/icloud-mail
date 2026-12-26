package syncer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
	"icloud-api/internal/store"
)

type syncerRegressionRepo struct {
	mu                 sync.Mutex
	accounts           map[int64]domain.Account
	aliases            map[int64][]domain.Alias
	receivers          map[int64]domain.MailReceiver
	routes             map[int64][]domain.ForwardRoute
	lastFailureMsg     map[int64]string
	applyAliasCalls    []int64
	applyForwardErr    error
	seenTasks          map[int64][]domain.SeenTask
	selfHealState      map[int64]store.AccountSelfHeal
	enableSelfHealRepo bool
}

func newSyncerRegressionRepo() *syncerRegressionRepo {
	return &syncerRegressionRepo{
		accounts:       make(map[int64]domain.Account),
		aliases:        make(map[int64][]domain.Alias),
		receivers:      make(map[int64]domain.MailReceiver),
		routes:         make(map[int64][]domain.ForwardRoute),
		lastFailureMsg: make(map[int64]string),
		seenTasks:      make(map[int64][]domain.SeenTask),
		selfHealState:  make(map[int64]store.AccountSelfHeal),
	}
}

func (r *syncerRegressionRepo) ListEnabledAccounts(context.Context) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		if acc.Enabled {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *syncerRegressionRepo) GetAccount(_ context.Context, id int64) (domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	acc, ok := r.accounts[id]
	if !ok {
		return domain.Account{}, store.ErrNotFound
	}
	return acc, nil
}

func (r *syncerRegressionRepo) ListEnabledAliasesByAccount(_ context.Context, id int64) ([]domain.Alias, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.Alias(nil), r.aliases[id]...), nil
}

func (r *syncerRegressionRepo) ListMailboxSnapshotPositions(context.Context, int64) (map[int64]domain.MailboxSnapshotPosition, error) {
	return nil, nil
}

func (r *syncerRegressionRepo) GetIMAPSyncState(context.Context, int64) (domain.IMAPSyncState, error) {
	return domain.IMAPSyncState{}, store.ErrNotFound
}

func (r *syncerRegressionRepo) ApplyMailboxSync(context.Context, int64, time.Time, []domain.Alias, domain.MailboxSyncResult, time.Time) error {
	return nil
}

func (r *syncerRegressionRepo) ApplyAccountWebMailboxSync(context.Context, domain.Account, []domain.Alias, domain.MailboxSyncResult, time.Time) error {
	return nil
}

func (r *syncerRegressionRepo) ApplyAliasWebMailboxSync(_ context.Context, _ time.Time, alias domain.Alias, _ domain.MailboxSyncResult, _ time.Time) error {
	r.mu.Lock()
	r.applyAliasCalls = append(r.applyAliasCalls, alias.ID)
	r.mu.Unlock()
	return nil
}

func (r *syncerRegressionRepo) RecordMailboxSyncFailure(_ context.Context, accountID int64, _ time.Time, message string, _ time.Time) error {
	r.mu.Lock()
	r.lastFailureMsg[accountID] = message
	r.mu.Unlock()
	return nil
}

func (r *syncerRegressionRepo) ListForwardRoutes(_ context.Context, accountID int64) ([]domain.ForwardRoute, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]domain.ForwardRoute(nil), r.routes[accountID]...), nil
}

func (r *syncerRegressionRepo) GetMailReceiver(_ context.Context, id int64) (domain.MailReceiver, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.receivers[id]
	if !ok {
		return domain.MailReceiver{}, store.ErrNotFound
	}
	return rec, nil
}

func (r *syncerRegressionRepo) ListAccountsByReceiver(_ context.Context, receiverID int64) ([]domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.Account
	for _, acc := range r.accounts {
		if acc.ReceiverID != nil && *acc.ReceiverID == receiverID {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *syncerRegressionRepo) GetForwardDrainState(context.Context, int64, int64, int64) (*domain.IMAPSyncState, error) {
	return nil, nil
}

func (r *syncerRegressionRepo) ApplyForwardDrain(context.Context, domain.ForwardRoute, domain.MailReceiver, *domain.IMAPSyncState, []domain.Alias, domain.MailboxSyncResult, time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.applyForwardErr
}

func (r *syncerRegressionRepo) ListSeenTaskAccountIDs(context.Context) ([]int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []int64
	for id, tasks := range r.seenTasks {
		if len(tasks) > 0 {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (r *syncerRegressionRepo) ListSeenTasks(_ context.Context, accountID int64, limit int) ([]domain.SeenTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tasks := r.seenTasks[accountID]
	if len(tasks) > limit {
		tasks = tasks[:limit]
	}
	return append([]domain.SeenTask(nil), tasks...), nil
}

func (r *syncerRegressionRepo) DeleteSeenTasks(_ context.Context, accountID int64, _ uint32, _ []uint32) error {
	r.mu.Lock()
	delete(r.seenTasks, accountID)
	r.mu.Unlock()
	return nil
}

type syncerRegressionSelfHealRepo struct {
	*syncerRegressionRepo
}

func (r *syncerRegressionSelfHealRepo) GetAccountSelfHeal(_ context.Context, id int64) (store.AccountSelfHeal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.selfHealState[id]
	if !ok {
		return store.AccountSelfHeal{State: "healthy"}, nil
	}
	return st, nil
}

type regressionFetcher struct {
	fetchFn       func(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error)
	sharedFetchFn func(context.Context, domain.MailReceiver, domain.Account, string, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error)
	evictedMu     sync.Mutex
	evicted       []int64
}

func (f *regressionFetcher) FetchIncremental(ctx context.Context, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState, positions map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
	if f.fetchFn != nil {
		return f.fetchFn(ctx, account, password, aliases, previous, positions)
	}
	return domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: account.ID, UIDValidity: 1, LastUID: 1}}, nil
}

func (f *regressionFetcher) FetchSharedReceiver(ctx context.Context, receiver domain.MailReceiver, account domain.Account, password string, aliases []domain.Alias, previous *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
	if f.sharedFetchFn != nil {
		return f.sharedFetchFn(ctx, receiver, account, password, aliases, previous)
	}
	return mail.SharedReceiverBatch{}, nil
}

func (f *regressionFetcher) EvictAccountConnection(id int64) {
	f.evictedMu.Lock()
	f.evicted = append(f.evicted, id)
	f.evictedMu.Unlock()
}

type regressionMarker struct {
	fn func(context.Context, domain.Account, string, uint32, []uint32) error
}

func (m regressionMarker) MarkSeen(ctx context.Context, account domain.Account, password string, uidValidity uint32, uids []uint32) error {
	if m.fn != nil {
		return m.fn(ctx, account, password, uidValidity, uids)
	}
	return nil
}

type plainCipher struct{}

func (plainCipher) Decrypt(ct string) (string, error) { return ct, nil }

func TestNoDeadlockAndNoSyncSlotStarvation_SeenWorkerVsWebMailPrepare(t *testing.T) {
	base := newSyncerRegressionRepo()
	base.accounts[1] = domain.Account{ID: 1, Email: "webmail@icloud.com", Enabled: true, ReceiveMode: domain.ReceiveModeWebmail}
	base.accounts[2] = domain.Account{ID: 2, Email: "imap@example.com", Enabled: true, ReceiveMode: domain.ReceiveModeIMAP, PasswordCiphertext: "pw"}
	base.aliases[1] = []domain.Alias{{ID: 11, AccountID: 1, Address: "a1@icloud.com", Enabled: true}}
	base.aliases[2] = []domain.Alias{{ID: 21, AccountID: 2, Address: "a2@example.com", Enabled: true}}
	base.seenTasks[1] = []domain.SeenTask{{AccountID: 1, UIDValidity: 1, UID: 42}}
	base.selfHealState[1] = store.AccountSelfHeal{State: "probing", ProbeToken: "probe-tok"}
	repo := &syncerRegressionSelfHealRepo{syncerRegressionRepo: base}

	var imap2Done atomic.Bool
	fetcher := &regressionFetcher{
		fetchFn: func(_ context.Context, acc domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState, _ map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
			imap2Done.Store(true)
			return domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: acc.ID, UIDValidity: 1, LastUID: 10}}, nil
		},
	}
	// Single global IMAP slot to prove Webmail preparation does not hold it.
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 1)
	m.SetSyncTimeout(5 * time.Second)
	m.SetWebMailPrepareTimeout(5 * time.Second)

	prepStarted := make(chan struct{})
	releasePrep := make(chan struct{})
	var prepCalls atomic.Int32
	m.SetWebMailSessionPreparer(func(ctx context.Context, accountID int64) error {
		prepCalls.Add(1)
		// Simulate hmeService.EnsureHMEConnection acquiring WithAccountLock.
		return m.WithAccountLock(ctx, accountID, func() error {
			select {
			case <-prepStarted:
			default:
				close(prepStarted)
			}
			select {
			case <-releasePrep:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	})
	m.SetAccountWebMailFetcher(func(_ context.Context, acc domain.Account, _ []domain.Alias) (domain.MailboxSyncResult, error) {
		return domain.MailboxSyncResult{State: domain.IMAPSyncState{AccountID: acc.ID, UIDValidity: 1, LastUID: 5}}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Start explicit Webmail account 1 probe: enters WebMail prepare (holding locks[1]) without holding syncSlot.
	sync1ErrCh := make(chan error, 1)
	go func() {
		sync1ErrCh <- m.SyncAccountWithTimeout(store.WithSelfHealProbe(ctx, "probe-tok"), 1)
	}()

	select {
	case <-prepStarted:
	case <-ctx.Done():
		t.Fatal("webmail session preparer did not start")
	}

	// While account 1 is inside EnsureHMEConnection (holding locks[1]), account 2 MUST acquire the sole syncSlot immediately.
	if err := m.SyncAccountWithTimeout(ctx, 2); err != nil {
		t.Fatalf("account 2 starved while account 1 prepared webmail session: %v", err)
	}
	if !imap2Done.Load() {
		t.Fatal("account 2 IMAP fetch did not execute")
	}

	// Start SeenWorker on account 1 concurrently (acquires locks[1] -> imapLocks[1] -> syncSlots).
	seenWorker := NewSeenWorker(repo, plainCipher{}, regressionMarker{}, m, nil, time.Minute)
	seenDone := make(chan error, 1)
	go func() {
		_, err := seenWorker.processPending(ctx)
		seenDone <- err
	}()

	// Release Webmail prepare; both Webmail sync and SeenWorker MUST finish without AB-BA deadlock.
	time.Sleep(20 * time.Millisecond)
	close(releasePrep)

	if err := <-sync1ErrCh; err != nil {
		t.Fatalf("account 1 webmail probe sync failed: %v", err)
	}
	if err := <-seenDone; err != nil && !errors.Is(err, ErrSyncDeferred) && !errors.Is(err, ErrAccountQuarantined) {
		t.Fatalf("seen worker failed or deadlocked: %v", err)
	}
	if prepCalls.Load() < 1 {
		t.Fatalf("expected webmail preparer to be called, got %d", prepCalls.Load())
	}
}

func TestNativeReceiveModeNeverSilentlyFallsBackToWebmail(t *testing.T) {
	repo := newSyncerRegressionRepo()
	repo.accounts[1] = domain.Account{ID: 1, Email: "native@icloud.com", Enabled: true, ReceiveMode: domain.ReceiveModeNative}
	repo.aliases[1] = []domain.Alias{{ID: 11, AccountID: 1, Address: "a1@icloud.com", Enabled: true}}

	fetcher := &regressionFetcher{
		fetchFn: func(_ context.Context, _ domain.Account, _ string, _ []domain.Alias, _ *domain.IMAPSyncState, _ map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
			return domain.MailboxSyncResult{}, domain.ErrNativeMailUnavailable
		},
	}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 1)
	var prepCalls, webAcctCalls, webAliasCalls atomic.Int32
	m.SetWebMailSessionPreparer(func(context.Context, int64) error {
		prepCalls.Add(1)
		return nil
	})
	m.SetAccountWebMailFetcher(func(context.Context, domain.Account, []domain.Alias) (domain.MailboxSyncResult, error) {
		webAcctCalls.Add(1)
		return domain.MailboxSyncResult{}, nil
	})
	m.SetWebMailFetcher(func(context.Context, domain.Account, domain.Alias, []domain.Alias) (domain.MailboxSyncResult, error) {
		webAliasCalls.Add(1)
		return domain.MailboxSyncResult{}, nil
	})

	err := m.SyncAccountWithTimeout(context.Background(), 1)
	if !errors.Is(err, domain.ErrNativeMailUnavailable) {
		t.Fatalf("expected ErrNativeMailUnavailable, got %v", err)
	}
	if prepCalls.Load() != 0 || webAcctCalls.Load() != 0 || webAliasCalls.Load() != 0 {
		t.Fatalf("native failure must never wake legacy webmail: prep=%d acct=%d alias=%d", prepCalls.Load(), webAcctCalls.Load(), webAliasCalls.Load())
	}
	if err := m.syncNativeGatewayAccount(context.Background(), repo.accounts[1], repo.aliases[1]); !errors.Is(err, domain.ErrNativeMailUnavailable) {
		t.Fatalf("expected syncNativeGatewayAccount to reject native account, got %v", err)
	}
}

func TestForwardDrainCleansTempFilesAndPausesStaticAuthFailure(t *testing.T) {
	tmpDir := t.TempDir()
	pendingTmp := filepath.Join(tmpDir, "pending.eml.tmp")
	archivedTmp := filepath.Join(tmpDir, "archived.eml.tmp")
	if err := os.WriteFile(pendingTmp, []byte("pending"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(archivedTmp, []byte("archived"), 0o600); err != nil {
		t.Fatal(err)
	}

	ownerID := int64(1)
	receiverID := int64(50)
	until := time.Now().Add(time.Hour)
	repo := newSyncerRegressionRepo()
	repo.accounts[1] = domain.Account{ID: 1, Email: "u@icloud.com", Enabled: true, ReceiveMode: domain.ReceiveModeNative, MailboxType: domain.MailboxTypeICloud}
	repo.aliases[1] = []domain.Alias{{ID: 10, AccountID: 1, Address: "a@icloud.com", Enabled: true}}
	repo.receivers[receiverID] = domain.MailReceiver{
		ID: receiverID, Enabled: true, Shared: true, ReceiverType: domain.ReceiveModeNative,
		OwnerAccountID: &ownerID, SourceVersion: 1,
	}
	repo.routes[1] = []domain.ForwardRoute{{AccountID: 1, State: store.ForwardRouteDraining, ReceiverID: &receiverID, DrainUntil: &until}}
	repo.applyForwardErr = errors.New("apply failed")

	fetcher := &regressionFetcher{
		sharedFetchFn: func(context.Context, domain.MailReceiver, domain.Account, string, []domain.Alias, *domain.IMAPSyncState) (mail.SharedReceiverBatch, error) {
			return mail.SharedReceiverBatch{
				State:    domain.IMAPSyncState{AccountID: 1, UIDValidity: 1, LastUID: 2},
				Messages: []domain.ArchivedMessage{{AccountID: 1, UID: 2, AliasIDs: []int64{10}, RawMIMEPath: archivedTmp}},
				Pending:  []mail.SharedPendingMessage{{UID: 1, RawMIMEPath: pendingTmp}},
			}, nil
		},
	}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 2)
	if err := m.SyncForwardDrains(context.Background(), 1); err == nil {
		t.Fatal("expected ApplyForwardDrain error")
	}
	if _, err := os.Stat(pendingTmp); !os.IsNotExist(err) {
		t.Fatalf("pending temp file leaked: %v", err)
	}
	if _, err := os.Stat(archivedTmp); !os.IsNotExist(err) {
		t.Fatalf("archived temp file leaked on failed publish: %v", err)
	}

	// Now test static IMAP forward drain auth failure backoff.
	staticRecvID := int64(51)
	repo.receivers[staticRecvID] = domain.MailReceiver{
		ID: staticRecvID, Enabled: true, ReceiverType: domain.ReceiveModeIMAP, SourceVersion: 1,
		IMAPHost: "imap.mail.icloud.com", IMAPPort: 993, IMAPUsername: "bad@icloud.com", PasswordCiphertext: "badpw",
	}
	repo.routes[1] = []domain.ForwardRoute{{AccountID: 1, State: store.ForwardRouteDraining, ReceiverID: &staticRecvID, DrainUntil: &until}}
	var fetchCalls atomic.Int32
	fetcher.fetchFn = func(context.Context, domain.Account, string, []domain.Alias, *domain.IMAPSyncState, map[int64]domain.MailboxSnapshotPosition) (domain.MailboxSyncResult, error) {
		fetchCalls.Add(1)
		return domain.MailboxSyncResult{}, errors.New("imap: NO [AUTHENTICATIONFAILED] Invalid credentials")
	}
	err1 := m.SyncForwardDrains(context.Background(), 1)
	if !errors.Is(err1, domain.ErrIMAPAuthenticationPaused) {
		t.Fatalf("first auth failure should wrap ErrIMAPAuthenticationPaused, got %v", err1)
	}
	err2 := m.SyncForwardDrains(context.Background(), 1)
	if !errors.Is(err2, domain.ErrIMAPAuthenticationPaused) {
		t.Fatalf("second attempt should stay paused, got %v", err2)
	}
	if fetchCalls.Load() != 1 {
		t.Fatalf("expected static IMAP auth failure to stop replay after 1 attempt, got %d", fetchCalls.Load())
	}
}

func TestMailboxEventsAndSeenWorkerConvergeStaticAuthFailureAndRespectEgressGuard(t *testing.T) {
	base := newSyncerRegressionRepo()
	base.accounts[1] = domain.Account{
		ID: 1, Email: "static@example.com", Enabled: true, ReceiveMode: domain.ReceiveModeIMAP,
		IMAPUsername: "static@example.com", PasswordCiphertext: "secret-pw", UpdatedAt: time.Now().UTC(),
	}
	base.seenTasks[1] = []domain.SeenTask{{AccountID: 1, UIDValidity: 1, UID: 7}}
	repo := &syncerRegressionSelfHealRepo{syncerRegressionRepo: base}

	// MailboxEvents with selfHealRepository MUST still stop replaying static IMAP password on auth failure.
	var watchCalls atomic.Int32
	var syncCalls atomic.Int32
	events := NewMailboxEvents(repo, plainCipher{}, func(context.Context, domain.Account, string, func()) error {
		watchCalls.Add(1)
		return errors.New("imap: NO [AUTHENTICATIONFAILED] bad app password")
	}, func(context.Context, int64) error {
		syncCalls.Add(1)
		return nil
	}, nil)
	events.retryMinimum = 5 * time.Millisecond
	events.retryMaximum = 10 * time.Millisecond
	events.runAccount(context.Background(), base.accounts[1], &mailboxWatchState{})
	if watchCalls.Load() != 1 || syncCalls.Load() != 1 {
		t.Fatalf("expected static password watch to stop after 1 auth failure, got watch=%d sync=%d", watchCalls.Load(), syncCalls.Load())
	}

	// SeenWorker: egressGuard blocks MarkSeen before outbound call.
	m := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 1)
	var markCalls atomic.Int32
	seenWorker := NewSeenWorker(repo, plainCipher{}, regressionMarker{
		fn: func(context.Context, domain.Account, string, uint32, []uint32) error {
			markCalls.Add(1)
			return errors.New("AUTHENTICATIONFAILED Authorization: Bearer supersecret12345 secret-pw")
		},
	}, m, nil, 10*time.Millisecond)
	seenWorker.SetEgressGuard(func(context.Context, int64) error {
		return errors.New("panic stop active")
	})
	if _, err := seenWorker.processPending(context.Background()); err == nil || !strings.Contains(err.Error(), "panic stop") {
		t.Fatalf("expected egress guard error, got %v", err)
	}
	if markCalls.Load() != 0 {
		t.Fatalf("MarkSeen must not run when egress guard blocks, calls=%d", markCalls.Load())
	}

	// Disable guard -> MarkSeen fails auth -> LastSyncError is redacted & retryAfter is pushed far out.
	seenWorker.SetEgressGuard(nil)
	delete(seenWorker.retryAfter, 1)
	seenWorker.authFailureRetryDelay = time.Hour
	if _, err := seenWorker.processPending(context.Background()); err == nil {
		t.Fatal("expected auth failure from MarkSeen")
	}
	recorded := base.lastFailureMsg[1]
	if strings.Contains(recorded, "supersecret12345") || strings.Contains(recorded, "secret-pw") {
		t.Fatalf("seen worker persisted unredacted credentials: %q", recorded)
	}
	if time.Until(seenWorker.retryAfter[1]) < 30*time.Minute {
		t.Fatalf("expected long auth failure backoff, got %v", time.Until(seenWorker.retryAfter[1]))
	}
}

func TestLastSyncErrorRedaction(t *testing.T) {
	repo := newSyncerRegressionRepo()
	acc := domain.Account{
		ID: 1, Email: "victim@icloud.com", IMAPUsername: "victim@icloud.com",
		PasswordCiphertext: "enc-pass-999", AppleLoginID: "victim@icloud.com", UpdatedAt: time.Now().UTC(),
	}
	m := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 1)
	rec := newFailureRecorder(m, context.Background(), 1, acc.UpdatedAt)
	rec.account = &acc
	defer rec.close()
	rec.record(errors.New("upstream failed: Authorization: Bearer eyJhbGciOiJIUzI1NiJ9 scnt=abc12345 https://proxyuser:proxypass@1.2.3.4:8080/ for victim@icloud.com enc-pass-999"))
	got := repo.lastFailureMsg[1]
	for _, leak := range []string{"eyJhbGciOiJIUzI1NiJ9", "abc12345", "proxyuser", "proxypass", "victim@icloud.com", "enc-pass-999"} {
		if strings.Contains(got, leak) {
			t.Fatalf("persisted LastSyncError leaked %q in %q", leak, got)
		}
	}
}

func TestNativeFallbackPerAliasFairness(t *testing.T) {
	repo := newSyncerRegressionRepo()
	acc := domain.Account{ID: 1, Email: "webmail@icloud.com", Enabled: true, ReceiveMode: domain.ReceiveModeWebmail}
	aliases := []domain.Alias{
		{ID: 1, AccountID: 1, Address: "one@icloud.com", Enabled: true},
		{ID: 2, AccountID: 1, Address: "two@icloud.com", Enabled: true},
		{ID: 3, AccountID: 1, Address: "three@icloud.com", Enabled: true},
	}
	m := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 1)
	var visited []int64
	m.SetWebMailFetcher(func(_ context.Context, _ domain.Account, alias domain.Alias, _ []domain.Alias) (domain.MailboxSyncResult, error) {
		visited = append(visited, alias.ID)
		switch alias.ID {
		case 1:
			return domain.MailboxSyncResult{HasMore: true}, nil
		case 2:
			return domain.MailboxSyncResult{}, errors.New("alias 2 failed")
		default:
			return domain.MailboxSyncResult{}, nil
		}
	})
	err := m.syncNativeGatewayAccount(context.Background(), acc, aliases)
	if err == nil || !strings.Contains(err.Error(), "alias 2 failed") {
		t.Fatalf("expected joined alias 2 error, got %v", err)
	}
	if len(visited) != 3 || visited[0] != 1 || visited[1] != 2 || visited[2] != 3 {
		t.Fatalf("expected all 3 aliases to be visited fairly, got %v", visited)
	}
}

type bulkSeenCountingRepo struct {
	*syncerRegressionRepo
	listAccountsCalls atomic.Int32
	listTasksCalls    atomic.Int32
	getAccountCalls   atomic.Int32
}

func (r *bulkSeenCountingRepo) ListAccounts(context.Context) ([]domain.Account, error) {
	r.listAccountsCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]domain.Account, 0, len(r.accounts))
	for _, acc := range r.accounts {
		out = append(out, acc)
	}
	return out, nil
}

func (r *bulkSeenCountingRepo) GetAccount(ctx context.Context, id int64) (domain.Account, error) {
	r.getAccountCalls.Add(1)
	return r.syncerRegressionRepo.GetAccount(ctx, id)
}

func (r *bulkSeenCountingRepo) ListSeenTasks(ctx context.Context, accountID int64, limit int) ([]domain.SeenTask, error) {
	r.listTasksCalls.Add(1)
	return r.syncerRegressionRepo.ListSeenTasks(ctx, accountID, limit)
}

func TestSeenWorkerBatchPreloadsNonReceiverAccounts(t *testing.T) {
	base := newSyncerRegressionRepo()
	const totalAccounts = 120
	for i := int64(1); i <= totalAccounts; i++ {
		base.accounts[i] = domain.Account{
			ID:                 i,
			Email:              "acct@example.com",
			Enabled:            true,
			ReceiveMode:        domain.ReceiveModeIMAP,
			IMAPUsername:       "acct@example.com",
			PasswordCiphertext: "pw",
		}
		base.seenTasks[i] = []domain.SeenTask{{AccountID: i, UIDValidity: 1, UID: uint32(100 + i)}}
	}
	repo := &bulkSeenCountingRepo{syncerRegressionRepo: base}
	m := New(repo, plainCipher{}, &regressionFetcher{}, nil, time.Minute, 16)
	var marked atomic.Int32
	w := NewSeenWorker(repo, plainCipher{}, regressionMarker{
		fn: func(context.Context, domain.Account, string, uint32, []uint32) error {
			marked.Add(1)
			return nil
		},
	}, m, nil, time.Minute)
	w.batchSize = 1

	more, err := w.processPending(context.Background())
	if err != nil {
		t.Fatalf("processPending failed: %v", err)
	}
	if !more {
		t.Fatalf("expected more=true when batchSize=1 matched 1 task per account")
	}
	if marked.Load() != totalAccounts {
		t.Fatalf("expected %d MarkSeen calls, got %d", totalAccounts, marked.Load())
	}
	if repo.listAccountsCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 bulk ListAccounts preload, got %d", repo.listAccountsCalls.Load())
	}
	// Each account only lists seen tasks once (inside the execution lock),
	// never once before lock + once under lock.
	if repo.listTasksCalls.Load() != totalAccounts {
		t.Fatalf("expected %d ListSeenTasks calls (only under lock), got %d", totalAccounts, repo.listTasksCalls.Load())
	}
}

func TestWaitAliasDemandCancelDoesNotDeleteNewFlight(t *testing.T) {
	m := New(newSyncerRegressionRepo(), plainCipher{}, &regressionFetcher{}, nil, time.Minute, 1)
	oldFlight := &aliasDemandFlight{
		done:     make(chan struct{}),
		finished: time.Now(),
		waiters:  1,
		cancel:   func() {},
	}
	newFlight := &aliasDemandFlight{
		done:    make(chan struct{}),
		waiters: 1,
		cancel:  func() {},
	}
	m.demandFlights = map[int64]*aliasDemandFlight{99: newFlight}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := m.waitAliasDemand(ctx, 99, oldFlight); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if m.demandFlights[99] != newFlight {
		t.Fatal("canceling old finished flight must not delete replacement flight")
	}
}

func TestSharedPasswordReceiverPinsProxyAndEvictionCancelsActiveWorker(t *testing.T) {
	repo := newSyncerRegressionRepo()
	receiverID := int64(77)
	ownerID := int64(1)
	repo.receivers[receiverID] = domain.MailReceiver{
		ID: receiverID, Shared: true, Enabled: true, SourceVersion: 1,
		ReceiverType: domain.ReceiveModeIMAP, OwnerAccountID: &ownerID,
		IMAPHost: "imap.example.com", IMAPPort: 993, IMAPUsername: "shared@example.com",
	}
	repo.accounts[1] = domain.Account{
		ID: 1, Email: "owner@example.com", Enabled: true, ReceiverID: &receiverID, ReceiveMode: domain.ReceiveModeIMAP,
		Proxy: &domain.AccountProxyConfig{AccountID: 1, Enabled: true, EndpointCiphertext: "owner-proxy"},
	}
	repo.accounts[2] = domain.Account{
		ID: 2, Email: "member@example.com", Enabled: true, ReceiverID: &receiverID, ReceiveMode: domain.ReceiveModeIMAP,
		Proxy: &domain.AccountProxyConfig{AccountID: 2, Enabled: true, EndpointCiphertext: "member-proxy"},
	}

	pinned, err := pinSharedReceiverAccount(context.Background(), repo, repo.receivers[receiverID], repo.accounts[2])
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Proxy == nil || pinned.Proxy.EndpointCiphertext != "owner-proxy" {
		t.Fatalf("expected shared receiver proxy pinned to owner, got %+v", pinned.Proxy)
	}

	// Eviction must cascade to -receiverID and invoke eviction hook (ActiveReceiver.CancelAccount).
	fetcher := &regressionFetcher{}
	m := New(repo, plainCipher{}, fetcher, nil, time.Minute, 1)
	var hooked atomic.Int64
	m.SetAccountEvictionHook(func(id int64) { hooked.Store(id) })
	m.EvictAccountConnection(2)
	if hooked.Load() != 2 {
		t.Fatalf("expected eviction hook for account 2, got %d", hooked.Load())
	}
	foundShared := false
	for _, id := range fetcher.evicted {
		if id == -receiverID {
			foundShared = true
		}
	}
	if !foundShared {
		t.Fatalf("expected cascaded eviction for shared receiver -%d, got %v", receiverID, fetcher.evicted)
	}
}
