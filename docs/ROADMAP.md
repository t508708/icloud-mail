# 产品演进路线图（Roadmap）

本路线图记录 `icloud-api` 从集中式隐藏邮箱面板向高可靠、可观测、商业级隐私邮箱与验证码基础设施演进的阶段目标。每波研发严格遵循契约先行、PostgreSQL 迁移检查、单文件 `< 800` 行门禁与单波变更上限（常规功能波 `< 4,000` 行，结构性视图拆分或跨子系统集成波 `< 6,000` 行）。

## 已完成里程碑

### 基座重构与安全加固（Wave 1 ~ Wave 3）
- **密钥环与 v2 凭据体系（N1 / F3）**：落地 HKDF 子密钥派生、带 `kid` 的 v2 AEAD 密文信封、用途绑定派生令牌（OTP / 近期邮件直达 / `icm_` 收件箱只读分享 / `icp_` 项目共享令牌）与零停机四阶段切换驾驶舱及演练。
- **虚拟 Apple 设备双通道与 8 小时续期闭环（W1）**：支持虚拟 Mac 设备身份（GSA + GrandSlam + APS 推送 + Web 热备协同），在 `6h30m~7h00m` 抖动窗口主动换票续签并支持熔断自愈（详见 [`APPLE-ACCOUNT-RENEWAL.md`](APPLE-ACCOUNT-RENEWAL.md)）。
- **细粒度管理 RBAC、批量任务中心与资产 ROI 看板（需求 6 / B5）**：落地多操作员角色与 6 项原子权限（`view`、`manage_account`、`write_hme_family`、`approve_signin`、`manage_billing`、`manage_keys`）主号级授权、持久化分片批量任务中心及单账号资产 ROI 看板。
- **公开面防护与契约化（P-1）**：全量 OpenAPI 3.1 规范与公开接口 IP + 凭据指纹双维度令牌桶限流。

### 工程一致性、灾备闭环、客户信任包与成本治理（Wave 4 = 4a + 4b）
- **统一数据库版本化迁移账本（F4）**：在保留 `schema_migrations (v8)` 启动门禁的基础上，建立PostgreSQL 的  `schema_migration_revisions` 修订账本与 `GET /{admin_path}/api/v1/system/migrations` 可观测端点。
- **成组备份（F11）**。使用 [`scripts/backup-local.sh`](../scripts/backup-local.sh) 同批备份 PostgreSQL、密钥和邮件归档，恢复时使用同一批次的文件。
- **凭据传输收口与协议边界固化（F7 / F8 / F9）**：`/api/v1/mail/recent` 支持标准请求头鉴权并默认拦截裸长期 API Key 进入 URL Query；补齐密钥文件权限门禁；发布 [`IMAP-SUPPORT-MATRIX.md`](IMAP-SUPPORT-MATRIX.md) 与 [`API-COMPATIBILITY-POLICY.md`](API-COMPATIBILITY-POLICY.md)。
- **客户信任套件（衍生需求 7）与展示级文档刷新（衍生需求 5）**：交付免敏公开服务状态页 `/status`、实时健康接口 `/api/v1/status`、变更订阅源 `/status/changelog.xml`、项目配额自查 `GET /api/v1/pool/quota`、商业用量 CSV 导出（N5 前置）、[`SECURITY-AND-PRIVACY.md`](SECURITY-AND-PRIVACY.md) 及新版 `README.md`。
- **归档保留期与多项目资源成本治理（衍生需求 8）**：落地 `ICLOUD_API_MAIL_CONTENT_RETENTION_DAYS` 按天自动淘汰引擎、项目级成本分摊汇总 API 与管理台 `/ops?tab=governance` 治理看板。
- **PostgreSQL 存储**。服务使用 `pgx/v5` 访问 PostgreSQL，通过事务和唯一索引防止邮箱重复分配。

### 生产 v2 信封加密四阶段在线切换（B2 运维里程碑）
- **零停机轮换与旧主钥退役**：完成 `k2026q4` 二次在线重加密（全部加密列 100% 落入新密钥、`primary` 计数归零）、无损开启 `ICLOUD_API_REJECT_UNKEYED_TOKENS=true`、冷备归档后执行 `retire-primary` 并通过无 `primary` 重启自检（用户已明确拍板 B1 主号收信改造关闭不做）。

### iOS 26 Liquid Glass 全站体系、四域十二正门信息架构与视图 `< 800` 行重构（Wave 5 = 5a ~ 5d）
- **Liquid Glass 折射材质与逐层预算门禁**：完善 [`LIQUID-GLASS-SPEC.md`](LIQUID-GLASS-SPEC.md)，全站推广三层语义 CSS token 与 `useLiquidMotion` 逐层（宿主 + `::before`/`::after` 伪元素）合成预算审计（单屏独立 `backdrop-filter <= 12`、列表行 `0` 滤镜），内置 `prefers-reduced-motion` / `prefers-reduced-transparency` 降级。
- **四域十二正门收敛与全局命令面板**：升级 [`FRONTEND-IA-AND-GLOSSARY.md`](FRONTEND-IA-AND-GLOSSARY.md)，按业务域收敛为「资产域、收件与分发域、安全与门禁域、可观测与记录域」四域十二正门，新增 `/tasks`、`/records`、`/observability` 独立正门与 `Cmd/Ctrl+K` 全局命令面板，并补齐运维打磨项（`Backlog-Ops-Polish`）。
- **全站视图 100% `< 800` 行模块化拆分**：将全部历史大视图拆分为高内聚 composables 与子组件，全站 19 个 `views/*.vue` 均严格 `< 800` 行。

