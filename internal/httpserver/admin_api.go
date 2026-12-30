package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

const (
	adminAPILoginCSRFCookie   = "icloud_api_login_csrf"
	adminAPICSRFHeader        = "X-CSRF-Token"
	adminAPIMaxJSONBytes      = 64 << 10
	adminAPIBatchMaxJSONBytes = 512 << 10
	adminAPIDefaultPageLimit  = 20
	adminAPIMaxPageLimit      = 1000
	adminAPIMaxPageOffset     = 1_000_000
	adminAPIMaxListQueryRunes = 200
)

const legacyAdminAPIBasePath = "/admin/api/v1"

// registerAdminAPIRoutes attaches the JSON admin API to either the
// installation-specific management path or the fixed compatibility path.
// Authentication, request limits, and CSRF checks apply to both entry points.
func (s *Server) registerAdminAPIRoutes(api *gin.RouterGroup) {
	basePath := api.BasePath()
	auth := api.Group("/auth")
	auth.GET("/csrf", s.adminAPILoginCSRF(basePath))
	auth.POST("/login", s.adminAPILoginRequestGate(), s.adminAPILogin(basePath))

	rotationProtected := api.Group("")
	rotationProtected.Use(s.adminAPIAuth(), s.adminAPICSRF(), s.adminAPIResourceAuthorizationWithRepository(s.store))
	rotationProtected.POST("/aliases/rotate-all-credentials", s.adminAPIRotateAllAliasCredentials)

	protected := api.Group("")
	protected.Use(
		s.adminAPIAuth(),
		s.adminAPICSRF(),
		s.adminAPICacheInvalidation(),
		s.adminAPIManualEgress(),
		s.adminAPICredentialAuditAfterPublication(),
		s.adminAPIResourceAuthorizationWithRepository(s.store),
		s.adminAPICredentialPublicationRoutes(),
	)
	s.registerAdminGrantRoutes(protected)
	s.registerAdminSystem(protected)
	s.registerAdminOperators(protected)
	protected.GET("/accounts/roi", s.adminAPIAccountROI)
	protected.GET("/batch-jobs", s.adminAPIListBatchJobs)
	protected.POST("/batch-jobs", s.adminAPICreateBatchJob)
	protected.GET("/batch-jobs/:id", s.adminAPIGetBatchJob)
	protected.POST("/batch-jobs/:id/:action", s.adminAPIGetBatchJob)
	protected.GET("/inbox/unattributed", s.adminAPIListUnattributed)
	protected.GET("/inbox/unattributed/:id/raw", s.adminAPIDownloadUnattributed)
	protected.POST("/inbox/unattributed/:id/assign", s.adminAPIAssignUnattributed)
	protected.DELETE("/inbox/unattributed/:id", s.adminAPIDeleteUnattributed)
	protected.GET("/receivers", s.adminAPIListReceivers)
	protected.POST("/receivers", s.adminAPICreateReceiver)
	protected.PUT("/receivers/:id", s.adminAPIUpdateReceiver)
	protected.DELETE("/receivers/:id", s.adminAPIDeleteReceiver)
	protected.PUT("/accounts/:id/receiver", s.adminAPIBindReceiver)
	s.registerAdminDeviceFirst(protected)
	s.registerAdminDeviceCapabilities(protected)
	s.registerAdminForwarding(protected)
	protected.GET("/auth/session", s.adminAPISession)
	protected.GET("/auth/sessions", s.adminAPIListOwnSessions)
	protected.DELETE("/auth/sessions/:id", s.adminAPIRevokeOwnSession)
	s.registerAdminPoolRoutes(protected.Group("/pool"))
	s.registerPoolClaimableAccountRoutes(protected.Group("/pool"))
	s.registerPoolAliasRetirementRoutes(protected.Group("/pool"))
	protected.POST("/auth/logout", s.adminAPILogout(basePath))
	protected.PUT("/auth/password", s.adminAPIChangePassword(basePath))

	protected.GET("/accounts", s.adminAPIListAccounts)
	protected.GET("/accounts/health-summary", s.adminAPIAccountHealthSummary)
	protected.POST("/accounts", s.adminAPICreateAccount(basePath))
	protected.POST("/accounts/proxy-test", s.adminAPITestAccountProxy)
	protected.POST("/accounts/batch", s.adminAPIBatchCreateAccounts)
	protected.POST("/accounts/batch-delete", s.adminAPIBatchDeleteAccounts)
	protected.GET("/accounts/:id", s.adminAPIGetAccount)
	protected.POST("/accounts/:id/web-session/keepalive", s.adminAPIKeepAliveWebSession)
	protected.GET("/accounts/:id/auto-login", s.adminAPIGetAccountAutoLogin)
	protected.PUT("/accounts/:id/auto-login", s.adminAPIUpdateAccountAutoLogin)
	protected.GET("/accounts/:id/hme-connection", s.adminAPIGetHMEConnection)
	protected.POST("/accounts/:id/hme-connection", s.adminAPIRequestHMEConnection)
	protected.GET("/accounts/:id/icloud-mail/setup", s.adminAPIGetICloudMailSetup)
	protected.POST("/accounts/:id/icloud-mail/activate", s.adminAPIActivateICloudMailSetup)
	protected.POST("/accounts/:id/icloud-mail/activate/verify", s.adminAPIVerifyICloudMailActivation)
	protected.POST("/accounts/:id/icloud-mail/check-availability", s.adminAPICheckICloudMailAvailability)
	protected.POST("/accounts/:id/icloud-mail/create", s.adminAPICreateICloudMailAddress)
	protected.GET("/accounts/:id/hme-forwarding", s.adminAPIGetAccountHMEForwarding)
	protected.POST("/accounts/:id/hme-forwarding", s.adminAPIUpdateAccountHMEForwarding)
	protected.GET("/accounts/:id/apple-native-auth", s.adminAPIGetNativeAuth)
	protected.POST("/accounts/:id/apple-native-auth", s.adminAPIStartNativeAuth)
	protected.POST("/accounts/:id/apple-native-auth/code", s.adminAPIRequestNativeCode)
	protected.POST("/accounts/:id/apple-native-auth/verify", s.adminAPIVerifyNativeCode)
	protected.DELETE("/accounts/:id/apple-native-auth", s.adminAPILogoutNativeAuth)
	protected.GET("/accounts/:id/family", s.adminAPIGetFamily)
	protected.POST("/accounts/:id/family/refresh", s.adminAPIRefreshFamily)
	protected.POST("/accounts/:id/family/create", s.adminAPICreateFamily)
	protected.POST("/accounts/:id/family/share-storage", s.adminAPIShareFamilyStorage)
	protected.POST("/accounts/:id/family/join-storage", s.adminAPIJoinFamilyStorage)
	protected.POST("/accounts/:id/family/leave", s.adminAPILeaveFamily)
	protected.PUT("/accounts/:id/family/storage-source", s.adminAPISetFamilyStorageSource)
	protected.POST("/accounts/:id/family/enable-storage-sharing", s.adminAPIEnableFamilyStorageSharing)
	protected.POST("/accounts/:id/family/join-organizer", s.adminAPIJoinFamilyOrganizer)
	protected.GET("/accounts/:id/family/candidates", s.adminAPIFamilyCandidates)
	protected.POST("/accounts/:id/family/members/add", s.adminAPIAddFamilyMember)
	protected.POST("/accounts/:id/family/members/add/code", s.adminAPIRequestFamilyMemberAddCode)
	protected.POST("/accounts/:id/family/members/add/verify", s.adminAPIVerifyAddFamilyMember)
	protected.POST("/accounts/:id/family/members/remove", s.adminAPIRemoveFamilyMember)
	protected.GET("/accounts/:id/family/invitations", s.adminAPIListFamilyInvitations)
	protected.POST("/accounts/:id/family/invitations", s.adminAPICreateFamilyInvitation)
	protected.POST("/accounts/:id/family/invitations/accept", s.adminAPIAcceptFamilyInvitation)
	s.registerAdminICloudPlus(protected.Group("/accounts/:id/icloud-plus"))
	s.registerAdminAPS(protected.Group("/accounts/:id/apple-aps"))
	s.registerAdminTrustedDevice(protected)
	protected.GET("/family/overview", s.adminAPIListFamilyOverview)
	protected.PUT("/accounts/:id", s.adminAPIUpdateAccount)
	protected.DELETE("/accounts/:id", s.adminAPIDeleteAccount)
	protected.POST("/accounts/:id/sync", s.adminAPISyncAccount)
	protected.PUT("/accounts/:id/mail-transport", s.adminAPISetMailTransport)
	protected.POST("/accounts/:id/apple-auth", s.adminAPIStartAppleAuth)
	protected.POST("/accounts/:id/apple-auth/verify", s.adminAPIVerifyAppleAuth)
	protected.POST("/accounts/:id/apple-auth/code", s.adminAPIRequestAppleCode)
	protected.DELETE("/accounts/:id/apple-auth", s.adminAPIClearAppleAuth)
	protected.PUT("/accounts/:id/aliases/auto-create", s.adminAPISetAliasAutoCreation)
	protected.POST("/accounts/:id/aliases/create-now", s.adminAPICreateAppleAlias)
	protected.POST("/accounts/:id/aliases/creation-job", s.adminAPIStartAliasCreationJob)
	protected.GET("/accounts/:id/aliases/creation-job", s.adminAPIGetAliasCreationJob)
	protected.POST("/accounts/:id/aliases/creation-job/stop", s.adminAPIStopAliasCreationJob)
	protected.GET("/accounts/:id/apple-account-auth", s.adminAPIAccountAuth)
	protected.POST("/accounts/:id/apple-account-auth", s.adminAPIAccountAuth)
	protected.POST("/accounts/:id/apple-account-auth/verify", s.adminAPIAccountAuth)
	protected.POST("/accounts/:id/apple-account-auth/code", s.adminAPIRequestAccountCode)
	protected.DELETE("/accounts/:id/apple-account-auth", s.adminAPIAccountAuth)
	protected.POST("/accounts/:id/aliases", s.adminAPICreateAlias(basePath))
	// Random local aliases are independent from Apple's Hide My Email plan.
	// Keep /batch as a compatibility spelling for early custom-mailbox clients.
	protected.POST("/accounts/:id/aliases/random", s.adminAPICreateRandomAliases(basePath))
	protected.POST("/accounts/:id/aliases/batch", s.adminAPICreateRandomAliases(basePath))
	protected.POST("/accounts/:id/aliases/sync", s.adminAPISyncAppleAliases)

	protected.GET("/groups", s.adminAPIListMailGroups)
	protected.POST("/groups", s.adminAPICreateMailGroup)
	protected.PATCH("/groups/:id", s.adminAPIUpdateMailGroup)
	protected.DELETE("/groups/:id", s.adminAPIDeleteMailGroup)

	protected.GET("/aliases", s.adminAPIListAliases)
	protected.POST("/aliases/export-credentials", s.adminAPIExportAliasCredentials)
	protected.PATCH("/aliases/group", s.adminAPIMoveAliasesToGroup)
	protected.DELETE("/aliases/batch", s.adminAPIDeleteAliases)
	protected.GET("/aliases/batch/jobs/latest", s.adminAPIGetLatestAliasDeletionJob)
	protected.GET("/aliases/batch/jobs/:jobID", s.adminAPIGetAliasDeletionJob)
	protected.GET("/aliases/:id", s.adminAPIGetAlias)
	protected.POST("/aliases/:id/reveal", s.adminAPIRevealAliasCredentials)
	protected.GET("/aliases/:id/messages", s.adminAPIAliasMessages)
	protected.POST("/aliases/:id/messages/sync", s.adminAPISyncAliasMessages)
	protected.POST("/aliases/:id/rotate-key", s.adminAPIRotateAliasKey)
	protected.POST("/aliases/:id/rotate-credentials", s.adminAPIRotateAliasCredentials)
	protected.PATCH("/aliases/:id", s.adminAPIUpdateAlias)
	protected.PATCH("/aliases/:id/group", s.adminAPIMoveAliasToGroup)
	protected.DELETE("/aliases/:id", s.adminAPIDeleteAlias)

	protected.GET("/dashboard/summary", s.adminAPIDashboardSummary)
	protected.POST("/archive/gc", s.adminAPIRunArchiveGC)
	protected.GET("/inbox/lookup", s.adminAPIInboxLookup)
	protected.GET("/inbox/suggest", s.adminAPIInboxSuggest)

	protected.GET("/audit", s.adminAPIListAuditLogs)
	protected.GET("/logs", s.adminAPIListApplicationLogs)
}

