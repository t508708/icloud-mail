# 邮箱池与 API

## 库存与历史使用

- 可领取库存只包含启用主号下已启用、有效 v2 凭据的空闲地址；列表、筛选总数和主号空闲数采用相同条件。
- 同一规范化地址存在 `used`、`retiring` 或 `retired` 历史时，即使删除后重新加入为新 alias ID，也不再次供应。只去首尾空白并忽略大小写，不合并点号、不剥离 `+tag`。
- 主号停用保存及启用恢复时，这类旧空闲地址保持 `paused`，其他成员状态继续保留。地址和 lease 历史不因列表读取而被清理。
- 项目归属由领取时的 Pool Key 决定，同一根地址的 `+tag` 邮件归入根地址取件，不产生额外 lease。领取次数与实际业务账号数量是不同概念。

## 批量确认使用

使用项目 Pool Key 读取 `GET /api/v1/pool/capabilities`，成功返回 `{"data":{"batch_commit_max":50}}`。旧服务没有能力接口时仍可使用原单邮箱确认接口。

`POST /api/v1/pool/leases/commit` 接收 `{"lease_ids":["LEASE_ID_1","LEASE_ID_2"]}`，每次 1–50 个不同 lease，只操作当前项目有效已领取或已确认使用的记录。整组在同一事务完成，任一条无效、已关闭或归属其他项目时整组不提交；成功返回 `{"data":{"leases":[LEASE_DTO]}}`，每项为 `used`，不含取件凭据。

重复提交同一已用 lease 保持幂等。应答未知时先 GET 原 lease 确认结果，保留原项目及租约身份；不要以新领取替代原请求。归还仍使用原单 lease 接口，没有新增批量归还接口。

## 创建节奏（当前策略）

每个主号的自动创建计划使用独立 rolling 本地预算：每小时最多 23 次，其中 Apple Account 新通道 19 次、iCloud Web 旧通道 4 次，至少间隔 2 分钟并错峰；通道不足时可使用另一通道余量，但不突破任一通道上限。手动批量创建和单次探测不使用本地额度，成功项之间不额外等待，也不修改自动计划或其 Apple 冷却。失败和待确认尝试计入对应通道预算。仅在明确限流且未产生地址时自动切换通道；含 HME、网络不确定或目录确认中的结果不自动补造。创建通道限流默认暂停对应通道 1 小时，更长 Retry-After 以 Apple 为准；公共前置限流仍暂停整个主号。该保守上限是本项目策略，不是 Apple 官方配额保证。批量任务生命周期 7 天。自动创建计划默认保持关闭。

本目录以 mangobubu/icloud-api 的 `32bd8ccc` 为基础开发，保留 Web 管理端、Apple 登录、自动创建、OTP API、只读 IMAPS、OAuth 和凭据轮换。

相关功能位于 Web 导航的「邮箱池」，包括邮箱库存、领取记录、项目 Key、项目共用邮箱、库存目标和 API 接入说明。

## 首次配置

1. 在「主号管理」添加 iCloud 主号和 App 专用密码，完成 Apple 登录和 2FA，同步已有隐私邮箱。
2. 在「邮箱池 → 库存与定时创建」开启新邮箱入池，设置空闲目标并保存。目标 0 表示持续按原计划创建；正数表示达到目标后跳过远端创建。
3. 如需定时创建，由管理员主动开启。自动计划按新通道 19 次/小时、旧通道 4 次/小时分别记账；仅明确限流且未产生地址时切换通道。手动批量和单次探测直接请求 Apple；批量明确限流默认等待 1 小时或 Apple 更长，单次探测不使用本地额度或间隔。实际创建量以 Apple 返回为准。
4. 在「邮箱库存」选择已确认可分配的已有地址加入池。启用自动入池之前存在的地址保持原状；之后创建或首次同步进入本地的地址自动入池。
5. 在「项目 API Key」创建项目，保存一次性展示的 Key。每个项目的领取记录独立，所有项目共享管理员加入的空闲库存。

旧的 40 次/小时计划及其频率升级记录属于历史策略；新计划默认关闭，升级保留已有计划的开启/关闭状态。

## 项目共用邮箱

