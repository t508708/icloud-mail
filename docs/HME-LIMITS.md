# Apple HME 创建速率调研

## 新号冷启动自动预热（手动创建完全豁免）

开启防封护栏中的 **「新号冷启动预热爬坡」**（默认开启）后，新绑定受信任设备的账号会按设备稳定时长分阶段平滑提升**后台自动创建**速率，降低新号刚上线即被 Apple 限流的风险：

- **冷启动（0 – 24 小时）**：默认上限 `4 个 / 小时`
- **爬坡期（24 – 72 小时）**：默认上限 `12 个 / 小时`
- **稳态期（72 小时以上）**：恢复标准双通道满速（最高 `23 个 / 小时`）

> **说明**：预热**仅作用于后台自动创建**；手动单次创建与手动批量创建**完全豁免**。老号可在账号详情页一键点「豁免预热」，也可在「安全设置 → 防封护栏」调整阶段参数或关闭全局开关（详见 [防封与稳定运行指南](ANTI-BAN-GUIDE.md)）。

## 学习型主号节律（Wave 8）

节律记录按主号保存。创建成功量读取已确认创建事件；限流、Apple 503、二次验证挑战和同步结果从接入后开始累计，不根据历史错误文案推断次数。失败写入、过期发布及尚有后续批次的同步不记为同步成功。两组窗口均为 `(now - 24h, now]`、`(now - 7d, now]`，重置过的主号仅使用重置时刻之后的记录。无同步记录时返回成功率 0，并保持标准档。

四档倍率依次为 `accelerated=0.85`、`standard=1.0`、`cautious=1.5`、`cooldown=2.5`。自动创建建议间隔为 `ceil(max(120, 3600/23 * 倍率))` 秒，分别是 134、157、235、392 秒。执行时以原槽位间距乘以倍率并向上取整到秒，最低仍为 120 秒；standard 保持原计划间距。计划仍按原顺序使用 23 个槽位，19/4 通道额度、旧通道独用时的 5 次限制、库存目标和待确认结果处理继续生效。

健康分从 80 起算：7 天成功创建每 5 次加 1，最多加 10；成功同步每次加 1，最多加 10。24 小时限流每次扣 15、较早的 7 天限流每次扣 3，合计最多扣 40；挑战分别扣 10 与 2，合计最多扣 30。7 天与 24 小时同步失败比例分别最多扣 30 与 20，最终分数限制在 0..100。

主号级 Apple 创建冷却仍有效时先进入 cooldown，并等待原期限。否则，24 小时至少 2 次限流或健康分低于 40 时使用 cooldown；手动锁定慎重模式时使用 cautious；近期出现限流、挑战或健康分低于 70 时也使用 cautious。只有健康分至少 90、24 小时成功创建至少 5 次、7 天至少 20 次、7 天成功同步至少 5 次且成功率至少 95%、7 天零限流零挑战，才进入 accelerated。其他主号使用 standard。单通道的冷却仅阻止对应通道，仍参与健康评分。

后台邮件同步使用原轮询间隔乘以相同倍率，继续处理已有分页和短暂故障恢复；手动同步与通知触发维持原流程。创建失败、空目录和网络不确定结果仍遵循原有规则。节律读取出错时本轮暂缓自动工作。

管理接口：`GET /{admin_path}/api/v1/system/pacing` 返回 `{data:{summary,items}}`，主号列表与分布只计入操作员具备 view 的主号。`PATCH /{admin_path}/api/v1/accounts/:id/pacing` 需要该主号 manage_account、同源请求与 CSRF，支持 `auto`、`pinned_cautious`、`reset_window`。最后一种恢复 auto 并重新开始学习，保留创建额度、实际 Apple 冷却及自动计划开关。设置与仅含模式的操作审计在同一事务保存。

## 创建失败的提示与日志

新通道创建请求的 HTTP 412 不再一律解释成账户条款待办。创建接口分别返回：

| 返回码 | 含义 |
| --- | --- |
| `APPLE_RATE_LIMITED` | Apple 明确返回请求限流，保留原有通道冷却及 Retry-After 处理 |
| `APPLE_ALIAS_CAPACITY_REACHED` | Apple 明确说明隐藏邮箱数量达到上限，停止当前自动计划，整理地址后可重新开启 |
| `APPLE_ACCOUNT_ACTION_REQUIRED` | Apple 明确要求处理账户待办，或返回有效的账户修复挑战 |
| `APPLE_CREATION_NOT_ALLOWED` | Apple 返回 412，但信息不足以说明原因；不据此要求重新登录或处理条款 |

