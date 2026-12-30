# 多项目共用邮箱池（隐式全关联 + 消费侧分流）改造设计文档

> **状态**：设计定稿与改造依据  
> **日期**：2026-12-29  
> **适用范围**：`internal/store`、`internal/httpserver`、`web/src`、`docs/POOL.md`

---

## 一、背景与改造目标

### 1.1 现网方案痛点

改造前的邮箱池同时存在两套割裂机制：

1. **独占池（`pool_members` + `pool_leases`）**：邮箱一旦被某项目 `commit` 为 `used`，即进入 `pool_consumed_addresses` 永久作废，全站其他项目不可再用。
2. **项目共用邮箱（`pool_project_aliases`）**：仅支持管理后台静态关联（或后台批次导出 TXT），且一旦关联便被 `poolUnsharedAliasSQL` 从 `ClaimPool` 库存中排除；中间表缺少项目内的领取/使用/退租状态，**消费侧无法通过 API 动态领取共用邮箱**，管理台导出与脚本领取也无法统一去重。

### 1.2 新设计核心原则

1. **供给统一，由消费侧决定分流（First-Claim Wins）**：
   - 新生产且健康可用的 `v2` 隐私邮箱初始均为 `unclaimed`，**默认对所有共用项目隐式可见**，同时也对独占池可用。
   - **领取独占进入独占池**：一旦被独占项目领取，该邮箱进入独占轨道，所有共用项目无法再看到或领取。
   - **共用被领即锁定共用**：一旦被任意一个共用项目领取，该邮箱进入共用轨道，独占池无法再领取；同时**允许其他共用项目同一时间并发领取**。
2. **策略 B（隐式全关联，0 写放大）**：
   - 不预先向中间表写入 `项目数 × 邮箱数` 的关联关系；新建共用项目秒级生效，新产邮箱立即可被所有共用项目领取。
   - 账本仅记录实际发生的「已领取 / 已退租」记录。
3. **共用项目内生命周期：领过即止、永不过期、可主动退租**：
   - 同一个邮箱在同一个共用项目内**只要领过一次，无论是否退租，该项目以后永久不可再领**。
   - 共用租约**不再过期**（`expires_at = 0`，后台过期扫描器跳过），领取即生效持有（`used`）。
   - 消费侧可随时调用 `release` **主动退租**，立即关闭本项目取码权限与 Webhook 并释放并发持有额度，但不轮换底层邮箱根凭据、不影响其他共用项目。
4. **后台领取与 API 领取统一账本**：
   - 管理后台「领取并导出 TXT」与消费侧 `POST /api/v1/pool/claim` 操作同一张 `pool_leases` 账本，彻底消除人工导出与脚本 API 领重的问题。
5. **完整保留旧独占池**：
   - 独占项目仍沿用原有三阶段领取、借还轮换凭据、TTL 过期回收、`commit` 买断与 `retire` 向 Apple 删号流程。

---

## 二、数据模型与状态机设计

### 2.1 三态分流轨道（`aliases.pool_track`）

在 `aliases` 表新增字段 `pool_track TEXT NOT NULL DEFAULT 'unclaimed'`，取值约束 `CHECK (pool_track IN ('unclaimed', 'exclusive', 'shared'))`：

```mermaid
stateDiagram-v2
    [*] --> unclaimed: "新生产/同步出健康 v2 邮箱"
    unclaimed --> exclusive: "独占项目率先领取（原子抢占）"
    unclaimed --> shared: "任一共用项目率先领取（原子抢占）"
    exclusive --> exclusive: "独占退租/过期后回独占池，共用仍不可用"
    shared --> shared: "其余共用项目并发领取；独占永不可用"
```

- **为何必须落在 `aliases` 行上**：在 PostgreSQL `READ COMMITTED` 隔离级别下，若仅靠子查询检查对方租约表，并发时存在写偏斜（同一毫秒内独占和共用可能同时领走同一邮箱）。通过锁定 `aliases` 行并原子检查/更新 `pool_track`，从数据库事务层彻底杜绝双边撞车。
- **与 `pool_members` 的联动**：
  - 主号默认开启 `auto_enroll = TRUE` 时，新产可用邮箱仍进入 `pool_members(state='available')` 以保证独占池 P2C 选号性能；
  - 当共用项目把 `unclaimed` 邮箱抢占为 `shared` 时，同步将其在 `pool_members`（或 `pool_suspended_members`）的 `available` 记录置为 `paused`（`paused_reason = 'shared_lease'`），使独占库存统计与真实可领数严格一致。

