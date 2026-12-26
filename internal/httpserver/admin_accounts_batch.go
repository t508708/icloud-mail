package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

const (
	adminAPIBatchCreateMaxItems    = 100
	adminAPIBatchDeleteMaxIDs      = 100
	adminAPIBatchDeleteMaxExpanded = 200
)

// 跨包隐式窄接口：未合入对应实现时走安全兼容回退，合入后自动切换高速实现。
type batchAccountEmailLookup interface {
	FindExistingAccountAndAliasEmails(context.Context, []string) (map[string]string, error)
}

type batchAccountAtomicCreator interface {
	CreateAccountsAtomic(context.Context, []domain.Account) ([]domain.Account, int, error)
}

type batchAccountAliasCounter interface {
	CountAliasesByAccountIDs(context.Context, []int64) (map[int64]int, error)
}

type mailSyncReceiverEvictor interface {
	EvictAccountConnectionWithReceivers(int64, []int64)
}

type automaticLoginBatchNotifier interface {
	NotifyAutomaticLogins([]int64)
}

type proxyEgressBatchScheduler interface {
	ScheduleProxyEgressProbes([]int64)
}

type deletedAccountCleanupPreparer interface {
	PrepareDeletedAccountCleanup(context.Context, domain.Account) func(context.Context)
}

type deletedAccountCleanupCapturer interface {
	CaptureDeletedAccountCleanup(context.Context, domain.Account) applefamily.DeletedAccountCleanup
	CleanupDeletedAccount(context.Context, applefamily.DeletedAccountCleanup)
}

type hmeRuntimeAccountEvictor interface {
	EvictRuntimeAccount(context.Context, int64) error
}

type batchAccountTreeResolver interface {
	ResolveAccountsTreeMeta(context.Context, []domain.Account, func(int64) bool) map[int64]applefamily.AccountTreeMeta
}

type batchAccountTreeStrictResolver interface {
	ResolveAccountsTreeMetaStrict(context.Context, []domain.Account, func(int64) bool, bool) (map[int64]applefamily.AccountTreeMeta, error)
}

type adminAccountBatchStore interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	GetAccountByEmail(context.Context, string) (domain.Account, error)
	ListAccounts(context.Context) ([]domain.Account, error)
	CreateAccount(context.Context, domain.Account) (domain.Account, error)
	DeleteAccount(context.Context, int64) error
	ListAliases(context.Context, ...int64) ([]domain.Alias, error)
	ListMailReceivers(context.Context) ([]store.MailReceiver, error)
}

var _ adminAccountBatchStore = (*store.Store)(nil)

func (s *Server) batchAccountStore() adminAccountBatchStore {
	if s.accountBatchStore != nil {
		return s.accountBatchStore
	}
	if s.store == nil {
		return nil
	}
	return s.store
}

func (s *Server) resolveBatchFamilyTarget() any {
	if s.batchFamilyTarget != nil {
		return s.batchFamilyTarget
	}
	if s.familyService == nil {
		return nil
	}
	return s.familyService
}

