package httpserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var accountHealthBuckets = []string{"healthy", "expiring", "throttled", "auth_invalid", "disabled"}

func (s *Server) markExplicitManagementDemand(accountID int64) {
	if s == nil || accountID < 1 {
		return
	}
	if tracker, ok := s.hmeSyncSnapshot().(interface{ MarkExplicitManagementDemand(int64) }); ok {
		tracker.MarkExplicitManagementDemand(accountID)
	}
}

func (s *Server) hasExplicitManagementDemand(accountID int64) bool {
	if s == nil || accountID < 1 {
		return false
	}
	if tracker, ok := s.hmeSyncSnapshot().(interface{ HasExplicitManagementDemand(int64) bool }); ok {
		return tracker.HasExplicitManagementDemand(accountID)
	}
	return false
}

func (s *Server) isSilentOnDemandAccountWebBase(account domain.Account, signals store.AccountHealthSignals) bool {
	if s == nil || !account.Enabled || domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		return false
	}
	if signals.NativeStatus == "authenticated" {
		return false
	}
	if signals.AliasCreationScheduleEnabled || !signals.AutoLoginEnabled || signals.AutoLoginNeedsAction {
		return false
	}
	if strings.TrimSpace(signals.AutoLoginCredentialsCiphertext) == "" || s.cipher == nil {
		return false
	}
	if s.hasExplicitManagementDemand(account.ID) {
		return false
	}
	creds, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, account.LoginID(), signals.AutoLoginCredentialsCiphertext)
	if err != nil {
		creds, err = s.cipher.DecryptAccountAutoLogin(account.LoginID(), signals.AutoLoginCredentialsCiphertext)
		if err != nil {
			return false
		}
	}
	defer func() { creds = secure.AccountAutoLoginCredentials{} }()
	if creds.WebChannelPolicy != domain.AutoLoginWebChannelPolicyOnDemand || strings.TrimSpace(creds.Password) == "" {
		return false
	}
	if domain.NormalizeAutoLoginCodeSource(signals.AutoLoginCodeSource) == domain.AutoLoginCodeSourceTrustedDeviceLocal {
		return signals.LocalDeviceReady || autologincode.ValidateURL(creds.FallbackCodeURL) == nil
	}
	return autologincode.ValidateURL(creds.CodeURL) == nil
}

type adminAccountHealth struct {
	account         domain.Account
	bucket          string
	expiresAt       *time.Time
	apsCertNotAfter *time.Time
}

type adminAccountHealthSummary struct {
	Total                 int            `json:"total"`
	Counts                map[string]int `json:"counts"`
	InspectableAccountIDs []int64        `json:"inspectable_account_ids"`
	CheckedAt             time.Time      `json:"checked_at"`
}

func validAccountHealthBucket(bucket string) bool {
	for _, candidate := range accountHealthBuckets {
		if bucket == candidate {
			return true
		}
	}
	return false
}