func (s *Server) adminAPIManualEgress() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c != nil && c.Request != nil && shouldMarkAdminManualEgress(c.Request) {
			c.Request = c.Request.WithContext(netproxy.WithManualEgress(c.Request.Context()))
		}
		c.Next()
	}
}

func shouldMarkAdminManualEgress(req *http.Request) bool {
	if req == nil {
		return false
	}
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	case http.MethodGet:
		if req.URL == nil {
			return false
		}
		refresh := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("refresh")))
		return refresh == "1" || refresh == "true"
	default:
		return false
	}
}

type adminAPIAdminDTO struct {
	ID                 int64               `json:"id,omitempty"`
	Email              string              `json:"email,omitempty"`
	EmailConfigured    bool                `json:"email_configured"`
	RoleTemplate       string              `json:"role_template,omitempty"`
	PoolClientID       string              `json:"pool_client_id,omitempty"`
	Username           string              `json:"username"`
	Role               string              `json:"role,omitempty"`
	Permissions        []string            `json:"permissions,omitempty"`
	AccountPermissions map[string][]string `json:"account_permissions,omitempty"`
}

type adminAPISessionDTO struct {
	Admin     adminAPIAdminDTO `json:"admin"`
	CSRFToken string           `json:"csrf_token"`
	ExpiresAt string           `json:"expires_at"`
}

