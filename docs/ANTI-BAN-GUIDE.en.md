**[简体中文](ANTI-BAN-GUIDE.md) | English**

# Anti-Ban & Stability Guide

This guide explains the built-in account protection features in `iCloud Mail` in plain language: **what each feature does, whether it is on by default, when to change it, and where to configure it**. Most protections work out of the box with sensible defaults.

---

## Quick Overview

| Feature | What It Protects Against | Default | When to Change | Where to Configure |
| --- | --- | --- | --- | --- |
| **Native Device Fingerprint Isolation** | Gives each account its own virtual Mac identity and hardware attestation, preventing shared fingerprints | **On** | No action needed | Automatic |
| **2-Hop Chain Proxy & Network Fence** | Routes traffic through Exit Proxy + optional Upstream Relay; proxied accounts never leak the host IP | **Per account** | When assigning proxies to accounts | Account Details → Proxy |
| **Direct Accounts Allowed by Default** | Accounts without a proxy continue working normally after upgrades | **Allowed** | Turn on **Strict Dedicated Proxy Isolation** only if you want to block all direct accounts | Security → Anti-Ban Guard |
| **5D Proxy Checkup & Geo/Datacenter Guards** | Checks exit IP, country/city, timezone, ASN/carrier, and IP type (residential/ISP/datacenter) against the account region | **Checkup on; blocking off** | Turn on blocking once your proxies are verified and you want strict region/IP enforcement | Account Details → Proxy; Security → Anti-Ban Guard |
| **New Account Warmup Ramp** | Gradually scales up background auto-creation for newly trusted devices (**manual creation is always exempt**) | **On** | Click **Exempt Warmup** on mature accounts, or adjust ramp speed in settings | Account Details; Security → Anti-Ban Guard |
| **Persisted Egress Cascade Breaker** | Cools down a shared exit route automatically when multiple accounts hit risk errors; survives container restarts | **On** | Default trips at 2 accounts for 30 min; tune thresholds for large shared exits | Security → Anti-Ban Guard |
| **Global Panic Stop** | One-click emergency stop for all background writes, sign-in renewals, and HME auto-creation | **Off** | Enable during sudden risk spikes to stop the bleeding, then resume once cleared | Security → Anti-Ban Guard |
| **Contagion Risk Graph** | Single-screen overview of shared IP / `/24` clusters, GeoIP mismatches, frequent device resets, family blast radius, and warmup stages | **On** | Open during routine health checks or risk triage | Security → Anti-Ban Guard |
| **Apple TLS Fingerprint Mimicry** | Mimics Safari / NSURLSession TLS characteristics on sensitive Apple endpoints | **On (`apple_safari`)** | Switch to `stdlib` only if a specific proxy/network has TLS handshake issues | `.env`: `ICLOUD_API_APPLE_TLS_PROFILE` |

---

## 1. Proxy Isolation, 2-Hop Chaining & Direct Accounts

- **Direct accounts are not blocked by default**: In **Security → Anti-Ban Guard**, **Strict Dedicated Proxy Isolation** is **off by default**, so accounts without proxies keep working smoothly.
- **No direct IP leaks for proxied accounts**: Once a proxy is enabled on an account, all sign-in, keep-alive, family, store, and creation traffic is forced through that proxy. If the proxy fails, the request stops with an error and **never silently falls back to the server IP**.
- **2-hop chain proxy**: Each account supports an **Exit Proxy** plus an optional **Upstream Proxy** (`http`, `https`, `socks5`, `socks5h`)—useful for `Relay → Residential Exit → Apple` setups.
- **Sidecar network fence**: When running `device-sidecar`, proxied accounts automatically enable a low-level network fence that blocks child processes from bypassing the proxy. To enforce it globally for every sidecar worker, set `SIDECAR_FENCE_BLOCK_NON_LOOPBACK=1` in `.env`.
- **When to enable Strict Dedicated Proxy Isolation**: Turn it on when managing larger account fleets where **no account should ever connect directly from the host server IP**.

---

## 2. 5D Proxy Checkup & Cross-Region / Datacenter Guards