func (s *Server) findExistingAccountAndAliasEmails(ctx context.Context, emails []string) (map[string]string, error) {
	conflicts := make(map[string]string)
	if len(emails) == 0 {
		return conflicts, nil
	}
	st := s.batchAccountStore()
	if st == nil {
		return nil, errors.New("account store unavailable")
	}
	if lookup, ok := any(st).(batchAccountEmailLookup); ok {
		found, err := lookup.FindExistingAccountAndAliasEmails(ctx, emails)
		if err != nil {
			return nil, err
		}
		for email, kind := range found {
			norm := domain.NormalizeEmail(email)
			if norm == "" {
				continue
			}
			conflicts[norm] = kind
		}
		return conflicts, nil
	}
	for _, email := range emails {
		norm := domain.NormalizeEmail(email)
		if norm == "" {
			continue
		}
		if _, err := st.GetAccountByEmail(ctx, norm); err == nil {
			conflicts[norm] = "account"
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	return conflicts, nil
}

func (s *Server) countAliasesByAccountIDs(ctx context.Context, accountIDs []int64) (map[int64]int, error) {
	counts := make(map[int64]int, len(accountIDs))
	if len(accountIDs) == 0 {
		return counts, nil
	}
	st := s.batchAccountStore()
	if st == nil {
		return nil, errors.New("account store unavailable")
	}
	if counter, ok := any(st).(batchAccountAliasCounter); ok {
		got, err := counter.CountAliasesByAccountIDs(ctx, accountIDs)
		if err != nil {
			return nil, err
		}
		for id, n := range got {
			counts[id] = n
		}
		return counts, nil
	}
	aliases, err := st.ListAliases(ctx, accountIDs...)
	if err != nil {
		return nil, err
	}
	for _, alias := range aliases {
		counts[alias.AccountID]++
	}
	return counts, nil
}

func (s *Server) notifyAutomaticLoginsBatch(accountIDs []int64) {
	ids := uniquePositiveInt64s(accountIDs)
	if len(ids) == 0 {
		return
	}
	raw := s.hmeSyncSnapshot()
	if raw == nil {
		return
	}
	if notifier, ok := raw.(automaticLoginBatchNotifier); ok {
		notifier.NotifyAutomaticLogins(ids)
		return
	}
	for _, id := range ids {
		s.notifyAutomaticLogin(id)
	}
}

func (s *Server) scheduleProxyEgressProbesBatch(probeAccounts []domain.Account) {
	ids := make([]int64, 0, len(probeAccounts))
	seen := make(map[int64]struct{}, len(probeAccounts))
	for _, acc := range probeAccounts {
		if acc.ID <= 0 || !acc.Enabled {
			continue
		}
		if _, dup := seen[acc.ID]; dup {
			continue
		}
		seen[acc.ID] = struct{}{}
		ids = append(ids, acc.ID)
	}
	if len(ids) == 0 {
		return
	}
	if scheduler, ok := s.resolveBatchFamilyTarget().(proxyEgressBatchScheduler); ok {
		scheduler.ScheduleProxyEgressProbes(ids)
		return
	}
	// Fallback：未合入有界节流探测队列时，仅单号且开启代理才异步探测，避免多号并发触发 GeoIP 429 风暴。
	if len(ids) == 1 && s.familyService != nil {
		for _, acc := range probeAccounts {
			if acc.ID == ids[0] {
				probeAccountProxyEgressIfEnabled(s.familyService, acc, true)
				break
			}
		}
	}
}

type deleteAccountCoreResult struct {
	Account         domain.Account
	HandoverPending bool
}

func (s *Server) deleteAccountCore(ctx context.Context, id int64, batchMode bool) (deleteAccountCoreResult, error) {
	return s.deleteAccountCoreWithDeadline(ctx, id, batchMode, time.Time{})
}

func (s *Server) deleteAccountCoreWithDeadline(ctx context.Context, id int64, batchMode bool, syncEvictDeadline time.Time) (deleteAccountCoreResult, error) {
	st := s.batchAccountStore()
	if st == nil {
		return deleteAccountCoreResult{}, errors.New("account store unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var (
		snapshotAcc     domain.Account
		receiverIDs     []int64
		cleanupFamily   func(context.Context)
		capturedSnap    applefamily.DeletedAccountCleanup
		capturedCleanup deletedAccountCleanupCapturer
	)
	defer func() {
		clear(capturedSnap.RawDeviceID)
	}()
	err := s.withAccountLock(ctx, id, func() error {
		acc, readErr := st.GetAccount(ctx, id)
		if readErr != nil {
			return readErr
		}
		snapshotAcc = acc

		receiverSet := make(map[int64]struct{})
		if acc.ReceiverID != nil && *acc.ReceiverID > 0 {
			receiverSet[*acc.ReceiverID] = struct{}{}
		}
		if receivers, recvErr := st.ListMailReceivers(ctx); recvErr == nil {
			for _, recv := range receivers {
				if recv.ID > 0 && recv.Shared && recv.OwnerAccountID != nil && *recv.OwnerAccountID == id {
					receiverSet[recv.ID] = struct{}{}
				}
			}
		} else if s.logger != nil {
			s.logger.Warn("删除账号前快照共享收件器失败", "account_id", id, "error", recvErr)
		}
		if len(receiverSet) > 0 {
			receiverIDs = make([]int64, 0, len(receiverSet))
			for rid := range receiverSet {
				receiverIDs = append(receiverIDs, rid)
			}
			sort.Slice(receiverIDs, func(i, j int) bool { return receiverIDs[i] < receiverIDs[j] })
		}

		if capturer, ok := s.resolveBatchFamilyTarget().(deletedAccountCleanupCapturer); ok {
			capturedSnap = capturer.CaptureDeletedAccountCleanup(ctx, acc)
			capturedCleanup = capturer
		} else if preparer, ok := s.resolveBatchFamilyTarget().(deletedAccountCleanupPreparer); ok {
			cleanupFamily = preparer.PrepareDeletedAccountCleanup(ctx, acc)
		}

		return st.DeleteAccount(ctx, id)
	})
	if err != nil {
		return deleteAccountCoreResult{}, err
	}

	baseCleanupCtx := context.WithoutCancel(ctx)
	hme := s.hmeSyncSnapshot()
	if evictor, ok := hme.(interface{ EvictAccountTransport(int64) }); ok {
		evictor.EvictAccountTransport(id)
	}
	if runtimeEvictor, ok := hme.(hmeRuntimeAccountEvictor); ok {
		hmeCtx, hmeCancel := context.WithTimeout(baseCleanupCtx, 2*time.Second)
		_ = runtimeEvictor.EvictRuntimeAccount(hmeCtx, id)
		hmeCancel()
	}

	if capturedCleanup != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(baseCleanupCtx, 5*time.Second)
		capturedCleanup.CleanupDeletedAccount(cleanupCtx, capturedSnap)
		cleanupCancel()
	} else if cleanupFamily != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(baseCleanupCtx, 5*time.Second)
		cleanupFamily(cleanupCtx)
		cleanupCancel()
	} else if s.familyService != nil {
		s.familyService.EvictAccountTransport(id)
		runtimeCtx, runtimeCancel := context.WithTimeout(baseCleanupCtx, 2*time.Second)
		_ = s.familyService.EvictRuntimeAccount(runtimeCtx, id)
		runtimeCancel()
		geoCtx, geoCancel := context.WithTimeout(baseCleanupCtx, 2*time.Second)
		_ = s.familyService.DeleteAccountProxyEgressProfile(geoCtx, id)
		geoCancel()
	}

	syncEvictBudget := batchAccountRemoteEvictTimeout
	if batchMode && !syncEvictDeadline.IsZero() {
		remaining := time.Until(syncEvictDeadline)
		if remaining <= 0 {
			syncEvictBudget = 0
		} else if remaining < syncEvictBudget {
			syncEvictBudget = remaining
		}
	}
	handoverPending, evictErr := s.evictAccountRuntimeWithReceiversBudget(ctx, id, receiverIDs, batchMode, syncEvictBudget)
	return deleteAccountCoreResult{
		Account:         snapshotAcc,
		HandoverPending: handoverPending,
	}, evictErr
}

type adminAPIBatchCreateAccountDefaults struct {
	AccountRole      adminAPIOptionalString `json:"account_role"`
	MailboxType      adminAPIOptionalString `json:"mailbox_type"`
	ReceiveMode      adminAPIOptionalString `json:"receive_mode"`
	Enabled          *bool                  `json:"enabled"`
	Region           adminAPIOptionalString `json:"region"`
	Proxy            *adminAPIProxyInput    `json:"proxy"`
	AutoLoginEnabled *bool                  `json:"auto_login_enabled"`
}

type adminAPIBatchCreateAccountItem struct {
	AccountRole  adminAPIOptionalString  `json:"account_role"`
	Name         string                  `json:"name"`
	Email        string                  `json:"email"`
	AppleLoginID adminAPIOptionalString  `json:"apple_login_id"`
	Enabled      *bool                   `json:"enabled"`
	MailboxType  adminAPIOptionalString  `json:"mailbox_type"`
	AccountType  adminAPIOptionalString  `json:"account_type"`
	Provider     adminAPIOptionalString  `json:"provider"`
	ReceiveMode  adminAPIOptionalString  `json:"receive_mode"`
	EmailSuffix  adminAPIOptionalString  `json:"email_suffix"`
	CustomEmail  adminAPIOptionalString  `json:"custom_email"`
	IMAPHost     adminAPIOptionalString  `json:"imap_host"`
	IMAPPort     adminAPIOptionalInt     `json:"imap_port"`
	IMAPUsername string                  `json:"imap_username"`
	IMAPPassword string                  `json:"imap_password"`
	Region       adminAPIOptionalString  `json:"region"`
	Proxy        *adminAPIProxyInput     `json:"proxy"`
	AutoLogin    *adminAPIAutoLoginInput `json:"auto_login"`
}

type adminAPIBatchCreateAccountsRequest struct {
	DryRun      bool                                `json:"dry_run"`
	OnDuplicate string                              `json:"on_duplicate"`
	Defaults    *adminAPIBatchCreateAccountDefaults `json:"defaults"`
	Items       []adminAPIBatchCreateAccountItem    `json:"items"`
}

type adminAPIBatchCreateResultItem struct {
	Index       int                 `json:"index"`
	Email       string              `json:"email"`
	AccountRole string              `json:"account_role,omitempty"`
	Status      string              `json:"status"`
	AccountID   int64               `json:"account_id,omitempty"`
	Code        string              `json:"code,omitempty"`
	Message     string              `json:"message,omitempty"`
	Account     *adminAPIAccountDTO `json:"account,omitempty"`
}

type adminAPIBatchCreateAccountsResponse struct {
	DryRun      bool                            `json:"dry_run"`
	OnDuplicate string                          `json:"on_duplicate"`
	Requested   int                             `json:"requested"`
	Created     int                             `json:"created"`
	Ready       int                             `json:"ready"`
	Skipped     int                             `json:"skipped"`
	Failed      int                             `json:"failed"`
	Results     []adminAPIBatchCreateResultItem `json:"results"`
}

func validateBatchCreateDefaults(defaults *adminAPIBatchCreateAccountDefaults) string {
	if defaults == nil {
		return ""
	}
	if defaults.AccountRole.Present {
		if defaults.AccountRole.Null || !domain.ValidAccountRole(defaults.AccountRole.Value) {
			return "defaults.account_role 必须为 primary 或 member"
		}
	}
	if defaults.MailboxType.Present {
		if defaults.MailboxType.Null || domain.NormalizeMailboxType(defaults.MailboxType.Value) == "" {
			return "defaults.mailbox_type 必须是 icloud 或 custom"
		}
	}
	if defaults.ReceiveMode.Present {
		if defaults.ReceiveMode.Null || defaults.ReceiveMode.Value == "" || domain.NormalizeReceiveMode(defaults.ReceiveMode.Value) == "" {
			return "defaults.receive_mode 必须是 none、imap、webmail 或 apple_native"
		}
	}
	if defaults.Region.Present {
		if defaults.Region.Null {
			return "defaults.region 不能为 null"
		}
		region := strings.TrimSpace(defaults.Region.Value)
		if region != "" && region != "global" && region != "cn" {
			return "defaults.region 必须是 global 或 cn"
		}
	}
	return ""
}

func batchCreateItemDisplayEmail(item adminAPIBatchCreateAccountItem) string {
	if email := strings.TrimSpace(item.Email); email != "" {
		return email
	}
	if item.EmailSuffix.Present && !item.EmailSuffix.Null {
		return strings.TrimSpace(item.EmailSuffix.Value)
	}
	if item.CustomEmail.Present && !item.CustomEmail.Null {
		return strings.TrimSpace(item.CustomEmail.Value)
	}
	return ""
}

func (s *Server) adminAPIBatchCreateAccounts(c *gin.Context) {
	ctx := netproxy.WithoutManualEgress(c.Request.Context())
	c.Header("Cache-Control", "no-store")

	var input adminAPIBatchCreateAccountsRequest
	if !decodeAdminAPIJSONWithLimit(c, &input, adminAPIBatchMaxJSONBytes) {
		return
	}
	defer func() {
		for i := range input.Items {
			input.Items[i].IMAPPassword = ""
			if input.Items[i].AutoLogin != nil {
				input.Items[i].AutoLogin.Password = ""
				input.Items[i].AutoLogin.CodeURL = ""
			}
		}
	}()

	if len(input.Items) == 0 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请至少提供 1 条账号记录")
		return
	}
	if len(input.Items) > adminAPIBatchCreateMaxItems {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", fmt.Sprintf("单次批量添加最多支持 %d 个账号", adminAPIBatchCreateMaxItems))
		return
	}

	onDuplicate := strings.ToLower(strings.TrimSpace(input.OnDuplicate))
	if onDuplicate == "" {
		onDuplicate = "skip"
	}
	switch onDuplicate {
	case "skip", "fail", "abort":
	default:
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "on_duplicate 必须是 skip、fail 或 abort")
		return
	}
	if msg := validateBatchCreateDefaults(input.Defaults); msg != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", msg)
		return
	}

	defaultEnabled := true
	defaultAutoLoginEnabled := false
	defaultRegion := ""
	if input.Defaults != nil {
		if input.Defaults.Enabled != nil {
			defaultEnabled = *input.Defaults.Enabled
		}
		if input.Defaults.AutoLoginEnabled != nil {
			defaultAutoLoginEnabled = *input.Defaults.AutoLoginEnabled
		}
		if input.Defaults.Region.Present && !input.Defaults.Region.Null {
			defaultRegion = strings.TrimSpace(input.Defaults.Region.Value)
		}
	}

	type preparedItem struct {
		index   int
		account domain.Account
		ready   bool
	}

	results := make([]adminAPIBatchCreateResultItem, len(input.Items))
	prepared := make([]preparedItem, len(input.Items))
	seenEmails := make(map[string]int, len(input.Items))
	candidateEmails := make([]string, 0, len(input.Items))

	hasValidationError := false
	hasDuplicate := false

	duplicateStatus := "failed"
	if onDuplicate == "skip" {
		duplicateStatus = "skipped"
	}

	for i := range input.Items {
		item := input.Items[i]
		res := adminAPIBatchCreateResultItem{
			Index: i,
			Email: batchCreateItemDisplayEmail(item),
		}

		host, port, msg := adminAPIIMAPEndpointInput(item.IMAPHost, item.IMAPPort)
		if msg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}

		mailboxTypeOpt := item.MailboxType
		if !mailboxTypeOpt.Present && !item.AccountType.Present && !item.Provider.Present && input.Defaults != nil && input.Defaults.MailboxType.Present {
			mailboxTypeOpt = input.Defaults.MailboxType
		}
		mailboxType, emailSuffix, mailboxMsg := adminAPIMailboxInput(
			mailboxTypeOpt, item.AccountType, item.Provider, item.EmailSuffix, item.CustomEmail,
			domain.Account{}, true,
		)
		if mailboxMsg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", mailboxMsg
			results[i] = res
			hasValidationError = true
			continue
		}

		enabled := defaultEnabled
		if item.Enabled != nil {
			enabled = *item.Enabled
		}
		inputBase := domain.Account{
			Enabled:     enabled,
			MailboxType: mailboxType,
			EmailSuffix: emailSuffix,
		}

		roleOpt := item.AccountRole
		if !roleOpt.Present && input.Defaults != nil && input.Defaults.AccountRole.Present {
			roleOpt = input.Defaults.AccountRole
		}
		if msg := adminAPIAccountRoleInput(roleOpt, &inputBase); msg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}
		res.AccountRole = inputBase.AccountRole

		receiveModeOpt := item.ReceiveMode
		if !receiveModeOpt.Present && input.Defaults != nil && input.Defaults.ReceiveMode.Present {
			receiveModeOpt = input.Defaults.ReceiveMode
		}
		if msg := adminAPIAccountReceiveIdentityInput(item.AppleLoginID, receiveModeOpt, &inputBase); msg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}

		account, password, msg := adminAPIAccountInputWithMailbox(
			item.Name, item.Email, item.IMAPUsername, item.IMAPPassword,
			host, port, inputBase,
		)
		if msg != "" {
			if account.Email != "" {
				res.Email = account.Email
			}
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}
		account.Enabled = enabled
		res.Email = account.Email
		res.AccountRole = account.AccountRole

		if item.Region.Present {
			if item.Region.Null {
				res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", "Apple 账户区域不能为 null"
				results[i] = res
				hasValidationError = true
				continue
			}
			r := strings.TrimSpace(item.Region.Value)
			if r != "" && r != "global" && r != "cn" {
				res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", "请选择 Apple 账户区域"
				results[i] = res
				hasValidationError = true
				continue
			}
		}
		effectiveRegion := defaultRegion
		if item.Region.Present && !item.Region.Null && strings.TrimSpace(item.Region.Value) != "" {
			effectiveRegion = strings.TrimSpace(item.Region.Value)
		}

		if password != "" {
			ciphertext, err := s.cipher.Encrypt(password)
			if err != nil {
				s.writeAdminAPIInternalError(c, err)
				return
			}
			account.PasswordCiphertext = ciphertext
		}

		var autoLoginInput *adminAPIAutoLoginInput
		if item.AutoLogin != nil {
			copied := *item.AutoLogin
			if copied.Enabled == nil {
				en := defaultAutoLoginEnabled
				copied.Enabled = &en
			}
			if strings.TrimSpace(copied.Region) == "" && effectiveRegion != "" {
				copied.Region = effectiveRegion
			}
			autoLoginInput = &copied
		} else if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeICloud && effectiveRegion != "" {
			disabled := false
			autoLoginInput = &adminAPIAutoLoginInput{
				Enabled: &disabled,
				Region:  effectiveRegion,
			}
		}

		var err error
		account.AutoLogin, msg, err = s.prepareAccountAutoLogin(ctx, autoLoginInput, account, domain.Account{})
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if msg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}

		var proxyInput *adminAPIProxyInput
		if item.Proxy != nil {
			copied := *item.Proxy
			proxyInput = &copied
		} else if input.Defaults != nil && input.Defaults.Proxy != nil {
			copied := *input.Defaults.Proxy
			proxyInput = &copied
		}
		account.Proxy, msg, err = s.prepareAccountProxy(proxyInput, domain.Account{})
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if msg != "" {
			res.Status, res.Code, res.Message = "failed", "VALIDATION_FAILED", msg
			results[i] = res
			hasValidationError = true
			continue
		}

		normEmail := domain.NormalizeEmail(account.Email)
		if _, dup := seenEmails[normEmail]; dup {
			res.Status = duplicateStatus
			res.Code = "DUPLICATE_IN_BATCH"
			res.Message = "批次内存在重复邮箱"
			results[i] = res
			hasDuplicate = true
			continue
		}
		seenEmails[normEmail] = i
		candidateEmails = append(candidateEmails, normEmail)
		res.Status = "ready"
		results[i] = res
		prepared[i] = preparedItem{
			index:   i,
			account: account,
			ready:   true,
		}
	}

	existingConflicts, err := s.findExistingAccountAndAliasEmails(ctx, candidateEmails)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}

	needsApproveSignin := false
	for i := range prepared {
		if !prepared[i].ready {
			continue
		}
		normEmail := domain.NormalizeEmail(prepared[i].account.Email)
		if conflictKind, exists := existingConflicts[normEmail]; exists {
			prepared[i].ready = false
			results[i].Status = duplicateStatus
			if conflictKind == "alias" {
				results[i].Code = "ALIAS_CONFLICT"
				results[i].Message = "该邮箱已被现有隐私邮箱占用"
			} else {
				results[i].Code = "ACCOUNT_EXISTS"
				results[i].Message = "这个主号已经存在"
			}
			hasDuplicate = true
			continue
		}
		if s.autoLoginNeedsApproveSignin(ctx, prepared[i].account.AutoLogin) {
			needsApproveSignin = true
		}
	}

	// 写库前统一预检 approve_signin（绝不在写循环内 Abort）。
	if needsApproveSignin {
		snapshot, snapErr := s.adminAPIGrantSnapshot(c)
		if snapErr != nil {
			s.writeAdminAPIInternalError(c, snapErr)
			return
		}
		if !snapshot.allows(0, adminPermissionApproveSignin) {
			admin := mustSession(c)
			s.audit(c, &admin.AdminID, admin.Username, "resource_authorization", "account", "0", "denied", "permission="+adminPermissionApproveSignin)
			writeAdminAPIError(c, http.StatusForbidden, "FORBIDDEN", "当前管理员缺少 approve_signin 权限，无法批量启用本地受信任设备自动保活")
			return
		}
	}

	readyCount, skippedCount, failedCount := countBatchCreateResults(results)
	if input.DryRun {
		writeAdminAPIData(c, http.StatusOK, adminAPIBatchCreateAccountsResponse{
			DryRun:      true,
			OnDuplicate: onDuplicate,
			Requested:   len(input.Items),
			Created:     0,
			Ready:       readyCount,
			Skipped:     skippedCount,
			Failed:      failedCount,
			Results:     results,
		})
		return
	}

	if onDuplicate == "abort" && (hasValidationError || hasDuplicate) {
		details := gin.H{
			"requested": len(input.Items),
			"ready":     readyCount,
			"skipped":   skippedCount,
			"failed":    failedCount,
			"results":   results,
		}
		if hasValidationError {
			writeAdminAPIErrorDetails(c, http.StatusBadRequest, "VALIDATION_FAILED", "批量添加存在校验失败项，已中止本次提交", details)
		} else {
			writeAdminAPIErrorDetails(c, http.StatusConflict, "ACCOUNT_EXISTS", "批量添加存在重复账号，已中止本次提交", details)
		}
		return
	}

	st := s.batchAccountStore()
	if st == nil {
		s.writeAdminAPIInternalError(c, errors.New("account store unavailable"))
		return
	}

	createdCount := 0
	probeAccounts := make([]domain.Account, 0, readyCount)
	autoLoginIDs := make([]int64, 0, readyCount)

	if onDuplicate == "abort" {
		if atomicCreator, ok := any(st).(batchAccountAtomicCreator); ok {
			readyIdx := make([]int, 0, readyCount)
			readyAccounts := make([]domain.Account, 0, readyCount)
			for i := range prepared {
				if !prepared[i].ready {
					continue
				}
				readyIdx = append(readyIdx, i)
				readyAccounts = append(readyAccounts, prepared[i].account)
			}
			createdList, failPos, createErr := atomicCreator.CreateAccountsAtomic(ctx, readyAccounts)
			if createErr != nil {
				if failPos >= 0 && failPos < len(readyIdx) {
					origIdx := readyIdx[failPos]
					switch {
					case errors.Is(createErr, store.ErrAliasIdentityConflict):
						results[origIdx].Status = duplicateStatus
						results[origIdx].Code = "ALIAS_CONFLICT"
						results[origIdx].Message = "该邮箱已被现有隐私邮箱占用"
					case adminAPIUniqueConstraint(createErr):
						results[origIdx].Status = duplicateStatus
						results[origIdx].Code = "ACCOUNT_EXISTS"
						results[origIdx].Message = "这个主号已经存在"
					default:
						results[origIdx].Status = "failed"
						results[origIdx].Code = "CREATE_FAILED"
						results[origIdx].Message = "创建账号失败"
					}
				}
				details := gin.H{
					"on_duplicate": onDuplicate,
					"requested":    len(input.Items),
					"results":      results,
				}
				if errors.Is(createErr, store.ErrAliasIdentityConflict) || adminAPIUniqueConstraint(createErr) {
					writeAdminAPIErrorDetails(c, http.StatusConflict, "ACCOUNT_EXISTS", "批量添加存在重复账号，已中止本次提交", details)
				} else {
					if s.logger != nil {
						s.logger.Warn("批量原子添加账号写库失败", "error", createErr, "request_id", requestID(c))
					}
					s.writeAdminAPIInternalError(c, createErr)
				}
				return
			}
			for pos, created := range createdList {
				i := readyIdx[pos]
				dto := adminAPIAccountFromDomain(created)
				results[i].Status = "created"
				results[i].AccountID = created.ID
				results[i].AccountRole = dto.AccountRole
				results[i].Email = dto.Email
				results[i].Account = &dto
				createdCount++
				if created.Enabled {
					probeAccounts = append(probeAccounts, created)
					if prepared[i].account.AutoLogin != nil && prepared[i].account.AutoLogin.Enabled {
						autoLoginIDs = append(autoLoginIDs, created.ID)
					}
				}
			}
			readyCount = 0
		}
	}

	if readyCount > 0 {
		for i := range prepared {
			if !prepared[i].ready {
				continue
			}
			created, createErr := st.CreateAccount(ctx, prepared[i].account)
			if createErr != nil {
				switch {
				case errors.Is(createErr, store.ErrAliasIdentityConflict):
					results[i].Status = duplicateStatus
					results[i].Code = "ALIAS_CONFLICT"
					results[i].Message = "该邮箱已被现有隐私邮箱占用"
				case adminAPIUniqueConstraint(createErr):
					results[i].Status = duplicateStatus
					results[i].Code = "ACCOUNT_EXISTS"
					results[i].Message = "这个主号已经存在"
				default:
					if s.logger != nil {
						s.logger.Warn("批量添加账号写库失败", "index", i, "error", createErr, "request_id", requestID(c))
					}
					results[i].Status = "failed"
					results[i].Code = "CREATE_FAILED"
					results[i].Message = "创建账号失败"
				}
				continue
			}

			dto := adminAPIAccountFromDomain(created)
			results[i].Status = "created"
			results[i].AccountID = created.ID
			results[i].AccountRole = dto.AccountRole
			results[i].Email = dto.Email
			results[i].Account = &dto
			createdCount++

			if created.Enabled {
				probeAccounts = append(probeAccounts, created)
				if prepared[i].account.AutoLogin != nil && prepared[i].account.AutoLogin.Enabled {
					autoLoginIDs = append(autoLoginIDs, created.ID)
				}
			}
		}
	}

	if len(probeAccounts) > 0 {
		s.scheduleProxyEgressProbesBatch(probeAccounts)
	}
	if len(autoLoginIDs) > 0 {
		s.notifyAutomaticLoginsBatch(autoLoginIDs)
	}

	_, skippedCount, failedCount = countBatchCreateResults(results)
	auditResult := "success"
	if createdCount == 0 && failedCount > 0 {
		auditResult = "failed"
	} else if createdCount > 0 && failedCount > 0 {
		auditResult = "partial"
	}
	session := mustSession(c)
	auditDetail := fmt.Sprintf("requested=%d created=%d skipped=%d failed=%d on_duplicate=%s", len(input.Items), createdCount, skippedCount, failedCount, onDuplicate)
	s.audit(c, &session.AdminID, session.Username, "batch_create", "account", "", auditResult, auditDetail)
	s.invalidateAdminReadCaches()
	s.invalidateAccountRealtimeCaches(ctx, 0)

	writeAdminAPIData(c, http.StatusOK, adminAPIBatchCreateAccountsResponse{
		DryRun:      false,
		OnDuplicate: onDuplicate,
		Requested:   len(input.Items),
		Created:     createdCount,
		Ready:       0,
		Skipped:     skippedCount,
		Failed:      failedCount,
		Results:     results,
	})
}