仅有“地址达到限制”这类未说明限制类型的文字时，不推断是总容量或小时频率；本地地址数量也不作为 Apple 已满的证据。登录和目录接口保持各自的处理方式。

手动操作与自动计划的日志新增 `account_failure_diagnostics`，包含分类、分类依据、原因字段是否存在、服务错误条数，以及原因和服务码的固定长度摘要。已识别的原始服务码保留，不把其他返回码改写成 `-41015`；任意字符串、原始响应、账户信息与凭据不写入这些记录。旧日志缺少这些字段时，仅能说明当时返回了什么 HTTP 状态，具体原因仍缺记录。

## 当前创建策略（2026-10-14）

- 自动创建计划按主号使用独立的 rolling 本地预算：每小时最多 23 次，其中 Apple Account 新通道 19 次、iCloud Web 旧通道 4 次，至少间隔 2 分钟并错峰；通道不足时可使用另一通道余量，但不突破任一通道上限。手动批量创建和单次探测不使用本地额度，成功项之间不额外等待，也不修改自动计划或其 Apple 冷却。失败及待确认尝试计入对应通道预算；该策略是本项目的保守上限，不是 Apple 官方额度承诺。
- 自动创建仅在明确限流且未产生地址时切换通道；含 HME、网络不确定或目录确认中的结果不自动补造。创建通道限流默认暂停对应通道 1 小时，更长 Retry-After 以 Apple 为准；验证、目录等公共前置限流仍暂停整个主号 1 小时或更长。手动批量遇明确限流等待默认 1 小时或 Apple 更长，不主动切换；单次手动探测仅返回本次结果，不使用本地额度或间隔。
- 自动计划的本地预算等待表示本项目节流，和 Apple 上游限流是不同状态，界面不得混称。
- 新通道过期或退出、旧通道仍可用时，已开启计划降级为旧通道每小时最多 5 次，分散使用原持久化时间槽；新通道重新登录后，后续时间槽自动恢复 19＋4。切换不清空滚动次数或冷却，不重新开启手动关闭的计划。旧通道目录失效时暂停远端创建并保留计划；创建仍需要该目录校验归属和确认结果。详见 [通道降级与恢复](AUTO_CREATION_CHANNELS.md)。
- 批量创建默认 5 个，仍允许显式调整；后台任务生命周期为 7 天。新建自动计划默认关闭，升级保持已有计划的开启/关闭状态，并更新开启计划的节奏；Apple 冷却保持，旧本地额度等待重新计算。
- 自动计划额度按一次创建尝试递增，失败或结果待确认也计数；页面成功数则只统计已确认创建事件，分为滚动 1 小时和服务时区今日零点至当前，包含手动、批量和自动，排除目录导入；滚动预算不承诺固定完成时长。
- 认证失败应提示先暂停收件同步、更新 App 专用密码并检查邮箱服务状态。

23 个计划槽分布在一小时内，相邻至少 2 分钟；第 6、12、18、23 槽优先旧通道，其余优先新通道，旧通道约每 15 分钟一次。两通道各有持久化滚动小时预算，重启和整点均不清零。首次迁移到 19/4 时仅重排已开启计划、保留旧冷却；此前未记录通道的最近一小时尝试保守计入两通道一次，等其自然过期。本次降级修复沿用原计划，不重新排期。19/4 是安排上限，Apple 返回、库存目标和目录确认可能降低实际成功量。

降级使用第 5、10、14、19、23 槽；恢复双通道时，原旧通道尝试仍计入滚动额度，必要时等待额度释放。

2026-09-21 验证：更新应用后公网只读验证已开启主号的 23 个剩余计划槽，最小间隔 146 秒；迁移标记与服务健康正常。未额外发送真实 Apple 创建请求，也未完成一整小时 23 个成功地址的吞吐验证。原有未提交 Pool 接口改动未纳入构建。

以下上线记录保留为历史事实；其中每小时 40 次、最短 60 秒、通道自动回落、Apple 冷却 61 分钟及批量默认 30 等旧策略均已被本节取代，不代表当前配置。

调研日期：2026-09-12。公开源码、作者说明和用户报告各自标注；速率数字不是 Apple 的统一承诺。
本项目已完成两个账号的 Apple Account 登录与连续创建测试；以下作者经验值仍不等于固定配额。未抓取 iPhone 流量。

## 结论与选型

当前项目保留邮箱池、独立凭据、IMAPS/OAuth 和取码能力，不需要更换整套面板。
已按 iCloud-Privacy-Mail 的协议线索接入 Apple Account 创建通道，而不是只把本地调度数调到 25。
公开资料存在两种有意义的 25 左右/小时线索：双网页通道，以及 Apple 系统设置 UI 自动化。

