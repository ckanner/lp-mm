#!/bin/sh
# T44. No existing sites, gateway, account, or PG cluster required.
set -eu
cd "$(dirname "$0")/.."
: "${LPMM_TEST_PG_BIN:?point to PostgreSQL 19.0 bin directory}"
python3 -B scripts/stream_probe.py
python3 -B scripts/decision_probe.py
exec sh scripts/with_pg19.sh sh -ec '
    cd backend
    log="$PGHOST/stream.log"
    go test -race -count=1 -tags=integration -v -run "^Test(ParallelPublicBooks|RoutingStreamPressure)$" ./internal/adapters/cex ./tests/integration >"$log" 2>&1 || { cat "$log"; exit 1; }
    cat "$log"
    grep -Fq -- "--- PASS: TestParallelPublicBooks (" "$log"
    grep -Fq -- "--- PASS: TestRoutingStreamPressure (" "$log"
'
