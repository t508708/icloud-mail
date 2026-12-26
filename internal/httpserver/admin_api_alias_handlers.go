package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func (s *Server) adminAPIRotateAllAliasCredentials(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var input adminAPIRotateAllCredentialsRequest
	if !decodeAdminAPIJSON(c, &input) {
		return
	}
	if input.Confirmation != "ROTATE_ALL" {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", "confirmation 必须为 ROTATE_ALL")
		return
	}

	session := mustSession(c)
	limiterKey := strconv.FormatInt(session.AdminID, 10) + "|" + c.ClientIP()
	if s.credentialRotationLimiter == nil ||
		!s.credentialRotationLimiter.Allow(limiterKey) {
		writeAdminAPIError(c, http.StatusTooManyRequests, "RATE_LIMITED", "请求过于频繁，请稍后再试")
		return
	}
	admin, err := s.store.GetAdminByID(c.Request.Context(), session.AdminID)
	if errors.Is(err, store.ErrNotFound) || (err == nil &&
		admin.PasswordVersion != session.PasswordVersion) {
		s.clearSessionCookies(c)
		writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
		return
	}
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	if input.CurrentPassword == "" ||
		bcrypt.CompareHashAndPassword(
			[]byte(admin.PasswordHash), []byte(input.CurrentPassword),
		) != nil {
		s.audit(
			c, &session.AdminID, session.Username,
			"rotate_all_credentials", "alias", "all", "failed",
			"current_password_invalid",
		)
		writeAdminAPIError(c, http.StatusUnauthorized, "CURRENT_PASSWORD_INVALID", "当前密码不正确")
		return
	}

	endRotation, rotationOK := s.beginAliasDeletionCredentialRotation()
	if !rotationOK {
		writeAdminAPIError(c, http.StatusConflict, "BATCH_DELETE_IN_PROGRESS", "后台删除任务正在运行，请完成后再轮换凭证")
		return
	}
	defer endRotation()
	finishDrain, drained := s.drainCredentialPublications(c, "*")
	if !drained {
		return
	}
	defer finishDrain()
	if err := s.credentialRotationMu.LockContext(c.Request.Context()); err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	defer s.credentialRotationMu.Unlock()

	rawSession, cookieErr := c.Cookie(sessionCookie)
	currentSession, sessionErr := s.store.GetSessionByHash(
		c.Request.Context(), secure.HashToken(rawSession),
	)
	if cookieErr != nil || rawSession == "" || errors.Is(sessionErr, store.ErrNotFound) ||
		(sessionErr == nil && (currentSession.AdminID != session.AdminID ||
			currentSession.PasswordVersion != session.PasswordVersion)) {
		s.clearSessionCookies(c)
		writeAdminAPIError(c, http.StatusUnauthorized, "SESSION_EXPIRED", "登录会话已失效")
		return
	}
	if sessionErr != nil {
		s.writeAdminAPIInternalError(c, sessionErr)
		return
	}

	summary, err := s.store.RotateAllAliasCredentialsWithAudit(
		c.Request.Context(), session.AdminID, session.PasswordVersion, domain.AuditLog{
			AdminID:      &session.AdminID,
			Username:     session.Username,
			Action:       "rotate_all_credentials",
			ResourceType: "alias",
			ResourceID:   "all",
			Result:       "success",
			IP:           c.ClientIP(),
			RequestID:    requestID(c),
		})
	if err != nil {
		if errors.Is(err, store.ErrCredentialsChanged) {
			s.clearSessionCookies(c)
			writeAdminAPIError(c, http.StatusConflict, "CREDENTIALS_CHANGED", "登录凭据已更新，请重新登录")
			return
		}
		s.writeAdminAPIInternalError(c, err)
		return
	}
	s.clearSessionCookies(c)
	writeAdminAPIData(c, http.StatusOK, gin.H{
		"total":                     summary.Total,
		"rotated":                   summary.Rotated,
		"migrated_legacy":           summary.MigratedLegacy,
		"rotated_v2":                summary.RotatedV2,
		"rotated_pending":           summary.RotatedPending,
		"reauthentication_required": true,
	})
}

func (s *Server) adminAPIRotateAliasCredentials(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	finishDrain, drained := s.drainCredentialPublications(c, "alias:"+strconv.FormatInt(id, 10))
	if !drained {
		return
	}
	defer finishDrain()
	if _, err := s.store.GetAlias(c.Request.Context(), id); err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	alias, err := s.store.RotateAliasCredentials(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrAliasConfirmationPending) {
			writeAdminAPIAliasConfirmationPending(c)
		} else if errors.Is(err, store.ErrAliasCredentialMode) {
			writeAdminAPIError(c, http.StatusConflict, "ALIAS_CREDENTIAL_MODE_UNSUPPORTED", "旧版隐私邮箱只支持轮换 API Key")
		} else {
			s.writeAdminAPIStoreReadError(c, err)
		}
		return
	}
	aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "rotate_credentials", "alias", strconv.FormatInt(id, 10), "success", "")
	c.Header("Cache-Control", "no-store")
	c.Set(publicationCommittedKey, true)
	writeAdminAPIData(c, http.StatusOK, aliasDTO)
}