| 项目 | 已检查的实现 | 速率证据与结论 |
| --- | --- | --- |
| [mangobubu/icloud-api](https://github.com/mangobubu/icloud-api) | iCloud Web `generate` + `reserve`；本部署基于 `32bd8ccc` | 本地调度每小时 5 次、间隔至少 5 分钟；调度配置与远端限流分开。未发现 Apple Account 管理创建通道 |
| [q1953258942/iCloud-Privacy-Mail](https://github.com/q1953258942/iCloud-Privacy-Mail) | iCloud Web + Apple Account 两套登录态、创建通道及分通道冷却 | 作者 README 称旧约 5、新约 20，合计约 25/小时；有真实调用实现和可选 live 测试源码，未发现证明稳定 25+/小时的完整运行记录 |
| [cquxl/iCloud-Alias-Hub](https://github.com/cquxl/iCloud-Alias-Hub) | README 明确基于上一项目修改，也有相同 Apple Account 创建端点 | 可作为面板实现参考；未发现其独立提高配额的证据 |
| [rtunazzz/hidemyemail-generator](https://github.com/rtunazzz/hidemyemail-generator) | CLI、macOS、Android 与冷却调度 | 当前 README 是每家庭成员约 5/30 分钟的观察值；项目 app 仍遵循限流。issue #40 有系统设置自动化的另一条线索 |
| [D3-vin/icloud-hidemyemail-generator](https://github.com/D3-vin/icloud-hidemyemail-generator) | Chrome TLS 指纹，仍调用 `maildomainws /v1/hme` | README 仍写约 5/30 分钟/家庭成员；TLS 指纹不是高配额证明 |
| [LYH105/iCloudEmail-Lite](https://github.com/LYH105/iCloudEmail-Lite) | 前端可批量 1-25，后端仍为 `generate/reserve` | 25 是单批输入上限，不是每小时实测吞吐 |
| [forever94yu/icloud-prime](https://github.com/forever94yu/icloud-prime) | Web 创建及本地每小时计数 | README 明写每账号每小时最多成功 5 个 |
| [heartmore/icloud-hme](https://github.com/heartmore/icloud-hme) | 同类 Web 端点与调度器 | 所查源码未提供独立新创建通道或稳定 25+/小时记录 |

## Apple Account 新通道：不需要 iPhone 抓包

参考版本：`q1953258942/iCloud-Privacy-Mail@3a839c7a6fb1a2f33b6cc680f4be63ae224fd165`。

- [README 登录态与额度说明](https://github.com/q1953258942/iCloud-Privacy-Mail/blob/3a839c7a6fb1a2f33b6cc680f4be63ae224fd165/README.md#L173-L190)
- [生成、提交和确认源码](https://github.com/q1953258942/iCloud-Privacy-Mail/blob/3a839c7a6fb1a2f33b6cc680f4be63ae224fd165/internal/app/icloud_client.go#L233-L350)
- [通道选择和回落](https://github.com/q1953258942/iCloud-Privacy-Mail/blob/3a839c7a6fb1a2f33b6cc680f4be63ae224fd165/internal/app/server.go#L3565-L3662)
- [可选 live 测试源码](https://github.com/q1953258942/iCloud-Privacy-Mail/blob/3a839c7a6fb1a2f33b6cc680f4be63ae224fd165/internal/app/apple_account_live_test.go)

源码的管理 API 默认请求主机为 `appleid.apple.com`，Portal Origin 为 `https://account.apple.com`，另有 `.com.cn` 适配。

```text
POST /account/manage/email/private/add
  {}
  -> emailAddress (candidate)

PUT /account/manage/email/private/add/complete
  {"emailAddress":"CANDIDATE","label":"LABEL","note":"NOTE"}
  -> id, emailAddress, active

GET /account/manage/email/private/REMOTE_ID.em
  -> confirmation and forwarding data
```

这是真正的第二套网页管理接口，并非已经证明的 iOS 私有接口。
需要独立 Apple Account 登录/2FA，管理 Cookie、`scnt`、动态 `X-Apple-Api-Key`；已有 iCloud Web 会话不能简单等同于这套管理态。
参考实现按返回 TTL 更新管理态，并有 token、portal、apiKey 刷新步骤。把 URL 或 User-Agent 换一下并不完成这条认证链。

集成时需要单独加密存储管理态，按账号/通道记录成功和限流；任何创建结果不明时先查询确认，再考虑其他通道，避免双重创建。
应保留当前邮箱池与凭据生成/归属校验，只替换远端创建适配层。完成登录后先验证一条创建到本地凭据的链路，再测连续 60 分钟、跨窗口是否稳定。

## 手机体验的公开旁证

[rtunazzz issue #40](https://github.com/rtunazzz/hidemyemail-generator/issues/40) 与用户描述相近：提问者称 Web 限流，而 iPhone 不同。

- [用户报告约 20-30/小时](https://github.com/rtunazzz/hidemyemail-generator/issues/40#issuecomment-4229320247)：措辞是个人观察，并无完整日志。
- [用户报告 MacBook Pro 每两小时 50-60](https://github.com/rtunazzz/hidemyemail-generator/issues/40#issuecomment-4229479609)：平均约 25-30/小时，不等于任意滚动一小时都达到 25。
- [随后贴出的 AppleScript](https://github.com/rtunazzz/hidemyemail-generator/issues/40#issuecomment-4350164349)：自动操作 macOS 系统设置，进入 iCloud/Hide My Email、创建、填写标签并提取结果。不是仓库 macOS app，也不是公开 iPhone HTTP 调用脚本。UI 索引及按钮名依赖系统版本和语言。
- [维护者后续说明](https://github.com/rtunazzz/hidemyemail-generator/issues/40#issuecomment-5083620823)：Web 约 5/30 分钟/家庭成员。各人的数据不同，进一步说明经验值不适合作为统一配额。

用户观察的换全局 IP 后恢复，与出口参与限流相符，但尚不能排除时间窗口、认证会话、客户端路径、家庭成员或其他变量。
服务端项目的 Apple 请求从服务器发出：只切手机代理并不改变服务器出口。Cloudflare 网站橙云也只处理访问本站的入站流量。
要验证因果，应固定账号、通道、会话和时间记录，一次仅改变出口；以目录中确认的新地址数量计数，而不是候选地址或按钮点击次数。

## 后台批量创建任务

管理端提供 1–100 个地址的持久化后台批量创建任务，默认数量 30，通道可选 `auto`、`apple_account` 或 `icloud_web`。`auto` 会优先使用可用通道并在限流时自动回退到另一通道；Apple Account 与原生设备会话拥有独立认证状态，本地归属与目录确认则与主号同步。

任务遇到明确限流会进入冷却等待（默认至少 61 分钟），单任务最长运行 24 小时，期间后台自动维持会话活性。点击停止仅阻止后续新请求，当前已发出的请求会完整落库保存后再结束。应用重启后处于 `interrupted` 的任务不会自动重发，避免重复创建。定时计划同样自动在双通道间调度，默认最多 3 个主号并行，同一主号内部始终共享串行锁。

- **手动创建豁免**：单次手动创建与手动批量任务均不受新号预热节奏与本地 429 冷却截流拦截，便于人工核验双通道与按需补号；Apple 上游本身返回的限流响应仍会如实记录与透传。
- **匿名 Portal 初始化细节**：Apple Account 匿名 Portal 发现文档 GET 请求不得携带 `Content-Type: application/json`，否则上游会返回 HTTP 500。
- **脱敏诊断日志**：批量任务仅记录失败阶段与 Apple HTTP 状态码，不记录密码、Cookie 或原始响应体。

## 定时计划与节奏控制

- 定时计划按主号独立调度与控速（支持按双通道 / 单通道实际可用状态自适应调节创建间隔与新号冷启动预热），同时受目标库存水位、单主号串行锁、目录确认状态与上游限流冷却共同约束。
- 定时计划的尝试次数为本地调度预算，而非 Apple 保证的固定每小时产出配额；实际产出始终以 Apple 目录确认生效的新增地址为准。

## HTTP 412 限流与待确认识别规则

- 当 Apple Account `PUT /account/manage/email/private/add/complete` 返回 HTTP 412 且响应 JSON 包含 `ineligibilityReason=rate_limit_exceeded`（通常伴随 `ineligibilityType=settings`、`active=false`、`exists=false`）时，明确判定为上游频率限制：自动模式回落其他可用通道，指定单通道时返回限流并进入冷却，不再误记为待确认候选。
- 对未知原因的 HTTP 412 或网络中断，仍保留待确认候选记录，后续通过目录对账确认是否已实际生成，既避免重复提交也不提前宣称地址已创建；若目录长期未出现，可将未发布本地候选清理而无需调用 Apple 删除接口。
- 批量创建操作栏紧邻隐私邮箱列表顶部，桌面端保持单排紧凑展示，移动端自动换行无横向溢出。