type adminAPIAccountDTO struct {
	AccountLocked            bool                     `json:"account_locked"`
	RiskState                string                   `json:"risk_state,omitempty"`
	RiskReasonCode           string                   `json:"risk_reason_code,omitempty"`
	RiskReasonDetail         string                   `json:"risk_reason_detail,omitempty"`
	AccountRole              string                   `json:"account_role"`
	ID                       int64                    `json:"id"`
	Name                     string                   `json:"name"`
	Email                    string                   `json:"email"`
	AppleLoginID             string                   `json:"apple_login_id"`
	ReceiveMode              string                   `json:"receive_mode"`
	ReceiverID               *int64                   `json:"receiver_id"`
	IMAPHost                 string                   `json:"imap_host"`
	IMAPPort                 int                      `json:"imap_port"`
	IMAPUsername             string                   `json:"imap_username"`
	Enabled                  bool                     `json:"enabled"`
	LastSyncStatus           string                   `json:"last_sync_status"`
	LastSyncError            string                   `json:"last_sync_error"`
	LastSyncErrorLog         string                   `json:"last_sync_error_log"`
	LastSyncedAt             *string                  `json:"last_synced_at"`
	CreatedAt                string                   `json:"created_at"`
	UpdatedAt                string                   `json:"updated_at"`
	AliasCount               int                      `json:"alias_count"`
	DisabledAliasCount       int                      `json:"disabled_alias_count,omitempty"`
	MailboxType              string                   `json:"mailbox_type"`
	Provider                 string                   `json:"provider"`
	EmailSuffix              string                   `json:"email_suffix"`
	StorageSource            string                   `json:"storage_source,omitempty"`
	StorageSourceLabel       string                   `json:"storage_source_label,omitempty"`
	StorageSourceLabelEN     string                   `json:"storage_source_label_en,omitempty"`
	CanSwitchStorageSource   bool                     `json:"can_switch_storage_source"`
	MarketCode               string                   `json:"market_code,omitempty"`
	MarketLabel              string                   `json:"market_label,omitempty"`
	Region                   string                   `json:"region,omitempty"`
	RegionLabel              string                   `json:"region_label,omitempty"`
	FamilyMembershipStatus   string                   `json:"family_membership_status,omitempty"`
	FamilyGroupKey           string                   `json:"family_group_key,omitempty"`
	FamilyOrganizerAccountID int64                    `json:"family_organizer_account_id,omitempty"`
	FamilyOrganizerEmail     string                   `json:"family_organizer_email,omitempty"`
	FamilyMembersCount       int                      `json:"family_members_count,omitempty"`
	NativeSessionStatus      string                   `json:"native_session_status,omitempty"`
	NativeAuthenticated      bool                     `json:"native_authenticated"`
	HasSavedPassword         bool                     `json:"has_saved_password"`
	WebKeepalive             *webKeepaliveDTO         `json:"web_keepalive,omitempty"`
	SyncProgress             *adminAPISyncProgressDTO `json:"sync_progress,omitempty"`
	Proxy                    adminAPIProxyDTO         `json:"proxy"`

	HealthBucket        string                        `json:"health_bucket,omitempty"`
	CredentialExpiresAt *string                       `json:"credential_expires_at"`
	CapabilityFocus     *adminAPIAccountCapabilityDTO `json:"capability_focus,omitempty"`

	HMEDirectorySynced   bool    `json:"hme_directory_synced"`
	HMEDirectorySyncedAt *string `json:"hme_directory_synced_at"`
}

