# 前端信息架构图与统一命名词典（IA & Glossary）
- **当前状态**：`v0.3.0-rc.1` 正式生产基线（四域十二正门已完成全站落地，所有旧路由保持无感重定向）
- **适用范围**：`web/src/router/index.js`、`web/src/views/*`、`web/src/layouts/AdminLayout.vue`、`internal/httpserver/admin_preload.go`

## 一、现状诊断与重构原则
基于对 `web/src/router/index.js`、16 个 SPA 视图与 Go SSR 公开页的逐项盘点，当前管理端的核心结构性问题归结为六点：
1. **默认落点错位**：后台根路径 `/`、登录跳回与 404 返回均落向静态大表 `AccountsView`（账号管理），而非全局态势感知首页。
2. **双概览与双日志并立**：「运行概览」（`/dashboard`）与「系统观测」（`/ops`）拆分两处且共用 `DataAnalysis` 图标；进程内存日志（`/logs`）、数据库审计（`/audit`）与散落各页的同步错误弹窗各自为政。
3. **术语生硬与名实不符**：「动态验证码」菜单指向 `trusted-devices`（实为受信任虚拟设备与离线码管理）；`challenges` 在菜单叫「待办审批」、路由标题叫「挑战收件箱」；`ops` 混杂了协议自检、待归属邮件人工分拣与信封密钥轮换三类完全不同性质的操作。
4. **侧栏图标重复**：`DataAnalysis`、`Tickets`、`Lock` 各被两个一级菜单重复占用，丧失视觉锚点作用。
5. **同功能多入口无“正门”**：别名管理横跨 3 页（`AliasesView` / `AccountDetailView` / `PoolView`）且能力子集互不对称（如全池页不能新建或单条启停，主号自动创建开关在账号详情与邮箱池两处重复）；家庭共享与受信任设备在独立页和 `AccountDetailView`（3,500 行）内重复堆叠。
6. **巨型详情页深埋全局能力**：`AccountDetailView` 承载了连接、目录、iCloud+、家庭、APS、外部转发等全部面板，导致用户不点进具体主号就找不到功能路径。

**四大重构铁律**：
- **四域任务导航**：按心智模型划分为 **运营（看全局/清待办）→ 资产（管主号/管设备/管家庭）→ 业务（产别名/管池子/查收件）→ 系统（查记录/看自检/管安全）** 四域，根路径 `/` 默认直达**运营驾驶舱**。
- **一功能一正门**：每项业务能力在全站有且仅有一个**唯一正门（Canonical Entry）**承载完整 CRUD；其他页面仅允许放置**带过滤上下文的快捷入口（Contextual Shortcut）**（如主号详情点击「查看该主号全部隐私邮箱 ↗」跳转 `/aliases?account_id=<id>`，或滑出统一的只读预览抽屉），且组件与术语必须与正门 100% 一致。
- **合并同类项**：运行日志、同步/任务时间线日志、管理员操作审计合并为单一正门 **「记录中心」**；概览与底层观测整合为 **「运营驾驶舱」（一级日常面）+「观测与自检」（二级基础设施面，且剥离邮件分拣与密钥轮换）**。
- **搜得到兜底 + 迁移不断链**：顶栏常驻 `Cmd+K / Ctrl+K` 全局命令与搜索面板；所有历史 URL 100% 保留 `replace` 重定向映射。

