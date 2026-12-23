#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
    cat <<'EOF'
Build libunicorn.so.2 (x86_64) from upstream Unicorn Engine 2.1.4 source (GPL-2.0).

Usage:
  bash sidecar/apple-device/build-upstream/build-unicorn-linux.sh [--out DIR]

Defaults:
  --out  <repo>/.local/unicorn-linux-source
EOF
}

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(CDPATH= cd -- "$script_dir/../../.." && pwd)
out_dir="$repo_dir/.local/unicorn-linux-source"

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
printf '[unicorn-build] Building Linux x86_64 libunicorn.so.2 (2.1.4) into %s ...\n' "$out_dir"
DOCKER_BUILDKIT=1 docker build \
    --platform=linux/amd64 \
    --file "$script_dir/Dockerfile.unicorn" \
    --target export \
    --output "type=local,dest=$out_dir" \
    "$script_dir"

so_path="$out_dir/libunicorn.so.2"
[[ -f "$so_path" ]] || {
    printf 'Expected artifact missing: %s\n' "$so_path" >&2
    exit 1
}
so_sha=$(sha256sum "$so_path" | awk '{print $1}')
printf '[unicorn-build] Success!\n'
printf '  library: %s\n' "$so_path"
printf '  sha256 : %s\n' "$so_sha"
printf '  next   : bash scripts/stage-and-build-sidecar.sh --fetch --build --custom-unicorn-so %q\n' "$so_path"
