#!/usr/bin/env bash
# Build old clients from pinned source without moving HEAD, running old scripts,
# or fetching a revision supplied by the environment. Use the module cache
# populated by the static suite.
set -euo pipefail
cd "$(dirname "$0")/.."
export GIT_NO_REPLACE_OBJECTS=1 GOWORK=off GOPROXY=off GOTOOLCHAIN=local
workspace="$(mktemp -d "${TMPDIR:-/tmp}/fdn-historical.XXXXXXXX")"
trap 'rm -rf "$workspace"' EXIT

build_client() {
  local version="$1" revision="$2" source="$workspace/$1"
  printf 'Building Foundation client %s from %s\n' "$version" "$revision"
  if ! git cat-file -e "$revision^{commit}" 2>/dev/null; then
    printf 'Missing pinned commit %s. This check requires full Git history.\n' "$revision" >&2
    exit 1
  fi
  mkdir "$source"
  git archive --format=tar "$revision" | tar -x -C "$source"
  test "$(cat "$source/VERSION")" = "$version"
  mkdir "$source/cmd/historical-client"
  cp scripts/testdata/historical-client.go "$source/cmd/historical-client/main.go"
  (
    cd "$source"
    go build -mod=readonly -trimpath -ldflags \
      "-X github.com/thtpark/fdn/internal/domain.Version=$version -X github.com/thtpark/fdn/internal/domain.Commit=$revision" \
      -o "$workspace/client-$version" ./cmd/historical-client
  )
}

build_client 0.3.84 bcd774d621751e7137b8068298a44feaf99d8c83
build_client 0.3.86 cabb9811ec2dbf6c18dc18494b853df577af9495
build_client 0.3.94 c2cfa2f802799a8db2968118df605e0f0f17699a
build_client 0.3.96 cd44732ac089cb41175c10df6c9b487e247e4c23
# Merged 0.3.98 source, identical tree to the published release.
build_client 0.3.98 8062ebbda444916a304cd94545596f1d93b88e93

FDN_HISTORICAL_CLIENTS="$workspace" go test -mod=readonly -count=1 -tags=historical \
  -run '^TestHistoricalClients$' -v -timeout=2m ./internal/api
