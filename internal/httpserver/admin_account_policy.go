package httpserver

import (
	"net/http"
)

func adminResourceAccountPolicy(method, suffix string) adminResourcePolicy {
	// Listing may reconcile uncertain records with Apple even without a query flag.
	if suffix == "/apple-app-passwords" && (method == http.MethodGet || method == http.MethodPost) {
		return adminPolicy(adminPermissionManageAccount)
	}
	read := method == http.MethodGet || method == http.MethodHead
	if read {
		switch suffix {
		case "":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageKeys}}
		case "/auto-login", "/aliases/auto-create/keys":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageAccount}, anyPermission: true}
		case "/apple-native-auth", "/apple-account-auth", "/family", "/aliases/creation-job", "/apple-device/devices", "/apple-native-auth/circle/:circle_id", "/readiness", "/doctor", "/hme-connection", "/onboard", "/challenges", "/challenges/:challenge_id":
			return adminPolicy(adminPermissionView)
		case "/family/invitations":
			return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
		case "/family/candidates":
			// The service returns every candidate, even with check_target_id.
			return adminResourcePolicy{permissions: []string{adminPermissionView}, global: true}
		case "/icloud-plus/overview":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionManageBilling}}
		case "/apple-aps":
			return adminResourcePolicy{permissions: []string{adminPermissionView, adminPermissionApproveSignin}}
		case "/device/app-passwords", "/device/posture":
			return adminPolicy(adminPermissionView)
		case "/forward-routes", "/icloud-mail/setup", "/hme-forwarding":
			return adminPolicy(adminPermissionView)
		}
		return adminResourcePolicy{}
	}
	switch method + " " + suffix {
	case "POST /apple-aps/device-preview", "PUT /apple-aps/device-identity":
		return adminPolicy(adminPermissionApproveSignin)
	case "POST /device/app-passwords", "DELETE /device/app-passwords/:pwd_id", "POST /apple-device/devices/remove", "DELETE /apple-device/devices/:device_id":
		return adminPolicy(adminPermissionManageAccount)
	case "PATCH /pacing", "PUT /auto-login", "POST /hme-connection", "POST /self-heal/probe", "POST /web-session/keepalive", "POST /risk/unfreeze", "POST /warmup/exempt":
		return adminPolicy(adminPermissionManageAccount)
	case "PUT ", "DELETE ", "PUT /receiver", "PUT /mail-transport", "POST /apple-auth", "POST /apple-auth/verify", "POST /apple-auth/code", "DELETE /apple-auth", "POST /apple-account-auth", "POST /apple-account-auth/verify", "POST /apple-account-auth/code", "DELETE /apple-account-auth", "POST /apple-native-auth", "POST /apple-native-auth/code", "POST /apple-native-auth/verify", "DELETE /apple-native-auth", "POST /onboard", "POST /device-onboard/verify", "POST /challenges/:challenge_id/code", "POST /challenges/:challenge_id/verify", "DELETE /challenges/:challenge_id":
		return adminPolicy(adminPermissionManageAccount)
	case "POST /sync":
		return adminResourcePolicy{permissions: []string{adminPermissionManageAccount, adminPermissionManageKeys}}
	case "POST /goals/:goal":
		// Each specific goal enforces its exact domain permission inside adminTriggerAccountGoal.
		return adminResourcePolicy{
			permissions: []string{
				adminPermissionManageAccount,
				adminPermissionWriteHMEFamily,
				adminPermissionApproveSignin,
				adminPermissionManageBilling,
			},
			anyPermission: true,
		}
	case "POST /apple-device/register", "POST /apple-device/code", "POST /apple-device/circle/approve", "POST /apple-native-auth/circle/start", "POST /apple-native-auth/circle/pairing", "POST /apple-aps/provision", "POST /apple-aps/import", "POST /apple-aps/connect", "POST /apple-aps/disconnect", "POST /apple-aps/respond", "DELETE /apple-aps":
		return adminPolicy(adminPermissionApproveSignin)
	case "POST /icloud-plus/store-session", "POST /icloud-plus/store-session/code", "POST /icloud-plus/store-session/verify", "DELETE /icloud-plus/store-session", "POST /icloud-plus/subscribe", "POST /icloud-plus/cancel-auto-renew", "POST /icloud-plus/resume-auto-renew", "POST /icloud-plus/purchases/:key/resolve",
		"POST /icloud-plus/gift-card/prepare", "POST /icloud-plus/gift-card/redeem":
		return adminPolicy(adminPermissionManageBilling)
	case "DELETE /aliases/auto-create/keys":
		return adminPolicy(adminPermissionManageKeys)
	case "POST /family/members", "POST /family/members/add", "POST /family/members/remove", "POST /family/invitations":
		return adminResourcePolicy{permissions: []string{adminPermissionWriteHMEFamily}, target: true}
	case "POST /family/members/add/code", "POST /family/members/add/verify":
		return adminPolicy(adminPermissionWriteHMEFamily)
	case "POST /family/invitations/accept":
		// The invitation hides its target account in service memory.
		return adminResourcePolicy{permissions: []string{adminPermissionWriteHMEFamily}, global: true}
	case "POST /aliases", "POST /aliases/random", "POST /aliases/batch", "POST /aliases/generate", "POST /aliases/create-now", "POST /aliases/sync":
		return adminResourcePolicy{permissions: []string{adminPermissionWriteHMEFamily, adminPermissionManageKeys}}
	case "POST /family/refresh", "POST /family/create", "POST /family/share-storage", "POST /family/join-storage", "POST /family/leave-storage", "POST /family/leave", "POST /family/enable-storage-sharing", "POST /family/join-organizer", "PUT /family/storage-source", "PUT /aliases/auto-create", "POST /aliases/creation-job", "POST /aliases/creation-job/stop":
		return adminPolicy(adminPermissionWriteHMEFamily)
	case "POST /reachable-emails/begin", "POST /reachable-emails/verify", "POST /forward-routes/switch":
		return adminPolicy(adminPermissionManageAccount)
	case "POST /icloud-mail/activate", "POST /icloud-mail/activate/verify", "POST /icloud-mail/check-availability", "POST /icloud-mail/create", "POST /hme-forwarding":
		return adminResourcePolicy{
			permissions: []string{adminPermissionManageAccount, adminPermissionApproveSignin},
		}
	}
	return adminResourcePolicy{}
}