type webKeepaliveDTO struct {
	Enabled       bool    `json:"web_keepalive_enabled"`
	Status        string  `json:"web_keepalive_status"`
	ViaDevice     bool    `json:"web_keepalive_via_device"`
	LastKeepalive *string `json:"last_keepalive_at,omitempty"`
	NextKeepalive *string `json:"next_keepalive_at,omitempty"`
}

func (dto *adminAPIAccountDTO) applyRiskSignals(sig store.AccountHealthSignals) {
	dto.RiskState, dto.RiskReasonCode, dto.RiskReasonDetail = sig.RiskState, sig.RiskReasonCode, sig.RiskReasonDetail
	dto.AccountLocked = strings.EqualFold(sig.RiskState, domain.RiskStateFrozenLocked)
	if dto.AccountLocked {
		dto.HealthBucket = "locked"
		dto.NativeAuthenticated = false
		dto.NativeSessionStatus = "locked"
		dto.WebKeepalive = &webKeepaliveDTO{Status: "locked"}
		dto.CredentialExpiresAt = nil
	}
}

func (s *Server) buildWebKeepaliveDTO(ctx context.Context, accountID int64, info hmesync.SessionInfo) webKeepaliveDTO {
	var state store.AccountPageState
	if s.store != nil {
		if risk, err := s.store.GetAccountRiskState(ctx, accountID); err == nil && risk.State == domain.RiskStateFrozenLocked {
			return webKeepaliveDTO{Status: "locked"}
		}
		if acc, err := s.store.GetAccount(ctx, accountID); err == nil && !acc.Enabled {
			return webKeepaliveDTO{Enabled: false, Status: "disabled"}
		}
		native, err := s.store.GetNativeSession(ctx, accountID)
		state.NativeAuthenticated = err == nil && native.Status == "authenticated"
		state.Web, _ = s.store.GetAppleWebSession(ctx, accountID)
	}
	return s.webKeepaliveFromState(info, state)
}

func (s *Server) webKeepaliveFromState(info hmesync.SessionInfo, state store.AccountPageState) webKeepaliveDTO {
	now := s.now()
	status := "disabled"
	if info.Status == hmesync.StatusAuthenticated {
		status = "standby_ready"
		if info.Health == "retry_wait" || info.Health == "degraded" {
			status = "degraded"
		} else if info.Health == "healthy" {
			status = "active"
		}
	}
	format := func(value *time.Time) *string {
		if value == nil || value.IsZero() {
			return nil
		}
		v := value.UTC().Format(time.RFC3339)
		return &v
	}
	viaDevice := state.NativeAuthenticated
	lastKeepalive := info.LastRefreshedAt
	nextKeepalive := info.NextRefreshAt
	// A web-session validation is also a successful keepalive observation.
	// It survives a process restart, unlike the in-memory renewal schedule.
	if web := state.Web; web.Authenticated {
		if web.LastValidatedAt != nil && (lastKeepalive == nil || web.LastValidatedAt.After(*lastKeepalive)) {
			lastKeepalive = web.LastValidatedAt
		}
		if nextKeepalive == nil || (lastKeepalive != nil && !nextKeepalive.After(*lastKeepalive) && web.NextRefreshAt != nil && web.NextRefreshAt.After(*lastKeepalive)) {
			nextKeepalive = web.NextRefreshAt
		}
		if status != "degraded" && (viaDevice || info.Status == hmesync.StatusAuthenticated) && lastKeepalive != nil && lastKeepalive.After(now.Add(-24*time.Hour)) {
			status = "active"
		}
	}
	enabled := info.Status == hmesync.StatusAuthenticated || lastKeepalive != nil
	if enabled && status == "disabled" {
		status = "standby_ready"
	}
	healthy := enabled && (status == "active" || status == "standby_ready") && (viaDevice || info.Status == hmesync.StatusAuthenticated)
	if nextKeepalive != nil && ((!viaDevice && info.Status != hmesync.StatusAuthenticated) || !nextKeepalive.After(now) || (lastKeepalive != nil && !nextKeepalive.After(*lastKeepalive))) {
		nextKeepalive = nil
	}
	if healthy && nextKeepalive == nil && lastKeepalive != nil && !lastKeepalive.IsZero() {
		// Keep the four-minute schedule anchored to the last successful renewal.
		const interval = 4 * time.Minute
		next := lastKeepalive.Add(interval)
		if !next.After(now) {
			next = next.Add((now.Sub(next)/interval + 1) * interval)
		}
		nextKeepalive = &next
	}
	return webKeepaliveDTO{Enabled: enabled, Status: status, ViaDevice: viaDevice, LastKeepalive: format(lastKeepalive), NextKeepalive: format(nextKeepalive)}
}

