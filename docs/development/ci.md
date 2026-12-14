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

`.github/workflows/identity-realidp.yaml` は手動実行専用である。`mode=supply` は固定済み Pocket ID、Playwright、npm package の非起動取得と監査に限る。`mode=runtime` は供給記録を検証した後も、このbootstrap実装では拒否する。実行許可、GitHub policyの設定、実供給物の監査結果をこのworkflowが作り出すことはない。

workflow は固定repository/ref/workflow/actor contextと `run_attempt=1` をjob開始前に確認し、checkoutには実行workflowと同じ `github.workflow_sha` を使う。これはGitHub Actions policyの独立読戻しを代替しない。policy未確認、公開前、release anchor未設定の状態では実行・公開しない。入力 `release_sha256` は本文中の固定release bundleとの一致確認にだけ使い、権限を付与しない。

供給成果物はprivate一時領域で検証し、secret canary検査とcleanup readbackが通った場合だけ `.ci-evidence/identity-realidp-supply/supply-evidence.tar` を明示uploadする。workflowはこの単一archive以外をuploadしない。Node、browser、PostgreSQL service、authentikは起動しない。

公開済みbundleのraw bytesを次のmarker間に置く。`null` は未公開placeholderであり、release bundleではない。

<!-- identity-realidp-release:v1:begin -->
null
<!-- identity-realidp-release:v1:end -->

## 完了条件の境界

`runtime-smoke` は固定 PostgreSQL service への接続、合成データの書込・読取・cleanup を確認する。これは POC-018 の Testcontainers による障害再現、必要権限、実行コマンド、観測結果、採否の証明ではない。POC-018 の独立検証と採用、および M-integration の全 Wave 1 suite に対する clean `strict-wave1` CI が終わるまで、Issue #91 は閉じない。
