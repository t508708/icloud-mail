package httpserver

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"icloud-api/internal/apple"
	"icloud-api/internal/applefamily"
	"icloud-api/internal/applenative"
	"icloud-api/internal/domain"
	"icloud-api/internal/hmesync"
	"icloud-api/internal/store"
)

// appleSentinelErrorRule defines a declarative table row mapping one or more
// sentinel errors to a canonical HTTP status, code, message, and logging policy.
type appleSentinelErrorRule struct {
	targets     []error
	status      int
	code        string
	message     string
	logUpstream bool
}

func matchAppleSentinelRule(err error, rules []appleSentinelErrorRule) (appleSentinelErrorRule, error, bool) {
	for _, rule := range rules {
		for _, target := range rule.targets {
			if errors.Is(err, target) {
				return rule, target, true
			}
		}
	}
	return appleSentinelErrorRule{}, nil, false
}

// writeMappedAppleError emits a standardized Apple/upstream error envelope with
// optional Retry-After header, structured details, and account_action payload.
func writeMappedAppleError(c *gin.Context, status int, code, message string, details gin.H, retryAfterSec int64, accountAction any) {
	if retryAfterSec > 0 && c != nil && c.Writer.Header().Get("Retry-After") == "" {
		writeRetryAfterSecondsHeader(c, retryAfterSec)
	}
	if accountAction != nil {
		writeErrorEnvelopeEx(c, status, code, message, errorEnvelopeOptions{
			Details:    details,
			ErrorExtra: gin.H{"account_action": accountAction},
		})
		return
	}
	if len(details) > 0 {
		writeAdminAPIErrorDetails(c, status, code, message, details)
		return
	}
	writeAdminAPIError(c, status, code, message)
}

func isAnyAppleRateLimitError(err error, upstreamStatus int) bool {
	return errors.Is(err, applenative.ErrCodeCooldown) ||
		errors.Is(err, applenative.ErrRateLimited) ||
		errors.Is(err, hmesync.ErrRateLimited) ||
		errors.Is(err, apple.ErrRateLimited) ||
		apple.IsRateLimited(err) ||
		upstreamStatus == http.StatusTooManyRequests
}

type appleAntiBanRule struct {
	target          error
	status          int
	code            string
	message         string
	withRetryDetail bool
}

var appleAntiBanRules = []appleAntiBanRule{
	{
		target:  applefamily.ErrAntiBanPanicStop,
		status:  http.StatusServiceUnavailable,
		code:    "ANTIBAN_PANIC_STOP",
		message: "防封全局急停已开启，敏感操作已暂停",
	},
	{
		target:          applefamily.ErrAccountRiskFrozen,
		status:          http.StatusConflict,
		code:            "ACCOUNT_RISK_FROZEN",
		message:         "该账号因触发风控保护已冻结，请先确认安全后手动解冻",
		withRetryDetail: true,
	},
	{
		target:          applefamily.ErrFamilyRiskObserveCooldown,
		status:          http.StatusConflict,
		code:            "FAMILY_RISK_OBSERVE_COOLDOWN",
		message:         "同家庭组近期触发风控，该账号处于安全观察冷却期，请确认风险解除后再操作或手动解除观察期",
		withRetryDetail: true,
	},
	{
		target:  applefamily.ErrDedicatedProxyRequired,
		status:  http.StatusConflict,
		code:    "DEDICATED_PROXY_REQUIRED",
		message: "当前防封策略要求使用独立代理，请先为账号配置专用代理",
	},
	{
		target:  applefamily.ErrCrossRegionSensitiveBlocked,
		status:  http.StatusConflict,
		code:    "CROSS_REGION_SENSITIVE_BLOCKED",
		message: "当前代理出口与账号归属分区不一致，高敏操作已被防封策略拦截",
	},
	{
		target:  applefamily.ErrDatacenterSensitiveBlocked,
		status:  http.StatusConflict,
		code:    "DATACENTER_SENSITIVE_BLOCKED",
		message: "当前代理出口为机房 IP，高敏操作已被防封策略拦截",
	},
	{
		target:          applefamily.ErrAnisetteReprovisionRateLimited,
		status:          http.StatusTooManyRequests,
		code:            "ANISETTE_REPROVISION_RATE_LIMITED",
		message:         "该账号 24 小时内设备重建次数已达上限，请稍后再试",
		withRetryDetail: true,
	},
	{
		target:  applefamily.ErrAPSReconnectBreakerOpen,
		status:  http.StatusServiceUnavailable,
		code:    "APS_RECONNECT_BREAKER_OPEN",
		message: "推送通道连续重连失败已触发熔断保护，请稍后重试",
	},
}

