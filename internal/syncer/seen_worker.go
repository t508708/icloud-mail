package syncer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"icloud-api/internal/domain"
	"icloud-api/internal/mail"
)

const (
	defaultSeenTaskBatchSize        = 256
	defaultSeenAccountWorkers       = 16
	defaultSeenPollInterval         = time.Minute
	defaultSeenAcquireTimeout       = 30 * time.Second
	defaultSeenOperationTimeout     = 2 * time.Minute
	defaultSeenAuthFailureRetryWait = 30 * time.Minute
)

// SeenTaskRepository persists the durable handoff between a successful API
// read and the asynchronous IMAP flag update.
type SeenTaskRepository interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	ListSeenTaskAccountIDs(context.Context) ([]int64, error)
	ListSeenTasks(context.Context, int64, int) ([]domain.SeenTask, error)
	DeleteSeenTasks(context.Context, int64, uint32, []uint32) error
}

type receiverSeenRepository interface {
	ListReceiverSeenTaskAccountIDs(context.Context) ([]int64, error)
	ListReceiverSeenSources(context.Context, int64) ([]domain.MailReceiver, error)
	ListReceiverSeenTasks(context.Context, int64, int64, int64, int) ([]domain.SeenTask, error)
	DeleteForwardDrainSeenTasks(context.Context, int64, int64, int64, uint32, []uint32) error
}

// SeenSyncFailureRecorder is optional for lightweight repositories. The store
// implementation compares UpdatedAt before persisting, so stale credentials
// cannot have their newer account state overwritten by an old IMAP failure.
type SeenSyncFailureRecorder interface {
	RecordMailboxSyncFailure(context.Context, int64, time.Time, string, time.Time) error
}

type SeenMarker interface {
	MarkSeen(context.Context, domain.Account, string, uint32, []uint32) error
}

type SeenAccountLocker interface {
	WithAccountIMAPSlot(context.Context, int64, func() error) error
}

type SeenWorker struct {
	repo                    SeenTaskRepository
	cipher                  CredentialCipher
	DecryptAccountPassword  func(accountID int64, ct string) (string, error)
	DecryptReceiverPassword func(receiverID int64, ct string) (string, error)
	marker                  SeenMarker
	locker                  SeenAccountLocker
	egressGuard             func(context.Context, int64) error
	logger                  *slog.Logger
	interval                time.Duration
	authFailureRetryDelay   time.Duration
	batchSize               int
	accountWorkers          int
	acquireTimeout          time.Duration
	operationTimeout        time.Duration
	notifications           chan struct{}
	retryAfter              map[int64]time.Time
}

func NewSeenWorker(
	repo SeenTaskRepository,
	cipher CredentialCipher,
	marker SeenMarker,
	locker SeenAccountLocker,
	logger *slog.Logger,
	interval time.Duration,
) *SeenWorker {
	if logger == nil {
		logger = slog.Default()
	}
	if interval <= 0 {
		interval = defaultSeenPollInterval
	}
	return &SeenWorker{
		repo:                  repo,
		cipher:                cipher,
		marker:                marker,
		locker:                locker,
		logger:                logger,
		interval:              interval,
		authFailureRetryDelay: defaultSeenAuthFailureRetryWait,
		batchSize:             defaultSeenTaskBatchSize,
		accountWorkers:        defaultSeenAccountWorkers,
		acquireTimeout:        defaultSeenAcquireTimeout,
		operationTimeout:      defaultSeenOperationTimeout,
		notifications:         make(chan struct{}, 1),
		retryAfter:            make(map[int64]time.Time),
	}
}

// SetEgressGuard installs a panic-stop / anti-ban gate checked before any
// outbound IMAP MarkSeen call.
func (w *SeenWorker) SetEgressGuard(guard func(context.Context, int64) error) {
	w.egressGuard = guard
}

