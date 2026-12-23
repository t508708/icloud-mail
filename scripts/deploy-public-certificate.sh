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
lineage=${PUBLIC_CERT_LINEAGE:-/etc/letsencrypt/live/mail.example.com}
if [ "${RENEWED_LINEAGE:-$lineage}" != "$lineage" ]; then
    exit 0
fi

nginx_bin=${NGINX_BIN:-nginx}
cert_hosts=${PUBLIC_CERT_HOSTS:-"mail.example.com imap.example.com"}

openssl x509 -in "$lineage/fullchain.pem" -noout -checkend 0 >/dev/null
for host in $cert_hosts; do
    match_out=$(openssl x509 -in "$lineage/fullchain.pem" -noout -checkhost "$host")
    if [ "$match_out" != "Hostname $host does match certificate" ]; then
        echo "certificate does not match host: $host" >&2
        exit 1
    fi
done
"$nginx_bin" -t

# Stage both files before replacing the pair visible through the directory mount.
install -d -m 0750 -o root -g 10001 "$project_dir/.local/tls"
install -m 0640 -o root -g 10001 "$lineage/fullchain.pem" "$project_dir/.local/tls/fullchain.pem.next"
install -m 0640 -o root -g 10001 "$lineage/privkey.pem" "$project_dir/.local/tls/privkey.pem.next"
mv -f "$project_dir/.local/tls/fullchain.pem.next" "$project_dir/.local/tls/fullchain.pem"
mv -f "$project_dir/.local/tls/privkey.pem.next" "$project_dir/.local/tls/privkey.pem"

# Running IMAPS listeners notice the pair without interrupting existing sessions.
if [ -z "$(docker compose ps --status running -q icloud-api)" ]; then
    docker compose up -d --no-deps --no-recreate --wait --wait-timeout 90 icloud-api
fi
"$nginx_bin" -s reload