func classifyAppleAntiBanErrorAt(err error, now time.Time) (adminAPIAppleError, bool) {
	for _, rule := range appleAntiBanRules {
		if !errors.Is(err, rule.target) {
			continue
		}
		apiErr := adminAPIAppleError{
			Status:  rule.status,
			Code:    rule.code,
			Message: rule.message,
		}
		if rule.withRetryDetail {
			retrySec := antiBanRetryAfterSeconds(err, now)
			if retrySec > 0 {
				apiErr.Message += "（" + formatAntiBanRetryAfterZh(retrySec) + "）"
				apiErr.RetryAfterSeconds = retrySec
				apiErr.Details = gin.H{"retry_after_seconds": retrySec}
			}
		}
		return apiErr, true
	}
	if errors.Is(err, applefamily.ErrEgressOpen) {
		var openErr *applefamily.EgressOpenError
		if !errors.As(err, &openErr) {
			openErr = nil
		}
		retrySec := antiBanRetryAfterSeconds(err, now)
		msg, details := formatEgressOpenError(openErr, retrySec)
		return adminAPIAppleError{
			Status:            http.StatusServiceUnavailable,
			Code:              "EGRESS_CIRCUIT_OPEN",
			Message:           msg,
			RetryAfterSeconds: retrySec,
			Details:           details,
		}, true
	}
	return adminAPIAppleError{}, false
}

