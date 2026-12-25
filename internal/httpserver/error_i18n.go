package httpserver

import (
	"strings"
	"unicode"

	"github.com/gin-gonic/gin"
)

func requestPrefersEnglish(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	for _, raw := range []string{c.Query("lang"), c.GetHeader("X-UI-Locale"), c.GetHeader("X-Locale"), c.GetHeader("Accept-Language")} {
		first := strings.ToLower(strings.TrimSpace(strings.SplitN(strings.SplitN(raw, ",", 2)[0], ";", 2)[0]))
		if first == "en" || strings.HasPrefix(first, "en-") || strings.HasPrefix(first, "en_") {
			return true
		}
		if first == "zh" || strings.HasPrefix(first, "zh-") || strings.HasPrefix(first, "zh_") {
			return false
		}
	}
	return false
}

func containsCJK(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) }) >= 0
}

var exactZhToEnErrors = map[string]string{
	"资源不存在": "Resource not found", "请求处理失败，请稍后重试": "Request failed, please try again later", "客户端已断开连接": "Client closed connection",
	"JSON 请求体格式错误或包含未知字段": "Invalid JSON payload or unknown fields", "请求参数不合法": "Invalid request parameters", "登录会话已失效": "Session expired, please sign in again",
	"未登录或会话已过期": "Authentication required or session expired", "缺少查看权限": "Insufficient view permissions", "权限不足": "Permission denied",
	"CSRF 校验失败": "CSRF token validation failed", "请求校验失败，请刷新页面后重试": "Security verification failed, please refresh and retry",
	"事件序号无效": "Invalid event cursor sequence", "网页会话保活服务尚未就绪": "Web session keepalive service is not ready yet",
	"请明确指定主号是否启用": "Please specify whether the account is enabled", "账号或密码错误": "Incorrect username or password", "请求过于频繁，请稍后再试": "Too many requests, please retry later",
	"本地自动连接冷却中，将在稍后自动重试": "Local auto-connection cooldown; retrying automatically soon", "Apple 上游触发频率限制，请稍后再试": "Apple upstream rate limit reached, please retry later",
}

type bilingualCodeFallback struct{ zh, en string }

