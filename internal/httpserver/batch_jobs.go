package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

type batchJobRequest struct {
	Kind            string  `json:"kind"`
	IdempotencyKey  string  `json:"idempotency_key"`
	ShardSize       int     `json:"shard_size"`
	MaxAttempts     int     `json:"max_attempts"`
	AccountIDs      []int64 `json:"account_ids"`
	AliasIDs        []int64 `json:"alias_ids"`
	CountPerAccount int     `json:"count_per_account"`
	LabelPrefix     string  `json:"label_prefix"`
	GroupID         *int64  `json:"group_id"`
	AutoHeal        bool    `json:"auto_heal"`
}

func batchPermission(kind string, heal bool) string {
	if kind == "account_doctor" && heal {
		return adminPermissionManageAccount
	}
	return map[string]string{"alias_create": adminPermissionWriteHMEFamily, "alias_delete": adminPermissionWriteHMEFamily, "account_sync": adminPermissionManageAccount, "account_doctor": adminPermissionView}[kind]
}

type batchJobCreateStore interface {
	adminGrantRepository
	GetAdminByID(context.Context, int64) (domain.Admin, error)
	GetBatchJobByIdempotency(context.Context, int64, string) (store.BatchJob, error)
	GetBatchJob(context.Context, int64) (store.BatchJob, []store.BatchJobItem, error)
	GetAlias(context.Context, int64) (domain.Alias, error)
	GetAccount(context.Context, int64) (domain.Account, error)
	GetMailGroup(context.Context, int64) (domain.MailGroup, error)
	CreateBatchJob(context.Context, store.BatchJob, []store.BatchJobItem) (store.BatchJob, bool, error)
}

func (s *Server) batchAuthorized(ctx context.Context, adminID int64, job store.BatchJob, items []store.BatchJobItem, read bool) (bool, error) {
	return batchAuthorizedWithStore(ctx, s.store, adminID, job, items, read)
}

func batchAuthorizedWithStore(ctx context.Context, st interface {
	adminGrantRepository
	GetAdminByID(context.Context, int64) (domain.Admin, error)
}, adminID int64, job store.BatchJob, items []store.BatchJobItem, read bool) (bool, error) {
	admin, err := st.GetAdminByID(ctx, adminID)
	if err != nil || admin.Disabled {
		return false, err
	}
	grants, err := loadAdminGrantSnapshot(ctx, st, adminID)
	if err != nil {
		return false, err
	}
	var options batchJobRequest
	if err = json.Unmarshal([]byte(job.OptionsJSON), &options); err != nil {
		return false, err
	}
	permission := batchPermission(job.Kind, options.AutoHeal)
	if permission == "" {
		return false, nil
	}
	if len(items) == 0 {
		return read && job.CreatedByAdminID == adminID, nil
	}
	for _, item := range items {
		if !grants.allows(item.AccountID, permission) && (!read || !grants.allows(item.AccountID, adminPermissionView)) {
			return false, nil
		}
	}
	return true, nil
}

func batchCreateAggregateAllowed(grants *adminGrantSnapshot, kind string, autoHeal bool) bool {
	for _, permission := range []string{batchPermission(kind, autoHeal), adminPermissionView} {
		if grants.allows(0, permission) || grants.unlistedAccountAllows(permission) {
			return true
		}
		for accountID := range grants.permissions {
			if accountID > 0 && grants.allows(accountID, permission) {
				return true
			}
		}
	}
	return false
}
func batchIDs(ids []int64) ([]int64, error) {
	slices.Sort(ids)
	for _, id := range ids {
		if id < 1 {
			return nil, errors.New("invalid target")
		}
	}
	return slices.Compact(ids), nil
}
func (s *Server) adminAPICreateBatchJob(c *gin.Context) {
	s.adminAPICreateBatchJobWithStore(c, s.store)
}

