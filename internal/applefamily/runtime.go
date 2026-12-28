package applefamily

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

var (
	ErrRuntimeNotConfigured = errors.New("APPLE_RUNTIME_NOT_CONFIGURED")
	ErrRuntimeNotOwner      = errors.New("APPLE_RUNTIME_NOT_OWNER")
	ErrRuntimeDraining      = errors.New("APPLE_RUNTIME_DRAINING")
)

type runtimeAccount struct {
	// lease 记录首次领取的归属，续约只更新 stopAt。
	lease                 store.AccountRuntimeLease
	renewal               store.AccountLeaseRenewal
	stopTimer             *time.Timer
	stopAt                time.Time
	account               domain.Account
	group                 string
	ctx                   context.Context
	cancel                context.CancelFunc
	op                    chan struct{}
	done                  chan struct{}
	draining              bool
	restored              bool
	planDirty             bool
	seededPlanGeneration  uint64
	seedingPlanGeneration uint64
	seededWhileLocked     bool
	seededRiskUpdatedAt   time.Time
}

type runtimeState struct {
	service        *Service
	repo           runtimeRepository
	scheduler      scheduledRuntimeRepository
	ownerID        string
	ctx            context.Context
	cancel         context.CancelFunc
	done           chan struct{}
	now            func() time.Time
	budgets        *runtimeBudgets
	mu             sync.Mutex
	accounts       map[int64]*runtimeAccount
	states         map[int64]string
	stateTimes     map[int64]time.Time
	acquiring      map[int64]chan struct{}
	evicting       map[int64]int
	stopping       bool
	acquireWG      sync.WaitGroup
	accountWG      sync.WaitGroup
	jobWG          sync.WaitGroup
	slots          chan struct{}
	jobWake        chan struct{}
	nextAccount    int64
	planGeneration uint64
}

// StartRuntime 从持久资料恢复设备，由调用者的 ctx 控制运行周期。
func (s *Service) StartRuntime(ctx context.Context) error {
	if s.cfg.DeviceRuntimeMode == "remote" {
		return ErrRuntimeNotConfigured
	}
	ctx, releaseLifecycle, err := s.enterLifecycleContext(ctx)
	if err != nil {
		return err
	}
	defer releaseLifecycle()
	s.challengeMu.Lock()
	closed := s.closed
	s.challengeMu.Unlock()
	if closed {
		return ErrAccountUnavailable
	}
	repo, ok := s.repo.(scheduledRuntimeRepository)
	if !ok {
		return ErrRuntimeNotConfigured
	}
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	if s.runtime != nil {
		if s.runtime.ctx.Err() != nil {
			return ErrRuntimeDraining
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	r := &runtimeState{
		service: s, repo: repo, scheduler: repo, ownerID: uuid.NewString(), ctx: runCtx, cancel: cancel,
		done: make(chan struct{}), now: time.Now, budgets: newRuntimeBudgets(),
		accounts: make(map[int64]*runtimeAccount), states: make(map[int64]string),
		acquiring: make(map[int64]chan struct{}),
		slots:     make(chan struct{}, runtimeWorkerCount),
		jobWake:   make(chan struct{}, 1),
	}
	s.runtime = r
	go r.run()
	return nil
}

// notifyRuntimePlanChanged marks an account's runtime job plan dirty so newly
// authenticated or newly entitled accounts promptly seed missing maintenance
// jobs without waiting for a global generation bump or polling the database.
func (s *Service) notifyRuntimePlanChanged(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return
	}
	r.invalidateAccountSeed(accountID)
}

func (r *runtimeState) invalidateAccountSeed(accountID int64) {
	if r == nil || accountID <= 0 {
		return
	}
	r.mu.Lock()
	a := r.accounts[accountID]
	if a != nil && !a.draining && a.ctx.Err() == nil {
		a.planDirty = true
		a.seededPlanGeneration = 0
	}
	r.mu.Unlock()
	if a != nil {
		r.wakeJobs()
	}
}

func (s *Service) runtimeManaged() bool {
	s.apsMu.Lock()
	defer s.apsMu.Unlock()
	return s.runtime != nil
}

func (s *Service) stopRuntime() {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r != nil {
		r.cancel()
		<-r.done
	}
}

// EnsureRuntimeOwner 在账号操作锁外领取归属，可用于首次设备接入。
func (s *Service) EnsureRuntimeOwner(ctx context.Context, accountID int64) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		if s.cfg.DeviceRuntimeMode == "remote" {
			return ErrRuntimeNotOwner
		}
		return nil
	}
	r.acquire(ctx, accountID)
	r.wakeJobs()
	return r.fence(ctx, accountID)
}

