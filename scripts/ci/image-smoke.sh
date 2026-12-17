#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd -- "$script_dir/../.." && pwd)"
cd "$root"
image="${1:-personal-os:ci}"
: "${PERSONAL_OS_MIGRATOR_DSN:?required synthetic migrator DSN}"
: "${PERSONAL_OS_TEST_DSN:?required synthetic runtime DSN}"
: "${PERSONAL_OS_TEST_ADMIN_DSN:?required synthetic admin DSN}"

for tool in atlas curl docker openssl psql python3 sudo; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'required image smoke tool is unavailable: %s\n' "$tool" >&2
    exit 69
  fi
done

scratch_root="${TMPDIR:-/tmp}"
tmpdir="$(mktemp -d "${scratch_root%/}/personal-os-image-smoke.XXXXXX")"
container_name="personal-os-image-smoke-$$"
smoke_database="personal_os_image_smoke_$$"
database_created=0
oidc_pid=""
base_container=""
cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$oidc_pid" ]]; then
    if kill -0 "$oidc_pid" 2>/dev/null && ! kill "$oidc_pid"; then
      printf 'synthetic OIDC process cleanup failed\n' >&2
      status=1
    fi
    if wait "$oidc_pid"; then
      :
    else
      local wait_status=$?
      if [[ "$wait_status" -ne 143 ]]; then
        status="$wait_status"
      fi
    fi
  fi
  if docker container inspect "$container_name" >/dev/null 2>&1; then
    if ! docker rm --force "$container_name" >/dev/null; then
      printf 'web container cleanup failed\n' >&2
      status=1
    fi
  fi
  if [[ -n "$base_container" ]] && docker container inspect "$base_container" >/dev/null 2>&1; then
    if ! docker rm --force "$base_container" >/dev/null; then
      printf 'base image inspection container cleanup failed\n' >&2
      status=1
    fi
  fi
  if [[ "$database_created" == 1 ]]; then
    if python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN \
      psql -X -v ON_ERROR_STOP=1 -q -c "DROP DATABASE IF EXISTS \"$smoke_database\""; then
      database_created=0
    else
      printf 'synthetic image-smoke database cleanup failed\n' >&2
      status=1
    fi
  fi
  if ! sudo chown -R "$(id -u):$(id -g)" "$tmpdir"; then
    printf 'image smoke temporary directory ownership reset failed\n' >&2
    status=1
  fi
  if ! rm -rf -- "$tmpdir"; then
    printf 'image smoke temporary directory cleanup failed\n' >&2
    status=1
  fi
  exit "$status"
}
trap cleanup EXIT

image_user="$(docker image inspect --format '{{.Config.User}}' "$image")"
if [[ "$image_user" != "65532:65532" ]]; then
  printf 'image user does not match the non-root runtime contract\n' >&2
  exit 1
fi

docker run --rm --read-only --user 65532:65532 "$image" -version >/dev/null
mkdir -m 0755 "$tmpdir/migrations"
sudo chown 65532:65532 "$tmpdir/migrations"
docker run --rm --read-only --user 65532:65532 \
  --mount "type=bind,source=$tmpdir/migrations,target=/migrations" \
  "$image" migrations export /migrations
python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_TEST_ADMIN_DSN \
  psql -X -v ON_ERROR_STOP=1 -q \
  -c "CREATE DATABASE \"$smoke_database\" OWNER personal_os_migrator"
database_created=1
smoke_migrator_dsn="$(python3 -c 'import os,sys,urllib.parse; dsn=urllib.parse.urlsplit(os.environ["PERSONAL_OS_MIGRATOR_DSN"]); print(urllib.parse.urlunsplit((dsn.scheme,dsn.netloc,"/"+sys.argv[1],dsn.query,dsn.fragment)))' "$smoke_database")"
smoke_runtime_dsn="$(python3 -c 'import os,sys,urllib.parse; dsn=urllib.parse.urlsplit(os.environ["PERSONAL_OS_TEST_DSN"]); print(urllib.parse.urlunsplit((dsn.scheme,dsn.netloc,"/"+sys.argv[1],dsn.query,dsn.fragment)))' "$smoke_database")"
smoke_admin_dsn="$(python3 -c 'import os,sys,urllib.parse; dsn=urllib.parse.urlsplit(os.environ["PERSONAL_OS_TEST_ADMIN_DSN"]); print(urllib.parse.urlunsplit((dsn.scheme,dsn.netloc,"/"+sys.argv[1],dsn.query,dsn.fragment)))' "$smoke_database")"
PERSONAL_OS_IMAGE_SMOKE_ADMIN_DSN="$smoke_admin_dsn" \
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_IMAGE_SMOKE_ADMIN_DSN \
  psql -X -v ON_ERROR_STOP=1 -q \
  -c "GRANT CONNECT ON DATABASE \"$smoke_database\" TO personal_os_runtime; GRANT USAGE ON SCHEMA public TO personal_os_runtime"
PERSONAL_OS_MIGRATOR_DSN="$smoke_migrator_dsn" \
  atlas migrate apply --env migration --dir "file://$tmpdir/migrations"
PERSONAL_OS_MIGRATOR_DSN="$smoke_migrator_dsn" \
  atlas migrate apply --env migration --dir "file://$tmpdir/migrations"
if ! PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN="$smoke_runtime_dsn" \
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN \
  psql -X -v ON_ERROR_STOP=1 -q \
  -c "INSERT INTO public.captures (id, body) VALUES ('00000000-0000-0000-0000-000000000001', 'image-smoke')" \
  >/dev/null; then
  printf 'runtime role could not insert into the migrated capture table\n' >&2
  exit 1
