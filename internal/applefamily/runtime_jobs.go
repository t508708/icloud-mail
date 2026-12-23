package applefamily

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"

	"icloud-api/internal/apple"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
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
	{RuntimeJobAPSHeartbeat, 50, time.Minute},
	{RuntimeJobDeviceRegistration, 20, 12 * time.Hour},
	{RuntimeJobBusinessSnapshot, 10, 15 * time.Minute},
	{RuntimeJobAPSCertificate, 30, 24 * time.Hour},
	{RuntimeJobNativeRenewal, 40, 30 * time.Minute},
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

func (r *runtimeState) seedJobs(a *runtimeAccount) error {
	aps, err := r.apsEnabled(a.ctx, a.lease.AccountID)
	if err != nil {
		return err
	}
	first := r.now().Add(runtimeJobTakeoverDelay())
	r.mu.Lock()
	generation := max(r.planGeneration, 1)
	if a.seededPlanGeneration == generation || a.seedingPlanGeneration == generation {
		r.mu.Unlock()
		return nil
	}
	a.seedingPlanGeneration = generation
	restored, lease, group := a.restored, a.lease, a.group
	r.mu.Unlock()
	seeded := false
	defer func() {
		r.mu.Lock()
		if a.seedingPlanGeneration == generation {
			a.seedingPlanGeneration = 0
		}
		if seeded {
			a.seededPlanGeneration = generation
		}
		r.mu.Unlock()
	}()
	accountEnabled := a.account.Enabled
	if current, accErr := r.service.repo.GetAccount(a.ctx, a.lease.AccountID); accErr == nil {
		accountEnabled = current.Enabled
	}
	nativeAuthenticated := false
	if sess, sessErr := r.service.repo.GetNativeSession(a.ctx, a.lease.AccountID); sessErr == nil {
		nativeAuthenticated = sess.Status == "authenticated" && sess.SessionCiphertext != ""
	}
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
		if !restored {
			jobs = append(jobs, store.AccountJob{
				AccountID: lease.AccountID, JobType: RuntimeJobSessionRestore,
				DedupeKey: fmt.Sprintf("runtime-restore:%d", lease.AccountID),
				Priority:  1000, EgressGroup: group, OwnerEpoch: lease.OwnerEpoch, PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: first,
			})
		}
		for index, plan := range runtimeJobPlans {
			if !aps && (plan.kind == RuntimeJobAPSHeartbeat || plan.kind == RuntimeJobDeviceRegistration || plan.kind == RuntimeJobAPSCertificate) {
				continue
			}
			jobs = append(jobs, store.AccountJob{
				AccountID: lease.AccountID, JobType: plan.kind,
				Status: "pending", DedupeKey: fmt.Sprintf("runtime:%d:%s", lease.AccountID, plan.kind),
				Priority: plan.priority, EgressGroup: group, OwnerEpoch: lease.OwnerEpoch,
				PayloadJSON: "{}", MaxAttempts: 8, NextRunAt: first.Add(time.Duration(index) * time.Second),
			})
		}
	}
	ctx, cancel := context.WithTimeout(a.ctx, runtimeStoreTimeout)
	defer cancel()
	if batch, ok := r.repo.(interface {
		SeedRuntimeJobs(context.Context, store.AccountRuntimeLease, []store.AccountJob) ([]store.AccountJob, error)
	}); ok {
		if _, err := batch.SeedRuntimeJobs(ctx, lease, jobs); err != nil {
			return err
		}
	} else {
		for _, job := range jobs {
			if _, err := r.repo.SeedRuntimeJob(ctx, lease, job); err != nil {
				return err
			}
		}
	}
	seeded = true
	return nil
}

func (r *runtimeState) dispatchJobs() {
	available := cap(r.slots) - len(r.slots)
	if available == 0 {
		return
	}
	r.mu.Lock()
	type claimAccount struct {
		owner *runtimeAccount
		lease store.AccountRuntimeLease
	}
	accounts := make([]claimAccount, 0, len(r.accounts))
	for _, a := range r.accounts {
		if !a.draining && a.ctx.Err() == nil && r.now().Before(a.stopAt) {
			accounts = append(accounts, claimAccount{owner: a, lease: a.lease})
		}
	}
	r.mu.Unlock()
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].lease.AccountID < accounts[j].lease.AccountID })
	start := sort.Search(len(accounts), func(i int) bool { return accounts[i].lease.AccountID > r.nextAccount })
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
			return
		}
		ctx, cancel := context.WithTimeout(a.ctx, runtimeStoreTimeout)
		job, err := r.repo.ClaimAccountJob(ctx, candidate.lease, r.ownerID, runtimeJobClaimTTL)
		cancel()
		if err != nil || job.AccountID != candidate.lease.AccountID || job.LockOwner != r.ownerID ||
			!r.currentJobOwner(a, job.AccountID, job.OwnerEpoch) {
			<-r.slots
			a.op <- struct{}{}
			continue
		}
		available--
		r.jobWG.Add(1)
		go func(a *runtimeAccount, job store.AccountJob) {
			defer r.jobWG.Done()
			defer func() { <-r.slots }()
			defer func() { a.op <- struct{}{} }()
			ctx, cancel := r.jobContext(a, job)
			defer cancel()
			r.runJobWithPermit(ctx, a, job)
		}(a, job)
	}
}

