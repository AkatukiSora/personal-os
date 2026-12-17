#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
image="${1:-personal-os:ci}"
notice_file="$root/third_party_notices.json"
component_version="${GITHUB_SHA:-working-tree}"
artifact_root="${RUNNER_TEMP:-${TMPDIR:-/tmp}}"

for tool in docker go go-licenses python3 syft; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'required image build tool is unavailable: %s\n' "$tool" >&2
    exit 69
  fi
done
if [[ -e "$notice_file" ]]; then
  printf 'third-party notices output already exists\n' >&2
  exit 1
fi
artifact_dir="$(mktemp -d "${artifact_root%/}/personal-os-image.XXXXXX")"
cleanup() {
  local status=$?
  trap - EXIT
  rm -f -- "$notice_file"
  exit "$status"
}
trap cleanup EXIT

python3 "$root/scripts/licenses/licenses.py" build \
  --module-dir "$root" \
  --package ./cmd/personal-os \
  --component-name personal-os \
  --component-version "$component_version" \
  --kind container-image \
  --out "$notice_file"

docker build --pull --platform linux/amd64 \
  --build-arg "OCI_REVISION=$component_version" \
  --tag "$image" \
  --file "$root/Dockerfile" \
  "$root"
syft "$image" --scope squashed --output "spdx-json=$artifact_dir/personal-os-image.spdx.json"
install -m 0644 "$notice_file" "$artifact_dir/THIRD_PARTY_NOTICES.json"

if [[ -n "${GITHUB_OUTPUT:-}" ]]; then
  printf 'sbom=%s\nnotices=%s\n' \
    "$artifact_dir/personal-os-image.spdx.json" \
    "$artifact_dir/THIRD_PARTY_NOTICES.json" >> "$GITHUB_OUTPUT"
fi
printf 'Image built and scanned: %s\n' "$image"
