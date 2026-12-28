# 安装与交付

官方仓库：<https://github.com/t508708/icloud-mail>。当前版本为 **v0.3.0-rc.16**（预发布候选版），支持 GHCR 多架构镜像（`linux/amd64`、`linux/arm64`）、私人预发布镜像源、源码构建以及 Linux amd64 离线镜像包，完整演进记录见 [更新日志](CHANGELOG.md)。仓库仅包含 Web 控制面板、Go 核心网关、Sidecar 设备边车源码（含上游拉取校验脚本与纯源码独立编译脚本）与 Docker 编排定义，不含任何专有/第三方预编译二进制、真实账号、邮件、密钥、证书或服务器运行数据。许可限制与上游致谢见 [LICENSE](LICENSE) 与 [NOTICE.md](NOTICE.md)。

## 1. 标准镜像安装（GHCR / 私有镜像仓库）

要求 **Docker Engine、Docker Compose v2 和 Git**，建议至少 **2 核 CPU / 4 GB 内存**，PostgreSQL 17/18 为唯一数据库引擎，保持单应用实例运行。

```sh
git clone --depth 1 https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env

docker compose pull
docker compose up -d --wait
docker compose ps
curl -fsS http://127.0.0.1:8788/healthz
```

基础编排默认拉取 `ghcr.io/t508708/icloud-mail:latest` 与 `ghcr.io/t508708/icloud-mail-postgres:latest`。
- **私人预发布镜像接入**：若使用私有 GitHub/GHCR 仓库做内部预发布，先在宿主机使用具备 `read:packages` 权限的 PAT 执行 `docker login ghcr.io`，再在 `.env` 中通过 `ICLOUD_API_IMAGE` 与 `ICLOUD_API_POSTGRES_IMAGE` 指定私有仓库镜像标签即可拉取启动。
- **启用原生虚拟设备硬件证明边车（推荐）**：直接执行 `bash scripts/stage-and-build-sidecar.sh --fetch --build`（自动从官方公开上游拉取全部 7 个运行组件并完成逐字节 SHA-256 强校验，同时纯离线编译内置的**纯 Go 开源 NAC 引擎**——基于 Apache-2.0 `fenleon/open-madrid` 纯净室移植，零闭源 NAC 二进制依赖，内置 `--worker` 常驻进程池——随后在本地构建 `apple-device-sidecar:local`；若本机 `/opt/icloud-mail-vendor/sidecar` 已有离线资产可直接运行 `--build`；如需从上游开源仓库纯源码编译详见 [`sidecar/apple-device/build-upstream/README.md`](sidecar/apple-device/build-upstream/README.md)），在 `.env` 中配置 `ICLOUD_API_DEVICE_SIDECAR_TOKEN` 后使用叠加编排启动（`compose.sidecar.yaml` 默认仅启动原生 `device-sidecar`；历史 `remote_v3` 账号如需兼容旧 `anisette` 容器可通过 `--profile legacy-anisette` 按需开启，单挂公开 `dadoum/anisette-v3-server` 会因 Apple 返回 `-29003` 无法完成新设备原生登录初始化）：
- **可选真机 Mac NAC 硬件证明**：在自有真机 Mac 上通过 `OpenBubbles/Mac-Hardware-Info` 导出 `OABS` 硬件导出码，并以只读文件方式挂载进容器（例如 `./.local/nac/mac.oabs:/run/nac/mac.oabs:ro`，宿主机文件需让容器 uid `10002` 可读，如 `chown 10002:10002 && chmod 0600`），通过 `SIDECAR_NAC_OABS_FILE` / `SIDECAR_NAC_OABS_CODE_FILE` 启用（默认 `SIDECAR_NAC_MODE=pure`），避免把敏感数据明文写入环境变量暴露于 `docker inspect`。可用 `SIDECAR_NAC_OABS_ACCOUNT_KEY`（单个或逗号分隔账号 key）显式绑定进程级 OABS 归属账号；留空时默认自动绑定首个成功账号防串号，多账号共享需显式开启 `NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1` 或使用 `SIDECAR_NAC_HARDWARE_FILE` 硬件池。需客观注意：Apple 服务端校验真实 Mac 出厂硬件资格，且单台设备免费 iCloud 激活名额约 3 个上限，开源软件无法突破该硬件配额约束。