// A separate account-session channel supersedes its legacy copy in Web state.
// When native authentication is active, legacy browser/account sessions are
// superseded unless explicit Webmail receive mode still depends on icloud_web.
// Only actual expiry timestamps are projected; renewal schedules are not expiry.
func (s *Server) accountHealth(account domain.Account, signals store.AccountHealthSignals, now time.Time) adminAccountHealth {
	result := adminAccountHealth{account: account, bucket: "healthy", expiresAt: signals.APSCertNotAfter, apsCertNotAfter: signals.APSCertNotAfter}
	nativeAuthenticated := signals.NativeStatus == "authenticated"
	receiveMode := domain.NormalizeReceiveMode(account.ReceiveMode)
	webmailActive := receiveMode == domain.ReceiveModeWebmail
	legacyMailboxSyncSuperseded := account.ReceiverID == nil && (receiveMode == domain.ReceiveModeNone || receiveMode == domain.ReceiveModeNative && nativeAuthenticated)
	silentOnDemandAccountWeb := !nativeAuthenticated && s.isSilentOnDemandAccountWebBase(account, signals)

	authInvalid := signals.PendingChallenge || signals.SelfHealState == "manual_required" || signals.AutoLoginNeedsAction
	if signals.NativeStatus != "" && !nativeAuthenticated {
		authInvalid = true
	}
	var accountSession *apple.AccountSession
	accountSessionFound := false
	for _, entry := range []struct {
		ciphertext, channel string
		active              bool
	}{
		{signals.WebCiphertext, "icloud_web", !nativeAuthenticated || webmailActive},
		{signals.AccountCiphertext, "account_web", !nativeAuthenticated},
	} {
		if !entry.active || entry.ciphertext == "" {
			continue
		}
		var session apple.Session
		if s.cipher == nil {
			authInvalid = true
			continue
		}
		raw, err := s.cipher.DecryptAppleSessionForAccount(account.ID, account.LoginID(), entry.channel, entry.ciphertext)
		if err != nil || json.Unmarshal([]byte(raw), &session) != nil || !strings.EqualFold(session.AppleID, account.LoginID()) {
			authInvalid = true
			continue
		}
		if session.HSAChallengeRequired || session.WebVerification != nil {
			authInvalid = true
		}
		if nativeAuthenticated || session.Account == nil || entry.channel == "icloud_web" && signals.AccountCiphertext != "" {
			continue
		}
		copied := *session.Account
		accountSession = &copied
		accountSessionFound = true
	}
	if silentOnDemandAccountWeb && signals.AutoLoginAccountDemandedAt != nil {
		var lastConfirmed time.Time
		if accountSessionFound && accountSession != nil {
			if !accountSession.RefreshedAt.IsZero() {
				lastConfirmed = accountSession.RefreshedAt
			}
			if !accountSession.AuthenticatedAt.IsZero() && accountSession.AuthenticatedAt.After(lastConfirmed) {
				lastConfirmed = accountSession.AuthenticatedAt
			}
		}
		if lastConfirmed.IsZero() || signals.AutoLoginAccountDemandedAt.After(lastConfirmed) {
			silentOnDemandAccountWeb = false
		}
	}
	if silentOnDemandAccountWeb {
		if signals.CoreNonAccountWebCapabilityAbnormal {
			authInvalid = true
		}
	} else if signals.CoreCapabilityAbnormal {
		authInvalid = true
	}
	if !nativeAuthenticated {
		if signals.WebState == "auth_required" || signals.WebState == "expired" {
			authInvalid = true
		}
		if signals.AccountState == "auth_required" || (signals.AccountState == "expired" && !silentOnDemandAccountWeb) {
			authInvalid = true
		}
	} else if webmailActive && (signals.WebState == "auth_required" || signals.WebState == "expired") {
		authInvalid = true
	}
	if accountSessionFound && accountSession != nil {
		if accountSession.Verification != nil || (!silentOnDemandAccountWeb && accountSession.RefreshRejected) {
			authInvalid = true
		}
		if !silentOnDemandAccountWeb {
			if expiry := accountSession.ExpiresAt; !expiry.IsZero() && (result.expiresAt == nil || expiry.Before(*result.expiresAt)) {
				result.expiresAt = &expiry
			}
		}
	}
	lastSyncErr := strings.TrimSpace(account.LastSyncError)
	syncStatusErr := account.LastSyncStatus == domain.SyncStatusError
	if legacyMailboxSyncSuperseded {
		lastSyncErr = ""
		syncStatusErr = false
	}
	code := store.SelfHealErrorCode(lastSyncErr)
	throttled := signals.Cooldown || code == "rate_limited" || code == "risk_control" ||
		signals.SelfHealState == "quarantined" || signals.SelfHealState == "probing"
	switch {
	case !account.Enabled:
		result.bucket = "disabled"
	case authInvalid || result.expiresAt != nil && !result.expiresAt.After(now) || code == "auth_required":
		result.bucket = "auth_invalid"
	case throttled:
		result.bucket = "throttled"
	case syncStatusErr || lastSyncErr != "":
		// A non-auth sync failure (network, upstream, parse) needs
		// attention but is not an authentication failure; only the
		// auth_required code above may condemn the account.
		result.bucket = "expiring"
	case result.expiresAt != nil && !result.expiresAt.After(now.Add(7*24*time.Hour)):
		result.bucket = "expiring"
	}
	// Sync-staleness judgment intentionally absent: in on-demand mode a
	// quiet account is idle, not failing, so time since the last sync
	// never downgrades the bucket (user ruling 2026-12-08). Only the
	// credential-expiry deadline above may, because it is a known future
	// failure with a hard date.
	// Archive-stall judgment intentionally absent: LastArchivedAt is
	// plumbed through the health signals, but a quiet mailbox and a
	// stalled one are indistinguishable without a backlog/cursor-lag
	// signal, so no bucket downgrade is derived from it (Codex
	// wave13 round-2 review).
	return result
}

func (s *Server) visibleAccountHealth(c *gin.Context) ([]adminAccountHealth, *adminGrantSnapshot, time.Time, error) {
	now := s.now().UTC()
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		return nil, nil, now, err
	}
	accounts, err := s.store.ListAccounts(c.Request.Context())
	if err != nil {
		return nil, nil, now, err
	}
	signals, err := s.store.ListAccountHealthSignals(c.Request.Context(), now)
	if err != nil {
		return nil, nil, now, err
	}
	items := make([]adminAccountHealth, 0, len(accounts))
	for _, account := range accounts {
		if grants.allows(account.ID, adminPermissionView) {
			items = append(items, s.accountHealth(account, signals[account.ID], now))
		}
	}
	return items, grants, now, nil
}

