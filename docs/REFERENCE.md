# 配置、接口与兼容参考

本页保留完整的配置、批量删除、凭据轮换、旧接口兼容及成组备份说明。项目概览和当前发布版本见 [README](../README.md)。

项目地址：<https://github.com/t508708/icloud-mail>。本项目基于 [mangobubu/icloud-api](https://github.com/mangobubu/icloud-api)；来源与当前许可状态见 [NOTICE.md](../NOTICE.md)。

包含 Web 控制面板、项目 Key、批量自动取号、幂等领取、确认/释放/续期、凭据联动轮换和定时创建。首次安装和交付包使用请先阅读 [交付与安装](../DELIVERY.md)，邮箱池说明见 [邮箱池](POOL.md)。复制 `.env.example` 后 HTTP 端口为 `8788`；不使用环境文件时 Compose 的默认端口为 `8080`。

本服务把 iCloud 隐私邮箱的新邮件归档到本地，并且只向外提供两种取件能力：

1. `GET /api/v1/otp`：按邮箱取码；使用示例配置时返回最新一条，未收到时返回 `[]`，也可配置返回验证码历史。
2. 标准只读 IMAPS：按邮箱读取完整 MIME；正文已淘汰或不可用时返回保留原标题的占位邮件。

`POST /oauth2/v2.0/token` 只为 IMAPS 的 XOAUTH2 登录签发一小时访问令牌，不构成第三种取件方式。服务签发的 API Key、IMAP 密码、client ID、refresh token 和 access token 都是本服务凭据，不是 Microsoft 凭据。

> [!WARNING]
> 本项目是非官方自托管工具，依赖 iCloud IMAP 和可能变化的 Apple Web 接口。上线前请使用可承受风险的账号验证登录、隐私邮箱目录同步和真实投递，并把 PostgreSQL、keys 卷与 mail archive 卷纳入同一个备份恢复点。本服务适合作为取码和邮件归档入口，不应成为重要邮件的唯一副本。

## 核心能力

- 管理多个 iCloud 主号及其隐私邮箱，继续支持目录同步和自动创建。两通道可用时每主号每小时安排 23 个错峰时段，新通道最多 19 次、旧通道最多 4 次；新通道过期、旧通道可用时降级为旧通道最多 5 次，重新登录新通道后自动恢复 19＋4。独立滚动记账，切换不清空额度和冷却；创建通道限流默认冷却 1 小时，尊重 Apple 更长的 Retry-After。详见 [创建规则](HME-LIMITS.md) 与 [通道恢复](AUTO_CREATION_CHANNELS.md)。
- 活跃收件增量检查主号游标之后的新 UID，归档命中已登记邮箱的近期邮件，包括上游已读和未读邮件。
- 新建隐私邮箱拥有独立、版本化的 API Key、IMAP 密码、client ID 和 refresh token；迁移前已经领取的旧 alias 保留 legacy API Key 和直达链接。
- 通过派生取码 URL 或 Bearer API Key 触发按需取件；默认返回最新一条，也可读取最近 100 条验证码历史。共享模式同 root 容量 2、每 2 秒恢复 1 次，长等待结束不追加冷却；旧路径仍为完成后 2 秒。详见 [取件限流](PICKUP-RATE.md)。
- 通过密码或 XOAUTH2 登录只读 IMAPS，读取完整 MIME、稳定本地 UID 和归档占位邮件。
- 活跃主号共享 IDLE 通知和增量收件；10 分钟无人取件后休眠，多个隐藏邮箱共用归档结果，不重复向 Apple 搜索。
- 原始 MIME 按 SHA-256 去重保存到独立卷，容量超限时只淘汰最早正文，永久保留邮件元数据。
- 管理界面支持配置为 `/admin/`；未配置时使用首次启动生成的随机路径。管理 API 默认仅挂载在 `<admin-path>/api/v1`，旧固定 `/admin/api/v1` 兼容入口默认关闭（仅在显式设置 `ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT=true` 时应急保留至 `2027-01-05`）。

Apple Account 新通道可独立登录，不要求先登录 iCloud Web 旧通道；等待中的批量任务不阻挡重新登录。新通道会话单独加密保存，旧通道退出或过期不清除新通道会话。停用的主号仍可登录配置，但保持暂停分配和创建。隐藏邮箱只读目录同步优先使用旧通道；旧通道登录缺失或认证失效时，可尝试已保存的新通道并严格核对转发归属。创建前转发目标校验、创建后目录确认、停用与删除仍使用既有旧通道流程。目录缺少隐藏邮箱服务入口时保留登录状态并单独说明原因，不绕过限流或服务故障。

```text
iCloud 主号 INBOX
  └─ 增量同步与 MIME 去重
      ├─ 隐私邮箱 A ─ OTP API / 只读 IMAPS
      ├─ 隐私邮箱 B ─ OTP API / 只读 IMAPS
      └─ 隐私邮箱 C ─ OTP API / 只读 IMAPS
```

## 快速启动

要求 Docker Engine、Docker Compose v2。直连 iCloud IMAP 时需要 iCloud 主号 App 专用密码；iCloud 转发第三方 IMAP 或自定义邮箱模式则填写对应邮箱服务的 IMAP 密码。

```bash
git clone https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env
docker compose pull
docker compose up -d --wait
# 如需从本地源码构建，改用：docker compose -f compose.yaml -f compose.build.yaml up -d --build --wait
docker compose ps
curl -fsS http://127.0.0.1:8788/healthz
```

以上示例将 HTTP 发布在 `127.0.0.1:8788`，IMAPS 发布在 `127.0.0.1:1993`，管理入口为 `/admin/`。云服务器可通过 SSH 隧道访问，或按 [公网部署](PUBLIC.md) 配置 HTTPS 反向代理。首次启动会在 keys 卷中保存管理路径，并生成管理员密码、外部登记接口的 OAuth token、主密钥，以及本地持久化 IMAPS 自签证书。

```bash
docker compose exec -T icloud-api cat /app/keys/admin-password
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/oauth-token
docker compose exec -T icloud-api cat /app/keys/public-imap-cert.pem
```

`admin-path` 支持 `/admin/` 或 `/<32位小写十六进制>/admin/`。新安装可通过 `ICLOUD_API_ADMIN_PATH=/admin` 指定短路径；未设置时生成随机路径。现有安装切换路径需先备份并停止应用，同时更新环境设置和 keys 卷中的 `admin-path` 文件，保留文件权限与属主，再启动。管理界面、静态资源和前端路由跟随配置路径，管理 API 的入口是去掉该值结尾 `/` 后再拼接 `/api/v1`。OpenAPI 的 `{admin_path}` 变量使用去掉首尾 `/` 的值。随机路径模式下默认仅开放 `<admin-path>/api/v1`（旧固定 `/admin/api/v1` 兼容路由默认关闭，仅在显式配置 `ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT=true` 时临时保留至 `2027-01-05`）；短路径模式本身即使用 `/admin/api/v1`。两种模式均执行登录限流、会话认证和 CSRF 校验，Cookie 受管理路径限制。管理响应默认使用 `Cache-Control: no-store, private`，返回明文凭证的处理器会覆盖为 `no-store`。