## 二、目标信息架构图（四域十二正门）
```mermaid
flowchart TB
  Root["后台根路径 / (默认落地页)"] --> O1

  subgraph D1["一、运营域 (Operations · 盯全局与处置异常)"]
    O1["运营驾驶舱 /cockpit<br/>全池健康热力 · 异常置顶 · 实时事件长河"]
    O2["待办验证 /approvals<br/>2FA 验证码回填 · 新设备/家庭配对审批"]
    O3["任务中心 /tasks<br/>批量创建 · 批量删除 · 目录同步 · 密钥轮换进度"]
  end

  subgraph D2["二、资产域 (Assets · 管 Apple 账号与虚拟设备)"]
    A1["账号资产 /accounts<br/>主号/子号台账 · 健康体检 · 单号上下文编排"]
    A2["受信设备 /devices<br/>虚拟 Mac 身份 · APS 推送证书 · 6 位离线动态码"]
    A3["家庭共享 /family<br/>家庭组看板 · 成员编排 · 共享 50GB 订阅分配"]
  end

  subgraph D3["三、业务域 (Mail & Pool · 对外交付与收发)"]
    B1["隐私邮箱 /aliases<br/>全站 HME 地址台账 · 分组 · 创建/启停/轮换/导出"]
    B2["邮箱池 /pool<br/>项目客户 · 独占租约 · 共享关联 · 配额与用量"]
    B3["收件工作台 /inbox<br/>在线查件取码 · +tag 过滤 · 待归属邮件分拣 · 免登分享"]
  end

  subgraph D4["四、系统域 (System · 观测、审计与安全基线)"]
    S1["记录中心 /records<br/>Tab1 操作审计 · Tab2 同步与任务日志 · Tab3 系统运行日志"]
    S2["观测与自检 /observability<br/>本地/Apple 协议自检 · Sidecar 节点 · 代理出口熔断"]
    S3["安全设置 /security<br/>管理员口令与会话 · RBAC 权限 · 信封密钥环管理"]
  end

  Ext["外部公开面 (非后台导航)<br/>免登轻量收件页 /inbox/view?token=icm_..."]
  B3 -. "签发只读分享链接" .-> Ext
```