Whenever you test or save a proxy on an account, `iCloud Mail` probes the exit through that proxy and builds a **5-dimension exit profile**:

1. **Exit IP** (and `/24` subnet)
2. **Country / City**
3. **Timezone**
4. **ASN / Organization**
5. **IP Type** (`Residential` / `ISP` / `Datacenter`)

Two optional blocking switches are available under **Security → Anti-Ban Guard** (both **off by default** so existing direct accounts are unaffected):

- **Block Sensitive Ops on Cross-Region Exit**: Blocks sign-ins, family edits, and other high-risk actions when the exit country does not match the account's region.
- **Block Sensitive Ops on Datacenter IP**: Blocks high-risk actions when the exit IP is identified as a hosting/datacenter network.

> **Tip**: Leave both switches off at first, inspect your proxies in **Account Details** or the **Contagion Risk Graph**, replace mismatched or datacenter exits, and then turn the guards on if desired.

---

## 3. New Account Warmup Ramp (Manual Creation Exempt)

Running full-speed auto-creation right after linking a new virtual device increases the chance of Apple throttling. With **New Account Warmup Ramp** enabled (default), background **auto-creation** scales up in 3 stages based on how long the device has been trusted:

| Stage | Trusted Device Age (Default) | Auto-Creation Cap (Default) |
| --- | --- | --- |
| **Cold Start (Stage 0)** | 0 – 24 hours | 4 / hour |
| **Ramping (Stage 1)** | 24 – 72 hours | 12 / hour |
| **Steady (Stage 2)** | 72+ hours | 23 / hour (full dual-channel speed) |

- **Manual creation is completely exempt**: Single manual creates and manual batch creation jobs are **never throttled by warmup**.
- **Per-account exemption**: For established accounts that do not need warmup, open the account details page and click **Exempt Warmup** (you can restore warmup at any time).
- **Global tuning**: Adjust stage durations and hourly caps—or turn warmup off globally—under **Security → Anti-Ban Guard**.

---

## 4. Persisted Cascade Breakers & Global Panic Stop

- **Egress Cascade Breaker (on by default)**: If multiple accounts on the same exit route (default: 2 accounts within 30 minutes) trigger risk errors, the exit enters cooldown (default: 30 minutes) to protect other accounts sharing that route.
- **Survives restarts**: Active breaker states and cooldown timers are persisted in PostgreSQL, so container upgrades or restarts will not wipe cooldowns and trigger a sudden retry burst.
- **Global Panic Stop (off by default)**: During a sudden wave of locks or upstream issues, open **Security → Anti-Ban Guard**, enter an optional note, and click **Enable Panic Stop**.
  - **Paused immediately**: Background writes, session renewals, family/store writes, and HME auto-creation.
  - **Still available**: Viewing already archived emails, read-only share links, read-only IMAPS, and reading stored OTP codes.
  - Click **Resume Operations** once the root cause is resolved.

---

## 5. Reading the Contagion Risk Graph

Open **Security → Anti-Ban Guard** and scroll to **Contagion Risk Graph & Proxy Checkup** for 6 live views:

1. **Account Warmup Distribution**: Count of accounts in Cold Start, Ramping, Steady, and Exempt states.
2. **Shared Egress / `/24` Subnet Density**: Highlights accounts clustered on the same exit IP or `/24` subnet (3+ direct shared accounts or 5+ accounts on one exit are flagged critical).
3. **5D GeoIP / ASN Mismatches**: Lists cross-region and datacenter exits with a direct **Open** link to swap the proxy.
4. **7-Day ADI Reprovision Alerts**: Flags accounts repeatedly rebuilding virtual device identities (default 24h cap: 2).
5. **Family Contagion Blast Radius**: Shows which family organizers and members are exposed when a member is frozen, and tracks observation cooldowns.
6. **24h High-Risk Op Velocity Alerts**: Surfaces accounts with unusually frequent sensitive operations in the past 24 hours.

---

## 6. TLS Fingerprint Mimicry & Fallback Variable

Requests to sensitive Apple endpoints (`gsa`, `idmsa`, `setup.icloud.com`, `buy.itunes.apple.com`, etc.) use **Safari / NSURLSession TLS mimicry** (HTTP/2 + Brotli) by default.

