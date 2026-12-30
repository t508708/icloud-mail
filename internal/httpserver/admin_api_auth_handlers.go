package httpserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
	"icloud-api/internal/syncer"
)

func (s *Server) adminAPIGetAccount(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	limit, offset, ok := adminAPIListPage(c)
	if !ok {
		return
	}
	detail, err := s.adminAPIAccountDetailPage(c.Request.Context(), id, limit, offset, c)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, detail)
}

func (s *Server) adminAPIKeepAliveWebSession(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	s.markExplicitManagementDemand(id)
	rawService := s.hmeSyncSnapshot()
	service, ok := rawService.(HMESyncKeepAliveService)
	if !ok {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "HME_SYNC_UNAVAILABLE", "网页会话保活服务尚未就绪")
		return
	}
	ctx := netproxy.WithManualEgress(c.Request.Context())
	var keepAliveErr error
	var channels gin.H
	if manualService, ok := rawService.(interface {
		KeepAliveWebSessionsManual(context.Context, int64) hmesync.ManualWebKeepAliveResult
	}); ok {
		if _, err := s.store.GetAccount(ctx, id); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		result := manualService.KeepAliveWebSessionsManual(ctx, id)
		channels = gin.H{
			"apple_account": webKeepAliveChannelResult(result.AppleAccount),
			"icloud_web":    webKeepAliveChannelResult(result.ICloudWeb),
		}
		keepAliveErr = errors.Join(result.AppleAccount, result.ICloudWeb)
		if delay := apple.RetryDelay(keepAliveErr); delay > 0 {
			c.Header("Retry-After", strconv.FormatInt(int64((delay+time.Second-1)/time.Second), 10))
		}
		if result.AppleAccount != nil && result.ICloudWeb != nil {
			classified := classifyAccountAuthError(keepAliveErr)
			if admin := mustSession(c); admin.AdminID > 0 {
				s.audit(c, &admin.AdminID, admin.Username, "account.web_keepalive", "account", strconv.FormatInt(id, 10), "failed", classified.Code)
			}
			writeErrorEnvelope(c, classified.Status, classified.Code, classified.Message, gin.H{"channels": channels})
			return
		}
	} else if manualService, hasManual := rawService.(interface {
		KeepAliveWebSessionManual(context.Context, int64) error
	}); hasManual {
		keepAliveErr = manualService.KeepAliveWebSessionManual(ctx, id)
	} else {
		keepAliveErr = service.KeepAliveAccountSession(ctx, id)
	}
	if keepAliveErr != nil && channels == nil {
		if errors.Is(keepAliveErr, store.ErrNotFound) {
			s.writeAdminAPIStoreReadError(c, keepAliveErr)
		} else {
			s.adminAPIFinishAppleFailure(c, mustSession(c), id, "account.web_keepalive", classifyAccountAuthError(keepAliveErr))
		}
		return
	}
	snap := s.hmeSyncSnapshot()
	info, ok := safeWebKeepaliveSessionInfo(c.Request.Context(), snap, id)
	data := gin.H{}
	if channels != nil {
		data["channels"] = channels
	}
	if !ok {
		var err error
		info, err = snap.GetSession(c.Request.Context(), id)
		if err != nil && channels == nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		ok = err == nil
	}
	if ok {
		data["web_keepalive"] = s.buildWebKeepaliveDTO(ctx, id, info)
	}
	if admin := mustSession(c); admin.AdminID > 0 {
		status := "success"
		if keepAliveErr != nil {
			status = "partial"
		}
		s.audit(c, &admin.AdminID, admin.Username, "account.web_keepalive", "account", strconv.FormatInt(id, 10), status, "")
	}
	writeAdminAPIData(c, http.StatusOK, data)
}

func webKeepAliveChannelResult(err error) gin.H {
	if err == nil {
		return gin.H{"ok": true, "status": http.StatusOK}
	}
	classified := classifyAccountAuthError(err)
	return gin.H{"ok": false, "status": classified.Status, "code": classified.Code, "message": classified.Message, "upstream_status": classified.UpstreamStatus}
}

