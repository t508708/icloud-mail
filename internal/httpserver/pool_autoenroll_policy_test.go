package httpserver

import (
	"net/http"
	"testing"
)

func TestPoolAutoEnrollAndUsageSummaryRoutePolicies(t *testing.T) {
	for _, tc := range []struct {
		method string
		route  string
		wantOp string
	}{
		{method: http.MethodPost, route: "/pool/accounts/:id/enroll-missing", wantOp: "补入主号未入池邮箱"},
		{method: http.MethodPost, route: "/pool/accounts/auto-enroll-all", wantOp: "全量开启主号自动入池"},
	} {
		policy := adminResourceRoutePolicy(tc.method, tc.route)
		if len(policy.permissions) != 1 || policy.permissions[0] != adminPermissionManageAccount {
			t.Fatalf("%s %s policy = %+v, want [%s]", tc.method, tc.route, policy, adminPermissionManageAccount)
		}
		if op := httpOperation("/api/v1"+tc.route, tc.method); op != tc.wantOp {
			t.Fatalf("%s %s op = %q, want %q", tc.method, tc.route, op, tc.wantOp)
		}
	}

	usagePolicy := adminResourceRoutePolicy(http.MethodGet, "/pool/usage-summary")
	if !usagePolicy.anyPermission || len(usagePolicy.permissions) != 2 {
		t.Fatalf("GET /pool/usage-summary policy = %+v, want anyPermission with view/manage_keys", usagePolicy)
	}
}
