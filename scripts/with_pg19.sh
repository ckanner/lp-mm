#!/bin/sh
# Local testing only. No TCP, no existing database, no inherited PostgreSQL credentials.
set -eu
if [ "$#" -eq 0 ]; then echo 'usage: LPMM_TEST_PG_BIN=/absolute/bin sh scripts/with_pg19.sh command [args...]' >&2; exit 2; fi
PG_BIN="${LPMM_TEST_PG_BIN:?provide the absolute path to PostgreSQL 19.0 binaries}"
case "$PG_BIN" in /*) ;; *) echo 'absolute path required' >&2; exit 2;; esac
"$PG_BIN/postgres" --version | grep -E 'PostgreSQL\) 19\.0$'
root="$(cd "${TMPDIR:-/tmp}" && pwd -P)"
umask 077
dir=$(mktemp -d "$root/lpmm.XXXXXX")
unset PGDATABASE PGHOST PGHOSTADDR PGPASSWORD PGUSER PGPORT PGSERVICE PGSERVICEFILE PGOPTIONS PGSSLMODE PGDATA PGPASSFILE PGCHANNELBINDING PGTARGETSESSIONATTRS PGREQUIREAUTH
export PGDATA="$dir/data" PGHOST="$dir" PGPORT=59871 PGUSER=lpmm_test PGDATABASE=postgres PGCONNECT_TIMEOUT=5 PGSSLMODE=disable PGPASSFILE="$dir/pass" PGSERVICEFILE="$dir/service"
cleanup(){
  if test -e "$PGDATA/postmaster.pid"; then "$PG_BIN/pg_ctl" -w -m fast -D "$PGDATA" stop || return 1; fi
  if [ "${dir%/*}" = "$root" ] && [ -n "${dir##*/}" ]; then rm -rf "$dir"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
: > "$PGPASSFILE"
: > "$PGSERVICEFILE"
case "$PGHOST" in *"'"*) echo "Unsupported quote in path" >&2;exit 2;; esac
[ "${#PGHOST}" -lt 86 ] || { echo "Socket path would be too long" >&2; exit 2; }
"$PG_BIN/initdb" -D "$PGDATA" --encoding=UTF8 --locale=C -U "$PGUSER" --auth-local=trust --auth-host=reject > "$dir/init.log" || { cat "$dir/init.log";exit 1; }
# A test drops its whole schema at once, with one lock per object, more than 7,000
# by now. By default 32 connections leave room for some 8,700.
cat >> "$PGDATA/postgresql.conf" <<EOF
listen_addresses = ''
unix_socket_directories = '$PGHOST'
unix_socket_permissions = 0700
port = $PGPORT
shared_buffers = '16MB'
max_connections = 32
max_locks_per_transaction = 256
log_error_verbosity = terse
EOF
"$PG_BIN/pg_ctl" -w -t 15 -D "$PGDATA" -l "$dir/server.log" start || { cat "$dir/server.log";exit 1; }
export LPMM_TEST_DSN="host='$PGHOST' port=$PGPORT user=$PGUSER dbname=$PGDATABASE sslmode=disable connect_timeout=5"
"$@"
