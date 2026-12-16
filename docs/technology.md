# 技術選定

原則は **Library-first / OSS-first** です。自前実装は、既存の選択肢で要求を満たせない明確な理由がある場合に限ります。

状態の凡例は [README.md](README.md#文書の状態) を参照してください。

## Backend

| 領域 | 技術 | 状態 |
|---|---|---|
| 言語 | Go | 確定 |
| データベース | PostgreSQL | 確定 |
| データアクセス | sqlc + pgx | 確定 |
| マイグレーション | Atlas（Community Edition） | 確定 |
| 永続ワークフロー・Scheduler | DBOS Go SDK | 確定（実装方法を PoC で確認） |
| イベント配送 | Watermill（PostgreSQL） | 確定（実測済みの Outbox/Inbox と DBOS 引継ぎの範囲。exactly-once は主張しない） |
| ポリシー評価 | cel-go | PoC 待ち |
| API | Connect RPC + Protobuf（契約の正本は Protobuf） | 確定（Go/TypeScript の PoC 範囲で確認済み） |
| 公開イベント | CloudEvents 1.0 | 確定（Go/TypeScript の PoC 範囲で確認済み。Kotlin・実回線は未検証で利用前に確認） |
| AI Provider | OpenAI（Sign in with ChatGPT）ほか。Provider は交換可能 | 追加要件 |

DBOS が要求を満たす限り、Durable Scheduler・Workflow Store・Process Manager の永続化・長期処理の障害復旧は自前実装しません。Workflow のドメイン上の意味（計画・介入条件）は Personal OS 側で定義します。Watermill は、実測済みの PostgreSQL Outbox/Inbox と DBOS への引継ぎの範囲で使用します。River は同時に導入しません。

## Frontend

| 領域 | 技術 | 状態 |
|---|---|---|
| 言語 | TypeScript | 確定 |
| ビルド | Vite（SSR 用 Runtime は不要） | 確定（Vite は候補扱いで開始） |
| API 契約 | Protobuf から生成 | 確定（Go/TypeScript の PoC 範囲で確認済み） |

Backend と Frontend はソースを完全に分離し、配布方法（同梱・独立）を選択可能にします。

## 認証

| 項目 | 決定 |
|---|---|
| Personal OS の役割 | OIDC Relying Party |
| 標準配布の IdP | Pocket ID（Passkey 認証） |
| 外部 SSO | 任意の OIDC Provider（authentik など） |
| アカウント回復 | Pocket ID に委譲 |
| アプリケーション認可 | Personal OS が管理（Capability ベース） |
| IdP 固有機能への依存 | 初期セットアップ以外では原則使わない |

同梱 IdP は、Personal OS を動かすために必要十分な最小の認証基盤にとどめます。ID/パスワード認証は要件から外しました。Better Auth と Rauthy は採用しません。

## PC・Android Agent

| 領域 | 方針 | 状態 |
|---|---|---|
| PC 観測 | ActivityWatch 系 Watcher（KDE Wayland 環境では awatcher から検証） | 候補 |
| PC 通知・ローカル保存 | OS 標準通知 API・SQLite | 候補 |
| Agent の通信 | Connect RPC | 確定（Go/TypeScript の PoC 範囲で確認済み） |
| Android | Kotlin + Jetpack（Compose, Room, WorkManager, Hilt） | 候補 |
| 位置情報の初期検証 | OwnTracks | 候補 |
| スマートホーム観測 | Home Assistant Companion App | 候補 |

専用 Android Agent の範囲は、既存アプリを連携した結果として不足が明確になってから決めます。ActivityWatch にも観測データが保存されるため、保持期間・プライバシー設定は統合時の検証対象です。

## AI Runtime

特定の Agent フレームワークへの依存を避け、Provider を DI で交換できるようにします。

| 用途 | 手段 |
|---|---|
| 学習・推定 | 統計処理（中央値・分位点・移動平均など）を優先 |
| 意味的分類・抽出・Workflow 提案 | LLM + 構造化出力（JSON Schema / Protobuf） |
| 評価 | 決定論的な実績比較。評価基盤は promptfoo などを比較 |
| ローカル推論 | Ollama（外部サービスとして連携） |

## 外部連携 OSS

AGPL / MPL / EPL の OSS は、独立プロセス + 公開 API で連携します。コードを直接組み込む場合は事前にライセンスを確認します（[licensing/](licensing/dependency-policy.md)）。

| 対象 | 用途 |
|---|---|
| Google Calendar・Vikunja | 予定・タスクの Adapter |
| Home Assistant | 住環境の観測・操作 |
| ActivityWatch・OwnTracks | 観測元 |

## テスト基盤

[testing.md](testing.md) を参照してください。Go 標準 `testing`、testify、Rapid を使います。通常 CI の統合テストは固定 PostgreSQL service の DSN を使い、Testcontainers は Docker 能力のある環境で PoC・コンテナ停止復旧を検証するために使います。POC-018 の実測と方式の採用は別途記録し、service smoke をその証明としません。