```sh
docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait
```

## 2. 源码构建安装

源码构建使用独立覆盖编排 `compose.build.yaml`，不改动默认镜像配置：

```sh
cp -n .env.example .env
chmod 600 .env
docker compose -f compose.yaml -f compose.build.yaml up -d --build --wait
curl -fsS http://127.0.0.1:8788/healthz
```

HTTP 默认监听 `127.0.0.1:8788`，只读 IMAPS 监听 `127.0.0.1:1993`。默认使用官方全球软件源（`docker.io` / `dl-cdn.alpinelinux.org` / `registry.npmjs.org` / `proxy.golang.org`）；中国大陆网络环境可在 `.env` 中按需设置 `DOCKER_HUB_MIRROR`、`ALPINE_MIRROR`、`NPM_REGISTRY`、`GOPROXY` 四个镜像加速参数后再执行构建。宝塔等单文件编排环境可运行 `bash scripts/render-baota-compose.sh` 生成合并后的 `compose.baota.yaml`（已被 `.gitignore` 忽略，不入版本控制）。

## 3. 首次登录与接入

首次空库启动会自动读取 `.env` 中的后台路径（`.env.example` 默认设为 `/admin/`；首次启动前留空 `ICLOUD_API_ADMIN_PATH` 才会自动生成随机管理路径），并生成管理员随机密码、OAuth Token、HKDF v2 主密钥环与 IMAPS 自签证书保存在 `icloud_api_keys` 卷：

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

默认管理员账号为 `admin`。云服务器建议通过 `ssh -N -L 127.0.0.1:8788:127.0.0.1:8788 USER@SERVER` 隧道访问，或按 [公网与 HTTPS 部署指南](docs/PUBLIC.md) 配置反向代理。

## 4. 数据备份与在线/命令行更新

数据库、`icloud_api_keys`、`installation_state`、`device_sidecar_data` 与 `icloud_api_mail_archive` 共同构成运行状态。升级前请先执行成组备份（保留 `.env` 与全部 Docker 数据卷，切勿执行 `down -v`）：

```sh
bash scripts/backup-local.sh
git pull --ff-only
docker compose pull
docker compose up -d --wait
```

若已叠加启用 `compose.sidecar.yaml`（边车镜像固定本地 `pull_policy: never`），请先重建本地边车镜像再使用双编排更新（或在 `.env` 中持久化 `COMPOSE_FILE=compose.yaml:compose.sidecar.yaml`），避免沿用旧边车或丢失 Sidecar / Anisette 配置：

```sh
bash scripts/stage-and-build-sidecar.sh --fetch --build
docker compose -f compose.yaml -f compose.sidecar.yaml pull
docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait
```

### 后台在线版本更新中心

管理后台内置系统版本更新面板（接口 `GET /{admin_path}/api/v1/system/version` 与 `PUT /{admin_path}/api/v1/system/version/config`）：
- **可配置远端源**：支持在后台设置并持久化自定义公网 HTTPS 更新地址（支持 GitHub / Gitea / Forgejo 仓库地址或私有预发布 JSON 清单 URL），未设置时自动使用默认官方仓库地址。
- **安全校验与热升级**：内置公网 IP 解析钉死防 SSRF、`SHA256SUMS` 摘要强校验；二进制部署支持在线原子替换与一键回滚，Docker 部署自动生成带目标镜像标签的 `docker compose up -d --pull always --no-deps icloud-api` 升级命令。

## 5. 离线打包与固定版本交付

无外网或需离线交付时，维护者可在干净标签上构建 `icloud-api:TAG` 与 `icloud-api-postgres:TAG` 后运行 `bash scripts/package-release.sh TAG`，生成源码归档、Linux amd64 离线镜像包与外部 `SHA256SUMS`：

