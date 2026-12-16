# CI の実行と証跡

## Workflow

`.github/workflows/go.yaml` の `go` job は pull request と `main` への push で実行する。job は `ubuntu-24.04` と digest 固定の PostgreSQL service を使い、DB の health check が通ってから `scripts/ci/run.sh` を起動する。Action は commit SHA で固定する。既存の `docs` job と `go` job の check context を維持し、追加の required context は設けない。

runner は Go の形式検査・vet・lint・build の後に suite を順次実行する。Go の root module と `experiments/<id>` の独立 module は別々に検証する。PoC は `dependency-audit`、`data`、`delivery`、`wire`、`identity` の順で実行し、root の `./...` に含めない。`tests/walking_skeleton/` が存在するときは `strict-wave1` を起動する。strict manifest がない場合は成功扱いにしない。

## Suite の実行

次の形式で dispatcher を実行する。

```sh
bash scripts/ci/check.sh <suite> [poc-id]
```

dispatcher は `unit`、`runtime-smoke`、`integration`、`poc <id>`、`contracts`、`storage`、`oidc`、`credentials`、`authorization`、`registration`、`messaging`、`commands`、`ingestion`、`scheduling`、`execution`、`notification`、`license`、`strict-wave1` を受け付ける。未実装 suite を明示して実行した場合は `66` で失敗する。未知の引数は `64`、manifest・case・JSONL の不整合は `65`、DB・daemon・必須 tool・pin の不在や不一致は `69`、timeout は `124` で失敗する。

通常の DB 必須 suite は workflow が作る使い捨て PostgreSQL service の DSN に接続する。DSN や DB が利用できないときに skip へ置き換えず、Testcontainers にも自動 fallback しない。Testcontainers は Docker daemon の利用可能性を確認した PoC とコンテナ停止復旧の検証に限る。

## PostgreSQL の接続分離

`PERSONAL_OS_TEST_ADMIN_DSN` は `personal_os` の bootstrap と cleanup 専用である。`PERSONAL_OS_TEST_DSN` は非特権の `personal_os_ci_runtime` へ実際にログインする。`scripts/ci/bootstrap-postgres.sh` を dispatcher の前に 1 回実行し、予期しない既存 role は修復せず失敗させる。

workflow の `PERSONAL_OS_CI_SYNTHETIC_PASSWORD` は CI の使い捨て service と role だけで使う非秘密の固定値 `ci-only-synthetic` であり、秘密として扱わない。製品・本番・ローカル実 DB へ流用しない。

CI 専用の使い捨て値は公開されても意味をなさないという判断に基づき、実行ごとの生成機構ではなく固定値を使う。

`runtime-smoke` は runtime 接続で PostgreSQL の版、role 属性、合成 table への書込・読取を確認する。admin DSN を runtime DSN として誤って渡した場合は `69`、DML と cleanup の失敗は `1`、event の不整合は `65` で区別する。CI 専用の合成 SQL は製品の RLS や認証の設計ではない。実 URI と password をログ、JSONL、コマンド引数へ出さない。

## 証跡

dispatcher は suite ごとに `.ci-evidence/<suite>/summary.json`、`events.jsonl`、`tool-inventory.json` を作る。イベントには各 case の開始と終了を記録し、Go の test case と license hook を別種別で記録する。事前条件で suite を開始できない失敗も dispatcher の開始・終了コードを JSONL に残す。DSN や認証情報は証跡へ書かない。workflow は失敗時も `.ci-evidence/**` を artifact として upload し、7 日間保持する。summary には runner image の識別情報を記録するが、更新される hosted image の完全な bit-for-bit 再現は保証しない。

`runtime-smoke` の shell event は、まず `.ci-evidence` の外にある private な一時 directory（mode `0700`、file は `0600`）へ書く。dispatcher が検証した canonical な event だけを公開 evidence に置き、正常終了または検出した失敗では一時 directory を削除する。SIGTERM（job の cancel を含む）、SIGKILL、runner の crash など、削除の前に処理が強制停止される場合は、producer が出した認証情報を含み得る raw な shell JSONL が、runner の file system に残り得る。これは upload の対象外だが、削除や安全な消去の保証ではない。同じ UID または特権を持つ runner 上の主体からの参照は、この mode では防げない。ゼロ化、完全な削除、runner の破棄時期は保証しない。

## Identity 供給監査

`.github/workflows/identity-realidp.yaml` は対象ファイルを変更する pull request と手動実行で走り、固定済み Pocket ID、Playwright、npm package の供給監査を行う。取得する image の tag と sha256 digest、および npm package の version は workflow の `env` で pin する。npm は version metadata の `dist.integrity` と取得 tarball の sha512 を照合し、不一致なら拒否する。pin の更新は Renovate が PR にし、自動 merge は行わない。

