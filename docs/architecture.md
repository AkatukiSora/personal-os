# アーキテクチャ

## 基本方針

- Bounded Context ごとに **オニオンアーキテクチャ**を採用し、**DI** で粗結合を保つ。
- 自前実装より **ライブラリ・既存 OSS** を優先する（自前にするには明確な理由が要る）。
- 配布する汎用ソフトウェアと、個人への適応を分離する。
- 論理的に分けても、物理的に分割する必要はない。ソースの分離とデプロイの分離は独立した選択とする。

## 論理構成（Plane）

| Plane | 役割 |
|---|---|
| Distribution Plane | 再配布可能なソフトウェアのライフサイクル（版・更新・拡張） |
| Control Plane | 望ましい状態（Desired State）の管理と、実行環境内の Revision 管理 |
| Data Plane | 観測の取り込み、イベント配送、状態更新、介入の実行 |
| Learning Plane | 個人適応の学習・評価・提案。認可を迂回して変更を適用しない |
| Edge Plane | PC・Android の Agent。オフラインでも動作し、復帰時に再同期する |

Agent は薄く保ち、既存 Watcher・既存アプリの再利用を優先します（詳細は [technology.md](technology.md)）。

## 設定の階層

上位の制約を下位の設定が緩和できません。

```text
System Guardrails      変更不能な不変条件・安全性制約        （最優先）
Instance Constraints   管理者が指定する権限・資源・収集制限
User Preferences       本人が明示した設定・意思
Learned Profile        自己改善で獲得した個人特性
Application Defaults   ソフトウェアが提供する汎用初期値      （最低優先）
```

- 例: 準備時間は Defaults 30 分 / Learned 45 分 / User 60 分 → 有効値 60 分。本人の明示値を学習が上書きしない。
- 位置情報の収集許可のような制約は上書きではなく積集合を取る（Instance と User の両方を満たす）。
- Learned Profile は確定的な性格や意思として扱わない。サンプル数・推定手法・信頼度を保持する。

## 自己改善

個人への適応と、ソフトウェア自体の改善を別の仕組みで扱います。

| 対象 | 正本 | 版管理 |
|---|---|---|
| ソースコード・既定ポリシー・スキーマ | Git リポジトリ | Git |
| 準備時間・反応傾向・通知タイミング等の個人適応 | 利用者の実行環境 | 実行環境内の Revision Store（Git とは限らない） |

- 学習は可能な限り決定論的な手法を優先する（準備時間は中央値・分位点、通知経路は状況別成功率など）。LLM は仮説の発見・意味的分類・構造化出力による Workflow 提案に使う。
- 改善の効果検証は決定論的な評価・実績比較で行う。
- 提案は Replay / Shadow 評価を経て適用し、Revision から巻き戻せるようにする。
- 自己改善は権限・データ収集範囲を拡張できない。本人の停止・取消を無効化できない。
- ソフトウェア更新で個人適応状態が失われてはならない。個人適応は自動で Upstream へ転送しない。

## 介入の設計

介入は効用（本人への効果）と、注意への負荷・予算（Intervention Budget）の間で選びます。通知経路は状況に応じた Capability から選び、実行前に認可を確認します。LLM は提案までを担い、実行可否を決めません。

## 縮退運転

LLM・ネットワーク・個別の Adapter が停止しても、基本機能（時刻ベースの通知・記録）が成立します。Agent はオフライン時に有効期限付きの範囲で動作し、復帰時に状態を再同期します。

## システム横断の不変条件

Architecture Fitness Function として CI・Integration Test で継続検証します。

| ID | 不変条件 |
|---|---|
| ARCH-001 | Domain 層が Infrastructure 層に依存しない |
| ARCH-002 | 他 Context の Aggregate・Repository を直接操作しない |
| ARCH-003 | Agent が任意の Domain Event を発行できない |
| ARCH-004 | Learning Plane が認可を迂回して変更を適用できない |
| ARCH-005 | 個人適応結果が Upstream へ自動転送されない |
| ARCH-006 | 他の利用者の学習結果を無許可で参照できない |
| ARCH-007 | AI を利用できない環境でも基本機能が成立する |
| ARCH-008 | ソフトウェア更新によって個人適応状態が消失しない |
| ARCH-009 | Simulation 環境が本番の外部操作を実行できない |
| ARCH-010 | すべてのテストに存在理由が記載されている |
| ARCH-011 | 本人の停止・取消要求を自己改善機構が無効化できない |
| ARCH-012 | 観測情報の欠損を確定的な状態変化として扱わない |

## リポジトリ構成（予定）

```text
personal-os/
├── AGENTS.md
├── cmd/            実行ファイルのエントリポイント
├── internal/       Bounded Context ごとの実装
├── agents/         PC・Android Agent
├── contracts/      API・イベント・Command の契約（Protobuf 等）
├── defaults/       既定の policies / workflows
├── evaluations/    synthetic（合成データ）と guardrails
├── tests/
├── deploy/
├── docs/
└── planning/
```

利用者の実行環境（`instance/` 相当）に置く個人データは論理的な分類であり、PostgreSQL や Object Storage に格納します。リポジトリには置きません。