func countBatchCreateResults(results []adminAPIBatchCreateResultItem) (ready, skipped, failed int) {
	for _, item := range results {
		switch item.Status {
		case "ready":
			ready++
		case "skipped":
			skipped++
		case "failed":
			failed++
		}
	}
	return ready, skipped, failed
}

type adminAPIBatchDeleteAccountsRequest struct {
	AccountIDs     []int64 `json:"account_ids"`
	CascadeMembers bool    `json:"cascade_members"`
	DryRun         bool    `json:"dry_run"`
}

type adminAPIBatchDeleteDetachedMember struct {
	AccountID          int64  `json:"account_id"`
	Email              string `json:"email"`
	Name               string `json:"name"`
	AccountRole        string `json:"account_role"`
	OrganizerAccountID int64  `json:"organizer_account_id"`
	OrganizerEmail     string `json:"organizer_email"`
	AliasCount         int    `json:"alias_count"`
}

type adminAPIBatchDeleteResultItem struct {
	AccountID              int64  `json:"account_id"`
	Email                  string `json:"email,omitempty"`
	Name                   string `json:"name,omitempty"`
	AccountRole            string `json:"account_role,omitempty"`
	Cascaded               bool   `json:"cascaded,omitempty"`
	CascadedFromAccountID  int64  `json:"cascaded_from_account_id,omitempty"`
	AliasCount             int    `json:"alias_count"`
	Deletable              bool   `json:"deletable"`
	Deleted                bool   `json:"deleted"`
	RuntimeHandoverPending bool   `json:"runtime_handover_pending,omitempty"`
	Code                   string `json:"code,omitempty"`
	Message                string `json:"message,omitempty"`
}

