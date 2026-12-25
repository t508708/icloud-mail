package httpserver

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/autocreate"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

func (s *Server) adminAPICreateAlias(basePath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		accountID, ok := adminAPIParseID(c)
		if !ok {
			return
		}
		if _, err := s.store.GetAccount(c.Request.Context(), accountID); err != nil {
			s.writeAdminAPIStoreReadError(c, err)
			return
		}
		var input adminAPICreateAliasRequest
		if !decodeAdminAPIJSON(c, &input) {
			return
		}
		address := domain.NormalizeEmail(input.Address)
		label := strings.TrimSpace(input.Label)
		if validateEmail(address) != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "邮箱地址格式不正确")
			return
		}
		if !adminAPIValidateAliasNotes(c, &label, nil) {
			return
		}
		groupID, groupIDValid := parseAdminAPIMailGroupID(input.GroupID)
		if input.GroupID.Present && (!groupIDValid || groupID == nil) {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数")
			return
		}
		var alias domain.Alias
		err := s.withAccountLock(c.Request.Context(), accountID, func() error {
			var createErr error
			alias, createErr = s.store.CreateAlias(c.Request.Context(), domain.Alias{
				AccountID: accountID,
				Address:   address,
				Label:     label,
				GroupID:   groupID,
				Enabled:   true,
			})
			return createErr
		})
		if err != nil {
			switch {
			case errors.Is(err, store.ErrAliasLimit):
				writeAdminAPIError(c, http.StatusConflict, "ALIAS_LIMIT_REACHED", fmt.Sprintf("此主号最多启用 %d 个隐私邮箱", domain.MaxEnabledAliasesPerAccount))
			case adminAPIUniqueConstraint(err):
				writeAdminAPIError(c, http.StatusConflict, "ALIAS_EXISTS", "这个隐私邮箱已经登记")
			case errors.Is(err, store.ErrMailGroupNotFound):
				writeAdminAPIError(c, http.StatusNotFound, "GROUP_NOT_FOUND", "邮箱分组不存在")
			default:
				s.writeAdminAPIInternalError(c, err)
			}
			return
		}
		aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
		if strings.TrimSpace(aliasDTO.APIKey) == "" {
			s.writeAdminAPIInternalError(c, errors.New("新建 v2 隐私邮箱未生成 API Key"))
			return
		}
		session := mustSession(c)
		s.audit(c, &session.AdminID, session.Username, "create", "alias", strconv.FormatInt(alias.ID, 10), "success", "")
		c.Header("Cache-Control", "no-store")
		c.Header("Location", fmt.Sprintf("%s/aliases/%d", basePath, alias.ID))
		// The original administrator contract returned the newly generated API key
		// in a one-time envelope. Keep that shape for manually created aliases so
		// existing clients can continue to persist the key they need to use the
		// mailbox, while the alias DTO still carries the v2 direct-link metadata.
		writeAdminAPIData(c, http.StatusCreated, adminAPIOneTimeKeyDTO{
			Alias:  aliasDTO,
			APIKey: aliasDTO.APIKey,
		})
	}
}