実行する外部コマンドは固定の argv だけである。

供給監査の Syft は既定の squashed scope で走査し、全 layer を監査したとは主張しない。image 内で対応するライセンス全文を見つけられない component は、`metadata/audit-report.json` の `license_absent` に name・version・purl を記録する。

許可リスト外でも SPDX 2.3 の構文上有効な expression は失敗にせず、`metadata/supply.json` の component に expression をそのまま残して `decision: unreviewed` とする。`NONE` / `NOASSERTION` も同様に原文のまま記録する。`metadata/audit-report.json` の `license_unreviewed` には name・version・purl・license_expression を列挙する。識別子は SPDX license-list 3.29.0 に照合する（SPDX 2.3 の演算子は大文字小文字を区別する）。この合成 CI 監査は再配布物のライセンス適合判断ではなく、適合性はプロジェクトのライセンス方針に従って別途確認する。見つかったライセンス全文の収録・照合、空 expression や `blocked` decision の拒否は維持する。

供給成果物は private 一時領域で検証し、secret canary 検査と cleanup readback が通った場合だけ `.ci-evidence/identity-realidp-supply/supply-evidence.tar` を明示 upload する。workflow の `supply` job はこの単一 archive 以外を upload せず、Node、browser、PostgreSQL service、authentik は起動しない。`runtime` job の起動と upload は次節に従う。

## Identity 実 IdP の相互運用確認

同じ workflow の `runtime` job は、固定した Pocket ID と既存の Go RP（`experiments/identity` の `NewRP`）が、利用する OIDC プロファイル（Authorization Code + PKCE の S256、RS256）で実際に通信できることを確認する。結果名は `oidc_profile_interop` であり、OIDC 仕様全体への準拠認定ではない。観測項目と実装の詳細は [`experiments/identity/realidp/README.md`](../../experiments/identity/realidp/README.md) にある。

- 起動条件: `workflow_dispatch` で `main` を指定した手動実行だけ。pull request では `supply` と、IdP・browser・container を起動しない `runtime-tests` だけが走る。`runtime` は両 job の成功後に走り、固定した Pocket ID と Playwright を合成 CI で起動してよいという明示的な許可を得てから実行する。`scripts/ci/identity-realidp-runtime.py run` は、GitHub hosted runner 上の `main` の手動実行以外を、外部 command を起動する前に拒否する。
- 権限: `contents: read` のみ。secret、OIDC federation、実アカウントは使わない。checkout は `persist-credentials: false` である。
- 供給: image は workflow の `env` にある tag と index digest から linux/amd64 の child digest を選んで起動する。Playwright の npm package は取得時に registry の `dist.integrity` と tarball を照合し、lifecycle script を実行せずに展開する。実行中の取得はない。
- 隔離: Pocket ID は `--network=none` で起動し、browser container は Pocket ID の network namespace にだけ参加する。host network、公開 port、特権、Docker socket、runner の資格情報は渡さない。root filesystem は read-only、capability はすべて破棄し、書込可能なのは tmpfs と交換用 directory だけである。namespace 内の TCP/UDP listener（IPv4・IPv6、owner を含む）は、起動直後、bootstrap 後、RP 起動後、終了後に allowlist（Pocket ID の TCP 1411 と UDP 1414、RP の TCP 8443）と照合し、一致しなければ停止する。
- TLS: 使い捨ての localhost CA と leaf を使う。RP は CA で検証する。Chromium だけは leaf の公開鍵（SPKI）に限った例外を使うため、結果に `browser_tls_spki_exception` を記録する。browser の本番 CA 検証は確認しない。
- 公開する結果: `.ci-evidence/identity-realidp-runtime/result.json` だけを upload する。checkout SHA、run ID、image digest、項目ごとの status と固定 reason、HTTP status、経過時間、制約に限り、URL、header、body、provider log、HAR、trace、screenshot は含めない。結果に秘密が現れた場合は file を書かず、未観測の項目は pass にしない。終了時は container と private directory を削除し、残存がないことを確認する。
- 限界: Pocket ID の初期設定と client 作成は、固定版の画面を操作する。pin を更新すると画面操作が変わり、`ui_step_failed` になり得る。IdP logout の観測は 1 回の試行であり、user 無効化、同意の取消し、IdP 停止を含む最悪遅延は示さない。仮想 Passkey は物理鍵の保護や本人操作の証明ではない。

## 完了条件の境界

`runtime-smoke` は固定 PostgreSQL service への接続、合成データの書込・読取・cleanup を確認する。これは POC-018 の Testcontainers による障害再現、必要権限、実行コマンド、観測結果、採否の証明ではない。POC-018 の独立検証と採用、および M-integration の全 Wave 1 suite に対する clean `strict-wave1` CI が終わるまで、Issue #91 は閉じない。