### 实时运营驾驶舱与虚拟 Apple 设备能力补全（Wave 6）
- **实时事件长河驾驶舱（W3）**：落地有界 512 环缓事件总线、主号级 RBAC 实时 SSE 流（`/events/stream`）与快照接口（`/events/recent`），运营驾驶舱融合 15m 矢量吞吐脉搏条、溢出自动 `resync` 与无感轮询降级。
- **虚拟设备能力层扩展（需求 2 + W7）**：新增第 25 步迁移 `device_app_passwords` 与 `app2` 行绑定 v2 AEAD 加密托管（纳入 18 列密钥盘点与在线轮换），支持一次性回显与 IMAP 收件源原子绑定，并在受信设备中心交付本地 iCloud+ 容量预警与双通道身份一致性体检卡。

### 常驻 IMAP 会话池、邮件全链路追踪与主号风控自愈 SLA（Wave 7 = 7a + 7b）
- **增量同步常驻连接池（W2）与分阶段延迟观测**：落地按凭据指纹与代理配置隔离的常驻 IMAP 会话池，支持连接复用、配置变更即时驱逐与分阶段收信延迟百分位统计。
- **单封邮件六阶段旅程追踪（W6）**：新增第 26 步迁移 `mail_journey_events`，打通从上游拉取、归档落盘、OTP 提取、Webhook 投递到客户端首次读取的 `mjt_` 全链路时间轴与防枚举掩码查询。
- **主号风控自愈流水线与 SLA 驾驶舱（W9）**：新增第 27 步迁移 `account_self_heal`，实现异常主号自动熔断隔离（`healthy` / `quarantined` / `probing` / `manual_required` 四态流转）、退避探测、邮箱池动态剔除故障源及 24h/7d 可用率 SLA 看板。

### 客户体验升级、意图池与自适应节律调度、商用对账及运维收官（Wave 8 = 8a + 8b · 全波次收官）
- **公开只读 Liquid Glass Webmail（W4）与 Webhook 可观测惊喜包（W10）**：交付响应式三栏公开只读收件台 `/inbox/view`（配 `/inbox/assets/*` 外置静态资源与严格 `style-src 'self'` CSP；`/inbox` 为管理后台收件工作台路由）、第 28 步迁移 `webhook_delivery_journal` 投递账本与死信安全重放、零落库沙盒模拟端点 `/api/v1/pool/sandbox/simulate` 及 [`WEBHOOK-SPEC.md`](WEBHOOK-SPEC.md)。
- **意图驱动邮箱池 API（W5）与学习型主号节律调度（W8）**：新增第 29 步迁移 `pool_intents` 声明式意图取号与异步补号状态机，以及第 30 步迁移 `account_adaptive_pacing` 四档自适应节律引擎（详见 [`HME-LIMITS.md`](HME-LIMITS.md)），统一迁移账本演进至 **30 步**。
- **基础设施加固、商用对账中心与运维打磨（B2 / B3 / P-1 / N2 / N3 / N5 / OpsPolish）**：落地 `/metrics` Bearer 鉴权保护、慢 SQL 脱敏日志、可配置 HTTP 超时、OpenAPI 公开路由说明、月度商用对账报表与 CSV 导出、密钥轮换四步向导、主号池健康总览条及本地备份脚本 `pipefail` 加固与主钥退役终态精修。

### 斯涅尔物理折射 v2.0 升级与双工程专线归档（终盘收官）
- **Liquid Glass v2.0 斯涅尔物理透镜与四层正交材质体系**：升级 [`LIQUID-GLASS-SPEC.md`](LIQUID-GLASS-SPEC.md) 至 v2.0，落地真实斯涅尔折射定律（`n=1.5`）中心有限差分与 127-LUT 圆角超椭圆 SDF 位移透镜、亮/深同权四档场景分型（`12% / 17% / 25% / 35%`）、Safari/Firefox 光学无损回退及双缓冲按需自动挂载减负。
- **虚拟 Apple 设备四维保真度量化自检套件**：交付纯内存、零外部副作用的 100 分制四维保真度评估引擎（身份与 Persona、握手状态机顺序、续期窗口与心跳熵值、双通道目录对账漂移率）与舰队级姿态汇总契约。

### 纯 PostgreSQL 32 分片引擎、Device-First 家庭组 iCloud+ 闭环与在线版本更新（v0.3.0-rc.1）
- **纯 PostgreSQL 32 分片与热缓存重构**：移除 SQLite 双库包袱，统一迁移账本演进至 **35 步**，落地 32 分片无锁竞争邮箱池认领、`LISTEN/NOTIFY` Epoch 热缓存与邮件归档 Group-Commit 批量落盘。
- **Device-First 硬件证明边车与智能在线分流**：打通 `apple-device-sidecar`（ADI 虚拟设备签发、FairPlay SAP 签名、NAC 硬件证明池）与一号一独立虚拟 Mac 自动引导，支持 APS 实时秒批二次验证、离线 6 位设备验证码生成，以及已停用账号按原生设备登录态智能保持验证在线分流。
- **Apple 家庭组 iCloud+ 全链路闭环与在线版本更新中心**：闭环 78 国 Persona 路由、礼品卡兑换充值、iCloud+ 开通与家庭存储共享、主子号 6 人组可折叠树状列表、账号池一键拉入子号、HME 原生转发切换及 Store/Web 按需待命自愈；新增可配置自定义公网/私有 HTTPS 清单源的在线系统版本更新中心。
