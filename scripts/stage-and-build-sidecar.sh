#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
    cat <<'EOF'
Usage:
  bash scripts/stage-and-build-sidecar.sh --verify-only
  bash scripts/stage-and-build-sidecar.sh --build [--tag IMAGE:TAG] [--from-base-image BASE_IMAGE] [--network=none]

Environment overrides:
  SIDECAR_VENDOR_DIR   Offline vendor root (default: /opt/icloud-mail-vendor/sidecar)
  PROJECT_HEAVY_LOCK   Heavy task flock file (default: <repo>/.local/project-heavy.lock)
  SIDECAR_MIN_MEM_KIB  Minimum MemAvailable in KiB for --build (default: 2097152 = 2 GiB)
  SIDECAR_MAX_LOAD1    Maximum 1-min loadavg for --build (default: 8)
EOF
}

mode=""
image_tag="apple-device-sidecar:local"
base_image_override=""
docker_network_flag=""

while (($# > 0)); do
    case "$1" in
        --verify-only)
            [[ -z "$mode" ]] || { printf 'Conflicting mode flags.\n' >&2; exit 1; }
            mode="verify"
            shift
            ;;
        --build)
            [[ -z "$mode" ]] || { printf 'Conflicting mode flags.\n' >&2; exit 1; }
            mode="build"
            shift
            ;;
        --tag)
            (($# >= 2)) || { printf 'Missing value for --tag.\n' >&2; exit 1; }
            image_tag="$2"
            shift 2
            ;;
        --tag=*)
            image_tag="${1#--tag=}"
            shift
            ;;
        --from-base-image)
            (($# >= 2)) || { printf 'Missing value for --from-base-image.\n' >&2; exit 1; }
            base_image_override="$2"
            shift 2
            ;;
        --from-base-image=*)
            base_image_override="${1#--from-base-image=}"
            shift
            ;;
        --network=none|--offline)
            docker_network_flag="--network=none"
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

if [[ -z "$mode" ]]; then
    usage >&2
    exit 1
fi

if [[ -z "$image_tag" || ! "$image_tag" =~ ^[a-zA-Z0-9._/-]+(:[a-zA-Z0-9._-]+)?$ ]]; then
    printf 'Invalid image tag: %s\n' "$image_tag" >&2
    exit 1
fi

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
sidecar_src_dir="$project_dir/sidecar/apple-device"
[[ -d "$sidecar_src_dir" && -f "$sidecar_src_dir/Dockerfile" ]] || {
    printf 'Sidecar source directory missing: %s\n' "$sidecar_src_dir" >&2
    exit 1
}

required_tools=(sha256sum tar awk find stat mktemp)
if [[ "$mode" == "build" ]]; then
    required_tools+=(docker flock)
fi
for tool in "${required_tools[@]}"; do
    command -v "$tool" >/dev/null 2>&1 || {
        printf 'Required tool not found: %s\n' "$tool" >&2
        exit 1
    }
done

default_vendor_dir="/opt/icloud-mail-vendor/sidecar"
used_fallback_vendor=false
if [[ -n "${SIDECAR_VENDOR_DIR:-}" ]]; then
    [[ -d "$SIDECAR_VENDOR_DIR" ]] || {
        printf 'Sidecar vendor directory not found: %s\n' "$SIDECAR_VENDOR_DIR" >&2
        exit 1
    }
    vendor_dir="$SIDECAR_VENDOR_DIR"
elif [[ -d "$default_vendor_dir" ]]; then
    vendor_dir="$default_vendor_dir"
elif [[ -d "$project_dir/.local/openbubbles-linux" && -d "$project_dir/.local/sap-linux" ]]; then
    vendor_dir="$project_dir/.local"
    used_fallback_vendor=true
else
    printf 'Sidecar vendor directory not found: %s\n' "$default_vendor_dir" >&2
    exit 1
fi

vendor_dir=$(CDPATH= cd -- "$vendor_dir" && pwd)

# Pinned artifact digests and byte sizes matching bridge.py, assets.go, and unicorn/artifact.go
declare -A EXPECTED_SHA256=(
    ["openbubbles-linux/librust_lib_bluebubbles.so"]="ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf"
    ["openbubbles-linux/frb_generated.dart"]="a5f342f48583dc45e606a25e58813a30fd7ac1d2f7f05df451948d3c8c7da6ad"
    ["sap-linux/ipatool/sap/apple-assets-v2/CommerceKit"]="b84ff12c21987856c0a17b78f1ad82b73195a6dec5f3b208a17d245555a2c8a2"
    ["sap-linux/ipatool/sap/apple-assets-v2/CommerceCore"]="c5401e57402230f3c876409d295319ddf1e61287bc882683c5d61277be7bc1f2"
    ["sap-linux/ipatool/sap/apple-assets-v2/CoreFP"]="f19141336be4198d0f8991bb00017c915efc7aeaece36c345f7faa1237ea6074"
    ["sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs"]="473e78af86979f5bd4f6269561caf770b3d16c098d918846eeac8cdd2fe6566a"
    ["sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2"]="ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c"
)

