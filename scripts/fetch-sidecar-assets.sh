#!/usr/bin/env bash
set -euo pipefail
umask 022

usage() {
    cat <<'EOF'
Fetch and SHA-256 verify all 7 runtime artifacts required to build apple-device-sidecar:local
from public official upstream sources (OpenBubbles GitHub Release, PyPI Unicorn 2.1.4, and
Apple Software Update CDN OSXUpd10.9.pkg).

Usage:
  bash scripts/fetch-sidecar-assets.sh [options]

Options:
  --dest DIR         Output vendor directory (default: <repo>/.local)
  --force            Re-download all files even if already present and valid
  --verify-only      Only verify existing files in --dest without downloading
  --skip-openbubbles Skip fetching OpenBubbles Linux library & frb_generated.dart
  --skip-sap         Skip fetching Apple SAP 4-file bundle
  --skip-unicorn     Skip fetching PyPI Unicorn 2.1.4 wheel library
  --go-mode MODE     How to run sap-helper/cmd/fetch-assets: auto|local|docker (default: auto)
  --go-image IMAGE   Docker Go image when --go-mode uses docker (default: golang:1.26-bookworm)
  -h, --help         Show this help

Environment overrides:
  OPENBUBBLES_RELEASE_URL  Override OpenBubbles Linux x86_64 tar URL
  OPENBUBBLES_DART_URL     Override OpenBubbles frb_generated.dart URL
  HTTP_PROXY / HTTPS_PROXY Standard proxy variables respected by curl and Go/Docker
EOF
}

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
project_dir=$(CDPATH= cd -- "$script_dir/.." && pwd)
sidecar_src_dir="$project_dir/sidecar/apple-device"

dest_dir="$project_dir/.local"
force_download=false
verify_only=false
skip_openbubbles=false
skip_sap=false
skip_unicorn=false
go_mode="auto"
go_image="${SIDECAR_FETCH_GO_IMAGE:-golang:1.26-bookworm}"

while (($# > 0)); do
    case "$1" in
        --dest)
            (($# >= 2)) || { printf 'Missing value for --dest\n' >&2; exit 1; }
            dest_dir="$2"
            shift 2
            ;;
        --dest=*)
            dest_dir="${1#--dest=}"
            shift
            ;;
        --force)
            force_download=true
            shift
            ;;
        --verify-only)
            verify_only=true
            shift
            ;;
        --skip-openbubbles)
            skip_openbubbles=true
            shift
            ;;
        --skip-sap)
            skip_sap=true
            shift
            ;;
        --skip-unicorn)
            skip_unicorn=true
            shift
            ;;
        --go-mode)
            (($# >= 2)) || { printf 'Missing value for --go-mode\n' >&2; exit 1; }
            go_mode="$2"
            shift 2
            ;;
        --go-mode=*)
            go_mode="${1#--go-mode=}"
            shift
            ;;
        --go-image)
            (($# >= 2)) || { printf 'Missing value for --go-image\n' >&2; exit 1; }
            go_image="$2"
            shift 2
            ;;
        --go-image=*)
            go_image="${1#--go-image=}"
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

case "$go_mode" in
    auto|local|docker) ;;
    *)
        printf 'Invalid --go-mode: %s (expected auto, local, or docker)\n' "$go_mode" >&2
        exit 1
        ;;
esac

for tool in curl tar sha256sum awk stat mktemp install; do
    command -v "$tool" >/dev/null 2>&1 || {
        printf 'Required tool not found: %s\n' "$tool" >&2
        exit 1
    }
done

OPENBUBBLES_TAG="v1.15.0+205"
OPENBUBBLES_COMMIT="852c9910f456492f7f840ac4ff2a8bad7a1ee8c8"
OPENBUBBLES_RELEASE_URL="${OPENBUBBLES_RELEASE_URL:-https://github.com/OpenBubbles/openbubbles-app/releases/download/v1.15.0%2B205/bluebubbles-linux-x86_64.tar}"
OPENBUBBLES_DART_URL="${OPENBUBBLES_DART_URL:-https://raw.githubusercontent.com/OpenBubbles/openbubbles-app/v1.15.0%2B205/lib/src/rust/frb_generated.dart}"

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

