# 更新日志

本文件记录 `t508708/icloud-mail` 的发布版本，与 API 路径、数据库 schema 和邮箱凭据版本分别管理。

## v0.3.0-rc.22 - 2026-12-30

- **统一 GSA 全链路 User-Agent 并严格隔离 Sidecar 非 GSA 路由**：
  - **规范 AKD 协议标识**：在 `internal/applenative/gsa.go`、`gsa_device.go`、`gsa_twofactor.go`、`gsa_repair.go` 中将全部 GSA 端点请求统一规范为 `com.apple.akd/1.0 CFNetwork/...`（兼容自动修正旧格式 `akd/1.0 CFNetwork/...`），消除不同认证/修复/2FA 阶段指纹不一致导致的协议异常。
  - **保持 Sidecar 路由边界隔离**：在 `internal/applenative/device_sidecar.go` 中确保 `/v1/store/http`、`/v1/nac` 等非 GSA 商店/NAC 路由不受 GSA User-Agent 覆盖影响。
- **全面加固 SMS 2FA `-28248` 降级、Web 2FA PET 防旧令牌复活与风控/终止错误透传**：
  - **全链路 `-28248` 自动降级与 `phoneID` 对齐**：覆盖原生登录（`native_auth.go`）、家庭成员添加（`member_add.go`、`member_verification.go`）与商店验证（`store_verification.go`），遇到 Apple `-28248` 时自动降级走 Web SMS 验证并从 `SendSMSCodeWithDiscovery` 同步真实 `phoneID` 后再校验，避免验证码提交错绑手机号；重发现阶段遇到终止型账号错误立即上抛并正确清理 challenge。
  - **杜绝 Web 2FA 复用未信任旧 `GTMd` PET**：在 `LoginAfter2FAWithState`、`finishNativeLogin`、`finishMemberAdd` 与 `recoverNativeSessionWithOptions` 中严格禁止 2FA 通过后静默复活预信任阶段的旧 `GTMd` 令牌，强制要求换取新鲜已信任会话令牌。
  - **高优先级风控错误与 HTTP 412 防误跳修复**：在 `internal/applenative/gsa_twofactor.go` 中将 `ErrAccountLocked`、`ErrSignInRestricted` 与 `ErrRiskBlocked`（`-22421` / `-22410`）提升至限流/冷却标记之前优先透传；拦截 HTTP 412 场景下终止型账号/风控错误被误导流至 `/appleid/account/manage/repair` 而吞掉原始诊断信息的问题。
- **规范化邮件 `Message-ID` 与持久化防空 ID 合并，杜绝重发验证码被误吞**：
  - **全链路规范化 `Message-ID`**：新增 `domain.NormalizeMessageID`（保留 local-part 大小写、小写域名、折叠空白）并统一接入 MIME 解析、IMAP 同步、Webmail 与归档落库（`internal/domain/message_id.go`、`internal/mail/mime.go`、`internal/mail/shared_receiver.go`、`internal/store/archive.go`、`imap_sync.go`）。
  - **持久化空 ID 采纳值与 90s OTP 去重修补**：在 `alias_messages` 新增 `dedup_message_id` 列及部分索引 `idx_alias_messages_alias_dedup_message_id`（含 Rev 32 前置幂等补列与 `rc21-2026-12-30-v1` 运行时守护迁移），彻底消除空 `Message-ID` 邮件跨逐封发布触发 90 秒去重黑洞吞掉后续重发验证码的问题；同时保留低噪安全的 IMAP IDLE 自适应退避机制。
- **补齐外部邮箱池客户端 `expires_at` 过期强制校验**：
  - 在 `internal/store/enterprise_extensions.go` 与 `internal/store/publish_leases.go` 中为 `VerifyPoolProjectOTPAccess` 与 `PoolProjectPublicationIdentity` 统一增加 `pool_clients.expires_at` 有效期校验，确保已过期池客户端在 OTP 查询与凭据发布两条路径均被一致拒绝。
- **完善自动化发版与 Release 门禁规范**：
  - 新增 `.github/workflows/release.yml`、`scripts/check-release-readiness.sh` 与 [docs/RELEASE.md](docs/RELEASE.md)，推送 `v*.*.*` 标签后自动校验 8 处版本号一致性、发布正式 Latest GitHub Release 并回查 `/releases/latest`。
- **社区致谢**：感谢 `@catteadogcar` 在 `#118`、`#119`、`#120`、`#121` 中的问题反馈与思路启发。

## v0.3.0-rc.21 - 2026-12-30

- **彻底修复全站 Liquid Glass UI 边缘真弧面弯曲折射（Snell SDF）失效，并恢复默认「清透（Clear）」玻璃档位**：
  - **根治 CSS IACVT 变量提前求值导致 `backdrop-filter` 退化为 `none`**：移除 `web/src/styles/liquid-glass-tokens-2026.css` 与 `liquid-glass-audit-fixes.css` 中在 `:root` / `html` 级自定义属性内错误包裹元素级 `var(--lg-sdf-filter)` 的 18 行声明，改为在全部 6 处 `[data-lg-lens-mode="chromium-sdf"]` 玻璃容器（登录卡片、顶栏、侧边栏、内容卡、弹窗、抽屉及移动端顶栏）自身直接组合 `backdrop-filter: var(--lg-sdf-filter) var(--lg-...-webkit-filter) !important;`，使实时 SVG 位移折射透镜在真实 Chromium 中稳定生效。
  - **恢复默认清透档位并破除旧版初始化缓存**：将前端默认玻璃材质档位切回 `clear`（同步对齐 `liquidGlassSdfLens.js`、`liquidGlassEdgeOptics.js`、`ThemeControl.vue` 与样式层），并升级启动初始化脚本至 `web/public/assets/theme-init-v6.js` 避免浏览器长期缓存旧档位；在 `web/src/utils/glassIntensityTier.test.js` 补齐按 CSS `!important` 级联优先级校验的静态防回归门禁。
- **优化自动创建预热与防误停逻辑，全面统一至 30/h 稳态口径**：
  - **简化新号预热与移除多余「豁免预热」**：重构 `internal/applefamily/warmup.go`、`internal/autocreate/warmup.go` 与 `internal/store/apple_creation_policy_resolver.go`，统一成熟账号默认 30/h（`26+4@90s`）配额与清晰的两阶段新号限速，消除旧版“爬坡 12/h / 已豁免预热 23/h”混淆显示。
  - **防止会话失效误关自动创建开关**：修复 `internal/autocreate/process_due.go` 与 `manager.go` 在遇到 `APPLE_HME_AUTH_FAILED` 等可自愈会话异常时误关闭未满额账号自动创建开关的问题，改为保持开启并暂停等待重登恢复；前端 `AliasCreationPanel.vue`、`AccountAliasBatchBar.vue` 与 `useAccountAutoCreation.js` 准确透出当前暂停原因与生效配额。
- **打通免费账号切换 HME 转发地址流程，并优化 `-26115` 与商店 `MZFinance 5005` 诊断体验**：
  - **免费账号切换转发零误杀与 `-26115` 自愈**：在 `internal/applefamily/icloud_mail_setup.go` 与 `internal/hmesync/forwarding.go` 中放行尚未开通 iCloud+ 付费套餐但支持转发切换的免费账号，遇到 Apple `-26115`（无首条别名）时跳过无效 readback 并记录 `pending_first_alias` 等待首条隐私邮箱落库后自动完成对齐，同时确保致命身份变更错误优先上抛。
  - **商店 `MZFinance 5005` 精准诊断引导**：在 `internal/httpserver/admin_icloud_plus.go` 中优化账号自身商店资格受限（`ft=5005`）时的 422 提示文案，便于快速区分账号状态问题与代理故障。
- **中英文 README 新增脱敏实机界面预览截图**：在 `docs/screenshots/` 中加入基于 100% 虚构演示数据渲染的高清脱敏界面图（浅/深色登录台、总览驾驶舱、账号与家庭共享树、深色实时收件与验证码提取），并同步更新 [README.md](README.md) 与 [README.en.md](README.en.md)。

## v0.3.0-rc.20 - 2026-12-29

- **成熟账号默认 HME 创建提速至 30 个/小时（`26+4@90s`），同步建立 5 道防封安全门禁与零 N+1 策略透出**：
  - **两阶段实证摸底与最优稳态策略默认化**：基于多号分级摸底实测，将成熟主号默认自动创建策略升级为 `mature_optimal_26_4`（`apple_account` 26 槽/小时 + `icloud_web` 4 槽/小时，半小时窗 `14/2`，同通道最小间隔 `90s`，有效产能较 `23/h` 提升 ~30%），同时保留通过 `APPLE_CREATION_OPTIMAL_DEFAULT` 开关回退至 `23/h` 保守档以及环境变量级策略覆盖能力（`internal/domain/apple_creation_policy.go`、`internal/config/config.go`、`internal/store/apple_creation_policy_resolver.go`）。
  - **5 道自动降级防封门禁**：对建号 `<72h` 新号、处于 `frozen_locked` / 临时风控态、近 72h 触发上游限流（`429` / `412` / 封禁信号）、手动钉住谨慎档（`pinned_cautious`）或显式关闭提速开关的账号，自动锁定在 `23/h` 保守档并保持 `412` 停机止损；单通道触发限流冷却时自动降档退避并在到期后无感回升。
  - **管理端与前端真实生效配额透出**：在账号自动创建与节律接口（`admin_api_dto.go`、`admin_pacing.go`、`account_pacing.go`）新增批处理策略富化，零 N+1 透出 `hourly_limit`、`daily_limit`、`account_hourly_limit`、`web_hourly_limit`、`min_interval_seconds` 与 `policy_tier`，同步更新前端展示与 [docs/openapi.yaml](docs/openapi.yaml)。
- **彻底修复自动创建通道预算预检空转（消除高频 `APPLE_CREATION_BUDGET_WAIT`）与半小时窗口排期对齐**：
  - **无锁只读本地预算预检**：新增 `store.NextAppleCreationBudgetReadyAt`（`internal/store/apple_creation_budget.go`、`internal/store/apple_creation_channel_budget.go`）并接入 `autocreate.processDue`（`internal/autocreate/process_due.go`），在消耗排期槽位与发起任何 Apple 请求前先检查全局/单通道小时窗、半小时窗与同通道 `ChannelMinGap`（精确豁免在途 `hme_creation_intents` 与同路径 `pending_alias_api_keys`，并在 `icloud_web` 显式冷却且 `apple_account` 无 pending 时允许回退放行）；未到窗口时平滑推迟当前槽位至 `readyAt+1s`（零 Apple 请求、零 `last_error` 污染、零日志噪音）。
  - **排期生成器通道间隔与半小时窗严格对齐**：强化 `autocreate.generatePlanForPolicy`（`internal/autocreate/manager.go`），在生成计划时对齐同通道最小间隔（含跨小时首尾环绕）、纳秒级周期守恒与对偶半周期段均衡（支持标准 `26+4@90s` 及非对称紧约束配置如 `27+4@111s`、`25+4@120s`），确保任一连续半小时滚动窗严格满足 `>= 30m`。
- **修复原生设备 Sidecar 在启用代理时登录返回 `502`（「原生设备 Sidecar 调用失败」）**：
  - 统一 Sidecar 与主服务代理 URL 规范化（`internal/netproxy/netproxy.go`、`internal/applefamily/sidecar_pool.go`、`internal/applenative/device_sidecar.go`、`internal/applenative/device_sidecar_nac.go`），放行通过配置代理访问合法上游路径并在 `sidecar/apple-device/fence.c`、`server.py`、`store_http.py` 中完善代理连接、SOCKS/HTTP 透传与错误传播处理，同步补齐 Go 与 Python 双端回归测试。
- **根治 `APPLE_CREDENTIALS_INVALID` 误判要求重输密码与自动登录状态假死，补齐认证后自愈闭环**：
  - **严区分真密码错误与瞬态/风控/条款/网页鉴权异常**：重构 `internal/apple/account_protocol.go`、`client.go`、`errors.go`、`icloud_mail_setup.go` 与 `internal/hmesync/automatic_login_attempt.go`、`signin_restricted.go`，仅在 Apple 明确返回凭据错误码时归类为 `APPLE_CREDENTIALS_INVALID`，杜绝网络抖动、上游 5xx 或登录受限误标密码失效；完善按需/主动保活触发与并发收口（`automatic_login_events.go`、`proactive_session.go`、`connection.go`）。
  - **人工或原生认证成功后自动自愈遗留告警**：在 `internal/applefamily/native_auth.go`、`native_auth_finish.go`、`internal/store/auto_login.go` 与 `internal/httpserver/admin_family.go`、`account_auto_login.go` 中打通 `VerifiedAutoLoginConfigRevision` 校验与 `HealAutoLoginStatesOnNativeAuth` 自愈闭环，成功认证且已存密码版本一致时自动清除残留的误报失败态，避免界面重复索要未变更的密码。
- **修复虚拟设备在手机端「Apple 账户设备列表」图标丢失，并新增虚拟设备图标体检提示**：
  - **全量验证可加载 Apple CDN 图标的安全预设池**：更新 `internal/applenative/device_presets.go`、`gsa_device.go` 与 `internal/applefamily/device_identity_generate.go`、`device_persona.go`，为新建虚拟设备自动分配具备真实有效 Apple 设备图标的硬件预设（严格不静默篡改存量账号的已锁定虚拟设备身份）。
  - **设备体检与抽屉可视化提示**：在 `internal/applefamily/device_snapshot.go`、`internal/domain/apple_device_snapshot.go`、`internal/httpserver/admin_device_doctor.go` 与前端 `DeviceFidelityDrawer.vue` 中透出 `device_class`、`icon_url`、`preset_id`、`icon_status` 与非侵入式 `advisories` 体检提示，便于识别旧版混合档案或无 CDN 图标设备。
- **运行时数据库与调度稳态微调**：
  - 完善 `internal/store/device_first_lease.go`、`pool.go`、`perf_indexes.go` 与 `wave3_migrate.go` 中的并发租约、池状态与索引健壮性，清理运行期潜在热点与 `APS` / `HME` 边界缺陷，新增覆盖策略解析、预算预检、Sidecar 代理、认证自愈与设备图标池的全套单元测试。

## v0.3.0-rc.19 - 2026-12-28

- **新增 iCloud 空间满（`ICLOUD_STORAGE_FULL`）全链路检测、精准告警与长连接稳态加固**：
  - **个人容量与家庭共享池联动检测**：在 `internal/store/apple_plus_snapshot.go` 与 `internal/httpserver/admin_account_health.go` 中打通个人 iCloud 配额与家庭组织者共享池实时满容识别，统一映射为 `ICLOUD_STORAGE_FULL` 错误码。
  - **管理端详尽告警与公开端严格脱敏**：管理端收件箱与仪表盘直出清晰的空间满收信受阻告警及来源提示（`admin_inbox_dashboard.go`、`admin_inbox_handlers.go`、`MailboxMessageViewer.vue`），公开查信接口与网页严格脱敏仅返回通用状态引导（`public_webmail_api.go`、`public_webmail_view.go`、`webmail.js`、`webmailModel.js`）。
  - **收信链路稳态补强**：在 `internal/mail/idle_watcher.go` 补齐 IMAP IDLE 29 分钟 read deadline 续期，在 `internal/syncer/active_receiver.go` 完善手动同步标记与安全断开枚举。
- **彻底修复「尚未读取实时容量，请点击右上角刷新」且刷新无效的问题**：
  - **版本解耦与单生命周期无锁回刷**：在 `internal/applefamily/icloud_plus.go` 与 `internal/applefamily/service.go` 中彻底解耦 `NativeVersion` 与 `StoreVersion`，避开 Store JIT 阻塞实时容量读取，并以单 `lifecycleCtx` 三阶段独立超时安全回刷订阅，消除潜在 `RWMutex` 自死锁风险。
  - **事务原子合并、独立容量时间戳与能力重算**：在 `internal/store/apple_plus_snapshot.go` 中引入独立 `storage_observed_at` 字段，在事务内按 `sameNativeScope` 原子合并已有实时容量、独立保留非空报价（`Plans.Items`）及有效订阅，杜绝订阅刷新推进旧容量时间压过家庭组织者更新的共享容量；在 `internal/applefamily/plus_cache.go` 的 `refreshLatestStoreSession` 中，Store 会话轮换或失配清空旧订阅时同步重算 `Capabilities`（含读库失败降级重算，杜绝 `personal_paid` / `subscribe_50gb=completed` 滞留）；前端区分 `cached: true` 与实时刷新结果（`AppleICloudPlusPanel.vue`、`icloudPlusHelpers.js`）。
- **修复 Apple 原生接口协议状态错误 `-27589` 导致添加家庭成员中断**：
  - 在 `internal/applenative/gsa.go` 中优先识别 `-27589`（兼容裸 `*GSAStatusError` 与 `*GSAAuthError`）；在 `internal/applefamily/member_add.go`、`member_verification.go` 与 `native_auth.go` 中实现自动本地信任码触发 `-27589` 后按需补调 `DiscoverPhones` 建 web auth 会话并补全受信任手机列表返回 `202` 继续引导，手填码保持正常限次，兜底稳定输出 422 中文指引。