```sh
sha256sum --ignore-missing -c SHA256SUMS
unzip icloud-mail-v0.3.0-rc.16-linux-amd64.zip
cd icloud-mail-v0.3.0-rc.16
cp -n .env.example .env
chmod 600 .env
docker load -i images/linux-amd64.tar.gz
docker compose -f compose.yaml -f compose.offline.yaml up -d --no-build --pull never --wait
```

## 发布记录

### v0.3.0-rc.16（2026-12-28 · 预发布候选版）

- **Apple 账号永久封禁全链路自净与前端止损去诱导**：封禁账号（`frozen_locked` / `APPLE_ACCOUNT_LOCKED`）在单事务内级联收敛原生/网页/账号/APS/商店/能力/自动登录/SLA 自愈/挑战/任务/排期全部 11 张状态表，启动自动自净存量封禁号，补齐全链路数据库写护栏与在途协程驱逐防复活，落实人工解封单调时间戳保护与共享收件精准归责；前端全页面统一呈现红危态「已封禁」并彻底移除一切登录/恢复/连通/自愈诱导入口。
- **Docker `web-builder` 多架构构建稳定性根治**：补全 `web/package-lock.json` 中全部 12 处 Linux `@rolldown/binding` 与 `lightningcss` 的 `"libc"` 元数据，并在 `Dockerfile` `npm ci` 层加入重试与 `rolldown` 启动即检，根治 Alpine/多架构构建偶发缺失原生绑定导致的失败。

### v0.3.0-rc.15（2026-12-28 · 预发布候选版）

- **三通道保活与自动创建未达标根治**：隔离待机原生号与自动创建工作号保活策略（待机原生号静默零风暴、工作号稳定维持 `apple_account + icloud_web` 双通道热态与主动续期）；重构 `keepAliveICloudWebSession` 为锁外网络 `Validate` + 固定锁序短锁原子 CAS，彻底消除假活 `icloud_web` 撞 `421` 死循环与连接检测误判（精准分流 `ShowGCBDTermsNotification` 条款、锁号与瞬时 DB 读错）。
- **`auto` 模式会话过期自愈闭环与精准诊断时间戳**：补齐 `auto` 回退链路中提交 `401`、`expireAutoSession` 及准备阶段降级回退三处漏唤醒后台自动重登断点；前端错误诊断补齐 `ApiError.occurredAt` 精确失败时间戳。
- **账号列表快捷筛选与零切页原地家庭组弹窗**：后端新增零 N+1 `alias_bucket` / `family_status` 组合筛选；前端上线 5 场景快捷预设、「隐藏 ≥740」一键开关、行内家庭直达按钮、批量入组与一体化原地弹窗 `AccountFamilyQuickDialog.vue`（含原地拉人、移出腾位、建组/入组/退组换组及原地 2FA 验证，通过 1440/1024/390 全视口零溢出验收）。

### v0.3.0-rc.14（2026-12-28 · 预发布候选版）

- **App Store 实时余额刷新与真实 DOM / DSID 防串号解析根治**：刷新套餐与刷新订阅报价时自动联动拉取 App Store 实时账户余额并原子回写落库；适配真实 `#apple-id-account` / `account-credit` DOM、隐藏子树剪枝与 Unicode CSS 空白剥离，并通过 DSID 优先跨账号守卫彻底避免误采与串号，零余额与非零余额均可精准同步。
- **家庭拉入子号 / 子号主动加入 HTTP 401 修复与全协议上游对齐**：修复家庭成员拉入、子号主动加入与家庭写操作链路的 HTTP `401` 故障；完成全栈协议漏洞自查并将默认虚拟设备指纹对齐至 macOS 15.3.2 规范，覆盖 GSA/Delegate/APS/HME/Mail/Store 全链路协议加固。
- **防封调度惊群拆除、孤儿状态清理与 PG 在线 DDL 防死锁（Rev 43）**：重构 `native_session_renewal` 离散抖动排程消除多账号续期共振，收敛 `device_registration` 6h 冷却退避并消除单错双记；完善删号清理、净化历史孤儿 `egress_breaker_states` 记录并打通防封审计落库；根治在线 DDL 升级表锁死锁风险并平滑升级 PostgreSQL Schema 至 **Rev 43**（`schema_runtime_guard_v1`）。

