# 依存ライセンス方針

Personal OS は Apache License 2.0 で公開する。新しい依存・配布物を追加するときは、実際の版、直接・間接依存、配布方法を確認する。ライセンスが不明または承認されていない依存を採用しない。

## 分類

| 分類 | 例 | 方針 |
|---|---|---|
| Permissive | MIT、Apache-2.0、BSD、ISC、PostgreSQL | 原則許可。著作権・通知条件を確認する |
| Weak copyleft | MPL-2.0、EPL、LGPL | 対象ファイル、結合方法、配布条件を個別確認する |
| Strong copyleft | GPL、AGPL | 製品へ直接組み込まない。独立サービス/API連携は結合関係を確認する |
| Source available / proprietary | BSL、SSPL、商用契約など | 個別承認がない限り採用しない |
| Unknown | 不明、未設定 | 確認が終わるまで採用しない |

## 決定済みの扱い

- Atlas は Community Edition を使う。独自利用条件がある edition や標準配布 binary は使わない。CI installer と image も確認する。
- Rapid は既存の許可に基づき、テスト依存として使える。製品 binary に含めず、改変して配布する場合は対象ファイルの MPL 条件を守る。
- 外部サービスを公開 API 経由で使う場合も、プロセスが分かれているだけで独立著作物とはみなさない。通信・結合の程度を確認する。
- ライセンスの確認結果は、確認した版と範囲を記録する。公開情報の調査を依存バージョン確定後の監査と同一視しない。

## 配布物

| 配布物 | 確認対象 | 表示・生成方針 |
|---|---|---|
| Go server / PC binary | 実際の Go module と build 依存 | CLI または同梱ファイルで notices を閲覧できるようにする |
| Android APK | 実際の Gradle 依存、同梱 asset | アプリ内で offline OSS licenses を閲覧できるようにする |
| Container image | 最終 image の構成要素 | SBOM と notices を生成する |

Web 画面は Go server に含め、独立した frontend 配布物は作らない。依存情報は build 時に生成し、実行時の外部照会を要求しない。不明・未承認の license は CI を失敗させる。生成物を手編集で維持せず、手作業が必要な asset の情報だけを source として管理する。

ライセンス検出・SBOM 生成は既存ツールを使い、実際の配布版と対象範囲を検査する。ツール名・version は実装時に pin する。ツールの結果は法的な互換性判断を代替しない。

承認済み例外は [`exceptions.md`](exceptions.md) に理由と範囲を記録する。
