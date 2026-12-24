# 運用ログ

`personal-os serve` は、起動から終了までの出来事を標準出力に JSON で1行ずつ書く。この文書は、起動に失敗したとき、Google Calendar の接続に失敗したとき、予定の取込が止まったときに、`kubectl logs` で原因をたどる手順と、出力の形式、ログの限界をまとめる。

出力には Go 標準の `log/slog` の JSON handler を使う。アプリはファイル、非同期 queue、外部の送信先を持たない。収集、保存、保持は実行基盤が担う。`-version` と `migrations export` は従来どおり固定の出力だけを書き、この JSON を出さない。

## 準備

調べる Deployment から `NS`、`POD`、`CONTAINER` を確認して設定する。ログを読むのに、Secret の読取と Pod への exec は要らない。

```sh
kubectl -n "$NS" get pods
kubectl -n "$NS" get pod "$POD" -o jsonpath='{.spec.containers[*].name}{"\n"}'
```

`kubectl logs` は標準出力と標準エラーを混ぜて返す。JSON でない行で `jq` が止まらないよう、次の関数で JSON の行だけを取り出す。以降の例はこの関数を使う。

```sh
logs() { kubectl -n "$NS" logs "$POD" -c "$CONTAINER" "$@" | jq -R -c 'fromjson?'; }
```

`time` は UTC である。調査に使った生ログは、公開の Issue や PR に貼らない。request ID を含むログも、利用時間と操作の記録として扱う。

## 起動に失敗したとき

Pod が再起動を繰り返しているときは、再起動前の container のログから読む。前の container がなければ `--previous` は失敗する。その場合は `--since=15m` で現在のログを読む。

```sh
logs --previous --tail=100
logs --since=15m | jq -c 'select(.event == "startup.failed")'
```

1. 最後の `startup.failed`（`ERROR`）を探す。起動の失敗は最初の1件だけを書き、同じ原因の行を重ねない。
2. その行の `component` と他のキーで、失敗した場所を決める（次の3つの表）。
3. 成功した event の並びで、どこまで進んだかを確かめる。順序は `startup.started`、`config.validated`、`db.connected` と `db.schema_checked` の組（`capture_db`、`source_db`、`planning_db` の順）、`http.listening` である。
4. `startup.failed` も `startup.started` もないときは、アプリのログが書かれる前に止まっている。`kubectl describe pod` で OOM と image の取得失敗を確認する。Go runtime の致命的エラーはこのログの対象外で、標準エラーに素の文字列で出る。

### 設定の失敗（`component=startup`、`config_item` あり）

`config_item`、`validation`、`reason` の3つで原因を特定する。値、ファイルの実パス、JSON の中身は出ない。設定は次の表の順に検査し、最初に失敗した1件だけを書く。

