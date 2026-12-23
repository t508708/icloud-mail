# IMAP 协议支持矩阵（Public IMAPS）

本页定义 `icloud-api` 对外隐式 TLS 收件网关（`internal/publicimap`，默认监听 `1993` 端口）的协议支持范围、只读约束、客户端配置方式与上游依赖锁定策略。

## 1. 传输与会话限制

| 维度 | 当前行为 |
| --- | --- |
| 传输模式 | 仅支持隐式 TLS（IMAPS，无明文 IMAP 或 `STARTTLS` 升级路径） |
| 协议基准 | `IMAP4rev1`（RFC 3501），认证后通告 `IDLE`、`UNSELECT`、`UTF8=ACCEPT`、`MOVE`（只读拦截）等框架能力 |
| 连接配额 | 全局最多 `512` 并发连接，单来源 IP 最多 `32` 并发连接；认证失败按 `(IP, 邮箱)` 维度限频保护 |
| 凭据要求 | 仅接受启用主号下启用隐私邮箱的 **v2 独立凭据**（每邮箱独立 IMAP 密码或派生 OAuth2 访问令牌）；主号或邮箱停用、凭据轮换后会话即时失效 |
| 邮箱树范围 | 仅暴露单一只读邮箱 `INBOX`（`\NoInferiors`），访问其他邮箱名返回 `NO [NONEXISTENT]` |

## 2. 命令支持矩阵

| 类别 | 命令 / 扩展 | 支持状态 | 行为说明 |
| --- | --- | --- | --- |
| 认证前 | `CAPABILITY`, `NOOP`, `LOGOUT` | 支持 | 通告 `IMAP4rev1`、`AUTH=PLAIN`、`AUTH=XOAUTH2` |
| 身份认证 | `LOGIN` | 支持 | 用户名填完整隐藏邮箱地址，密码填该邮箱独立签发的 IMAP 密码 |
| 身份认证 | `AUTHENTICATE PLAIN` | 支持 | 授权身份为空或与隐藏邮箱地址大小写不敏感一致时通过 |
| 身份认证 | `AUTHENTICATE XOAUTH2` | 支持 | 校验 `user=<address>\x01auth=Bearer <access_token>\x01\x01` 派生令牌及有效期 |
| 邮箱选择 | `SELECT`, `EXAMINE`, `UNSELECT`, `CLOSE` | 支持（只读） | `PermanentFlags` 为空；返回 `NumMessages`、`UIDNext`、`UIDValidity` |
| 邮箱枚举 | `LIST`, `LSUB`, `STATUS` | 支持 | 支持 `LIST "" "*"`、`RETURN (STATUS)` 及 `STATUS`（含 `MESSAGES`/`UIDNEXT`/`UIDVALIDITY`/`UNSEEN`/`SIZE`） |
| 邮件读取 | `FETCH`, `UID FETCH` | 支持 | 支持 `UID`、`FLAGS`、`INTERNALDATE`、`RFC822.SIZE`、`ENVELOPE`、`BODYSTRUCTURE`、`BODY[]`/`BODY.PEEK[]`（含 `<offset.count>` 分片与头字段筛选）、`BINARY[]`/`BINARY.SIZE[]` |
| 邮件检索 | `SEARCH`, `UID SEARCH` | 支持 | 支持序号/UID 区间（含 `*` 与乱序区间）、`SINCE`/`BEFORE`/`SENTSINCE`/`SENTBEFORE`、`LARGER`/`SMALLER`、`HEADER`（`Subject`/`From`/`To`/`Cc`/`Date`/`Message-ID`）、`BODY`/`TEXT`、`NOT`/`OR` |
| 实时推送 | `IDLE`, `NOOP` | 支持 | 订阅对应主号本地归档变更信号 + 20 秒兜底轮询，无新消息时零全表扫描 |
| 条件同步 | `CONDSTORE` / `QRESYNC` / `SEARCH MODSEQ` | 不支持 | 当前 `go-imap/v2 v2.0.0-beta.8` 解析器在进入会话层前直接拦截 `SEARCH MODSEQ` 并返回 `NO [SERVERBUG]`（连接保持可用）；后端匹配层亦兜底拒绝并返回 `NO [CANNOT] MODSEQ is not supported` |
| 写操作 | `CREATE`, `DELETE`, `RENAME`, `SUBSCRIBE`, `UNSUBSCRIBE`, `APPEND`, `STORE`, `COPY`, `MOVE`, `EXPUNGE` | 明确拒绝 | 统一返回 `NO [READ-ONLY] Mailbox is read-only`，不修改本地归档或上游 iCloud 状态 |

## 3. 归档正文淘汰与占位回退

当某封邮件因全局归档容量上限（`evicted`）、超过单封 100 MiB 上限（`oversized`）、历史仅元数据迁移（`metadata`）或底层文件缺失（`missing`）而无原始 `.eml` 文件时，`FETCH BODY[]` 与 `RFC822.SIZE` 会确定性回退为带 `X-Mail-Archive-State` 响应头的标准 UTF-8 说明 MIME 报文，保证标准客户端拉取邮件列表或正文时不会中断连接。

## 4. 客户端接入要点

- **Thunderbird / Apple Mail / K-9 Mail / 标准 IMAP SDK**：服务器填部署主机名，端口填 `1993`（SSL/TLS），用户名填完整隐藏邮箱地址，认证方式选“普通密码”（使用面板签发的 IMAP 密码）或 `OAuth2`（使用 `/oauth2/v2.0/token` 换取的 `Bearer` 访问令牌）。
- 由于邮箱为只读视图，请在客户端关闭“将已删除邮件移至废纸篓”与“保存已发送副本到服务器”。

## 5. `go-imap/v2` 依赖锁定与升级验证规程

当前 `go.mod` 精确锁定 `github.com/emersion/go-imap/v2 v2.0.0-beta.8`。锁定原因与升级守则如下：

1. **为什么锁定在 `v2.0.0-beta.8`**：上游 `go-imap/v2` 尚未发布 `v2.0.0` 正式 tag，而其 `v2` 架构原生提供了流式 `FetchResponseWriter`、`ExtractBodySection`/`ExtractBinarySection` 及标准 `SessionSASL`/`Idle` 接口，显著优于已停止演进的 `v1`。精确锁定版本与 `go.sum` 哈希可避免上游预发布分支变更带来非预期破坏。
2. **协议检查**。确认认证能力集、越界或乱序 UID 集合、不支持的 `MODSEQ` 条件、只读模式下对写命令的拦截及归档淘汰后的占位行为。
3. **升级正式版**。上游发布 `v2.0.0+` 稳定版后，在独立 PR 中升级依赖。运行 `GOMEMLIMIT=512MiB GOMAXPROCS=2 go build -p 1 ./internal/publicimap ./internal/mail ./internal/httpserver`，并使用 IMAPS 客户端逐项确认上述行为后再合入。