// appleOperationSentinelRules covers static sentinel error mappings shared by
// family, native auth, and iCloud Mail setup handlers.
var appleOperationSentinelRules = []appleSentinelErrorRule{
	{targets: []error{applefamily.ErrNativeAuthBusy}, status: http.StatusConflict, code: "NATIVE_AUTH_BUSY", message: "原生登录正在进行，请稍后再试"},
	{targets: []error{applefamily.ErrRuntimeNotOwner, applefamily.ErrRuntimeDraining}, status: http.StatusConflict, code: "APPLE_RUNTIME_NOT_OWNER", message: "设备连接正在交接，请稍后重试"},
	{targets: []error{store.ErrAwaitingHandover}, status: http.StatusConflict, code: "AWAITING_HANDOVER", message: "正在等待前一个运行实例完成连接交接"},
	{targets: []error{applefamily.ErrAPSCertificateRecoveryRequired}, status: http.StatusConflict, code: "APPLE_APS_CERT_RECOVERY_REQUIRED", message: "当前推送证书需要重新签发或导入"},
	{targets: []error{applefamily.ErrFamilyOperationBusy}, status: http.StatusConflict, code: "FAMILY_OPERATION_BUSY", message: "家庭操作正在进行，请完成后再试"},
	{targets: []error{applefamily.ErrSavedPasswordUnavailable}, status: http.StatusConflict, code: "SAVED_PASSWORD_UNAVAILABLE", message: "当前主号未保存登录密码，请手动输入一次 Apple ID 密码"},
	{targets: []error{applefamily.ErrAuthRequired}, status: http.StatusConflict, code: "NATIVE_AUTH_REQUIRED", message: "请先完成 Apple 原生登录"},
	{targets: []error{applefamily.ErrAccountUnavailable}, status: http.StatusConflict, code: "NATIVE_ACCOUNT_UNAVAILABLE", message: "当前主号不支持此操作"},
	{targets: []error{applenative.ErrSignInRestricted}, status: http.StatusUnprocessableEntity, code: "APPLE_SIGNIN_RESTRICTED", message: appleSignInRestrictedMessage},
	{targets: []error{applenative.ErrAccountLocked}, status: http.StatusUnprocessableEntity, code: "APPLE_ACCOUNT_LOCKED", message: "该 Apple ID 因安全保护已被 Apple 临时锁定，请先前往 iforgot.apple.com 解锁或重设密码并在账号编辑页更新密码后再试"},
	{targets: []error{applenative.ErrAccountRepairRequired}, status: http.StatusUnprocessableEntity, code: "APPLE_ACCOUNT_REPAIR_REQUIRED", message: appleAccountRepairRequiredMessage},
	{targets: []error{applenative.ErrRiskBlocked}, status: http.StatusUnprocessableEntity, code: "APPLE_RISK_BLOCKED", message: "Apple 触发了该账号或当前出口的风控保护，请更换干净代理出口或先在 Apple 官方确认账号安全状态后再试"},
	{targets: []error{applenative.ErrGSALoginReview}, status: http.StatusUnprocessableEntity, code: "APPLE_LOGIN_REVIEW_REQUIRED", message: "该 Apple ID 需要完成 Apple 官方登录安全审核，请先前往 account.apple.com 完成确认后再试"},
	{targets: []error{applenative.ErrInvalidCredentials}, status: http.StatusUnauthorized, code: "INVALID_CREDENTIALS", message: "Apple ID 或密码未通过认证，请检查账号和密码是否正确后重试"},
	{targets: []error{applenative.ErrNativeSessionExpired}, status: http.StatusUnauthorized, code: "NATIVE_SESSION_EXPIRED", message: "Apple 原生会话已失效，请重新登录"},
	{targets: []error{applefamily.ErrChallengeExpired}, status: http.StatusGone, code: "APPLE_CHALLENGE_EXPIRED", message: "验证会话已过期，请重新发起原生登录"},
	{targets: []error{applefamily.ErrInvitationExpired}, status: http.StatusGone, code: "FAMILY_INVITATION_EXPIRED", message: "邀请已失效，请重新发起邀请"},
	{targets: []error{applefamily.ErrFamilyTargetInvalid}, status: http.StatusBadRequest, code: "FAMILY_TARGET_INVALID", message: "请选择有效的家庭成员账号"},
	{targets: []error{applenative.ErrFamilyPrecondition}, status: http.StatusConflict, code: "FAMILY_PRECONDITION_FAILED", message: "当前家庭角色或成员状态不满足操作条件"},
	{targets: []error{applefamily.ErrPhoneSelection}, status: http.StatusConflict, code: "APPLE_PHONE_SELECTION_REQUIRED", message: "请先选择有效的受信任手机号"},
	{targets: []error{applefamily.ErrVerificationMethod}, status: http.StatusBadRequest, code: "VALIDATION_FAILED", message: "请选择可用的验证方式"},
	{targets: []error{applenative.ErrVerificationCode}, status: http.StatusUnprocessableEntity, code: "INVALID_VERIFICATION_CODE", message: "验证码无效或已过期，请确认后重试"},
	{targets: []error{applenative.ErrAnisetteEnvMismatch}, status: http.StatusBadGateway, code: "ANISETTE_ENV_MISMATCH", message: "Apple 拒绝了当前远端 Anisette v3 服务器的设备初始化请求（错误码 -29003：environment mismatch）。单挂公开 dadoum/anisette-v3-server 无法完成原生登录初始化，请先构建并启用 device-sidecar 虚拟设备边车（bash scripts/stage-and-build-sidecar.sh --fetch --build）", logUpstream: true},
	{targets: []error{applenative.ErrAnisetteFailed, applenative.ErrAnisetteUnprovisioned}, status: http.StatusBadGateway, code: "ANISETTE_UNAVAILABLE", message: "Anisette 服务暂不可用，请稍后重试", logUpstream: true},
	{targets: []error{applenative.ErrAppTokenMissing}, status: http.StatusBadGateway, code: "APPLE_APP_TOKEN_MISSING", message: "Apple 未返回所需的原生服务令牌", logUpstream: true},
}

var icloudMailSetupSentinelRules = []appleSentinelErrorRule{
	{targets: []error{applefamily.ErrICloudMailCreationPending}, status: http.StatusConflict, code: "ICLOUD_MAIL_UNCONFIRMED", message: "上次创建邮箱的结果尚未确认，请刷新邮箱状态后再操作"},
	{targets: []error{hmesync.ErrHMEFirstAliasRequired}, status: http.StatusConflict, code: "HME_FIRST_ALIAS_REQUIRED", message: "转发目标已保存，创建首个隐藏邮箱后将自动尝试切换"},
	{targets: []error{applefamily.ErrICloudMailInvalidFormat}, status: http.StatusBadRequest, code: "VALIDATION_FAILED", message: "请输入符合规范的 @icloud.com 邮箱前缀（3–20 位字母、数字、句点或下划线，以字母开头并以字母或数字结尾）"},
	{targets: []error{applefamily.ErrICloudMailAlreadyCreated}, status: http.StatusConflict, code: "ICLOUD_MAIL_ALREADY_CREATED", message: "该账号已创建过 @icloud.com 邮箱，无需重复创建"},
	{targets: []error{applefamily.ErrICloudMailUnavailable}, status: http.StatusConflict, code: "ICLOUD_MAIL_UNAVAILABLE", message: "该 @icloud.com 邮箱已被占用或暂不可用，请更换其他前缀后重试"},
}

