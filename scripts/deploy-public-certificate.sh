#!/bin/sh
set -eu
umask 077

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$project_dir"
# Compose reads .env itself, but its file selection must be set before startup.
if [ -z "${COMPOSE_FILE:-}" ]; then
    compose_environment=$(docker compose config --environment)
    COMPOSE_FILE=$(printf '%s\n' "$compose_environment" | sed -n 's/^COMPOSE_FILE=//p')
    if [ -n "$COMPOSE_FILE" ]; then
        export COMPOSE_FILE
    fi
fi
normalize_dir_path() {
    p="$1"
    while [ "$p" != "/" ] && [ "${p%/}" != "$p" ]; do
        p="${p%/}"
    done
    if command -v realpath >/dev/null 2>&1 && [ -e "$p" ]; then
        realpath "$p"
    else
        printf '%s\n' "$p"
    fi
}

lineage=${PUBLIC_CERT_LINEAGE:-/etc/letsencrypt/live/mail.example.com}
lineage_norm=$(normalize_dir_path "$lineage")
renewed_norm=$(normalize_dir_path "${RENEWED_LINEAGE:-$lineage}")
if [ "$renewed_norm" != "$lineage_norm" ]; then
    exit 0
fi

nginx_bin=${NGINX_BIN:-nginx}
cert_hosts=${PUBLIC_CERT_HOSTS:-"mail.example.com imap.example.com"}

[ -s "$lineage_norm/fullchain.pem" ] && [ -s "$lineage_norm/privkey.pem" ] || {
    echo "certificate or private key is missing or empty under: $lineage_norm" >&2
    exit 1
}

openssl x509 -in "$lineage_norm/fullchain.pem" -noout -checkend 0 >/dev/null
cert_pubkey_sha=$(openssl x509 -in "$lineage_norm/fullchain.pem" -pubkey -noout | sha256sum | awk '{print $1}')
key_pubkey_sha=$(openssl pkey -in "$lineage_norm/privkey.pem" -pubout | sha256sum | awk '{print $1}')
if [ -z "$cert_pubkey_sha" ] || [ "$cert_pubkey_sha" != "$key_pubkey_sha" ]; then
    echo "certificate and private key public keys do not match" >&2
    exit 1
fi
for host in $cert_hosts; do
    match_out=$(openssl x509 -in "$lineage_norm/fullchain.pem" -noout -checkhost "$host")
    if [ "$match_out" != "Hostname $host does match certificate" ]; then
        echo "certificate does not match host: $host" >&2
        exit 1
    fi
done
"$nginx_bin" -t

# Atomically publish the matched cert/key pair via a single directory symlink swap
# so readers traversing the mounted .local/tls directory never observe a torn pair.
tls_dir="$project_dir/.local/tls"
releases_dir="$tls_dir/.releases"
install -d -m 0750 -o root -g 10001 "$tls_dir" "$releases_dir"
release_dir=$(mktemp -d "$releases_dir/rel.$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
chown root:10001 "$release_dir"
chmod 0750 "$release_dir"
install -m 0640 -o root -g 10001 "$lineage_norm/fullchain.pem" "$release_dir/fullchain.pem"
install -m 0640 -o root -g 10001 "$lineage_norm/privkey.pem" "$release_dir/privkey.pem"

release_name=$(basename "$release_dir")
current_tmp="$tls_dir/.current.next.$$"
ln -sfn ".releases/$release_name" "$current_tmp"
mv -Tf "$current_tmp" "$tls_dir/current"

for leaf in fullchain.pem privkey.pem; do
    if [ "$(readlink "$tls_dir/$leaf" 2>/dev/null || true)" != "current/$leaf" ]; then
        leaf_tmp="$tls_dir/.$leaf.link.$$"
        ln -sfn "current/$leaf" "$leaf_tmp"
        mv -Tf "$leaf_tmp" "$tls_dir/$leaf"
    fi
done

# Retain the active release and one previous generation; prune older copies.
kept=0
for old_rel in $(ls -1dt "$releases_dir"/rel.* 2>/dev/null || true); do
    kept=$((kept + 1))
    if [ "$kept" -gt 2 ] && [ "$old_rel" != "$release_dir" ]; then
        rm -rf -- "$old_rel"
    fi
done

# Always reload Nginx first so public HTTPS uses the renewed certificate immediately;
# never let container orchestration state block or abort nginx reload.
"$nginx_bin" -s reload

# Running IMAPS listeners notice the updated files without interrupting existing sessions.
if [ -z "$(docker compose ps --status running -q icloud-api 2>/dev/null || true)" ]; then
    echo "warning: icloud-api is not running; renewed TLS files are published in $tls_dir" >&2
    if [ "${PUBLIC_CERT_START_API:-false}" = "true" ]; then
        docker compose up -d --no-deps --no-recreate --wait --wait-timeout 90 icloud-api || \
            echo "warning: failed to start icloud-api after nginx reload" >&2
    fi
fi
