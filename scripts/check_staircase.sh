#!/bin/sh
# Manual pressure test. Keep this off the normal CI runner.
set -eu
cd "$(dirname "$0")/.."
: "${LPMM_TEST_PG_BIN:?point to PostgreSQL 19.0 bin directory}"
export LPMM_WS_LEVELS="${LPMM_WS_LEVELS:-10,50,100}"
sh scripts/with_pg19.sh sh -ec '
    cd backend
    log="$PGHOST/stairs.log"
    go test -race -count=1 -tags=integration,streamload -v -run "^TestRoutingWSStaircase$" ./tests/integration >"$log" 2>&1 || { cat "$log"; exit 1; }
    cat "$log"
    grep -Fq -- "--- PASS: TestRoutingWSStaircase (" "$log"
'
exec python3 -B scripts/stream_staircase.py "$@"