- **修复家庭组操作已保存密码仍提示手填，并全面加固批量家庭组操作全链路**：
  - **交互式已存密码免填与后台自动路径严格隔离**：在 `internal/applefamily/store_session.go`、`store_session_auto.go`、`mutations.go` 与 `internal/store/auto_login.go` 中新增显式管理员交互路径 `loadInteractiveSavedPassword` / `hasInteractiveSavedPassword`，允许复用库内已保存密码而不受 `auto_login_configs.enabled` 阻拦；所有后台自动路径严格维持 `enabled == true` 门禁；批量查询透出 `has_saved_password` 且查询异常整批降级不退化为 N+1（`admin_api.go`、`admin_family.go`、`admin_family_mutations.go`）。
  - **快速家庭弹窗全链路边界收敛**：在 `web/src/components/accounts/AccountFamilyQuickDialog.vue` 与 `FamilyManageDialogs.vue` 中统一修复单选/多选拉人、单号入组、批量入组与原地建组切换，隔离跨账号/跨模式密码覆盖，补齐未存密码行内补填；提交前实时刷新上游席位（在途去重 + `seatConfirming` 占位锁 + 二次锁定校验 + 非组织者 `organizer === false` 即时剔除拦截），统一 2FA 验证与满员（`family_full`）止损后的 `runQueuePostRefresh` 操作锁保护，按实时席位截断派发保留未派发项为 `skipped`，失败保留勾选并支持「仅重试失败项」。
- **完整回归单测覆盖**：新增 `internal/store/rc19_regression_test.go`、`internal/applefamily/rc19_regression_test.go`、`internal/applenative/rc19_regression_test.go`、`internal/httpserver/rc19_regression_test.go`、`internal/syncer/rc19_regression_test.go` 与 `web/src/utils/rc19Regression.test.js`，同步更新 `web/src/utils/familyQuickDialogCsrf.test.js`。

## v0.3.0-rc.18 - 2026-12-28

- **彻底修复 `409 APPLE_ALIAS_CONFIRMATION_PENDING`（「Apple 创建结果待目录确认」）长期卡死并打通自动对账自愈闭环**：
  - **持久化意图检查点并发串行与 `api_key_hash` 严校**：在 `internal/store/hme_creation_intents.go`、`internal/store/pending_alias.go`、`internal/store/auto_alias.go` 与 `internal/domain/models.go` 中补齐创建通道与远端 ID 溯源字段扫描（修复 `scanPendingAliasAPIKeyRow` 覆盖清零），对非空地址的 `Checkpoint` 事务化并先锁 `accounts` 行消除并发覆写，且在核销分支无条件校对 `api_key_hash` 杜绝跨 Key 误核销。
  - **目录刷新自动确认与三重防误清护栏**：在 `internal/store/apple_directory_reconcile.go`、`internal/store/alias_candidate_review.go`、`internal/store/alias_import.go`、`internal/store/intermediate_state_sweep.go` 与 `internal/hmesync/directory_reconcile.go`、`internal/hmesync/creation_capacity.go` 中完善待确认 `PENDING` / `TIMEOUT` 与在途意图的目录回填自愈；补查覆盖历史 `PENDING`、保护已复核超 24h 的候选记录不被误清理，并仅在完整目录（排除 `apple_account` 单通道残缺回退）下收敛孤儿意图与超时占位，用户刷新列表或继续创建时自动完成确认并恢复产号。
- **修复目录同步 `filterAliases` 仅死比 `accounts.email` 误丢合法转发邮箱的问题，并补齐全链路防串号与双通道快照隔离**：
  - **合法转发目标集合全链路对齐**：对照 `native_hme.go` 的 `filterNativeAliases` 策略，在 `internal/hmesync/account_directory.go`、`internal/hmesync/service.go`、`internal/hmesync/alias_candidate_review.go`、`internal/hmesync/alias_delete_batch.go` 与 `internal/hmesync/alias_retirement_reconcile.go` 中统一放行该账号 `SelectedForwardTo` / `ForwardToEmails` 中的合法转发目标（白名单为空时保守回退至账号邮箱），解决登录邮箱与实际转发邮箱不同或配置多转发地址时同步遗漏、待确认无法匹配的问题。
  - **双通道合并目录与快照隔离**：引入 `mergeReconciliationDirectories` 与按来源通道记录的 `accountAliasAddresses` / `accountSelectedForwardTo`，合并对账时既保留 Web/Account 双方转发目标与旧 `PENDING` 确认能力，又通过独立的 `snapshotDirectory` 避免 Account 回退结果误写成 `icloud_web/complete=true` 快照。
  - **会话 `DSID` / 账号归属严苛守卫与完整回归单测**：在目录拉取、批量删除（`alias_delete_batch.go`）与退役对账路径全面补齐 `validateSessionDSID` 校验，会话与目标账号失配即刻中止，不落库不误删，彻底堵死放宽转发目标后的串号风险；新增 `internal/hmesync/confirmation_recovery_test.go`、`internal/hmesync/filter_aliases_test.go` 与 `internal/store/confirmation_recovery_test.go` 全套回归单测。

## v0.3.0-rc.17 - 2026-12-28

- **修复账号列表快速家庭弹窗批量拉人/入组/建组/退组全部返回 `403 CSRF_INVALID`（「请求校验失败，请刷新页面后重试」）**：
  - 根因定位：`web/src/components/accounts/AccountFamilyQuickDialog.vue` 中全部 9 处写操作（移出成员、原地建组、加入家庭共享空间、退组、生成本机 2FA 码、重发 2FA 码、提交 2FA 校验、单号入组、队列批量拉人）误读了 `auth.csrfToken`（实际应为 `auth.state.csrfToken`），导致请求未携带 `X-CSRF-Token` 请求头而被后端拒绝；账号详情页因使用 `props.csrfToken` 故单个操作未受影响。
  - 双保险根治：修正 `AccountFamilyQuickDialog.vue` 全部 9 处绑定为 `auth.state.csrfToken`，并在 `web/src/api/client.js` 与 `web/src/stores/auth.js` 新增 `setCsrfTokenProvider` 会话写请求自动兜底防线（仅对已登录态的 `POST`/`PUT`/`PATCH`/`DELETE` 且非 `/auth/login` 在缺省时回退注入，显式传参保持最高优先级），同步补充 `web/src/utils/familyQuickDialogCsrf.test.js` 全仓静态防回归与运行时单测。
- **Dockerfile 多架构构建升级为 `--platform=$BUILDPLATFORM` 原生交叉编译（提速 ~10 倍并根治 `qemu-aarch64` 偶发 `SIGILL`）**：
  - 将 `web-builder`（平台无关静态产物）与 `go-builder`（`CGO_ENABLED=0` 原生交叉编译，结合 `TARGETOS`/`TARGETARCH` 并同步传递至 `scripts/collect-go-notices.sh`）迁移至 `$BUILDPLATFORM` 原生执行，彻底消除多架构镜像构建时在 QEMU 模拟 `linux/arm64` 下执行 `npm ci`/Go 编译引发的 20+ 分钟慢构建与偶发 `SIGILL (exit 132)` 崩溃，同时完全兼容单平台常规构建。

## v0.3.0-rc.16 - 2026-12-28

- **Apple 账号永久封禁 (`frozen_locked`) 全链路状态收敛、防复活与前端彻底去诱导止损**：
  - **单事务级联自净 11 张会话/计划/任务表与启动存量自净**：新增 `internal/store/locked_account.go`（`LockAccountAndSyncSessions`、`ReconcileLockedAccountSessions`、`UnfreezeAccountAndResume`），账号触发永久封禁（`APPLE_ACCOUNT_LOCKED`）时在同一事务内同步收口原生设备会话（`status='locked'`）、`apple_account_sessions` / `apple_web_sessions`（撤销并清空凭据）、APS 推送（`disconnected` 并异步断开内存长连）、商店会话（`error`）、能力会话（`revoked`）、自动登录状态（`needs_action` 且清 `demanded_at` / `next_attempt_at`）、SLA 自愈（`manual_required`）、在途 2FA 挑战（`failed`）、待执行任务（`cancelled`）与自动创建排期（停泊至哨兵时间）；服务启动时自动执行存量封禁账号自净，确保历史残留假在线态与旧计划一次清干净。
  - **全栈防 TOCTOU 在途 worker 复活与人工解封自洽**：为全部会话/APS/能力/投影/邮件同步写入路径补齐 `frozen_locked` 数据库写护栏与持锁复核；在 `writeRiskState` 落实「人工解封单调时间戳防旧冻结倒灌」与「冻结态永久封禁优先覆盖临时限制」双重保证；共享收件遇到主号封禁时精准按 `owner.ID` 归责并跳过无辜成员，健康度回写自动排除封禁账号；在 `fallbackSignInTrustToken` / `previousSession` 中严禁封禁或 `revoked` 会话泄露 `TrustToken`，同时保留未封禁过期账号的免 2FA 复用能力；新增 `EvictLockedAccount` 即时驱逐在途同步/收信协程。
  - **接口契约与控制台全链路红危态「已封禁」止损**：管理端账号列表、健康度分桶与就绪度接口新增 `locked` 独立终态与 `account_locked` / `risk_state` / `risk_reason_code` / `risk_reason_detail` 字段，封禁账号 `repair_plan` 置空且不暴露恢复操作（同步更新 [docs/openapi.yaml](docs/openapi.yaml)）；前端账号列表（第 6 桶红态「已封禁」与筛选）、行内展开卡、就绪度卡片、Apple 连接面板、家庭/APS/iCloud+ 面板（含弹窗实时监听关闭与动作区隐藏）、SLA 自愈面板及详情页「一键连接」强制 `bypassCache: true` 实时鉴锁，全面移除一切恢复、登录、连通、探测或家庭操作诱导入口。
- **Docker `web-builder` 跨架构可选原生依赖构建稳定性根治**：
  - 补齐 `web/package-lock.json` 中全部 12 个 `@rolldown/binding-linux-*` 与 `lightningcss-linux-*` 可选依赖项的 `"libc"` 声明，并在 `Dockerfile` `web-builder` 阶段的 `npm ci` 层增加网络重试参数及 `import('rolldown')` fail-fast 校验，根治多架构/Alpine 构建偶发缺失 `@rolldown/binding-linux-*-musl` 导致 BuildKit 缓存毒化与前端构建失败的问题。

## v0.3.0-rc.15 - 2026-12-28

- **三通道保活瘫痪、原生 HME 无效撞墙与自动创建未达标全面根治**：
  - **工作号与待机号保活分层隔离 & 零惊群续期**：重构到期续期调度与查询边界（`account_renewal_due.go`、`account_renewal.go`），确保停留在待机态的纯原生主号完全静默零保活风暴，同时让开启自动创建的工作号稳定维持 `apple_account` + `icloud_web` 双通道热态并按计划主动续期，彻底恢复 23 槽/小时双通道稳态产能。
  - **`keepAliveICloudWebSession` 三阶段并发锁序与原子 CAS 加固**：将网络 `Validate` 完全移至锁外执行，避免保活探活阻塞业务操作；Phase 3 按 `acquireOperation` → `WithAccountLock` 固定锁序短锁复查代次/身份/检查点后再执行数据库级原子 CAS 写回（严格与 `ClearAccountAuth` 串行，防旧内嵌 Account 会话复活），瞬时 DB 读错原样透传不误判为变更，CAS 成功后补齐 `markWebCapabilityReady` 与 `syncAuthoritativeAutoLoginRegion`。
  - **消除假活 `icloud_web` 撞 `421` 死循环与连接检测误判**：修复点击连接 HME 漏重登假活 `icloud_web`、原生 HME 通道无法建号时的无效撞墙及 `AUTO_CREATE_FAILED` 循环；在 `internal/apple/client.go` 中将 `flags.ShowGCBDTermsNotification` 精准归类为 `AccountAction.Reason = "terms_update"`（保持 `"terms_notice"` 与 `"repair_cookie"` 独立分类），并在 `internal/hmesync/connection.go` 新增 `isTermsUpdateProbeError` 精准分流（排除锁号/账户修复误判，真实条款置 `State = "action_required"`），非 `store.ErrNotFound` 读错直接透传不跳过实探。
- **`auto` 模式会话过期自愈断点修复与前端诊断时间戳补齐**：
  - 修复原生通道无 HME 入口而自动回退 `apple_account` / `icloud_web` 创建隐私邮箱时，在提交阶段 `HTTP 401`（`account_channel.go`）、`expireAutoSession`（`create_alias_stages.go`）以及准备阶段发现 `apple_account` 过期并降级给 `icloud_web`（`alias_creation_context.go`）三处漏登记 `demanded_at` 与漏唤醒后台自动重登的问题，并补齐端到端回归测试（`auto_channel_expiry_test.go`）。
  - 在前端 `client.js`、`RequestAlert.vue` 与 `communityDiag.js` 补齐 `ApiError.occurredAt` 请求失败精确时间戳，消除 502 等错误诊断摘要的时间漂移。
- **账号列表快捷筛选 & 一体化原地家庭组操作重构**：
  - **零 N+1 后端组合筛选与 5 场景一键预设**：管理端列表接口新增 `alias_bucket`（`zero` / `under_740` / `full_740`）与 `family_status`（`not_joined` / `organizer_open` / `organizer_full` / `member`）单次查询过滤（`admin_api.go`、`accounts_family_filter_test.go`）；前端账号列表上线 5 个高频场景预设（「未入组 0 邮箱新号」「有空位组织者」「未入组未满 740」「满员 6/6 组织者」等）与独立「隐藏 ≥740」一键开关。
  - **零切页原地家庭组操作闭环**：表格行内按家庭状态直出精准入口（`拉人(余N)` / `家庭6/6` / `入组` / `家庭`），勾选栏新增「批量入组」，统一唤起 `AccountFamilyQuickDialog.vue` 原地弹窗，在一个窗口内完成筛选并批量拉人（含可逆「全选可拉 ⇄ 取消本筛全选」）、移出满额成员腾位、建组/入组、原地退组换组与遇 2FA 原地核验（支持本机 6 位码一键填入/短信码/跳过继续），并通过 1440px / 1024px / 390px 全视口零溢出及视觉验收。

## v0.3.0-rc.14 - 2026-12-28

- **App Store 实时余额刷新与真实 DOM / DSID 防串号解析根治**：
  - 修复点击「刷新套餐」或「刷新订阅与报价」时账号商店余额停留在旧缓存值的问题：新增 `internal/applenative/store_balance.go`（`FetchStoreAccountBalance`）并接入 `icloud_plus.go` 实时刷新流程，在每次刷新套餐/订阅报价时同步拉取 App Store 实时账户余额并原子回写落库，随后二次读取直接命中最新缓存。
  - 针对 Apple 真实 `accountSummary` 页面结构完成深度解析加固：精确锚定 `#apple-id-account` 与 `account-credit` DOM 节点，落实隐藏子树全链路剪枝与 Unicode CSS 空白字符剥离，彻底解决真实页面文本嵌套导致的余额误解析与 `$0.00` 脏值覆写；引入 **DSID 优先、规范化 Apple ID 兜底**的跨账号守卫，兼容国区/外区别名账号并杜绝串号落库，零余额（如 `¥0.00` / `$0.00`）与非零余额（如 `$19.02`）均可准确同步。
- **家庭拉入子号 / 子号主动加入 HTTP 401 修复与全协议上游对齐**：
  - 根治家庭共享拉入子号、子号主动加入以及家庭成员变更链路中的认证令牌/请求头异常导致的 HTTP `401` 失败，补齐家庭读写与成员变更全链路回归测试（`pkg_b_family_regression_test.go`）。
  - 完成全协议漏洞自查与 Apple 上游协议对齐：统一升级虚拟设备指纹与协议参数至 macOS 15.3.2 规范（覆盖 `device_persona.go`、`device_presets.go`、`gsa_device.go`、`delegate.go`、`aps_client.go`、`hme.go`、`mail.go`、`store_giftcard.go`、`store_ncsub.go`、`store_purchase.go`、`store_session.go` 及 `internal/apple/webmail.go`），修复多处协议头、边界状态与错误归一化缺陷（`pkg_b_protocol_regression_test.go`）。
- **防封运行机制、调度惊群与孤儿状态全链路根治**：
  - **拆除多账号续期共振惊群**：为后台 `native_session_renewal` 作业重构离散抖动排程，打散全库主号集中扎堆向 Apple 发起会话续期的峰值波次。
  - **收敛 `device_registration` 重试风暴与单错双记**：为失败的设备注册作业引入 6 小时冷却退避，消除单次上游异常被多层调用栈重复记录导致误触发风控升级的问题。
  - **删号彻底清理、孤儿熔断器净化与风控审计闭环**：补全删除账号时的遗留任务/状态/设备关联清理（`service_cleanup.go`），启动阶段自动净化 `egress_breaker_states` 孤儿熔断记录，并打通异常事件风控审计落库闭环（`runtime_antiban_rc14_test.go`）。
- **PostgreSQL 在线 DDL 死锁幂等根治（Schema Rev 43）**：
  - 重构在线 Schema 迁移锁策略与幂等守卫（`migrate.go`、`migration_registry.go`、`apple_native_migrate.go`），推进数据库至 **Rev 43**（`schema_runtime_guard_v1`），彻底消除带量升级期间在线 DDL 与热路径任务争抢表锁引发的死锁风险，并优化运行时任务、防封扩展与存储层读写 SQL（`pkg_d_rc14_test.go`）。

