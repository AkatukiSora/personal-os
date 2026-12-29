#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"

if (($# == 2)) && [[ "$1" == poc ]]; then
  case "$2" in
    dependency-audit|data|identity)
      cd "$root/experiments/$2"
      exec go test -race -count=1 ./...
      ;;
  esac
fi
if (($# != 0)); then
  printf 'usage: %s [poc dependency-audit|data|identity]\n' "${BASH_SOURCE[0]}" >&2
  exit 64
fi

cd "$root"
go list ./... | grep -v -E '/internal/(planning|notification)/postgres$' | xargs go test -race -count=1
