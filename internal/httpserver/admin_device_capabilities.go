package httpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/netproxy"
	"icloud-api/internal/store"
)

func (s *Server) registerAdminDeviceCapabilities(group *gin.RouterGroup) {
	group.GET("/accounts/:id/device/app-passwords", s.adminListDeviceAppPasswords)
	group.POST("/accounts/:id/device/app-passwords", s.adminCreateDeviceAppPassword)
	group.DELETE("/accounts/:id/device/app-passwords/:pwd_id", s.adminRevokeDeviceAppPassword)
	group.GET("/accounts/:id/device/posture", s.adminDevicePosture)
}

type adminDeviceAppPasswordDTO struct {
	ID             int64  `json:"id"`
	Label          string `json:"label"`
	MaskedHint     string `json:"masked_hint"`
	Status         string `json:"status"`
	LastVerifiedAt any    `json:"last_verified_at"`
	CreatedAt      string `json:"created_at"`
	KeyID          string `json:"key_id"`
}

func deviceAppPasswordDTO(item store.DeviceAppPassword) adminDeviceAppPasswordDTO {
	var verified any
	if item.LastVerifiedAt != nil {
		verified = item.LastVerifiedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")
	}
	return adminDeviceAppPasswordDTO{ID: item.ID, Label: item.Label, MaskedHint: item.MaskedHint, Status: item.Status,
		LastVerifiedAt: verified, CreatedAt: item.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"), KeyID: item.KeyID}
}

func (s *Server) adminDeviceAccount(c *gin.Context, perm string) (int64, bool) {
	id, ok := adminAPIParseID(c)
	if !ok || !s.adminAPIRequireAccountPermission(c, id, perm) {
		return 0, false
	}
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return 0, false
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAILBOX_REQUIRED", "该能力只适用于 iCloud 主号")
		return 0, false
	}
	return id, true
}