## v0.3.0-rc.13 - 2026-12-27

- **一键连接商店协议根治与登录后全态商店余额展示**：
  - **彻底根治 `STORE_UPSTREAM_REJECTED`（`204/301/403/404/503`、`originating_system=""`）**：定位并根治双重协议根因——（1）修复 Apple Commerce Shield 对缺少末尾 `/` 的 `/WebObjects/MZFinance.woa/wa/authenticate` 路径直接边缘拦截，在 `normalizeStoreAuthEndpoint`、默认 `storeLoginURL`、Bag 拉取、框架状态恢复、礼品卡 Bag 缓存与 30x 重定向全入口统一补齐末尾 `/` 并检测归一化后的重定向环，彻底移除死亡 `/auth/v1/native/fast/` 204 兼容路径与 `compatibilityGUID`；（2）实证定位 Apple Daiquiri 边缘黑洞为返回 `Connection: keep-alive` 的**连接级粘性黑洞**（同一毒 TCP/TLS 连接复用 100% 持续撞黑洞，丢弃重拨全新连接即穿透），新增 `NewIsolatedHTTP1Transport` / `NewFreshEdgeRetryTransport` 将 `StoreClient` 隔离至独立非共享 HTTP/1.1 Safari uTLS 连接池（绝不污染账号共享池），并在 `isStoreEdgeShieldResponse` 触发 `edge_retry` 时同步驱逐毒 TCP/TLS 连接并轮换全新连接（同步支持 Sidecar OpenSSL `account_key` 代际轮换 `<= 128` 字节）；将共享发送预算微调至 `storeAuthMaxSends = 5` 以覆盖 `buy -> 302 -> pXX-buy` 双跳加独立重拨余量（严禁重发 502/504/429/`Retry-After`/源站头/JSON/plist，2FA 阶段严禁重发 403/404/500/503），每次重发刷新 Anisette OTP 与 SAP 签名，并通过 `readOnlyCookieJar` 阻断边缘错误响应 `Set-Cookie` 毒化会话 Jar。
  - **全态 App Store 余额采集、原子 CAS 持久化与控制台展示**：登录认证响应解析支持顶层与 `accountInfo.creditDisplay` 回退（不被顶层空占位遮蔽）、覆盖多币种规范零余额格式化（`FormatStoreZeroBalance` / `NormalizeStoreBalanceDisplay` / `IsStoreZeroBalance`），并在礼品卡预检与兑换成功后实时回写余额快照；服务端新增 `SaveAppleStoreFrameworkStateIfMatch` 数据库层原子 CAS（按 `account_id`/`apple_id`/`status='authenticated'`/`guid`/`encrypted_payload` 原子更新且绝不触碰 `updated_at`）并将无 2FA 登录落盘纳入 `withAccountLock`，按观测时间戳合并保留较新余额；`refreshLatestStoreSession` 在单飞刷新后同步最新商店状态并在 `ErrNotFound` 或 `AppleID` 失配时统一清零残留 `expired`/错误码/余额与可用动作；全部 `PlusOverview`/礼品卡/商店验证入口升级为 `enterLifecycleContext` 消除关服自锁死锁。前端支持有余额、0 余额显式标注「无余额」、老会话「待同步」与断连清零 4 态展示，覆盖面板顶部标签、账单摘要、套餐卡片、商店详情弹窗与登录成功提示，并同步更新 [docs/openapi.yaml](docs/openapi.yaml)。
- **弹性无封顶高并发与 Apple 生态和谐架构**：
  - **外部请求弹性承载与内部极简低噪对接 Apple**：新增基于 AIMD/动态并发的自适应限流器（`adaptive_limiter.go`）与无惊群邮箱池限流（`public_ratelimit.go`），重构邮箱池领取为智能打散选号器（`pool_account_picker.go` + 复合部分索引迁移 `pool_members_account_migrate.go`）消除大并发下的假空池、热点账号扎堆与扫表放大；新增 `mailbox_hot_cache` 零 DB 读热路径与批量提交合批（`pool_commit_batch.go`），在零读写风暴的前提下大幅拉升外部并发吞吐上限。
  - **IMAP IDLE 实时推送三态与出口冷连平滑节拍**：重构 `active_receiver` 为三态弹性模型（闲置休眠 / IDLE 实时推送 / 活跃按需收信）并落实版本跳读与 3m 兜底防空扫；引入按代理出口隔离的 IMAP 冷连平滑节拍器（`egress_pacer.go`）与连接池 LRU 复用（`connection_pool.go`），确保外部请求无论如何突增，对 Apple 仅维持少量稳态长连接与平滑冷连，避免触发风控限流。
- **真实高并发任务缺陷全栈修复**：
  - 修复真实取件任务压测中暴露的 IMAP 读超时自愈（`archive_fetcher_v2.go`）、IDLE 断线退避自愈与预热（`idle_watcher.go`）、HTTP 冷连预算与预热接线（`pool.go`/`alias_demand.go`）、新增主号 Onboard 与 APS 审批边界缺陷（`device_onboard.go`/`aps_service.go`）及批量防封事件合并记账（`antiban_guard.go`）；同步修复 Go 工具链 CI 版本对齐与全仓并发竞态测试稳定性。

## v0.3.0-rc.12 - 2026-12-27

- **10x～50x 规模 PostgreSQL 扩展性彻底根治、零关联扫表与 HOT `fillfactor` 治理**：
  - **消除全部 N×M 关联子查询与读放大热点**：重构 `ListPoolAccounts`、`PoolDashboardStats`、`ListPoolClaimableAccounts`、`ListPoolMembers`、`listPoolLeases` 与 `sort_spec.go` 为多 CTE 反连接聚合（严格保留停用账号下 `leased`/`used`/`paused` 成员统计口径）；将 `ListAliasesPage`、`SuggestInboxAliases`、`GetAccount`、`ListAccountsPage`、`ListAccounts`、`ListAccountHealthSignals`、`GetMailboxBinding*` 升级为先分页后 `LATERAL` / 单遍聚合，热路径 `ListEnabledAccounts` 与 `listAliases` 跳过冗余表扫描；合并仪表盘 `apple_alias_creation_events` 两次全表统计为单遍 `FILTER` 聚合；修复 `ListFamilyOverview` 500 条分页遍历防止 5,000+ 规模静默截断。
  - **恢复 `pg_trgm` GIN 索引生效并补齐 18 条精准覆盖/部分索引**：将收件箱、别名列表与建议查询中的跨表 `OR` 模糊检索改写为 `IN` 子查询隔离与 `AND` 表达式预筛，彻底恢复 `pg_trgm` GIN 索引命中；统一全仓 `COALESCE(al.last_sync_error, '') <> 'APPLE_ALIAS_CONFIRMATION_PENDING'` 谓词以 100% 匹配 `aliases_account_enabled_confirmed_idx`；新增 18 条 `CONCURRENTLY` 覆盖与部分索引（含 `/self-check` 专用 `account_jobs_recent_obs_idx`、`archived_messages_created_at_sla_idx`、`archived_messages_available_bytes_idx`、`audit_logs_trusted_account_idx`、`audit_logs_admin_created_idx` 及全量有界清理索引），下线 9 条冗余/伤 HOT 旧索引并保留 `pool_members_state_alias_idx` 服务稀疏状态筛选；新增 `account_runtime_leases(70)`、`account_jobs(75)`、`pool_leases(80)`、`pool_members(80)` 幂等免锁 `fillfactor` 收敛治理；全部历史清理/回收任务升级为 `LIMIT` 有界分批删除，防止大库单事务长锁。
- **远端协议与防封 Issues 修复（#112、#113）**：
  - **修复 Issue #112（设备展示与登录修复协议缺陷）**：修正 iOS/iPadOS/macOS ≥26 展示版本被错误 `-9` 降版落库并与前端契约矛盾的问题；修复 CN 账号登录修复页 `widgetOrigin` 硬编码全球域的问题；清理 `region.go` 中未生效的 setup 相对 `Location` 死代码并补齐回归测试。
  - **修复 Issue #113（Anisette 首次 Provision 频控与防覆盖加固）**：将 `AdiPB` 为空的首次 provisioning 路径统一纳入 `ReprovisionDailyLimit` 频控、防封事件审计与保存失败指数退避；在风险图汇总中对单次无错误 `first_provision` 精准豁免避免误报；当首次 Provision 已成功落库但紧随其后的取头请求失败（如 502）时立即终止切服，保留已落库身份并透传错误（绝不切备用节点覆盖新 CAS 版本）；为 `saveFailStates` 增加带最短间隔（`1h` / 超 64 条 `1m`）的持锁过期回收，防止删号孤儿记录长期驻留与批量失败时 `O(N²)` 扫描。
- **全仓 21 组依赖安全升级、CVE 清零与 Vite 8 零告警构建**：
  - 统一升级主仓 Go 依赖、`sidecar/apple-device/sap-helper` 依赖、GitHub Actions（`checkout`/`setup-go`/`setup-node`/`docker` 等）及 `web/` 前端依赖（升级至 Vue 3.5.48、Element Plus 2.14.10、Vue Router 5.7.6、Vite 8，并清理 `:deep` 选择器实现 0 warning 打包）；主仓与 `sap-helper` 双 Go 模块 `govulncheck ./...` 全部实现 0 已知漏洞。

## v0.3.0-rc.11 - 2026-12-26

- **运行期 PostgreSQL 零空转重构、HOT 写放大根治与全控制台 SLA 全面提速**：
  - **消除高频读写、全表/索引扫表与写放大**：清理 5 个伤 HOT/冗余索引（覆盖 `account_runtime_leases`、`apple_family_snapshots`、`account_jobs`、`pool_members` 等核心热表），启动自检 `pg_stat_user_tables` 统计缺失并按需执行 `ANALYZE`；落地 `account_runtime_leases` 增量续租、`apple_family_snapshots` 内容无变更跳过覆写、`pool_members` 零扫表精准查询与停用账号非心跳僵尸任务自动清理（`cancelled`）；生产实测稳态下 `account_runtime_leases` HOT 更新率从 `0.35%` 提升至 `100.00%`、`apple_aps_devices` HOT 率达 `100.00%`、`pool_members` 与 `apple_family_snapshots` 稳态零扫表/零无效写。
  - **后台调度全面事件驱动化与 IMAP 503 根治**：将自动建号（`autocreate`）、Webhook 投递、邮箱池维护与后台设备作业从高频盲轮询重构为事件驱动唤醒与精准到期调度；实现 IMAP 同步连接分流抢占与人工操作通道优先解阻，消除业务高峰收信 503 与长轮询积压。
  - **管理台慢查询与 SLA 下推优化**：将运维概览、仪表盘聚合、审计日志、账号健康列表及 SLA 百分位统计下推至 PostgreSQL 并补齐复合索引；前端落地按接口类型分层超时、SWR 请求去重、保活状态精准刷新与详情页零卡顿体验。
- **Apple 原生协议、Sidecar 原子发布与收件链路全栈复检修复**：
  - **APS 证书强续期闭环与 Sidecar 原子隔离**：在 `apple_aps_devices` 引入 `rotation_reregister_pending` 持久化标记并与 `withDeviceOpPermit` / `RemoveAccountDevice` / `ClearAppleAPSRegistration` 原子协同，彻底消除证书轮换重注册竞态、移除当前设备后误重注册、旧保活报错覆写以及 `last_error_message` 清理边界缺陷；在 `sidecar/apple-device/server.py` 为 `force_renew` 与 `restore_snapshot` 的 `os.rename` 补齐目录 `fsync` 失败即时隔离机制（`_quarantine_profile`），确保半落盘设备配置绝不被消费。
  - **Store 204/2FA、GSA 凭据错误与 Delegate 原生协议加固**：修复 Store 204 重签与本机 2FA 协议、首次 `DiscoverPhones` 返回 201 `AutoSent` 且空 `Continuation` 遗漏冷却、以及 `!hasLiveGSA` 重建遇 `noTrustedDevices=true` 时残留旧 SMS 挑战与摘要不同步缺陷；修复 GSA 密码/凭据错误被误包装问题并在前后端精准透传真实错误；强化 `DELEGATE_MOBILEME_STATUS_1` / 未激活 / 分区不匹配诊断提示，完善原生条款自动同意与跨区自愈能力，并增加 Apple 上游协议漂移防护。
  - **收件尾置 `X-ICLOUD-HME` 头保真与 18 项误拦截清零**：修复 IMAP 抓取截断导致 Apple 尾置 `X-ICLOUD-HME` 路由头丢失进而无法归属隐藏邮箱的问题；全面清理此前 87 条批量安全加固引入的 18 项真实业务误拦截（涵盖直连 IMAP 代理回退、受控 DNS/TUN Fake-IP 策略、共享接收器独立排空游标 `forward_drain_sync_states`、Public IMAP 跨消息流式扫描预算、自动登录接码提取与 Let's Encrypt / Kubernetes 合法符号链接权限校验），保留全部安全底线并补齐双面回归测试。
- **主号与子号批量新增 / 批量删除全栈落地**：
  - 新增主号与子号批量创建及批量删除管理端接口与前端树状表格中英双语交互（支持文本批量导入、角色/代理配置、部分失败明细回显与逐项结果追踪），内置 RBAC 权限校验、代理地理探测复用与防封节流护栏，同步更新 [docs/openapi.yaml](docs/openapi.yaml) 与内置 `/docs/` 文档。

## v0.3.0-rc.10 - 2026-12-25

- **全仓顶级工程打磨（深水区边界漏洞清零、全链路 10x~100x 性能重构、Native-First 原生设备化与全仓大瘦身，非测试代码净减约 8,300+ 行）**：
  - **深水区并发、安全与逻辑边界漏洞清零**：
    - 跨租户与取件并发隔离：`poolCreateIntent` 强制钳制 `FreshOnly=true` 且在 `wait_seconds > 0` 时于创建意图/租约前先完成 `pickupAdmission` 准入占位（满额 503 零意图/租约泄漏，并由 `heldSlot`/`heldWaiter` 幂等防重复占位）；`store.CreatePoolIntent` 严格执行时间界限隔离，防止读取创建意图前的历史邮件。
    - 认证、代理隔离与急停可靠性：修复永久封号 `frozen_until=NULL` 语义、`resolveAccountEgress` 严格独立代理与 NAC fail-closed、停机阶段 `lifecyclePermit` 15s 死锁、`PanicStop` 同步联动 `CancelAllAPSWorkers` 与 IMAP `EvictAllIdleConnections()`（含 IDLE 续期急停检查）、`keepStoreChallenge` 泛型挑战生命周期注册表覆写先退役/锁外 `dispose()` 与 `atomic.Bool` 竞态防护、`runtime_http.go` 错误精确分类及 `egress_breaker.go` 升序不变量校验。
    - 缓存、存储与同步边界：凭据轮换/退休触发热缓存全量失效、`mailbox_hot_cache.go` `(epoch, aliasEpoch)` 双重令牌防竞态与 `aliasEpoch` 8192 上限防泄漏、`mailboxCoreWriteSQL` 零分配词法分词白名单防 SQL 误判、瞬态 IO 故障不再误标 `.eml` 为 `missing`、`truncateUTF8` 多字节安全截断、`alias_demand_search.go` 最小堆淘汰/重发现清旧游标/最老连续批次推进、`publicimap` 分离 `rawBudget` 与 `decodeBudget` 及双指针 Range 解析、`authFailureLimiter.reset` 保留 IP 聚合桶、`demandLimiter.wake` 事后置冷却、`webhook` 归零自动删键防 map 泄漏、`admin_inbox_search.go` 截断前正确排序、`alias_creation_jobs.go` 锁外执行、`SAPSignerPool` 冷启动 `reserved_mode` 隔离以及前端切号跨号竞态与 4 项 `useAsyncAction` 状态复位。
  - **全链路 10x~100x 核心性能重构**：
    - 存储与检索层：`ListAdminOperators` 消除 6×N N+1 查询；新增 `ListPublicMailboxMessagesSnapshot` / `GetPublicMailboxStatusCounts` 高速快照与 3 条邮箱池/Webhook 部分索引；收件箱检索落地 `EXISTS` 短路与可选 `pg_trgm` GIN 索引（含托管库无扩展 `undefined_object` 优雅兜底）；`archive_read.go` 增加 inode/mtime/size SHA-256 2048 槽缓存。
    - HTTP、协议与邮件层：按 `(account, proxy)` 隔离 HTTP/1.1 池化 Transport 与 `tls.NewLRUClientSessionCache(16)`，`runtimeInternalHTTPTransport`、`proxyGeoTransportPool` 与 `autologincode` 64 槽 LRU Transport 池复用；`secure` 热解密缓存单分片 8→64 槽并覆盖代理/密码密文；16 分片 Sharded LRU `emlPreviewCache`（64MB 预算）+ 4 并发批量预览；`admin_account_health.go` 页内解密 + 4s `singleflight`；`/dashboard/summary` 3s RBAC 隔离缓存 + 写失效；SSE `eventAuthRevision` Seqlock 锁外鉴权；`seen_worker.go` 批量预加载。
    - Sidecar 与前端渲染：`nac-signer` 升级 `--worker` NDJSON 常驻进程池 + `NACSignerPool`（保留单次与三模式兼容）、`store_http.py` 复用只读 `SSLContext`、`.so` SHA-256 元数据缓存（零绕过强校验）；前端合并单实例窄容器 `MutationObserver`、`i18n` O(1) 扁平查找、核心容器 `contain: layout style` 与 `.lg-scrolling` 滚动期剥离昂贵 SVG 折射滤镜。
  - **Native-First 原生设备化与全仓代码大瘦身**：
    - 新建虚拟设备统一采用 v3 / `sidecar_adi` / macOS 15.x 规格（完整向后兼容既有 v0/v1/v2 与 `legacy_mbp_2018`）；移除失效 `/setup/web/activate_email/_`、死 `anisetteHeadersCache`、`device_fidelity_{suite,helpers}.go`、`admin_app_passwords.go` 及 4 条零引用重复路由（同步清理 `docs/openapi.yaml` 废弃路径，保留活跃的 `/device/app-passwords`）；`compose.sidecar.yaml` 将可选兼容服务 `anisette` 移入 `legacy-anisette` profile，默认部署直启纯原生 `device-sidecar`。
    - 数据驱动瘦身：`encrypted_registry.go` 统一 14 张加密表元数据、Go 侧删除 30 个零引用死函数与重复代码；抽离 `sidecar/apple-device/common_proc.py` 与表驱动 `nac-signer` shim 注册；前端引入 `schema.js`/`coerce.js`/`useManagedPolling.js`/`useAsyncAction.js` 压缩 Normalizer 与字典（生产 JS 净减 `-5,100+` 行）、语义 CSS 变量合并消除重复选择器与 72 个死变量/87 个死类块（CSS 净减 `-3,338` 行，14 态 × 15 组件像素级零回归）。
