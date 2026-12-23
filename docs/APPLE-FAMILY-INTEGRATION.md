# Apple 原生家庭管理集成

Apple 原生家庭能力使用独立于 Apple Web 连接的会话和设备身份。每个 iCloud 主号可以保存自己的原生设备身份、原生会话与家庭摘要；主号邮箱身份改变时相关记录会清除。

## 当前进度

- 已实现 Apple URL Bag、FamilyKit 只读家庭信息、家庭资格、成员统计和 iCloud+ 共享储存读取。
- 已实现 Anisette v3 的 `client_info`、`provisioning_session` 和 `get_headers` 协议客户端，以及 Apple Root CA 信任链。
- 已建立独立的 `an1.` 设备加密和 `ans1.` 会话加密。设备和会话密文绑定主号 ID；管理接口只返回摘要。
- 管理端提供家庭总览、原生登录、验证码、成员管理、邀请、储存共享和订阅管理。登录流程使用 GSA SRP、2FA 与 `loginDelegates` 完成原生会话交换。
- 主动刷新使用原生会话及设备身份；可恢复的委托认证会先尝试恢复。明确的认证失效会更新会话状态，上游服务异常按请求错误返回，家庭摘要保留。
- 家庭写操作支持创建家庭、共享及加入储存、邀请与接受邀请、使用受信任设备验证码添加池内成员，以及移除成年成员。

## 服务配置

| 环境变量 | 用途 | 默认值 |
| --- | --- | --- |
| `ICLOUD_API_DEVICE_SIDECAR_URL` | 原生设备 Sidecar 服务地址（每账号自动引导独立虚拟设备、ADI 与 NAC/SAP 硬件签名） | 空（`compose.sidecar.yaml` 默认 `http://device-sidecar:7979`） |
| `ICLOUD_API_DEVICE_SIDECAR_TOKEN` | 与 `device-sidecar` 通信的鉴权令牌 | 空（启用 Sidecar 时必填） |
| `ICLOUD_API_ANISETTE_SERVERS` | Anisette v3 服务 URL，多个以英文逗号分隔 | 空 |
| `ICLOUD_API_FAMILY_CACHE_TTL` | 家庭摘要有效期 | `15m` |
| `ICLOUD_API_NATIVE_TIMEOUT` | 原生请求超时 | `30s` |

每个托管 Apple 账号由系统按「1 号 1 虚拟设备」原则自动在 Sidecar 中引导独立设备档案、合法序列号与 NAC 硬件证明上下文，避免跨号指纹串联。

Anisette 服务需要提供 `/v3/client_info`、`/v3/provisioning_session` 和 `/v3/get_headers`。公网服务使用 HTTPS；HTTP 仅允许私有网络地址。

私有网络的 Anisette HTTP 和 WebSocket 请求直连。公网 Anisette、Apple 的设备初始化、GSA、令牌交换和家庭请求使用该主号的代理链。关闭主号代理后直接连接目标，出站配置独立于环境代理。

## 管理接口

以下路径均相对于安装时的管理后台路径，继承现有管理员会话和 CSRF 保护：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| `GET` | `/api/v1/accounts/:id/apple-native-auth` | 原生状态摘要 |
| `POST` | `/api/v1/accounts/:id/apple-native-auth` | 使用 Apple ID 密码发起原生登录 |
| `POST` | `/api/v1/accounts/:id/apple-native-auth/code` | 按 `challenge_id`、`method` 和 `phone_id` 请求验证码 |
| `POST` | `/api/v1/accounts/:id/apple-native-auth/verify` | 按 `challenge_id` 和六位数字 `code` 提交验证码 |
| `DELETE` | `/api/v1/accounts/:id/apple-native-auth` | 删除该主号原生会话，保留设备身份 |
| `GET` | `/api/v1/accounts/:id/family` | 读取缓存的家庭摘要 |
| `POST` | `/api/v1/accounts/:id/family/refresh` | 使用原生会话更新家庭摘要 |
| `POST` | `/api/v1/accounts/:id/family/create` | 创建空家庭，请求体为 `{}` |
| `POST` | `/api/v1/accounts/:id/family/share-storage` | 组织者开启共享储存，请求体为 `{}` |
| `POST` | `/api/v1/accounts/:id/family/join-storage` | 成员加入共享储存，请求体为 `{}` |
| `GET` | `/api/v1/accounts/:id/family/candidates` | 列出池内候选账号，可用 `check_target_id` 查询 Apple 当前资格 |
| `POST` | `/api/v1/accounts/:id/family/members/add` | 提交 `target_account_id`、`target_password` 及可选 `auto_join_storage` |
| `POST` | `/api/v1/accounts/:id/family/members/add/verify` | 提交 `challenge_id` 和六位数字 `code` |
| `POST` | `/api/v1/accounts/:id/family/members/remove` | 使用 `member_key`、`target_account_id` 或原始 `member_apple_id` 选择成员 |
| `GET` | `/api/v1/accounts/:id/family/invitations` | 列出当前管理员发起、与该账号相关的有效邀请 |
| `POST` | `/api/v1/accounts/:id/family/invitations` | 向池内 `target_account_id` 发起邀请 |
| `POST` | `/api/v1/accounts/:id/family/invitations/accept` | 目标账号提交 `invitation_id` 或外部 `invitation_code` |
| `GET` | `/api/v1/family/overview` | 搜索、角色筛选、汇总和分页 |