var icloudMailSetupPostUnconfirmedRules = []appleSentinelErrorRule{
	{targets: []error{hmesync.ErrICloudMailSetupUnsupported}, status: http.StatusServiceUnavailable, code: "ICLOUD_MAIL_SETUP_UNSUPPORTED", message: "当前服务未启用 iCloud 邮箱设置", logUpstream: true},
	{targets: []error{applefamily.ErrHMEForwardingUnavailable}, status: http.StatusConflict, code: "HME_FORWARDING_UNAVAILABLE", message: "当前账号尚未启用 iCloud+ 或家庭组共享存储，启用后即可切换隐藏邮箱转发目标"},
	{targets: []error{applefamily.ErrForwardTarget, store.ErrForwardRouteState}, status: http.StatusConflict, code: "FORWARD_TARGET_NOT_READY", message: "仅允许切换为该账号自身的原注册邮箱或已激活的 @icloud.com 邮箱，且该地址需出现在 Apple 已验证候选列表中"},
	{targets: []error{hmesync.ErrSavedCredentialsRequired, applefamily.ErrSavedPasswordUnavailable}, status: http.StatusConflict, code: "SAVED_PASSWORD_UNAVAILABLE", message: "当前账号未保存登录密码，请输入一次 Apple ID 密码以完成 iCloud 激活"},
}

var apsSentinelRules = []appleSentinelErrorRule{
	{targets: []error{applenative.ErrInvalidDevicePreset}, status: http.StatusUnprocessableEntity, message: "请选择已支持推送证书签发的 Mac 机型，iPhone 与 iPad 暂供目录展示", logUpstream: true},
	{targets: []error{store.ErrDeviceIdentityConflict}, status: http.StatusConflict, message: "设备名称、序列号或设备标识已被占用，请修改或重新生成", logUpstream: true},
	{targets: []error{store.ErrDeviceReplaceConfirmRequired}, status: http.StatusConflict, message: "该账号已签发证书或已登记受信任设备，更换将使现有证书与受信任状态失效，请再次确认", logUpstream: true},
	{targets: []error{store.ErrDeviceFirstInput}, status: http.StatusUnprocessableEntity, message: "设备名称、序列号或设备标识格式有误，请重新填写", logUpstream: true},
	{targets: []error{store.ErrAwaitingHandover}, status: http.StatusConflict, code: "AWAITING_HANDOVER", message: "服务实例正在完成连接交接（约需数秒），请稍候自动恢复", logUpstream: true},
	{targets: []error{store.ErrAccountLeaseHeld}, status: http.StatusConflict, code: "APPLE_RUNTIME_NOT_OWNER", message: "该账号的设备连接由另一个服务实例管理", logUpstream: true},
	{targets: []error{applenative.ErrDeviceIdentityRequired}, status: http.StatusConflict, message: "当前设备管理令牌需补全：请点击「补全本机设备凭据」沿用当前虚拟 Mac 完成一次验证并自动重新推送登记（不会新增设备；家庭会话与实时推送保持不变）", logUpstream: true},
	{targets: []error{applenative.ErrDevicePermission}, status: http.StatusForbidden, message: "Apple 未授予本次设备管理请求权限", logUpstream: true},
	{targets: []error{applenative.ErrSidecarNotConfigured}, status: http.StatusServiceUnavailable, message: "未连接本机设备认证协同服务", logUpstream: true},
	{targets: []error{applenative.ErrSidecarNodeUnknown}, status: http.StatusServiceUnavailable, message: "未找到可用的虚拟设备执行节点，请检查 Sidecar 节点池与出口路由配置", logUpstream: true},
	{targets: []error{applenative.ErrSidecarProxyRequired}, status: http.StatusBadRequest, message: "当前账号要求通过代理连接设备服务，但未解析到有效代理地址", logUpstream: true},
	{targets: []error{applenative.ErrSidecarFailed}, status: http.StatusBadGateway, message: "原生设备 Sidecar 调用失败", logUpstream: true},
	{targets: []error{applenative.ErrDeviceRegistration}, status: http.StatusBadGateway, message: "向 Apple 登记受信任设备失败", logUpstream: true},
	{targets: []error{applefamily.ErrCurrentDeviceProtected}, status: http.StatusConflict, message: "目标包含本机托管虚拟 Mac 受信任设备，移除后将中断本地自动接码与实时推送，请确认风险后再继续", logUpstream: true},
	{targets: []error{applenative.ErrDeviceRemoveFailed}, status: http.StatusUnprocessableEntity, message: "待移除的受信任设备标识无效", logUpstream: true},
	{targets: []error{applenative.ErrCircleProtocol}, status: http.StatusBadRequest, message: "Circle 设备配对状态无效或验证码不匹配", logUpstream: true},
	{targets: []error{applenative.ErrAPSCredential}, status: http.StatusBadRequest, message: "请导入仍有效的证书和匹配的 RSA 私钥，并检查 PushToken 格式", logUpstream: true},
	{targets: []error{applefamily.ErrAPSAction}, status: http.StatusBadRequest, message: "请选择有效的审批操作", logUpstream: true},
	{targets: []error{applefamily.ErrAPSNotConfigured}, status: http.StatusConflict, message: "请先导入推送证书", logUpstream: true},
	{targets: []error{applefamily.ErrAPSEventUnavailable}, status: http.StatusGone, message: "审批请求已失效或不属于当前会话", logUpstream: true},
	{targets: []error{applefamily.ErrAPSHeartbeat}, status: http.StatusConflict, message: "当前 Apple 会话缺少审批凭据，请重新登录", logUpstream: true},
	{targets: []error{applefamily.ErrAPSCertificateRecoveryRequired}, status: http.StatusConflict, message: "当前推送证书需要重新签发或导入", logUpstream: true},
	{targets: []error{applenative.ErrUpstreamService}, status: http.StatusBadGateway, message: "Apple 未确认本次审批操作", logUpstream: true},
}