使用 `admin` 和首次生成的密码登录管理路径，添加 iCloud 主号后同步或手动登记隐私邮箱。管理端支持创建邮箱分组，并在“全部隐私邮箱”或主号详情中把单个、勾选的隐私邮箱移动到所选分组；删除分组不会删除邮箱，只会将其恢复为未分组。对已完成 Apple 登录且主号没有同步错误的 iCloud 隐私邮箱，可以在“全部隐私邮箱”中勾选后执行“从 Apple 删除”：服务会先调用 Apple 的停用/永久删除流程，只有 Apple 确认删除成功后才清理本地记录；明确失败的项目会保留对应项并返回逐项错误。批量操作支持后台任务及状态轮询；任务中断后尚无结果的项目，其远端结果待核查，详见下方“批量 Apple 删除后台任务”。自定义邮箱不走此 Apple 删除流程。公开接口说明位于 <http://127.0.0.1:8788/docs/>，机器可读契约见 [`docs/openapi.yaml`](openapi.yaml)。

每个主号可配置上游隐式 TLS IMAP 主机、端口和登录用户名，默认是 `imap.mail.me.com:993`。已有隐私邮箱后仍可修改这三项，但这代表切换邮箱来源：服务会清除该主号旧来源的同步游标、v1 快照、消费与 `Seen` 状态、v2 归档和 OTP 历史，轮换公开 IMAPS 的 `UIDVALIDITY`，再从新来源建立不回填历史的基线。单纯修改 IMAP 密码（直连 iCloud 使用 App 专用密码，第三方转发使用第三方 IMAP 密码）或重新启用主号只重置同步状态，不删除已有邮件。已有隐私邮箱后主号邮箱地址仍不可修改。

收件规则分为三套：

1. `mailbox_type=icloud` + 默认 `imap.mail.me.com:993` + iCloud 主号用户名：直连 iCloud IMAP，按 Apple 原始投递头匹配隐私邮箱。
2. `mailbox_type=icloud` + 非默认 IMAP 来源（主机/端口或用户名不同于 iCloud 默认）：iCloud 隐私邮箱经转发后从第三方 IMAP 读取；仍保留 iCloud 类型，按 `X-ICLOUD-HME` 和转发链路投递头匹配。
3. `mailbox_type=custom`：自定义域名邮箱，按 `X-Original-To`、`Original-Recipient`、`Delivered-To` 等原始投递头匹配本地地址。

如果 iCloud 隐私邮箱已在 iCloud 设置中转发到第三方邮箱，`邮箱类型` 仍应选择“iCloud 隐私邮箱”，而 IMAP 主机和用户名应填写第三方邮箱的 IMAP 来源；用户名应使用最终物理投递目标/第三方 IMAP 登录邮箱（例如 `mango@example.com`）。服务会用 `X-ICLOUD-HME` 的 `p=`/`f=` 路由信息，并结合 `Delivered-To`、`X-Original-To`、`Original-Recipient` 以及常见 Apple 原始收件人头识别隐私邮箱。Apple 的 `f=` 可能是中间转发地址，不一定等于最终 `Delivered-To`，所以原始投递头中应同时能核对转发链和配置的最终目标。若转发服务删掉 `X-ICLOUD-HME` 和包含隐私地址的原始投递头、只在 `To/Cc` 留下隐私地址，默认安全策略不会信任该地址；仅可在理解伪造风险后显式启用弱收件人头。不要因为 IMAP 来源是第三方就把主号改成“自定义邮箱”，那会停用 iCloud 的地址同步和自动创建规则。

以上三套规则只决定邮件取件与归属。Apple 隐私邮箱目录同步和自动创建仍按 Apple 返回的默认转发目标与 iCloud 主号邮箱做现有校验；如果 Apple 的默认转发目标是另一个中间地址（例如标头中的 `f=`），现有地址可以正常取件，但目录同步或自动创建可能报告转发目标不匹配。完整支持该场景需要单独保存 Apple 转发目标，不能用最终 IMAP 用户名代替中间地址。

添加主号时也可以选择“自定义邮箱”。自定义模式单独保存邮箱后缀（例如 `example.com`），同一后缀只能配置一个主号；IMAP 密码使用 `imap_password` 提交并按原值加密保存。它不会调用 Apple，也不会改变 iCloud 隐私邮箱原有的每小时自动创建规则。在主号详情中输入生成数量即可批量生成随机地址，格式为 8–12 位小写英文字母和数字加 `@后缀`，同一批次和全局地址表都会阻止重复，地址也不能与主号的 IMAP 登录身份相同。单次最多生成 1000 个，可多次分批生成，`custom` 主号的累计数量不设上限。自定义地址的删除只清理本地记录，不会请求 Apple。

## 批量 Apple 删除后台任务

“主号管理 → 管理”的隐私邮箱表格上方提供关键词、全部/启用/停用筛选、当前页全选及“从 iCloud 永久删除隐藏邮箱”按钮。选择仅限当前主号和当前页；修改筛选、翻页或切换主号会清空选择。选择“全部”分页时，系统会逐页取齐符合筛选的邮箱。批量删除经一次数量确认后在后台执行，页面展示进度、限流等待和逐项结果，刷新或离开后可恢复查询。待 Apple 目录确认的邮箱暂不参与选择，自定义邮箱隐藏 Apple 批量删除入口。

列表接口 `GET /aliases` 支持 `enabled=true|false`，省略或留空返回全部状态，可与 `account_id`、`query` 和分页参数组合；总数按筛选后的记录计算。该状态是本项目记录的启用状态，核对 Apple 端是否停用请先同步 Apple 目录。主号自身的隐私邮箱总计保留未筛选总数。

以下路径均相对于 `<admin-path>/api/v1`（旧固定 `/admin/api/v1` 兼容入口默认关闭，仅在开启 `ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT=true` 时临时可用）。提交和轮询都需要有效管理 Session；`DELETE` 还需 `X-CSRF-Token` 及同源校验。后台任务只脱离提交请求的连接生命周期，不免除管理会话和凭据轮换保护。

| 请求 | 成功响应 | 用途 |
| --- | --- | --- |
| `DELETE /aliases/batch`，正文 `{"alias_ids":[101,102]}` | `200 data {requested,deleted,failed,results}` | 保留原同步接口及结果格式 |
| `DELETE /aliases/batch?async=1`，正文含 `alias_ids` 和 `operation_id` | `202 data {job_id,status,requested,processed,deleted,failed,results,request_id,created_at,updated_at}` | 提交后台任务，或取得幂等重试对应的原任务 |
| `GET /aliases/batch/jobs/latest` | `200 data` 为任务对象或 `null` | 优先返回当前管理员的 active 任务，否则返回按创建时间最近的任务；没有任务时为 `null` |
| `GET /aliases/batch/jobs/:jobID` | `200 data` 为任务对象 | 按 ID 轮询；ID 格式无效或当前管理员名下无该任务时返回 `404`，不泄露其他管理员的同 ID 任务 |