fi
selected="$(PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN="$smoke_runtime_dsn" \
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN \
  psql -X -v ON_ERROR_STOP=1 -At \
  -c "SELECT body FROM public.captures WHERE id = '00000000-0000-0000-0000-000000000001'")"
if [[ "$selected" != "image-smoke" ]]; then
  printf 'runtime role could not read back its inserted capture\n' >&2
  exit 1
fi
if PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN="$smoke_runtime_dsn" \
  python3 "$script_dir/with-postgres-dsn.py" PERSONAL_OS_IMAGE_SMOKE_RUNTIME_DSN \
  psql -X -v ON_ERROR_STOP=1 -q \
  -c "UPDATE public.captures SET body = 'unexpected' WHERE id = '00000000-0000-0000-0000-000000000001'" \
  >/dev/null 2>&1; then
  printf 'runtime role unexpectedly updated a migrated capture\n' >&2
  exit 1
fi

base_container="$(docker create "$image")"
docker cp "$base_container:/etc/ssl/certs/ca-certificates.crt" "$tmpdir/base-ca.crt"
docker rm "$base_container" >/dev/null
base_container=""
if [[ ! -s "$tmpdir/base-ca.crt" ]]; then
  printf 'image CA certificate bundle is empty\n' >&2
  exit 1
fi
openssl req -x509 -newkey rsa:2048 -nodes \
  -keyout "$tmpdir/oidc.key" -out "$tmpdir/oidc.crt" -days 1 \
  -subj /CN=127.0.0.1 -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1
python3 -c 'import pathlib,sys; pathlib.Path(sys.argv[3]).write_bytes(pathlib.Path(sys.argv[1]).read_bytes()+b"\n"+pathlib.Path(sys.argv[2]).read_bytes())' \
  "$tmpdir/base-ca.crt" "$tmpdir/oidc.crt" "$tmpdir/ca-bundle.crt"
chmod 0444 "$tmpdir/ca-bundle.crt"
python3 "$script_dir/fake-oidc.py" \
  "$tmpdir/oidc.crt" "$tmpdir/oidc.key" "$tmpdir/oidc.port" \
  >"$tmpdir/fake-oidc.log" 2>&1 &
oidc_pid=$!
for _ in {1..30}; do
  if [[ -s "$tmpdir/oidc.port" ]]; then
    break
  fi
  sleep 1
done
if [[ ! -s "$tmpdir/oidc.port" ]]; then
  printf 'synthetic OIDC endpoint did not start\n' >&2
  exit 1
fi
issuer="https://127.0.0.1:$(<"$tmpdir/oidc.port")/issuer/"
curl --fail --silent --show-error --cacert "$tmpdir/oidc.crt" \
  --output /dev/null "${issuer}.well-known/openid-configuration"

mkdir -m 0755 "$tmpdir/secrets" "$tmpdir/config"
python3 -c 'import os,pathlib,sys; p=pathlib.Path(sys.argv[1]); values={"database_url":os.environ["PERSONAL_OS_TEST_DSN"],"client_secret":"ci-only-synthetic","csrf_key":"0123456789abcdefghijklmnopqrstuv"}; [(p/name).write_text(value,encoding="utf-8") for name,value in values.items()]' \
  "$tmpdir/secrets"
chmod 0440 "$tmpdir/secrets"/*
sudo chown 65532:65532 "$tmpdir/secrets" "$tmpdir/secrets"/*
chmod 0555 "$tmpdir/secrets"
python3 -c 'import json,pathlib,sys; value={"listen_addr":"127.0.0.1:18080","database_url_file":"/run/secrets/runtime/database_url","issuer":sys.argv[2],"client_id":"personal-os-ci","redirect_url":"https://personal-os.example.test/auth/callback","owner_subject":"ci-owner","client_secret_file":"/run/secrets/runtime/client_secret","csrf_key_file":"/run/secrets/runtime/csrf_key"}; (pathlib.Path(sys.argv[1]) / "config.json").write_text(json.dumps(value),encoding="utf-8")' \
  "$tmpdir/config" "$issuer"
chmod 0444 "$tmpdir/config/config.json"
chmod 0555 "$tmpdir/config"

if ! docker run --detach --name "$container_name" --network host \
  --read-only --user 65532:65532 --tmpfs /tmp:rw,noexec,nosuid,size=16m \
  --env PERSONAL_OS_CONFIG_FILE=/etc/personal-os/config.json \
  --env SSL_CERT_FILE=/tmp/ca-bundle.crt \
  --mount "type=bind,source=$tmpdir/secrets,target=/run/secrets/runtime,readonly" \
  --mount "type=bind,source=$tmpdir/config,target=/etc/personal-os,readonly" \
  --mount "type=bind,source=$tmpdir/ca-bundle.crt,target=/tmp/ca-bundle.crt,readonly" \
  "$image" serve >/dev/null; then
  printf 'web container failed to start\n' >&2
  exit 1
fi

status=""
for _ in {1..30}; do
  status="$(curl --silent --show-error --output /dev/null --write-out '%{http_code}' \
    --max-time 3 http://127.0.0.1:18080/ 2>/dev/null)" || status=""
  if [[ "$status" == "200" ]]; then
    break
  fi
  sleep 1
done
if [[ "$status" != "200" ]]; then
  printf 'web container did not serve the synthetic unauthenticated page\n' >&2
  docker logs --tail 20 "$container_name" >&2
  exit 1
fi
printf 'Image startup, CA trust, 0440 secrets, embedded migration export/apply, and read-only rootfs passed.\n'