// PrepareRuntimeAccount 让本机接码流程等待设备资料和 APS 恢复。
func (s *Service) PrepareRuntimeAccount(ctx context.Context, accountID int64) error {
	if err := s.EnsureRuntimeOwner(ctx, accountID); err != nil {
		return err
	}
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return nil
	}
	r.mu.Lock()
	a := r.accounts[accountID]
	r.mu.Unlock()
	if a == nil {
		return ErrRuntimeNotOwner
	}
	prepareCtx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(a.ctx, cancel)
	defer func() { stopCancel(); cancel() }()
	ctx = prepareCtx
	select {
	case <-a.op:
		defer func() { a.op <- struct{}{} }()
	case <-ctx.Done():
		return ctx.Err()
	case <-a.ctx.Done():
		return ErrRuntimeNotOwner
	}
	for {
		if err := r.fence(ctx, accountID); err != nil {
			return err
		}
		if delay := r.budgets.take(r.now(), a.group); delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-a.ctx.Done():
				timer.Stop()
				return ErrRuntimeNotOwner
			}
			continue
		}
		if err := r.prepareAccount(ctx, a); err != nil {
			return err
		}
		return r.ensureAPS(ctx, a, true)
	}
}

// EvictRuntimeAccount 结束旧账号资料对应的连接与认证流程，再允许后台重新领取。
func (s *Service) EvictRuntimeAccount(ctx context.Context, accountID int64) error {
	return s.evictRuntimeAccount(ctx, accountID, false)
}

// evictRuntimeAccountLocked 供已持有 lifecycle 读锁的内部调用方使用，避免嵌套获取 lifecycle 读锁导致写锁饥饿自死锁。
func (s *Service) evictRuntimeAccountLocked(ctx context.Context, accountID int64) error {
	return s.evictRuntimeAccount(ctx, accountID, true)
}

func (s *Service) evictRuntimeAccount(ctx context.Context, accountID int64, lifecycleHeld bool) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	var a *runtimeAccount
	if r != nil {
		r.mu.Lock()
		if r.evicting == nil {
			r.evicting = make(map[int64]int)
		}
		r.evicting[accountID]++
		pending := r.acquiring[accountID]
		a = r.accounts[accountID]
		if a != nil {
			a.cancel()
		}
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.evicting[accountID]--
			if r.evicting[accountID] == 0 {
				delete(r.evicting, accountID)
			}
			r.mu.Unlock()
		}()
		if pending != nil {
			select {
			case <-pending:
			case <-ctx.Done():
				return ctx.Err()
			}
			r.mu.Lock()
			a = r.accounts[accountID]
			if a != nil {
				a.cancel()
			}
			r.mu.Unlock()
		}
	}
	var stoppedWorker *apsWorker
	clearState := func() error {
		stoppedWorker = s.detachAPSWorker(accountID, true)
		s.removeChallenge(accountID)
		s.cancelMemberAdds(accountID)
		s.removeStoreChallenge(accountID, "")
		s.clearAccountCircles(accountID, "lease_lost")
		s.challengeMu.Lock()
		s.clearForwardingFlowLocked(accountID)
		s.challengeMu.Unlock()
		return nil
	}
	var err error
	if lifecycleHeld {
		err = s.withFamilySourceLocks(ctx, accountID, 0, clearState)
	} else {
		err = s.withAccountLock(ctx, accountID, clearState)
	}
	if err != nil {
		return err
	}
	if err := s.waitAPSWorkerStoppedContext(ctx, stoppedWorker); err != nil {
		return err
	}
	if a != nil && a.done != nil {
		select {
		case <-a.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if s.RuntimeAccountState(accountID) == "awaiting_handover" {
			return ErrRuntimeNotOwner
		}
	}
	return nil
}

