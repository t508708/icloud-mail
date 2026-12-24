# Apple device sidecar third-party notices

This repository **does not bundle or redistribute** third-party native
binaries, Apple proprietary framework files (`IMDAppleServices`,
`libxnu_io_enc.so`, `CommerceKit`, `CommerceCore`, `CoreFP`, `CoreFP.icxs`),
or third-party disassembled assembly extracts (such as `Smoothstep/apple-gen`'s
`encrypt.s`). Deployers fetch and verify the
pinned Linux x86_64 runtime artifacts directly from official public upstreams
via `bash scripts/stage-and-build-sidecar.sh --fetch --build` (powered by
`scripts/fetch-sidecar-assets.sh` and `sidecar/apple-device/sap-helper/cmd/fetch-assets`),
or compile the open-source native libraries independently from source via
`sidecar/apple-device/build-upstream/`. The pure-Go NAC engine (`nac-signer`)
is compiled directly from open-source Go code in this repository with zero
proprietary binary dependencies. Each third party retains its own
copyright and license terms below.

## ipatool SAP source

The helper includes code from ipatool under `sap-helper/internal/sap/`.
The following notice comes from `sap-helper/internal/sap/LICENSE` and
covers the ipatool source, including its Go integration code for Unicorn.
The native engine and Apple files have separate terms.

```text
MIT License

Copyright (c) 2021 Majd Alfhaily

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

## Unicorn Engine 2.1.4

The Linux amd64 helper uses `libunicorn.so.2` from the Unicorn Engine
project (`https://github.com/unicorn-engine/unicorn`, tag `2.1.4`).

- **Local fetched artifact**: `sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2`
  (not bundled in Git; wheel member `unicorn/lib/libunicorn.so.2` fetched locally
  from PyPI `unicorn-2.1.4-cp37-abi3-manylinux_2_17_x86_64.manylinux2014_x86_64.whl`,
  SHA-256 `ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c`).
- **License**: GNU General Public License version 2 (`GPL-2.0`).
- **Corresponding source & independent build**: complete upstream source is
  published at `https://github.com/unicorn-engine/unicorn/archive/refs/tags/2.1.4.tar.gz`.
  Reproducible source build scripts are included at
  `sidecar/apple-device/build-upstream/Dockerfile.unicorn` and
  `sidecar/apple-device/build-upstream/build-unicorn-linux.sh` (which also exports
  upstream `COPYING`), and the resulting library can be injected with
  `scripts/stage-and-build-sidecar.sh --custom-unicorn-so <path>`.
- **GPL-2.0 notice**: anyone who redistributes `libunicorn.so.2` or a sidecar
  image containing it must preserve GPL-2.0 notices and provide corresponding
  source in accordance with GPL-2.0 section 3.

## OpenBubbles Linux native library (`librust_lib_bluebubbles.so`)

The virtual-device bridge loads `librust_lib_bluebubbles.so` (Linux x86_64,
FRB content hash `-208244658`).

- **Local fetched release artifact**: `openbubbles-linux/librust_lib_bluebubbles.so`
  and `openbubbles-linux/frb_generated.dart` (not bundled in Git; fetched locally
  from `OpenBubbles/openbubbles-app` tag `v1.15.0+205`, commit
  `852c9910f456492f7f840ac4ff2a8bad7a1ee8c8`, SHA-256
  `ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf`).
- **Upstream source & licenses**:
  - `https://github.com/OpenBubbles/openbubbles-app` @ `852c9910f456492f7f840ac4ff2a8bad7a1ee8c8` — **Apache-2.0**
  - `https://github.com/OpenBubbles/rustpush` @ `6b6d6b90136c6a0d6cb9956414c300f46431c315` — **SSPL-1.0**
  - `https://github.com/OpenBubbles/apple-private-apis` @ `60238d7562ecb29d81b01cbd4373690a3a7241fc` — **MPL-2.0**
- **Independent source build**: reproducible source build scripts are included
  at `sidecar/apple-device/build-upstream/Dockerfile.openbubbles` and
  `sidecar/apple-device/build-upstream/build-openbubbles-linux.sh` (which exports
  all three upstream license files and verifies `frb_get_rust_content_hash()`),
  and the resulting `.so` can be injected with
  `scripts/stage-and-build-sidecar.sh --custom-openbubbles-so <path>`.
- **SSPL-1.0 notice**: `rustpush` is licensed under SSPL-1.0; deployers offering
  the sidecar as a network service to third parties remain responsible for
  compliance with SSPL-1.0 terms.

## fenleon/open-madrid pure-Go NAC port (`v0.2.0`)

The built-in pure-Go NAC attestation engine under
`sidecar/apple-device/sap-helper/internal/nacpure/` (compiled into
`/app/nac-signer` with `GOPROXY=off GOSUMDB=off CGO_ENABLED=0`) is a clean-room
Go port derived from **open-madrid** (`v0.2.0`,
`https://github.com/fenleon/open-madrid`), specifically porting its
`PearAes`, `PearTablesData`, `NacPTable`, `NacMerge`, `NacSign`,
`NacSignTablesData`, `NacRequestBlob`, `NacValidation`,
`HardwareConfiguration.toBin`, and `MacHardwareInfoExport` implementations.

- **Upstream repository & version**: `https://github.com/fenleon/open-madrid` (`v0.2.0`)
- **License**: Apache License, Version 2.0 (`Apache-2.0`)
- **Clean-room & exclusion notice**: This repository **does not include or
  redistribute** any Apple proprietary NAC binaries (`IMDAppleServices`,
  `libxnu_io_enc.so`) or any third-party disassembled assembly extracts (such as
  `Smoothstep/apple-gen`'s `encrypt.s`).

```text
Copyright (c) fenleon / open-madrid contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```

## Apple framework materials

- `sap-linux/ipatool/sap/apple-assets-v2/{CommerceKit,CommerceCore,CoreFP,CoreFP.icxs}`
  are Apple Inc. proprietary materials and are **not bundled** in this
  repository. They are extracted locally by the deployer directly from Apple's
  public software update CDN (`OSXUpd10.9.pkg`).
- This repository likewise **contains no Apple proprietary NAC binaries**
  (`IMDAppleServices`, `libxnu_io_enc.so`) and **no third-party disassembled
  assembly** (such as `Smoothstep/apple-gen`'s `encrypt.s`). Optional local
  native-mode files, if supplied by an operator on their own host, remain
  strictly external to this repository and its container images.
- `sap-helper/cmd/fetch-assets` reproduces the exact SAP extraction and SHA-256
  verification directly from Apple's CDN. All rights to Apple framework files
  belong to Apple Inc.

## Build and runtime dependencies

The helper's Go modules are listed in `sap-helper/go.mod` and
`sap-helper/go.sum`. The Go runtime, those modules, Debian packages,
Python and its dependencies retain their respective licenses. See
`docs/LICENSES_INVENTORY.md` in the source repository for release records
and full license inventory.
