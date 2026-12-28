package httpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/autologincode"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

var accountHealthBuckets = []string{"healthy", "expiring", "throttled", "auth_invalid", "disabled", "locked"}

func (item adminAccountHealth) inspectable() bool {
	return item.account.Enabled && item.bucket != "locked" && item.bucket != "healthy"
}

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

func (s *Server) hasSavedPasswordFromCiphertext(account domain.Account, ciphertext string) bool {
	if s == nil || s.cipher == nil || !account.Enabled {
		return false
	}
	ciphertext = strings.TrimSpace(ciphertext)
	if ciphertext == "" {
		return false
	}
	loginID := account.LoginID()
	creds, err := s.cipher.DecryptAccountAutoLoginV2(account.ID, loginID, ciphertext)
	if err != nil {
		creds, err = s.cipher.DecryptAccountAutoLogin(loginID, ciphertext)
		if err != nil {
			return false
		}
	}
	ok := creds.Password != ""
	creds = secure.AccountAutoLoginCredentials{}
	return ok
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
	if strings.EqualFold(signals.RiskState, domain.RiskStateFrozenLocked) {
		result.bucket = "locked"
		result.expiresAt = nil
		return result
	}
	nativeAuthenticated := signals.NativeStatus == "authenticated"
	receiveMode := domain.NormalizeReceiveMode(account.ReceiveMode)
	webmailActive := receiveMode == domain.ReceiveModeWebmail
	legacyMailboxSyncSuperseded := account.ReceiverID == nil && (receiveMode == domain.ReceiveModeNone || receiveMode == domain.ReceiveModeNative && nativeAuthenticated)
	silentOnDemandAccountWeb := !nativeAuthenticated && s.isSilentOnDemandAccountWebBase(account, signals)

	autoLoginBlocking := signals.AutoLoginNeedsAction && (!nativeAuthenticated || webmailActive)
	authInvalid := signals.PendingChallenge || signals.SelfHealState == "manual_required" || autoLoginBlocking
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
	if nativeAuthenticated || silentOnDemandAccountWeb {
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
	if legacyMailboxSyncSuperseded || strings.EqualFold(strings.TrimSpace(account.LastSyncStatus), domain.SyncStatusOK) {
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

func (s *Server) adminAPIAccountHealthSummary(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	now := s.now().UTC()
	cache := s.getAccountHealthSummaryCache()
	key := accountHealthSummaryCacheKey{
		version:   cache.Version(),
		grantsKey: grants.cacheKey(),
	}
	summary, err := cache.GetOrLoad(c.Request.Context(), key, now, func(ctx context.Context) (adminAccountHealthSummary, error) {
		accounts, err := s.store.ListAccounts(ctx)
		if err != nil {
			return adminAccountHealthSummary{}, err
		}
		signals, err := s.store.ListAccountHealthSignals(ctx, now)
		if err != nil {
			return adminAccountHealthSummary{}, err
		}
		res := adminAccountHealthSummary{
			Counts:                make(map[string]int, len(accountHealthBuckets)),
			InspectableAccountIDs: []int64{},
			CheckedAt:             now,
		}
		for _, bucket := range accountHealthBuckets {
			res.Counts[bucket] = 0
		}
		for _, account := range accounts {
			if !grants.allows(account.ID, adminPermissionView) {
				continue
			}
			item := s.accountHealth(account, signals[account.ID], now)
			res.Total++
			res.Counts[item.bucket]++
			if item.inspectable() && grants.allows(item.account.ID, adminPermissionManageAccount) {
				res.InspectableAccountIDs = append(res.InspectableAccountIDs, item.account.ID)
			}
		}
		return res, nil
	})
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, summary)
}

func isASCIIWithoutNull(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 || s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func sortAccountsByMetadata(accounts []domain.Account, spec store.SortSpec) {
	if spec.Key == "" {
		return
	}
	sort.Slice(accounts, func(i, j int) bool {
		a, b := accounts[i], accounts[j]
		var comparison int
		switch spec.Key {
		case "email":
			comparison = cmp.Compare(a.Email, b.Email)
		case "alias_count":
			comparison = cmp.Compare(a.AliasCount, b.AliasCount)
		case "created_at":
			comparison = a.CreatedAt.Compare(b.CreatedAt)
		case "updated_at":
			comparison = a.UpdatedAt.Compare(b.UpdatedAt)
		}
		return sortedLess(spec, comparison, cmp.Compare(a.ID, b.ID))
	})
}

func accountMatchesBasicFilters(a domain.Account, role, mailboxType, normalizedQuery string) bool {
	if role != "" && domain.NormalizeAccountRole(a.AccountRole) != role {
		return false
	}
	if mailboxType != "" && effectiveMailboxType(a.MailboxType) != mailboxType {
		return false
	}
	if normalizedQuery != "" &&
		!strings.Contains(strings.ToLower(a.Email), normalizedQuery) &&
		!strings.Contains(strings.ToLower(a.Name), normalizedQuery) &&
		!strings.Contains(strings.ToLower(a.EmailSuffix), normalizedQuery) {
		return false
	}
	return true
}

var (
	accountHealthListAccountsPageFunc = func(s *Server, ctx context.Context, filter store.AccountListFilter) (store.AccountPage, error) {
		return s.store.ListAccountsPage(ctx, filter)
	}
	accountHealthListAccountsFunc = func(s *Server, ctx context.Context) ([]domain.Account, error) {
		return s.store.ListAccounts(ctx)
	}
	accountHealthListSignalsFunc = func(s *Server, ctx context.Context, now time.Time) (map[int64]store.AccountHealthSignals, error) {
		return s.store.ListAccountHealthSignals(ctx, now)
	}
	accountHealthListSignalsByIDsFunc = func(s *Server, ctx context.Context, now time.Time, ids []int64) (map[int64]store.AccountHealthSignals, error) {
		return s.store.ListAccountHealthSignalsByIDs(ctx, now, ids)
	}
	accountHealthListCapabilitiesFunc = func(s *Server, ctx context.Context) (map[int64]map[string]store.CapabilitySession, error) {
		return s.store.ListAllCapabilitySessions(ctx)
	}
	accountHealthPageStatesFunc = func(s *Server, ctx context.Context, ids []int64) (map[int64]store.AccountPageState, error) {
		return s.store.AccountPageStates(ctx, ids)
	}
	accountHealthResolveTreeMetaFunc = func(s *Server, ctx context.Context, accounts []domain.Account, allowed func(int64) bool) map[int64]applefamily.AccountTreeMeta {
		if s.familyService == nil || len(accounts) == 0 {
			return nil
		}
		return s.familyService.ResolveAccountsTreeMeta(ctx, accounts, allowed)
	}
	accountHealthResolveTreeMetaStrictFunc = func(s *Server, ctx context.Context, accounts []domain.Account, allowed func(int64) bool) (map[int64]applefamily.AccountTreeMeta, error) {
		if s.familyService == nil || len(accounts) == 0 {
			return nil, nil
		}
		return s.familyService.ResolveAccountsTreeMetaStrict(ctx, accounts, allowed, false)
	}
)

const (
	accountAliasFullThreshold = 740
	accountFamilyMaxMembers   = 6
)

func parseAccountAliasBucketQuery(c *gin.Context) (string, string) {
	values, present := c.GetQueryArray("alias_bucket")
	if !present {
		return "", ""
	}
	if len(values) != 1 {
		return "", "alias_bucket must be zero, under_740 or full_740"
	}
	val := strings.ToLower(strings.TrimSpace(values[0]))
	if val == "" || val == "all" {
		return "", ""
	}
	switch val {
	case "zero", "under_740", "full_740":
		return val, ""
	default:
		return "", "alias_bucket must be zero, under_740 or full_740"
	}
}

func parseAccountFamilyStatusQuery(c *gin.Context) (string, string) {
	values, present := c.GetQueryArray("family_status")
	if !present {
		return "", ""
	}
	if len(values) != 1 {
		return "", "family_status must be not_joined, organizer, organizer_open, organizer_full or member"
	}
	val := strings.ToLower(strings.TrimSpace(values[0]))
	if val == "" || val == "all" {
		return "", ""
	}
	switch val {
	case "not_joined", "organizer", "organizer_open", "organizer_full", "member":
		return val, ""
	default:
		return "", "family_status must be not_joined, organizer, organizer_open, organizer_full or member"
	}
}

func accountMatchesAliasBucket(a domain.Account, aliasBucket string) bool {
	switch aliasBucket {
	case "":
		return true
	case "zero":
		return a.AliasCount == 0
	case "under_740":
		return a.AliasCount < accountAliasFullThreshold
	case "full_740":
		return a.AliasCount >= accountAliasFullThreshold
	default:
		return false
	}
}

func accountMatchesFamilyStatus(a domain.Account, meta applefamily.AccountTreeMeta, hasMeta bool, familyStatus string) bool {
	if familyStatus == "" {
		return true
	}
	if effectiveMailboxType(a.MailboxType) == domain.MailboxTypeCustom {
		return false
	}
	status := "not_joined"
	membersCount := 0
	if hasMeta {
		if normalized := strings.ToLower(strings.TrimSpace(meta.FamilyMembershipStatus)); normalized != "" {
			status = normalized
		}
		membersCount = meta.FamilyMembersCount
	}
	switch familyStatus {
	case "not_joined":
		return status == "not_joined"
	case "organizer":
		return status == "organizer"
	case "organizer_open":
		return status == "organizer" && membersCount < accountFamilyMaxMembers
	case "organizer_full":
		return status == "organizer" && membersCount >= accountFamilyMaxMembers
	case "member":
		return status == "member"
	default:
		return false
	}
}

func (s *Server) filterAccountsByFamilyStatus(
	ctx context.Context,
	accounts []domain.Account,
	familyStatus string,
	allowed func(int64) bool,
) ([]domain.Account, map[int64]applefamily.AccountTreeMeta, error) {
	if familyStatus == "" || len(accounts) == 0 {
		return accounts, nil, nil
	}
	icloudAccounts := make([]domain.Account, 0, len(accounts))
	for _, a := range accounts {
		if effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom {
			icloudAccounts = append(icloudAccounts, a)
		}
	}
	metaByID, err := accountHealthResolveTreeMetaStrictFunc(s, ctx, icloudAccounts, allowed)
	if err != nil {
		return nil, nil, err
	}
	filtered := make([]domain.Account, 0, len(icloudAccounts))
	for _, a := range icloudAccounts {
		meta, ok := metaByID[a.ID]
		if accountMatchesFamilyStatus(a, meta, ok, familyStatus) {
			filtered = append(filtered, a)
		}
	}
	return filtered, metaByID, nil
}

func (s *Server) adminAPIListAccountsByHealth(c *gin.Context, role, mailboxType, query string, limit, offset int) {
	spec, ok := adminListSort(c, "accounts")
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	bucket := c.Query("health_bucket")
	if _, present := c.GetQueryArray("health_bucket"); present && (len(c.QueryArray("health_bucket")) != 1 || !validAccountHealthBucket(bucket)) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "health_bucket must be healthy, expiring, throttled, auth_invalid, disabled or locked")
		return
	}
	aliasBucket, aliasBucketErr := parseAccountAliasBucketQuery(c)
	if aliasBucketErr != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", aliasBucketErr)
		return
	}
	familyStatus, familyStatusErr := parseAccountFamilyStatusQuery(c)
	if familyStatusErr != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", familyStatusErr)
		return
	}
	capability, capabilityState, apsExpiring, capErrMsg := parseAccountCapabilityQuery(c)
	if capErrMsg != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", capErrMsg)
		return
	}
	grants, err := s.adminAPIGrantSnapshot(c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	var capSessions map[int64]map[string]store.CapabilitySession
	if capability != "" {
		var capErr error
		capSessions, capErr = accountHealthListCapabilitiesFunc(s, c.Request.Context())
		if capErr != nil {
			s.writeAdminAPIInternalError(c, capErr)
			return
		}
	}
	now := s.now().UTC()
	normalizedQuery := strings.ToLower(strings.ReplaceAll(strings.ToValidUTF8(query, "\uFFFD"), "\x00", "\uFFFD"))

	var (
		page                []adminAPIAccountDTO
		pageAccounts        []domain.Account
		pageIDs             []int64
		total               int
		preResolvedTreeMeta map[int64]applefamily.AccountTreeMeta
	)

	healthFilteringOrSorting := bucket != "" || apsExpiring || spec.Key == "health_bucket" || spec.Key == "credential_expires_at"

	switch {
	case !healthFilteringOrSorting && capability == "" && aliasBucket == "" && familyStatus == "" && spec.Key == "" && grants.allows(0, adminPermissionView) && isASCIIWithoutNull(query):
		// Fast path 1: default listing/search without health filters uses SQL
		// pagination directly and only queries/evaluates health signals for
		// the accounts on the current page.
		accountPage, pageErr := accountHealthListAccountsPageFunc(s, c.Request.Context(), store.AccountListFilter{
			AccountRole: role,
			MailboxType: mailboxType,
			Query:       query,
			Limit:       limit,
			Offset:      offset,
		})
		if pageErr != nil {
			s.writeAdminAPIInternalError(c, pageErr)
			return
		}
		total = accountPage.Total
		page = make([]adminAPIAccountDTO, 0, len(accountPage.Items))
		pageAccounts = make([]domain.Account, 0, len(accountPage.Items))
		pageIDs = make([]int64, 0, len(accountPage.Items))
		if len(accountPage.Items) > 0 {
			for _, a := range accountPage.Items {
				pageIDs = append(pageIDs, a.ID)
			}
			signals, sigErr := accountHealthListSignalsByIDsFunc(s, c.Request.Context(), now, pageIDs)
			if sigErr != nil {
				s.writeAdminAPIInternalError(c, sigErr)
				return
			}
			for _, a := range accountPage.Items {
				item := s.accountHealth(a, signals[a.ID], now)
				dto := s.accountMetadataFromSnapshot(a, domain.FamilySnapshot{})
				dto.HealthBucket = item.bucket
				dto.applyRiskSignals(signals[a.ID])
				dto.HasSavedPassword = s.hasSavedPasswordFromCiphertext(a, signals[a.ID].AutoLoginCredentialsCiphertext)
				if a.Enabled && item.expiresAt != nil {
					value := item.expiresAt.UTC().Format(time.RFC3339)
					dto.CredentialExpiresAt = &value
				}
				page = append(page, dto)
				if effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom {
					pageAccounts = append(pageAccounts, a)
				}
			}
		}

	case !healthFilteringOrSorting:
		// Fast path 2: filter/sort metadata first and query/evaluate health
		// signals ONLY for the sliced page (<= limit accounts).
		accounts, listErr := accountHealthListAccountsFunc(s, c.Request.Context())
		if listErr != nil {
			s.writeAdminAPIInternalError(c, listErr)
			return
		}
		filtered := make([]domain.Account, 0, len(accounts))
		capByAccount := make(map[int64]*adminAPIAccountCapabilityDTO)
		for _, a := range accounts {
			if !grants.allows(a.ID, adminPermissionView) ||
				!accountMatchesBasicFilters(a, role, mailboxType, normalizedQuery) ||
				!accountMatchesAliasBucket(a, aliasBucket) {
				continue
			}
			if capability != "" {
				if !accountSupportsCapabilities(a) || !a.Enabled {
					continue
				}
				sess, present := capSessions[a.ID][capability]
				capFocus := buildAccountCapabilityFocusDTO(capability, sess, present)
				if !matchesCapabilityStateFilter(capFocus.Bucket, capabilityState) {
					continue
				}
				capByAccount[a.ID] = capFocus
			}
			filtered = append(filtered, a)
		}
		if familyStatus != "" {
			var treeErr error
			filtered, preResolvedTreeMeta, treeErr = s.filterAccountsByFamilyStatus(c.Request.Context(), filtered, familyStatus, func(id int64) bool {
				return grants.allows(id, adminPermissionView)
			})
			if treeErr != nil {
				s.writeAdminAPIInternalError(c, treeErr)
				return
			}
		}
		sortAccountsByMetadata(filtered, spec)
		total = len(filtered)
		start := min(offset, total)
		end := min(start+limit, total)
		window := filtered[start:end]
		page = make([]adminAPIAccountDTO, 0, len(window))
		pageAccounts = make([]domain.Account, 0, len(window))
		pageIDs = make([]int64, 0, len(window))
		if len(window) > 0 {
			for _, a := range window {
				pageIDs = append(pageIDs, a.ID)
			}
			signals, sigErr := accountHealthListSignalsByIDsFunc(s, c.Request.Context(), now, pageIDs)
			if sigErr != nil {
				s.writeAdminAPIInternalError(c, sigErr)
				return
			}
			for _, a := range window {
				item := s.accountHealth(a, signals[a.ID], now)
				dto := s.accountMetadataFromSnapshot(a, domain.FamilySnapshot{})
				dto.HealthBucket = item.bucket
				dto.applyRiskSignals(signals[a.ID])
				dto.HasSavedPassword = s.hasSavedPasswordFromCiphertext(a, signals[a.ID].AutoLoginCredentialsCiphertext)
				dto.CapabilityFocus = capByAccount[a.ID]
				if a.Enabled && item.expiresAt != nil {
					value := item.expiresAt.UTC().Format(time.RFC3339)
					dto.CredentialExpiresAt = &value
				}
				page = append(page, dto)
				if effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom {
					pageAccounts = append(pageAccounts, a)
				}
			}
		}

	default:
		// Health bucket / expiry filtering or sorting requires health evaluation
		// on all metadata-matching visible accounts. Pre-filter metadata first to
		// avoid unnecessary DB signal loading and session decryption on excluded accounts.
		accounts, listErr := accountHealthListAccountsFunc(s, c.Request.Context())
		if listErr != nil {
			s.writeAdminAPIInternalError(c, listErr)
			return
		}
		candidates := make([]domain.Account, 0, len(accounts))
		candidateIDs := make([]int64, 0, len(accounts))
		capByAccount := make(map[int64]*adminAPIAccountCapabilityDTO)
		for _, a := range accounts {
			if !grants.allows(a.ID, adminPermissionView) ||
				!accountMatchesBasicFilters(a, role, mailboxType, normalizedQuery) ||
				!accountMatchesAliasBucket(a, aliasBucket) {
				continue
			}
			if capability != "" {
				if !accountSupportsCapabilities(a) || (!a.Enabled && bucket != "disabled" && bucket != "locked") {
					continue
				}
				sess, present := capSessions[a.ID][capability]
				capFocus := buildAccountCapabilityFocusDTO(capability, sess, present)
				if !matchesCapabilityStateFilter(capFocus.Bucket, capabilityState) {
					continue
				}
				capByAccount[a.ID] = capFocus
			}
			candidates = append(candidates, a)
		}
		if familyStatus != "" {
			var treeErr error
			candidates, preResolvedTreeMeta, treeErr = s.filterAccountsByFamilyStatus(c.Request.Context(), candidates, familyStatus, func(id int64) bool {
				return grants.allows(id, adminPermissionView)
			})
			if treeErr != nil {
				s.writeAdminAPIInternalError(c, treeErr)
				return
			}
		}
		candidateIDs = candidateIDs[:0]
		for _, a := range candidates {
			candidateIDs = append(candidateIDs, a.ID)
		}
		var (
			signals map[int64]store.AccountHealthSignals
			sigErr  error
		)
		if len(candidates) > 0 {
			if len(candidates) == len(accounts) {
				signals, sigErr = accountHealthListSignalsFunc(s, c.Request.Context(), now)
			} else {
				signals, sigErr = accountHealthListSignalsByIDsFunc(s, c.Request.Context(), now, candidateIDs)
			}
			if sigErr != nil {
				s.writeAdminAPIInternalError(c, sigErr)
				return
			}
		}
		items := make([]adminAccountHealth, 0, len(candidates))
		for _, a := range candidates {
			item := s.accountHealth(a, signals[a.ID], now)
			if bucket != "" && item.bucket != bucket {
				continue
			}
			if apsExpiring && (!a.Enabled && bucket != "disabled" && bucket != "locked" || item.apsCertNotAfter == nil || item.apsCertNotAfter.After(now.Add(30*24*time.Hour))) {
				continue
			}
			items = append(items, item)
		}
		sortAccountHealth(items, spec)
		total = len(items)
		start := min(offset, total)
		end := min(start+limit, total)
		window := items[start:end]
		page = make([]adminAPIAccountDTO, 0, len(window))
		pageAccounts = make([]domain.Account, 0, len(window))
		pageIDs = make([]int64, 0, len(window))
		for _, item := range window {
			a := item.account
			dto := s.accountMetadataFromSnapshot(a, domain.FamilySnapshot{})
			pageIDs = append(pageIDs, a.ID)
			dto.HealthBucket = item.bucket
			dto.applyRiskSignals(signals[a.ID])
			dto.HasSavedPassword = s.hasSavedPasswordFromCiphertext(a, signals[a.ID].AutoLoginCredentialsCiphertext)
			dto.CapabilityFocus = capByAccount[a.ID]
			if a.Enabled && item.expiresAt != nil {
				value := item.expiresAt.UTC().Format(time.RFC3339)
				dto.CredentialExpiresAt = &value
			}
			page = append(page, dto)
			if effectiveMailboxType(a.MailboxType) != domain.MailboxTypeCustom {
				pageAccounts = append(pageAccounts, a)
			}
		}
	}

	states, err := accountHealthPageStatesFunc(s, c.Request.Context(), pageIDs)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	for i := range page {
		state := states[page[i].ID]
		applyAccountFamilyStorage(&page[i], state.Family)
		if page[i].AccountLocked {
			continue
		}
		if effectiveMailboxType(page[i].MailboxType) != domain.MailboxTypeCustom {
			page[i].NativeAuthenticated = state.NativeAuthenticated
			if state.NativeStatus != "" {
				page[i].NativeSessionStatus = state.NativeStatus
			}
		}
		if !page[i].Enabled {
			keepalive := webKeepaliveDTO{Enabled: false, Status: "disabled"}
			page[i].WebKeepalive = &keepalive
			continue
		}
		keepalive := s.webKeepaliveFromState(persistedKeepalive(state.Web, state.Account), state)
		page[i].WebKeepalive = &keepalive
	}
	if len(pageAccounts) > 0 {
		treeMeta := preResolvedTreeMeta
		if treeMeta == nil {
			treeMeta = accountHealthResolveTreeMetaFunc(s, c.Request.Context(), pageAccounts, func(id int64) bool {
				return grants.allows(id, adminPermissionView)
			})
		}
		for i := range page {
			if meta, ok := treeMeta[page[i].ID]; ok {
				applyAccountTreeMetaToDTO(&page[i], meta)
			}
		}
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": page, "pagination": adminAPIPagination(limit, offset, total)})
}
