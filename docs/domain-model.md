# ドメインモデル

DDD の Bounded Context で責務を分けます。以下は論理的な境界であり、8 個のマイクロサービスを作るという意味ではありません。

## Bounded Context

| Context | 責務 | 主要モデル |
|---|---|---|
| Identity & Resource | 管理対象の識別・関連付け | Person, Device, Place, Capability |
| Observation | 観測情報と証拠の管理 | Observation, Evidence, Source |
| Situation | 現在の生活状態の構築 | Fact, Activity, Situation |
| Intention | 本人の目的と行動要求の管理 | Goal, Intent, Obligation |
| Knowledge | 記憶や思いつきの保存 | Capture, Memory, Artifact |
| Planning & Assessment | 行動計画と状況評価 | Plan, Opportunity, Conflict, Risk |
| Intervention | 介入の選択・許可・評価 | Intervention, Policy, Outcome |
| Integration / Execution | 外部システムとの連携・操作 | Adapter, Agent, Command, Execution |

Personal OS 固有の価値を担う Core Domain は **Situation・Intention・Planning & Assessment・Intervention** の 4 領域です。実行結果は再び観測や状態更新に利用されます。

## Aggregate

| Context | Aggregate Root | 内部 Entity / Value Object |
|---|---|---|
| Identity & Resource | AgentRegistration | Collector, CapabilityGrant, CredentialRef |
| Observation | ObservationPolicy | CollectionRule, SamplingPolicy, RetentionPolicy |
| Situation | Activity | ActivitySegment, ActivityContext, CheckpointRef |
| Intention | Intent | DesiredState, Commitment, Authority |
| Intention | Obligation | ResolutionCondition, Deadline, ActivationCondition |
| Knowledge | Capture | ContentRef, Classification, Association |
| Planning & Assessment | Plan | PlanStep, Dependency, Estimate |
| Intervention | Intervention | Authorization, DeliveryPolicy, OutcomeRef |
| Integration / Execution | Execution | CommandRef, ExecutionAttempt, ExecutionResult |

- Aggregate 同士は原則 ID で参照する。Obligation の中に Plan を持たず、Plan が Obligation の ID を参照する（Plan の頻繁な更新が Obligation の更新競合を起こさないため）。
- Person / Device / Place / Site / Resource / Goal / Memory は、独立したライフサイクルや不変条件が必要になった段階で追加の Aggregate として確定する。
- Observation と Fact は区別する。観測は証拠であり、確定した状態ではない。

## メッセージモデル

| 種類 | 意味 | 宛先 | 例 |
|---|---|---|---|
| Observation | 観測した情報 | Observation Context | PC の操作状態 |
| Command | 操作の要求 | 1 つの論理的な Handler | `ResolveObligation` |
| Domain Event | 発生済みの出来事 | Context 内部の購読者 | `ObligationResolved` |
| Integration Event | 外部公開された出来事 | 他 Context・外部システム | `personal.intention.obligation.resolved.v1` |
| Query | 情報の取得要求 | Query Handler | `GetCurrentSituation` |

- Command は拒否され得る。Event は既に起きた出来事。
- Domain Event と Integration Event を分け、内部のリファクタリングが外部契約を壊さないようにする。

### 公開イベントの Envelope

Context 間の公開イベント契約には CloudEvents 1.0 を採用し、Go/TypeScript の PoC 範囲で確認済みです。Kotlin・実回線は未検証のため、利用前の確認事項として残します。

| 属性 | 用途 |
|---|---|
| `id` + `source` | 識別・重複排除 |
| `type` | 意味とスキーマバージョン |
| `subject` | 対象の Entity・Aggregate |
| `time` | 出来事の発生時刻 |
| `correlationid` | 一連の処理の関連付け |
| `causationid` | 直接の原因となった Command・Event |
| `aggregateversion` | Aggregate 内の更新順序 |
| `classification` | データの機密性 |
| `dataschema` | データ契約の参照先 |

命名規則: `personal.<context>.<entity>.<action>.v<major>`（例: `personal.observation.device.foreground-changed.v1`）。メッセージの意味と Broker 上の Subject は独立させる。

### Command の Envelope

独自の共通 Envelope を定義します。

- `id`, `type`, `target`（aggregate / id / `expected_version`）, `issuer`, `authorization_ref`
- `correlation_id`, `causation_id`, `idempotency_key`, `issued_at`, `expires_at`, `payload`
- `issuer` は申告情報であり、認証・認可の根拠にしない。認証された Principal と照合する。
- `expires_at` は排他的な上限とする（期限と同時刻は実行しない）。

## 整合性と配送

| 対象 | 整合性モデル |
|---|---|
| Aggregate 内部 | トランザクションによる強整合 |
| Aggregate の更新競合 | 楽観的並行性制御（`expected_version`） |
| Aggregate と Outbox | 同一トランザクション |
| 異なる Aggregate 間 / Read Model | 結果整合 |
| Agent の状態 | Lease・Heartbeat による鮮度管理 |
| 外部サービスとの同期 | Reconciliation による収束 |
| 実行認可・権限失効 | 実行直前に権威ある状態を確認（古い Projection だけに依存しない） |

- 配送は **At-least-once + Idempotent Consumer**。Transactional Outbox / Inbox で Dual Write を避ける。
- 外部操作の結果が不明な場合は Unknown 状態として記録し、照会で収束させる。外部操作の Exactly-once は仮定しない。
- 順序保証は Aggregate 単位。端末の観測ストリームの Sequence は `aggregateversion` とは別物。

## 永続化の方針

Event Sourcing は選択的に採用します。初期実装は State + Domain Event History で足り、Obligation と Intervention への Event Sourcing は後続の ADR で個別に判断します。

| 対象 | 初期方針 |
|---|---|
| AgentRegistration | State + Outbox |
| ObservationPolicy / Plan | State + Revision History |
| Intent / Activity | State + Domain Event History |
| Obligation / Intervention | Event Sourcing 候補 |
| Capture | State + Content Store（原本保存と削除を重視） |
| Execution | State + Attempt History |
| Observation | Append-only Log |
| Situation | Projection（観測から再構築） |

Message Broker のイベントが失われても、Aggregate の正本は失われない構成にします（Event Backbone と Event Store は別の役割）。

## Replay

| 種別 | 用途 | 本番状態 | 外部操作 |
|---|---|---|---|
| Rebuild | Read Model の再構築 | Projection のみ | なし |
| Simulation | 別ルールの判断を検証 | 更新しない | なし（認証情報を付与しない） |
| Recovery | 障害後の再開 | 更新する | 認可された場合のみ |

再現のため、判断時の Domain Event・Clock・Policy Version・Model Version・外部 API 結果・LLM 出力・Place Binding・Random Seed を記録します。LLM の再実行で同一結果が出ることは前提にせず、当時の出力を使います。過去の行動の再生から、別の通知への反応は分からない点に注意し、介入効果の予測と実測を区別します。

## Schema の変更

イベントのスキーマはバージョン付きで管理し、アクセス制御は Classification に従います。詳細は実装時に `contracts/` で定義します。