- **全仓 87 条安全与稳定性 Issues（`#4`～`#90`）全面根治与防线加固**：
  - 全面排查并修复涵盖原生协议（SRP/GSA/MME/Store/多币种）、家庭组防封与锁顺序、PostgreSQL 存储与事务一致性、HTTP 鉴权/限流/CSRF/SSRF/脱敏/凭据安全、Sidecar C/Go/Python 安全边界、CI 依赖漏洞扫描（`govulncheck` / `gosec`）、密钥权限检查、配置安全默认值及前端交互/可达性等全部有效 Issues，同步补全回归测试与自动化安全检查。
- **全仓本地限流、出口熔断与风控冷却机制统一根治（彻底消除 `503 EGRESS_CIRCUIT_OPEN` 共享代理连坐与误冻/误拦）**：
  - **解除单号锁号连坐共享代理出口 & 启动自动清洗遗留脏熔断**：彻底移除 `applefamily.EgressBreaker.observeLocked` 中单号锁号一步熔断整个共享代理出口的 `risk_lock_cascade` 逻辑（单号锁号仅隔离该异常账号 `acct` 电路，共享出口仅在多号风控级联达阈值时阻断后台自动任务）；`RestorePersistedStates` 清洗范围扩展至所有共享出口 key 上历史遗留的 `risk_lock_cascade` 脏锁并回调同步清理数据库；新增结构化 `*EgressOpenError` 与 `IsOpenFor(identity, manual)`/`OpenError(identity)`。
  - **手动交互独立旁路 & 消除信号污染、17ms 双重记账与 409 误冻 72h**：重构 `EgressBreaker.begin(identity, true)` 使用独立 `manualBypass`/`acctBypass`（绝不抢占后台半开单探针、不受 1024 槽位满阻断；手动成功后仅清非风控 `network`/单号冷却、严格保留 `sharedRateUntil`/`rateEvents`/`riskEvents` 并触发带序号持久化）；移除 `guardEgress` 中会用中间 429 覆盖成功 `nil` 的 `replaceOnNil`，将 `guardEgress`/`guardAccountEgress` 升级为返回 `(ctx, finish, err)` 并以共享原子标记 `egressRiskGuard` 确保同链路内 `recordAccountRiskState` 最多记账 1 次（同步移除 `native_auth_finish.go` 重复调用）；停止将 `DELEGATE_HTTP_409_ICLOUD_UNSUPPORTED_DEVICE` 写入 72h 账号冻结、在 `accountRiskPause` 放行历史态并新增 `store.ClearUnsupportedDeviceRiskStates` 于启动阶段幂等清理历史误冻记录；`WaitSensitiveOpPace*` 与 `checkAccountEgressAvailable` 对手动交互全面豁免。
  - **严格隔离手动交互与后台/批量流量边界**：新增 `netproxy.WithoutManualEgress(ctx)`；管理端中间件 `adminAPIManualEgress` 仅对写操作（`POST`/`PUT`/`PATCH`/`DELETE`）及显式 `GET ?refresh=1/true` 注入手动标记（普通只读 `GET` 绝不误标）；全部后台异步与批量任务执行器入口（批量作业、批量建/删别名、邮箱池退役/对账、设备能力刷新、自愈巡检与默认同步队列）统一显式剥离 `WithoutManualEgress`。
  - **后台自动登录按代理路由隔离冷却 & 手动按需穿透退避**：将 `hmesync` 全局 `bgAutoLoginCooldownUntil` 重构为按代理路由键 `routeKey` 隔离的 `bgAutoLoginRouteCooldowns`（锁外解析路由、惰性过期清理 + 1024 容量上限），`acquireBackgroundAutoLoginPermit` 在抢占并发信号量 `sem` 前等待前台认证与同路由冷却（抢槽后二次复查不满足即释放 `sem`），彻底杜绝单出口 429 连坐其他代理账号；在 `store.AccountAutoLoginDemand` 新增 `BypassBackoff`（清 `next_attempt_at` 唤醒 `retry_wait -> idle` 同时严格保留 `failures`/`last_error_code` 且不越权清 `needs_action`），`hmesync.requestHMEConnection` 对手动按需操作穿透旧后台退避不再误报 `HME_CONNECTION_RETRY_WAIT`。
  - **根治家庭组风控查询 `SQLSTATE 42703` & 打通手动同步穿透自愈隔离**：重写 `store.ListFamilyGroupAccountIDs` 改查真实存在的 `apple_family_snapshots.members_json`（异常/空快照安全降级、复用 `ResolveFamilyMembers` 按 `icloud` 唯一身份反查排序去重），并强制输出 SHA-256 脱敏稳定指纹 `family:<hex16>`（零明文 AppleID 泄露）；`syncer.QueueAccountSync` 对非手动隔离账号入队前置拦截返回 `ErrAccountQuarantined`，单号手动同步通过 `Server.SetManualSync` 穿透目标账号自身隔离并在成功后自动恢复健康态（严格保护共享收件器所有者独立隔离）。
  - **全量防封/熔断/冷却响应透出 `Retry-After`、精确原因与前端无损展示**：统一 `EGRESS_CIRCUIT_OPEN`、`ACCOUNT_RISK_FROZEN`、`FAMILY_RISK_OBSERVE_COOLDOWN`、`ANISETTE_REPROVISION_RATE_LIMITED`、`SELF_HEAL_COOLDOWN` 透出 `Retry-After` 响应头、剩余秒数中文原因与结构化 `details`（`ACCOUNT_SELF_HEAL_ISOLATED` 映射 `409`）；`web/src/utils/twoFactorCopy.js` 补齐自愈隔离与冷却词条并在中文下优先保留服务端精确原因与剩余时间，英文下按 `retry_after_seconds` 追加倒计时。
  - **补齐 4 套端到端专项回归测试**：新增 `internal/applefamily/egress_antiban_unification_test.go`、`internal/hmesync/route_cooldown_and_demand_test.go`、`internal/httpserver/manual_egress_antiban_errors_test.go` 与 `internal/syncer/manual_self_heal_test.go`，同步完善 `internal/netproxy/egress_pacer_test.go`、`internal/store/{antiban_extended_test.go,antiban_guard_test.go,auto_login_test.go}` 与 `web/src/utils/twoFactorCopy.test.js`。

## v0.3.0-rc.9 - 2026-12-25

- **彻底根治高频 Apple HTTP 429 限流与后台 13~15 分钟自动重登风暴（5 项底层协议与调度根因修复，零人为睡眠/本地排队补丁）**：
  - **消除一次性 Anisette OTP (`X-Apple-I-MD`) 静态复用**：在 `applenative.ICloudMailSetupClient` 新增 `SetHeaderSource` 动态头源，`doRequestSpec` 每跳现取新鲜一次性 `X-Apple-I-MD` 并剔除易过期 Anisette 静态头；写后 `303` 重定向取头失败时返回安全未确认错误防止双写；`applefamily` 全链路首邮设置与尾部 `LoginDelegatesWithRegion` 均接入动态 OTP（无 sidecar 时平滑回退）；已有合法 `@icloud.com` 且无需条款时跳过冗余探测，原生与 Web 桥接可用性探测统一封顶最多 3 个候选；429 诊断日志对邮箱和动态 ID 路径段做自动脱敏。
  - **原生登录落盘与首邮自动开通彻底解耦**：原生会话认证成功后若首邮自动开通遇到可降级错误（如 429 或上游服务暂不可用），不再回滚丢弃已认证原生会话（保留 `authenticated` 并在 `DeviceOnboardResult` 与 `Verification` 双写透传 `mailbox_bootstrap_warning`）；存在首邮降级告警时禁止误切 `ReceiveModeNative`，对条款挂起、账号动作、锁号、身份冲突等不可降级错误严格透传不吞错；将 `verifyNativeCode` 的 `guardEgress` 绑定至挑战派生前的操作上下文，消除并发取消竞态并确保单次精准风控记账。
  - **修复 `demanded_at` SQL 永不清零与 13m/15m 后台自动重登永动机**：修正 `store.SaveAccountAutoLoginState` 的 `ON CONFLICT` 原子清零已满足的 `demanded_at`（保护并发写入的更新需求不丢失）；统一 `hasUnsatisfiedChannelDemand`、`channelDemandPending`（纳入 `lastAppleAccountConfirmation`）与 `automaticLoginDormant`，彻底停止 Native-First 与静默 `on_demand` 账号的 13m 提前密码续登及 15m 过期自动重登循环，同时无损保留 Webmail 保活、Cookie 静默周期刷新与纯 Web 30 分钟显式管理恢复。
  - **消除只读转发查询与原生健康态误唤醒双 Web 通道（消除 `-900007` 碰撞）**：从 `hmesync.LoadForwardingTargets`、`UpdateAccountForwardTo` 与 `httpserver` 的 `GET /forward-routes` / 切换路由摘除无条件 `MarkExplicitManagementDemand`，仅在 `BeginReachableEmail` / `VerifyReachableEmail` 显式唤醒；`explicitConnectWebSupplement` 在原生通道已认证且非 Webmail 时不再滥拉冗余双 Web 通道。
  - **全 HTTP 429 出口统一 `Retry-After` 与前端精准提示**：统一管理端全量 429 响应写入真实 `Retry-After` 响应头，中英文错误码与前端文案清晰区分 `HME_CONNECTION_RETRY_WAIT`（本地自动连接冷却）与 `APPLE_RATE_LIMITED`（Apple 上游限流），并在前端设备接入全部 4 条完成态路径以非阻断提示展示 `mailbox_bootstrap_warning`。
  - **根治 iCloud 首邮「获取推荐邮箱为空」与「检查可用性 / 开通首邮」必吃 HTTP 429，并消除「一键连通全部通道」冗余/并发撞车**：基于实证日志确认旧原生 Basic Auth 回退端点 `setup.icloud.com/setup/web/{check_availability,activate_email}` 已被 Apple 无条件 429 拒收，且 `setup/web/email_suggestions` 返回空 `suggestions:[]` + `usernameErrorCode:-1` 时须交由已建 WebAuth MCCGateway 通道承接；彻底移除 `applenative.CheckEmailAvailability` 与 `ActivateEmail` 的废弃老端点回退，完善 `setupWebEmailSuggestions` 空建议桥接判定与 `ActivateEmail` 写前 400 / 写后 `explicitReject` 的 `activationPreWrite` 状态收敛（杜绝误锁 `mail_setup_progress="unconfirmed"` 30 分钟）；在 `applefamily.ActivateICloudMailSetup` 优先复用现有 Web 会话查推荐、`CheckICloudMailAvailability` / `CreateICloudMailAddress` 零多余原生探测直通 Web MCCGateway；同时优化前端「一键连通全部通道」（`AccountDetailView.vue` / `AccountReadinessCard.vue`），跳过已就绪家庭与 HME 通道、同步 `connecting` 状态防止并发抢跑 Store 登录并复用就绪度快照消除结尾重复 `GET /readiness`。
  - **补齐 6 组专项回归测试**：新增 `internal/applenative/icloud_mail_setup_header_source_test.go`、`internal/applefamily/icloud_mail_setup_bridge_fallback_test.go`、`internal/applefamily/native_mailbox_bootstrap_429_test.go`、`internal/hmesync/auto_login_rootcause_test.go`、`internal/httpserver/admin_429_and_forwarding_test.go` 与 `web/src/utils/twoFactorCopy.test.js`，同步扩充 `internal/store/auto_login_test.go`。

## v0.3.0-rc.8 - 2026-12-25

- **修复启用全局默认兜底代理或单账号独立代理时新账号接入必报 `DEVICE_SIDECAR_NODE_UNKNOWN` / 502 的根因**：
  - **单节点 Sidecar 池智能回退与多节点严格 fail-closed 隔离**：在 `applenative.DeviceSidecarPool` 新增 `HasSingleDefaultNode()`，修正 `applefamily.Service.selectedSidecar` 在未命中显式 `DeviceSidecarEgressGroups` 映射时直接拿 71 位代理指纹哈希（`egress:<64-hex>`）查找节点名导致单节点部署必然失配的问题；仅当节点池仅含 `"default"` 单节点且未配置显式出口路由表时回退 `"default"`（由 `accountSidecar` 按请求强制透传 `proxy_url`、`upstream_proxy_url` 与 `require_proxy: true` 保持严格出口隔离），混合多节点池（即便包含 `"default"`）或启用显式路由表时对未映射代理仍保持 fail-closed 拒接且不持久化错误亲和。
  - **补齐 Sidecar 路由与代理错误码映射**：在 `httpserver.Server.writeAPSError`（及共享该错误映射的 `writeDeviceFirstError`）中显式映射 `ErrSidecarNodeUnknown`（`503 DEVICE_SIDECAR_NODE_UNKNOWN`）与 `ErrSidecarProxyRequired`（`400 DEVICE_SIDECAR_PROXY_REQUIRED`），避免将配置/节点路由错误误包装为 `502 FAMILY_UPSTREAM_REJECTED`。
  - **补齐完整回归单测**：新增 `internal/applefamily/sidecar_pool_selection_test.go`（覆盖全局代理/独立两跳链代理透传、直连回归、混合多节点与单节点显式路由表 fail-closed、显式坏映射及既有亲和保留共 9 组子用例）与 `internal/httpserver/admin_aps_error_test.go`（4 组子用例）。

## v0.3.0-rc.7 - 2026-12-25

- **修复已激活 iCloud+（如 50G 付费账号）在无真机 NAC 证明部署下原生登录误报 `invalid_mac_identity / 3005`**：
  - **无证明 `3005` 优先级降权与精准保底**：区分“侧车未配置真机硬件加密（`HasNAC=false` 且非 OABS 配置错）”与“已携带硬件证明仍被 Apple 拒绝（`HasNAC=true`） / OABS 配置错误（`nac_oabs_account_mismatch`、`nac_oabs_shared_disabled`）”；标准开源部署无真机 OABS 时，`/setup/signin/v2/login` 探测返回的无证明 `3005` 不再覆盖 `v1 LoginDelegates` 返回的真实业务状态（如 `NOT_ACTIVATED`、`MOBILEME_STATUS_1`、`STATUS_3001`），仅在无具体业务错误码时保留诊断信息。
  - **打通无证明场景网页条款与首枚 `@icloud.com` 邮箱兜底链路**：允许普通无证明 `3005` 触发 `BridgeAcceptTermsPre2FA` 网页条款确认，并在条款确认后重登成功时统一执行原生首邮检查与单次受保护（`didRunWebMailboxBootstrap`）的网页首邮建箱兜底，避免双倍 Web 2FA 与无限重试；同时严格拦截 OABS 配置错与有证明 `3005` 走降级，防止误掩硬件配置问题。
  - **跨区分区保真与精准跨区重试**：在 `nativeChallenge` 中持久化用户所选区域（`global`/`cn`），2FA 回调执行 `finishNativeLogin` 时自动恢复分区上下文；新增 `LoginDelegatesWithRegion` 并统一 `LoginDelegatesWithRegion` / `LoginDelegatesPrefpane` / `LoginDelegatesV2` 与 `PrepareNativeAccountTerms` 的跨区重试判定——仅在非终态模糊拒绝（且带 NAC 时绝不白耗二次 `RefreshNAC`）时尝试跨区或重定向，遇到明确业务拒绝立刻停步；同步优化默认 `3005` 中文排障提示并补齐完整竞态与端到端回归单测。
