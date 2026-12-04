# 依存ライセンス方針

Personal OS は Apache-2.0 で公開します。依存ライセンスの確認は人手に頼らず、CI で検出します。

## 分類

| 分類 | ライセンス | 方針 |
|---|---|---|
| Permissive | MIT, Apache-2.0, BSD-2-Clause, BSD-3-Clause, ISC, PostgreSQL | 原則許可 |
| Weak copyleft | MPL-2.0, EPL, LGPL | 個別確認 |
| Strong copyleft | GPL, AGPL | Core への組み込みは原則禁止 |
| Source available | BSL, SSPL, Elastic License など | 原則不採用 |
| Proprietary | 独自商用ライセンス | 個別承認 |
| Unknown | 不明・未設定 | 承認まで採用禁止 |

GPL / AGPL の OSS でも、独立した外部サービスとして公開 API で連携することは禁止しません。ただしプロセスを分けただけで独立した著作物になるとは限りません。通信内容や結合の程度を確認してください。

## 個別の判断

| 対象 | ライセンス | 扱い |
|---|---|---|
| Rapid | MPL-2.0 | テスト依存として許可。製品バイナリに含まれない。改変して再配布する場合は対象ファイルの MPL を維持する |
| Atlas | Apache-2.0（Community Edition） | Community Edition のみ使う。標準配布バイナリは独自の利用契約のため使わない。CI のインストーラー・イメージも確認する |
| Pocket ID | BSD-2-Clause | 同梱 OSS として扱い、同梱物のライセンス表示に含める |
| ActivityWatch / awatcher | MPL-2.0 | 独立プロセス・API 連携 |
| OwnTracks Android | EPL-1.0 | 独立アプリ連携。コードを直接流用する場合は条件を確認する |
| Vikunja / Grafana | AGPL-3.0 | 外部 API 連携・独立サービスとして利用 |

主要ライブラリのライセンスは公開情報に基づく確認で、依存バージョンの確定後に間接依存を含めて監査します。

## 配布物に含める情報

各配布物にサードパーティライセンスを閲覧できる機能を設け、ビルド時に依存関係から自動生成します。実行時に外部へ問い合わせず、オフラインで閲覧できます。

| 配布物 | 表示場所 | 生成元 |
|---|---|---|
| Web UI | 設定 → About → Licenses | `package-lock.json`・実際のバンドル依存 |
| Backend | Web UI・CLI・同梱ファイル | `go.mod`・`go.sum`・実際のビルド依存 |
| PC Agent | 設定・CLI | `go.mod`・`go.sum` |
| Android Agent | 設定 → オープンソースライセンス | Gradle の依存関係 |
| コンテナイメージ | 同梱ライセンスファイル・SBOM | 最終イメージの構成要素 |

- 共通の JSON 形式（`schema_version`, `component`, `dependencies[name, version, license, repository, license_text, notice]`）に変換する。ライセンスの検出エンジンは自作せず、各ツールの出力を変換する部分のみ実装する。
- 直接依存と間接依存、実際に配布される依存、フォント・アイコン・画像などのアセットを対象にする。開発・テスト専用の依存とは区別する。
- 不明・未承認のライセンスは CI を失敗させる。
- 生成物は原則 Git で手動管理せず、ビルド時に再生成する。手動補足が必要なアセットの情報のみ、ソースとして管理する。

## ツール（予定）

| 対象 | ツール |
|---|---|
| Go | go-licenses |
| TypeScript | license-checker-rseidelsohn など |
| Android | Google OSS Licenses Plugin など |
| コンテナ・SBOM | Syft（SPDX JSON） |

これらはライセンス確認の支援であり、法的な互換性の最終判定ではありません。ツールと生成スキーマは実装時に確定します。

## 例外

承認した例外は [exceptions.md](exceptions.md) に理由とともに記録します。
