package httpserver

import (
	"strconv"
	"strings"
)

var additionalHTTPOperations = map[string]string{
	"GET /accounts/:id/family":                             "读取家庭成员与存储",
	"POST /accounts/:id/family/refresh":                    "刷新家庭成员与存储",
	"POST /accounts/:id/family/create":                     "创建家庭组",
	"POST /accounts/:id/family/share-storage":              "共享家庭存储",
	"POST /accounts/:id/family/join-storage":               "加入家庭共享存储",
	"POST /accounts/:id/family/leave-storage":              "退出家庭共享存储",
	"POST /accounts/:id/family/leave":                      "退出家庭组",
	"POST /accounts/:id/family/enable-storage-sharing":     "启用家庭存储共享",
	"POST /accounts/:id/family/join-organizer":             "加入组织者家庭",
	"PUT /accounts/:id/family/storage-source":              "切换家庭存储来源",
	"POST /accounts/:id/web-session/keepalive":             "续期网页自动保活",
	"GET /accounts/:id/family/candidates":                  "读取家庭成员候选",
	"POST /accounts/:id/family/members/add":                "添加家庭成员",
	"POST /accounts/:id/family/members":                    "添加家庭成员",
	"POST /accounts/:id/family/members/add/code":           "发送家庭成员验证码",
	"POST /accounts/:id/family/members/add/verify":         "验证家庭成员加入",
	"POST /accounts/:id/family/members/remove":             "移除家庭成员",
	"GET /accounts/:id/family/invitations":                 "读取家庭邀请",
	"POST /accounts/:id/family/invitations":                "发送家庭邀请",
	"POST /accounts/:id/family/invitations/accept":         "接受家庭邀请",
	"GET /accounts/:id/apple-native-auth":                  "读取原生认证状态",
	"POST /accounts/:id/apple-native-auth":                 "登录原生认证通道",
	"DELETE /accounts/:id/apple-native-auth":               "退出原生认证通道",
	"POST /accounts/:id/apple-native-auth/code":            "发送原生认证验证码",
	"POST /accounts/:id/apple-native-auth/verify":          "验证原生认证登录",
	"GET /accounts/:id/device/posture":                     "读取设备人格态势",
	"GET /accounts/:id/device/app-passwords":               "读取设备应用密码状态",
	"GET /accounts/:id/apple-device/devices":               "读取受信任关联设备",
	"POST /accounts/:id/apple-device/devices/remove":       "取消信任关联设备",
	"DELETE /accounts/:id/apple-device/devices/:device_id": "取消信任单台关联设备",
	"POST /aliases/export-credentials":                     "导出隐私邮箱凭据",
	"POST /aliases/:id/reveal":                             "读取隐私邮箱凭据",
	"GET /system/metrics":                                  "读取系统运行指标",
	"GET /system/self-check":                               "读取系统自检结果",
	"GET /system/version":                                  "读取系统版本",
	"POST /system/version/check":                           "检查系统更新",
	"PUT /system/version/config":                           "保存系统更新地址",
	"POST /system/version/update":                          "安装系统更新",
	"POST /system/version/rollback":                        "回滚系统版本",
	"GET /system/self-test":                                "读取系统自检结果",
	"GET /system/sla":                                      "读取收件服务可用率",
	"GET /system/pacing":                                   "读取主号节律评分",
	"GET /system/resource-governance":                      "读取资源占用统计",
	"POST /system/resource-governance/prune":               "清理历史资源记录",
	"PUT /system/resource-governance/policy":               "更新邮件归档策略",
	"GET /system/migrations":                               "读取数据库升级记录",
	"GET /system/egress-health":                            "读取出口连接状况",
	"POST /system/egress-health/reset":                     "解除出口熔断",
	"GET /system/antiban":                                  "读取防封态势概览",
	"GET /system/antiban/risk-graph":                       "读取防连坐关联风险图谱",
	"PUT /system/antiban/policy":                           "更新防封护栏策略",
	"GET /system/antiban/default-proxy":                    "读取全局默认兜底代理配置",
	"PUT /system/antiban/default-proxy":                    "更新全局默认兜底代理配置",
	"POST /system/antiban/default-proxy/test":              "测试全局默认兜底代理连通性",
	"POST /accounts/:id/risk/unfreeze":                     "解除主号风控冻结",
	"POST /accounts/:id/warmup/exempt":                     "设置主号预热豁免",
	"GET /system/key-rotation/status":                      "读取密钥轮换状态",
	"GET /system/key-rotation/inventory":                   "读取加密凭据盘点",
	"POST /system/key-rotation/start":                      "启动密钥轮换",
	"POST /system/key-rotation/reject-unkeyed-tokens":      "更新历史令牌接收设置",
	"POST /system/key-rotation/retire-primary":             "退役历史主密钥",
	"GET /accounts/health-summary":                         "读取主号健康汇总",
	"GET /accounts/roi":                                    "读取主号资源收益",
	"GET /accounts/:id/readiness":                          "读取主号能力状态",
	"POST /accounts/:id/self-heal/probe":                   "探测主号恢复能力",
	"PATCH /accounts/:id/pacing":                           "更新主号节律设置",
	"GET /family/overview":                                 "读取家庭总览",
	"GET /apple-device-presets":                            "读取设备预设",
	"GET /apple-device-presets/preview-random":             "预览随机独立设备",
	"POST /accounts/device-onboard":                        "登记托管设备",
	"POST /accounts/:id/device-onboard/verify":             "验证托管设备",
	"GET /challenges":                                      "读取待办验证记录",
	"POST /challenges/:challenge_id/submit":                "提交待办验证",
	"POST /challenges/:challenge_id/code":                  "发送待办验证码",
	"POST /challenges/:challenge_id/approve":               "批准待办操作",
	"POST /challenges/:challenge_id/deny":                  "驳回待办操作",
	"GET /batch-jobs":                                      "读取批量任务列表",
	"POST /batch-jobs":                                     "创建批量任务",
	"GET /batch-jobs/:id":                                  "读取批量任务详情",
	"POST /batch-jobs/:id/:action":                         "执行批量任务操作",
	"GET /operators":                                       "读取操作员列表",
	"POST /operators":                                      "创建操作员",
	"PATCH /operators/:id":                                 "更新操作员",
	"DELETE /operators/:id":                                "删除操作员",
	"GET /audit-logs":                                      "读取管理操作记录",
	"GET /auth/sessions":                                   "读取当前操作员在线会话",
	"DELETE /auth/sessions/:id":                            "吊销操作员会话",
	"GET /inbox/messages/:id/journey":                      "读取邮件投递历程",
	"GET /inbox/journey":                                   "查询邮件投递历程",
	"GET /inbox/unattributed":                              "读取待归属邮件",
	"GET /inbox/unattributed/:id/raw":                      "下载待归属邮件",
	"POST /inbox/unattributed/:id/assign":                  "分配邮件归属",
	"DELETE /inbox/unattributed/:id":                       "删除待归属邮件",
}

