# 贡献指南

[简体中文](#贡献指南) · [English](#english)

欢迎通过 Issue 和 Pull Request 参与 `iCloud Mail` 的共建。提交代码或文档前，请阅读以下约定。

## 开发环境要求

- **Go**：`1.26`
- **Node.js**：`22`（配合 `npm ci`）
- **PostgreSQL**：`17` 或 `18`（仅数据库集成测试需要）
- **Docker / Docker Compose v2**：用于容器化构建与编排验证

## 本地验证命令

提交 PR 前请至少在本地通过以下检查：

```sh
# 1. 后端静态检查与单元测试
go vet ./...
go test ./...

# 2. 前端依赖安装、单元测试与生产构建
node --test web/src/utils/*.test.js
cd web
npm ci
npm run build
cd ..

# 3. Compose 编排语法校验
docker compose -f compose.yaml config -q
docker compose -f compose.yaml -f compose.build.yaml config -q
```

> 低配置服务器建议串行限核构建与测试，例如 `GOMAXPROCS=2 GOMEMLIMIT=512MiB go test -p 1 ./...`。

## 编码与提交规范

1. **聚焦变更范围**：每个 PR 尽量聚焦单一问题或特性，避免夹带无关格式化改动。
2. **双语同步**：涉及前端界面文案或用户可见说明时，请同步维护中文（`zh-CN`）与英文（`en-US`）词条，避免中英混杂。
3. **契约同步**：
   - 新增或修改公开 HTTP 接口时，请同步更新 [`docs/openapi.yaml`](docs/openapi.yaml) 并通过契约测试；
   - 新增环境变量时，请同步更新 `.env.example`、`compose.yaml` 与 [`docs/REFERENCE.md`](docs/REFERENCE.md)。
4. **脱敏红线**：严禁提交任何 `.env`、真实 Apple 账号、测试邮箱（请统一使用 `@example.com`）、Cookie、密钥、证书、私人域名、宿主机绝对路径或 `.local/` 运维产物。
5. **许可与溯源**：请勿向仓库引入未经授权或与本项目兼容策略冲突的第三方代码，参考规则见 [NOTICE.md](NOTICE.md) 与 [`docs/LICENSES_INVENTORY.md`](docs/LICENSES_INVENTORY.md)。

## 社区交流

- **QQ 交流群**：`1105888476` · [加入 QQ 群](https://qm.qq.com/q/6KWBNKKDEk)
- **Telegram 交流群**：[加入 Telegram 群](https://t.me/+gvFwlbwqkCo2YWI1)

---

## English

Thank you for your interest in contributing to `iCloud Mail`. Please follow these guidelines before opening an Issue or Pull Request.

### Prerequisites

- **Go**: `1.26`
- **Node.js**: `22` (with `npm ci`)
- **PostgreSQL**: `17` or `18` (for database integration tests)
- **Docker & Docker Compose v2**: for container and compose validation

### Local Verification

Run these checks locally before submitting a PR:

```sh
# 1. Backend lint & tests
go vet ./...
go test ./...

# 2. Frontend tests & production build
node --test web/src/utils/*.test.js
cd web
npm ci
npm run build
cd ..

# 3. Compose configuration check
docker compose -f compose.yaml config -q
docker compose -f compose.yaml -f compose.build.yaml config -q
```

### Pull Request Guidelines

1. **Keep PRs focused**: Solve one well-scoped problem or feature per PR.
2. **Bilingual parity**: Keep both `zh-CN` and `en-US` UI copy in sync when changing user-facing strings.
3. **Keep contracts updated**:
   - Update [`docs/openapi.yaml`](docs/openapi.yaml) for public HTTP API changes;
   - Update `.env.example`, `compose.yaml`, and [`docs/REFERENCE.md`](docs/REFERENCE.md) when adding environment variables.
4. **No secrets or personal data**: Never commit `.env`, real Apple accounts (use `@example.com` in tests), cookies, keys, certificates, private domains, host paths, or `.local/` files.
5. **License hygiene**: Only contribute code you have the right to contribute; see [NOTICE.md](NOTICE.md#english) and [`docs/LICENSES_INVENTORY.md`](docs/LICENSES_INVENTORY.md).