func (w *SeenWorker) checkMarkSeenAllowed(ctx context.Context, accountID int64) error {
	if accountID > 0 && isAccountSelfHealIsolated(ctx, w.repo, accountID) {
		return ErrAccountQuarantined
	}
	if w.egressGuard != nil && accountID > 0 {
		if err := w.egressGuard(ctx, accountID); err != nil {
			return err
		}
	}
	return nil
}

func (w *SeenWorker) SetDecryptAccountPassword(decrypt func(accountID int64, ct string) (string, error)) {
	w.DecryptAccountPassword = decrypt
}

func (w *SeenWorker) SetDecryptReceiverPassword(decrypt func(receiverID int64, ct string) (string, error)) {
	w.DecryptReceiverPassword = decrypt
}

func (w *SeenWorker) decryptAccountPassword(account domain.Account) (string, error) {
	return decryptAccountPasswordWith(w.cipher, w.DecryptAccountPassword, account)
}

func (w *SeenWorker) decryptReceiverPassword(receiver domain.MailReceiver) (string, error) {
	return decryptReceiverPasswordWith(w.cipher, w.DecryptReceiverPassword, receiver)
}

// SetOperationTimeout sets the total budget for one account after it has
// acquired both its account lock and a global IMAP slot.
func (w *SeenWorker) SetOperationTimeout(timeout time.Duration) {
	if timeout > 0 {
		w.operationTimeout = timeout
	}
}

// Notify wakes the worker after a request commits a new task. Notifications
// coalesce so an API request never waits for the worker.
func (w *SeenWorker) Notify() {
	select {
	case w.notifications <- struct{}{}:
	default:
	}
}

// Run drains work immediately at startup, then wakes on either a notification
// or the polling interval. A completely successful full batch is followed by
// another batch without waiting.
func (w *SeenWorker) Run(ctx context.Context) {
	for {
		more, err := w.processPending(ctx)
		if err != nil && ctx.Err() == nil {
			w.logger.Warn("process pending IMAP seen tasks", "error", err)
		}
		if ctx.Err() != nil {
			return
		}
		if more {
			continue
		}
		if !w.wait(ctx) {
			return
		}
	}
}

