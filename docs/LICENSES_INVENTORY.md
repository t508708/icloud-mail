# Third-party sources and release requirements

Project maintainers updated this inventory on 2026-12-14. It records the P0
source review and the Apple device sidecar components. Each third party
retains its own rights.

## Inventory

| Component | Source and pinned evidence | License status | Release requirement |
| --- | --- | --- | --- |
| Historical application upstream | `NOTICE.md`: mangobubu/icloud-api, revisions `866a0f059200dad544a2f759f6a3acde31a24c1f` and `2d5d570d8892c7de84a679d7d4e2bbc0360a759a` | NOTICE records no general software license at those revisions. The root custom MIT-style + No Anthropic / No Claude license (`LicenseRef-MIT-No-Anthropic-No-Claude`) only covers material its grantor has authority to license. | Keep NOTICE and Git attribution. Obtain and archive the relevant rights or replace affected implementation before claiming the entire distribution permits commercial reuse. Track this as an open release item. |
| Apple native, Family and APS reference | [Laky-64/appleservices](https://github.com/Laky-64/appleservices); `NOTICE.md` pins commit `b8fe43b`; upstream `LICENSE` names Copyright (c) 2026 Lauren | MIT | Retain the original copyright and complete MIT notice in source and distributed copies or substantial portions. Native authentication, APS framing and Family protocol adaptations require a per-file source record during release review. |
| Apple reachable-email reference | [Laky-64/appleservices](https://github.com/Laky-64/appleservices) (`icloud/account_reachable.go`, pinned `b8fe43b`); adapted in `internal/apple/account_reachable.go`; upstream `LICENSE` names Copyright (c) 2026 Lauren | MIT | Retain the original copyright and complete MIT notice in source and distributed copies or substantial portions. |
| Noncommercial third-party subscription references | Third-party PolyForm Noncommercial reference implementations (kept strictly external, never bundled) | PolyForm Noncommercial 1.0.0 | Requirements comparison only. This repository copies no code, text, fixtures, or documentation excerpts from noncommercial reference archives and excludes them from source and container build contexts. |
| OpenBubbles Linux native shared library | External `librust_lib_bluebubbles.so`; Sidecar `f784ed7`, `sidecar/apple-device/bridge.py` | Binary redistribution rights and complete transitive license inventory remain open | Prefer operator-supplied binary (BYOB) or an external provider. Record version, origin, full notices and redistribution permission before bundling. A matching digest establishes artifact identity, not permission to distribute. |
| ipatool SAP source | `sidecar/apple-device/sap-helper/internal/sap/LICENSE` and local import `67affbf` | MIT, Copyright (c) 2021 Majd Alfhaily | Retain the full MIT notice in copies or substantial portions. Record the upstream revision when established. |
| Unicorn Engine runtime | `sap-helper/internal/sap/unicorn/artifact.go` pins `libunicorn.so.2` from Unicorn 2.1.4 | GPLv2. The exact grant for the packaged build needs the upstream notices. | Include the license, copyright notices and corresponding source as described below. |
| Apple framework files | `sap-helper/internal/sap/assets/assets.go` and `scripts/stage-and-build-sidecar.sh` list `CommerceKit`, `CommerceCore`, `CoreFP` and `CoreFP.icxs` | Proprietary Apple material. Redistribution permission is undocumented. | Exclude these files from public artifacts unless the applicable rights are documented. |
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

Pinned artifact record from Sidecar `f784ed7`:

```text
Artifact: librust_lib_bluebubbles.so
Platform: Linux x86_64
SHA-256: ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf
FRB content identifier: -208244658
Evidence: sidecar/apple-device/bridge.py, EXPECTED_LINUX_SHA256 / EXPECTED_CONTENT_HASH
Upstream release version and download origin: pending maintainer record
Distribution permission and transitive notices: pending maintainer record
```

## Apple device sidecar

Paths beginning with `sap-helper/` are relative to `sidecar/apple-device/`.
The [sidecar notices](../sidecar/apple-device/THIRD_PARTY_NOTICES.md)
reproduce the ipatool MIT text. The Go integration in `sidecar/apple-device/sap-helper/internal/sap/unicorn/`
and the native Unicorn Engine library have separate license records.

For Linux amd64, `artifact.go` specifies the PyPI wheel member
`unicorn/lib/libunicorn.so.2`. The expected library SHA-256 in that file and
`scripts/stage-and-build-sidecar.sh` is
`ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c`.
The repository lacks the 2.1.4 license bundle needed to distinguish
`GPL-2.0-only` from `GPL-2.0-or-later` for this build. Before redistributing
the library under GPLv2, preserve all applicable notices and the full GPL
text, review how the helper and library are distributed together, and
document the section 3 method for providing complete corresponding source,
including modifications and build scripts. The wheel URL identifies a
binary package and leaves the source requirement open.

The helper has a separate module manifest. Collect notices for the Go runtime
and dependencies selected by `sap-helper/go.mod` and `sap-helper/go.sum`,
including indirect dependencies, plus the packages in the final image.

The sidecar Dockerfile copies the build context's `THIRD_PARTY_NOTICES.md`
to `/usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md`.
The standard and overlay paths in `scripts/stage-and-build-sidecar.sh`
install the vendor's file over the repository copy. Check the staged file
for the complete ipatool notice and preserve the vendor's notices alongside
it. Record the notices actually shipped with the image.

## Release sign-off record

Before publishing source or images, attach the reviewed source attribution list,
restricted-archive exclusion result, dependency inventory, bundled notices,
native-provider packaging choice, and any permission records to the release.
Record the reviewer and date for each open inventory item. P0 adds this record;
it does not close the historical upstream or binary distribution questions.
