# 虚拟 Apple 设备生命周期状态机与双通道协议规范

- **文档状态**：正式架构契约（`v0.3.0-rc.1` 现行生产基线，覆盖 1 号 1 虚拟设备自动引导、NAC 硬件证明池、按需 Store 与停用账号原生分流）
- **适用范围**：`internal/applenative`、`internal/applefamily`、`internal/apple`、`internal/hmesync`、`internal/httpserver`
- **关联文档**：[APPLE-ACCOUNT-RENEWAL.md](APPLE-ACCOUNT-RENEWAL.md)、[FRONTEND-IA-AND-GLOSSARY.md](FRONTEND-IA-AND-GLOSSARY.md)

---

## 1. 设计目标与核心不变量

本项目为每个托管 iCloud 主账号维护一台**持久虚拟 Apple 设备（Persistent Virtual Mac）**，替代临时无状态脚本登录，使上游风控看到的始终是同一台硬件指纹稳定、网络出口固定、语言时区自洽的受信任 Mac 设备。

全局强制遵守以下五条不变量：

1. **单主号单活跃设备代次（Single Active Generation）**：任一时刻单个 `account_id` 最多只有一条 `status = 'active'` 的 `device_generations` 记录；禁止在后台异常或会话过期时静默重置 `IdentifierB64`、`SerialNumber` 或硬件预设。
2. **会话失效不吊销设备身份（Session Expiry ≠ Device Revocation）**：MME 委托令牌或 Account Web 根会话的 ~8 小时生命周期到期属于常规票据轮换，严禁清除 Sidecar ADI 材料或 APS 设备凭证。
3. **跨通道单一设备画像（Cross-Channel Unified Persona）**：同一主账号下的原生通道（GSA / MME / CloudKit）与 Web 通道（`apple_account` / `icloud_web`）必须派生自同一份设备档案与区域路由，禁止出现原生报 `Mac16,1 (macOS 15.x, Asia/Shanghai)` 而 Web 报 `Intel Mac OS X 10_15_7 (UTC)` 的指纹割裂。
4. **到期前主动静默换票（Proactive Pre-Expiry Renewal）**：针对上游实测观察到的约 8 小时根会话周期，在 `6h30m ~ 7h00m` 确定性抖动窗口内，凭已保存登录凭据配合持久化的 GSA 信任 Cookie（免二次挑战）或本机虚拟设备 6 位安全码主动完成换票，消除周期性 `401` 断连窗（本机出码省去人工输入，但不承诺抑制 Apple 向账号下其他受信任设备发送系统通知）。
5. **双通道互为热备（Dual-Channel Hot-Standby）**：HME 核心读写路径以原生 MME 通道为主、Web 通道为按需热备；当主通道遭遇显式认证失效且原地自愈未果时，编排层自动唤醒备用通道无感接管，不向业务调用方暴露瞬态断连。

---

## 2. 第一层：持久虚拟设备身份层（Device Identity Layer）

### 2.1 存储实体与密码学绑定

| 存储位置 | 关键字段 | 职责与安全边界 |
| :--- | :--- | :--- |
| `device_generations` | `account_id`, `generation_no`, `device_id_hash`, `encrypted_bundle`, `status`, `activated_at` | 权威设备代次账本；`encrypted_bundle` 以 AAD 绑定 `(account_id, generation_no, login_id)` 冻结完整硬件身份快照。 |
| `apple_native_devices` | `account_id`, `device_id_hash`, `device_ciphertext`, `provisioned`, `has_aps_credential` | 运行态设备密文（`NativeDeviceSecrets`：16 字节 `IdentifierB64`、`SerialNumber`、`DevicePresetID`、`HardwareProfile`、`APSTokenB64`）；所有更新经 `CompareAndSwap` 校验 `MailboxConfigVersion` 与代理版本。 |
| Sidecar ADI 存储 | 16 字节设备标识索引的 `.adi` 路由状态 | 托管本机 OTP / Machine ID 与 Circle KVS 密钥材料；设备代次吊销时显式调用 `DeleteProfile` 销毁。 |
| `apple_aps_devices` | `account_id`, `enabled`, `device_registered`, `cert_not_after`, `ciphertext` | 托管 APS 客户端证书、私钥与 32 字节 `PushTokenHex`；用于云端受信任设备列表可见性、二次认证推送接收与 Circle 同步。 |

### 2.2 跨通道统一 `DevicePersona` 派生规范

由 `applenative.ResolveDevicePersona` 与 `apple.AccountPersona` 共同约束，按以下优先级确定性派生跨通道请求特征：

