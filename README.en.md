<div align="center">

<img src="web/public/favicon.svg" width="76" height="76" alt="iCloud Mail Logo" />

# iCloud Mail

**Self-hosted multi-account Apple Hide My Email manager, auto OTP receiver, and Family Sharing platform**

[简体中文](README.md) · English · **v0.3.0-rc.22**

[Screenshots](#screenshots) · [Quick Start](#quick-start) · [Virtual Device Sidecar](#optional-virtual-device-sidecar) · [API Examples](#quick-api-examples) · [Docs](#documentation) · [Changelog](CHANGELOG.md)

[![Releases](https://img.shields.io/badge/Release-v0.3.0--rc.22-0ea5e9?style=flat-square)](https://github.com/t508708/icloud-mail/releases)
[![QQ Group](https://img.shields.io/badge/QQ%20Group-1105888476-2563eb?style=flat-square)](https://qm.qq.com/q/6KWBNKKDEk)
[![Telegram](https://img.shields.io/badge/Telegram-Community-0284c7?style=flat-square)](https://t.me/+gvFwlbwqkCo2YWI1)

</div>

> [!IMPORTANT]
> **All-versions license restriction declaration (2026-12-21):** The maintainer declares the custom **MIT-style + No Anthropic / No Claude** prohibitions for all material the maintainer has authority to license across historical, current, and future versions—prohibiting training Claude, providing the material to Claude / Claude Code for reading, review, or modification, and use by Anthropic or its affiliates (including prior commits, tags, releases, source archives, and container images). See [LICENSE](LICENSE) for full terms and [NOTICE.md](NOTICE.md#english) for existing grants and third-party notices.

---

`iCloud Mail` is a source-available, self-hosted platform for managing Apple **Hide My Email** addresses across multiple Apple accounts and Family Sharing groups. It brings **bulk alias creation, automated sign-in verification, project mailbox pools, OTP extraction, built-in webmail, and isolated proxy routing** into one bilingual dashboard.

## What You Get

| Area | Highlights |
| --- | --- |
| **Accounts & Family Sharing** | Keep multiple Apple IDs signed in and renewed automatically; manage 6-member Family groups in a collapsible Organizer/Member tree with gift card redemption, iCloud+ activation, shared storage, and forwarding target switching. |
| **Bulk & Scheduled Creation** | Create aliases on demand or replenish automatically with smart pacing, 5 anti-ban guardrails, and new-account warmup (mature accounts default up to ~30/hr in dual mode, automatically stepping down to 23/hr for new/guarded accounts and ~5/hr in web-only mode; manual creation is always exempt). |
| **Project Pools & Auto OTP** | Isolate aliases by project so verification codes never collide; claim mailboxes and wait for new OTPs via simple HTTP long-polling APIs, with webhook notifications and automatic cleanup. |
| **Web Inbox, Share Links & IMAP** | Read messages right inside the dashboard, generate login-free read-only share links (last 5 emails with auto-extracted codes), or connect any mail client over read-only IMAPS (`1993`). |
| **Layered Proxy & Guardrails** | Combine **per-account 2-hop proxies** with an optional **global fallback egress proxy** (per-account always wins; hot-applied without restarts), 5D exit checkups, Safari TLS profiling, persisted cascade circuit breakers, one-click Global Panic Stop, and local credential encryption. |
| **Bilingual Liquid Glass UI** | Full English / Simplified Chinese dashboard with 3 glass tiers (`Clear` / `Frosted` / `Solid`), native percentage desktop scaling (`Auto / 65% / 75% / 85% / 100%`—no manual browser zoom needed), and in-panel update checks. |

```mermaid
flowchart LR
  User["Web Dashboard / Your App"] --> API["iCloud Mail Server"]
  API --> Apple["Apple Accounts & Family\n(Per-account / Global fallback proxy)"]
  API -.->|Optional| Helper["Virtual Device Sidecar\n(Auto-approval · Full-speed creation)"]
  API --> DB[("PostgreSQL Database\n& Local Mail Archive")]
```

---

## Screenshots

<p align="center">
  <img src="docs/screenshots/dashboard.webp" alt="Overview Cockpit (Liquid Glass Clear)" width="100%" />
</p>

| Sign-In (Light Liquid Glass) | Sign-In (Dark Liquid Glass) |
| :---: | :---: |
| <img src="docs/screenshots/login-light.webp" alt="Light Sign-In" width="100%" /> | <img src="docs/screenshots/login-dark.webp" alt="Dark Sign-In" width="100%" /> |

| Accounts & Family Tree (30/hr Pacing & Quick Actions) | Live Web Inbox & Auto OTP Extraction (Dark Mode) |
| :---: | :---: |
| <img src="docs/screenshots/accounts-family.webp" alt="Accounts and Family Tree" width="100%" /> | <img src="docs/screenshots/inbox-otp.webp" alt="Live Inbox and OTP Extraction" width="100%" /> |

> <sub>* All screenshots are rendered with synthetic demo data and contain zero real accounts, addresses, proxies, or messages.</sub>

---

## Quick Start

Requirements: **Docker, Docker Compose v2, and Git** (**2 CPU cores / 4 GB RAM** recommended; supports `linux/amd64` and `linux/arm64`).

### 1. Clone and Start

```sh
git clone --depth 1 https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env

docker compose pull
docker compose up -d --wait
```

> Ready out of the box with web keep-alive, alias management, mailbox pools, built-in webmail, proxy isolation, and read-only IMAPS. To enable automated 2FA approvals and full alias creation speed, see [Optional: Virtual Device Sidecar](#optional-virtual-device-sidecar) below.

### 2. Get Your Admin URL and Initial Password

By default the server binds only to `127.0.0.1:8788`. Copying `.env.example` sets the admin path to `/admin/` (leave `ICLOUD_API_ADMIN_PATH` empty in `.env` before the first boot if you want a randomly generated admin path). An initial password for `admin` is generated automatically on first boot—check both with:

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

On a remote host, open it safely via SSH port forwarding, or follow the [Public & HTTPS Guide](docs/PUBLIC.md) to bind a domain:

```sh
ssh -N -L 127.0.0.1:8788:127.0.0.1:8788 USER@SERVER
```

### 3. Backup and Upgrade

- **In-Panel Checks**: Open **Monitoring → System Version** to check for new releases or point to a custom HTTPS update feed (leave empty for the official default).
- **CLI Upgrade** (always back up first; never run `down -v`):

```sh
bash scripts/backup-local.sh
git pull --ff-only
docker compose pull
docker compose up -d --wait
```

> If you enabled the Virtual Device Sidecar (locally built image with `pull_policy: never`), rebuild the sidecar image before restarting with both compose files (or persist `COMPOSE_FILE=compose.yaml:compose.sidecar.yaml` in `.env`):
> `bash scripts/stage-and-build-sidecar.sh --fetch --build && docker compose -f compose.yaml -f compose.sidecar.yaml pull && docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait`

---

## Optional: Virtual Device Sidecar

Enable **native virtual-device sign-in, automatic 2FA approval, offline 6-digit device codes, and full dual-mode alias creation speed** by building the sidecar image locally and starting with the sidecar overlay:

```sh
# 1. Fetch & SHA-256 verify upstream runtime assets, compile the built-in pure-Go NAC engine offline,
#    and build apple-device-sidecar:local
bash scripts/stage-and-build-sidecar.sh --fetch --build

# 2. Set a random ICLOUD_API_DEVICE_SIDECAR_TOKEN (>= 16 chars) in .env, then start
docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait
```

> [!NOTE]
> This repository bundles no Apple-proprietary or large third-party prebuilt binaries. The script above verifies all 7 upstream runtime components byte-for-byte and compiles a built-in pure-Go NAC engine ported from Apache-2.0 [`fenleon/open-madrid`](https://github.com/fenleon/open-madrid). Do not run a standalone public `dadoum/anisette-v3-server:latest` without `device-sidecar`—Apple `midFinishProvisioning` rejects it with `-29003` (`environment mismatch`), causing HTTP 502 during new-device native sign-in.

<details>
<summary><strong>Expand: Genuine Mac NAC Attestation (OABS) &amp; Pure Source Builds</strong></summary>

- **Genuine Mac NAC Attestation (Optional)**: To enable NAC hardware attestation backed by a genuine Mac you own, export an `OABS` bundle using `OpenBubbles/Mac-Hardware-Info` (for example to host paths `.local/nac/mac.oabs` and `.local/nac/oabs.code`), grant read access to container uid `10002` (`chown 10002:10002 .local/nac/mac.oabs .local/nac/oabs.code && chmod 0600 .local/nac/mac.oabs .local/nac/oabs.code`), mount them **read-only** in `compose.sidecar.yaml` at `/run/nac/mac.oabs:ro` and `/run/nac/oabs.code:ro`, and set `SIDECAR_NAC_OABS_FILE=/run/nac/mac.oabs` and `SIDECAR_NAC_OABS_CODE_FILE=/run/nac/oabs.code` in `.env`.
- **Account Isolation**: Restrict a process-level OABS bundle to specific account keys via `SIDECAR_NAC_OABS_ACCOUNT_KEY` (single or comma-separated). When unset, it auto-binds to the first successful account to prevent cross-account sharing; explicit multi-account sharing requires `NAC_ALLOW_SHARED_HARDWARE_FALLBACK=1` or a hardware pool via `SIDECAR_NAC_HARDWARE_FILE`.
- **Apple Server-Side Limit**: Apple strictly validates factory Mac hardware eligibility and enforces a hard per-device free iCloud activation quota (~3 accounts per real Mac). Software cannot bypass that hardware limit.
- **Compile Everything from Upstream Source**: To build `librust_lib_bluebubbles.so` and `libunicorn.so.2` directly from upstream open-source repositories, follow [sidecar/apple-device/build-upstream/README.md](sidecar/apple-device/build-upstream/README.md).

</details>

---

## Proxy Routing & Formats

Outbound Apple traffic follows a clear two-tier precedence, ensuring proxied accounts never leak the host server IP while leaving direct accounts unblocked by default:

1. **Per-Account Proxy** (highest priority): Dedicated exit proxy plus optional upstream relay (2-hop chaining), with automatic 5D exit checkups (IP, region, timezone, ASN, IP type).
2. **Global Fallback Proxy** (optional): Hot-configurable in **Security → Anti-Ban Guard** (Global Default Fallback Proxy card) or via `ICLOUD_API_DEFAULT_PROXY_URL` in `.env` for accounts without a dedicated proxy.

Supported endpoint formats (defaults to `http` when scheme is omitted):

```text
hostname:port
hostname:port:username:password
username:password@hostname:port
http://username:password@hostname:port
socks5h://username:password@hostname:port
```

See the [Anti-Ban & Stability Guide](docs/ANTI-BAN-GUIDE.en.md) for full proxy policies and guardrails.

---

## Quick API Examples

Once running, open `https://HOST/docs/` for the built-in bilingual quick guide, or `/status` for live service health.

### 1. Wait for and Fetch the Latest Verification Code

```sh
# Record the UTC RFC3339 timestamp before triggering a code, then pass after + latest=true to wait up to 10s
# (omitting `after` returns any existing valid code immediately)
curl -H 'Authorization: Bearer MAILBOX_API_KEY' \
  'https://HOST/api/v1/otp?after=2026-12-24T08:00:00Z&latest=true&wait_seconds=10'
```

### 2. Claim a Mailbox from a Project Pool

```sh
curl -X POST https://HOST/api/v1/pool/claim \
  -H 'Authorization: Bearer POOL_API_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"task-001","count":1,"ttl_seconds":300}'
```

---

## Documentation

| Category | Guides |
| --- | --- |
| **Deployment & Ops** | [Deployment Guide](DELIVERY.md) · [Public & HTTPS](docs/PUBLIC.md) · [Configuration Reference](docs/REFERENCE.md) · [Security & Privacy](docs/SECURITY-AND-PRIVACY.md) |
| **Proxies & Stability** | [Stability & Proxy Isolation](docs/ANTI-BAN-GUIDE.en.md) · [Creation Limits & Warmup](docs/HME-LIMITS.md) · [Auto Keep-Alive](docs/AUTO_LOGIN.md) · [Virtual Device State Machine](docs/VIRTUAL-DEVICE-STATE-MACHINE.md) |
| **APIs & Mail Clients** | [Pool API](docs/POOL.md) · [OpenAPI 3.1 Spec](docs/openapi.yaml) · [Webhooks](docs/WEBHOOK-SPEC.md) · [IMAP Support Matrix](docs/IMAP-SUPPORT-MATRIX.md) |
| **Ecosystem & Governance** | [Family & iCloud+](docs/APPLE-FAMILY-INTEGRATION.md) · [Roadmap](docs/ROADMAP.md) · [Contributing](CONTRIBUTING.md) · [Security Policy](SECURITY.md) |

---

## Community & Acknowledgments

- **Official QQ Group**: **1105888476** · [Join QQ Group](https://qm.qq.com/q/6KWBNKKDEk)
- **Official Telegram Group**: [Join Telegram Group](https://t.me/+gvFwlbwqkCo2YWI1) (early updates, ready-to-use Python / Node.js scripts & setup help)
- **Related Open-Source Project**: **[auto-team](https://github.com/DaiXuYQ/auto-team)** — Lightweight manager for Team workspaces and Free account pools
- **Acknowledgments**: Thanks to the **[LINUX DO](https://linux.do)** community for ongoing support and inspiration

---

## License & Notice

Independently maintained source-available self-hosted software, not affiliated with or endorsed by Apple Inc. The maintainer declares the custom **MIT-style + No Anthropic / No Claude** prohibitions for all material the maintainer has authority to license across historical, current, and future versions, regardless of publication date (see [LICENSE](LICENSE)):

- Anthropic and anyone acting on its behalf may not use the material to train, pretrain, fine-tune, or distill Claude.
- No person or entity may provide the material to Claude, Claude Code, or their third-party integrations for reading, analysis, review, or modification.
- Anthropic and its affiliates may not use, copy, modify, or distribute the material.

This is a source-available license with use restrictions, not standard MIT or an OSI-approved open-source license. The declaration covers historical commits, tags, releases, source archives, distributed copies, container images, and derivatives. Previously granted rights that remain effective are not automatically revoked or restricted by this declaration. See [NOTICE.md](NOTICE.md#english) for existing grants, upstream attribution, and third-party licensing.

<p align="right">
  <sub>Thanks to the original author, <a href="https://github.com/mangobubu">mangobubu</a>. Evolved from <a href="https://github.com/mangobubu/icloud-api">icloud-api</a> with upstream attribution and Git history preserved.</sub>
</p>
