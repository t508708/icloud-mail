package applefamily

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

const (
	RuntimeJobAPSHeartbeat        = "aps_heartbeat"
	RuntimeJobDeviceRegistration  = "device_registration"
	RuntimeJobSessionRestore      = "session_restore"
	RuntimeJobBusinessSnapshot    = "business_snapshot"
	RuntimeJobAPSCertificate      = "aps_certificate_rotation"
	RuntimeJobNativeRenewal       = "native_session_renewal"
	RuntimeJobCommerceMaintenance = "commerce_maintenance"
	RuntimeJobPlusSnapshot        = "plus_snapshot"
)

var errRuntimeRestorePending = errors.New("APPLE_RUNTIME_RESTORE_PENDING")

type runtimeJobPlan struct {
	kind     string
	priority int
	interval time.Duration
}

var runtimeJobPlans = [...]runtimeJobPlan{
	{RuntimeJobSessionRestore, 100, time.Hour},
	{RuntimeJobAPSHeartbeat, 50, 10 * time.Minute},
	{RuntimeJobDeviceRegistration, 20, 12 * time.Hour},
	{RuntimeJobBusinessSnapshot, 10, 2 * time.Hour},
	{RuntimeJobAPSCertificate, 30, 24 * time.Hour},
	{RuntimeJobNativeRenewal, 40, 30 * time.Minute}, // Lead time before token expiry.
}

const (
	runtimeTakeoverMinDelay = 5 * time.Second
	runtimeTakeoverMaxDelay = 90 * time.Second
	runtimeJobPauseCooldown = 24 * time.Hour
)

func runtimeJobTakeoverDelay() time.Duration {
	span := runtimeTakeoverMaxDelay - runtimeTakeoverMinDelay
	if span <= 0 {
		return runtimeTakeoverMinDelay
	}
	return runtimeTakeoverMinDelay + time.Duration(rand.Int64N(int64(span)+1))
}

func isTerminalRuntimeJobError(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, applenative.ErrAccountLocked) ||
		errors.Is(err, apple.ErrAccountLocked) ||
		errors.Is(err, applenative.ErrSignInRestricted) ||
		errors.Is(err, apple.ErrSignInRestricted) ||
		applenative.AccountRiskEvidence(err) != nil ||
		errors.Is(err, applenative.ErrGSALoginReview) ||
		errors.Is(err, applenative.ErrInvalidCredentials) ||
		unsupportedDeviceDiagCode(err) != ""
}

func shouldRecordRuntimeJobRisk(err error) bool {
	return err != nil && !errors.Is(err, ErrAntiBanPanicStop) && !errors.Is(err, ErrAccountRiskFrozen) && isTerminalRuntimeJobError(err)
}

func runtimePlan(kind string) (runtimeJobPlan, bool) {
	for _, plan := range runtimeJobPlans {
		if plan.kind == kind {
			return plan, true
		}
	}
	return runtimeJobPlan{}, false
}

func (r *runtimeState) egressGroup(account domain.Account) (string, error) {
	identity, err := r.service.egressIdentityForAccount(account)
	if err != nil {
		return "", err
	}
	return identity.Fingerprint(), nil
}

func (r *runtimeState) businessSnapshotNeeded(ctx context.Context, id int64) bool {
	if family, err := r.service.repo.GetFamilySnapshot(ctx, id); err == nil && (family.Organizer || family.StorageEnabled || family.PurchaseSharingEnabled) {
		return true
	}
	if commerce, err := r.service.repo.GetAppleStoreSession(ctx, id); err == nil && commerce.Status == "authenticated" {
		return true
	}
	if reader, ok := r.service.repo.(interface {
		GetApplePlusSnapshot(context.Context, int64) (store.ApplePlusSnapshot, error)
	}); ok {
		plus, err := reader.GetApplePlusSnapshot(ctx, id)
		return err == nil && !plus.ObservedAt.IsZero()
	}
	return false
}

// Keep expiry detection deterministic even when scheduled renewals are staggered.
func nativeTokenLeadDelay(now time.Time, lead time.Duration, tokens ...string) time.Duration {
	delay := time.Duration(1<<63 - 1)
	for _, token := range tokens {
		_, rest, ok := strings.Cut(token, ".")
		if !ok {
			continue
		}
		payload, _, ok := strings.Cut(rest, ".")
		if !ok || len(payload) > 16384 {
			continue
		}
		data, err := base64.RawURLEncoding.DecodeString(payload)
		if err != nil {
			continue
		}
		var claim struct {
			Exp int64 `json:"exp"`
		}
		err = json.Unmarshal(data, &claim)
		clear(data)
		if err == nil && claim.Exp > 0 {
			delay = min(delay, max(0, time.Unix(claim.Exp, 0).Sub(now)-lead))
		}
	}
	return delay
}