declare -A EXPECTED_BYTES=(
    ["openbubbles-linux/librust_lib_bluebubbles.so"]="43342920"
    ["openbubbles-linux/frb_generated.dart"]="1114023"
    ["sap-linux/ipatool/sap/apple-assets-v2/CommerceKit"]="3271840"
    ["sap-linux/ipatool/sap/apple-assets-v2/CommerceCore"]="207744"
    ["sap-linux/ipatool/sap/apple-assets-v2/CoreFP"]="29014912"
    ["sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs"]="5288352"
    ["sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2"]="24507432"
)

ORDERED_VENDOR_FILES=(
    "openbubbles-linux/frb_generated.dart"
    "openbubbles-linux/librust_lib_bluebubbles.so"
    "sap-linux/ipatool/sap/apple-assets-v2/CommerceCore"
    "sap-linux/ipatool/sap/apple-assets-v2/CommerceKit"
    "sap-linux/ipatool/sap/apple-assets-v2/CoreFP"
    "sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs"
    "sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2"
)

printf '[sidecar-stage] vendor_dir=%s\n' "$vendor_dir"

if [[ "$used_fallback_vendor" != true ]]; then
    [[ -f "$vendor_dir/SHA256SUMS" ]] || {
        printf 'Missing SHA256SUMS in vendor directory: %s/SHA256SUMS\n' "$vendor_dir" >&2
        exit 1
    }
    [[ -f "$vendor_dir/MANIFEST.json" ]] || {
        printf 'Missing MANIFEST.json in vendor directory: %s/MANIFEST.json\n' "$vendor_dir" >&2
        exit 1
    }
    [[ -f "$vendor_dir/THIRD_PARTY_NOTICES.md" ]] || {
        printf 'Missing THIRD_PARTY_NOTICES.md in vendor directory: %s/THIRD_PARTY_NOTICES.md\n' "$vendor_dir" >&2
        exit 1
    }
    (
        cd "$vendor_dir"
        sha256sum --strict -c "$vendor_dir/SHA256SUMS" >/dev/null
    )
    printf '[sidecar-stage] SHA256SUMS check: OK\n'
fi

# Cross-check bridge.py EXPECTED_LINUX_SHA256 against pinned contract
bridge_expected=$(awk -F'"' '/^EXPECTED_LINUX_SHA256[[:space:]]*=/ {print $2; exit}' "$sidecar_src_dir/bridge.py")
if [[ "$bridge_expected" != "${EXPECTED_SHA256["openbubbles-linux/librust_lib_bluebubbles.so"]}" ]]; then
    printf 'Contract drift: bridge.py EXPECTED_LINUX_SHA256=%s does not match pinned digest.\n' "$bridge_expected" >&2
    exit 1
fi

for rel in "${ORDERED_VENDOR_FILES[@]}"; do
    full="$vendor_dir/$rel"
    [[ -f "$full" && ! -L "$full" ]] || {
        printf 'Missing or symlinked vendor file: %s\n' "$full" >&2
        exit 1
    }
    actual_size=$(stat -c '%s' "$full")
    expected_size="${EXPECTED_BYTES[$rel]}"
    [[ "$actual_size" == "$expected_size" ]] || {
        printf 'Byte size mismatch for %s: got %s, expected %s\n' "$rel" "$actual_size" "$expected_size" >&2
        exit 1
    }
    actual_sha=$(sha256sum "$full" | awk '{print $1}')
    expected_sha="${EXPECTED_SHA256[$rel]}"
    [[ "$actual_sha" == "$expected_sha" ]] || {
        printf 'SHA-256 mismatch for %s: got %s, expected %s\n' "$rel" "$actual_sha" "$expected_sha" >&2
        exit 1
    }
done
printf '[sidecar-stage] Contract verification (%d files, 106747223 bytes): OK\n' "${#ORDERED_VENDOR_FILES[@]}"