1. **硬件与系统版本（`HardwareProfile`）**：
   - 新入驻设备默认采用 `mbp_m4_2024`（`Mac16,1` / `macOS 15.2` / `24C101`）或管理员选定的 M3/M4 预设；存量无预设设备保留 `legacy_mbp_2018`（`MacBookPro15,1` / `macOS 13.1`），永不静默跳变。
   - **Native 通道**：`X-Mme-Client-Info: <ModelIdentifier> <Mac OS X;OSVersion;OSBuild> <com.apple.akd/1.0>`，`User-Agent` 使用预设对应的 `AKDUserAgent` / `HelperUserAgent` / `SetupUserAgent`。
   - **Web 通道（`apple_account` / `icloud_web`）**：从同一 `HardwareProfile.OSVersion` 派生现代 Safari 桌面 `User-Agent`（例如 `Mozilla/5.0 (Macintosh; Intel Mac OS X 15_2) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.2 Safari/605.1.15`），替代硬编码旧版 `10_15_7`。
2. **区域、分区、语言与时区（`ServiceRoute`）**：
   - 依据持久层区域记录（优先级：`account_auto_login_configs.region` → `apple_web_sessions.region` → `apple_account_sessions.region`；若持久层均无区域则保留语言/时区为空并按当前请求的 `Region` 动态补齐）：
     - `cn`（云上贵州）：`Region=CN`, `Partition=1`, `Language=zh-CN,zh;q=0.9`, `Locale=zh_CN`, `Timezone=Asia/Shanghai`；
     - `global`（国际区）：`Region=US`, `Partition=0`, `Language=en-US,en;q=0.9`, `Locale=en_US`, `Timezone=UTC`（若上下文或设备路由已显式预设 `AccountPersona` 则优先保留）。
   - Native 与 Web 请求同步注入一致的 `Accept-Language`、`X-Apple-I-TimeZone` 与 `X-Apple-I-FD-Client-Info`（Web 端序列化同一 `Timezone` 与浏览器 `UserAgent`）。

---

## 3. 第二层：双通道会话生命周期状态机（Unified Session State Machine）

### 3.1 设备代次状态机（Device Generation Lifecycle）

概念生命周期阶段与数据库 `device_generations.status` 实际枚举（`candidate / active / retired / recovery_required`）映射如下：
- **未建档（概念 `unprovisioned`）**：尚无 `device_generations` 记录。
- **`candidate`（待激活代次）**：已完成 Sidecar ADI 初始化，待首次 GSA 登录验证通过后提升激活。
- **`active`（唯一活跃代次）**：与 `apple_native_devices.device_id_hash` 严格一致；允许签发与续期原生/Web 会话。
- **`recovery_required` / `retired`（需恢复 / 已退役）**：需要修复认证或由管理员显式轮换/登录主体变更后封存退役；退役代次永不复活，新代次递增 `generation_no`。

### 3.2 双通道会话生命周期状态图

```mermaid
stateDiagram-v2
    [*] --> bootstrapping: 账号启用且完成设备入驻
    bootstrapping --> online: 首次 GSA / Web 认证成功\n写入 AuthenticatedAt
    bootstrapping --> action_required: 凭据缺失 / 需人工首次 2FA

    online --> renewing_proactive: 账龄达 6h30m + Jitter(0..30m)\n或距 ExpiresAt <= 2m
    online --> healing: 上游突发 401 / RefreshRejected\n立即唤醒恢复协程

    renewing_proactive --> online: SRP+GSACookies 免二次挑战换票成功\n或本机 2FA 静默重登成功\n刷新 AuthenticatedAt
    renewing_proactive --> healing: 预续期遇挑战异常或瞬态网络错误

    healing --> online: 原地重登自愈成功\n(WithNativeSessionRecovery / RunAutomaticLogin)
    healing --> degraded_fallback: 主通道处于退避窗\n备用通道按需拉起并接管业务
    healing --> action_required: 密码错误 / 账号锁定 / 非受信二次验证

    degraded_fallback --> online: 退避到期后主通道后台自愈成功
    degraded_fallback --> action_required: 双通道均不可恢复且需人工介入

    action_required --> bootstrapping: 管理员更新凭据或完成设备验证
    online --> paused: 账号停用且无有效原生登录态（释放租约与 APS）
    online --> disabled_native_only: 账号停用但已完成原生登录（仅保留设备在线与 2FA 审批）
    paused --> bootstrapping: 账号重新启用
    disabled_native_only --> online: 账号重新启用（无缝恢复全业务能力）
```

### 3.3 状态转换与门禁契约表

