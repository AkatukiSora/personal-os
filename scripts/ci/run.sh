#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
cd "$root"
export GOTOOLCHAIN=local
export GOWORK=off
export GOFLAGS=-mod=readonly
export CGO_ENABLED=1
export GOMAXPROCS=2
export LC_ALL=C

unset PERSONAL_OS_EVIDENCE_STEP PERSONAL_OS_EVIDENCE_ACTION PERSONAL_OS_EVIDENCE_EXIT \
  PERSONAL_OS_EVIDENCE_HOOK_PATH PERSONAL_OS_EVIDENCE_HOOK_SHA256
python3 "$script_dir/evidence.py" runner-init >/dev/null

record() {
  local step="$1" action="$2"
  if [[ "$#" == 3 ]]; then
    PERSONAL_OS_EVIDENCE_STEP="$step" PERSONAL_OS_EVIDENCE_ACTION="$action" \
      PERSONAL_OS_EVIDENCE_EXIT="$3" python3 "$script_dir/evidence.py" runner-step >/dev/null
  else
    PERSONAL_OS_EVIDENCE_STEP="$step" PERSONAL_OS_EVIDENCE_ACTION="$action" \
      python3 "$script_dir/evidence.py" runner-step >/dev/null
  fi
}

record_hook() {
  local hook_path="$1" action="$2" digest="$3"
  if [[ "$#" == 4 ]]; then
    PERSONAL_OS_EVIDENCE_HOOK_PATH="$hook_path" PERSONAL_OS_EVIDENCE_ACTION="$action" \
      PERSONAL_OS_EVIDENCE_HOOK_SHA256="$digest" PERSONAL_OS_EVIDENCE_EXIT="$4" \
      python3 "$script_dir/evidence.py" runner-hook >/dev/null
  else
    PERSONAL_OS_EVIDENCE_HOOK_PATH="$hook_path" PERSONAL_OS_EVIDENCE_ACTION="$action" \
      PERSONAL_OS_EVIDENCE_HOOK_SHA256="$digest" python3 "$script_dir/evidence.py" runner-hook >/dev/null
  fi
}

run_step() {
  local name="$1"
  shift
  record "$name" run
  if "$@" >/dev/null 2>&1; then
    record "$name" pass 0
  else
    local result=$?
    record "$name" fail "$result"
    printf 'E_RUNNER_STEP\n' >&2
    return "$result"
  fi
}

check_gofmt() {
  local unformatted
  if ! unformatted="$(gofmt -l . 2>/dev/null)"; then
    printf 'E_GOFMT_UNAVAILABLE\n' >&2
    return 69
  fi
  if [[ -n "$unformatted" ]]; then
    printf 'E_GOFMT\n' >&2
    return 1
  fi
}

check_linter_version() {
  local version
  if ! version="$(golangci-lint version 2>&1)"; then
    printf 'E_LINTER_UNAVAILABLE\n' >&2
    return 69
  fi
  if ! grep -Eq '(^|[^0-9])v?2\.15\.0([^0-9]|$)' <<< "$version"; then
    printf 'E_PIN_UNAVAILABLE\n' >&2
    return 69
  fi
}

is_allowed_poc() {
  case "$1" in
    dependency-audit|data|delivery|wire|identity) return 0 ;;
    *) return 1 ;;
  esac
}

poc_exists() {
  [[ -f "$root/experiments/$1/go.mod" ]]
}

poc_ids=()
for module in "$root"/experiments/*; do
  [[ -d "$module" ]] || continue
  poc="${module##*/}"
  if ! is_allowed_poc "$poc"; then
    printf 'E_POC_SCHEMA\n' >&2
    exit 64
  fi
  if [[ ! -f "$module/go.mod" || ! -f "$module/cases.json" || ! -f "$module/README.md" ]] || ! find "$module" -type f -name '*_test.go' -print -quit 2>/dev/null | grep -q .; then
    printf 'E_POC_INCOMPLETE\n' >&2
    exit 66
  fi
done
for poc in dependency-audit data delivery wire identity; do
  if poc_exists "$poc"; then
    poc_ids+=("$poc")
  fi
done

run_step gofmt check_gofmt
run_step go-vet-root go vet ./...
for poc in "${poc_ids[@]}"; do
  run_step "go-vet-$poc" bash -c 'cd "$1" && go vet ./...' _ "$root/experiments/$poc"
done
run_step golangci-lint-version check_linter_version
run_step golangci-lint golangci-lint run
run_step go-build-root go build ./...
for poc in "${poc_ids[@]}"; do
  run_step "go-build-$poc" bash -c 'cd "$1" && go build ./...' _ "$root/experiments/$poc"
done

if [[ -d "$root/tests/walking_skeleton" ]]; then
  run_step bootstrap-postgres bash "$script_dir/bootstrap-postgres.sh"
  run_step strict-wave1 bash "$script_dir/check.sh" strict-wave1
else
  run_step unit bash "$script_dir/check.sh" unit
  run_step bootstrap-postgres bash "$script_dir/bootstrap-postgres.sh"
  run_step runtime-smoke bash "$script_dir/check.sh" runtime-smoke

  declare -A suite_directories=(
    [integration]=walking_skeleton
    [contracts]=contracts
    [storage]=persistence
    [oidc]=oidc
    [credentials]=credentials
    [authorization]=authorization
    [registration]=registration
    [messaging]=messaging
    [commands]=commands
    [ingestion]=ingestion
    [scheduling]=scheduling
    [execution]=execution
    [notification]=notification
    [license]=licensing
  )
  suite_order=(contracts storage oidc credentials authorization registration messaging commands ingestion scheduling execution notification license integration)
  for suite in "${suite_order[@]}"; do
    directory="${suite_directories[$suite]}"
    if [[ -d "$root/tests/$directory" ]]; then
      run_step "$suite" bash "$script_dir/check.sh" "$suite"
    else
      printf 'not_implemented: %s\n' "$suite"
    fi
  done
  if [[ ! -d "$root/tests/licensing" ]]; then
    shopt -s nullglob
    checks=("$root"/scripts/checks/*.sh)
    shopt -u nullglob
    if ((${#checks[@]} == 0)); then
      printf 'not_implemented: check scripts\n'
    else
      for check in "${checks[@]}"; do
        if [[ -L "$check" || ! -f "$check" ]]; then
          printf 'E_LICENSE_PATH\n' >&2
          exit 66
        fi
        if ! digest="$(sha256sum < "$check" 2>/dev/null | cut -d ' ' -f 1)" || [[ ! "$digest" =~ ^[0-9a-f]{64}$ ]]; then
          printf 'E_LICENSE_DIGEST\n' >&2
          exit 69
        fi
        relative_path="${check#"$root"/}"
        record_hook "$relative_path" run "$digest"
        if bash "$check" >/dev/null 2>&1; then
          record_hook "$relative_path" pass "$digest" 0
        else
          result=$?
          record_hook "$relative_path" fail "$digest" "$result"
          printf 'E_LICENSE_FAILED\n' >&2
          if [[ "$result" -eq 124 ]]; then
            exit 124
          fi
          exit 1
        fi
      done
    fi
  fi
  for poc in "${poc_ids[@]}"; do
    run_step "poc:$poc" bash "$script_dir/check.sh" poc "$poc"
  done
fi