异步请求示例正文：

```json
{
  "alias_ids": [101, 102],
  "operation_id": "a1b2c3d4-5678-4abc-8def-0123456789ab"
}
```

`alias_ids` 为 1–1000 个不重复的正整数。异步模式必填 `operation_id`：16–128 个 ASCII 字母、数字、`-` 或 `_`。`job_id` 就是原 `operation_id`，任务身份和幂等键按管理员隔离；不同管理员可以使用相同 `operation_id` 创建各自的任务，读取只返回当前管理员名下的任务。客户端仍建议使用 UUID，并在首次提交前保存此键和原始 ID 列表（包括顺序）。

若连接中断或响应丢失，优先直接 `GET /aliases/batch/jobs/<原 operation_id>`，即使尚未收到提交响应也可定位同一任务；页面恢复且未保存键时可查询 `jobs/latest`。同一管理员以相同 `operation_id` 和完全相同、顺序一致的 `alias_ids` 重试会返回原任务，包括并发重复提交，不重复删除；服务先查幂等键，再对新任务预检邮箱，因此原任务已经删除的本地 ID 不会使此类重试失败。原任务已 `completed` 或 `interrupted` 时也不会重新执行。不要因超时生成新键或重排、删减原列表。

任务状态为 `queued`、`running`、`completed`、`interrupted`，其中前两者属于 active。`completed` 表示本次处理已经结束，不表示所有地址删除成功；应结合 `deleted`、`failed` 和逐项结果判断。`processed` 只统计已持久化完成结果的项目，`requested` 表示请求总数；`request_id` 保留首次提交的追踪标识，与后续查询响应的 `X-Request-ID` 不必相同，`created_at`、`updated_at` 为 UTC RFC 3339 时间字符串（可含小数秒）。

正常进度的 `results` 只包含已有完成结果的项目，按原 ID 列表顺序返回，不为待处理项预填成功或失败；初始可为空数组，此时 `processed=deleted=failed=0`。每项包含 `id`、`address`、`deleted`，错误项可带 `code`、`message`、`local_retained`。`interrupted` 是例外：HTTP 响应会为尚无完成结果的剩余项合成 `code: BATCH_DELETE_INTERRUPTED`，说明“任务已中断，远端删除结果待核查”。这些项计入 `failed`，不计入 `processed`；其 `deleted: false` 不是远端仍存在的证明，`local_retained` 在实现中为 false、在 JSON 中省略，也不证明本地已经删除。不要把它们当作已完成项，也不要仅凭 `results.length` 或 `deleted+failed` 计算已处理进度。确认远端状态后再决定后续操作。

任务进度与对应逐项 audit 在同一事务中持久化；停止服务会取消后台执行并等待有界收尾，重启将遗留未终结任务标为 `interrupted`，不自动重放。已确认结果保留；本地任务/审计事务不等于 Apple 远端与数据库之间的原子事务，因此中断时仍可能存在待核查项目。后台运行上限为 2 小时；该上限不是完成全部删除的时长承诺。

每个管理员最多 1 个 active 任务，服务全局最多 2 个。原任务的幂等重试不新占任务名额；其他提交及全量轮换按以下规则处理：

| 条件 | HTTP / 错误码 | 调用方处理 |
| --- | --- | --- |
| 提交新任务时，当前管理员已有 active 任务或凭据正在轮换 | `409 BATCH_DELETE_IN_PROGRESS` | 查看当前管理员任务；轮换后重新登录 |
| 提交新任务时，服务全局任务名额已满 | `429 BATCH_DELETE_BUSY` | 稍后重试同一操作 |
| 同一管理员的相同 `operation_id` 携带不同 ID 列表（含顺序变化） | `409 IDEMPOTENCY_CONFLICT` | 核对原请求，保留原操作的键与列表绑定 |
| 后台任务执行器尚未启动或正在关闭 | `503 BATCH_DELETE_UNAVAILABLE` | 等服务就绪后重试 |
| 存在 active 删除任务时请求全量凭据轮换 | `409 BATCH_DELETE_IN_PROGRESS` | 等任务结束后再轮换；轮换不会占锁等待任务，从而阻塞进度轮询 |

Apple 调用按账号组织：同一账号逐条处理，复用会话校验（validate）和目录（directory）结果，并沿用每次响应更新后的会话；每个任务内不同账号最多 2 路并发，这与全局最多 2 个 active 任务是两层限制。异常时会重新读取并验证远端状态，不会仅清理本地记录来跳过 Apple 确认；若新一次读取的 Apple 目录确认地址已不存在，可以清理对应本地记录，旧缓存中的缺失本身不构成确认。在同一账号、无异常且 N 个地址都需要先停用再删除的模拟请求计数中，复用可将 `4N` 次调用降到 `2N+2`；这只是请求次数示例，不是实际耗时或固定加速比。实际时长和成功数仍取决于 Apple 响应、限流、会话状态及异常复核，单次接收 1000 项不代表承诺 1000 项成功。

后台删除对同一主号的请求设置至少 1 秒间隔；这是客户端的保守节流策略，不是 Apple 公布的配额。首次校验、读取目录或删除步骤出现限流时，任务保持 `running`，按 60、120、240 秒退避等待；若 Apple 提供更长的 `Retry-After`，采用更长等待。每个主号在同一批次最多恢复 3 次，成功读取或切换邮箱不会重置预算。等待结束后先用最新目录核对状态，再决定是否继续停用或删除，避免盲目重发已经成功的操作。会话失效、身份不匹配和持久化失败不按限流重试；停止服务及任务的 2 小时运行时限仍有效。

等待期间响应可带 `waits` 数组，含 `account_id`、`alias_id`、`operation`、`retry_at`、`attempt`、`max_attempts`，以及可用时的 `http_status`、`service_code`。等待不是终态，不增加 `processed` 或 `failed`；这些信息是当前进程的诊断状态，页面刷新后仍可查询，重启后按原规则显示 `interrupted`，不恢复倒计时或重放删除。持续限流用尽恢复次数后，实际受限项返回 `APPLE_RATE_LIMITED`，同主号后续未尝试项返回 `APPLE_BATCH_DEFERRED`，并保留本地记录；可选 `deferred` 计数是 `failed` 的子集，不应再次相加。界面仅重试状态查询，不会因为限流另建删除任务。日志保留固定步骤名、状态码及受约束的业务码，不记录上游响应正文或登录凭据。

