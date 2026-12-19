# Web アプリの開発

Web アプリは OIDC で本人を確認し、Capture を PostgreSQL に保存して一覧表示するほか、Google Calendar の接続・取得・対象選択・予定と取得状態の確認を提供する。Capture は平文で保存される。Capture 画面では検索・削除を提供せず、保存した内容はデータベースに残る。Android のオフライン保存は後続段階の機能である。

## 必要なもの

- `go.mod` に記載された Go バージョン
- PostgreSQL
- Atlas Community Edition v1.4.0
- 既存 OIDC IdP に登録済みの Web client

## PostgreSQL

アプリ用データベースに `personal_os_migrator` と `personal_os_runtime` を分けて用意する。migration role には migration 実行に必要な DDL 権限だけを与える。runtime role には `public` schema の使用と `captures` の `SELECT`・`INSERT` だけを与え、role/DB/schema の作成権限を与えない。

Atlas は migration role の接続先を `PERSONAL_OS_MIGRATOR_DSN` から読み取る。migration を適用する前に、この環境変数を設定する。

```bash
atlas migrate apply --env migration
```

Atlas は `atlas.hcl` の versioned SQL migration を適用する。実行中のアプリは runtime role の接続先を秘密ファイルから読み取る。

## OIDC と秘密ファイル

`PERSONAL_OS_CONFIG_FILE` は JSON 設定ファイルを指す。相対ファイルパスは設定ファイルのあるディレクトリから解決される。

```json
{
  "listen_addr": "127.0.0.1:8080",
  "database_url_file": "secrets/database-url",
  "issuer": "https://idp.example.test/application/o/personal-os/",
  "client_id": "personal-os-web",
  "redirect_url": "https://personal-os.example.test/auth/callback",
  "owner_subject": "configured-oidc-subject",
  "client_secret_file": "secrets/client-secret",
  "csrf_key_file": "secrets/csrf-key"
}
```

`issuer` と `owner_subject` の組で本人を固定する。メール一致や初回ログインから owner を作らない。redirect URL は HTTPS の `/auth/callback` に固定する。OIDC discovery と token endpoint も HTTPS が必要である。

`database-url` には PostgreSQL 接続 URL、`client-secret` には IdP で発行した client secret を保存する。CSRF key は改行なしの32バイトで生成する。秘密ファイルは通常ファイルとし、owner-read を必須にする。owner-write は許可する。group-read は file の GID が process の effective GID と一致する場合だけ許可し、group-write/execute、owner-execute、other の全権限は拒否する。Kubernetes Secret の projected symlink は、open 後に検査される実体がこの条件を満たせば利用できる。設定 JSON と秘密ファイルを同じ専用ディレクトリに置く場合は、そのディレクトリを作業場所にする。

```bash
cd /path/to/personal-os-config
umask 077
mkdir -m 0700 -p secrets
openssl rand -out secrets/csrf-key 32
chmod 0600 secrets/database-url secrets/client-secret secrets/csrf-key
```

設定値は対応する環境変数で上書きできる: `PERSONAL_OS_LISTEN_ADDR`、`PERSONAL_OS_DATABASE_URL_FILE`、`PERSONAL_OS_ISSUER`、`PERSONAL_OS_CLIENT_ID`、`PERSONAL_OS_REDIRECT_URL`、`PERSONAL_OS_OWNER_SUBJECT`、`PERSONAL_OS_CLIENT_SECRET_FILE`、`PERSONAL_OS_CSRF_KEY_FILE`。

## Google Calendar ソース接続

Google Calendar 接続は既定で無効であり、既存の段階1設定のまま起動できる。有効にする場合は設定 JSON に次の field を追加する。

```json
{
  "google_calendar_enabled": true,
  "google_oauth_client_file": "secrets/google-oauth-client.json",
  "google_token_keyring_file": "secrets/google-token-keyring.json",
  "google_redirect_url": "https://personal-os.sora-lab.dev/settings/sources/google/callback"
}
```

`google_oauth_client_file` は Google Cloud から取得した Web client JSON を指す。アプリは `web.client_id` と `web.client_secret` だけを読み、JSON 内の endpoint は使わない。`google_token_keyring_file` は次の形式にし、鍵には独立した32-byteのランダム値を64桁のhexで指定する。