### v0.3.0-rc.13（2026-12-27 · 预发布候选版）

- **一键连接商店 `STORE_UPSTREAM_REJECTED` 协议根治与全态商店余额展示**：
  - 根治 Apple Commerce Shield 对 `/WebObjects/MZFinance.woa/wa/authenticate` 缺少末尾 `/` 的边缘拦截问题（覆盖默认入口、Bag 解析、状态恢复、礼品卡 Bag 与 30x 重定向全链路强制补 `/`）；彻底移除失效 `/auth/v1/native/fast/` 204 兼容路径；新增基于严格源站信号判定的纯边缘拦截重试（共享发送预算上限 4 次，2FA 阶段严禁重放 403/404/500/503，搭配只读 `readOnlyCookieJar` 杜绝毒化 Cookie Jar 与循环重定向保护）。
  - 全链路支持 App Store 登录与礼品卡预检/兑换后的**全态余额采集、加密落库与控制台清晰呈现**：无论有正余额或 0 余额（按多币种规范生成如 `$0.00` / `¥0.00` / `¥0`），均写入加密 `StoreFrameworkState` 并通过 `SaveAppleStoreFrameworkStateIfMatch` 数据库原子 CAS + 账号锁保护并发重登不覆写；单飞刷新后同步 `refreshLatestStoreSession` 并在 AppleID 失配/登出时彻底清零；前端 4 态（有余额 / 0 余额显式标注「无余额」/ 老会话「待同步」/ 断连清零）覆盖顶部标签、账单摘要、套餐卡片、商店详情弹窗与登录成功提示，并完成 390px/1024px 响应式零溢出验收。
- **弹性无封顶高并发与 Apple 生态和谐架构（外紧内松、零封号风险与零读/写风暴）**：
  - 落地 Little's Law / AIMD 自适应并发与邮箱池智能打散选号（`pool_account_picker.go` + 复合部分索引消除假空池与大并发选号扫表），补齐 `active_receiver` 零空转三态（待机 / IDLE 实时推送 / 按需收信）、事件驱动按需预热与无惊群自适应限流；引入按代理出口平滑的 IMAP 冷连节拍器（`egress_pacer.go`）与连接池 LRU 复用，无论外部并发多高均只靠长连接 IDLE 推送与极低频稳态交互对接 Apple。
- **高并发真实任务全栈缺陷根治与稳定性加固**：
  - 根治真实取件高峰暴露的 IMAP 读超时自愈、IDLE 断线退避自愈、HTTP 冷连预算与预热接线、新增主号 Onboard 与 APS 审批链路缺陷、以及关服 `Close()` 期间 `enterLifecycleContext` 生命周期锁防自锁死锁；同步更新 [docs/openapi.yaml](docs/openapi.yaml) 与内置 `/docs/` 文档。

### v0.3.0-rc.12（2026-12-27 · 预发布候选版）

- **10x～50x 规模 PostgreSQL 扩展性根治与 HOT `fillfactor` 治理**：消除邮箱池、仪表盘、别名分页、账号列表、健康信号与收件箱检索中的 N×M 关联子查询与读放大热点；修复跨表 `OR` 导致 `pg_trgm` GIN 索引失效问题并统一 `COALESCE(last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'` 部分索引谓词；新增 18 条 `CONCURRENTLY` 精准覆盖/部分索引（含 `/self-check` 专用 `account_jobs_recent_obs_idx`）并下线 9 条冗余旧索引，落地 `account_runtime_leases`/`account_jobs`/`pool_leases`/`pool_members` 幂等免锁 `fillfactor` 治理与全量清理任务分批有界化。
- **远端协议与防封 Issues 修复（#112、#113）**：修复 iOS≥26 展示版本误降版、CN 登录修复 `widgetOrigin` 硬编码与 setup 相对 `Location` 死代码；将 Anisette 首次 provisioning 纳入 `ReprovisionDailyLimit` 频控、审计与保存失败退避，落库后遇取头 502 立即止损防切服覆盖新身份，并补齐 `saveFailStates` 带节流间隔的过期回收。
- **全仓 21 组依赖升级、CVE 清零与 Vite 8 零告警构建**：升级主仓与 `sap-helper` Go 依赖、GitHub Actions 及前端至 Vite 8（0 warnings，99/99 前端测试通过），双 Go 模块 `govulncheck` 零已知漏洞。