限流等待只暂停对应主号：等待中的主号会让出任务内的执行名额，其他未限流主号继续处理，即使多个主号同时冷却也不会挡住后续正常主号。每个任务仍最多 2 个主号实际执行 Apple 操作；`waits` 可以与其他主号持续增长的 `processed`、`deleted` 同时出现。冷却等待也不会占用主号设置锁，期间仍可开启或关闭“自动创建隐私邮箱”；切换开关只更新本地计划，不会跳过 Apple 冷却。同一主号的实际 Apple 操作仍串行执行，批量删除恢复前会重新获取执行名额及账号锁，并检查身份及隐私邮箱状态。

## 管理端凭证与复制格式

新建或已领取 v2 凭证的隐私邮箱会显示完整的 API Key、IMAP 密码、client ID 和 refresh token。迁移前已经领取的 legacy alias 只显示已有 Key 前缀和旧直达链接，不会伪造不存在的 v2 凭证。管理端支持单条、勾选批量和全部复制；输出一行一个邮箱、无表头。

取码链接严格使用五个横线：

```text
alias@example.com-----https://HOST/api/v1/otp?token=DERIVED_TOKEN
```

IMAP/OAuth 严格使用四个横线：

```text
alias@example.com----IMAP_PASSWORD----CLIENT_ID----REFRESH_TOKEN
```

管理 API 的凭证响应设置 `Cache-Control: no-store`。legacy alias 使用兼容接口只轮换 API Key 和由其派生的旧直达链接，保留消费记录、邮件快照、IMAP `Seen` 状态及 credential mode。v2 alias 可显式轮换整套凭证，使旧 API Key、派生取码 URL、IMAP 密码、refresh token 和所有已签发 access token 同时失效。schema 迁移本身不会轮换已领取的 legacy Key。

需要在凭据泄露后整体止损时，可在安装级随机管理前缀或固定兼容入口调用 `POST <admin-path>/api/v1/aliases/rotate-all-credentials`。该接口要求有效管理 Session、`X-CSRF-Token` 和当前管理员密码，并提交 JSON `{"confirmation":"ROTATE_ALL","current_password":"CURRENT_ADMIN_PASSWORD"}`。重认证具有独立限流；`current_password` 与 `confirmation` 只用于本次校验，不得写入访问日志、应用日志或审计详情。

服务存在 `queued` 或 `running` 的批量 Apple 删除任务时，全量轮换返回 `409 BATCH_DELETE_IN_PROGRESS`，请等待任务结束后重试；此时不执行轮换，也不持有轮换锁等待后台删除，以保持任务进度可轮询。

全量轮换在同一事务中把所有 legacy alias 强制迁移为 v2，并为所有现有 v2 alias 轮换整套凭据。等待 Apple 目录确认的 alias 也会轮换；对应 `pending_alias_api_keys` 会同步更新为新凭证包的 API Key，原确认关系和领取流程保持不变。响应的 `data` 只返回 `total`、`rotated`、`migrated_legacy`、`rotated_v2`、`rotated_pending` 和固定为 `true` 的 `reauthentication_required`，不返回任何新凭据；其中 `rotated_pending` 是已轮换总数的子集。执行后，旧 legacy API Key 与 v1 直达链接，以及原 v2 API Key、派生链接、IMAP/OAuth 凭据和 access token 全部失效；邮件归档、消费/已读状态和 IMAP `Seen` 任务保留。管理员密码本身不变，但服务会提升执行管理员的 `password_version`、撤销该管理员的全部后台 Session，并清除随机管理路径与固定兼容路径的 Cookie，必须重新登录。

轮换与所有会消费或返回 alias 凭据的公开 HTTP 请求形成明确截止点。`GET /api/v1/otp`、`GET /api/v1/mail/latest`、`GET /api/v1/mail/recent[/]`、`POST /oauth2/v2.0/token` 和外部 `POST /api/v1/aliases[/]` 从鉴权前一直保护到响应写完；全量轮换会先等待这些已在途请求完成，再提交并返回成功。成功响应之后，使用任何旧 HTTP 凭据发起的新请求都会被拒绝。

IMAPS 不等待 HTTP 截止点。轮换提交后，旧 IMAP 密码和旧 access token 立即不能建立新会话；已经登录的会话会在下一条邮箱命令复验凭据版本并拒绝继续操作，IDLE 会话最迟在下一次轮询 tick 失效。提交时已经通过复验并开始执行的单条命令可以完成。

## OTP API

可以使用完整 API Key 的 Bearer 鉴权：

```bash
curl -H 'Authorization: Bearer API_KEY' \
  'https://HOST/api/v1/otp'
```

也可以直接访问管理端复制的派生取码 URL：

```bash
curl 'https://HOST/api/v1/otp?token=DERIVED_TOKEN'
```

默认成功响应是裸 JSON 数组，最新优先，每个邮箱最多保留 100 个非空 OTP 值：

```json
[{"otp":"876543","time":"2026-08-11T12:00:00+08:00"},{"otp":"123456","time":"2026-08-11T11:00:00+08:00"}]
```

设置 `ICLOUD_API_OTP_RETURN_LATEST_ONLY=true` 后，有记录时只返回上述数组第一项的裸 JSON 对象，也就是真正最新的有效 OTP：

```json
{"otp":"876543","time":"2026-08-11T12:00:00+08:00"}
```

旧变量 `ICLOUD_API_OTP_RETURN_LAST_ONLY` 继续作为兼容别名，开启后同样返回最新 OTP；同时配置两个变量时，以 `ICLOUD_API_OTP_RETURN_LATEST_ONLY` 为准。两种模式在没有验证码时都返回 `200 []`。重复请求不会消费验证码、不会改变本地状态，也不会给上游邮件设置已读标志。迁移和轮换后 OTP URL 仍使用 `/api/v1/otp`；v2 alias 的 OTP token 保持用途隔离的 v3 公开信封版本，与 recent-mail 的 v2 信封分别签名，不能通过改写 URL 路径或信封版本互换。这里的 v3 仅指 OTP token 信封版本，不是新的 alias credential mode。原 v1 直达 token 只继续用于尚未执行全量迁移的 legacy alias 的 `/api/v1/mail/recent`。OTP 从主题、纯文本和 HTML 可读文本中提取，只接受未与字母或数字相邻的 6 位 ASCII 数字；每封邮件最多保存一个候选，升级前保存的非 6 位历史值也会在读取时忽略。

## 旧接口兼容

本版本保留原有 v1 外部接口，已有调用方无需改 URL 或鉴权方式：

| 接口 | 鉴权 | 兼容语义 |
| --- | --- | --- |
| `GET /api/v1/mail/latest` | `Authorization: Bearer <API Key>` | 可重复读取当前最新完整快照，不消费邮件、不改变已读状态 |
| `GET /api/v1/mail/recent` | `?api_key=<API Key、legacy 旧直达 token 或 v2 recent-mail token>` | 返回最近一小时内当前快照；成功后记录消费并异步写入 IMAP `Seen` |
| `POST /api/v1/aliases` | `Authorization: Bearer <OAuth Token>` | 使用 query、表单或二者组合传递既有 `add_hide_my_eamil` 和 `icloud` 字段；合并后每个字段必须恰好出现一次 |

