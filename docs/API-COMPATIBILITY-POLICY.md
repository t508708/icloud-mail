# API 兼容与凭据传输政策

本页明确 `icloud-api` 对外公共接口与管理接口的版本演进边界、凭据传输安全基线及遗留兼容开关的生命周期。

## 1. 版本与路径边界

1. **公共数据面路径规范**：公开服务状态（`GET /api/v1/status`、`/status*`）、单邮箱取码（`GET /api/v1/otp`）、历史/近期邮件读取（`GET /api/v1/mail/latest`、`GET /api/v1/mail/recent`）、外部创建邮箱（`POST /api/v1/aliases`）、项目邮箱池（`/api/v1/pool/*`，含配额自查 `GET /api/v1/pool/quota`）、只读收件箱分享（`GET /api/v1/inbox` 与页面 `GET /inbox/view`）以及 IMAPS OAuth2 令牌端点（`POST /oauth2/v2.0/token`）均遵循“字段只增不删、枚举向后兼容”原则。
2. **管理面统一挂载于 `/{admin_path}/api/v1/*`**：当自定义了非 `/admin` 的隐藏管理入口时，固定旧前缀 `/admin/api/v1/*` 默认不挂载（请求返回 `404`），防止固定路径探测暴露管理面。
3. **契约先行**：任何新增或变更的 HTTP 路由、请求参数与响应结构，均同步维护在 [`docs/openapi.yaml`](openapi.yaml) 中。

## 2. 凭据传输规范（Header 优先，严控 URL Query）

URL 查询字符串容易被反向代理访问日志、CDN 日志、浏览器历史记录或监控埋点明文采集。本服务严格区分**长期凭据**与**用途绑定派生令牌**：

| 接口分组 | 推荐请求头 / 表单方式 | URL Query 参数策略 |
| --- | --- | --- |
| `GET /api/v1/otp` | `Authorization: Bearer <mailbox_api_key>` | `?token=` 仅接受 `otp` 作用域派生令牌或 `icp_` 项目共享令牌，**拒绝**原始长期 API Key |
| `GET /api/v1/mail/recent`、`GET /api/v1/mail/recent/` | `Authorization: Bearer <mailbox_api_key>` 或 `X-API-Key: <mailbox_api_key>` | `?api_key=` 默认**仅接受**面板生成的直达派生令牌（`RecentMailToken` / `DirectLinkToken`），**默认拒绝**原始长期 API Key |
| `GET /api/v1/inbox`、`/inbox/view` | `Authorization: Bearer <inbox_token>`（仅 JSON 接口） | `?token=` 仅接受 `icm_` 收件箱只读分享派生令牌 |
| `/api/v1/pool/*` | `Authorization: Bearer <pool_api_key>` | 不支持通过 URL Query 或其他自定义头传递 `pool_` Key |
| `POST /oauth2/v2.0/token` | 请求体表单字段 `grant_type=refresh_token` + `client_id` + `refresh_token` | 不支持通过 URL Query 传递刷新令牌 |

**按接口分层的单一凭据来源约束**：
- **`recent-mail`（`/api/v1/mail/recent` 与 `/api/v1/mail/recent/`）**：同一请求在 `Authorization`、`X-API-Key` 与 `?api_key=` 三种来源中必须且只能携带一种，且不得包含重复同名请求头或重复 `api_key` 参数，违者返回 `401 INVALID_API_KEY`。
- **`GET /api/v1/otp`**：同一请求不得混用 `Authorization: Bearer` 与 `?token=` 或重复传参，违者返回 `401 INVALID_API_KEY`。
- **`/api/v1/pool/*`**：仅校验单一 `Authorization: Bearer <pool_api_key>` 请求头，缺失或无效返回 `401 INVALID_POOL_KEY`。

## 3. 弃用与下线三步流程

当需要收紧历史兼容行为或下线旧端点时，固定执行以下三步：

1. **默认关闭或观察期预告**：提供显式布尔或模式环境变量，开启应急兼容路径时在 HTTP 响应中附加标准 `Deprecation: true` 与 `Sunset: <RFC1123 日期>` 响应头，并在文档与启动日志中记录到期日。
2. **流量核验清零**：运维方在到期前通过访问日志与管理台可观测指标确认无调用方命中 `Deprecation` 响应或观察期限流标记。
3. **到期移除开关**：到达 `Sunset` 日期后的下一个常规版本移除应急兼容分支与对应环境变量，保持主干无长期技术债。

## 4. 现行兼容与过渡开关清单

| 环境变量 | 默认值 | 适用范围与行为 | 计划到期 / 评审日 |
| --- | --- | --- | --- |
| `ICLOUD_API_PUBLIC_RATE_LIMIT_MODE` | `observe`（生产模板建议稳定后切 `enforce`） | 控制 18 条公开路径（20 个 HTTP 操作，含 `/api/v1/*`、`/inbox/view*` 与 `/oauth2/v2.0/token`）的双维度（IP + 凭据指纹）限流；`observe` 仅附加 `X-RateLimit-Observe: would-block` 与 `X-RateLimit-Dimension` 响应头并记日志而不拦截，`enforce` 返回 `429 RATE_LIMITED` + `Retry-After` | `2026-12-12` 观察复盘 |
| `ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT` | `false` | 当 `ICLOUD_API_ADMIN_PATH` 非 `/admin` 时，应急同时挂载固定 `/admin/api/v1/*` 管理接口兼容路由（默认关闭不挂载，请求返回 `404`） | `2027-01-05` 到期移除 |
| `ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY` | `false` | 应急允许 `GET /api/v1/mail/recent?api_key=` 接受原始长期邮箱 API Key；开启且命中原始 Key 时附加 `Deprecation: true` 与 `Sunset: Tue, 05 Jan 2027 00:00:00 GMT` | `2027-01-05` 到期移除 |