### v0.3.0-rc.11（2026-12-26 · 预发布候选版）

- **运行期零空转 PostgreSQL 治理、HOT 写放大根治与全控制台 SLA 提速**：清理 5 个伤 HOT/冗余索引并落地启动热表统计自检与按需 `ANALYZE`，生产实测 `account_runtime_leases` HOT 更新率由 `0.35%` 跃升至 `100.00%`、`apple_aps_devices` HOT 率 `100.00%`、`pool_members` 与 `apple_family_snapshots` 稳态零扫表/零无效覆盖写；全面重构 `autocreate` / `webhook` / 邮箱池维护 / 后台任务循环为事件驱动零空转调度并自动清理停用账号僵尸非心跳任务；将管理台聚合统计与 SLA 计算下推 PostgreSQL，消除仪表盘、审计日志与账号列表热路径卡顿，并强化前端超时分层、SWR 去重与详情页交互体验。
- **Apple 原生协议、Sidecar 原子发布与收件/认证全栈修复**：新增 `apple_aps_devices.rotation_reregister_pending` 持久化状态与设备操作许可原子协同，根治 APS 证书强续期竞态、解绑后误重注册与保活报错覆写；强化 Sidecar `force_renew` / `restore_snapshot` 目录 `fsync` 故障自动隔离机制；修复 Store 204/2FA 重签、首次 `DiscoverPhones` 201 空 `Continuation` 冷却与 `!hasLiveGSA` 且无受信设备时残留旧 SMS 挑战问题；修复 GSA 密码/凭据错误真实透传、原生 Delegate `MOBILEME_STATUS_1` / 未激活 / 分区错诊断与自动同意条款及分区自愈；修复 Apple 尾置 `X-ICLOUD-HME` 头丢失、IMAP 503 抢占分流与人工通道优先解阻，并根治此前批量加固引入的 18 项真实业务误拦截故障。
- **主号与子号批量新增/批量删除闭环**：新增管理端与前端中英双语主号/子号批量创建与批量删除能力，集成 RBAC 权限门禁、受控并发、代理地理探测复用与防封护栏，同步更新 [docs/openapi.yaml](docs/openapi.yaml)。

### v0.3.0-rc.10（2026-12-25 · 预发布候选版）