所有接口都继承管理员 Session；`POST` 和 `DELETE` 还要求 `X-CSRF-Token`。路径同时支持安装级随机管理前缀和固定兼容前缀 `/admin/api/v1`。

登录完成时返回 HTTP 200 和 `session`。需要验证码时返回 HTTP 202 和 `challenge_id`、当前 `method`、`trusted_phones`、`selected_phone_id`、`request_after` 与 `expires_at`。使用 `method=trusted_device` 请求受信任设备验证码，使用 `method=sms` 时须传入列表中的 `phone_id`。提交验证码使用六位数字字符串。验证码请求受 60 秒冷却和 Apple 限流约束，限流响应可能带 `Retry-After`。

验证码流程有效期为 10 分钟。挑战摘要保存在数据库，实际登录流程还依赖进程内状态；换主号登录身份、换代理或重启服务后，请重新发起登录。每个账号保留所有有效挑战和最近 32 条已结束记录。iCloud 令牌交换失败时，原生会话显示 `delegate_failed`，服务保留加密的可信登录 Cookie 供下次登录使用。

家庭读取返回 `{data:{account_id,native_status,snapshot}}`；`snapshot` 为空表示尚无本地家庭摘要，刷新会直接从 Apple 更新它。总览支持 `q`（最多 200 个字符）、`role=all|organizer|member|none|unconnected`、`limit=1..1000`、`offset=0..1000000`，返回 `summary`、`items` 和 `pagination`。`none` 指已有家庭摘要且当前不是成员；`unconnected` 指尚未完成原生认证。

`snapshot.members` 最多返回 10 个成员，包含脱敏的 `apple_id`、`member_key`、`display_name`、`organizer`、`self`、`child`、`status`，以及可识别的 `local_account_id` 和 `local_role`。`storage_participating` 仅在 Apple 明确返回该成员的共享储存状态时出现；`false` 表示明确未参与，字段缺省表示未知。`member_key` 是当前主号内的成员选择值，调用仍需管理员会话及该账号的操作权限。

移除时优先提交列表中的 `member_key`；池内成员也可只传 `target_account_id`。兼容的 `member_apple_id` 要使用原始 Apple 登录身份，脱敏值仅用于展示。多个选择字段同时出现时须指向同一个成员。服务从该组织者的摘要取得原始身份，再读取 Apple 当前成员列表，确认唯一成年成员后执行移除。无效选择值或身份冲突返回 HTTP 400 和 `FAMILY_TARGET_INVALID`。

添加成员使用组织者的设备和代理为目标账号取得临时 PET。Apple 要求受信任设备验证码时返回 HTTP 202，包含 `challenge_id`、`target_account_id`、`target_email` 和 `expires_at`。会话有效期为 10 分钟，连续 5 次错码后失效。成员添加成功与共享储存加入分别在响应中报告。

池内邀请有效期为 15 分钟。接受时一次性取出凭据并清除数据库密文。外部邀请码仅用于本次请求。添加或移除成员的连接中断时，服务读取最新成员列表确认结果；收到 `FAMILY_WRITE_UNCONFIRMED` 后先刷新家庭状态。

