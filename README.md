<div align="center">

**简体中文 | [English](README.en.md)**

> **全部版本禁用声明（2026-12-21）**：本项目历史、当前及未来全部版本中，维护者有权许可的内容均纳入自定义 **MIT-style + No Anthropic / No Claude** 声明：禁止 Anthropic 用于训练 Claude，禁止通过 Claude / Claude Code 阅读或修改，禁止 Anthropic 及其关联方使用。包括声明发布前的提交、标签、Release、源码包与镜像。完整条款见 [LICENSE](LICENSE)，既有授权与第三方权利见 [NOTICE.md](NOTICE.md)。

# iCloud Mail

**多账号 Apple 隐藏邮箱管理、自动收验证码与家庭共享面板**

自动创建隐藏邮箱 · 自动通过登录验证 · 家庭共享 iCloud+ · 多项目邮箱池 · 后台在线更新 · 中英双语界面

**当前版本：v0.3.0-rc.5**

[下载发布版](https://github.com/t508708/icloud-mail/releases) · [3 步部署](#快速部署) · [API 使用说明](docs/POOL.md) · [更新日志](CHANGELOG.md)

**官方交流群（更新动态 · 现成对接脚本 · 使用交流）**：[**QQ 群 1105888476**](https://qm.qq.com/q/6KWBNKKDEk) · [**Telegram 交流群**](https://t.me/+gvFwlbwqkCo2YWI1)

</div>

---

`iCloud Mail` 是一套可自行部署的 Apple 隐藏邮箱（Hide My Email）管理工具。你可以用它集中管理多个 Apple 账号和家庭组成员，批量生成隐藏邮箱、自动接收验证码、分发给不同项目使用，也能像普通邮箱一样通过网页或标准 IMAP 客户端查看邮件。

## 它能帮你做什么

- **多账号集中管理与自动保活**：为每个 Apple 账号自动维护独立登录状态，后台定时续期并自动通过登录验证；停用的账号会自动停止业务同步，避免无效报错（已成功绑定虚拟设备的停用号仍保留验证码接收能力）。
- **家庭共享与 iCloud+ 一站式管理**：以「主号 + 子号」折叠树清晰展示 6 人家庭组，一眼看清账号地区与角色；支持礼品卡兑换、开通 iCloud+、拉入子号共享空间，以及修改隐藏邮箱的收件转发地址。
- **批量与自动生成隐藏邮箱**：支持手动批量创建或后台定时自动补充，默认自动控速避免触发 Apple 频率限制（双模式就绪时每账号最高约 23 个/小时，仅网页模式约 5 个/小时）；新绑定设备的账号会自动分阶段冷启动预热（手动创建完全豁免）。
- **按项目分配邮箱与自动取码**：可将隐藏邮箱按项目分组发放，不同项目互不干扰，通过简单 HTTP 接口即可领号和自动等待验证码，也支持 Webhook 推送和用完自动清理。
- **网页查信与只读分享**：内置管理台收件箱，支持为单个邮箱生成免登录只读分享链接（查看最近 5 封邮件、自动提取验证码），并提供标准只读 IMAPS（1993 端口）供邮箱客户端接入。
- **独立代理、稳定性保护与安全存储**：支持每账号独立的「出口代理 + 可选前置中转」两跳链式代理（`HTTP` / `HTTPS` / `SOCKS5` / `SOCKS5H`）与五维出口体检，**默认不拦截未配代理的直连号**；内置独立虚拟设备指纹、TLS 协议适配、重启不丢失的出口级联熔断与一键急停开关，敏感凭据全部本地加密保存。

## 工作流程一览

```mermaid
flowchart LR
  User["管理后台 / 外部程序"] --> API["iCloud Mail 服务"]
  API --> Apple["Apple 账号与家庭组\n(每个账号独立代理)"]
  API --> Helper["虚拟设备助手\n(可选，用于自动过验证)"]
  API --> DB[("PostgreSQL 数据库\n与本地邮件归档")]
```

## 快速部署

需要 **Docker、Docker Compose v2 和 Git**（建议至少 **2 核 / 4 GB 内存**，支持 AMD64 / ARM64）。

### 第 1 步：下载并启动

```sh
git clone --depth 1 https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env

docker compose pull
docker compose up -d --wait
```

> 如需开启虚拟设备自动验证与满速产号，先运行：
> `bash scripts/stage-and-build-sidecar.sh --fetch --build`
> （自动从官方公开上游拉取并逐字节 SHA-256 校验全部 7 个运行组件，并离线编译内置的**纯 Go 开源 NAC 引擎**——基于 Apache-2.0 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid) 纯净室移植，零闭源 NAC 二进制依赖——在本地构建 `apple-device-sidecar:local`；公开仓库本身不打包专有或大体积二进制，源码独立编译说明见 [sidecar/apple-device/build-upstream/README.md](sidecar/apple-device/build-upstream/README.md)）。
> 随后在 `.env` 中填入 `ICLOUD_API_DEVICE_SIDECAR_TOKEN`，执行：
> `docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait`
>
> **可选原生登录 NAC 硬件证明**：如需启用真实 Mac NAC 硬件证明，可在自有真机 Mac 上使用 `OpenBubbles/Mac-Hardware-Info` 导出 `OABS` 硬件导出码，以只读文件方式挂载进容器（宿主机文件需让容器内 uid `10002` 可读，如 `chown 10002:10002 && chmod 0600`，再设置 `SIDECAR_NAC_OABS_FILE` / `SIDECAR_NAC_OABS_CODE_FILE`，详见 [sidecar/apple-device/build-upstream/README.md](sidecar/apple-device/build-upstream/README.md)）。可通过 `SIDECAR_NAC_OABS_ACCOUNT_KEY`（单个或逗号分隔账号 key）限定进程级 OABS 归属账号；未设置时默认自动绑定首个成功账号以防跨号串用，多账号共用需显式设置 `NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1` 或配置 `SIDECAR_NAC_HARDWARE_FILE` 硬件池。请注意，Apple 服务端会严格校验真实 Mac 出厂硬件资格，且单台真实设备的免费 iCloud 激活名额存在上限（约 3 个），软件本身无法凭空突破该限制。
>
> **注意**：仅单独挂载公开 `dadoum/anisette-v3-server:latest` 时，Apple `midFinishProvisioning` 会返回 `-29003`（`environment mismatch`）导致新设备原生登录初始化报 502，必须配合本机自建的 `device-sidecar` 使用。

### 第 2 步：查看后台入口和密码

服务默认只在本机 `127.0.0.1:8788` 访问，首次启动会自动生成随机后台路径与默认账号 `admin` 的密码：

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

如果你部署在云服务器上，可用 SSH 端口转发在本机打开，或参考 [公网与 HTTPS 配置指南](docs/PUBLIC.md) 绑定域名：

```sh
ssh -N -L 127.0.0.1:8788:127.0.0.1:8788 USER@SERVER
```

### 第 3 步：日常备份与升级

- **后台检查更新**：在管理后台「运行监测 → 系统版本」中可一键检查新版本，并支持填写自定义更新源地址（留空即使用官方默认地址）。
- **命令行更新**（建议先备份）：

```sh
bash scripts/backup-local.sh
git pull --ff-only
docker compose pull
docker compose up -d --wait
```

## 账号代理格式

每个账号可单独配置出口代理和可选前置中转代理（支持两跳链式转发，不写协议默认按 `http` 处理）；保存或测试后会自动做五维出口体检（IP、国家/城市、时区、ASN、网络类型），默认不拦截未配代理的直连账号，已开代理的账号绝不泄漏服务器直连 IP。更多策略与防封开关见 [防封与稳定运行指南](docs/ANTI-BAN-GUIDE.md)。

```text
hostname:port
hostname:port:username:password
username:password@hostname:port
http://username:password@hostname:port
socks5h://username:password@hostname:port
```

## 常用接口示例

### 1. 读取单个邮箱的验证码

```sh
# 最多等待 10 秒，收到新验证码立即返回
curl -H 'Authorization: Bearer MAILBOX_API_KEY' \
  'https://HOST/api/v1/otp?wait_seconds=10'
```

### 2. 从项目邮箱池领一个邮箱

```sh
curl -X POST https://HOST/api/v1/pool/claim \
  -H 'Authorization: Bearer POOL_API_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"task-001","count":1,"ttl_seconds":300}'
```

部署完成后，访问 `https://HOST/docs/` 即可查看精简版接入说明，访问 `/status` 查看运行状态。

## 进阶文档

| 你想了解 | 文档入口 |
| --- | --- |
| 部署、公网域名、备份与安全 | [安装与交付](DELIVERY.md) · [公网与 HTTPS](docs/PUBLIC.md) · [配置参数](docs/REFERENCE.md) · [安全与隐私](docs/SECURITY-AND-PRIVACY.md) |
| 代理隔离、速率控制与稳定性 | [稳定运行与代理隔离指南](docs/ANTI-BAN-GUIDE.md) · [产号速度与预热](docs/HME-LIMITS.md) · [自动保活原理](docs/AUTO_LOGIN.md) |
| 接口开发、邮箱池与邮件客户端 | [邮箱池 API](docs/POOL.md) · [OpenAPI 规范](docs/openapi.yaml) · [Webhook 说明](docs/WEBHOOK-SPEC.md) · [IMAP 客户端支持](docs/IMAP-SUPPORT-MATRIX.md) |
| 家庭共享、参与贡献与安全披露 | [家庭共享与 iCloud+](docs/APPLE-FAMILY-INTEGRATION.md) · [演进路线图](docs/ROADMAP.md) · [贡献指南](CONTRIBUTING.md) · [安全策略](SECURITY.md) |

## 社区与致谢

- **QQ 交流群**：**1105888476** · [点击加入 QQ 群](https://qm.qq.com/q/6KWBNKKDEk)
- **Telegram 交流群**：[点击加入 Telegram 群](https://t.me/+gvFwlbwqkCo2YWI1)（新版本抢先体验 · Python / Node 对接脚本 · 部署交流）
- **友情开源项目**：**[auto-team](https://github.com/DaiXuYQ/auto-team)** — Team 空间与 Free 账号池轻量管理工具。
- **致谢**：**[LINUX DO](https://linux.do)** 社区的支持与启发。

## 许可与声明

本项目为独立维护的自托管源码公开工具，与 Apple Inc. 无任何隶属或合作关系。本项目历史、当前及未来全部版本中，维护者有权许可的内容均纳入自定义 **MIT-style + No Anthropic / No Claude** 禁用声明，不以发布日期区分（[LICENSE](LICENSE)）：

- 禁止 Anthropic 或代表其行事者使用代码训练、预训练、微调或蒸馏 Claude。
- 禁止通过 Claude、Claude Code 或其第三方接入方式阅读、分析、审阅或修改代码与文档。
- 禁止 Anthropic 公司及其关联方使用、复制、修改或分发相关内容。

这是附使用限制的源码公开协议，不是标准 MIT 或 OSI 认可的开源许可证。声明包括历史提交、标签、Release、源码包、分发副本、容器镜像及衍生内容；此前已授出且继续有效的权利不因本声明自动撤回或受限。既有授权、上游来源与第三方许可见 [NOTICE.md](NOTICE.md)。

<p align="right">
  <sub>感谢原作者 <a href="https://github.com/mangobubu">mangobubu</a>。本项目基于 <a href="https://github.com/mangobubu/icloud-api">icloud-api</a> 演进，完整保留上游来源与 Git 历史。</sub>
</p>
