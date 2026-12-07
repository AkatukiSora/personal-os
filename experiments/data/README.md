# PostgreSQL と Atlas のデータ境界 PoC

この独立 Go module は、PostgreSQL の非特権 runtime role・行レベルセキュリティ（RLS）・`pgxpool` の transaction-local subject context と、Atlas Community Edition の versioned migration 経路を検証します。製品 schema や採用判断は含みません。

## 実行

hosted CI または PostgreSQL service DSN を用意した環境では、リポジトリの PoC dispatcher から実行します。

```bash
bash scripts/ci/check.sh poc data
```

dispatcher はテスト起動前に service DSN を要求します。DSN のないローカル環境では `E_DATABASE_UNAVAILABLE` で停止するため、skip 可能な module 単体検証を使います。module 単体の静的検証:

```bash
cd experiments/data
go vet ./...
go build ./...
go test -p 1 -count=1 ./...
```

PostgreSQL と Atlas の case は `ci_only` です。ローカルで `CI` と PostgreSQL service DSN がない場合は skip し、CI では DSN や接続エラーを出力せず、必須条件の欠落を失敗として扱います。Atlas の実行ファイルは CI 内だけで既存の `scripts/ci/tool-pins.json` から取得し、SHA-256 と `atlas version` を照合してから実行します。workflow や pin の変更は必要ありません。

## 検証内容

- 同じ runtime pool の同じ物理接続を使い、subject A → context なし → subject B の順に処理します。`SET LOCAL` の transaction 終了後の漏れ、他 subject の読取・更新、同じ pool の同時 transaction、runtime role の DDL と RLS 回避を検査します。
- Atlas は pin 済み Community executable で通常の table/column 差分を生成し、空 DB への適用・status・再適用と、既存 schema の baseline 後の適用・status・再適用を検査します。status は最終 migration version、`Migration Status: OK`、`Pending Files: 0` を確認します。RLS は明示的な SQL migration として適用し、runtime role による実際の分離は別の PostgreSQL case で検査します。
- 管理 role は合成 fixture・migration role・isolated database の準備と後始末だけに使います。RLS の合格は `personal_os_ci_runtime` の接続でのみ判定します。

## Atlas Community の境界

CI pin は Atlas **v1.4.0 Community Edition**、`atlasbinaries.com` 配布物、Apache-2.0 です。実行時に pin の配布 URL から binary を取得し、manifest の binary hash と `atlas version` の一致を確認します。Atlas ソース archive も tag と SHA-256 が同じ pin manifest に記録されています。依存 pin は [`scripts/ci/tool-pins.json`](../../scripts/ci/tool-pins.json) を参照してください。

Atlas Community では RLS / policy はサポート対象外です。この PoC は Atlas の RLS 機能を使わず、手書きの RLS SQL を通常の versioned SQL migration として `migrate apply` できるかだけを hosted CI で試します。成功しても、Atlas による RLS の inspection / diff 対応を意味しません。Community がこの SQL migration を拒否する場合は `not_verified` で停止し、Pro edition や標準配布 binary へ切り替えません。schema diff で生成する範囲は通常の table / column 変更に限定します。

- [Atlas Community Edition](https://atlasgo.io/community-edition)
- [Atlas feature support](https://atlasgo.io/features)
- [Atlas versioned migrations](https://atlasgo.io/versioned)
- [PostgreSQL Row Security Policies](https://www.postgresql.org/docs/current/ddl-rowsecurity.html)

## 依存と限界

この PoC のテスト依存はすべて permissive license です。配布時は MIT の著作権表示・license text と BSD-3-Clause の表示・disclaimer を保持します。checksum は `go.sum` で固定します。

| Module | Version | License | 用途 |
|---|---|---|---|
| `github.com/jackc/pgx/v5` | `v5.13.0` | MIT | PostgreSQL driver / pool（direct） |
| `github.com/jackc/pgpassfile` | `v1.0.0` | MIT | connection configuration（indirect） |
| `github.com/jackc/pgservicefile` | `v0.0.0-20240606120523-5a60cdf6a761` | MIT | connection configuration（indirect） |
| `github.com/jackc/puddle/v2` | `v2.2.3` | MIT | pool dependency（indirect） |
| `golang.org/x/sync` | `v0.22.0` | BSD-3-Clause | pool dependency（indirect） |
| `golang.org/x/text` | `v0.41.0` | BSD-3-Clause | driver dependency（indirect） |

CI は既存の PostgreSQL `18.7-bookworm` service image（DB は PostgreSQL License。Debian/GNU components は別ライセンス）を使います。Atlas v1.4.0 Community Edition の binary は Apache-2.0 です。

- `FORCE ROW LEVEL SECURITY` は table owner の通常 bypass を抑えますが、superuser と `BYPASSRLS` role は RLS を迂回できます。RLS の subject context は service process が供給するため、侵害された process や漏えいした runtime credential に対する隔離保証ではありません。
- この PoC は合成行と使い捨て CI database のみを使います。ローカル実行で DB case が skip された結果は、PostgreSQL runtime の実測証拠ではありません。