func (s *Server) adminListDeviceAppPasswords(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminDeviceAccount(c, adminPermissionView)
	if !ok {
		return
	}
	items, err := s.store.ListDeviceAppPasswords(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	result := make([]adminDeviceAppPasswordDTO, 0, len(items))
	for _, item := range items {
		result = append(result, deviceAppPasswordDTO(item))
	}
	writeAdminAPIData(c, http.StatusOK, gin.H{"items": result})
}

func (s *Server) adminCreateDeviceAppPassword(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminDeviceAccount(c, adminPermissionManageAccount)
	if !ok {
		return
	}
	var input struct {
		Label       string `json:"label"`
		BindIMAP    bool   `json:"bind_imap"`
		AppPassword string `json:"app_password"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	input.Label = strings.TrimSpace(input.Label)
	input.AppPassword = strings.TrimSpace(input.AppPassword)
	if input.Label == "" || utf8.RuneCountInString(input.Label) > 120 || utf8.RuneCountInString(input.AppPassword) > 128 || input.AppPassword != "" && utf8.RuneCountInString(input.AppPassword) < 8 || strings.ContainsRune(input.Label+input.AppPassword, 0) {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "label 与 app_password 必须有效")
		return
	}
	if input.AppPassword == "" {
		writeAdminAPIError(c, http.StatusConflict, "APP_PASSWORD_ISSUANCE_UNAVAILABLE", "当前没有可用的 Apple 应用专用密码签发能力，请提交人工取得的密码")
		return
	}
	item, err := s.store.CreateDeviceAppPassword(c.Request.Context(), id, input.Label, input.AppPassword, input.BindIMAP)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAppPasswordInput):
			writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "label 与 app_password 必须有效")
		case errors.Is(err, store.ErrAccountDisabled):
			writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", "请先启用主号")
		case errors.Is(err, store.ErrReceiverInUse):
			writeAdminAPIError(c, http.StatusConflict, "RECEIVER_IN_USE", "该主号的收件源已被其他配置占用")
		case errors.Is(err, store.ErrICloudMailboxRequired):
			writeAdminAPIError(c, http.StatusConflict, "ICLOUD_MAILBOX_REQUIRED", "该收件方式适用于 iCloud 主号")
		default:
			s.writeAdminAPIStoreReadError(c, err)
		}
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "device_app_password.create", "account", strconv.FormatInt(id, 10), "success", "record_id="+strconv.FormatInt(item.ID, 10)+"; bind_imap="+strconv.FormatBool(input.BindIMAP))
	writeAdminAPIData(c, http.StatusCreated, gin.H{"item": deviceAppPasswordDTO(item), "one_time_secret": input.AppPassword, "bound_imap": input.BindIMAP})
	input.AppPassword = ""
}

func (s *Server) adminRevokeDeviceAppPassword(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminDeviceAccount(c, adminPermissionManageAccount)
	if !ok {
		return
	}
	pwdID, err := strconv.ParseInt(c.Param("pwd_id"), 10, 64)
	if err != nil || pwdID < 1 {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "应用密码不存在")
		return
	}
	if err := s.store.RevokeDeviceAppPassword(c.Request.Context(), id, pwdID); err != nil {
		if errors.Is(err, store.ErrReceiverInUse) {
			writeAdminAPIError(c, http.StatusConflict, "RECEIVER_IN_USE", "请先解除共享收件源后再吊销绑定密码")
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "应用密码不存在")
			return
		}
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	admin := mustSession(c)
	s.audit(c, &admin.AdminID, admin.Username, "device_app_password.revoke", "account", strconv.FormatInt(id, 10), "success", "record_id="+strconv.FormatInt(pwdID, 10))
	c.Status(http.StatusNoContent)
}

type adminDevicePosture struct {
	AccountID  int64 `json:"account_id"`
	ICloudPlus struct {
		Subscribed        bool   `json:"subscribed"`
		PlanLabel         string `json:"plan_label"`
		StorageUsedBytes  uint64 `json:"storage_used_bytes"`
		StorageTotalBytes uint64 `json:"storage_total_bytes"`
		HMEActiveCount    int    `json:"hme_active_count"`
		HMEQuotaWarn      bool   `json:"hme_quota_warn"`
	} `json:"icloud_plus"`
	IdentityCheck struct {
		FidelityScore              int                          `json:"fidelity_score"`
		SharedAccountCount         int                          `json:"shared_account_count"`
		VirtualSharedAccountCount  int                          `json:"virtual_shared_account_count"`
		ExternalSharedAccountCount int                          `json:"external_shared_account_count"`
		ExternalSharedDevices      []store.ExternalSharedDevice `json:"external_shared_devices"`
		IndependenceScore          int                          `json:"independence_score"`
		IsolationPenalty           int                          `json:"isolation_penalty"`
		ReuseNotice                string                       `json:"reuse_notice,omitempty"`
		ReuseNoticeEN              string                       `json:"reuse_notice_en,omitempty"`
		Grade                      string                       `json:"grade"`
		PersonaConsistent          bool                         `json:"persona_consistent"`
		LocaleTimezoneAligned      bool                         `json:"locale_timezone_aligned"`
		DualChannelAligned         bool                         `json:"dual_channel_aligned"`
		Checks                     []string                     `json:"checks"`
	} `json:"identity_check"`
}

func (s *Server) adminDevicePosture(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminDeviceAccount(c, adminPermissionView)
	if !ok {
		return
	}
	result := adminDevicePosture{AccountID: id}
	count, err := s.store.CountEnabledAliasesByAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	result.ICloudPlus.HMEActiveCount = count
	result.ICloudPlus.HMEQuotaWarn = count >= 680
	checks := make([]string, 0, 5)
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	adminID := mustSession(c).AdminID
	var plus applefamily.PlusOverview
	if s.familyService != nil {
		plus, err = s.familyService.LoadPlusOverview(c.Request.Context(), id, adminID, false)
		if err != nil {
			checks = append(checks, "icloud_plus_snapshot_unavailable")
		}
	}
	localPlusVerified := plus.Storage.Available || plus.Subscription.Checked || plus.ObservedAt != nil || (plus.FamilySnapshot != nil && !plus.FamilySnapshot.CheckedAt.IsZero())
	// Stale snapshots whose proxy/session revision or TTL expired serve only as
	// historical display fallback while async refresh runs; they never count as
	// verified posture score evidence or suppress background refresh.
	if !localPlusVerified {
		if snap, snapErr := s.store.GetApplePlusSnapshot(c.Request.Context(), id); snapErr == nil && strings.EqualFold(strings.TrimSpace(snap.AppleID), account.LoginID()) && len(snap.JSON) > 0 && len(snap.JSON) < 4096 {
			var cached struct {
				Storage      applenative.StorageInfo            `json:"storage"`
				Subscription applenative.ICloudSubscriptionInfo `json:"subscription"`
			}
			if json.Unmarshal([]byte(snap.JSON), &cached) == nil {
				if !plus.Storage.Available && cached.Storage.Available {
					plus.Storage = cached.Storage
				}
				if !plus.Subscription.Checked && cached.Subscription.Checked {
					plus.Subscription = cached.Subscription
				}
			}
		}
	}
	var familyStorageBytes int64
	if plus.FamilySnapshot != nil && !plus.FamilySnapshot.CheckedAt.IsZero() {
		if plus.FamilySnapshot.StorageParticipating && plus.FamilySnapshot.StorageEnabled && plus.FamilySnapshot.StorageAvailable && plus.FamilySnapshot.StorageBytes > 0 {
			familyStorageBytes = plus.FamilySnapshot.StorageBytes
		}
	} else if fam, famErr := s.store.GetFamilySnapshot(c.Request.Context(), id); famErr == nil && !fam.CheckedAt.IsZero() {
		if fam.StorageParticipating && fam.StorageEnabled && fam.StorageAvailable && fam.StorageBytes > 0 {
			familyStorageBytes = fam.StorageBytes
		}
	}

	result.ICloudPlus.Subscribed = plus.Subscription.Present || familyStorageBytes > 0 || plus.EffectiveTier == "plus_50gb" || plus.EffectiveTier == "plus_higher"
	result.ICloudPlus.PlanLabel = plus.Subscription.DisplayName
	if result.ICloudPlus.PlanLabel == "" {
		result.ICloudPlus.PlanLabel = plus.EffectiveTier
	}
	result.ICloudPlus.StorageUsedBytes = plus.Storage.UsedBytes
	result.ICloudPlus.StorageTotalBytes = plus.Storage.TotalBytes
	if result.ICloudPlus.StorageTotalBytes == 0 && familyStorageBytes > 0 {
		result.ICloudPlus.StorageTotalBytes = uint64(familyStorageBytes)
		if result.ICloudPlus.PlanLabel == "" || result.ICloudPlus.PlanLabel == "unknown" {
			if familyStorageBytes > applenative.Bytes50GB {
				result.ICloudPlus.PlanLabel = "plus_higher"
			} else {
				result.ICloudPlus.PlanLabel = "plus_50gb"
			}
		}
	}
	if !localPlusVerified && result.ICloudPlus.StorageTotalBytes == 0 && plus.Subscription.DisplayName == "" {
		checks = append(checks, "icloud_plus_capacity_unavailable")
	}

	local := applefamily.LocalDeviceStatus{}
	if s.familyService != nil {
		local, err = s.familyService.GetLocalDeviceStatus(c.Request.Context(), id)
		if err == nil && !local.OnboardingCompleted && local.NativeSessionStatus == "authenticated" {
			if migrated, migErr := s.familyService.MigrateLegacyTrustedDevice(c.Request.Context(), id); migErr == nil && migrated {
				local, err = s.familyService.GetLocalDeviceStatus(c.Request.Context(), id)
			}
		}
		if err != nil {
			checks = append(checks, "device_status_unavailable")
		}
	} else {
		checks = append(checks, "device_service_unavailable")
	}
	if s.familyService != nil && !localPlusVerified && plus.NativeAuthenticated {
		familySvc := s.familyService
		go func(accountID, operatorID int64) {
			bgCtx, cancel := context.WithTimeout(netproxy.WithoutManualEgress(context.Background()), 10*time.Second)
			defer cancel()
			_, _ = familySvc.LoadPlusOverview(bgCtx, accountID, operatorID, true)
		}(id, adminID)
	}
	generation, genErr := s.store.GetActiveDeviceGeneration(c.Request.Context(), id)
	device, deviceErr := s.store.GetNativeDevice(c.Request.Context(), id)
	persona := genErr == nil && deviceErr == nil && generation.DeviceIDHash != "" && generation.DeviceIDHash == device.DeviceIDHash && local.OnboardingCompleted
	if persona {
		checks = append(checks, "persona_bound")
	} else {
		checks = append(checks, "persona_evidence_incomplete")
	}
	localeAligned, dual, channelChecks := s.devicePostureChannels(c.Request.Context(), account, device)
	checks = append(checks, channelChecks...)
	identity := &result.IdentityCheck
	reuse, reuseErr := s.adminDeviceReuse(c, id)
	if reuseErr != nil {
		s.writeAdminAPIStoreReadError(c, reuseErr)
		return
	}
	identity.SharedAccountCount = reuse.SharedAccountCount
	identity.VirtualSharedAccountCount = reuse.VirtualSharedAccountCount
	identity.ExternalSharedAccountCount = reuse.ExternalSharedAccountCount
	identity.ExternalSharedDevices = reuse.ExternalSharedDevices
	identity.IsolationPenalty = deviceIsolationPenalty(reuse)
	identity.IndependenceScore = 100 - identity.IsolationPenalty
	if reuse.VirtualSharedAccountCount > 1 {
		checks = append(checks, "virtual_device_reused_across_accounts")
		identity.ReuseNotice = "虚拟设备指纹在多个可见账号间重复，已扣减设备独立分"
		identity.ReuseNoticeEN = "Virtual device identity is shared across visible accounts, reducing independence"
	}
	if reuse.ExternalSharedAccountCount > 1 {
		checks = append(checks, "external_device_reused_across_accounts")
		if identity.ReuseNotice != "" {
			identity.ReuseNotice += "；"
			identity.ReuseNoticeEN += "; "
		}
		identity.ReuseNotice += "外部受信任设备曾登录多个可见账号，仅作轻度扣分提示"
		identity.ReuseNoticeEN += "External trusted device appears across visible accounts, applying a minor deduction"
	}
	identity.PersonaConsistent = persona
	identity.LocaleTimezoneAligned = localeAligned
	identity.DualChannelAligned = dual
	identity.Checks = checks
	identity.FidelityScore = 0
	if persona {
		identity.FidelityScore += 40
	}
	if localeAligned {
		identity.FidelityScore += 20
	}
	if dual {
		identity.FidelityScore += 30
	}
	if localPlusVerified {
		identity.FidelityScore += 10
	}
	identity.FidelityScore = max(0, identity.FidelityScore-identity.IsolationPenalty)
	if identity.FidelityScore >= 80 && persona && localeAligned && dual {
		identity.Grade = "healthy"
	} else if identity.FidelityScore >= 50 {
		identity.Grade = "warning"
	} else {
		identity.Grade = "action_required"
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) devicePostureChannels(ctx context.Context, account domain.Account, device domain.NativeDevice) (bool, bool, []string) {
	checks := []string{"local_snapshot_only"}
	if s.cipher == nil {
		return false, false, append(checks, "identity_evidence_missing")
	}
	auto, autoErr := s.store.GetAccountAutoLoginConfig(ctx, account.ID)
	web, webErr := s.store.GetAppleWebSession(ctx, account.ID)
	acctSess, acctErr := s.store.GetAppleAccountSession(ctx, account.ID)
	native, nativeErr := s.store.GetNativeSession(ctx, account.ID)
	var nativeIdentity domain.NativeSessionSecrets
	nativeDecErr := errors.New("native session unavailable")
	nativeRegion := ""
	if nativeErr == nil && native.SessionCiphertext != "" {
		nativeIdentity, nativeDecErr = s.cipher.DecryptNativeSession(account.ID, native.SessionCiphertext, account.LoginID())
		if nativeDecErr == nil {
			nativeRegion = nativeIdentity.AuthoritativeRegion()
			if nativeIdentity.GSAAppSession != nil {
				nativeIdentity.GSAAppSession.Clear()
			}
			clear(nativeIdentity.GSTokens)
		}
	}

	region := ""
	if webErr == nil && web.Authenticated && strings.TrimSpace(web.Region) != "" {
		region = strings.ToLower(strings.TrimSpace(web.Region))
		if norm := domain.NormalizeAuthoritativeRegion(region); norm != "" {
			region = norm
		}
	}
	if region == "" && acctErr == nil && acctSess.Authenticated && strings.TrimSpace(acctSess.Region) != "" {
		region = strings.ToLower(strings.TrimSpace(acctSess.Region))
		if norm := domain.NormalizeAuthoritativeRegion(region); norm != "" {
			region = norm
		}
	}
	if region == "" && nativeErr == nil && native.Status == "authenticated" && nativeRegion != "" {
		region = nativeRegion
	}
	if region == "" && webErr == nil {
		region = domain.NormalizeAuthoritativeRegion(web.Region)
	}
	if region == "" && acctErr == nil {
		region = domain.NormalizeAuthoritativeRegion(acctSess.Region)
	}
	if region == "" && nativeRegion != "" {
		region = nativeRegion
	}
	if region == "" && autoErr == nil && strings.TrimSpace(auto.Region) != "" {
		region = strings.ToLower(strings.TrimSpace(auto.Region))
		if norm := domain.NormalizeAuthoritativeRegion(region); norm != "" {
			region = norm
		}
	}
	identity, identityErr := s.cipher.DecryptNativeDevice(account.ID, device.DeviceCiphertext, account.LoginID())
	if region == "" && identityErr == nil && nativeErr == nil && native.Status == "authenticated" {
		if strings.EqualFold(applenative.ResolveDevicePersona(identity, nil).Route.Region, "CN") {
			region = "cn"
		} else {
			region = "global"
		}
	}
	if (region == "cn" || region == "global") && autoErr == nil && auto.AccountID > 0 && domain.NormalizeAuthoritativeRegion(auto.Region) != region {
		_ = s.store.SyncAccountAutoLoginRegion(ctx, account.ID, region)
	}
	headers := map[string]string{}
	if region == "cn" {
		headers = map[string]string{"X-Apple-I-Country": "CN", "Accept-Language": "zh-CN", "X-Apple-I-TimeZone": "Asia/Shanghai"}
	}
	route := applenative.ResolveDevicePersona(identity, headers).Route
	_, timezoneErr := time.LoadLocation(route.Timezone)
	locale := identityErr == nil && (region == "cn" || region == "global") && timezoneErr == nil && strings.ReplaceAll(route.Language, "-", "_") == route.Locale
	if webErr == nil && web.Authenticated && strings.TrimSpace(web.Region) != "" && !strings.EqualFold(domain.NormalizeAuthoritativeRegion(web.Region), region) {
		locale = false
	}
	if nativeRegion != "" && (region == "cn" || region == "global") && !strings.EqualFold(nativeRegion, region) {
		locale = false
	}
	if locale {
		checks = append(checks, "locale_timezone_from_local_route_defaults")
	} else {
		checks = append(checks, "locale_timezone_evidence_missing_or_conflicting")
	}
	if nativeErr != nil || native.Status != "authenticated" {
		return locale, false, append(checks, "dual_channel_not_ready")
	}
	if nativeDecErr != nil {
		return locale, false, append(checks, "dual_channel_identity_unreadable")
	}
	if webErr == nil && web.Authenticated {
		webPayload, webDecErr := s.cipher.DecryptAppleSessionForAccount(account.ID, account.LoginID(), "icloud_web", web.Ciphertext)
		var webIdentity apple.Session
		if webDecErr != nil || json.Unmarshal([]byte(webPayload), &webIdentity) != nil {
			return locale, false, append(checks, "dual_channel_identity_unreadable")
		}
		webIdentityRegion := domain.NormalizeAuthoritativeRegion(string(webIdentity.Region))
		if webIdentityRegion == "" {
			webIdentityRegion = strings.ToLower(strings.TrimSpace(string(webIdentity.Region)))
		}
		dsidMatches := nativeIdentity.DSID != "" && (webIdentity.DSID == "" || nativeIdentity.DSID == webIdentity.DSID)
		dual := (region == "cn" || region == "global") &&
			domain.NormalizeEmail(nativeIdentity.AppleID) == account.LoginID() &&
			domain.NormalizeEmail(webIdentity.AppleID) == account.LoginID() &&
			dsidMatches && strings.EqualFold(webIdentityRegion, region)
		if dual {
			checks = append(checks, "dual_channel_aligned")
		} else {
			checks = append(checks, "dual_channel_identity_conflict")
		}
		return locale, dual, checks
	}
	aps, apsErr := s.store.GetAppleAPSDevice(ctx, account.ID)
	if apsErr != nil || !aps.Enabled || !aps.DeviceRegistered || !aps.CertNotAfter.After(s.now()) {
		return locale, false, append(checks, "dual_channel_not_ready")
	}
	dual := (region == "cn" || region == "global") && domain.NormalizeEmail(nativeIdentity.AppleID) == account.LoginID() && nativeIdentity.DSID != ""
	if dual {
		checks = append(checks, "native_aps_channel_aligned", "aps_connected")
	} else {
		checks = append(checks, "dual_channel_identity_conflict")
	}
	return locale, dual, checks
}