func (s *Server) adminAPIUpdateAccount(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input adminAPIUpdateAccountRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.Enabled == nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请明确指定主号是否启用")
		return
	}
	host, port, message := adminAPIIMAPEndpointInput(input.IMAPHost, input.IMAPPort)
	if message != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", message)
		return
	}
	var updated domain.Account
	var validationMessage string
	var proxyChanged bool
	err := s.withAccountAutoLoginUpdateLock(c.Request.Context(), id, func() error {
		existing, readErr := s.store.GetAccount(c.Request.Context(), id)
		if readErr != nil {
			return readErr
		}
		mailboxType, emailSuffix, mailboxMessage := adminAPIMailboxInput(
			input.MailboxType, input.AccountType, input.Provider, input.EmailSuffix, input.CustomEmail,
			existing, false,
		)
		if mailboxMessage != "" {
			validationMessage = mailboxMessage
			return nil
		}
		if domain.NormalizeMailboxType(existing.MailboxType) == domain.MailboxTypeCustom &&
			mailboxType == domain.MailboxTypeICloud &&
			(strings.TrimSpace(input.Email) == "" ||
				domain.NormalizeEmail(input.Email) == domain.NormalizeEmail(existing.Email)) {
			validationMessage = "切换到 iCloud 模式时请填写 iCloud 主号邮箱"
			return nil
		}
		inputBase := existing
		if message := adminAPIAccountRoleInput(input.AccountRole, &inputBase); message != "" {
			validationMessage = message
			return nil
		}
		if message := adminAPIAccountReceiveIdentityInput(input.AppleLoginID, input.ReceiveMode, &inputBase); message != "" {
			validationMessage = message
			return nil
		}
		if mailboxType != "" {
			inputBase.MailboxType = mailboxType
			inputBase.EmailSuffix = emailSuffix
		}
		account, password, message := adminAPIAccountInputWithMailbox(
			input.Name, input.Email, input.IMAPUsername, input.IMAPPassword,
			host, port, inputBase,
		)
		account.ID = id
		account.Enabled = *input.Enabled
		if (existing.AliasCount > 0 || existing.DisabledAliasCount > 0) && account.Email != existing.Email {
			return store.ErrAccountIdentityLocked
		}
		if message != "" {
			validationMessage = message
			return nil
		}
		if password != "" {
			account.PasswordCiphertext, readErr = s.cipher.EncryptAccountPassword(account.ID, password)
			if readErr != nil {
				return readErr
			}
		} else {
			account.PasswordCiphertext = ""
		}
		account.AutoLogin, validationMessage, readErr = s.prepareAccountAutoLogin(c.Request.Context(), input.AutoLogin, account, existing)
		if readErr != nil || validationMessage != "" {
			return readErr
		}
		if !s.adminAPIRequireAutoLoginPermission(c, account.AutoLogin) {
			return nil
		}
		account.Proxy, validationMessage, readErr = s.prepareAccountProxy(input.Proxy, existing)
		if readErr != nil || validationMessage != "" {
			return readErr
		}
		proxyChanged = accountProxyConfigChanged(existing.Proxy, account.Proxy)
		var updateErr error
		updated, updateErr = s.store.UpdateAccount(c.Request.Context(), account)
		return updateErr
	})
	if c.IsAborted() {
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "主号不存在")
		case errors.Is(err, store.ErrAutoLoginConfigChanged):
			writeAdminAPIError(c, http.StatusConflict, "AUTO_LOGIN_CONFIG_CHANGED", "自动保活配置已变化，请刷新后重试")
		case errors.Is(err, store.ErrAccountIdentityLocked):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_IDENTITY_LOCKED", "已有隐私邮箱时不能修改主号邮箱或邮箱模式/后缀")
		case errors.Is(err, store.ErrAliasIdentityConflict), adminAPIUniqueConstraint(err):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_EXISTS", "这个主号已经存在")
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	if validationMessage != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", validationMessage)
		return
	}
	if evictor, ok := s.hmeSyncSnapshot().(interface{ EvictAccountTransport(int64) }); ok {
		evictor.EvictAccountTransport(id)
	}
	if s.familyService != nil {
		s.familyService.EvictAccountTransport(id)
		if proxyChanged {
			_ = s.familyService.DeleteAccountProxyEgressProfile(c.Request.Context(), id)
		}
		probeAccountProxyEgressIfEnabled(s.familyService, updated, proxyChanged)
	}
	if err := s.evictAccountRuntime(c.Request.Context(), id); err != nil {
		session := mustSession(c)
		s.audit(c, &session.AdminID, session.Username, "update", "account", strconv.FormatInt(id, 10), "success", "runtime_handover_pending")
		writeAdminAPIError(c, http.StatusServiceUnavailable, "ACCOUNT_RUNTIME_HANDOVER_PENDING", "账号变更已保存，正在等待设备进程结束旧连接；请稍后刷新状态")
		return
	}
	if !updated.Enabled {
		_ = s.store.CleanupStaleAccountLeases(c.Request.Context(), "admin-disable")
	}
	if s.familyService != nil {
		_ = s.familyService.EnsureRuntimeOwner(c.Request.Context(), id)
	}
	s.notifyAutomaticLogin(id)
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "update", "account", strconv.FormatInt(id, 10), "success", "")
	writeAdminAPIData(c, http.StatusOK, adminAPIAccountFromDomain(updated))
}

