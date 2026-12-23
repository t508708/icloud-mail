package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

func adminAPIAliasSummaryRequested(c *gin.Context) bool {
	return c != nil && c.Request != nil && c.Request.Method == http.MethodGet && c.Query("view") == "summary"
}

func adminAPIAliasCredentialAvailability(dto *adminAPIAliasDTO, alias domain.Alias) {
	usable := !adminAPIAliasConfirmationPending(alias)
	v2 := usable && alias.CredentialMode == domain.AliasCredentialModeV2 && alias.CredentialCiphertext != ""
	linked := usable && len(alias.APIKeyHash) > 0
	dto.HasAPIKey = v2 && len(alias.APIKeyHash) > 0
	dto.HasIMAPPassword = v2 && len(alias.IMAPPasswordHash) > 0
	dto.HasOAuthCredentials = v2 && alias.OAuthClientID != "" && len(alias.RefreshTokenHash) > 0
	dto.HasOTPLink = linked
	dto.HasInboxShareLink = linked && v2
	dto.HasLegacyDirectLink = linked
}

// Apply after resolving the registered route policy. Summary reads require
// account visibility; credential publication requires both permissions.
func adminAPIAliasCredentialPolicy(c *gin.Context, policy adminResourcePolicy) adminResourcePolicy {
	route := c.FullPath()
	if index := strings.LastIndex(route, "/api/v1"); index >= 0 {
		route = route[index+len("/api/v1"):]
	}
	if adminAPIAliasSummaryRequested(c) {
		switch route {
		case "/aliases":
			return adminResourcePolicy{permissions: []string{adminPermissionView}, aggregate: true}
		case "/accounts/:id":
			return adminResourcePolicy{permissions: []string{adminPermissionView}, account: true}
		}
	}
	if c.Request.Method == http.MethodPost {
		switch route {
		case "/aliases/:id/reveal":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}, alias: true}
		case "/aliases/export-credentials":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}, aggregate: true}
		}
	}
	return policy
}

func (s *Server) adminAPIAliasSummary(c *gin.Context, alias domain.Alias) (adminAPIAliasDTO, error) {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		return adminAPIAliasDTO{}, err
	}
	receiveMode := domain.NormalizeReceiveMode(alias.AccountReceiveMode)
	if receiveMode == "" {
		receiveMode = domain.ReceiveModeIMAP
	}
	usable := !adminAPIAliasConfirmationPending(alias)
	v2 := usable && alias.CredentialMode == domain.AliasCredentialModeV2 && alias.CredentialCiphertext != ""
	linked := usable && len(alias.APIKeyHash) > 0
	return adminAPIAliasDTO{
		SummaryOnly: true, HasAPIKey: v2 && len(alias.APIKeyHash) > 0,
		HasIMAPPassword:     v2 && len(alias.IMAPPasswordHash) > 0,
		HasOAuthCredentials: v2 && alias.OAuthClientID != "" && len(alias.RefreshTokenHash) > 0,
		HasOTPLink:          linked, HasInboxShareLink: linked && v2, HasLegacyDirectLink: linked,
		CanRevealCredentials: grants.allows(alias.AccountID, adminPermissionManageKeys),
		ID:                   alias.ID, AccountID: alias.AccountID, AccountEmail: alias.AccountEmail,
		Address: alias.Address, Label: alias.Label, GroupID: alias.GroupID, GroupName: alias.GroupName,
		CredentialMode: alias.CredentialMode, CredentialVersion: alias.CredentialVersion,
		Enabled: alias.Enabled && !alias.AccountDisabled, ConfiguredEnabled: alias.Enabled, AccountEnabled: !alias.AccountDisabled,
		LastSyncStatus: alias.LastSyncStatus, LastSyncError: adminAPISyncErrorSummary(alias.LastSyncError),
		LastSyncedAt: adminAPIOptionalTime(alias.LastSyncedAt), LastAccessedAt: adminAPIOptionalTime(alias.LastAccessedAt),
		LatestReceivedAt: adminAPIOptionalTime(alias.LatestReceivedAt),
		CreatedAt:        adminAPITime(alias.CreatedAt), UpdatedAt: adminAPITime(alias.UpdatedAt),
		AccountReceiveMode: receiveMode, AccountReceiverID: alias.AccountReceiverID,
	}, nil
}

