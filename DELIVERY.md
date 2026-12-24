# 安装与交付

官方仓库：<https://github.com/t508708/icloud-mail>。当前版本为 **v0.3.0-rc.5**（预发布候选版），支持 GHCR 多架构镜像（`linux/amd64`、`linux/arm64`）、私人预发布镜像源、源码构建以及 Linux amd64 离线镜像包，完整演进记录见 [更新日志](CHANGELOG.md)。仓库仅包含 Web 控制面板、Go 核心网关、Sidecar 设备边车源码（含上游拉取校验脚本与纯源码独立编译脚本）与 Docker 编排定义，不含任何专有/第三方预编译二进制、真实账号、邮件、密钥、证书或服务器运行数据。许可限制与上游致谢见 [LICENSE](LICENSE) 与 [NOTICE.md](NOTICE.md)。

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
- **启用原生虚拟设备硬件证明边车（推荐）**：直接执行 `bash scripts/stage-and-build-sidecar.sh --fetch --build`（自动从官方公开上游拉取全部 7 个运行组件并完成逐字节 SHA-256 强校验，同时纯离线编译内置的**纯 Go 开源 NAC 引擎**——基于 Apache-2.0 `fenleon/open-madrid` 纯净室移植，零闭源 NAC 二进制依赖——随后在本地构建 `apple-device-sidecar:local`；若本机 `/opt/icloud-mail-vendor/sidecar` 已有离线资产可直接运行 `--build`；如需从上游开源仓库纯源码编译详见 [`sidecar/apple-device/build-upstream/README.md`](sidecar/apple-device/build-upstream/README.md)），在 `.env` 中配置 `ICLOUD_API_DEVICE_SIDECAR_TOKEN` 后使用叠加编排启动（单挂公开 `dadoum/anisette-v3-server` 会因 Apple 返回 `-29003` 无法完成新设备原生登录初始化）：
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

首次空库启动自动生成管理员密码、随机管理路径、OAuth Token、HKDF v2 主密钥环与 IMAPS 自签证书并保存在 `icloud_api_keys` 卷：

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

### 后台在线版本更新中心

管理后台内置系统版本更新面板（接口 `GET/PUT /{admin_path}/api/v1/system/version`）：
- **可配置远端源**：支持在后台设置并持久化自定义公网 HTTPS 更新地址（支持 GitHub / Gitea / Forgejo 仓库地址或私有预发布 JSON 清单 URL），未设置时自动使用默认官方仓库地址。
- **安全校验与热升级**：内置公网 IP 解析钉死防 SSRF、`SHA256SUMS` 摘要强校验；二进制部署支持在线原子替换与一键回滚，Docker 部署自动生成带目标镜像标签的 `docker compose up -d --pull always --no-deps icloud-api` 升级命令。

## 5. 离线打包与固定版本交付

无外网或需离线交付时，维护者可在干净标签上构建 `icloud-api:TAG` 与 `icloud-api-postgres:TAG` 后运行 `bash scripts/package-release.sh TAG`，生成源码归档、Linux amd64 离线镜像包与外部 `SHA256SUMS`：

```sh
sha256sum --ignore-missing -c SHA256SUMS
unzip icloud-mail-v0.3.0-rc.5-linux-amd64.zip
cd icloud-mail-v0.3.0-rc.5
cp -n .env.example .env
chmod 600 .env
docker load -i images/linux-amd64.tar.gz
docker compose -f compose.yaml -f compose.offline.yaml up -d --no-build --pull never --wait
```

## 发布记录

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