- **修复一键连接 App Store 无法自动通过本机 2FA 回归**：将 Store 统一 User-Agent 从 `Configurator/2.21` 回调至与 `device_persona.go` 对齐的 `Configurator/2.18`，避免 Apple `bag.xml?ix=6` 切往拒收 `password+6位码` 的 `auth.itunes.apple.com/auth/v1/native` 端点；在 `RestoreFrameworkState` 中自动清理历史 `Configurator/2.21` 与 `auth.itunes.apple.com` 陈旧缓存以强制重拉 `buy.itunes.apple.com` 路由；为自动本机 2FA 回落手动输入补充脱敏结构化告警日志 `STORE_AUTO_LOCAL_CODE_FALLBACK`。
- **修复 `ANISETTE_NOT_CONFIGURED` 升级死锁与未配置边车排障体验**：在 `inspectSidecarDeviceBootstrap` 与 `ensureDevice` 中解除“历史 `remote_v3` 账号在旧 Anisette 下线后即使已启用 `device-sidecar` 仍拒绝迁移”的死锁，保留原硬件标识平滑迁移至 `sidecar_adi`；在 `StartDeviceOnboard` 建号前前置拦截未配置原生服务避免白建删账号；优化 503 `ANISETTE_NOT_CONFIGURED` 中文提示，明确区分“未启用边车（附构建与 `compose.sidecar.yaml` 启动命令及高级兼容接入指引）”与“历史远端 Anisette 不可用”。
- **修复 Sidecar 代理围栏阻断 Apple APNs `5223` 导致代理账号添号报 `502 DEVICE_SIDECAR_FAILED`（零公网直连泄露架构重构）**：重构 `sidecar/apple-device/fence.c`、`store_http.py` 与 `server.py`，由本地回环 HTTP CONNECT 代理桥（IPv4 `127.0.0.1` + IPv6 `[::1]` 双监听，带 `apns5223` 桥缓存隔离与 Apple APNs 目标白名单）承接 `provision-aps` 流量，`fence.c` 在 `connect()` 拦截到 Apple APNs（`17.0.0.0/8`、`::ffff:17.0.0.0/104`、`2620:149::/32`、`2403:300::/32`）的 `SOCK_STREAM` TCP `5223` 时透明改道本地代理桥并发起无多读 `HTTP CONNECT` 隧道（支持 HTTP/HTTPS/SOCKS5 及两跳链式代理，超时或拒绝时 fail-closed 且绝不降级直连），所有非隧道 `5223` 与其他公网/UDP 目标一律返回 `EACCES`；同步修复 `store_http.py` 的 RFC 9110 裸 IPv6 `CONNECT` 方括号格式与 RFC 1928 SOCKS5 IP 字面量 `ATYP` 编码缺陷，以及 `server.py` 在 `worker_provision.py` 非零退出且 `stderr` 为空时的安全 JSON `error` 提取与敏感信息脱敏保护。

## v0.3.0-rc.6 - 2026-12-24

- **纯 Go 开源 NAC 引擎、OABS 账号隔离与原生激活/条款协议加固**：基于 Apache-2.0 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid) 纯净室移植纯 Go `nac-signer`（默认 `SIDECAR_NAC_MODE=pure`，零闭源 NAC 二进制依赖），无缝融入 `scripts/stage-and-build-sidecar.sh --fetch --build` 一键离线构建与 `compose.sidecar.yaml` 只读 OABS 文件挂载；新增 `SIDECAR_NAC_OABS_ACCOUNT_KEY` 进程级账号绑定与首号自动隔离机制，防止跨号串用硬件证明；修复 `apple_native_nac_platform_uuid_mismatch` 假告警与 Apple `3005` / `invalid_mac_identity` 报错定位，强化原生账号未激活态（`statusCode=4` / `accountStatusCode=4`）识别、防误清 HME 不可用标记及多 Host 条款回执 Cookie 合并隔离，补齐端到端回归单测。
- **全局默认兜底出口代理（免重启热生效）**：新增管理端接口 `GET/PUT /{admin_path}/api/v1/system/antiban/default-proxy`、`POST /{admin_path}/api/v1/system/antiban/default-proxy/test` 及安全中心配置卡片，并支持环境变量 `ICLOUD_API_DEFAULT_PROXY_URL` / `ICLOUD_API_DEFAULT_UPSTREAM_PROXY_URL` 兜底；未配置独立代理的账号默认统一经由全局出口访问 Apple（单账号独立代理始终优先），支持两跳链式代理、密文存储、掩码展示与一键 iCloud / GSA / 五维出口画像测试。
- **Liquid Glass 2026 视觉重构与桌面百分比缩放引擎**：全面更新双主题环境壁纸并完成低眩光柔化调优，重构清透 / 雾透 / 实色三档玻璃光学层次（浅色雾透通透度精调 +30% 且表格固定列保持高不透明防透字），新增登录与登出双向棱镜过渡动画、专属品牌 SVG 与全套 Favicon，修正邮箱池操作列对齐与动效收敛；将「界面密度」重构为真正可缩小的 **「界面缩放」**（`自动 / 65% / 75% / 85% / 100%`），1K 屏默认 `75%`（`12px`）、2K+ 屏默认 `85%`（`13.6px`），基于全站 `rem` 与 `VirtualDataTable` 比例引擎精准等比缩放且不破坏弹出层定位，自动兼容迁移旧版 `compact` / `standard` / `comfortable` 本地缓存。
- **中英双语 README 重塑与发布文档同步**：重新梳理并优化 [README.md](README.md) 与 [README.en.md](README.en.md) 的视觉层次与渐进式部署体验（核心 3 步快速上手 + Sidecar 与真机 NAC 可选折叠说明），同步更新 `VERSION`、`web/package.json`、`compose.offline.yaml`、`DELIVERY.md`、`docs/REFERENCE.md`、`docs/openapi.yaml` 与内置 `/docs/` 使用说明。

## v0.3.0-rc.5 - 2026-12-23

- **Sidecar 公开上游一键拉取校验与纯上游源码独立构建套件（零专有二进制入库）**：新增 `scripts/fetch-sidecar-assets.sh`、`sidecar/apple-device/sap-helper/cmd/fetch-assets` 与 `scripts/stage-and-build-sidecar.sh --fetch --build`，公开仓库保持轻量化不打包任何 Apple 专有或大体积第三方二进制，部署者一行命令即可从 OpenBubbles Release、PyPI Unicorn 与 Apple 官方 CDN 拉取并完成全部 7 个运行组件的逐字节 SHA-256 强校验与本地镜像构建（若本机 `/opt/icloud-mail-vendor/sidecar` 已有缓存则直接离线复用）；同步附带 `sidecar/apple-device/build-upstream/`（OpenBubbles `v1.15.0+205` + `rustpush` + `apple-private-apis` 与 Unicorn `2.1.4` 纯源码独立编译脚本），在运行时（`bridge.py` / `server.py` / `store_sap.py` / `unicorn/cache_runtime.go` / `Dockerfile`）完整打通 `SIDECAR_LIBRARY_SHA256`、`SIDECAR_UNICORN_LIBRARY_PATH` 与 `--custom-openbubbles-so` / `--custom-unicorn-so` 源码自编译替换能力；移除 `compose.sidecar.yaml` 中会覆写自编译镜像 `ENV SIDECAR_LIBRARY_SHA256` 的空默认值，并修复 `--from-base-image` 叠加构建漏编 `nac-signer` 及 worker 默认参数漂移问题。
- **单挂公网 Anisette 502 精确诊断、编排修复与 CI 卫生拦截**：新增 `ErrAnisetteEnvMismatch`（映射接口错误码 `ANISETTE_ENV_MISMATCH` 与结构化日志分类 `anisette_env_mismatch`），针对单挂 `dadoum/anisette-v3-server:latest` 被 Apple `midFinishProvisioning` 返回 `-29003`（`environment mismatch`）拒签的场景给出明确中文排障指引；将 `compose.sidecar.yaml` 中 `anisette` 的 `pull_policy` 从 `never` 修复为 `if_not_present`；修复容器内 `/usr/share/licenses/icloud-mail/sidecar` 目录权限与回退构建时缺失 `THIRD_PARTY_NOTICES.md` 的缺陷，补齐第三方溯源与许可清单，并在 CI 归档卫生检查中新增大二进制与专有资产拦截。

## v0.3.0-rc.4 - 2026-12-23

- **多层稳定性保护、独立虚拟设备自动生成与家庭组/转发闭环修复**：新增虚拟 Mac 机型与设备码自动生成、两跳链式代理与五维出口体检、Safari/NSURLSession TLS 指纹仿生（支持 `ICLOUD_API_APPLE_TLS_PROFILE=stdlib` 一键回退）、Sidecar 代理围栏与持久化出口级联熔断、一键全局急停与风控自检驾驶舱；修复 Apple 家庭组退出/移出（切换 macOS 原生 JSON 端点并立即刷新主子号归属树）、入组共享存储确认、跨区分区误杀与 HME 原生转发 421 认证态自动换新自愈，手动创建完全豁免预热与 429 冷却限制。
- **邮件归档与元数据自动清理策略、自愈止损隔离及运行安全加固**：新增持久化 `mail_archive_policy`（`PUT /{admin_path}/api/v1/system/resource-governance/policy` 及中英双语资源治理配置面板），支持独立单飞后台维护循环、零锁表局部索引清理已淘汰全文正文（保留检索索引与每别名保底条数）、终态批量任务与待归属记录清理及多层递归孤儿 `.eml` 安全回收；修复 `account_self_heal` 失败上限与瞬态退避，对自动创建与低优快照实施无死锁隔离并在凭据/会话恢复后自动解锁；落地按需纯 Web 闲置账号三处联动静默与无原生 Provider 空库 10 分钟自适应休眠退避；新增启动期敏感密钥文件 `0600` 兼容巡检（`:ro` 卷与只读 worker 降级 `WARN`，支持 `ICLOUD_API_STRICT_SECRET_PERMS` 强校验）、`/admin/operators` 与 `/admin/grants` 双入口共享防垂直提权校验、独立用户名错密限流与分页友好凭据导出限流、统一 `ICLOUD_API_DB_MAX_OPEN_CONNS` 连接上限透传、IMAP 静默跳过可观测日志及出站轮询随机抖动。
- **邮箱池自动入池与全站统计口径统一**：打通启用主号默认自动入池补入与项目级实时可用/已用/历史累计全景统计；对齐邮箱池、意图取号、计费对账、运营概览与运维监控指标口径，消除“已入池/未入池”与“按需领号”废弃统计漂移。
- **液态玻璃 60fps 渲染性能优化与界面修复**：保留 Liquid Glass 视觉质感并大幅降低合成层与滚动开销，修复密钥轮换向导第 4 步弹窗溢出问题。
- **社区渠道集成、限制许可声明与发布规范化**：新增中英双语官方 QQ 群与 Telegram 交流群入口并移除第三方推广链接；统一同步全版本 `MIT-style + No Anthropic / No Claude` v1.1 限制许可声明（`LICENSE` / `NOTICE.md` / `README*.md`）；统一 `Dockerfile` / `compose.build.yaml` 全球默认软件源，补齐 `compose.yaml` 与 `.env.example` 环境变量透传契约，完善 `SECURITY.md`、`CONTRIBUTING.md`、GitHub Issue/PR 模板与 CI 自动化检查工作流。

## v0.3.0-rc.1 - 2026-12-19