// adminAPIRotateAliasKey preserves the original route and one-time response.
// It replaces only the API key; v2 IMAP/OAuth credentials remain valid.
func (s *Server) adminAPIRotateAliasKey(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	finishDrain, drained := s.drainCredentialPublications(c, "alias:"+strconv.FormatInt(id, 10))
	if !drained {
		return
	}
	defer finishDrain()
	if _, err := s.store.GetAlias(c.Request.Context(), id); err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	rawKey, hash, prefix, err := secure.NewAPIKey()
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	alias, err := s.store.RotateAliasAPIKeyWithRawKey(c.Request.Context(), id, hash, prefix, rawKey)
	if err != nil {
		if errors.Is(err, store.ErrAliasConfirmationPending) {
			writeAdminAPIAliasConfirmationPending(c)
			return
		}
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	aliasDTO, err := s.adminAPIAliasFromDomain(alias, c)
	if err != nil {
		s.writeAdminAPIInternalError(c, err)
		return
	}
	session := mustSession(c)
	s.audit(c, &session.AdminID, session.Username, "rotate_key", "alias", strconv.FormatInt(id, 10), "success", "")
	c.Header("Cache-Control", "no-store")
	c.Set(publicationCommittedKey, true)
	writeAdminAPIData(c, http.StatusOK, adminAPIOneTimeKeyDTO{Alias: aliasDTO, APIKey: rawKey})
}

func (s *Server) adminAPIDeleteAlias(c *gin.Context) {
	id, ok := adminAPIParseID(c)
	if !ok {
		return
	}
	alias, err := s.store.GetAlias(c.Request.Context(), id)
	if err != nil {
		s.writeAdminAPIStoreReadError(c, err)
		return
	}
	if adminAPIAliasConfirmationPending(alias) {
		writeAdminAPIAliasConfirmationPending(c)
		return
	}
	if s.adminAPIDeleteCustomAlias(c, alias) {
		return
	}
	adminSession := mustSession(c)
	hme := s.hmeSyncSnapshot()
	if hme == nil {
		s.adminAPIFinishAppleAliasDeleteFailure(c, adminSession, id, adminAPIAppleServiceUnavailable())
		return
	}
	if err := hme.DeleteAlias(c.Request.Context(), id); err != nil {
		if errors.Is(err, store.ErrAliasConfirmationPending) {
			writeAdminAPIAliasConfirmationPending(c)
		} else {
			apiErr := classifyAdminAPIAppleError(err)
			if errors.Is(err, store.ErrNotFound) && apiErr.Status == http.StatusNotFound {
				writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "隐私邮箱不存在")
			} else {
				s.adminAPIFinishAppleAliasDeleteFailure(c, adminSession, id, apiErr)
			}
		}
		return
	}
	s.audit(c, &adminSession.AdminID, adminSession.Username, "delete", "alias", strconv.FormatInt(id, 10), "success", "")
	c.Status(http.StatusNoContent)
}

func adminAPIListPage(c *gin.Context) (int, int, bool) {
	limit, ok := adminAPIQueryInt(c, "limit", adminAPIDefaultPageLimit, 1, adminAPIMaxPageLimit)
	if !ok {
		return 0, 0, false
	}
	offset, ok := adminAPIQueryInt(c, "offset", 0, 0, adminAPIMaxPageOffset)
	if !ok {
		return 0, 0, false
	}
	return limit, offset, true
}

func adminAPIPagination(limit, offset, total int) gin.H {
	if total < 0 {
		total = 0
	}
	hasMore := offset < total && total-offset > limit
	return gin.H{
		"limit":    limit,
		"offset":   offset,
		"total":    total,
		"has_more": hasMore,
	}
}

func adminAPIQueryInt(c *gin.Context, name string, fallback, minimum, maximum int) (int, bool) {
	raw := strings.TrimSpace(c.Query(name))
	if raw == "" {
		return fallback, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		writeAdminAPIError(c, http.StatusBadRequest, "VALIDATION_FAILED", fmt.Sprintf("%s 参数无效", name))
		return 0, false
	}
	return value, true
}

func adminAPIParseID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return 0, false
	}
	return id, true
}

func decodeAdminAPIJSON(c *gin.Context, destination any) bool {
	return decodeAdminAPIJSONWithLimit(c, destination, adminAPIMaxJSONBytes)
}

func adminAPIJSONLimitKiB(maxBytes int64) int64 {
	if maxBytes <= 0 {
		maxBytes = adminAPIMaxJSONBytes
	}
	return (maxBytes + 1023) / 1024
}