### 2.2 项目模式（`pool_clients.mode`）

在 `pool_clients` 表新增字段 `mode TEXT NOT NULL DEFAULT 'exclusive'`，取值 `CHECK (mode IN ('exclusive', 'shared'))`：

| 维度 | `exclusive`（独占模式） | `shared`（共用模式） |
| :--- | :--- | :--- |
| **可见库存** | `pool_members` 空闲且 `pool_track IN ('unclaimed', 'exclusive')` | 全站健康 `v2` iCloud 邮箱且 `pool_track IN ('unclaimed', 'shared')`，排除本项目已领过的 |
| **跨项目并发** | 禁止（全局同时仅 1 个活租约） | 允许（项目 A、B 可同时领取同一邮箱） |
| **同项目重领** | `release`/`expired` 后凭据轮换，允许后续再领 | **禁止**（领过一次即在本项目永久不可再领） |
| **过期机制** | 需传 `ttl_seconds`（60–86400），超时自动回收 | **永不过期**（`expires_at = 0`，忽略 TTL，跳过过期任务） |
| **确认与退租** | 先 `leased`，`commit` 变 `used`（不可再 `release`） | 领取即 `used`（`commit` 幂等兼容）；支持随时 `release` 主动退租 |
| **凭据下发** | 借还必轮换 `v2` 凭据，返回完整 API Key / IMAP / OAuth | **不轮换根凭据**，仅下发 `code_path` 与 `icp_` 项目隔离 `otp_path`（不下发通用 IMAP/API Key） |
| **退休删号** | 允许对 `used` 发起 `/aliases/batch` 向 Apple 删除 | **禁止**（不允许单项目删除多项目共用邮箱） |

### 2.3 租约表与防重唯一索引（`pool_leases.lease_mode`）

在 `pool_leases` 表新增字段 `lease_mode TEXT NOT NULL DEFAULT 'exclusive'`，取值 `CHECK (lease_mode IN ('exclusive', 'shared'))`。

将原有的单一唯一索引 `pool_one_live_lease` 拆分为两条部分唯一索引：

1. **独占单活索引**：
   ```sql
   CREATE UNIQUE INDEX IF NOT EXISTS pool_one_exclusive_live_lease
   ON pool_leases(alias_id)
   WHERE lease_mode = 'exclusive' AND state IN ('leased', 'used', 'retiring');
   ```
2. **共用项目内终身防重索引**：
   ```sql
   CREATE UNIQUE INDEX IF NOT EXISTS pool_one_shared_claim_per_project
   ON pool_leases(client_id, alias_id)
   WHERE lease_mode = 'shared' AND alias_id IS NOT NULL;
   ```
   > 该索引**不限制 `state`**，因此当某条共用租约被消费侧调用 `release` 置为 `released` 后，记录仍留在表中并继续阻止同一 `(client_id, alias_id)` 再次被领取。

---

## 三、关键链路改造说明

### 3.1 领取链路（`ClaimPool` / 后台批量领取）

1. **独占项目领取（`mode = 'exclusive'`）**：
   - `poolClaimableAliasSQL` 增加 `al.pool_track IN ('unclaimed', 'exclusive')`；
   - 按统一加锁顺序 `accounts (FOR SHARE)` → `pool_members (FOR UPDATE)` → `aliases (FOR UPDATE)` 执行 `UPDATE aliases SET pool_track = 'exclusive' WHERE id = ANY(...) AND pool_track IN ('unclaimed', 'exclusive')`；
   - 继续执行 `rotatePoolBatchSQL` 轮换凭据并发放 `leased` 租约。
2. **共用项目领取（`mode = 'shared'`）**：
   - **均衡选号排序**：统计当前项目在各 Apple 主号下已领数量（`account_project_loads`）及每个候选邮箱当前全站活跃共用持有数（`active_shared_cnt`），按 `(account_project_loads + slot_in_account) ASC, active_shared_cnt ASC, slot_in_account ASC, account_id ASC, al.id ASC` 选出候选，既跨主号均衡又避免多个项目同时扎堆打满单邮箱取件速率限制。
   - **并发锁控制**：
     - 对 `pool_track = 'unclaimed'` 的候选，按 `accounts (FOR SHARE)` → `aliases (FOR UPDATE SKIP LOCKED)` 抢占并置为 `pool_track = 'shared'`，同时把 `pool_members` / `pool_suspended_members` 中的 `available` 状态暂停为 `paused_reason = 'shared_lease'`；
     - 对已是 `pool_track = 'shared'` 的候选，仅对 `aliases` 加 `FOR SHARE`（跨项目完全无互斥阻塞），由 `pool_one_shared_claim_per_project` 保障单项目内不重号。
   - **直接生效**：写入 `pool_leases(lease_mode='shared', state='used', expires_at=0)`，**不修改 `aliases` 根凭据，不写入 `pool_consumed_addresses`**。
   - **后台与 API 合一**：管理后台的 `POST /admin/api/v1/pool/projects/:clientID/mailboxes/claim` 内部直接调用上述共用领取逻辑（自动生成 `adm_claim_...` 请求号记录账本），返回带有 `icp_` 隔离令牌的项目取码链接供导出 TXT。