- **纯 PostgreSQL 32 分片高性能引擎、Device-First 硬件证明集群与家庭组 iCloud+ 闭环**：彻底移除历史 SQLite 双库兼容层，全面切换为纯 `pgx/v5` PostgreSQL 存储底座（统一迁移账本演进至第 35 步），落地 32 分片无锁竞争邮箱池认领、`LISTEN/NOTIFY` Epoch 热缓存与邮件归档 Group-Commit 批落盘；打通 `apple-device-sidecar`（ADI 虚拟设备签发、FairPlay SAP 签名、NAC 硬件证明池）与一号一独立虚拟 Mac 自动引导，实现 APS 推送长连接实时秒批二次验证、离线 6 位设备验证码生成，以及已停用账号按原生设备登录态智能保持在线分流（已登录停用号保持设备验证在线且暂停业务零报错，未登录停用号自动释放后台租约与连接）；闭环 78 国 Persona 路由、礼品卡充值、iCloud+ 开通与家庭存储共享、主子号 6 人组可折叠树状列表（前置角色与地区徽标）、账号池一键拉入子号、HME 原生转发目标切换与双通道 23+/h 自动产号，Store 与网页辅通道全面支持按需待命与自动自愈。
- **可配置远端源的在线系统版本更新中心与 Liquid Glass 双缓冲零闪烁重构**：新增系统版本更新面板与管理接口 `GET/PUT /{admin_path}/api/v1/system/version`，支持持久化自定义公网 HTTPS 远端更新地址（兼容 GitHub / Gitea / Forgejo 仓库与私有预发布 JSON 清单源，未设置时自动回退默认官方源），内置公网 IP 钉死防 SSRF、`SHA256SUMS` 校验、二进制自更新/回滚与 Docker Compose 一键热升级指令生成；前端落地 SWR 分组精准失效、双缓冲 SVG 折射透镜与按需自动挂载减负、全站统一滚动条及审批/操作状态即时刷新，并全量清理仓库测试套件、基准压测脚本与开发残留。
- **Muse 令牌表落地、原生辅助网页热备保活、家庭存储来源切换与中英双语本地化（Wave 20）**：严格对照 `glass-tokens-20261209` 收敛全站圆角阶梯（`8/10/12/16/20/24px`，零 `>=32px` 数据卡）、容器内边距（`>=16px/24px`）、`-60°` 方向性 1px 边缘高光、折射路径 `2–4px` 低模糊清透透镜、双主题文字承载面 `alpha >= 0.60` 及每视口 `<=5` 玻璃面零嵌套预算；新增家庭组子号存储来源切换 `PUT /{admin_path}/api/v1/accounts/:id/family/storage-source`（共享池/个人免费空间本地策略覆盖、同名成员消歧与 iCloud+ 计费续期同源关系展示）、原生虚拟受信设备辅助网页会话后台周期保活与手动立即保活接口 `POST /{admin_path}/api/v1/accounts/:id/web-session/keepalive`；实现中英双语（`zh-CN` / `en-US`）全站语言包、顶栏切换入口、随语言切换的日期数字格式、保持冻结三键信封契约的 API 错误双语本地化，以及零敏感原文泄露的白名单目录化实时事件具体摘要；修复移动端吸顶顶栏防重影、回到顶部显隐、`el-table` 与 `VirtualDataTable` 首列冻结、全站内部标识（`claim_`、`acc#`、`snake_case`、原始 API 路径、长 UUID）脱敏及客户端取消 `499` 状态码。
- **制作人级对抗审计闭环、并发读连接池治理、全文验证码检索与网页冷备诚实标注（Wave 17n–19）**：治理管理端高并发只读聚合连接竞争、表达式索引（`aliases_normalized_address_idx`）与邮箱池回收独立超时熔断；新增归档邮件全文关键词/OTP 搜索索引、登录校验幂等自动刷新重提、按需同步横幅本地时区对齐、同一源邮件归档幂等去重与多段数字后缀 Apple HME 中继发件人还原（保持收件人 `To`/`Cc` 原址不变及 RFC 5322 带引号本地部分/UTF-8 8KiB 路由头边界解析）；统一全站邮箱池（在库占用 vs 累计核销/退役租约）、家庭共享存储池跨账号去重聚合、SLA 完整分母与不剔除尾延迟的真实 P95、常驻定时守护任务与到期队列拆分、18 加密业务域在用/空域分离与敏感环境变量/表列名脱敏、设备共享身份保真度扣分、只读巡检免刷屏审计及在线会话清单管理；落地网页热备通道冷备状态枚举（`standby` / `revoked` / `expired` / `not_configured`）与新鲜度门；完成桌面真实页面圆角超椭圆 Snell 折射可视增强、双主题环境画布降饱和、主题持久防回跳、生产命令面板自动关闭与调试实验室入口移除，以及 390px 移动端吸顶防重影、回到顶部防压字、导航抽屉显式关闭钮与宽表横向滑动提示，同步更新 [docs/openapi.yaml](docs/openapi.yaml)。
- **Liquid Glass v2.0 斯涅尔物理折射引擎与四层正交材质升级**：全面升级 [Liquid Glass 材质规范](docs/LIQUID-GLASS-SPEC.md) 至 v2.0，落地基于真实斯涅尔折射定律（`n_air=1.0 -> n_glass=1.5`）、中心有限差分法线求解、127 点径向位移查找表（127-LUT）与动态最大模长归一化的圆角超椭圆 SDF 透镜引擎（`liquidGlassSdfLens.js` + `v-liquid-lens` 指令），彻底废弃静态水波噪声滤镜；建立四层正交材质架构（`rgba()` 半透着色 + Snell `feDisplacementMap` 几何折射 + `<feBlend mode="screen">` / `conic-gradient` 屏幕混合镜面高光 + 多重 `inset` 体积内阴影）与亮色冰晶 / 深色蓝曜同权四档场景分型（按钮 `12% / s≈110 / 0px`、顶栏 `17% / s≈100 / 2px`、卡片 `25% / s≈60 / 2|14|29px`、模态与 `Cmd+K` `35% / s≈70 / 14px`，全组合通过 WCAG AA `>= 4.5:1` 门禁），内置 Safari / Firefox 光学无损回退、`:where()` 零特异性宿主定位保护及交互式光学对比实验室 `LiquidGlassLensLabDialog`。
- **虚拟设备四维保真自检引擎**：新增纯内存确定性虚拟 Apple 设备四维保真度量化评估引擎 `internal/apple/device_fidelity_suite.go`（覆盖跨通道身份与 Persona 一致性、状态机握手顺序合规性、续期窗口与心跳熵值自然度、双通道目录对账漂移率 100 分制评分及 `authentic` / `drifting` / `degraded` 三档自动降速倍率建议，详见 [虚拟设备状态机规范](docs/VIRTUAL-DEVICE-STATE-MACHINE.md)），并完成并发归档落盘、高频 OTP / 收件箱读取及商业号池认领容量压测验证。
- **公开只读 Liquid Glass Webmail、Webhook 账本与沙盒、意图驱动邮箱池、自适应节律调度及商用对账收官（Wave 8）**：升级免登录公开只读收件台 `/inbox/view`（配 `/inbox/assets/*` 外置静态资源与严格 `style-src 'self'` 零内联样式 CSP；`/inbox` 为管理后台收件工作台路由）为响应式三栏 Liquid Glass Webmail（支持标签筛选、富文本隔离预览、一键复制验证码及附件安全元数据展示）；新增第 28 步迁移 `webhook_delivery_journal`、管理端投递流水查询与死信安全重放接口 `POST /{admin_path}/api/v1/pool/webhooks/deliveries/:id/replay`、零落库沙盒联调接口 `POST /api/v1/pool/sandbox/simulate` 及 [Webhook 签名与重放规范](docs/WEBHOOK-SPEC.md)；新增第 29 步迁移 `pool_intents` 与声明式意图取号接口 `POST /api/v1/pool/intents` / `GET /api/v1/pool/intents/:intentID`（支持幂等去重、库存紧缺有界后台补号及命中率看板）；新增第 30 步迁移 `account_adaptive_pacing` 与主号四档自适应节律调度引擎（综合近 24h/7d 建号、429/503 限流、二次验证与同步健康分动态调节建号及收信节拍，详见 [隐藏邮箱配额与节律说明](docs/HME-LIMITS.md)）；补齐 `/metrics` Bearer 鉴权保护、慢 SQL 参数脱敏日志、HTTP 读写空闲超时配置（详见 [配置与环境变量参考](docs/REFERENCE.md)）、OpenAPI 公开路由 100% 覆盖自动守卫测试、月度商用对账报表 `GET /{admin_path}/api/v1/pool/commercial-report`、密钥轮换四步向导、主号入池健康度总览条、`backup-local.sh` 管道 `SIGPIPE` 加固及已完成主钥退役后的加密驾驶舱终态展示，同步更新 [docs/openapi.yaml](docs/openapi.yaml) 与 [演进路线图](docs/ROADMAP.md)。
- **常驻 IMAP 会话连接池、单封邮件六阶段旅程追踪与主号风控自愈熔断器（Wave 7）**：新增按主号/收件源键控的常驻 IMAP 会话连接池（支持空闲复用、最大生命周期轮换、认证/代理变更即时驱逐及瞬态断连单次透明重连）与管理台分阶段收信延迟百分位指标；新增第 26 步迁移 `mail_journey_events` 与单封邮件 `mjt_` 六阶段全链路旅程追踪（覆盖上游拉取、归档落盘、OTP 提取、Webhook 入队/送达与客户端首次取件，查询接口对未授权主号统一返回掩码 404 防枚举）及收件工作台时间轴抽屉；新增第 27 步迁移 `account_self_heal` 与主号风控自愈持久化状态机（`healthy` / `quarantined` / `probing` / `manual_required` 四态流转、指数退避隔离探测、手动探测接口 `POST /{admin_path}/api/v1/accounts/:id/self-heal/probe` 及邮箱池自动隔离保护），并在观测中心交付 24h/7d 可用率 SLA 驾驶舱。
- **实时运营驾驶舱脉搏流与虚拟设备专用密码 v2 托管（Wave 6）**：新增有界 512 环缓实时事件总线 `internal/events`、15 分钟分钟级吞吐统计桶与双接口 `GET /{admin_path}/api/v1/events/recent` / `GET /{admin_path}/api/v1/events/stream`（SSE `Last-Event-ID` 断点续传、溢出 `resync` 通知与主号级 RBAC 事件过滤），前端运营驾驶舱 `/dashboard` 接入实时 SSE 长河、断线指数退避降级 30s 脉冲及零 `backdrop-filter` 矢量吞吐脉搏条；新增第 25 步双库迁移 `device_app_passwords` 与 `app2` 行绑定 v2 AEAD 加密托管（接入在线重加密、启动密文自检与第 18 列主密钥退役盘点，支持原子同步绑定主号及独占收件源 IMAP 凭据、吊销时常量时间比对安全解绑），配套本地零额外 Apple 外联的 iCloud+ 容量水位与虚拟设备身份一致性体检接口 `GET /{admin_path}/api/v1/accounts/:id/device/posture` 及受信设备详情页双卡片工作台。
- **iOS 26 Liquid Glass 全站推广、四域十二正门信息架构与视图 `< 800` 行重构**：将 3 层语义材质变量与 `useLiquidMotion` 逐层（宿主 + `::before`/`::after` 伪元素）合成预算审计门禁（单屏独立 `backdrop-filter <= 12`、数据列表行零滤镜、完整 `prefers-reduced-motion` / `prefers-reduced-transparency` 无障碍降级）推广至全部管理台视图；将原扁平导航重构为「资产域、收件与分发域、安全与门禁域、可观测与记录域」四域十二正门，新增独立一级页面 `/tasks`（任务与子项双层分页及 `?job_id=` 跨页置顶定位）、`/records`、`/observability`，保留全部旧路由带查询参数自动兼容重定向与服务端 `adminViewForPathAndQuery` 查询感知模块预加载；落地支持 `adminPath` 作用域隔离、登出自动清理、实时 RBAC 撤权主号过滤与结果精确跳转定位的 `Cmd/Ctrl+K` 全局命令面板；补齐待归属邮件必填目标别名归属、只读操作员细粒度写按钮与密钥状态接口门禁、审计 CSV 导出、归档保留期预演及项目 Webhook 批量暂停/恢复；完成 `AccountDetailView`、`AliasesView`、`PoolView`、`AccountFormView`、`TrustedDevicesView`、`LogsView` 等历史巨型视图模块化拆分，实现全站 **19/19 个 `views/*.vue` 全部 `< 800` 行**。
- **客户信任套件、归档保留期与多项目资源成本治理**：新增免登录公开服务状态页 `/status`（严格 CSP、零内联脚本）、实时状态快照 `GET /api/v1/status` 与 RFC 4287 Atom 1.0 变更订阅源 `GET /status/changelog.xml`；新增项目 `pool_` Key 配额与 24h 投递自查接口 `GET /api/v1/pool/quota`、带公式注入防护的商业用量对账导出 `GET /{admin_path}/api/v1/pool/usage-summary.csv` 与 [安全、隐私与数据可迁移承诺](docs/SECURITY-AND-PRIVACY.md)；新增 `ICLOUD_API_MAIL_CONTENT_RETENTION_DAYS` 邮件归档保留期自动淘汰引擎与管理台 `/ops?tab=governance` 多项目资源成本分摊看板（支持按天数安全收敛归档）；第二批迁移解锁 25 项 PostgreSQL 存储测试（原 48 组累计解锁 45 组，达 93.75%）。
- **数据库版本化迁移账本与灾备恢复闭环**：新增统一迁移注册表与 `schema_migration_revisions` 账本，接入 `verify-startup`、`self-check` 及 `GET /{admin_path}/api/v1/system/migrations`；配套成组备份脚本 `scripts/backup-local.sh`，修复 `docker/postgres-entrypoint.sh` 对 `forward_sources`（`archived_messages_source_identity`）归档唯一索引备份的恢复兼容校验。
- **近期邮件接口凭据加固、密钥权限巡检与协议兼容矩阵**：`GET /api/v1/mail/recent` 支持通过 `Authorization: Bearer` 或 `X-API-Key` 请求头传递长期 API Key 并接入双维度公开限流（连同公开状态与项目配额接口，公开限流覆盖增至 18 条路径、20 个 HTTP 操作），`?api_key=` 默认仅接受直达派生令牌并拒绝原始长期密钥（保留带 `2027-01-05` 到期日与 `Deprecation`/`Sunset` 响应头的应急开关 `ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY=false`）；启动与备份脚本增加 `.env` 及密钥文件非 `0600` 权限告警；新增 `go-imap/v2 v2.0.0-beta.8` 协议解析边界测试、[IMAP 协议支持矩阵](docs/IMAP-SUPPORT-MATRIX.md) 与 [API 兼容政策](docs/API-COMPATIBILITY-POLICY.md)。
- **展示级 README 与演进路线图刷新**：重构开源展示级 [README.md](README.md) 与全波次 [演进路线图](docs/ROADMAP.md)，同步更新 [docs/openapi.yaml](docs/openapi.yaml)。
- **统一分片批量任务引擎与任务中心**：新增 `batch_jobs` / `batch_job_items` 持久化引擎与全局「统一批量任务中心」抽屉，覆盖批量创建/删除隐私邮箱、批量账号同步与批量设备体检 4 类任务，支持幂等提交、分片进度游标、暂停/恢复/取消、指数退避重试、死信队列重跑及按子项主号精算的控制门禁。
- **管理端多操作员 RBAC 与审计联动**：支持管理后台多操作员生命周期治理与 `super_admin`、`ops`、`support_readonly`、`client_portal`、`custom` 角色授权，内置末位活跃超级管理员防锁死保护与停用即时踢下线，并在 `/security?tab=operators` 与 `/audit` 接入按操作员筛选及脱敏 `detail` 展示。
- **单账号资产 ROI 看板与 PG 死锁根治**：在 `/accounts?tab=roi` 新增单账号资产回报与淘汰建议看板（单次 CTE 聚合产出、验证码命中率、冷却限流次数与 5 类处置分级，联动一键批量体检/同步）；固定 `ClaimPool` 与 `UpdateAccount` 跨表加锁顺序，消除高并发 PostgreSQL 40P01 死锁。
- **虚拟设备状态机与 ~8 小时断连根治**：新增 [虚拟 Apple 设备生命周期状态机与双通道协议规范](docs/VIRTUAL-DEVICE-STATE-MACHINE.md)，打通原生 GSA/MME 与 Account Web 双通道在 `6h30m~7h00m` 确定性抖动窗口的主动静默换票、GSA Cookie 免密 SRP 刷新、无 APS 长连接续期解耦、幂等原生 HME 401 原地自愈及按需唤醒 Web 热备无感接管，并统一跨通道虚拟 Mac `DevicePersona` 指纹，同步更新 [Apple 账号续签说明](docs/APPLE-ACCOUNT-RENEWAL.md)。
- **v2 加密切换操作驾驶舱**：扩展 `GET /{admin_path}/api/v1/system/key-rotation/inventory` 输出加密列 v1/v2 覆盖率与四阶段切换门禁，在管理后台 `/security?tab=keyring` 新增 Liquid Glass 风格「v2 信封加密切换驾驶舱」。
- **安全与公开面治理**：在代码层与内嵌调用默认关闭旧版管理 API 兼容挂载（`ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT=false`，应急兼容开关保留至 `2027-01-05`）；为 14 条公开路径（16 个 HTTP 操作）接入 API Key 指纹与客户端 IP 双维度令牌桶限流（默认 `observe` 观察模式至 `2026-12-12`，`enforce` 超限返回 `429` 与 `Retry-After`），同步更新 [docs/openapi.yaml](docs/openapi.yaml)。
- **运营驾驶舱与设计规范**：新增 [前端信息架构与命名词典](docs/FRONTEND-IA-AND-GLOSSARY.md) 与 [Liquid Glass 材质规范](docs/LIQUID-GLASS-SPEC.md)，将首页 `/dashboard` 升级为接入真实数据的 Liquid Glass 运营驾驶舱样板页。
- **加密稳健性加固**：消除 `internal/secure` 中 `rowBoundAAD` 的 `panic` 路径并改为显式返回 `error`。

## v0.2.13 - 2026-11-22

### 隐藏邮箱最近 5 封邮件查看与只读分享

- 新增管理后台「收件查看」页面（`/inbox`）及全表快捷邮件抽屉，支持在隐私邮箱、主号详情与邮箱池列表一键滑出查看对应隐藏邮箱最近 5 封归档邮件。
- 支持按邮箱地址模糊搜索、输入 `root+tag@icloud.com` 自动定位根邮箱并按 `+tag` 过滤邮件、记录最近查看历史、按需手动拉取上游新邮件，以及一键复制提取到的验证码。
- 邮件阅读器采用服务端白名单 HTML 净化与前端零权限 `<iframe sandbox="">` 隔离渲染，默认拦截远程追踪图片并支持按需显式加载，可切换富文本、纯文本与信头诊断视图。
- 新增独立用途签名的 `InboxToken`（`icm_` 前缀），支持复制免登录只读分享页 `/inbox/view?token=...` 与只读 JSON 接口 `GET /api/v1/inbox?token=...`；轮换邮箱凭据后旧分享链接立即失效，且无法跨用途读取 OTP 接口。

### 分项目接码隔离与自动入池修复

- **项目级接码过滤与独立令牌**：邮箱池项目支持配置发件域（`sender_filter`）与主题关键词（`subject_filter`），内置 ChatGPT、Claude、DeepSeek、Cursor、Google、GitHub、Microsoft、Apple、Discord、Telegram、X、TikTok 共 12 组常用预设。
- **项目隔离 TXT 与限流隔离**：新增绑定 `(aliasID, apiKeyHash, clientID)` 的 `ProjectOTPToken`（`icp_` 前缀）与「下载项目隔离 TXT」，按项目独立维护取码限流桶；移除共享关联或停用项目后该导出链接立即失效，不影响同一邮箱上的其他项目。
- **扩展取码筛选参数**：`GET /api/v1/otp` 与 `GET /api/v1/pool/leases/:leaseID/code` 新增可选 `after`、`sender`、`keyword`/`subject`、`tag`/`to`、`latest`、`wait_seconds`（0–15 秒长轮询）参数；升级 OTP 提取引擎以排除 HTML 隐藏节点、内联标签粘连、URL 数字与十六进制颜色码干扰。
- **根治自动入池缺陷**：Apple 目录同步导入的历史存量邮箱标记为不自动入池，防止旧已用邮箱混入新库存；新创建与候选确认激活的隐藏邮箱在事务内即时入池；「新邮箱入池」开关切换即自动保存；「加入已有邮箱」支持 `pool_enrollable=true` 过滤与幂等提交，消除批量入池 `409 POOL_CONFLICT`。

### 并发性能、资源占用与风控加固

- 邮箱池只读路由改用共享读锁 `poolRLock`，消除「项目共用邮箱」每页最多 1000 次 `GetAlias` N+1 查询，并释放后台批量创建期间跨长时网络请求的全局凭据读锁。
- 按需同步合并单飞改为独立服务级上下文，避免首个客户端断开拖累同邮箱并发请求；`ActiveReceiver` 平滑续跑大批量分页同步并兼容不支持 IDLE 的上游；`IMAPS Idle` 基于 `UIDNext` 变化按需重拉并增加认证限流；后台维护任务定期执行归档配额回收、孤儿临时文件与过期会话清理。
- 修复主号开启代理时自动登录接码提供方的宿主机本地 DNS 泄露，代理地址原生支持 `socks5h://`；代理变更或主号删除时即时关闭旧连接池；自动登录增加连续双重验证失败熔断保护，并保留 `CompleteAccountAlias` 瞬态异常后的候选对账。

### 运行概览看板与升级说明

- 新增「运行概览」看板（`/dashboard`），集中展示主号会话健康度、隐藏邮箱收信率、邮箱池实时库存水位、最近动作审计摘要及归档存储配额一键垃圾回收；隐私邮箱页新增已选/全部凭据 TXT 文件下载，主号列表与操作审计页补充搜索及多维筛选。
- 启动时自动完成增量字段与复合索引迁移，100% 兼容已有主号、邮箱凭据、项目 Key、共享关联与邮件归档；升级前请照常备份数据库、密钥与邮件归档，详见 [邮箱池与 API](docs/POOL.md)。

