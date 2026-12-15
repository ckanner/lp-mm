#!/bin/sh
# T36/T65. Three loopback peers, disposable Unix-socket cluster only.
set -eu
cd "$(dirname "$0")/.."
exec sh scripts/with_pg19.sh sh -ec '
    cd backend
    log="$PGHOST/routing.log"
    go test -race -count=1 -tags=integration -v -run "^TestManagedRouting(Unavailable)?$" ./tests/integration >"$log" 2>&1 || { cat "$log"; exit 1; }
    cat "$log"
    for peer in binance bitstamp kraken; do
        for side in BUY SELL; do
            grep -Fq -- "--- PASS: TestManagedRouting/$peer/$side (" "$log"
        done
    done
    grep -Fq -- "--- PASS: TestManagedRoutingUnavailable (" "$log"
'