type adminAPISyncProgressDTO struct {
	Active     bool   `json:"active"`
	Source     string `json:"source"`
	Stage      string `json:"stage"`
	Percentage int    `json:"percentage"`
	StartedAt  string `json:"started_at"`
	UpdatedAt  string `json:"updated_at"`
}

type adminAPIAliasDTO struct {
	SummaryOnly          bool    `json:"summary_only"`
	HasAPIKey            bool    `json:"has_api_key"`
	HasIMAPPassword      bool    `json:"has_imap_password"`
	HasOAuthCredentials  bool    `json:"has_oauth_credentials"`
	HasOTPLink           bool    `json:"has_otp_link"`
	HasInboxShareLink    bool    `json:"has_inbox_share_link"`
	HasLegacyDirectLink  bool    `json:"has_legacy_direct_link"`
	CanRevealCredentials bool    `json:"can_reveal_credentials"`
	ID                   int64   `json:"id"`
	AccountID            int64   `json:"account_id"`
	AccountEmail         string  `json:"account_email"`
	Address              string  `json:"address"`
	Label                string  `json:"label"`
	GroupID              *int64  `json:"group_id"`
	GroupName            string  `json:"group_name"`
	APIKeyPrefix         string  `json:"api_key_prefix"`
	DirectLinkPath       string  `json:"direct_link_path"`
	APIKey               string  `json:"api_key"`
	IMAPPassword         string  `json:"imap_password"`
	ClientID             string  `json:"client_id"`
	RefreshToken         string  `json:"refresh_token"`
	OTPURLPath           string  `json:"otp_url_path"`
	InboxSharePath       string  `json:"inbox_share_path,omitempty"`
	LegacyDirectLink     string  `json:"legacy_direct_link_path,omitempty"`
	CredentialMode       string  `json:"credential_mode,omitempty"`
	CredentialVersion    int64   `json:"credential_version"`
	Enabled              bool    `json:"enabled"`
	ConfiguredEnabled    bool    `json:"configured_enabled"`
	AccountEnabled       bool    `json:"account_enabled"`
	LastSyncStatus       string  `json:"last_sync_status"`
	LastSyncError        string  `json:"last_sync_error"`
	LastSyncErrorLog     string  `json:"last_sync_error_log"`
	LastSyncedAt         *string `json:"last_synced_at"`
	LastAccessedAt       *string `json:"last_accessed_at"`
	LatestReceivedAt     *string `json:"latest_received_at"`
	CreatedAt            string  `json:"created_at"`
	UpdatedAt            string  `json:"updated_at"`
	LastActivityAt       *string `json:"last_activity_at"`
	DirectorySyncedAt    *string `json:"directory_synced_at"`
	SyncTimeScope        string  `json:"sync_time_scope"`
	InPool               bool    `json:"in_pool"`
	PoolState            string  `json:"pool_state,omitempty"`
	PoolStatusLabel      string  `json:"pool_status_label,omitempty"`
	PoolStatusLabelEN    string  `json:"pool_status_label_en,omitempty"`

	AccountReceiveMode string `json:"account_receive_mode"`
	AccountReceiverID  *int64 `json:"account_receiver_id"`
}

type adminAPIAuditLogDTO struct {
	IP            string `json:"ip"`
	Reason        string `json:"reason"`
	IsProbe       bool   `json:"is_probe"`
	AdminID       *int64 `json:"admin_id"`
	Detail        string `json:"detail"`
	ID            int64  `json:"id"`
	Username      string `json:"username"`
	Action        string `json:"action"`
	ActionLabel   string `json:"action_label"`
	ActionLabelEN string `json:"action_label_en"`
	ResourceType  string `json:"resource_type"`
	ResourceID    string `json:"resource_id"`
	Result        string `json:"result"`
	RequestID     string `json:"request_id"`
	CreatedAt     string `json:"created_at"`
}

type adminAPIAccountDetailDTO struct {
	AliasSummary  store.AliasCountSummary            `json:"alias_summary"`
	MailTransport string                             `json:"mail_transport"`
	Account       adminAPIAccountDTO                 `json:"account"`
	Aliases       []adminAPIAliasDTO                 `json:"aliases"`
	Pagination    gin.H                              `json:"pagination"`
	AppleSession  *adminAPIAppleSessionDTO           `json:"apple_session"`
	AutoCreation  *adminAPIAutoCreationDTO           `json:"auto_creation"`
	Warmup        *domain.AccountWarmupStatus        `json:"warmup,omitempty"`
	EgressProfile *domain.ProxyEgressProfile         `json:"egress_profile,omitempty"`
	FamilyObserve *applefamily.FamilyRiskObservation `json:"family_observe,omitempty"`
	SyncPending   bool                               `json:"sync_pending,omitempty"`
}

