# ロードマップ

最終的な論理構成は大規模ですが、最初は 1 つの End-to-End シナリオ（外出予定への対応: UC-03・UC-04・UC-09）を成立させるために必要なものだけを実装します。個人データの分離と移植性の制約は、Increment 1 から適用します。

## Increment 1 — Walking Skeleton

全レイヤーを貫通する最小構成。

- Aggregate・Repository・DI・Composition Root
- Event Backbone・Outbox・Inbox
- Agent 登録・Observation Ingestion
- 通知 Capability
- 永続 Scheduler
- 認証（OIDC RP + Pocket ID）
- ドキュメント以外の CI の追加（Go の lint / test、ライセンス検査）

## Increment 2 — 予定と行動の統合

- Google Calendar・Vikunja の Adapter
- Intent・Obligation・Plan
- PC・Android Agent の基本観測
- Situation Assessment
- 外出準備・予定忘却に対する介入

## Increment 3 — 個人適応

- Feedback 収集
- 個人向け Revision Store
- 準備時間の学習
- 通知タイミングの改善
- Replay・Shadow 評価

## Increment 4 — 汎用化・再配布

- Extension SDK
- 宣言的な Workflow
- 初期セットアップ・Agent 登録 UI
- 個人データの Export / Import
- Migration・アップデート機構
- Third-party Licenses の閲覧機能・SBOM