var icloudPlusSentinelRules = []appleSentinelErrorRule{
	{targets: []error{applefamily.ErrMemberPurchaseForbidden}, status: http.StatusForbidden, message: "子号仅支持个人免费或家庭共享存储；如需管理付费订阅，请先将保存角色改为主号"},
	{targets: []error{applefamily.ErrPurchaseInput}, status: http.StatusBadRequest, message: "请确认套餐、月价和续费操作"},
	{targets: []error{applefamily.ErrStoreAuthRequired}, status: http.StatusConflict, message: "请先登录 Store"},
	{targets: []error{applefamily.ErrStoreCredentialsRequired}, status: http.StatusConflict, message: "请填写密码或保存并启用账号登录凭据"},
	{targets: []error{store.ErrAutoLoginConfigChanged}, status: http.StatusConflict, message: "账号登录凭据已更新，请重新连接 Store"},
	{targets: []error{applefamily.ErrPurchaseIdentity}, status: http.StatusConflict, message: "原生登录和 Store 会话的账号不一致"},
	{targets: []error{applefamily.ErrAlreadySubscribed}, status: http.StatusConflict, message: "账号已有有效的 iCloud+ 订阅"},
	{targets: []error{applefamily.ErrPriceChanged}, status: http.StatusConflict, message: "实时月价或币种已变化，请刷新报价"},
	{targets: []error{applefamily.ErrCancelNotActive}, status: http.StatusConflict, message: "当前订阅未开启自动续费"},
	{targets: []error{store.ErrApplePurchaseConflict}, status: http.StatusConflict, message: "该幂等键已用于另一笔操作"},
	{targets: []error{store.ErrApplePurchasePending}, status: http.StatusConflict, message: "该账号已有一笔待确认的交易"},
	{targets: []error{store.ErrApplePurchaseResolution}, status: http.StatusConflict, message: "仅结果未知的交易可人工处置，已完成的决定请勿覆盖"},
	{targets: []error{store.ErrApplePurchaseResolutionInput}, status: http.StatusBadRequest, message: "请填写 completed 或 failed，并说明账单确认依据"},
	{targets: []error{store.ErrAppleGiftCardInput}, status: http.StatusBadRequest, message: "请填写有效的 16 位 X 开头礼品卡卡密并确认兑换参数"},
	{targets: []error{applenative.ErrGiftCardInvalidCode}, status: http.StatusBadRequest, message: "请填写有效的 16 位 X 开头礼品卡卡密"},
	{targets: []error{applenative.ErrGiftCardAccountMismatch}, status: http.StatusConflict, message: "Apple Store 兑换页面显示的账号与当前账号不一致"},
	{targets: []error{store.ErrAppleGiftCardConflict}, status: http.StatusConflict, message: "该兑换请求已处理或与预检记录不匹配，请勿重复提交"},
	{targets: []error{store.ErrAppleGiftCardExpired}, status: http.StatusGone, message: "礼品卡预检已过期，请重新发起预检"},
	{targets: []error{store.ErrAppleGiftCardClaimed}, status: http.StatusConflict, message: "该礼品卡已发起过兑换，系统永久禁止重复提交，请先核实账户余额"},
	{targets: []error{applenative.ErrStoreRedeemConfirmationRequired}, status: http.StatusConflict, message: "Apple 需要额外确认，请前往 Apple 核实，切勿重复兑换"},
	{targets: []error{applenative.ErrStoreRedeemRejected}, status: http.StatusUnprocessableEntity, message: "Apple Store 拒绝了该礼品卡兑换"},
	{targets: []error{applenative.ErrStoreRedeemUnconfirmed}, status: http.StatusBadGateway, message: "兑换结果未确认，请先刷新并核实 Apple 账户余额，切勿重复兑换"},
	{targets: []error{applenative.ErrStoreRedeemUnavailable}, status: http.StatusBadGateway, message: "礼品卡兑换签名或前置检查未完成，请稍后重试"},
	{targets: []error{applenative.ErrStoreExpired}, status: http.StatusUnauthorized, message: "Store 会话已失效，请重新登录"},
	{targets: []error{applenative.ErrSignInRestricted}, status: http.StatusUnprocessableEntity, message: appleSignInRestrictedMessage},
	{targets: []error{applenative.ErrAccountLocked}, status: http.StatusUnprocessableEntity, message: "该 Apple ID 因安全保护已被 Apple 临时锁定，请先前往 iforgot.apple.com 解锁或重设密码并在系统中更新密码后再试"},
	{targets: []error{applenative.ErrAccountRepairRequired}, status: http.StatusUnprocessableEntity, message: appleAccountRepairRequiredMessage},
	{targets: []error{applenative.ErrInvalidCredentials}, status: http.StatusUnauthorized, message: "Apple ID 密码未通过认证"},
	{targets: []error{applenative.ErrVerificationCode}, status: http.StatusUnprocessableEntity, message: "验证码无效或已过期，请重新输入或获取验证码"},
	{targets: []error{applefamily.ErrChallengeExpired}, status: http.StatusGone, message: "验证会话已过期，请重新发起 Store 登录"},
	{targets: []error{applenative.ErrPurchaseTerms}, status: http.StatusConflict, message: "请先在 Apple 确认最新 Store 条款"},
	{targets: []error{applenative.ErrPurchaseConfirmation}, status: http.StatusConflict, message: "Apple 返回的订单确认信息与当前操作不一致"},
	{targets: []error{applenative.ErrPurchaseUnconfirmed}, status: http.StatusBadGateway, message: "购买结果未确认，请先刷新套餐与余额核实，切勿重复扣款"},
	{targets: []error{applenative.ErrPurchaseRejected}, status: http.StatusBadGateway, message: "Apple Store 未接受交易"},
	{targets: []error{applenative.ErrInsufficientBalance}, status: http.StatusConflict, message: "账号余额不足，请充值后重新发起操作"},
	{targets: []error{applenative.ErrPaymentRequired}, status: http.StatusConflict, message: "请先在 Apple 账号中补充有效付款方式"},
	{targets: []error{applenative.ErrFamilyBillingRestricted}, status: http.StatusConflict, message: "当前付款由家庭组织者管理，请使用组织者账号处理"},
	{targets: []error{applefamily.ErrOverviewBusy}, status: http.StatusTooManyRequests, message: "当前更新任务较多，请稍后刷新"},
	{targets: []error{applenative.ErrSubscriptionUnavailable}, status: http.StatusBadGateway, message: "暂未读到 Apple 返回的订阅状态"},
	{targets: []error{applenative.ErrPlansUnavailable}, status: http.StatusBadGateway, message: "暂未读到 Apple 返回的套餐报价"},
	{targets: []error{applenative.ErrStoreRejected}, status: http.StatusBadGateway, message: "Apple Store 未完成请求"},
	{targets: []error{applenative.ErrRateLimited}, status: http.StatusTooManyRequests, message: "Apple Store 请求较多，请稍后重试"},
}