type adminAPIAutoCreationDTO struct {
	Enabled            bool     `json:"enabled"`
	Status             string   `json:"status"`
	PlannedAt          *string  `json:"planned_at"`
	PlannedTimes       []string `json:"planned_times"`
	NextRunAt          *string  `json:"next_run_at"`
	LastAttemptedAt    *string  `json:"last_attempted_at"`
	LastCreatedAt      *string  `json:"last_created_at"`
	LastAliasAddress   string   `json:"last_alias_address"`
	RecentCreatedCount int      `json:"recent_created_count"`
	RecentCreatedSince string   `json:"recent_created_since"`
	TodayCreatedCount  int      `json:"today_created_count"`
	TodayCreatedSince  string   `json:"today_created_since"`
	LastError          string   `json:"last_error"`
	PendingKeyCount    int      `json:"pending_key_count"`
	HourlyLimit        int      `json:"hourly_limit,omitempty"`
	DailyLimit         int      `json:"daily_limit,omitempty"`
	AccountHourlyLimit int      `json:"account_hourly_limit,omitempty"`
	WebHourlyLimit     int      `json:"web_hourly_limit,omitempty"`
	MinIntervalSeconds int      `json:"min_interval_seconds,omitempty"`
	PolicyTier         string   `json:"policy_tier,omitempty"`
	PolicyReason       string   `json:"policy_reason,omitempty"`
	PolicyRecoverAt    *string  `json:"policy_recover_at,omitempty"`
}

type adminAPIAutoCreationRequest struct {
	Enabled *bool `json:"enabled"`
}

