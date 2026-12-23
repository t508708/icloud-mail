<div align="center">

**[简体中文](README.md) | English**

> **All-versions prohibition declaration (2026-12-21):** The maintainer declares the custom **MIT-style + No Anthropic / No Claude** prohibitions for material the maintainer has authority to license across all historical, current, and future versions. Training Claude, providing the material to Claude / Claude Code for reading or modification, and use by Anthropic or its affiliates are prohibited. This includes commits, tags, releases, source archives, and images published before this declaration. See [LICENSE](LICENSE) and [NOTICE.md](NOTICE.md#english) for existing grants and third-party rights.

# iCloud Mail

**Self-hosted Apple Hide My Email manager, auto OTP receiver, and Family Sharing dashboard**

Auto-create aliases · Auto-approve sign-ins · Family iCloud+ · Project mailbox pools · In-panel updater · Bilingual UI

**Current version: v0.3.0-rc.5**

[Releases](https://github.com/t508708/icloud-mail/releases) · [3-Step Setup](#quick-start) · [API Guide](docs/POOL.md) · [Changelog](CHANGELOG.md)

**Official Community (Early Releases · Ready-to-Use API Scripts · Setup Help)**: [**QQ Group 1105888476**](https://qm.qq.com/q/6KWBNKKDEk) · [**Telegram Group**](https://t.me/+gvFwlbwqkCo2YWI1)

</div>

---

`iCloud Mail` is a self-hosted tool for managing Apple **Hide My Email** addresses across multiple Apple accounts and Family Sharing groups. You can bulk-create aliases, receive verification codes automatically, assign mailboxes to different projects, and read messages from the built-in web inbox or any standard IMAP mail app.

## What It Does

- **Multi-Account Management & Auto Keep-Alive**: Keeps each Apple account signed in, renews sessions in the background, and approves sign-in prompts automatically. Disabled accounts stop background sync to avoid alert noise (disabled accounts with a linked virtual device still stay ready for verification codes).
- **Family Sharing & iCloud+ in One Place**: Organizes 6-member family groups in a collapsible Organizer/Member tree with clear region and role badges. Redeem gift cards, activate iCloud+, invite members, and switch alias forwarding addresses from one panel.
- **Bulk & Scheduled Alias Creation**: Create aliases on demand or let the scheduler replenish them automatically with smart rate control (up to ~23/hour per account when both device and web modes are ready, or ~5/hour in web-only mode). Newly trusted accounts ramp up automatically via warmup (manual creation is always exempt).
- **Project Mailbox Pools & Auto OTP**: Group aliases by project so verification codes never mix. Fetch mailboxes and wait for new OTPs via simple HTTP APIs, with optional webhook notifications and cleanup after use.
- **Built-in Web Inbox & Read-Only Sharing**: View recent emails right in the dashboard, generate login-free read-only share links (last 5 messages with auto-extracted codes), or connect via read-only IMAPS on port `1993`.
- **Per-Account Proxies, Stability Guardrails & Local Security**: Assign dedicated 2-hop proxies (`Exit + optional Upstream`, `HTTP` / `HTTPS` / `SOCKS5` / `SOCKS5H`) with automatic 5D exit checkups while **leaving direct accounts unblocked by default**. Built-in virtual-device isolation, TLS profile adaptation, persisted cascade circuit breakers, and one-click Global Panic Stop keep multi-account setups resilient, with all credentials encrypted locally.

## How It Works

```mermaid
flowchart LR
  User["Web Dashboard / Your App"] --> API["iCloud Mail Server"]
  API --> Apple["Apple Accounts & Family\n(Dedicated proxy per account)"]
  API --> Helper["Virtual Device Helper\n(Optional, for auto-approval)"]
  API --> DB[("PostgreSQL Database\n& Local Mail Archive")]
```

## Quick Start

Requires **Docker, Docker Compose v2, and Git** (**2 CPU cores / 4 GB RAM** recommended; supports AMD64 and ARM64).

### Step 1: Download and Start

```sh
git clone --depth 1 https://github.com/t508708/icloud-mail.git
cd icloud-mail
cp -n .env.example .env
chmod 600 .env

docker compose pull
docker compose up -d --wait
```

> To enable automatic virtual-device approvals and full alias creation speed, first run:
> `bash scripts/stage-and-build-sidecar.sh --fetch --build`
> (automatically fetches and byte-for-byte SHA-256 verifies all 7 runtime artifacts from official public upstreams to build `apple-device-sidecar:local` locally—no proprietary or large third-party binaries are bundled in this repository; to compile the native libraries directly from upstream open-source repositories, see [sidecar/apple-device/build-upstream/README.md](sidecar/apple-device/build-upstream/README.md)).
> Then set `ICLOUD_API_DEVICE_SIDECAR_TOKEN` in `.env` and start with:
> `docker compose -f compose.yaml -f compose.sidecar.yaml up -d --wait`
>
> **Note**: Running a standalone public `dadoum/anisette-v3-server:latest` without `device-sidecar` fails Apple `midFinishProvisioning` with `-29003` (`environment mismatch`), causing native virtual-device sign-in to return HTTP 502. Use the locally built `device-sidecar` for native device provisioning.

### Step 2: Get Your Admin URL and Password

The server listens only on `127.0.0.1:8788` by default. On first boot it generates a random admin path and a password for user `admin`:

```sh
docker compose exec -T icloud-api cat /app/keys/admin-path
docker compose exec -T icloud-api cat /app/keys/admin-password
```

On a remote server, access it safely via an SSH tunnel, or follow the [Public & HTTPS Guide](docs/PUBLIC.md) to bind a domain:

```sh
ssh -N -L 127.0.0.1:8788:127.0.0.1:8788 USER@SERVER
```

### Step 3: Backup and Upgrade

- **In-Panel Updates**: Open **Monitoring → System Version** in the dashboard to check for updates or set a custom HTTPS update URL (leave blank to use the default upstream).
- **CLI Upgrade** (back up first):

```sh
bash scripts/backup-local.sh
git pull --ff-only
docker compose pull
docker compose up -d --wait
```

## Proxy Formats

Each account supports an exit proxy plus an optional upstream relay for 2-hop chaining (defaults to `http` if no scheme is given). Testing or saving a proxy runs an automatic 5D exit checkup (IP, country/city, timezone, ASN, IP type). Direct accounts without proxies are not blocked by default, while proxied accounts never leak the host server IP. See the [Anti-Ban & Stability Guide](docs/ANTI-BAN-GUIDE.en.md) for all guardrails and toggles.

```text
hostname:port
hostname:port:username:password
username:password@hostname:port
http://username:password@hostname:port
socks5h://username:password@hostname:port
```

## Quick API Examples

### 1. Fetch the Latest Verification Code

```sh
# Waits up to 10 seconds and returns immediately when a code arrives
curl -H 'Authorization: Bearer MAILBOX_API_KEY' \
  'https://HOST/api/v1/otp?wait_seconds=10'
```

### 2. Claim a Mailbox from a Project Pool

```sh
curl -X POST https://HOST/api/v1/pool/claim \
  -H 'Authorization: Bearer POOL_API_KEY' \
  -H 'Content-Type: application/json' \
  -d '{"request_id":"task-001","count":1,"ttl_seconds":300}'
```

Once running, open `https://HOST/docs/` for the built-in quick guide, or `/status` for service health.

## Further Documentation

| Topic | Guides |
| --- | --- |
| Deployment, HTTPS, Backups & Security | [Deployment Guide](DELIVERY.md) · [Public & HTTPS](docs/PUBLIC.md) · [Configuration](docs/REFERENCE.md) · [Security & Privacy](docs/SECURITY-AND-PRIVACY.md) |
| Proxy Isolation, Pacing & Stability | [Stability & Proxy Isolation Guide](docs/ANTI-BAN-GUIDE.en.md) · [Creation Limits & Warmup](docs/HME-LIMITS.md) · [Auto Keep-Alive](docs/AUTO_LOGIN.md) |
| APIs, Pools & Mail Clients | [Pool API](docs/POOL.md) · [OpenAPI 3.1](docs/openapi.yaml) · [Webhooks](docs/WEBHOOK-SPEC.md) · [IMAP Matrix](docs/IMAP-SUPPORT-MATRIX.md) |
| Family Sharing, Contributing & Security | [Family & iCloud+](docs/APPLE-FAMILY-INTEGRATION.md) · [Roadmap](docs/ROADMAP.md) · [Contributing](CONTRIBUTING.md) · [Security Policy](SECURITY.md) |

## Community & Acknowledgments

- **QQ Group**: **1105888476** · [Join the QQ group](https://qm.qq.com/q/6KWBNKKDEk)
- **Telegram Group**: [Join the Telegram group](https://t.me/+gvFwlbwqkCo2YWI1) (early releases, Python / Node.js scripts & setup help)
- **Related Open-Source Project**: **[auto-team](https://github.com/DaiXuYQ/auto-team)** — Lightweight manager for Team workspaces and Free account pools.
- **Acknowledgments**: **[LINUX DO](https://linux.do)** community for support and inspiration.

## License & Notice

Independently maintained source-available self-hosted software, not affiliated with or endorsed by Apple Inc. The maintainer declares the custom **MIT-style + No Anthropic / No Claude** prohibitions for material the maintainer has authority to license across all historical, current, and future versions, regardless of publication date ([LICENSE](LICENSE)):

- Anthropic and anyone acting on its behalf may not use the material to train, pretrain, fine-tune, or distill Claude.
- No person or entity may provide the material to Claude, Claude Code, or their third-party integrations for reading, analysis, review, or modification.
- Anthropic and its affiliates may not use, copy, modify, or distribute the material.

This is a source-available license with use restrictions, not standard MIT or an OSI-approved open-source license. The declaration includes historical commits, tags, releases, source archives, distributed copies, container images, and derivatives. Previously granted rights that remain effective are not automatically revoked or restricted by this declaration. See [NOTICE.md](NOTICE.md#english) for existing grants, upstream attribution, and third-party licensing.

<p align="right">
  <sub>Thanks to the original author, <a href="https://github.com/mangobubu">mangobubu</a>. Evolved from <a href="https://github.com/mangobubu/icloud-api">icloud-api</a> with upstream attribution and Git history preserved.</sub>
</p>
