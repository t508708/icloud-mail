# 发布规范（Release Process）

本文档定义 `t508708/icloud-mail` 的标准发版流程、自动化门禁与验收要求，确保每次版本发布代码、文档、GitHub Release、云端多架构镜像与客户端检查更新保持完全一致。

---

## 1. 版本号同步清单（8 处强制一致）

假设本次目标标签为 `vX.Y.Z`（或 `vX.Y.Z-rc.N`），对应版本号为 `X.Y.Z`（或 `X.Y.Z-rc.N`），发版提交前必须同步以下全部文件：

1. `VERSION`：`X.Y.Z(-rc.N)`
2. `compose.offline.yaml`：`icloud-api:vX.Y.Z(-rc.N)` 与 `icloud-api-postgres:vX.Y.Z(-rc.N)`
3. `docs/openapi.yaml`：`info.version`
4. `web/package.json`：`version`
5. `web/package-lock.json`：顶层 `version` 与 `packages[""].version`
6. `README.md`：顶部版本文字与 Release 徽章
7. `README.en.md`：顶部版本文字与 Release 徽章
8. `CHANGELOG.md`：顶部新增 `## vX.Y.Z(-rc.N) - YYYY-MM-DD` 完整更新说明

> 一键校验命令：
> ```sh
> bash scripts/check-release-readiness.sh --tag vX.Y.Z(-rc.N)
> ```

---

## 2. 发版前回归门禁

发版提交前必须在干净工作区完成以下验证（任一项失败禁止推送标签）：

- `bash scripts/check-release-readiness.sh`（元数据一致性 + `git diff --check` + `gofmt` + 敏感文件防误入检查）
- Go 静态检查与全量单测：`go vet ./... && go test -count=1 ./...`
- Web 全量单测与生产打包：`node --test web/src/utils/*.test.js && npm --prefix web run build`

---

## 3. Git Tag 与 GitHub Release 规范（关键防呆）

1. **必须使用带附注标签（annotated tag）**：
   ```sh
   git tag -a vX.Y.Z -m "Release vX.Y.Z"
   git push origin main vX.Y.Z
   ```
2. **公开仓 `t508708/icloud-mail` 一律发布为正式 Latest Release**：
   - 无论标签是否带有 `-rc.N` 后缀，发布到公开仓的正式版本**必须设置 `draft: false`、`prerelease: false`、`make_latest: "true"`**。
   - **原因**：GitHub 仓库首页右侧 `Releases` 入口以及项目内置的后台检查更新（`internal/systemupdate/remote.go` 查询 `/repos/t508708/icloud-mail/releases/latest`）只识别非 Pre-release 的 Latest Release；若误设为 `prerelease: true`，将导致公开页看不到新版且后台检测不到更新。
3. **自动创建与幂等修复**：
   - 推送 `v*.*.*` 标签后，`.github/workflows/release.yml` 会自动执行：
     - 复核 8 处版本号与 `CHANGELOG.md` 一致性；
     - 从 `CHANGELOG.md` 提取对应版本更新日志并附加多架构 GHCR 镜像说明；
     - 幂等创建或更新 GitHub Release（强制 `prerelease: false` + `make_latest: "true"`）；
     - 立即回查 `GET /releases/latest` 校验最新 Release 确实指向当前标签。
   - 如需手工修复或重跑某个历史标签的 Release，可在 GitHub Actions 手动触发 `Publish GitHub Release`（`workflow_dispatch`）。
4. **本地远端验真命令**：
   ```sh
   bash scripts/check-release-readiness.sh --verify-remote vX.Y.Z
   ```

---

## 4. 云端容器镜像与上线验收

1. 推送 `main` 与 `v*.*.*` 标签后，需确认以下 3 条 GitHub Actions 全部为 `success`：
   - `CI`（Go vet/test/govulncheck、Web 单测/打包、Compose 与导出源归档卫生检查）
   - `Publish GitHub Release`（自动发布正式 Latest Release 并校验 `/releases/latest`）
   - `Publish container images`（云端构建并推送 `linux/amd64` + `linux/arm64` 双架构镜像）
2. 镜像标签策略（见 `.github/workflows/publish-images.yml`）：
   - 所有 `v*.*.*` 标签均产出 `ghcr.io/t508708/icloud-mail:<tag>` 与 `ghcr.io/t508708/icloud-mail-postgres:<tag>`；
   - 仅不带 `-` 后缀的稳定版（如 `v0.3.0`）会同步移动 `:latest` 镜像标签，`v*-rc.*` 保持隔离。
3. 部署端升级验证：
   - 更新 `.env` 中的 `ICLOUD_API_IMAGE=ghcr.io/t508708/icloud-mail:<tag>`；
   - `docker pull` 拉取云端镜像后单容器重建 `icloud-api`（不中断数据库容器）；
   - 验证 `/healthz` 返回 `{"status":"ok"}` 且管理后台右上角版本号与当前标签一致。
