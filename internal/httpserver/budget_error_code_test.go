package httpserver

import (
	"net/http"
	"testing"
	"time"

	"icloud-api/internal/store"
)

func TestBudgetErrorUsesDedicatedCode(t *testing.T) {
	now := time.Now()
	got := classifyAdminAPIAppleError(&store.AppleCreationBudgetError{Now: now, Until: now.Add(30 * time.Second)})
	if got.Status != http.StatusTooManyRequests || got.Code != "APPLE_CREATION_BUDGET_WAIT" {
		t.Fatalf("unexpected classification: %+v", got)
	}
	for _, code := range []string{"APPLE_CREATION_BUDGET_WAIT", "HME_CONNECTION_RETRY_WAIT", "ALIAS_CONFIRMATION_PENDING"} {
		zh, en := localizeAPIErrorMessage(code, "")
		if zh == "请求失败" || en == "Request failed" {
			t.Fatalf("missing bilingual fallback for %s", code)
		}
	}
}
