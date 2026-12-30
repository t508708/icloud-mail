#!/usr/bin/env bash
set -euo pipefail

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$project_dir"

usage() {
    cat <<'EOF'
Usage:
  bash scripts/check-release-readiness.sh [--tag vX.Y.Z] [--metadata-only] [--verify-remote vX.Y.Z] [--repo owner/repo]

Options:
  --tag vX.Y.Z           Expected release tag (defaults to v$(cat VERSION)).
  --metadata-only        Check version/changelog metadata consistency only (skip git diff / gofmt checks).
  --verify-remote vX.Y.Z Verify remote GitHub Release is formal (prerelease=false, draft=false) and /releases/latest matches tag.
  --repo owner/repo      GitHub repository slug for --verify-remote (defaults to origin remote slug).
EOF
}

EXPECTED_TAG=""
METADATA_ONLY=false
VERIFY_REMOTE_TAG=""
GITHUB_REPO=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --tag)
            EXPECTED_TAG="${2:?missing value for --tag}"
            shift 2
            ;;
        --metadata-only)
            METADATA_ONLY=true
            shift
            ;;
        --verify-remote)
            VERIFY_REMOTE_TAG="${2:?missing value for --verify-remote}"
            shift 2
            ;;
        --repo)
            GITHUB_REPO="${2:?missing value for --repo}"
            shift 2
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

if [[ -n "$VERIFY_REMOTE_TAG" ]]; then
    if [[ -z "$GITHUB_REPO" ]]; then
        origin_url=$(git remote get-url origin 2>/dev/null || true)
        GITHUB_REPO=$(python3 - "$origin_url" <<'PY'
import re, sys
url = sys.argv[1].strip()
m = re.search(r"github\.com[:/]([^/]+/[^/.]+?)(?:\.git)?$", url)
print(m.group(1) if m else "")
PY
)
    fi
    [[ -n "$GITHUB_REPO" ]] || {
        printf 'Could not infer GitHub repo slug; pass --repo owner/repo.\n' >&2
        exit 1
    }

    python3 - "$GITHUB_REPO" "$VERIFY_REMOTE_TAG" "$project_dir" <<'PY'
import json
import os
import subprocess
import sys
import urllib.error
import urllib.request

repo, tag, cwd = sys.argv[1], sys.argv[2], sys.argv[3]

token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN") or ""
if not token:
    p = subprocess.run(
        ["git", "credential", "fill"],
        input="protocol=https\nhost=github.com\n\n",
        text=True,
        capture_output=True,
        cwd=cwd,
    )
    if p.returncode == 0:
        for line in p.stdout.splitlines():
            if line.startswith("password="):
                token = line.split("=", 1)[1].strip()
                break

headers = {
    "Accept": "application/vnd.github+json",
    "X-GitHub-Api-Version": "2022-11-28",
    "User-Agent": "icloud-mail-release-verifier",
}
if token:
    headers["Authorization"] = f"Bearer {token}"