func nativeRenewalDelay(now time.Time, lead time.Duration, accountID int64, tokens ...string) time.Duration {
	// Spread adjacent IDs over the whole two-hour phase window.
	phase := time.Duration((uint64(accountID)*2654435761)%7201)*time.Second - time.Hour
	delay := 6*time.Hour + phase + rand.N(60*time.Minute+1) - 30*time.Minute
	until := nativeTokenLeadDelay(now, lead, tokens...)
	if until == 0 || until >= delay {
		return min(until, delay)
	}
	return min(delay, until+rand.N(min(3*time.Minute, max(0, lead/2))+1))
}

func (r *runtimeState) renewalDelay(account domain.Account, session domain.NativeSession, lead time.Duration) time.Duration {
	if r.service.cipher == nil {
		return nativeRenewalDelay(r.now(), lead, account.ID)
	}
	secrets, err := r.service.cipher.DecryptNativeSession(account.ID, session.SessionCiphertext, accountAppleLoginID(account))
	if err != nil {
		return nativeRenewalDelay(r.now(), lead, account.ID)
	}
	defer clear(secrets.GSTokens)
	if secrets.GSAAppSession != nil {
		defer secrets.GSAAppSession.Clear()
	}
	return nativeRenewalDelay(r.now(), lead, account.ID, secrets.MMEAuthToken, secrets.GSTokens[applenative.TokenFamily], secrets.CloudKitToken)
}

func (r *runtimeState) seedJobs(a *runtimeAccount) error {
	first := r.now().Add(runtimeJobTakeoverDelay())
	r.mu.Lock()
	generation := max(r.planGeneration, 1)
	if a.seedingPlanGeneration == generation {
		r.mu.Unlock()
		return nil
	}
	if a.seededPlanGeneration == generation && !a.planDirty {
		if !a.seededWhileLocked {
			r.mu.Unlock()
			return nil
		}
		accountID := a.lease.AccountID
		r.mu.Unlock()
		riskState, riskErr := r.service.AccountRiskState(a.ctx, accountID)
		if riskErr != nil {
			return riskErr
		}
		if riskState.State == domain.RiskStateFrozenLocked {
			return nil
		}
		r.mu.Lock()
		if a.seedingPlanGeneration == generation {
			r.mu.Unlock()
			return nil
		}
		a.seededWhileLocked = false
		a.seededPlanGeneration = 0
	}
	a.seedingPlanGeneration = generation
	a.planDirty = false
	restored, lease, group := a.restored, a.lease, a.group
	r.mu.Unlock()
	seeded := false
	lockedSkipped := false
	var observedRiskUpdatedAt time.Time
	defer func() {
		reseedAgain := false
		r.mu.Lock()
		if a.seedingPlanGeneration == generation {
			a.seedingPlanGeneration = 0
		}
		if seeded && !a.planDirty {
			a.seededPlanGeneration = generation
			a.seededWhileLocked = lockedSkipped
			if !lockedSkipped && observedRiskUpdatedAt.After(a.seededRiskUpdatedAt) {
				a.seededRiskUpdatedAt = observedRiskUpdatedAt
			}
		} else if a.planDirty && !a.draining && a.ctx.Err() == nil {
			reseedAgain = true
		}
		r.mu.Unlock()
		if reseedAgain {
			r.wakeJobs()
		}
	}()
	aps, err := r.apsEnabled(a.ctx, lease.AccountID)
	if err != nil {
		return err
	}
	accountEnabled := a.account.Enabled
	if current, accErr := r.service.repo.GetAccount(a.ctx, a.lease.AccountID); accErr == nil {
		accountEnabled = current.Enabled
	}
	riskState, riskErr := r.service.AccountRiskState(a.ctx, a.lease.AccountID)
	if riskErr != nil {
		return riskErr
	}
	if riskState.State == domain.RiskStateFrozenLocked {
		seeded = true
		lockedSkipped = true
		return nil
	}
	observedRiskUpdatedAt = riskState.UpdatedAt.UTC()
	sess, sessErr := r.service.repo.GetNativeSession(a.ctx, a.lease.AccountID)
	if sessErr != nil && !readinessMissing(sessErr) {
		return sessErr
	}
	nativeAuthenticated := sess.Status == "authenticated" && sess.SessionCiphertext != ""
	jobs := make([]store.AccountJob, 0, len(runtimeJobPlans)+1)
	if !accountEnabled {
		if !nativeAuthenticated || !aps {
			seeded = true
			return nil
		}
		// 停用但仍保留已认证原生会话且启用了 APS 的账号，仅允许极低噪心跳接码。
		jobs = append(jobs, store.AccountJob{
			AccountID: lease.AccountID, JobType: RuntimeJobAPSHeartbeat,
			Status: "pending", DedupeKey: fmt.Sprintf("runtime:%d:%s", lease.AccountID, RuntimeJobAPSHeartbeat),
			Priority: 50, EgressGroup: group, OwnerEpoch: lease.OwnerEpoch,
			PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: first,
		})
	} else {
		apsCertRecoverable := false
		if !aps {
			apsCertRecoverable, err = r.apsCertRotationRecoverable(a.ctx, lease.AccountID)
			if err != nil {
				return err
			}
		}
		if !restored {
			jobs = append(jobs, store.AccountJob{
				AccountID: lease.AccountID, JobType: RuntimeJobSessionRestore,
				DedupeKey: fmt.Sprintf("runtime-restore:%d", lease.AccountID),
				Priority:  1000, EgressGroup: group, OwnerEpoch: lease.OwnerEpoch, PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: first,
			})
		}
		for index, plan := range runtimeJobPlans {
			next := first.Add(time.Duration(index) * time.Second)
			if !restored {
				if plan.kind == RuntimeJobSessionRestore {
					next = first.Add(plan.interval)
				} else if plan.kind != RuntimeJobAPSHeartbeat && plan.kind != RuntimeJobNativeRenewal {
					next = first.Add(30*time.Second + time.Duration(index)*5*time.Second)
				}
			}
			if plan.kind == RuntimeJobBusinessSnapshot && !r.businessSnapshotNeeded(a.ctx, lease.AccountID) {
				continue
			}
			if plan.kind == RuntimeJobNativeRenewal {
				if !nativeAuthenticated {
					continue
				}
				next = r.now().Add(r.renewalDelay(a.account, sess, plan.interval))
			}
			if !aps {
				if plan.kind == RuntimeJobAPSHeartbeat || plan.kind == RuntimeJobDeviceRegistration {
					continue
				}
				if plan.kind == RuntimeJobAPSCertificate && !apsCertRecoverable {
					continue
				}
			}
			jobs = append(jobs, store.AccountJob{
				AccountID: lease.AccountID, JobType: plan.kind,
				Status: "pending", DedupeKey: fmt.Sprintf("runtime:%d:%s", lease.AccountID, plan.kind),
				Priority: plan.priority, EgressGroup: group, OwnerEpoch: lease.OwnerEpoch,
				PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: next,
			})
		}
	}
	if len(jobs) == 0 {
		seeded = true
		return nil
	}
	ctx, cancel := context.WithTimeout(a.ctx, runtimeStoreTimeout)
	defer cancel()
	if batch, ok := r.repo.(interface {
		SeedRuntimeJobs(context.Context, store.AccountRuntimeLease, []store.AccountJob) ([]store.AccountJob, error)
	}); ok {
		if _, err := batch.SeedRuntimeJobs(ctx, lease, jobs); err != nil {
			if errors.Is(err, store.ErrNativeAccountChanged) {
				seeded = true
				lockedSkipped = true
				return nil
			}
			return err
		}
	} else {
		for _, job := range jobs {
			if _, err := r.repo.SeedRuntimeJob(ctx, lease, job); err != nil {
				if errors.Is(err, store.ErrNativeAccountChanged) {
					seeded = true
					lockedSkipped = true
					return nil
				}
				return err
			}
		}
	}
	seeded = true
	r.wakeJobs()
	return nil
}

