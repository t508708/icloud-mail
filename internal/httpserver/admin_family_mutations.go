package httpserver

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func familyMutationFailureAuditMeta(err error) string {
	if err == nil {
		return ""
	}
	var parts []string
	var famUp *applenative.FamilyUpstreamError
	if errors.As(err, &famUp) && famUp != nil {
		if op := familyDiagnosticOperation(famUp.Operation); op != "" {
			parts = append(parts, "op="+op)
		}
		if famUp.HTTPStatus != 0 {
			parts = append(parts, "http_status="+strconv.Itoa(famUp.HTTPStatus))
		}
		if famUp.StatusCode != 0 {
			parts = append(parts, "apple_status="+strconv.Itoa(famUp.StatusCode))
		}
		if rawStatus := familyDiagnosticRawStatus(famUp.RawStatus); rawStatus != "" {
			parts = append(parts, "raw_status="+rawStatus)
		}
		if reason := familyDiagnosticReasonClass(famUp.ReasonClass); reason != "" {
			parts = append(parts, "reason_class="+reason)
		}
		if safeMsg := applenative.SanitizeFamilyStatusMessage(famUp.StatusMessage); safeMsg != "" {
			if runes := []rune(safeMsg); len(runes) > 120 {
				safeMsg = string(runes[:120])
			}
			parts = append(parts, "safe_msg="+safeMsg)
		}
	}
	var precond *applenative.FamilyPreconditionError
	if len(parts) == 0 && errors.As(err, &precond) && precond != nil {
		if check := adminDiagnosticLabel(precond.Check,
			"invalid_icloud_account", "terms_not_accepted", "organizer_payment_verification_required",
			"member_already_in_family", "family_full", "region_mismatch", "not_eligible_to_invite"); check != "" {
			parts = append(parts, "check="+check)
		}
		if precond.StatusCode != 0 {
			parts = append(parts, "apple_status="+strconv.Itoa(precond.StatusCode))
		}
	}
	if len(parts) == 0 {
		switch {
		case errors.Is(err, store.ErrNativeAccountChanged):
			parts = append(parts, "code=NATIVE_ACCOUNT_CHANGED")
		case errors.Is(err, applefamily.ErrAccountUnavailable):
			parts = append(parts, "code=NATIVE_ACCOUNT_UNAVAILABLE")
		case errors.Is(err, applefamily.ErrStoreCredentialsRequired):
			parts = append(parts, "code=STORE_CREDENTIALS_REQUIRED")
		case errors.Is(err, applenative.ErrFamilyWriteUnconfirmed):
			parts = append(parts, "code=FAMILY_WRITE_UNCONFIRMED")
		}
	}
	return strings.Join(parts, " ")
}

func (s *Server) writeFamilyMutation(c *gin.Context, id int64, action string, status int, result any, err error) {
	admin := mustSession(c)
	outcome := "success"
	meta := ""
	if err != nil {
		outcome = "failed"
		meta = familyMutationFailureAuditMeta(err)
	} else if status == http.StatusAccepted {
		outcome = "verification_required"
	}
	s.audit(c, &admin.AdminID, admin.Username, action, "account", strconv.FormatInt(id, 10), outcome, meta)
	if err != nil {
		if errors.Is(err, applefamily.ErrStoreCredentialsRequired) {
			writeAdminAPIError(c, http.StatusConflict, "STORE_CREDENTIALS_REQUIRED", "目标账号未保存 Apple 登录密码，请先在账号编辑中保存密码或手动输入一次密码")
			return
		}
		if s.writeGSAAuthDiagnosticError(c, action, err, "") {
			return
		}
		s.adminFamilyRefreshError(c, err)
		return
	}
	s.invalidateNativeHMEAvailability()
	writeAdminAPIData(c, status, result)
}

type familyAccountMutation func(context.Context, int64) (applefamily.FamilyStatus, error)

func (s *Server) requireEnabledICloudFamilyAccount(c *gin.Context, id int64) bool {
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return false
	}
	if domain.NormalizeMailboxType(account.MailboxType) != domain.MailboxTypeICloud {
		s.adminFamilyRefreshError(c, applefamily.ErrFamilyTargetInvalid)
		return false
	}
	if !account.Enabled {
		message := "账号已停用，请先启用账号"
		if strings.HasPrefix(strings.ToLower(c.GetHeader("Accept-Language")), "en") {
			message = "The account is disabled. Enable it before joining a family."
		}
		writeAdminAPIError(c, http.StatusConflict, "ACCOUNT_DISABLED", message)
		return false
	}
	return true
}

