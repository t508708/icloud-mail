package httpserver

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type adminReceiverDTO struct {
	Shared            bool   `json:"shared"`
	ID                int64  `json:"id"`
	Name              string `json:"name"`
	Email             string `json:"email"`
	ReceiverType      string `json:"receiver_type"`
	IMAPHost          string `json:"imap_host"`
	IMAPPort          int    `json:"imap_port"`
	IMAPUsername      string `json:"imap_username"`
	Enabled           bool   `json:"enabled"`
	SourceVersion     int64  `json:"source_version"`
	OwnerAccountID    *int64 `json:"owner_account_id"`
	HealthStatus      string `json:"health_status"`
	LastErrorMessage  string `json:"last_error_message"`
	BoundAccountCount int    `json:"bound_account_count"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`
}

type adminReceiverInput struct {
	Shared         *bool  `json:"shared"`
	OwnerAccountID *int64 `json:"owner_account_id"`
	Name           string `json:"name"`
	Email          string `json:"email"`
	ReceiverType   string `json:"receiver_type"`
	IMAPHost       string `json:"imap_host"`
	IMAPPort       int    `json:"imap_port"`
	IMAPUsername   string `json:"imap_username"`
	IMAPPassword   string `json:"imap_password"`
	Password       string `json:"password,omitempty"`
	Enabled        *bool  `json:"enabled"`
}

type adminBindReceiverInput struct {
	ReceiverID  *int64 `json:"receiver_id"`
	ReceiveMode string `json:"receive_mode"`
}

type adminReceiverStore interface {
	ListMailReceivers(context.Context) ([]store.MailReceiver, error)
	GetMailReceiver(context.Context, int64) (store.MailReceiver, error)
	CreateMailReceiver(context.Context, store.MailReceiver) (store.MailReceiver, error)
	UpdateMailReceiver(context.Context, store.MailReceiver) (store.MailReceiver, error)
	DeleteMailReceiver(context.Context, int64) error
	BindAccountReceiver(context.Context, int64, int64) (domain.Account, error)
}

type adminReceiverUnbinder interface {
	UnbindAccountReceiver(context.Context, int64) (domain.Account, error)
}

type adminReceiverModeUnbinder interface {
	UnbindAccountReceiverWithMode(context.Context, int64, string) (domain.Account, error)
}

type adminReceiverAttachments interface {
	ListReceiverPermissionAccountIDs(context.Context, int64) ([]int64, error)
}

func (s *Server) adminAPIReceiverStore() adminReceiverStore {
	return s.store
}

func adminReceiverDTOFromModel(receiver store.MailReceiver) adminReceiverDTO {
	dto := adminReceiverDTO{
		Shared: receiver.Shared,
		ID:     receiver.ID, Name: receiver.Name, Email: receiver.Email,
		ReceiverType: receiver.ReceiverType, IMAPHost: receiver.IMAPHost,
		IMAPPort: receiver.IMAPPort, IMAPUsername: receiver.IMAPUsername,
		Enabled: receiver.Enabled, SourceVersion: receiver.SourceVersion,
		OwnerAccountID:    receiver.OwnerAccountID,
		HealthStatus:      receiver.HealthStatus,
		LastErrorMessage:  receiver.LastErrorMessage,
		BoundAccountCount: receiver.BoundAccountCount,
		CreatedAt:         adminAPITime(receiver.CreatedAt), UpdatedAt: adminAPITime(receiver.UpdatedAt),
	}
	return dto
}

func (s *Server) adminAPIReceiverOwnerPermission(c *gin.Context, receiverID int64, permission string) bool {
	receiver, err := s.adminAPIReceiverStore().GetMailReceiver(c.Request.Context(), receiverID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "接收器不存在")
		} else {
			s.writeAdminAPIStoreReadError(c, err)
		}
		return false
	}
	ids, err := s.adminAPIReceiverPermissionIDs(c.Request.Context(), receiver)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return false
	}
	for _, id := range ids {
		if !s.adminAPIRequireAccountPermission(c, id, permission) {
			return false
		}
	}
	return true
}

func (s *Server) adminAPIReceiverPermissionIDs(ctx context.Context, receiver store.MailReceiver) ([]int64, error) {
	repository, ok := any(s.store).(adminReceiverAttachments)
	if !ok {
		return nil, errors.New("receiver attachment repository unavailable")
	}
	ids, err := repository.ListReceiverPermissionAccountIDs(ctx, receiver.ID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []int64{0}, nil
	}
	return ids, nil
}

func (s *Server) adminAPIListReceivers(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	repository := s.adminAPIReceiverStore()
	receivers, err := repository.ListMailReceivers(c.Request.Context())
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	items := make([]adminReceiverDTO, 0, len(receivers))
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	for _, receiver := range receivers {
		ids, err := s.adminAPIReceiverPermissionIDs(c.Request.Context(), receiver)
		if err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		allowed := true
		for _, id := range ids {
			allowed = allowed && snapshot.allows(id, adminPermissionManageAccount)
		}
		if !allowed {
			continue
		}
		items = append(items, adminReceiverDTOFromModel(receiver))
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items})
}