## 三、全站功能清单与“唯一正门 vs 上下文快捷入口”边界表
| 功能模块 | 唯一正门（路由与菜单名） | 正门承载的完整职责 | 允许保留的上下文快捷入口（严格受限） | 迁移期拟收拢/裁撤的重复入口 |
| :--- | :--- | :--- | :--- | :--- |
| **全局态势与异常总览** | `/cockpit` **运营驾驶舱** | 主号/别名/邮箱池/归档实时水位、8 项底层能力健康矩阵、待办与异常主号置顶、实时事件长河、归档空间整理 | 无（自身即为后台根路径 `/` 唯一默认首页） | 消除原 `/dashboard` 与 `/ops` 双概览割裂；修正 `/` 落向账号表的问题 |
| **登录验证与配对审批** | `/approvals` **待办验证** | 跨主号集中处理 Apple 登录 2FA 填码（支持调用本机虚拟设备一键自填）及 APS/Circle 新设备审批 | 驾驶舱顶部待办横幅点击直达 `/approvals`；单主号详情异常卡一键跳 `/approvals?account_id=<id>` | 取消在 `TrustedDevicesView`、`AccountDetailView`、`ChallengesInboxView` 三处各自维护独立审批列表的做法 |
| **后台长任务治理** | `/tasks` **任务中心** | 统一查看与控制批量创建、Apple 异步批量删除、目录对账、信封密钥重加密任务的进度、失败样本与重试 | 触发创建/删除页面的顶部轻量进度条（点击跳 `/tasks?job_id=...`） | 收拢散落在 `AliasesView`、`AccountDetailView`、`PoolView`、`SystemOpsView` 的零散任务状态面板 |
| **Apple 账号全生命周期** | `/accounts` **账号资产**（含子页 `/accounts/new`、`/accounts/:id`） | **可折叠主/子号家庭树状列表**（邮箱前统一展示主/子号角色与归属地区标签）、新增/编辑账号、单号健康就绪卡（`AccountReadinessCard`）、虚拟设备保真度抽屉、iCloud+ 套餐/礼品卡兑换与外部转发路由配置 | 驾驶舱异常主号点击「前往修复」直达 `/accounts/:id` | 将巨型单页拆薄至 `<800` 行标准，子区仅做单号概览与带参跳正门 |
| **受信任设备与离线动态码** | `/devices` **受信设备** | 虚拟 Mac 设备身份与代次状态、APS 推送证书签发/导入/续期、6 位离线动态验证码实时生成与复制、受信设备列表同步 | 账号详情页点击「受信设备与动态码 ↗」带 `?account=<id>` 直达 `/devices`；命令面板搜主号直接复制 6 位码 | 移除 `AccountDetailView` 内通过 `AppleFamilyPanel` 隐式二次挂载完整 1,764 行 `AppleAPSPanel` 的重复嵌套 |
| **Apple 家庭组与共享存储** | `/family` **家庭共享** | 跨主号家庭组总览、创建家庭、组织者/成员编排、15 分钟站内邀请收发、共享 iCloud+ 存储分配 | 账号详情页展示当前所属家庭摘要卡，点击「编排家庭成员 ↗」直达 `/family?account_id=<id>` | 拆分原名实不符的三合一容器 `AppleFamilyPanel.vue`（2,729 行），消除跨页重复表单 |
| **隐藏邮箱（HME）全量管理** | `/aliases` **隐私邮箱** | 全站别名搜索过滤、分组管理、**新建/批量创建入口（选主号）**、**自动创建策略统一开关**、单条启停、轮换凭据、TXT 导出、Apple 批量删除 | 账号详情页仅保留紧凑版“本号最近别名”与 `?account_id=<id>` 正门直达链接；行内点「查件」滑出统一 `MailboxInboxDrawer` | 收拢原 `PoolView` 中重复的“主号定时创建开关”；补齐 `/aliases` 此前缺失的新建与单条启停能力 |
| **商业邮箱池与客户项目** | `/pool` **邮箱池** | 客户项目与 `pool_` 密钥管理、入池分配规则、独占租约（`leased`/`used`）监管、多项目共享关联、Webhook 策略与 7 日用量报表 | 驾驶舱邮箱池水位卡点击直达 `/pool` | 移除 `PoolView` 中越界管理主号 HME 自动创建的重复开关，改为链接至 `/aliases?tab=auto-create` |
| **邮件查阅、取码与待归属分拣** | `/inbox` **收件工作台** | 按任意地址/`+tag` 检索最近邮件、验证码高亮一键复制、复制免登分享链接、**待归属异常邮件人工分配/丢弃**（原混在 `/ops`） | 顶栏快捷查件入口；`AliasesView`/`PoolView` 行内点击「查件」滑出 `MailboxInboxDrawer`（共用同一套 `MailboxMessageViewer`） | 将原混在 `SystemOpsView` 的「待归属邮件队列」迁回邮件领域正门 `/inbox?tab=unattributed` |
| **日志与安全审计统一检索** | `/records` **记录中心** | 单一页面三标签：**操作审计**（数据库持久化写操作记录）、**同步与任务日志**（按 `sync_run_id` / `auto_create_run_id` 串联时间线）、**系统运行日志**（内存环形缓冲实时流） | 任何危险写操作成功 Toast 附「查看审计记录 ↗」跳 `/records?tab=audit&request_id=...`；同步异常点「查看失败原因」跳 `/records?tab=sync&account_id=...` | 合并原 `/audit` 与 `/logs` 两个一级菜单，统一替代散落各处的日志弹窗跳转 |
| **底层设施、协议观测与版本更新** | `/observability` **观测与自检** | 本地基础设施（PostgreSQL/存储）与 Apple 协议连通性自检、`device-sidecar` 节点负载/内存监控、代理出口熔断状态，以及**系统版本更新中心**（在线检测新版本、持久化自定义远端 HTTPS 更新地址与升级指引） | 驾驶舱自检状态胶囊点击下钻至 `/observability` | 剥离非观测类的“待归属邮件分拣”（迁往 `/inbox`）与“密钥环轮换”（迁往 `/security`） |
| **管理鉴权与加密密钥治理** | `/security` **安全设置** | 当前管理员密码修改与会话吊销、多操作员 RBAC 角色视图、**信封加密密钥环（Keyring）状态与轮换向导**（原混在 `/ops`） | 密钥到期提醒横幅点击直达 `/security?tab=keyring` | 将高危安全操作「信封密钥环轮换」从普通观测页收归安全正门 |

