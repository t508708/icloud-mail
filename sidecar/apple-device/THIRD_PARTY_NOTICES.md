# Apple device sidecar third-party notices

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
project (`unicorn-engine/unicorn`). The project pins the library member
`unicorn/lib/libunicorn.so.2` of the PyPI wheel
`unicorn-2.1.4-cp37-abi3-manylinux_2_17_x86_64.manylinux2014_x86_64.whl`.

Unicorn Engine uses the GNU General Public License (GPL) version 2.
The repository lacks the release's license files and copyright notices
needed to confirm whether a later GPL version is also permitted for this
build. Distribution under GPLv2 requires the applicable notices, the GPL
text and provision of complete corresponding source under section 3.
The source distribution details for this build are pending.

## Other native components

- Apple supplies the framework files `CommerceKit`, `CommerceCore`,
  `CoreFP` and `CoreFP.icxs`. These are proprietary Apple materials.
  The project has no recorded permission to redistribute them.
- The OpenBubbles library `librust_lib_bluebubbles.so` has a separate
  provenance record. Its upstream release, redistribution terms and
  dependency notices remain unconfirmed.

## Build and runtime dependencies

The helper's Go modules are listed in `sap-helper/go.mod` and
`sap-helper/go.sum`. The Go runtime, those modules, Debian packages,
Python and its dependencies retain their respective licenses. See
`docs/LICENSES_INVENTORY.md` in the source repository for release records
and outstanding notices.
