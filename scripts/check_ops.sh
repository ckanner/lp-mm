#!/bin/sh
# Local evidence only. The write matrix and business scenarios must use the same tree.
set -eu
cd "$(dirname "$0")/.."
: "${LPMM_TEST_DSN:?use with_pg19.sh or a disposable CI job}"
out=backend/artifacts/integration/operations
mkdir -p "$out"
evidence=$(mktemp -d "$PWD/$out/run.XXXXXXXX")
python3 -B scripts/check_ops_acceptance.py >"$evidence/inventory.json"
pattern=$(python3 -B scripts/ops_scenarios.py --pattern)
test -n "$pattern"
(
    cd backend
    go test -count=1 -race -tags=integration -json -run '^TestOpsReadOnlyWrites$' ./tests/integration >"$evidence/ob08.jsonl"
    go test -count=1 -race -shuffle=on -tags=integration -json -run "$pattern" ./tests/integration >"$evidence/scenarios.jsonl"
)
python3 -B scripts/check_ops_acceptance.py --log "$evidence/ob08.jsonl" >"$evidence/summary.json"
python3 -B scripts/ops_scenarios.py --writes "$evidence/ob08.jsonl" --log "$evidence/scenarios.jsonl" >"$evidence/ob01-13.json"
cat "$evidence/ob01-13.json"
python3 -B scripts/verify_ops_acceptance.py