完整源码比较：[v0.2.12...v0.2.13](https://github.com/t508708/icloud-mail/compare/v0.2.12...v0.2.13)。

## v0.2.12 - 2026-11-15

### 多项目共用隐藏邮箱

- 在邮箱池新增「项目共用邮箱」页签，可选择项目及已启用的 iCloud 主号，将主号下符合条件的 HME 关联到项目，分页查看、单独移除关联，并下载 `邮箱地址-----OTP 取件链接` 格式的 TXT。
- 一个 HME 可同时关联多个项目；项目原有 `used` 领取记录继续保留。新增关联不会重新领取、轮换 API Key 或改变 IMAP 凭据，重复关联只补充尚未登记的地址。
- 共享邮箱从后续独占领取库存中排除，避免重复领取导致链接失效；存在待确认领取或正在退休的地址会跳过关联。共享邮箱仍被其他项目使用时，拒绝退休删除及历史退休任务恢复中的删除操作。
- 新增管理员专用的项目邮箱列表、批量关联和移除关联 API；列表返回 OTP 取件路径，保留已有的管理员会话与 CSRF 要求，详见 [邮箱池文档](docs/POOL.md#项目共用邮箱)。

### 升级与发布

- 启动时自动创建 `pool_project_aliases` 关系表及索引，保留原有项目 Key、领取记录、主号设置及邮箱凭据；共享关联由管理员按需建立。
- 更新中英文 README、OpenAPI 和离线部署说明，提供 AMD64/ARM64 应用及 PostgreSQL 镜像、源码 ZIP、Linux amd64 离线包和 `SHA256SUMS`。

完整源码比较：[v0.2.11...v0.2.12](https://github.com/t508708/icloud-mail/compare/v0.2.11...v0.2.12)。

## v0.2.11 - 2026-11-13

### 主号独立代理

- 新建及编辑主号可开启专属代理；落地代理必填，前置代理可选，支持 HTTP、HTTPS、SOCKS5 及认证，按 `服务器 → 前置代理 → 落地代理 → 目标` 建立连接。
- 支持带协议的 `scheme://user:password@host:port` 和无协议的 `host:port`、`host:port:user:password`、`user:password@host:port`、`host:port@user:password`；省略协议默认 HTTP。
- 代理凭据由主密钥加密，编辑时留空沿用原配置，前置代理可单独清除；连通检查显示请求耗时及 iCloud 的 HTTP 状态码。
- 连通检查会区分前置与落地代理的认证、连接、TLS、隧道及超时故障，并提供对应提示；延长较慢代理的连接检查等待时间。
- Apple Account、iCloud Web 登录及保活、别名管理、Webmail、IMAP 收件与已读标记、IDLE 监听和自动登录验证码提供方均使用该主号的代理；关闭开关后直连。
- 每个主号独立维护 Apple HTTP 连接池。修改代理后更新 IMAP 共享连接与 IDLE 订阅；正在等待验证码的旧登录流程和持续执行的批量删除操作会识别设置变化。

### 邮箱池并发获取

- 邮箱池长等待取码改为由数据库按收件时间查找最新有效六位验证码，减少重复加载历史邮件及无效候选的处理开销；保留按主号复用收件连接和事件通知的机制。

### 升级与发布

- 原有主号默认关闭代理；数据库启动时自动建立 `account_proxy_configs`，不影响已经保存的收件凭据和邮件历史。
- 更新中英文 README、管理接口 OpenAPI、版本信息及离线部署说明。
- 发布应用和配套 PostgreSQL 的 AMD64/ARM64 镜像，附源码 ZIP、Linux amd64 离线 ZIP 与 `SHA256SUMS`。升级时保留原 `.env` 与 Docker 数据卷。

完整源码比较：[v0.2.10...v0.2.11](https://github.com/t508708/icloud-mail/compare/v0.2.10...v0.2.11)。

## v0.2.10 - 2026-11-13

### Apple 登录与连接恢复

- **两种验证码接收方式**：Apple Account 新通道与 iCloud Web 旧通道的人工登录支持查看受信任手机号，按需选择设备验证或指定手机号的短信，并在当前登录流程中请求、提交验证码。
- **更可靠的验证码重试**：短信验证输错后继续使用已选手机号和登录上下文；请求发送未确认时保留当前流程及上游建议的等待时间，避免重复触发。
- **自动登录遵循保存的设置**：每个主号按已保存的通道、账户区域、验证方式和接码信息执行连接恢复；需要额外选择手机号或 Apple 账户操作时提示人工处理。

### 创建诊断、邮件与库存

- **更具体的隐藏邮箱创建错误**：区分账户地址额度、创建限流和其他 Apple 响应；后台创建记录与管理接口提供相应原因，方便定位创建失败。
- **扩展多语言 OTP 提取**：识别更多语言的验证码表达方式，保留已有取码入口和收件规则。
- **查询可领取主号数量**：新增受管理员 Session 与项目 Pool Key 共同保护的 `GET <admin-path>/api/v1/pool/accounts/available`，只返回已启用 iCloud 主号的编号和库存数。数量按实际领取条件计算，排除已消费历史地址和不可用凭据。详见 [邮箱池与 API](docs/POOL.md)。
- 延续 v0.2.9 的地址防重复领取、准确库存与每批最多 50 条租约的原子确认能力。

### 安装与升级

- 更新中英文 README、OpenAPI、Apple 登录与创建说明，以及固定版本离线部署指引。
- 应用与 PostgreSQL 同步提供 AMD64 / ARM64 的 `v0.2.10` 镜像，并附源码 ZIP、Linux amd64 离线 ZIP 和 `SHA256SUMS`。
- 升级前备份数据库、密钥和邮件归档；使用现有 Compose 配置和数据卷运行 `docker compose pull`、`docker compose up -d --wait`。

完整源码比较：[v0.2.9...v0.2.10](https://github.com/t508708/icloud-mail/compare/v0.2.9...v0.2.10)。

## v0.2.9 - 2026-10-26

### 邮箱池更可靠

- **用过的邮箱不再重新发放**：即使删除本地地址后又以新编号加入，同一地址的使用历史仍然生效，避免旧邮箱被当成新库存。
- **空闲数量更准确**：邮箱列表、搜索筛选、分页总数与主号可领取数量使用相同规则，减少“显示有库存却领不到”的情况。
- **主号停用与恢复更稳妥**：恢复主号时，命中历史使用记录的旧空闲地址保持暂停分配；正常空闲、已领取、已用和暂停状态继续保留。
- **支持批量确认使用**：每次最多确认 50 个已领取邮箱，减少大量地址接入时的请求次数；原单邮箱接口继续可用。增加只读能力查询，方便客户端选择合适方式。
- **保留项目归属与原请求结果**：领取归入对应 Pool Key 的项目；重复请求不多领，旧归还请求不会影响后来领到该地址的租约。根地址的 `+tag` 收件不额外产生领取记录。
- **降低历史查找开销**：为历史已用地址增加专用索引，保留原使用记录，不在每次领取时全池整理数据。

### 目录与日常管理

- 目录同步以 Apple 当前完整目录为准，清理远端已不存在的本地地址和池成员，保留关闭后的租约历史；后台只显示正常邮箱数量。目录读取异常时不按空目录清理。
- 处理长期待确认地址阻塞后续创建的问题，保护新近未确认地址和同步期间新增的地址。
- 整理中英文 README、部署说明和文档入口，保留社区信息、原作者鸣谢及许可说明。

### 部署与升级

- 提供应用与配套 PostgreSQL 的 AMD64 / ARM64 预构建镜像，默认继续使用 `latest`，同时提供 `v0.2.9` 标签与 Linux amd64 离线镜像包。
- 升级保留主号、凭据、项目 Key、使用历史和自动计划；历史地址索引由启动流程自动建立，SQLite 与 PostgreSQL 均支持。
- 更新前备份数据库、密钥和邮件归档，保留 `.env` 与已有数据卷。新地址是否自动入池仍由各主号的“新邮箱入池”开关决定。

完整源码比较：[v0.2.8...v0.2.9](https://github.com/t508708/icloud-mail/compare/v0.2.8...v0.2.9)。

## v0.2.8 - 2026-10-22

### 过期连接可自动恢复

- **新增可选自动保活服务**：添加主号或编辑收件凭据时，可配置 Apple 登录密码、双重验证接码链接及账户区域。新 Apple Account 或旧 iCloud Web 通道需要重登时，自动提交登录并读取新验证码，减少人工反复登录。
- **只为开启的主号工作**：默认关闭，关闭时无需填写保活凭据。密码和接码链接加密保存、不回显，编辑时可留空保留或覆盖更新；停用主号、关闭开关后停止后续自动提交，人工登录优先。
- **减少无用检查与重复尝试**：取消每 30 秒扫描哪些通道需要重登，按会话失效、已知过期时间或配置变更触发。普通 429、创建配额、网络故障和上游临时异常不会作为新重登理由；重复触发不会叠加同号登录或重置重试时间。
- **失败有间隔，重启可接续**：新旧通道分别退避，连续临时失败逐步延长重试间隔，并遵守 Apple 的等待要求。密码错误、账户归属不符或账户待办暂停自动尝试，处理并更新配置后再继续。

### 日常使用修复

- 修复部分有效公网接码链接被误拦截的问题；旧验证码不会直接作为本次登录验证码提交。
- 修复部分主号目录混入其他类型 Apple 中继地址时整次同步报错的问题。旧通道校验与恢复后仍失败时，可尝试已登录的新通道读取目录，并保留原登录信息。
- 修复管理 Apple 连接弹窗打开、关闭时，页面整体左右跳动的问题。

### 升级说明

- 自动保活是**过期后重新登录的补充**，并未证明解决新通道约 8 小时后可能失效的现象，也不保证全天免登录。接码服务须能返回该主号的新验证码；IMAP 收件仍使用单独配置的 App 专用密码。
- 升级保留邮箱、凭据和自动创建计划；已有主号不会被自动开启保活。数据库自动添加保活配置与状态表，密码和链接仍需使用原密钥解密，升级前请备份数据库、密钥和邮件归档。
- Docker 默认继续使用 `latest`，同时提供 `v0.2.8` 标签、AMD64/ARM64 预构建镜像和 Linux amd64 离线安装包。详细配置见 [自动保活服务](docs/AUTO_LOGIN.md)。

完整源码比较：[v0.2.7...v0.2.8](https://github.com/t508708/icloud-mail/compare/v0.2.7...v0.2.8)。

## v0.2.7 - 2026-10-21

### 登录更顺畅

- **自动继续手机号补充提示**：登录时遇到 Apple 允许跳过的提示，新 Apple Account 与旧 iCloud Web 通道都可自动继续，对应官网“不是居住在中国大陆的中国公民？”和“不添加电话号码并继续”的操作，无需为此专门打开官网。
- **修复验证码通过后仍报错**：解决部分账号输入正确验证码后，仍反复提示“Apple 账户需要完成条款确认或其他账户操作”的问题。
- **修复登录中的服务异常提示**：兼容 Apple 登录修复页面的新地址，避免正常页面跳转被显示成“服务暂时不可用”。同时补齐旧通道的登录参数，使两个通道各自使用正确的登录流程。
- **继续信任设备**：处理完提示后继续完成设备信任。如果后续连接暂时失败，保留已经取得的信任结果，供下次登录复用；是否再次要求验证码仍由 Apple 决定。

### 使用说明与升级

- 本轮受控验证中，新旧通道均已完成真实登录，用户确认恢复正常；补充对应的自动化回归测试。
- README 补充自动创建每主号每小时最多 23 次、预留额度的原因，以及新通道约 8 小时后仍可能需要重新登录的已知限制。**本次没有解决这一长时失效问题**。
- 自动处理仅适用于 Apple 明确允许跳过的手机号补充提示；强制绑定手机号、条款更新及其他待办仍需按 Apple 页面提示处理。
- Docker 默认继续使用 `latest`，同时提供 `v0.2.7` 标签、AMD64/ARM64 预构建镜像和 Linux amd64 离线安装包。升级保留原有配置、邮箱、凭据与自动计划。

完整源码比较：[v0.2.6...v0.2.7](https://github.com/t508708/icloud-mail/compare/v0.2.6...v0.2.7)。

## v0.2.6 - 2026-10-16

### 修复与优化

- Apple Account 保活按到期主号独立执行，同号最多一个在途任务并跨轮去重；取消固定 4 个全局名额，一个主号的慢请求或操作等待不占其他主号的名额。保留每号 4～6 分钟随机计划、25 秒执行上限、持久化退避与明确失效停止规则。
- 只读目录增加 Apple Account 补充通道：优先使用 iCloud Web，仅在该通道登录缺失或认证失效时尝试已保存的新通道；限流、服务故障和响应结构错误沿原路径处理。目录转发归属、账户身份及重复项校验保持严格，目录缺项不删除本地地址，停用、删除和创建前后核验继续使用既有流程。
- 连接管理显示最近成功续期、下次计划与失败重试时间，区分暂时退避和需要重新登录；状态读取仅访问本地记录，响应只包含公开连接元数据。
- 共享取件取消同主号 64 个在途及全站每秒 100 次的一刀切限制；不同隐藏邮箱复用主号收件，HTTP 入口改为有界等待，并为普通读取预留容量。
- 并发、队满与排队超时返回可重试的 `503 PICKUP_BUSY`；429 用于刷新速率超限。同 root 额度内并发读者共享同步，完成与取消只释放自身引用，不重置冷却。
- Pool 取码本地复验改用共享读锁，避免所有读请求串行；保留凭据轮换、租约释放与退役复验。首次同步耗尽等待预算时执行最终本地读取，返回新码或正常 `no_code`。
- 冷恢复按服务端日期定位时间窗口，再按 UID 分页，不再丢弃最后 128 封以外的本次新信；窗口起点与游标同事务持久化，跨批次及重启继续。新增 SQLite/PostgreSQL 一致、幂等的 `imap_active_windows` 表，完成后清除；不下载窗口前的历史正文。
- 修正文档中的批大小：服务入口为每批 128 条 UID，底层库默认 32；批大小限制单次处理量，不限制隐藏邮箱并发数量。

- 后台 Pool 项目列表复用已加载数据，减少切换和刷新时的重复请求；补齐加载状态、窄屏表格滚动和无障碍提示。管理页面禁止代理改写响应，保留本地 JS/CSS 与原主题。

### 验证与升级

- 离线 TLS IMAP 夹具覆盖 200 个 root 共享收件、冷启动与连接复用；测试环境冷取件约 1.20 秒、复用读取约 3 毫秒，属于本地夹具结果。实际 Apple 网络与投递耗时另受上游影响。
- 保活验证覆盖 32 个主号同时到期、同号跨轮去重，以及前 4 个主号等待各自操作锁时第 5 个仍可执行。只读目录验证账户身份、转发归属、错误分类和缺项不删除。
- 以实际发布内容导出的隔离源码通过 Go 全套测试、全套 `go vet`、保活及目录重点 race 检查；前端 248 项测试与 Vite 构建通过。
- 新增 `imap_active_windows` 持久化最近收件窗口，SQLite 与 PostgreSQL 迁移一致且幂等；升级保留数据库、密钥、邮件归档和创建计划。创建、退役与删除继续沿用原合同。
- Docker 默认继续提供应用与配套 PostgreSQL 的多架构 `latest`，并提供 `v0.2.6` 标签及 Linux amd64 离线镜像包。升级前备份数据库、密钥与邮件归档。

完整源码比较：[v0.2.5...v0.2.6](https://github.com/t508708/icloud-mail/compare/v0.2.5...v0.2.6)。

## v0.2.5 - 2026-10-16

### 修复与优化

- 修复网页按需收件已保存正文重建版、随后 IMAP 获取相同 UID 的完整 MIME 时，出现 `stage mailbox archive: archived message identity conflicts with an existing file` 并导致整个批次提交失败的问题。仅在非空 Message-ID 一致、旧文件大小和校验和正确且具有网页重建标记时允许升级；完整原文使用独立不可变路径，事务成功后清理旧投影。
- 归档升级保留原归档 ID、邮箱本地 UID 与取码记录；后续网页读取不会覆盖完整原文。原始 MIME 内容冲突、损坏文件及身份不一致继续报错，失败不删除已提交文件，不推进增量游标。
- 同一增量批次的匹配正文合并为一次 UID FETCH，减少逐封网络往返。服务入口每批最多处理 128 条 UID（库默认 32），保留正文大小限制、超大邮件元数据与逐批原子提交；不支持批量读取的服务器保留逐封回退，取消或失败清理已暂存文件。
- 手动单次与批量创建按实际选择的通道确认待处理候选。新通道已过期时可使用旧通道，已知来自新通道的候选不再阻塞旧通道；同通道或来源不明的候选仍先确认，身份、容量和转发目标检查保持。

### 验证与升级

- SQLite 与隔离 PostgreSQL 验证网页投影升级、邮件身份保持及事务回滚；覆盖损坏文件、Message-ID 不匹配、过期观察、同 UID 冲突及后续网页重放。
- IMAP 离线夹具覆盖单个命令读取整批正文、逐封兼容回退、连接复用、取消清理和 UID 游标边界；不支持的响应顺序保持失败且不前移游标。受影响 Go 包、重点 race、go vet 与版本元数据检查通过。
- 本地受控增量同步约 2.7 秒完成，状态恢复正常；该次没有新增匹配邮件，不代表大批次吞吐或真实投影升级的现场性能。
- Docker 默认继续使用应用与配套 PostgreSQL 的多架构 `latest`，另提供 `v0.2.5` 标签、源码与 Linux amd64 离线镜像包。升级保留数据库、密钥、邮件归档和原计划；本次收件修复无新增 schema 迁移。

完整源码比较：[v0.2.4...v0.2.5](https://github.com/t508708/icloud-mail/compare/v0.2.4...v0.2.5)。

## v0.2.4 - 2026-10-15

### 修复与调整

- 修复待确认地址恢复及单地址详情读取时，新通道限流误将整个自动计划暂停一小时的问题。候选来源与完成 ID 持久保存，限流只冷却受影响通道并遵守更长 Retry-After；旧通道按原时间槽与独立额度继续。已知 ID 只重读原详情，来源不明的旧候选继续保守确认，未知结果不换地址重建。
- 后台普通读取增加 15 秒等待上限，覆盖连接及响应正文；提交操作使用独立 120 秒上限。请求挂起会显示明确提示，切换页面仍可主动取消，不自动重放已提交操作。
- 页面启动保留加载提示，等会话检查及目标页面模块就绪后再挂载；资源失败或加载超时提供手动重新加载入口，页面切换模块失败保留当前页面并显示提示。主题脚本延后执行，减少脚本网络阻塞造成的空白。
- 修复 Apple 单地址详情已确认启用、但目录列表仍遗漏该地址时，手动与自动创建持续显示“待目录确认”的问题。候选和凭据先持久化，再按完成回执的原 ID 读取详情；严格核验地址、ID、存在及启用状态，转发目标必须匹配当前主号。
- 兼容完成接口返回原候选的 `active=false / exists=false`、而随后详情已启用的回执差异：收到 ID 后仍读取详情核验，完成回执的标记不作为跳过详情的依据。
- 旧候选恢复先核对原地址，明确完成或结果未知时保留候选，不因超过 20 分钟且列表缺失就换地址重建。详情异常继续使用目录确认兜底，不把不完整回执当作成功。
- 修复无会话诊断字段时，管理操作失败日志出现 `LogValue panicked` 的问题。目录同步仍报告 Apple 实际返回数量，不以本地库存冒充远端目录数量。

### 合并此前 latest 的通道降级修复

- 修复新通道认证过期后仍被选中、随后关闭整个自动创建计划的问题。已开启的计划保留；新通道失效且旧通道可用时，在原持久化计划中分散安排每小时最多 5 次旧通道尝试。
- 新通道重新登录后，后续时间槽自动恢复新通道 19 次、旧通道 4 次的每小时规则，不重排计划，不清空滚动额度或 Apple 冷却。临时续期故障不直接当作退出。
- 创建时确认新通道认证失效会持久保存该通道失效状态，保留旧通道登录；本次调用不重复创建。旧通道目录失效时暂停远端创建、保留计划，手动关闭的计划保持关闭。
- 未执行的时间槽不写成远端创建尝试；待确认地址、未知副作用、库存/容量与账户身份检查保持原规则。
- SQLite 完整离线创建与确认验证：降级创建并入库 5 个，更新登录态后完成 19＋4 个。跨调度器重启、两边离线、手动关闭、SQLite/PostgreSQL 滚动额度与冷却测试、受影响 Go 包、重点 race、go vet 及 diff 检查通过；未额外发送真实 Apple 创建探测。
- README、创建规则、兼容说明和内置 `/docs/` 同步更新；此前仅通过 latest 提供的降级补丁纳入本次正式版本。

详细规则见 [自动创建通道降级与恢复](docs/AUTO_CREATION_CHANNELS.md)。

### 验证与升级

- 受影响 Go 包测试、`go vet`、重点竞态检查通过。SQLite 与独立 PostgreSQL 验证候选来源、完成 ID、重启恢复、幂等迁移、主号隔离和独立冷却。
- 完整 23 槽离线调度联测：新通道候选遇到限流后，原候选保留，旧通道完成 4 次创建并入库；2 小时 Retry-After 不被轮询延长。详情确认、旧候选兼容、fallback 防重复和公共目录限流优先级均覆盖。
- 前端 247 项测试通过；浏览器故障注入验证入口资源失败、路由模块失败和 API 挂起的恢复提示。正常加载测试不代表用户设备代理或网络速度改善。
- 本地观察原自动计划：新版本旧通道创建成功并入库，约 8.6 秒；未通过真实限流来验证异常分支，也不承诺 Apple 配额或会话永久有效。
- Docker 默认继续使用应用与配套 PostgreSQL 的多架构 `latest`，另提供 `v0.2.4` 镜像标签、源码与 Linux amd64 离线包。升级保留数据库、密钥、邮件归档和原计划；新增候选辅助表自动迁移，历史来源不明项继续保守核验。

完整源码比较：[v0.2.3...v0.2.4](https://github.com/t508708/icloud-mail/compare/v0.2.3...v0.2.4)。

## v0.2.3 - 2026-10-14

### 修复与调整

- 同主号 Apple 管理与 IMAP 读取使用独立执行锁，退役和收件的网络阶段可并行；两类操作各自保持主号串行及既有全局并发预算。
- 归档提交逐项核验邮箱身份与启停修订，退役、删除或停用一个邮箱只过滤其关联，其他邮箱的有效邮件仍与 UID 游标事务提交。新加入但未参与当前读取的邮箱不误标同步成功。
- 账户密码、服务器、用户名、主号启停及收件通道变更使旧观察失效，切换后切回仍可识别。旧连接失败不会覆盖新配置的同步状态；最近访问、备注、分组、凭据轮换及主号名称更新不会误丢邮件。
- 新增 `alias_receive_revisions` 持久化启停修订，SQLite 与 PostgreSQL 迁移一致、幂等；旧邮箱默认修订 0，无需回填。
- 修复原退役工单与收件本地收口的并发冲突。Pool 进入 retiring 后继续关闭取码、续期、释放与再次领取；原管理批量删除合同保持。
- 原工单新增显式 reconcile：`resume=false` 只核验完整权威目录，可靠确认已不存在的原目标可事务收口；`resume=true` 明确允许继续删除目录中仍存在的原目标。临时目录缺失或未知结果保持 review，不盲目重放。
- reconcile 延续管理员 Session、POST CSRF 与项目 Pool Key 双鉴权，核验完整原顺序 alias/lease 绑定。相同在途动作返回当前快照，不同动作返回 `RETIREMENT_ACTION_CONFLICT`，不生成无归属的新工单。
- 补充仅供离线运维的原退役快照据证恢复能力，无公开 HTTP 入口；保留 lease 历史并核验原始归属。
- 旧 recent 的上游已读回写继续固定来源并使用管理锁，等待该锁时不占 IMAP 执行名额；普通 OTP / Pool 收件不受此锁限制。

### 文档与验证

- 重写服务内置 `/docs/`，同步直接 OTP、严格同域 root+tag、Pool、退役与 reconcile、2 秒取件预算、IMAPS / OAuth 和并行边界。页面样式内置，支持深浅模式，无外部脚本或字体。
- README、发布版本及离线编排同步为 v0.2.3；Docker 默认部署继续使用 GHCR 多架构 `latest`，保留固定版本镜像和离线包。
- HTTP、syncer、Store、隐藏邮箱同步与邮件解析受影响包测试、`go vet` 及重点 race 验证通过；隔离 PostgreSQL fixture 验证配置切换、启停修订、重开 Store 与幂等迁移。
- TLS IMAP 协议联测验证读取未结束时退役可完成，其他邮箱与其 +tag 邮件正常归档；完整 + 地址优先，未知根和不同域名跳过，retiring / retired 租约停止取码。额外回归验证旧来源冲突内容不覆盖当前归档。
- 已有取件链接只读实测两次 HTTP 200，均与数据库最新归档一致：首次约 6 秒，后续约 154 毫秒。这是单环境冷/热读取结果，不是新邮件投递时延承诺；本次并行联测使用离线 fixture。

升级前成组备份数据库、密钥、installation state 和邮件归档；保持单应用实例，保留 `.env` 与数据卷。未知退役结果先 GET 原工单，再按原 items 显式核验或恢复。

完整源码比较：[v0.2.2...v0.2.3](https://github.com/t508708/icloud-mail/compare/v0.2.2...v0.2.3)。

## v0.2.2 - 2026-09-24

- 默认 Docker 部署改为匿名拉取 GHCR `latest`，应用与 PostgreSQL 镜像同时发布 linux/amd64、linux/arm64；保留版本标签、镜像 digest 和离线包用于可复现部署与回滚。
- 新增 GitHub Actions 容器发布流程：`main` 自动更新 `latest`，正式版本标签同步发布对应版本镜像与提交短标签，镜像包含来源、版本和 revision 元数据。
- 将本地源码构建拆分到 `compose.build.yaml`；README、交付文档和宝塔单文件流程默认使用 `docker compose pull`，历史离线包继续使用 `compose.offline.yaml`。
- GitHub 仓库迁移为独立仓库；保留完整 Git 历史、`mangobubu/icloud-api` 上游来源、许可现状说明和原 fork 归档地址。
- 后台侧栏及移动抽屉增加 QQ 群 `1105888476` 入口，README 同步提供官方一键加群链接。
- 验证包含 240 项前端与发布元数据测试、Compose 三种部署路径、Actions 静态检查、GHCR 匿名拉取、多架构清单和本机 `latest` 升级健康检查。

完整源码比较：[v0.2.1...v0.2.2](https://github.com/t508708/icloud-mail/compare/v0.2.1...v0.2.2)。

## v0.2.1 - 2026-09-21

- 自动创建改为每主号每小时 23 个错峰计划槽，新通道最多 19 次、旧通道最多 4 次，分别持久化滚动额度与冷却。明确限流且未产生地址时可使用另一通道的剩余额度；待确认和不确定结果继续走原确认流程。
- 创建限流默认等待从本地写死的 24 小时调整为 1 小时，尊重 Apple 更长的 Retry-After；创建通道限流不再暂停另一通道，公共验证/目录限流仍暂停主号。手动探测保持独立，历史冷却不会在升级时清空。
- 共享取件改用容量 2、每 2 秒恢复 1 次的 root 预算；分离一个普通读取与一个长等待，等待结束不再追加 2 秒冷却，上游同步仍合并并限频。
- 429 保留原 JSON 错误码，新增原因及剩余时间响应头；被拦截请求不消耗 root 额度或推动时间。旧非共享路径维持原保护规则，详见 [分层取件限流](docs/PICKUP-RATE.md)。

- 自动创建计划、通道尝试记录与冷却支持 SQLite / PostgreSQL 持久化；历史未分通道的尝试记录采用保守过渡，升级后的首小时可能少建。取件限流状态仍在单个应用进程内维护。
- 已通过受影响 Go 包、聚焦 race、vet、PostgreSQL 并发与重启测试。公网取件连续两次返回 HTTP 200、超额后剩余等待递减并恢复；该验证未发送新邮件。自动计划的 23 次是安排上限，实际成功量取决于 Apple。

## v0.2.0 - 2026-09-20

本次汇总自首个公开标签 **v0.1.0** 以来的累计变化，以两个版本的实际源码差异为准。邮箱池基础领取、独立凭据、深浅色控制面板和 Docker 部署已包含在初版；以下列出之后新增、调整和修复的内容。

### 新增与改进

- 按活跃主号共享 IDLE 通知与增量读取；复用已认证的读取连接，闲置后释放，不为每个 root 或 `+tag` 建连。
- Pool lease code 增加可选 `wait_seconds=0..15`，支持在预算内等待新码，保留默认单次读取合同。
- 支持严格的 `root+tag` 回根归档，完整地址优先；域名保持一致，不作点号或近似匹配。
- 增加 Pool 已使用邮箱退休作业：管理员 Session / CSRF 与项目 Key 双重鉴权，幂等提交、项目隔离、持久化 lease 状态及未知结果待核查。
- 退休接口整批预检 alias/lease 绑定和项目归属，按 `used -> retiring -> retired` 收口；明确失败恢复 `used`，未知或重启中断保持待核查。保留租约历史，SQLite / PostgreSQL 迁移对应，旧管理批量删除语义保留。
- 后台按目标页面预载本地 JS/CSS，首屏复用已验证会话，减少串行网络请求；新增生产转译后的会话引导回归测试。
- 收件日志增加连接是否复用、建连登录耗时与邮箱读取耗时，便于区分网关处理、上游连接和投递延迟。

### 行为调整

- **会话保活**：已有 Apple Account 续期调度从接近短 TTL 到期时触发，调整为每次成功后随机 4-6 分钟；抽样结果持久化，重启沿用。更短 TTL 提前续期，失败退避和 Apple `Retry-After` 优先。
- **续期可观测性**：补充原登录时间、会话年龄、下次续期、失败检查点及上游操作/状态码；明确失效停止自动尝试，重新登录后恢复，不宣称会话永久有效。
- **手动批量**：与自动计划的本地额度分离，成功一项后直接继续，不再等待自动计划的 2 分钟节奏。
- **单次探测**：移除原本独立的 25 次/小时本地额度和等待；不消耗或延长自动计划额度/冷却。Apple 实际限流、账号状态、容量、转发目标及同主号串行校验仍生效。
- **自动创建**：保持每主号滚动 18 次/小时、至少间隔 2 分钟；明确区分手动与自动规则。自动及批量遇 Apple 限流仍进入相应等待，单次探测只返回本次结果。
- **取件冷却**：同一 root 完成后从 3 秒调整为 2 秒；主号实际 IMAP 启动间隔从 30 秒调整为 2 秒，并合并同主号工作，减少邮件已到却等待旧调度窗口的情况。
- **并发预算**：共享模式支持全站最多 128 个在途取件、每主号 64 个；真实 IMAP 并发独立限制。Pool code 使用专用取件预算，避免多个 root 轮询重复消耗公共每 IP 额度；其他 Pool 路由保留原预算。
- **历史读取**：首次/闲置恢复只检查最近 128 条候选头部，正文限最近 15 分钟；活跃时从持久化游标继续增量。有取件需求且观测超过 5 秒才共享补查，10 分钟无人取件后休眠。

### 修复与边界

- **收到新邮件却仍读到旧记录**：兼容 Apple `X-ICLOUD-HME` 缺少 `r` 字段的实际投递格式，并继续核验 root、转发目标及冲突收件头；按需候选检索增加 `+tag` 发现，再严格路由。邮件没有进入本地归档时，不用旧码冒充新码。
- **缺失投递头的定向兼容**：仅在直连 iCloud、指定 alias 取件、没有 HME/强投递头且只有单一 To 地址时允许精确目标回退；主号共享扫描不放宽为任意 To/Cc 匹配。
- **虚假同步失败**：修复空闲恢复已追平 UID 仍报告未完成，导致 `503 SYNC_UNAVAILABLE`、额外退避和下游超时的问题。
- **反复刷新一直限流**：冷却以实际取件完成时间为锚；被拦截的刷新不重置计时。Pool、Bearer 与直达链接继续共享同 root 状态。
- **IDLE 未及时通知新信**：增加按需求、共享且有界的补查；不再仅依赖长连接存在来判断数据新鲜度，也不在无人访问时持续扫信。
- **创建一直停在目录确认**：同一候选地址可恢复完成步骤；完成请求明确 5xx 时短暂等待后最多重试一次，不重新生成地址。目录已出现则确认原凭据；候选超过 20 分钟且完整目录仍缺失时，仅清理未发布的本地预留，再重新做创建预检，避免陈旧 pending 永久阻挡后续操作。
- 完善读取连接在取消、断线、主号停用/删除、凭据变化时的回收，以及等待取码返回前的身份和租约复验。
- Pool code 等待期间不占用 Pool 或全量凭据轮换锁；取消单个请求不取消其他读者的共享同步。过期、释放、停用、Key 轮换后的请求在返回前重新校验。
- **生产后台刷新回退**：修复前端转译后原生时钟调用与默认参数导致引导失败、重新串行请求会话的问题；补充真实构建产物回归。会话数据仍禁止缓存，数据 API 独立鉴权。

### 文档与发布

- 重写本派生版本 README，详细配置和兼容说明保留至 `docs/REFERENCE.md`。
- 新增根目录 `VERSION`，同步前端 manifest/lockfile 版本，增加发布元数据与文档链接一致性测试。
- 保留上游署名与许可现状；提供源码 ZIP、Linux amd64 应用与 PostgreSQL 预构建镜像包、校验文件及 Docker 部署教程。镜像从干净提交构建，不包含用户运行数据。
- 补充离线 TLS IMAP、多 root 错峰取件及真实只读探针验收。既有 API 和旧管理批量删除合同保持。

### 升级提示

- 升级前成组备份数据库、keys、installation state 与 mail archive；保留现有 `.env` 和卷。
- 自动创建默认关闭；现有计划保留启停状态。Apple 配额与会话有效期仍取决于其实际响应。
- `wait_seconds` 为可选参数；现有客户端保持默认行为，采用等待模式时调整 HTTP 超时并遵循 `Retry-After`。
- 本地 `+tag` 路由通过离线验证；真实投递和端到端延迟仍需在自己的环境验收，不将热读耗时作为投递承诺。

### 验证

- 本次文档与版本更新运行 239 个前端/发布元数据测试，全部通过；版本一致性、相对链接和来源署名检查通过。
- 本版本功能代码此前已通过受影响 Go 包、聚焦 race、`go vet` 和干净快照构建；40 root / `+tag` / 错峰等待 TLS fixture 连续 3 次通过。具体命令与实测条件见验收记录。
- 后台在同浏览器、热缓存、180 ms 模拟延迟与 200 KiB/s 下载条件下，主号刷新中位数从 650 ms 降到 448 ms，邮箱池从 722 ms 降到 530 ms；不是各地区网络的统一承诺。
- 真实只读探针冷读 2647 ms、热补查 480 ms，证明连接复用生效；这是同版本冷/热比较，未将其解释为新邮件端到端投递已降到 480 ms。
- 发布提交更新说明、版本、镜像打包与对应校验，不包含尚未审查的工作树改动；发布构建不替换运行服务。

完整源码比较：[v0.1.0...v0.2.0](https://github.com/t508708/icloud-mail/compare/v0.1.0...v0.2.0)。

## v0.1.0

首次公开源码标签：在上游基础上交付 Web 控制面板、邮箱池、按需取件、独立邮箱凭据、创建计划与 Docker 部署说明。