默认兼容升级中，旧 alias 的 API Key、旧直达链接和消费状态继续有效。迁移前已经领取的 alias 保持 `legacy` 模式；新建 alias，以及迁移前存在 pending 一次性 Key 但尚未领取的 alias，才会补齐 v2 凭证。显式调用全量轮换接口是例外：所有 legacy alias 会迁移为 v2，旧 API Key 与 v1 直达链接立即失效；`pending_alias_api_keys` 行不会删除，而会在同一事务中替换为新凭证包的 API Key。`latest_messages`、`consumed_messages`、`imap_seen_tasks` 和 pending 确认流程会保留并继续参与兼容流程。

外部登记接口仍读取 `ICLOUD_API_OAUTH_TOKEN`（或等价的部署密钥注入），升级过程不应删除已配置的 OAuth Token。成功响应继续使用 `api_key` 和 `mail_api_direct_link` 字段；管理 API 的 alias DTO 继续提供 `direct_link_path`，新字段可作为附加信息但不能替代旧字段。

```bash
curl --fail-with-body -H 'Authorization: Bearer API_KEY' \
  'https://HOST/api/v1/mail/latest'

curl --fail-with-body \
  'https://HOST/api/v1/mail/recent?api_key=API_KEY_OR_DIRECT_TOKEN'

curl --fail-with-body -X POST \
  -H "Authorization: Bearer ${ICLOUD_API_OAUTH_TOKEN}" \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'add_hide_my_eamil=alias@icloud.com' \
  --data-urlencode 'icloud=primary@icloud.com' \
  'https://HOST/api/v1/aliases'
```

自动创建的 pending Key 仍通过管理 API 的 `GET` `<admin-path>/api/v1/accounts/{id}/aliases/auto-create/keys` 领取，并用同一路径的 `DELETE` 请求、提交 `alias_ids` 确认保存；读取不会删除队列，确认操作才会删除对应行。管理端兼容接口 `POST <admin-path>/api/v1/aliases/{id}/rotate-key` 只轮换 API Key；`POST <admin-path>/api/v1/aliases/{id}/rotate-credentials` 只用于 v2 alias 的整套凭证轮换。两者都只在显式调用后使对应旧凭据失效。上述路径默认仅通过 `<admin-path>/api/v1` 访问（旧固定 `/admin/api/v1` 兼容路由默认关闭，需显式开启 `ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT=true`）。

## IMAPS 与令牌接口

IMAPS 用户名固定为隐私邮箱地址。可使用管理端显示的 IMAP 密码登录，也可先交换 access token，再使用 XOAUTH2 登录。

```bash
curl -X POST 'https://HOST/oauth2/v2.0/token' \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=refresh_token' \
  --data-urlencode 'client_id=CLIENT_ID' \
  --data-urlencode 'refresh_token=REFRESH_TOKEN'
```

响应采用标准 Bearer 字段：

```json
{
  "access_token": "ACCESS_TOKEN",
  "token_type": "Bearer",
  "expires_in": 3600
}
```

服务只提供一个只读 `INBOX`，支持 `LIST`、`STATUS`、`SELECT`、`EXAMINE`、`SEARCH`、`FETCH`、`UID FETCH` 和 `IDLE`。`APPEND`、`STORE`、`COPY`、`MOVE`、`DELETE`、`EXPUNGE` 等写操作返回 `READ-ONLY` 错误。

未显式配置生产证书时，服务会在 keys 卷中生成覆盖 `ICLOUD_API_PUBLIC_IMAP_SERVER_NAME` 的持久化自签证书。客户端必须信任该证书。生产环境应同时配置：

```text
ICLOUD_API_PUBLIC_IMAP_TLS_CERT_FILE=/path/to/fullchain.pem
ICLOUD_API_PUBLIC_IMAP_TLS_KEY_FILE=/path/to/private-key.pem
ICLOUD_API_PUBLIC_IMAP_SERVER_NAME=imap.example.com
```

证书的 SAN 必须覆盖 `ICLOUD_API_PUBLIC_IMAP_SERVER_NAME`。

## 生产部署

Compose 默认把 HTTP 和 IMAPS 都绑定在宿主机回环地址。对外服务时：

1. 用 HTTPS 反向代理转发 `127.0.0.1:8788`，保留外部 `Host`、`Origin` 和协议。
2. 设置 `ICLOUD_API_COOKIE_SECURE=true`，并把 `ICLOUD_API_TRUSTED_PROXIES` 收紧为实际代理地址或网段。
3. 通过防火墙受控开放 IMAPS；可把宿主机 `993` 映射到容器 `1993`，也可使用支持 TLS 透传的 TCP 代理。
4. 将生产证书和私钥通过只读 bind mount、Compose secret 或受保护的 keys 卷提供给容器，再设置证书路径与服务器名称。

Nginx 的 HTTP 反向代理至少保留：

```nginx
location / {
    proxy_pass http://127.0.0.1:8788;
    proxy_set_header Host $http_host;
    proxy_set_header Origin $http_origin;
    proxy_set_header X-Real-IP $remote_addr;
    # 单层反代使用 $remote_addr 覆写以防止客户端伪造 X-Forwarded-For；前置 CDN 时应先经 real_ip 模块还原 $remote_addr。
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto $scheme;
}
```

管理端复制的取码 URL 根据当前请求的外部主机名和协议生成，所以代理必须保留 `Host` 并正确传递 `X-Forwarded-Proto`。生产 IMAPS 应使用受客户端信任的证书；本地生成的自签证书适合回环和测试环境。

## 从 Outlook / Graph 客户端迁移

只需要验证码的调用方应直接改用管理端导出的五横线取码 URL；原先使用 Graph 获取完整邮件的调用方可迁移到只读 IMAPS。已经具备 Outlook IMAP OAuth2 分支的客户端通常只需：

- 把令牌地址改为本服务的 `/oauth2/v2.0/token`。
- 表单只发送 `grant_type`、`client_id`、`refresh_token`，移除 Microsoft `scope`。
- 把 IMAPS 主机改为部署方地址，用户名改为对应隐私邮箱。
- 使用本服务导出的 IMAP 密码，或继续使用标准 XOAUTH2 Bearer 格式。
- 用 `UIDVALIDITY + UID` 保存读取游标；归档邮箱为只读模型，`STORE \Seen` 返回 `READ-ONLY`。

四横线导出顺序与常见 Outlook 导入格式一致，但其中每项凭据都由本服务签发。Graph 文件夹、写操作和 deltaLink 逻辑应改为单一 `INBOX` 与本地稳定 UID 语义。

## 归档与留存

