package httpserver

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func unattributedReceiverAllows(snapshot *adminGrantSnapshot, receiver domain.MailReceiver, accounts []domain.Account, permission string) bool {
	allowed := true
	if len(accounts) == 0 {
		allowed = snapshot.allows(0, permission)
	}
	if receiver.OwnerAccountID != nil && !snapshot.allows(*receiver.OwnerAccountID, permission) {
		allowed = false
	}
	for _, account := range accounts {
		if !snapshot.allows(account.ID, permission) {
			allowed = false
		}
	}
	return allowed
}

func (s *Server) adminAPIUnattributedReceiver(c *gin.Context, id int64, permission string) bool {
	c.Header("Cache-Control", "no-store")
	receiver, err := s.store.GetMailReceiver(c.Request.Context(), id)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return false
	}
	accounts, err := s.store.ListAccountsByReceiver(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return false
	}
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	if !unattributedReceiverAllows(snapshot, receiver, accounts, permission) {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return false
	}
	return true
}

func (s *Server) adminAPIUnattributedError(c *gin.Context, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "待归属邮件不存在")
		return
	}
	s.writeAdminAPIInternalError(c, err)
}

func (s *Server) adminAPIListUnattributed(c *gin.Context) {
	spec, ok := adminListSort(c, "inbox/unattributed")
	if !ok {
		return
	}
	offset := 0
	if spec.Key != "" {
		offset, ok = adminAPIQueryInt(c, "offset", 0, 0, adminAPIMaxPageOffset)
		if !ok {
			return
		}
	}
	c.Header("Cache-Control", "no-store")
	receiverID, receiverErr := strconv.ParseInt(c.DefaultQuery("receiver_id", "0"), 10, 64)
	after, err := strconv.ParseInt(c.DefaultQuery("after", "0"), 10, 64)
	limit, limitErr := strconv.Atoi(c.DefaultQuery("limit", "50"))
	status := c.DefaultQuery("status", "pending")
	if status != "pending" && status != "assigned" && status != "discarded" && status != "all" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "status 无效")
		return
	}
	if status == "all" {
		status = ""
	}
	if receiverErr != nil || receiverID < 0 || err != nil || after < 0 || limitErr != nil || limit < 1 || limit > 200 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "分页参数无效")
		return
	}
	receivers, err := s.store.ListMailReceivers(c.Request.Context())
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	snapshot, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]store.UnattributedMessage, 0)
	for _, receiver := range receivers {
		if receiverID > 0 && receiver.ID != receiverID {
			continue
		}
		accounts, err := s.store.ListAccountsByReceiver(c.Request.Context(), receiver.ID)
		if err != nil {
			s.adminAPIUnattributedError(c, err)
			return
		}
		if !unattributedReceiverAllows(snapshot, receiver, accounts, adminPermissionView) {
			continue
		}
		canManage := unattributedReceiverAllows(snapshot, receiver, accounts, adminPermissionManageAccount)
		page, err := s.unattributedSortSource(c.Request.Context(), receiver.ID, after, limit, status, spec)
		if err != nil {
			s.adminAPIUnattributedError(c, err)
			return
		}
		for i := range page {
			page[i].CanManage = canManage
		}
		items = append(items, page...)
	}
	sortUnattributed(items, spec)
	items = items[min(offset, len(items)):min(offset+limit, len(items))]
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items, "metadata_only": true})
}

func (s *Server) adminAPIDownloadUnattributed(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	item, err := s.store.GetUnattributedMessage(c.Request.Context(), 0, id)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	if !s.adminAPIUnattributedReceiver(c, item.ReceiverID, adminPermissionManageAccount) {
		return
	}
	file, err := s.store.OpenUnattributedContent(c.Request.Context(), item.ReceiverID, id)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	defer file.Close()
	c.Header("Content-Disposition", `attachment; filename="unattributed-`+strconv.FormatInt(id, 10)+`.eml"`)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Type", "message/rfc822")
	http.ServeContent(c.Writer, c.Request, "message.eml", item.CreatedAt, file)
}

func (s *Server) adminAPIAssignUnattributed(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	row, err := s.store.GetUnattributedMessage(c.Request.Context(), 0, id)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	receiverID := row.ReceiverID
	if !s.adminAPIUnattributedReceiver(c, receiverID, adminPermissionManageAccount) {
		return
	}
	var input struct {
		AccountID int64 `json:"account_id"`
		AliasID   int64 `json:"alias_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.AccountID < 1 || input.AliasID < 1 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_id 和 alias_id 必须为正整数")
		return
	}
	if !s.adminAPIRequireAccountPermission(c, input.AccountID, adminPermissionManageAccount) {
		return
	}
	session := mustSession(c)
	item, err := s.store.AssignUnattributedMessage(c.Request.Context(), receiverID, id, input.AccountID, input.AliasID, session.AdminID)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	item.CanManage = true
	s.audit(c, &session.AdminID, session.Username, "assign", "unattributed_message", strconv.FormatInt(id, 10), "success", "")
	writeAdminAPIData(c, http.StatusOK, gin.H{"item": item, "metadata_only": true, "delivered": false})
}

func (s *Server) adminAPIDeleteUnattributed(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	row, err := s.store.GetUnattributedMessage(c.Request.Context(), 0, id)
	if err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	if !s.adminAPIUnattributedReceiver(c, row.ReceiverID, adminPermissionManageAccount) {
		return
	}
	session := mustSession(c)
	if err := s.store.DeleteUnattributedMessage(c.Request.Context(), row.ReceiverID, id, session.AdminID); err != nil {
		s.adminAPIUnattributedError(c, err)
		return
	}
	s.audit(c, &session.AdminID, session.Username, "discard", "unattributed_message", strconv.FormatInt(id, 10), "success", "")
	c.Status(http.StatusNoContent)
}
