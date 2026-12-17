# ライセンスの例外

承認された例外のみを記録します。CI を通すための迂回は認めません。

| 依存 | ライセンス | 利用範囲 | 承認理由 | 条件 |
|---|---|---|---|---|
| Rapid | MPL-2.0 | テストのみ | Property-based Test に必要。Personal OS の独自コードは MPL の対象にならず、製品バイナリにも含まれない | 改変して再配布する場合は対象ファイルの MPL を維持する |
| Atlas Community v1.4.0（実行ファイルに含まれる MPL-2.0 依存: `go-sql-driver/mysql` v1.9.3、`hashicorp/hcl/v2` v2.18.1、`hashicorp/go-cleanhttp` v0.5.2、`hashicorp/go-retryablehttp` v0.7.7） | MPL-2.0（Atlas 本体は Apache-2.0） | 開発・CI の外部ツール利用と、本番 migration Job での公式 Community container の実行。製品バイナリにリンクせず、本番アプリ image に同梱・再配布しない | スキーマ管理と本番 migration に公式 Community ツールを使い、製品 image への組込み・再配布から分離するため。管理者承認: 2026-12-17 | Atlas と当該依存を改変せず、開発用実行ファイルは公式の Community 配布元から直接取得する。版は v1.4.0、実行ファイルの SHA-256 は `5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc` で、取得 URL は `scripts/ci/tool-pins.json` と一致させる。本番 migration Job は公式 `arigaio/atlas:1.4.0-community-distroless@sha256:972b99f8a90fd513d8a1ed97e525ea59702e41e40be260c315ad5892fac46706` を直接 pull して実行し、自前 image への同梱・再配布はしない。mirror・cache・CI artifact への実行ファイルの移送を新たに行う場合は、配布境界を再確認する。他のライセンス、他のツール、別の版には適用しない。版・digest・配布元・利用経路が変わった時点、または新たな義務が判明した時点で再審査する |
