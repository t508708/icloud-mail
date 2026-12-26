#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
    cat <<'EOF'
Usage:
  bash scripts/stage-and-build-sidecar.sh [options]
  bash scripts/stage-and-build-sidecar.sh --verify-only [options]
  bash scripts/stage-and-build-sidecar.sh [--fetch] --build [options]

Options:
  --fetch                       Auto-fetch missing public upstream artifacts via scripts/fetch-sidecar-assets.sh
  --verify-only                 Verify artifacts and staging layout without building a Docker image
  --build                       Stage and build the local apple-device-sidecar Docker image (default if omitted)
  --tag IMAGE:TAG               Output Docker image tag (default: apple-device-sidecar:local)
  --from-base-image BASE_IMAGE  Overlay sidecar source & assets onto an existing local base image
                                (both full and --from-base-image builds compile pure-Go nac-signer
                                offline with GOPROXY=off GOSUMDB=off CGO_ENABLED=0)
  --custom-openbubbles-so PATH  Use a source-built librust_lib_bluebubbles.so (sets SIDECAR_LIBRARY_SHA256)
  --custom-unicorn-so PATH      Use a source-built libunicorn.so.2 (sets SIDECAR_UNICORN_LIBRARY_PATH)
  --network=none|--offline      Pass --network=none to docker build
  -h, --help                    Show this help

Environment overrides:
  SIDECAR_VENDOR_DIR   Vendor root override (auto-detects /opt/icloud-mail-vendor/sidecar, then <repo>/.local)
  SIDECAR_NAC_MODE     Default NAC engine baked into image: pure (default), native, or auto
  PROJECT_HEAVY_LOCK   Heavy task flock file (default: <repo>/.local/project-heavy.lock)
  SIDECAR_MIN_MEM_KIB  Minimum MemAvailable in KiB for --build (default: 2097152 = 2 GiB)
  SIDECAR_MAX_LOAD1    Maximum 1-min loadavg for --build (default: 8)
EOF
}

mode=""
do_fetch=false
image_tag="apple-device-sidecar:local"
base_image_override=""
docker_network_flag=""
custom_openbubbles_so=""
custom_unicorn_so=""

while (($# > 0)); do
    case "$1" in
        --fetch)
            do_fetch=true
            shift
            ;;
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
        --custom-openbubbles-so)
            (($# >= 2)) || { printf 'Missing value for --custom-openbubbles-so.\n' >&2; exit 1; }
            custom_openbubbles_so="$2"
            shift 2
            ;;
        --custom-openbubbles-so=*)
            custom_openbubbles_so="${1#--custom-openbubbles-so=}"
            shift
            ;;
        --custom-unicorn-so)
            (($# >= 2)) || { printf 'Missing value for --custom-unicorn-so.\n' >&2; exit 1; }
            custom_unicorn_so="$2"
            shift 2
            ;;
        --custom-unicorn-so=*)
            custom_unicorn_so="${1#--custom-unicorn-so=}"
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
    mode="build"
fi

if [[ -z "$image_tag" || ! "$image_tag" =~ ^[a-zA-Z0-9._/-]+(:[a-zA-Z0-9._-]+)?$ ]]; then
    printf 'Invalid image tag: %s\n' "$image_tag" >&2
    exit 1
fi

nac_mode="${SIDECAR_NAC_MODE:-pure}"
case "$nac_mode" in
    pure|native|auto)
        ;;
    *)
        printf 'Invalid SIDECAR_NAC_MODE value: %s (allowed: pure, native, auto)\n' "$nac_mode" >&2
        exit 1
        ;;
esac

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
sidecar_src_dir="$project_dir/sidecar/apple-device"
[[ -d "$sidecar_src_dir" && -f "$sidecar_src_dir/Dockerfile" ]] || {
    printf 'Sidecar source directory missing: %s\n' "$sidecar_src_dir" >&2
    exit 1
}

required_tools=(sha256sum tar awk find stat mktemp install)
if [[ "$mode" == "build" ]]; then
    required_tools+=(docker flock)
fi
for tool in "${required_tools[@]}"; do
    command -v "$tool" >/dev/null 2>&1 || {
        printf 'Required tool not found: %s\n' "$tool" >&2
        exit 1
    }
done

