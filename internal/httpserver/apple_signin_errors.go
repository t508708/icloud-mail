package httpserver

const (
	appleSignInRestrictedMessage      = "Apple 本次触发登录限制（错误码 -20283），该错误不等同于账号锁定；请暂停重试，等待冷却并检查账号代理出口"
	appleAccountRepairRequiredMessage = "该 Apple ID 存在需人工确认的协议或账户修复步骤，请先在 Apple 设备或 apple.com 登录确认后再试"
)