### 3.2 退租、确认、续租与过期（`ActPoolLease` / `CommitPoolLeases` / `expireDuePoolLeases`）

- **`release`（消费侧 & 管理台主动退租）**：
  - `lease_mode = 'shared'` 且 `state = 'used'` 时允许退租，状态流转为 `'released'`（保留 `alias_id`）；
  - 不轮换 `aliases` 根凭据、不写 `pool_consumed_addresses`、不改变 `pool_track = 'shared'`；
  - 立即失效缓存，关闭该项目的 `/leases/:id/code`、`icp_` 取码链接与 Webhook 推送，同时释放 `active_lease_limit` 占用名额。
  - 若已有 `state = 'released'`，重复退租幂等成功。
- **`commit`（单条 & 批量）**：
  - 共用租约领取后即处于 `used`，调 `commit` 直接幂等返回当前租约，不写入 `pool_consumed_addresses` 也不更新 `pool_members`。
- **`renew`**：
  - 共用租约永不过期（`expires_at = 0`），调用 `renew` 幂等返回当前租约（保持 `expires_at = 0`）不报错，以兼容通用 SDK。
- **`expireDuePoolLeases`**：
  - 查询条件增加 `AND l.lease_mode = 'exclusive'`，确保共用租约永不参与后台到期回收。

### 3.3 权限、取码与 Webhook 隔离

- **领取返回报文隔离（`poolLeasePayloadWithAlias`）**：
  - 当 `lease_mode = 'shared'` 时，`mailbox` 仅返回 `alias_id`、`email`、`credential_version`、`code_path` 及基于 `ProjectOTPToken` 签发的 `icp_` `otp_path`；
  - 省略 `api_key`、`imap_password`、`client_id`、`refresh_token`、`oauth_token_path`、`imap_host`、`imap_port`、`imap_tls`。
- **Webhook 推送收紧（`pool_webhook_outbox`）**：
  - 隐式全关联模式下，绝不向未领用该邮箱的共用项目推送信件事件；仅当项目持有该邮箱的有效 `pool_leases`（`used` 或未过期 `leased`）或显式历史关联时才允许投递。
- **统计与总览口径（`GetPoolProjectOverviews` / `ListPoolClaimableAccounts`）**：
  - `exclusive` 项目看独占可用库存；
  - `shared` 项目看「全站满足基础条件且 `pool_track IN ('unclaimed','shared')` 的邮箱数 − 本项目已领过（含 `released`）的数量」，再结合 `daily_claim_limit` 与 `active_lease_limit` 计算 `claimable_now`。

---

## 四、存量数据平滑迁移策略

迁移函数在 `migratePool` 中幂等执行：

1. 将所有历史上曾出现在 `pool_project_aliases` 中的邮箱对应的 `aliases.pool_track` 置为 `'shared'`，并把它们在 `pool_members`/`pool_suspended_members` 中的 `available` 状态暂停为 `paused_reason = 'shared_lease'`。
2. 自动将存在历史 `pool_project_aliases` 记录的 `pool_clients` 升级为 `mode = 'shared'`，使其直接出现在共用邮箱控制台与共用 API 链路中；其他历史项目保留 `mode = 'exclusive'`（且支持在后台「过滤规则」弹窗中按需切换模式）。
3. 对尚无 `pool_leases(lease_mode='shared')` 记录的 `pool_project_aliases` 行，补写幂等 `pool_requests`（`request_id = 'migrated_shared_' || client_id`）及 `pool_leases(lease_mode='shared', state='used', expires_at=0)`，随后清理已迁移的 `pool_project_aliases` 冗余行，使 `pool_leases` 成为唯一权威账本，老的 `icp_` 链接继续可用且消费侧不会重领。
4. 将已有 `exclusive` 在途/已用/退休租约及 `pool_consumed_addresses` 对应尚未标为 `shared` 的邮箱标为 `pool_track = 'exclusive'`。