// runtimeLeaseFence 在账号锁内调用，阻止过期持有者再次建立 APS。
func (s *Service) runtimeLeaseFence(ctx context.Context, accountID int64) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		if s.cfg.DeviceRuntimeMode == "remote" {
			return ErrRuntimeNotOwner
		}
		return nil
	}
	return r.fence(ctx, accountID)
}

// runtimeProvisionFence 在账号锁内调用；已有有效 APS 时严格校验本实例租约，
// 仅在首次签发或原有 APS 已停用/过期（allowUnowned=true）且数据库中不存在未关闭活跃租约时放行。
func (s *Service) runtimeProvisionFence(ctx context.Context, accountID int64, allowUnowned bool) error {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		if s.cfg.DeviceRuntimeMode == "remote" {
			return ErrRuntimeNotOwner
		}
		return nil
	}
	err := r.fence(ctx, accountID)
	if err == nil || !allowUnowned || !errors.Is(err, ErrRuntimeNotOwner) {
		return err
	}
	return r.fenceUnowned(ctx, accountID)
}

func (r *runtimeState) fenceUnowned(ctx context.Context, id int64) error {
	r.mu.Lock()
	a := r.accounts[id]
	if r.evicting[id] > 0 || (a != nil && a.draining) {
		r.mu.Unlock()
		return ErrRuntimeNotOwner
	}
	r.mu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, runtimeStoreTimeout)
	defer cancel()
	lease, err := r.repo.GetAccountLease(readCtx, id)
	if errors.Is(err, store.ErrNotFound) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.evicting[id] > 0 || (r.accounts[id] != nil && r.accounts[id].draining) {
			return ErrRuntimeNotOwner
		}
		return nil
	}
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.evicting[id] > 0 || (r.accounts[id] != nil && r.accounts[id].draining) {
		return ErrRuntimeNotOwner
	}
	if lease.OwnerID != "" && lease.ClosedAckAt.IsZero() {
		return ErrRuntimeNotOwner
	}
	return nil
}

func (r *runtimeState) fence(ctx context.Context, id int64) error {
	r.mu.Lock()
	a := r.accounts[id]
	if a == nil || r.evicting[id] > 0 || a.draining || a.ctx.Err() != nil || !r.now().Before(a.stopAt) {
		r.mu.Unlock()
		return ErrRuntimeNotOwner
	}
	epoch := a.lease.OwnerEpoch
	r.mu.Unlock()
	readCtx, cancel := context.WithTimeout(ctx, runtimeStoreTimeout)
	defer cancel()
	lease, err := r.repo.GetAccountLease(readCtx, id)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.accounts[id] != a || r.evicting[id] > 0 || a.draining || a.ctx.Err() != nil || !r.now().Before(a.stopAt) ||
		lease.OwnerID != r.ownerID || lease.OwnerEpoch != epoch || lease.Draining ||
		!lease.ClosedAckAt.IsZero() || !r.now().Before(lease.LeaseUntil.Add(-runtimeStopMargin)) {
		return ErrRuntimeNotOwner
	}
	return nil
}