func (s *Server) adminAPIAccountHealthSummary(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	items, grants, now, err := s.visibleAccountHealth(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	summary := adminAccountHealthSummary{Total: len(items), Counts: make(map[string]int), InspectableAccountIDs: []int64{}, CheckedAt: now}
	for _, bucket := range accountHealthBuckets {
		summary.Counts[bucket] = 0
	}
	for _, item := range items {
		summary.Counts[item.bucket]++
		if item.account.Enabled && item.bucket != "healthy" && grants.allows(item.account.ID, adminPermissionManageAccount) {
			summary.InspectableAccountIDs = append(summary.InspectableAccountIDs, item.account.ID)
		}
	}
	writeAdminAPIData(c, http.StatusOK, summary)
}

func (s *Server) adminAPIListAccountsByHealth(c *gin.Context, role, mailboxType, query string, limit, offset int) {
	spec, ok := adminListSort(c, "accounts")
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	bucket := c.Query("health_bucket")
	if _, present := c.GetQueryArray("health_bucket"); present && (len(c.QueryArray("health_bucket")) != 1 || !validAccountHealthBucket(bucket)) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "health_bucket must be healthy, expiring, throttled, auth_invalid or disabled")
		return
	}
	capability, capabilityState, apsExpiring, capErrMsg := parseAccountCapabilityQuery(c)
	if capErrMsg != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", capErrMsg)
		return
	}
	var capSessions map[int64]map[string]store.CapabilitySession
	if capability != "" {
		s.reconcileStaleCapabilities(c.Request.Context())
		var capErr error
		capSessions, capErr = s.store.ListAllCapabilitySessions(c.Request.Context())
		if capErr != nil {
			s.writeAdminAPIInternalError(c, capErr)
			return
		}
	}
	items, grants, now, err := s.visibleAccountHealth(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	query = strings.ToLower(strings.ReplaceAll(strings.ToValidUTF8(query, "\uFFFD"), "\x00", "\uFFFD"))
	sortAccountHealth(items, spec)
	page, total := make([]adminAPIAccountDTO, 0, limit), 0
	pageAccounts := make([]domain.Account, 0, limit)
	pageIDs := make([]int64, 0, limit)
	for _, item := range items {
		a := item.account
		if role != "" && domain.NormalizeAccountRole(a.AccountRole) != role || mailboxType != "" && effectiveMailboxType(a.MailboxType) != mailboxType || bucket != "" && item.bucket != bucket {
			continue
		}
		if apsExpiring && (!a.Enabled && bucket != "disabled" || item.apsCertNotAfter == nil || item.apsCertNotAfter.After(now.Add(30*24*time.Hour))) {
			continue
		}
		var capFocus *adminAPIAccountCapabilityDTO
		if capability != "" {
			if !accountSupportsCapabilities(a) || (!a.Enabled && bucket != "disabled") {
				continue
			}
			sess, present := capSessions[a.ID][capability]
			capFocus = buildAccountCapabilityFocusDTO(capability, sess, present)
			if !matchesCapabilityStateFilter(capFocus.Bucket, capabilityState) {
				continue
			}
		}
		if query != "" && !strings.Contains(strings.ToLower(a.Email), query) && !strings.Contains(strings.ToLower(a.Name), query) && !strings.Contains(strings.ToLower(a.EmailSuffix), query) {
			continue
		}
		if total >= offset && len(page) < limit {
			dto := s.accountMetadataFromSnapshot(a, domain.FamilySnapshot{})
			pageIDs = append(pageIDs, a.ID)
			dto.HealthBucket = item.bucket
			dto.CapabilityFocus = capFocus
			if a.Enabled && item.expiresAt != nil {
				value := item.expiresAt.UTC().Format(time.RFC3339)
				dto.CredentialExpiresAt = &value
			}
			page = append(page, dto)
			if effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom {
				pageAccounts = append(pageAccounts, a)
			}
		}
		total++
	}
	states, err := s.store.AccountPageStates(c.Request.Context(), pageIDs)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	for i := range page {
		state := states[page[i].ID]
		applyAccountFamilyStorage(&page[i], state.Family)
		if !page[i].Enabled {
			keepalive := webKeepaliveDTO{Enabled: false, Status: "disabled"}
			page[i].WebKeepalive = &keepalive
			continue
		}
		keepalive := s.webKeepaliveFromState(persistedKeepalive(state.Web, state.Account), state)
		page[i].WebKeepalive = &keepalive
	}
	if s.familyService != nil && len(pageAccounts) > 0 {
		treeMeta := s.familyService.ResolveAccountsTreeMeta(c.Request.Context(), pageAccounts, func(id int64) bool {
			return grants.allows(id, adminPermissionView)
		})
		for i := range page {
			if meta, ok := treeMeta[page[i].ID]; ok {
				applyAccountTreeMetaToDTO(&page[i], meta)
			}
		}
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": page, "pagination": adminAPIPagination(limit, offset, total)})
}