| `config_item` | `validation` / `reason` | 確認すること |
| --- | --- | --- |
| `runtime_config` | `location` / `path_missing` | 環境変数 `PERSONAL_OS_CONFIG_FILE` が空 |
| `runtime_config` | `read` / `file_missing`、`permission`、`io_failed` | 設定 JSON が存在し、読み取れるか |
| `runtime_config` | `json` / `json_invalid`、`unknown_field`、`trailing_data` | 設定 JSON の構文、未知の key、末尾の余分なデータ |
| `listen_addr`、`database_url_file`、`issuer`、`client_id`、`redirect_url`、`owner_subject`、`client_secret_file`、`csrf_key_file` | `required` / `required_missing` | 設定 JSON と対応する環境変数の両方が空 |
| `google_calendar_enabled` | `environment` / `invalid_boolean` | `PERSONAL_OS_GOOGLE_CALENDAR_ENABLED` が真偽値でない |
| `google_oauth_client_file`、`google_token_keyring_file` | `required` / `required_missing` | Google 有効時に、設定 JSON と環境変数の両方で file の指定が空 |
| `google_redirect_url` | `url` / `redirect_mismatch` | `google_redirect_url` が固定の callback URL と一致しない |
| `database_url`、`oidc_client_secret`、`csrf_key`、`google_oauth_client`、`google_token_keyring` | `read` / `file_missing`、`permission`、`not_regular`、`insecure_permissions`、`too_large`、`io_failed`、`close_failed` | 秘密ファイルが存在し、通常ファイルで、権限が [development.md](development.md#oidc-と秘密ファイル) の条件を満たすか。`permission` は OS が読取を拒否した場合、`insecure_permissions` は読めたが mode または GID が条件に合わない場合 |
| `database_url`、`oidc_client_secret` | `content` / `empty` | ファイルが空 |
| `csrf_key` | `content` / `wrong_length` | 改行なしの32 byte か |
| `google_oauth_client` | `json` / `json_invalid`、`trailing_data` | Google Cloud から取得した JSON の構文 |
| `google_oauth_client` | `shape` / `web_required`、`installed_not_allowed`、`required_missing` | 最上位が `web` か（`installed` は不可）。`web.client_id` と `web.client_secret` が空でないか |
| `google_token_keyring` | `json` / `json_invalid`、`unknown_field`、`trailing_data` | keyring JSON の構文と、`active_key_id` と `keys` 以外の key がないこと |
| `google_token_keyring` | `shape` / `not_hex64`、`keys_count_invalid`、`active_key_missing`、`key_id_invalid` | 各鍵が64桁の hex か、鍵の数、`active_key_id` が `keys` にあるか、key ID の形式 |
| `log_level` | `enum` / `invalid_enum` | `PERSONAL_OS_LOG_LEVEL` が `debug`、`info`、`warn`、`error` のどれでもない（空は `info`） |

Google を有効にした直後の起動失敗は、`config_item` が `google_` で始まる。Google が無効なら、Google の秘密ファイルは読まれない。

### 初期化と待受の失敗（`component=startup`、`operation` あり）

| `operation` | `reason` | 意味 |
| --- | --- | --- |
| `oidc_provider` | `initialization_failed` | Web handler の組立に失敗した。主な原因は issuer の discovery の失敗で、到達できない、HTTPS でない、CA を信頼しない場合を含む。これ以上は分けない |
| `calendar_screens`、`google_oauth`、`google_connections`、`google_fetcher` | `initialization_failed` | 設定の検査後に、該当するサービスを組み立てられなかった |
| `http_listen` | `listen_failed` | `listen_addr` を bind できなかった。port の重複と address の形式を確認する |
| `http_serve` | `serve_failed` | 待受の開始後に server が異常終了した |

### DB の失敗（`component=db`）

`operation` は `capture_db`、`source_db`、`planning_db` のどれかである。起動時の接続は、この順に1つずつ確認する。

| `reason` | 意味 |
| --- | --- |
| `invalid_dsn` | database URL の形式が不正 |
| `connection_failed`、`timeout` | 接続できない、または時間切れ。host、port、DB 名、NetworkPolicy、DB の起動を確認する |
| `authentication_failed` | role または password が拒否された |
| `permission_denied` | runtime role に、アプリが読む table の `SELECT` がない |
| `schema_incompatible` | アプリが使う table または列がない。migration が未適用か古い |
| `required_row_missing` | 必須の初期行（Calendar 設定）がない |
| `unknown` | 分類できない失敗 |

起動時の schema 検査は、アプリが使う table と列を既存の runtime 権限で読めるかだけを確かめる。migration が適用済みであること、`atlas.sum` と一致することの証明ではない。migration の結果は、配備の migration Job のログで確認する。そのログは、この文書の非出力の保証の対象外である。

## Google 接続が失敗したとき

接続の開始と callback は別の HTTP request で、`request_id` が異なる。結果は callback の `google.callback_completed` で読む。

```sh
logs --since=1h | jq -c 'select(.event | startswith("google."))'
```

### 接続操作の callback

`phase` と `reason` が、どの段階で終わったかを示す。成功は `phase=complete`、`reason=success`（`INFO`）である。失敗は `WARN`、Personal OS 自身の保存の失敗は `ERROR` である。

| `phase` | `reason` | 確認すること |
| --- | --- | --- |
| `pending` | `pending_missing`、`state_mismatch`、`expired`、`owner_mismatch`、`invalid_parameters` | 接続の開始から callback まで、同じ browser で5分以内に完了したか。開始画面を複数開いて古い方を使っていないか |
| `authorization` | `provider_rejected`（`oauth_error` 付き）、`code_missing` | Google の同意画面で拒否された、または Google がエラーを返した。`oauth_error=access_denied` は同意の拒否 |
| `exchange` | `exchange_failed`（`oauth_error` と `upstream_status` 付きのことがある） | code を token に交換できなかった。`oauth_error` の意味は OAuth 2.0 の標準（RFC 6749 §5.2）に従う。`invalid_client` は client の認証失敗、`invalid_grant` は code の無効・期限切れ・使用済み。`other` は標準外のコードで、内容はログに出ない。Google Cloud の OAuth client の ID、secret、承認済みリダイレクト URI を確認する |
| `exchange`、`calendar_verification` | `timeout`、`upstream_unavailable` | Google に到達できなかった（`upstream_status` がない）。Pod から Google への egress と DNS を確認する |
| `exchange` | `scope_missing` | Google が付与した scope を返さなかった |
| `exchange` | `scope_mismatch` | `calendar.readonly` だけではない scope が付与された。同意画面で scope を変えていないか |
| `exchange` | `access_token_missing`、`refresh_token_missing` | Google の応答に token がない。再接続して同意し直す |
| `calendar_verification` | `calendar_verification_failed` | primary Calendar の確認に失敗した。`upstream_status` は Calendar API の応答の status である。Google Cloud で Calendar API が有効か、同意した scope が `calendar.readonly` かを確認する |
| `calendar_verification` | `invalid_response` | Calendar の応答が想定の形でない |
| `calendar_verification` | `account_mismatch` | 再認可で、接続済みと別の Google アカウントを選んだ |
| `credential_storage` | `credential_encrypt_failed`、`credential_save_failed`（`ERROR`） | 鍵による暗号化、または DB への保存に失敗した。keyring の設定と、同じ `request_id` の `db.*` event を確認する |
| `source_update` | `revision_conflict`、`source_not_found` | 別の操作と競合した、または source がない。画面を開き直して再試行する |
| `source_update` | `source_unavailable`（`ERROR`） | 接続を確定できなかった。分類できない失敗（DB の失敗など）、または Google が無効で source の管理が動いていない。同じ `request_id` の `db.*` event と、`config.validated` の `google_enabled` を確認する |

`google.authorization_started`（`operation` は `connect` または `reauthorize`）は、Google への redirect を組み立てた時点の記録である。URL、state、verifier は出ない。

### 取得中の token 更新

`google.token_refresh_completed` は、実際に Google の token endpoint を呼んだときと、保存済みの資格情報を復号できなかったときだけ書く。cache の token を使った場合は書かない。成功は `DEBUG`、失敗は `WARN`、Personal OS 側の失敗は `ERROR` である。

| `reason` | 意味と確認すること |
| --- | --- |
| `invalid_grant` | Google が refresh token を拒否した。再認可待ちへの変更が DB に保存されると、直後に `google.reauthorization_required`（`WARN`）が出る。画面から再認可する |
| `refresh_failed` | 更新に失敗した。`oauth_error` と `upstream_status` を見る。`upstream_status` がなければ Google に到達できていない |
| `credential_unavailable`（`ERROR`） | 保存済みの資格情報を復号できない。keyring の `active_key_id` と鍵が、保存時から変わっていないか |
| `credential_update_failed`（`ERROR`） | 更新した資格情報の暗号化・保存、または source の再読込に失敗した。同じ `cycle_id` の `db.*` event を確認する |
| `revision_conflict` | 更新の間に source が変更または削除された。次の取得周期で再試行する |

`google.reauthorization_required` は、再認可待ちへの変更が DB に保存された後にだけ出る。`reason` は `invalid_grant`（token の更新が拒否された）または `access_token_rejected`（更新したばかりの access token を Calendar API が拒否した）である。保存に失敗した場合は出ず、`credential_update_failed` か `revision_conflict` が `google.token_refresh_completed` に出る。

### 本人のログイン

Personal OS へのログイン（IdP の OIDC）の失敗は、`auth.completed` の `reason` に出る。`state_mismatch`、`expired`、`exchange_failed`、`token_verification_failed`、`owner_mismatch`、`nonce_mismatch` などで、HTTP status と画面は従来どおりである。ID token の検証が失敗したときは、署名・期限・issuer・audience のどれかを区別せず `token_verification_failed` になる。

## 取込が止まったとき

取込は Google が有効なときだけ動く。起動直後と60秒ごとに cycle を実行し、cycle ごとに `fetch.cycle_completed` を必ず1行書く。cycle が失敗しても取込の loop は止まらず、60秒後に次の cycle を試す。

```sh
logs --since=30m | jq -c 'select(.component == "fetcher")'
```

1. 最後の `fetch.cycle_completed` の時刻を見る。60秒を大きく超えて行がなければ、手順2へ進む。あれば手順3へ進む。
2. `config.validated`（`INFO`）の `google_enabled` が `false` なら、取込の loop は存在しない。`true` で行がなければ、`--previous` で再起動の有無を確認する。`fetch.loop_stopped` が `ERROR` なら、loop が予定外に終了している。loop は自動では再開しないため、プロセスを再起動する。
3. `fetch.cycle_completed` の `outcome` と `reason` を読む。

| `outcome` / `reason` | 意味 | 次の確認 |
| --- | --- | --- |
| `success` / `complete` | 訪れた source と Calendar を処理し終えた | `received_count` と `saved_count` が0なら、対象の Calendar に取得した予定がない |
| `success` / `no_sources` | この cycle で取得を始めた source がない | 画面で source が停止中、切断済み、再認可待ちでないか |
| `success` / `no_selected_calendars` | source はあるが、取得対象の Calendar がない | 画面で Calendar を選択する |
| `partial` / `budget_insufficient`、`deadline_exceeded` | 時間の予算が足りず、残りを次の cycle に回した（`fetch.budget_exhausted` が出る） | 続く cycle で進むか。Calendar が多いと毎回 `partial` になり得る |
| `partial` / `credential_failed`、`revision_conflict`、`source_not_found` | 一部の source で、資格情報の失敗、競合、消失があった | `google.token_refresh_completed` と `google.reauthorization_required` |
| `failed` | 記録した取得 phase がすべて失敗した。`reason` は最後の phase の理由（`credential_failed`、`upstream_failed`、`deadline_exceeded` など） | 同じ `cycle_id` の `fetch.phase_completed` が、phase ごとの理由と `upstream_status` を持つ |
| `failed` / `db_failed` | 読取の失敗などで cycle を中断した | 同じ `cycle_id` の `db.operation_failed` |
| `cancelled` / `cancelled` | 停止の要求で中断した | プロセスの停止時だけ |

`fetch.phase_completed` は phase（`catalog`、`events`、`recheck`）ごとの結果で、成功は `DEBUG`、`partial` は `WARN`、`failed` は `ERROR` である。件数は、その cycle が実際に行ったことの数で、DB の現在値ではない。`saved_count` は保存の成功回数で、異なる予定の数ではない。cursor、token、予定と Calendar の ID は出ない。

## HTTP の失敗を request ID で追う

すべての HTTP request は、サーバが生成した `request_id` を持ち、同じ値を応答の `X-Request-ID` header で返す。request が送った `X-Request-ID` は無視する。操作が失敗したときは、応答の `X-Request-ID` で絞り、その request の `http.completed` と原因の event を読む。

```sh
logs --since=1h | jq -c --arg id "$REQUEST_ID" 'select(.request_id == $id)'
```

`http.completed` は request ごとに1行で、`status`、`route`、`authenticated`、`duration_ms` を持つ。5xx と panic は `ERROR`、他は `INFO` である。`route` は登録済みのapplication pattern、固定の公開asset分類、または `unmatched` で、実際の path と query は出ない。標準でない HTTP method は `OTHER` になる。`http.authorization_rejected`、`http.csrf_rejected`、`http.panic`、`http.session_error` は原因の event で、同じ `request_id` を持つ。`http.server_error` は request に結び付かない失敗（request ID を生成できなかった `random_failed`、net/http の内部エラーの `internal_error`）で、`request_id` がない。

公開asset routeは固定 `route=/assets/` で記録し、`authenticated=false` はsessionを評価していないことを示す。asset groupはsessionとCSRFの外側にあり、未接続のasset handlerは404を返す。chiが認識しないmethodは全path共通で501となり、`route=unmatched`、`method=OTHER`、`authenticated=false`、ERRORのcompletionを1行だけ出す。`Allow` は付かず、sessionやCSRFには到達しない。encoded prefixがRawPath上でasset groupに一致しない場合は既存application chainへ渡り、そのroute分類とcookie動作に従う。

## 出力の形式

1行が1つの event である。次のキーは常にある。

| キー | 内容 |
| --- | --- |
| `time` | 出力時刻（UTC、RFC 3339） |
| `level` | `DEBUG`、`INFO`、`WARN`、`ERROR` |
| `msg`、`event` | event 名。2つは同じ固定文字列 |
| `component` | `startup`、`http`、`auth`、`google`、`fetcher`、`db` |

`request_id` は HTTP request とそこから始まる同期処理の行に、`cycle_id` は取込の cycle とそこから呼ばれた処理の行に付く。他のキーは event ごとに決まっており、値は固定の語、非負の整数、bool、HTTP status、アプリが生成した ID だけである。観測していない値は省略し、0件や成功で埋めない。

level は環境変数 `PERSONAL_OS_LOG_LEVEL`（`debug`、`info`、`warn`、`error`。未設定と空は `info`）で選ぶ。起動時に1度だけ読み、変更には再起動が要る。不正な値は、値を出さずに `startup.failed`（`config_item=log_level`）を書いて終了する。`debug` でも、出る値の種類は増えない。

| level | 主な内容 |
| --- | --- |
| `DEBUG` | 秘密ファイルごとの検証の成功、cycle の開始、phase の成功、cursor の更新、取込の cleanup、token 更新の成功 |
| `INFO` | 起動と終了、DB 接続、アクセスの完了、ログインの成功、接続の成功、cycle の結果 |
| `WARN` | 認証と CSRF の拒否、ログインと接続の失敗、再認可、予算不足と partial、DB の遅延（500 ms 以上）と競合 |
| `ERROR` | 起動の失敗、5xx と panic、DB の失敗、Personal OS 側の保存の失敗、cycle の失敗 |

### event 一覧

| event | level | 主なキー |
| --- | --- | --- |
| `startup.started` | INFO | `build_revision`、`go_version`、`image_digest_state` |
| `config.validated` | INFO、DEBUG | INFO は `google_enabled`、DEBUG は検証を通した `config_item` |
| `startup.failed` | ERROR | `config_item`、`validation`、`reason`（設定）、または `operation`、`reason`（初期化、DB） |
| `db.connected`、`db.schema_checked` | INFO | `operation`（`capture_db`、`source_db`、`planning_db`） |
| `http.listening` | INFO | なし。bind の成功を示す |
| `shutdown.started` | INFO | `reason`（`signal_received`） |
| `shutdown.completed` | INFO | `duration_ms` |
| `shutdown.failed` | ERROR | `operation`、`reason`、`duration_ms` |
| `http.completed` | INFO、ERROR | `request_id`、`method`、`route`、`status`、`authenticated`、`duration_ms` |
| `http.authorization_rejected`、`http.csrf_rejected` | WARN | `request_id`、`method`、`route`、`reason` |
| `http.panic`、`http.session_error` | ERROR | `request_id`、`method`、`route`、`reason`（panic の値と stack は出ない） |
| `http.server_error` | ERROR | `reason` |
| `auth.started` | INFO | `request_id` |
| `auth.completed` | INFO、WARN | `request_id`、`reason` |
| `auth.logged_out` | INFO、ERROR | `request_id`、`reason` |
| `google.authorization_started` | INFO | `request_id`、`operation` |
| `google.callback_completed` | INFO、WARN、ERROR | `request_id`、`phase`、`outcome`、`reason`、`oauth_error`、`upstream_status` |
| `google.token_refresh_completed` | DEBUG、WARN、ERROR | `cycle_id` または `request_id`、`reason`、`oauth_error`、`upstream_status`、`duration_ms` |
| `google.reauthorization_required` | WARN | `cycle_id` または `request_id`、`reason` |
| `fetch.cycle_started` | DEBUG | `cycle_id` |
| `fetch.cycle_completed` | INFO、WARN、ERROR | `cycle_id`、`outcome`、`reason`、`duration_ms`、`source_count`、`calendar_count`、`page_count`、`received_count`、`saved_count`、`cancelled_count`、`unknown_count`、`partial_count`、`failed_count` |
| `fetch.phase_completed` | DEBUG、WARN、ERROR | `cycle_id`、`phase`、`outcome`、`reason`、`source_slot`、`calendar_slot`、`generation`、件数、`upstream_status` |
| `fetch.cursor_changed` | DEBUG | `cycle_id`、`cursor_kind`、`cursor_action`、`has_more` |
| `fetch.budget_exhausted` | WARN | `cycle_id`、`budget_scope`、`reason`、`budget_ms`、`remaining_ms` |
| `fetch.cleanup_completed` | DEBUG、ERROR | `deleted_count`、`duration_ms`。失敗時は `reason` |
| `fetch.loop_stopped` | INFO、ERROR | `reason`（INFO は停止の要求による `cancelled`） |
| `db.connect_failed` | ERROR | `operation`（pool）、`reason`、`duration_ms` |
| `db.query_slow` | WARN | `operation`、`outcome`、`duration_ms`（500 ms 以上） |
| `db.operation_failed` | ERROR | `operation`、`reason`、`duration_ms`、`slow` |
| `db.conflict` | WARN | `operation`、`reason`（revision、世代、idempotency、一意制約の競合） |

`db.connect_failed`、`db.query_slow`、`db.operation_failed`、`db.conflict` は、3つの pool の起動確認が終わった後に出始める。起動時の接続と schema の失敗は `startup.failed` だけが書き、`db.connect_failed` と重ならない。`source_slot` と `calendar_slot` は1回の cycle の中だけの連番で、別の cycle や source を追う用途には使えない。`reason` の値の全体は `internal/diagnostics/enums.go` にある。

次の結果は専用の event を持たない。`http.completed` の `route`（例: `POST /settings/sources/{id}/pause`）と `status` で、操作が受理されたかを確認する。source の作成・停止・再開・切断・削除、設定・登録経路・予定別上書きの保存と復元、変更通知の既読。

## 出力しない情報

次の情報は、どの level でも、失敗の記録でも、panic の処理でも出さない。短縮、hash、先頭と末尾の一部の表示もしない。

- 認証: OAuth の code、state、verifier、nonce、access・refresh・ID token、client secret、cookie、CSRF token、Authorization header
- 秘密設定: 鍵と key ID、暗号文、DSN、DB の password、秘密ファイルの内容と実パス、設定値
- 個人情報: email、subject、account key、source の label と UUID、Calendar の名前と ID、予定の ID・件名・場所・本文、Capture の原文
- 本人設定: 場所の alias、登録経路、timezone、準備・移動などの値、予定別の上書き、過去の値
- 外部入力: query、request と response の body、header、Host、IP、User-Agent、Referer、任意の URL と path、SQL とその引数、外部サービスのエラー本文

出力できるのは、event 名と理由コードなどの固定の語、件数、処理時間、HTTP status、出力時刻、アプリが生成した request ID と cycle ID である。この制限は、event ごとの専用の引数型と、閉じた列挙型で守る。文字列を置換して伏せる方式は使わない。`log`、`log/slog`、標準出力と標準エラーへの直接の書込み、`ErrorLog` のない `http.Server` は、`internal/archtest` が production コードから検出する。net/http と session の内部ログは、本文を捨てて固定の event に置き換える。

この保証が及ばないのは、Pod 内の任意のコード実行、Go runtime の致命的な dump、OS の core dump、Kubernetes、DB、IdP、ingress、migration の道具が独立に出すログである。

## 保持と確認の限界

- 保持: [security.md](security.md) の技術ログ14日は方針である。アプリは標準出力に書くだけで、保持期間の管理と削除を実装していない。標準出力と kubelet の rotation だけで、14日の保持と14日後の削除が実現するとは言えない。実際のクラスタのログ保持設定は、この文書の確認範囲では未確認である。外部への送信と長期保存を導入する場合は、送信先、保持の上限、費用を決めてから行う。
- probe: 専用の `/healthz`、`/readyz` はない。`GET /` が、登録のない `GET` の path すべての fallback になる。そのため、`GET /` の200は DB の健全性も本人のログインの成功も示さない。`http.listening` は bind の成功だけを示す。ログの追加は、liveness と readiness の判定を変えない。
- image: `startup.started` の `build_revision` は、image の build が注入した commit の ID である。CI と公開の build は `GITHUB_SHA` を注入する。注入のない build は `unknown` になる。最終の image digest は image の中に埋め込めないため、`image_digest_state=unavailable` を固定で書く。実行中の image は、ログを取った Pod の `status.containerStatuses[].imageID` と `build_revision` の組で確認する。

  ```sh
  kubectl -n "$NS" get pod "$POD" \
    -o jsonpath='{range .status.containerStatuses[*]}{.name}{" "}{.imageID}{"\n"}{end}'
  ```

- 順序: 複数の request と cycle は並行して動く。行の並びは処理の開始順を保証しない。関連する行は `request_id` と `cycle_id` で結ぶ。

## 検証

この文書の主張は、次の試験が守る。

| 守る主張 | 試験 |
| --- | --- |
| 設定の失敗は場所と理由だけを JSON 1行で出し、非0で終了し、標準エラーに何も書かない | `cmd/personal-os` の `TestServeFailureIsOneSafeJSONCause` |
| 実際の handler と取込 loop が同じ logger に書き、攻撃的な request が値を残さない | `cmd/personal-os` の `TestNewAppLogsEveryRequestAndTheFetchCycleThroughTheProcessLogger` |
| 実際の serve process が、各 request を1行で書き、標準エラーに何も書かず、終了を記録する | `cmd/personal-os` の `TestServeLogsHostileRequestsWithoutLeakingThem`（PostgreSQL が必要。下記） |
| `-version` と `migrations export` が従来の出力を保つ | `cmd/personal-os` の `TestCLICommandsKeepTheirOutputContractAndPrintNoServeInputs` |
| ログイン、保存、競合、5xx、設定の保存で値が出ない | `internal/web` の `logging_owner_test.go`、`logging_http_test.go`、`logging_google_test.go` |
| 取込の値と DB のエラー本文が出ない | `internal/source/application` の `fetcher_diagnostics_test.go`、`internal/diagnostics` の試験 |
| 直接の書込みと、`ErrorLog` のない `http.Server` がない | `internal/archtest` |

PostgreSQL を使う試験は、環境変数 `PERSONAL_OS_LOGGING_DB_TEST=1` と DSN（`PERSONAL_OS_TEST_ADMIN_DSN`、`PERSONAL_OS_TEST_DSN`）を設定したときだけ実行する。設定しない通常の `go test` では SKIP になり、SKIP は合格ではない。CI の `go` workflow は、これらの試験を明示した step で実行し、対象の試験が PASS し、SKIP がないことを確認する。

```sh
PERSONAL_OS_LOGGING_DB_TEST=1 go test -race -count=1 -v ./cmd/personal-os \
  -run '^(TestStartupSchemaDiagnostics|TestServeLogsHostileRequestsWithoutLeakingThem)$'
```