// Summary pages use persisted session metadata so loading an account does not
// ask the Apple service to decrypt its session envelope.
func (s *Server) adminAPIAppleSessionSummary(ctx context.Context, accountID int64) (*adminAPIAppleSessionDTO, error) {
	info, err := s.summaryWebKeepaliveSessionInfo(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return adminAPIAppleSessionFromInfoAt(info, s.now()), nil
}

func (s *Server) summaryWebKeepaliveSessionInfo(ctx context.Context, accountID int64) (hmesync.SessionInfo, error) {
	if s.store == nil {
		return hmesync.SessionInfo{Status: hmesync.StatusLoginRequired, Health: "login_required"}, nil
	}
	web, err := s.store.GetAppleWebSession(ctx, accountID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return hmesync.SessionInfo{}, err
	}
	account, err := s.store.GetAppleAccountSession(ctx, accountID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return hmesync.SessionInfo{}, err
	}
	return persistedKeepalive(web, account), nil
}

func persistedKeepalive(webRecord, accountRecord domain.AppleWebSession) hmesync.SessionInfo {
	read := func(record domain.AppleWebSession) (hmesync.SessionInfo, bool) {
		info := hmesync.SessionInfo{
			Status: hmesync.StatusExpired, AppleID: record.AppleID, Region: record.Region,
			AuthenticatedAt: record.LastValidatedAt, LastRefreshedAt: record.LastValidatedAt,
			Health: record.RefreshState, NextRefreshAt: record.NextRefreshAt,
		}
		if record.Authenticated && record.RefreshState != "login_required" && record.RefreshState != "decrypt_error" {
			info.Status = hmesync.StatusAuthenticated
			if info.Health == "" {
				info.Health = "healthy"
			}
		}
		return info, record.AccountID > 0
	}
	web, webOK := read(webRecord)
	account, accountOK := read(accountRecord)
	info, ok := mergeWebKeepaliveSessionInfo(web, webOK, account, accountOK)
	if !ok {
		info.Status, info.Health = hmesync.StatusLoginRequired, "login_required"
	}
	return info
}

func (s *Server) adminAPIListAliasPage(c *gin.Context, filter store.AliasListFilter) (store.AliasPage, error) {
	return s.adminAPIListAliasPageWithPermissions(c, filter, adminPermissionView)
}

func (s *Server) adminAPIListAliasPageWithPermissions(c *gin.Context, filter store.AliasListFilter, permissions ...string) (store.AliasPage, error) {
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		return store.AliasPage{}, err
	}
	allowed := func(accountID int64) bool {
		for _, permission := range permissions {
			if !grants.allows(accountID, permission) {
				return false
			}
		}
		return true
	}
	if allowed(0) {
		return s.store.ListAliasesPage(c.Request.Context(), filter)
	}
	accounts, err := s.store.ListAccounts(c.Request.Context())
	if err != nil {
		return store.AliasPage{}, err
	}
	filter.AccountIDs = make([]int64, 0)
	for _, account := range accounts {
		if allowed(account.ID) {
			filter.AccountIDs = append(filter.AccountIDs, account.ID)
		}
	}
	return s.store.ListAliasesPage(c.Request.Context(), filter)
}

func (s *Server) adminAPIRevealAliasCredentials(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if !s.adminAPIRequireAliasCredentials(c, alias) {
		return
	}
	dto, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	c.Set(aliasCredentialAuditKey, aliasCredentialAudit{action: "reveal_credentials", resourceID: strconv.FormatInt(id, 10)})
	writeAdminAPIData(c, http.StatusOK, dto)
}