> [!NOTE]
> **多项目共用模式重构（2026-12-29）**：现已升级为「生产默认隐式可见 + 消费侧决定独占/共用分流 + 统一 `pool_leases` 账本（永不过期、每项目限领一次、支持主动退租）」。完整架构、迁移与接口契约见 [SHARED-POOL-REDESIGN.md](SHARED-POOL-REDESIGN.md)。

管理员在「邮箱池 → 项目共用邮箱」中选择**共用模式项目**和可选的**已启用 iCloud 主号**，填写领取数量（留空为全部）并点击「领取并导出 TXT」，即可从全站未独占的可用邮箱中跨主号均衡领取尚未被本项目领过的邮箱；外部脚本也可直接用该项目的 `pool_` Key 调用 `POST /api/v1/pool/claim` 动态领取，两者共享同一账本。同一个邮箱允许多个共用项目同时领取，但同一项目内领过一次即不可重领。

- 在列表中按项目和主号查看关联邮箱，来源「共用关联」表示主动建立的共享关系，可以点击「移除关联」撤销；来源「原有独占领取」来自该项目先前的 Pool lease，随原租约管理，不显示移除关联操作。移除共享关系只影响该项目的关联，不删除 Apple 隐藏邮箱、邮件或邮箱凭据。
- 「下载 TXT」会读取选定项目与主号下的**全部关联邮箱**（包括原有独占领取），文件名使用项目名称和主号邮箱，每行一个地址和一个绝对取码链接，不带表头：

  ```text
  alias@icloud.com-----https://mail.example.com/api/v1/otp?token=DERIVED_TOKEN
  ```

- 链接中的令牌是访问凭据，TXT 应由项目负责人妥善保存。导出过程不在浏览器日志中输出令牌。
- **共享关联**用于多个项目共同使用已存在的 HME 地址，关联、重复关联或移除关联均保持已有根取码链接有效。已关联的邮箱会从待领取库存中排除，以免新的领取或到期回收轮换其取件凭据；已有 `used` 租约继续生效。**独占领取**使用原 `POST /api/v1/pool/claim`，从未关联的空闲库存分配 lease，并遵循确认、续租、释放和到期回收流程。
- **分项目接码过滤与独立令牌**：在创建或编辑项目时可配置发件域（`sender_filter`）和主题关键词（`subject_filter`），也可直接选择 ChatGPT、Claude、DeepSeek 等一键预设。「下载项目隔离 TXT」使用 `project_otp_url_path`（`icp_` 前缀令牌），自动套用该项目的过滤规则并使用独立限流桶；移除该项目的共享关联或停用项目后，对应的 `icp_` 链接立即失效，不影响其他项目。
- 有尚未确认的 `leased` 租约或正在退役的邮箱会跳过本次共享关联；先处理这些租约，再重新点击「关联全部 HME」。其他项目正在使用共享邮箱时，项目退休删除操作会被拦截。
- **主动轮换邮箱凭据**会使该邮箱已发出的取码链接（含项目隔离链接与只读查件分享链接）失效，需要下载新的链接。原有独占领取流程中的领取及回收轮换仍按原规则执行。
- **最近 5 封邮件查看与免登分享**：在管理后台「收件查看」（`/inbox`）或各列表操作列的「邮件」抽屉中，可查看任意隐藏邮箱最近 5 封归档邮件、识别 `+tag` 投递目标、一键复制验证码，或复制免登录只读分享页 `/inbox/view?token=...`（及 `GET /api/v1/inbox?token=...`）。`GET /api/v1/otp` 与 `GET /api/v1/pool/leases/:leaseID/code` 同时支持可选查询参数 `after`、`sender`、`keyword`/`subject`、`tag`/`to`、`latest`、`wait_seconds`（0–15）。

管理 API 路径位于 `<admin-path>/api/v1`，使用管理员 Session；写入请求另外携带 `X-CSRF-Token`，沿用管理面板的请求方式：

| 操作 | 管理 API | 请求体 / 查询参数 | `data` 响应 |
| --- | --- | --- | --- |
| 查看关联 | `GET /pool/projects/:clientID/mailboxes` | `account_id=NUMBER&limit=NUMBER&offset=NUMBER` | `{"items":[{"alias_id":1,"account_id":2,"address":"alias@icloud.com","otp_url_path":"/api/v1/otp?token=...","project_otp_url_path":"/api/v1/otp?token=icp_...","source":"..."}],"total":1}` |
| 关联全部 HME | `POST /pool/projects/:clientID/mailboxes` | `{"account_id":2}` | `{"linked":100,"added":20}` |
| 移除关联 | `DELETE /pool/projects/:clientID/mailboxes/:aliasID` | 无 | `{"saved":true}` |

