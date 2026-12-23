#!/bin/bash
# Use the same non-root, offline PostgreSQL image as the recovery suite.
set -euo pipefail
cd "$(dirname "$0")"
image=postgres:19.0@sha256:4ea94de574c17f0372722806c949757050fbb1cd7648410fe45d6bba275cc00e
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work"/{backend/db/migrations,deploy/seoul/access}
cp ../../../backend/db/migrations/{00001_facts,00011_identity}.sql "$work/backend/db/migrations/"
cp test.sh install.sql "$work/deploy/seoul/access/"
go test -c -race -cover -mod=readonly -trimpath -buildvcs=false -o "$work/access.test" .
chmod -R a+rX "$work"
docker run --rm --pull=never --read-only --network=none --user=postgres \
  --cap-drop=ALL --security-opt=no-new-privileges \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=768m,mode=1777 \
  --tmpfs /var/lib/postgresql:ro,noexec,nosuid,nodev,size=1m,mode=0555 \
  --mount "type=bind,src=$work,dst=/work,readonly" \
  --workdir=/work/deploy/seoul/access --entrypoint=/bin/bash \
  -e LPMM_TEST_PG_BIN=/usr/lib/postgresql/19/bin "$image" test.sh --compiled