## iCloud+ 储存与订阅

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| `GET` | `/api/v1/accounts/:id/icloud-plus/overview` | 读取当前配额、报价、Store 会话、订阅和最近五次操作 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/store-session` | 提交 Apple ID 密码登录 Store |
| `POST` | `/api/v1/accounts/:id/icloud-plus/store-session/verify` | 提交 `challenge_id` 和六位数字 `code` |
| `DELETE` | `/api/v1/accounts/:id/icloud-plus/store-session` | 删除 Store 会话和待完成的验证流程 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/gift-card/prepare` | 预检 Apple 礼品卡兑换上下文与当前账户余额 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/gift-card/redeem` | 在主号按需 Store 会话下兑换礼品卡（含幂等键与状态回查） |
| `POST` | `/api/v1/accounts/:id/icloud-plus/subscribe` | 开通 50 GB 月付订阅 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/cancel-auto-renew` | 关闭当前 iCloud+ 订阅的自动续费 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/resume-auto-renew` | 为支持的 NCSub 50 GB 订阅恢复续费 |
| `POST` | `/api/v1/accounts/:id/icloud-plus/purchases/:key/resolve` | 人工处置结果未知的交易 |

**按需 Store 会话原则（v0.3.0-rc.1）**：日常保活与冷备健康巡检不再探测 Store 会话，家庭子号也完全不参与 Store 会话管理；仅在主号主动执行礼品卡充值、开通/管理 iCloud+ 订阅或相关家庭共享写操作时，按需建立并自动维护 Store 会话，彻底消除无意义的冷备失活报错。

储存配额和报价使用原生会话，订阅管理与礼品卡兑换另需同一主号的 Store 会话。概览默认读取本地摘要并返回 `cached: true`；`?refresh=true` 请求 Apple 并返回 `cached: false`，`observed_at` 表示摘要采集时间。同一账号共享正在执行的更新，同时最多更新 4 个不同账号，每次限时 45 秒，容量占满时返回 HTTP 429 和 `APPLE_OVERVIEW_BUSY`。摘要绑定当前登录身份、代理及原生与 Store 会话；身份变化或相关操作作废摘要后，较早请求的结果不会重新写入。

概览的 `effective_tier` 为 `unknown`、`free_5gb`、`plus_50gb` 或 `plus_higher`；`effective_source` 区分免费、直接订阅、Apple One、家庭共享和配额权益。`available_actions` 返回当前可用的 `subscribe_50gb`、`downgrade_free`、`resume_50gb`。`storefront_region` 与 `storefront_currency` 来自 Storefront。Store 登录返回 HTTP 202 时，使用返回的 `challenge_id` 继续验证，有效期为 10 分钟。验证过程复用同一登录和代理。

购买须传入 `idempotency_key`、`confirm_recurring: true`、`offer_name`、`currency` 和 `price_minor`。50 GB 月付使用当前 Storefront 的受支持币种和实时正价；`currency` 为三个大写字母，`price_minor` 必须原样使用报价返回的正整数。当前接口沿用百分之一货币单位表示金额，包含 JPY、KRW 等币种；Apple 收银台的千分之一单位金额由服务转换。遇到新版条款时，可以提交当前 `expected_terms_version`，或在省略版本时提交 `accept_latest_terms: true`，由服务取得当前版本并提交同一版本的确认表单。显式旧版本不会被自动替换；HTTP 409 的 `error.details.terms_version` 返回待确认版本。

订阅的 `protocol` 区分 `speedysub` 和 `ncsub`。NCSub 的当前付费套餐与下次续费套餐分别返回：关闭 50 GB 续费会把 `next_renewal_tier` 设为 `free_5gb`，当前订阅可持续到 `expiration_date`；恢复后为 `50gb`。`resumable_50gb` 表示可恢复，`downgrade_blocked_reason` 说明降级受限原因。Apple 返回免费套餐警示或套餐容量冲突时，服务停止写入并返回相应状态。

关闭续费须传入 `idempotency_key` 和 `confirm_cancel: true`；恢复续费须传入 `idempotency_key` 和 `confirm_recurring: true`。相同幂等键返回原交易记录。购买以有效订阅及配额为准，取消与恢复以订阅的续费状态为准。收到 `verification_pending` 时，使用 `?refresh=true` 读取订阅与配额并更新账本。两分钟后仍无明确结果的交易转为 `unknown`，继续阻止新交易；服务不会自动重发订阅或条款写入。

管理员确认 Apple 账单后，可向处置接口提交 `state: completed|failed` 和 `resolution_note`。原因最多 2048 UTF-8 字节，记录保留 `resolved_by_admin_id` 和 `resolved_at`。处置只更新本地记录；相同管理员重复提交同一决定和原因时返回原记录。

## APS 受信任设备推送

在主号页面导入 Apple 已签发的客户端推送证书与匹配的 RSA 私钥。可一并填写已有的 64 位十六进制 PushToken，无需填写时可留空。启动监听后，服务通过该主号的代理配置连接 Apple Courier，并保存连接返回的令牌。家庭详情和原生登录使用当前主号的有效 PushToken。池内成员的临时原生登录沿用组织者的设备配置。

同一主号只运行一个监听连接，列表保留最近 20 条事件。发起监听的管理员可在 5 分钟内响应同一 Apple 会话的登录审批。审批需要有效的原生会话及 Apple Heartbeat 令牌。停用主号、删除凭据或更改代理会断开连接。服务重启后可使用已保存的凭据重新连接。

参考实现：[Laky-64/appleservices](https://github.com/Laky-64/appleservices)（MIT）。
