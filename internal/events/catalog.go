package events

import (
	"fmt"
	"strings"
)

type eventCopy struct {
	badgeZH, badgeEN     string
	titleZH, titleEN     string
	summaryZH, summaryEN string
	metaZH, metaEN       string
	action               string
	route                string
}

func isDigitsOnly(raw string) bool {
	if raw == "" || len(raw) > 18 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return raw[0] != '0'
}

func safeCatalogAction(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 64 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '.' || ch == '-') {
			return ""
		}
	}
	return s
}

func catalogActorLabels(rawActor string) (zh, en string) {
	if strings.HasPrefix(rawActor, "admin:") {
		id := strings.TrimPrefix(rawActor, "admin:")
		if isDigitsOnly(id) {
			return "操作员 #" + id, "Operator #" + id
		}
	}
	return "操作员", "Operator"
}

func catalogTargetLabels(rawTarget string, accountID int64) (resType, zh, en string) {
	parts := strings.SplitN(rawTarget, ":", 2)
	if len(parts) == 2 {
		resType = strings.TrimSpace(parts[0])
		resID := strings.TrimSpace(parts[1])
		type pair struct{ zh, en string }
		catalog := map[string]pair{
			"account":       {"账号", "Account"},
			"alias":         {"隐私邮箱", "Alias"},
			"mail_group":    {"邮箱分组", "Mail Group"},
			"account_grant": {"账号授权", "Account Grant"},
			"operator":      {"操作员", "Operator"},
			"admin":         {"操作员", "Operator"},
			"device":        {"受信设备", "Trusted Device"},
			"family":        {"家庭共享", "Family Group"},
			"pool":          {"邮箱池", "Email Pool"},
			"batch":         {"批量任务", "Batch Job"},
			"batch_job":     {"批量任务", "Batch Job"},
			"api_key":       {"访问密钥", "API Key"},
			"challenge":     {"验证待办", "Verification"},
			"session":       {"登录会话", "Session"},
			"system":        {"系统配置", "System"},
		}
		if base, ok := catalog[resType]; ok {
			if isDigitsOnly(resID) {
				return resType, base.zh + " #" + resID, base.en + " #" + resID
			}
			if resID == "batch" {
				return resType, "批量" + base.zh, "Batch " + base.en
			}
			if resType == "admin" || resType == "operator" || resType == "session" {
				return resType, "", ""
			}
			return resType, base.zh, base.en
		}
	}
	if accountID > 0 {
		return "account", fmt.Sprintf("账号 #%d", accountID), fmt.Sprintf("Account #%d", accountID)
	}
	return resType, "", ""
}

func buildOperationalEventCopy(kind, severity string, accountID int64, audit *AuditIdentity) (eventCopy, bool) {
	accZH, accEN := "", ""
	if accountID > 0 {
		accZH = fmt.Sprintf("账号 #%d", accountID)
		accEN = fmt.Sprintf("Account #%d", accountID)
	}
	failed := severity == "error"
	warned := severity == "warn"

	scoped := func(badgeZH, badgeEN, tZH, tEN, route string) eventCopy {
		sZH, sEN := tZH, tEN
		if accZH != "" {
			sZH = accZH + " · " + tZH
			sEN = accEN + " · " + tEN
		}
		metaZH, metaEN := "", ""
		if accountID > 0 {
			metaZH = fmt.Sprintf("#%d", accountID)
			metaEN = fmt.Sprintf("#%d", accountID)
		}
		return eventCopy{
			badgeZH: badgeZH, badgeEN: badgeEN,
			titleZH: tZH, titleEN: tEN,
			summaryZH: sZH, summaryEN: sEN,
			metaZH: metaZH, metaEN: metaEN,
			action: kind, route: route,
		}
	}

	makeScoped := func(badgeZH, badgeEN, okZH, okEN, errZH, errEN, route string) eventCopy {
		if failed || warned {
			return scoped(badgeZH, badgeEN, errZH, errEN, route)
		}
		return scoped(badgeZH, badgeEN, okZH, okEN, route)
	}

	switch kind {
	case "mail_sync":
		return makeScoped("同步引擎", "Mail Sync", "增量邮件同步已完成", "Incremental mail sync completed", "邮件同步执行失败", "Mail sync failed", "records"), true
	case "alias_create":
		return makeScoped("隐私邮箱", "Hide My Email", "已创建新隐私邮箱", "Created new Hide My Email alias", "隐私邮箱创建未完成", "Alias creation failed", "records"), true
	case "aps_push":
		return makeScoped("APS 推送", "APS Push", "设备推送通道状态已刷新", "Device push channel updated", "设备推送连接异常", "Device push channel error", "devices"), true
	case "auth_challenge":
		if warned {
			return scoped("认证待办", "Verification", "已创建二次验证待办", "Verification request created", "approvals"), true
		}
		return makeScoped("账号认证", "Verification", "二次验证状态已更新", "Verification status updated", "二次验证失败或被拒绝", "Verification failed or was denied", "approvals"), true
	case "device_renewal":
		return makeScoped("受信设备", "Trusted Device", "受信设备凭据已完成自动续期", "Trusted device credentials renewed", "受信设备凭据续期失败", "Trusted device renewal failed", "devices"), true
	case "self_heal":
		return makeScoped("自动自愈", "Self-Heal", "账号收件与会话健康已恢复", "Account health recovered automatically", "账号自动自愈正在退避重试", "Account self-heal retrying in background", "accounts"), true
	case "pool_pickup":
		return makeScoped("邮箱池", "Email Pool", "邮箱池已完成一次投递取件", "Pool mailbox delivered message", "邮箱池取件状态异常", "Pool pickup failed", "pool"), true
	case "pool_refresh":
		return makeScoped("邮箱池", "Email Pool", "邮箱池回收巡检已完成", "Pool recycle check completed", "邮箱池回收连续失败", "Pool recycle repeatedly failed", "pool"), true
	case "audit":
		return buildAuditEventCopy(severity, accountID, audit), true
	default:
		return eventCopy{}, false
	}
}