ORDERED_FILES=(
    "openbubbles-linux/frb_generated.dart"
    "openbubbles-linux/librust_lib_bluebubbles.so"
    "sap-linux/ipatool/sap/apple-assets-v2/CommerceCore"
    "sap-linux/ipatool/sap/apple-assets-v2/CommerceKit"
    "sap-linux/ipatool/sap/apple-assets-v2/CoreFP"
    "sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs"
    "sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2"
)

mkdir -p "$dest_dir"
dest_dir=$(CDPATH= cd -- "$dest_dir" && pwd)

file_valid() {
    local rel="$1"
    local path="$2"
    [[ -f "$path" && ! -L "$path" ]] || return 1
    local got_bytes got_sha
    got_bytes=$(stat -c '%s' "$path")
    [[ "$got_bytes" == "${EXPECTED_BYTES[$rel]}" ]] || return 1
    got_sha=$(sha256sum "$path" | awk '{print $1}')
    [[ "$got_sha" == "${EXPECTED_SHA256[$rel]}" ]] || return 1
    return 0
}

try_reuse_local() {
    local rel="$1"
    local mode="$2"
    local target="$dest_dir/$rel"
    [[ "$force_download" == true ]] && return 1
    if file_valid "$rel" "$target"; then
        return 0
    fi
    local candidates=()
    case "$rel" in
        openbubbles-linux/librust_lib_bluebubbles.so)
            candidates=(
                "/opt/icloud-mail-vendor/sidecar/$rel"
                "$sidecar_src_dir/librust_lib_bluebubbles.so"
            )
            ;;
        sap-linux/*)
            local sub="${rel#sap-linux/}"
            candidates=(
                "/opt/icloud-mail-vendor/sidecar/$rel"
                "$sidecar_src_dir/sap-cache/$sub"
            )
            ;;
        *)
            candidates=(
                "/opt/icloud-mail-vendor/sidecar/$rel"
            )
            ;;
    esac
    local cand
    for cand in "${candidates[@]}"; do
        if file_valid "$rel" "$cand"; then
            mkdir -p "$(dirname -- "$target")"
            install -m "$mode" "$cand" "$target"
            printf '[sidecar-fetch] Reused verified local file: %s\n' "$rel"
            return 0
        fi
    done
    return 1
}

work_tmp=$(mktemp -d "${TMPDIR:-/tmp}/icloud-mail-sidecar-fetch.XXXXXX")
chmod 0700 "$work_tmp"
cleanup() {
    if [[ -n "${work_tmp:-}" && -d "$work_tmp" ]]; then
        rm -rf -- "$work_tmp"
    fi
}
trap cleanup EXIT INT TERM

if [[ "$verify_only" != true ]]; then
    # 1. OpenBubbles Linux FFI library + frb_generated.dart
    if [[ "$skip_openbubbles" != true ]]; then
        rel_so="openbubbles-linux/librust_lib_bluebubbles.so"
        rel_dart="openbubbles-linux/frb_generated.dart"
        mkdir -p "$dest_dir/openbubbles-linux"

        if ! try_reuse_local "$rel_so" 0755; then
            printf '[sidecar-fetch] Downloading OpenBubbles %s Linux x86_64 archive...\n' "$OPENBUBBLES_TAG"
            ob_archive="$work_tmp/openbubbles-linux.tar.gz"
            ob_extract="$work_tmp/openbubbles"
            mkdir -p "$ob_extract"
            curl -fL --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 \
                --connect-timeout 20 --max-time 600 --max-filesize 524288000 \
                "$OPENBUBBLES_RELEASE_URL" -o "$ob_archive"
            [[ -s "$ob_archive" && ! -L "$ob_archive" ]] || {
                printf 'Downloaded OpenBubbles archive is missing or empty: %s\n' "$OPENBUBBLES_RELEASE_URL" >&2
                exit 1
            }
            # Inspect archive TOC before extraction: reject traversal/absolute paths and select only a regular file member.
            ob_member=""
            ob_match_count=0
            while IFS= read -r entry_line; do
                entry_mode="${entry_line%% *}"
                entry_rest="$(printf '%s\n' "$entry_line" | awk '{for (i=6; i<=NF; i++) printf "%s%s", $i, (i<NF ? " " : ""); print ""}')"
                entry_path="${entry_rest%% -> *}"
                case "$entry_path" in
                    /*|..|../*|*/..|*/../*)
                        printf 'Refusing archive with unsafe member path: %s\n' "$entry_path" >&2
                        exit 1
                        ;;
                esac
                if [[ "$entry_rest" == *" -> "* ]]; then
                    link_target="${entry_rest#* -> }"
                    case "$link_target" in
                        /*|..|../*|*/..|*/../*)
                            printf 'Refusing archive with unsafe link target: %s\n' "$entry_rest" >&2
                            exit 1
                            ;;
                    esac
                fi
                if [[ "$(basename -- "$entry_path")" == "librust_lib_bluebubbles.so" ]]; then
                    if [[ "${entry_mode:0:1}" != "-" ]]; then
                        printf 'Refusing non-regular archive member for librust_lib_bluebubbles.so: %s\n' "$entry_line" >&2
                        exit 1
                    fi
                    ob_member="$entry_path"
                    ob_match_count=$((ob_match_count + 1))
                fi
            done < <(tar -tvf "$ob_archive")
            [[ "$ob_match_count" -eq 1 && -n "$ob_member" ]] || {
                printf 'Expected exactly one regular librust_lib_bluebubbles.so in archive (found %d): %s\n' \
                    "$ob_match_count" "$OPENBUBBLES_RELEASE_URL" >&2
                exit 1
            }
            tar -xf "$ob_archive" -C "$ob_extract" --no-same-owner --no-same-permissions -- "$ob_member"
            rm -f "$ob_archive"
            found_so="$ob_extract/$ob_member"
            [[ -f "$found_so" && ! -L "$found_so" ]] || {
                printf 'Failed to locate extracted regular librust_lib_bluebubbles.so: %s\n' "$ob_member" >&2
                exit 1
            }
            if ! file_valid "$rel_so" "$found_so"; then
                printf 'Downloaded %s failed size/SHA-256 verification (got %s)\n' \
                    "$rel_so" "$(sha256sum "$found_so" | awk '{print $1}')" >&2
                exit 1
            fi
            install -m 0755 "$found_so" "$dest_dir/$rel_so"
            printf '[sidecar-fetch] Verified %s OK\n' "$rel_so"
        fi

        if ! try_reuse_local "$rel_dart" 0644; then
            printf '[sidecar-fetch] Downloading OpenBubbles %s frb_generated.dart...\n' "$OPENBUBBLES_TAG"
            tmp_dart="$work_tmp/frb_generated.dart"
            curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 \
                --connect-timeout 20 --max-time 120 --max-filesize 10485760 \
                "$OPENBUBBLES_DART_URL" -o "$tmp_dart"
            if ! file_valid "$rel_dart" "$tmp_dart"; then
                printf 'Downloaded %s failed size/SHA-256 verification (got %s)\n' \
                    "$rel_dart" "$(sha256sum "$tmp_dart" | awk '{print $1}')" >&2
                exit 1
            fi
            install -m 0644 "$tmp_dart" "$dest_dir/$rel_dart"
            printf '[sidecar-fetch] Verified %s OK\n' "$rel_dart"
        fi
    fi

    # 2. Apple SAP 4-file bundle & Unicorn 2.1.4 via sap-helper/cmd/fetch-assets
    need_apple=false
    need_unicorn=false
    if [[ "$skip_sap" != true ]]; then
        for rel in \
            "sap-linux/ipatool/sap/apple-assets-v2/CommerceCore" \
            "sap-linux/ipatool/sap/apple-assets-v2/CommerceKit" \
            "sap-linux/ipatool/sap/apple-assets-v2/CoreFP" \
            "sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs"; do
            if ! try_reuse_local "$rel" 0644; then
                need_apple=true
            fi
        done
    fi
    if [[ "$skip_unicorn" != true ]]; then
        rel_uc="sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2"
        if ! try_reuse_local "$rel_uc" 0755; then
            need_unicorn=true
        fi
    fi

    if [[ "$need_apple" == true || "$need_unicorn" == true ]]; then
        mkdir -p "$dest_dir/sap-linux"
        fetch_flags=(--cache-dir "$dest_dir/sap-linux")
        [[ "$need_apple" != true ]] && fetch_flags+=(--skip-apple)
        [[ "$need_unicorn" != true ]] && fetch_flags+=(--skip-unicorn)

        find_local_go() {
            local cand
            for cand in "${GO_BIN:-}" "$(command -v go 2>/dev/null || true)" /opt/go-1.26/bin/go /usr/local/go/bin/go /usr/local/btgo/bin/go; do
                [[ -n "$cand" && -x "$cand" ]] || continue
                local ver major minor
                ver=$("$cand" env GOVERSION 2>/dev/null || true)
                if [[ "$ver" =~ ^go([0-9]+)\.([0-9]+) ]]; then
                    major="${BASH_REMATCH[1]}"
                    minor="${BASH_REMATCH[2]}"
                    if (( major > 1 || (major == 1 && minor >= 26) )); then
                        printf '%s\n' "$cand"
                        return 0
                    fi
                fi
            done
            return 1
        }

        local_go=""
        if [[ "$go_mode" == "local" || "$go_mode" == "auto" ]]; then
            local_go=$(find_local_go || true)
        fi

        if [[ -n "$local_go" && "$go_mode" != "docker" ]]; then
            printf '[sidecar-fetch] Running sap-helper/cmd/fetch-assets via local Go (%s)...\n' "$local_go"
            (
                cd "$sidecar_src_dir/sap-helper"
                "$local_go" run ./cmd/fetch-assets "${fetch_flags[@]}" >/dev/null
            )
        else
            if [[ "$go_mode" == "local" ]]; then
                printf 'Go >= 1.26 is required for --go-mode=local (not found).\n' >&2
                exit 1
            fi
            command -v docker >/dev/null 2>&1 || {
                printf 'Neither Go >= 1.26 nor docker is available to run sap-helper/cmd/fetch-assets.\n' >&2
                exit 1
            }
            printf '[sidecar-fetch] Running sap-helper/cmd/fetch-assets via Docker (%s)...\n' "$go_image"
            docker_flags=(--cache-dir /out/sap-linux)
            [[ "$need_apple" != true ]] && docker_flags+=(--skip-apple)
            [[ "$need_unicorn" != true ]] && docker_flags+=(--skip-unicorn)
            docker_env_args=()
            for env_k in HTTP_PROXY HTTPS_PROXY NO_PROXY http_proxy https_proxy no_proxy GOPROXY; do
                if [[ -n "${!env_k:-}" ]]; then
                    docker_env_args+=(-e "$env_k=${!env_k}")
                fi
            done
            docker run --rm \
                --platform=linux/amd64 \
                "${docker_env_args[@]}" \
                -v "$sidecar_src_dir/sap-helper:/src:ro" \
                -v "$dest_dir/sap-linux:/out/sap-linux" \
                -w /src \
                "$go_image" \
                go run ./cmd/fetch-assets "${docker_flags[@]}" >/dev/null
        fi

        chmod -R u+rwX,go+rX "$dest_dir/sap-linux"
        find "$dest_dir/sap-linux" -type d -exec chmod 0755 {} +
        find "$dest_dir/sap-linux" -type f -exec chmod 0644 {} +
        find "$dest_dir/sap-linux" -name 'libunicorn.so*' -exec chmod 0755 {} +
    fi
fi

# Final strict verification across all active artifacts
verified_files=()
total_bytes=0
for rel in "${ORDERED_FILES[@]}"; do
    if [[ "$skip_openbubbles" == true && "$rel" == openbubbles-linux/* ]]; then
        continue
    fi
    if [[ "$skip_sap" == true && "$rel" == sap-linux/ipatool/sap/* ]]; then
        continue
    fi
    if [[ "$skip_unicorn" == true && "$rel" == sap-linux/ipatool/unicorn/* ]]; then
        continue
    fi
    full="$dest_dir/$rel"
    if ! file_valid "$rel" "$full"; then
        printf 'Verification failed for %s\n' "$full" >&2
        exit 1
    fi
    verified_files+=("$rel")
    total_bytes=$((total_bytes + EXPECTED_BYTES[$rel]))
done

# Write SHA256SUMS, MANIFEST.json, and THIRD_PARTY_NOTICES.md when all 7 standard files are present
if [[ "${#verified_files[@]}" -eq "${#ORDERED_FILES[@]}" ]]; then
    (
        cd "$dest_dir"
        : > SHA256SUMS.tmp
        for rel in "${ORDERED_FILES[@]}"; do
            printf '%s  %s\n' "${EXPECTED_SHA256[$rel]}" "$rel" >> SHA256SUMS.tmp
        done
        mv -f SHA256SUMS.tmp SHA256SUMS
        chmod 0644 SHA256SUMS
    )

    install -m 0644 "$sidecar_src_dir/THIRD_PARTY_NOTICES.md" "$dest_dir/THIRD_PARTY_NOTICES.md"

    cat > "$dest_dir/MANIFEST.json.tmp" <<EOF
{
  "schema_version": 1,
  "generated_by": "scripts/fetch-sidecar-assets.sh",
  "platform": "linux/amd64",
  "total_bytes": ${total_bytes},
  "sources": {
    "openbubbles": {
      "repository": "https://github.com/OpenBubbles/openbubbles-app",
      "tag": "${OPENBUBBLES_TAG}",
      "commit": "${OPENBUBBLES_COMMIT}",
      "frb_content_hash": -208244658,
      "archive_url": "${OPENBUBBLES_RELEASE_URL}",
      "dart_url": "${OPENBUBBLES_DART_URL}"
    },
    "unicorn": {
      "version": "2.1.4",
      "license": "GPL-2.0",
      "source_url": "https://github.com/unicorn-engine/unicorn/archive/refs/tags/2.1.4.tar.gz",
      "wheel_url": "https://files.pythonhosted.org/packages/e7/df/ded5e3684c2d7600b30cc8a7530277b8cb36644a1a9d34cade7ebb45604c/unicorn-2.1.4-cp37-abi3-manylinux_2_17_x86_64.manylinux2014_x86_64.whl"
    },
    "apple_sap": {
      "source": "Apple Software Update CDN (OSXUpd10.9.pkg via sap-helper/internal/sap/assets)",
      "redistributable": false
    }
  },
  "files": [
    {"path": "openbubbles-linux/frb_generated.dart", "bytes": 1114023, "sha256": "a5f342f48583dc45e606a25e58813a30fd7ac1d2f7f05df451948d3c8c7da6ad"},
    {"path": "openbubbles-linux/librust_lib_bluebubbles.so", "bytes": 43342920, "sha256": "ce260415598b78c0810ae6b917145fbca804f6f19385ca9d34d55921d38210cf"},
    {"path": "sap-linux/ipatool/sap/apple-assets-v2/CommerceCore", "bytes": 207744, "sha256": "c5401e57402230f3c876409d295319ddf1e61287bc882683c5d61277be7bc1f2"},
    {"path": "sap-linux/ipatool/sap/apple-assets-v2/CommerceKit", "bytes": 3271840, "sha256": "b84ff12c21987856c0a17b78f1ad82b73195a6dec5f3b208a17d245555a2c8a2"},
    {"path": "sap-linux/ipatool/sap/apple-assets-v2/CoreFP", "bytes": 29014912, "sha256": "f19141336be4198d0f8991bb00017c915efc7aeaece36c345f7faa1237ea6074"},
    {"path": "sap-linux/ipatool/sap/apple-assets-v2/CoreFP.icxs", "bytes": 5288352, "sha256": "473e78af86979f5bd4f6269561caf770b3d16c098d918846eeac8cdd2fe6566a"},
    {"path": "sap-linux/ipatool/unicorn/2.1.4/ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c/libunicorn.so.2", "bytes": 24507432, "sha256": "ddb196ec82b52e502c18e4a34478bf7b9f61c83c2ebaa95c74d8ded45a95da9c"}
  ]
}
EOF
    mv -f "$dest_dir/MANIFEST.json.tmp" "$dest_dir/MANIFEST.json"
    chmod 0644 "$dest_dir/MANIFEST.json"
fi

printf '[sidecar-fetch] Verified %d file(s) (%d bytes) in %s: OK\n' "${#verified_files[@]}" "$total_bytes" "$dest_dir"
