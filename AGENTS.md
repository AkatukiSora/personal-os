# AGENTS.md

このリポジトリで作業する開発エージェントと人間のための規約です。設計の根拠は `docs/` と `docs/adr/` にあります。矛盾を見つけたら、実装で黙って吸収せず ADR か Issue で指摘してください。

## プロジェクトの要点

- 目的: ADHD に由来する実行機能の困りごとを外部から補助する、再配布可能なイベント駆動基盤。
- 現在のフェーズ: 設計完了・MVP 実装準備。最初の実装は Walking Skeleton（`planning/roadmap.md`）。
- 本人の意思が常にシステムの判断より優先される。生産性の最大化は目的ではない。

## Architecture Principles

- Bounded Context ごとにオニオンアーキテクチャと依存性逆転を保つ。Domain 層は Infrastructure 層に依存しない。
- 交換可能な部品（永続化・推論・外部連携）は DI で注入する。Composition Root 以外で具体実装を生成しない。
- 他 Context の Aggregate・Repository を直接操作しない。Aggregate 間は ID で参照する。
- ドメイン不変条件を AI Provider から独立させる。AI の出力を権限付与の根拠にしない。
- 責務のない抽象化を、構造の見た目を揃えるためだけに導入しない。
- 自前実装より既存ライブラリを優先する。自前にする場合は理由を ADR に残す。

## Distribution and Personal Adaptation

- リポジトリに置くのは、利用者に依存しないコード・ドキュメント・スキーマ・既定ポリシー・テスト fixture のみ。
- 個人情報、行動履歴、学習済みパラメータ、認証情報、インスタンス固有の適応結果をコミットしない。
- 個人への適応は利用者の実行環境内で保存し、版管理する（Git とは限らない）。ソフトウェア更新と個人適応は独立したライフサイクルを持つ。
- 設定は `System Guardrails > Instance Constraints > User Preferences > Learned Profile > Application Defaults` の順に優先する。上位の制約を下位が緩和できない。本人が明示した値を学習結果で上書きしない。
- 自己改善は自身の権限やデータ収集範囲を拡張できない。

## Testing Principles

詳細は `docs/testing.md`。

- すべてのテストに、存在理由（Why / Risk / Invariant または Contract）をコメントで書く。処理内容の説明ではなく、防ぎたい失敗を書く。
- 守るべき振る舞い、ドメイン不変条件、境界値、失敗処理、セキュリティ特性を守るテストを優先する。
- 設定値や実装詳細を複製するだけのテストを書かない。カバレッジ目的のテストを生成しない。
- テストデータは合成データまたは独立にサニタイズしたものにする。実際の個人データを持ち込まない。
- 提案した実装を通すために既存テストや評価基準を弱めない。
- 時刻は Clock Port の Fake を注入して制御する。Mock Framework は単純な Fake で足りない場合のみ使う。

## Licensing Policy

詳細は `docs/licensing/dependency-policy.md`。

- 本プロジェクトは Apache-2.0。互換性を保つ。
- 依存は MIT / Apache-2.0 / BSD / ISC など permissive を優先する。Weak copyleft は個別に確認する。
- Rapid（MPL-2.0）はテスト依存として明示的に許可する。
- GPL / AGPL のコードを承認なしに Core に組み込まない。独立した外部サービスを公開 API で連携するのは可。
- Atlas は Community Edition を使う（独自契約の標準配布バイナリを使わない）。
- ライセンス不明・非互換の依存は、レビューが済むまで採用しない。
- 直接依存・間接依存・生成コード・同梱アセット・コンテナイメージ・再配布バイナリを確認する。
- 必要な著作権表示・ライセンス全文・ソース提供義務を保持する。AI モデルの重みと外部 AI サービスの規約はライブラリのライセンスとは別に扱う。
- 承認済みの例外は `docs/licensing/exceptions.md` に理由とともに記録する。
- CI を通すためだけにライセンスチェックを迂回しない。

## Security Invariants

`docs/security.md` の SEC-001〜014 と `docs/architecture.md` の ARCH-001〜012 は、Architecture / Security / Property-based テストの根拠になる。これらを緩める変更は ADR を伴うこと。

## 変更の進め方

- 1 PR = 1 つの関心事。Conventional Commits 形式のタイトルを使う。
- PR 本文は単独で読めること。動機・変更内容・検証方法・リスクを書き、会話の経緯や内部のタスク名を残さない。
- 設計判断を変える場合は `docs/adr/` を更新する。ADR は書き換えず、置換する新しい ADR で上書きする。
- `main` 相当（既定ブランチ）への直接 push は不可。PR を通す。
- ドキュメントの変更は `.github/workflows/ci.yaml`（markdownlint / リンク検査）を通す。

## 未検証の事項

`planning/poc-backlog.md` の PoC は、採否を再議論するためではなく、実装方法と制約を確認するためのもの。重大な問題が見つかった場合のみ選定を再検討する。未検証の主張をドキュメントに事実として書かない。
