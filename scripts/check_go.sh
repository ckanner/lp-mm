#!/bin/sh
# Usage: sh scripts/check_go.sh from a checkout with the pinned tools in PATH.
# Full run by default. CI runs "checks" next to eight explicit mutation parts and
# matches every receipt.
set -eu
case "$#:${1-}" in
  0:) set -- all ;;
  1:checks|1:first|1:second|1:third|1:fourth|1:fifth|1:sixth|1:seventh|1:eighth) ;;
  *)
    echo 'expected no arguments, checks, first, second, third, fourth, fifth, sixth, seventh or eighth' >&2
    exit 1
    ;;
esac
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS= GOPRIVATE=github.com/ckanner/lp-mm
test "$(go env GOVERSION)" = go1.27.5
if [ "$1" != all ] && [ "$1" != checks ]; then
  # A mutation has 60 seconds including compilation. Do not spend them on a
  # cold build cache. The checks job proves that the unchanged tests pass.
  # Mutations run in the released program or, where only it has the code, in the
  # test program. Warm up both, and what the tests of the page program build without C.
  (cd backend && go test -count=1 -run '^$' ./... && go test -tags=simulation -count=1 -run '^$' ./... &&
    CGO_ENABLED=0 go test -count=1 -trimpath -run '^$' ./internal/adapters/pageimage/render && CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /dev/null ./cmd/lpmm-page)
  exec python3 -B scripts/go_parts.py "$1"
fi
golangci-lint version | grep -E 'version (v)?2\.16\.0([[:space:]]|$)'
python3 -B tests/test_go_targets.py
python3 -B scripts/sqlc_check.py
(
  cd backend
  go mod verify
  go mod tidy -diff
  unformatted=$(gofmt -l cmd internal tests)
  if test -n "$unformatted"; then
    printf 'gofmt required:\n%s\n' "$unformatted" >&2
    exit 1
  fi
  # The released program, its integration tests and the test program.
  go vet ./...
  for tags in integration,pgrestart,connected simulation,integration,pgrestart,connected; do
    go vet -tags="$tags" ./...
    golangci-lint run --build-tags="$tags" ./...
  done
)
python3 -B scripts/probe_go.py
python3 -B scripts/go_quality.py
if [ "$1" = all ]; then
  python3 -B scripts/go_parts.py all
fi
cd backend
go build -mod=readonly -buildvcs=false -trimpath -o bin/lpmm ./cmd/lpmm
python3 -B ../deploy/release.py program bin/lpmm
python3 -B ../scripts/probe_release.py
go test -count=1 -race -shuffle=on ./...
# Packages with files that only the test program has.
simulated=$(grep -rl --include='*.go' '^//go:build simulation' internal | xargs -n1 dirname | sort -u | sed 's|^|./|')
test -n "$simulated"
go test -tags=simulation -count=1 -race -shuffle=on $simulated
go test -count=1 -tags=integration -run '^TestProcess$' ./cmd/lpmm
go test -v -count=1 -race -tags=integration -run '^TestPreflightLoopback$' ./internal/adapters/cex > artifacts/unit/preflight.log
grep -F 'PASS: TestPreflightLoopback ' artifacts/unit/preflight.log
govulncheck ./...