这里的 `:clientID` 为项目标识，`:aliasID` 为隐藏邮箱标识；`account_id` 为 iCloud 主号的数字 ID。导出链接使用浏览器当前站点的 origin 与 `otp_url_path` 拼接，不使用项目 Pool Key 生成链接。

## 手动创建 Apple 隐藏邮箱

在「主号管理 → 主号详情 → 批量创建隐私邮箱」填写数量 1-100（默认 5），选择自动、Apple Account 或 iCloud Web 旧通道后提交后台任务。任务会在页面关闭后继续运行；「停止后续创建」保留进行中的请求和部分进度。任务生命周期为 7 天；失败或待确认尝试同样计入额度，耗时不等于保证创建成功 100 个。
Apple 未登录时先完成登录，再点击创建。明确限流进入等待；网络错误或待确认结果则停止后续创建，先同步目录确认。

- 手动提交的批量任务不依赖自动开关、库存目标或本地创建额度；成功项之间不额外等待。「手动探测 1 个」是另一条单次入口，同样不使用本地额度，不受后台冷却阻挡，不改变后台冷却与计划；等待中的批量任务不会挡住探测。
- Apple 上游配额、主号启用状态、邮箱容量和结果确认仍生效。手动与自动共用账号锁。
- 手动批量的 `auto` 仅选择初始通道；自动定时计划则按新旧通道余量调度，明确限流且未产生地址时可切换。明确选择的通道不会自动改变。Apple Account 需要独立登录和 2FA，且仍需旧 Web 登录以同步地址归属。
- 手动批量收到 Apple 明确限流后默认等待 1 小时或 Apple 更长，不主动切换；自动计划的本地预算等待是独立状态。历史已有冷却不自动清除。任务生命周期 7 天；重启后 interrupted 任务不会自动重发，需人工确认。单次探测仅反馈本次结果，不自动重试，沿用 Apple 本次返回的 Retry-After。
- 成功后从隐私邮箱列表复制完整凭据。若启用自动入池，新邮箱按原入池流程进入库存。
- 关闭页面不会停止任务；需点击「停止后续创建」。结果不明时先刷新/同步目录，避免重复提交。

后台任务接口（管理员 session Cookie + `X-CSRF-Token`）：

- `POST /admin/api/v1/accounts/ACCOUNT_ID/aliases/creation-job`，JSON `{"count":5,"channel":"auto"}`，返回 `202 {"data":{"job":JOB}}`。
- `GET` 同路径读取最新任务；没有任务时 `job=null`。
- `POST` 同路径加 `/stop`，JSON `{}`，停止后续请求；进行中的请求保存结果后进入终态。
- `GET/POST/DELETE /admin/api/v1/accounts/ACCOUNT_ID/apple-account-auth` 管理新通道会话；`POST .../verify` 提交 challenge_id 和六位 code。
- 管理会话按每号 4～6 分钟随机计划尝试保活；每个到期主号独立执行，最多一个在途保活任务，不设全局 4 个名额。重试遵循持久化退避和 Apple 更长的 Retry-After，不自动保存或重放 Apple 密码。
- 连接状态可附带 `health`（`healthy`、`retry_wait`、`login_required`）、`last_refreshed_at`、`next_refresh_at`、`next_retry_at` 与 `refresh_failures`。临时续期故障和明确认证失效分开展示，原 `status` 合同保持；状态读取只访问本地记录。
- 隐藏邮箱只读目录优先使用 iCloud Web，仅在登录缺失或明确认证失效时尝试已保存的 Apple Account 连接。该补充通道不修改退役、删除或创建流程，不根据列表缺项清理地址。

单次探测接口：`POST /admin/api/v1/accounts/ACCOUNT_ID/aliases/create-now`，JSON `{"channel":"auto"}`；兼容旧 JSON `{}`，默认自动选择初始通道。
使用管理员 session Cookie 和 `X-CSRF-Token`，不是邮箱池项目 Key。
成功返回 `201 {"data":{"alias":ALIAS_DTO}}`，包含完整凭据且 `Cache-Control: no-store`。
同主号并发手动请求返回 `409 ALIAS_CREATION_BUSY`；Apple 限流返回 `429 APPLE_RATE_LIMITED`，可用时附带 `Retry-After`。