func (s *Server) adminFamilyAccountMutation(c *gin.Context, action string, mutate familyAccountMutation) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct{}
	if c.Request.ContentLength != 0 && !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := mutate(c.Request.Context(), id)
	s.writeFamilyMutation(c, id, action, http.StatusOK, result, err)
}

func (s *Server) adminAPICreateFamily(c *gin.Context) {
	s.adminFamilyAccountMutation(c, "apple_family_create", s.familyService.CreateFamily)
}

func (s *Server) adminAPIShareFamilyStorage(c *gin.Context) {
	s.adminFamilyAccountMutation(c, "apple_family_share_storage", s.familyService.ShareICloudStorage)
}

func (s *Server) adminAPIJoinFamilyStorage(c *gin.Context) {
	s.adminFamilyAccountMutation(c, "apple_family_join_storage", s.familyService.JoinSharedStorage)
}

func (s *Server) adminAPILeaveFamily(c *gin.Context) {
	s.adminFamilyAccountMutation(c, "apple_family_leave", s.familyService.LeaveFamily)
}

func (s *Server) adminAPISetFamilyStorageSource(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		StorageSource string `json:"storage_source"`
		Source        string `json:"source"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	source := strings.TrimSpace(input.StorageSource)
	if source == "" {
		source = strings.TrimSpace(input.Source)
	}
	switch source {
	case "family":
		source = "family_shared"
	case "personal":
		source = "personal_free"
	}
	if source != "family_shared" && source != "personal_free" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "storage_source must be family_shared or personal_free")
		return
	}
	account, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	previous, _ := s.store.GetFamilyStorageSource(c.Request.Context(), id)
	admin := mustSession(c)
	auditMeta := fmt.Sprintf("account=%s; from=%s; to=%s", account.Email, previous, source)
	result, err := s.familyService.SetFamilyStorageSource(c.Request.Context(), id, source)
	if err != nil {
		s.audit(c, &admin.AdminID, admin.Username, "apple_family_switch_storage_source", "account", strconv.FormatInt(id, 10), "failed", auditMeta)
		if errors.Is(err, applefamily.ErrFamilyStorageOrganizer) {
			message := "家庭组织者必须使用家庭共享存储"
			if strings.HasPrefix(strings.ToLower(c.GetHeader("Accept-Language")), "en") {
				message = "The family organizer must use shared family storage"
			}
			writeAdminAPIError(c, http.StatusBadRequest, "FAMILY_STORAGE_SOURCE_FIXED", message)
			return
		}
		if errors.Is(err, applefamily.ErrFamilyStorageSourceInvalid) {
			message := "账号当前不在可切换的家庭存储范围内"
			if strings.HasPrefix(strings.ToLower(c.GetHeader("Accept-Language")), "en") {
				message = "Account is not eligible to switch family storage source"
			}
			writeAdminAPIError(c, http.StatusBadRequest, "FAMILY_STORAGE_SOURCE_INVALID", message)
			return
		}
		if s.writeGSAAuthDiagnosticError(c, "apple_family_switch_storage_source", err, "") {
			return
		}
		s.adminFamilyRefreshError(c, err)
		return
	}
	s.audit(c, &admin.AdminID, admin.Username, "apple_family_switch_storage_source", "account", strconv.FormatInt(id, 10), "success", auditMeta)
	s.invalidateNativeHMEAvailability()
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminAPIEnableFamilyStorageSharing(c *gin.Context) {
	s.adminFamilyAccountMutation(c, "apple_family_enable_storage_sharing", s.familyService.EnableFamilyStorageSharing)
}

func (s *Server) adminAPIJoinFamilyOrganizer(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		OrganizerID         int64  `json:"organizer_account_id"`
		Password            string `json:"target_password"`
		UseSavedCredentials bool   `json:"use_saved_credentials"`
		UseLocalDeviceCode  bool   `json:"use_local_device_code"`
		AutoJoin            *bool  `json:"auto_join_storage"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !s.requireEnabledICloudFamilyAccount(c, input.OrganizerID) {
		return
	}
	if input.OrganizerID < 1 || input.OrganizerID == id {
		s.adminFamilyRefreshError(c, applefamily.ErrFamilyTargetInvalid)
		return
	}
	if input.UseSavedCredentials && !s.adminAPIRequireAccountPermission(c, input.OrganizerID, adminPermissionManageAccount) {
		return
	}
	if input.UseSavedCredentials && !input.UseLocalDeviceCode &&
		!s.adminAPIRequireAccountPermission(c, input.OrganizerID, adminPermissionApproveSignin) {
		return
	}
	ready, _ := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), id)
	if !s.adminAPIRequireAccountPermission(c, input.OrganizerID, adminPermissionWriteHMEFamily) ||
		(input.UseLocalDeviceCode || ready) && !s.adminAPIRequireAccountPermission(c, id, adminPermissionApproveSignin) {
		return
	}
	if len(input.Password) > 1024 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "目标账号的 Apple ID 密码过长")
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	autoJoin := input.AutoJoin == nil || *input.AutoJoin
	c.Set("family_target_account_id", id)
	c.Set("family_organizer_account_id", input.OrganizerID)
	result, err := s.familyService.JoinFamilyOrganizer(c.Request.Context(), id, input.OrganizerID, mustSession(c).AdminID, password, applefamily.MemberAddOptions{
		UseSavedCredentials: input.UseSavedCredentials, UseLocalDeviceCode: input.UseLocalDeviceCode, AutoJoinStorage: autoJoin,
	})
	s.writeFamilyMemberAddResult(c, id, "apple_family_join_organizer", result, err)
}