def get(path):
    url = f"https://api.github.com/repos/{repo}{path}"
    req = urllib.request.Request(url, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            return resp.status, json.loads(resp.read().decode("utf-8"))
    except urllib.error.HTTPError as exc:
        return exc.code, exc.read().decode("utf-8", errors="replace")

code, rel = get(f"/releases/tags/{tag}")
if code != 200:
    raise SystemExit(f"[FAIL] Release for tag {tag} not found on {repo} (HTTP {code})")
if rel.get("draft") is not False or rel.get("prerelease") is not False:
    raise SystemExit(
        f"[FAIL] Release {tag} must be a formal release (draft=false, prerelease=false), "
        f"got draft={rel.get('draft')} prerelease={rel.get('prerelease')}"
    )
if not (rel.get("body") or "").strip():
    raise SystemExit(f"[FAIL] Release {tag} has empty release notes body")

lcode, latest = get("/releases/latest")
if lcode != 200:
    raise SystemExit(f"[FAIL] Failed to query /releases/latest on {repo} (HTTP {lcode})")
if latest.get("tag_name") != tag:
    raise SystemExit(
        f"[FAIL] /releases/latest is {latest.get('tag_name')}, expected {tag} "
        "(in-panel update check requires Latest release to match)"
    )

print(f"[PASS] Remote release verified: {repo} {tag} (formal Latest) -> {rel['html_url']}")
PY
    exit 0
fi

version_raw=$(tr -d '[:space:]' < VERSION)
if [[ -z "$EXPECTED_TAG" ]]; then
    EXPECTED_TAG="v${version_raw}"
fi
EXPECTED_VERSION="${EXPECTED_TAG#v}"

if [[ ! "$EXPECTED_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    printf '[FAIL] Invalid semver tag: %s\n' "$EXPECTED_TAG" >&2
    exit 1
fi

python3 - "$EXPECTED_TAG" "$EXPECTED_VERSION" <<'PY'
import json
import re
import sys

tag, version = sys.argv[1], sys.argv[2]
errors = []

def read(path):
    with open(path, encoding="utf-8") as fh:
        return fh.read()

# 1. VERSION
v_file = read("VERSION").strip()
if v_file != version:
    errors.append(f"VERSION is {v_file!r}, expected {version!r}")

# 2. compose.offline.yaml
offline = read("compose.offline.yaml")
for img in (f"icloud-api:{tag}", f"icloud-api-postgres:{tag}"):
    if img not in offline:
        errors.append(f"compose.offline.yaml missing image reference {img!r}")

# 3. docs/openapi.yaml
openapi = read("docs/openapi.yaml")
if not re.search(rf"^\s+version:\s+{re.escape(version)}\s*$", openapi, re.M):
    errors.append(f"docs/openapi.yaml info.version does not match {version!r}")

# 4. web/package.json & web/package-lock.json
pkg = json.loads(read("web/package.json"))
if pkg.get("version") != version:
    errors.append(f"web/package.json version is {pkg.get('version')!r}, expected {version!r}")

lock = json.loads(read("web/package-lock.json"))
if lock.get("version") != version:
    errors.append(f"web/package-lock.json top-level version is {lock.get('version')!r}, expected {version!r}")
root_pkg = (lock.get("packages") or {}).get("") or {}
if root_pkg.get("version") != version:
    errors.append(f"web/package-lock.json packages[''].version is {root_pkg.get('version')!r}, expected {version!r}")

# 5. README.md & README.en.md
escaped_badge = tag.replace("-", "--")
for readme_path in ("README.md", "README.en.md"):
    text = read(readme_path)
    if f"**{tag}**" not in text:
        errors.append(f"{readme_path} missing bold version label **{tag}**")
    if f"Release-{escaped_badge}-" not in text:
        errors.append(f"{readme_path} missing release badge Release-{escaped_badge}-")

# 6. CHANGELOG.md
changelog = read("CHANGELOG.md")
m = re.search(rf"^## {re.escape(tag)}\s+-\s+\d{{4}}-\d{{2}}-\d{{2}}\s*$", changelog, re.M)
if not m:
    errors.append(f"CHANGELOG.md missing heading '## {tag} - YYYY-MM-DD'")

if errors:
    for err in errors:
        print(f"[FAIL] {err}", file=sys.stderr)
    raise SystemExit(1)

print(f"[PASS] Release metadata verified across 8 files for {tag}")
PY

if [[ "$METADATA_ONLY" == true ]]; then
    exit 0
fi

# 7. Whitespace & formatting hygiene
git diff --check
if command -v gofmt >/dev/null 2>&1; then
    unformatted=$(gofmt -l $(git ls-files '*.go'))
    if [[ -n "$unformatted" ]]; then
        printf '[FAIL] Unformatted Go files:\n%s\n' "$unformatted" >&2
        exit 1
    fi
    echo "[PASS] gofmt verified"
fi

# 8. Sensitive file staging guard
if git status --porcelain | grep -Eq '^.. (\.env($|\.)|keys/|compose\.baota\.yaml|.*\.pem$|.*\.key$|.*\.har$|.*\.db$)'; then
    printf '[FAIL] Sensitive or local-only file detected in git status!\n' >&2
    exit 1
fi
echo "[PASS] No sensitive/local files tracked or staged"

# 9. Dual-remote tree parity check (when both origin and preview exist and working tree is clean)
if [[ -z "$(git status --porcelain)" ]] && git rev-parse --verify origin/main >/dev/null 2>&1 && git rev-parse --verify preview/main >/dev/null 2>&1; then
    origin_tree=$(git rev-parse 'origin/main^{tree}')
    preview_tree=$(git rev-parse 'preview/main^{tree}')
    if [[ "$origin_tree" != "$preview_tree" ]]; then
        printf '[WARN] origin/main tree (%s) != preview/main tree (%s)\n' "$origin_tree" "$preview_tree" >&2
    else
        echo "[PASS] origin/main and preview/main trees match ($origin_tree)"
    fi
fi

echo "[PASS] All local release readiness checks passed for $EXPECTED_TAG"