| 当前状态 | 触发事件 | 守护条件（Guard） | 执行动作与通道协同 | 数据库状态映射 |
| :--- | :--- | :--- | :--- | :--- |
| `online` | 会话账龄 `now - AuthenticatedAt >= 6h30m + Jitter(account_id)` | 账号已启用 `auto_login` 且具备无打扰续期条件（原生：已存密码 + `GSACookies`/本地设备码源；Web：`trusted_device_local` 就绪且非退避） | 进入 `renewing_proactive`：在持有 `WithCodePermit` 与出口熔断守卫下提前执行静默换票，推进加密会话载荷内的 `AuthenticatedAt` | `apple_native_sessions` / `apple_web_sessions` / `apple_account_sessions` 的 `session_ciphertext` 原地 CAS 更新 |
| `online` | Web 保活 `keepAliveAccountSession` 收到 `401` | `RefreshRejected == true` | 落库写入加密会话检查点并**立即调用 `NotifyAutomaticLogin(accountID)`** 唤醒事件循环（不等被动轮询） | `apple_account_sessions` 加密载荷持久化拒绝检查点并触发恢复协程 |
| `online` | 原生 HME 幂等读写收到 `401`（`ErrNativeSessionExpired`） | 操作属于幂等可重放集合（`List` / `GetByID` / `UpdateStatus` / `Delete`） | 进入 `healing`：经 `WithNativeSessionRecovery` 原地调用 `recoverNativeSession` 刷新 MME 令牌并自动重放一次原操作 | 成功后更新 `session_ciphertext`；重放无感返回业务结果 |
| `healing` | 原生通道自愈失败或处于 1 分钟冷却窗 | 业务请求进入 `ensureHMEOperation` / `nativeHMEForOperation` | 进入 `degraded_fallback`：**无论备用 Web 当前是否处于热态**，穿透触发 `requestHMEConnection` 按需唤醒 Web 通道接管；若备用通道不可接管则映射 `APPLE_SESSION_EXPIRED`（HTTP 409） | 内存标记 `nativeHMEUnavailable` 短暂冷却，Web 会话升至 `authenticated` |
| `online` / `healing` | Runtime 后台周期巡检（`RuntimeJobNativeRenewal`） | 账号存在 `apple_native_sessions` 记录且启用 `auto_login`（**不强制要求 `aps.Enabled`**） | 即使未开启 APS 长连接，Runtime 仍为账号续租并调度 `MaintainNativeSession`；APS 心跳与证书轮换仅在 `aps.Enabled` 时独立调度 | `account_runtime_leases` 正常持有租约；无 APS 账号不再掉出续期队列 |
| 任意活跃态 | GSA 返回非受信二次验证、密码失效或上游明确锁号 | `!retryable` 认证错误 | 转入 `action_required`，记录明确错误码并停止高频重试，等待人工修复 | `status='action_required'` 或 `auto_login.backoff_until` 指数退避 |
| `online` | 管理员停用账号（`enabled=false`） | 存在有效 `apple_native_sessions`（原生已登录成功） | 转入 `disabled_native_only`：停止 Web 保活、目录同步、自动创建与故障告警，仅维持轻量原生设备在线、APS 与 6 位码能力；未登录原生设备的停用号直接转 `paused` 释放租约 | 仅已原生登录停用号保留运行租约；未登录停用号零租约、零报错 |

### 3.4 确定性预续期抖动公式

为避免多账号在同一时刻集中向 Apple GSA / IDMS 发起换票请求造成出口脉冲，每个账号的主动预续期阈值按 `account_id` 确定性散列计算（进程重启后保持稳定）：

- **基础预续期账龄（`ProactiveSessionMaxAgeBase`）**：`6h30m`（`390` 分钟）
- **确定性抖动跨度（`ProactiveSessionJitterSpan`）**：`0 ~ 30m`（例如 `time.Duration((uint64(accountID) * 2654435761) % 1800) * time.Second`）
- **最终触发窗口**：`[6h30m, 7h00m)`，在距离实测观察到的约 8 小时根会话周期上限尚有 `60 ~ 90` 分钟余量时完成无感换票。
- **反打扰铁律**：对于 `CodeSource != trusted_device_local`（例如依赖外部人工短信/Webhook）的 Web 会话，严禁在未过期前主动触发会消耗人工验证码的重登；仅对本地虚拟设备无感出码或原生已存密码 + GSA Cookie 免二次挑战/本地码路径启用主动预续期。

---

## 4. 第三层：核心业务能力路由与热备矩阵（Capability Routing Matrix）

