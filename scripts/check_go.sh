#!/bin/sh
# Usage: sh scripts/check_go.sh from a checkout with the pinned tools in PATH.
set -eu
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS= GOPRIVATE=github.com/ckanner/lp-mm
test "$(go env GOVERSION)" = go1.27.5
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
  go vet -tags=integration,pgrestart,connected ./...
  golangci-lint run --build-tags=integration,pgrestart,connected ./...
)
python3 -B scripts/probe_go.py
python3 -B scripts/go_quality.py
python3 -B scripts/mutate_go.py
cd backend
go build -trimpath -o bin/lpmm ./cmd/lpmm
go test -count=1 -race -shuffle=on ./...
go test -count=1 -tags=integration -run '^TestProcess$' ./cmd/lpmm
go test -v -count=1 -race -tags=integration -run '^TestPreflightLoopback$' ./internal/adapters/cex > artifacts/unit/preflight.log
grep -F 'PASS: TestPreflightLoopback ' artifacts/unit/preflight.log
govulncheck ./...