func (w *SeenWorker) wait(ctx context.Context) bool {
	delay := w.interval
	now := time.Now()
	for _, retryAt := range w.retryAfter {
		untilRetry := retryAt.Sub(now)
		if untilRetry <= 0 {
			delay = 0
			break
		}
		if untilRetry < delay {
			delay = untilRetry
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-w.notifications:
		return true
	case <-timer.C:
		return true
	}
}

func (w *SeenWorker) processPending(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	accountIDs, err := w.repo.ListSeenTaskAccountIDs(ctx)
	if err != nil {
		return false, fmt.Errorf("list accounts with pending IMAP seen tasks: %w", err)
	}
	if repo, ok := w.repo.(receiverSeenRepository); ok {
		ids, err := repo.ListReceiverSeenTaskAccountIDs(ctx)
		if err != nil {
			return false, err
		}
		accountIDs = append(accountIDs, ids...)
	}
	if len(accountIDs) == 0 {
		clear(w.retryAfter)
		return false, nil
	}
	present := make(map[int64]struct{}, len(accountIDs))
	for _, accountID := range accountIDs {
		present[accountID] = struct{}{}
	}
	for accountID := range w.retryAfter {
		if _, exists := present[accountID]; !exists {
			delete(w.retryAfter, accountID)
		}
	}

	type pendingAccount struct {
		work      *seenAccountBatch
		taskCount int
	}
	type accountResult struct {
		accountID int64
		taskCount int
		err       error
	}

	var processErrors []error
	candidateIDs := make([]int64, 0, len(accountIDs))
	considered := make(map[int64]struct{}, len(accountIDs))
	now := time.Now()
	for _, accountID := range accountIDs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, duplicate := considered[accountID]; duplicate {
			continue
		}
		considered[accountID] = struct{}{}
		if retryAt, deferred := w.retryAfter[accountID]; deferred && now.Before(retryAt) {
			continue
		}
		delete(w.retryAfter, accountID)
		candidateIDs = append(candidateIDs, accountID)
	}

	_, hasReceiverRepo := w.repo.(receiverSeenRepository)
	accountsByID, preloaded := w.preloadAccounts(ctx, candidateIDs)
	pendingAccounts := make([]pendingAccount, 0, len(candidateIDs))
	for _, accountID := range candidateIDs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if hasReceiverRepo {
			account, ok := accountsByID[accountID]
			if !ok {
				var err error
				account, err = w.repo.GetAccount(ctx, accountID)
				if err != nil {
					processErrors = append(processErrors, err)
					w.deferAccount(accountID)
					continue
				}
			}
			if account.ReceiverID != nil {
				// Receiver tasks resolve their own source under the account lock.
				// The current binding may differ from the queued source.
				pendingAccounts = append(pendingAccounts, pendingAccount{work: &seenAccountBatch{id: accountID, receiverQueue: true}})
				continue
			}
		} else if preloaded {
			if _, ok := accountsByID[accountID]; !ok {
				if _, err := w.repo.GetAccount(ctx, accountID); err != nil {
					processErrors = append(processErrors, err)
					w.deferAccount(accountID)
					continue
				}
			}
		}
		// Non-receiver accounts skip redundant pre-lock DB round trips
		// (GetAccount/readSeenSource/ListSeenTasks/readSeenSource) and perform
		// authoritative source & task loading once under the execution lock.
		pendingAccounts = append(pendingAccounts, pendingAccount{
			work: &seenAccountBatch{id: accountID},
		})
	}

	// Use a bounded worker pool so a large pending-account set cannot create one
	// goroutine per account. The locker remains responsible for the per-account
	// lock and global IMAP connection limit.
	results := make([]accountResult, len(pendingAccounts))
	workerCount := min(w.accountWorkers, len(pendingAccounts))
	if workerCount < 1 {
		workerCount = 1
	}
	jobs := make(chan int, workerCount)
	var wg sync.WaitGroup
	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				pending := pendingAccounts[index]
				err := w.processAccount(ctx, pending.work)
				taskCount := pending.taskCount
				if pending.work.receiverMore {
					taskCount = w.batchSize
				} else if pending.work.processedTasks > taskCount {
					taskCount = pending.work.processedTasks
				}
				results[index] = accountResult{
					accountID: pending.work.id,
					taskCount: taskCount,
					err:       err,
				}
			}
		}()
	}
	for index := range pendingAccounts {
		jobs <- index
	}
	close(jobs)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return false, err
	}

	more := false
	for _, result := range results {
		if result.err != nil {
			processErrors = append(
				processErrors,
				fmt.Errorf("account %d: %w", result.accountID, result.err),
			)
			if domain.IsIMAPAuthenticationFailure(result.err.Error()) || errors.Is(result.err, domain.ErrIMAPAuthenticationPaused) {
				delay := max(w.interval*30, w.authFailureRetryDelay)
				w.deferAccountFor(result.accountID, delay)
			} else {
				w.deferAccount(result.accountID)
			}
			continue
		}
		if result.taskCount >= w.batchSize {
			more = true
		}
	}
	if len(processErrors) != 0 {
		return more, errors.Join(processErrors...)
	}
	return more, nil
}

func (w *SeenWorker) deferAccount(accountID int64) {
	w.retryAfter[accountID] = time.Now().Add(w.interval)
}

func (w *SeenWorker) deferAccountFor(accountID int64, delay time.Duration) {
	if delay <= 0 {
		delay = w.interval
	}
	w.retryAfter[accountID] = time.Now().Add(delay)
}

type seenUIDBatch struct {
	uidValidity uint32
	uids        []uint32
	seen        map[uint32]struct{}
}

type seenAccountBatch struct {
	id             int64
	batches        []*seenUIDBatch
	source         *seenSource
	receiverQueue  bool
	receiverMore   bool
	processedTasks int
}

