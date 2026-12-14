#!/bin/sh
set -eu
cd "$(dirname "$0")/.."

# 只指定启动一次性库的工具目录。已有实例和连接串不参与演示。
export LPMM_TEST_PG_BIN="${LPMM_TEST_PG_BIN-$PWD/.local/pg19/bin}"
for tool in postgres initdb pg_ctl; do
    if [ "${LPMM_TEST_PG_BIN#/}" = "$LPMM_TEST_PG_BIN" ] || [ ! -x "$LPMM_TEST_PG_BIN/$tool" ]; then
        echo "请把 LPMM_TEST_PG_BIN 设为 PostgreSQL 19.0 的 bin 绝对路径，需有 postgres、initdb、pg_ctl。" >&2
        exit 1
    fi
done
if [ ! -f web/node_modules/@playwright/test/cli.js ]; then
    echo "请先执行 (cd web && mise exec -- pnpm install --frozen-lockfile --strict-peer-dependencies)" >&2
    exit 1
fi
if [ -z "${LPMM_CHROME+x}" ] && [ -x "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ]; then
    export LPMM_CHROME=1
fi

(cd web && pnpm exec node scripts/runtime.mjs && pnpm run build)
exec python3 -B scripts/local_demo.py --browser "$@"
