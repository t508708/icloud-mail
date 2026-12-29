package httpserver

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

type adminAPIAutoLoginInput struct {
	Enabled              *bool   `json:"enabled"`
	Region               string  `json:"region"`
	Password             string  `json:"password"`
	CodeURL              string  `json:"code_url"`
	CodeSource           string  `json:"code_source"`
	FallbackCodeURL      *string `json:"fallback_code_url"`
	FallbackMethod       *string `json:"fallback_method"`
	ClearFallbackCodeURL bool    `json:"clear_fallback_code_url"`
}

func validAutoLoginFallbackMethod(method string) bool {
	switch method {
	case "", domain.AutoLoginFallbackMethodAuto, domain.AutoLoginFallbackMethodTrustedDevice, domain.AutoLoginFallbackMethodSMS:
		return true
	default:
		return false
	}
}

type autoLoginSettingsLocker interface {
	WithAutoLoginSettingsLock(context.Context, int64, func() error) error
}

func (s *Server) withAutoLoginSettingsLock(ctx context.Context, id int64, update func() error) error {
	if service, ok := s.hmeSyncSnapshot().(autoLoginSettingsLocker); ok {
		return service.WithAutoLoginSettingsLock(ctx, id, update)
	}
	return update()
}

func (s *Server) withAccountAutoLoginUpdateLock(ctx context.Context, id int64, update func() error) error {
	return s.withAutoLoginSettingsLock(ctx, id, func() error {
		return s.withAccountLock(ctx, id, update)
	})
}

func (s *Server) notifyAutomaticLogin(id int64) {
	if service, ok := s.hmeSyncSnapshot().(interface{ NotifyAutomaticLogin(int64) }); ok {
		service.NotifyAutomaticLogin(id)
	}
}

func (s *Server) autoLoginNeedsApproveSignin(ctx context.Context, config *domain.AccountAutoLoginConfig) bool {
	if config == nil || !config.Enabled {
		return false
	}
	if config.CodeSource == domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return true
	}
	if s == nil || s.familyService == nil || config.AccountID <= 0 {
		return false
	}
	eligible, err := s.familyService.LocalDeviceCodeEligible(ctx, config.AccountID)
	return err == nil && eligible
}

func (s *Server) adminAPIRequireAutoLoginPermission(c *gin.Context, config *domain.AccountAutoLoginConfig) bool {
	// A nil prepared config preserves existing settings without changing them.
	if config == nil || !config.Enabled {
		return true
	}
	if config.CodeSource == domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return s.adminAPIRequireAccountPermission(c, config.AccountID, adminPermissionApproveSignin)
	}
	if s.familyService == nil {
		return true
	}
	eligible, err := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), config.AccountID)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	if !eligible {
		return true
	}
	return s.adminAPIRequireAccountPermission(c, config.AccountID, adminPermissionApproveSignin)
}

func (s *Server) isAccountLocalDeviceReadyForAutoLogin(ctx context.Context, accountID int64) bool {
	if accountID <= 0 || s.familyService == nil {
		return false
	}
	st, err := s.familyService.GetLocalDeviceStatus(ctx, accountID)
	return err == nil && st.LocalCodeEligible && st.NativeSessionStatus == "authenticated"
}