func (r *runtimeState) reseedDirtyAccounts() {
	r.mu.Lock()
	var dirty []*runtimeAccount
	for _, a := range r.accounts {
		if !a.draining && a.ctx.Err() == nil && a.planDirty && a.seedingPlanGeneration == 0 && r.now().Before(a.stopAt) {
			dirty = append(dirty, a)
		}
	}
	r.mu.Unlock()
	for _, a := range dirty {
		_ = r.seedJobs(a)
	}
}

func (r *runtimeState) dispatchJobs() (int, time.Duration) {
	r.reseedDirtyAccounts()
	available := cap(r.slots) - len(r.slots)
	if available == 0 {
		return 0, 0
	}
	r.mu.Lock()
	ids := make([]int64, 0, len(r.accounts))
	for id, a := range r.accounts {
		if !a.draining && a.ctx.Err() == nil && len(a.op) > 0 && r.now().Before(a.stopAt) {
			ids = append(ids, id)
		}
	}
	r.mu.Unlock()
	if len(ids) == 0 {
		return 0, 0
	}
	ctx, cancel := context.WithTimeout(r.ctx, runtimeStoreTimeout)
	due, err := r.scheduler.DueAccountJobIDs(ctx, ids)
	cancel()
	if err != nil {
		return 0, 0
	}
	type claimAccount struct {
		owner *runtimeAccount
		lease store.AccountRuntimeLease
	}
	accounts := make([]claimAccount, 0, len(due))
	r.mu.Lock()
	for _, id := range due {
		if a := r.accounts[id]; a != nil && !a.draining && a.ctx.Err() == nil && r.now().Before(a.stopAt) {
			accounts = append(accounts, claimAccount{owner: a, lease: a.lease})
		}
	}
	r.mu.Unlock()
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].lease.AccountID < accounts[j].lease.AccountID })
	start := sort.Search(len(accounts), func(i int) bool { return accounts[i].lease.AccountID > r.nextAccount })
	launched := 0
	var minBudgetDelay time.Duration
	for scanned := 0; scanned < min(len(accounts), 32) && available > 0; scanned++ {
		candidate := accounts[(start+scanned)%len(accounts)]
		a := candidate.owner
		r.nextAccount = candidate.lease.AccountID
		select {
		case <-a.op:
		default:
			continue
		}
		if !r.currentJobOwner(a, candidate.lease.AccountID, candidate.lease.OwnerEpoch) {
			a.op <- struct{}{}
			continue
		}
		select {
		case r.slots <- struct{}{}:
		default:
			a.op <- struct{}{}
			return launched, minBudgetDelay
		}
		var commitBudget, cancelBudget func()
		if a.account.Enabled && r.budgets != nil {
			delay, ok := r.budgets.tryReserve(r.now(), a.group)
			if !ok {
				<-r.slots
				a.op <- struct{}{}
				if delay > 0 && (minBudgetDelay == 0 || delay < minBudgetDelay) {
					minBudgetDelay = delay
				}
				continue
			}
			group := a.group
			var budgetOnce sync.Once
			commitBudget = func() {
				budgetOnce.Do(func() {
					r.budgets.commitReserve(r.now(), group)
				})
			}
			cancelBudget = func() {
				budgetOnce.Do(func() {
					r.budgets.cancelReserve(group)
				})
			}
		}
		ctx, cancel := context.WithTimeout(a.ctx, runtimeStoreTimeout)
		job, err := r.repo.ClaimAccountJob(ctx, candidate.lease, r.ownerID, runtimeJobClaimTTL)
		cancel()
		if err != nil || job.AccountID != candidate.lease.AccountID || job.LockOwner != r.ownerID ||
			!r.currentJobOwner(a, job.AccountID, job.OwnerEpoch) {
			// 同步 Claim 失败仅归还预算预留，不自唤醒调度循环，避免被 SKIP LOCKED 挡住时绕过 1s 退避忙轮询。
			if cancelBudget != nil {
				cancelBudget()
			}
			<-r.slots
			a.op <- struct{}{}
			continue
		}
		var asyncReleaseBudget func()
		if cancelBudget != nil {
			asyncReleaseBudget = func() {
				cancelBudget()
				r.wakeJobs()
			}
		}
		available--
		launched++
		r.jobWG.Add(1)
		go func(a *runtimeAccount, job store.AccountJob, commitBudget, releaseBudget func()) {
			defer r.jobWG.Done()
			defer r.wakeJobs()
			if releaseBudget != nil {
				defer releaseBudget()
			}
			defer func() { <-r.slots }()
			defer func() { a.op <- struct{}{} }()
			ctx, cancel := r.jobContext(a, job)
			defer cancel()
			r.runJobWithPermitBudget(ctx, a, job, commitBudget, releaseBudget)
		}(a, job, commitBudget, asyncReleaseBudget)
	}
	return launched, minBudgetDelay
}