staging_dir=$(mktemp -d "${TMPDIR:-/tmp}/icloud-mail-sidecar-stage.XXXXXX")
chmod 0700 "$staging_dir"
cleanup() {
    if [[ -n "${staging_dir:-}" && -d "$staging_dir" ]]; then
        rm -rf -- "$staging_dir"
    fi
}
trap cleanup EXIT INT TERM

context_dir="$staging_dir/context"
mkdir -p "$context_dir"

# Copy clean tracked/source files from sidecar/apple-device without mutating working tree
tar -C "$sidecar_src_dir" \
    --exclude='./__pycache__' \
    --exclude='*/__pycache__' \
    --exclude='*.pyc' \
    --exclude='./sap-helper/.gocache' \
    --exclude='./librust_lib_bluebubbles.so' \
    --exclude='./libfence.so' \
    --exclude='./sap-signer' \
    --exclude='./sap-cache' \
    -cf - . | tar -C "$context_dir" -xf -

# Keep Dockerfile outside build context so .dockerignore (which lists Dockerfile*) never hides it
cp -p "$sidecar_src_dir/Dockerfile" "$staging_dir/Dockerfile"

# Assemble offline binary & SAP/Unicorn XDG_CACHE_HOME hierarchy into build context
install -m 0755 "$vendor_dir/openbubbles-linux/librust_lib_bluebubbles.so" "$context_dir/librust_lib_bluebubbles.so"
mkdir -p "$context_dir/sap-cache"
cp -a "$vendor_dir/sap-linux/ipatool" "$context_dir/sap-cache/ipatool"
chmod -R u+rwX,go+rX "$context_dir/sap-cache"
find "$context_dir/sap-cache" -type d -exec chmod 0755 {} +
find "$context_dir/sap-cache" -type f -exec chmod 0644 {} +
find "$context_dir/sap-cache" -name 'libunicorn.so*' -exec chmod 0755 {} +
[[ -f "$vendor_dir/THIRD_PARTY_NOTICES.md" ]] || {
    printf 'Vendor third-party notices missing: %s/THIRD_PARTY_NOTICES.md\n' "$vendor_dir" >&2
    exit 1
}
install -m 0644 "$vendor_dir/THIRD_PARTY_NOTICES.md" "$context_dir/THIRD_PARTY_NOTICES.md"

# Verify staged layout matches Dockerfile & sap-helper runtime expectations
staged_checks=(
    "librust_lib_bluebubbles.so:ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf"
    "sap-cache/ipatool/sap/apple-assets-v2/CommerceKit:b84ff12c21987856c0a17b78f1ad82b73195a6dec5f3b208a17d245555a2c8a2"
    "sap-cache/ipatool/sap/apple-assets-v2/CommerceCore:c5401e57402230f3c876409d295319ddf1e61287bc882683c5d61277be7bc1f2"
    "sap-cache/ipatool/sap/apple-assets-v2/CoreFP:f19141336be4198d0f8991bb00017c915efc7aeaece36c345f7faa1237ea6074"
    "sap-cache/ipatool/sap/apple-assets-v2/CoreFP.icxs:473e78af86979f5bd4f6269561caf770b3d16c098d918846eeac8cdd2fe6566a"
    "sap-cache/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2:ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c"
)

for item in "${staged_checks[@]}"; do
    rel_stage="${item%%:*}"
    exp_sha="${item##*:}"
    staged_file="$context_dir/$rel_stage"
    [[ -f "$staged_file" ]] || {
        printf 'Staged file missing: %s\n' "$staged_file" >&2
        exit 1
    }
    got_sha=$(sha256sum "$staged_file" | awk '{print $1}')
    [[ "$got_sha" == "$exp_sha" ]] || {
        printf 'Staged SHA-256 mismatch for %s: got %s, expected %s\n' "$rel_stage" "$got_sha" "$exp_sha" >&2
        exit 1
    }
done

for src_py in bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py fence.c sap-helper/main.go sap-helper/go.mod; do
    [[ -f "$context_dir/$src_py" ]] || {
        printf 'Staged source missing: %s\n' "$src_py" >&2
        exit 1
    }
done
printf '[sidecar-stage] Staging layout verification: OK\n'

if [[ "$mode" == "verify" ]]; then
    printf '[sidecar-stage] Mode --verify-only passed 100%% (staging auto-cleaned).\n'
    exit 0
fi

# Heavy build path gated by project-heavy.lock and resource guards
lock_file="${PROJECT_HEAVY_LOCK:-$project_dir/.local/project-heavy.lock}"
mkdir -p "$(dirname -- "$lock_file")"
exec 9>"$lock_file"
flock 9