func adminAPIAccountRoleInput(role adminAPIOptionalString, account *domain.Account) string {
	if role.Present {
		if role.Null || !domain.ValidAccountRole(role.Value) {
			return "account_role 必须为 primary 或 member"
		}
		account.AccountRole = domain.NormalizeAccountRole(role.Value)
	} else {
		account.AccountRole = domain.NormalizeAccountRole(account.AccountRole)
	}
	return ""
}

func adminAPIAccountReceiveIdentityInput(loginID, receiveMode adminAPIOptionalString, account *domain.Account) string {
	if loginID.Present {
		account.AppleLoginID = domain.NormalizeEmail(loginID.Value)
		if account.AppleLoginID != "" && validateEmail(account.AppleLoginID) != nil {
			return "Apple 登录账号格式不正确"
		}
	}
	if receiveMode.Present {
		if receiveMode.Null || receiveMode.Value == "" || domain.NormalizeReceiveMode(receiveMode.Value) == "" {
			return "收件模式必须是 none、imap、webmail 或 apple_native"
		}
		account.ReceiveMode = receiveMode.Value
	} else if strings.TrimSpace(account.ReceiveMode) == "" && domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeCustom {
		account.ReceiveMode = domain.ReceiveModeNative
	} else {
		account.ReceiveMode = domain.NormalizeReceiveMode(account.ReceiveMode)
	}
	return ""
}

