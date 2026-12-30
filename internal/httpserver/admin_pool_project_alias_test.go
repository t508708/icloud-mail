package httpserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"icloud-api/internal/domain"
	"icloud-api/internal/store"
)

func TestPoolProjectClaimRoutePolicyAndPublicationRequirements(t *testing.T) {
	policy := adminResourceRoutePolicy("POST", "/pool/projects/:clientID/mailboxes/claim")
	if len(policy.permissions) != 1 || policy.permissions[0] != adminPermissionManageKeys {
		t.Fatalf("unexpected route policy for claim endpoint: %+v", policy)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	var required bool
	r.POST("/admin/api/v1/pool/projects/:clientID/mailboxes/claim", func(c *gin.Context) {
		required = adminAPICredentialPublicationRequired(c)
		c.Status(http.StatusOK)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/api/v1/pool/projects/proj1/mailboxes/claim", nil)
	r.ServeHTTP(rec, req)
	if !required {
		t.Fatal("expected POST /pool/projects/:clientID/mailboxes/claim to require credential publication guard")
	}
}

func TestAdminProjectAliasMatchesPublicationSharedAndClaimed(t *testing.T) {
	hash := []byte("01234567890123456789012345678901")
	alias := domain.Alias{ID: 10, AccountID: 3, Address: "a@icloud.com", APIKeyHash: hash}
	sharedLink := store.PoolProjectAlias{LeaseID: "shl_1", AliasID: 10, AccountID: 3, Address: "a@icloud.com", Source: "shared", APIKeyHash: hash}
	claimedLink := store.PoolProjectAlias{LeaseID: "exl_1", AliasID: 10, AccountID: 3, Address: "a@icloud.com", Source: "claimed", APIKeyHash: hash}

	if !adminProjectAliasMatchesPublication(store.AdminPoolProjectAliasPublication{
		Alias: alias, UsedLeaseID: "shl_1", UsedLeaseMode: store.PoolClientModeShared,
	}, sharedLink) {
		t.Fatal("expected shared pool_leases row to match shared link source")
	}
	if !adminProjectAliasMatchesPublication(store.AdminPoolProjectAliasPublication{
		Alias: alias, UsedLeaseID: "exl_1", UsedLeaseMode: store.PoolClientModeExclusive,
	}, claimedLink) {
		t.Fatal("expected exclusive pool_leases row to match claimed link source")
	}
	if !adminProjectAliasMatchesPublication(store.AdminPoolProjectAliasPublication{
		Alias: alias, BindingRevision: 1,
	}, sharedLink) {
		t.Fatal("expected legacy pool_project_aliases binding_revision to match shared link source")
	}
	if adminProjectAliasMatchesPublication(store.AdminPoolProjectAliasPublication{
		Alias: alias, UsedLeaseID: "shl_1", UsedLeaseMode: store.PoolClientModeShared,
	}, claimedLink) {
		t.Fatal("shared lease must not match claimed source")
	}
	if adminProjectAliasMatchesPublication(store.AdminPoolProjectAliasPublication{
		Alias: alias, UsedLeaseID: "exl_1", UsedLeaseMode: store.PoolClientModeExclusive,
	}, sharedLink) {
		t.Fatal("exclusive lease must not match shared source")
	}
}