func buildAuditEventCopy(severity string, accountID int64, audit *AuditIdentity) eventCopy {
	metaZH, metaEN := "", ""
	if accountID > 0 {
		metaZH = fmt.Sprintf("#%d", accountID)
		metaEN = fmt.Sprintf("#%d", accountID)
	}
	if audit == nil {
		tZH, tEN := "已完成系统管理操作", "Completed console management action"
		if severity == "error" {
			tZH, tEN = "系统管理操作未通过", "Console management action failed"
		}
		return eventCopy{
			badgeZH: "操作审计", badgeEN: "Audit",
			titleZH: tZH, titleEN: tEN,
			summaryZH: tZH, summaryEN: tEN,
			metaZH: metaZH, metaEN: metaEN,
			action: "audit", route: "records",
		}
	}

	action := safeCatalogAction(audit.Action)
	actorZH, actorEN := catalogActorLabels(audit.Actor)
	resType, targetZH, targetEN := catalogTargetLabels(audit.Target, accountID)
	verbZH, verbEN := auditActionCatalog(action, resType)

	summaryZH := actorZH + verbZH
	if strings.Contains(actorZH, "#") {
		summaryZH = actorZH + " " + verbZH
	}
	summaryEN := actorEN + " " + verbEN
	if targetZH != "" && !strings.Contains(verbZH, targetZH) {
		summaryZH += "（" + targetZH + "）"
	}
	if targetEN != "" && !strings.Contains(strings.ToLower(verbEN), strings.ToLower(targetEN)) {
		summaryEN += " (" + targetEN + ")"
	}
	if severity == "error" {
		summaryZH += " · 未通过"
		summaryEN += " · failed"
	}

	titleZH, titleEN := verbZH, strings.ToUpper(verbEN[:1])+verbEN[1:]
	if action == "login" && targetZH == "" {
		titleZH, titleEN = "操作员登录", "Operator sign-in"
	} else if action == "logout" && targetZH == "" {
		titleZH, titleEN = "操作员退出登录", "Operator sign-out"
	} else if targetZH != "" && !strings.Contains(titleZH, targetZH) {
		titleZH = targetZH + " · " + titleZH
		titleEN = targetEN + " · " + titleEN
	}

	return eventCopy{
		badgeZH: "操作审计", badgeEN: "Audit",
		titleZH: titleZH, titleEN: titleEN,
		summaryZH: summaryZH, summaryEN: summaryEN,
		metaZH: metaZH, metaEN: metaEN,
		action: action, route: "records",
	}
}

