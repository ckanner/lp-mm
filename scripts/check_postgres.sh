#!/bin/sh
# Never use a pre-existing service or user's default PostgreSQL settings.
set -eu
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS= GOPRIVATE=github.com/ckanner/lp-mm
test "$(go env GOVERSION)" = go1.27.5
: "${LPMM_TEST_DSN:?run inside with_pg19.sh or a disposable CI job}"
out=backend/artifacts/integration
mkdir -p "$out"
rm -f "$out/replay.log" "$out/mutations.log"
tags=integration
if [ -n "${LPMM_TEST_PG_BIN:-}" ]; then tags=integration,pgrestart; fi
if ! (cd backend && go test -v -shuffle=on -race -count=1 -tags="$tags" ./tests/integration/...) >"$out/replay.log" 2>&1; then
  cat "$out/replay.log" >&2
  exit 1
fi
if grep -q -- '--- SKIP:' "$out/replay.log"; then
  echo 'Skipped integration test' >&2
  exit 1
fi
for test in TestLastCapacityUnderContention TestG0Capacity TestG0Disconnect TestG0LateOutcomes \
    TestCatalogMigrationAndEntitlements TestCatalogEditorsSerialize TestLedgerAccountAndJournalContention TestLedgerAccountsAndCurrencyTrial; do
  grep "PASS: $test " "$out/replay.log"
done
if [ "$tags" = integration,pgrestart ]; then
  grep "PASS: TestPostgresCrashAndReplay " "$out/replay.log"
fi
if ! python3 -B scripts/mutate_postgres.py > "$out/mutations.log" 2>&1; then
  cat "$out/mutations.log" >&2
  exit 1
fi
cat "$out/mutations.log"
