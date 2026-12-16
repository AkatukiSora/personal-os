#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
cd "$root"

go_binary="$(command -v go)"
if ! command -v go-licenses >/dev/null 2>&1; then
  go_path="$("$go_binary" env GOPATH)"
  install_dir="${GOBIN:-${go_path%%:*}/bin}"
  if [[ -x "$install_dir/go-licenses" ]]; then
    PATH="$install_dir:$PATH"
    export PATH
  else
    printf 'E_LICENSE_TOOL_UNAVAILABLE\n' >&2
    exit 69
  fi
fi

python3 -m unittest scripts/licenses/test_licenses.py
output_dir="$(mktemp -d "${TMPDIR:-/tmp}/personal-os-licenses.XXXXXX")"
trap 'rm -rf -- "$output_dir"' EXIT

build_and_validate() {
  local module_dir="$1" component_name="$2" package="$3" output="$4"
  python3 scripts/licenses/licenses.py build \
    --module-dir "$module_dir" \
    --package "$package" \
    --component-name "$component_name" \
    --component-version working-tree \
    --kind backend \
    --out "$output"
  python3 scripts/licenses/licenses.py validate "$output"
}

build_and_validate "$root" personal-os ./cmd/personal-os "$output_dir/root.json"
for poc in dependency-audit data delivery wire identity; do
  module_dir="$root/experiments/$poc"
  if [[ -f "$module_dir/go.mod" ]]; then
    build_and_validate "$module_dir" "personal-os-experiment-$poc" . "$output_dir/$poc.json"
  fi
done
