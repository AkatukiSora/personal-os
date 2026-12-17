# AGENTS.md

このリポジトリで作業する開発エージェントと人間のための規約です。設計の根拠は `docs/` と `docs/adr/` にあります。矛盾を見つけたら、実装で黙って吸収せず ADR か Issue で指摘してください。

## プロジェクトの要点

- 目的: ADHD に由来する実行機能の困りごとを補助する、本人専用の生活補助アプリ。価値の核は「状況の自動把握」「予定から逆算した通知」「思考の退避」の3つ。
- 構成: Go の Web アプリと PostgreSQL、Kotlin の Android アプリ、PC の観測 subcommand。実装順は `planning/roadmap.md`。
- 本人の意思が常にシステムの判断より優先される。生産性の最大化は目的ではない。
- 判断基準: 書かずに済むなら書かない、使えるまでを短くする、本人の意思と計算を正しく扱う。「将来必要かもしれない」を理由に機能や抽象を足さない。

## Architecture Principles

- 一般的なレイヤードアーキテクチャを使う。時刻計算などのドメインの判断は純粋な関数にし、HTTP・DB・外部送信を持ち込まない。
- 差し替えが実際に必要な境界（時刻、DB、外部送信、OS 固有の観測）だけを interface にする。OS 固有部分は Go の build constraint でビルド対象ごとに差し替える。
- 責務のない抽象化、未使用の interface、共通 envelope、plugin registry を先に作らない。
- AI の出力を権限付与や実行の根拠にしない。LLM がなくても核の3機能は動く。
- 自前実装より既存ライブラリを優先する。認証・session・暗号は確立したライブラリを使い、自作しない。自前にする場合は理由を ADR に残す。

## Distribution and Personal Adaptation

- リポジトリに置くのは、利用者に依存しないコード・ドキュメント・スキーマ・既定値・合成 fixture のみ。
- 個人情報、予定、位置、行動履歴、認証情報、個人の設定値をコミットしない。
- 設定は `System Guardrails > Instance Constraints > User Preferences > Learned Profile > Application Defaults` の順に優先する。上位の制約を下位が緩和できない。本人が明示した値を学習結果で上書きしない。
- 観測できない状態（在宅、移動、作業中、完了）を確定情報として扱わない。通知の送信を行動の完了として扱わない。

## Testing Principles

詳細は `docs/testing.md`。

- すべてのテストに、存在理由（Why / Risk / Contract）をコメントで書く。処理内容の説明ではなく、防ぎたい失敗を書く。
- 守るべき振る舞い、境界値、失敗処理、認証・停止などのセキュリティ特性を守るテストを優先する。
- 設定値や文字列リテラルを複製して照合するだけのテストを書かない。カバレッジ目的のテストを生成しない。
- テストデータは合成データにする。実際の個人データを持ち込まない。
- 提案した実装を通すために既存テストや評価基準を弱めない。
- 時刻は Fake の Clock を注入して制御する。DB の振る舞いは使い捨ての PostgreSQL で確認し、DB がないための skip を成功扱いにしない。

## Licensing Policy

詳細は `docs/licensing/dependency-policy.md`。

- 本プロジェクトは Apache-2.0。互換性を保つ。
- 依存は MIT / Apache-2.0 / BSD / ISC など permissive を優先する。Weak copyleft は個別に確認する。
- Rapid（MPL-2.0）はテスト依存として明示的に許可する。
- GPL / AGPL のコードを承認なしに組み込まない。独立した外部サービスを公開 API で連携するのは可。
- Atlas は Community Edition を使う。
- ライセンス不明・非互換の依存は、レビューが済むまで採用しない。配布する Go binary・コンテナイメージ・Android APK の直接・間接依存を確認する。
- 承認済みの例外は `docs/licensing/exceptions.md` に理由とともに記録する。
- CI を通すためだけにライセンスチェックを迂回しない。

## Security

`docs/security.md` の脅威モデルと不変条件が、認証・端末・位置情報・外部送信の実装とレビューの根拠になる。これらを緩める変更は ADR を伴うこと。

## 変更の進め方

- 1 PR = 1 つの関心事。Conventional Commits 形式のタイトルを使う。
- PR 本文は単独で読めること。動機・変更内容・検証方法・リスクを書き、会話の経緯や内部のタスク名を残さない。
- 設計判断を変える場合は `docs/adr/` を更新する。ADR は書き換えず、置換する新しい ADR で上書きする。
- 既定ブランチへの直接 push は不可。PR を通す。
- ドキュメントの変更は `.github/workflows/ci.yaml`（markdownlint / リンク検査）を通す。
- 未検証の主張をドキュメントに事実として書かない。実装していない機能を実装済みと書かない。