- **全仓顶级工程打磨与 87 条 Issues 全面根治（非测试代码净减 8,300+ 行，全链路 10x~100x 性能重构与 Native-First 原生设备化）**：清零跨租户 Intent 隔离、长轮询准入前移防意图/租约泄漏、永久封号 `NULL` 语义、独立代理与 NAC fail-closed、急停联断 APS/IMAP、`mailboxCoreWriteSQL` 词法分词、`SAPSignerPool` 冷启动模式隔离、`.so` SHA-256 强校验与前端切号竞态等深水区漏洞；落地连接池与 TLS 会话复用、16 分片 64MB EML 预览 LRU、`singleflight` 健康聚合、Seqlock SSE 鉴权、收件箱 `EXISTS` 短路与可选 `pg_trgm` 索引、`nac-signer --worker` 常驻进程池及前端单实例 `MutationObserver` / O(1) i18n / 滚动期折射剥离；新建虚拟设备统一 v3 / `sidecar_adi` / macOS 15.x，`compose.sidecar.yaml` 将旧 `anisette` 移入 `legacy-anisette` profile；同步根治 `#4`～`#90` 全部有效安全与稳定性 Issues。
- **全仓本地限流、出口熔断与风控冷却机制统一根治（消除 `503 EGRESS_CIRCUIT_OPEN` 共享代理连坐与误冻/误拦）**：彻底移除 `EgressBreaker` 单号锁号一步连坐共享代理出口（`risk_lock_cascade`）的错误逻辑，仅隔离该异常账号自身，并在启动恢复阶段自动清洗所有共享出口遗留的 `risk_lock_cascade` 脏熔断记录与历史 `frozen_unsupported_device` 误冻记录；重构手动交互旁路机制（独立 `manualBypass`/`acctBypass` 不抢占后台半开探针、不受 1024 槽位上限阻断、手动打通仅清理非风控网络/单号冷却并严格保留共享限频且带序号持久化），消除 `guardEgress` 中间 429 污染成功态（移除 `replaceOnNil`）与 17ms 双重风控记账，停止将 `409 UNSUPPORTED_DEVICE` 误冻结 72 小时并豁免手动高敏节流。
- **手动交互边界隔离、后台自动登录路由分桶、家庭组 SQL 崩溃修复与精确错误透出**：管理端中间件精准对写请求与 `?refresh=1/true` 注入手动豁免（普通只读 `GET` 不误标），全部异步/批量执行器入口统一 `WithoutManualEgress` 剥离防止批任务穿透防线；将后台自动登录 429 冷却由全局单锁重构为按代理出口 `routeKey` 隔离并在抢占并发槽前等待，手动按需登录通过 `BypassBackoff` 穿透历史退避且保留失败计数；重写 `store.ListFamilyGroupAccountIDs` 查询真实 `members_json` 列彻底消除 `SQLSTATE 42703` 并强制 SHA-256 脱敏 `family:<hex16>` 指纹；打通单号手动同步穿透自身自愈隔离（保护共享收件器所有者且成功后自动恢复）；全量防封/熔断/冷却响应补齐 `Retry-After` 头、结构化原因与剩余秒数，前端优先展示后端精确中文提示。

### v0.3.0-rc.9（2026-12-25 · 预发布候选版）

- **彻底根治高频 Apple HTTP 429 限流与后台 13~15 分钟自动重登风暴**：在 `applenative.ICloudMailSetupClient` 与 `applefamily` 全链路切为每跳现取新鲜一次性 `X-Apple-I-MD` OTP，消除静态复用、写后 303 双写与日志邮箱泄露，已有合法 `@icloud.com` 跳过冗余探测并封顶候选探测至 3 个；解耦原生登录落盘与首邮自动开通，可降级错保留已认证原生会话并双写透传 `mailbox_bootstrap_warning`（防误切 `ReceiveModeNative` 且不吞不可降级错）；修复 `store.SaveAccountAutoLoginState` 原子清零已满足 `demanded_at` 与 `hmesync` 休眠判定，停掉 Native-First 及静默 `on_demand` 13m/15m 自动重登永动机；移除只读转发查询与原生健康态无条件唤醒双 Web 通道消除 `-900007` 碰撞；全 HTTP 429 出口补齐 `Retry-After` 并清晰区分本地冷却与 Apple 限流。

### v0.3.0-rc.8（2026-12-25 · 预发布候选版）

- **修复全局默认代理与单账号独立代理下新账号接入必报 `DEVICE_SIDECAR_NODE_UNKNOWN` / 502 的根因**：在 `applenative.DeviceSidecarPool` 新增 `HasSingleDefaultNode()`，修正 `selectedSidecar` 将代理指纹哈希 `egress:<64-hex>` 直接当成 Sidecar 节点名查询的问题；单节点 `"default"` 且未配置显式 `DeviceSidecarEgressGroups` 路由表时自动回退 `"default"` 并按请求强制透传 `proxy_url` / `upstream_proxy_url` / `require_proxy: true`，混合多节点或显式路由表场景下未映射代理仍严格 fail-closed 拒接；同步在 `writeAPSError` 补齐 `503 DEVICE_SIDECAR_NODE_UNKNOWN` 与 `400 DEVICE_SIDECAR_PROXY_REQUIRED` 精确错误映射并新增 13 组回归单测。

### v0.3.0-rc.7（2026-12-25 · 预发布候选版）