- 默认 `ICLOUD_API_MAIL_ON_DEMAND_ONLY=true`、`ICLOUD_API_IMAP_IDLE_ENABLED=true`，已鉴权取件唤醒主号共享收件工作器。IDLE 接收新信通知，增量同步提交后，各 alias 从本地取件；10 分钟无访问休眠。每主号 1 条通知连接及最多 1 条串行读取连接，上游并发默认自适应（`SYNC_CONCURRENCY=0` 自动按 CPU 与数据库连接池推导，支持显式配置 `1–512`）并叠加出口平滑退避护栏；HTTP 取件采用 AIMD 弹性并发与长轮询挂起释放槽位机制，普通读取与长等待互不挤占。
- 首次、UIDVALIDITY 变化、游标闲置超过 15 分钟时，只补查末尾最多 128 条头部，正文限最近 15 分钟；正常活跃期间从持久化主号 UID 游标增量处理。收到请求且观察已超过 5 秒时共享补查，不依赖 Apple 每次都及时发送 IDLE 通知；无人请求不触发周期补查，错误退避重试。public IMAPS 仅读本地归档。详见 [收信与资源设计](MAIL-RECEPTION.md)。
- 有界恢复完成后按游标继续检查新 UID；近期正文归档不依赖上游已读/未读标记。
- 增量取件单批最多处理 128 个 UID；每批原子保存邮件和游标，活跃工作器对未完成批次继续处理。客户端取消等待不取消共享同步。
- 旧版本迁移不回填远端历史。关闭 `ICLOUD_API_IMAP_IDLE_ENABLED` 可回退旧单 alias 按需路径（HTTP 全站 16 / 主号 2、首次最近 4096 UID）；webmail 保持原取件实现。
- PostgreSQL 保存邮件元数据、SHA-256、alias 映射、本地稳定 UID 和 OTP；原始 MIME 保存在独立 `icloud_api_mail_archive` 卷。
- 同一上游邮件投递给多个 alias 时只保存一份 MIME，各 alias 拥有自己的稳定邮箱 UID。
- `ICLOUD_API_MAIL_CONTENT_LIMIT_BYTES` 默认 `10737418240`（10 GiB）。每批提交后按收件时间全局 FIFO 淘汰最早正文，标题、时间、发件人、Message-ID、本地 UID 和历史记录永久保留。
- `ICLOUD_API_MAX_MESSAGE_BYTES` 默认且最高为 `104857600`（100 MiB）。超限邮件只保存元数据；抓取完整邮件时先流式写入临时文件，不把大 MIME 整体读入内存。
- 缺失、损坏、超限或已淘汰的内容在 IMAPS 中表现为说明性占位邮件，并保留原标题。

主要归档配置：

| 环境变量 | 默认值 | 说明 |
| --- | ---: | --- |
| `ICLOUD_API_PORT` | `8080` | Compose 的宿主机 HTTP 回环端口 |
| `ICLOUD_API_IMAPS_PORT` | `1993` | Compose 的宿主机 IMAPS 回环端口 |
| `ICLOUD_API_MAIL_CONTENT_LIMIT_BYTES` | `10737418240` | 全局 MIME 内容容量 |
| `ICLOUD_API_MAX_MESSAGE_BYTES` | `104857600` | 单封邮件硬上限，最大 100 MiB |
| `ICLOUD_API_MAX_BODY_BYTES` | `524288` | OTP/MIME 元数据解析时的正文预算 |
| `ICLOUD_API_OTP_RETURN_LATEST_ONLY` | `false` | 有 OTP 时只返回最新一项对象；空历史仍返回 `[]` |
| `ICLOUD_API_OTP_RETURN_LAST_ONLY` | `false` | 旧配置兼容别名；未设置正式变量时同样启用最新单条模式 |
| `ICLOUD_API_PUBLIC_IMAP_ADDR` | `127.0.0.1:1993` | IMAPS 监听地址；Compose 中为 `0.0.0.0:1993` |
| `ICLOUD_API_PUBLIC_IMAP_SERVER_NAME` | `localhost` | IMAPS TLS 名称 |
| `ICLOUD_API_PUBLIC_IMAP_TLS_CERT_FILE` | 空（自动生成） | 生产证书在容器中的路径；证书和私钥需同时配置 |
| `ICLOUD_API_PUBLIC_IMAP_TLS_KEY_FILE` | 空（自动生成） | 生产私钥在容器中的路径 |
| `ICLOUD_API_MAIL_ON_DEMAND_ONLY` | `true` | 按需取件；关闭后保留历史周期/IDLE 同步兼容行为 |
| `ICLOUD_API_IMAP_IDLE_ENABLED` | `true` | 按需模式启用活跃主号共享收件；关闭后回退单 alias 按需路径 |
| `ICLOUD_API_IMAP_FALLBACK_INTERVAL` | `15m` | 兼容模式下 IDLE 的补偿同步周期 |
| `ICLOUD_API_POLL_INTERVAL` | `10s` | 兼容模式下关闭 IDLE 时的同步周期 |
| `ICLOUD_API_IMAP_TIMEOUT` | `8s` | 单次上游 IMAP 操作时限 |
| `ICLOUD_API_SYNC_TIMEOUT` | `70s` | 单个账号同步时限 |
| `ICLOUD_API_READ_HEADER_TIMEOUT` | `5s` | HTTP 请求头读取时限 |
| `ICLOUD_API_READ_TIMEOUT` | `20s` | HTTP 请求读取时限 |
| `ICLOUD_API_WRITE_TIMEOUT` | `2 * SYNC_TIMEOUT + 10s`（默认 `150s`） | HTTP 响应写入时限，允许 `1s..2h` |
| `ICLOUD_API_IDLE_TIMEOUT` | `90s` | HTTP 空闲连接时限 |
| `ICLOUD_API_METRICS_BEARER_TOKEN` | 空（默认关闭） | `GET /metrics` 的独立只读抓取令牌 |
| `ICLOUD_DB_SLOW_QUERY_MS` | `500` | 结构化慢 SQL 警告阈值；0 关闭 |
| `ICLOUD_API_DB_MAX_OPEN_CONNS` | `64` | 单进程 PostgreSQL 最大打开连接数，范围 `4–256`（非法值自动回退默认） |
| `ICLOUD_API_MAIL_CONTENT_RETENTION_DAYS` | `0`（不按天淘汰） | 本地 `.eml` 归档正文默认保留天数基线（可在后台资源治理策略持久化覆盖） |
| `ICLOUD_API_ENABLE_V2_CRYPTO_WRITES` | `false` | 启用后新写入与轮换密文/派生令牌统一使用带 key ID 的 v2 格式；双读灰度确认回滚基线后应开启，且切换 `ICLOUD_API_ACTIVE_KEY_ID` 离开 `primary` 或启用 `ICLOUD_API_REJECT_UNKEYED_TOKENS` 前必须设为 `true` |
| `ICLOUD_API_REJECT_UNKEYED_TOKENS` | `false` | 设为 `true` 后拒绝历史无 key ID 的旧派生令牌（`icm_`/`icp_`/`ica_`）验签回退；需先开启 `ICLOUD_API_ENABLE_V2_CRYPTO_WRITES=true` 并完成旧客户端迁移，用于退役 `primary` 主密钥前的安全收口 |
| `ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY` | `false` | 是否允许应急在查询参数中传递明文 API Key（兼容期至 `2027-01-05`）；生产保持 `false` 避免密钥落入代理和访问日志 |
| `ICLOUD_API_STRICT_SECRET_PERMS` | `false` | 设为 `true` 时启动若发现非 `0600` 敏感密钥文件将阻断启动（默认尝试收紧，只读挂载卷仅输出 `WARN`） |
| `ICLOUD_API_SYNC_CONCURRENCY` | `0`（自适应） | 同步并发数，范围 `0–512`；`0` 表示按 CPU 与数据库连接池自动推导（`8–64`） |
| `ICLOUD_API_SESSION_TTL` | `8h` | 管理端会话有效期 |
| `ICLOUD_API_COOKIE_SECURE` | `false` | HTTPS 生产部署应设为 `true` |
| `ICLOUD_API_TRUSTED_PROXIES` | `127.0.0.1,::1`（Compose 默认） | 受信反向代理 IP/CIDR，默认仅信任回环；经 Nginx/Docker 桥接反代部署时必须显式填写具体网关 IP 或精确 CIDR（避免放开全私网段） |
| `ICLOUD_API_ALLOW_WEAK_RECIPIENT_HEADERS` | `false` | 是否接受弱收件人头；保持默认值 |
| `ICLOUD_API_APPLE_TLS_PROFILE` | `apple_safari` | 敏感 Apple 节点 TLS 指纹配置；默认模拟 Safari / NSURLSession，遇到兼容异常可设为 `stdlib` 一键回退标准连接 |
| `ICLOUD_API_DEFAULT_PROXY_URL` | 空（直连） | 可选全局默认兜底出口代理（未配独立代理的账号默认走此出口，账号独立代理始终优先；也可在后台免重启热配置） |
| `ICLOUD_API_DEFAULT_UPSTREAM_PROXY_URL` | 空 | 可选全局默认兜底前置中转代理（与 `ICLOUD_API_DEFAULT_PROXY_URL` 组成两跳链式出口） |
| `ICLOUD_API_DEVICE_SIDECAR_URL` | 空（叠加 `compose.sidecar.yaml` 时为 `http://device-sidecar:7979`） | Apple 原生设备证明 Sidecar 服务地址（每号独立虚拟设备 ADI / SAP / NAC 签名） |
| `ICLOUD_API_DEVICE_SIDECAR_TOKEN` | 空（开启 Sidecar 时必填） | 与 `device-sidecar` 通信的共享鉴权令牌 |
| `ICLOUD_API_ANISETTE_SERVERS` | 空（叠加 `compose.sidecar.yaml` 时为 `http://anisette:6969`） | Anisette v3 服务地址，多个以英文逗号分隔 |
| `ICLOUD_API_FAMILY_CACHE_TTL` | `15m` | 家庭共享与成员摘要本地缓存 TTL |
| `ICLOUD_API_NATIVE_TIMEOUT` | `30s` | Apple 原生协议请求超时 |
| `TZ` | `Asia/Shanghai` | OTP API 输出时间所用时区 |