type adminAPIBatchDeleteSummary struct {
	RequestedCount                  int `json:"requested_count"`
	TargetCount                     int `json:"target_count"`
	PrimaryCount                    int `json:"primary_count"`
	MemberCount                     int `json:"member_count"`
	CascadedMemberCount             int `json:"cascaded_member_count"`
	DeletableCount                  int `json:"deletable_count"`
	DeletedCount                    int `json:"deleted_count"`
	FailedCount                     int `json:"failed_count"`
	HandoverPendingCount            int `json:"handover_pending_count"`
	TotalAliasesAffected            int `json:"total_aliases_affected"`
	DetachedMemberCount             int `json:"detached_member_count"`
	UnauthorizedAttachedMemberCount int `json:"unauthorized_attached_member_count"`
}

type adminAPIBatchDeleteAccountsResponse struct {
	DryRun               bool                                `json:"dry_run"`
	CascadeMembers       bool                                `json:"cascade_members"`
	Requested            int                                 `json:"requested"`
	Deleted              int                                 `json:"deleted"`
	Failed               int                                 `json:"failed"`
	TotalAliasesAffected int                                 `json:"total_aliases_affected"`
	Summary              adminAPIBatchDeleteSummary          `json:"summary"`
	DetachedMembers      []adminAPIBatchDeleteDetachedMember `json:"detached_members"`
	Results              []adminAPIBatchDeleteResultItem     `json:"results"`
}