var manualAliasSentinelRules = []appleSentinelErrorRule{
	{targets: []error{domain.ErrIMAPAuthenticationPaused}, status: http.StatusConflict, code: "IMAP_AUTHENTICATION_PAUSED", message: domain.ErrIMAPAuthenticationPaused.Error()},
	{targets: []error{store.ErrAliasLimit}, status: http.StatusConflict, code: "ALIAS_LIMIT_REACHED", message: "该主号已达到本地邮箱容量上限"},
	{targets: []error{hmesync.ErrAccountDisabled}, status: http.StatusConflict, code: hmesync.CodeAccountDisabled, message: "主号已停用"},
	{targets: []error{hmesync.ErrAliasConfirmationPending}, status: http.StatusConflict, code: hmesync.CodeAliasConfirmationPending, message: "Apple 创建结果待目录确认，本轮已停止；请先刷新列表，后续创建会优先确认已有结果"},
	{targets: []error{hmesync.ErrForwardingTargetMissing}, status: http.StatusConflict, code: hmesync.CodeForwardingTargetMissing, message: "请先在 Apple 配置隐藏邮箱的默认转发目标"},
}

var adminApplePreCodeRules = []appleSentinelErrorRule{
	{targets: []error{applenative.ErrCodeCooldown}, status: http.StatusTooManyRequests, code: "APPLE_CODE_COOLDOWN", message: "验证码请求处于冷却期，请稍后再试"},
	{targets: []error{applenative.ErrRateLimited}, status: http.StatusTooManyRequests, code: hmesync.CodeRateLimited, message: "Apple 上游触发频率限制，请稍后再试"},
	{targets: []error{applenative.ErrNativeSessionExpired}, status: http.StatusConflict, code: hmesync.CodeSessionExpired, message: "Apple 原生会话已过期，请刷新或重新登录"},
	{targets: []error{applenative.ErrRiskBlocked}, status: http.StatusUnprocessableEntity, code: hmesync.CodeSignInRestricted, message: appleSignInRestrictedMessage},
}

