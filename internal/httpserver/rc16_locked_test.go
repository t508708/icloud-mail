package httpserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-yaml"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestRC16LockedBucket(t *testing.T) {
	srv := &Server{now: time.Now}
	a := domain.Account{ID: 91, MailboxType: domain.MailboxTypeICloud, AccountRole: domain.AccountRolePrimary}
	sig := store.AccountHealthSignals{RiskState: domain.RiskStateFrozenLocked, RiskReasonCode: "APPLE_ACCOUNT_LOCKED", RiskReasonDetail: "locked", NativeStatus: "authenticated"}
	for _, enabled := range []bool{true, false} {
		a.Enabled = enabled
		item := srv.accountHealth(a, sig, time.Now())
		if item.bucket != "locked" || item.inspectable() {
			t.Fatal(item)
		}
	}
	list, signals, states := accountHealthListAccountsFunc, accountHealthListSignalsFunc, accountHealthPageStatesFunc
	defer func() {
		accountHealthListAccountsFunc = list
		accountHealthListSignalsFunc = signals
		accountHealthPageStatesFunc = states
	}()
	accountHealthListAccountsFunc = func(*Server, context.Context) ([]domain.Account, error) { return []domain.Account{a}, nil }
	accountHealthListSignalsFunc = func(*Server, context.Context, time.Time) (map[int64]store.AccountHealthSignals, error) {
		return map[int64]store.AccountHealthSignals{91: sig}, nil
	}
	accountHealthPageStatesFunc = func(*Server, context.Context, []int64) (map[int64]store.AccountPageState, error) {
		return map[int64]store.AccountPageState{91: {NativeAuthenticated: true, NativeStatus: "authenticated"}}, nil
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/api/v1/admin/accounts?health_bucket=locked", nil)
	c.Set(sessionKey, domain.Session{AdminID: 1})
	c.Set(adminGrantSnapshotKey, &adminGrantSnapshot{adminID: 1, configured: true, permissions: map[int64]map[string]bool{0: {adminPermissionView: true}}})
	srv.adminAPIListAccountsByHealth(c, "", "", "", 10, 0)
	var response struct {
		Data struct{ Items []adminAPIAccountDTO }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Data.Items) != 1 {
		t.Fatal(w.Body.String())
	}
	dto := response.Data.Items[0]
	if dto.Enabled || !dto.AccountLocked || dto.HealthBucket != "locked" || dto.NativeAuthenticated || dto.NativeSessionStatus != "locked" || dto.WebKeepalive == nil || dto.WebKeepalive.Enabled || dto.WebKeepalive.Status != "locked" || dto.RiskReasonCode != sig.RiskReasonCode || dto.RiskReasonDetail != sig.RiskReasonDetail {
		t.Fatalf("%+v", dto)
	}
}

func TestRC16LockedOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Enum       []string           `yaml:"enum"`
		Required   []string           `yaml:"required"`
		Properties map[string]*schema `yaml:"properties"`
	}
	var spec struct {
		Components struct {
			Schemas map[string]schema `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	schemas := spec.Components.Schemas
	counts := schemas["AdminAccountHealthSummary"].Properties["counts"]
	if counts == nil || !slices.Contains(counts.Required, "locked") || counts.Properties["locked"] == nil || !slices.Contains(schemas["AccountHealthBucket"].Enum, "locked") {
		t.Fatal("missing locked counts")
	}
	for _, name := range []string{"AdminAccount", "DeviceFirstReadiness", "AdminAppleNativeStatus"} {
		for _, key := range []string{"account_locked", "risk_state", "risk_reason_code", "risk_reason_detail"} {
			if schemas[name].Properties[key] == nil {
				t.Errorf("%s.%s missing", name, key)
			}
		}
	}
}