func (s *Server) adminAPISetAliasAutoCreation(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if s.autoCreate == nil {
		writeAdminAPIError(c, http.StatusServiceUnavailable, "AUTO_CREATION_UNAVAILABLE", "自动创建服务暂不可用")
		return
	}
	var input adminAPIAutoCreationRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.Enabled == nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请明确指定是否开启自动创建")
		return
	}
	var (
		schedule    domain.AliasCreationSchedule
		appleStatus string
		pending     int
	)
	err := s.withAccountLock(c.Request.Context(), accountID, func() error {
		account, err := s.store.GetAccount(c.Request.Context(), accountID)
		if err != nil {
			return err
		}
		if *input.Enabled {
			if !account.Enabled {
				return errAutoCreationAccountDisabled
			}
			if domain.NormalizeMailboxType(account.MailboxType) == domain.MailboxTypeCustom {
				return errAutoCreationCustomMailbox
			}
			hme := s.hmeSyncSnapshot()
			if hme == nil {
				return errAutoCreationUnavailable
			}
			info, err := hme.GetSession(c.Request.Context(), accountID)
			if err != nil {
				return err
			}
			appleStatus = s.effectiveAutoCreateAppleStatus(c.Request.Context(), accountID, info.Status)
			if appleStatus != hmesync.StatusAuthenticated {
				if info.Status == hmesync.StatusExpired {
					return hmesync.ErrSessionExpired
				}
				return hmesync.ErrLoginRequired
			}
		}
		var setErr error
		schedule, setErr = s.autoCreate.SetEnabled(c.Request.Context(), accountID, *input.Enabled)
		if setErr != nil {
			return setErr
		}
		pending, setErr = s.store.CountPendingAliasAPIKeysByAccount(c.Request.Context(), accountID)
		return setErr
	})
	if err != nil {
		switch {
		case errors.Is(err, errAutoCreationUnavailable):
			writeAdminAPIError(c, http.StatusServiceUnavailable, "AUTO_CREATION_UNAVAILABLE", "自动创建服务暂不可用")
		case errors.Is(err, errAutoCreationAccountDisabled):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "主号已停用，不能开启自动创建")
		case errors.Is(err, errAutoCreationCustomMailbox):
			writeAdminAPIError(c, http.StatusConflict, "CUSTOM_MAILBOX_NO_APPLE", "自定义邮箱主号不使用 iCloud 自动创建规则")
		case errors.Is(err, store.ErrAliasLimit), errors.Is(err, autocreate.ErrCapacityReached):
			writeAdminAPIError(c, http.StatusConflict, "ALIAS_LIMIT_REACHED", fmt.Sprintf("已启用的隐私邮箱达到 %d 个，自动创建已关闭", domain.AutoCreationAliasLimit))
		case errors.Is(err, store.ErrAccountDisabled):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "主号已停用，不能开启自动创建")
		case errors.Is(err, store.ErrNotFound):
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "主号不存在")
		case errors.Is(err, hmesync.ErrLoginRequired), errors.Is(err, hmesync.ErrSessionExpired):
			s.adminAPIFinishAppleFailure(c, mustSession(c), accountID, "alias_auto_create_enable", classifyAdminAPIAppleError(err))
		default:
			s.writeAdminAPIInternalError(c, err)
		}
		return
	}
	if *input.Enabled {
		if _, _, enrollErr := s.store.EnsurePoolAccountAutoEnroll(c.Request.Context(), accountID); enrollErr != nil {
			s.logger.Warn("开启自动创建后自动补开入池失败", "account_id", accountID, "error", enrollErr)
		}
	}
	dto := adminAPIAutoCreationFromSchedule(schedule, appleStatus, pending)
	recent, recentSince, today, todaySince, countErr := s.adminAPIAutoCreationCounts(c.Request.Context(), accountID)
	dto.RecentCreatedCount, dto.RecentCreatedSince = recent, adminAPITime(recentSince)
	dto.TodayCreatedCount, dto.TodayCreatedSince = today, adminAPITime(todaySince)
	err = countErr
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "alias_auto_create_set", "account", strconv.FormatInt(accountID, 10), "success", strconv.FormatBool(*input.Enabled))
	writeAdminAPIData(c, http.StatusOK, dto)
}

// adminAPIGetAliasAutoCreationKeys preserves the v1 administrator workflow:
// reading the queue is non-destructive, and the raw key remains available
// until the caller explicitly acknowledges it with the DELETE endpoint.
func (s *Server) adminAPIGetAliasAutoCreationKeys(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	pending, err := s.store.ListPendingAliasAPIKeysByAccount(c.Request.Context(), accountID)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	created := make([]adminAPIAppleCreatedAliasDTO, 0, len(pending))
	for _, item := range pending {
		// The queue envelope contains a raw key even when its nested DTO is a summary.
		s.rememberPublicationAlias(c, item.Alias)
		rawKey, decryptErr := s.cipher.DecryptPendingAliasAPIKeyV2(item.Alias.ID, item.APIKeyCiphertext)
		if decryptErr != nil {
			s.writeAdminAPIInternalError(c, decryptErr)
			return
		}
		aliasDTO, aliasErr := s.adminAPIAliasFromDomain(item.Alias, c)
		if aliasErr != nil {
			s.writeAdminAPIInternalError(c, aliasErr)
			return
		}
		created = append(created, adminAPIAppleCreatedAliasDTO{
			Alias:             aliasDTO,
			APIKey:            rawKey,
			MailAPIDirectLink: aliasDTO.DirectLinkPath,
		})
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "alias_auto_create_keys_read", "account", strconv.FormatInt(accountID, 10), "success", strconv.Itoa(len(created)))
	writeAdminAPIData(c, http.StatusOK, gin.H{"created": created})
}