custom_openbubbles_sha=""
if [[ -n "$custom_openbubbles_so" ]]; then
    [[ -f "$custom_openbubbles_so" && ! -L "$custom_openbubbles_so" ]] || {
        printf 'Custom OpenBubbles library must be an existing regular file (not symlink): %s\n' "$custom_openbubbles_so" >&2
        exit 1
    }
    custom_openbubbles_so=$(CDPATH= cd -- "$(dirname -- "$custom_openbubbles_so")" && printf '%s/%s\n' "$(pwd)" "$(basename -- "$custom_openbubbles_so")")
    custom_openbubbles_sha=$(sha256sum "$custom_openbubbles_so" | awk '{print $1}')
    printf '[sidecar-stage] Using custom OpenBubbles library: %s (sha256=%s)\n' "$custom_openbubbles_so" "$custom_openbubbles_sha"
fi

custom_unicorn_sha=""
if [[ -n "$custom_unicorn_so" ]]; then
    [[ -f "$custom_unicorn_so" && ! -L "$custom_unicorn_so" ]] || {
        printf 'Custom Unicorn library must be an existing regular file (not symlink): %s\n' "$custom_unicorn_so" >&2
        exit 1
    }
    custom_unicorn_so=$(CDPATH= cd -- "$(dirname -- "$custom_unicorn_so")" && printf '%s/%s\n' "$(pwd)" "$(basename -- "$custom_unicorn_so")")
    custom_unicorn_sha=$(sha256sum "$custom_unicorn_so" | awk '{print $1}')
    printf '[sidecar-stage] Using custom Unicorn library: %s (sha256=%s)\n' "$custom_unicorn_so" "$custom_unicorn_sha"
fi

default_vendor_dir="/opt/icloud-mail-vendor/sidecar"
used_fallback_vendor=false

if [[ "$do_fetch" == true ]]; then
    fetch_dest=""
    if [[ -n "${SIDECAR_VENDOR_DIR:-}" ]]; then
        fetch_dest="$SIDECAR_VENDOR_DIR"
    elif [[ -d "$default_vendor_dir" && -w "$default_vendor_dir" ]]; then
        fetch_dest="$default_vendor_dir"
    else
        fetch_dest="$project_dir/.local"
    fi
    fetch_cmd=(bash "$project_dir/scripts/fetch-sidecar-assets.sh" --dest "$fetch_dest")
    [[ -n "$custom_openbubbles_so" ]] && fetch_cmd+=(--skip-openbubbles)
    [[ -n "$custom_unicorn_so" ]] && fetch_cmd+=(--skip-unicorn)
    "${fetch_cmd[@]}"
    vendor_dir="$fetch_dest"
    if [[ "$vendor_dir" == "$project_dir/.local" ]]; then
        used_fallback_vendor=true
    fi
elif [[ -n "${SIDECAR_VENDOR_DIR:-}" ]]; then
    [[ -d "$SIDECAR_VENDOR_DIR" ]] || {
        printf 'Sidecar vendor directory not found: %s\n' "$SIDECAR_VENDOR_DIR" >&2
        exit 1
    }
    vendor_dir="$SIDECAR_VENDOR_DIR"
elif [[ -d "$default_vendor_dir" ]]; then
    vendor_dir="$default_vendor_dir"
elif [[ -d "$project_dir/.local/sap-linux" && ( -d "$project_dir/.local/openbubbles-linux" || -n "$custom_openbubbles_so" ) ]]; then
    vendor_dir="$project_dir/.local"
    used_fallback_vendor=true
else
    printf 'Sidecar vendor directory not found (%s or %s/.local).\n' "$default_vendor_dir" "$project_dir" >&2
    printf 'Run `bash scripts/stage-and-build-sidecar.sh --fetch --build` to download and verify official upstream artifacts automatically,\n' >&2
    printf 'or see sidecar/apple-device/build-upstream/README.md to build native libraries from open-source upstream code.\n' >&2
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

has_custom_override=false
if [[ -n "$custom_openbubbles_so" || -n "$custom_unicorn_so" ]]; then
    has_custom_override=true
fi

if [[ "$used_fallback_vendor" != true && "$has_custom_override" != true ]]; then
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
elif [[ -f "$vendor_dir/SHA256SUMS" && "$has_custom_override" != true ]]; then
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

