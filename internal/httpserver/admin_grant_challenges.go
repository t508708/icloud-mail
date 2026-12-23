package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/store"
)

func (s *Server) adminAPIChallengeGrantPolicy(c *gin.Context, repository any) (int64, []string, bool) {
	repo, ok := repository.(interface {
		GetAuthChallenge(context.Context, string) (store.AuthChallenge, error)
	})
	if !ok {
		s.writeAdminAPIInternalError(c, errors.New("challenge authorization repository unavailable"))
		c.Abort()
		return 0, nil, false
	}
	var challengeID string
	for _, parameter := range c.Params {
		if parameter.Key == "id" || parameter.Key == "challenge_id" || parameter.Key == "challengeID" {
			challengeID = parameter.Value
			break
		}
	}
	row, err := repo.GetAuthChallenge(c.Request.Context(), challengeID)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		c.Abort()
		return 0, nil, false
	}
	if row.AccountID <= 0 {
		s.adminAPIDenyResourcePermission(c, 0, "challenge_account")
		return 0, nil, false
	}
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
		return row.AccountID, []string{adminPermissionView}, true
	}
	switch row.Purpose {
	case "aps_approval", "circle_pairing":
		if strings.HasSuffix(c.FullPath(), "/approve") || strings.HasSuffix(c.FullPath(), "/deny") {
			return row.AccountID, []string{adminPermissionApproveSignin}, true
		}
	case "store_login", "native_login", "device_onboard", "account_web", "icloud_web", "family_member_add":
		permission := adminPermissionManageAccount
		if row.Purpose == "store_login" {
			permission = adminPermissionManageBilling
		} else if row.Purpose == "family_member_add" {
			permission = adminPermissionWriteHMEFamily
		}
		if strings.HasSuffix(c.FullPath(), "/code") {
			return row.AccountID, []string{permission}, true
		}
		if strings.HasSuffix(c.FullPath(), "/submit-code") || strings.HasSuffix(c.FullPath(), "/submit") {
			permissions := []string{permission}
			body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, adminAPIMaxJSONBytes))
			if err != nil {
				writeAdminAPIJSONDecodeError(c, err)
				c.Abort()
				return 0, nil, false
			}
			c.Request.Body = io.NopCloser(bytes.NewReader(body))
			// Resolve the field exactly as the later struct decode will:
			// case-insensitively, and refusing ambiguous duplicates.
			raw, exists, err := adminAPIJSONObjectField(body, "use_local_device_code")
			if err != nil {
				writeAdminAPIJSONObjectError(c, err)
				c.Abort()
				return 0, nil, false
			}
			if exists {
				var local bool
				if err := json.Unmarshal(raw, &local); err != nil {
					writeAdminAPIJSONDecodeError(c, err)
					c.Abort()
					return 0, nil, false
				}
				if local {
					permissions = append(permissions, adminPermissionApproveSignin)
				}
			}
			return row.AccountID, permissions, true
		}
	}
	s.adminAPIDenyResourcePermission(c, row.AccountID, "challenge_action")
	return 0, nil, false
}

func (s *Server) adminAPIAuthorizeGrantTarget(c *gin.Context, snapshot *adminGrantSnapshot, permission string) bool {
	var targetID int64
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead {
		if raw := c.Query("check_target_id"); raw != "" {
			var err error
			targetID, err = strconv.ParseInt(raw, 10, 64)
			if err != nil || targetID <= 0 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "目标账号无效")
				c.Abort()
				return false
			}
		}
	} else {
		// Restore the bounded body so the existing handler still performs its
		// complete schema and content-type validation before any side effect.
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, adminAPIMaxJSONBytes))
		if err != nil {
			writeAdminAPIJSONDecodeError(c, err)
			c.Abort()
			return false
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		// The handler decodes with encoding/json (case-insensitive, last
		// duplicate wins). Authorize the identical value, and refuse objects
		// that two parsers could read differently.
		raw, exists, err := adminAPIJSONObjectField(body, "target_account_id")
		if err != nil {
			writeAdminAPIJSONObjectError(c, err)
			c.Abort()
			return false
		}
		if exists {
			if err := json.Unmarshal(raw, &targetID); err != nil || targetID < 0 {
				writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "目标账号无效")
				c.Abort()
				return false
			}
		}
	}
	// Email-only member removal can touch any account and requires an explicit
	// global permission when fine-grained authorization is configured.
	if !snapshot.allows(targetID, permission) {
		s.adminAPIDenyResourcePermission(c, targetID, permission)
		return false
	}
	return true
}

func writeAdminAPIJSONObjectError(c *gin.Context, err error) {
	if errors.Is(err, errAmbiguousJSONKey) {
		writeAdminAPIError(c, http.StatusBadRequest, "INVALID_JSON", "JSON 请求体包含重复或仅大小写不同的字段")
		return
	}
	writeAdminAPIJSONDecodeError(c, err)
}