func (r *runtimeState) currentJobOwner(a *runtimeAccount, id, epoch int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accounts[id] == a && !a.draining && a.ctx.Err() == nil &&
		r.now().Before(a.stopAt) && a.lease.OwnerEpoch == epoch
}

func (r *runtimeState) runJob(job store.AccountJob) {
	defer r.wakeJobs()
	r.mu.Lock()
	a := r.accounts[job.AccountID]
	valid := a != nil && !a.draining && job.OwnerEpoch == a.lease.OwnerEpoch && job.LockOwner == r.ownerID
	r.mu.Unlock()
	if !valid {
		return
	}
	ctx, cancel := r.jobContext(a, job)
	defer cancel()
	select {
	case <-a.op:
		defer func() { a.op <- struct{}{} }()
	case <-ctx.Done():
		return
	}
	if !r.currentJobOwner(a, job.AccountID, job.OwnerEpoch) || ctx.Err() != nil {
		return
	}
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return
	}
	r.runJobWithPermit(ctx, a, job)
}

func (r *runtimeState) jobContext(a *runtimeAccount, job store.AccountJob) (context.Context, context.CancelFunc) {
	timeout := runtimeJobTimeout
	if job.JobType == RuntimeJobNativeRenewal || job.JobType == RuntimeJobSessionRestore || job.JobType == RuntimeJobAPSCertificate || job.JobType == RuntimeJobDeviceRegistration {
		timeout = 2 * time.Minute
	}
	deadline := minRuntimeTime(r.now().Add(timeout), job.LockUntil.Add(-runtimeStoreTimeout))
	return context.WithDeadline(a.ctx, deadline)
}

// The caller holds both the account permit and a worker slot.
func (r *runtimeState) runJobWithPermit(ctx context.Context, a *runtimeAccount, job store.AccountJob) {
	r.runJobWithPermitBudget(ctx, a, job, nil, nil)
}

type runtimeRiskGuardKey struct{}

func runtimeJobContext(ctx context.Context) context.Context {
	ctx = netproxy.WithBackgroundManagement(netproxy.WithoutManualEgress(ctx), errRuntimeRestorePending)
	// A nested egress permit installs its own guard. Retain the job guard separately.
	guard := &egressRiskGuard{inGuardEgress: true, recorded: &atomic.Bool{}}
	ctx = context.WithValue(ctx, runtimeRiskGuardKey{}, guard)
	return context.WithValue(ctx, egressRiskGuardKey{}, guard)
}