## 四、统一命名词典（Glossary · 全站唯一标准用词）
全站 UI 文案、侧栏菜单、页面 `SectionHeader`、路由 `meta.title`、按钮与空态提示必须严格使用下表**标准中文名**，禁止混用右侧废弃词：

| 概念 ID | 标准中文名（唯一正名） | 禁止混用 / 废弃旧称 | 对应后端领域模型 / 接口概念 | 精确定义（说人话版） |
| :--- | :--- | :--- | :--- | :--- |
| `cockpit` | **运营驾驶舱** | 运行概览、仪表盘、控制台首页、系统总览 | `GET /dashboard/summary` + `/system/metrics` | 管理员进入后台的默认首页，一屏呈现资产健康、业务水位、待办告警与实时事件流。 |
| `approvals` | **待办验证** | 挑战收件箱、待办审批、刷新挑战列表、安全挑战 | `auth_challenges` (`/challenges`) | 需要人工或虚拟设备介入完成的 Apple 双重认证（2FA）填码及新设备/家庭配对请求。 |
| `tasks` | **任务中心** | 后台作业、批处理状态、异步删除队列 | `jobs` / `alias_deletion_jobs` / `key_rotation` | 所有跨秒/跨分钟异步后台任务（批量建号、批量删号、目录对账、重加密）的统一看板。 |
| `accounts` | **账号资产** | 账号管理、邮箱主号与子号、Apple 账号列表 | `accounts` (`account_role`: primary / member) | 托管在系统中的 Apple ID 主号、家庭子号及自定义域名收件主号资产总称。 |
| `primary_account` | **Apple 主号** | 宿主号、母号、根账号 | `account_role = primary`（家庭场景可兼任组织者 `organizer`） | 直接持有 iCloud+ 订阅或独立承担 HME 创建/收件能力的 Apple ID。 |
| `member_account` | **家庭子号** | 成员号、副号、小号 | `account_role = member` | 加入组织者家庭组以共享 iCloud+ HME 额度的受管 Apple ID。 |
| `devices` | **受信设备** | 动态验证码、受信任虚拟 Mac 工作台、APS 面板 | `device_generations` / `aps` (`/trusted-devices`) | 系统为每个 Apple 账号持久维护的虚拟受信任设备身份、APS 推送通道与本机 6 位动态验证码生成器。 |
| `verification_code_2fa` | **Apple 登录验证码** | 动态码（无定语时易与邮件取码混淆）、挑战码 | `TrustedDeviceCode` / `2FA code` | 用于登录 Apple ID 的受信任设备 6 位安全码（区别于业务收件箱收到的第三方「邮件验证码」）。 |
| `mail_otp` | **邮件验证码** | OTP 码、取件码、六位码 | `otp` (`/api/v1/otp`, `/pool/leases/:id/code`) | 隐私邮箱收到的外部业务网站发来的登录/注册验证码。 |
| `family` | **家庭共享** | 家庭组管理、Apple 家庭面板 | `apple_family` (`/family/overview`) | Apple 家庭组（最多 6 人）成员关系与 iCloud+ 存储空间共享配置。 |
| `aliases` | **隐私邮箱** | 隐藏邮箱、HME 别名、转发马甲 | `aliases` (`Hide My Email`) | 由 iCloud+ 生成并转发至主号的随机邮箱地址（`@icloud.com`），及手动登记的可达地址。 |
| `pool` | **邮箱池** | 号池、共享池、商业池 | `pool_clients` / `pool_leases` (`/pool/*`) | 面向外部业务项目按 API Key 自动分配、租用、取码与回收隐私邮箱的商业化调度层。 |
| `pool_lease` | **邮箱租约** | 领取记录、占用单 | `PoolLease` (`leased` / `used` / `released` / `expired`) | 客户项目从邮箱池独占领取某个隐私邮箱的使用权凭证与生命周期状态。 |
| `inbox` | **收件工作台** | 收件查看、独立取码页、查件抽屉 | `MailboxInbox` (`/inbox`, `/inbox/unattributed`) | 后台管理员检索归档邮件、提取邮件验证码、生成免登分享链接及分拣待归属邮件的工作台。 |
| `inbox_share_page` | **免登收件页** | 公开收件箱、分享查件页 | `GET /inbox/view?token=icm_...` | 交付给终端用户免登录只读查看单邮箱最近 5 封邮件与验证码的外部轻量 Webmail 页面。 |
| `unattributed_mail` | **待归属邮件** | 孤儿邮件、未匹配信件 | `unattributed_messages` (`/inbox/unattributed`) | 共享收件器收到但因转发头缺失等原因未能自动匹配到具体隐私邮箱、需人工确认归属的邮件。 |
| `records` | **记录中心** | 操作记录 + 全部日志（原拆两页） | `audit_logs` + `runtime_logs` (`/audit`, `/logs`) | 集中检索管理员安全操作审计（持久化）与系统/同步运行日志（实时流）的统一中心。 |
| `observability` | **观测与自检** | 系统观测、系统观测与自检、Doctor | `self-check` + `metrics` + `egress-health` | 面向运维诊断本地基础设施、Apple 协议连通性、Sidecar 进程指标与代理出口熔断的只读视图。 |
| `security` | **安全设置** | 安全中心、密码管理 | `auth` + `key-rotation` (`/security`) | 管理员认证口令、会话安全、操作员权限及底层数据信封密钥环轮换的最高安全配置页。 |