### Sidecar 并发与网络围栏变量（可选）

启用 `device-sidecar` 时，默认参数已适配常规规模，可在 `.env` 中按需覆盖（更多防封策略与操作说明见 [防封与稳定运行指南](ANTI-BAN-GUIDE.md)）：

| 环境变量 | 默认值 | 说明 |
| --- | ---: | --- |
| `SIDECAR_MAX_ADI_WORKERS` | `8`（`compose.sidecar.yaml` 默认 `16`） | ADI 常驻工作进程上限（1–64） |
| `SIDECAR_MAX_PROVISION_CONCURRENCY` | `2` | 新设备初始化并发上限（1–8） |
| `SIDECAR_MAX_HTTP_CONCURRENCY` | `32` | Sidecar HTTP 并发处理上限（1–256） |
| `SIDECAR_HTTP_QUEUE_SIZE` | `64` | Sidecar HTTP 请求队列上限（8–1024） |
| `SIDECAR_NAC_MAX_CONCURRENCY` | `4` | NAC 硬件证明并发上限（1–64） |
| `SIDECAR_SAP_MAX_WORKERS` | `4` | FairPlay SAP 签名工作进程数（1–16） |
| `SIDECAR_SAP_MAX_SIGNERS_PER_WORKER` | `8` | 每个 SAP 进程可复用签名器上限（1–32） |
| `SIDECAR_MAX_SOCKS_BRIDGES` | `64` | 代理桥接并发连接上限（1–512） |
| `SIDECAR_STORE_MAX_IDLE_CONNS` | `64` | 商店 HTTP 连接池最大空闲连接（1–256） |
| `SIDECAR_STORE_MAX_IDLE_PER_KEY` | `2` | 商店单路由最大空闲连接（1–16） |
| `SIDECAR_STORE_CONN_IDLE_TTL_SEC` | `30` | 商店空闲连接保活秒数 |
| `SIDECAR_FENCE_BLOCK_NON_LOOPBACK` | 空（带代理自动开启） | 设为 `1` 时对所有边车子进程强制禁止非回环直连 |
| `SIDECAR_NAC_MODE` | `pure` | NAC 硬件证明引擎模式；默认内置纯 Go 开源 `open-madrid` 实现（零闭源二进制依赖） |
| `SIDECAR_NAC_OABS_FILE` / `SIDECAR_NAC_OABS_CODE_FILE` | 空 | 可选真机 Mac OABS 硬件导出码与口令只读挂载路径（宿主机需对容器 uid `10002` 可读，避免明文环境变量暴露于 `docker inspect`） |
| `SIDECAR_NAC_OABS_ACCOUNT_KEY` | 空（默认首号自动绑定） | 进程级 OABS 允许使用的单个或逗号分隔账号 key，防止跨号串用 |
| `SIDECAR_NAC_HARDWARE_FILE` | 空 | 可选多设备 NAC 硬件池 JSON 文件路径 |
| `NAC_ALLOW_SHARED_HARDWARE_FALLBACK` | `0` | 是否允许公用硬件回退；生产环境务必保持 `0` |

## 系统版本更新与停用账号治理（v0.3.0-rc.1）

### 在线版本检测与自定义远端更新源

管理端提供完整的系统版本更新接口（相对 `<admin-path>/api/v1`，沿用管理员 Session 与 CSRF 校验）：