## 领取和使用

外部邮箱池接口统一使用 `Authorization: Bearer PROJECT_KEY`，PROJECT_KEY 以 `pool_` 开头。

```sh
curl 'https://mail.example.com/api/v1/pool/claim' \
  -H 'Authorization: Bearer PROJECT_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"job-20260912-0001","count":1,"ttl_seconds":1800}'
```

可选 `account_id`、`group_id` 限定主号或分组。`count` 默认 1，范围 1–50；`ttl_seconds` 默认 1800，范围 60–86400。`request_id` 必填，8–128 个字母、数字、横线或下划线。

领取前持久化 request_id 和原参数。相同项目、相同编号和相同参数重试会返回原领取记录；参数变化返回 `409 IDEMPOTENCY_CONFLICT`。库存不足返回 `409 POOL_EMPTY`，整批保持未分配状态。领取完成后重试旧编号仍返回原记录，只有仍在领取期或已经确认使用的记录会带邮箱凭据。

## 受控主号库存读取

项目侧在管理员控制面板同源环境中读取可领取库存时，使用 `GET <admin-path>/api/v1/pool/accounts/available`。此接口需要管理员 Session 和 `Authorization: Bearer pool_...` 两者；GET 不要求 CSRF，且响应禁止缓存。它只返回 iCloud 主号的 `account_id` 与 `available`，不返回主号地址、隐藏邮箱地址或任何凭据：

```json
{"data":[{"account_id":123,"available":6}]}
```

`available` 只统计启用主号下已启用、可用、v2 凭据完整的池成员，口径与领取一致。它是库存快照：项目应按每个 `account_id` 取 `min(5, available)` 作为 `POST /api/v1/pool/claim` 的 `count`，并处理并发竞争导致的 `409 POOL_EMPTY`；领取时仍会在事务中重新校验。

## 已使用邮箱退休删除

供项目侧完成业务后回收**已使用**隐藏邮箱。此接口只删除指定项目已领取并已使用的隐藏邮箱；不删除 iCloud 主号，也不扫描或删除该主号的其他地址。它与旧的管理端 `DELETE /admin/api/v1/aliases/batch` 独立，旧接口的同步与异步语义不变。

提交和读取都需要双重鉴权：有效管理员 Session，以及该项目的 `Authorization: Bearer pool_...`。提交还必须提供同源 `X-CSRF-Token`；读取 GET 不要求 CSRF。路径使用实际管理前缀：`<admin-path>/api/v1/pool/aliases/batch`。

```sh
curl -X POST 'https://mail.example.com/ADMIN_PATH/api/v1/pool/aliases/batch' \
  -H 'Cookie: icloud_admin_session=ADMIN_SESSION' \
  -H 'X-CSRF-Token: ADMIN_CSRF' \
  -H 'Authorization: Bearer pool_PROJECT_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"operation_id":"retire-20260918-0001","items":[{"alias_id":123,"lease_id":"LEASE_ID"}]}'
```

- `operation_id` 为 16–128 位 ASCII 字母、数字、`-`、`_`；`items` 1–100 项，顺序属于幂等内容的一部分。
- 服务先整批预检：lease 必须精确对应 alias、属于当前 Pool Key 项目、为该 alias 唯一 live lease 且状态为 `used`；alias 必须属于启用、已认证的 iCloud 主号，不能是目录确认中地址。任一项目失败则整批不接收，所有 lease 保持原状。
- 接收时单事务将 lease 置为 `retiring`。此后取码、续期、释放、再次确认使用和再次领取均关闭。
- Apple 明确确认删除后，本地同一事务将 lease 置为 `retired`、`alias_id` 置空，并删除 alias 与 Pool 成员；历史 lease 保留。Apple 明确失败则恢复 `used` 并保留 alias。
- 网络结果未知、任务中断、服务重启或本地收口失败时，lease 保持 `retiring`，item 标为 `review`，任务为 `review` 或 `interrupted`；服务不自动重放。Apple 执行沿用现有每主号串行、批量并发和限流恢复策略。
- `operation_id` 在安装内全局唯一。原项目以完全相同、顺序一致的 items 重试时返回原任务，不重复删除；内容不同或被其他项目占用时返回 `409 IDEMPOTENCY_CONFLICT`，且不泄露原作业。客户端首次提交前必须保存 operation_id 与原 items。