## 五、导航菜单与唯一图标分配表（零重复锚点）
基于项目已安装的 `@element-plus/icons-vue@^2.3.1` 实测导出组件，12 个一级菜单项执行**一页一专属图标**，彻底消除原 `DataAnalysis`、`Tickets`、`Lock` 重复占用：

| 所属导航域 | 排序 | 菜单名称 | 目标路由 Path | Route Name | 专属图标组件（`@element-plus/icons-vue`） | 可见权限要求（`auth.can`） |
| :--- | :---: | :--- | :--- | :--- | :--- | :--- |
| **运营** | 1 | **运营驾驶舱** | `/cockpit`（别名 `/`） | `cockpit` | `Odometer`（仪表盘指针） | `["view"]` |
| **运营** | 2 | **待办验证** *(带未读徽标)* | `/approvals` | `approvals` | `Bell`（响铃提醒） | `["view"]` |
| **运营** | 3 | **任务中心** *(带运行数徽标)* | `/tasks` | `tasks` | `Operation`（调度轨） | `["view"]` |
| **资产** | 4 | **账号资产** | `/accounts` | `accounts` | `User`（账号主体） | `["view"]` |
| **资产** | 5 | **受信设备** | `/devices` | `devices` | `Monitor`（虚拟 Mac 终端） | `["view", "approve_signin"]` |
| **资产** | 6 | **家庭共享** | `/family` | `family` | `House`（家庭空间） | `["view"]` |
| **业务** | 7 | **隐私邮箱** | `/aliases` | `aliases` | `Message`（信封） | `["view", "manage_keys"]` |
| **业务** | 8 | **邮箱池** | `/pool` | `pool` | `Grid`（矩阵池） | `["view", "manage_keys"]` (`any`) |
| **业务** | 9 | **收件工作台** | `/inbox` | `inbox` | `Postcard`（收件卡） | `["view", "manage_keys"]` |
| **系统** | 10 | **记录中心** | `/records` | `records` | `Notebook`（台账记录簿） | `["view"]` |
| **系统** | 11 | **观测与自检** | `/observability` | `observability` | `DataLine`（实时观测折线） | `["view"]` |
| **系统** | 12 | **安全设置** | `/security` | `security` | `Lock`（安全锁） | `[]`（任意已登录管理员） |