func (s *Server) adminAPIAcknowledgeAliasAutoCreationKeys(c *gin.Context) {
	accountID, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIAppleAccountExists(c, accountID) {
		return
	}
	var input adminAPIAutoCreationKeysRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if len(input.AliasIDs) == 0 || len(input.AliasIDs) > domain.MaxEnabledAliasesPerAccount {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请提供要确认保存的隐私邮箱 ID")
		return
	}
	seen := make(map[int64]struct{}, len(input.AliasIDs))
	ids := make([]int64, 0, len(input.AliasIDs))
	for _, id := range input.AliasIDs {
		if id < 1 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "隐私邮箱 ID 必须是正整数")
			return
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if err := s.store.DeletePendingAliasAPIKeys(c.Request.Context(), accountID, ids); err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "alias_auto_create_keys_ack", "account", strconv.FormatInt(accountID, 10), "success", strconv.Itoa(len(ids)))
	c.Status(http.StatusNoContent)
}

func (s *Server) adminAPIListAliases(c *gin.Context) {
	limit, offset, ok := adminAPIListPage(c)
	if !ok {
		return
	}
	withLatestMail := false
	if c.Request.URL.Query().Has("with_latest_mail") {
		parsed, parseErr := strconv.ParseBool(strings.TrimSpace(c.Query("with_latest_mail")))
		if parseErr != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "with_latest_mail 必须是布尔值")
			return
		}
		withLatestMail = parsed
	}
	withoutLatestMail := false
	if rawWithoutLatestMail := c.Query("without_latest_mail"); c.Request.URL.Query().Has("without_latest_mail") {
		parsed, parseErr := strconv.ParseBool(strings.TrimSpace(rawWithoutLatestMail))
		if parseErr != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "without_latest_mail 必须是布尔值")
			return
		}
		withoutLatestMail = parsed
	}
	if withLatestMail && withoutLatestMail {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "with_latest_mail 和 without_latest_mail 不可同时为 true")
		return
	}
	query := strings.TrimSpace(c.Query("query"))
	if query == "" {
		query = strings.TrimSpace(c.Query("q"))
	}
	if len([]rune(query)) > adminAPIMaxListQueryRunes {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "query 参数不能超过 200 个字符")
		return
	}
	var accountID *int64
	if rawAccountID := strings.TrimSpace(c.Query("account_id")); rawAccountID != "" {
		parsedID, parseErr := strconv.ParseInt(rawAccountID, 10, 64)
		if parseErr != nil || parsedID < 1 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "account_id 必须是正整数")
			return
		}
		accountID = &parsedID
	}
	var enabled *bool
	if rawEnabled, present := c.GetQuery("enabled"); present {
		switch strings.TrimSpace(rawEnabled) {
		case "":
			// An explicitly empty value is equivalent to omitting the filter.
		case "true":
			value := true
			enabled = &value
		case "false":
			value := false
			enabled = &value
		default:
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "enabled 必须是 true 或 false")
			return
		}
	}
	var groupID *int64
	groupUngrouped := false
	if rawGroupID := strings.TrimSpace(c.Query("group_id")); rawGroupID != "" {
		if strings.EqualFold(rawGroupID, "none") || strings.EqualFold(rawGroupID, "ungrouped") {
			groupUngrouped = true
		} else {
			parsedID, parseErr := strconv.ParseInt(rawGroupID, 10, 64)
			if parseErr != nil || parsedID < 1 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数")
				return
			}
			groupID = &parsedID
		}
	}
	poolEnrollable := false
	if rawPoolEnrollable, present := c.GetQuery("pool_enrollable"); present && strings.TrimSpace(rawPoolEnrollable) != "" {
		parsed, parseErr := strconv.ParseBool(strings.TrimSpace(rawPoolEnrollable))
		if parseErr != nil {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "pool_enrollable 必须是布尔值")
			return
		}
		poolEnrollable = parsed
	}
	page, err := s.adminAPIListAliasPage(c, store.AliasListFilter{
		AccountID:         accountID,
		Enabled:           enabled,
		GroupID:           groupID,
		Ungrouped:         groupUngrouped,
		WithLatestMail:    withLatestMail,
		WithoutLatestMail: withoutLatestMail,
		PoolEnrollable:    poolEnrollable,
		Query:             query,
		Limit:             limit,
		Offset:            offset,
	})
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	aliasDTOs, err := s.adminAPIAliasesFromDomain(page.Items, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"items":      aliasDTOs,
		"summary":    page.Summary,
		"pagination": adminAPIPagination(limit, offset, page.Total),
	})
}