var codeFallbackMessages = map[string]bilingualCodeFallback{
	"MEMBER_PURCHASE_FORBIDDEN": {"子号仅支持个人免费或家庭共享存储；如需管理付费订阅，请先将保存角色改为主号", "Member accounts support personal free or family shared storage only; change the saved role to primary to manage paid subscriptions"},
	"INVALID_JSON":              {"JSON 请求体格式错误", "Invalid JSON request body"}, "INVALID_REQUEST": {"请求格式无效", "Invalid request"}, "VALIDATION_FAILED": {"请求参数校验未通过", "Request validation failed"}, "BAD_REQUEST": {"请求参数无效", "Bad request"},
	"UNAUTHORIZED": {"未登录或认证已失效", "Authentication required"}, "AUTH_REQUIRED": {"请先登录管理后台", "Authentication required"}, "SESSION_EXPIRED": {"登录会话已过期，请重新登录", "Session expired, please sign in again"}, "INVALID_CREDENTIALS": {"用户名或密码不正确", "Invalid username or password"}, "CURRENT_PASSWORD_INVALID": {"当前密码不正确", "Current password is incorrect"},
	"CSRF_INVALID": {"安全令牌校验失败，请刷新后重试", "CSRF verification failed, please refresh and retry"}, "FORBIDDEN": {"当前账号无权执行此操作", "You do not have permission to perform this action"}, "PERMISSION_DENIED": {"当前账号无权执行此操作", "Permission denied"}, "NOT_FOUND": {"请求的资源不存在", "Requested resource not found"}, "CONFLICT": {"资源状态冲突，请刷新后重试", "Resource state conflict, please refresh and retry"},
	"IDEMPOTENCY_CONFLICT": {"幂等请求参数与已有记录冲突", "Idempotency key conflict with different parameters"}, "POOL_EMPTY": {"邮箱池当前无可用隐私邮箱", "No available aliases in the email pool"}, "ALIAS_CONFIRMATION_PENDING": {"该隐私邮箱正在等待上游确认", "Alias is awaiting Apple directory confirmation"}, "APPLE_CREATION_BUDGET_WAIT": {"本地自动创建间隔冷却中，请稍后再试", "Local automatic creation interval cooling down, please retry later"}, "HME_CONNECTION_RETRY_WAIT": {"本地自动连接冷却中，将在稍后自动重试", "Local auto-connection cooldown; retrying automatically soon"}, "APPLE_CODE_COOLDOWN": {"验证码请求处于冷却期，请稍后再试", "Verification code request is cooling down, please retry later"}, "APPLE_RATE_LIMITED": {"Apple 上游触发频率限制，请稍后再试", "Apple upstream rate limit reached, please retry later"}, "RATE_LIMITED": {"请求过于频繁，请稍后重试", "Rate limit exceeded, please retry later"}, "TOO_MANY_REQUESTS": {"请求过于频繁，请稍后重试", "Too many requests, please retry later"}, "CLIENT_CLOSED_REQUEST": {"客户端已取消请求", "Client closed request"},
	"HME_SYNC_UNAVAILABLE": {"同步与保活服务暂未就绪", "Sync and keepalive service is temporarily unavailable"}, "APPLE_AUTH_REQUIRED": {"需要先完成 Apple 账号登录验证", "Apple account sign-in verification is required"}, "NATIVE_SESSION_EXPIRED": {"原生认证会话已过期，请重新验证", "Apple native session expired, please re-verify"}, "APPLE_SESSION_EXPIRED": {"Apple 网页会话已过期", "Apple web session has expired"}, "TWO_FACTOR_REQUIRED": {"需要输入二次验证码", "Two-factor verification code is required"}, "CHALLENGE_EXPIRED": {"二次验证请求已过期，请重新发起", "Verification challenge expired, please try again"}, "SERVICE_UNAVAILABLE": {"服务暂时不可用，请稍后重试", "Service temporarily unavailable, please retry later"}, "GATEWAY_TIMEOUT": {"上游响应超时，请稍后重试", "Upstream request timed out, please retry later"}, "INTERNAL_ERROR": {"服务处理失败，请稍后重试", "Internal server error, please try again later"},
	"ACCOUNT_SELF_HEAL_ISOLATED":        {"该账号当前处于自愈隔离状态，请确认代理或账号状态后使用「探针恢复」或手动重试", "This account is isolated by self-heal protection. Check the proxy or account status, then run a probe recovery or retry manually"},
	"SELF_HEAL_COOLDOWN":                {"手动探针冷却中，请稍后再试", "Account probe cooldown is active, please try again later"},
	"EGRESS_CIRCUIT_OPEN":               {"当前出口暂缓请求，请稍后重试", "Requests from this proxy exit are paused, please try again later"},
	"ACCOUNT_RISK_FROZEN":               {"该账号因触发风控保护已冻结，请先确认安全后手动解冻", "This account is frozen for risk protection, please review and unfreeze manually"},
	"FAMILY_RISK_OBSERVE_COOLDOWN":      {"同家庭组近期触发风控，该账号处于安全观察冷却期，请确认风险解除后再操作或手动解除观察期", "A related family account recently triggered risk controls; observation cooldown is active"},
	"ANISETTE_REPROVISION_RATE_LIMITED": {"该账号 24 小时内设备重建次数已达上限，请稍后再试", "This account reached its 24-hour device rebuild limit, please try again later"},
}

func localizeAPIErrorMessage(code, message string) (zh, en string) {
	trimmed, fallback := strings.TrimSpace(message), codeFallbackMessages[strings.ToUpper(strings.TrimSpace(code))]
	if trimmed == "" {
		if fallback.zh != "" {
			return fallback.zh, fallback.en
		}
		return "请求失败", "Request failed"
	}
	if containsCJK(trimmed) {
		if exact := exactZhToEnErrors[trimmed]; exact != "" {
			return trimmed, exact
		}
		if fallback.en != "" {
			return trimmed, fallback.en
		}
		return trimmed, "Request could not be completed"
	}
	if fallback.zh != "" {
		return fallback.zh, trimmed
	}
	return trimmed, trimmed
}
