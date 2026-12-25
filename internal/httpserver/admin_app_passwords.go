package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

// AppleAppPasswordClient handles app-specific password operations.
type AppleAppPasswordClient interface {
	ListAppPasswords(ctx context.Context, session apple.AccountSession) ([]apple.AppPasswordItem, apple.AccountSession, error)
	CreateAppPassword(ctx context.Context, session apple.AccountSession, label, accountPassword string) (apple.CreatedAppPassword, apple.AccountSession, error)
}

var _ AppleAppPasswordClient = (*apple.Client)(nil)

var errAppPasswordSessionRequired = errors.New("apple account session required")

func (s *Server) registerAdminAppPasswordRoutes(api *gin.RouterGroup) {
	for _, prefix := range []string{"/admin", ""} {
		group := api.Group(prefix)
		group.Use(s.adminAPIAuth(), s.adminAPICSRF(), s.adminAPIManualEgress())
		group.GET("/accounts/:id/apple-app-passwords", s.adminAPIListAppleAppPasswords)
		group.POST("/accounts/:id/apple-app-passwords", s.adminAPICreateAppleAppPassword)
	}
}

type adminAppleAppPasswordDTO struct {
	ID            int64  `json:"id"`
	AccountID     int64  `json:"account_id"`
	Label         string `json:"label"`
	RemoteTokenID string `json:"remote_token_id,omitempty"`
	MaskedHint    string `json:"masked_hint"`
	Status        string `json:"status"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

func toAdminAppleAppPasswordDTO(item store.AppleAppPassword) adminAppleAppPasswordDTO {
	return adminAppleAppPasswordDTO{
		ID:            item.ID,
		AccountID:     item.AccountID,
		Label:         item.Label,
		RemoteTokenID: item.RemoteTokenID,
		MaskedHint:    item.MaskedHint,
		Status:        item.Status,
		CreatedAt:     item.CreatedAt.UTC().Format(time.RFC3339Nano),
		UpdatedAt:     item.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (s *Server) resolveAppPasswordClient() (AppleAppPasswordClient, error) {
	return apple.NewClient(apple.Config{})
}

func (s *Server) adminAppPasswordAccount(c *gin.Context) (domain.Account, bool) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return domain.Account{}, false
	}
	// Even a plain GET may reconcile a pending creation and save a session.
	if !s.adminAPIRequireAccountPermission(c, id, adminPermissionManageAccount) {
		return domain.Account{}, false
	}
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return domain.Account{}, false
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAILBOX_REQUIRED", "应用专用密码仅适用于 iCloud 主号")
		return domain.Account{}, false
	}
	return account, true
}

func (s *Server) loadAccountSessionForAppPassword(ctx context.Context, account domain.Account) (apple.AccountSession, error) {
	record, err := s.store.GetAppleAccountSession(ctx, account.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return apple.AccountSession{}, errAppPasswordSessionRequired
		}
		return apple.AccountSession{}, err
	}
	if !record.Authenticated || strings.TrimSpace(record.Ciphertext) == "" {
		return apple.AccountSession{}, errAppPasswordSessionRequired
	}
	plain, err := s.cipher.DecryptAppleSessionForAccount(account.ID, account.LoginID(), "account_web", record.Ciphertext)
	if err != nil {
		var fallbackErr error
		plain, fallbackErr = s.cipher.DecryptAppleSession(record.Ciphertext)
		if fallbackErr != nil {
			return apple.AccountSession{}, apple.ErrInvalidSession
		}
	}

	var envelope apple.Session
	if json.Unmarshal([]byte(plain), &envelope) == nil && envelope.Account != nil && strings.TrimSpace(envelope.Account.SCNT) != "" {
		if envelope.Account.RefreshRejected {
			return apple.AccountSession{}, apple.ErrInvalidSession
		}
		return *envelope.Account, nil
	}
	var direct apple.AccountSession
	if json.Unmarshal([]byte(plain), &direct) == nil && strings.TrimSpace(direct.SCNT) != "" {
		if direct.RefreshRejected {
			return apple.AccountSession{}, apple.ErrInvalidSession
		}
		return direct, nil
	}
	return apple.AccountSession{}, apple.ErrInvalidSession
}

func (s *Server) saveAccountSessionForAppPassword(ctx context.Context, account domain.Account, managed apple.AccountSession) error {
	if strings.TrimSpace(managed.AppleID) == "" {
		managed.AppleID = account.LoginID()
	}
	if managed.Region == "" {
		managed.Region = apple.RegionGlobal
	}
	payload, err := json.Marshal(apple.Session{
		AppleID: managed.AppleID,
		Region:  managed.Region,
		Account: &managed,
	})
	if err != nil {
		return err
	}
	ciphertext, err := s.cipher.EncryptAppleSessionForAccount(account.ID, account.LoginID(), "account_web", string(payload))
	if err != nil {
		return err
	}
	now := s.now().UTC()
	_, err = s.store.UpsertAppleAccountSession(ctx, domain.AppleWebSession{
		AccountID:       account.ID,
		Ciphertext:      ciphertext,
		AppleID:         managed.AppleID,
		Region:          string(managed.Region),
		Authenticated:   true,
		LastValidatedAt: &now,
	})
	return err
}

func (s *Server) withAccountProxyForAppPassword(ctx context.Context, account domain.Account) (context.Context, error) {
	if account.Proxy == nil || !account.Proxy.Enabled {
		fallback := netproxy.DefaultEgress()
		if strings.TrimSpace(fallback.Endpoint) == "" {
			return ctx, nil
		}
		if err := fallback.Validate(); err != nil {
			return nil, err
		}
		return apple.WithAccountProxy(ctx, account.ID, fallback), nil
	}
	ownerID := account.Proxy.AccountID
	if ownerID <= 0 {
		ownerID = account.ID
	}
	endpoint, err := s.cipher.DecryptAccountProxyValue(ownerID, "endpoint", account.Proxy.EndpointCiphertext)
	if err != nil {
		return nil, err
	}
	upstream := ""
	if account.Proxy.UpstreamCiphertext != "" {
		upstream, err = s.cipher.DecryptAccountProxyValue(ownerID, "upstream", account.Proxy.UpstreamCiphertext)
		if err != nil {
			return nil, err
		}
	}
	cfg := netproxy.Config{Endpoint: endpoint, Upstream: upstream}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return apple.WithAccountProxy(ctx, account.ID, cfg), nil
}

func (s *Server) reconcileUncertainAppPasswordsWithRemote(ctx context.Context, account domain.Account) (store.AppleAppPasswordReconcileResult, error) {
	session, err := s.loadAccountSessionForAppPassword(ctx, account)
	if err != nil {
		return store.AppleAppPasswordReconcileResult{}, err
	}
	proxyCtx, err := s.withAccountProxyForAppPassword(ctx, account)
	if err != nil {
		return store.AppleAppPasswordReconcileResult{}, err
	}
	client, err := s.resolveAppPasswordClient()
	if err != nil {
		return store.AppleAppPasswordReconcileResult{}, err
	}
	started := s.now().UTC()
	remoteList, updatedSession, err := client.ListAppPasswords(proxyCtx, session)
	if err != nil {
		return store.AppleAppPasswordReconcileResult{}, err
	}
	if remoteList == nil {
		return store.AppleAppPasswordReconcileResult{}, apple.ErrInvalidResponse
	}
	remoteItems := make([]store.AppleAppPasswordRemoteItem, 0, len(remoteList))
	for _, r := range remoteList {
		remoteItems = append(remoteItems, store.AppleAppPasswordRemoteItem{
			ID:        r.ID,
			Label:     r.Label,
			CreatedAt: r.CreatedAt,
		})
	}
	result, err := s.store.ReconcileUncertainAppleAppPasswordsForAccount(ctx, account, remoteItems, started)
	if err != nil {
		return store.AppleAppPasswordReconcileResult{}, err
	}
	if saveErr := s.saveAccountSessionForAppPassword(ctx, account, updatedSession); saveErr != nil {
		s.logger.Warn("保存应用专用密码对账后的账号会话失败", "account_id", account.ID, "error", saveErr)
	}
	return result, nil
}

func (s *Server) adminAPIListAppleAppPasswords(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	account, ok := s.adminAppPasswordAccount(c)
	if !ok {
		return
	}
	s.markExplicitManagementDemand(account.ID)
	ctx := c.Request.Context()
	reconcileRequested := strings.EqualFold(strings.TrimSpace(c.Query("reconcile")), "true") || strings.TrimSpace(c.Query("reconcile")) == "1"

	hasUncertain, err := s.store.HasUncertainAppleAppPassword(ctx, account.ID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}

	var reconciled *store.AppleAppPasswordReconcileResult
	if reconcileRequested || hasUncertain {
		res, recErr := s.reconcileUncertainAppPasswordsWithRemote(ctx, account)
		if recErr != nil {
			if reconcileRequested || errors.Is(recErr, apple.ErrInvalidResponse) || errors.Is(recErr, apple.ErrResponseTooLarge) || errors.Is(recErr, store.ErrAppleAppPasswordIdentityChanged) {
				s.writeAdminAppPasswordError(c, recErr)
				return
			}
		} else {
			reconciled = &res
			hasUncertain, err = s.store.HasUncertainAppleAppPassword(ctx, account.ID)
			if err != nil {
				s.writeAdminAPIStoreReadError(c, err)
				return
			}
		}
	}

	items, err := s.store.ListAppleAppPasswords(ctx, account.ID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	dtos := make([]adminAppleAppPasswordDTO, 0, len(items))
	for _, item := range items {
		dtos = append(dtos, toAdminAppleAppPasswordDTO(item))
	}
	payload := gin.H{
		"items":         dtos,
		"has_uncertain": hasUncertain,
	}
	if reconciled != nil {
		payload["reconciled"] = gin.H{
			"resolved_active":  reconciled.ResolvedActive,
			"resolved_revoked": reconciled.ResolvedRevoked,
		}
	}
	writeAdminAPIData(c, http.StatusOK, payload)
}

func (s *Server) adminAPICreateAppleAppPassword(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	account, ok := s.adminAppPasswordAccount(c)
	if !ok {
		return
	}
	s.markExplicitManagementDemand(account.ID)
	var input struct {
		Label           string `json:"label"`
		AccountPassword string `json:"account_password,omitempty"`
	}
	defer func() {
		input.AccountPassword = ""
	}()
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	cleanLabel, err := apple.ValidateAppPasswordLabel(input.Label)
	if err != nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "应用专用密码标签长度须为 1..64 且不能包含控制字符")
		return
	}

	admin := mustSession(c)
	ctx := c.Request.Context()

	var createdItem store.AppleAppPassword
	var generatedPassword string

	opErr := s.withAccountLock(ctx, account.ID, func() error {
		hasUncertain, checkErr := s.store.HasUncertainAppleAppPassword(ctx, account.ID)
		if checkErr != nil {
			return checkErr
		}
		if hasUncertain {
			return store.ErrAppleAppPasswordUncertainPending
		}

		session, sessErr := s.loadAccountSessionForAppPassword(ctx, account)
		if sessErr != nil {
			return sessErr
		}
		proxyCtx, proxyErr := s.withAccountProxyForAppPassword(ctx, account)
		if proxyErr != nil {
			return proxyErr
		}
		client, clientErr := s.resolveAppPasswordClient()
		if clientErr != nil {
			return clientErr
		}

		reservation, reserveErr := s.store.ReserveAppleAppPassword(ctx, account, cleanLabel)
		if reserveErr != nil {
			return reserveErr
		}
		accountPassword := input.AccountPassword
		input.AccountPassword = ""
		created, updatedSession, createErr := client.CreateAppPassword(proxyCtx, session, cleanLabel, accountPassword)
		accountPassword = ""
		// Only local bookkeeping may outlive a disconnected request.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if createErr != nil && appPasswordCreationDeclined(createErr) {
			if err := s.store.CancelAppleAppPasswordReservation(finishCtx, account.ID, reservation.ID); err != nil {
				return apple.ErrAppPasswordCreationUncertain
			}
			return createErr
		}

		if createErr == nil {
			createdItem, createErr = s.store.CompleteAppleAppPassword(finishCtx, account.ID, reservation.ID, created.ID, created.Password)
		}
		if createErr != nil {
			created.Password = ""
			if err := s.store.MarkAppleAppPasswordUncertain(finishCtx, account.ID, reservation.ID); err != nil {
				s.logger.Error("应用专用密码占位仍待对账", "account_id", account.ID, "reservation_id", reservation.ID)
			}
			return apple.ErrAppPasswordCreationUncertain
		}
		if saveErr := s.saveAccountSessionForAppPassword(finishCtx, account, updatedSession); saveErr != nil {
			s.logger.Warn("保存应用专用密码创建后的账号会话失败", "account_id", account.ID, "error", saveErr)
		}
		generatedPassword = created.Password
		created.Password = ""
		return nil
	})
	if opErr != nil {
		s.audit(c, &admin.AdminID, admin.Username, "apple_app_password_create", "account", strconv.FormatInt(account.ID, 10), "failed", "")
		s.writeAdminAppPasswordError(c, opErr)
		return
	}

	s.audit(c, &admin.AdminID, admin.Username, "apple_app_password_create", "account", strconv.FormatInt(account.ID, 10), "success", "label="+createdItem.Label)
	writeAdminAPIData(c, http.StatusCreated, gin.H{
		"item":     toAdminAppleAppPasswordDTO(createdItem),
		"password": generatedPassword,
	})
	generatedPassword = ""
}

func appPasswordCreationDeclined(err error) bool {
	if errors.Is(err, apple.ErrAppPasswordCreationUncertain) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, apple.ErrAppPasswordReauthRequired) || errors.Is(err, apple.ErrAuthentication) || errors.Is(err, apple.ErrInvalidSession) {
		return true
	}
	var upstream *apple.Error
	return errors.As(err, &upstream) && upstream.StatusCode >= 400 && upstream.StatusCode < 500 && upstream.StatusCode != http.StatusRequestTimeout
}

func (s *Server) writeAdminAppPasswordError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrAppleAppPasswordIdentityChanged):
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_CHANGED", "账号已变更，请刷新后重试")
	case errors.Is(err, apple.ErrInvalidResponse), errors.Is(err, apple.ErrResponseTooLarge):
		writeAdminAPIError(c, http.StatusBadGateway, "APP_PASSWORD_INVALID_RESPONSE", "上游返回的应用专用密码数据无效")
	case errors.Is(err, store.ErrAppleAppPasswordUncertainPending):
		writeAdminAPIError(c, http.StatusConflict, "APP_PASSWORD_RECONCILE_REQUIRED", "存在未消解的 creation_uncertain 记录，请先通过只读列表对账后再新建")
	case errors.Is(err, apple.ErrAppPasswordCreationUncertain):
		writeAdminAPIError(c, http.StatusBadGateway, "APP_PASSWORD_CREATION_UNCERTAIN", "上游创建结果不确定，已暂停再次新建，请先拉取列表对账确认")
	case errors.Is(err, apple.ErrAppPasswordReauthRequired):
		writeAdminAPIError(c, http.StatusConflict, "APP_PASSWORD_REAUTH_REQUIRED", "Apple 要求密码复验后才可生成应用专用密码")
	case errors.Is(err, errAppPasswordSessionRequired):
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_LOGIN_REQUIRED", "请先完成 Apple Account 登录会话")
	case errors.Is(err, apple.ErrInvalidSession):
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_SESSION_EXPIRED", "Apple Account 会话已过期，请重新登录")
	case errors.Is(err, apple.ErrAuthentication):
		writeAdminAPIError(c, http.StatusUnauthorized, "APPLE_AUTH_FAILED", "Apple 密码复验失败")
	case apple.IsRateLimited(err):
		writeAdminAPIError(c, http.StatusTooManyRequests, "APPLE_RATE_LIMITED", "Apple 接口触发频率限制，请稍后再试")
	case errors.Is(err, apple.ErrAppPasswordLabelInvalid), errors.Is(err, store.ErrAppPasswordInput):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请求参数无效")
	case errors.Is(err, store.ErrAppleAppPasswordRowCipherRequired):
		writeAdminAPIError(c, http.StatusServiceUnavailable, "CIPHER_UNAVAILABLE", "加密组件未就绪")
	default:
		s.writeAdminAPIInternalError(c, err)
	}
}
