#!/bin/sh
set -eu
umask 077

# Keep only one expanded dump; an interrupted producer closes an open transaction.
restore_sql=$1
post_validation_sql=$2
shift 2
stream_dir=$(mktemp -d "${TMPDIR:-/tmp}/icloud-api-restore-stream.XXXXXX")
producer_pid=
cleanup() {
	status=$?
	trap - EXIT
	[ -z "$producer_pid" ] || kill "$producer_pid" 2>/dev/null || true
	rm -rf "$stream_dir"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
mkfifo "$stream_dir/sql"
(
	printf '%s\n' 'BEGIN;' 'DROP SCHEMA IF EXISTS public CASCADE;' \
		'CREATE SCHEMA public AUTHORIZATION CURRENT_USER;' \
		'REVOKE CREATE ON SCHEMA public FROM PUBLIC;' &&
	cat "$restore_sql" &&
	printf '\n' &&
	cat "$post_validation_sql" &&
	printf '\n' &&
	printf '%s\n' 'REVOKE CREATE ON SCHEMA public FROM PUBLIC;' 'COMMIT;' \
		'\echo ICLOUD_API_RESTORE_COMMITTED'
) > "$stream_dir/sql" &
producer_pid=$!
psql_status=0
psql "$@" -X -q -v ON_ERROR_STOP=1 -f - < "$stream_dir/sql" > "$stream_dir/result" || psql_status=$?
producer_status=0
wait "$producer_pid" || producer_status=$?
producer_pid=
if [ "$producer_status" -ne 0 ] || [ "$psql_status" -ne 0 ]; then
	printf 'Restore failed: producer=%s psql=%s\n' "$producer_status" "$psql_status" >&2
	exit 1
fi
if ! grep -qx 'ICLOUD_API_RESTORE_COMMITTED' "$stream_dir/result"; then
	printf '%s\n' 'Restore failed: commit marker missing' >&2
	exit 1
fi
printf '%s\n' 'PostgreSQL restore committed.' >&2