- **Default**: `ICLOUD_API_APPLE_TLS_PROFILE=apple_safari` (no action needed).
- **When to fall back**: If a specific proxy or TLS appliance causes handshake errors, add this line to `.env` and recreate the container to switch back to standard Go TLS:

```sh
ICLOUD_API_APPLE_TLS_PROFILE=stdlib
```

Verify the active mode under **Security → Anti-Ban Guard → Anti-Ban Baseline Self-Check** (`Active TLS Fingerprint`).

---

## 7. Device Sidecar Concurrency & Safety Knobs

If you deploy `device-sidecar` (`compose.sidecar.yaml` or a merged single-file compose rendered via `scripts/render-baota-compose.sh`), default limits work well for small and medium fleets. For larger concurrent workloads, tune these `.env` variables without modifying code:

| Variable | Default | Purpose | When to Adjust |
| --- | ---: | --- | --- |
| `SIDECAR_MAX_ADI_WORKERS` | `8` (`16` in `compose.sidecar.yaml`) | Max resident ADI device worker processes (1–64) | Raise if many accounts queue during sign-in (watch RAM) |
| `SIDECAR_MAX_PROVISION_CONCURRENCY` | `2` | Max concurrent new virtual-device provisions (1–8) | Raise to `3`–`4` when onboarding batches of accounts |
| `SIDECAR_MAX_HTTP_CONCURRENCY` | `32` | Max concurrent Sidecar HTTP requests (1–256) | Raise on busy multi-account clusters |
| `SIDECAR_HTTP_QUEUE_SIZE` | `64` | Waiting queue size for Sidecar HTTP requests (8–1024) | Raise if burst traffic hits queue-full errors |
| `SIDECAR_NAC_MAX_CONCURRENCY` | `4` | Max concurrent NAC hardware attestation jobs (1–64) | Raise if simultaneous hardware attestations time out |
| `SIDECAR_SAP_MAX_WORKERS` | `4` | Store FairPlay SAP signing workers (1–16) | Raise during heavy gift-card / iCloud+ store activity |
| `SIDECAR_SAP_MAX_SIGNERS_PER_WORKER` | `8` | Reusable SAP signers per worker (1–32) | Default is sufficient in most deployments |
| `SIDECAR_MAX_SOCKS_BRIDGES` | `64` | Max concurrent proxy bridge slots (1–512) | Raise when dozens of distinct proxies run concurrently |
| `SIDECAR_STORE_MAX_IDLE_CONNS` | `64` | Max idle Store HTTP connections (1–256) | Keep default unless tuning high-volume store traffic |
| `SIDECAR_STORE_MAX_IDLE_PER_KEY` | `2` | Max idle connections per route (1–16) | Keep default |
| `SIDECAR_FENCE_BLOCK_NON_LOOPBACK` | empty (auto for proxied jobs) | Set to `1` to block all non-loopback direct TCP from sidecar workers | Set to `1` if you require zero direct egress from sidecar |
| `NAC_ALLOW_SHARED_HARDWARE_FALLBACK` | `0` (disabled) | Controls fallback to a shared hardware profile | **Always keep `0` in production** to avoid shared fingerprints |

---

## FAQ

**1. Will direct accounts without proxies be blocked after upgrading?**
No. **Strict Dedicated Proxy Isolation**, **Cross-Region Blocking**, and **Datacenter IP Blocking** are all off by default, so existing direct accounts keep running normally.

**2. Does warmup throttle manual alias creation?**
No. Warmup applies only to background **auto-creation**. Manual single creation and manual batch creation jobs are completely exempt.

**3. Does Global Panic Stop break OTP lookup or email viewing?**
No. Already archived emails, read-only share links, read-only IMAPS, and stored OTP codes remain readable. Only background Apple writes, renewals, and auto-creation are paused.

**4. What if a proxy works normally but Apple requests fail TLS handshakes?**
Set `ICLOUD_API_APPLE_TLS_PROFILE=stdlib` in `.env` and run `docker compose up -d` to fall back to standard Go TLS immediately.
