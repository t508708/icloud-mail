# Apple 后端协议与资源治理交付

## 变更行为

- 订阅读取兼容 speedysub 与 MZFinance NCSub；区分当前生效容量与下一周期续费套餐。当前 50GB、下一周期免费时可恢复续费。
- NCSub 关闭与恢复续费只发送一次 finishEditNCSub GET，限制 HTTPS、Apple Store 主机、固定路径及 quota；不跟随跳转、不复用连接重发。发送后只读取状态确认。
- 新购确认同时读取订阅与配额。未明确的交易继续占用账号预约；相同幂等键返回原记录，具备该账号计费权限的其他管理员也能查看及处置。
- 仅开放 50GB 购买和免费方案切换，Apple One 与更高档位不展示独立切换动作。报价使用实时 Storefront 金额；金额原样往返，继续采用接口现有百分之一单位。
- 默认概览只读本地摘要；显式 refresh 合并同账号请求，最多 4 个不同账号、每次 45 秒。缺少有效观测时返回 unknown。
- 原生 IMAP 刷新清除旧邮件令牌并重新读取配置；旧持久 ATOKEN 拒绝标记不再永久禁用新尝试。明确拒绝按当前会话代次在内存记录，托管网关继续取件。
- 原生会话恢复使用已存密码与本机受信任设备码；GSA apptokens 仅用于允许的服务票据，不用于 PET。原生、Store、家庭与配对网络操作使用锁外执行、短锁来源确认及 CAS 发布。
- 支持中国分区的原生服务主机和统一设备资料。APS Courier 支持多主机与 443 备用连接，令牌轮换在同一事务更新相关设备记录。
- 家庭成员摘要关联当前控制台账号，成员响应脱敏并提供 member_key；支持短信二次认证和有界写后读取确认。
- 家庭变更和账单结果使相关主子号摘要失效；账本结果与失效操作同事务完成，账号行按 ID 顺序取得。较早启动的刷新结果受代次比较约束。
- mailws2 每批最多 20 个线程、32 封邮件，正文每封 64 KiB、合计 512 KiB，窗口逐步扩大至 1024 个线程；归档后推进位置，窗口完成后下一轮从最新邮件继续。
- 慢收件使用 Cookie CAS，首个按需调用方也遵守自身取消时间；原生模式可启动 IDLE。分享页面等待收件后重新确认凭据及启用状态。
- 入驻支持同邮箱未完成流程续接；系统自检按实际收件通道判断所需能力。

## API 字段

以下路径相对于管理 API 前缀，沿用管理员会话、账号权限与 CSRF。

| 接口 | 新增或变化 |
| --- | --- |
| GET /accounts/:id/icloud-plus/overview | 默认本地读取；refresh=true 才主动更新；增加 available_actions、storefront_region、storefront_currency、cached、observed_at |
| overview.subscription | protocol、next_renewal_tier、resumable_50gb、downgrade_blocked_reason；保持原订阅字段 |
| POST /accounts/:id/icloud-plus/resume-auto-renew | 新增；请求 idempotency_key、confirm_recurring=true；使用同一交易账本 |
| POST /accounts/:id/icloud-plus/cancel-auto-renew | 兼容 NCSub 免费预约，当前付费周期保持至到期 |
| POST /accounts/:id/icloud-plus/subscribe | 增加 accept_latest_terms；兼容 expected_terms_version；条款响应带 error.details.terms_version |
| family snapshot.members[] | apple_id 脱敏；member_key、display_name、organizer、self、child、storage_participating、status、local_account_id、local_role；可选字段按观测返回 |
| POST /accounts/:id/family/members/remove | 可单独提交 member_key、target_account_id 或 member_apple_id；同时提交须选中同一成员 |
| 家庭成员二次认证响应 | method、phone_id 用于短信与受信任设备方式 |
| GET /system/self-test | 按实际收件与账号角色报告能力，闲置就绪通道不误报降级 |

完整接口说明见 [OpenAPI](openapi.yaml) 和 [家庭管理集成](APPLE-FAMILY-INTEGRATION.md)。

## 资源上限与释放

| 对象 | 行为与上限 |
| --- | --- |
| 账号互斥表 | 引用计数，最后一个使用者离开即删除 |
| 概览更新 | 最多 4 个不同账号同时执行；结束即删除合并记录 |
| 家庭操作与原生认证 | 各有最多 4 个进行中的操作；重叠账号及时返回忙状态 |
| 原生、Store、成员待验证流程 | 共用 1024 个保留名额；结束、注销、过期和服务关闭时释放 |
| Circle | requester、responder、准备中的操作合计 1024；过期移除，借用对象在使用结束后释放 |
| 出口断路器 | 最多 1024 条；闲置释放；旧 permit 不会更新淘汰后重建的记录 |
| Runtime 出口预算 | 最多 1024 个出口，闲置 1 分钟释放；满额时延期，保持近期额度 |
| Runtime 状态 | 非活跃历史有 4096 条容量与 5 分钟有效期；活跃 owner 状态保留 |
| Sidecar 路由 | 服务直接使用数据库固定路由；独立 pin API 最多 4096，支持显式释放 |
| 原生邮件拒绝记录 | 最多 4096 个账号，绑定加密会话代次 |
| 原生恢复冷却 | 最多 1024 条，过期删除 |
| Store 自动续签 | 最多 128 条进行中或冷却记录，失败冷却 2 分钟 |
| 单账号家庭和 Plus 摘要 | 原地 Upsert；成员最多 10，成员 JSON 和 Plus JSON 各小于 4 KiB |
| 已结束挑战摘要 | 每账号保留最近 32 条；有效待验证记录按有效期处理 |
| 后台续签 | 复用 runtime 的 4 个 worker 和出口预算；没有新增逐账号常驻 ticker |
| 临时 HTTP 连接 | Close 调用 CloseIdleConnections；上游响应限量读取，敏感字节缓冲用后 clear |