读取任务：

```sh
curl 'https://mail.example.com/ADMIN_PATH/api/v1/pool/aliases/batch/jobs/retire-20260918-0001' \
  -H 'Cookie: icloud_admin_session=ADMIN_SESSION' \
  -H 'Authorization: Bearer pool_PROJECT_KEY'
```

响应仅含任务状态及逐项 alias/lease 结果，不返回项目 Key、邮箱 API Key、IMAP/OAuth 凭据、Cookie 或邮件内容：

```json
{
  "data": {
    "operation_id": "retire-20260918-0001",
    "status": "completed",
    "total": 1,
    "processed": 1,
    "items": [{"alias_id": 123, "lease_id": "LEASE_ID", "state": "retired", "result_code": ""}]
  }
}
```

### 退休作业核验与显式恢复

未知结果先用上述 GET 找回原作业快照；GET 和原始 `POST /aliases/batch` 的幂等重放都不会恢复执行。核验或恢复使用 `POST <admin-path>/api/v1/pool/aliases/batch/jobs/:operationID/reconcile`，仍要求管理员 Session、同源 CSRF 和原项目 Pool Key：

```sh
curl -X POST 'https://mail.example.com/ADMIN_PATH/api/v1/pool/aliases/batch/jobs/retire-20260918-0001/reconcile' \
  -H 'Cookie: icloud_admin_session=ADMIN_SESSION' \
  -H 'X-CSRF-Token: ADMIN_CSRF' \
  -H 'Authorization: Bearer pool_PROJECT_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"items":[{"alias_id":123,"lease_id":"LEASE_ID"}],"resume":false}'
```

- 请求必须携带原作业完整、顺序完全一致的 `items`（包含原 `alias_id`、`lease_id`），以及布尔值 `resume`。成功返回 `202`，响应与读取作业的 DTO 相同。作业缺失或属于其他项目返回 `404`；items 内容或顺序变化返回 `409 IDEMPOTENCY_CONFLICT`。
- `resume=false` 只读取完整、权威的 Apple 目录。确认地址 absent 后，仅对原 alias/lease 精确绑定执行本地退休收口；确认 present 时保持 `review`，结果码为 `APPLE_ALIAS_STILL_PRESENT`，不发送删除。
- `resume=true` 是明确的再次删除授权：重新读取完整、权威目录，fresh 确认 present 后沿原删除流程执行；确认 absent 时直接执行原绑定的退休收口。目录读取失败或结果未知时保持 `review`，lease 仍锁在 `retiring`，不开放取码、续期、释放、确认使用或再次领取，也不自动重放未知副作用。
- 同一主号的目录核验和删除串行执行。Apple `RetryAfter` 使用独立 cooldown，最短一分钟。原作业核验/恢复在途时，同一 `resume` 返回当前快照；不同 `resume` 返回 `409 RETIREMENT_ACTION_CONFLICT`。
- worker 结束后再次显式 POST 会启动新一轮核验或恢复；`operationID` 标识原作业，并非核验/恢复请求的 at-most-once 标识。响应丢失时先 GET 恢复未知状态，再决定是否明确授权下一轮。

成功响应形状：

```json
{
  "data": {
    "leases": [{
      "lease": {
        "id": "LEASE_ID",
        "alias_id": 1,
        "address": "alias@icloud.com",
        "project": "my-app",
        "request_id": "job-20260912-0001",
        "state": "leased",
        "created_at": "2026-09-12T08:00:00Z",
        "expires_at": "2026-09-12T08:30:00Z"
      },
      "mailbox": {
        "email": "alias@icloud.com",
        "api_key": "MAILBOX_API_KEY",
        "imap_password": "IMAP_PASSWORD",
        "client_id": "CLIENT_ID",
        "refresh_token": "REFRESH_TOKEN",
        "credential_version": 2,
        "otp_path": "/api/v1/otp?token=DERIVED_TOKEN",
        "code_path": "/api/v1/pool/leases/LEASE_ID/code",
        "oauth_token_path": "/oauth2/v2.0/token",
        "imap_host": "imap.example.com",
        "imap_port": 1993,
        "imap_tls": true
      }
    }]
  }
}
```