func (s *Server) prepareAccountAutoLogin(ctx context.Context, input *adminAPIAutoLoginInput, account, previous domain.Account) (*domain.AccountAutoLoginConfig, string, error) {
	if input == nil {
		return nil, "", nil
	}
	defer func() { input.Password, input.CodeURL = "", "" }()
	if input.Enabled == nil {
		return nil, "请明确指定自动保活服务是否开启", nil
	}
	var existing domain.AccountAutoLoginConfig
	if account.ID > 0 && s.store != nil {
		var err error
		existing, err = s.store.GetAccountAutoLoginConfig(ctx, account.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, "", err
		}
	}
	region := strings.TrimSpace(input.Region)
	if region == "" && !*input.Enabled {
		region = existing.Region
		if region == "" {
			region = "global"
		}
	}
	if region != "global" && region != "cn" {
		return nil, "请选择 Apple 账户区域", nil
	}
	hasPassword := strings.TrimSpace(input.Password) != ""
	codeURL := strings.TrimSpace(input.CodeURL)
	hasCodeURL := codeURL != ""
	codeSource := input.CodeSource
	if codeSource == "" {
		codeSource = existing.CodeSource
	}
	if codeSource == "" && !hasCodeURL {
		if !*input.Enabled && hasPassword {
			codeSource = domain.AutoLoginCodeSourceTrustedDeviceLocal
		} else if account.ID > 0 && s.familyService != nil {
			if ready, _ := s.familyService.LocalDeviceCodeEligible(ctx, account.ID); ready {
				codeSource = domain.AutoLoginCodeSourceTrustedDeviceLocal
			}
		}
	}
	codeSource = domain.NormalizeAutoLoginCodeSource(codeSource)
	if codeSource == "" {
		return nil, "接码来源必须是 external_url 或 trusted_device_local", nil
	}
	icloud := domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeICloud
	if *input.Enabled && !icloud {
		return nil, "自动保活服务仅适用于 iCloud 主号", nil
	}
	if !*input.Enabled && !icloud && (hasPassword || hasCodeURL) {
		return nil, "自动保活凭据仅适用于 iCloud 账号", nil
	}
	fallbackURLChanged := input.ClearFallbackCodeURL || input.FallbackCodeURL != nil
	fallbackMethodChanged := input.FallbackMethod != nil
	if fallbackURLChanged || fallbackMethodChanged {
		if codeSource != domain.AutoLoginCodeSourceTrustedDeviceLocal {
			return nil, "备用验证码配置仅适用于本地受信任设备接码", nil
		}
		if fallbackMethodChanged && !validAutoLoginFallbackMethod(strings.TrimSpace(*input.FallbackMethod)) {
			return nil, "备用验证码方式无效，请使用 auto、trusted_device 或 sms", nil
		}
		if input.FallbackCodeURL != nil && len(*input.FallbackCodeURL) > 4096 {
			return nil, "备用接码链接长度无效", nil
		}
	}
	identityUnchanged := account.ID > 0 && account.LoginID() == previous.LoginID() &&
		domain.NormalizeMailboxType(previous.MailboxType) == domain.NormalizeMailboxType(account.MailboxType)
	config := domain.AccountAutoLoginConfig{
		AccountID: account.ID, Enabled: *input.Enabled, Region: region, CodeSource: codeSource,
		Revision: existing.Revision,
	}
	if identityUnchanged {
		config.CredentialsCiphertext = existing.CredentialsCiphertext
	}
	if !config.Enabled && !hasPassword && !hasCodeURL && !fallbackURLChanged && !fallbackMethodChanged {
		if existing.Revision > 0 && !existing.Enabled && config.Region == existing.Region && config.CodeSource == existing.CodeSource && config.CredentialsCiphertext == existing.CredentialsCiphertext {
			return nil, "", nil
		}
		return &config, "", nil
	}
	if len(input.Password) > 1024 || len(input.CodeURL) > 4096 || strings.ContainsRune(input.Password, 0) {
		return nil, "请检查 Apple 账户密码和接码链接长度", nil
	}
	if codeSource == domain.AutoLoginCodeSourceTrustedDeviceLocal && codeURL != "" {
		return nil, "本地受信任设备接码请留空接码链接", nil
	}
	if existing.Enabled && identityUnchanged && region == existing.Region && codeSource == existing.CodeSource && input.Password == "" && codeURL == "" && !fallbackURLChanged && !fallbackMethodChanged {
		pendingNeedsClear := false
		if existing.CredentialsCiphertext != "" && codeSource == domain.AutoLoginCodeSourceTrustedDeviceLocal && s.isAccountLocalDeviceReadyForAutoLogin(ctx, account.ID) {
			if stored, decErr := s.cipher.DecryptAccountAutoLoginV2(account.ID, account.LoginID(), existing.CredentialsCiphertext); decErr == nil {
				pendingNeedsClear = stored.DeviceOnboardPending
				stored = secure.AccountAutoLoginCredentials{}
			}
		}
		if !pendingNeedsClear {
			return nil, "", nil // Ordinary account edits retain retry deadlines.
		}
	}
	credentials := secure.AccountAutoLoginCredentials{Password: input.Password, CodeURL: codeURL, CodeSource: codeSource}
	defer func() { credentials = secure.AccountAutoLoginCredentials{} }()
	if config.CredentialsCiphertext != "" && identityUnchanged {
		stored, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, account.LoginID(), config.CredentialsCiphertext)
		if err != nil {
			return nil, "已保存的自动保活凭据读取异常，请重新填写密码和接码链接", nil
		}
		if credentials.Password == "" {
			credentials.Password = stored.Password
		}
		if credentials.CodeURL == "" && codeSource == domain.AutoLoginCodeSourceURL && existing.CodeSource == codeSource {
			credentials.CodeURL = stored.CodeURL
		}
		credentials.FallbackCodeURL = stored.FallbackCodeURL
		credentials.FallbackMethod = stored.FallbackMethod
		credentials.WebChannelPolicy = stored.WebChannelPolicy
		credentials.DeviceOnboardPending = stored.DeviceOnboardPending
		stored = secure.AccountAutoLoginCredentials{}
		if config.Enabled && credentials.DeviceOnboardPending && s.isAccountLocalDeviceReadyForAutoLogin(ctx, account.ID) {
			credentials.DeviceOnboardPending = false
		}
	}
	if codeSource != domain.AutoLoginCodeSourceTrustedDeviceLocal {
		credentials.FallbackCodeURL = ""
		credentials.FallbackMethod = ""
	}
	if fallbackURLChanged {
		credentials.FallbackCodeURL = ""
		if !input.ClearFallbackCodeURL && input.FallbackCodeURL != nil {
			credentials.FallbackCodeURL = strings.TrimSpace(*input.FallbackCodeURL)
		}
	}
	if fallbackMethodChanged {
		credentials.FallbackMethod = strings.TrimSpace(*input.FallbackMethod)
	}
	if config.Enabled {
		if credentials.Password == "" || (codeSource == domain.AutoLoginCodeSourceURL && credentials.CodeURL == "") {
			return nil, "开启自动保活时，请填写 Apple 账户密码、双重验证接码链接和账户区域", nil
		}
	}
	if codeSource == domain.AutoLoginCodeSourceURL && credentials.CodeURL != "" && autologincode.ValidateURL(credentials.CodeURL) != nil {
		return nil, "接码链接格式无效，请使用指向公网服务的完整 HTTP 或 HTTPS 链接", nil
	}
	if credentials.FallbackCodeURL != "" && autologincode.ValidateURL(credentials.FallbackCodeURL) != nil {
		return nil, "备用接码链接格式无效，请使用指向公网服务的完整 HTTP 或 HTTPS 链接", nil
	}
	var (
		ciphertext string
		err        error
	)
	if account.ID > 0 {
		ciphertext, err = s.cipher.EncryptAccountAutoLoginV2(account.ID, account.LoginID(), credentials)
	} else {
		ciphertext, err = s.cipher.EncryptAccountAutoLogin(account.LoginID(), credentials)
	}
	if err != nil {
		return nil, "", errors.New("encrypt automatic login credentials")
	}
	config.CredentialsCiphertext = ciphertext
	return &config, "", nil
}