func (s *Server) adminAPICreateBatchJobWithStore(c *gin.Context, st batchJobCreateStore) {
	input := batchJobRequest{ShardSize: 10, MaxAttempts: 3, CountPerAccount: 1}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if batchPermission(input.Kind, input.AutoHeal) == "" || input.ShardSize < 1 || input.ShardSize > 50 || input.MaxAttempts < 1 || input.MaxAttempts > 5 || input.CountPerAccount < 1 || input.CountPerAccount > 20 || utf8.RuneCountInString(input.IdempotencyKey) > 128 || utf8.RuneCountInString(input.LabelPrefix) > 64 || strings.ContainsAny(input.IdempotencyKey+input.LabelPrefix, "\x00\r\n") || input.GroupID != nil && *input.GroupID < 1 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "批量任务参数无效")
		return
	}
	var err error
	input.AccountIDs, err = batchIDs(input.AccountIDs)
	if err == nil {
		input.AliasIDs, err = batchIDs(input.AliasIDs)
	}
	if err != nil || len(input.AccountIDs) > 200 || len(input.AliasIDs) > 500 || input.Kind == "alias_delete" && len(input.AccountIDs) > 0 || input.Kind != "alias_delete" && len(input.AliasIDs) > 0 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "批量任务目标无效")
		return
	}
	grants, grantErr := s.adminAPIGrantSnapshot(c)
	if grantErr != nil {
		s.writeAdminAPIInternalError(c, grantErr)
		return
	}
	if !batchCreateAggregateAllowed(grants, input.Kind, input.AutoHeal) {
		s.adminAPIDenyResourcePermission(c, 0, batchPermission(input.Kind, input.AutoHeal))
		return
	}
	items := []store.BatchJobItem{}
	options, _ := json.Marshal(input)
	digest := sha256.Sum256(options)
	session := mustSession(c)
	job := store.BatchJob{Kind: input.Kind, CreatedByAdminID: session.AdminID, CreatedByUsername: session.Username, IdempotencyKey: input.IdempotencyKey, PayloadFingerprint: hex.EncodeToString(digest[:]), OptionsJSON: string(options), ShardSize: input.ShardSize, MaxAttempts: input.MaxAttempts}
	existing, e := st.GetBatchJobByIdempotency(c.Request.Context(), session.AdminID, input.IdempotencyKey)
	reused := e == nil
	if reused {
		if existing.PayloadFingerprint != job.PayloadFingerprint {
			s.batchError(c, store.ErrBatchIdempotencyConflict)
			return
		}
		job, items, err = st.GetBatchJob(c.Request.Context(), existing.ID)
	} else if !errors.Is(e, store.ErrNotFound) {
		err = e
	}
	if err != nil {
		s.batchError(c, err)
		return
	}
	ids, n := input.AccountIDs, 1
	if input.Kind == "alias_delete" {
		ids = input.AliasIDs
	}
	if input.Kind == "alias_create" {
		n = input.CountPerAccount
	}
	if reused {
		ids = nil
	}
	for _, id := range ids {
		item := store.BatchJobItem{AccountID: id, TargetID: id}
		if input.Kind == "alias_delete" {
			var alias domain.Alias
			alias, err = st.GetAlias(c.Request.Context(), id)
			item.AccountID, item.TargetLabel = alias.AccountID, alias.Address
		} else {
			var account domain.Account
			account, err = st.GetAccount(c.Request.Context(), id)
			item.TargetLabel = account.Name
		}
		if err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		for range n {
			items = append(items, item)
		}
	}
	if len(items) == 0 || input.Kind == "alias_create" && len(items) > 200 {
		writeAdminAPIError(c, 400, "VALIDATION_FAILED", "任务数量超出范围")
		return
	}
	if input.GroupID != nil && !reused {
		if _, e := st.GetMailGroup(c.Request.Context(), *input.GroupID); e != nil {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "邮箱分组无效")
			return
		}
	}
	allowed, e := batchAuthorizedWithStore(c.Request.Context(), st, session.AdminID, job, items, false)
	if e != nil {
		s.writeAdminAPIInternalError(c, e)
		return
	}
	if !allowed {
		s.adminAPIDenyResourcePermission(c, 0, batchPermission(input.Kind, input.AutoHeal))
		return
	}
	if !reused {
		job, reused, e = st.CreateBatchJob(c.Request.Context(), job, items)
	}
	if e != nil {
		s.batchError(c, e)
		return
	}
	s.audit(c, &session.AdminID, session.Username, "batch.create", "batch_job", fmt.Sprint(job.ID), "success", input.Kind)
	s.notifyBatchJobs()
	status := http.StatusCreated
	if reused {
		status = http.StatusOK
	}
	job.CanControl = allowed
	writeAdminAPIData(c, status, gin.H{"job": job, "reused": reused})
}
func (s *Server) batchError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrBatchIdempotencyConflict):
		writeAdminAPIError(c, 409, "IDEMPOTENCY_CONFLICT", "幂等键已用于其他任务")
	case errors.Is(err, store.ErrBatchJobState):
		writeAdminAPIError(c, 409, "BATCH_JOB_STATE_CONFLICT", "当前任务状态不支持此操作")
	default:
		s.writeAdminAPIStoreReadError(c, err)
	}
}
func batchPage[T any](c *gin.Context, items []T, defaultLimit int) ([]T, gin.H, bool) {
	limit, ok := adminAPIQueryInt(c, "limit", defaultLimit, 1, 200)
	if !ok {
		return nil, nil, false
	}
	offset, ok := adminAPIQueryInt(c, "offset", 0, 0, adminAPIMaxPageOffset)
	if !ok {
		return nil, nil, false
	}
	return items[min(offset, len(items)):min(offset+limit, len(items))], adminAPIPagination(limit, offset, len(items)), true
}
func (s *Server) adminAPIListBatchJobs(c *gin.Context) {
	if _, ok := adminListSort(c, "batch-jobs"); !ok {
		return
	}
	jobs, err := s.store.ListBatchJobs(c.Request.Context())
	if err != nil {
		s.batchError(c, err)
		return
	}
	visible := []store.BatchJob{}
	active, dead := 0, 0
	for _, job := range jobs {
		_, items, e := s.store.GetBatchJob(c.Request.Context(), job.ID)
		if e != nil {
			s.batchError(c, e)
			return
		}
		allowed, e := s.batchAuthorized(c.Request.Context(), mustSession(c).AdminID, job, items, true)
		if e != nil {
			s.batchError(c, e)
			return
		}
		if !allowed {
			continue
		}
		if job.Status == "queued" || job.Status == "running" {
			active++
		}
		dead += job.DeadLetterItems
		if (c.Query("kind") == "" || c.Query("kind") == job.Kind) && (c.Query("status") == "" || c.Query("status") == job.Status) {
			job.CanControl, e = s.batchAuthorized(c.Request.Context(), mustSession(c).AdminID, job, items, false)
			if e != nil {
				s.batchError(c, e)
				return
			}
			visible = append(visible, job)
		}
	}
	page, pagination, ok := batchPage(c, visible, 50)
	if ok {
		checkedAt := s.now().UTC()
		var lastTaskAt *time.Time
		for _, job := range visible {
			candidate := job.UpdatedAt
			if job.FinishedAt != nil {
				candidate = *job.FinishedAt
			}
			if lastTaskAt == nil || candidate.After(*lastTaskAt) {
				value := candidate
				lastTaskAt = &value
			}
		}
		writeAdminAPIData(c, 200, gin.H{"items": page, "active_count": active, "dead_letter_count": dead, "pagination": pagination, "checked_at": checkedAt.Format(time.RFC3339), "last_task_at": adminAPIOptionalTime(lastTaskAt)})
	}
}
func (s *Server) adminAPIGetBatchJob(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	job, items, err := s.store.GetBatchJob(c.Request.Context(), id)
	if err != nil {
		s.batchError(c, err)
		return
	}
	read := c.Request.Method == http.MethodGet
	session := mustSession(c)
	allowed, err := s.batchAuthorized(c.Request.Context(), session.AdminID, job, items, read)
	if err != nil {
		s.batchError(c, err)
		return
	}
	if !allowed {
		if read {
			writeAdminAPIError(c, 404, "NOT_FOUND", "任务不存在")
		} else {
			var options batchJobRequest
			if err := json.Unmarshal([]byte(job.OptionsJSON), &options); err != nil {
				s.batchError(c, err)
				return
			}
			s.adminAPIDenyResourcePermission(c, 0, batchPermission(job.Kind, options.AutoHeal))
		}
		return
	}
	if !read {
		action := c.Param("action")
		if !strings.Contains("|pause|resume|cancel|retry-dead-letter|", "|"+action+"|") {
			writeAdminAPIError(c, 400, "VALIDATION_FAILED", "任务操作无效")
			return
		}
		job, err = s.store.ControlBatchJob(c.Request.Context(), id, action)
		if err != nil {
			s.batchError(c, err)
			return
		}
		s.audit(c, &session.AdminID, session.Username, "batch."+action, "batch_job", fmt.Sprint(id), "success", job.Kind)
		s.notifyBatchJobs()
		job.CanControl = allowed
		writeAdminAPIData(c, 200, gin.H{"job": job})
		return
	}
	job.CanControl, err = s.batchAuthorized(c.Request.Context(), session.AdminID, job, items, false)
	if err != nil {
		s.batchError(c, err)
		return
	}
	filtered := slices.DeleteFunc(items, func(item store.BatchJobItem) bool {
		return c.Query("item_status") != "" && item.Status != c.Query("item_status")
	})
	page, pagination, ok := batchPage(c, filtered, 100)
	if ok {
		writeAdminAPIData(c, 200, gin.H{"job": job, "items": page, "item_pagination": pagination})
	}
}
func (s *Server) notifyBatchJobs() {
	s.batchWakeOnce.Do(func() { s.batchWake = make(chan struct{}, 1) })
	select {
	case s.batchWake <- struct{}{}:
	default:
	}
}

