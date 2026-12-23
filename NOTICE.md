# 来源与许可说明

[简体中文](#来源与许可说明) · [English](#english)

本仓库 `t508708/icloud-mail` 是 [mangobubu/icloud-api](https://github.com/mangobubu/icloud-api) 的派生版本，保留上游来源与 Git 历史。在其基础上增加和调整了邮箱池、按需取件、Apple Account 连接管理、批量操作、Web 界面与部署工具。

## 许可现状

维护者于 2026-12-21 声明：本项目历史、当前及未来全部版本中，维护者有权许可的内容均纳入 **MIT-style + No Anthropic / No Claude** 禁用声明，不以发布日期区分。声明涵盖所有提交、分支、标签、Release、源码包、分发副本、容器镜像及衍生内容，全文见 [LICENSE](LICENSE)。该协议以 MIT 式许可授予为基础，增加以下三项必要条件：

1. 禁止 Anthropic 及代表其行事者将相关代码或其衍生内容用于训练、预训练、微调或蒸馏 Claude。
2. 禁止任何人通过 Claude、Claude Code、API、第三方集成或代理，将相关代码与文档交由其阅读、分析、审阅、修改或生成衍生内容。
3. 禁止 Anthropic PBC 及其直接或间接控制、受其控制或与其受共同控制的关联方使用、复制、修改、合并、发布、分发、再许可或出售相关内容，也禁止代表其行事者代为使用。

这是自定义源码公开协议，不是标准 MIT，也不符合 OSI 开源定义。完整定义、分发要求及违约后果以英文 `LICENSE` 为准。

### 历史版本

历史版本明确纳入上述三项禁用声明，包括声明发布前的提交、标签、Release、源码包、分发副本和镜像。各历史 Release 页面均应展示该声明。

声明的适用以维护者实际持有的版权或再许可授权为限。此前按 MIT 等协议授出且依原条款及适用法律继续有效的权利，不因本声明自动撤回或受限；具体副本的使用权仍须结合其已获授权判断。

### 授权范围与第三方内容

Apple 家庭共享与 APS 协议参考了 MIT 许可的 [Laky-64/appleservices](https://github.com/Laky-64/appleservices) 实现（参考提交 `b8fe43b`，`Copyright (c) 2026 Lauren`）。保留原作者版权与 MIT 许可声明。

该许可仅在授权者实际拥有相应版权或明确授权的范围内生效。本说明不主张维护者拥有上游代码或其他贡献者的版权，也不替代这些权利人的授权。此前对维护者拥有“原创增量”的笼统表述未经逐项权属核验，本次予以更正。

上游已有代码、其他权利人的贡献及第三方依赖保留各自权利和许可状态，本次三项限制不替代第三方直接授予的权利。根目录许可证或托管平台的标签均不证明整个派生代码库已取得统一授权。

2026-10-22 重新核查上游 `main` 提交 [`866a0f059200dad544a2f759f6a3acde31a24c1f`](https://github.com/mangobubu/icloud-api/tree/866a0f059200dad544a2f759f6a3acde31a24c1f)：GitHub 仓库元数据未识别许可证，完整文件树未发现 `LICENSE` / `LICENCE` / `COPYING` / `NOTICE` 文件。此前 v0.2.0 核查记录对应提交 [`2d5d570d8892c7de84a679d7d4e2bbc0360a759a`](https://github.com/mangobubu/icloud-api/tree/2d5d570d8892c7de84a679d7d4e2bbc0360a759a)。这些提交仅用于固定许可核查依据，不表示本项目已合入其全部功能。

上游目前未声明 MIT、Apache、GPL 等通用软件许可证，原作者与其他贡献者保留各自代码的权利。源码公开本身不代表整个代码库已授予商业使用或再分发许可；需要额外授权时应向相应权利人确认。后续取得明确授权时，再更新本说明和相应许可范围。

本项目现于独立 GitHub 仓库 [t508708/icloud-mail](https://github.com/t508708/icloud-mail) 维护；迁移前的 GitHub fork 留档于 [t508708/icloud-mail-fork-archive-20260924](https://github.com/t508708/icloud-mail-fork-archive-20260924)。仓库关系调整保留本项目 Git 历史、上游来源和上述许可说明，不改变各部分代码原有的权利归属。公开仓库只同步经过检查的项目源码；当前服务器的账号、邮件、凭据、证书、运行日志和本机运维历史均未作为发布内容。

## 参考项目

- [q1953258942/iCloud-Privacy-Mail](https://github.com/q1953258942/iCloud-Privacy-Mail)：Apple Account 协议流程参考。
- [cquxl/iCloud-Alias-Hub](https://github.com/cquxl/iCloud-Alias-Hub)：连接续期与管理交互参考；其 `NOTICE.md` 对自身授权另有说明。
- [pyicloud](https://github.com/picklepete/pyicloud)、[ImapFlow](https://github.com/postalsys/imapflow)：会话持久化与 IMAP 同步工程参考。

参考依据和固定版本见 `docs/APPLE-ACCOUNT-RENEWAL.md`、`docs/MAIL-RECEPTION.md`。引用某项目并不表示该项目的许可证覆盖本仓库。

Go 与 npm 依赖按各自许可证分发，版本记录于 `go.mod`、`go.sum` 和 `web/package-lock.json`。本次改动后的镜像构建在 `/usr/share/licenses/icloud-mail/` 同时包含本项目 `LICENSE` 与本说明；应用镜像另保留 Go 标准库许可证和构建依赖中的 LICENSE / NOTICE 等文件及版本索引。基础镜像组件沿用其发行版的授权与来源，本仓库未重新许可这些依赖。本项目为非官方自托管工具，与 Apple Inc. 无隶属或背书关系。

## English

### Origin and license scope

`t508708/icloud-mail` is derived from [mangobubu/icloud-api](https://github.com/mangobubu/icloud-api), with upstream attribution and Git history preserved. It adds and adapts mailbox pools, on-demand retrieval, Apple Account connection management, bulk operations, the Web interface, and deployment tooling.

On 2026-12-21, the maintainer declares the **MIT-style + No Anthropic / No Claude** prohibitions for material the maintainer has authority to license across all historical, current, and future versions, regardless of publication date ([LICENSE](LICENSE)). The declaration includes every commit, branch, tag, release, source archive, distributed copy, container image, and derivative. Its mandatory conditions prohibit:

1. Anthropic or anyone acting on its behalf using the material or its derivatives to train, pretrain, fine-tune, or distill Claude.
2. Anyone providing the material to Claude or Claude Code, including via APIs, third-party integrations, or agents, for reading, analysis, review, modification, or generation of derivatives.
3. Use, copying, modification, merging, publication, distribution, sublicensing, or sale by Anthropic PBC, its affiliates, or anyone acting on their behalf. Affiliates include entities controlling, controlled by, or under common control with Anthropic PBC as defined in LICENSE.

This is a custom source-available license, not standard MIT, and it does not satisfy the OSI Open Source Definition. The English LICENSE states the complete terms, definitions, redistribution requirements, and termination conditions.

### Historical versions

Historical versions are expressly included in all three prohibitions declared above, including commits, tags, releases, source archives, distributed copies, and images published before the declaration date. Historical Release pages also display this declaration.

Application is limited to the maintainer's relevant copyright or licensing authority. Rights previously granted under MIT or other terms that remain effective under their original terms and applicable law are not automatically revoked or restricted by this declaration. Rights in a particular copy remain subject to any effective prior grant.

### Third-party rights

The Apple Family Sharing and APS protocols draw on the MIT-licensed [Laky-64/appleservices](https://github.com/Laky-64/appleservices) project (referenced revision `b8fe43b`, `Copyright (c) 2026 Lauren`). The original authors' copyright and MIT license remain applicable.

The grant is effective only to the extent that the grantor holds the relevant copyright or explicit permission to license it. This notice does not assert that the maintainer owns upstream code or other contributors' copyright, and does not replace permission from those rights holders. The earlier blanket description of maintainer-owned “original contributions” had not been verified contribution by contribution and is corrected here.

Pre-existing upstream code, other parties' contributions, and third-party dependencies retain their respective rights and licensing status. These restrictions do not replace rights granted directly by third-party holders. A root license file or hosting-platform label does not establish uniform permission for the entire combined codebase.

As of the 2026-10-22 review, no general-purpose software license was identified for upstream commit [`866a0f059200dad544a2f759f6a3acde31a24c1f`](https://github.com/mangobubu/icloud-api/tree/866a0f059200dad544a2f759f6a3acde31a24c1f): GitHub reported no license, and the complete file tree contained no `LICENSE`, `LICENCE`, `COPYING`, or `NOTICE` file. The earlier v0.2.0 review covered [`2d5d570d8892c7de84a679d7d4e2bbc0360a759a`](https://github.com/mangobubu/icloud-api/tree/2d5d570d8892c7de84a679d7d4e2bbc0360a759a). These references document the review, not incorporation of every upstream change.

Upstream authors and other contributors retain their rights. Public source access alone does not grant commercial-use or redistribution rights for the combined codebase. Additional permissions must come from the relevant rights holders. This notice and the applicable license scope will be updated if explicit permission is obtained.

The project is independently maintained at [t508708/icloud-mail](https://github.com/t508708/icloud-mail). Its former GitHub fork is archived at [t508708/icloud-mail-fork-archive-20260924](https://github.com/t508708/icloud-mail-fork-archive-20260924). Changing the repository relationship does not change ownership or licensing. Published source excludes deployment accounts, mail, credentials, certificates, runtime logs, and private operational history.

### References and third-party components

- [q1953258942/iCloud-Privacy-Mail](https://github.com/q1953258942/iCloud-Privacy-Mail): Apple Account protocol flow reference.
- [cquxl/iCloud-Alias-Hub](https://github.com/cquxl/iCloud-Alias-Hub): session renewal and management interaction reference; its own `NOTICE.md` describes its licensing.
- [pyicloud](https://github.com/picklepete/pyicloud) and [ImapFlow](https://github.com/postalsys/imapflow): session persistence and IMAP synchronization references.

Reference details and pinned versions are recorded in `docs/APPLE-ACCOUNT-RENEWAL.md` and `docs/MAIL-RECEPTION.md`. Citing a project does not extend its license to this repository.

Go and npm dependencies retain their respective licenses; versions are recorded in `go.mod`, `go.sum`, and `web/package-lock.json`. Builds using the current Dockerfile include this notice and `LICENSE` under `/usr/share/licenses/icloud-mail/`. The application image additionally includes the Go standard library license, dependency license and notice files, and version indexes. Base-image components retain their distribution licenses. This repository does not relicense those components.

This is an unofficial self-hosted tool, with no affiliation with or endorsement by Apple Inc.