- **修复已激活 iCloud+ 账号无真机 NAC 时误报 `invalid_mac_identity / 3005`**：对标准开源部署下无证明 `3005`（`HasNAC=false` 且非 OABS 配置错）进行精准降权，避免吞噬 `NOT_ACTIVATED` / `MOBILEME_STATUS_1` / `STATUS_3001` 等真实状态；恢复 2FA 回调阶段用户所选区域（`global`/`cn`）并统一 `LoginDelegates` 全系列与 `PrepareNativeAccountTerms` 的非终态跨区重试与重定向逻辑；打通无证明 `3005` 场景下的 `BridgeAcceptTermsPre2FA` 网页条款确认与单次受保护的首枚 `@icloud.com` 邮箱补建兜底，严格保留 OABS 配置错与有证明 `3005` 的硬件诊断定位。
- **修复 Store 一键连接自动 2FA、历史 `remote_v3` 升级死锁与 Sidecar 代理围栏阻断 `5223`**：Store 统一 UA 回调至 `Configurator/2.18` 并自动清除陈旧 `Configurator/2.21` / `auth.itunes.apple.com` 路由缓存，恢复本机自动 2FA 闭环并增加脱敏回落日志；解除历史 `remote_v3` 账号在旧 Anisette 下线后无法平滑迁移至 `sidecar_adi` 的死锁，在 `StartDeviceOnboard` 建号前前置拦截并升级 `503 ANISETTE_NOT_CONFIGURED` 排障指引；重构 `sidecar/apple-device/fence.c`、`store_http.py` 与 `server.py`，将代理账号下 Apple 官方 APNs TCP `5223`（`17.0.0.0/8`、`::ffff:17.0.0.0/104`、`2620:149::/32`、`2403:300::/32`）通过本地回环 HTTP `CONNECT` 代理桥透明隧道转发（支持单跳及链式代理、零公网直连泄露、fail-closed），解决添号报 `502 DEVICE_SIDECAR_FAILED` 的缺陷，同时在 `worker_provision.py` 非零退出时脱敏提取错误详情。

### v0.3.0-rc.6（2026-12-24 · 预发布候选版）

- **纯 Go 开源 NAC 引擎、OABS 账号隔离与原生登录/条款协议修复**：基于 Apache-2.0 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid) 纯净室移植内置纯 Go `nac-signer`（默认 `SIDECAR_NAC_MODE=pure`，零闭源 NAC 二进制依赖），接入 `scripts/stage-and-build-sidecar.sh --fetch --build` 一键离线编译与 OABS 只读挂载/单号绑定隔离；修复 `apple_native_nac_platform_uuid_mismatch` 假告警与 Apple `3005` / `invalid_mac_identity` 诊断提示，完善原生未激活态识别与跨 Host 条款 Cookie 合并保护。
- **全局默认兜底出口代理**：支持通过管理后台安全页热配置（`GET/PUT /system/antiban/default-proxy`、`POST /system/antiban/default-proxy/test`）或环境变量 `ICLOUD_API_DEFAULT_PROXY_URL` / `ICLOUD_API_DEFAULT_UPSTREAM_PROXY_URL` 统一托管未配独立代理账号的出站流量，单账号独立代理始终优先，支持两跳链式转发与一键连通/五维出口体检。
- **Liquid Glass 2026 视觉升级与真正的桌面百分比缩放**：升级低眩光双主题背景与三档玻璃护眼层次（浅色雾透通透度再调优），新增登录/登出双向棱镜转场与专属品牌 SVG / Favicon；将原界面密度重做为直观的 5 档百分比缩放（`自动 / 65% / 75% / 85% / 100%`，1K 屏默认 `75%`、2K+ 屏默认 `85%`，彻底告别浏览器 `Ctrl+滚轮`，并兼容迁移旧缓存）。
- **文档与发布规范同步**：全面重写中英双语 `README.md` / `README.en.md`（渐进式部署结构与清晰能力导航），同步更新 `CHANGELOG.md`、`docs/REFERENCE.md`、`docs/openapi.yaml` 与内置 `/docs/` 页面。

### v0.3.0-rc.5（2026-12-23 · 预发布候选版）