func (s *Server) adminAPIRequireAliasCredentials(c *gin.Context, alias domain.Alias) bool {
	return s.adminAPIRequireAccountPermission(c, alias.AccountID, adminPermissionView) &&
		s.adminAPIRequireAccountPermission(c, alias.AccountID, adminPermissionManageKeys)
}

func (s *Server) adminAPIRequireCredentialExportAccess(c *gin.Context, accountID *int64) bool {
	if accountID != nil {
		return s.adminAPIRequireAccountPermission(c, *accountID, adminPermissionView) &&
			s.adminAPIRequireAccountPermission(c, *accountID, adminPermissionManageKeys)
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	if grants.allows(0, adminPermissionView) && grants.allows(0, adminPermissionManageKeys) {
		return true
	}
	accounts, err := s.store.ListAccounts(c.Request.Context())
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return false
	}
	for _, account := range accounts {
		if grants.allows(account.ID, adminPermissionView) && grants.allows(account.ID, adminPermissionManageKeys) {
			return true
		}
	}
	s.adminAPIDenyResourcePermission(c, 0, adminPermissionView+"|"+adminPermissionManageKeys)
	return false
}

type adminAPIAliasExportRequest struct {
	IDs               []int64         `json:"ids"`
	AccountID         *int64          `json:"account_id"`
	GroupID           json.RawMessage `json:"group_id"`
	Enabled           *bool           `json:"enabled"`
	Query             string          `json:"query"`
	WithLatestMail    bool            `json:"with_latest_mail"`
	WithoutLatestMail bool            `json:"without_latest_mail"`
	Limit             *int            `json:"limit"`
	Offset            *int            `json:"offset"`
}

func (input adminAPIAliasExportRequest) filter() (store.AliasListFilter, error) {
	filter := store.AliasListFilter{
		OnlyEnabledAccounts: true, AccountID: input.AccountID, Enabled: input.Enabled,
		Query: strings.TrimSpace(input.Query), WithLatestMail: input.WithLatestMail, WithoutLatestMail: input.WithoutLatestMail,
		Limit: adminAPIDefaultPageLimit,
	}
	if input.Limit != nil {
		filter.Limit = *input.Limit
	}
	if input.Offset != nil {
		filter.Offset = *input.Offset
	}
	if filter.Limit < 1 || filter.Limit > adminAPIMaxPageLimit || filter.Offset < 0 || filter.Offset > adminAPIMaxPageOffset {
		return filter, errors.New("limit 必须在 1 到 1000 之间，offset 必须在 0 到 1000000 之间")
	}
	if filter.AccountID != nil && *filter.AccountID < 1 {
		return filter, errors.New("account_id 必须是正整数")
	}
	if len([]rune(filter.Query)) > adminAPIMaxListQueryRunes {
		return filter, errors.New("query 长度超过 200 个字符")
	}
	if filter.WithLatestMail && filter.WithoutLatestMail {
		return filter, errors.New("with_latest_mail 和 without_latest_mail 不可同时为 true")
	}
	if len(input.GroupID) > 0 && string(input.GroupID) != "null" {
		group := strings.TrimSpace(string(input.GroupID))
		if strings.HasPrefix(group, `"`) {
			if err := json.Unmarshal(input.GroupID, &group); err != nil {
				return filter, errors.New("group_id 格式无效")
			}
			group = strings.TrimSpace(group)
		}
		if strings.EqualFold(group, "none") || strings.EqualFold(group, "ungrouped") {
			filter.Ungrouped = true
		} else if group != "" {
			id, err := strconv.ParseInt(group, 10, 64)
			if err != nil || id < 1 {
				return filter, errors.New("group_id 必须是正整数或 none")
			}
			filter.GroupID = &id
		}
	}
	return filter, nil
}