func (s *Server) adminAPIReceiverInput(c *gin.Context, input adminReceiverInput, previous *store.MailReceiver) (store.MailReceiver, bool) {
	mode := strings.TrimSpace(input.ReceiverType)
	if mode == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "receiver_type 不能为空")
		return store.MailReceiver{}, false
	}
	password := input.IMAPPassword
	if password == "" {
		password = input.Password
	}
	if strings.TrimSpace(input.Name) == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "name 不能为空")
		return store.MailReceiver{}, false
	}
	if mode == domain.ReceiveModeIMAP && (strings.TrimSpace(input.IMAPHost) == "" || strings.TrimSpace(input.IMAPUsername) == "") {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "IMAP 接收器必须填写 imap_host 和 imap_username")
		return store.MailReceiver{}, false
	}
	if mode == domain.ReceiveModeIMAP {
		host := strings.TrimSpace(input.IMAPHost)
		if ip := net.ParseIP(host); ip != nil && (!ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "IMAP 主机必须是公网地址")
			return store.MailReceiver{}, false
		}
		lowerHost := strings.ToLower(strings.TrimSuffix(host, "."))
		if lowerHost == "localhost" || strings.HasSuffix(lowerHost, ".localhost") || lowerHost == "local" || strings.HasSuffix(lowerHost, ".local") {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "IMAP 主机必须是公网地址")
			return store.MailReceiver{}, false
		}
	}
	if previous == nil && mode == domain.ReceiveModeIMAP && password == "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "创建 IMAP 接收器必须填写 imap_password")
		return store.MailReceiver{}, false
	}
	receiver := store.MailReceiver{ReceiverType: mode, Name: input.Name, Email: input.Email,
		IMAPHost: input.IMAPHost, IMAPPort: input.IMAPPort, IMAPUsername: input.IMAPUsername}
	if previous != nil {
		receiver.Shared = previous.Shared
		receiver.UpdatedAt = previous.UpdatedAt
		receiver.ID, receiver.CreatedAt, receiver.Enabled = previous.ID, previous.CreatedAt, previous.Enabled
		receiver.OwnerAccountID, receiver.SourceVersion = previous.OwnerAccountID, previous.SourceVersion
		receiver.HealthStatus, receiver.LastErrorMessage = previous.HealthStatus, previous.LastErrorMessage
	}
	if input.Shared != nil {
		receiver.Shared = *input.Shared
	}
	if input.OwnerAccountID != nil {
		if *input.OwnerAccountID < 1 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "owner_account_id 无效")
			return store.MailReceiver{}, false
		}
		if !s.adminAPIRequireAccountPermission(c, *input.OwnerAccountID, adminPermissionManageAccount) {
			return store.MailReceiver{}, false
		}
		receiver.OwnerAccountID = input.OwnerAccountID
	}
	if input.Enabled != nil {
		receiver.Enabled = *input.Enabled
	}
	if previous == nil && input.Enabled == nil {
		receiver.Enabled = true
	}
	if password != "" {
		var (
			ciphertext string
			err        error
		)
		if receiver.ID > 0 {
			ciphertext, err = s.cipher.EncryptReceiverPassword(receiver.ID, password)
		} else {
			ciphertext, err = s.cipher.Encrypt(password)
		}
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return store.MailReceiver{}, false
		}
		receiver.PasswordCiphertext = ciphertext
	}
	return receiver, true
}

func (s *Server) adminAPICreateReceiver(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input adminReceiverInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	receiver, ok := s.adminAPIReceiverInput(c, input, nil)
	if !ok {
		return
	}
	created, err := s.adminAPIReceiverStore().CreateMailReceiver(c.Request.Context(), receiver)
	if err != nil {
		if errors.Is(err, store.ErrSharedWebmailOwnerRequired) || errors.Is(err, store.ErrICloudMailboxRequired) {
			adminAPIReceiverMutationError(s, c, err)
			return
		}
		if errors.Is(err, store.ErrInvalidReceiveMode) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "receiver_type 无效")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusCreated, adminReceiverDTOFromModel(created))
	s.auditReceiverChange(c, created.ID, "create")
}

func (s *Server) adminAPIUpdateReceiver(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIReceiverOwnerPermission(c, id, adminPermissionManageAccount) {
		return
	}
	current, err := s.adminAPIReceiverStore().GetMailReceiver(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "接收器不存在")
			return
		}
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	var input adminReceiverInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	receiver, ok := s.adminAPIReceiverInput(c, input, &current)
	if !ok {
		return
	}
	var updated store.MailReceiver
	update := func() error {
		var updateErr error
		updated, updateErr = s.adminAPIReceiverStore().UpdateMailReceiver(c.Request.Context(), receiver)
		return updateErr
	}
	if current.OwnerAccountID != nil {
		err = s.withAccountLock(c.Request.Context(), *current.OwnerAccountID, update)
	} else {
		err = update()
	}
	if err != nil {
		if errors.Is(err, store.ErrSharedWebmailOwnerRequired) || errors.Is(err, store.ErrICloudMailboxRequired) {
			adminAPIReceiverMutationError(s, c, err)
			return
		}
		if errors.Is(err, store.ErrInvalidReceiveMode) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "receiver_type 无效")
			return
		}
		if errors.Is(err, store.ErrReceiverInUse) {
			writeAdminAPIError(c, http.StatusConflict, "RECEIVER_IN_USE", "接收器正在被其他账号使用")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if s.mailSyncObserver != nil {
		s.mailSyncObserver.EvictAccountConnection(-id)
	}
	writeAdminAPIData(c, http.StatusOK, adminReceiverDTOFromModel(updated))
	s.auditReceiverChange(c, updated.ID, "update")
}

