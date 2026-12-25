#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")"
bin=${LPMM_TEST_PG_BIN:-../../../.local/pg19/bin}
# Never let inherited client settings redirect fixture SQL to another database.
unset PGHOSTADDR PGPASSWORD PGSERVICE PGSERVICEFILE PGOPTIONS PGDATA PGPASSFILE PGCHANNELBINDING PGTARGETSESSIONATTRS PGREQUIREAUTH
client="$bin/psql"
if [[ ! -x "$client" ]]; then client=$(command -v psql); fi
dir=$(mktemp -d /tmp/octoauth.XXXXXX)
trap '"$bin/pg_ctl" -D "$dir/data" -m fast -w stop >/dev/null 2>&1 || true; rm -rf "$dir"' EXIT
"$bin/initdb" --set log_error_verbosity=terse --auth=trust --no-locale -E UTF8 -U fixture -D "$dir/data" >/dev/null
"$bin/pg_ctl" -D "$dir/data" -l "$dir/server.log" -o "-c listen_addresses='' -k $dir -p 58429" -w start >/dev/null
export PGHOST="$dir" PGPORT=58429 PGUSER=fixture PGDATABASE=postgres PGSSLMODE=disable
for schema in ../../../backend/db/migrations/{00001_facts,00011_identity}.sql; do
  sed '/^-- +goose Down/,$d' "$schema" | "$client" -Xq -v ON_ERROR_STOP=1
done
if [[ ${1:-} == --compiled ]]; then
  /work/access.test -test.count=1 -test.coverprofile="$dir/cover"
else
  go test -count=1 -race -coverprofile="$dir/cover" .
  go tool cover -func="$dir/cover" | tail -24
fi
awk '$NF==0{print $1}' "$dir/cover" |sed "s|.*/main.go:||"
awk 'NR>1 && $NF==0{bad=1} END{exit (bad || NR<2)}' "$dir/cover"
