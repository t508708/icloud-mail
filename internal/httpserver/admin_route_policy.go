package httpserver

import (
	"net/http"
	"strings"
)

type adminResourcePolicy struct {
	permissions    []string
	account        bool
	alias          bool
	aggregate      bool
	target         bool
	public         bool
	challenge      bool
	global         bool
	anyPermission  bool
	globalFallback bool
}

func adminPolicy(permission string) adminResourcePolicy {
	return adminResourcePolicy{permissions: []string{permission}}
}

// Policies use registered route templates, never URL prefixes or raw user paths.
// Unknown routes remain denied once fine-grained authorization is configured.
func adminResourceRoutePolicy(method, route string) adminResourcePolicy {
	if index := strings.LastIndex(route, "/api/v1"); index >= 0 {
		route = route[index+len("/api/v1"):]
	}
	read := method == http.MethodGet || method == http.MethodHead
	if read && (route == "/inbox/messages" || route == "/inbox/suggest") {
		// These authenticated handlers apply view grants before SQL, including
		// returning an empty collection for operators with no visible accounts.
		return adminResourcePolicy{permissions: []string{adminPermissionView}, aggregate: true, public: true}
	}
	if route == "/admin/operators" || route == "/admin/operators/:id" || route == "/operators" || route == "/operators/:id" {
		return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
	}
	if !read && strings.HasPrefix(route, "/batch-jobs") {
		return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionWriteHMEFamily, adminPermissionManageAccount}, aggregate: true, anyPermission: true}
	}
	if read && (route == "/accounts/roi" || route == "/system/sla" || route == "/system/pacing") || strings.HasPrefix(route, "/batch-jobs") {
		policy := adminResourcePolicy{permissions: []string{adminPermissionView}, aggregate: true}
		policy.globalFallback = route == "/system/pacing"
		return policy
	}
	if read && route == "/inbox/unattributed/:id/raw" {
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, aggregate: true}
	}
	if read && (route == "/inbox/messages/:id/journey" || route == "/inbox/journey") {
		// Authenticated handlers enforce account view and mask every denial as 404.
		return adminResourcePolicy{public: true}
	}
	if read && (route == "/apple-device-presets" || route == "/apple-device-presets/preview-random") {
		return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
	}
	if strings.HasPrefix(route, "/system/") {
		switch route {
		case "/system/version/check":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
			}
		case "/system/version/config":
			if method == http.MethodPut {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/version/update", "/system/version/rollback":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/resource-governance/prune":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
			}
		case "/system/resource-governance/policy":
			if method == http.MethodPut {
				return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
			}
		case "/system/resource-governance":
			if read {
				return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
			}
		case "/system/key-rotation/status", "/system/key-rotation/inventory":
			if read {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/key-rotation/start", "/system/key-rotation/reject-unkeyed-tokens", "/system/key-rotation/retire-primary":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/antiban", "/system/antiban/risk-graph":
			if read {
				return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
			}
		case "/system/antiban/default-proxy":
			if read {
				return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
			}
			if method == http.MethodPut {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/antiban/default-proxy/test":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/antiban/policy":
			if method == http.MethodPut {
				return adminResourcePolicy{permissions: []string{adminPermissionManageKeys}, global: true}
			}
		case "/system/egress-health/reset":
			if method == http.MethodPost {
				return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
			}
		case "/system/version", "/system/metrics", "/system/self-check", "/system/self-test", "/system/egress-health", "/system/migrations":
			if read {
				return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
			}
		}
		return adminResourcePolicy{}
	}
	if (route == "/inbox/unattributed" && read) || (route == "/inbox/unattributed/:id/assign" && method == http.MethodPost) || (route == "/inbox/unattributed/:id" && method == http.MethodDelete) {
		permission := adminPermissionView
		if !read {
			permission = adminPermissionManageAccount
		}
		return adminResourcePolicy{permissions: []string{permission}, aggregate: true}
	}
	for _, prefix := range []string{"/challenges", "/auth/challenges"} {
		if route == prefix && read {
			return adminResourcePolicy{permissions: []string{adminPermissionView}, aggregate: true}
		}
		if !strings.HasPrefix(route, prefix+"/:") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(route, prefix+"/"), "/")
		if len(parts) == 1 && read {
			return adminResourcePolicy{permissions: []string{adminPermissionView}, challenge: true}
		}
		if len(parts) == 2 && method == http.MethodPost {
			switch parts[1] {
			case "code", "submit", "submit-code", "approve", "deny":
				return adminResourcePolicy{challenge: true}
			}
		}
		return adminResourcePolicy{}
	}
	if (read && (route == "/auth/session" || route == "/auth/sessions")) || (method == http.MethodDelete && route == "/auth/sessions/:id") || (method == http.MethodPost && route == "/auth/logout") || (method == http.MethodPut && route == "/auth/password") {
		return adminResourcePolicy{public: true}
	}
	if route == "/accounts/proxy-test" && method == http.MethodPost {
		// The target account is carried in the JSON body, so the handler performs
		// the exact account/global permission check after decoding it.
		return adminResourcePolicy{public: true}
	}
	if route == "/accounts/batch" && method == http.MethodPost {
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
	}
	if route == "/accounts/batch-delete" && method == http.MethodPost {
		policy := adminPolicy(adminPermissionManageAccount)
		policy.aggregate = true
		return policy
	}
	if route == "/admin/grants" && (read || method == http.MethodPut || method == http.MethodDelete) {
		// These handlers check the account parsed from their bounded body/query.
		return adminResourcePolicy{public: true}
	}
	if read && (route == "/accounts" || route == "/accounts/health-summary" || route == "/family/overview") {
		policy := adminPolicy(adminPermissionView)
		policy.aggregate = true
		return policy
	}
	if read && route == "/receivers" {
		policy := adminPolicy(adminPermissionManageAccount)
		policy.aggregate = true
		return policy
	}
	if route == "/receivers" && method == http.MethodPost {
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
	}
	if route == "/receivers/:id" && (method == http.MethodPut || method == http.MethodDelete) {
		// The handler resolves the receiver owner and performs the account-level
		// permission check. Aggregate admission keeps owner-scoped grants usable.
		policy := adminPolicy(adminPermissionManageAccount)
		policy.aggregate = true
		return policy
	}
	if route == "/accounts/:id/antiban/family-observe/clear" && method == http.MethodPost {
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, account: true}
	}
	if strings.HasPrefix(route, "/accounts/:id") && (route == "/accounts/:id" || strings.HasPrefix(route, "/accounts/:id/")) {
		policy := adminResourceAccountPolicy(method, strings.TrimPrefix(route, "/accounts/:id"))
		policy.account = true
		return policy
	}
	if strings.HasPrefix(route, "/aliases/:id") && (route == "/aliases/:id" || strings.HasPrefix(route, "/aliases/:id/")) {
		policy := adminResourceAliasPolicy(method, strings.TrimPrefix(route, "/aliases/:id"))
		policy.alias = true
		return policy
	}
	if read {
		switch route {
		case "/pool/usage-summary.csv", "/pool/webhooks/deliveries", "/pool/commercial-report",
			"/audit", "/logs", "/dashboard/summary":
			return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
		case "/pool/intents/stats":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}, global: true, anyPermission: true}
		case "/aliases", "/pool/projects/:clientID/mailboxes":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}, anyPermission: true}
		case "/inbox/lookup", "/aliases/:id/messages":
			return adminResourcePolicy{permissions: []string{adminPermissionView}, anyPermission: true}
		case "/pool/usage-summary":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}, anyPermission: true}
		case "/groups", "/inbox/suggest", "/pool/accounts", "/pool/accounts/available", "/pool/members", "/pool/leases":
			return adminPolicy(adminPermissionView)
		case "/pool/clients", "/pool/clients/:clientID/webhook/deliveries":
			return adminPolicy(adminPermissionManageKeys)
		case "/aliases/batch/jobs/latest", "/aliases/batch/jobs/:jobID", "/pool/aliases/batch/jobs/:operationID":
			return adminPolicy(adminPermissionWriteHMEFamily)
		}
	}
	switch method + " " + route {
	case "POST /pool/webhooks/deliveries/:id/replay":
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount}, global: true}
	case "POST /accounts", "POST /accounts/device-onboard", "POST /groups", "PATCH /groups/:id", "DELETE /groups/:id", "POST /archive/gc", "PUT /pool/accounts/:id", "POST /pool/accounts/:id/enroll-missing", "POST /pool/accounts/auto-enroll-all", "POST /pool/members", "PATCH /pool/members/:id", "POST /pool/leases/:leaseID/release", "POST /pool/leases/:leaseID/commit":
		return adminPolicy(adminPermissionManageAccount)
	case "POST /aliases/rotate-all-credentials", "POST /pool/clients", "POST /pool/clients/:clientID/key", "PATCH /pool/clients/:clientID", "DELETE /pool/clients/:clientID", "PUT /pool/clients/:clientID/policy", "POST /pool/clients/:clientID/webhook/test", "POST /pool/projects/:clientID/mailboxes", "POST /pool/projects/:clientID/mailboxes/claim", "DELETE /pool/projects/:clientID/mailboxes/:aliasID":
		return adminPolicy(adminPermissionManageKeys)
	case "DELETE /aliases/batch", "PATCH /aliases/group", "POST /pool/aliases/batch", "POST /pool/aliases/batch/jobs/:operationID/reconcile":
		return adminPolicy(adminPermissionWriteHMEFamily)
	}
	return adminResourcePolicy{}
}

func adminResourceAliasPolicy(method, suffix string) adminResourcePolicy {
	switch method + " " + suffix {
	case "GET ", "HEAD ":
		return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}}
	case "GET /messages", "HEAD /messages":
		return adminResourcePolicy{permissions: []string{adminPermissionView}}
	case "POST /rotate-key", "POST /rotate-credentials":
		return adminPolicy(adminPermissionManageKeys)
	case "PATCH ", "PATCH /group", "POST /messages/sync":
		return adminResourcePolicy{permissions: []string{adminPermissionWriteHMEFamily, adminPermissionManageKeys}}
	case "DELETE ":
		return adminPolicy(adminPermissionWriteHMEFamily)
	}
	return adminResourcePolicy{}
}
