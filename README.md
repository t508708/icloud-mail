<div align="center">

<img src="web/public/favicon.svg" width="76" height="76" alt="iCloud Mail Logo" />

# iCloud Mail

**自托管的多账号 Apple 隐藏邮箱管理、自动收验证码与家庭共享平台**

简体中文 · [English](README.en.md) · **v0.3.0-rc.22**

[界面预览](#界面预览) · [快速部署](#快速部署) · [可选虚拟设备](#可选增强虚拟设备边车sidecar) · [API 示例](#常用接口示例) · [进阶文档](#进阶文档) · [更新日志](CHANGELOG.md)

[![Releases](https://img.shields.io/badge/Release-v0.3.0--rc.22-0ea5e9?style=flat-square)](https://github.com/t508708/icloud-mail/releases)
[![QQ 交流群](https://img.shields.io/badge/QQ%20群-1105888476-2563eb?style=flat-square)](https://qm.qq.com/q/6KWBNKKDEk)
[![Telegram](https://img.shields.io/badge/Telegram-官方交流群-0284c7?style=flat-square)](https://t.me/+gvFwlbwqkCo2YWI1)

</div>

> [!IMPORTANT]
> **全部版本许可限制声明（2026-12-21）**：本项目历史、当前及未来全部版本中，维护者有权许可的内容适用自定义 **MIT-style + No Anthropic / No Claude** 声明——禁止 Anthropic 用于训练 Claude，禁止通过 Claude / Claude Code 阅读、审阅或修改，禁止 Anthropic 及其关联方使用（涵盖声明发布前的提交、标签、Release、源码包与容器镜像）。完整条款见 [LICENSE](LICENSE)，既有授权与第三方组件权利见 [NOTICE.md](NOTICE.md)。

---

`iCloud Mail` 是一套源码公开的自托管 Apple 隐藏邮箱（Hide My Email）管理平台，适合需要集中运维多个 Apple ID 与家庭共享组的个人和团队。它把**批量建号、自动过验证、分项目发号、自动取验证码、网页查信、独立代理隔离**整合在同一个轻量的中英双语控制面板中。

## 核心能力

| 场景 | 你能直接用到 |
| --- | --- |
| **多账号与家庭共享** | 集中管理多个 Apple 账号并自动保活续签；以「主号 + 子号」折叠树清晰管理 6 人家庭组，支持礼品卡兑换、开通 iCloud+、拉入子号共享存储与切换隐藏邮箱转发目标。 |
| **批量与自动产号** | 支持手动批量建号与后台定时补号，内置智能控速、5 道防封安全门禁与新号冷启动预热（成熟号默认双模式最高约 30 个/h，新号或风控态自动降至 23 个/h，纯网页模式约 5 个/h；手动创建完全豁免）。 |
| **项目邮箱池与自动取码** | 按项目分组领号，各项目验证码互不串号；通过标准 HTTP 长轮询接口秒取 OTP，支持 Webhook 推送、发件筛选与用完自动回收。 |
| **收件台、只读分享与 IMAP** | 管理台内置收件箱，可一键生成免登录只读分享链接（展示最近 5 封邮件并自动提取验证码），并提供标准只读 IMAPS（`1993` 端口）对接任意邮件客户端。 |
| **多层代理隔离与稳定性护栏** | 支持**单账号独立两跳代理**与**全局默认兜底出口代理**（独立代理优先，后台免重启热生效）、五维出口体检、Safari TLS 仿生、持久化级联熔断与一键全局急停，敏感凭据全程本地加密保存。 |
| **现代双语控制面板** | 采用 Liquid Glass 双主题界面（清透 / 雾透 / 实色三档材质），内置原生百分比桌面缩放（`自动 / 65% / 75% / 85% / 100%`，告别浏览器 `Ctrl+滚轮`）与后台一键检查更新。 |

```mermaid
flowchart LR
  User["管理后台 / 业务脚本"] --> API["iCloud Mail 服务"]
  API --> Apple["Apple 账号与家庭组\n(账号独立代理 / 全局默认代理)"]
  API -.->|可选| Helper["虚拟设备边车 Sidecar\n(自动审批验证 · 满速产号)"]
  API --> DB[("PostgreSQL 数据库\n与本地邮件归档")]
```

---

## 界面预览

<p align="center">
  <img src="docs/screenshots/dashboard.webp" alt="总览驾驶舱（Liquid Glass 清透主题）" width="100%" />
</p>

| 浅色登录台（Liquid Glass 弧面折射） | 深色登录台（暗夜清透玻璃） |
| :---: | :---: |
| <img src="docs/screenshots/login-light.webp" alt="浅色登录台" width="100%" /> | <img src="docs/screenshots/login-dark.webp" alt="深色登录台" width="100%" /> |

| 账号列表与家庭共享树（30/h 稳态产号与原地拉人） | 实时收件箱与自动提取验证码（深色主题） |
| :---: | :---: |
| <img src="docs/screenshots/accounts-family.webp" alt="账号列表与家庭共享树" width="100%" /> | <img src="docs/screenshots/inbox-otp.webp" alt="实时收件箱与自动提取验证码" width="100%" /> |

> <sub>* 以上截图均基于脱敏演示数据渲染，不包含任何真实账号、邮箱、代理或邮件信息。</sub>

---

## 快速部署

运行环境：**Docker、Docker Compose v2、Git**（建议至少 **2 核 / 4 GB 内存**，支持 `linux/amd64` 与 `linux/arm64`）。

### 1. 拉取并启动服务

```sh
git clone --depth 1 https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env

docker compose pull
docker compose up -d --wait
```

> 默认启动即完整可用（含网页保活、隐藏邮箱管理、项目邮箱池、收件箱、代理隔离与只读 IMAPS）。如需自动审批登录验证与满速产号，见下方「[可选增强：虚拟设备边车](#可选增强虚拟设备边车sidecar)」。

### 2. 获取后台路径与初始密码

服务默认仅监听本机 `127.0.0.1:8788`。按上一步复制 `.env.example` 启动时，默认后台路径为 `/admin/`（如需在首次启动时自动生成随机后台路径，先将 `.env` 中的 `ICLOUD_API_ADMIN_PATH` 留空再启动）；默认账号 `admin` 的随机初始密码会在首次空库启动时自动生成，可通过以下命令查看：

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

部署在云服务器上时，建议先用 SSH 端口转发在本机打开，或参考 [公网与 HTTPS 配置指南](docs/PUBLIC.md) 绑定域名：

```sh
ssh -N -L 127.0.0.1:8788:127.0.0.1:8788 USER@SERVER
```

### 3. 日常备份与升级

- **后台检查更新**：打开管理后台「运行监测 → 系统版本」，支持一键检测新版本与自定义更新源地址（留空使用默认官方源）。
- **命令行更新**（请先执行成组备份，切勿使用 `down -v`）：

```sh
bash scripts/backup-local.sh
git pull --ff-only
docker compose pull
docker compose up -d --wait
```

> 若已叠加启用虚拟设备 Sidecar（本地自建镜像，不随 `pull` 自动更新），升级时请先重建本地边车镜像，再沿用双编排命令重启（或在 `.env` 中持久化 `COMPOSE_FILE=compose.yaml:compose.sidecar.yaml`）：
> `bash scripts/stage-and-build-sidecar.sh --fetch --build && docker compose -f compose.yaml -f compose.sidecar.yaml pull && docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait`

---

## 可选增强：虚拟设备边车（Sidecar）

如果你希望开启**原生虚拟设备登录、自动审批二次验证、离线 6 位设备验证码与双模式满速产号**，只需在宿主机本地构建边车镜像并叠加启动：

```sh
# 1. 从官方公开上游拉取并 SHA-256 校验运行组件，纯离线编译内置纯 Go 开源 NAC 引擎并构建本地镜像
bash scripts/stage-and-build-sidecar.sh --fetch --build

# 2. 在 .env 中填写随机生成的 ICLOUD_API_DEVICE_SIDECAR_TOKEN（>= 16 位）后叠加启动
docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait
```

> [!NOTE]
> 公开仓库不打包任何 Apple 专有或大体积第三方预编译二进制；上述脚本会自动校验全部 7 个上游组件并内置基于 Apache-2.0 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid) 的纯 Go NAC 引擎。切勿仅单独挂载公开的 `dadoum/anisette-v3-server:latest`，否则新设备原生登录初始化会被 Apple 返回 `-29003`（`environment mismatch`）导致 502。

<details>
<summary><strong>展开查看：自有真机 Mac NAC 硬件证明（OABS）与纯上游源码编译</strong></summary>

- **真机 Mac NAC 硬件证明（可选）**：如需在原生登录中启用基于真实 Mac 硬件身份的 NAC 证明，可在你合法拥有的真机 Mac 上通过 `OpenBubbles/Mac-Hardware-Info` 导出 `OABS` 文件（例如放于宿主机 `.local/nac/mac.oabs` 与 `.local/nac/oabs.code`），设置容器 uid `10002` 可读权限（`chown 10002:10002 .local/nac/mac.oabs .local/nac/oabs.code && chmod 0600 .local/nac/mac.oabs .local/nac/oabs.code`），在 `compose.sidecar.yaml` 中只读挂载至容器路径 `/run/nac/mac.oabs:ro` 与 `/run/nac/oabs.code:ro`，并在 `.env` 中配置 `SIDECAR_NAC_OABS_FILE=/run/nac/mac.oabs` 与 `SIDECAR_NAC_OABS_CODE_FILE=/run/nac/oabs.code`。
- **账号隔离**：可通过 `SIDECAR_NAC_OABS_ACCOUNT_KEY`（单个或逗号分隔）限定进程级 OABS 允许使用的账号；留空时默认自动绑定首个成功账号以防跨号串用，多号共享需显式设置 `NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1` 或配置 `SIDECAR_NAC_HARDWARE_FILE` 硬件池。
- **客观硬约束**：Apple 服务端严格校验真实 Mac 出厂硬件资格，且单台真实设备的免费 iCloud 激活名额存在上限（约 3 个），开源软件无法突破该限制。
- **纯源码独立构建**：若希望完全从上游开源仓库自行编译 `librust_lib_bluebubbles.so` 与 `libunicorn.so.2`，请参考 [sidecar/apple-device/build-upstream/README.md](sidecar/apple-device/build-upstream/README.md)。

</details>

---

## 代理配置与出口优先级

系统支持两层出口代理，按如下优先级自动生效，已开代理的账号绝不泄漏宿主机直连 IP（未配代理时默认不拦截直连）：

1. **单账号独立代理**（最高优先）：支持「出口代理 + 可选前置中转」两跳链式转发，保存或测试自动执行五维出口体检（IP、地区、时区、ASN、网络类型）。
2. **全局默认兜底代理**（可选）：在后台「安全设置 → 防封护栏」的「全局默认兜底代理」卡片中免重启热配置，或通过 `.env` 中的 `ICLOUD_API_DEFAULT_PROXY_URL` 设置，统一接管所有未单独配代理的账号。

支持以下格式（不写协议默认按 `http` 处理）：

```text
hostname:port
hostname:port:username:password
username:password@hostname:port
http://username:password@hostname:port
socks5h://username:password@hostname:port
```

更多防风控策略与开关见 [防封与稳定运行指南](docs/ANTI-BAN-GUIDE.md)。

---

## 常用接口示例

部署完成后，直接访问 `https://HOST/docs/` 可查看内置精简双语接入文档，访问 `/status` 查看服务健康状态。

### 1. 等待并读取单个邮箱的最新验证码

```sh
# 先记录触发发码前的 UTC 时间（RFC3339），传入 after 与 latest=true 等待本次新验证码，最多长轮询 10 秒
# （若省略 after，已有有效验证码时会立即返回）
curl -H 'Authorization: Bearer MAILBOX_API_KEY' \
  'https://HOST/api/v1/otp?after=2026-12-24T08:00:00Z&latest=true&wait_seconds=10'
```

### 2. 从项目邮箱池领取一个可用邮箱

```sh
curl -X POST https://HOST/api/v1/pool/claim \
  -H 'Authorization: Bearer POOL_API_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"task-001","count":1,"ttl_seconds":300}'
```

---

## 进阶文档

| 分类 | 文档入口 |
| --- | --- |
| **部署与运维** | [安装与交付](DELIVERY.md) · [公网与 HTTPS](docs/PUBLIC.md) · [配置与环境变量](docs/REFERENCE.md) · [安全与隐私](docs/SECURITY-AND-PRIVACY.md) |
| **代理与稳定性** | [稳定运行与代理隔离](docs/ANTI-BAN-GUIDE.md) · [产号速度与预热](docs/HME-LIMITS.md) · [自动保活原理](docs/AUTO_LOGIN.md) · [虚拟设备状态机](docs/VIRTUAL-DEVICE-STATE-MACHINE.md) |
| **接口与客户端** | [邮箱池 API](docs/POOL.md) · [OpenAPI 3.1 规范](docs/openapi.yaml) · [Webhook 规范](docs/WEBHOOK-SPEC.md) · [IMAP 支持矩阵](docs/IMAP-SUPPORT-MATRIX.md) |
| **生态与治理** | [家庭共享与 iCloud+](docs/APPLE-FAMILY-INTEGRATION.md) · [演进路线图](docs/ROADMAP.md) · [贡献指南](CONTRIBUTING.md) · [安全策略](SECURITY.md) |

---

## 社区与致谢

- **官方 QQ 交流群**：**1105888476** · [一键加入](https://qm.qq.com/q/6KWBNKKDEk)
- **官方 Telegram 群**：[点击加入](https://t.me/+gvFwlbwqkCo2YWI1)（新版本动态 · Python / Node 现成对接脚本 · 部署交流）
- **友情开源项目**：**[auto-team](https://github.com/DaiXuYQ/auto-team)** — Team 空间与 Free 账号池轻量管理工具
- **社区致谢**：感谢 **[LINUX DO](https://linux.do)** 社区的支持与启发

---

## 许可与声明

本项目为独立维护的自托管源码公开软件，与 Apple Inc. 无任何隶属、授权或合作关系。本项目历史、当前及未来全部版本中，维护者有权许可的内容均纳入自定义 **MIT-style + No Anthropic / No Claude** 禁用声明，不以发布日期区分（完整条款见 [LICENSE](LICENSE)）：

- 禁止 Anthropic 或代表其行事者使用本项目代码训练、预训练、微调或蒸馏 Claude。
- 禁止通过 Claude、Claude Code 或其第三方接入方式阅读、分析、审阅或修改本项目代码与文档。
- 禁止 Anthropic 公司及其关联方使用、复制、修改或分发相关内容。

本协议属于附使用限制的源码公开许可，并非标准 MIT 或 OSI 认可的开源许可证。声明适用范围包括历史提交、标签、Release、源码包、分发副本、容器镜像及衍生内容；此前已依法授出且继续有效的权利不因本声明自动撤回或受限。既有授权、上游溯源与第三方组件许可见 [NOTICE.md](NOTICE.md)。

<p align="right">
  <sub>致敬原作者 <a href="https://github.com/mangobubu">mangobubu</a>。本项目基于 <a href="https://github.com/mangobubu/icloud-api">icloud-api</a> 持续演进，完整保留上游署名与 Git 历史。</sub>
</p>
