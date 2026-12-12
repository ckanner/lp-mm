#!/bin/sh
# Usage: sh scripts/check_go.sh from a checkout with the pinned tools in PATH.
set -eu
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS=
test "$(go env GOVERSION)" = go1.27.5
golangci-lint version | grep -E 'version (v)?2\.16\.0([[:space:]]|$)'
(
  cd backend
  go mod verify
  go mod tidy -diff
  test -z "$(gofmt -l cmd internal)"
  go vet -tags=integration ./...
  golangci-lint run --build-tags=integration ./...
)
python3 -B scripts/probe_go.py
python3 -B scripts/go_quality.py
cd backend
go build -trimpath -o bin/lpmm ./cmd/lpmm
go test -count=1 -race -shuffle=on ./...
go test -count=1 -tags=integration -run '^TestProcess$' ./cmd/lpmm
govulncheck ./...