func adminAPIAccountInputWithMailbox(name, email, username, password string, host *string, port *int, base domain.Account) (domain.Account, string, string) {
	base.ReceiveMode = domain.NormalizeReceiveMode(base.ReceiveMode)
	if base.ReceiveMode == "" {
		return base, password, "收件模式必须是 none、imap、webmail 或 apple_native"
	}
	base.Name = strings.TrimSpace(name)
	if strings.TrimSpace(email) != "" {
		base.Email = domain.NormalizeEmail(email)
	}
	if base.ReceiveMode == domain.ReceiveModeIMAP || strings.TrimSpace(username) != "" {
		base.IMAPUsername = strings.TrimSpace(username)
	}
	base.MailboxType = domain.NormalizeMailboxType(base.MailboxType)
	if base.MailboxType == "" {
		return base, strings.TrimSpace(password), "邮箱类型无效"
	}
	if base.MailboxType == domain.MailboxTypeCustom {
		suffix, suffixErr := domain.NormalizeEmailSuffix(base.EmailSuffix)
		if suffixErr != nil {
			return base, strings.TrimSpace(password), "自定义邮箱后缀格式不正确"
		}
		base.EmailSuffix = suffix
		// accounts.email remains the legacy unique identity used throughout the
		// store. Custom mode exposes the suffix instead, so derive a stable,
		// valid compatibility identity from that suffix rather than coupling
		// uniqueness to an IMAP username that multiple domains may share.
		base.Email = "custom@" + suffix
	} else {
		base.EmailSuffix = ""
	}
	if base.ReceiveMode != domain.ReceiveModeIMAP {
		if base.IMAPHost == "" {
			base.IMAPHost = domain.DefaultIMAPHost
		}
		if base.IMAPPort == 0 {
			base.IMAPPort = domain.DefaultIMAPPort
		}
		switch {
		case utf8.RuneCountInString(base.Name) > 80:
			return base, password, "备注长度超过 80 个字符"
		case base.MailboxType == domain.MailboxTypeICloud && validateEmail(base.Email) != nil:
			return base, password, "主号邮箱格式不正确"
		case base.ReceiveMode == domain.ReceiveModeWebmail && base.MailboxType != domain.MailboxTypeICloud:
			return base, password, "webmail 收件仅适用于 iCloud 主号"
		case base.ReceiveMode == domain.ReceiveModeWebmail && domain.UsesForwardedICloudIMAP(base):
			return base, password, "webmail 收件适用于直接收件的 iCloud 主号"
		default:
			return base, "", ""
		}
	}
	if host != nil {
		if strings.TrimSpace(*host) == "" {
			return base, strings.TrimSpace(password), "IMAP 主机不能为空"
		}
		base.IMAPHost = *host
	} else if strings.TrimSpace(base.IMAPHost) == "" {
		base.IMAPHost = domain.DefaultIMAPHost
	}
	if port != nil {
		base.IMAPPort = *port
	} else if base.IMAPPort == 0 {
		base.IMAPPort = domain.DefaultIMAPPort
	}
	normalizedHost, normalizedPort, endpointErr := domain.NormalizeIMAPEndpoint(base.IMAPHost, base.IMAPPort)
	if endpointErr == nil {
		base.IMAPHost, base.IMAPPort = normalizedHost, normalizedPort
	}
	forwardedICloud := base.MailboxType == domain.MailboxTypeICloud &&
		domain.UsesForwardedICloudIMAP(base)
	if base.MailboxType == domain.MailboxTypeICloud && !forwardedICloud {
		// Preserve the historical App-specific password normalization for a
		// direct iCloud mailbox. Third-party forwarding IMAP passwords are opaque
		// and may legitimately contain leading or trailing spaces.
		password = strings.TrimSpace(password)
	}
	switch {
	case utf8.RuneCountInString(base.Name) > 80:
		return base, password, "备注不能超过 80 个字符"
	case base.MailboxType == domain.MailboxTypeICloud && validateEmail(base.Email) != nil:
		return base, password, "主号邮箱格式不正确"
	case base.IMAPUsername == "":
		return base, password, "请填写 IMAP 用户名"
	case endpointErr != nil:
		return base, password, "IMAP 服务地址无效: " + endpointErr.Error()
	case base.PasswordCiphertext == "" && password == "":
		if base.MailboxType == domain.MailboxTypeICloud && !forwardedICloud {
			// Preserve the historical iCloud contract and diagnostics verbatim.
			return base, password, "请填写 App 专用密码"
		}
		return base, password, "请填写 IMAP 密码"
	default:
		return base, password, ""
	}
}

// adminAPIMailboxInput resolves the several wire aliases used by early
// custom-mailbox clients. Missing members on update mean "keep current";
// create requests default to the historical iCloud contract.
func adminAPIMailboxInput(
	mailboxType, accountType, provider, emailSuffix, customEmail adminAPIOptionalString,
	base domain.Account,
	creating bool,
) (string, string, string) {
	typeValue := ""
	if mailboxType.Present {
		typeValue = strings.TrimSpace(mailboxType.Value)
	}
	if typeValue == "" && accountType.Present {
		typeValue = strings.TrimSpace(accountType.Value)
	}
	if typeValue == "" && provider.Present {
		typeValue = strings.TrimSpace(provider.Value)
	}
	if typeValue == "" {
		if (emailSuffix.Present || customEmail.Present) && strings.TrimSpace(func() string {
			if emailSuffix.Present {
				return emailSuffix.Value
			}
			return customEmail.Value
		}()) != "" {
			typeValue = domain.MailboxTypeCustom
		} else if strings.TrimSpace(base.MailboxType) != "" {
			typeValue = domain.NormalizeMailboxType(base.MailboxType)
		} else if creating {
			typeValue = domain.MailboxTypeICloud
		} else {
			// No mailbox member on an update means keep the current mode. The
			// caller will apply the empty marker after this helper returns.
			return "", strings.TrimSpace(base.EmailSuffix), ""
		}
	}
	normalizedType := domain.NormalizeMailboxType(typeValue)
	if normalizedType == "" {
		return "", "", "邮箱类型必须是 icloud 或 custom"
	}
	suffixValue := ""
	if emailSuffix.Present {
		suffixValue = emailSuffix.Value
	} else if customEmail.Present {
		suffixValue = customEmail.Value
	} else {
		suffixValue = base.EmailSuffix
	}
	if normalizedType == domain.MailboxTypeCustom {
		suffix, err := normalizeAdminMailboxSuffix(suffixValue)
		if err != nil {
			return "", "", "自定义邮箱后缀格式不正确"
		}
		return normalizedType, suffix, ""
	}
	return normalizedType, "", ""
}