type adminAPIMailGroupDTO struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	AliasCount int    `json:"alias_count"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

type adminAPIMailGroupRequest struct {
	Name string `json:"name"`
}

type adminAPIOptionalInt64 struct {
	Value   int64
	Present bool
	Null    bool
}

func (v *adminAPIOptionalInt64) UnmarshalJSON(data []byte) error {
	*v = adminAPIOptionalInt64{Present: true}
	if strings.TrimSpace(string(data)) == "null" {
		v.Null = true
		return nil
	}
	return json.Unmarshal(data, &v.Value)
}

type adminAPIMoveAliasesRequest struct {
	AliasIDs []int64               `json:"alias_ids"`
	GroupID  adminAPIOptionalInt64 `json:"group_id"`
}

type adminAPIOneTimeKeyDTO struct {
	Alias  adminAPIAliasDTO `json:"alias"`
	APIKey string           `json:"api_key"`
}

var (
	errAutoCreationUnavailable     = errors.New("automatic alias creation service is unavailable")
	errAutoCreationAccountDisabled = errors.New("primary account is disabled")
	errAutoCreationCustomMailbox   = errors.New("custom mailbox does not support Apple auto creation")
)

type adminAPILoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type adminAPIPasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	ConfirmPassword string `json:"confirm_password"`
}

// These optional fields retain the distinction between an omitted JSON member
// and an explicitly supplied null; pointers alone map both forms to nil.
type adminAPIOptionalString struct {
	Value   string
	Present bool
	Null    bool
}

func (v *adminAPIOptionalString) UnmarshalJSON(data []byte) error {
	*v = adminAPIOptionalString{Present: true}
	if strings.TrimSpace(string(data)) == "null" {
		v.Null = true
		return nil
	}
	return json.Unmarshal(data, &v.Value)
}

type adminAPIOptionalInt struct {
	Value   int
	Present bool
	Null    bool
}

func (v *adminAPIOptionalInt) UnmarshalJSON(data []byte) error {
	*v = adminAPIOptionalInt{Present: true}
	if strings.TrimSpace(string(data)) == "null" {
		v.Null = true
		return nil
	}
	return json.Unmarshal(data, &v.Value)
}

func adminAPIIMAPEndpointInput(host adminAPIOptionalString, port adminAPIOptionalInt) (*string, *int, string) {
	if host.Null {
		return nil, nil, "IMAP 主机不能为 null"
	}
	if port.Null {
		return nil, nil, "IMAP 端口不能为 null"
	}
	var hostValue *string
	if host.Present {
		hostValue = &host.Value
	}
	var portValue *int
	if port.Present {
		portValue = &port.Value
	}
	return hostValue, portValue, ""
}

type adminAPICreateAccountRequest struct {
	AccountRole  adminAPIOptionalString  `json:"account_role"`
	AppleLoginID adminAPIOptionalString  `json:"apple_login_id"`
	ReceiveMode  adminAPIOptionalString  `json:"receive_mode"`
	AutoLogin    *adminAPIAutoLoginInput `json:"auto_login"`
	Proxy        *adminAPIProxyInput     `json:"proxy"`
	Name         string                  `json:"name"`
	Email        string                  `json:"email"`
	IMAPUsername string                  `json:"imap_username"`
	IMAPPassword string                  `json:"imap_password"`
	IMAPHost     adminAPIOptionalString  `json:"imap_host"`
	IMAPPort     adminAPIOptionalInt     `json:"imap_port"`
	MailboxType  adminAPIOptionalString  `json:"mailbox_type"`
	AccountType  adminAPIOptionalString  `json:"account_type"`
	Provider     adminAPIOptionalString  `json:"provider"`
	EmailSuffix  adminAPIOptionalString  `json:"email_suffix"`
	CustomEmail  adminAPIOptionalString  `json:"custom_email"`
}

type adminAPIUpdateAccountRequest struct {
	AccountRole  adminAPIOptionalString  `json:"account_role"`
	AppleLoginID adminAPIOptionalString  `json:"apple_login_id"`
	ReceiveMode  adminAPIOptionalString  `json:"receive_mode"`
	AutoLogin    *adminAPIAutoLoginInput `json:"auto_login"`
	Proxy        *adminAPIProxyInput     `json:"proxy"`
	Name         string                  `json:"name"`
	Email        string                  `json:"email"`
	IMAPUsername string                  `json:"imap_username"`
	IMAPPassword string                  `json:"imap_password"`
	IMAPHost     adminAPIOptionalString  `json:"imap_host"`
	IMAPPort     adminAPIOptionalInt     `json:"imap_port"`
	Enabled      *bool                   `json:"enabled"`
	MailboxType  adminAPIOptionalString  `json:"mailbox_type"`
	AccountType  adminAPIOptionalString  `json:"account_type"`
	Provider     adminAPIOptionalString  `json:"provider"`
	EmailSuffix  adminAPIOptionalString  `json:"email_suffix"`
	CustomEmail  adminAPIOptionalString  `json:"custom_email"`
}

type adminAPICreateAliasRequest struct {
	Address string                `json:"address"`
	Label   string                `json:"label"`
	GroupID adminAPIOptionalInt64 `json:"group_id"`
}

type adminAPIUpdateAliasRequest struct {
	Enabled *bool                 `json:"enabled"`
	GroupID adminAPIOptionalInt64 `json:"group_id"`
	Label   *string               `json:"label"`
	Note    *string               `json:"note"`
}

type adminAPIRotateAllCredentialsRequest struct {
	Confirmation    string `json:"confirmation"`
	CurrentPassword string `json:"current_password"`
}

func adminAPISessionFromDomain(session domain.Session) adminAPISessionDTO {
	return adminAPISessionDTO{
		Admin: adminAPIAdminDTO{
			Username:    session.Username,
			Role:        "super_admin",
			Permissions: []string{"*"},
		},
		CSRFToken: session.CSRF,
		ExpiresAt: session.ExpiresAt.UTC().Format(time.RFC3339),
	}
}

func (s *Server) buildAdminAPISessionDTO(ctx context.Context, session domain.Session) (adminAPISessionDTO, error) {
	dto := adminAPISessionFromDomain(session)
	if s == nil || s.store == nil || session.AdminID <= 0 {
		return dto, nil
	}
	snapshot, err := loadAdminGrantSnapshot(ctx, s.store, session.AdminID)
	if err != nil {
		return adminAPISessionDTO{}, err
	}
	admin, err := s.store.GetAdminByID(ctx, session.AdminID)
	if err != nil {
		return adminAPISessionDTO{}, err
	}
	dto.Admin.ID, dto.Admin.RoleTemplate, dto.Admin.PoolClientID = admin.ID, admin.RoleTemplate, admin.PoolClientID
	if email, err := s.store.AdminEmail(ctx, admin.ID); err == nil {
		dto.Admin.Email, dto.Admin.EmailConfigured = email, strings.TrimSpace(email) != ""
	} else {
		return adminAPISessionDTO{}, err
	}
	if snapshot == nil || !snapshot.configured {
		return dto, nil
	}
	dto.Admin.Role = "scoped_admin"
	globalPerms := make([]string, 0, len(snapshot.permissions[0]))
	for perm, allowed := range snapshot.permissions[0] {
		if allowed {
			globalPerms = append(globalPerms, perm)
		}
	}
	sort.Strings(globalPerms)
	dto.Admin.Permissions = globalPerms
	acctPerms := make(map[string][]string)
	for accountID, set := range snapshot.permissions {
		if accountID <= 0 {
			continue
		}
		list := make([]string, 0, len(set))
		for perm, allowed := range set {
			if allowed {
				list = append(list, perm)
			}
		}
		sort.Strings(list)
		acctPerms[strconv.FormatInt(accountID, 10)] = list
	}
	if len(acctPerms) > 0 {
		dto.Admin.AccountPermissions = acctPerms
	}
	return dto, nil
}

func adminAPIAccountFromDomain(account domain.Account) adminAPIAccountDTO {
	return adminAPIAccountDTO{
		ID:                 account.ID,
		Name:               account.Name,
		Email:              account.Email,
		AppleLoginID:       account.AppleLoginID,
		ReceiveMode:        domain.NormalizeReceiveMode(account.ReceiveMode),
		AccountRole:        domain.NormalizeAccountRole(account.AccountRole),
		ReceiverID:         account.ReceiverID,
		IMAPHost:           account.IMAPHost,
		IMAPPort:           account.IMAPPort,
		IMAPUsername:       account.IMAPUsername,
		Enabled:            account.Enabled,
		LastSyncStatus:     account.LastSyncStatus,
		LastSyncError:      adminAPISyncErrorSummary(account.LastSyncError),
		LastSyncErrorLog:   account.LastSyncError,
		LastSyncedAt:       adminAPIOptionalTime(account.LastSyncedAt),
		CreatedAt:          adminAPITime(account.CreatedAt),
		UpdatedAt:          adminAPITime(account.UpdatedAt),
		AliasCount:         account.AliasCount,
		DisabledAliasCount: account.DisabledAliasCount,
		MailboxType:        domain.NormalizeMailboxType(account.MailboxType),
		Provider:           domain.NormalizeMailboxType(account.MailboxType),
		EmailSuffix:        account.EmailSuffix,
		Proxy:              adminAPIAccountProxyFromDomain(account),

		HMEDirectorySynced:   account.HMEDirectorySynced,
		HMEDirectorySyncedAt: adminAPIOptionalTime(account.HMEDirectorySyncedAt),
	}
}

func adminAPIMailGroupFromDomain(group domain.MailGroup) adminAPIMailGroupDTO {
	return adminAPIMailGroupDTO{
		ID:         group.ID,
		Name:       group.Name,
		AliasCount: group.AliasCount,
		CreatedAt:  adminAPITime(group.CreatedAt),
		UpdatedAt:  adminAPITime(group.UpdatedAt),
	}
}

func safeHMESessionInfo(ctx context.Context, raw any, accountID int64) (info hmesync.SessionInfo, ok bool) {
	service, hasMethod := raw.(interface {
		GetSession(context.Context, int64) (hmesync.SessionInfo, error)
	})
	if !hasMethod || service == nil {
		return hmesync.SessionInfo{}, false
	}
	defer func() {
		if recover() != nil {
			info, ok = hmesync.SessionInfo{}, false
		}
	}()
	got, err := service.GetSession(ctx, accountID)
	if err != nil {
		return hmesync.SessionInfo{}, false
	}
	return got, true
}

func (s *Server) adminAPIAccountFromDomain(account domain.Account) adminAPIAccountDTO {
	ctx := context.Background()
	dto := s.adminAPIAccountMetadata(ctx, account)
	if s.store != nil && s.cipher != nil && account.Enabled && effectiveMailboxType(account.MailboxType) != domain.MailboxTypeCustom {
		if cfg, err := s.store.GetAccountAutoLoginConfig(ctx, account.ID); err == nil && cfg.Revision >= 1 {
			dto.HasSavedPassword = s.hasSavedPasswordFromCiphertext(account, cfg.CredentialsCiphertext)
		}
	}
	if !account.Enabled {
		v := webKeepaliveDTO{Enabled: false, Status: "disabled"}
		dto.WebKeepalive = &v
		return dto
	}
	info, ok := safeWebKeepaliveSessionInfo(ctx, s.hmeSyncSnapshot(), account.ID)
	if s.store != nil {
		if persisted, err := s.summaryWebKeepaliveSessionInfo(ctx, account.ID); err == nil {
			info, ok = mergeWebKeepaliveSessionInfo(info, ok, persisted, true)
		}
	}
	if ok {
		v := s.buildWebKeepaliveDTO(ctx, account.ID, info)
		dto.WebKeepalive = &v
	}
	return dto
}

func (s *Server) adminAPIAccountMetadata(ctx context.Context, account domain.Account) adminAPIAccountDTO {
	var snapshot domain.FamilySnapshot
	if s.store != nil {
		snapshot, _ = s.store.GetFamilySnapshot(ctx, account.ID)
	}
	return s.accountMetadataFromSnapshot(account, snapshot)
}

func applyAccountFamilyStorage(dto *adminAPIAccountDTO, snapshot domain.FamilySnapshot) {
	if snapshot.Organizer {
		dto.StorageSource, dto.StorageSourceLabel, dto.StorageSourceLabelEN = "family_shared", "家庭共享订阅", "Family shared storage"
	} else if snapshot.Member {
		dto.StorageSource = snapshot.StorageSource
		if dto.StorageSource == "family_shared" {
			dto.StorageSourceLabel, dto.StorageSourceLabelEN = "家庭共享订阅", "Family shared storage"
		} else {
			dto.StorageSource, dto.StorageSourceLabel, dto.StorageSourceLabelEN = "personal_free", "个人免费空间", "Personal free storage"
		}
		dto.CanSwitchStorageSource = !snapshot.Organizer
	}

}
func (s *Server) accountMetadataFromSnapshot(account domain.Account, snapshot domain.FamilySnapshot) adminAPIAccountDTO {
	dto := adminAPIAccountFromDomain(account)
	applyAccountFamilyStorage(&dto, snapshot)
	if s.syncProgress == nil {
		return dto
	}
	progress, active := s.syncProgress(account.ID)
	if !active {
		return dto
	}
	dto.SyncProgress = &adminAPISyncProgressDTO{
		Active:     true,
		Source:     string(progress.Trigger),
		Stage:      string(progress.Phase),
		Percentage: progress.Percent,
		StartedAt:  adminAPITime(progress.StartedAt),
		UpdatedAt:  adminAPITime(progress.UpdatedAt),
	}
	return dto
}

func applyAccountTreeMetaToDTO(dto *adminAPIAccountDTO, meta applefamily.AccountTreeMeta) {
	if dto == nil {
		return
	}
	dto.MarketCode = meta.MarketCode
	dto.MarketLabel = meta.MarketLabel
	dto.Region = meta.Region
	dto.RegionLabel = meta.RegionLabel
	dto.FamilyMembershipStatus = meta.FamilyMembershipStatus
	dto.FamilyGroupKey = meta.FamilyGroupKey
	dto.FamilyOrganizerAccountID = meta.FamilyOrganizerAccountID
	dto.FamilyOrganizerEmail = meta.FamilyOrganizerEmail
	dto.FamilyMembersCount = meta.FamilyMembersCount
}
