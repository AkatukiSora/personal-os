# Identity PoC: 依存解決・LICENSE/NOTICE 監査

監査日: 2026-12-09  
基準 commit: `595bbf950b5198687b52d57397d17ef6556cf0c7520d0ba57ff100be643e31a8`  
Module: `github.com/AkatukiSora/personal-os/experiments/identity`  
Go 要件: `1.27.4`。実行した Go は `go1.27.4 linux/amd64`。

## 判定

**選択された依存 7 module の LICENSE/NOTICE はすべて確認でき、プロジェクト方針上の permissive 許容範囲にある。未知・未承認・weak/strong copyleft の依存は 0 件。** 認証コード、依存の製品採用、配布用ライセンス画面/NOTICE 集約はこの監査の対象外であり、まだ実装していない。

判定根拠は repo の [`docs/licensing/dependency-policy.md`](../../docs/licensing/dependency-policy.md) で、今回の inventory にある SPDX 識別子は Apache-2.0、MIT、BSD-3-Clause のみであり、いずれも同文書で Permissive（原則許可）に分類されている。未承認例外は必要ない。

全 module の版、Go 要件、module checksum、license file/hash、copyright attribution、NOTICE と再配布時に必要な表示は [`evidence/modules.json`](evidence/modules.json) に記録した。元の module cache にある LICENSE/NOTICE bytes を [`evidence/licenses/`](evidence/licenses/) にコピーし、コピー後の SHA-256 が元ファイルと一致することを確認した。

## 解決結果

- 直接依存 4 件は固定候補と完全一致: `go-oidc/v3 v3.22.0`、`x/oauth2 v0.38.0`、`scs/v2 v2.9.0`、`gorilla/csrf v1.7.3`。
- 選択された外部 module は合計 7 件（直接 4、間接 3）。`go list -m all` は main module を含む 8 行で、監査対象外部 module 7 件と一致する。
- `go-oidc` が要求する `x/oauth2 v0.36.0` は MVS により固定直接依存 `v0.38.0` に解決された。`go-jose/v4 v4.1.8` は間接依存のまま。
- module ごとの `go` 要件は `go list -m -json all` の値を記録した。最大は直接依存 `golang.org/x/oauth2 v0.38.0` の `go 1.26.0` で、main module の `go 1.27.4` で満たす。

## LICENSE/NOTICE と表示義務

全 7 module の LICENSE bytes と go-oidc の NOTICE を確認した。go-jose module 内の `json/LICENSE` も同梱された第三者ライセンスとして別途記録・保存したが、Go module graph 上の追加 module ではない。

- Apache-2.0: 再配布物にライセンス全文を含め、適用される copyright/attribution 等の通知を保持する。モジュールの NOTICE は該当 attribution を読み取れる形で配布物の NOTICE、文書、または通常のライセンス表示へ含める必要がある。go-oidc の NOTICE にある CoreOS attribution を保持する。
- MIT: copyright と permission notice を、ソフトウェアの全コピーまたは相当部分に含める。
- BSD-3-Clause: source redistribution では copyright、条件、disclaimer を保持し、binary redistribution では文書等に再掲する。copyright holder 名を endorsement に使わない。

ライセンス表示を含む最終配布物はまだ存在しないため、その生成・組み込みを完了したとは主張しない。将来の配布 build では直接/間接依存の一覧に加えて上記ライセンス本文と NOTICE attribution を表示できるようにする必要がある。

## 再現性・検証の境界

実行 binary は使用前に固定 SHA-256 `de0ae3e082ce7599eae4fb69fa2ef1e43b8f31ffd3fce62cdf81930aa9005050` と照合し、Go 実行後にも再照合する。`GOTOOLCHAIN=local`、`GOWORK=off` を各 Go command に明示した。module 解決には Go 標準の module proxy を用い、toolchain の自動取得は無効。

`go mod verify` は取得済み module zip/cache の checksum 整合を確認するもので、ライセンス適合性そのものの判定ではない。本監査は解決済み全 module の版と保存済み LICENSE/NOTICE bytes を別々に照合した。license classifier/tool は追加していない。法的助言ではなく、実際に選択された module graph の固定証跡である。依存版・module graph が変わった場合は再監査が必要。

全 command、cwd、exit status と主要出力は [`evidence/commands.json`](evidence/commands.json) および同ディレクトリの command output に記録する。基準、`go.mod`/`go.sum`、監査文書・inventory の SHA-256 は [`evidence/summary.json`](evidence/summary.json) に、全成果物の manifest は [`evidence/SHA256SUMS`](evidence/SHA256SUMS) に記録する。実行済みの `go mod download -json`, `go list -m -json all`, `go mod graph`, `go mod verify` は全て exit 0。`markdownlint-cli2` は環境に存在せず (`command -v` exit 1)、新 tool を追加しない制約のため Markdown lint は未検証。テスト、build、認証実装、hosted CI も未実行・未解除である。
