package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

// Optional for embedders; the production HME service already implements this.
type manualAliasCreator interface {
	ProbeAliasWithChannel(context.Context, int64, string) (domain.Alias, error)
}

func (s *Server) adminAPICreateAppleAlias(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		Channel string                `json:"channel"`
		Label   string                `json:"label"`
		Note    string                `json:"note"`
		GroupID adminAPIOptionalInt64 `json:"group_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	label := strings.TrimSpace(input.Label)
	if label == "" {
		label = strings.TrimSpace(input.Note)
	}
	if !adminAPIValidateAliasNotes(c, &label, nil) {
		return
	}
	groupID, validGroup := parseAdminAPIMailGroupID(input.GroupID)
	if input.GroupID.Present && !validGroup {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数或 null")
		return
	}
	if groupID != nil {
		if _, err := s.store.GetMailGroup(c.Request.Context(), *groupID); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
	}
	if input.Channel == "" {
		input.Channel = "auto"
	}
	if input.Channel != "auto" && input.Channel != "apple_account" && input.Channel != "icloud_web" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请选择有效的创建通道")
		return
	}
	account, err := s.store.GetAccount(c.Request.Context(), accountID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		writeAdminAPIError(c, http.StatusConflict, "CUSTOM_MAILBOX_NO_APPLE", "请选择 iCloud 主号创建隐藏邮箱")
		return
	}
	if !account.Enabled {
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "请先启用主号")
		return
	}
	hme := s.hmeSyncSnapshot()
	creator, ok := hme.(manualAliasCreator)
	if !ok {
		s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_create_manual", adminAPIAppleServiceUnavailable())
		return
	}
	// Reject concurrent manual clicks instead of queuing another remote reserve.
	s.manualAliasMu.Lock()
	if s.manualProbesRunning[accountID] {
		s.manualAliasMu.Unlock()
		writeAdminAPIError(c, http.StatusConflict, "ALIAS_CREATION_BUSY", "这个主号正在手动创建，请等待当前操作完成")
		return
	}
	if s.manualProbesRunning == nil {
		s.manualProbesRunning = make(map[int64]bool)
	}
	s.manualProbesRunning[accountID] = true
	s.manualAliasMu.Unlock()
	defer func() {
		s.manualAliasMu.Lock()
		delete(s.manualProbesRunning, accountID)
		s.manualAliasMu.Unlock()
	}()

	// The HME service coordinates with automatic creation using the same account
	// locks and persists uncertain reserve results for later confirmation.
	ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
	defer cancel()
	alias, err := creator.ProbeAliasWithChannel(netproxy.WithManualEgress(ctx), accountID, input.Channel)
	if err != nil {
		apiErr := classifyManualAliasError(err)
		if delay := apple.RetryDelay(err); delay > 0 {
			c.Header("Retry-After", strconv.FormatInt(int64((delay+time.Second-1)/time.Second), 10))
		}
		s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_create_manual", apiErr)
		return
	}
	if alias.ID < 1 || alias.AccountID != accountID || !alias.Enabled || adminAPIAliasConfirmationPending(alias) {
		s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_create_manual", adminAPIAppleError{
			Status: http.StatusConflict, Code: hmesync.CodeAliasConfirmationPending,
			Message: "创建结果待确认，请先刷新邮箱列表查看结果",
		})
		return
	}
	if label != "" || input.GroupID.Present {
		update := store.AliasAdminStateUpdate{GroupID: groupID, GroupIDPresent: input.GroupID.Present}
		if label != "" {
			update.Label = &label
		}
		alias, err = s.store.UpdateAliasAdminState(ctx, alias.ID, update)
		if err != nil {
			s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_create_manual", adminAPIAppleError{
				Status: http.StatusInternalServerError, Code: "ALIAS_CREATED_DETAILS_PENDING",
				Message: "邮箱已创建，备注或分组保存失败，请刷新邮箱列表后补充",
			})
			return
		}
		if manager, ok := hme.(aliasMetadataPatcher); ok && label != "" {
			// Local metadata is committed before the optional remote operation.
			_ = manager.PatchAliasMetadata(ctx, alias.ID, &label, nil)
		}
		alias, err = s.store.GetAlias(c.Request.Context(), alias.ID)
		if err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
	}
	dto, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		// A created mailbox remains available in the list even if serializing its
		// credentials fails. Do not encourage repeating this side effect.
		s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_create_manual", adminAPIAppleError{
			Status: http.StatusInternalServerError, Code: "ALIAS_CREATED_DETAILS_PENDING",
			Message: "邮箱已创建，请刷新邮箱列表获取凭据",
		})
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "alias_create_manual", "alias", strconv.FormatInt(alias.ID, 10), "success", "")
	c.Header("Cache-Control", "no-store")
	c.Header("Location", fmt.Sprintf("%s/aliases/%d", s.cfg.AdminPath+"/api/v1", alias.ID))
	writeAdminAPIData(c, http.StatusCreated, gin.H{"alias": dto})
}

func classifyManualAliasError(err error) adminAPIAppleError {
	switch {
	case errors.Is(err, domain.ErrIMAPAuthenticationPaused):
		return adminAPIAppleError{Status: http.StatusConflict, Code: "IMAP_AUTHENTICATION_PAUSED", Message: domain.ErrIMAPAuthenticationPaused.Error()}
	case errors.Is(err, store.ErrAliasLimit):
		return adminAPIAppleError{Status: http.StatusConflict, Code: "ALIAS_LIMIT_REACHED", Message: "该主号已达到本地邮箱容量上限"}
	case errors.Is(err, hmesync.ErrAccountDisabled):
		return adminAPIAppleError{Status: http.StatusConflict, Code: hmesync.CodeAccountDisabled, Message: "主号已停用"}
	case errors.Is(err, hmesync.ErrAliasConfirmationPending):
		return adminAPIAppleError{Status: http.StatusConflict, Code: hmesync.CodeAliasConfirmationPending, Message: "Apple 创建结果待目录确认，本轮已停止；请先刷新列表，后续创建会优先确认已有结果"}
	case errors.Is(err, hmesync.ErrForwardingTargetMissing):
		return adminAPIAppleError{Status: http.StatusConflict, Code: hmesync.CodeForwardingTargetMissing, Message: "请先在 Apple 配置隐藏邮箱的默认转发目标"}
	default:
		return classifyAccountAuthError(err)
	}
}
