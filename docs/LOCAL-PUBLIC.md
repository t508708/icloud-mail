# 公网部署参考模板（不随交付包导出）

本文档为公网 HTTPS + IMAPS 部署参考模板，示例中使用 RFC 5737 保留地址 `203.0.113.10` 与 `example.com` 占位域名，实际部署请替换为自己的域名与源站 IP。

## DNS

示例 DNS 记录配置（如 Cloudflare）：

| 类型 | 名称 | 内容 | 代理状态 |
| --- | --- | --- | --- |
| A | mail | 203.0.113.10 | 已代理（橙云），Web/API 主入口 |
| A | imap | 203.0.113.10 | 仅 DNS（灰云），IMAPS 入口 |

Web 主入口可使用 Cloudflare 免费 Universal SSL（`*.example.com`）；IMAPS 1993 使用独立灰云域名（仅 DNS，不经过 HTTP 代理）。

## 入口

- Web 管理：`https://mail.example.com/admin/`。通过 `ICLOUD_API_ADMIN_PATH=/admin` 固定管理路径；用户名 `admin`，初始密码见 `.local/access.json` 或 `docker compose exec -T icloud-api cat /app/keys/admin-password`。
- API：`https://mail.example.com/api/v1/pool/claim`，使用项目 Bearer Key。完整接口见 [邮箱池说明](POOL.md)。
- OAuth：`https://mail.example.com/oauth2/v2.0/token`。
- IMAPS：`imap.example.com:1993`，隐式 TLS，支持密码及 XOAUTH2。公网 TCP 1993 需在防火墙放行。
- `/` 保持公开文档入口，管理端使用固定 `/admin/` 入口。

首次接入需在 Web 主号管理中添加 Apple 账号、App 专用密码并完成登录，然后配置入池和定时创建。

## 开源源码发布流程

发布公开源码时，应保持主工作区与公开仓库分离：

1. 在主工作区完成脱敏提交、源码构建与凭据扫描；
2. 使用 `git archive HEAD` 按 `.gitattributes` 的 `export-ignore` 规则导出干净源码树（自动排除本机运维文件、`.env`、`.local`、镜像、邮件和证书）；
3. 导出至独立干净仓库或单提交 Squash 仓库，重新执行 `gitleaks` 扫描与源码构建后发布；
4. GitHub 令牌仅在当次进程内存中使用，不保存到 Git remote、文件或日志。

## 服务与证书

HTTP 应用默认监听 `127.0.0.1:8788`，IMAPS 应用监听 `127.0.0.1:1993`。受信代理应配置为当前 Docker 网桥网关（如 `172.22.0.1/32`，重建网络后需核对）。

示例 `.env` 公网配置项：

```dotenv
ICLOUD_API_ADMIN_PATH=/admin
ICLOUD_API_PUBLIC_IMAP_SERVER_NAME=imap.example.com
ICLOUD_API_PUBLIC_IMAP_TLS_CERT_FILE=/app/public-tls/fullchain.pem
ICLOUD_API_PUBLIC_IMAP_TLS_KEY_FILE=/app/public-tls/privkey.pem
ICLOUD_API_COOKIE_SECURE=true
ICLOUD_API_TRUSTED_PROXIES=172.22.0.1/32
```

部署模板文件：

| 项目内文件 | 参考部署位置 |
| --- | --- |
| `deploy/nginx/icloud-mail.example.conf` | `/etc/nginx/conf.d/icloud-mail.conf` |
| `deploy/nginx/icloud-mail-imaps.conf` | `/etc/nginx/stream.d/icloud-mail-imaps.conf` |
| `deploy/nginx/cloudflare-realip.conf` | `/etc/nginx/snippets/icloud-mail-cloudflare-realip.conf` |
| `scripts/deploy-public-certificate.sh` | 由证书续期 deploy hook 调用 |
| `deploy/certbot/60-icloud-mail` | `/etc/letsencrypt/renewal-hooks/deploy/60-icloud-mail`（`0755`） |

Nginx 负责 HTTP 到 HTTPS 的 308 跳转和 HTTPS 反向代理，仅信任 Cloudflare 官方 IP 范围传入的 `CF-Connecting-IP`。应用开启 Secure Cookie；站点关闭访问日志，错误日志仅记 `crit`，避免敏感查询参数进入代理日志。IMAPS 通过 Nginx stream 转发至应用并由应用完成 TLS 握手。

手动触发证书部署脚本示例：

```sh
export PUBLIC_CERT_LINEAGE=/etc/letsencrypt/live/mail.example.com
export PUBLIC_CERT_HOSTS="mail.example.com imap.example.com"
export NGINX_BIN=nginx
sh scripts/deploy-public-certificate.sh
docker compose ps
```

## 验证与恢复

缓存边界：仅 `/admin/assets/` 保留静态资源不可变缓存头；其余 HTML、API 和 `/admin/` 路由保持 `Cache-Control: no-store`。

```sh
curl -sSI 'https://mail.example.com/admin/assets/<asset>.js'
curl -sSI 'https://mail.example.com/admin/'
curl -sS -D - -o /dev/null https://mail.example.com/admin/api/v1/auth/session
```

公网解析与 TLS 验证：

```sh
dig +short mail.example.com A
dig +short imap.example.com A
curl --fail https://mail.example.com/healthz
openssl s_client -connect imap.example.com:1993 \
  -servername imap.example.com \
  -verify_hostname imap.example.com -verify_return_error
curl --fail --resolve mail.example.com:443:203.0.113.10 \
  https://mail.example.com/healthz
```

`scripts/cloudflare-public.mjs` 从环境变量读取区域、主机名和源站地址，令牌优先使用 `CF_API_TOKEN`，未设置时读取 `.local/cloudflare-token`（`0600`）：

```bash
export CF_DOMAIN=example.com
export CF_WEB_HOST=mail.example.com
export CF_IMAP_HOST=imap.example.com
export CF_ORIGIN_IP=203.0.113.10
# 按需设置旧入口与高级证书通配名称：
export CF_LEGACY_WEB_HOST=mail.old.example.com
export CF_EDGE_CERT_WILDCARD='*.old.example.com'
node scripts/cloudflare-public.mjs status
node scripts/cloudflare-public.mjs ensure-web-dns
node scripts/cloudflare-public.mjs ensure-imap-dns
```

`bash scripts/backup-local.sh` 在停写前先完成密钥校验与空间检查，打包备份数据库（`postgres.dump.gz`）、keys（`keys.tar.gz`）、邮件归档（`mail-archive.tar.gz`）、存在时的 Sidecar 设备数据（`device_sidecar_data.tar.gz`）、访问凭据、`.env` 及 `.local/tls`（`public-tls.tar.gz`），校验通过后写入 `.backup-complete` 与 `SHA256SUMS`。迁移服务器时按主 README 恢复数据卷与密钥，并更新源站 IP、DNS、代理信任地址与 TLS 续期配置。
