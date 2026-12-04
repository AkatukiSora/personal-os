# セキュリティ

## 保護対象と信頼境界

保護対象は、観測データ（位置・活動）、個人の学習結果、メール・予定などの外部サービスの情報、認証情報（OAuth Token を含む）、本人の意思決定権です。

主な脅威は次のとおりです。

- 未認証・乗っ取られた Agent による偽の観測の注入
- メール・Web など外部コンテンツからの Prompt Injection
- AI の出力による過大な権限行使
- 自己改善による権限・収集範囲の拡張
- 個人データの意図しない外部 Provider への送信
- 利用者間のデータの越境（再配布時）

## 認証と認可

- Human・Agent・Workload・Provider の Identity を分離する。
- 認可は **Capability Grant + 属性ベース**で判定する。Grant には有効期限がある。
- AI Reasoner と Execution Authorization を分離する。AI は提案し、実行可否は認可が決める。
- 認証情報は Credential Broker に隔離し、LLM・ログ・リポジトリに露出させない。
- Agent の登録は、本人の承認を伴う登録フローを通す。SPIFFE/SPIRE の採用範囲は PoC で決める。
- 操作はリスクで分類し、高リスクの操作は本人の確認を要する。

## Prompt Injection

外部コンテンツは本人の Command として扱いません。外部由来のテキストから Command を生成する経路では、データと指示を分離し、出力を構造化・検証し、必要な認可を通します。

## データ分離

PostgreSQL で Schema と Role を分離し、Row-Level Security を併用します。個人データには保持期間と派生情報の管理方針を設け、収集の最小化を原則にします。自己改善は、収集・削除方針を緩和できません。

## OpenAI のサブスクリプション枠の利用

Sign in with ChatGPT（SIWC）による、利用者自身のサブスクリプション枠の利用を採用候補としています（未検証。公開資料に基づく）。

| 項目 | 方針 |
|---|---|
| 利用範囲 | 利用者本人の枠のみ。他の利用者への流用・汎用 API プロキシ化は不可 |
| バックグラウンド処理 | 本人の明示的な同意が必要 |
| 従量課金 | 明示的な許可なく切り替えない |
| Responses API | `store: false`・`stream: true`。会話状態は Personal OS 側が保持 |
| 非対応（Preview 時点） | Background Mode・Hosted MCP・Code Interpreter・画像生成 |
| Token Refresh | 論理的な Credential Manager 1 か所に集約し、直列化する |

Kubernetes などのセルフホスト環境への適用は、Pod 再作成に依存しない Host ID、Refresh Token の暗号化永続化、Replica 間の Refresh 競合防止、認証解除時の破棄、公式利用条件との整合を PoC で確認します。

## セキュリティ不変条件

Security Test と Property-based Test の根拠です。

| ID | 不変条件 |
|---|---|
| SEC-001 | 認証されていない Agent からの観測を受理しない |
| SEC-002 | AI の出力は権限付与の根拠にならない |
| SEC-003 | 外部コンテンツは本人の Command として扱わない |
| SEC-004 | 有効な認可なしに外部操作を実行しない |
| SEC-005 | 自己改善によって権限を拡張できない |
| SEC-006 | 個人データは他の利用者へ越境しない |
| SEC-007 | 個人データを無許可で外部 Provider へ送信しない |
| SEC-008 | OAuth Token を LLM・ログ・リポジトリへ露出しない |
| SEC-009 | 本人による停止・取消を AI が上書きできない |
| SEC-010 | 期限切れの認可による新規操作を拒否する |
| SEC-011 | 本番環境の Credential を Simulation に付与しない |
| SEC-012 | AI 利用枠の共有・制限回避を行わない |
| SEC-013 | 明示的な許可なく従量課金へ切り替えない |
| SEC-014 | 個人データの収集・削除方針を自己改善で緩和しない |

## サプライチェーン

依存関係の脆弱性検査、Secret Leak 検査、ライセンス検査を CI に含めます。リリース時に SBOM と Third-party Notices を生成します（[licensing/](licensing/dependency-policy.md)）。

## 脆弱性の報告

[SECURITY.md](../SECURITY.md) を参照してください。