// normalizeAdminMailboxSuffix accepts both the documented domain form and a
// full custom mailbox address supplied by older clients. Only one @ is
// accepted in the latter form; malformed addresses are still rejected by the
// domain suffix validator.
func normalizeAdminMailboxSuffix(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.Count(value, "@") == 1 && !strings.HasPrefix(value, "@") {
		at := strings.LastIndexByte(value, '@')
		if at <= 0 || at == len(value)-1 {
			return "", errors.New("invalid email suffix")
		}
		value = value[at:]
	}
	return domain.NormalizeEmailSuffix(value)
}

func (s *Server) adminAPIDeleteAccount(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	res, err := s.deleteAccountCore(c.Request.Context(), id, false)
	if err != nil {
		if res.Account.ID > 0 && res.HandoverPending {
			session := mustSession(c)
			s.audit(c, &session.AdminID, session.Username, "delete", "account", strconv.FormatInt(id, 10), "success", "runtime_handover_pending")
			writeAdminAPIError(c, http.StatusServiceUnavailable, "ACCOUNT_RUNTIME_HANDOVER_PENDING", "账号已删除，正在等待设备进程结束旧连接；请稍后刷新状态")
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "主号不存在")
		} else {
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "delete", "account", strconv.FormatInt(id, 10), "success", "")
	c.Status(http.StatusNoContent)
}

type accountSyncReader interface {
	GetAccount(context.Context, int64) (domain.Account, error)
	GetAccountMailTransport(context.Context, int64) (string, error)
}

func (s *Server) adminAPISyncAccount(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	reader := s.accountSyncReader
	if reader == nil {
		reader = s.store
	}
	account, err := reader.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if !account.Enabled {
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "主号已停用，请先启用主号后再同步邮件")
		return
	}
	transport, err := reader.GetAccountMailTransport(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if transport == store.MailTransportNone {
		writeAdminAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
		return
	}
	if transport == store.MailTransportWebmail {
		writeAdminAPIError(c, http.StatusConflict, "MAIL_ON_DEMAND", "当前使用网页按需收件，请访问目标邮箱的取件地址或 API")
		return
	}
	if domain.NormalizeReceiveMode(account.ReceiveMode) != domain.ReceiveModeNative && domain.IsIMAPAuthenticationFailure(account.LastSyncError) {
		writeAdminAPIError(c, http.StatusConflict, "IMAP_AUTHENTICATION_PAUSED", domain.ErrIMAPAuthenticationPaused.Error())
		return
	}
	result := "success"
	var syncErr error
	syncFn := s.manualSync
	if syncFn == nil {
		syncFn = s.sync
	}
	if syncFn == nil {
		syncErr = errors.New("sync service is unavailable")
	} else {
		syncErr = syncFn(id)
	}
	pending := errors.Is(syncErr, syncer.ErrSyncPending) || errors.Is(syncErr, syncer.ErrSyncQueued)
	if syncErr != nil && !pending {
		result = "failed"
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "sync", "account", strconv.FormatInt(id, 10), result, "")
	if syncErr != nil && !pending {
		if errors.Is(syncErr, domain.ErrReceiveModeUnconfigured) {
			writeAdminAPIError(c, http.StatusConflict, "RECEIVE_MODE_UNCONFIGURED", "该主号尚未配置收件方式")
			return
		}
		if errors.Is(syncErr, syncer.ErrAccountQuarantined) {
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_SELF_HEAL_ISOLATED", "该账号当前处于自愈隔离状态，请确认代理或账号状态后使用「探针恢复」或手动重试")
			return
		}
		writeAdminAPIError(c, http.StatusBadGateway, "SYNC_FAILED", "同步失败，请检查连接状态")
		return
	}
	var detail adminAPIAccountDetailDTO
	if s.accountSyncDetail != nil {
		detail, err = s.accountSyncDetail(c.Request.Context(), id, c)
	} else {
		detail, err = s.adminAPIAccountDetail(c.Request.Context(), id, c)
	}
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	detail.SyncPending = pending
	status := http.StatusOK
	if pending {
		status = http.StatusAccepted
	}
	writeAdminAPIData(c, status, detail)
}