min_mem_kib="${SIDECAR_MIN_MEM_KIB:-2097152}"
max_load1="${SIDECAR_MAX_LOAD1:-8}"
available_kib=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo)
load_one=$(awk '{print $1}' /proc/loadavg)

if (( available_kib < min_mem_kib )) || ! awk -v cur="$load_one" -v lim="$max_load1" 'BEGIN {exit !(cur <= lim)}'; then
    printf 'Resource guard blocked build: MemAvailable=%s KiB (need >= %s KiB), load1=%s (need <= %s).\n' \
        "$available_kib" "$min_mem_kib" "$load_one" "$max_load1" >&2
    exit 1
fi

dockerfile_to_use="$staging_dir/Dockerfile"
if [[ -n "$base_image_override" ]]; then
    docker image inspect "$base_image_override" >/dev/null 2>&1 || {
        printf 'Base image override not found locally: %s\n' "$base_image_override" >&2
        exit 1
    }
    export PATH="/usr/local/btgo/bin:/usr/local/go/bin:$PATH"
    command -v go >/dev/null 2>&1 || {
        printf 'go toolchain is required for --from-base-image sap-signer rebuild\n' >&2
        exit 1
    }
    (
        cd "$context_dir/sap-helper"
        GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
            go build -trimpath -ldflags="-s -w" -o "$context_dir/sap-signer" .
    ) || {
        printf 'Offline sap-signer build failed; refusing silent fallback to stale binary\n' >&2
        exit 1
    }
    chmod 0755 "$context_dir/sap-signer"
    find "$context_dir/sap-cache" -type d -exec chmod 0755 {} +
    find "$context_dir/sap-cache" -type f -exec chmod 0644 {} +
    find "$context_dir/sap-cache" -name 'libunicorn.so*' -exec chmod 0755 {} +
[[ -f "$vendor_dir/THIRD_PARTY_NOTICES.md" ]] || {
    printf 'Vendor third-party notices missing: %s/THIRD_PARTY_NOTICES.md\n' "$vendor_dir" >&2
    exit 1
}
install -m 0644 "$vendor_dir/THIRD_PARTY_NOTICES.md" "$context_dir/THIRD_PARTY_NOTICES.md"
    dockerfile_to_use="$staging_dir/Dockerfile.overlay"
    {
        printf 'FROM %s\n' "$base_image_override"
        printf 'USER root\n'
        printf 'WORKDIR /app\n'
        printf 'COPY --chmod=0755 sap-signer /app/sap-signer\n'
        printf 'COPY --chown=sidecar:sidecar --chmod=0644 bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py /app/\n'
        printf 'COPY --chmod=0755 librust_lib_bluebubbles.so /app/librust_lib_bluebubbles.so\n'
        printf 'RUN rm -rf /app/sap-cache && mkdir -p /app/sap-cache\n'
        printf 'COPY --chown=sidecar:sidecar sap-cache/ /app/sap-cache/\n'
        if [[ -f "$context_dir/THIRD_PARTY_NOTICES.md" ]]; then
            printf 'RUN mkdir -p /usr/share/licenses/icloud-mail/sidecar\n'
            printf 'COPY --chmod=0644 THIRD_PARTY_NOTICES.md /usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md\n'
        fi
        printf 'ENV SIDECAR_SAP_MAX_WORKERS=2 \\\n'
        printf '    SIDECAR_SAP_MAX_SIGNERS_PER_WORKER=4\n'
        printf 'USER sidecar\n'
    } > "$dockerfile_to_use"
fi

printf '[sidecar-stage] Building %s (MemAvailable=%s KiB, load1=%s, network=%s)...\n' "$image_tag" "$available_kib" "$load_one" "${docker_network_flag:-default}"
build_args=(--pull=false)
if [[ -n "$docker_network_flag" ]]; then
    build_args+=("$docker_network_flag")
elif [[ -n "$base_image_override" ]]; then
    build_args+=(--network=none)
fi
docker build "${build_args[@]}" -f "$dockerfile_to_use" -t "$image_tag" "$context_dir"

arch_check=$(docker image inspect "$image_tag" --format '{{.Os}}/{{.Architecture}}')
[[ "$arch_check" == "linux/amd64" ]] || {
    printf 'Unexpected built image platform: %s (expected linux/amd64)\n' "$arch_check" >&2
    exit 1
}
image_id=$(docker image inspect "$image_tag" --format '{{.Id}}')
printf '[sidecar-stage] Build succeeded: %s (%s)\n' "$image_tag" "$image_id"