// ProcessBatchJobsOnce runs one durable shard and is also used by deterministic cases.
func (s *Server) ProcessBatchJobsOnce(ctx context.Context) error {
	ctx = netproxy.WithoutManualEgress(ctx)
	s.batchMu.Lock()
	defer s.batchMu.Unlock()
	active, err := s.store.HasActiveBatchJobs(ctx)
	if err != nil || !active {
		return err
	}
	limit := 1
	for n := 0; n < limit; n++ {
		items, err := s.store.ClaimBatchJobItems(ctx)
		if err != nil || len(items) == 0 {
			return err
		}
		item := items[0]
		job, _, e := s.store.GetBatchJob(ctx, item.JobID)
		if e != nil {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			releaseErr := s.store.ReleaseBatchJobItem(releaseCtx, item)
			cancel()
			return errors.Join(e, releaseErr)
		}
		if n == 0 {
			limit = job.ShardSize
		}
		summary, code, message := "", "", ""
		if job.Status == "cancelled" {
			continue
		}
		if job.Status == "paused" {
			if e = s.store.ReleaseBatchJobItem(ctx, item); e != nil {
				return e
			}
			continue
		}
		allowed, e := s.batchAuthorized(ctx, job.CreatedByAdminID, job, []store.BatchJobItem{item}, false)
		if e == nil && !allowed {
			e = errors.New("operator permission changed")
		}
		if e == nil {
			summary, e = s.executeBatchItem(ctx, job, item)
		}
		if e != nil {
			api := classifyAdminAPIAppleError(e)
			code, message = api.Code, api.Message
			if !allowed {
				code, message = "FORBIDDEN", "操作员权限已变更"
			}
		}
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = s.store.FinishBatchJobItem(finishCtx, item, summary, code, message)
		cancel()
		if err != nil {
			return err
		}
	}
	// A full shard may leave more runnable items. Coalesce with concurrent submissions.
	s.notifyBatchJobs()
	return nil
}
func (s *Server) executeBatchItem(ctx context.Context, job store.BatchJob, item store.BatchJobItem) (string, error) {
	ctx, cancel := context.WithTimeout(netproxy.WithoutManualEgress(ctx), batchItemTimeout(job.Kind))
	defer cancel()
	var options batchJobRequest
	if err := json.Unmarshal([]byte(job.OptionsJSON), &options); err != nil {
		return "", err
	}
	account, err := s.store.GetAccount(ctx, item.AccountID)
	if err != nil {
		return "", err
	}
	switch job.Kind {
	case "account_doctor":
		result, e := s.accountDeviceDoctor(ctx, item.AccountID, options.AutoHeal)
		if e != nil {
			return "", e
		}
		return fmt.Sprint(result["overall_status"]), nil
	case "account_sync":
		if !account.Enabled {
			return "", errors.New("account disabled")
		}
		if s.sync == nil {
			return "", errors.New("sync service unavailable")
		}
		syncErr := s.sync(item.AccountID)
		if errors.Is(syncErr, syncer.ErrSyncPending) || errors.Is(syncErr, syncer.ErrSyncQueued) {
			syncErr = nil
		}
		return "同步已提交", syncErr
	case "alias_delete":
		if err = s.store.CheckBatchAliasDeletion(ctx, item.TargetID); err != nil {
			return "", err
		}
		alias, e := s.store.GetAlias(ctx, item.TargetID)
		if e != nil {
			if errors.Is(e, store.ErrNotFound) {
				return "已删除", nil
			}
			return "", e
		}
		if alias.AccountID != item.AccountID {
			return "", store.ErrNotFound
		}
		if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
			return "已删除", s.withAccountLock(ctx, item.AccountID, func() error { return s.store.DeleteAlias(ctx, item.TargetID) })
		}
		hme := s.hmeSyncSnapshot()
		if hme == nil {
			return "", errors.New("HME service unavailable")
		}
		return "已删除", hme.DeleteAlias(ctx, item.TargetID)
	case "alias_create":
		if !account.Enabled {
			return "", errors.New("account disabled")
		}
		var alias domain.Alias
		if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
			err = s.withAccountLock(ctx, item.AccountID, func() error {
				address, e := randomAliasAddress(account.EmailSuffix)
				if e != nil {
					return e
				}
				result, _, e := s.store.ImportCustomAliasesWithCredentialsStrict(ctx, item.AccountID, []domain.AliasImportCandidate{{Address: address, Label: options.LabelPrefix, Active: true}})
				if e == nil {
					if len(result.Created) != 1 {
						return errRandomAliasCollision
					}
					alias = result.Created[0]
				}
				return e
			})
		} else {
			creator, ok := s.hmeSyncSnapshot().(manualAliasCreator)
			if !ok {
				return "", errors.New("HME creation unavailable")
			}
			alias, err = creator.ProbeAliasWithChannel(ctx, item.AccountID, "auto")
		}
		if err != nil {
			return "", err
		}
		if options.GroupID != nil {
			if _, err = s.store.SetAliasGroup(ctx, alias.ID, options.GroupID); err != nil {
				return alias.Address + "（分组需处理）", nil
			}
		}
		return alias.Address, nil
	}
	return "", errors.New("unknown batch kind")
}