type hmeSentinelCodeRule struct {
	targets []error
	code    string
}

var hmeSentinelCodeRules = []hmeSentinelCodeRule{
	{targets: []error{hmesync.ErrLoginRequired}, code: hmesync.CodeLoginRequired},
	{targets: []error{hmesync.ErrSessionExpired, apple.ErrInvalidSession}, code: hmesync.CodeSessionExpired},
	{targets: []error{hmesync.ErrCredentialsInvalid}, code: hmesync.CodeCredentialsInvalid},
	{targets: []error{hmesync.ErrVerificationInvalid}, code: hmesync.CodeVerificationInvalid},
	{targets: []error{hmesync.ErrFlowExpired}, code: hmesync.CodeFlowExpired},
	{targets: []error{apple.ErrSignInRestricted, applenative.ErrSignInRestricted}, code: hmesync.CodeSignInRestricted},
	{targets: []error{apple.ErrAccountLocked, applenative.ErrAccountLocked}, code: hmesync.CodeAccountLocked},
	{targets: []error{applenative.ErrAccountRepairRequired}, code: hmesync.CodeAccountActionRequired},
	{targets: []error{apple.ErrHMEAuthentication}, code: hmesync.CodeHMEAuthentication},
	{targets: []error{hmesync.ErrAccountActionRequired}, code: hmesync.CodeAccountActionRequired},
	{targets: []error{hmesync.ErrHMEConnectionRetryWait}, code: hmesync.CodeConnectionRetryWait},
	{targets: []error{hmesync.ErrRateLimited, apple.ErrRateLimited}, code: hmesync.CodeRateLimited},
	{targets: []error{hmesync.ErrAliasCapacity}, code: hmesync.CodeAliasCapacity},
	{targets: []error{hmesync.ErrCreationNotAllowed}, code: hmesync.CodeCreationNotAllowed},
	{targets: []error{hmesync.ErrAccountMismatch}, code: hmesync.CodeAccountMismatch},
	{targets: []error{hmesync.ErrAccountChanged}, code: hmesync.CodeAccountChanged},
	{targets: []error{hmesync.ErrAliasOwnershipConflict, store.ErrAliasOwnershipConflict}, code: hmesync.CodeAliasOwnershipConflict},
	{targets: []error{hmesync.ErrUpstream}, code: hmesync.CodeUpstreamError},
}

type hmeCodeErrorSpec struct {
	status  int
	message string
}

