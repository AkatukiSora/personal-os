#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
install_dir="${RUNNER_TEMP:-${TMPDIR:-/tmp}}"
atlas_url="$(python3 -c 'import json, pathlib, sys; print(json.loads(pathlib.Path(sys.argv[1]).read_text())["atlas"]["url"])' "$root/scripts/ci/tool-pins.json")"
atlas_sha="$(python3 -c 'import json, pathlib, sys; print(json.loads(pathlib.Path(sys.argv[1]).read_text())["atlas"]["binary_sha256"])' "$root/scripts/ci/tool-pins.json")"
atlas_path="$install_dir/atlas"

curl --fail --silent --show-error --location "$atlas_url" --output "$atlas_path"
printf '%s  %s\n' "$atlas_sha" "$atlas_path" | sha256sum --check --status
chmod 0755 "$atlas_path"
if [[ -n "${GITHUB_PATH:-}" ]]; then
  printf '%s\n' "$install_dir" >> "$GITHUB_PATH"
fi