func (w *SeenWorker) preloadAccounts(ctx context.Context, accountIDs []int64) (map[int64]domain.Account, bool) {
	if len(accountIDs) == 0 {
		return nil, false
	}
	wanted := make(map[int64]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		wanted[id] = struct{}{}
	}
	if bulk, ok := w.repo.(interface {
		ListAccountsByIDs(context.Context, []int64) ([]domain.Account, error)
	}); ok {
		accounts, err := bulk.ListAccountsByIDs(ctx, accountIDs)
		if err == nil {
			byID := make(map[int64]domain.Account, len(accounts))
			for _, acc := range accounts {
				if _, ok := wanted[acc.ID]; ok {
					byID[acc.ID] = acc
				}
			}
			return byID, true
		}
	}
	if lister, ok := w.repo.(interface {
		ListAccounts(context.Context) ([]domain.Account, error)
	}); ok {
		accounts, err := lister.ListAccounts(ctx)
		if err == nil {
			byID := make(map[int64]domain.Account, len(wanted))
			for _, acc := range accounts {
				if _, ok := wanted[acc.ID]; ok {
					byID[acc.ID] = acc
				}
			}
			return byID, true
		}
	}
	return nil, false
}

type seenSource struct {
	account  domain.Account
	receiver *domain.MailReceiver
}

func (w *SeenWorker) readSeenSource(ctx context.Context, id int64) (seenSource, error) {
	a, err := w.repo.GetAccount(ctx, id)
	if err != nil {
		return seenSource{}, err
	}
	if a.ReceiverID != nil {
		value := *a.ReceiverID
		a.ReceiverID = &value
	}
	s := seenSource{account: a}
	if a.ReceiverID != nil {
		if repo, ok := w.repo.(interface {
			GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
		}); ok {
			r, err := repo.GetMailReceiver(ctx, *a.ReceiverID)
			if err != nil {
				return seenSource{}, err
			}
			if r.ID != *a.ReceiverID {
				return seenSource{}, ErrSyncDeferred
			}
			s.receiver = &r
		}
	}
	return s, nil
}

func sameSeenSource(a, b seenSource) bool {
	x, y := a.account, b.account
	if (x.ReceiverID == nil) != (y.ReceiverID == nil) || x.ReceiverID != nil && *x.ReceiverID != *y.ReceiverID {
		return false
	}
	if x.ID != y.ID || x.Enabled != y.Enabled || x.MailboxConfigVersion != y.MailboxConfigVersion || x.MailTransportVersion != y.MailTransportVersion ||
		x.ReceiveMode != y.ReceiveMode || x.Email != y.Email || x.IMAPHost != y.IMAPHost || x.IMAPPort != y.IMAPPort || x.IMAPUsername != y.IMAPUsername || x.PasswordCiphertext != y.PasswordCiphertext || x.MailboxType != y.MailboxType {
		return false
	}
	if (a.receiver == nil) != (b.receiver == nil) {
		return false
	}
	if a.receiver != nil {
		r, t := a.receiver, b.receiver
		if r.ID != t.ID || r.SourceVersion != t.SourceVersion || r.Enabled != t.Enabled || r.ReceiverType != t.ReceiverType || r.IMAPHost != t.IMAPHost || r.IMAPPort != t.IMAPPort || r.IMAPUsername != t.IMAPUsername || r.PasswordCiphertext != t.PasswordCiphertext {
			return false
		}
	}
	return true
}

func (w *SeenWorker) checkSeenSource(ctx context.Context, source seenSource) error {
	current, err := w.readSeenSource(ctx, source.account.ID)
	if err != nil {
		return err
	}
	if !sameSeenSource(source, current) {
		return ErrSyncDeferred
	}
	return nil
}