| 序号 | 业务能力域 | 主通道（Primary） | 热备/回退通道（Fallback） | 401 原地自愈与重放策略 |
| :--- | :--- | :--- | :--- | :--- |
| 1 | **主账号认证与根票据续期** | Native GSA SRP (`applenative.GSAClient`) | Apple IDMS Web SRP (`apple_account` / `icloud_web`) | 优先复用 `GSACookies` 免挑战换发 PET + MME Delegate；需二次验证时走本地虚拟设备安全码。 |
| 2 | **二次验证（2FA 出码与审批）** | 本地虚拟设备 Sidecar ADI (`GenerateTrustedDeviceCode`) + APS 登录推送解析 | 协调器外部 `CodeProvider` / 管理员手动验证码 | `WithCodePermit` 全局串行化同账号出码，`reserveCode` 防同代次默认 90 秒窗口重复提交。 |
| 3 | **HME 别名目录全量同步** | Native MME HME (`NativeHMEList` / `GetByID`) | Web `p*-mailws` / `account` HME List | 主通道经 `WithNativeSessionRecovery` 自愈重放 1 次；仍认证失败则唤醒 Web 热备拉取目录。 |
| 4 | **HME 别名写操作**（生成/启停/备注/转发/删除） | Native MME HME (`Generate` / `Create` / `Reserve` / `UpdateStatus` / `Delete`) | Web HME 对应写接口 | 幂等操作（`UpdateStatus` / `Delete`）纳入 `WithNativeSessionRecovery` 自愈重放 1 次；消耗创建配额的非幂等操作（`Generate` / `Create` / `Reserve`）禁止底层盲目重放，交上层 `HMECreationIntent` 与 `ensureHMEOperation` 热备切换。 |
| 5 | **家庭共享编排**（成员查询/邀请/移除） | Native GSA Family + GrandSlam (`TokenFamily`) | 无 Web 等价端（强原生能力） | `EnsureNativeSession` 保障 MME 与 `TokenFamily` 委托票据有效；写操作前校验云端受信任设备可见性。 |
| 6 | **App Store 区域、礼品卡充值与 iCloud+ 购买** | Native Store Bag / Mescal SAP / 按需 `store_session` | 无 Web 等价端（强原生能力） | **按需触发**：仅在主号执行礼品卡兑换、开通/管理 iCloud+ 或相关家庭写操作时建立与续签；日常保活与家庭子号完全脱钩 Store 探测。 |
| 7 | **iCloud+ 容量与订阅状态** | Native CloudKit / MME Quota (`icloud_plus.go`) | Web `setup.icloud.com` 概览信息 | 经 `WithNativeSessionRecovery` 自动刷新过期 MME 令牌后重放读取。 |
| 8 | **邮件实时收信与池化投递** | IMAP / JMAP 独立凭据收信通道 + 本地活跃窗口观察器 | 账号凭据修正后自动重连 | 与 Web/MME 8 小时会话解耦；仅在应用专用密码吊销时标记 `mail_receiver = action_required`。 |

---

## 5. 第四层：虚拟设备保真度量化评分模型（0–100 分 · 架构演进规范）

> 说明：本节定义统一保真度评分标准与分级门禁模型，当前六层基础证据已由 `applefamily.GetLocalDeviceStatus` 与 `httpserver.adminAccountDeviceDoctor` 暴露，数值评分聚合与 Tier 调度限额将在后续演进波次接入运行时调度器。

| 证据层 | 权重 | 满分条件（Verified） | 部分得分（Warning / Ready） | 0 分条件 |
| :--- | :---: | :--- | :--- | :--- |
| **L1 持久硬件身份与代次冻结** | **20 分** | `device_generations` 处于 `active` 且与 `apple_native_devices.device_id_hash`、预设硬件画像完全一致（20 分） | 仅有旧版 `apple_native_devices` 待迁移代次（10 分） | 未绑定设备或密文校验失败 |
| **L2 Sidecar ADI 与 APS 凭证** | **20 分** | Sidecar ADI `Provisioned=true` 且 APS 客户端证书有效未过期、32 字节 PushToken 对齐（20 分） | ADI 已就绪但 APS 未启用或证书待轮换（12 分） | ADI 未初始化 |
| **L3 云端受信任设备序列号可见** | **15 分** | Apple 账号设备列表中完整 `SerialNumber` 精确匹配可见（15 分） | APS 已注册待首次设备列表快照核验（8 分） | 序列号不匹配或被云端移除 |
| **L4 本机无感 2FA 可信实证** | **20 分** | `LocalCodeEligible=true` 且 `LastTrusted2FASuccessAt != nil` 已有真实出码/审批成功记录（20 分） | `LocalCodeEligible=true` 待首次实战出码留证（15 分） | 依赖人工外部短信验证码 |
| **L5 跨通道 Persona 与出口一致性** | **15 分** | Native 与 Web 共享同一 `DevicePersona`（语言/时区/macOS 代际一致）且独立代理健康无冲突（15 分） | 使用全局直连出口但跨通道 Persona 一致（12 分） | 独立代理开启但未配置地址，或跨通道区域冲突 |
| **L6 核心能力就绪与无锁自愈** | **10 分** | 原生主会话 `authenticated`、已存自动保活凭据且核心能力 `ready`（10 分） | 仅子服务免密刷新可用或部分能力 `degraded`（5 分） | 核心能力处于 `action_required` |