func additionalHTTPOperation(path, method string) string {
	if title := additionalHTTPOperations[method+" "+path]; title != "" {
		return title
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	subjects := map[string]string{
		"dashboard": "运行概览", "accounts": "主号", "aliases": "隐私邮箱",
		"pool": "邮箱池", "inbox": "收件箱", "messages": "邮件",
		"family": "家庭", "device": "托管设备", "devices": "托管设备", "challenges": "待办验证",
		"tasks": "计划任务", "batch-jobs": "批量任务", "system": "系统运行状态",
		"pacing": "主号节律", "operators": "操作员", "audit-logs": "管理操作记录",
		"logs": "运行日志", "auth": "后台登录",
	}
	// Account-scoped routes expose their business area in the third segment.
	subject := subjects[parts[0]]
	if len(parts) > 2 && parts[0] == "accounts" {
		if nested := subjects[parts[2]]; nested != "" {
			subject = nested
		}
	}
	if subject == "" {
		subject = "后台接口"
	}
	verb := map[string]string{"GET": "读取", "POST": "执行", "PUT": "更新", "PATCH": "更新", "DELETE": "删除", "HEAD": "探测", "OPTIONS": "查询"}[method]
	if verb == "" {
		verb = "访问"
	}
	return verb + subject
}

func applicationLogIsSlow(fields map[string]string) bool {
	ms, err := strconv.ParseFloat(adminAPIApplicationLogAttribute(fields, "duration_ms"), 64)
	return err == nil && ms >= 3000 || adminAPIApplicationLogAttribute(fields, "is_slow") == "true"
}