```json
{
  "active_key_id": "calendar-v1",
  "keys": {
    "calendar-v1": "<64桁のランダムhex>"
  }
}
```

鍵と client secret は設定 JSON や環境変数に書かず、秘密ファイルに保存する。Google Calendar が無効な場合、アプリはこれらのファイルを読み込まない。ファイルには既存の秘密ファイルと同じ権限検査が適用される。環境変数 `PERSONAL_OS_GOOGLE_CALENDAR_ENABLED`、`PERSONAL_OS_GOOGLE_OAUTH_CLIENT_FILE`、`PERSONAL_OS_GOOGLE_TOKEN_KEYRING_FILE`、`PERSONAL_OS_GOOGLE_REDIRECT_URL` で対応する設定を上書きできる。

鍵を切り替える間は、旧 `active_key_id` のプロセスを停止してから新しい設定で起動する。異なる active key のプロセスを並行稼働させると、資格情報が旧鍵で再暗号化される可能性がある。

ログイン後に `/settings/sources` を開くと、Google Calendar ソースを追加・再同意・停止・切断・削除できる。Google 接続は Personal OS のログインには使わない。停止は資格情報を保持し、切断は Personal OS 内の資格情報を削除するが、Google 側の許可は取り消さない。ソース削除は確認後に保存データも削除する。自動取得の周期・対象・失敗時の扱いは [Google Calendar の予定取得](calendar-sources.md) を参照する。

## 起動と HTTPS

```bash
export PERSONAL_OS_CONFIG_FILE=/path/to/personal-os-config/personal-os.json
go run ./cmd/personal-os serve
```

`serve` は設定済みの address で HTTP を待ち受ける。ブラウザから使う場合は HTTPS reverse proxy の内側に置き、OIDC redirect URL と外部公開 URL を一致させる。session/CSRF cookie は Secure 属性付きであり、平文 HTTP ではブラウザが送信しない。配備設定や実環境での IdP client 作成はこのリポジトリには含まれない。

## ログ

`serve` は JSON のログを1行1 event で標準出力に書く。level は環境変数 `PERSONAL_OS_LOG_LEVEL`（`debug`、`info`、`warn`、`error`。未設定は `info`）で選び、起動時に1度だけ読む。起動の失敗、Google 接続の失敗、取込の停止の調べ方と、ログの限界は [運用ログ](logging.md) を参照する。

## Container image と migration export

Web image は amd64 向けの distroless image で、UID/GID `65532` で起動する。image には Web binary、CA certificates、Go module 依存の third-party notices を含める。Atlas は同梱しない。

```bash
personal-os migrations export /migrations
```

このコマンドは binary に embed された SQL migration と `atlas.sum` を指定 directory に書き出す。出力先は UID/GID `65532` から書き込み可能にする。Kubernetes Pod では `fsGroup: 65532` を指定した `emptyDir` を mount して使う。migration 実行環境はこの directory を読み取り、Atlas を別途実行できる。

Pull request では image を build し、UID/GID `65532`・read-only root filesystem で `-version` を実行する。GHCR には push しない。`main` への push では、同じ commit SHA の `go` と `docs` workflow が成功した後に限り `ghcr.io/akatukisora/personal-os:sha-<full-commit-sha>` を公開する。Syft による SBOM（`squashed` scope）は workflow artifact として保存し、Go module 依存の notices は artifact と image 内の `/licenses/` に含める。Pod の起動、CA trust、projected Secret mount は実環境の配備受入で確認する。

## 検証

```bash
GOMAXPROCS=2 go vet ./...
GOMAXPROCS=2 go test -race -p 1 -count=1 ./...
go build ./cmd/personal-os
```

PostgreSQL integration test は `PERSONAL_OS_TEST_DSN` を必須とし、接続できない場合に skip しない。CI は一時 PostgreSQL を作成し、migration role/runtime role を分けて migration と runtime 権限を検証する。

起動時の schema 検査と、実際の `serve` process に request を送るログの試験は、DB を作る権限が要るため、環境変数 `PERSONAL_OS_LOGGING_DB_TEST=1` と管理 role の接続先 `PERSONAL_OS_TEST_ADMIN_DSN` を設定したときだけ実行する。設定がない通常の `go test` では SKIP になり、SKIP は合格ではない。CI は専用の step で実行し、対象の試験の PASS と SKIP がないことを確認する（[運用ログ](logging.md#検証)）。