func (s *Server) adminAPIDeleteReceiver(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIReceiverOwnerPermission(c, id, adminPermissionManageAccount) {
		return
	}
	if err := s.adminAPIReceiverStore().DeleteMailReceiver(c.Request.Context(), id); err != nil {
		if errors.Is(err, store.ErrReceiverInUse) {
			writeAdminAPIError(c, http.StatusConflict, "RECEIVER_IN_USE", "接收器正在被账号使用")
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "接收器不存在")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if s.mailSyncObserver != nil {
		s.mailSyncObserver.EvictAccountConnection(-id)
	}
	s.auditReceiverChange(c, id, "delete")
	c.Status(http.StatusNoContent)
}

func (s *Server) adminAPIBindReceiver(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIRequireAccountPermission(c, accountID, adminPermissionManageAccount) {
		return
	}
	currentAccount, err := s.store.GetAccount(c.Request.Context(), accountID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if currentAccount.ReceiverID != nil && !s.adminAPIReceiverOwnerPermission(c, *currentAccount.ReceiverID, adminPermissionManageAccount) {
		return
	}
	var input adminBindReceiverInput
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.ReceiverID == nil {
		if input.ReceiveMode != "" && input.ReceiveMode != domain.ReceiveModeNone && input.ReceiveMode != domain.ReceiveModeNative {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "解绑时 receive_mode 可省略或设为 none、apple_native")
			return
		}
		modeUnbinder, modeOK := any(s.store).(adminReceiverModeUnbinder)
		unbinder, legacyOK := any(s.store).(adminReceiverUnbinder)
		if !modeOK && (!legacyOK || input.ReceiveMode != "") {
			s.writeAdminAPIInternalError(c, errors.New("receiver unbind store method unavailable"))
			return
		}
		var account domain.Account
		err := s.withAccountLock(c.Request.Context(), accountID, func() error {
			var bindErr error
			if modeOK {
				account, bindErr = modeUnbinder.UnbindAccountReceiverWithMode(c.Request.Context(), accountID, input.ReceiveMode)
			} else {
				account, bindErr = unbinder.UnbindAccountReceiver(c.Request.Context(), accountID)
			}
			return bindErr
		})
		if err != nil {
			adminAPIReceiverMutationError(s, c, err)
			return
		}
		if s.mailSyncObserver != nil {
			s.mailSyncObserver.EvictAccountConnection(accountID)
		}
		writeAdminAPIData(c, http.StatusOK, s.adminAPIAccountFromDomain(account))
		s.auditReceiverChange(c, accountID, "unbind_account")
		return
	}
	if *input.ReceiverID < 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "receiver_id 无效")
		return
	}
	if !s.adminAPIReceiverOwnerPermission(c, *input.ReceiverID, adminPermissionManageAccount) {
		return
	}
	var account domain.Account
	err = s.withAccountLock(c.Request.Context(), accountID, func() error {
		var bindErr error
		account, bindErr = s.adminAPIReceiverStore().BindAccountReceiver(c.Request.Context(), accountID, *input.ReceiverID)
		return bindErr
	})
	if err != nil {
		adminAPIReceiverMutationError(s, c, err)
		return
	}
	if s.mailSyncObserver != nil {
		s.mailSyncObserver.EvictAccountConnection(accountID)
	}
	writeAdminAPIData(c, http.StatusOK, s.adminAPIAccountFromDomain(account))
	s.auditReceiverChange(c, accountID, "bind_account")
}

func (s *Server) auditReceiverChange(c *gin.Context, id int64, action string) {
	session := mustSession(c)
	resource := "mail_receiver"
	if action == "bind_account" || action == "unbind_account" {
		resource = "account"
	}
	s.audit(c, &session.AdminID, session.Username, action, resource, strconv.FormatInt(id, 10), "success", "")
}

func adminAPIReceiverMutationError(s *Server, c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrSharedWebmailOwnerRequired), errors.Is(err, store.ErrICloudMailboxRequired):
		writeAdminAPIError(c, http.StatusBadRequest, "RECEIVER_OWNER_REQUIRED", "共享 Webmail 需要明确的 iCloud 所有者及已登录会话")
	case errors.Is(err, store.ErrReceiverDisabled):
		writeAdminAPIError(c, http.StatusConflict, "RECEIVER_DISABLED", "请先启用接收器")
	case errors.Is(err, store.ErrReceiverInUse):
		writeAdminAPIError(c, http.StatusConflict, "RECEIVER_IN_USE", "接收器正在被其他账号使用")
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
	default:
		s.writeAdminAPIInternalError(c, err)
	}
}