func batchItemTimeout(kind string) time.Duration {
	switch kind {
	case "account_sync":
		return 30 * time.Second
	case "account_doctor":
		return 2 * time.Minute
	case "alias_delete":
		return 3 * time.Minute
	default:
		return 5 * time.Minute
	}
}

// StartBatchJobWorker blocks until cancellation; the caller waits for its return during shutdown.
func (s *Server) StartBatchJobWorker(ctx context.Context) {
	ctx = netproxy.WithoutManualEgress(ctx)
	stopSelfHeal := s.startSelfHealWorker(ctx)
	defer stopSelfHeal()
	recoverItems := func(cutoff time.Time) {
		if _, err := s.store.RecoverStaleBatchJobItems(ctx, cutoff); err != nil && ctx.Err() == nil {
			s.logger.Error("批量任务恢复未完成")
		}
	}
	recoverItems(s.now().UTC())
	nextRecovery := s.now().Add(time.Minute)
	s.notifyBatchJobs()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.batchWake:
		case <-timer.C:
		}
		if !s.now().Before(nextRecovery) {
			recoverItems(s.now().Add(-15 * time.Minute))
			nextRecovery = s.now().Add(time.Minute)
		}
		if err := s.ProcessBatchJobsOnce(ctx); err != nil && ctx.Err() == nil {
			s.logger.Error("批量任务处理失败")
		}
		timer.Reset(min(30*time.Second, max(time.Second, nextRecovery.Sub(s.now()))))
	}
}
