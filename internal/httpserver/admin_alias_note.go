package httpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

type aliasMetadataPatcher interface {
	PatchAliasMetadata(context.Context, int64, *string, *string) error
}

func adminAPIValidateAliasNotes(c *gin.Context, label, note *string) bool {
	for _, value := range []*string{label, note} {
		if value == nil {
			continue
		}
		*value = strings.TrimSpace(*value)
		if utf8.RuneCountInString(*value) > 120 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "用途备注最多 120 个字符")
			return false
		}
	}
	return true
}

func (s *Server) adminAPIUpdateAlias(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input adminAPIUpdateAliasRequest
	if !decodeAdminAPIJSON(c, &input) || !adminAPIValidateAliasNotes(c, input.Label, input.Note) {
		return
	}
	if input.Enabled == nil && !input.GroupID.Present && input.Label == nil && input.Note == nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请指定隐私邮箱状态、分组、标签或备注")
		return
	}
	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	groupID, groupIDValid := parseAdminAPIMailGroupID(input.GroupID)
	if input.GroupID.Present && !groupIDValid {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数或 null")
		return
	}
	if groupID != nil {
		if _, err := s.store.GetMailGroup(c.Request.Context(), *groupID); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
	}
	native, nativeErr := s.adminAPIUpdateNativeAlias(c.Request.Context(), alias, input)
	if nativeErr != nil {
		s.adminAPIFinishAppleFailure(c, mustSession(c), alias.AccountID, "update_alias", classifyAdminAPIAppleError(nativeErr))
		return
	}
	if native && !input.GroupID.Present {
		alias, err = s.store.GetAlias(c.Request.Context(), id)
	} else {
		update := store.AliasAdminStateUpdate{GroupID: groupID, GroupIDPresent: input.GroupID.Present}
		if !native {
			update.Enabled, update.Label = input.Enabled, input.Label
			if update.Label == nil {
				update.Label = input.Note
			}
		}
		err = s.withAccountLock(c.Request.Context(), alias.AccountID, func() error {
			var updateErr error
			alias, updateErr = s.store.UpdateAliasAdminState(c.Request.Context(), id, update)
			return updateErr
		})
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "隐私邮箱不存在")
		case errors.Is(err, store.ErrAliasLimit):
			writeAdminAPIError(c, http.StatusConflict, "ALIAS_LIMIT_REACHED", fmt.Sprintf("此主号最多启用 %d 个隐私邮箱", domain.MaxEnabledAliasesPerAccount))
		case errors.Is(err, store.ErrAliasConfirmationPending):
			writeAdminAPIAliasConfirmationPending(c)
		case errors.Is(err, store.ErrMailGroupNotFound):
			writeAdminAPIError(c, http.StatusNotFound, "GROUP_NOT_FOUND", "邮箱分组不存在")
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	session := mustSession(c)
	action := "toggle"
	if input.Label != nil || input.Note != nil {
		action = "update_alias"
	}
	if input.GroupID.Present {
		action = "move_group"
	}
	s.audit(c, &session.AdminID, session.Username, action, "alias", strconv.FormatInt(id, 10), "success", "")
	aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, aliasDTO)
}