### 保真度分级与调度门禁

- **`90 ~ 100` 分（商业级高保真 · Tier S）**：允许执行全套自动化编排（6.5h~7h 主动静默换票、家庭共享写操作、高频 HME 池供给）。
- **`75 ~ 89` 分（生产就绪 · Tier A）**：允许执行主动静默换票（如已存 `GSACookies` 或本机 ADI 可用）与 HME 双通道读写；若缺 APS 证书，在设备诊断页提示补齐以解锁云端推送。
- **`50 ~ 74` 分（降级运行 · Tier B）**：仅维持被动过期续期与 Web 热备回退，暂停高敏家庭共享变更，提醒管理员检查证书或出口代理。
- **`< 50` 分（受限保护 · Tier C）**：阻断后台无人值守重登尝试，防止低保真残缺指纹反复撞击上游风控，引导进入设备入驻向导修复。

## 6. 设备能力扩展：应用专用密码与体检快照

虚拟设备管理端提供四个账号级能力接口：

- `GET /{admin_path}/api/v1/accounts/{id}/device/app-passwords` 仅要求账号 `view`，返回标签、脱敏提示、状态、时间和当前密钥 ID；应用专用密码明文永不进入列表或审计记录。
- `POST /{admin_path}/api/v1/accounts/{id}/device/app-passwords` 要求账号 `manage_account` 与 CSRF。当前支持提交人工取得的应用专用密码并托管；省略密码时返回 `APP_PASSWORD_ISSUANCE_UNAVAILABLE`，不会伪造 Apple 凭据。密码只在本次响应的 `one_time_secret` 中返回。`bind_imap=true` 时，同一事务同步更新主号 IMAP 密文。
- `DELETE /{admin_path}/api/v1/accounts/{id}/device/app-passwords/{pwd_id}` 要求账号 `manage_account` 与 CSRF，将本地记录标记为 `revoked`；若该密码正绑定主号 IMAP，则同时清除本地绑定并停用该收件源。Apple 侧撤销需由 Apple 会话能力另行完成，审计记录只保留记录编号与操作结果。
- `GET /{admin_path}/api/v1/accounts/{id}/device/posture` 仅要求账号 `view`，从本地 iCloud+ 快照、设备代次、Persona 区域/语言/时区和原生/Web 会话状态聚合容量与身份一致性评分。

应用专用密码使用 `secure.Cipher` 的 v2 AEAD 信封，AAD 绑定账号 ID，密文版本为 `app2`；数据库只保存密文与末四位脱敏提示。体检接口只返回订阅容量、HME 活跃数、Persona/地区/时区一致性和双通道状态，不返回设备密钥、完整序列号、会话票据或密码。

`bind_imap` 只用于该主号独占的 Apple 直连收件源；转发邮箱或共享收件源返回 409，整次登记回滚。账号 `ap2` 与收件源 `mrp2` 使用各自的行标识重新加密，同步更新账号收件方式与版本。吊销旧记录时比较当前绑定的密码，已替换的新密码继续有效。`app2` 同时纳入启动解密检查、密文盘点、在线重加密与主密钥退役流程；迁移账本新增第 25 步 `device_app_passwords`，基础 schema_version 仍为 8。

体检分数为本地信息聚合：代次与设备画像一致 40 分、已保存地区对应的语言/时区默认路由有效且无地区冲突 20 分、已认证 Native/Web 的 AppleID、DSID 与地区一致 30 分、容量或订阅快照存在 10 分。80 分以上且前三项全部成立为 `healthy`，50 分以上为 `warning`，其余为 `action_required`。`checks` 始终包含 `local_snapshot_only`，默认路由成立时标记 `locale_timezone_from_local_route_defaults`；实时请求头中的临时覆盖值没有持久化证据。此分数用于展示，调度器继续使用第五节定义的设备状态。`hme_quota_warn` 在本地活跃别名数达到 90 时提示，Apple 实际创建额度由既有额度服务管理。
