# Apple Device Sidecar 上游资产拉取与源码独立构建说明

`apple-device-sidecar`（`sidecar/apple-device/`）运行期需要 7 个组件文件（合计约 102 MB）。为保持公开代码仓库轻量化并遵循第三方许可证及 Apple 专有资产合规要求，**本仓库不打包、不分发任何第三方预编译或 Apple 专有二进制文件**；仓库完整提供**官方公开上游一键拉取校验脚本**与**纯上游开源源码独立编译套件**，由部署者在本地自行拉取校验或从零编译。

---

## 资产清单与来源

| 组件 | 本地缓存相对路径（默认 `<repo>/.local/` 或 `/opt/icloud-mail-vendor/sidecar/`） | 来源与版本 | 许可证 / 归属说明 |
| --- | --- | --- | --- |
| OpenBubbles Linux FFI 库 | `openbubbles-linux/librust_lib_bluebubbles.so` | [OpenBubbles/openbubbles-app](https://github.com/OpenBubbles/openbubbles-app) `v1.15.0+205` (`852c9910`) + [OpenBubbles/rustpush](https://github.com/OpenBubbles/rustpush) (`6b6d6b90`) + [OpenBubbles/apple-private-apis](https://github.com/OpenBubbles/apple-private-apis) (`60238d75`) | Apache-2.0 (`openbubbles-app`) + **SSPL-1.0** (`rustpush`) + MPL-2.0 (`apple-private-apis`) |
| OpenBubbles FFI 契约声明 | `openbubbles-linux/frb_generated.dart` | 同上 `lib/src/rust/frb_generated.dart` | Apache-2.0（用于 ABI 契约参考与构建校验） |
| Unicorn Engine 运行时 | `sap-linux/ipatool/unicorn/2.1.4/ddb196ec.../libunicorn.so.2` | [unicorn-engine/unicorn](https://github.com/unicorn-engine/unicorn) `2.1.4`（官方 PyPI wheel 或源码编译） | **GPL-2.0** |
| Apple SAP 框架资产（4 文件） | `sap-linux/ipatool/sap/apple-assets-v2/{CommerceCore,CommerceKit,CoreFP,CoreFP.icxs}` | Apple 官方软件更新 CDN `OSXUpd10.9.pkg`（亦可由开源提取器 `sap-helper/cmd/fetch-assets` 按 HTTP Range 重新流式提取） | Apple 专有资产（完整来源与版权声明见 `THIRD_PARTY_NOTICES.md`） |

> 说明：`bash scripts/stage-and-build-sidecar.sh --fetch --build` 镜像构建已内置**纯 Go 开源 NAC 引擎**（`/app/nac-signer`，默认 `SIDECAR_NAC_MODE=pure`，基于 Apache-2.0 协议的 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid) `v0.2.0` 纯净室移植，**零闭源二进制依赖**；本仓库不包含任何 Apple 专有 NAC 二进制 `IMDAppleServices` / `libxnu_io_enc.so` 或第三方反汇编提取汇编如 `Smoothstep/apple-gen` 的 `encrypt.s`）。未提供真机 Mac OABS 硬件导出文件时，`device-sidecar` 仍可完整执行既有账号的原生虚拟设备登录、自动审批验证码、隐藏邮箱产号、家庭共享与 Store SAP 签名。

---

## 路线一：从官方公开上游一键拉取校验并构建（推荐）

```sh
# 1. 自动从 OpenBubbles Release、PyPI 与 Apple 官方 CDN 拉取全部 7 个文件，
#    逐字节校验 SHA-256，并以纯离线方式编译内置的纯 Go 开源 NAC 引擎（nac-signer），
#    在本地构建 apple-device-sidecar:local
bash scripts/stage-and-build-sidecar.sh --fetch --build

# 2. 在 .env 中填入 ICLOUD_API_DEVICE_SIDECAR_TOKEN（>= 16 位随机字符串）
# 3. 启动主服务 + 虚拟设备边车
docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait
```

> 若宿主机已在 `/opt/icloud-mail-vendor/sidecar`（或通过 `SIDECAR_VENDOR_DIR` 指定的目录）预置并校验过离线资产，可直接运行 `bash scripts/stage-and-build-sidecar.sh --build` 跳过外网下载；如需强制重新拉取校验，可执行：
> `bash scripts/fetch-sidecar-assets.sh --dest .local --force`
> `SIDECAR_VENDOR_DIR="$PWD/.local" bash scripts/stage-and-build-sidecar.sh --build`

---

## 路线二：完全从上游开源源码独立编译（零第三方预编译二进制依赖）

如果你不希望直接下载官方预编译二进制，而是要**从公开源代码独立编译** `librust_lib_bluebubbles.so` 与 `libunicorn.so.2`：

### 1. 从源码编译 `librust_lib_bluebubbles.so`（Linux x86_64）

```sh
bash sidecar/apple-device/build-upstream/build-openbubbles-linux.sh
```

构建脚本会：
1. 按固定 commit 检出 `openbubbles-app`、`rustpush` 与 `apple-private-apis`；
2. 修正上游 `rust/Cargo.toml` 中的本地路径依赖为容器路径；
3. 执行 `cargo build --release --lib`；
4. 自动校验导出符号 `frb_get_rust_content_hash() == -208244658`，保证与 `sidecar/apple-device/bridge.py` 的 FFI ABI 100% 匹配；
5. 输出 `.local/openbubbles-linux-source/librust_lib_bluebubbles.so`、对应 `frb_generated.dart`、三份上游许可证及 `SHA256SUMS`。

### 2. 从源码编译 `libunicorn.so.2`（Unicorn 2.1.4，仅 x86 架构，GPL-2.0）

```sh
bash sidecar/apple-device/build-upstream/build-unicorn-linux.sh
```

输出 `.local/unicorn-linux-source/libunicorn.so.2`、`COPYING-unicorn-GPL-2.0.txt` 及 `SHA256SUMS`。

### 3. 提取 Apple 官方 SAP 资产并组装构建 Sidecar 镜像

```sh
# 从 Apple 官方 CDN 提取 4 个 SAP 框架文件，同时使用上面自编译的两个开源动态库构建镜像
bash scripts/stage-and-build-sidecar.sh --fetch --build \
  --custom-openbubbles-so .local/openbubbles-linux-source/librust_lib_bluebubbles.so \
  --custom-unicorn-so .local/unicorn-linux-source/libunicorn.so.2
```

构建系统会自动：
- 计算自编译 `librust_lib_bluebubbles.so` 的实际 SHA-256 并注入容器 `ENV SIDECAR_LIBRARY_SHA256`，运行期 `bridge.py` 仍会同时强校验文件哈希与 FRB ABI `content_hash == -208244658`；
- 将自编译 `libunicorn.so.2` 安装到容器 `/app/sap-cache/custom/libunicorn.so.2` 并注入 `ENV SIDECAR_UNICORN_LIBRARY_PATH`，`sap-signer` 无缝加载；
- 以 `GOPROXY=off GOSUMDB=off CGO_ENABLED=0` 纯离线编译内置纯 Go 开源 `nac-signer`（基于 Apache-2.0 `fenleon/open-madrid`），无需任何闭源 NAC 二进制。

---

## 启用原生登录 NAC 硬件证明（自有真机 Mac OABS 导出与只读挂载）

`apple-device-sidecar:local` 默认启用纯 Go 开源 NAC 引擎（`SIDECAR_NAC_MODE=pure`）。如需在原生登录流程中启用基于真实 Mac 硬件身份的 NAC 硬件证明，只需使用**你自己合法拥有的真实 Mac** 导出 OABS 硬件导出码并只读挂载到容器：

1. **在自有真机 Mac 上导出 OABS**：
   在你的 Mac 上运行公开工具 [`OpenBubbles/Mac-Hardware-Info`](https://github.com/OpenBubbles/Mac-Hardware-Info)，导出硬件码/文件（例如保存为 `mac.oabs` 与对应解码口令 `oabs.code`）。
2. **在部署机放置并设置最小可读权限（uid `10002`）**：
   `device-sidecar` 容器严格以非 root 用户 `sidecar`（uid `10002`）、只读根文件系统（`read_only: true`）与 `cap_drop: [ALL]` 运行。推荐使用**只读文件挂载**而非环境变量明文传参（避免敏感数据暴露在 `docker inspect` 输出中）：
   ```sh
   mkdir -p .local/nac
   # 将导出的文件放到 .local/nac/mac.oabs（以及可选 .local/nac/oabs.code）
   chown 10002:10002 .local/nac/mac.oabs .local/nac/oabs.code
   chmod 0600 .local/nac/mac.oabs .local/nac/oabs.code
   # 若宿主机无法 chown 10002，也可退而使用 chmod 0644（确保目录具备 0755 可穿越权限）
   ```
3. **挂载文件并配置 `.env`**：
   取消 `compose.sidecar.yaml` 中 `device-sidecar.volumes` 下的只读挂载注释：
   ```yaml
   volumes:
     - device_sidecar_data:/data/profiles
     - ./.local/nac/mac.oabs:/run/nac/mac.oabs:ro
     - ./.local/nac/oabs.code:/run/nac/oabs.code:ro
   ```
   并在 `.env` 中指定（默认值 `SIDECAR_NAC_MODE=pure`）：
   ```dotenv
   SIDECAR_NAC_MODE=pure
   SIDECAR_NAC_OABS_FILE=/run/nac/mac.oabs
   SIDECAR_NAC_OABS_CODE_FILE=/run/nac/oabs.code
   ```
   重启边车生效：`docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait`。

> **客观限制说明（Apple 服务端硬约束）**：
> - 纯 Go 开源 NAC 引擎仅负责在 Linux 上完成与真实 Mac 硬件导出码匹配的协议证明运算，**无法凭空伪造出厂硬件资格**。
> - Apple 服务端会校验真实 Mac 的出厂硬件身份，并对**单台真实 Mac 设备的免费 iCloud 激活名额设有上限（通常约 3 个账号）**；名额耗尽后，软件本身无法突破该限制，请合理规划自有设备的使用范围。
