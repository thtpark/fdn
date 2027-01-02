#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
suite=${1:-all}
# Keep the 100-worker case in the race suite. Give the full fleet a separate
# race run in stress so it never shares the package's unit-test deadline.
fleet_scale='^TestAutomaticFleet$/^1000$'
case "$suite" in
  static)
    test -z "$(gofmt -l guidance.go guidance_test.go cmd internal tests tools)"
    go mod verify
    go run ./tools/history --check
    client_deps=$(go list -deps ./cmd/agent-cli ./cmd/agent-service ./cmd/agent-identity ./mobile)
    if grep -Fxq 'github.com/thtpark/fdn/internal/history/archive' <<< "$client_deps"; then
      echo 'Client build unexpectedly imports the server history archive' >&2
      exit 1
    fi
    go run ./tools/protocol --check
    go vet ./...
    go build ./cmd/...
    for target in linux/amd64 linux/arm64 darwin/arm64; do
      CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" go build ./cmd/...
    done
    bash -n scripts/test.sh
    bash -n scripts/confirm-publication.sh
    sh -n scripts/install.sh
    for script in scripts/dev-agent.sh scripts/agent-cli.sh scripts/agent-service.sh scripts/agent-identity.sh; do sh -n "$script"; done
    ;;
  unit)
    go test -count=1 -v -timeout=3m -run "$fleet_scale" ./internal/foundation
    # Go applies this deadline to each entire package. The Foundation suite
    # alone can exceed 15 minutes with race instrumentation on hosted runners.
    # Verify the candidate's required fault cases against this exact run.
    go test -race -count=1 -timeout=30m -json -skip "$fleet_scale" . ./internal/... ./mobile/... ./tools/... ./tests/scenario ./tests/fixtureprovider | \
      go run ./tools/history --check --test-events
    ;;
  integration) go test -race -count=1 -timeout=15m -tags=integration ./tests/integration ;;
  e2e) go test -count=1 -tags=e2e ./tests/e2e ;;
  stress)
    go test -race -count=1 -tags=stress ./tests/stress
    go test -race -count=1 -v -timeout=30m -run "$fleet_scale" ./internal/foundation
    ;;
  all)
    for selected in static unit integration e2e stress; do bash scripts/test.sh "$selected"; done
    ;;
  *) printf '%s\n' 'Use static, unit, integration, e2e, stress, or all.' >&2; exit 2 ;;
esac