func (r *runtimeState) currentJobOwner(a *runtimeAccount, id, epoch int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accounts[id] == a && !a.draining && a.ctx.Err() == nil &&
		r.now().Before(a.stopAt) && a.lease.OwnerEpoch == epoch
}

func (r *runtimeState) runJob(job store.AccountJob) {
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
	if job.JobType == RuntimeJobNativeRenewal || job.JobType == RuntimeJobSessionRestore {
		timeout = 2 * time.Minute
	}
	deadline := minRuntimeTime(r.now().Add(timeout), job.LockUntil.Add(-runtimeStoreTimeout))
	return context.WithDeadline(a.ctx, deadline)
}

// The caller holds both the account permit and a worker slot.
func (r *runtimeState) runJobWithPermit(ctx context.Context, a *runtimeAccount, job store.AccountJob) {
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
	// APS 的传输心跳由 Go 连接负责，这个任务只修复已经结束的连接。
	if job.JobType != RuntimeJobAPSHeartbeat {
		if delay := r.budgets.take(r.now(), a.group); delay > 0 {
			r.finishJob(a, job, errRuntimeRestorePending, delay+runtimeJitter(time.Second))
			return
		}
	}
	err = r.executeJob(ctx, a, job.JobType)
	delay := runtimeJitter(plan.interval)
	if errors.Is(err, errRuntimeRestorePending) {
		delay = runtimeJitter(5 * time.Second)
	} else if err != nil {
		delay = runtimeRetryDelay(int64(job.Attempts))
	}
	r.finishJob(a, job, err, delay)
}

func (r *runtimeState) finishJob(a *runtimeAccount, job store.AccountJob, jobErr error, delay time.Duration) {
	r.mu.Lock()
	lease := a.lease
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeStoreTimeout)
	defer cancel()
	if shouldRecordRuntimeJobRisk(jobErr) {
		r.service.RecordAccountRiskOutcome(ctx, a.account, "", jobErr)
		if paused := r.service.accountRiskPause(ctx, job.AccountID); paused != nil {
			jobErr = paused
		}
	}
	job.Status = "pending"
	job.NextRunAt = r.now().Add(delay)
	job.LastErrorCode, job.LastErrorMessage = "", ""
	if jobErr != nil {
		job.LastErrorCode = "APPLE_RUNTIME_JOB_RETRY"
		job.LastErrorMessage = "设备维护任务等待重试"
		switch {
		case errors.Is(jobErr, ErrAntiBanPanicStop):
			job.LastErrorCode = ErrAntiBanPanicStop.Error()
			job.LastErrorMessage = "全局防封熔断已启用，任务暂停"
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
	case errors.Is(jobErr, ErrAntiBanPanicStop), errors.Is(jobErr, ErrAccountRiskFrozen):
		job.NextRunAt = r.now().Add(max(delay, runtimeJobPauseCooldown))
		var paused interface{ AccountRiskResumeAt() time.Time }
		if errors.As(jobErr, &paused) && paused.AccountRiskResumeAt().After(r.now()) {
			job.NextRunAt = paused.AccountRiskResumeAt()
		}
		err = r.repo.RescheduleRuntimeJob(ctx, lease, job, job.NextRunAt, job.LastErrorCode, job.LastErrorMessage)
	case errors.Is(jobErr, ErrAccountUnavailable):
		err = r.repo.FinishAccountJob(ctx, lease, job, "cancelled", "{}")
	case jobErr != nil && !errors.Is(jobErr, errRuntimeRestorePending):
		if isTerminalRuntimeJobError(jobErr) || (job.MaxAttempts > 0 && job.Attempts >= job.MaxAttempts) {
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

func (r *runtimeState) executeJob(ctx context.Context, a *runtimeAccount, kind string) error {
	id := a.lease.AccountID
	if kind == RuntimeJobAPSHeartbeat {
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
		return r.checkSession(ctx, a)
	case RuntimeJobAPSHeartbeat:
		return r.ensureAPS(ctx, a, false)
	case RuntimeJobDeviceRegistration:
		dev, err := r.service.repo.GetAppleAPSDevice(ctx, id)
		if err != nil {
			if readinessMissing(err) {
				return nil
			}
			return err
		}
		if !dev.Enabled || !dev.DeviceRegistered {
			return nil
		}
		_, err = r.service.RegisterTrustedDevice(ctx, id, dev.DeviceName)
		return err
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