func (r *runtimeState) runJobWithPermitBudget(ctx context.Context, a *runtimeAccount, job store.AccountJob, commitBudget, releaseBudget func()) {
	if ctx.Err() != nil || !r.currentJobOwner(a, job.AccountID, job.OwnerEpoch) || job.LockOwner != r.ownerID {
		return
	}
	if err := r.fence(ctx, job.AccountID); err != nil {
		r.finishJob(a, job, err, runtimeRetryDelay(int64(job.Attempts)))
		return
	}
	account, err := r.service.repo.GetAccount(ctx, job.AccountID)
	if err != nil || !sameNativeAccount(a.account, account) {
		a.cancel()
		return
	}
	if r.service.IsPanicStopActive(ctx) {
		r.finishJob(a, job, ErrAntiBanPanicStop, runtimeJobPauseCooldown)
		return
	}
	if err := r.service.accountRiskPause(ctx, job.AccountID); err != nil {
		r.finishJob(a, job, err, runtimeJobPauseCooldown)
		return
	}
	plan, known := runtimePlan(job.JobType)
	if !known {
		r.finishJob(a, job, store.ErrDeviceFirstInput, time.Hour)
		return
	}
	if !account.Enabled {
		if job.JobType != RuntimeJobAPSHeartbeat {
			r.finishJob(a, job, ErrAccountUnavailable, 0)
			return
		}
		sess, sessErr := r.service.repo.GetNativeSession(ctx, job.AccountID)
		aps, apsErr := r.apsEnabled(ctx, job.AccountID)
		if sessErr != nil || sess.Status != "authenticated" || sess.SessionCiphertext == "" || apsErr != nil || !aps {
			r.finishJob(a, job, ErrAccountUnavailable, 0)
			return
		}
	}
	if job.JobType == RuntimeJobBusinessSnapshot && strings.HasPrefix(job.DedupeKey, "runtime:") && !r.businessSnapshotNeeded(ctx, job.AccountID) {
		r.finishJob(a, job, ErrAccountUnavailable, 0)
		return
	}
	if job.JobType == RuntimeJobNativeRenewal {
		sess, e := r.service.repo.GetNativeSession(ctx, job.AccountID)
		if readinessMissing(e) || (e == nil && (sess.Status != "authenticated" || sess.SessionCiphertext == "")) {
			e = ErrAccountUnavailable
		}
		if e != nil {
			r.finishJob(a, job, e, runtimeRetryDelay(int64(job.Attempts)))
			return
		}
	}
	// APS 的传输心跳由 Go 连接负责，这个任务只修复已经结束的连接。
	if job.JobType == RuntimeJobAPSHeartbeat {
		if releaseBudget != nil {
			releaseBudget()
		}
	} else if commitBudget != nil {
		commitBudget()
	} else if delay := r.budgets.take(r.now(), a.group); delay > 0 {
		r.finishJob(a, job, errRuntimeRestorePending, delay+runtimeJitter(time.Second))
		return
	}
	ctx = runtimeJobContext(ctx)
	err = r.executeJob(ctx, a, job.JobType)
	delay := runtimeJitter(plan.interval)
	if job.JobType == RuntimeJobNativeRenewal && err == nil {
		sess, e := r.service.repo.GetNativeSession(ctx, job.AccountID)
		if readinessMissing(e) || (e == nil && (sess.Status != "authenticated" || sess.SessionCiphertext == "")) {
			err = ErrAccountUnavailable
		} else if e != nil {
			err = e
		} else {
			delay = r.renewalDelay(account, sess, plan.interval)
			if delay == 0 {
				delay = runtimeJitter(plan.interval)
				job.ResultJSON = store.RuntimeJobNativeRenewalCooldownResult
			} else {
				job.ResultJSON = "{}"
			} // An unchanged near-expiry token must not spin.
		}
	}
	if errors.Is(err, errRuntimeRestorePending) {
		delay = runtimeJitter(5 * time.Second)
	} else if err != nil {
		delay = runtimeRetryDelay(int64(job.Attempts))
	}
	r.finishJobContext(ctx, a, job, err, delay)
}

func (r *runtimeState) finishJob(a *runtimeAccount, job store.AccountJob, jobErr error, delay time.Duration) {
	r.finishJobContext(context.Background(), a, job, jobErr, delay)
}

