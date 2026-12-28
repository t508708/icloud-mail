package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/secure"
	"icloud-api/internal/store"
)

func TestRC19_WriteGSAAuthDiagnosticErrorMinus27589(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name string
		err  error
	}{
		{"raw_gsa_status_27589", &applenative.GSAStatusError{Code: -27589}},
		{"upstream_gsa_status_27589", &applenative.GSAStatusError{Code: -27589, Kind: applenative.ErrUpstreamService}},
		{"gsa_auth_diag_27589", &applenative.GSAAuthError{Stage: "verify_code", HTTPStatus: http.StatusOK, AppleErrorCode: "-27589", Err: applenative.ErrUpstreamService}},
		{"gsa_auth_diag_27589_wrapping_verif_err", &applenative.GSAAuthError{Stage: "verify_code", HTTPStatus: http.StatusOK, AppleErrorCode: "-27589", Err: applenative.ErrVerificationCode}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/admin/accounts/1/family/members/add", nil)

			s := &Server{}
			if !s.writeGSAAuthDiagnosticError(c, "apple_family_member_add", tc.err, "") {
				t.Fatalf("expected writeGSAAuthDiagnosticError to handle %s", tc.name)
			}
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("expected 422, got %d body=%s", w.Code, w.Body.String())
			}
			var body struct {
				Error struct {
					Code    string         `json:"code"`
					Message string         `json:"message"`
					Details map[string]any `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Error.Code != "APPLE_NATIVE_UPSTREAM_REJECTED" {
				t.Fatalf("unexpected error code: %q", body.Error.Code)
			}
			if !strings.Contains(body.Error.Message, "-27589") || !strings.Contains(body.Error.Message, "验证码") {
				t.Fatalf("expected actionable Chinese message for -27589, got %q", body.Error.Message)
			}
			if body.Error.Details["apple_error_code"] != "-27589" {
				t.Fatalf("expected details.apple_error_code=-27589, got %+v", body.Error.Details)
			}
		})
	}
}

func TestRC19_PublicWebmailStorageFullAndSyncWarnings(t *testing.T) {
	en := localizePublicSyncWarning(publicStorageFullWarningZH, "en-US")
	if !strings.Contains(en, "ICLOUD_STORAGE_FULL") || !strings.Contains(strings.ToLower(en), "storage is full") {
		t.Fatalf("unexpected EN storage full warning: %q", en)
	}
	zh := localizePublicSyncWarning(publicStorageFullWarningZH, "zh-CN")
	if !strings.Contains(zh, "ICLOUD_STORAGE_FULL") {
		t.Fatalf("unexpected ZH storage full warning: %q", zh)
	}
	for _, raw := range []string{publicQuarantinedWarningZH, syncTimeoutWarningZH, syncDeferredWarningZH} {
		localized := localizePublicSyncWarning(raw, "en-US")
		if localized == "" || localized == raw {
			t.Fatalf("expected EN translation for %q, got %q", raw, localized)
		}
	}
}

func TestRC19_StorageFullSyncWarningBoundaryAndHasSavedPasswordHelper(t *testing.T) {
	cipher, err := secure.NewCipher([]byte("rc19-test-master-secret-key-32by"))
	if err != nil {
		t.Fatalf("secure.NewCipher: %v", err)
	}

	fullHealth := store.AccountStorageHealth{
		Known:      true,
		Full:       true,
		OverQuota:  true,
		SharedPool: true,
		TotalBytes: 53687091200,
		UsedBytes:  53687091200,
	}
	adminWarn := formatStorageFullSyncWarning(fullHealth, true)
	if !strings.Contains(adminWarn, "[ICLOUD_STORAGE_FULL]") || !strings.Contains(adminWarn, "家庭共享") || !strings.Contains(adminWarn, "50.0 GB") {
		t.Fatalf("admin storage warning should include shared pool usage detail, got %q", adminWarn)
	}
	publicWarn := formatStorageFullSyncWarning(fullHealth, false)
	if publicWarn != publicStorageFullWarningZH || strings.Contains(publicWarn, "50.0 GB") || strings.Contains(publicWarn, "家庭共享") {
		t.Fatalf("public storage warning must be strictly redacted, got %q", publicWarn)
	}
	if got := formatStorageFullSyncWarning(store.AccountStorageHealth{Known: true, Full: false}, true); got != "" {
		t.Fatalf("non-full storage must not emit warning, got %q", got)
	}

	acc := domain.Account{
		ID:           42,
		Email:        "saved@icloud.com",
		AppleLoginID: "saved@icloud.com",
		Enabled:      true,
	}
	s := &Server{cipher: cipher}
	ct, err := cipher.EncryptAccountAutoLoginV2(acc.ID, acc.AppleLoginID, secure.AccountAutoLoginCredentials{
		Password:   "TestPass!123",
		CodeSource: domain.AutoLoginCodeSourceTrustedDeviceLocal,
	})
	if err != nil {
		t.Fatalf("EncryptAccountAutoLoginV2: %v", err)
	}
	if !s.hasSavedPasswordFromCiphertext(acc, ct) {
		t.Fatal("hasSavedPasswordFromCiphertext must return true for valid encrypted password")
	}
	disabledAcc := acc
	disabledAcc.Enabled = false
	if s.hasSavedPasswordFromCiphertext(disabledAcc, ct) {
		t.Fatal("hasSavedPasswordFromCiphertext must return false for disabled account")
	}
	if s.hasSavedPasswordFromCiphertext(acc, "") {
		t.Fatal("hasSavedPasswordFromCiphertext must return false for empty ciphertext")
	}
	if s.hasSavedPasswordFromCiphertext(acc, "corrupted-ciphertext") {
		t.Fatal("hasSavedPasswordFromCiphertext must return false for corrupted ciphertext")
	}
}