## 六、全局搜索与命令面板规范（`Cmd+K` / `Ctrl+K` 兜底）
在顶栏中央偏右常驻玻璃态触发条 `搜索账号、隐私邮箱、指令… (⌘K)`，消除“背菜单位置”的认知负担：
1. **零网络延迟本地指令检索**：输入中文名、拼音首字母或旧习惯词（如搜“挑战”、“动态码”、“日志”、“密钥轮换”、“待归属”）直接匹配命名词典同义词库，回车 1 步直达对应正门及子标签。
2. **跨实体防抖聚合检索（输入 ≥2 字符，200ms 防抖）**：并行检索 `账号资产`（邮箱/备注）、`隐私邮箱`（HME 地址/标签）、`邮箱池项目`（项目名/`client_id`）、`记录追踪`（粘贴 `request_id` 或 `sync_run_id` 直接定位对应审计/同步时间线）。
3. **最近访问记忆**：空输入展开时默认显示最近访问的 5 个主号/隐私邮箱与高频动作（「新建主号」、「打开收件工作台」、「查看待办验证」）。

## 七、迁移兼容：旧路径重定向清单与后端耦合评估
### 7.1 前端路由无感重定向表（书签与外部文档 100% 不断链）
| 旧路径（相对 `/{admin_path}`） | 迁移后行为（`vue-router` `redirect`） | 查询参数保留策略 |
| :--- | :--- | :--- |
| `/` | 默认渲染 `cockpit`（运营驾驶舱） | 原样透传 |
| `/dashboard` | `redirect: to => ({ path: '/cockpit', query: to.query })` | 100% 保留 |
| `/trusted-devices` | `redirect: to => ({ path: '/devices', query: to.query })`（含 `?account=<id>`） | 100% 保留 |
| `/challenges` | `redirect: to => ({ path: '/approvals', query: to.query })` | 100% 保留 |
| `/audit` | `redirect: to => ({ path: '/records', query: { ...to.query, tab: 'audit' } })` | 注入 `tab=audit` 并保留原过滤参数 |
| `/logs` | `redirect: to => ({ path: '/records', query: { ...to.query, tab: 'runtime' } })` | 注入 `tab=runtime` 并保留 `account_id`/`level`/`query` |
| `/ops` | `redirect: to => ({ path: '/observability', query: to.query })` | 若带 `?tab=unattributed` 跳 `/inbox?tab=unattributed`；若带 `?tab=keyring` 跳 `/security?tab=keyring` |
| `/accounts`、`/accounts/new`、`/accounts/:id`、`/accounts/:id/edit`、`/aliases`、`/pool`、`/family`、`/inbox`、`/security` | **路径保持不变** | 原生兼容 |