func (r *runtimeState) finishJobContext(parent context.Context, a *runtimeAccount, job store.AccountJob, jobErr error, delay time.Duration) {
	r.mu.Lock()
	lease := a.lease
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), runtimeStoreTimeout)
	defer cancel()
	if shouldRecordRuntimeJobRisk(jobErr) {
		r.service.RecordAccountRiskOutcome(ctx, a.account, "", jobErr)
		if paused := r.service.accountRiskPause(ctx, job.AccountID); paused != nil {
			jobErr = paused
		}
	}
	terminal := isTerminalRuntimeJobError(jobErr)
	exhausted := job.MaxAttempts > 0 && job.Attempts >= job.MaxAttempts
	registrationFailed := job.JobType == RuntimeJobDeviceRegistration && jobErr != nil &&
		!errors.Is(jobErr, errRuntimeRestorePending) && !errors.Is(jobErr, ErrAccountUnavailable) &&
		!errors.Is(jobErr, ErrAntiBanPanicStop) && !errors.Is(jobErr, ErrAccountRiskFrozen) && (terminal || exhausted)
	job.Status = "pending"
	job.NextRunAt = r.now().Add(delay)
	job.LastErrorCode, job.LastErrorMessage = "", ""
	if jobErr != nil || job.JobType != RuntimeJobNativeRenewal || job.ResultJSON != store.RuntimeJobNativeRenewalCooldownResult {
		job.ResultJSON = "{}"
	}
	lockedFrozen := false
	if errors.Is(jobErr, ErrAccountRiskFrozen) {
		var lockedErr interface{ IsAccountLocked() bool }
		lockedFrozen = errors.As(jobErr, &lockedErr) && lockedErr.IsAccountLocked()
	}
	if jobErr != nil {
		job.LastErrorCode = "APPLE_RUNTIME_JOB_RETRY"
		if job.JobType == RuntimeJobDeviceRegistration {
			job.LastErrorCode = deviceRegistrationErrorCode(jobErr)
		}
		job.LastErrorMessage = "设备维护任务等待重试"
		switch {
		case errors.Is(jobErr, ErrAntiBanPanicStop):
			job.LastErrorCode = ErrAntiBanPanicStop.Error()
			job.LastErrorMessage = "全局防封熔断已启用，任务暂停"
		case lockedFrozen:
			job.LastErrorCode = "APPLE_ACCOUNT_LOCKED"
			job.LastErrorMessage = "Apple 账号已被封禁或锁定，任务已取消"
		case errors.Is(jobErr, ErrAccountRiskFrozen):
			job.LastErrorCode = ErrAccountRiskFrozen.Error()
			job.LastErrorMessage = "账号处于风控冻结期，任务暂停"
		case errors.Is(jobErr, ErrAuthRequired), errors.Is(jobErr, applenative.ErrNativeSessionExpired):
			job.LastErrorCode = "NATIVE_AUTH_REQUIRED"
			job.LastErrorMessage = "原生会话需要重新认证"
		}
	}
	var err error
	switch {
	case lockedFrozen:
		err = r.repo.FinishAccountJob(ctx, lease, job, "cancelled", "{}")
		if err == nil {
			r.invalidateAccountSeed(job.AccountID)
		}
	case errors.Is(jobErr, ErrAntiBanPanicStop), errors.Is(jobErr, ErrAccountRiskFrozen):
		job.NextRunAt = r.now().Add(max(delay, runtimeJobPauseCooldown))
		var paused interface{ AccountRiskResumeAt() time.Time }
		if errors.As(jobErr, &paused) && paused.AccountRiskResumeAt().After(r.now()) {
			job.NextRunAt = paused.AccountRiskResumeAt()
		}
		err = r.repo.RescheduleRuntimeJob(ctx, lease, job, job.NextRunAt, job.LastErrorCode, job.LastErrorMessage)
	case registrationFailed:
		if repo, ok := r.repo.(interface {
			FailRuntimeJobCooldown(context.Context, store.AccountRuntimeLease, store.AccountJob, time.Time, string, string) error
		}); ok {
			err = repo.FailRuntimeJobCooldown(ctx, lease, job, r.now().Add(6*time.Hour), job.LastErrorCode, job.LastErrorMessage)
		} else {
			err = r.repo.FinishAccountJob(ctx, lease, job, "failed", "{}")
		}
	case errors.Is(jobErr, ErrAccountUnavailable):
		err = r.repo.FinishAccountJob(ctx, lease, job, "cancelled", "{}")
	case jobErr != nil && !errors.Is(jobErr, errRuntimeRestorePending):
		if terminal || exhausted {
			err = r.repo.FinishAccountJob(ctx, lease, job, "cancelled", "{}")
		} else {
			err = r.repo.RetryAccountJob(ctx, lease, job, job.NextRunAt, job.LastErrorCode, job.LastErrorMessage)
		}
	case jobErr == nil && strings.HasPrefix(job.DedupeKey, "runtime-restore:"):
		err = r.repo.FinishAccountJob(ctx, lease, job, "completed", "{}")
	default:
		err = r.repo.RescheduleRuntimeJob(ctx, lease, job, job.NextRunAt, "", "")
	}
	if err != nil {
		r.mu.Lock()
		if !a.draining {
			r.setStateLocked(job.AccountID, "backoff")
		}
		r.mu.Unlock()
	}
}

