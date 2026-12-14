#!/bin/sh
# From a fresh checkout run within with_pg19.sh or an isolated CI service.
# Do not pass credentials or a pre-existing server to the browser runner.
set -eu
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS= GOPRIVATE=github.com/ckanner/lp-mm
test "$(go env GOVERSION)" = go1.27.5
: "${LPMM_TEST_DSN:?isolated postgres required}"
test -f web/node_modules/@playwright/test/cli.js
# Vite preview serves dist, never the source tree. Build both sites here so
# old assets cannot pass for the current commit, even on a warm checkout.
(cd web && pnpm run build)
out=backend/artifacts/connected
mkdir -p "$out"
log="$out/connected.log"
if ! (cd backend && go test -count=1 -shuffle=on -race -v -tags=integration,connected -run '^TestConnected(Desk|Investigation|FXRecon|Dealer|Customer|CustomerLimit|PairSetup)$' -timeout=5m ./tests/integration) >"$log" 2>&1; then
    cat "$log" >&2
    exit 1
fi
cat "$log"
test "$(grep -c 'passed · ' "$log")" -eq 16
for role in 客户交易 客户只读 交易员 运营操作 内部只读 触发对冲 外单核查 外汇对账 代客改价 客户回看 改价审计 客户隔离 客户连续成交与会话恢复 客户限额拒绝与原号重试 首配复核 法币禁报; do
    grep -qF "passed · $role · " "$log"
done
grep -q '^--- PASS: TestConnectedDesk ' "$log"
grep -q '^--- PASS: TestConnectedInvestigation ' "$log"
grep -q '^--- PASS: TestConnectedFXRecon ' "$log"
grep -q '^--- PASS: TestConnectedDealer ' "$log"
grep -q '^--- PASS: TestConnectedCustomer ' "$log"
grep -q '^--- PASS: TestConnectedCustomerLimit ' "$log"
grep -q '^--- PASS: TestConnectedPairSetup ' "$log"
if grep -q -- '--- SKIP:' "$log"; then exit 1; fi
python3 -B scripts/ci_connected_summary.py