func groupSeenTasks(accountID int64, tasks []domain.SeenTask) (*seenAccountBatch, error) {
	account := &seenAccountBatch{id: accountID}
	batchIndexes := make(map[uint32]int)
	for _, task := range tasks {
		if task.AccountID != accountID {
			return nil, fmt.Errorf(
				"account %d: listed task belongs to account %d",
				accountID, task.AccountID,
			)
		}
		batchIndex, ok := batchIndexes[task.UIDValidity]
		if !ok {
			batchIndex = len(account.batches)
			batchIndexes[task.UIDValidity] = batchIndex
			account.batches = append(account.batches, &seenUIDBatch{
				uidValidity: task.UIDValidity,
				seen:        make(map[uint32]struct{}),
			})
		}
		batch := account.batches[batchIndex]
		if _, duplicate := batch.seen[task.UID]; duplicate {
			continue
		}
		batch.seen[task.UID] = struct{}{}
		batch.uids = append(batch.uids, task.UID)
	}
	return account, nil
}

func (w *SeenWorker) processAccount(ctx context.Context, work *seenAccountBatch) error {
	if work.receiverQueue {
		return w.processReceiverSeen(ctx, work)
	}
	prepare := func() error {
		if work.source == nil {
			source, err := w.readSeenSource(ctx, work.id)
			if err != nil {
				return err
			}
			work.source = &source
		}
		// Source-less receiver tasks stay queued for source-aware migration.
		if work.source.account.ReceiverID != nil {
			return ErrSyncDeferred
		}
		return w.processAccountIMAP(ctx, work)
	}
	// Legacy flag writes are remote mutations. Keep their source pinned by the
	// management lock, acquired before any IMAP slot; ordinary mail fetches use
	// the independent IMAP lock and validate their source when publishing.
	if locker, ok := w.locker.(interface {
		WithAccountLock(context.Context, int64, func() error) error
	}); ok {
		acquireCtx, cancel := context.WithTimeout(ctx, w.acquireTimeout)
		defer cancel()
		return locker.WithAccountLock(acquireCtx, work.id, func() error {
			return prepare()
		})
	}
	return prepare()
}

func (w *SeenWorker) processReceiverSeen(ctx context.Context, pending *seenAccountBatch) error {
	if locker, ok := w.locker.(interface {
		WithAccountLock(context.Context, int64, func() error) error
	}); ok {
		acquireCtx, cancel := context.WithTimeout(ctx, w.acquireTimeout)
		defer cancel()
		return locker.WithAccountLock(acquireCtx, pending.id, func() error {
			return w.processReceiverSeenIMAP(ctx, pending)
		})
	}
	return w.processReceiverSeenIMAP(ctx, pending)
}