verified_count=0
verified_bytes=0
for rel in "${ORDERED_VENDOR_FILES[@]}"; do
    if [[ -n "$custom_openbubbles_so" && "$rel" == openbubbles-linux/* ]]; then
        continue
    fi
    if [[ -n "$custom_unicorn_so" && "$rel" == sap-linux/ipatool/unicorn/* ]]; then
        continue
    fi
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
    verified_count=$((verified_count + 1))
    verified_bytes=$((verified_bytes + actual_size))
done
printf '[sidecar-stage] Contract verification (%d files, %d bytes): OK\n' "$verified_count" "$verified_bytes"

notices_src="$vendor_dir/THIRD_PARTY_NOTICES.md"
if [[ ! -f "$notices_src" ]]; then
    notices_src="$sidecar_src_dir/THIRD_PARTY_NOTICES.md"
fi
[[ -f "$notices_src" ]] || {
    printf 'THIRD_PARTY_NOTICES.md missing in both %s and %s\n' "$vendor_dir" "$sidecar_src_dir" >&2
    exit 1
}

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

# Copy clean source files from sidecar/apple-device using an allowlist without mutating working tree
copy_sidecar_source_allowlist() {
    local rel src dst
    if command -v git >/dev/null 2>&1 && git -C "$sidecar_src_dir" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        while IFS= read -r -d '' rel; do
            case "$rel" in
                build-upstream/*|vendor/*|sap-cache/*|nac-cache/*|*/nac-cache/*|.local/*|*/.local/*|Dockerfile|Dockerfile.*) continue ;;
                .env|.env.*|*/.env|*/.env.*|access.json|*/access.json|hardware_pool.json|*/hardware_pool.json|IMDAppleServices|*/IMDAppleServices) continue ;;
                *.key|*.pem|*.crt|*.p12|*.pfx|*.oabs|*.so|*.so.*|*.pyc) continue ;;
            esac
            src="$sidecar_src_dir/$rel"
            [[ -f "$src" && ! -L "$src" ]] || continue
            dst="$context_dir/$rel"
            mkdir -p "$(dirname -- "$dst")"
            cp -p "$src" "$dst"
        done < <(git -C "$sidecar_src_dir" ls-files -z -- .)
    else
        # Fallback allowlist when building from a non-git source archive.
        for rel in common_proc.py bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py fence.c requirements.txt .dockerignore THIRD_PARTY_NOTICES.md; do
            src="$sidecar_src_dir/$rel"
            if [[ -f "$src" && ! -L "$src" ]]; then
                cp -p "$src" "$context_dir/$rel"
            fi
        done
        while IFS= read -r -d '' src; do
            rel="${src#"$sidecar_src_dir/"}"
            case "$rel" in
                *.py) ;;
                *) continue ;;
            esac
            [[ -f "$src" && ! -L "$src" ]] || continue
            cp -p "$src" "$context_dir/$rel"
        done < <(find "$sidecar_src_dir" -maxdepth 1 -type f -name '*.py' -print0)
        if [[ -d "$sidecar_src_dir/sap-helper" ]]; then
            while IFS= read -r -d '' src; do
                rel="${src#"$sidecar_src_dir/"}"
                case "$rel" in
                    sap-helper/.gocache/*|*/.gocache/*) continue ;;
                    *.go|sap-helper/go.mod|sap-helper/go.sum) ;;
                    *) continue ;;
                esac
                [[ -f "$src" && ! -L "$src" ]] || continue
                dst="$context_dir/$rel"
                mkdir -p "$(dirname -- "$dst")"
                cp -p "$src" "$dst"
            done < <(find "$sidecar_src_dir/sap-helper" -type f -print0)
        fi
    fi
}
copy_sidecar_source_allowlist

# Keep Dockerfile outside build context so .dockerignore (which lists Dockerfile*) never hides it
cp -p "$sidecar_src_dir/Dockerfile" "$staging_dir/Dockerfile"

# Assemble offline binary & SAP/Unicorn XDG_CACHE_HOME hierarchy into build context using verified allowlist only
if [[ -n "$custom_openbubbles_so" ]]; then
    install -m 0755 "$custom_openbubbles_so" "$context_dir/librust_lib_bluebubbles.so"
else
    install -m 0755 "$vendor_dir/openbubbles-linux/librust_lib_bluebubbles.so" "$context_dir/librust_lib_bluebubbles.so"
fi

mkdir -p "$context_dir/sap-cache"
for rel in "${ORDERED_VENDOR_FILES[@]}"; do
    [[ "$rel" == sap-linux/* ]] || continue
    if [[ -n "$custom_unicorn_so" && "$rel" == sap-linux/ipatool/unicorn/* ]]; then
        continue
    fi
    sub="${rel#sap-linux/}"
    dst="$context_dir/sap-cache/$sub"
    mkdir -p "$(dirname -- "$dst")"
    mode=0644
    if [[ "$(basename -- "$dst")" == libunicorn.so* ]]; then
        mode=0755
    fi
    install -m "$mode" "$vendor_dir/$rel" "$dst"
done
if [[ -n "$custom_unicorn_so" ]]; then
    mkdir -p "$context_dir/sap-cache/custom"
    install -m 0755 "$custom_unicorn_so" "$context_dir/sap-cache/custom/libunicorn.so.2"
fi

chmod -R u+rwX,go+rX "$context_dir/sap-cache"
find "$context_dir/sap-cache" -type d -exec chmod 0755 {} +
find "$context_dir/sap-cache" -type f -exec chmod 0644 {} +
find "$context_dir/sap-cache" -name 'libunicorn.so*' -exec chmod 0755 {} +
install -m 0644 "$notices_src" "$context_dir/THIRD_PARTY_NOTICES.md"

# Reject symlinks or sensitive/secret files in the staged build context before docker build.
bad_staged=$(find "$context_dir" \( -type l -o -name '.env' -o -name '.env.*' -o -name '*.key' -o -name '*.pem' -o -name '*.p12' -o -name '*.pfx' -o -name 'access.json' -o -name 'hardware_pool.json' -o -name '*.oabs' \) -print -quit)
if [[ -n "$bad_staged" ]]; then
    printf 'Refusing to stage disallowed file or symlink in build context: %s\n' "$bad_staged" >&2
    exit 1
fi

# Verify staged layout matches Dockerfile & sap-helper runtime expectations
expected_staged_ob_sha="${custom_openbubbles_sha:-ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf}"
staged_checks=(
    "librust_lib_bluebubbles.so:${expected_staged_ob_sha}"
    "sap-cache/ipatool/sap/apple-assets-v2/CommerceKit:b84ff12c21987856c0a17b78f1ad82b73195a6dec5f3b208a17d245555a2c8a2"
    "sap-cache/ipatool/sap/apple-assets-v2/CommerceCore:c5401e57402230f3c876409d295319ddf1e61287bc882683c5d61277be7bc1f2"
    "sap-cache/ipatool/sap/apple-assets-v2/CoreFP:f19141336be4198d0f8991bb00017c915efc7aeaece36c345f7faa1237ea6074"
    "sap-cache/ipatool/sap/apple-assets-v2/CoreFP.icxs:473e78af86979f5bd4f6269561caf770b3d16c098d918846eeac8cdd2fe6566a"
)
if [[ -n "$custom_unicorn_so" ]]; then
    staged_checks+=("sap-cache/custom/libunicorn.so.2:${custom_unicorn_sha}")
else
    staged_checks+=("sap-cache/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2:ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c")
fi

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

for src_py in common_proc.py bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py fence.c sap-helper/main.go sap-helper/go.mod sap-helper/cmd/nac-signer/main.go; do
    [[ -f "$context_dir/$src_py" ]] || {
        printf 'Staged source missing: %s\n' "$src_py" >&2
        exit 1
    }
done
nacpure_go=$(find "$context_dir/sap-helper/internal/nacpure" -maxdepth 2 -type f -name '*.go' -print -quit 2>/dev/null || true)
[[ -d "$context_dir/sap-helper/internal/nacpure" && -n "$nacpure_go" ]] || {
    printf 'Staged pure-Go NAC source missing: sap-helper/internal/nacpure/\n' >&2
    exit 1
}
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
    export PATH="/opt/go-1.26/bin:/usr/local/btgo/bin:/usr/local/go/bin:$PATH"
    command -v go >/dev/null 2>&1 || {
        printf 'go toolchain is required for --from-base-image sap-signer rebuild\n' >&2
        exit 1
    }
    # Pure-offline Go builds (GOPROXY=off GOSUMDB=off CGO_ENABLED=0) for sap-signer and pure-Go nac-signer
    (
        cd "$context_dir/sap-helper"
        GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
            go build -trimpath -ldflags="-s -w" -o "$context_dir/sap-signer" .
        GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
            go build -trimpath -ldflags="-s -w" -o "$context_dir/nac-signer" ./cmd/nac-signer
    ) || {
        printf 'Offline sap-signer/nac-signer build failed; refusing silent fallback to stale binary\n' >&2
        exit 1
    }
    chmod 0755 "$context_dir/sap-signer" "$context_dir/nac-signer"
    # Allow staged overlay binaries inside the temporary build context despite source .dockerignore
    if [[ -f "$context_dir/.dockerignore" ]]; then
        printf '\n!/sap-signer\n!/nac-signer\n!/librust_lib_bluebubbles.so\n' >> "$context_dir/.dockerignore"
    fi
    find "$context_dir/sap-cache" -type d -exec chmod 0755 {} +
    find "$context_dir/sap-cache" -type f -exec chmod 0644 {} +
    find "$context_dir/sap-cache" -name 'libunicorn.so*' -exec chmod 0755 {} +
    install -m 0644 "$notices_src" "$context_dir/THIRD_PARTY_NOTICES.md"
    dockerfile_to_use="$staging_dir/Dockerfile.overlay"
    {
        printf 'FROM %s\n' "$base_image_override"
        printf 'USER root\n'
        printf 'WORKDIR /app\n'
        printf 'COPY --chmod=0755 sap-signer /app/sap-signer\n'
        printf 'COPY --chmod=0755 nac-signer /app/nac-signer\n'
        printf 'COPY --chown=sidecar:sidecar --chmod=0644 common_proc.py bridge.py worker_provision.py worker_adi.py store_http.py store_sap.py server.py /app/\n'
        printf 'COPY --chmod=0755 librust_lib_bluebubbles.so /app/librust_lib_bluebubbles.so\n'
        printf 'RUN rm -rf /app/sap-cache && mkdir -p /app/sap-cache\n'
        printf 'COPY --chown=sidecar:sidecar sap-cache/ /app/sap-cache/\n'
        if [[ -f "$context_dir/THIRD_PARTY_NOTICES.md" ]]; then
            printf 'RUN mkdir -p /usr/share/licenses/icloud-mail/sidecar\n'
            printf 'COPY --chmod=0644 THIRD_PARTY_NOTICES.md /usr/share/licenses/icloud-mail/sidecar/THIRD_PARTY_NOTICES.md\n'
        fi
        printf 'ENV SIDECAR_SAP_MAX_WORKERS=4 \\\n'
        printf '    SIDECAR_SAP_MAX_SIGNERS_PER_WORKER=8 \\\n'
        printf '    SIDECAR_NAC_HELPER_BIN=/app/nac-signer \\\n'
        printf '    SIDECAR_NAC_MODE=%s\n' "$nac_mode"
        if [[ -n "$custom_openbubbles_sha" ]]; then
            printf 'ENV SIDECAR_LIBRARY_SHA256=%s\n' "$custom_openbubbles_sha"
        fi
        if [[ -n "$custom_unicorn_so" ]]; then
            printf 'ENV SIDECAR_UNICORN_LIBRARY_PATH=/app/sap-cache/custom/libunicorn.so.2\n'
        fi
        printf 'USER sidecar\n'
    } > "$dockerfile_to_use"
fi

printf '[sidecar-stage] Building %s (MemAvailable=%s KiB, load1=%s, nac_mode=%s, network=%s)...\n' "$image_tag" "$available_kib" "$load_one" "$nac_mode" "${docker_network_flag:-default}"
build_args=(--pull=false)
if [[ -z "$base_image_override" ]]; then
    build_args+=(--build-arg "SIDECAR_NAC_MODE=$nac_mode")
fi
if [[ -n "$custom_openbubbles_sha" ]]; then
    build_args+=(--build-arg "SIDECAR_LIBRARY_SHA256=$custom_openbubbles_sha")
fi
if [[ -n "$custom_unicorn_so" ]]; then
    build_args+=(--build-arg "SIDECAR_UNICORN_LIBRARY_PATH=/app/sap-cache/custom/libunicorn.so.2")
fi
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