新增后台任务使用稳定 dedupe key，原行更新排期；连续接管不会不断插入新任务。PostgreSQL 迁移负责更新字段及交易约束。

## 构建与静态检查

在仓库根目录依次执行以下命令。

```sh
GOMEMLIMIT=512MiB GOMAXPROCS=2 go vet -p 1 ./...
GOMEMLIMIT=512MiB GOMAXPROCS=2 CGO_ENABLED=0 go build -p 1 -o /dev/null ./cmd/icloud-api
git diff --check
```

## 文件清单

- `cmd/icloud-api/main.go`
- `docs/APPLE-FAMILY-INTEGRATION.md`
- `docs/BACKEND-PROTOCOL-DELIVERY.md`
- `docs/WEBMAIL-AND-TRUST.md`
- `docs/openapi.yaml`
- `internal/apple/types.go`
- `internal/apple/webmail.go`
- `internal/applefamily/aps_service.go`
- `internal/applefamily/challenge_coordinator.go`
- `internal/applefamily/circle_service.go`
- `internal/applefamily/device_onboard.go`
- `internal/applefamily/egress_breaker.go`
- `internal/applefamily/icloud_plus.go`
- `internal/applefamily/member_add.go`
- `internal/applefamily/mutations.go`
- `internal/applefamily/native_auth.go`
- `internal/applefamily/native_delegate.go`
- `internal/applefamily/native_hme.go`
- `internal/applefamily/native_mail.go`
- `internal/applefamily/runtime.go`
- `internal/applefamily/runtime_budget.go`
- `internal/applefamily/runtime_contract.go`
- `internal/applefamily/runtime_jobs.go`
- `internal/applefamily/service.go`
- `internal/applefamily/service_native.go`
- `internal/applefamily/sidecar_pool.go`
- `internal/applefamily/store_session.go`
- `internal/applefamily/store_session_auto.go`
- `internal/applenative/aps_client.go`
- `internal/applenative/delegate.go`
- `internal/applenative/device_sidecar_pool.go`
- `internal/applenative/family_mutations.go`
- `internal/applenative/family_readonly.go`
- `internal/applenative/gsa.go`
- `internal/applenative/gsa_twofactor.go`
- `internal/applenative/hme.go`
- `internal/applenative/icloud_plus.go`
- `internal/applenative/mail.go`
- `internal/applenative/store_purchase.go`
- `internal/applenative/store_session.go`
- `internal/domain/apple_native.go`
- `internal/domain/models.go`
- `internal/hmesync/account_channel.go`
- `internal/hmesync/account_directory.go`
- `internal/hmesync/account_renewal.go`
- `internal/hmesync/alias_delete_batch.go`
- `internal/hmesync/alias_retirement_reconcile.go`
- `internal/hmesync/automatic_login_attempt.go`
- `internal/hmesync/automatic_login_demand.go`
- `internal/hmesync/connection_operations.go`
- `internal/hmesync/connection_readiness.go`
- `internal/hmesync/creation_budget.go`
- `internal/hmesync/forwarding.go`
- `internal/hmesync/native_alias_management.go`
- `internal/hmesync/native_hme.go`
- `internal/hmesync/receiver_webmail.go`
- `internal/hmesync/runtime_evict.go`
- `internal/hmesync/service.go`
- `internal/hmesync/webmail.go`
- `internal/httpserver/admin_family.go`
- `internal/httpserver/admin_family_mutations.go`
- `internal/httpserver/admin_grants.go`
- `internal/httpserver/admin_icloud_plus.go`
- `internal/httpserver/admin_inbox_dashboard.go`
- `internal/httpserver/admin_system.go`
- `internal/mail/shared_receiver.go`
- `internal/mail/webmail_archive.go`
- `internal/store/apple_native.go`
- `internal/store/apple_native_migrate.go`
- `internal/store/apple_store.go`
- `internal/store/archive.go`
- `internal/store/device_first_challenge.go`
- `internal/store/device_first_jobs.go`
- `internal/store/device_first_lease.go`
- `internal/store/store.go`
- `internal/syncer/alias_demand.go`
- `internal/syncer/forward_drain.go`
- `internal/syncer/mailbox_events.go`
- `internal/syncer/manager.go`
- `internal/syncer/native_fallback.go`
- `internal/syncer/shared_receiver.go`
- `internal/applefamily/aps_token.go`
- `internal/applefamily/challenge_capacity.go`
- `internal/applefamily/family_operations.go`
- `internal/applefamily/family_overview.go`
- `internal/applefamily/native_recovery.go`
- `internal/applefamily/plus_cache.go`
- `internal/applenative/store_errors.go`
- `internal/applenative/store_ncsub.go`
- `internal/domain/family_members.go`
- `internal/store/apple_plus_snapshot.go`
- `internal/store/aps_rotation.go`
- `internal/store/family_snapshot.go`
- `internal/store/native_login_cas.go`
- `internal/store/native_session_cas.go`
- `internal/store/runtime_jobs.go`
- `internal/store/system_requirements.go`