响应路径相对于当前服务域名。IMAPS/OAuth 凭据由本服务签发；客户端连接本服务的 IMAPS。部署时将 `ICLOUD_API_PUBLIC_IMAP_SERVER_NAME` 设为实际访问名称；当前外部 IMAPS 端口为 1993。

| 请求 | 用途 |
| --- | --- |
| `GET /api/v1/pool/leases` | 当前项目的领取记录，支持 state、limit、offset |
| `GET /api/v1/pool/leases/LEASE_ID` | 取回领取记录及仍有效的完整邮箱凭据 |
| `GET /api/v1/pool/leases/LEASE_ID/code` | 查询领取时间之后的最新六位验证码 |
| `POST /api/v1/pool/leases/LEASE_ID/commit` | 确认使用，持续保留邮箱分配 |
| `POST /api/v1/pool/leases/LEASE_ID/release` | 释放尚未确认使用的邮箱，并轮换邮箱凭据 |
| `POST /api/v1/pool/leases/LEASE_ID/renew` | JSON `{"ttl_seconds":1800}`，从当前时间续期 |

`code` 可追加 `after=RFC3339`，查询起点取 after 与领取时间中较晚者；`data.success=true` 时读取 `data.otp` 和 `data.time`，否则 `data.code=no_code`、`data.retryable=true`。请求与该邮箱的 OTP、Bearer 和直达链接共用速率预算：共享模式容量 2、每 2 秒恢复 1 次；长等待期间也恢复，完成后不追加冷却。额度内同 root 的多个普通读取及长等待可共存，刷新频率超额返回 `429 RATE_LIMITED`；并发容量不足、队满或排队超时返回 `503 PICKUP_BUSY`。`X-RateLimit-Reason` 标识原因，`Retry-After` 按剩余时间向上取整，`X-Retry-After-Ms` 提供毫秒值；被拦截请求不延期。旧非共享路径仍保持单 alias 独占和完成后 2 秒冷却。详见 [分层取件限流](PICKUP-RATE.md)。

启用按需共享收件与 IMAP IDLE 时，同主号共用一个通知连接及一个活跃读取连接，不为 root 或 `+tag` 单独连接。共享模式取消主号 64 个在途及全站每秒 100 次的限制；全站最多 512 个执行槽，总受理量为 1024（执行与排队合计），排队预算 2 秒。长等待最多占 384 个执行槽、640 个受理名额，为普通读取保留余量。上游同步仍按主号串行，受独立并发与最短 2 秒启动间隔约束。连接空闲 10 分钟回收，主号停用、删除、凭据变化和服务关闭也会回收。未启用共享模式时保留每主号 2 个、全站 16 个请求上限和每秒 100 次的频率预算；并发容量不足返回 503，频率超额返回 429。限制按服务进程计数。

共享收件冷启动或闲置恢复先用服务器日期搜索定位最近 15 分钟窗口，按 UID 分批检查候选头部，服务默认每批 128 条；正文再按 INTERNALDATE 精确过滤，只读取窗口内且归属已登记地址的邮件，不截断为最后 128 封。待处理窗口与游标同事务持久化，跨批次及重启继续原窗口，提交失败不推进游标。支持 ESEARCH 时获取最小 UID 与数量；仅支持 IMAP rev1 的服务器仍可能返回较大的日期匹配 UID 元数据，但不回填整个历史邮箱正文。正常活跃时按主号已提交 UID 增量继续，已归档正文不重复下载。IDLE 到达时合并通知；有取件需求且观测超过 5 秒才补查，无人请求不按周期拉取。未启用共享收件时继续使用原目标 alias 按需路径。

### 可选等待新验证码

`GET /api/v1/pool/leases/LEASE_ID/code?after=RFC3339&wait_seconds=15`