// RuntimeAccountState 返回账号调度进度，供管理接口展示。
func (s *Service) RuntimeAccountState(accountID int64) string {
	s.apsMu.Lock()
	r := s.runtime
	s.apsMu.Unlock()
	if r == nil {
		return "stopped"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expireStateLocked(accountID, r.now())
	if state := r.states[accountID]; state != "" {
		return state
	}
	return "pending"
}

const runtimeStateHistoryLimit = 4096
const runtimeStateHistoryTTL = 5 * time.Minute

func (r *runtimeState) expireStateLocked(id int64, now time.Time) {
	if r.accounts[id] == nil && r.acquiring[id] == nil && now.Sub(r.stateTimes[id]) >= runtimeStateHistoryTTL {
		delete(r.states, id)
		delete(r.stateTimes, id)
	}
}

// Active owners keep their state; only the bounded recent history is expendable.
func (r *runtimeState) setStateLocked(id int64, state string) {
	if r.states == nil {
		r.states = make(map[int64]string)
	}
	if r.stateTimes == nil {
		r.stateTimes = make(map[int64]time.Time)
	}
	now := r.now()
	if len(r.states) >= runtimeStateHistoryLimit {
		var oldestID int64
		var oldest time.Time
		for other := range r.states {
			if other == id || r.accounts[other] != nil || r.acquiring[other] != nil {
				continue
			}
			r.expireStateLocked(other, now)
			if _, exists := r.states[other]; exists && (oldestID == 0 || r.stateTimes[other].Before(oldest)) {
				oldestID, oldest = other, r.stateTimes[other]
			}
		}
		if _, exists := r.states[id]; !exists && len(r.states) >= runtimeStateHistoryLimit {
			if oldestID != 0 {
				delete(r.states, oldestID)
				delete(r.stateTimes, oldestID)
			} else if r.accounts[id] == nil {
				return
			}
		}
	}
	r.states[id], r.stateTimes[id] = state, now
}

func (r *runtimeState) wakeJobs() {
	select {
	case r.jobWake <- struct{}{}:
	default:
	}
}

const runtimeJobIdle = 30 * time.Second

func (r *runtimeState) nextJobDelay() time.Duration {
	if len(r.slots) == cap(r.slots) {
		return runtimeJobIdle
	}
	r.mu.Lock()
	ids := make([]int64, 0, len(r.accounts))
	for id, a := range r.accounts {
		if !a.draining && a.ctx.Err() == nil && r.now().Before(a.stopAt) && len(a.op) > 0 {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	if len(ids) == 0 {
		return runtimeJobIdle
	}
	ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
	defer cancel()
	next, err := r.scheduler.NextAccountJobAt(ctx, ids)
	if err != nil || next.IsZero() {
		return runtimeJobIdle
	}
	return max(0, min(runtimeJobIdle, next.Sub(r.now())))
}

type scheduledRuntimeRepository interface {
	runtimeRepository
	SubscribeAccountJobs(chan struct{}) func()
	NextAccountJobAt(context.Context, []int64) (time.Time, error)
	DueAccountJobIDs(context.Context, []int64) ([]int64, error)
	RenewAccountLeasesBatch(context.Context, string, []store.AccountLeaseRenewal, time.Duration) (map[int64]time.Time, error)
}

var _ scheduledRuntimeRepository = (*store.Store)(nil)

func (r *runtimeState) run() {
	defer close(r.done)
	r.spreadRenewalJobs()
	unsubscribe := r.scheduler.SubscribeAccountJobs(r.jobWake)
	defer unsubscribe()
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(runtimeRenewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-r.ctx.Done():
				return
			case <-ticker.C:
				r.renewLeases()
			}
		}
	}()
	discovered := make(chan struct{})
	go func() {
		defer close(discovered)
		r.discoveryLoop()
	}()
	timer := time.NewTimer(runtimeJobIdle)
	defer timer.Stop()
	for {
		select {
		case <-r.ctx.Done():
			r.mu.Lock()
			r.stopping = true
			r.mu.Unlock()
			<-discovered
			<-renewDone
			r.acquireWG.Wait()
			r.accountWG.Wait()
			r.jobWG.Wait()
			return
		case <-timer.C:
		case <-r.jobWake:
		}
		r.reseedDirtyAccounts()
		delay := r.nextJobDelay()
		if delay == 0 {
			launched, minBudgetDelay := r.dispatchJobs()
			if launched == 0 && minBudgetDelay > 0 {
				delay = max(50*time.Millisecond, min(runtimeJobIdle, minBudgetDelay))
			} else {
				delay = r.nextJobDelay()
				if delay == 0 {
					if minBudgetDelay > 0 {
						delay = max(50*time.Millisecond, min(runtimeJobIdle, minBudgetDelay))
					} else {
						delay = time.Second
					}
				} // A due row may be locked by another transaction.
			}
		}
		timer.Reset(delay)
	}
}

func (r *runtimeState) spreadRenewalJobs() {
	repo, ok := r.repo.(interface {
		SpreadClusteredRuntimeJobs(context.Context, string, time.Duration, int, time.Duration) (int, error)
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
	defer cancel()
	n, err := repo.SpreadClusteredRuntimeJobs(ctx, RuntimeJobNativeRenewal, 10*time.Minute, 3, 8*time.Minute)
	if err != nil {
		slog.WarnContext(ctx, "runtime_renewal_spread_failed")
		return
	}
	slog.InfoContext(ctx, "runtime_renewal_spread", "rescheduled", n)
}

const (
	runtimeDiscoveryInterval     = 30 * time.Second
	runtimeIdleDiscoveryInterval = 10 * time.Minute
)

func (r *runtimeState) discoveryInterval(discovered int, ok bool) time.Duration {
	if ok && discovered == 0 && r.service != nil && !r.service.nativeProviderConfigured() {
		r.mu.Lock()
		activeAccounts := len(r.accounts)
		r.mu.Unlock()
		if activeAccounts == 0 {
			return runtimeJitter(runtimeIdleDiscoveryInterval)
		}
	}
	return runtimeJitter(runtimeDiscoveryInterval)
}

func (r *runtimeState) discoveryLoop() {
	nextSweep := r.now().Add(time.Hour)
	for {
		if now := r.now(); !now.Before(nextSweep) {
			r.service.cleanupOrphanBreakers(r.ctx, now)
			nextSweep = now.Add(time.Hour)
		}
		discovered, ok := r.discover()
		timer := time.NewTimer(r.discoveryInterval(discovered, ok))
		select {
		case <-r.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (r *runtimeState) discover() (int, bool) {
	cleanupCtx, cleanupCancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
	_ = r.repo.CleanupStaleAccountLeases(cleanupCtx, r.ownerID)
	cleanupCancel()
	r.syncCrossInstanceUnfreezes()
	discovered := 0
	if lister, ok := r.repo.(interface {
		ListRuntimeDeviceAccountIDs(context.Context, int, int) ([]int64, error)
	}); ok {
		for offset := 0; r.ctx.Err() == nil; offset += runtimeDiscoveryLimit {
			ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
			ids, err := lister.ListRuntimeDeviceAccountIDs(ctx, runtimeDiscoveryLimit, offset)
			cancel()
			if err != nil {
				return discovered, false
			}
			discovered += len(ids)
			for _, id := range ids {
				if r.ctx.Err() != nil {
					return discovered, false
				}
				r.acquire(r.ctx, id)
			}
			if len(ids) < runtimeDiscoveryLimit {
				return discovered, true
			}
		}
		return discovered, r.ctx.Err() == nil
	}
	for offset := 0; r.ctx.Err() == nil; offset += runtimeDiscoveryLimit {
		ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
		rows, total, err := r.service.repo.ListFamilyOverview(ctx, "", "all", runtimeDiscoveryLimit, offset)
		cancel()
		if err != nil {
			return discovered, false
		}
		discovered += len(rows)
		for _, row := range rows {
			if r.ctx.Err() != nil {
				return discovered, false
			}
			r.acquire(r.ctx, row.AccountID)
		}
		if len(rows) == 0 || offset+len(rows) >= total {
			return discovered, true
		}
	}
	return discovered, r.ctx.Err() == nil
}

func (r *runtimeState) syncCrossInstanceUnfreezes() {
	if r == nil || r.service == nil || r.service.repo == nil {
		return
	}
	reader, ok := r.service.repo.(interface {
		ListHealthyAccountRiskUpdatedAt(context.Context, []int64) (map[int64]time.Time, error)
	})
	if !ok {
		return
	}
	r.mu.Lock()
	ids := make([]int64, 0, len(r.accounts))
	for id, a := range r.accounts {
		if a != nil && !a.draining && a.ctx.Err() == nil && a.seededPlanGeneration > 0 {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	parentCtx := r.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, runtimeStoreTimeout)
	defer cancel()
	updatedMap, err := reader.ListHealthyAccountRiskUpdatedAt(ctx, ids)
	if err != nil || len(updatedMap) == 0 {
		return
	}
	woke := false
	r.mu.Lock()
	for id, updatedAt := range updatedMap {
		a := r.accounts[id]
		if a == nil || a.draining || a.ctx.Err() != nil {
			continue
		}
		if !updatedAt.IsZero() && updatedAt.After(a.seededRiskUpdatedAt) {
			a.planDirty = true
			a.seededPlanGeneration = 0
			a.seededWhileLocked = false
			woke = true
		}
	}
	r.mu.Unlock()
	if woke {
		r.wakeJobs()
	}
}

func (r *runtimeState) acquire(ctx context.Context, id int64) {
	_ = r.acquireForAPS(ctx, id, false)
}

func (r *runtimeState) acquireForAPS(ctx context.Context, id int64, explicit bool) error {
	r.mu.Lock()
	if r.evicting[id] > 0 {
		r.mu.Unlock()
		return store.ErrAwaitingHandover
	}
	if current := r.accounts[id]; current != nil {
		stopped := current.draining || current.ctx.Err() != nil
		r.mu.Unlock()
		if stopped {
			return r.recoverAPSRuntimeAccount(ctx, id, current, explicit)
		}
		_ = r.seedJobs(current)
		return nil
	}
	if r.stopping || r.ctx.Err() != nil {
		r.mu.Unlock()
		return ErrRuntimeDraining
	}
	if pending := r.acquiring[id]; pending != nil {
		r.mu.Unlock()
		select {
		case <-pending:
			return r.acquireForAPS(ctx, id, explicit)
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return ErrRuntimeDraining
		}
	}
	pending := make(chan struct{})
	r.acquiring[id] = pending
	r.acquireWG.Add(1)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.acquiring, id)
		close(pending)
		r.mu.Unlock()
		r.acquireWG.Done()
	}()
	acquireCtx, acquireCancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(r.ctx, acquireCancel)
	defer func() { stopCancel(); acquireCancel() }()
	return r.acquireOnce(acquireCtx, id, explicit)
}

func (r *runtimeState) acquireOnce(parent context.Context, id int64, explicit bool) error {
	ctx, cancel := context.WithTimeout(parent, runtimeStoreTimeout)
	defer cancel()
	account, err := r.service.repo.GetAccount(ctx, id)
	if err != nil {
		return err
	}
	if !sameNativeAccount(account, account) {
		return ErrAccountUnavailable
	}
	if explicit {
		if err := r.service.checkAPSConnect(ctx, account); err != nil {
			return err
		}
	} else {
		eligible, err := r.renewableAccount(ctx, id)
		if err != nil {
			return err
		}
		if !eligible {
			return ErrRuntimeNotOwner
		}
	}
	group, err := r.egressGroup(account)
	if err != nil {
		return err
	}
	renewal := store.AccountLeaseRenewal{ID: id, Updated: account.UpdatedAt.UnixNano(), Enabled: account.Enabled,
		Email: account.Email, AppleLoginID: account.AppleLoginID, ReceiveMode: account.ReceiveMode,
		ProxyRevision: proxyRevision(account), MailboxRevision: account.MailboxConfigVersion, TransportRevision: account.MailTransportVersion}
	if reader, ok := r.service.repo.(interface {
		GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
	}); ok {
		config, err := reader.GetAccountAutoLoginConfig(ctx, id)
		if err != nil && !readinessMissing(err) {
			return err
		}
		renewal.LoginRevision, renewal.LoginEnabled = config.Revision, config.Enabled
	}
	started := r.now()
	lease, err := r.repo.AcquireAccountLease(ctx, id, r.ownerID, runtimeLeaseTTL)
	if err != nil {
		r.mu.Lock()
		if errors.Is(err, store.ErrAwaitingHandover) {
			r.setStateLocked(id, "awaiting_handover")
		} else {
			r.setStateLocked(id, "pending")
		}
		r.mu.Unlock()
		return err
	}
	renewal.Epoch = lease.OwnerEpoch
	aCtx, aCancel := context.WithCancel(r.ctx)
	a := &runtimeAccount{
		lease: lease, renewal: renewal, stopAt: runtimeStopAt(started, lease.LeaseUntil), account: account,
		group: group, ctx: aCtx, cancel: aCancel, op: make(chan struct{}, 1), done: make(chan struct{}),
	}
	a.op <- struct{}{}
	r.mu.Lock()
	r.accounts[id] = a
	// Local shutdown is independent of slow or unavailable database calls.
	a.stopTimer = time.AfterFunc(a.stopAt.Sub(r.now()), func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.now().Before(a.stopAt) {
			a.cancel()
		}
	})
	r.accountWG.Add(1)
	context.AfterFunc(a.ctx, func() {
		defer r.accountWG.Done()
		defer close(a.done)
		r.drain(a)
	})
	r.setStateLocked(id, "recovering")
	if r.evicting[id] > 0 || r.stopping || r.ctx.Err() != nil {
		aCancel()
	}
	r.mu.Unlock()
	r.wakeJobs()
	if err := r.seedJobs(a); err != nil {
		aCancel()
		return err
	}
	return nil
}

func (r *runtimeState) apsEnabled(ctx context.Context, id int64) (bool, error) {
	aps, err := r.service.repo.GetAppleAPSDevice(ctx, id)
	if readinessMissing(err) {
		return false, nil
	}
	return err == nil && aps.Enabled && aps.CertNotAfter.After(r.now()), err
}

// apsCertRotationRecoverable 判定启用了 sidecar_adi APS 且证书已过期的账号，
// 使其在证书过期后仍能保留运行时租约并自动调度 RuntimeJobAPSCertificate 完成强制续期。
// 若设备最新代已为 recovery_required / retired / candidate 或不具备受保护旧设备恢复条件，则返回 false 避免空转。
func (r *runtimeState) apsCertRotationRecoverable(ctx context.Context, id int64) (bool, error) {
	if r.service.sidecar == nil && r.service.sidecarPool == nil {
		return false, nil
	}
	aps, err := r.service.repo.GetAppleAPSDevice(ctx, id)
	if readinessMissing(err) {
		return false, nil
	}
	if err != nil || !aps.Enabled || aps.CertNotAfter.IsZero() || aps.CertNotAfter.After(r.now()) {
		return false, err
	}
	native, err := r.service.repo.GetNativeDevice(ctx, id)
	if readinessMissing(err) {
		return false, nil
	}
	if err != nil || native.Provider != "sidecar_adi" {
		return false, err
	}
	if genRepo, ok := r.service.repo.(interface {
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		latest, genErr := genRepo.GetLatestDeviceGeneration(ctx, id)
		if errors.Is(genErr, store.ErrNotFound) {
			return aps.DeviceRegistered && native.Provisioned, nil
		}
		if genErr != nil {
			return false, genErr
		}
		return latest.Status == "active" && latest.Provider == "sidecar_adi" && latest.DeviceIDHash == native.DeviceIDHash, nil
	}
	return true, nil
}

func (r *runtimeState) renewableAccount(ctx context.Context, id int64) (bool, error) {
	account, accErr := r.service.repo.GetAccount(ctx, id)
	if accErr != nil {
		return false, accErr
	}
	if !account.Enabled {
		native, err := r.service.repo.GetNativeSession(ctx, id)
		if readinessMissing(err) {
			return false, nil
		}
		if err != nil || native.SessionCiphertext == "" || native.Status != "authenticated" {
			return false, err
		}
		// 停用且已认证账号仅在启用了有效 APS 设备时保留租约，用于极低噪 APS 心跳接码。
		return r.apsEnabled(ctx, id)
	}
	aps, err := r.apsEnabled(ctx, id)
	if err != nil || aps {
		return aps, err
	}
	recoverable, err := r.apsCertRotationRecoverable(ctx, id)
	if err != nil || recoverable {
		return recoverable, err
	}
	native, err := r.service.repo.GetNativeSession(ctx, id)
	if readinessMissing(err) {
		return false, nil
	}
	if err != nil || native.SessionCiphertext == "" {
		return false, err
	}
	if native.Status == "authenticated" {
		return true, nil
	}
	return r.hasSavedAutoLoginCredentials(ctx, account)
}

func (r *runtimeState) hasSavedAutoLoginCredentials(ctx context.Context, account domain.Account) (bool, error) {
	if !account.Enabled {
		return false, nil
	}
	repo, ok := r.service.repo.(interface {
		GetAccountAutoLoginConfig(context.Context, int64) (domain.AccountAutoLoginConfig, error)
	})
	if !ok {
		return false, nil
	}
	config, err := repo.GetAccountAutoLoginConfig(ctx, account.ID)
	if readinessMissing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return config.Enabled && config.Revision >= 1 && config.CredentialsCiphertext != "", nil
}

func runtimeStopAt(started, expires time.Time) time.Time {
	return minRuntimeTime(started.Add(runtimeLeaseTTL), expires).Add(-runtimeStopMargin)
}

func minRuntimeTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (r *runtimeState) renewLeases() {
	r.mu.Lock()
	batch := make([]store.AccountLeaseRenewal, 0, len(r.accounts))
	for _, a := range r.accounts {
		if !a.draining && a.ctx.Err() == nil {
			batch = append(batch, a.renewal)
		}
	}
	r.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
	defer cancel()
	started := r.now()
	renewed, err := r.scheduler.RenewAccountLeasesBatch(ctx, r.ownerID, batch, runtimeLeaseTTL)
	if err != nil {
		return
	} // The local deadline remains armed during transient outages.
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, req := range batch {
		a := r.accounts[req.ID]
		if a == nil || a.lease.OwnerEpoch != req.Epoch || a.draining || a.ctx.Err() != nil {
			continue
		}
		until, ok := renewed[req.ID]
		next := runtimeStopAt(started, until)
		now := r.now()
		if !ok || !now.Before(a.stopAt) || !now.Before(next) {
			a.cancel()
			continue
		}
		a.stopAt = next
		a.stopTimer.Reset(next.Sub(now))
	}
}

func (r *runtimeState) drain(a *runtimeAccount) {
	r.mu.Lock()
	if a.stopTimer != nil {
		a.stopTimer.Stop()
	}
	a.draining = true
	r.setStateLocked(a.lease.AccountID, "draining")
	r.mu.Unlock()
	a.cancel()
	// 先关闭现有连接，数据库写入和账号任务等待不推迟本地停止时间。
	r.service.apsMu.Lock()
	if worker := r.service.apsWorkers[a.lease.AccountID]; worker != nil {
		worker.cancel()
	}
	r.service.apsMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeDrainTimeout)
	defer cancel()
	markCtx, markCancel := context.WithTimeout(ctx, runtimeStoreTimeout)
	_ = r.repo.BeginDrainAccountLease(markCtx, a.lease)
	markCancel()
	err := r.closeThenRelease(ctx, a, func(ctx context.Context) error {
		select {
		case <-a.op:
			defer func() { a.op <- struct{}{} }()
		case <-ctx.Done():
			return ctx.Err()
		}
		var stoppedWorker *apsWorker
		if err := r.service.withAccountLock(ctx, a.lease.AccountID, func() error {
			stoppedWorker = r.service.detachAPSWorker(a.lease.AccountID, true)
			return nil
		}); err != nil {
			return err
		}
		return r.service.waitAPSWorkerStoppedContext(ctx, stoppedWorker)
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.setStateLocked(a.lease.AccountID, "awaiting_handover")
	} else {
		r.setStateLocked(a.lease.AccountID, "stopped")
	}
	if r.accounts[a.lease.AccountID] == a {
		delete(r.accounts, a.lease.AccountID)
	}
}

func (r *runtimeState) closeThenRelease(ctx context.Context, a *runtimeAccount, stop func(context.Context) error) error {
	closed := make(chan error, 1)
	go func() { closed <- stop(ctx) }()
	var stopErr error
	select {
	case <-ctx.Done():
		stopErr = ctx.Err()
	case err := <-closed:
		stopErr = err
	}
	if stopErr == nil {
		stopErr = ctx.Err()
	}
	if stopErr != nil {
		// APS 或在途账号操作未确认停止时，绝不能提前 Acknowledge/Release 租约导致双活脑裂。
		return stopErr
	}
	leaseCtx, cancel := context.WithTimeout(context.Background(), runtimeStoreTimeout)
	defer cancel()
	if err := r.repo.AcknowledgeAccountLease(leaseCtx, a.lease); err != nil {
		if errors.Is(err, store.ErrAccountLeaseLost) {
			return nil
		}
		return err
	}
	err := r.repo.ReleaseAccountLease(leaseCtx, a.lease)
	if errors.Is(err, store.ErrAccountLeaseLost) {
		return nil
	}
	return err
}