func decodeAdminAPIJSONWithLimit(c *gin.Context, destination any, maxBytes int64) bool {
	if maxBytes <= 0 {
		maxBytes = adminAPIMaxJSONBytes
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		writeAdminAPIError(c, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "请求必须使用 application/json")
		return false
	}
	if c.Request.ContentLength > maxBytes {
		writeAdminAPIError(c, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("JSON 请求体不能超过 %d KiB", adminAPIJSONLimitKiB(maxBytes)))
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes))
	if err != nil {
		writeAdminAPIJSONDecodeErrorWithLimit(c, err, maxBytes)
		return false
	}
	// Authorization middleware inspects raw JSON before this decoder runs.
	// encoding/json matches field names case-insensitively and keeps the last
	// duplicate, so ambiguous objects could be read differently by the two
	// layers. Refuse them outright for every struct-shaped request body.
	if adminAPIDecodesIntoStruct(destination) {
		if _, _, ambiguityErr := adminAPIJSONObjectField(body, ""); errors.Is(ambiguityErr, errAmbiguousJSONKey) {
			writeAdminAPIError(c, http.StatusBadRequest, "INVALID_JSON", "JSON 请求体包含重复或仅大小写不同的字段")
			return false
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		writeAdminAPIJSONDecodeErrorWithLimit(c, err, maxBytes)
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeAdminAPIJSONDecodeErrorWithLimit(c, err, maxBytes)
		return false
	}
	return true
}

var errAmbiguousJSONKey = errors.New("ambiguous JSON object key")

func adminAPIDecodesIntoStruct(destination any) bool {
	t := reflect.TypeOf(destination)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t != nil && t.Kind() == reflect.Struct
}

// adminAPIJSONFoldKey maps a key to the canonical member of its Unicode
// simple-folding orbit, the same equivalence encoding/json uses to match
// object keys to struct fields.
func adminAPIJSONFoldKey(key string) string {
	var out strings.Builder
	out.Grow(len(key))
	for _, r := range key {
		least := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < least {
				least = next
			}
		}
		out.WriteRune(least)
	}
	return out.String()
}

// adminAPIJSONObjectField scans the top-level members of a JSON object. It
// returns errAmbiguousJSONKey when two members would bind to the same struct
// field (exact duplicates or case variants). When name is non-empty it also
// returns the raw value of the member matching name under case folding, which
// is exactly what a subsequent struct decode would use. Syntax errors are
// returned as-is; a JSON null or non-object yields no field and no error.
func adminAPIJSONObjectField(body []byte, name string) (json.RawMessage, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil {
		return nil, false, err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return nil, false, nil
	}
	wanted := adminAPIJSONFoldKey(name)
	seen := make(map[string]struct{})
	var found json.RawMessage
	exists := false
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, false, err
		}
		key, _ := keyToken.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, false, err
		}
		folded := adminAPIJSONFoldKey(key)
		if _, duplicate := seen[folded]; duplicate {
			return nil, false, errAmbiguousJSONKey
		}
		seen[folded] = struct{}{}
		if name != "" && folded == wanted {
			found, exists = value, true
		}
	}
	return found, exists, nil
}

func writeAdminAPIJSONDecodeError(c *gin.Context, err error) {
	writeAdminAPIJSONDecodeErrorWithLimit(c, err, adminAPIMaxJSONBytes)
}

func writeAdminAPIJSONDecodeErrorWithLimit(c *gin.Context, err error, maxBytes int64) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeAdminAPIError(c, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", fmt.Sprintf("JSON 请求体不能超过 %d KiB", adminAPIJSONLimitKiB(maxBytes)))
		return
	}
	writeAdminAPIError(c, http.StatusBadRequest, "INVALID_JSON", "JSON 请求体格式错误或包含未知字段")
}

func writeAdminAPIData(c *gin.Context, status int, data any) {
	c.JSON(status, gin.H{"data": data})
}

func writeAdminAPIError(c *gin.Context, status int, code, message string) {
	writeErrorEnvelope(c, status, code, message, nil)
}

func writeAdminAPIAliasConfirmationPending(c *gin.Context) {
	writeAdminAPIError(c, http.StatusConflict, "ALIAS_CONFIRMATION_PENDING", "该隐私邮箱正在等待 Apple 目录确认，暂时不能修改或删除")
}

func (s *Server) writeCanceledAdminRead(c *gin.Context) bool {
	r := c.Request
	if r == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) || !errors.Is(r.Context().Err(), context.Canceled) {
		return false
	}
	c.Set("client_canceled", true)
	s.logger.Info("后台 JSON API 请求已随客户端断开取消", "request_id", requestID(c))
	writeAdminAPIError(c, 499, "CLIENT_CLOSED_REQUEST", "客户端已断开连接")
	return true
}

func (s *Server) writeAdminAPIInternalError(c *gin.Context, err error) {
	if s.writeCanceledAdminRead(c) {
		return
	}
	s.logger.Error("后台 JSON API 请求失败", "error", err, "request_id", requestID(c))
	writeAdminAPIError(c, http.StatusInternalServerError, "INTERNAL_ERROR", "请求处理失败，请稍后重试")
}

func (s *Server) writeAdminAPIStoreReadError(c *gin.Context, err error) {
	if errors.Is(err, store.ErrNotFound) {
		writeAdminAPIError(c, http.StatusNotFound, "NOT_FOUND", "资源不存在")
		return
	}
	s.writeAdminAPIInternalError(c, err)
}

func adminAPIUniqueConstraint(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}
