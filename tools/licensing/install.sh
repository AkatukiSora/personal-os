#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
pins_file="$root/scripts/ci/tool-pins.json"
pin_data="$(python3 -c '
import json
import re
import sys

with open(sys.argv[1], encoding="utf-8") as source:
    pins = json.load(source)
pin = pins.get("go_licenses")
fields = {"module", "version", "url", "zip_sha256", "license", "owner"}
if not isinstance(pin, dict) or set(pin) != fields:
    raise SystemExit("E_LICENSE_PIN")
module, version = pin["module"], pin["version"]
if module != "github.com/google/go-licenses/v2" or version != "v2.0.1":
    raise SystemExit("E_LICENSE_PIN")
url = f"https://proxy.golang.org/{module}/@v/{version}.zip"
if pin["url"] != url or pin["license"] != "Apache-2.0":
    raise SystemExit("E_LICENSE_PIN")
if not isinstance(pin["zip_sha256"], str) or not re.fullmatch(r"[0-9a-f]{64}", pin["zip_sha256"]):
    raise SystemExit("E_LICENSE_PIN")
artifacts = pins.get("verified_artifacts")
expected = {"name": "go-licenses-v2.0.1-module-zip", "url": url, "sha256": pin["zip_sha256"]}
if not isinstance(artifacts, list) or expected not in artifacts:
    raise SystemExit("E_LICENSE_PIN")
print("\t".join((module, version, url, pin["zip_sha256"])))
' "$pins_file")"
IFS=$'\t' read -r module version url zip_sha256 <<< "$pin_data"
go_binary="$(command -v go)"

if [[ -n "${GITHUB_PATH:-}" ]]; then
  runner_temp="${RUNNER_TEMP:?RUNNER_TEMP is required when GITHUB_PATH is set}"
  install_dir="$runner_temp/go-licenses-$version/bin"
else
  go_path="$("$go_binary" env GOPATH)"
  install_dir="${GOBIN:-${go_path%%:*}/bin}"
fi
mkdir -p "$install_dir"

export GOPROXY=https://proxy.golang.org
export GOSUMDB=sum.golang.org
export GONOPROXY=
export GONOSUMDB=
export GOPRIVATE=
export GOINSECURE=
export GOWORK=off
export GOTOOLCHAIN=local

download_metadata="$("$go_binary" mod download -json "${module}@${version}")"
module_zip="$(python3 -c '
import json
import sys

metadata = json.load(sys.stdin)
if metadata.get("Path") != sys.argv[1] or metadata.get("Version") != sys.argv[2]:
    raise SystemExit("E_LICENSE_DOWNLOAD")
zip_path = metadata.get("Zip")
if not isinstance(zip_path, str) or not zip_path:
    raise SystemExit("E_LICENSE_DOWNLOAD")
print(zip_path)
' "$module" "$version" <<< "$download_metadata")"
if [[ ! -f "$module_zip" || -L "$module_zip" ]]; then
  printf 'E_LICENSE_DOWNLOAD\n' >&2
  exit 69
fi
if ! printf '%s  %s\n' "$zip_sha256" "$module_zip" | sha256sum --check --status; then
  printf 'E_LICENSE_ARCHIVE_HASH\n' >&2
  exit 69
fi

if ! GOBIN="$install_dir" GOFLAGS=-mod=mod \
  "$go_binary" install "${module}@${version}"; then
  printf 'E_LICENSE_INSTALL\n' >&2
  exit 69
fi

binary="$install_dir/go-licenses"
if [[ ! -f "$binary" || -L "$binary" ]]; then
  printf 'E_LICENSE_BINARY\n' >&2
  exit 69
fi
if ! module_info="$("$go_binary" version -m "$binary")"; then
  printf 'E_LICENSE_VERSION\n' >&2
  exit 69
fi
if ! printf '%s\n' "$module_info" | awk -F '\t' -v module="$module" -v version="$version" \
  '$2 == "mod" && $3 == module && $4 == version { found++ } END { exit found == 1 ? 0 : 1 }'; then
  printf 'E_LICENSE_VERSION\n' >&2
  exit 69
fi

if [[ -n "${GITHUB_PATH:-}" ]]; then
  printf '%s\n' "$install_dir" >> "$GITHUB_PATH"
else
  printf 'go-licenses installed at %s\n' "$binary"
fi