- **Sidecar 上游一键拉取校验与纯上游源码独立编译套件**：新增 `scripts/fetch-sidecar-assets.sh`、`sap-helper/cmd/fetch-assets` 与 `scripts/stage-and-build-sidecar.sh --fetch --build`，无需在公开仓库打包任何专有或第三方大二进制，即可一行命令从官方上游拉取并 SHA-256 强校验全部 7 个运行组件、在本地构建 `apple-device-sidecar:local`；同步附带 `sidecar/apple-device/build-upstream/`（OpenBubbles Linux + Unicorn 2.1.4 全源码编译 Dockerfile/脚本），打通 `--custom-openbubbles-so` / `--custom-unicorn-so` 替换自编译库，并修复 `compose.sidecar.yaml` 保留镜像内置 `SIDECAR_LIBRARY_SHA256` 与 `--from-base-image` 同步编译 `nac-signer`。
- **单挂 Anisette 502 根因诊断与 Compose 编排修复**：识别 Apple `midFinishProvisioning` 返回 `-29003`（`environment mismatch`）并透传明确错误码 `ANISETTE_ENV_MISMATCH`、日志分类 `anisette_env_mismatch` 与排障指引；将 `compose.sidecar.yaml` 中 `anisette` 的 `pull_policy` 修复为 `if_not_present`；修复 Sidecar 镜像内 `/usr/share/licenses/icloud-mail/sidecar` 目录权限与 `.local/` 回退构建缺陷，并在 CI 增加归档二进制卫生拦截。

### v0.3.0-rc.4（2026-12-23 · 预发布候选版）

- 落地多层稳定性与独立虚拟设备自动生成、两跳链式代理与五维出口体检、Safari TLS 仿生与一键 `stdlib` 回退、Sidecar 网络围栏与持久化级联熔断、一键全局急停；修复家庭组退出/移出、入组共享存储确认、跨区分区误杀及 HME 原生转发 421 自动换新自愈，手动创建完全豁免预热与本地 429 冷却限制。
- 打通启用主号自动入池与全站邮箱池/意图/计费/运维统计口径统一，完成液态玻璃 60fps 渲染优化与密钥轮换向导第 4 步弹窗溢出修复。
- 接入中英双语官方 QQ 群与 Telegram 交流群入口并彻底移除第三方推广；统一全版本 `MIT-style + No Anthropic / No Claude` v1.1 限制许可声明，补齐 `SECURITY.md`、`CONTRIBUTING.md`、GitHub Issue/PR 模板、CI 自动检查与全球默认镜像源配置。

### v0.3.0-rc.1（2026-12-19 · 预发布候选版）

- 架构升级为**纯 PostgreSQL 32 分片高性能引擎**（统一迁移账本第 35 步、`LISTEN/NOTIFY` 热缓存、归档 Group-Commit）与 **Device-First 原生虚拟设备优先运行时**（`apple-device-sidecar` ADI/FairPlay SAP/NAC 硬件证明集群、一号一虚拟 Mac 自动引导、APS 秒批二次验证与停用号按原生登录态智能保持在线分流）。
- 打通 **Apple 家庭组 iCloud+ 全链路闭环**（78 国 Persona 路由、礼品卡充值、iCloud+ 开通与存储共享、主子号折叠树状列表与前置角色/地区徽标、账号池拉入子号、HME 原生转发目标切换、Store/Web 冷备按需待命与自动自愈）。
- 新增**后台可配置远端源的在线系统版本更新中心**，全面升级 **Liquid Glass v2.0 斯涅尔物理折射双缓冲零闪烁双语管理台**，全仓清理测试套件、基准脚本与开发编译残留。详见 [更新日志](CHANGELOG.md)。

### v0.2.13（2026-11-22）

- [正式 Release](https://github.com/t508708/icloud-mail/releases/tag/v0.2.13)：新增隐藏邮箱最近 5 封邮件查看页（`/inbox`）、全表快捷抽屉、免登录只读分享页（`/inbox/view`）与运行概览看板（`/dashboard`）；升级多项目共用邮箱过滤规则、`icp_` 独立项目取码令牌与独立限流桶；修复目录导入历史邮箱误入池与代理防 DNS 泄露。