- `wait_seconds` 为单个整数 `0..15`，默认 `0`：兼容原先同步一次后立即返回的语义。空值、重复值、负值、小数及越界值返回 `400 INVALID_POOL_REQUEST`。
- 启用共享收件后，正值指定本次等待预算（包含首轮同步等待）。若无符合 `after` 的验证码，等待共享归档提交或原有 5 秒按需补查期限；有新码立即返回原 DTO，到期返回原 `no_code`，不增加响应字段。未配置共享通知能力时退回原单次读取。
- 正值等待预算在首轮同步期间耗尽时，最终读取一次本地归档，返回已到达的新码或正常 `no_code`；请求已取消则结束响应。单次读取同步未完成或确有上游错误仍返回 `503 SYNC_UNAVAILABLE` 与 `Retry-After: 3`，与正常无新码不同。HTTP 超时应比 `wait_seconds` 多留网络/解码余量，并受业务总 deadline 约束。
- 共享模式同 root 的多个普通读取及长等待可在速率额度内共存；等待不额外占上游连接，也不持有项目池或全量凭据轮换锁。Pool 归档读取使用共享读锁，修改操作继续互斥。每次归档检查及最终响应重新验证 Pool Key、项目/lease 归属、live 状态和主号/alias 启用状态。
- 客户端断开只结束自己的等待，不取消其他读者共享的同步。默认 OTP 直达链接及原有响应合同保持不变；常驻读取连接优化也适用于这些链接。

## 状态与凭据

- 空闲 → 已领取 → 已使用。已使用邮箱持续分配，过期回收只处理尚未确认的领取。
- 释放或到期回收后，邮箱回到空闲；领取及回收均在事务中轮换 API Key、IMAP 密码、client_id 和 refresh_token，旧访问令牌随凭据版本失效。
- 后台每 15 秒检查到期记录，每轮最多 200 条。过期的领取接口立即停止返回凭据和验证码；已经发出的邮箱凭据在回收事务提交时失效。
- 重新入池只忽略已经入池的记录，不重置已领取或已使用状态。暂停分配只作用于空闲邮箱。
- 停用主号时，下属邮箱从隐藏邮箱列表和邮箱池入池候选中隐藏，邮箱池成员也不会进入可分配库存；系统保留停用前的启用及池成员快照。重新启用主号后恢复邮箱列表显示，并按该快照恢复：原本启用且在池内的邮箱恢复可分配，原本单独停用或不在池内的邮箱维持原状态。此过程只暂停/恢复有效状态，不删除邮箱、凭据、邮件或领取历史。
- 邮件历史随地址保留，完整 IMAPS 与原 OTP API 仍可读取该地址的既有归档；本次任务取码使用 lease code 接口。
- 项目 Key 轮换保留其领取记录。停用项目会停止邮箱池 API 访问，独立邮箱凭据仍按自身状态生效，可在「隐私邮箱」页面轮换或停用。
- 邮箱池仅使用 PostgreSQL，通过事务及唯一索引防止重复分配。本部署运行单应用实例，保留上游调度和全量轮换的进程内协调要求。

## 部署与维护

```sh
# 在解压的项目目录中，首次安装先复制环境示例。
cp -n .env.example .env
docker compose up -d --build --wait
docker compose ps
curl -fsS http://127.0.0.1:8788/healthz
```

新安装使用自己的 Web/API 域名，例如 `mail.example.com`。HTTPS 反向代理转发到 `127.0.0.1:8788`；公网启用 HTTPS Cookie。公开 IMAPS 使用独立域名及 TLS 证书，具体见 [公网部署](PUBLIC.md)。

获取管理入口和管理员密码：

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

浏览器打开自己部署的 `https://mail.example.com/admin/`，用户名 `admin`。环境示例设置 `ICLOUD_API_ADMIN_PATH=/admin`，密码由首次启动独立生成。未配置公网域名时可使用 [交付说明](../DELIVERY.md) 中的 SSH 转发访问。

数据库、keys 和 mail archive 共同组成恢复点，备份沿用主 README 的成组流程。新增 `pool_*` 表随 PostgreSQL 备份完整保存。

可运行 `bash scripts/backup-local.sh`，会短暂停止应用完成一致性备份，随后自动启动。输出位于 `.local/backups/UTC时间.随机后缀/`，包含 PostgreSQL、密钥、邮件正文、部署环境，以及存在时的公网 IMAPS 证书与校验文件。项目 Key 在自己安装的控制面板中创建和轮换。

从源码构建时，在仓库根目录执行 `docker compose -f compose.yaml -f compose.build.yaml build`。单独构建 Go 服务和 Web 面板的命令见[本地开发验证](REFERENCE.md#本地开发验证)。
