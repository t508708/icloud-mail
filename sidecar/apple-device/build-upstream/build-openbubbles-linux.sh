#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
    cat <<'EOF'
Build librust_lib_bluebubbles.so from upstream open-source repositories
(OpenBubbles/openbubbles-app v1.15.0+205 + rustpush + apple-private-apis).

Usage:
  bash sidecar/apple-device/build-upstream/build-openbubbles-linux.sh [--out DIR] [--rust-image IMAGE]

Defaults:
  --out         <repo>/.local/openbubbles-linux-source
  --rust-image  rust:1.85-bookworm
EOF
}

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/../../.." && pwd)
out_dir="$repo_dir/.local/openbubbles-linux-source"
rust_image="${RUST_IMAGE:-rust:1.85-bookworm}"

while (($# > 0)); do
    case "$1" in
        --out)
            (($# >= 2)) || { printf 'Missing value for --out\n' >&2; exit 1; }
            out_dir="$2"
            shift 2
            ;;
        --out=*)
            out_dir="${1#--out=}"
            shift
            ;;
        --rust-image)
            (($# >= 2)) || { printf 'Missing value for --rust-image\n' >&2; exit 1; }
            rust_image="$2"
            shift 2
            ;;
        --rust-image=*)
            rust_image="${1#--rust-image=}"
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            printf 'Unknown argument: %s\n' "$1" >&2
            usage >&2
            exit 1
            ;;
    esac
done

command -v docker >/dev/null 2>&1 || {
    printf 'docker is required.\n' >&2
    exit 1
}

mkdir -p "$out_dir"
printf '[openbubbles-build] Building Linux x86_64 librust_lib_bluebubbles.so into %s ...\n' "$out_dir"
DOCKER_BUILDKIT=1 docker build \
    --platform=linux/amd64 \
    --file "$script_dir/Dockerfile.openbubbles" \
    --build-arg "RUST_IMAGE=$rust_image" \
    --target export \
    --output "type=local,dest=$out_dir" \
    "$script_dir"

so_path="$out_dir/librust_lib_bluebubbles.so"
[[ -f "$so_path" ]] || {
    printf 'Expected artifact missing: %s\n' "$so_path" >&2
    exit 1
}
so_sha=$(sha256sum "$so_path" | awk '{print $1}')
printf '[openbubbles-build] Success!\n'
printf '  library: %s\n' "$so_path"
printf '  sha256 : %s\n' "$so_sha"
printf '  next   : bash scripts/stage-and-build-sidecar.sh --fetch --build --custom-openbubbles-so %q\n' "$so_path"