func (s *Server) adminAPIBatchDeleteAccounts(c *gin.Context) {
	ctx := netproxy.WithoutManualEgress(c.Request.Context())
	c.Header("Cache-Control", "no-store")

	var input adminAPIBatchDeleteAccountsRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if len(input.AccountIDs) == 0 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请至少选择 1 个要删除的账号")
		return
	}
	uniqueIDs := make([]int64, 0, len(input.AccountIDs))
	requestedSet := make(map[int64]struct{}, len(input.AccountIDs))
	for _, id := range input.AccountIDs {
		if id <= 0 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_ids 必须全部为正整数")
			return
		}
		if _, dup := requestedSet[id]; dup {
			continue
		}
		requestedSet[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) > adminAPIBatchDeleteMaxIDs {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", fmt.Sprintf("单次批量删除最多选择 %d 个账号", adminAPIBatchDeleteMaxIDs))
		return
	}

	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	st := s.batchAccountStore()
	if st == nil {
		s.writeAdminAPIInternalError(c, errors.New("account store unavailable"))
		return
	}
	allAccounts, err := st.ListAccounts(ctx)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	accountByID := make(map[int64]domain.Account, len(allAccounts))
	for _, acc := range allAccounts {
		accountByID[acc.ID] = acc
	}

	// 纯本地构建主号 -> 本地子号归属映射（零网络请求）。
	// 优先调用包含停用主号且透传读取错误的严格解析接口，防止读取失败或停用主号遗漏关联子号；
	// 内部传全量视图回调以完整识别跨租户无权子号，响应阶段严格过滤绝不泄露无权子号身份信息。
	var treeMeta map[int64]applefamily.AccountTreeMeta
	if len(allAccounts) > 0 {
		if strictResolver, ok := s.resolveBatchFamilyTarget().(batchAccountTreeStrictResolver); ok {
			var treeErr error
			treeMeta, treeErr = strictResolver.ResolveAccountsTreeMetaStrict(ctx, allAccounts, func(int64) bool { return true }, true)
			if treeErr != nil {
				s.writeAdminAPIInternalError(c, treeErr)
				return
			}
		} else if resolver, ok := s.resolveBatchFamilyTarget().(batchAccountTreeResolver); ok {
			treeMeta = resolver.ResolveAccountsTreeMeta(ctx, allAccounts, func(int64) bool { return true })
		}
	}
	childrenByOrganizer := make(map[int64][]domain.Account)
	for _, acc := range allAccounts {
		meta := treeMeta[acc.ID]
		orgID := meta.FamilyOrganizerAccountID
		if orgID > 0 && orgID != acc.ID {
			if _, ok := accountByID[orgID]; ok {
				childrenByOrganizer[orgID] = append(childrenByOrganizer[orgID], acc)
			}
		}
	}
	for orgID := range childrenByOrganizer {
		sort.Slice(childrenByOrganizer[orgID], func(i, j int) bool {
			return childrenByOrganizer[orgID][i].ID < childrenByOrganizer[orgID][j].ID
		})
	}

	type deleteTarget struct {
		account      domain.Account
		cascaded     bool
		cascadedFrom int64
	}

	rejectedItems := make([]adminAPIBatchDeleteResultItem, 0)
	targetByID := make(map[int64]deleteTarget, len(uniqueIDs))
	selectedDeletableOrganizers := make([]domain.Account, 0)
	unauthorizedAttachedSet := make(map[int64]struct{})

	for _, reqID := range uniqueIDs {
		if !snapshot.allows(reqID, adminPermissionManageAccount) {
			rejectedItems = append(rejectedItems, adminAPIBatchDeleteResultItem{
				AccountID: reqID,
				Deletable: false,
				Deleted:   false,
				Code:      "FORBIDDEN",
				Message:   "当前管理员无权删除该账号",
			})
			continue
		}
		acc, exists := accountByID[reqID]
		if !exists {
			rejectedItems = append(rejectedItems, adminAPIBatchDeleteResultItem{
				AccountID: reqID,
				Deletable: false,
				Deleted:   false,
				Code:      "NOT_FOUND",
				Message:   "账号不存在",
			})
			continue
		}
		children := childrenByOrganizer[reqID]
		if input.CascadeMembers && len(children) > 0 {
			unauthorizedChildren := 0
			for _, child := range children {
				if !snapshot.allows(child.ID, adminPermissionManageAccount) {
					unauthorizedChildren++
					unauthorizedAttachedSet[child.ID] = struct{}{}
				}
			}
			if unauthorizedChildren > 0 {
				// 仅拒绝该主号且绝不级联其旗下任何子号，绝不泄露无权子号身份信息。
				rejectedItems = append(rejectedItems, adminAPIBatchDeleteResultItem{
					AccountID:   acc.ID,
					Email:       acc.Email,
					Name:        acc.Name,
					AccountRole: domain.NormalizeAccountRole(acc.AccountRole),
					Deletable:   false,
					Deleted:     false,
					Code:        "FORBIDDEN_CASCADE_MEMBER",
					Message:     "该主号下存在当前管理员无权删除的子号，无法级联删除",
				})
				continue
			}
			targetByID[acc.ID] = deleteTarget{account: acc}
			for _, child := range children {
				if existing, ok := targetByID[child.ID]; ok {
					// 若已被显式选中则保留非 cascaded 标记。
					if !existing.cascaded {
						continue
					}
				}
				_, explicitlySelected := requestedSet[child.ID]
				targetByID[child.ID] = deleteTarget{
					account:      child,
					cascaded:     !explicitlySelected,
					cascadedFrom: acc.ID,
				}
			}
		} else {
			targetByID[acc.ID] = deleteTarget{account: acc}
			if len(children) > 0 {
				selectedDeletableOrganizers = append(selectedDeletableOrganizers, acc)
			}
		}
	}

	if len(targetByID) > adminAPIBatchDeleteMaxExpanded {
		writeAdminAPIErrorDetails(
			c,
			http.StatusBadRequest,
			"VALIDATION_FAILED",
			fmt.Sprintf("级联展开后待删除账号总数为 %d，超过单次上限 %d 个", len(targetByID), adminAPIBatchDeleteMaxExpanded),
			gin.H{
				"expanded_count": len(targetByID),
				"max_expanded":   adminAPIBatchDeleteMaxExpanded,
			},
		)
		return
	}

	// 计算不级联模式下将被脱钩的子号（仅返回有 view/manage_account 权限的子号，其余仅脱敏计数）。
	detachedMembers := make([]adminAPIBatchDeleteDetachedMember, 0)
	detachedSeen := make(map[int64]struct{})
	for _, org := range selectedDeletableOrganizers {
		for _, child := range childrenByOrganizer[org.ID] {
			if _, willDelete := targetByID[child.ID]; willDelete {
				continue
			}
			if snapshot.allows(child.ID, adminPermissionView) || snapshot.allows(child.ID, adminPermissionManageAccount) {
				if _, seen := detachedSeen[child.ID]; seen {
					continue
				}
				detachedSeen[child.ID] = struct{}{}
				detachedMembers = append(detachedMembers, adminAPIBatchDeleteDetachedMember{
					AccountID:          child.ID,
					Email:              child.Email,
					Name:               child.Name,
					AccountRole:        domain.NormalizeAccountRole(child.AccountRole),
					OrganizerAccountID: org.ID,
					OrganizerEmail:     org.Email,
				})
			} else {
				unauthorizedAttachedSet[child.ID] = struct{}{}
			}
		}
	}
	sort.Slice(detachedMembers, func(i, j int) bool {
		return detachedMembers[i].AccountID < detachedMembers[j].AccountID
	})

	// 排序待删目标：子号/非主号优先，主号在后；同组按 ID 升序。
	orderedTargets := make([]deleteTarget, 0, len(targetByID))
	for _, target := range targetByID {
		orderedTargets = append(orderedTargets, target)
	}
	isMemberFirst := func(acc domain.Account) bool {
		if len(childrenByOrganizer[acc.ID]) > 0 {
			return false
		}
		if meta, ok := treeMeta[acc.ID]; ok {
			if meta.FamilyOrganizerAccountID > 0 {
				return true
			}
			if meta.FamilyMembershipStatus == "organizer" {
				return false
			}
		}
		return domain.NormalizeAccountRole(acc.AccountRole) == domain.AccountRoleMember
	}
	sort.Slice(orderedTargets, func(i, j int) bool {
		mi := isMemberFirst(orderedTargets[i].account)
		mj := isMemberFirst(orderedTargets[j].account)
		if mi != mj {
			return mi
		}
		return orderedTargets[i].account.ID < orderedTargets[j].account.ID
	})

	// 批量查询别名数。
	aliasCountIDs := make([]int64, 0, len(orderedTargets)+len(detachedMembers))
	for _, t := range orderedTargets {
		aliasCountIDs = append(aliasCountIDs, t.account.ID)
	}
	for _, dm := range detachedMembers {
		aliasCountIDs = append(aliasCountIDs, dm.AccountID)
	}
	aliasCounts, err := s.countAliasesByAccountIDs(ctx, uniquePositiveInt64s(aliasCountIDs))
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	for i := range detachedMembers {
		detachedMembers[i].AliasCount = aliasCounts[detachedMembers[i].AccountID]
	}

	results := make([]adminAPIBatchDeleteResultItem, 0, len(orderedTargets)+len(rejectedItems))
	primaryCount := 0
	memberCount := 0
	cascadedMemberCount := 0
	totalAliasesAffected := 0

	for _, t := range orderedTargets {
		role := domain.NormalizeAccountRole(t.account.AccountRole)
		if role == domain.AccountRoleMember {
			memberCount++
		} else {
			primaryCount++
		}
		if t.cascaded {
			cascadedMemberCount++
		}
		aliasCnt := aliasCounts[t.account.ID]
		totalAliasesAffected += aliasCnt
		item := adminAPIBatchDeleteResultItem{
			AccountID:   t.account.ID,
			Email:       t.account.Email,
			Name:        t.account.Name,
			AccountRole: role,
			Cascaded:    t.cascaded,
			AliasCount:  aliasCnt,
			Deletable:   true,
			Deleted:     false,
		}
		if t.cascaded {
			item.CascadedFromAccountID = t.cascadedFrom
		}
		results = append(results, item)
	}
	results = append(results, rejectedItems...)

	summary := adminAPIBatchDeleteSummary{
		RequestedCount:                  len(uniqueIDs),
		TargetCount:                     len(orderedTargets),
		PrimaryCount:                    primaryCount,
		MemberCount:                     memberCount,
		CascadedMemberCount:             cascadedMemberCount,
		DeletableCount:                  len(orderedTargets),
		DeletedCount:                    0,
		FailedCount:                     len(rejectedItems),
		HandoverPendingCount:            0,
		TotalAliasesAffected:            totalAliasesAffected,
		DetachedMemberCount:             len(detachedMembers),
		UnauthorizedAttachedMemberCount: len(unauthorizedAttachedSet),
	}

	if input.DryRun {
		writeAdminAPIData(c, http.StatusOK, adminAPIBatchDeleteAccountsResponse{
			DryRun:               true,
			CascadeMembers:       input.CascadeMembers,
			Requested:            len(uniqueIDs),
			Deleted:              0,
			Failed:               len(rejectedItems),
			TotalAliasesAffected: totalAliasesAffected,
			Summary:              summary,
			DetachedMembers:      detachedMembers,
			Results:              results,
		})
		return
	}

	deletedCount := 0
	execFailedCount := 0
	handoverPendingCount := 0
	syncEvictDeadline := time.Now().Add(batchAccountTotalSyncTimeout)
	for i := range orderedTargets {
		targetID := orderedTargets[i].account.ID
		res, delErr := s.deleteAccountCoreWithDeadline(ctx, targetID, true, syncEvictDeadline)
		if delErr != nil {
			execFailedCount++
			if errors.Is(delErr, store.ErrNotFound) {
				results[i].Code = "NOT_FOUND"
				results[i].Message = "账号不存在或已被删除"
			} else {
				if s.logger != nil {
					s.logger.Warn("批量删除账号失败", "account_id", targetID, "error", delErr, "request_id", requestID(c))
				}
				results[i].Code = "DELETE_FAILED"
				results[i].Message = "删除账号失败"
			}
			continue
		}
		results[i].Deleted = true
		results[i].RuntimeHandoverPending = res.HandoverPending
		deletedCount++
		if res.HandoverPending {
			handoverPendingCount++
		}
	}

	totalFailed := len(rejectedItems) + execFailedCount
	summary.DeletedCount = deletedCount
	summary.FailedCount = totalFailed
	summary.HandoverPendingCount = handoverPendingCount

	auditResult := "success"
	if deletedCount == 0 && totalFailed > 0 {
		auditResult = "failed"
	} else if deletedCount > 0 && totalFailed > 0 {
		auditResult = "partial"
	}
	session := mustSession(c)
	auditDetail := fmt.Sprintf(
		"requested=%d targets=%d deleted=%d failed=%d cascaded=%d handover_pending=%d cascade_members=%t",
		len(uniqueIDs), len(orderedTargets), deletedCount, totalFailed, cascadedMemberCount, handoverPendingCount, input.CascadeMembers,
	)
	s.audit(c, &session.AdminID, session.Username, "batch_delete", "account", "", auditResult, auditDetail)
	s.invalidateAdminReadCaches()
	s.invalidateAccountRealtimeCaches(ctx, 0)

	writeAdminAPIData(c, http.StatusOK, adminAPIBatchDeleteAccountsResponse{
		DryRun:               false,
		CascadeMembers:       input.CascadeMembers,
		Requested:            len(uniqueIDs),
		Deleted:              deletedCount,
		Failed:               totalFailed,
		TotalAliasesAffected: totalAliasesAffected,
		Summary:              summary,
		DetachedMembers:      detachedMembers,
		Results:              results,
	})
}

func uniquePositiveInt64s(values []int64) []int64 {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[int64]struct{}, len(values))
	out := make([]int64, 0, len(values))
	for _, v := range values {
		if v <= 0 {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
