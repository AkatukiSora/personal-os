# PoC バックログ

各 PoC は、**目的・再現手順・合格条件**を記録します。実環境でしか確認できないものは CI に入れず、ここで管理します。

状態: 未着手 / 進行中 / 完了

| ID | 検証内容 | 確認する点 | 状態 |
|---|---|---|---|
| POC-001 | DBOS Go SDK | Scheduler・Workflow の永続化と障害復旧、Step から外部呼び出しを行う構成、Watermill との責務分離 | 未着手 |
| POC-002 | Watermill + PostgreSQL | Outbox / Inbox、重複配送時の冪等性、順序 | 未着手 |
| POC-003 | cel-go | Policy を式として評価する際の安全性（実行時間・副作用） | 未着手 |
| POC-004 | Atlas Community Edition | `migrate diff / apply / status` の動作と、CI のインストール経路が Community Edition であること | 未着手 |
| POC-005 | Sign in with ChatGPT | ローカル OAuth・セルフホスト環境での Token 永続化・Refresh の直列化・認証解除時の破棄、公式利用条件との整合 | 未着手 |
| POC-006 | awatcher（KDE Wayland） | ウィンドウ・アイドル観測、保持期間・プライバシー設定 | 未着手 |
| POC-013 | Pocket ID と Go Core の OIDC 連携 | Authorization Code + PKCE、Token 検証 | 未着手 |
| POC-014 | 外部 IdP（authentik）への接続先変更 | Personal OS 側の変更なしで切り替えられる | 未着手 |
| POC-015 | Passkey の登録・アカウント回復 | 回復手順が Pocket ID で完結する | 未着手 |
| POC-016 | 初期管理者・OIDC Client の構成自動化 | 手作業なしでセットアップできる | 未着手 |
| POC-017 | セッション失効・CSRF・Token 検証 | 失効が即時に反映される | 未着手 |
| POC-019 | IdP 変更時の Person と Identity の再関連付け | 個人データが失われない | 未着手 |

ID は設計段階の採番で、欠番は取り下げた検証（Better Auth・Rauthy 向け）です。

## 合格条件の書き方

- 何が確認できれば合格か（再現可能な観測）
- 不合格のとき何を再検討するか
- 実施した環境とバージョン（測定した値と、公開資料の値を区別する）