// Receiver edits share the management lock. Read and pin connection settings
// only after acquiring it and the IMAP slot, then retain both through deletion.
func (w *SeenWorker) processReceiverSeenIMAP(ctx context.Context, pending *seenAccountBatch) error {
	accountID := pending.id
	repo := w.repo.(receiverSeenRepository)
	acquireCtx, cancel := context.WithTimeout(ctx, w.acquireTimeout)
	defer cancel()
	return w.locker.WithAccountIMAPSlot(acquireCtx, accountID, func() error {
		operationCtx, cancel := context.WithTimeout(ctx, w.operationTimeout)
		defer cancel()
		account, err := w.repo.GetAccount(operationCtx, accountID)
		if err != nil {
			return err
		}
		if !account.Enabled {
			return ErrSyncDeferred
		}
		if err := w.checkMarkSeenAllowed(operationCtx, account.ID); err != nil {
			return err
		}
		if account.ReceiverID == nil {
			// Legacy tasks retain the established source checks and locking.
			return nil
		}
		if account.Proxy != nil {
			proxy := *account.Proxy
			if proxy.AccountID == 0 {
				proxy.AccountID = account.ID
			}
			account.Proxy = &proxy
		}
		sources, err := repo.ListReceiverSeenSources(operationCtx, accountID)
		if err != nil {
			return err
		}
		var failures []error
		for _, receiver := range sources {
			if !receiverSeenAccountAllowed(receiver, account) {
				continue
			}
			if receiver.Shared {
				operation := func() error { return w.processSharedReceiverSeen(operationCtx, pending, account, receiver) }
				var err error
				if locker, ok := w.locker.(interface {
					WithReceiverLock(context.Context, int64, func() error) error
				}); ok {
					err = locker.WithReceiverLock(operationCtx, receiver.ID, operation)
				} else {
					err = ErrSyncDeferred
				}
				if err != nil {
					failures = append(failures, err)
				}
				continue
			}
			tasks, err := repo.ListReceiverSeenTasks(operationCtx, accountID, receiver.ID, receiver.SourceVersion, w.batchSize)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if len(tasks) >= w.batchSize {
				pending.receiverMore = true
			}
			work, err := groupSeenTasks(accountID, tasks)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if len(work.batches) == 0 {
				continue
			}
			if sources, ok := w.repo.(interface {
				GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
			}); ok {
				current, err := sources.GetMailReceiver(operationCtx, receiver.ID)
				if err != nil {
					failures = append(failures, err)
					continue
				}
				if current.ID != receiver.ID || current.SourceVersion != receiver.SourceVersion || !current.Enabled || !isIMAPReceiveMode(current.ReceiverType) || current.OwnerAccountID != nil && *current.OwnerAccountID != accountID {
					continue
				}
			}
			pinned := account
			pinned, err = nativeReceiverOwnerAccount(operationCtx, w.repo, receiver, pinned)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if pinned.Proxy != nil {
				proxy := *pinned.Proxy
				pinned.Proxy = &proxy
			}
			id := receiver.ID
			pinned.ReceiverID = &id
			pinned.ReceiveMode = receiver.ReceiverType
			pinned.IMAPHost, pinned.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
			pinned.IMAPUsername, pinned.PasswordCiphertext = receiver.IMAPUsername, receiver.PasswordCiphertext
			if pinned.IMAPUsername == "" {
				pinned.IMAPUsername = receiver.Email
			}
			password, err := w.decryptReceiverPassword(receiver)
			if err != nil {
				failures = append(failures, errors.New("receiver seen credentials unavailable"))
				continue
			}
			for _, batch := range work.batches {
				err := w.marker.MarkSeen(operationCtx, pinned, password, batch.uidValidity, batch.uids)
				var mismatch *mail.UIDValidityMismatchError
				if err != nil && !errors.As(err, &mismatch) {
					if receiver.ReceiverType != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error()) {
						failures = append(failures, fmt.Errorf("receiver seen authentication failed: %w", domain.ErrIMAPAuthenticationPaused))
					} else {
						failures = append(failures, errors.New("receiver seen write failed"))
					}
					break
				}
				if err := repo.DeleteForwardDrainSeenTasks(operationCtx, accountID, receiver.ID, receiver.SourceVersion, batch.uidValidity, batch.uids); err != nil {
					failures = append(failures, err)
					break
				}
			}
			password = ""
		}
		return errors.Join(failures...)
	})
}

func receiverSeenAccountAllowed(receiver domain.MailReceiver, account domain.Account) bool {
	if receiver.ID < 1 || receiver.SourceVersion < 1 || !receiver.Enabled || !isIMAPReceiveMode(receiver.ReceiverType) {
		return false
	}
	if receiver.Shared {
		return account.Enabled && account.ReceiverID != nil && *account.ReceiverID == receiver.ID
	}
	return receiver.OwnerAccountID == nil || *receiver.OwnerAccountID == account.ID
}

