#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
cd "$root"
export GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=readonly CGO_ENABLED=1 GOMAXPROCS=2 LC_ALL=C

bash "$script_dir/bootstrap-postgres.sh"
atlas migrate apply --env migration
bash "$script_dir/runtime-smoke.sh"

unformatted="$(gofmt -l .)"
if [[ -n "$unformatted" ]]; then
  printf 'Go files need gofmt:\n%s\n' "$unformatted" >&2
  exit 1
fi
golangci-lint run
go vet ./...
bash "$script_dir/check.sh"
go build ./cmd/personal-os
bash scripts/checks/licenses.sh