| 方法 | 路径 | 用途 |
| --- | --- | --- |
| `GET` | `/system/version` | 读取当前构建版本、Commit SHA、内置/自定义远端源配置与最近检查结果 |
| `POST` | `/system/version/check` | 立即请求当前配置的远端 HTTPS 更新源并执行 SemVer 版本比对（支持 `-rc.x` 预发布） |
| `PUT` | `/system/version/config` | 持久化修改远端更新地址（支持自定义私密 HTTPS `release.json` 或 GitHub Releases API；留空自动回退默认官方源，内置防 SSRF 校验） |
| `POST` | `/system/version/update` | 按当前部署模式触发更新动作或生成镜像拉取升级指令 |
| `POST` | `/system/version/rollback` | 回滚上一版本元数据或生成回滚指引 |

### 停用账号运行态分流

停用账号自动退出所有 Web 保活、目录同步、自动创建与后台异常报错，且不参与 Store 冷备探测。对**已成功完成原生设备登录**的停用账号，Runtime 仅保留其轻量原生设备登录态、APS 监听与 6 位受信任设备验证码服务（便于手机端登录验证）；**尚未登录原生设备**的停用账号立即释放租约并断开 APS，彻底静默。

## v1 → v2 兼容升级

schema 升级后，服务会先校验主密钥，再按 alias ID 逐条事务补齐 v2 凭证包。迁移前已经领取的 alias 保持 `legacy` 模式，原 API Key、旧直达链接、消费记录和 IMAP `Seen` 任务不变；只有新 alias，或迁移前存在 pending 一次性 Key 但尚未领取的 alias，才会使用 v2 凭证。pending Key 会在补齐 v2 凭证时复用原 Key，不会静默替换。

升级会保留 `latest_messages`、`consumed_messages`、`imap_seen_tasks`、`pending_alias_api_keys` 及 `api_key_prefix`。归档表与旧快照双写，旧邮件路由继续读取兼容快照；安装级 OAuth Token 配置也继续可用于 `/api/v1/aliases`。如果曾部署过 PR2 的前序 v7 版本，应从管理端重新复制 v2 的 OTP 与 recent-mail URL，以换用用途隔离 token；迁移前 legacy alias 已保存的 v1 直达链接默认不受 schema 升级影响。只有管理员显式调用全量轮换接口时，legacy alias 才会强制迁移为 v2 并使旧链接失效；等待 Apple 确认的项也会同步轮换 pending Key，同时保留既有确认流程。升级从既有游标建立归档基线，远端历史邮件不会回填。

升级前必须同时备份 PostgreSQL、keys 卷和 mail archive 卷。不要只备份数据库：keys 卷包含主密钥、随机管理路径和本地 IMAPS 证书，mail archive 卷包含数据库所引用的 MIME 文件。使用卷快照时还应把 `postgres_data`、`postgres_config`、`installation_state`、`icloud_api_keys` 和 `icloud_api_mail_archive` 作为同一个恢复点；`postgres_socket` 属于临时通信卷。

以下逻辑备份流程先停止应用，避免归档文件与数据库在备份期间继续变化，PostgreSQL 保持运行以完成 `pg_dump`：

```bash
docker compose stop icloud-api

docker compose exec -T postgres \
  /usr/local/bin/icloud-api-postgres-entrypoint backup > postgres.dump

docker compose run --rm --no-deps \
  --entrypoint /usr/local/bin/icloud-api-keys-maintenance \
  icloud-api backup > keys.tar

docker compose run --rm --no-deps --entrypoint tar \
  icloud-api -C /app/mail-archive -cf - . > mail-archive.tar

docker compose start icloud-api
```

恢复或回滚时应停止 HTTP、IMAPS 和同步器，在同一个维护窗口中恢复三份匹配的备份。keys 维护器只接受已知文件，并校验管理路径以及本地 IMAPS 证书/私钥必须成对存在。回滚到 v1 代码时必须同时恢复升级前数据库，不能让 v1 直接读取 v2 schema。

不要执行 `docker compose down -v`。主密钥丢失后，Apple 会话与每个 alias 的完整凭证包都不能解密；mail archive 卷与数据库不匹配时，IMAPS 会将缺失内容降级为占位邮件。

升级完成后执行：

```bash
docker compose pull
docker compose up -d --wait
# 如采用源码构建部署，改用：docker compose -f compose.yaml -f compose.build.yaml up -d --build --wait
docker compose ps
curl -fsS http://127.0.0.1:8788/healthz
docker compose exec -T icloud-api cat /app/keys/admin-path
```

然后验证旧 `/api/v1/mail/latest`、`/api/v1/mail/recent` 和 `/api/v1/aliases` 调用仍可用，已有 legacy Key 和直达链接仍能读取/消费邮件；再为新 alias 分发 OTP 或 IMAP/OAuth 凭据，并验证新邮件能够通过两套接口读取。

## 本地开发验证

本仓库使用 Go 1.26、Node.js 22 和 PostgreSQL。Go 服务通过 `pgx/v5` 连接数据库。`ICLOUD_API_DATABASE_URL` 接受 `postgres://` 或 `postgresql://` 地址。默认 Compose 部署通过共享 Unix 套接字连接 PostgreSQL。

```bash
mkdir -p .local
flock .local/project-heavy.lock env GOMAXPROCS=2 GOMEMLIMIT=512MiB go vet -p 1 ./...
flock .local/project-heavy.lock env GOMAXPROCS=2 GOMEMLIMIT=512MiB go build -p 1 ./cmd/icloud-api

cd web
flock ../.local/project-heavy.lock npm ci
flock ../.local/project-heavy.lock env NODE_OPTIONS=--max-old-space-size=1024 npm run build
```

构建前检查可用内存和已有编译任务，按顺序运行以上命令。前端产物位于 `web/dist/`，应用镜像将其复制到 `/app/web/`。完整镜像构建方式见[源码构建安装](../DELIVERY.md#2-源码构建安装)。

## 安全与运行注意事项

- 生产环境保持单个 `icloud-api` 实例，避免拆分进程内账号锁、同步调度和限流状态。
- 管理端、部署级 OAuth token、API Key、取码 URL、IMAP 密码、refresh token、主密钥、App 专用密码和备份都按敏感凭据管理。
- 全量轮换请求的 `current_password` 和 `confirmation` 不得进入反向代理访问日志、应用日志或审计详情；不要记录管理 API 请求体。
- URL 可能进入浏览器历史、代理日志和监控系统；legacy alias 可轮换 API Key 使旧直达链接失效，v2 alias 应轮换整套凭证。
- 原始 MIME、主题和 HTML 都属于外部输入；展示 HTML 前应清理内容或放入严格隔离的沙箱。
- 邮件归属依赖 iCloud 转发链路中的收件人头。使用第三方转发邮箱时，应把 IMAP 用户名填写为最终物理投递/登录地址，以便在 Apple 原始收件人头被改写后仍能校验目标；保持 `ICLOUD_API_ALLOW_WEAK_RECIPIENT_HEADERS=false`，并用真实 Hide My Email 样本验收路由。
- 在边缘代理设置请求速率、连接数和正文大小限制，限制管理路径的来源网络，并定期演练 PostgreSQL、keys 与 mail archive 的成组恢复。
