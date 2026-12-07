# 設計判断の記録（ADR）

設計判断の索引です。番号は設計段階で採番したもので、欠番は撤回・統合・未採用です。ADR は書き換えず、置換する新しい ADR で上書きします。

状態: 確定 / 採用方針 / PoC 待ち / 提案 / 撤回

## アーキテクチャ

| ADR | 決定 | 状態 |
|---|---|---|
| 001 | DDD による Bounded Context の分離 | 採用方針 |
| 002 | CQRS による Read Model の分離 | 採用方針 |
| 003 | CloudEvents による公開イベント契約 | 採用方針 |
| 004 | Transactional Outbox / Inbox | 採用方針 |
| 005 | At-least-once Delivery + Idempotent Consumer | 採用方針 |
| 006 | 楽観的並行性制御 | 採用方針 |
| 007 | Process Manager による長期処理管理 | 採用方針 |
| 008 | 永続 Scheduler と再評価機構 | 採用方針 |
| 009 | 選択的な Event Sourcing | 採用範囲未確定 |
| 010 | Replay と本番実行の分離 | 採用方針 |
| 011 | Observation の保持期間と削除可能性 | 詳細未確定 |
| 012 | Agent・Capability 単位の認可 | 採用方針 |
| — | オニオンアーキテクチャ + DI | 確定 |
| — | 個人適応と配布ソフトウェアの分離、設定の階層化 | 確定 |
| — | 個人適応の版管理は Git に限定しない | 確定 |
| — | Test Intent Policy（すべてのテストに存在理由を書く） | 確定 |
| — | Library-first（自前実装には明確な理由を要する） | 確定 |

## 技術選定

| ADR | 決定 | 状態 |
|---|---|---|
| 045 | DBOS Go SDK を採用 | 確定 |
| 052 | Sign in with ChatGPT を AI Provider の採用候補に追加 | 候補（PoC 待ち） |
| 053 | sqlc・pgx・Atlas を採用 | 確定 |
| 073 | Backend と Frontend のソースを分離 | 確定 |
| 074 | ソースの分離とデプロイの分離を独立させる（同梱・独立配布の両対応） | 確定 |
| 075 | Protobuf を API 契約の正本とする | 提案 |
| 076 | Rapid による Property-based Testing | 確定 |
| 077 | PBT をドメイン不変条件・状態遷移に重点適用 | 採用 |

## セキュリティ・認証

| ADR | 決定 | 状態 |
|---|---|---|
| 054 | Human・Agent・Workload・Provider の Identity 分離 | 採用方針 |
| 055 | Capability Grant と属性ベースの認可 | 採用方針 |
| 056 | AI Reasoner と Execution Authorization の分離 | 採用方針 |
| 057 | PostgreSQL による多層的なアクセス制御 | 採用方針 |
| 058 | 個人データの保持期間・派生情報の管理 | 採用方針 |
| 059 | 自己改善による権限拡張の禁止 | 採用方針 |
| 060 | Credential Broker による認証情報の隔離 | 採用方針 |
| 061 | PoC の再現性・検証目的・合格条件の記録 | 採用方針 |
| 062 | ソフトウェアサプライチェーンの検証 | 採用方針 |
| 064 | Better Auth への依存を取りやめる | 確定 |
| 065 | Passkey・外部 OIDC をサポート（ID/パスワードは撤回） | 確定 |
| 071 | Personal OS を OIDC Relying Party として実装 | 確定 |
| 072 | 標準配布に軽量 IdP を同梱 | 確定 |
| 078 | 同梱 IdP を必要最小限の認証基盤として扱う | 確定 |
| 079 | Pocket ID を標準 IdP として採用（Rauthy は取り下げ） | 確定 |
| 080 | IdP 固有機能への依存を最小化 | 採用 |

## ライセンス

| ADR | 決定 | 状態 |
|---|---|---|
| 081 | Personal OS を permissive license（Apache-2.0）で公開 | 確定（Apache-2.0 を選択） |
| 082 | Atlas Community Edition を採用 | 確定 |
| 083 | Rapid を MPL-2.0 のテスト依存として許可 | 確定 |
| 084 | Copyleft OSS とは独立した API 連携を優先 | 採用 |
| 085 | CI による依存ライセンス検証 | 採用 |
| 086 | リリース時の SBOM・Third-party Notice 管理 | 採用 |
| 087 | 各配布物に Third-party Licenses の閲覧機能を設ける | 確定 |
| 088 | ライセンス情報をビルド時に自動生成 | 確定 |
| 089 | ライセンス情報の共通データ形式を定義 | 確定 |
| 090 | ライセンス情報をオフラインで閲覧可能にする | 確定 |
| 091 | 未承認ライセンスの検出を CI の失敗条件にする | 確定 |

## CI・検証

| ADR | 決定 | 状態 |
|---|---|---|
| 093 | 通常 CI の service DSN と Testcontainers の適用境界 | 採用（供給方式の境界。POC-018 の実測・方式採用は別途） |

## 今後の運用

新しい判断は `docs/adr/NNNN-title.md` として追加し、この索引を更新します。
