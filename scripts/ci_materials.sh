#!/bin/sh
# The service container used for the role tests is intentionally inaccessible
# to this rehearsal. Build a private PG19 installation for isolated local clusters.
set -eu
cd "$(dirname "$0")/.."
test "${GITHUB_ACTIONS:-}" = true
test "${RUNNER_OS:-}" = Linux
test -n "${RUNNER_TEMP:-}"
test -z "${LPMM_TEST_DSN:-}"
test -f web/apps/platform/dist/index.html
test -f web/apps/ops/dist/index.html
work="$(mktemp -d "$RUNNER_TEMP/lpmm-materials.XXXXXXXX")"
trap 'rm -rf -- "$work"' EXIT
(
  cd "$work"
  file=postgresql-19.0.tar.bz2
  curl -q --proto '=https' --fail --silent --show-error --retry 3 --max-time 180 \
    -o "$file" "https://ftp.postgresql.org/pub/source/v19.0/$file"
  printf '%s  %s\n' a89fd70efbad6a08c7dbed8d4872e3af30170d9e5ca9dc7906523be95b4e692d "$file" | sha256sum --check -
  tar -xjf "$file"
  cd postgresql-19.0
  ./configure --quiet --prefix="$work/postgres" --without-icu --without-zlib --without-readline --with-ssl=openssl CFLAGS=-O1
  make -s -j 2
  make -s install
)
# The launcher makes an offline build from the current checkout. It refuses
# connection settings, third-party inputs, and reuse of a running application.
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/check_services.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/local_demo.py --browser --smoke --observe-cycle
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_local.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_policy.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_venue.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_recon.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_reversal.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/rehearse_hedge.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/check_receipt_races.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/check_receipts.py
LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/check_recovery_point.py

LPMM_TEST_PG_BIN="$work/postgres/bin" python3 -B scripts/check_review.py
LPMM_TEST_PG_BIN="$work/postgres/bin" sh scripts/check_routing.sh
LPMM_TEST_PG_BIN="$work/postgres/bin" sh scripts/check_stream.sh
