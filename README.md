# Personal OS

日常生活をイベント駆動で捉え、ADHD に由来する実行機能の困りごとを外部から補助・代替するための、再配布可能なオープンソースの基盤です。

> 本人の意思と自律性を維持しながら、生活における認知的負荷と意図しない行動の乖離を最小化し、望ましい生活状態の実現を支援する。

## 状況

設計フェーズ（Phase 1.0: MVP 実装準備）です。Go の実行入口（`cmd/personal-os/`）とコード CI を追加しました。ドメイン機能の実装はこれからです。要求・ドメインモデル・アーキテクチャ・技術選定は `docs/` にまとまっています。

## 何を補助するか

| 困りごと | 例 |
|---|---|
| 注意の管理 | 没頭して他を忘れる / 脱線して元の作業を忘れる |
| 記憶 | 予定・タスクの存在を忘れる / 持ち物・消耗品 / 返信 / 思いつき |
| 時間 | 準備開始が遅れる / 時間・作業量の見積もりを誤る |
| 行動 | 必要と分かっていても着手できない |

生産性の最大化は目的ではありません。趣味や休息も本人の意図に沿うなら是正の対象にしません。

## 設計の要点

- **汎用ソフトウェアと個人への適応を分離する。** リポジトリには再利用できるコード・スキーマ・既定ポリシーだけを置き、個人の学習結果・行動履歴は利用者の実行環境内で保持・版管理します。
- **オニオンアーキテクチャ + DI。** ドメイン不変条件はインフラや AI Provider から独立させます。
- **ライブラリ優先。** 自前実装には明確な理由を要します。
- **縮退運転。** LLM やネットワークが無くても基本機能が成立します。

## ドキュメント

[`docs/README.md`](docs/README.md) から読み始めてください。

| 目的 | 場所 |
|---|---|
| 目的・要求 | [`docs/vision.md`](docs/vision.md), [`docs/requirements.md`](docs/requirements.md) |
| 設計 | [`docs/domain-model.md`](docs/domain-model.md), [`docs/architecture.md`](docs/architecture.md) |
| 技術・セキュリティ | [`docs/technology.md`](docs/technology.md), [`docs/security.md`](docs/security.md) |
| 開発規約 | [`AGENTS.md`](AGENTS.md), [`docs/testing.md`](docs/testing.md), [`docs/licensing/`](docs/licensing/) |
| 判断記録・計画 | [`docs/adr/`](docs/adr/README.md), [`planning/`](planning/README.md) |

## ライセンス

Apache License 2.0（[`LICENSE`](LICENSE)）。依存ライブラリの扱いは [`docs/licensing/dependency-policy.md`](docs/licensing/dependency-policy.md) を参照してください。