func (s *Server) adminAPIFamilyCandidates(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var target int64
	if raw, supplied := c.GetQuery("check_target_id"); supplied {
		var err error
		target, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || target <= 0 {
			s.adminFamilyRefreshError(c, applefamily.ErrFamilyTargetInvalid)
			return
		}
	}
	result, err := s.familyService.GetFamilyCandidates(c.Request.Context(), id, target)
	if err != nil {
		s.adminFamilyRefreshError(c, err)
		return
	}
	if len(result.Candidates) > 0 && s.store != nil {
		ids := make([]int64, 0, len(result.Candidates))
		for _, cand := range result.Candidates {
			if cand.AccountID > 0 {
				ids = append(ids, cand.AccountID)
			}
		}
		counts, countErr := s.store.AliasCountPairsByAccountIDs(c.Request.Context(), ids)
		if countErr != nil {
			s.writeAdminAPIInternalError(c, countErr)
			return
		}
		for i := range result.Candidates {
			if pair, ok := counts[result.Candidates[i].AccountID]; ok {
				result.Candidates[i].AliasCount = pair[0]
				result.Candidates[i].DisabledAliasCount = pair[1]
			}
		}
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminAPIAddFamilyMember(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		TargetID            int64  `json:"target_account_id"`
		Password            string `json:"target_password"`
		AutoJoin            bool   `json:"auto_join_storage"`
		UseSavedCredentials bool   `json:"use_saved_credentials"`
		UseLocalDeviceCode  bool   `json:"use_local_device_code"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if !s.requireEnabledICloudFamilyAccount(c, input.TargetID) {
		return
	}
	if input.UseSavedCredentials && !s.adminAPIRequireAccountPermission(c, input.TargetID, adminPermissionManageAccount) {
		return
	}
	if input.UseSavedCredentials && !input.UseLocalDeviceCode &&
		!s.adminAPIRequireAccountPermission(c, input.TargetID, adminPermissionApproveSignin) {
		return
	}
	ready, _ := s.familyService.LocalDeviceCodeEligible(c.Request.Context(), input.TargetID)
	if (input.UseLocalDeviceCode || ready) && !s.adminAPIRequireAccountPermission(c, input.TargetID, adminPermissionApproveSignin) {
		return
	}
	if len(input.Password) > 1024 {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "目标账号的 Apple ID 密码过长")
		return
	}
	password := []byte(input.Password)
	input.Password = ""
	defer clear(password)
	c.Set("family_target_account_id", input.TargetID)
	result, err := s.familyService.StartFamilyMemberAddWithOptions(c.Request.Context(), id, input.TargetID, mustSession(c).AdminID, password, applefamily.MemberAddOptions{
		UseSavedCredentials: input.UseSavedCredentials, UseLocalDeviceCode: input.UseLocalDeviceCode, AutoJoinStorage: input.AutoJoin,
	})
	s.writeFamilyMemberAddResult(c, id, "apple_family_member_add", result, err)
}

func (s *Server) adminAPIRequestFamilyMemberAddCode(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string `json:"challenge_id"`
		Method      string `json:"method"`
		PhoneID     int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if targetID := s.familyService.MemberAddTarget(id, mustSession(c).AdminID, input.ChallengeID); targetID > 0 {
		c.Set("family_target_account_id", targetID)
		if !s.adminAPIRequireAccountPermission(c, targetID, adminPermissionWriteHMEFamily) {
			return
		}
	}
	result, err := s.familyService.RequestFamilyMemberAddCode(c.Request.Context(), id, mustSession(c).AdminID, input.ChallengeID, input.Method, input.PhoneID)
	s.writeFamilyMemberAddResult(c, id, "apple_family_member_code_request", result, err)
}

func (s *Server) writeFamilyMemberAddResult(c *gin.Context, id int64, action string, result applefamily.MemberAddResult, err error) {
	if result.Status == "two_factor_required" && err == nil {
		s.writeFamilyMutation(c, id, action, http.StatusAccepted, result, nil)
		return
	}
	s.writeFamilyMutation(c, id, action, http.StatusOK, result, err)
}

func (s *Server) adminAPIVerifyAddFamilyMember(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		ChallengeID string  `json:"challenge_id"`
		Code        string  `json:"code"`
		Method      *string `json:"method"`
		PhoneID     *int    `json:"phone_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if len(input.Code) != 6 || strings.ContainsFunc(input.Code, func(r rune) bool { return r < '0' || r > '9' }) {
		s.adminFamilyRefreshError(c, applenative.ErrVerificationCode)
		return
	}
	defer func() { input.Code = "" }()
	if targetID := s.familyService.MemberAddTarget(id, mustSession(c).AdminID, input.ChallengeID); targetID > 0 {
		c.Set("family_target_account_id", targetID)
		if !s.adminAPIRequireAccountPermission(c, targetID, adminPermissionWriteHMEFamily) {
			return
		}
	}
	result, err := s.familyService.VerifyFamilyMemberAddWithMethod(c.Request.Context(), id, mustSession(c).AdminID, input.ChallengeID, input.Code, input.Method, input.PhoneID)
	input.Code = ""
	s.writeFamilyMemberAddResult(c, id, "apple_family_member_verify", result, err)
}

func (s *Server) adminAPIRemoveFamilyMember(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		MemberEmail string `json:"member_apple_id"`
		MemberKey   string `json:"member_key"`
		TargetID    int64  `json:"target_account_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	input.MemberEmail = strings.TrimSpace(input.MemberEmail)
	input.MemberKey = strings.TrimSpace(input.MemberKey)
	if len(input.MemberEmail) > 320 || len(input.MemberKey) > 64 || input.TargetID < 0 {
		s.adminFamilyRefreshError(c, applefamily.ErrFamilyTargetInvalid)
		return
	}
	result, err := s.familyService.RemoveFamilyMember(c.Request.Context(), id, input.TargetID, input.MemberEmail, input.MemberKey)
	s.writeFamilyMutation(c, id, "apple_family_member_remove", http.StatusOK, result, err)
}

func (s *Server) adminAPICreateFamilyInvitation(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		TargetID int64 `json:"target_account_id"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	result, err := s.familyService.CreateFamilyInvitation(c.Request.Context(), id, input.TargetID, mustSession(c).AdminID)
	s.writeFamilyMutation(c, id, "apple_family_invite_create", http.StatusOK, result, err)
}

func (s *Server) adminAPIListFamilyInvitations(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	result, err := s.familyService.ListFamilyInvitations(c.Request.Context(), id, mustSession(c).AdminID)
	if err != nil {
		s.adminFamilyRefreshError(c, err)
		return
	}
	writeAdminAPIData(c, http.StatusOK, result)
}

func (s *Server) adminAPIAcceptFamilyInvitation(c *gin.Context) {
	id, ok := s.adminFamilyAccount(c)
	if !ok {
		return
	}
	var input struct {
		InvitationID string `json:"invitation_id"`
		ExternalCode string `json:"invitation_code"`
	}
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.ExternalCode != "" && input.InvitationID == "" {
		code := []byte(strings.TrimSpace(input.ExternalCode))
		input.ExternalCode = ""
		defer clear(code)
		result, err := s.familyService.AcceptExternalFamilyInvitation(c.Request.Context(), id, code)
		s.writeFamilyMutation(c, id, "apple_family_invite_accept", http.StatusOK, result, err)
		return
	}
	if input.ExternalCode != "" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "请选择一条邀请或填写一个邀请码")
		return
	}
	if _, err := hex.DecodeString(input.InvitationID); len(input.InvitationID) != 32 || err != nil {
		s.adminFamilyRefreshError(c, applefamily.ErrInvitationExpired)
		return
	}
	result, err := s.familyService.AcceptFamilyInvitation(c.Request.Context(), id, mustSession(c).AdminID, input.InvitationID)
	s.writeFamilyMutation(c, id, "apple_family_invite_accept", http.StatusOK, result, err)
}