### 7.2 后端接口与 HTML 预加载同步契约
1. **后端 REST API 零破坏**：前端 IA 重组纯属视图聚合与导航编排层重构，全部通过运行时动态管理前缀 `ADMIN_API_PREFIX`（`/{admin_path}/api/v1/*`，不依赖默认关闭的固定 `/admin/api/v1/*` 兼容入口）复用 `web/src/api/admin.js` 现有接口模块（例如「记录中心」按激活 Tab 分别调用现有相对端点 `GET /audit` 与 `GET /logs`，无需后端强行合并数据库表与内存环缓）。
2. **`internal/httpserver/admin_preload.go` 同步映射（已落地）**：后端通过 `adminViewForPathAndQuery` 根据 URL 路径与查询参数注入目标视图 Vite chunk 的 `<link rel="modulepreload">`（根路径 `""`、`"cockpit"`、`"dashboard"` 统一预加载 `DashboardView`；`"approvals"` / `"challenges"` 预加载 `ChallengesInboxView`；`"tasks"` 预加载 `TasksCenterView`；`"devices"` / `"trusted-devices"` 预加载 `TrustedDevicesView`；`"records"` / `"audit"` / `"logs"` 预加载 `RecordsCenterView`；`"observability"` 与默认 `"ops"` 预加载 `ObservabilityView`，且 `"ops?tab=unattributed"` 精确预加载 `MailboxInboxView`、`"ops?tab=keyring"` 精确预加载 `SecurityView`），并与 `web/src/utils/adminNavigation.js`保持同步，消除重定向前后的首屏预加载偏差。

## 八、验收推演：5 个典型高频任务路径验证（全部 ≤ 3 步）
以首次进入新后台的用户视角（落点为第 0 步：已打开后台首页 `/cockpit` **运营驾驶舱**），逐项验证点击步数与词义直觉性：

| 序号 | 典型任务场景 | 新架构操作路径（从首页 `/` 起算） | 点击步数 | 是否需要猜词？ |
| :---: | :--- | :--- | :---: | :--- |
| **1a** | **查一个 Apple 账号的登录动态验证码（2FA）** | **步 1**：点击左侧资产域「**受信设备**」（或若有正在等待登录的弹窗，直接点驾驶舱顶部置顶待办条进入「待办验证」）<br/>**步 2**：在左侧主号列表点选目标账号，右侧即刻展示 6 位「Apple 登录验证码」，点「复制」完成 | **2 步** | 否（明确区分“Apple 登录验证码”与“邮件验证码”） |
| **1b** | **查某个隐私邮箱收到的业务邮件验证码** | **步 1**：点击左侧业务域「**收件工作台**」（或顶栏搜索框输入邮箱前缀）<br/>**步 2**：点选联想出的隐私邮箱地址，首屏高亮展示最新「邮件验证码」，点「复制」完成 | **2 步** | 否 |
| **2** | **删除一个隐私邮箱（别名）** | **步 1**：点击左侧业务域「**隐私邮箱**」<br/>**步 2**：在搜索框输入地址定位目标行，点击行尾「删除」<br/>**步 3**：在二次确认弹窗点击「确认从 Apple 永久删除」完成（进度条原地展示并可跳任务中心） | **3 步** | 否（唯一正门，不再纠结去池子还是进主号删） |
| **3** | **看一次同步失败的具体原因** | **路径 A（异常已在驾驶舱置顶）**：**步 1** 点击驾驶舱异常主号行「失败原因 / 同步日志」→ 直接定位「记录中心·同步日志」展开报错详情（**1 步**）<br/>**路径 B（常规巡检）**：**步 1** 点击左侧系统域「**记录中心**」→ **步 2** 切到「同步与任务日志」筛选「仅失败」→ **步 3** 点击目标记录展开完整时间线与上游报错原因 | **1～3 步** | 否（日志统一收口至“记录中心”，告别三处找日志） |
| **4** | **找一个待处理的家庭共享邀请** | **步 1**：点击左侧资产域「**家庭共享**」<br/>**步 2**：页面顶部「待处理家庭邀请」区块直接展示站内邀请卡片（或列表筛选“待接受邀请”），点击「查看/接受邀请」完成 | **2 步** | 否（单一家庭正门） |
| **5** | **查一条管理员操作审计记录** | **步 1**：点击左侧系统域「**记录中心**」<br/>**步 2**：默认首屏即为「**操作审计**」标签页，选择操作类型或输入操作人/资源 ID 筛选<br/>**步 3**：点击目标行查看完整审计属性与 `request_id` | **2～3 步** | 否（不再混淆“全部日志”与“操作记录”） |
