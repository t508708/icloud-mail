#!/bin/bash
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
umask 077

project_dir=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$project_dir"
# Compose resolves dotenv syntax; never execute deployment.env as shell code.
if [ -z "${COMPOSE_FILE:-}" ]; then
  compose_file=$(docker compose config --environment | sed -n 's/^COMPOSE_FILE=//p')
  if [ -n "$compose_file" ]; then export COMPOSE_FILE="$compose_file"; fi
fi
backup_root=${ICLOUD_API_BACKUP_DIR:-$project_dir/.local/backups}
keep_count=${BACKUP_KEEP_COUNT:-${ICLOUD_API_BACKUP_KEEP_COUNT:-7}}
keep_days=${BACKUP_KEEP_DAYS:-${ICLOUD_API_BACKUP_KEEP_DAYS:-0}}
max_bytes=${ICLOUD_API_BACKUP_MAX_BYTES:-0}
min_free_mb=${ICLOUD_API_BACKUP_MIN_FREE_MB:-1024}
for number in "$keep_count" "$keep_days" "$max_bytes" "$min_free_mb"; do
  [[ "$number" =~ ^[0-9]+$ ]] || { printf 'Invalid backup retention/space value\n' >&2; exit 1; }
done
mkdir -p "$backup_root"
exec 9>"$backup_root/.backup.lock"
flock -n 9 || { printf 'Another backup is running\n' >&2; exit 1; }
command -v python3 > /dev/null || { printf 'python3 is required to preserve Compose recovery settings\n' >&2; exit 1; }
preflight_dir=$(mktemp -d "$backup_root/.preflight.XXXXXX")
trap 'rm -rf -- "$preflight_dir"' EXIT
trap 'exit 1' HUP INT TERM
docker compose config --format json > "$preflight_dir/compose-config.json"
project_name=$(python3 - "$preflight_dir/compose-config.json" "$preflight_dir/recovery-environment.json" <<'PY'
import json
import os
import sys

with open(sys.argv[1], "r", encoding="utf-8") as cfg_stream:
    configuration = json.load(cfg_stream)
environment = configuration["services"]["icloud-api"].get("environment", {})
fields = (
    "ICLOUD_API_MASTER_KEY", "ICLOUD_API_MASTER_KEY_FILE",
    "ICLOUD_API_MASTER_KEY_RING", "ICLOUD_API_MASTER_KEY_RING_FILE",
    "ICLOUD_API_ACTIVE_KEY_ID", "ICLOUD_API_ENABLE_V2_CRYPTO_WRITES",
    "ICLOUD_API_REJECT_UNKEYED_TOKENS", "ICLOUD_API_ADMIN_USER",
    "ICLOUD_API_ENABLE_LEGACY_ADMIN_API_COMPAT", "ICLOUD_API_PUBLIC_RATE_LIMIT_MODE",
    "ICLOUD_API_ALLOW_RAW_API_KEY_IN_QUERY",
    "ICLOUD_API_PUBLIC_RATE_LIMIT_IP_PER_MIN", "ICLOUD_API_PUBLIC_RATE_LIMIT_IP_BURST",
    "ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_PER_MIN", "ICLOUD_API_PUBLIC_RATE_LIMIT_KEY_BURST",
    "ICLOUD_API_ADMIN_PASSWORD", "ICLOUD_API_OAUTH_TOKEN",
    "ICLOUD_API_ADMIN_PATH", "ICLOUD_API_ADMIN_PATH_FILE",
    "ICLOUD_API_PUBLIC_IMAP_TLS_CERT_FILE", "ICLOUD_API_PUBLIC_IMAP_TLS_KEY_FILE",
    "ICLOUD_API_DEVICE_SIDECAR_TOKEN", "ICLOUD_API_DEVICE_RUNTIME_TOKEN",
)
fd = os.open(sys.argv[2], os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as stream:
    json.dump({key: environment[key] for key in fields if key in environment}, stream, indent=2)
    stream.write("\n")
os.chmod(sys.argv[2], 0o600)
print(configuration.get("name", ""))
PY
)
[ -n "$project_name" ] || { printf 'Compose project name unavailable\n' >&2; exit 1; }
device_volume=$(docker volume ls --filter "label=com.docker.compose.project=$project_name" --filter label=com.docker.compose.volume=device_sidecar_data --format '{{.Name}}')
if [ "$(printf '%s\n' "$device_volume" | sed '/^$/d' | wc -l)" -gt 1 ]; then
  printf 'Multiple sidecar data volumes found\n' >&2; exit 1
fi
key_command=(docker compose run --rm --no-deps -T --entrypoint /usr/local/bin/icloud-api-keys-maintenance icloud-api)
"${key_command[@]}" check
db_bytes=$(docker compose exec -T postgres /usr/local/bin/icloud-api-postgres-entrypoint psql -Atqc 'SELECT pg_database_size(current_database())')
[[ "$db_bytes" =~ ^[0-9]+$ ]] || { printf 'Database size unavailable\n' >&2; exit 1; }
archive_kb=$(docker compose run --rm --no-deps -T --entrypoint sh icloud-api -c 'sizes=$(du -sk /app/keys /app/mail-archive) || exit $?; printf "%s\n" "$sizes" | awk "{sum+=\$1} END {print sum+0}"')
[[ "$archive_kb" =~ ^[0-9]+$ ]] || { printf 'Archive size unavailable\n' >&2; exit 1; }
if [ -n "$device_volume" ]; then
  device_kb=$(docker compose run --rm --no-deps -T --user 0:0 --cap-add DAC_READ_SEARCH --volume "$device_volume:/backup-device:ro" --entrypoint sh icloud-api -c 'sizes=$(du -sk /backup-device) || exit $?; printf "%s\n" "$sizes" | cut -f1')
  [[ "$device_kb" =~ ^[0-9]+$ ]] || { printf 'Sidecar size unavailable\n' >&2; exit 1; }
  archive_kb=$((archive_kb + device_kb))
fi
available_kb=$(df -Pk "$backup_root" | awk 'NR==2 {print $4}')
required_kb=$((min_free_mb * 1024 + db_bytes / 1024 + archive_kb))
[ "$available_kb" -ge "$required_kb" ] || { printf 'Backup needs %s KiB; available %s KiB\n' "$required_kb" "$available_kb" >&2; exit 1; }

backup_dir=$(mktemp -d "$backup_root/$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
chmod 700 "$backup_dir"
backup_completed=false
install -m 0600 "$preflight_dir/recovery-environment.json" "$backup_dir/recovery-environment.json"
rm -f "$preflight_dir/recovery-environment.json"
protected_services=(icloud-api apple-device-runtime device-sidecar)
running=$(docker compose ps --status running --services)
resume_services=()
for service in "${protected_services[@]}"; do
  if printf '%s\n' "$running" | grep -x "$service" > /dev/null; then resume_services+=("$service"); fi
done
resume() {
  local result=$?
  trap - EXIT
  rm -rf -- "$preflight_dir" || result=1
  if [ "$backup_completed" != true ] && [ -n "${backup_dir:-}" ] && [ -d "$backup_dir" ]; then
    rm -rf -- "$backup_dir" || result=1
  fi
  if [ "${#resume_services[@]}" -gt 0 ]; then
    docker compose start "${resume_services[@]}" || result=1
  fi
  exit "$result"
}
trap resume EXIT
trap 'exit 1' HUP INT TERM
if [ "${#resume_services[@]}" -gt 0 ]; then docker compose stop "${resume_services[@]}"; fi
# Re-check running state after stop so services started concurrently cannot dirty the snapshot.
still_running=$(docker compose ps --status running --services)
extra_stop=()
for service in "${protected_services[@]}"; do
  if printf '%s\n' "$still_running" | grep -x "$service" > /dev/null; then
    extra_stop+=("$service")
    if ! printf '%s\n' "${resume_services[@]}" | grep -x "$service" > /dev/null; then
      resume_services+=("$service")
    fi
  fi
done
if [ "${#extra_stop[@]}" -gt 0 ]; then
  docker compose stop "${extra_stop[@]}"
  still_running=$(docker compose ps --status running --services)
  for service in "${protected_services[@]}"; do
    if printf '%s\n' "$still_running" | grep -x "$service" > /dev/null; then
      printf 'Refusing to back up while service %s is still running\n' "$service" >&2
      exit 1
    fi
  done
fi
printf '%s\n' "${resume_services[@]}" > "$backup_dir/running-services"
docker compose exec -T postgres /usr/local/bin/icloud-api-postgres-entrypoint backup | gzip > "$backup_dir/postgres.dump.gz"
docker compose exec -T postgres /usr/local/bin/icloud-api-postgres-entrypoint psql -v ON_ERROR_STOP=1 -Atq <<'SQL' > "$preflight_dir/ciphertext-key-ids.raw"
SELECT 'SELECT ''bound_kid_hex|'' || encode(value, ''hex'') FROM public.app_metadata WHERE name = ''master_key_bound_kid_v1'' AND octet_length(value) > 0'
WHERE to_regclass('public.app_metadata') IS NOT NULL
UNION ALL
SELECT 'SELECT ''has_fingerprint|1'' FROM public.app_metadata WHERE name = ''master_key_fingerprint_v1'' AND octet_length(value) > 0'
WHERE to_regclass('public.app_metadata') IS NOT NULL
UNION ALL
SELECT format(
  'SELECT DISTINCT CASE WHEN btrim(%1$I) ~ ''^(v1|ak1|mc1|as1|al1|afi1|an1|ans1|aap1|ast1|dg1|anp1|ap2|app2|mrp2|apc2|spc2|whs2|pck2|ak2|ak2i|mc2|as2|al2|afi2|an2|ans2|aap2|ast2|dg2)\.([A-Za-z0-9_-]{1,64})\.[A-Za-z0-9_-]{38,}$'' THEN ''ciphertext_kid|'' || substring(btrim(%1$I) FROM ''^[^.]+\.([A-Za-z0-9_-]{1,64})\.[A-Za-z0-9_-]{38,}$'') ELSE ''unkeyed_ciphertext|primary'' END FROM public.%2$I WHERE %1$I IS NOT NULL AND btrim(%1$I) <> ''''',
  c.column_name,
  c.table_name
)
FROM information_schema.columns c
JOIN information_schema.tables t
  ON t.table_schema = c.table_schema AND t.table_name = c.table_name
WHERE c.table_schema = 'public'
  AND t.table_type = 'BASE TABLE'
  AND c.data_type IN ('text', 'character varying')
  AND (
    c.column_name = 'ciphertext'
    OR c.column_name LIKE '%\_ciphertext' ESCAPE '\'
    OR (c.table_name, c.column_name) IN (
      ('apple_native_devices', 'device_ciphertext'),
      ('apple_native_sessions', 'session_ciphertext'),
      ('apple_aps_devices', 'encrypted_payload'),
      ('apple_store_sessions', 'encrypted_payload'),
      ('apple_store_sessions', 'store_framework_state_enc'),
      ('apple_app_passwords', 'password_enc'),
      ('device_app_passwords', 'password_ciphertext'),
      ('device_generations', 'encrypted_bundle'),
      ('accounts', 'password_ciphertext'),
      ('mail_receivers', 'password_ciphertext'),
      ('account_proxy_configs', 'endpoint_ciphertext'),
      ('account_proxy_configs', 'upstream_ciphertext'),
      ('system_default_proxy_config', 'endpoint_ciphertext'),
      ('system_default_proxy_config', 'upstream_ciphertext'),
      ('pool_clients', 'webhook_secret_ciphertext'),
      ('pool_clients', 'token_ciphertext'),
      ('pending_alias_api_keys', 'api_key_ciphertext'),
      ('hme_creation_intents', 'api_key_ciphertext'),
      ('aliases', 'credential_ciphertext'),
      ('apple_web_sessions', 'session_ciphertext'),
      ('apple_account_sessions', 'session_ciphertext'),
      ('account_auto_login_configs', 'credentials_ciphertext'),
      ('apple_family_invitations', 'encrypted_invite_code')
    )
  )
\gexec
SQL
python3 - "$preflight_dir/ciphertext-key-ids.raw" "$backup_dir/ciphertext-key-ids.json" <<'PY'
import json
import os
import re
import sys

key_id_re = re.compile(r"^[A-Za-z0-9_-]{1,64}$")
bound_key_id = ""
has_fingerprint = False
has_unkeyed_ciphertexts = False
ciphertext_kids = set()

with open(sys.argv[1], encoding="utf-8") as stream:
    for raw_line in stream:
        line = raw_line.strip()
        if not line or "|" not in line:
            continue
        kind, value = line.split("|", 1)
        value = value.strip()
        if kind == "bound_kid_hex":
            try:
                decoded = bytes.fromhex(value).decode("utf-8", errors="strict").strip()
            except ValueError:
                decoded = ""
            if key_id_re.match(decoded):
                bound_key_id = decoded
        elif kind == "has_fingerprint":
            has_fingerprint = True
        elif kind == "unkeyed_ciphertext":
            has_unkeyed_ciphertexts = True
            ciphertext_kids.add("primary")
        elif kind == "ciphertext_kid" and key_id_re.match(value):
            ciphertext_kids.add(value)

if not bound_key_id and has_fingerprint:
    bound_key_id = "primary"
has_primary_fingerprint = has_fingerprint and bound_key_id == "primary"

referenced_kids = set(ciphertext_kids)
if bound_key_id:
    referenced_kids.add(bound_key_id)
if has_primary_fingerprint:
    referenced_kids.add("primary")

manifest = {
    "schema_version": 1,
    "bound_key_id": bound_key_id,
    "has_fingerprint": has_fingerprint,
    "has_primary_fingerprint": has_primary_fingerprint,
    "has_unkeyed_ciphertexts": has_unkeyed_ciphertexts,
    "ciphertext_key_ids": sorted(ciphertext_kids),
    "referenced_key_ids": sorted(referenced_kids),
}
fd = os.open(sys.argv[2], os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w", encoding="utf-8") as stream:
    json.dump(manifest, stream, indent=2)
    stream.write("\n")
os.chmod(sys.argv[2], 0o600)
PY
rm -f "$preflight_dir/ciphertext-key-ids.raw"
"${key_command[@]}" backup | gzip > "$backup_dir/keys.tar.gz"
docker compose run --rm --no-deps -T --entrypoint tar icloud-api -C /app/mail-archive -czf - . > "$backup_dir/mail-archive.tar.gz"
if [ -n "$device_volume" ]; then
  docker compose run --rm --no-deps -T --user 0:0 --cap-add DAC_READ_SEARCH --volume "$device_volume:/backup-device:ro" --entrypoint tar icloud-api -C /backup-device -czf - . > "$backup_dir/device_sidecar_data.tar.gz"
fi
for source in .local/access.json .env; do
  if [ -f "$source" ]; then
    artifact=access.json
    [ "$source" != .env ] || artifact=deployment.env
    cp "$source" "$backup_dir/$artifact"
    if [ "$source" = .env ]; then
      env_mode=$(stat -c '%a' "$source")
      if (( (8#$env_mode & 077) != 0 )); then
        printf 'warning: .env has loose permissions (%s), recommend chmod 600 .env\n' "$env_mode" >&2
      fi
      chmod 600 "$backup_dir/deployment.env"
    fi
  fi
done
if [ -d .local/tls ]; then tar -C .local/tls -czf "$backup_dir/public-tls.tar.gz" .; fi
gzip -t "$backup_dir/postgres.dump.gz"
gzip -dc "$backup_dir/postgres.dump.gz" | {
  restore_list_status=0
  docker compose exec -T postgres pg_restore --list > "$preflight_dir/postgres.toc" || restore_list_status=$?
  # pg_restore stops after the TOC; drain the stream so gzip never receives SIGPIPE (141) under pipefail.
  cat > /dev/null
  exit "$restore_list_status"
}
rm -f "$preflight_dir/postgres.toc"
gzip -t "$backup_dir/keys.tar.gz"
gzip -dc "$backup_dir/keys.tar.gz" | {
  keys_validate_status=0
  "${key_command[@]}" validate - || keys_validate_status=$?
  cat > /dev/null
  exit "$keys_validate_status"
}
for archive in "$backup_dir"/*.tar.gz; do tar -tzf "$archive" > /dev/null; done
printf '%s\n' 'Restore: recovery-environment.json preserves the effective Compose key, active-key and credential settings, including environment overrides. Apply these values to the destination Compose environment before keys validate/restore. ciphertext-key-ids.json records the key IDs referenced by database metadata and encrypted columns without exposing ciphertext payloads. deployment.env preserves the original dotenv file when present. A keys metadata dependency on deployment.env is fulfilled by these protected recovery settings.' > "$backup_dir/RESTORE.txt"
tar -xOzf "$backup_dir/keys.tar.gz" ./master-key-ring.source > "$preflight_dir/master-key-ring.source"
if grep -x 'requires=deployment.env' "$preflight_dir/master-key-ring.source" > /dev/null; then
  [ -s "$backup_dir/recovery-environment.json" ] || { printf 'Key recovery settings missing\n' >&2; exit 1; }
fi
rm -f "$preflight_dir/master-key-ring.source"
(cd "$backup_dir" && sha256sum -- * > SHA256SUMS)
printf 'completed_at=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" > "$backup_dir/.backup-complete"
backup_completed=true

# Retention considers only complete backups and always keeps the new recovery point.
count=1
total_bytes=$(du -sb "$backup_dir" | cut -f1)
now=$(date +%s)
while IFS= read -r -d '' entry; do
  marker=${entry#* }
  directory=${marker%/.backup-complete}
  [ "$directory" != "$backup_dir" ] || continue
  size=$(du -sb "$directory" | cut -f1)
  age=$(( (now - $(stat -c %Y "$marker")) / 86400 ))
  if {
    { [ "$keep_count" -gt 0 ] && [ "$count" -ge "$keep_count" ]; } ||
    { [ "$keep_days" -gt 0 ] && [ "$age" -ge "$keep_days" ]; } ||
    { [ "$max_bytes" -gt 0 ] && [ "$((total_bytes + size))" -gt "$max_bytes" ]; };
  }; then
    rm -rf -- "$directory"
  else
    count=$((count + 1))
    total_bytes=$((total_bytes + size))
  fi
done < <(find "$backup_root" -mindepth 2 -maxdepth 2 -name .backup-complete -type f -printf '%T@ %p\0' | sort -z -nr)
printf 'Backup saved: %s\n' "$backup_dir"
