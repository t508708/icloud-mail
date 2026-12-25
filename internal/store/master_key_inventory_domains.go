package store

// CiphertextTargetDomain translates storage identifiers into stable business domains.
func CiphertextTargetDomain(name string) (id, label string) {
	domains := map[string][2]string{
		"apple_native_devices":                 {"native_device_auth", "原生设备认证凭据"},
		"apple_native_sessions":                {"native_account_session", "原生主号会话"},
		"apple_aps_devices":                    {"push_device_auth", "推送设备认证凭据"},
		"apple_store_sessions":                 {"store_account_session", "商店账号会话"},
		"device_generations":                   {"device_identity", "设备身份资料"},
		"accounts":                             {"account_access", "主号访问凭据"},
		"mail_receivers":                       {"mail_receiver_access", "收件服务访问凭据"},
		"account_proxy_configs:endpoint":       {"proxy_endpoint_access", "代理连接凭据"},
		"account_proxy_configs:upstream":       {"proxy_upstream_access", "上游代理凭据"},
		"system_default_proxy_config:endpoint": {"system_default_proxy_endpoint", "全局默认落地代理凭据"},
		"system_default_proxy_config:upstream": {"system_default_proxy_upstream", "全局默认前置代理凭据"},
		"pool_clients":                         {"pool_webhook_auth", "邮箱池回调凭据"},
		"pending_alias_api_keys":               {"pending_alias_access", "待发布隐私邮箱凭据"},
		"hme_creation_intents":                 {"alias_creation_access", "隐私邮箱创建凭据"},
		"aliases":                              {"alias_route_access", "隐私邮箱路由密钥"},
		"apple_web_sessions":                   {"icloud_web_session", "云端网页会话"},
		"apple_account_sessions":               {"account_web_session", "主号网页会话"},
		"account_auto_login_configs":           {"account_login_access", "主号登录凭据"},
		"apple_family_invitations":             {"family_invitation_access", "家庭邀请凭据"},
		"device_app_passwords":                 {"device_app_access", "设备应用专用凭据"},
		"apple_store_sessions:framework":       {"store_framework_state", "商店会话框架状态"},
		"apple_app_passwords":                  {"apple_app_password_vault", "托管应用专用密码"},
	}
	if domain, ok := domains[name]; ok {
		return domain[0], domain[1]
	}
	return "credential_storage", "凭据存储"
}