var hmeCodeErrorSpecs = map[string]hmeCodeErrorSpec{
	hmesync.CodeHMEUnavailable:                {http.StatusConflict, "Apple 登录已完成，但该账户当前未返回隐藏邮箱服务入口；请检查此账户是否已开通 iCloud+（或已加入共享 iCloud+ 家庭组）并启用隐藏邮箱。登录状态已保留"},
	hmesync.CodeLoginRequired:                 {http.StatusConflict, "请先连接 Apple 账户"},
	hmesync.CodeAccountLoginRequired:          {http.StatusConflict, "请先登录 Apple Account 新通道"},
	hmesync.CodeAccountSessionExpired:         {http.StatusConflict, "Apple Account 管理会话已过期，请重新登录新通道"},
	hmesync.CodeSessionExpired:                {http.StatusConflict, "Apple 会话已过期，请重新登录"},
	hmesync.CodeCredentialsInvalid:            {http.StatusUnprocessableEntity, "Apple ID 或密码不正确"},
	hmesync.CodeSignInRestricted:              {http.StatusUnprocessableEntity, appleSignInRestrictedMessage},
	hmesync.CodeAccountLocked:                 {http.StatusUnprocessableEntity, "该 Apple ID 因安全保护已被 Apple 临时锁定（错误码 -20209/-20210），系统已自动暂停重试；请先前往 iforgot.apple.com 或 appleid.apple.com 解锁后再试"},
	hmesync.CodeVerificationInvalid:           {http.StatusUnprocessableEntity, "验证码不正确，请重新输入"},
	hmesync.CodePhoneSelectionRequired:        {http.StatusConflict, "Apple 返回多个受信任手机号，请在目录连接登录页选择接收短信的手机号后继续"},
	hmesync.CodeVerificationMethodUnavailable: {http.StatusUnprocessableEntity, "所选验证方式或手机号未出现在本次 Apple 登录选项中，请重新选择"},
	hmesync.CodeFlowExpired:                   {http.StatusGone, "验证流程已过期，请重新登录"},
	hmesync.CodeAccountActionRequired:         {http.StatusConflict, "Apple 账户需要完成条款确认或其他账户操作，请前往 Apple 官网处理后重试"},
	hmesync.CodeConnectionRetryWait:           {http.StatusTooManyRequests, "本地自动连接冷却中，将在稍后自动重试"},
	hmesync.CodeRateLimited:                   {http.StatusTooManyRequests, "Apple 上游触发频率限制，请稍后再试"},
	hmesync.CodeAliasCapacity:                 {http.StatusConflict, "Apple 已明确返回隐藏邮箱数量达到上限，请先在 Apple 端整理不再使用的地址后再试；重新登录不会增加容量"},
	hmesync.CodeCreationNotAllowed:            {http.StatusConflict, "Apple 暂未允许创建隐藏邮箱（HTTP 412），返回信息未明确说明原因；这不代表需要处理账户条款，请结合请求编号查看操作日志"},
	hmesync.CodeAccountMismatch:               {http.StatusConflict, "Apple 登录账户或转发邮箱与该主号不匹配"},
	hmesync.CodeAccountChanged:                {http.StatusConflict, "主号信息已发生变化，请重新操作"},
	hmesync.CodeAliasOwnershipConflict:        {http.StatusConflict, "隐私邮箱已属于其他主号"},
}

func resolveHMESentinelCode(err error) string {
	for _, rule := range hmeSentinelCodeRules {
		for _, target := range rule.targets {
			if errors.Is(err, target) {
				return rule.code
			}
		}
	}
	if apple.IsRateLimited(err) {
		return hmesync.CodeRateLimited
	}
	return ""
}

func (s *Server) writeMatchedAppleSentinelError(c *gin.Context, scope string, err error, rules []appleSentinelErrorRule) bool {
	rule, target, ok := matchAppleSentinelRule(err, rules)
	if !ok {
		return false
	}
	code := rule.code
	if code == "" && target != nil {
		code = target.Error()
	}
	if rule.logUpstream {
		s.logAdminUpstreamError(c, scope, rule.status, code, err)
	}
	writeAdminAPIError(c, rule.status, code, rule.message)
	return true
}

func formatHMEAuthenticationErrorMessage(err error) string {
	status := ""
	var upstream *apple.Error
	if errors.As(err, &upstream) && upstream.StatusCode > 0 {
		status = "（HTTP " + strconv.Itoa(upstream.StatusCode) + "）"
	}
	return "Apple 账户验证已通过，但隐藏邮箱目录服务未接受此会话" + status + "。登录状态已保留，请先在对应区域的 iCloud 网页确认隐藏邮箱可以打开，再同步目录；区域与认证信息的诊断见该请求编号的操作日志"
}