func auditActionCatalog(action, resType string) (zh, en string) {
	switch action {
	case "login":
		return "登录了管理后台", "signed in to console"
	case "logout":
		return "退出了管理后台", "signed out of console"
	case "change_password":
		return "修改了登录密码", "changed operator password"
	case "account.create":
		return "新增了 Apple 账号", "added Apple account"
	case "account.update":
		return "更新了账号设置", "updated account settings"
	case "account.delete":
		return "移除了 Apple 账号", "removed Apple account"
	case "account.web_keepalive":
		return "续期了网页热备会话", "refreshed web keepalive session"
	case "account.self_heal.probe":
		return "触发了账号自愈探测", "probed account self-heal status"
	case "account.self_heal.transition":
		return "更新了账号自愈健康状态", "updated account self-heal state"
	case "create":
		return resourceVerbCatalog("新建了", "created", resType)
	case "update":
		return resourceVerbCatalog("更新了", "updated", resType)
	case "delete":
		return resourceVerbCatalog("删除了", "deleted", resType)
	case "move_group":
		return "调整了隐私邮箱所属分组", "moved alias mail group"
	case "sync", "inbox_sync":
		return "触发了邮件同步", "triggered mail sync"
	case "sync_hme_aliases":
		return "同步了上游隐私邮箱目录", "synced Hide My Email directory"
	case "alias_auto_create_set":
		return "切换了自动创建开关", "toggled alias auto-creation"
	case "alias_auto_create_keys_read":
		return "读取了新生成的邮箱凭据", "fetched newly created alias keys"
	case "alias_auto_create_keys_ack":
		return "确认接收了邮箱凭据", "acknowledged alias keys"
	case "apple_family_switch_storage_source":
		return "切换了家庭成员存储来源", "switched family storage source"
	case "apple_family_refresh":
		return "刷新了家庭共享与存储用量", "refreshed family sharing status"
	case "apple_family_create":
		return "创建了 Apple 家庭组", "created Apple family group"
	case "apple_family_invite", "family_invite":
		return "发送了家庭共享邀请", "sent family sharing invitation"
	case "apple_family_accept", "family_accept":
		return "接受了家庭共享邀请", "accepted family sharing invitation"
	case "apple_family_remove", "family_remove":
		return "移除了家庭组成员", "removed family member"
	case "apple_native_login":
		return "登录了原生设备认证通道", "signed in to Apple native auth"
	case "apple_native_logout":
		return "退出了原生设备认证通道", "signed out of Apple native auth"
	case "apple_session_clear":
		return "清理了网页登录会话", "cleared Apple web session"
	case "apple_plus_resolve":
		return "刷新了 iCloud+ 订阅核验状态", "resolved iCloud+ subscription status"
	case "hme_connection":
		return "建立了隐藏邮箱服务连接", "connected Hide My Email channel"
	case "set_mail_transport":
		return "切换了邮件接收通道", "switched mail receive transport"
	case "device_onboard", "device_onboard_verify":
		return "登记并验证了托管受信设备", "enrolled virtual trusted device"
	case "device_app_password.create":
		return "生成了专用应用密码", "created app-specific password"
	case "device_app_password.revoke":
		return "吊销了专用应用密码", "revoked app-specific password"
	case "challenge_submit":
		return "提交了账号二次验证码", "submitted 2FA verification code"
	case "challenge_approve":
		return "批准了账号登录验证请求", "approved sign-in verification"
	case "challenge_deny":
		return "驳回了账号登录验证请求", "denied sign-in verification"
	case "operator_create", "operator.create":
		return "创建了后台操作员", "created console operator"
	case "operator_update", "operator.update":
		return "更新了操作员权限配置", "updated console operator"
	case "operator_delete", "operator.delete":
		return "删除了后台操作员", "deleted console operator"
	case "resource_authorization":
		return "校验了账号资源访问权限", "checked account resource permission"
	case "key_rotation_start":
		return "启动了主密钥平滑轮换", "started master key rotation"
	case "key_rotation_retire_primary":
		return "退役了旧主密钥", "retired legacy primary key"
	case "key_rotation_reject_unkeyed_tokens":
		return "启用了旧格式令牌拦截", "enabled unkeyed token rejection"
	case "rotate_credentials", "rotate_key":
		return "轮换了访问密钥凭据", "rotated access credentials"
	case "reveal_credentials":
		return "查看了邮箱访问凭据", "viewed mailbox credentials"
	}
	if strings.HasPrefix(action, "apple_family") || strings.HasPrefix(action, "family_") {
		return "调整了家庭共享设置", "updated family sharing settings"
	}
	if strings.HasPrefix(action, "apple_plus") || strings.HasPrefix(action, "icloud_plus") {
		return "更新了 iCloud+ 订阅设置", "updated iCloud+ subscription"
	}
	if strings.HasPrefix(action, "apple_") || strings.HasPrefix(action, "device_") {
		return "更新了 Apple 设备与认证会话", "updated Apple auth or device session"
	}
	if strings.HasPrefix(action, "pool_") {
		return "执行了邮箱池租约操作", "updated email pool lease"
	}
	if strings.HasPrefix(action, "alias") {
		return "更新了隐私邮箱配置", "updated Hide My Email alias"
	}
	if strings.HasPrefix(action, "grant") || strings.Contains(action, "grant") {
		return "更新了操作员账号授权", "updated operator account grant"
	}
	return resourceVerbCatalog("变更了", "modified", resType)
}

func resourceVerbCatalog(prefixZH, prefixEN, resType string) (zh, en string) {
	switch resType {
	case "account":
		return prefixZH + "账号配置", prefixEN + " account settings"
	case "alias":
		return prefixZH + "隐私邮箱", prefixEN + " Hide My Email alias"
	case "mail_group":
		return prefixZH + "邮箱分组", prefixEN + " mail group"
	case "account_grant":
		return prefixZH + "账号访问授权", prefixEN + " account grant"
	case "operator", "admin":
		return prefixZH + "操作员配置", prefixEN + " operator account"
	case "api_key":
		return prefixZH + "访问密钥", prefixEN + " API key"
	case "batch", "batch_job":
		return prefixZH + "批量任务", prefixEN + " batch job"
	default:
		return prefixZH + "后台配置项", prefixEN + " console configuration"
	}
}