var autoLoginPublicCode = regexp.MustCompile(`^[A-Z0-9_]{1,80}$`)

func isAutoLoginChannelSupersededByNative(channel string, webmailMode, nativeActive bool, nativeSess domain.NativeSession, state domain.AccountAutoLoginState) bool {
	if !nativeActive {
		return false
	}
	if channel == domain.AutoLoginChannelICloudWeb && webmailMode {
		return false
	}
	if state.DemandedAt == nil {
		return true
	}
	if nativeSess.AuthenticatedAt == nil || nativeSess.AuthenticatedAt.IsZero() {
		return false
	}
	nativeAuthTime := *nativeSess.AuthenticatedAt
	return !state.DemandedAt.After(nativeAuthTime) && (state.LastAttemptAt == nil || !state.LastAttemptAt.After(nativeAuthTime))
}

func (s *Server) adminAPIGetAccountAutoLogin(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	config, err := s.store.GetAccountAutoLoginConfig(c.Request.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	recommendedCodeSource := domain.AutoLoginCodeSourceURL
	if s.familyService != nil {
		if ready, _ := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id); ready {
			recommendedCodeSource = domain.AutoLoginCodeSourceTrustedDeviceLocal
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		config.Region = "global"
		config.CodeSource = recommendedCodeSource
	}
	nativeSess, nativeErr := s.store.GetNativeSession(c.Request.Context(), id)
	nativeActive := nativeErr == nil && nativeSess.Status == "authenticated"
	webmailMode := domain.NormalizeReceiveMode(account.ReceiveMode) == domain.ReceiveModeWebmail
	channels := make([]gin.H, 0, 2)
	for _, channel := range []string{domain.AutoLoginChannelAppleAccount, domain.AutoLoginChannelICloudWeb} {
		state, err := s.store.GetAccountAutoLoginState(c.Request.Context(), id, channel)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		supersededByNative := isAutoLoginChannelSupersededByNative(channel, webmailMode, nativeActive, nativeSess, state)
		status := "idle"
		if !config.Enabled {
			status = "disabled"
		} else if !supersededByNative {
			switch state.Status {
			case "logging_in", "waiting_code", "authenticated", "retry_wait", "needs_action":
				status = state.Status
			}
		}
		code := state.LastErrorCode
		if supersededByNative || !autoLoginPublicCode.MatchString(code) {
			code = ""
		}
		nextAttempt := state.NextAttemptAt
		if supersededByNative {
			nextAttempt = nil
		}
		channels = append(channels, gin.H{
			"channel": channel, "status": status, "last_error_code": code,
			"last_attempt_at": adminAPIOptionalTime(state.LastAttemptAt),
			"last_success_at": adminAPIOptionalTime(state.LastSuccessAt),
			"next_attempt_at": adminAPIOptionalTime(nextAttempt),
		})
	}
	configured := config.CredentialsCiphertext != ""
	passwordConfigured := false
	codeURLConfigured := false
	fallbackConfigured := false
	fallbackMethod := domain.AutoLoginFallbackMethodAuto
	if configured {
		credentials, decryptErr := s.cipher.DecryptAccountAutoLoginV2(account.ID, account.LoginID(), config.CredentialsCiphertext)
		if decryptErr != nil {
			s.writeAdminAPIInternalError(c, decryptErr)
			return
		}
		defer func() { credentials = secure.AccountAutoLoginCredentials{} }()
		passwordConfigured = strings.TrimSpace(credentials.Password) != ""
		codeURLConfigured = config.CodeSource == domain.AutoLoginCodeSourceURL && strings.TrimSpace(credentials.CodeURL) != ""
		fallbackConfigured = credentials.FallbackCodeURL != ""
		if validAutoLoginFallbackMethod(credentials.FallbackMethod) && credentials.FallbackMethod != "" {
			fallbackMethod = credentials.FallbackMethod
		}
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"enabled": config.Enabled, "region": config.Region, "code_source": config.CodeSource,
		"recommended_code_source": recommendedCodeSource,
		"password_configured":     passwordConfigured, "code_url_configured": codeURLConfigured,
		"fallback_code_url_configured": fallbackConfigured, "fallback_method": fallbackMethod, "channels": channels,
	})
}

func (s *Server) adminAPIUpdateAccountAutoLogin(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return
	}
	var input adminAPIAutoLoginInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	var validationMessage string
	var changed bool
	err := s.withAutoLoginSettingsLock(c.Request.Context(), id, func() error {
		account, err := s.store.GetAccount(c.Request.Context(), id)
		if err != nil {
			return err
		}
		prepared, message, err := s.prepareAccountAutoLogin(c.Request.Context(), &input, account, account)
		if err != nil {
			return err
		}
		if message != "" {
			validationMessage = message
			return nil
		}
		if prepared == nil {
			return nil
		}
		if !s.adminAPIRequireAutoLoginPermission(c, prepared) {
			return nil
		}
		if err := s.store.UpdateAccountAutoLoginConfig(c.Request.Context(), *prepared); err != nil {
			return err
		}
		changed = true
		return nil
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
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	if validationMessage != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", validationMessage)
		return
	}
	if changed {
		s.notifyAutomaticLogin(id)
	}
	s.adminAPIGetAccountAutoLogin(c)
}