func (r *runtimeState) executeJob(ctx context.Context, a *runtimeAccount, kind string) (jobErr error) {
	id := a.lease.AccountID
	stage := "prepare"
	if kind == RuntimeJobDeviceRegistration {
		defer func() {
			if jobErr != nil && !errors.Is(jobErr, errRuntimeRestorePending) {
				slog.WarnContext(ctx, "device_registration_failed", "account_id", id, "stage", stage, "error_code", deviceRegistrationErrorCode(jobErr))
			}
		}()
	}
	if kind == RuntimeJobAPSHeartbeat {
		r.service.apsMu.Lock()
		worker := r.service.apsWorkers[id]
		live := worker != nil && worker.ctx.Err() == nil && sameNativeAccount(worker.account, a.account)
		r.service.apsMu.Unlock()
		if live {
			return nil
		}
		if repo, ok := r.service.repo.(interface {
			CleanupAccountAuthChallenges(context.Context, int64) error
		}); ok {
			if err := repo.CleanupAccountAuthChallenges(ctx, id); err != nil {
				return err
			}
		}
	}
	r.mu.Lock()
	restored := a.restored
	r.mu.Unlock()
	if !restored && kind != RuntimeJobSessionRestore {
		if kind == RuntimeJobAPSHeartbeat {
			if current, err := r.service.repo.GetAccount(ctx, id); err == nil && !current.Enabled {
				return r.ensureAPS(ctx, a, false)
			}
		}
		return errRuntimeRestorePending
	}
	if err := r.prepareAccount(ctx, a); err != nil {
		return err
	}
	switch kind {
	case RuntimeJobSessionRestore:
		if err := r.ensureAPS(ctx, a, true); err != nil {
			return err
		}
		if err := r.checkSession(ctx, a); err != nil {
			return err
		}
		// Session restore can transition an account from unauthenticated to
		// authenticated; re-seed its runtime plan immediately so renewal and
		// business snapshot jobs are scheduled without waiting for a restart.
		r.invalidateAccountSeed(id)
		_ = r.seedJobs(a)
		return nil
	case RuntimeJobAPSHeartbeat:
		return r.ensureAPS(ctx, a, false)
	case RuntimeJobDeviceRegistration:
		stage = "rotation_guard"
		if err := r.service.certificateRotationAllowed(ctx, id); err != nil {
			return err
		}
		stage = "aps_device"
		dev, err := r.service.repo.GetAppleAPSDevice(ctx, id)
		if err != nil {
			if readinessMissing(err) {
				return nil
			}
			return err
		}
		if !dev.Enabled || dev.CertNotAfter.IsZero() || !dev.CertNotAfter.After(r.now()) || (!dev.DeviceRegistered && !dev.RotationReregisterPending) {
			return nil
		}
		stage = "native_session"
		sess, sessErr := r.service.repo.GetNativeSession(ctx, id)
		if sessErr != nil && !readinessMissing(sessErr) {
			return sessErr
		}
		if sessErr != nil || sess.Status != "authenticated" || strings.TrimSpace(sess.SessionCiphertext) == "" {
			return ErrAuthRequired
		}
		stage = "register"
		if _, err := r.service.registerTrustedDeviceIfIntended(ctx, id, dev.DeviceName); err != nil {
			if errors.Is(err, store.ErrNativeAccountChanged) {
				return nil
			}
			return err
		}
		if dev.RotationReregisterPending {
			stage = "connect_aps"
			_, err = r.service.ConnectAPS(ctx, id, 0)
			return err
		}
		return nil
	case RuntimeJobBusinessSnapshot:
		if reader, ok := r.service.repo.(interface {
			GetAccountSelfHealState(context.Context, int64) (string, error)
		}); ok {
			if state, err := reader.GetAccountSelfHealState(ctx, id); err == nil && state == "manual_required" {
				return nil
			}
		}
		_, err := r.service.RefreshFamilyStatus(ctx, id)
		return err
	case RuntimeJobNativeRenewal:
		return r.service.MaintainNativeSession(ctx, id)
	case RuntimeJobAPSCertificate:
		return r.service.rotateAPSCertificate(ctx, id, a.lease.OwnerEpoch)
	}
	return store.ErrDeviceFirstInput
}

func (r *runtimeState) prepareAccount(ctx context.Context, a *runtimeAccount) error {
	r.mu.Lock()
	restored := a.restored
	r.mu.Unlock()
	if restored {
		return nil
	}
	if _, genErr := r.repo.GetActiveDeviceGeneration(ctx, a.lease.AccountID); errors.Is(genErr, sql.ErrNoRows) || errors.Is(genErr, store.ErrNotFound) {
		_, _ = r.service.MigrateLegacyTrustedDevice(ctx, a.lease.AccountID)
	}
	if err := r.restoreProfile(ctx, a); err != nil {
		return err
	}
	r.mu.Lock()
	a.restored = true
	r.mu.Unlock()
	return nil
}