func (s *Server) adminAPIExportAliasCredentials(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input adminAPIAliasExportRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	filter, err := input.filter()
	if err != nil {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", err.Error())
		return
	}
	var page store.AliasPage
	var uniqueIDs []int64
	if input.IDs != nil {
		if len(input.IDs) == 0 || len(input.IDs) > 2000 {
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "ids 必须包含 1 到 2000 个邮箱 ID")
			return
		}
		uniqueIDs = make([]int64, 0, len(input.IDs))
		seen := make(map[int64]bool, len(input.IDs))
		for _, id := range input.IDs {
			if id < 1 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "ids 必须为正整数")
				return
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	} else {
		if !s.adminAPIRequireCredentialExportAccess(c, filter.AccountID) {
			return
		}
	}
	if !s.allowCredentialExportRequest(c, input.IDs != nil || filter.Offset == 0) {
		return
	}
	if input.IDs != nil {
		page.Items = make([]domain.Alias, 0, len(uniqueIDs))
		for _, id := range uniqueIDs {
			alias, err := s.store.GetAlias(c.Request.Context(), id)
			if err != nil {
				s.writeAdminAPIStoreReadError(c, err)
				return
			}
			page.Items = append(page.Items, alias)
		}
		page.Total = len(page.Items)
	} else {
		page, err = s.adminAPIListAliasPageWithPermissions(c, filter, adminPermissionView, adminPermissionManageKeys)
		if err != nil {
			s.writeAdminAPIInternalError(c, err)
			return
		}
	}
	for _, alias := range page.Items {
		if !s.adminAPIRequireAliasCredentials(c, alias) {
			return
		}
	}
	items, err := s.adminAPIAliasesFromDomain(page.Items, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	c.Set(aliasCredentialAuditKey, aliasCredentialAudit{action: "export_credentials", resourceID: "batch", detail: fmt.Sprintf("count=%d", len(items))})
	hasMore := input.IDs == nil && filter.Offset+len(items) < page.Total
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"items": items, "total": page.Total, "has_more": hasMore,
		"pagination": adminAPIPagination(filter.Limit, filter.Offset, page.Total),
	})
}

func (s *Server) allowCredentialExportRequest(c *gin.Context, isLogicalStart bool) bool {
	actor := mustSession(c)
	key := strconv.FormatInt(actor.AdminID, 10) + "|" + c.ClientIP()
	if isLogicalStart {
		if s.credentialExportLimiter != nil && !s.credentialExportLimiter.Allow(key) {
			s.audit(c, &actor.AdminID, actor.Username, "export_credentials", "alias", "batch", "failed", "rate_limited")
			writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "凭据导出过于频繁，请稍后再试")
			return false
		}
		return true
	}
	if s.credentialExportPageLimiter != nil && !s.credentialExportPageLimiter.Allow(key) {
		s.audit(c, &actor.AdminID, actor.Username, "export_credentials", "alias", "batch", "failed", "rate_limited")
		writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "凭据导出分页请求过于频繁，请稍后再试")
		return false
	}
	return true
}

const aliasCredentialAuditKey = "alias_credential_publication_audit"

type aliasCredentialAudit struct {
	action     string
	resourceID string
	detail     string
}

// This middleware wraps the credential response publisher. A prepared DTO
// earns a success entry only after its response has been written and flushed.
func (s *Server) adminAPICredentialAuditAfterPublication() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Validate alias list options before the credential publisher buffers a response.
		if c.Request.Method == http.MethodGet && strings.HasSuffix(c.FullPath(), "/api/v1/aliases") {
			if _, ok := adminListSort(c, "aliases"); !ok {
				c.Abort()
				return
			}
		}
		c.Next()
		value, queued := c.Get(aliasCredentialAuditKey)
		if !queued {
			return
		}
		permitValue, acquired := c.Get(publicationPermitKey)
		if !acquired || !permitValue.(*publicationPermit).writeFinished {
			return
		}
		entry := value.(aliasCredentialAudit)
		session := mustSession(c)
		s.audit(c, &session.AdminID, session.Username, entry.action, "alias", entry.resourceID, "success", entry.detail)
	}
}
