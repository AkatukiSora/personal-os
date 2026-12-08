#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
pins_file="$script_dir/tool-pins.json"
pin_data="$(python3 -c '
import json
import re
import sys

with open(sys.argv[1], encoding="utf-8") as source:
    pins = json.load(source)
pin = pins.get("syft")
fields = {"version", "url", "archive_sha256", "binary_sha256", "license", "owner"}
if not isinstance(pin, dict) or set(pin) != fields:
    raise SystemExit("E_SYFT_PIN")
version = pin["version"]
if not isinstance(version, str) or not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", version):
    raise SystemExit("E_SYFT_PIN")
asset_version = version.removeprefix("v")
expected_url = f"https://github.com/anchore/syft/releases/download/{version}/syft_{asset_version}_linux_amd64.tar.gz"
if pin["url"] != expected_url or pin["license"] != "Apache-2.0":
    raise SystemExit("E_SYFT_PIN")
for field in ("archive_sha256", "binary_sha256"):
    if not isinstance(pin[field], str) or not re.fullmatch(r"[0-9a-f]{64}", pin[field]):
        raise SystemExit("E_SYFT_PIN")
if not isinstance(pin["owner"], str) or not pin["owner"].strip():
    raise SystemExit("E_SYFT_PIN")
print("\t".join(pin[field] for field in ("version", "url", "archive_sha256", "binary_sha256")))
' "$pins_file")"
IFS=$'\t' read -r version url archive_sha256 binary_sha256 <<< "$pin_data"

runner_temp="${RUNNER_TEMP:?RUNNER_TEMP is required}"
github_path="${GITHUB_PATH:?GITHUB_PATH is required}"
work_dir="$(mktemp -d "${runner_temp%/}/syft-install.XXXXXX")"
trap 'rm -rf -- "$work_dir"' EXIT

curl --fail --location --silent --show-error \
  --output "$work_dir/syft.tar.gz" "$url"
if ! printf '%s  %s\n' "$archive_sha256" "$work_dir/syft.tar.gz" | sha256sum --check --status; then
  printf 'E_SYFT_ARCHIVE_HASH\n' >&2
  exit 69
fi

tar -xzf "$work_dir/syft.tar.gz" -C "$work_dir" syft LICENSE
if [[ ! -f "$work_dir/syft" || -L "$work_dir/syft" || ! -f "$work_dir/LICENSE" || -L "$work_dir/LICENSE" ]]; then
  printf 'E_SYFT_ARCHIVE_CONTENTS\n' >&2
  exit 69
fi
if ! printf '%s  %s\n' "$binary_sha256" "$work_dir/syft" | sha256sum --check --status; then
  printf 'E_SYFT_BINARY_HASH\n' >&2
  exit 69
fi

install_dir="$runner_temp/syft-$version"
mkdir -p "$install_dir"
install -m 0755 "$work_dir/syft" "$install_dir/syft"
install -m 0644 "$work_dir/LICENSE" "$install_dir/LICENSE"
printf '%s\n' "$install_dir" >> "$github_path"