func (s *Server) adminAPIListMailGroups(c *gin.Context) {
	groups, err := s.store.ListMailGroups(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	items := make([]adminAPIMailGroupDTO, 0, len(groups))
	for _, group := range groups {
		items = append(items, adminAPIMailGroupFromDomain(group))
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": items, "groups": items})
}

func (s *Server) adminAPICreateMailGroup(c *gin.Context) {
	var input adminAPIMailGroupRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	group, err := s.store.CreateMailGroup(c.Request.Context(), input.Name)
	if err != nil {
		s.writeAdminAPIMailGroupError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "create", "mail_group", strconv.FormatInt(group.ID, 10), "success", "")
	writeAdminAPIData(c, http.StatusCreated, adminAPIMailGroupFromDomain(group))
}

func (s *Server) adminAPIUpdateMailGroup(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input adminAPIMailGroupRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	group, err := s.store.UpdateMailGroup(c.Request.Context(), id, input.Name)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "GROUP_NOT_FOUND", "邮箱分组不存在")
			return
		}
		s.writeAdminAPIMailGroupError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "update", "mail_group", strconv.FormatInt(id, 10), "success", "")
	writeAdminAPIData(c, http.StatusOK, adminAPIMailGroupFromDomain(group))
}

func (s *Server) adminAPIDeleteMailGroup(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	if err := s.store.DeleteMailGroup(c.Request.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "GROUP_NOT_FOUND", "邮箱分组不存在")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "delete", "mail_group", strconv.FormatInt(id, 10), "success", "")
	c.Status(http.StatusNoContent)
}

func (s *Server) writeAdminAPIMailGroupError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrMailGroupNameRequired):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请填写邮箱分组名称")
	case errors.Is(err, store.ErrMailGroupNameExists):
		writeAdminAPIError(c, http.StatusConflict, "GROUP_EXISTS", "这个邮箱分组已经存在")
	case errors.Is(err, store.ErrMailGroupNameTooLong):
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "邮箱分组名称不能超过 100 个字符")
	default:
		s.writeAdminAPIInternalError(c, err)
	}
}

func parseAdminAPIMailGroupID(input adminAPIOptionalInt64) (*int64, bool) {
	if !input.Present {
		return nil, false
	}
	if input.Null {
		return nil, true
	}
	if input.Value < 1 {
		return nil, false
	}
	value := input.Value
	return &value, true
}

func (s *Server) adminAPIMoveAliasesToGroup(c *gin.Context) {
	var input adminAPIMoveAliasesRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if len(input.AliasIDs) == 0 || len(input.AliasIDs) > domain.MaxEnabledAliasesPerAccount {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请提供要移动的隐私邮箱 ID")
		return
	}
	for _, aliasID := range input.AliasIDs {
		if aliasID < 1 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "隐私邮箱 ID 必须是正整数")
			return
		}
	}
	groupID, valid := parseAdminAPIMailGroupID(input.GroupID)
	if !valid {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数或 null")
		return
	}
	if err := s.store.SetAliasesGroup(c.Request.Context(), input.AliasIDs, groupID); err != nil {
		s.writeAdminAPIMoveGroupError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "move_group", "alias", "batch", "success", strconv.Itoa(len(input.AliasIDs)))
	c.Status(http.StatusNoContent)
}

func (s *Server) adminAPIMoveAliasToGroup(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	var input struct {
		GroupID adminAPIOptionalInt64 `json:"group_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	groupID, valid := parseAdminAPIMailGroupID(input.GroupID)
	if !valid {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "group_id 必须是正整数或 null")
		return
	}
	alias, err := s.store.SetAliasGroup(c.Request.Context(), id, groupID)
	if err != nil {
		s.writeAdminAPIMoveGroupError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "move_group", "alias", strconv.FormatInt(id, 10), "success", "")
	aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if aliasDTO.APIKey != "" || aliasDTO.IMAPPassword != "" || aliasDTO.RefreshToken != "" {
		c.Set(aliasCredentialAuditKey, aliasCredentialAudit{action: "get_credentials", resourceID: strconv.FormatInt(id, 10)})
	}
	writeAdminAPIData(c, http.StatusOK, aliasDTO)
}

func (s *Server) writeAdminAPIMoveGroupError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "隐私邮箱不存在")
	case errors.Is(err, store.ErrMailGroupNotFound):
		writeAdminAPIError(c, http.StatusNotFound, "GROUP_NOT_FOUND", "邮箱分组不存在")
	default:
		s.writeAdminAPIInternalError(c, err)
	}
}

func (s *Server) adminAPIGetAlias(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, aliasDTO)
}
