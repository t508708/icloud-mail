# Third-party sources and release requirements

Project maintainers updated this inventory on 2026-12-24. It records the P0
source review and the Apple device sidecar components. Each third party
retains its own rights.

## Inventory

| Component | Source and pinned evidence | License status | Release requirement |
| --- | --- | --- | --- |
| Historical application upstream | `NOTICE.md`: mangobubu/icloud-api, revisions `866a0f059200dad544a2f759f6a3acde31a24c1f` and `2d5d570d8892c7de84a679d7d4e2bbc0360a759a` | NOTICE records no general software license at those revisions. The root custom MIT-style + No Anthropic / No Claude license (`LicenseRef-MIT-No-Anthropic-No-Claude`) only covers material its grantor has authority to license. | Keep NOTICE and Git attribution. Obtain and archive the relevant rights or replace affected implementation before claiming the entire distribution permits commercial reuse. Track this as an open release item. |
| Apple native, Family and APS reference | [Laky-64/appleservices](https://github.com/Laky-64/appleservices); `NOTICE.md` pins commit `b8fe43b`; upstream `LICENSE` names Copyright (c) 2026 Lauren | MIT | Retain the original copyright and complete MIT notice in source and distributed copies or substantial portions. Native authentication, APS framing and Family protocol adaptations require a per-file source record during release review. |
| Apple reachable-email reference | [Laky-64/appleservices](https://github.com/Laky-64/appleservices) (`icloud/account_reachable.go`, pinned `b8fe43b`); adapted in `internal/apple/account_reachable.go`; upstream `LICENSE` names Copyright (c) 2026 Lauren | MIT | Retain the original copyright and complete MIT notice in source and distributed copies or substantial portions. |
| Noncommercial third-party subscription references | Third-party PolyForm Noncommercial reference implementations (kept strictly external, never bundled) | PolyForm Noncommercial 1.0.0 | Requirements comparison only. This repository copies no code, text, fixtures, or documentation excerpts from noncommercial reference archives and excludes them from source and container build contexts. |
| OpenBubbles Linux native shared library | `openbubbles-linux/{librust_lib_bluebubbles.so,frb_generated.dart}` (`OpenBubbles/openbubbles-app` tag `v1.15.0+205` / `852c9910f456492f7f840ac4ff2a8bad7a1ee8c8`, Apache-2.0; `OpenBubbles/rustpush` `6b6d6b90136c6a0d6cb9956414c300f46431c315`, SSPL-1.0; `OpenBubbles/apple-private-apis` `60238d7562ecb29d81b01cbd4373690a3a7241fc`, MPL-2.0); `sidecar/apple-device/bridge.py`, `scripts/fetch-sidecar-assets.sh`, `sidecar/apple-device/build-upstream/Dockerfile.openbubbles` | Apache-2.0 / SSPL-1.0 / MPL-2.0 (transitive SSPL-1.0 from `rustpush`) | **Not bundled in Git.** Fetched locally by the deployer with pinned SHA-256 verification via `scripts/stage-and-build-sidecar.sh --fetch --build`, or compiled independently from upstream source via `sidecar/apple-device/build-upstream/build-openbubbles-linux.sh` and `--custom-openbubbles-so`. Downstream service operators must comply with SSPL-1.0. |
| ipatool SAP source | `sidecar/apple-device/sap-helper/internal/sap/LICENSE` and local import `67affbf` | MIT, Copyright (c) 2021 Majd Alfhaily | Retain the full MIT notice in copies or substantial portions. Record the upstream revision when established. |
| open-madrid pure-Go NAC port | [fenleon/open-madrid](https://github.com/fenleon/open-madrid) (`v0.2.0`); ported into `sidecar/apple-device/sap-helper/internal/nacpure/` (`PearAes`, `PearTablesData`, `NacPTable`, `NacMerge`, `NacSign`, `NacSignTablesData`, `NacRequestBlob`, `NacValidation`, `HardwareConfiguration.toBin`, `MacHardwareInfoExport`) | Apache-2.0 | Retain Apache-2.0 copyright and notice in source and `sidecar/apple-device/THIRD_PARTY_NOTICES.md` (shipped to `/usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md`). Repository bundles **no** Apple proprietary NAC binaries (`IMDAppleServices`, `libxnu_io_enc.so`) and **no** third-party disassembled assembly (`Smoothstep/apple-gen`'s `encrypt.s`). |
| Unicorn Engine runtime | `sap-linux/ipatool/unicorn/2.1.4/.../libunicorn.so.2`; `sap-helper/internal/sap/unicorn/artifact.go`; source build in `sidecar/apple-device/build-upstream/Dockerfile.unicorn` | GPL-2.0 (`unicorn-engine/unicorn@2.1.4`) | **Not bundled in Git.** Fetched locally from PyPI with pinned SHA-256 verification or built from upstream source via `build-unicorn-linux.sh` (which exports `COPYING`). Preserve GPL-2.0 notices and provide corresponding source per section 3 if redistributing a built sidecar image. |
| Apple framework files | `sap-linux/ipatool/sap/apple-assets-v2/{CommerceKit,CommerceCore,CoreFP,CoreFP.icxs}`; `sap-helper/internal/sap/assets/assets.go`, `sap-helper/cmd/fetch-assets` | Proprietary Apple material (Apple Inc.) | **Not bundled in Git.** Extracted locally by the deployer directly from Apple CDN (`OSXUpd10.9.pkg`) with pinned SHA-256 verification via `sap-helper/cmd/fetch-assets`. All rights remain with Apple Inc. |
| Other protocol and engineering references | `NOTICE.md`: iCloud-Privacy-Mail, iCloud-Alias-Hub, pyicloud, ImapFlow; pinned details in the referenced project documents | Each source retains its own license | Complete a per-file attribution review for copied or adapted material; a reference citation does not license unrelated project code. |
| Go, npm and image dependencies | `go.mod` and `go.sum` (including `github.com/jackc/pgx/v5` for PostgreSQL), `web/package-lock.json`, image package metadata | Component-specific | The application Dockerfile runs `scripts/collect-go-notices.sh` and `scripts/collect-npm-notices.mjs`. Preserve their output under `/usr/share/licenses/icloud-mail/go/` and `/usr/share/licenses/icloud-mail/npm/` in the release image. |

## Restricted archive and independent implementation

The archive is kept separate from implementation inputs. Contributors implement
subscription behavior from independently obtained protocol observations, public
interfaces, permitted sources and product requirements. Archive code, comments,
fixtures, algorithms expressed in code, and documentation excerpts do not enter
patches or generated output. Do not unpack the archive into any build context.

The statement above covers the present P0 changes. The pre-existing subscription
implementation still needs a provenance record: files, author, date, source of
protocol knowledge, and reviewer. Until that record is accepted, the inventory
does not describe historical subscription code as independently established.

## External native provider

The Go HTTP provider contract is in `internal/applenative/device_sidecar.go`.
Keep credentials out of logs, use an authenticated private transport, and let the
operator choose the provider and supply the binary. The Sidecar Dockerfile at
`f784ed7` still contains a direct binary COPY; BYOB packaging is a release action
owned by the Sidecar maintainer, not an implemented property of this backend patch.

Pinned artifact record and verified upstream provenance:

```text
Artifact: librust_lib_bluebubbles.so
Platform: Linux x86_64
SHA-256: ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf
FRB content identifier: -208244658
Evidence: sidecar/apple-device/bridge.py, EXPECTED_LINUX_SHA256 / EXPECTED_CONTENT_HASH
Upstream release: OpenBubbles/openbubbles-app tag v1.15.0+205 (commit 852c9910f456492f7f840ac4ff2a8bad7a1ee8c8, Apache-2.0)
Transitive Rust crates: OpenBubbles/rustpush@6b6d6b90136c6a0d6cb9956414c300f46431c315 (SSPL-1.0), OpenBubbles/apple-private-apis@60238d7562ecb29d81b01cbd4373690a3a7241fc (MPL-2.0)
Distribution & build paths: NOT bundled in repository; fetched locally by deployer via scripts/stage-and-build-sidecar.sh --fetch --build (scripts/fetch-sidecar-assets.sh), or reproduced from upstream source via sidecar/apple-device/build-upstream/build-openbubbles-linux.sh
```

## Apple device sidecar

Paths beginning with `sap-helper/` are relative to `sidecar/apple-device/`.
The [sidecar notices](../sidecar/apple-device/THIRD_PARTY_NOTICES.md)
reproduce the ipatool MIT text and document the local-fetch / local-source-build
workflow. The Go integration in `sidecar/apple-device/sap-helper/internal/sap/unicorn/`
and the native Unicorn Engine library have separate license records.

For Linux amd64, `artifact.go` specifies the PyPI wheel member
`unicorn/lib/libunicorn.so.2` (SHA-256
`ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c`) while
`cache_runtime.go` also supports a deployer-compiled library via
`SIDECAR_UNICORN_LIBRARY_PATH`. Complete corresponding source for Unicorn 2.1.4
is available from `unicorn-engine/unicorn` tag `2.1.4`, with reproducible local
build scripts in `sidecar/apple-device/build-upstream/Dockerfile.unicorn` and
`sidecar/apple-device/build-upstream/build-unicorn-linux.sh` (which also exports
upstream `COPYING`). Because this repository does not publish prebuilt sidecar
images, anyone who chooses to redistribute a built sidecar image containing
`libunicorn.so.2` remains responsible for preserving GPL-2.0 notices and
providing corresponding source under section 3.

The helper has a separate module manifest. Collect notices for the Go runtime
and dependencies selected by `sap-helper/go.mod` and `sap-helper/go.sum`,
including indirect dependencies, plus the packages in the final image.

The sidecar Dockerfile copies the build context's `THIRD_PARTY_NOTICES.md`
to `/usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md`.
The standard and overlay paths in `scripts/stage-and-build-sidecar.sh`
install the vendor's file over the repository copy. Check the staged file
for the complete ipatool MIT and `fenleon/open-madrid` (`v0.2.0`, Apache-2.0)
notices and preserve any vendor notices alongside them. Record the notices
actually shipped with the image.

For Mac NAC attestation, `sidecar/apple-device/sap-helper/internal/nacpure/`
provides a pure-Go clean-room port of `fenleon/open-madrid` (`v0.2.0`,
Apache-2.0), compiled offline (`GOPROXY=off GOSUMDB=off CGO_ENABLED=0`) into
`/app/nac-signer` with `SIDECAR_NAC_MODE=pure` as the open-source default.
This repository bundles **no** Apple proprietary NAC binaries
(`IMDAppleServices`, `libxnu_io_enc.so`) and **no** third-party disassembled
assembly extracts (such as `Smoothstep/apple-gen`'s `encrypt.s`).

## Release sign-off record

Before publishing source or images, attach the reviewed source attribution list,
restricted-archive exclusion result, dependency inventory, bundled notices,
native-provider packaging choice, and any permission records to the release.
Record the reviewer and date for each open inventory item. P0 adds this record;
it does not close the historical upstream or binary distribution questions.