func (r *runtimeState) restoreProfile(ctx context.Context, a *runtimeAccount) error {
	return r.service.withAccountLock(ctx, a.lease.AccountID, func() error {
		if err := r.fence(ctx, a.lease.AccountID); err != nil {
			return err
		}
		generation, err := r.repo.GetActiveDeviceGeneration(ctx, a.lease.AccountID)
		// 老账号沿用本节点已经保存的资料。
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		bundle, err := r.decodeBundle(a.account, generation)
		if err != nil {
			return err
		}
		current, err := r.service.repo.GetNativeDevice(ctx, a.lease.AccountID)
		if err != nil {
			return err
		}
		identity, err := r.service.cipher.DecryptNativeDevice(a.lease.AccountID, current.DeviceCiphertext, accountAppleLoginID(a.account))
		if err != nil || identity.IdentifierB64 != bundle.Identity.IdentifierB64 || identity.SerialNumber != bundle.Identity.SerialNumber {
			return ErrAuthRequired
		}
		r.service.apsMu.Lock()
		worker := r.service.apsWorkers[a.lease.AccountID]
		live := worker != nil && worker.ctx.Err() == nil
		r.service.apsMu.Unlock()
		if live {
			return nil
		}
		if bundle.Snapshot == nil {
			return nil
		}
		if r.service.sidecar == nil {
			return applenative.ErrSidecarNotConfigured
		}
		rawID, err := decodeDeviceID(bundle.Identity.IdentifierB64)
		if err != nil {
			return err
		}
		defer clear(rawID)
		client, err := r.service.selectedSidecar(ctx, a.account)
		if err != nil {
			return err
		}
		if err := client.RestoreSnapshot(ctx, rawID, *bundle.Snapshot); err != nil {
			return err
		}
		return r.fence(ctx, a.lease.AccountID)
	})
}

func (r *runtimeState) decodeBundle(account domain.Account, generation store.DeviceGeneration) (deviceGenerationBundle, error) {
	var bundle deviceGenerationBundle
	if generation.AccountID != account.ID || generation.GenerationNo <= 0 || generation.Status != "active" {
		return bundle, ErrAuthRequired
	}
	raw, err := r.service.cipher.DecryptDeviceGeneration(account.ID, int64(generation.GenerationNo), generation.EncryptedBundle, accountAppleLoginID(account))
	if err != nil {
		return bundle, ErrAuthRequired
	}
	defer clear(raw)
	if json.Unmarshal(raw, &bundle) != nil || bundle.LoginID != accountAppleLoginID(account) ||
		bundle.Identity.IdentifierB64 == "" || bundle.Identity.SerialNumber == "" {
		return deviceGenerationBundle{}, ErrAuthRequired
	}
	if bundle.Snapshot != nil && generation.ProfileSHA256 != bundle.Snapshot.SHA256 {
		return deviceGenerationBundle{}, ErrAuthRequired
	}
	return bundle, nil
}

func (r *runtimeState) ensureAPS(ctx context.Context, a *runtimeAccount, budgeted bool) error {
	active, err := r.apsEnabled(ctx, a.lease.AccountID)
	if err != nil || !active {
		return err
	}
	if repo, ok := r.service.repo.(interface {
		GetLatestDeviceGeneration(context.Context, int64) (store.DeviceGeneration, error)
	}); ok {
		latest, err := repo.GetLatestDeviceGeneration(ctx, a.lease.AccountID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err == nil && latest.Status == "recovery_required" {
			return ErrAPSCertificateRecoveryRequired
		}
	}
	r.service.apsMu.Lock()
	worker := r.service.apsWorkers[a.lease.AccountID]
	live := worker != nil && worker.ctx.Err() == nil && sameNativeAccount(worker.account, a.account)
	r.service.apsMu.Unlock()
	if live {
		device, err := r.service.repo.GetAppleAPSDevice(ctx, a.lease.AccountID)
		if err != nil {
			return err
		}
		r.mu.Lock()
		if !a.draining {
			r.setStateLocked(a.lease.AccountID, "connecting")
			if device.State == "connected" {
				r.setStateLocked(a.lease.AccountID, "operational")
			}
		}
		r.mu.Unlock()
		return nil
	}
	if !budgeted {
		if delay := r.budgets.take(r.now(), a.group); delay > 0 {
			return errRuntimeRestorePending
		}
	}
	if err := r.fence(ctx, a.lease.AccountID); err != nil {
		return err
	}
	if _, err := r.service.ConnectAPS(ctx, a.lease.AccountID, 0); err != nil {
		return err
	}
	r.mu.Lock()
	if !a.draining {
		r.setStateLocked(a.lease.AccountID, "connecting")
	}
	r.mu.Unlock()
	return nil
}

func (r *runtimeState) checkSession(ctx context.Context, a *runtimeAccount) error {
	if err := r.fence(ctx, a.lease.AccountID); err != nil {
		return err
	}
	if current, err := r.service.repo.GetAccount(ctx, a.lease.AccountID); err == nil && !current.Enabled {
		return nil
	}
	return r.service.EnsureNativeSession(ctx, a.lease.AccountID)
}
