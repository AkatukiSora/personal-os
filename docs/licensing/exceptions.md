# ライセンスの例外

承認された例外のみを記録します。CI を通すための迂回は認めません。

| 依存 | ライセンス | 利用範囲 | 承認理由 | 条件 |
|---|---|---|---|---|
| Rapid | MPL-2.0 | テストのみ | Property-based Test に必要。Personal OS の独自コードは MPL の対象にならず、製品バイナリにも含まれない | 改変して再配布する場合は対象ファイルの MPL を維持する |
| Atlas Community v1.4.0（実行ファイルに含まれる MPL-2.0 依存: `go-sql-driver/mysql` v1.9.3、`hashicorp/hcl/v2` v2.18.1、`hashicorp/go-cleanhttp` v0.5.2、`hashicorp/go-retryablehttp` v0.7.7） | MPL-2.0（Atlas 本体は Apache-2.0） | 開発と CI での外部ツール利用のみ。Core にリンクせず、製品・コンテナ・インストーラー・配布アセットに同梱せず、実行ファイルを再配布しない | スキーマ管理に使う Community ツールを、製品への組込み・再配布とは別の境界で限定利用するため。管理者承認: 2026-12-07 | Atlas と当該依存を改変せず、公式の Community 配布元から直接取得する。版は v1.4.0、実行ファイルの SHA-256 は `5f964b94afdb069661fb180fb07c2a536b8bccc6262296e3268411dfea3b95cc` で、取得 URL は `scripts/ci/tool-pins.json` と一致させる。mirror・cache・CI artifact への実行ファイルの移送を新たに行う場合は、配布境界を再確認する。他のライセンス、他のツール、別の版には適用しない。版・digest・配布元・利用経路が変わった時点、または新たな義務が判明した時点で再審査する |