func (s *Server) adminAPIAccountDetail(ctx context.Context, id int64, contexts ...*gin.Context) (adminAPIAccountDetailDTO, error) {
	return s.adminAPIAccountDetailPage(ctx, id, adminAPIDefaultPageLimit, 0, contexts...)
}

func (s *Server) adminAPIAccountDetailPage(
	ctx context.Context,
	id int64,
	limit int,
	offset int,
	contexts ...*gin.Context,
) (adminAPIAccountDetailDTO, error) {
	account, err := s.store.GetAccount(ctx, id)
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	page, err := s.store.ListAliasesPage(ctx, store.AliasListFilter{
		AccountID: &id,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	aliasDTOs, err := s.adminAPIAliasesFromDomain(page.Items, contexts...)
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	risk, err := s.store.GetAccountRiskState(ctx, id)
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	var appleSession *adminAPIAppleSessionDTO
	var summaryInfo hmesync.SessionInfo
	if risk.State == domain.RiskStateFrozenLocked {
		appleSession = adminAPIAppleSessionFromInfoAt(hmesync.SessionInfo{Status: "locked", Health: "locked"}, s.now())
	} else if len(contexts) > 0 && adminAPIAliasSummaryRequested(contexts[0]) {
		summaryInfo, err = s.summaryWebKeepaliveSessionInfo(ctx, id)
		appleSession = adminAPIAppleSessionFromInfoAt(summaryInfo, s.now())
	} else {
		appleSession, err = s.adminAPIAppleSession(ctx, id)
	}
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	autoCreation, err := s.adminAPIAutoCreation(ctx, id, appleSessionStatus(appleSession))
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	accountDTO := adminAPIAccountFromDomain(account)
	if risk.State == domain.RiskStateFrozenLocked {
		accountDTO = s.adminAPIAccountMetadata(ctx, account)
	} else if len(contexts) == 0 || !adminAPIAliasSummaryRequested(contexts[0]) {
		accountDTO = s.adminAPIAccountFromDomain(account)
	} else {
		accountDTO = s.adminAPIAccountMetadata(ctx, account)
		keepalive := s.buildWebKeepaliveDTO(ctx, id, summaryInfo)
		accountDTO.WebKeepalive = &keepalive
	}
	accountDTO.applyRiskSignals(store.AccountHealthSignals{RiskState: risk.State, RiskReasonCode: risk.ReasonCode, RiskReasonDetail: risk.ReasonDetail})
	var warmupStatus *domain.AccountWarmupStatus
	var egressProfile *domain.ProxyEgressProfile
	var familyObserve *applefamily.FamilyRiskObservation
	if s.familyService != nil && effectiveMailboxType(account.MailboxType) != domain.MailboxTypeCustom {
		allowed := func(int64) bool { return false }
		if len(contexts) > 0 && contexts[0] != nil && contexts[0].Request != nil && mustSession(contexts[0]).AdminID > 0 {
			if grants, grantErr := s.adminAPIGrantSnapshot(contexts[0]); grantErr == nil && grants != nil {
				allowed = func(targetID int64) bool { return grants.allows(targetID, adminPermissionView) }
			}
		}
		if treeMeta := s.familyService.ResolveAccountsTreeMeta(ctx, []domain.Account{account}, allowed); len(treeMeta) > 0 {
			if meta, ok := treeMeta[account.ID]; ok {
				applyAccountTreeMetaToDTO(&accountDTO, meta)
			}
		}
		if status, warmupErr := s.familyService.AccountWarmupStatus(ctx, account.ID); warmupErr == nil {
			if autoCreation != nil && autoCreation.HourlyLimit > 0 && (status.Exempt || status.Stage >= domain.WarmupStageSteady) {
				status.HourlyLimit = autoCreation.HourlyLimit
			}
			warmupStatus = &status
		}
		if profile, profileErr := s.familyService.GetAccountProxyEgressProfile(ctx, account.ID); profileErr == nil {
			egressProfile = &profile
		}
		_ = s.familyService.CheckFamilyObserveGuard(ctx, account.ID)
		if observation, active := s.familyService.FamilyRiskObservationForAccount(account.ID); active {
			familyObserve = &observation
		}
	}
	transport, err := s.store.GetAccountMailTransport(ctx, id)
	if err != nil {
		return adminAPIAccountDetailDTO{}, err
	}
	// Parent suspension hides list entries, not their persisted ownership.
	// Preserve the actual count for the account form's identity lock.
	return adminAPIAccountDetailDTO{
		MailTransport: transport,
		Account:       accountDTO,
		Aliases:       aliasDTOs,
		Pagination:    adminAPIPagination(limit, offset, page.Total),
		AliasSummary:  page.Summary,
		AppleSession:  appleSession,
		AutoCreation:  autoCreation,
		Warmup:        warmupStatus,
		EgressProfile: egressProfile,
		FamilyObserve: familyObserve,
	}, nil
}

var adminProbeAccountProxyEgressAsync = func(service *applefamily.Service, accountID int64) {
	service.ProbeAccountProxyEgressAsync(accountID)
}

func probeAccountProxyEgressIfEnabled(service *applefamily.Service, account domain.Account, changed bool) bool {
	if service == nil || !changed || account.Proxy == nil || !account.Proxy.Enabled {
		return false
	}
	adminProbeAccountProxyEgressAsync(service, account.ID)
	return true
}

func accountProxyConfigChanged(prev, next *domain.AccountProxyConfig) bool {
	prevEnabled := prev != nil && prev.Enabled
	nextEnabled := next != nil && next.Enabled
	if prevEnabled != nextEnabled {
		return true
	}
	if !prevEnabled && !nextEnabled {
		return false
	}
	return strings.TrimSpace(prev.EndpointCiphertext) != strings.TrimSpace(next.EndpointCiphertext) ||
		strings.TrimSpace(prev.UpstreamCiphertext) != strings.TrimSpace(next.UpstreamCiphertext) ||
		prev.Revision != next.Revision
}

func appleSessionStatus(session *adminAPIAppleSessionDTO) string {
	if session == nil {
		return ""
	}
	return session.Status
}

func (s *Server) effectiveAutoCreateAppleStatus(ctx context.Context, accountID int64, fallbackStatus string) string {
	if fallbackStatus == hmesync.StatusAuthenticated {
		return fallbackStatus
	}
	if native, err := s.store.GetNativeSession(ctx, accountID); err == nil && native.Status == "authenticated" {
		return hmesync.StatusAuthenticated
	}
	if acctSess, err := s.store.GetAppleAccountSession(ctx, accountID); err == nil && acctSess.Authenticated {
		return hmesync.StatusAuthenticated
	}
	return fallbackStatus
}

func (s *Server) adminAPIAutoCreation(ctx context.Context, accountID int64, appleStatus string) (*adminAPIAutoCreationDTO, error) {
	appleStatus = s.effectiveAutoCreateAppleStatus(ctx, accountID, appleStatus)
	schedule := domain.AliasCreationSchedule{AccountID: accountID}
	if s.autoCreate != nil {
		loaded, err := s.autoCreate.GetSchedule(ctx, accountID)
		if err != nil {
			return nil, err
		}
		schedule = loaded
	}
	pending, err := s.store.CountPendingAliasAPIKeysByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	recent, recentSince, today, todaySince, err := s.adminAPIAutoCreationCounts(ctx, accountID)
	if err != nil {
		return nil, err
	}
	result := adminAPIAutoCreationFromSchedule(schedule, appleStatus, pending)
	s.applyEffectiveCreationPolicyToDTO(ctx, accountID, result)
	result.RecentCreatedCount = recent
	result.RecentCreatedSince = adminAPITime(recentSince)
	result.TodayCreatedCount = today
	result.TodayCreatedSince = adminAPITime(todaySince)
	return result, nil
}

func (s *Server) adminAPIAutoCreationCounts(ctx context.Context, accountID int64) (int, time.Time, int, time.Time, error) {
	now := s.now().UTC()
	recentSince := now.Add(-time.Hour)
	localNow := now.In(time.Local)
	todaySince := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), 0, 0, 0, 0, time.Local).UTC()
	recent, err := s.store.CountRecentAliasCreations(ctx, accountID, recentSince, now)
	if err != nil {
		return 0, recentSince, 0, todaySince, err
	}
	today, err := s.store.CountRecentAliasCreations(ctx, accountID, todaySince, now)
	return recent, recentSince, today, todaySince, err
}