func (w *SeenWorker) processSharedReceiverSeen(ctx context.Context, pending *seenAccountBatch, account domain.Account, receiver domain.MailReceiver) error {
	repo := w.repo.(receiverSeenRepository)
	reader, ok := w.repo.(interface {
		GetMailReceiver(context.Context, int64) (domain.MailReceiver, error)
	})
	if !ok {
		return ErrSyncDeferred
	}
	check := func() error {
		current, err := reader.GetMailReceiver(ctx, receiver.ID)
		if err != nil {
			return err
		}
		fresh, err := w.repo.GetAccount(ctx, account.ID)
		if err != nil {
			return err
		}
		if !receiverSeenAccountAllowed(current, fresh) || !current.Shared || current.SourceVersion != receiver.SourceVersion || !current.UpdatedAt.Equal(receiver.UpdatedAt) || current.IMAPHost != receiver.IMAPHost || current.IMAPPort != receiver.IMAPPort || current.IMAPUsername != receiver.IMAPUsername || current.PasswordCiphertext != receiver.PasswordCiphertext {
			return ErrSyncDeferred
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	tasks, err := repo.ListReceiverSeenTasks(ctx, account.ID, receiver.ID, receiver.SourceVersion, w.batchSize)
	if err != nil {
		return err
	}
	work, err := groupSeenTasks(account.ID, tasks)
	if err != nil {
		return err
	}
	if len(tasks) >= w.batchSize {
		pending.receiverMore = true
	}
	if len(work.batches) == 0 {
		return nil
	}
	if err := w.checkMarkSeenAllowed(ctx, account.ID); err != nil {
		return err
	}
	if receiver.OwnerAccountID != nil && *receiver.OwnerAccountID > 0 && *receiver.OwnerAccountID != account.ID {
		if err := w.checkMarkSeenAllowed(ctx, *receiver.OwnerAccountID); err != nil {
			return err
		}
	}
	pinned := account
	pinned, err = pinSharedReceiverAccount(ctx, w.repo, receiver, pinned)
	if err != nil {
		return err
	}
	pinned.IMAPHost, pinned.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
	pinned.IMAPUsername, pinned.PasswordCiphertext = receiver.IMAPUsername, receiver.PasswordCiphertext
	pinned.ReceiveMode = receiver.ReceiverType
	if receiver.ReceiverType == domain.ReceiveModeNative {
		if receiver.OwnerAccountID == nil || *receiver.OwnerAccountID < 1 {
			return errors.New("native shared receiver owner is unavailable")
		}
		pinned.ID = *receiver.OwnerAccountID
	}
	if pinned.IMAPUsername == "" {
		pinned.IMAPUsername = receiver.Email
	}
	password, err := w.decryptReceiverPassword(receiver)
	if err != nil {
		return errors.New("shared receiver seen credentials unavailable")
	}
	defer func() { password = "" }()
	for _, batch := range work.batches {
		if err := check(); err != nil {
			return err
		}
		err := w.marker.MarkSeen(ctx, pinned, password, batch.uidValidity, batch.uids)
		var mismatch *mail.UIDValidityMismatchError
		if err != nil && !errors.As(err, &mismatch) {
			if receiver.ReceiverType != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(err.Error()) {
				return fmt.Errorf("shared receiver seen authentication failed: %w", domain.ErrIMAPAuthenticationPaused)
			}
			return errors.New("shared receiver seen write failed")
		}
		if err := check(); err != nil {
			return err
		}
		if err := repo.DeleteForwardDrainSeenTasks(ctx, account.ID, receiver.ID, receiver.SourceVersion, batch.uidValidity, batch.uids); err != nil {
			return err
		}
	}
	return nil
}

func (w *SeenWorker) processAccountIMAP(ctx context.Context, work *seenAccountBatch) error {
	acquireCtx, cancelAcquire := context.WithTimeout(ctx, w.acquireTimeout)
	defer cancelAcquire()
	return w.locker.WithAccountIMAPSlot(acquireCtx, work.id, func() error {
		operationCtx, cancel := context.WithTimeout(ctx, w.operationTimeout)
		defer cancel()

		if work.source == nil {
			source, err := w.readSeenSource(operationCtx, work.id)
			if err != nil {
				return err
			}
			work.source = &source
		} else if err := w.checkSeenSource(operationCtx, *work.source); err != nil {
			return err
		}
		// Configuration errors take precedence over an empty/replaced queue,
		// and must be reported before credentials or network work are touched.
		if _, err := accountMailTransport(operationCtx, w.repo, work.id); err != nil {
			return err
		}
		if work.source.account.ReceiverID != nil {
			return ErrSyncDeferred
		}
		// Re-read under execution locks. Never send a pre-lock UID batch using
		// a freshly loaded account's replacement connection settings.
		tasks, err := w.repo.ListSeenTasks(operationCtx, work.id, w.batchSize)
		if err != nil {
			return err
		}
		work.processedTasks = len(tasks)
		if err := w.checkSeenSource(operationCtx, *work.source); err != nil {
			return err
		}
		fresh, err := groupSeenTasks(work.id, tasks)
		if err != nil {
			return err
		}
		if len(fresh.batches) == 0 {
			return nil
		}
		account := work.source.account
		if receiver := work.source.receiver; receiver != nil {
			if !receiver.Enabled || !isIMAPReceiveMode(receiver.ReceiverType) {
				return ErrSyncDeferred
			}
			account.IMAPHost, account.IMAPPort = receiver.IMAPHost, receiver.IMAPPort
			account.ReceiveMode = receiver.ReceiverType
			account.IMAPUsername, account.PasswordCiphertext = receiver.IMAPUsername, receiver.PasswordCiphertext
			if account.IMAPUsername == "" {
				account.IMAPUsername = receiver.Email
			}
		}
		if !account.Enabled {
			return errors.New("account is disabled")
		}
		if err := w.checkMarkSeenAllowed(operationCtx, account.ID); err != nil {
			return err
		}
		transport, err := accountMailTransport(operationCtx, w.repo, account.ID)
		if err != nil {
			return err
		}
		if transport == "webmail" {
			return ErrSyncDeferred
		}
		if domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
			return domain.ErrIMAPAuthenticationPaused
		}
		var password string
		if work.source.receiver != nil {
			password, err = w.decryptReceiverPassword(*work.source.receiver)
		} else {
			password, err = w.decryptAccountPassword(account)
		}
		if err != nil {
			return fmt.Errorf("decrypt IMAP credential: %w", err)
		}
		defer func() { password = "" }()

		for _, batch := range fresh.batches {
			if err := w.checkSeenSource(operationCtx, *work.source); err != nil {
				return err
			}
			err := w.marker.MarkSeen(operationCtx, account, password, batch.uidValidity, batch.uids)
			if err != nil {
				var mismatch *mail.UIDValidityMismatchError
				if !errors.As(err, &mismatch) {
					if domain.IsIMAPAuthenticationFailure(err.Error()) {
						if recorder, ok := w.repo.(SeenSyncFailureRecorder); ok && !account.UpdatedAt.IsZero() {
							scrubbed := redactSyncErrorMessage(err.Error(), account.Email, account.IMAPUsername, account.PasswordCiphertext, account.AppleLoginID, password)
							if recordErr := recorder.RecordMailboxSyncFailure(operationCtx, work.id, account.UpdatedAt, scrubbed, time.Now().UTC()); recordErr != nil {
								w.logger.Error("记录 seen worker IMAP 认证失败状态失败", "account_id", work.id, "error", recordErr)
							}
						}
					}
					return fmt.Errorf("mark UIDs seen for UIDVALIDITY %d: %w", batch.uidValidity, err)
				}
				w.logger.Info(
					"discard obsolete IMAP seen tasks",
					"account_id", work.id,
					"expected_uid_validity", mismatch.Expected,
					"actual_uid_validity", mismatch.Actual,
					"count", len(batch.uids),
				)
			}
			if err := w.checkSeenSource(operationCtx, *work.source); err != nil {
				return err
			}
			if err := w.repo.DeleteSeenTasks(operationCtx, work.id, batch.uidValidity, batch.uids); err != nil {
				return fmt.Errorf("delete completed IMAP seen tasks for UIDVALIDITY %d: %w", batch.uidValidity, err)
			}
		}
		return nil
	})
}
